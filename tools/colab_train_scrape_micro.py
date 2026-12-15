#!/usr/bin/env python3
"""
MangaAlpha v4.5.0 Offline Scrape Micro-Model Trainer & MASM v1 Exporter.

Zero-hallucination public training pipeline:
  1. Official bangumi/Archive latest snapshot (subject + subject-relations +
     person + subject-persons + infobox aliases/publishers).
  2. Official EhTagTranslation/Database (db.text.json.gz: artist, group,
     parody, language, other).
  3. Deterministic Kana -> Hepburn Romaji transliteration.
  4. Optional anonymized layout/modifier mold JSON (never contains book titles).

Trains:
  - Head A (FilenameMicroTCN): 192-char head+tail window (128 + SEP + 64),
    512-slot domain char vocab + 1024-bucket FNV-1a unigram/bigram dual-hash +
    16-dim structural features -> 5-block residual depthwise-separable dilated
    1D TCN (k=5, d=1,2,4,8,1, BN folded at export) -> 10-class linear-chain CRF
    (Viterbi decoding).
  - Head B (CalibratedPairwiseMLP): 32-dim numerical features -> 64 (SiLU) ->
    32 (SiLU) -> 1 + Platt temperature scaling T.

Exports:
  - MASM v1 binary (.masm) with CRC32 trailer (float16 Head A weights,
    float32 biases, CRF transitions, and Head B weights).
  - Cross-language golden fixture JSON for Go bit-level parity tests (< 1e-5).
"""

from __future__ import annotations

import argparse
import collections
import gzip
import io
import json
import math
import os
import random
import re
import struct
import sys
import time
import urllib.request
import zipfile
import zlib
from pathlib import Path
from typing import Any, Dict, List, Optional, Sequence, Tuple

import numpy as np
import torch
import torch.nn as nn
import torch.nn.functional as F

# ============================================================================
# Constants — MUST match internal/bangumi/micro_engine.go byte-for-byte
# ============================================================================

MASM_MAGIC = b"MASM"
MASM_VERSION = 1

WINDOW_MAX = 192
WINDOW_HEAD = 128
WINDOW_TAIL = 64
SEP_CHAR = "\u241e"  # Record separator inserted when len(runes) > WINDOW_MAX

VOCAB_SIZE = 512
HASH_BUCKETS = 1024
D_CHAR = 16
D_HASH = 16
D_STRUCT = 16
D_IN = D_CHAR + D_HASH + D_STRUCT  # 48
KERNEL_SIZE = 5
DILATIONS = [1, 2, 4, 8, 1]
NUM_BLOCKS = len(DILATIONS)

# 10 BIO tags
TAG_O = 0
TAG_B_TITLE = 1
TAG_I_TITLE = 2
TAG_B_ALT = 3
TAG_I_ALT = 4
TAG_B_AUTHOR = 5
TAG_I_AUTHOR = 6
TAG_PUB_CIRCLE = 7
TAG_PARODY_ISSUE = 8
TAG_EDITION_VOL_MEDIA = 9
NUM_TAGS = 10

TAG_NAMES = [
    "O_NOISE",
    "B_TITLE",
    "I_TITLE",
    "B_ALT",
    "I_ALT",
    "B_AUTHOR",
    "I_AUTHOR",
    "PUB_CIRCLE",
    "PARODY_ISSUE",
    "EDITION_VOL_MEDIA",
]

HEAD_B_DIM = 32
HEAD_B_H1 = 64
HEAD_B_H2 = 32

FNV_OFFSET_32 = 2166136261
FNV_PRIME_32 = 16777619

BANGUMI_LATEST_URL = "https://raw.githubusercontent.com/bangumi/Archive/master/aux/latest.json"
EHTAG_DB_URL = "https://github.com/EhTagTranslation/Database/releases/latest/download/db.text.json.gz"

# ============================================================================
# Exact Go-parity hashing, windowing & structural features
# ============================================================================


def fnv1a_32(data: bytes) -> int:
    h = FNV_OFFSET_32
    for b in data:
        h = ((h ^ b) * FNV_PRIME_32) & 0xFFFFFFFF
    return h


def hash_unigram(ch: str) -> int:
    return fnv1a_32(ch.encode("utf-8")) & (HASH_BUCKETS - 1)


def hash_bigram(left_bytes: bytes, right_bytes: bytes) -> int:
    return fnv1a_32(left_bytes + b"\x00" + right_bytes) & (HASH_BUCKETS - 1)


def apply_head_tail_window(text: str) -> Tuple[str, List[int]]:
    """
    If len(text) <= 192, returns (text, [0..L-1]).
    If len(text) > 192, returns (text[:128] + SEP_CHAR + text[-64:], orig_idx_map)
    where separator maps to -1.
    """
    n = len(text)
    if n <= WINDOW_MAX:
        return text, list(range(n))
    head = text[:WINDOW_HEAD]
    tail = text[n - WINDOW_TAIL :]
    win = head + SEP_CHAR + tail
    idx_map = list(range(WINDOW_HEAD)) + [-1] + list(range(n - WINDOW_TAIL, n))
    return win, idx_map


def is_han(cp: int) -> bool:
    return (
        (0x4E00 <= cp <= 0x9FFF)
        or (0x3400 <= cp <= 0x4DBF)
        or (0xF900 <= cp <= 0xFAFF)
        or (0x20000 <= cp <= 0x2A6DF)
        or cp == 0x3005
    )


def is_hiragana(cp: int) -> bool:
    return 0x3040 <= cp <= 0x309F


def is_katakana(cp: int) -> bool:
    return (0x30A0 <= cp <= 0x30FF) or (0x31F0 <= cp <= 0x31FF) or (0xFF65 <= cp <= 0xFF9F)


def is_latin_letter(cp: int) -> bool:
    return (
        (0x41 <= cp <= 0x5A)
        or (0x61 <= cp <= 0x7A)
        or (0xFF21 <= cp <= 0xFF3A)
        or (0xFF41 <= cp <= 0xFF5A)
    )


def is_digit_char(cp: int) -> bool:
    return (0x30 <= cp <= 0x39) or (0xFF10 <= cp <= 0xFF19)


OPEN_SQ = {"[", "【", "［"}
CLOSE_SQ = {"]", "】", "］"}
OPEN_PAR = {"(", "（"}
CLOSE_PAR = {")", "）"}
OPEN_ANG = {"《", "<", "「", "『"}
CLOSE_ANG = {"》", ">", "」", "』"}
OPEN_ALL = OPEN_SQ | OPEN_PAR | OPEN_ANG | {"{"}
CLOSE_ALL = CLOSE_SQ | CLOSE_PAR | CLOSE_ANG | {"}"}
SEP_CHARS = {
    " ", "\t", "\u3000", "_", "-", "–", "—", "─", "/", "／", "|", "｜",
    "·", "•", "・", "×", "✕", "、", ",", "，", ":", "：", "~", "～",
    "+", "&", ";", "；", ".",
}


_UTF8_CACHE: Dict[str, bytes] = {}
_UNI_HASH_CACHE: Dict[str, int] = {}
_BI_HASH_CACHE: Dict[Tuple[bytes, bytes], int] = {}


def _utf8_cached(ch: str) -> bytes:
    b = _UTF8_CACHE.get(ch)
    if b is None:
        b = ch.encode("utf-8")
        if len(_UTF8_CACHE) < 65536:
            _UTF8_CACHE[ch] = b
    return b


def _uni_hash_cached(ch: str, b: bytes) -> int:
    h = _UNI_HASH_CACHE.get(ch)
    if h is None:
        h = fnv1a_32(b) & (HASH_BUCKETS - 1)
        if len(_UNI_HASH_CACHE) < 65536:
            _UNI_HASH_CACHE[ch] = h
    return h


def _bi_hash_cached(b1: bytes, b2: bytes) -> int:
    key = (b1, b2)
    h = _BI_HASH_CACHE.get(key)
    if h is None:
        h = fnv1a_32(b1 + b"\x00" + b2) & (HASH_BUCKETS - 1)
        if len(_BI_HASH_CACHE) < 262144:
            _BI_HASH_CACHE[key] = h
    return h


def extract_head_a_features(
    text: str, vocab_map: Dict[int, int]
) -> Tuple[np.ndarray, np.ndarray, np.ndarray, np.ndarray, np.ndarray]:
    """
    Exact feature extraction matching internal/bangumi/micro_engine.go.
    Returns (char_ids[L], uni_ids[L], bi_l_ids[L], bi_r_ids[L], struct_feats[L, 16]).
    """
    win, _ = apply_head_tail_window(text)
    L = len(win)
    if L == 0:
        return (
            np.zeros((1,), dtype=np.int64),
            np.zeros((1,), dtype=np.int64),
            np.zeros((1,), dtype=np.int64),
            np.zeros((1,), dtype=np.int64),
            np.zeros((1, D_STRUCT), dtype=np.float32),
        )

    char_ids = np.zeros((L,), dtype=np.int64)
    uni_ids = np.zeros((L,), dtype=np.int64)
    bi_l_ids = np.zeros((L,), dtype=np.int64)
    bi_r_ids = np.zeros((L,), dtype=np.int64)
    struct_f = np.zeros((L, D_STRUCT), dtype=np.float32)

    utf8_bytes = [_utf8_cached(ch) for ch in win]

    # First pass: determine whether there is any non-whitespace/non-punct text outside brackets
    has_outside = 0.0
    d_sq = 0
    d_par = 0
    for ch in win:
        if ch in OPEN_SQ:
            d_sq += 1
            continue
        if ch in CLOSE_SQ:
            if d_sq > 0:
                d_sq -= 1
            continue
        if ch in OPEN_PAR:
            d_par += 1
            continue
        if ch in CLOSE_PAR:
            if d_par > 0:
                d_par -= 1
            continue
        if d_sq == 0 and d_par == 0 and ch != SEP_CHAR:
            cp = ord(ch)
            if is_han(cp) or is_hiragana(cp) or is_katakana(cp) or is_latin_letter(cp) or is_digit_char(cp):
                has_outside = 1.0
                break

    d_sq = 0
    d_par = 0
    d_ang = 0
    sq_group = 0
    denom = float(max(1, L - 1))

    for t, ch in enumerate(win):
        cp = ord(ch)
        char_ids[t] = vocab_map.get(cp, 0)
        b_cur = utf8_bytes[t]
        b_prev = utf8_bytes[t - 1] if t > 0 else b"\x01"
        b_next = utf8_bytes[t + 1] if t + 1 < L else b"\x02"
        uni_ids[t] = _uni_hash_cached(ch, b_cur)
        bi_l_ids[t] = _bi_hash_cached(b_prev, b_cur)
        bi_r_ids[t] = _bi_hash_cached(b_cur, b_next)

        if ch in OPEN_SQ:
            if d_sq == 0:
                sq_group += 1
            d_sq += 1
        elif ch in OPEN_PAR:
            d_par += 1
        elif ch in OPEN_ANG:
            d_ang += 1

        sf = struct_f[t]
        sf[0] = float(t) / denom
        sf[1] = float(min(d_sq, 3)) / 3.0
        sf[2] = float(min(d_par, 3)) / 3.0
        sf[3] = float(min(d_ang, 2)) / 2.0
        sf[4] = float(min(sq_group, 8)) / 8.0 if d_sq > 0 else 0.0
        sf[5] = 1.0 if ch in OPEN_ALL else 0.0
        sf[6] = 1.0 if ch in CLOSE_ALL else 0.0
        sf[7] = 1.0 if ch in SEP_CHARS else 0.0
        sf[8] = 1.0 if is_han(cp) else 0.0
        sf[9] = 1.0 if is_hiragana(cp) else 0.0
        sf[10] = 1.0 if is_katakana(cp) else 0.0
        sf[11] = 1.0 if is_latin_letter(cp) else 0.0
        sf[12] = 1.0 if is_digit_char(cp) else 0.0
        sf[13] = 1.0 if (d_sq == 0 and d_par == 0) else 0.0
        sf[14] = 1.0 if (d_sq > 0 and d_par > 0) else 0.0
        sf[15] = has_outside

        if ch in CLOSE_SQ:
            if d_sq > 0:
                d_sq -= 1
        elif ch in CLOSE_PAR:
            if d_par > 0:
                d_par -= 1
        elif ch in CLOSE_ANG:
            if d_ang > 0:
                d_ang -= 1

    return char_ids, uni_ids, bi_l_ids, bi_r_ids, struct_f


# ============================================================================
# Deterministic Kana -> Hepburn Romaji transliterator
# ============================================================================

_KATA_TO_HIRA = str.maketrans(
    "".join(chr(c) for c in range(0x30A1, 0x30F7)),
    "".join(chr(c) for c in range(0x3041, 0x3097)),
)

_HEPBURN_DIGRAPHS = {
    "きゃ": "kya", "きゅ": "kyu", "きょ": "kyo",
    "しゃ": "sha", "しゅ": "shu", "しょ": "sho",
    "ちゃ": "cha", "ちゅ": "chu", "ちょ": "cho",
    "にゃ": "nya", "にゅ": "nyu", "にょ": "nyo",
    "ひゃ": "hya", "ひゅ": "hyu", "ひょ": "hyo",
    "みゃ": "mya", "みゅ": "myu", "みょ": "myo",
    "りゃ": "rya", "りゅ": "ryu", "りょ": "ryo",
    "ぎゃ": "gya", "ぎゅ": "gyu", "ぎょ": "gyo",
    "じゃ": "ja",  "じゅ": "ju",  "じょ": "jo",
    "びゃ": "bya", "びゅ": "byu", "びょ": "byo",
    "ぴゃ": "pya", "ぴゅ": "pyu", "ぴょ": "pyo",
    "ふぁ": "fa",  "ふぃ": "fi",  "ふぇ": "fe",  "ふぉ": "fo",
    "てぃ": "ti",  "でぃ": "di",  "うぃ": "wi",  "うぇ": "we",
    "うぉ": "wo",  "ヴぁ": "va",  "ヴぃ": "vi",  "ヴぇ": "ve", "ヴぉ": "vo",
    "ちぇ": "che", "しぇ": "she", "じぇ": "je",  "つぁ": "tsa",
}

_HEPBURN_SINGLE = {
    "あ": "a", "い": "i", "う": "u", "え": "e", "お": "o",
    "か": "ka", "き": "ki", "く": "ku", "け": "ke", "こ": "ko",
    "さ": "sa", "し": "shi", "す": "su", "せ": "se", "そ": "so",
    "た": "ta", "ち": "chi", "つ": "tsu", "て": "te", "と": "to",
    "な": "na", "に": "ni", "ぬ": "nu", "ね": "ne", "の": "no",
    "は": "ha", "ひ": "hi", "ふ": "fu", "へ": "he", "ほ": "ho",
    "ま": "ma", "み": "mi", "む": "mu", "め": "me", "も": "mo",
    "や": "ya", "ゆ": "yu", "よ": "yo",
    "ら": "ra", "り": "ri", "る": "ru", "れ": "re", "ろ": "ro",
    "わ": "wa", "ゐ": "i", "ゑ": "e", "を": "o", "ん": "n",
    "が": "ga", "ぎ": "gi", "ぐ": "gu", "げ": "ge", "ご": "go",
    "ざ": "za", "じ": "ji", "ず": "zu", "ぜ": "ze", "ぞ": "zo",
    "だ": "da", "ぢ": "ji", "づ": "zu", "で": "de", "ど": "do",
    "ば": "ba", "び": "bi", "ぶ": "bu", "べ": "be", "ぼ": "bo",
    "ぱ": "pa", "ぴ": "pi", "ぷ": "pu", "ぺ": "pe", "ぽ": "po",
    "ぁ": "a", "ぃ": "i", "ぅ": "u", "ぇ": "e", "ぉ": "o",
    "ゃ": "ya", "ゅ": "yu", "ょ": "yo", "ゎ": "wa", "ゔ": "vu",
}


def kana_to_romaji(s: str) -> str:
    h = s.translate(_KATA_TO_HIRA)
    out: List[str] = []
    i = 0
    n = len(h)
    geminate = False
    while i < n:
        ch = h[i]
        if ch == "っ":
            geminate = True
            i += 1
            continue
        if ch == "ー":
            if out and out[-1] and out[-1][-1] in "aeiou":
                out.append(out[-1][-1])
            i += 1
            continue
        token = None
        if i + 1 < n and h[i : i + 2] in _HEPBURN_DIGRAPHS:
            token = _HEPBURN_DIGRAPHS[h[i : i + 2]]
            i += 2
        elif ch in _HEPBURN_SINGLE:
            token = _HEPBURN_SINGLE[ch]
            i += 1
        else:
            geminate = False
            out.append(ch)
            i += 1
            continue
        if geminate and token:
            out.append("t" if token.startswith("ch") else token[0])
            geminate = False
        out.append(token)
    return "".join(out)


def is_mostly_kana(s: str) -> bool:
    kana = 0
    total = 0
    for ch in s:
        cp = ord(ch)
        if is_hiragana(cp) or is_katakana(cp) or ch == "ー":
            kana += 1
            total += 1
        elif is_han(cp) or is_latin_letter(cp):
            total += 1
    return total >= 3 and kana >= total * 0.7


# ============================================================================
# Public Data Downloading & Parsing (Bangumi Archive + EhTagTranslation)
# ============================================================================

RE_FRACTION = re.compile(r"(\d+\s*[/／]\s*\d+)")
RE_ALIAS_SPLIT = re.compile(r"[/／、;；]")
RE_PAREN_STRIP = re.compile(r"\([^()]*\)|（[^（）]*）")
RE_DIGITS = re.compile(r"\d+")


def safe_split_aliases(raw: str) -> List[str]:
    """
    Split multi-alias strings on /, ／, 、, ;, ； while strictly protecting
    numeric fractions such as 乱马1/2 or 1/2王子!
    """
    raw = raw.strip()
    if not raw:
        return []
    placeholders: List[str] = []

    def _keep(m: re.Match[str]) -> str:
        placeholders.append(m.group(0))
        return f"\x00FRAC{len(placeholders) - 1}\x00"

    protected = RE_FRACTION.sub(_keep, raw)
    parts = RE_ALIAS_SPLIT.split(protected)
    out: List[str] = []
    for p in parts:
        for idx, orig in enumerate(placeholders):
            p = p.replace(f"\x00FRAC{idx}\x00", orig)
        p = p.strip()
        if p and p not in out:
            out.append(p)
    return out


def parse_infobox_quick(raw: str) -> Dict[str, Any]:
    """Minimal faithful parser for Bangumi subject/person infobox."""
    info: Dict[str, Any] = {
        "title_cn": "",
        "aliases": [],
        "authors": [],
        "publisher": "",
        "magazine": "",
        "status": "ONGOING",
        "total_volumes": 0,
        "total_episodes": 0,
    }
    if not raw:
        return info
    lines = raw.replace("\r\n", "\n").split("\n")
    in_block = False
    cur_key = ""
    block_items: List[str] = []

    def flush():
        nonlocal in_block, cur_key, block_items
        if cur_key in ("别名", "別名", "译名", "譯名", "港译", "港譯", "台译", "台譯") or cur_key.startswith("版本"):
            for it in block_items:
                val = it
                if "|" in it:
                    k, v = it.split("|", 1)
                    k = k.strip()
                    v = v.strip()
                    if cur_key.startswith("版本") and k not in ("版本名", "别名", "別名"):
                        continue
                    val = v
                for part in safe_split_aliases(val):
                    if part:
                        info["aliases"].append(part)
        cur_key = ""
        in_block = False
        block_items = []

    for line in lines:
        t = line.strip()
        if not t or t.startswith("{{") or t == "}}":
            if t == "}}" and in_block:
                flush()
            continue
        if in_block:
            if t == "}":
                flush()
                continue
            if t.startswith("[") and t.endswith("]"):
                block_items.append(t[1:-1].strip())
            continue
        if not t.startswith("|") or "=" not in t:
            continue
        k, v = t[1:].split("=", 1)
        k, v = k.strip(), v.strip()
        if v == "{":
            cur_key = k
            in_block = True
            block_items = []
            continue
        if v.startswith("{") and v.endswith("}"):
            inner = v[1:-1].strip().strip("[]")
            if inner:
                cur_key = k
                block_items = [inner]
                flush()
            continue
        if not v:
            continue
        if k in ("中文名", "简体中文名", "簡體中文名") and not info["title_cn"]:
            info["title_cn"] = v
        elif k in ("别名", "別名", "其它名称", "其他名称", "译名", "譯名", "港译", "港譯", "台译", "台譯"):
            info["aliases"].extend(safe_split_aliases(v))
        elif k in ("作者", "原作", "作画", "作畫", "漫画", "漫畫", "脚本", "剧本", "插图", "人物原案"):
            for a in re.split(r"[、,，/／;；]", v):
                a = RE_PAREN_STRIP.sub("", a).strip()
                if a:
                    info["authors"].append(a)
        elif k in ("出版社", "其他出版社") and not info["publisher"]:
            p = re.split(r"[、,，/／;；]", v)[0]
            info["publisher"] = RE_PAREN_STRIP.sub("", p).strip()
        elif k in ("连载杂志", "連載雜誌", "连载刊物") and not info["magazine"]:
            m = re.split(r"[、,，/／;；]", v)[0]
            info["magazine"] = RE_PAREN_STRIP.sub("", m).strip()
        elif k in ("结束", "結束", "连载结束", "完结", "完結"):
            info["status"] = "HIATUS" if "休刊" in v else "ENDED"
        elif k in ("册数", "冊數", "卷数", "卷數"):
            m = RE_DIGITS.search(v)
            if m:
                n = int(m.group(0))
                if 0 < n < 1000:
                    info["total_volumes"] = n
            if "完" in v:
                info["status"] = "ENDED"
        elif k in ("话数", "話数", "話數", "章节数", "总话数", "集数"):
            m = RE_DIGITS.match(v)
            if m:
                n = int(m.group(0))
                if 0 < n < 10000:
                    info["total_episodes"] = n
            if "完" in v:
                info["status"] = "ENDED"
    if in_block:
        flush()
    return info


def download_file(url: str, dst: Path) -> Path:
    if dst.exists() and dst.stat().st_size > 1024:
        print(f"[data] Reusing cached {dst} ({dst.stat().st_size / 1e6:.1f} MB)", flush=True)
        return dst
    dst.parent.mkdir(parents=True, exist_ok=True)
    print(f"[data] Downloading {url} -> {dst}", flush=True)
    req = urllib.request.Request(url, headers={"User-Agent": "MangaAlpha-MicroTrainer/4.5"})
    tmp = dst.with_suffix(dst.suffix + ".tmp")
    with urllib.request.urlopen(req, timeout=120) as resp, open(tmp, "wb") as f:
        while True:
            chunk = resp.read(1 << 20)
            if not chunk:
                break
            f.write(chunk)
    os.replace(tmp, dst)
    print(f"[data] Downloaded {dst} ({dst.stat().st_size / 1e6:.1f} MB)", flush=True)
    return dst


def load_public_corpora(cache_dir: Path) -> Dict[str, Any]:
    """Downloads & parses official Bangumi Archive + EhTagTranslation Database."""
    t0 = time.time()
    meta_path = download_file(BANGUMI_LATEST_URL, cache_dir / "bangumi_latest.json")
    with open(meta_path, "r", encoding="utf-8") as f:
        meta = json.load(f)
    dump_url = meta["browser_download_url"]
    dump_zip = download_file(dump_url, cache_dir / "bangumi_archive.zip")
    ehtag_gz = download_file(EHTAG_DB_URL, cache_dir / "ehtag_db.text.json.gz")

    print("[data] Parsing EhTagTranslation Database...", flush=True)
    eh_artists: List[str] = []
    eh_groups: List[str] = []
    eh_parodies: List[str] = []
    eh_languages: List[str] = []
    eh_other: List[str] = []
    with gzip.open(ehtag_gz, "rt", encoding="utf-8") as gf:
        eh = json.load(gf)
    for ns_obj in eh.get("data", []):
        ns = ns_obj.get("namespace", "")
        entries = ns_obj.get("data", {})
        for raw_key, item in entries.items():
            cn_name = (item.get("name") or "").strip()
            # Clean markdown links if any
            if "[" in cn_name and "](" in cn_name:
                cn_name = re.sub(r"\[([^\]]+)\]\([^)]+\)", r"\1", cn_name)
            cn_name = re.sub(r"!\[[^\]]*\]\([^)]+\)", "", cn_name).strip()
            if ns == "artist":
                if 2 <= len(raw_key) <= 24:
                    eh_artists.append(raw_key.title())
                if 2 <= len(cn_name) <= 16:
                    eh_artists.append(cn_name)
            elif ns == "group":
                if 2 <= len(raw_key) <= 28:
                    eh_groups.append(raw_key.title())
                if 2 <= len(cn_name) <= 18:
                    eh_groups.append(cn_name)
            elif ns == "parody":
                if 2 <= len(raw_key) <= 32 and raw_key != "original":
                    eh_parodies.append(raw_key.title())
                if 2 <= len(cn_name) <= 20:
                    eh_parodies.append(cn_name)
            elif ns == "language":
                if 2 <= len(raw_key) <= 16:
                    eh_languages.append(raw_key.title())
                if 2 <= len(cn_name) <= 12:
                    eh_languages.append(cn_name)
            elif ns == "other":
                if 2 <= len(raw_key) <= 20:
                    eh_other.append(raw_key.title())
                if 2 <= len(cn_name) <= 12:
                    eh_other.append(cn_name)
    print(
        f"[data] EhTag loaded: artists={len(eh_artists)} groups={len(eh_groups)} "
        f"parodies={len(eh_parodies)} langs={len(eh_languages)} other={len(eh_other)}",
        flush=True,
    )

    print("[data] Parsing Bangumi Archive (4-table join)...", flush=True)
    with zipfile.ZipFile(dump_zip, "r") as zf:
        names = {os.path.basename(n): n for n in zf.namelist()}

        # Pass 1: book subject IDs & series flags
        book_series: Dict[int, bool] = {}
        with zf.open(names["subject.jsonlines"]) as fp:
            for line in fp:
                try:
                    obj = json.loads(line)
                except Exception:
                    continue
                if obj.get("type") == 1 and obj.get("id", 0) > 0:
                    book_series[obj["id"]] = bool(obj.get("series"))

        # Pass 2: relations -> child tankobons + tankobon counts per parent
        child_tankobons = set()
        tankobon_counts: Dict[int, int] = collections.defaultdict(int)
        if "subject-relations.jsonlines" in names:
            with zf.open(names["subject-relations.jsonlines"]) as fp:
                for line in fp:
                    try:
                        rel = json.loads(line)
                    except Exception:
                        continue
                    sid = rel.get("subject_id", 0)
                    rid = rel.get("related_subject_id", 0)
                    rtype = rel.get("relation_type", 0)
                    if rtype == 1003 and sid in book_series and rid in book_series:
                        if book_series[sid] and not book_series[rid]:
                            child_tankobons.add(rid)
                            tankobon_counts[sid] += 1

        # Pass 3: subject-persons & person.jsonlines
        subj_persons: Dict[int, List[int]] = collections.defaultdict(list)
        needed_persons = set()
        if "subject-persons.jsonlines" in names:
            with zf.open(names["subject-persons.jsonlines"]) as fp:
                for line in fp:
                    try:
                        sp = json.loads(line)
                    except Exception:
                        continue
                    sid = sp.get("subject_id", 0)
                    pos = sp.get("position", 0)
                    if sid in book_series and pos in (2001, 2002, 2003, 2004, 2005, 2007, 2008):
                        pid = sp.get("person_id", 0)
                        if pid > 0:
                            subj_persons[sid].append(pid)
                            needed_persons.add(pid)

        person_names: Dict[int, Tuple[str, str]] = {}
        if "person.jsonlines" in names and needed_persons:
            with zf.open(names["person.jsonlines"]) as fp:
                for line in fp:
                    try:
                        p = json.loads(line)
                    except Exception:
                        continue
                    pid = p.get("id", 0)
                    if pid not in needed_persons:
                        continue
                    raw_name = (p.get("name") or "").strip()
                    pinfo = parse_infobox_quick(p.get("infobox") or "")
                    cn = pinfo["title_cn"] or raw_name
                    person_names[pid] = (cn, raw_name)

        # Pass 4: full non-child book subjects
        subjects: List[Dict[str, Any]] = []
        publishers_counter: collections.Counter[str] = collections.Counter()
        magazines_counter: collections.Counter[str] = collections.Counter()
        all_authors_set = set()
        romaji_titles: List[str] = []

        with zf.open(names["subject.jsonlines"]) as fp:
            for line in fp:
                try:
                    s = json.loads(line)
                except Exception:
                    continue
                if s.get("type") != 1:
                    continue
                sid = s.get("id", 0)
                if sid <= 0 or sid in child_tankobons:
                    continue
                name = (s.get("name") or "").strip()
                name_cn = (s.get("name_cn") or "").strip()
                if not name and not name_cn:
                    continue
                info = parse_infobox_quick(s.get("infobox") or "")
                if not name_cn:
                    name_cn = info["title_cn"]
                authors = list(info["authors"])
                for pid in subj_persons.get(sid, ()):
                    if pid in person_names:
                        cn_a, raw_a = person_names[pid]
                        if cn_a and cn_a not in authors:
                            authors.append(cn_a)
                        if raw_a and raw_a != cn_a and raw_a not in authors:
                            authors.append(raw_a)
                authors = [a for a in authors if 2 <= len(a) <= 24][:6]
                for a in authors:
                    all_authors_set.add(a)
                pub = info["publisher"]
                if pub and 2 <= len(pub) <= 18:
                    publishers_counter[pub] += 1
                mag = info["magazine"]
                if mag and 2 <= len(mag) <= 24:
                    magazines_counter[mag] += 1

                eff_vols = info["total_volumes"]
                if eff_vols <= 0:
                    eff_vols = tankobon_counts.get(sid, 0)

                aliases = [a for a in info["aliases"] if 1 <= len(a) <= 60][:8]
                if name and is_mostly_kana(name) and len(romaji_titles) < 30000:
                    rm = kana_to_romaji(name).strip()
                    if 3 <= len(rm) <= 48:
                        romaji_titles.append(rm)

                subjects.append(
                    {
                        "id": sid,
                        "platform": int(s.get("platform") or 0),
                        "is_series": bool(s.get("series")),
                        "name": name,
                        "name_cn": name_cn,
                        "aliases": aliases,
                        "authors": authors,
                        "publisher": pub,
                        "status": info["status"],
                        "total_volumes": eff_vols,
                        "total_episodes": info["total_episodes"],
                        "score": float(s.get("score") or 0.0),
                        "rank": int(s.get("rank") or 0),
                    }
                )

    publishers = [k for k, c in publishers_counter.most_common(400) if c >= 3]
    magazines = [k for k, c in magazines_counter.most_common(400) if c >= 3]
    all_authors = list(all_authors_set)
    print(
        f"[data] Bangumi loaded in {time.time() - t0:.1f}s: "
        f"subjects={len(subjects)} authors={len(all_authors)} "
        f"publishers={len(publishers)} magazines={len(magazines)} romaji={len(romaji_titles)}",
        flush=True,
    )
    return {
        "subjects": subjects,
        "authors": all_authors,
        "publishers": publishers,
        "magazines": magazines,
        "romaji_titles": romaji_titles,
        "eh_artists": list(dict.fromkeys(eh_artists)),
        "eh_groups": list(dict.fromkeys(eh_groups)),
        "eh_parodies": list(dict.fromkeys(eh_parodies)),
        "eh_languages": list(dict.fromkeys(eh_languages)),
        "eh_other": list(dict.fromkeys(eh_other)),
    }


# ============================================================================
# Synthetic Filename Generator for Head A (Zero-Boundary-Error BIO)
# ============================================================================

DEFAULT_MODIFIERS = [
    "DL版", "bili", "Chinese", "中文", "汉化", "中国翻訳", "中国翻译", "个人汉化",
    "扫图", "电子版", "高清", "无修正", "去码", "台版", "港版", "日版", "东立",
    "Digital", "Decensored", "Uncensored", "English", "Raw", "Vol.moe", "Kox",
    "Zero有水印", "Zero无水印", "HMM", "PDF原档", "单行本", "自购", "重嵌",
    "漫研汉化组", "星空汉化组", "风之圣殿", "红莲汉化组", "脸肿汉化组", "无邪气汉化组",
    "S版", "双页版", "EPUB", "MOBI", "PDF", "4K扫图组", "REV", "END", "补档",
]

DEFAULT_EDITIONS = [
    "完全版", "爱藏版", "愛藏版", "新装版", "新装再编版", "文库版", "豪华版",
    "典藏版", "珍藏版", "全彩版", "数码全彩版", "特装版", "限定版", "复刻版",
    "宽开本", "合订本", "2合1", "Deluxe", "Omnibus", "Kanzenban", "DL版",
]

DEFAULT_EVENTS = [
    "C104", "C103", "C102", "C101", "C100", "C99", "C98", "C97", "C96", "C95",
    "COMITIA145", "COMITIA142", "COMIC1☆22", "例大祭20", "紅楼夢18", "FF42", "SC2023",
]

DEFAULT_VOL_TAGS = [
    "01-12完", "01-24完", "01-05未", "1-8完", "全3卷", "全12册", "全一卷",
    "Vol.01-14", "Vol.1-6", "v01-v10", "第01-08卷", "第01卷", "01-15+番外",
    "上下卷", "上中下", "1-3完", "01-09连载中", "全5话", "01-42话",
]

AMBIGUOUS_SCANLATORS = ["恶之华", "红莲", "离境", "团子", "猴子"]


class BioSynthesizer:
    def __init__(self, corpora: Dict[str, Any], mold: Optional[Dict[str, Any]]):
        self.subjects = corpora["subjects"]
        self.publishers = corpora["publishers"] or ["东立", "尖端", "青文", "集英社", "讲谈社", "小学馆", "角川", "白泉社"]
        self.magazines = corpora["magazines"] or ["周刊少年Jump", "Comic快楽天", "周刊Young Magazine", "月刊Afternoon"]
        self.eh_artists = corpora["eh_artists"] or ["Asanagi", "Shindol"]
        self.eh_groups = corpora["eh_groups"] or ["Studio", "Circle"]
        self.eh_parodies = corpora["eh_parodies"] or ["Original", "Touhou Project", "Fate Grand Order"]
        self.all_authors = corpora["authors"] or ["手冢治虫", "鸟山明", "高桥留美子"]

        # Extract weighted modifiers & volumes from mold if provided
        self.mod_tokens: List[str] = list(DEFAULT_MODIFIERS)
        self.mod_weights: List[float] = [5.0] * len(DEFAULT_MODIFIERS)
        self.event_tokens: List[str] = list(DEFAULT_EVENTS)
        self.vol_tokens: List[str] = list(DEFAULT_VOL_TAGS)
        if mold:
            for item in mold.get("modifier_tokens", []):
                tok = item.get("token", "").strip()
                cnt = float(item.get("count", 5))
                if tok and len(tok) <= 18:
                    self.mod_tokens.append(tok)
                    self.mod_weights.append(math.sqrt(cnt) + 1.0)
            for item in mold.get("paren_tokens", []):
                tok = item.get("token", "").strip()
                if tok and re.match(r"^(?:C\d+|COMIC|COMITIA|例大祭|红楼梦|紅樓夢|FF\d+|SC\d+)", tok, re.I):
                    self.event_tokens.append(tok)
            for item in mold.get("volume_patterns", []):
                tok = item.get("token", "").strip()
                if tok and len(tok) <= 16:
                    self.vol_tokens.append(tok)

        # Normalize modifier weights into cumulative distribution for fast bisect sampling
        total_w = sum(self.mod_weights)
        cum = 0.0
        self.mod_cdf: List[float] = []
        for w in self.mod_weights:
            cum += w / total_w
            self.mod_cdf.append(cum)

        # Pre-filter rich subjects with title & author pools for ultra-fast sampling
        self.rich_subjects: List[Tuple[str, str, List[str], List[str], str]] = []
        self.coauthor_subjects: List[Tuple[str, str, List[str], List[str], str]] = []
        self.cross_title_subjects: List[Tuple[str, str, List[str], List[str], str]] = []
        for s in self.subjects:
            t_cn = s["name_cn"]
            t_jp = s["name"]
            t_main = t_cn or t_jp
            if not t_main or len(t_main) > 64:
                continue
            alts = []
            if t_jp and t_jp != t_main and len(t_jp) <= 64:
                alts.append(t_jp)
            for a in s["aliases"]:
                if a != t_main and a not in alts and len(a) <= 64:
                    alts.append(a)
            if is_mostly_kana(t_jp):
                rm = kana_to_romaji(t_jp).strip()
                if 3 <= len(rm) <= 48:
                    alts.append(rm)
            auths = s["authors"]
            pub = s["publisher"]
            entry = (t_main, t_jp, alts, auths, pub)
            self.rich_subjects.append(entry)
            if len(auths) >= 2:
                self.coauthor_subjects.append(entry)
            if "×" in t_main or "×" in t_jp or "1/2" in t_main:
                self.cross_title_subjects.append(entry)

        print(
            f"[synth] Pool ready: rich={len(self.rich_subjects)} coauth={len(self.coauthor_subjects)} "
            f"cross={len(self.cross_title_subjects)} mods={len(self.mod_tokens)}",
            flush=True,
        )

    def _pick_mod(self, rng: random.Random) -> str:
        r = rng.random()
        lo, hi = 0, len(self.mod_cdf) - 1
        while lo < hi:
            mid = (lo + hi) // 2
            if self.mod_cdf[mid] < r:
                lo = mid + 1
            else:
                hi = mid
        return self.mod_tokens[lo]

    def _pick_vol(self, rng: random.Random) -> str:
        if rng.random() < 0.5:
            return rng.choice(self.vol_tokens)
        n1 = rng.randint(1, 3)
        n2 = rng.randint(n1 + 1, 45)
        fmt = rng.randint(0, 6)
        if fmt == 0:
            return f"{n1:02d}-{n2:02d}" + rng.choice(["完", "未", "全", ""])
        if fmt == 1:
            return f"Vol.{n1:02d}-{n2:02d}"
        if fmt == 2:
            return f"全{n2}卷"
        if fmt == 3:
            return f"第{n2:02d}卷"
        if fmt == 4:
            return f"{n1}-{n2}完"
        if fmt == 5:
            return f"v{n1:02d}-v{n2:02d}"
        return f"第{rng.randint(1, 180):03d}话"

    @staticmethod
    def _append_bio(chars: List[str], tags: List[int], text: str, b_tag: int, i_tag: int):
        for idx, ch in enumerate(text):
            chars.append(ch)
            tags.append(b_tag if idx == 0 else i_tag)

    @staticmethod
    def _append_const(chars: List[str], tags: List[int], text: str, tag: int):
        for ch in text:
            chars.append(ch)
            tags.append(tag)

    def _wrap_bracket(self, rng: random.Random, chars: List[str], tags: List[int], inner_fn, sq: bool = True):
        if sq:
            if rng.random() < 0.88:
                o, c = "[", "]"
            elif rng.random() < 0.85:
                o, c = "【", "】"
            else:
                o, c = "［", "］"
        else:
            o, c = ("(", ")") if rng.random() < 0.78 else ("（", "）")
        self._append_const(chars, tags, o, TAG_O)
        inner_fn()
        self._append_const(chars, tags, c, TAG_O)

    def _emit_author(self, rng: random.Random, chars: List[str], tags: List[int], auths: List[str], force_co: bool = False):
        if not auths:
            a1 = rng.choice(self.all_authors)
            self._append_bio(chars, tags, a1, TAG_B_AUTHOR, TAG_I_AUTHOR)
            return
        if (force_co or (len(auths) >= 2 and rng.random() < 0.65)):
            a1 = auths[0]
            a2 = auths[1] if len(auths) >= 2 else rng.choice(self.all_authors)
            style = rng.randint(0, 4)
            if style == 0:
                sep = rng.choice(["×", " × ", "x", "✕", "、", " / ", "&"])
                self._append_bio(chars, tags, a1, TAG_B_AUTHOR, TAG_I_AUTHOR)
                self._append_const(chars, tags, sep, TAG_O)
                self._append_bio(chars, tags, a2, TAG_B_AUTHOR, TAG_I_AUTHOR)
            elif style == 1:
                self._append_const(chars, tags, rng.choice(["原作:", "原作："]), TAG_O)
                self._append_bio(chars, tags, a1, TAG_B_AUTHOR, TAG_I_AUTHOR)
                self._append_const(chars, tags, rng.choice([" 作画:", " 作画：", " / 作画:", "×作画:"]), TAG_O)
                self._append_bio(chars, tags, a2, TAG_B_AUTHOR, TAG_I_AUTHOR)
            elif style == 2:
                self._append_bio(chars, tags, a1, TAG_B_AUTHOR, TAG_I_AUTHOR)
                self._append_const(chars, tags, "(原作)×", TAG_O)
                self._append_bio(chars, tags, a2, TAG_B_AUTHOR, TAG_I_AUTHOR)
                self._append_const(chars, tags, "(作画)", TAG_O)
            else:
                self._append_bio(chars, tags, a1, TAG_B_AUTHOR, TAG_I_AUTHOR)
                self._append_const(chars, tags, "×", TAG_O)
                self._append_bio(chars, tags, a2, TAG_B_AUTHOR, TAG_I_AUTHOR)
        else:
            a1 = rng.choice(auths)
            self._append_bio(chars, tags, a1, TAG_B_AUTHOR, TAG_I_AUTHOR)

    def sample(self, rng: random.Random) -> Tuple[str, List[int]]:
        """Generates one (filename, bio_tags) pair with 100% exact character alignment."""
        chars: List[str] = []
        tags: List[int] = []

        r_mode = rng.random()
        # Pick subject (upsample co-author and cross-title cases)
        if r_mode < 0.08 and self.coauthor_subjects:
            t_main, t_jp, alts, auths, pub = rng.choice(self.coauthor_subjects)
        elif r_mode < 0.11 and self.cross_title_subjects:
            t_main, t_jp, alts, auths, pub = rng.choice(self.cross_title_subjects)
        else:
            t_main, t_jp, alts, auths, pub = rng.choice(self.rich_subjects)

        # Occasionally swap primary title with JP/alias
        title = t_main
        alt = rng.choice(alts) if alts else ""
        if t_jp and rng.random() < 0.22:
            title, alt = t_jp, t_main if t_main != t_jp else alt
        elif alt and rng.random() < 0.12:
            title, alt = alt, t_main
        if not pub:
            pub = rng.choice(self.publishers)
        sp = " " if rng.random() < 0.45 else ""

        p = rng.random()
        if p < 0.34:
            # Layout 1: Vol.moe / Kox / 115 all-bracket: [Title][Author][Pub?][Vol?][Ed?][Mod...]
            # Include both [Title][Author] (75%) and [Author][Title] (25%)
            author_first = rng.random() < 0.25
            if rng.random() < 0.08:
                # Leading date/index prefix
                prefix = rng.choice([f"{rng.randint(1,999):03d}. ", f"202{rng.randint(0,6)}.{rng.randint(1,12):02d} ", "OK_"])
                self._append_const(chars, tags, prefix, TAG_O)

            def emit_title_blk():
                self._append_bio(chars, tags, title, TAG_B_TITLE, TAG_I_TITLE)
                if alt and rng.random() < 0.22:
                    sep = rng.choice([" / ", "_", " ", " - "])
                    self._append_const(chars, tags, sep, TAG_O)
                    self._append_bio(chars, tags, alt, TAG_B_ALT, TAG_I_ALT)

            def emit_auth_blk():
                self._emit_author(rng, chars, tags, auths, force_co=(r_mode < 0.08))

            if author_first:
                self._wrap_bracket(rng, chars, tags, emit_auth_blk, sq=True)
                if sp:
                    self._append_const(chars, tags, sp, TAG_O)
                self._wrap_bracket(rng, chars, tags, emit_title_blk, sq=True)
            else:
                self._wrap_bracket(rng, chars, tags, emit_title_blk, sq=True)
                if sp:
                    self._append_const(chars, tags, sp, TAG_O)
                self._wrap_bracket(rng, chars, tags, emit_auth_blk, sq=True)

            # Optional alt title bracket
            if alt and rng.random() < 0.15:
                if sp:
                    self._append_const(chars, tags, sp, TAG_O)
                self._wrap_bracket(rng, chars, tags, lambda: self._append_bio(chars, tags, alt, TAG_B_ALT, TAG_I_ALT), sq=rng.random() < 0.5)
            # Optional publisher
            if rng.random() < 0.45:
                if sp:
                    self._append_const(chars, tags, sp, TAG_O)
                self._wrap_bracket(rng, chars, tags, lambda: self._append_const(chars, tags, pub, TAG_PUB_CIRCLE), sq=True)
            # Optional edition
            if rng.random() < 0.28:
                ed = rng.choice(DEFAULT_EDITIONS)
                if sp:
                    self._append_const(chars, tags, sp, TAG_O)
                self._wrap_bracket(rng, chars, tags, lambda: self._append_const(chars, tags, ed, TAG_EDITION_VOL_MEDIA), sq=True)
            # Optional volume tag
            if rng.random() < 0.65:
                vol = self._pick_vol(rng)
                if sp:
                    self._append_const(chars, tags, sp, TAG_O)
                self._wrap_bracket(rng, chars, tags, lambda: self._append_const(chars, tags, vol, TAG_EDITION_VOL_MEDIA), sq=True)
            # 1..3 modifier/scanlator/channel tags
            for _ in range(rng.randint(0, 3)):
                mod = self._pick_mod(rng)
                if sp:
                    self._append_const(chars, tags, sp, TAG_O)
                self._wrap_bracket(rng, chars, tags, lambda m=mod: self._append_const(chars, tags, m, TAG_O), sq=True)

        elif p < 0.58:
            # Layout 2: [Author] Title (Alt?) Vol? [Mod...] (Classic gallery / tankobon)
            if rng.random() < 0.28:
                # Leading scanlator group before author!
                mod = self._pick_mod(rng)
                self._wrap_bracket(rng, chars, tags, lambda: self._append_const(chars, tags, mod, TAG_O), sq=True)
                self._append_const(chars, tags, " ", TAG_O)
            if rng.random() < 0.85:
                self._wrap_bracket(rng, chars, tags, lambda: self._emit_author(rng, chars, tags, auths), sq=True)
                self._append_const(chars, tags, " ", TAG_O)
            self._append_bio(chars, tags, title, TAG_B_TITLE, TAG_I_TITLE)
            if alt and rng.random() < 0.25:
                if rng.random() < 0.55:
                    self._append_const(chars, tags, " ", TAG_O)
                    self._wrap_bracket(rng, chars, tags, lambda: self._append_bio(chars, tags, alt, TAG_B_ALT, TAG_I_ALT), sq=False)
                else:
                    self._append_const(chars, tags, rng.choice([" | ", " / ", " - "]), TAG_O)
                    self._append_bio(chars, tags, alt, TAG_B_ALT, TAG_I_ALT)
            if rng.random() < 0.35:
                self._append_const(chars, tags, " ", TAG_O)
                self._append_const(chars, tags, self._pick_vol(rng), TAG_EDITION_VOL_MEDIA)
            if rng.random() < 0.25:
                self._append_const(chars, tags, " ", TAG_O)
                ed = rng.choice(DEFAULT_EDITIONS)
                self._wrap_bracket(rng, chars, tags, lambda: self._append_const(chars, tags, ed, TAG_EDITION_VOL_MEDIA), sq=rng.random() < 0.7)
            for _ in range(rng.randint(1, 3)):
                mod = self._pick_mod(rng)
                self._append_const(chars, tags, " ", TAG_O)
                self._wrap_bracket(rng, chars, tags, lambda m=mod: self._append_const(chars, tags, m, TAG_O), sq=True)

        elif p < 0.78:
            # Layout 3: Doujinshi / EhTag rich structure:
            # [ScanGroup?] (Event?) [Circle (Author)] Title | Alt (Parody) [Lang][DL版][ScanGroup?]
            circle = rng.choice(self.eh_groups)
            artist = rng.choice(auths) if (auths and rng.random() < 0.5) else rng.choice(self.eh_artists)
            parody = rng.choice(self.eh_parodies)
            if rng.random() < 0.45:
                grp = self._pick_mod(rng)
                self._wrap_bracket(rng, chars, tags, lambda: self._append_const(chars, tags, grp, TAG_O), sq=True)
                self._append_const(chars, tags, " ", TAG_O)
            if rng.random() < 0.65:
                evt = rng.choice(self.event_tokens)
                self._wrap_bracket(rng, chars, tags, lambda: self._append_const(chars, tags, evt, TAG_O), sq=False)
                self._append_const(chars, tags, " ", TAG_O)

            def emit_circle_artist():
                if rng.random() < 0.78:
                    self._append_const(chars, tags, circle, TAG_PUB_CIRCLE)
                    self._append_const(chars, tags, " (", TAG_O)
                    self._append_bio(chars, tags, artist, TAG_B_AUTHOR, TAG_I_AUTHOR)
                    self._append_const(chars, tags, ")", TAG_O)
                else:
                    self._append_bio(chars, tags, artist, TAG_B_AUTHOR, TAG_I_AUTHOR)

            self._wrap_bracket(rng, chars, tags, emit_circle_artist, sq=True)
            self._append_const(chars, tags, " ", TAG_O)
            self._append_bio(chars, tags, title, TAG_B_TITLE, TAG_I_TITLE)
            if alt and rng.random() < 0.40:
                self._append_const(chars, tags, " | ", TAG_O)
                self._append_bio(chars, tags, alt, TAG_B_ALT, TAG_I_ALT)
            if rng.random() < 0.70:
                self._append_const(chars, tags, " ", TAG_O)
                self._wrap_bracket(rng, chars, tags, lambda: self._append_const(chars, tags, parody, TAG_PARODY_ISSUE), sq=False)
            for _ in range(rng.randint(1, 3)):
                self._append_const(chars, tags, " ", TAG_O)
                if rng.random() < 0.35:
                    ed = rng.choice(["中国翻訳", "DL版", "無修正", "Digital", "Decensored", "Chinese"])
                    self._wrap_bracket(rng, chars, tags, lambda e=ed: self._append_const(chars, tags, e, TAG_EDITION_VOL_MEDIA), sq=True)
                else:
                    mod = self._pick_mod(rng)
                    self._wrap_bracket(rng, chars, tags, lambda m=mod: self._append_const(chars, tags, m, TAG_O), sq=True)

        elif p < 0.90:
            # Layout 4: Bare / messy folder names, magazine issues, dash-separated, bilingual concat
            sub = rng.random()
            if sub < 0.30:
                # Magazine issue
                mag = rng.choice(self.magazines)
                yr = rng.randint(2015, 2026)
                mo = rng.randint(1, 12)
                iss = rng.choice([f"{yr}年{mo:02d}月号", f"{yr}-{mo:02d}", f"{yr}.{mo:02d}", f"No.{rng.randint(1,50)}"])
                self._append_bio(chars, tags, mag, TAG_B_TITLE, TAG_I_TITLE)
                self._append_const(chars, tags, " ", TAG_O)
                self._append_const(chars, tags, iss, TAG_PARODY_ISSUE)
                if rng.random() < 0.5:
                    self._append_const(chars, tags, " ", TAG_O)
                    self._wrap_bracket(rng, chars, tags, lambda: self._append_const(chars, tags, self._pick_mod(rng), TAG_O), sq=True)
            elif sub < 0.65:
                # Bare title + optional index + optional edition/vol + optional author after dash
                if rng.random() < 0.25:
                    self._append_const(chars, tags, f"{rng.randint(1,200):03d}. ", TAG_O)
                self._append_bio(chars, tags, title, TAG_B_TITLE, TAG_I_TITLE)
                if alt and rng.random() < 0.30:
                    self._append_const(chars, tags, rng.choice([" ", " / ", "："]), TAG_O)
                    self._append_bio(chars, tags, alt, TAG_B_ALT, TAG_I_ALT)
                if rng.random() < 0.30:
                    self._append_const(chars, tags, " ", TAG_O)
                    self._append_const(chars, tags, rng.choice(DEFAULT_EDITIONS), TAG_EDITION_VOL_MEDIA)
                if rng.random() < 0.45:
                    self._append_const(chars, tags, " ", TAG_O)
                    self._append_const(chars, tags, self._pick_vol(rng), TAG_EDITION_VOL_MEDIA)
                if auths and rng.random() < 0.35:
                    self._append_const(chars, tags, " - ", TAG_O)
                    self._emit_author(rng, chars, tags, auths)
            else:
                # Ambiguous scanlator trap: [Title][Author][恶之华] vs [恶之华][Author]
                amb = rng.choice(AMBIGUOUS_SCANLATORS)
                if rng.random() < 0.6:
                    self._wrap_bracket(rng, chars, tags, lambda: self._append_bio(chars, tags, title, TAG_B_TITLE, TAG_I_TITLE), sq=True)
                    self._wrap_bracket(rng, chars, tags, lambda: self._emit_author(rng, chars, tags, auths), sq=True)
                    self._wrap_bracket(rng, chars, tags, lambda: self._append_const(chars, tags, amb, TAG_O), sq=True)
                else:
                    self._wrap_bracket(rng, chars, tags, lambda: self._append_const(chars, tags, amb, TAG_O), sq=True)
                    self._append_const(chars, tags, " ", TAG_O)
                    self._append_bio(chars, tags, title, TAG_B_TITLE, TAG_I_TITLE)
                    self._append_const(chars, tags, " ", TAG_O)
                    self._wrap_bracket(rng, chars, tags, lambda: self._emit_author(rng, chars, tags, auths), sq=True)

        else:
            # Layout 5: Super-long >192-char strings so model learns head(128)+SEP+tail(64) windowing!
            circle = rng.choice(self.eh_groups)
            artist = rng.choice(auths) if auths else rng.choice(self.eh_artists)
            evt = rng.choice(self.event_tokens)
            self._wrap_bracket(rng, chars, tags, lambda: self._append_const(chars, tags, self._pick_mod(rng), TAG_O), sq=True)
            self._append_const(chars, tags, " ", TAG_O)
            self._wrap_bracket(rng, chars, tags, lambda: self._append_const(chars, tags, evt, TAG_O), sq=False)
            self._append_const(chars, tags, " ", TAG_O)
            self._wrap_bracket(rng, chars, tags, lambda: (
                self._append_const(chars, tags, circle, TAG_PUB_CIRCLE),
                self._append_const(chars, tags, " (", TAG_O),
                self._append_bio(chars, tags, artist, TAG_B_AUTHOR, TAG_I_AUTHOR),
                self._append_const(chars, tags, ")", TAG_O),
            ), sq=True)
            self._append_const(chars, tags, " ", TAG_O)
            # Long title + long subtitle/extra text pushing total length past 192
            long_title = title
            while len(long_title) < 90:
                extra_s = rng.choice(self.rich_subjects)[0]
                long_title = long_title + " ~" + extra_s + "~"
            self._append_bio(chars, tags, long_title[:120], TAG_B_TITLE, TAG_I_TITLE)
            if alt:
                self._append_const(chars, tags, " | ", TAG_O)
                self._append_bio(chars, tags, alt, TAG_B_ALT, TAG_I_ALT)
            # Extra filler credits + preserved tail edition/vol/lang
            while len(chars) < 175:
                self._append_const(chars, tags, " ", TAG_O)
                self._wrap_bracket(rng, chars, tags, lambda: self._append_const(chars, tags, self._pick_mod(rng), TAG_O), sq=True)
            parody = rng.choice(self.eh_parodies)
            self._append_const(chars, tags, " ", TAG_O)
            self._wrap_bracket(rng, chars, tags, lambda: self._append_const(chars, tags, parody, TAG_PARODY_ISSUE), sq=False)
            self._append_const(chars, tags, " ", TAG_O)
            ed_tail = rng.choice(["中国翻訳", "DL版", "完全版", "01-14完"])
            self._wrap_bracket(rng, chars, tags, lambda: self._append_const(chars, tags, ed_tail, TAG_EDITION_VOL_MEDIA), sq=True)
            self._append_const(chars, tags, " ", TAG_O)
            self._wrap_bracket(rng, chars, tags, lambda: self._append_const(chars, tags, self._pick_mod(rng), TAG_O), sq=True)

        raw_str = "".join(chars)
        win_str, idx_map = apply_head_tail_window(raw_str)
        win_tags = [TAG_O if idx < 0 else tags[idx] for idx in idx_map]
        # Ensure BIO validity after truncation: if an I_* immediately follows SEP or non-matching tag, flip to B_*
        for k in range(len(win_tags)):
            tg = win_tags[k]
            prev = win_tags[k - 1] if k > 0 else TAG_O
            if tg == TAG_I_TITLE and prev not in (TAG_B_TITLE, TAG_I_TITLE):
                win_tags[k] = TAG_B_TITLE
            elif tg == TAG_I_ALT and prev not in (TAG_B_ALT, TAG_I_ALT):
                win_tags[k] = TAG_B_ALT
            elif tg == TAG_I_AUTHOR and prev not in (TAG_B_AUTHOR, TAG_I_AUTHOR):
                win_tags[k] = TAG_B_AUTHOR
        return win_str, win_tags


# ============================================================================
# Head A Neural Model: FilenameMicroTCN + Exact Linear-Chain CRF
# ============================================================================


class DepthwiseSeparableTCNBlock(nn.Module):
    def __init__(self, channels: int, kernel_size: int, dilation: int, dropout: float = 0.05):
        super().__init__()
        pad = (kernel_size - 1) * dilation // 2
        self.dw = nn.Conv1d(channels, channels, kernel_size, padding=pad, dilation=dilation, groups=channels, bias=True)
        self.bn1 = nn.BatchNorm1d(channels)
        self.pw = nn.Conv1d(channels, channels, 1, bias=True)
        self.bn2 = nn.BatchNorm1d(channels)
        self.drop = nn.Dropout(dropout)

    def forward(self, x: torch.Tensor) -> torch.Tensor:
        h = F.silu(self.bn1(self.dw(x)))
        h = self.drop(h)
        h = self.bn2(self.pw(h))
        return F.silu(x + h)


class LinearChainCRF(nn.Module):
    def __init__(self, num_tags: int):
        super().__init__()
        self.num_tags = num_tags
        self.start_trans = nn.Parameter(torch.zeros(num_tags))
        self.end_trans = nn.Parameter(torch.zeros(num_tags))
        self.trans = nn.Parameter(torch.zeros(num_tags, num_tags))
        nn.init.uniform_(self.trans, -0.1, 0.1)

    def neg_log_likelihood(self, emissions: torch.Tensor, tags: torch.Tensor, mask: torch.Tensor) -> torch.Tensor:
        """
        emissions: [B, L, T], tags: [B, L], mask: [B, L] (bool)
        """
        B, L, T = emissions.shape
        # Gold score
        score = self.start_trans[tags[:, 0]] + emissions[torch.arange(B, device=emissions.device), 0, tags[:, 0]]
        for i in range(1, L):
            m = mask[:, i].float()
            emit_i = emissions[torch.arange(B, device=emissions.device), i, tags[:, i]]
            trans_i = self.trans[tags[:, i - 1], tags[:, i]]
            score = score + (emit_i + trans_i) * m
        last_idx = mask.long().sum(dim=1) - 1
        last_tags = tags[torch.arange(B, device=emissions.device), last_idx]
        score = score + self.end_trans[last_tags]

        # Partition function (forward algorithm)
        alpha = self.start_trans.unsqueeze(0) + emissions[:, 0]  # [B, T]
        for i in range(1, L):
            # alpha[:, :, None] + trans[None, :, :] + emissions[:, i, None, :]
            next_alpha = torch.logsumexp(
                alpha.unsqueeze(2) + self.trans.unsqueeze(0) + emissions[:, i].unsqueeze(1),
                dim=1,
            )
            m = mask[:, i].unsqueeze(1)
            alpha = torch.where(m, next_alpha, alpha)
        alpha = alpha + self.end_trans.unsqueeze(0)
        log_z = torch.logsumexp(alpha, dim=1)
        lengths = mask.float().sum(dim=1).clamp_min(1.0)
        return ((log_z - score) / lengths).mean()

    @torch.no_grad()
    def viterbi_decode(self, emissions: np.ndarray) -> List[int]:
        """Exact Viterbi decoding for a single sequence emissions [L, T] in float32."""
        L, T = emissions.shape
        start = self.start_trans.detach().cpu().numpy().astype(np.float32)
        end = self.end_trans.detach().cpu().numpy().astype(np.float32)
        trans = self.trans.detach().cpu().numpy().astype(np.float32)
        return viterbi_decode_np(emissions, start, end, trans)


def viterbi_decode_np(
    emissions: np.ndarray, start: np.ndarray, end: np.ndarray, trans: np.ndarray
) -> List[int]:
    L, T = emissions.shape
    dp = start + emissions[0]
    back = np.zeros((L, T), dtype=np.int32)
    for t in range(1, L):
        scores = dp[:, None] + trans  # [prev, curr]
        best_prev = np.argmax(scores, axis=0)
        dp = scores[best_prev, np.arange(T)] + emissions[t]
        back[t] = best_prev
    dp = dp + end
    best_last = int(np.argmax(dp))
    path = [0] * L
    path[L - 1] = best_last
    for t in range(L - 1, 0, -1):
        path[t - 1] = int(back[t, path[t]])
    return path


class FilenameMicroTCN(nn.Module):
    def __init__(self, channels: int = 64):
        super().__init__()
        self.channels = channels
        self.emb_char = nn.Embedding(VOCAB_SIZE, D_CHAR)
        self.emb_uni = nn.Embedding(HASH_BUCKETS, D_HASH)
        self.emb_bi = nn.Embedding(HASH_BUCKETS, D_HASH)
        nn.init.normal_(self.emb_char.weight, 0, 0.1)
        nn.init.normal_(self.emb_uni.weight, 0, 0.1)
        nn.init.normal_(self.emb_bi.weight, 0, 0.1)

        self.stem = nn.Conv1d(D_IN, channels, 1, bias=True)
        self.stem_bn = nn.BatchNorm1d(channels)
        self.blocks = nn.ModuleList(
            [DepthwiseSeparableTCNBlock(channels, KERNEL_SIZE, d) for d in DILATIONS]
        )
        self.cls = nn.Conv1d(channels, NUM_TAGS, 1, bias=True)
        self.crf = LinearChainCRF(NUM_TAGS)

    def forward_emissions(
        self,
        char_ids: torch.Tensor,
        uni_ids: torch.Tensor,
        bi_l_ids: torch.Tensor,
        bi_r_ids: torch.Tensor,
        struct_f: torch.Tensor,
    ) -> torch.Tensor:
        e_c = self.emb_char(char_ids)
        e_h = self.emb_uni(uni_ids) + 0.5 * (self.emb_bi(bi_l_ids) + self.emb_bi(bi_r_ids))
        x = torch.cat([e_c, e_h, struct_f], dim=-1)  # [B, L, 48]
        x = x.transpose(1, 2)  # [B, 48, L]
        x = F.silu(self.stem_bn(self.stem(x)))
        for blk in self.blocks:
            x = blk(x)
        logits = self.cls(x).transpose(1, 2)  # [B, L, 10]
        return logits


def fold_conv_bn(conv: nn.Conv1d, bn: nn.BatchNorm1d) -> Tuple[np.ndarray, np.ndarray]:
    w = conv.weight.detach().cpu().float()
    b = conv.bias.detach().cpu().float() if conv.bias is not None else torch.zeros(w.shape[0])
    mean = bn.running_mean.detach().cpu().float()
    var = bn.running_var.detach().cpu().float()
    gamma = bn.weight.detach().cpu().float()
    beta = bn.bias.detach().cpu().float()
    eps = bn.eps
    scale = gamma / torch.sqrt(var + eps)
    w_fold = w * scale.view(-1, 1, 1)
    b_fold = beta + (b - mean) * scale
    return w_fold.numpy().astype(np.float32), b_fold.numpy().astype(np.float32)


# ============================================================================
# Head B: 32-Dim Numerical Features & CalibratedPairwiseMLP
# ============================================================================

RE_NON_ALNUM = re.compile(r"[\W_]+", re.UNICODE)
RE_ED_SIMP = re.compile(
    r"(?:完全版|爱藏版|愛藏版|新装再编版|新装版|文库版|豪华版|典藏版|珍藏版|究极版|终极版|宽开本|合订本|全彩版?|特装版|限定版|复刻版|画集|公式书|公式ガイド|外传|选集)",
    re.I,
)


def norm_key_py(s: str) -> str:
    s = s.strip().lower()
    out = []
    for ch in s:
        cp = ord(ch)
        if 0xFF01 <= cp <= 0xFF5E:
            ch = chr(cp - 0xFEE0).lower()
            cp = ord(ch)
        if 0x30A1 <= cp <= 0x30F6:
            ch = chr(cp - 0x60)
            cp = ord(ch)
        if is_han(cp) or is_hiragana(cp) or is_latin_letter(cp) or is_digit_char(cp):
            out.append(ch)
    return "".join(out)


def levenshtein_sim(a: str, b: str) -> float:
    if not a or not b:
        return 0.0
    if a == b:
        return 1.0
    la, lb = len(a), len(b)
    if la > 48:
        a = a[:48]
        la = 48
    if lb > 48:
        b = b[:48]
        lb = 48
    prev = list(range(lb + 1))
    for i, ca in enumerate(a, 1):
        curr = [i] + [0] * lb
        for j, cb in enumerate(b, 1):
            cost = 0 if ca == cb else 1
            curr[j] = min(prev[j] + 1, curr[j - 1] + 1, prev[j - 1] + cost)
        prev = curr
    return max(0.0, 1.0 - prev[lb] / float(max(la, lb)))


def char_f1_score(a: str, b: str) -> float:
    if not a or not b:
        return 0.0
    if a == b:
        return 1.0
    ca = collections.Counter(a)
    cb = collections.Counter(b)
    inter = sum(min(ca[k], cb[k]) for k in ca)
    if inter == 0:
        return 0.0
    return (2.0 * inter) / float(len(a) + len(b))


def rank_quality(rank: int) -> float:
    if rank <= 0:
        return 0.0
    return max(0.0, 1.0 - math.log10(float(rank)) / 5.0)


def build_head_b_dataset(
    subjects: List[Dict[str, Any]], total_samples: int, seed: int
) -> Tuple[np.ndarray, np.ndarray, np.ndarray]:
    """
    Constructs realistic 32-dim pairwise/listwise training examples directly
    from real Bangumi Archive collision clusters (homonyms, comic vs novel,
    editions, volume contradictions, author-anchored, OOD negatives).
    Returns (X[N, 32], y[N], group_ids[N]).
    """
    rng = random.Random(seed)
    t0 = time.time()
    print(f"[head_b] Indexing {len(subjects)} real Bangumi subjects for hard negative mining...", flush=True)

    by_key: Dict[str, List[int]] = collections.defaultdict(list)
    by_prefix3: Dict[str, List[int]] = collections.defaultdict(list)
    by_author: Dict[str, List[int]] = collections.defaultdict(list)
    subj_keys: List[Tuple[str, str, List[str], List[str]]] = []

    for idx, s in enumerate(subjects):
        k_cn = norm_key_py(s["name_cn"])
        k_jp = norm_key_py(s["name"])
        k_alts = [norm_key_py(a) for a in s["aliases"] if norm_key_py(a)]
        k_auths = [norm_key_py(a) for a in s["authors"] if len(norm_key_py(a)) >= 2]
        subj_keys.append((k_cn, k_jp, k_alts, k_auths))
        seen_k = set()
        for k in [k_cn, k_jp] + k_alts:
            if k and k not in seen_k:
                seen_k.add(k)
                by_key[k].append(idx)
                if len(k) >= 3:
                    by_prefix3[k[:3]].append(idx)
        for ak in k_auths:
            by_author[ak].append(idx)

    homonym_keys = [k for k, v in by_key.items() if len(v) >= 2]
    multi_work_authors = [ak for ak, v in by_author.items() if len(v) >= 2]
    print(
        f"[head_b] Found {len(homonym_keys)} exact homonym keys & {len(multi_work_authors)} multi-work authors",
        flush=True,
    )

    X = np.zeros((total_samples, HEAD_B_DIM), dtype=np.float32)
    y = np.zeros((total_samples,), dtype=np.float32)
    gids = np.zeros((total_samples,), dtype=np.int32)

    def make_cand_raw_feats(
        q_keys: List[str],
        q_authors: List[str],
        q_pub: str,
        q_ed: str,
        q_novel_ratio: float,
        q_is_oneshot: bool,
        q_local_vols: int,
        q_local_ch: int,
        cand_idx: int,
        tier_norm: float,
    ) -> Tuple[np.ndarray, float, bool]:
        s = subjects[cand_idx]
        k_cn, k_jp, k_alts, k_auths = subj_keys[cand_idx]
        prim_keys = [k for k in (k_cn, k_jp) if k]
        all_c_keys = prim_keys + k_alts

        exact_prim = 0.0
        exact_alias = 0.0
        exact_strip = 0.0
        best_title = 0.0
        best_prefix = 0.0
        best_edit = 0.0
        best_f1 = 0.0
        matched_idx = 0
        matched_qk = q_keys[0] if q_keys else ""

        c_stripped = [norm_key_py(RE_ED_SIMP.sub("", raw)) for raw in (s["name_cn"], s["name"]) if raw]
        c_stripped = [k for k in c_stripped if k]

        for qi, qk in enumerate(q_keys):
            if not qk:
                continue
            pen = max(0, qi - 1) * 0.02
            for ck in prim_keys:
                if qk == ck:
                    exact_prim = 1.0
                    sc = 0.88 - pen
                    if sc > best_title:
                        best_title, matched_idx, matched_qk = sc, qi, qk
                    best_prefix = 1.0
                    best_edit = 1.0
                    best_f1 = 1.0
            for ck in k_alts:
                if qk == ck:
                    exact_alias = 1.0
                    sc = 0.83 - pen
                    if sc > best_title:
                        best_title, matched_idx, matched_qk = sc, qi, qk
                    best_prefix = max(best_prefix, 1.0)
                    best_edit = max(best_edit, 1.0)
                    best_f1 = max(best_f1, 1.0)
            for ck in c_stripped:
                if qk == ck:
                    exact_strip = 1.0
                    sc = 0.82 - pen
                    if sc > best_title:
                        best_title, matched_idx, matched_qk = sc, qi, qk
            if exact_prim < 1.0 and exact_alias < 1.0:
                for ck in all_c_keys[:3]:
                    if not ck:
                        continue
                    ml = min(len(qk), len(ck))
                    xl = max(len(qk), len(ck))
                    rat = ml / float(xl) if xl > 0 else 0.0
                    if ml >= 2 and (ck.startswith(qk) or qk.startswith(ck)):
                        if rat > best_prefix:
                            best_prefix = rat
                        sc = (0.68 + 0.14 * rat if rat >= 0.65 else (0.56 + 0.12 * rat if ml >= 4 and rat >= 0.45 else 0.0)) - pen
                        if sc > best_title:
                            best_title, matched_idx, matched_qk = sc, qi, qk
                    elif ml >= 4 and (ck in qk or qk in ck) and rat >= 0.55:
                        sc = (0.54 + 0.12 * rat) - pen
                        if sc > best_title:
                            best_title, matched_idx, matched_qk = sc, qi, qk
                    if best_f1 < 0.99:
                        cf = char_f1_score(qk, ck)
                        if cf > best_f1:
                            best_f1 = cf
                    if best_edit < 0.99 and best_f1 >= 0.25:
                        es = levenshtein_sim(qk, ck)
                        if es > best_edit:
                            best_edit = es

        has_qa = 1.0 if q_authors else 0.0
        has_ca = 1.0 if k_auths else 0.0
        auth_exact = 0.0
        auth_fuzzy = 0.0
        matched_qa = 0
        if q_authors and k_auths:
            for qa in q_authors:
                hit_this = False
                for ca in k_auths:
                    if qa == ca:
                        auth_exact = 1.0
                        auth_fuzzy = 1.0
                        hit_this = True
                        break
                    if (len(qa) >= 2 and len(ca) >= 2) and (qa in ca or ca in qa or (len(qa) >= 2 and qa[:2] == ca[:2] and is_han(ord(qa[0])) and is_han(ord(qa[1])))):
                        auth_fuzzy = 1.0
                        hit_this = True
                if hit_this:
                    matched_qa += 1
        coauth_ratio = matched_qa / float(len(q_authors)) if q_authors else 0.0

        plat = s["platform"]
        is_comic = 1.0 if plat == 1001 else (0.5 if plat == 0 else 0.0)
        is_novel = 1.0 if plat == 1002 else 0.0
        is_other = 1.0 if plat in (1003, 1004, 1005, 1006) else 0.0
        if q_novel_ratio > 0.5:
            plat_compat = 1.0 if plat == 1002 else (-1.0 if plat == 1001 else 0.0)
        else:
            plat_compat = 1.0 if plat == 1001 else (-1.0 if plat == 1002 else (-0.5 if is_other > 0 else 0.0))

        is_ser = s["is_series"]
        if (not q_is_oneshot and is_ser) or (q_is_oneshot and not is_ser):
            ser_compat = 1.0
        elif not q_is_oneshot and not is_ser and q_local_vols >= 2:
            ser_compat = -0.5
        else:
            ser_compat = 0.0

        c_title_comb = s["name_cn"] + " " + s["name"]
        c_has_ed = bool(RE_ED_SIMP.search(c_title_comb))
        if q_ed:
            ed_compat = 1.0 if q_ed in c_title_comb else (-1.0 if c_has_ed else -0.3)
        else:
            ed_compat = -0.5 if c_has_ed else 0.0

        pub_match = 1.0 if (q_pub and s["publisher"] and (q_pub in s["publisher"] or s["publisher"] in q_pub)) else 0.0

        eff_vols = s["total_volumes"]
        has_vol_ev = 1.0 if (q_local_vols > 0 and eff_vols > 0) else 0.0
        vol_full = 0.0
        vol_over = 0.0
        if has_vol_ev > 0:
            if q_local_vols >= 2 and q_local_vols == eff_vols:
                vol_full = 1.0
            elif q_local_vols >= 3 and abs(q_local_vols - eff_vols) <= 1:
                vol_full = 0.5
            tol = max(2, math.ceil(0.15 * eff_vols))
            if q_local_vols > eff_vols + tol:
                if s["status"] == "ENDED":
                    vol_over = min(1.0, (q_local_vols - eff_vols) / max(3.0, float(eff_vols)))
                else:
                    vol_over = min(0.4, 0.2 * (q_local_vols - eff_vols) / max(3.0, float(eff_vols)))

        eff_ep = s["total_episodes"]
        ep_compat = 0.0
        if q_local_ch > 0 and eff_ep > 0:
            ep_tol = max(5, math.ceil(0.2 * eff_ep))
            if q_local_ch <= eff_ep:
                ep_compat = 1.0
            elif s["status"] == "ENDED" and q_local_ch > eff_ep + ep_tol:
                ep_compat = -1.0

        score_norm = min(1.0, s["score"] / 10.0) if s["score"] > 0 else 0.0
        rq = rank_quality(s["rank"])

        # Base heuristic raw score for computing groupwise margin F29
        raw_base = (
            best_title
            + 0.14 * auth_fuzzy
            - (0.08 if (has_qa > 0 and has_ca > 0 and auth_fuzzy == 0 and best_title < 0.86) else 0.0)
            + 0.08 * plat_compat
            + 0.05 * ser_compat
            + 0.05 * ed_compat
            + 0.06 * vol_full
            - 0.35 * vol_over
            + 0.02 * rq
        )

        f = np.zeros((HEAD_B_DIM,), dtype=np.float32)
        f[0] = max(0.0, best_title)
        f[1] = exact_prim
        f[2] = exact_alias
        f[3] = exact_strip
        f[4] = best_prefix
        f[5] = best_edit
        f[6] = best_f1
        f[7] = 1.0 / (1.0 + matched_idx)
        f[8] = min(1.0, len(matched_qk) / 12.0)
        f[9] = has_qa
        f[10] = has_ca
        f[11] = auth_exact
        f[12] = auth_fuzzy
        f[13] = coauth_ratio
        f[14] = is_comic
        f[15] = is_novel
        f[16] = is_other
        f[17] = q_novel_ratio
        f[18] = plat_compat
        f[19] = ser_compat
        f[20] = ed_compat
        f[21] = pub_match
        f[22] = has_vol_ev
        f[23] = vol_full
        f[24] = vol_over
        f[25] = ep_compat
        f[26] = score_norm
        f[27] = rq
        # f[28..30] filled across group
        f[31] = tier_norm
        is_exact = (exact_prim > 0.5) or (exact_alias > 0.5)
        return f, raw_base, is_exact

    pos = 0
    next_log = 250_000
    gid = 0
    n_subj = len(subjects)
    while pos < total_samples:
        if pos >= next_log:
            print(f"[head_b] synthesized {pos:,}/{total_samples:,} samples ({time.time() - t0:.1f}s)", flush=True)
            next_log += 250_000
        gid += 1
        scenario = rng.random()

        if scenario < 0.32 and homonym_keys:
            # Scenario A: Real exact homonym collision group!
            hk = rng.choice(homonym_keys)
            cands = list(by_key[hk])
            rng.shuffle(cands)
            cands = cands[:6]
            true_idx = rng.choice(cands)
            ts = subjects[true_idx]
            _, _, _, t_auths = subj_keys[true_idx]
            # Sometimes local has author (55%), sometimes local has NO author (45% -> relies on volumes/platform/rank!)
            q_authors = t_auths[:2] if (t_auths and rng.random() < 0.55) else []
            q_novel = 1.0 if ts["platform"] == 1002 else (0.0 if rng.random() < 0.92 else 0.8)
            q_oneshot = not ts["is_series"]
            # Simulate realistic local net volume count for true_idx
            tv = ts["total_volumes"]
            if tv >= 2 and rng.random() < 0.70:
                q_vols = tv if rng.random() < 0.45 else rng.randint(1, tv)
            else:
                q_vols = rng.randint(1, 15) if (not q_oneshot and rng.random() < 0.4) else 0
            q_ch = rng.randint(1, ts["total_episodes"]) if (ts["total_episodes"] > 0 and rng.random() < 0.2) else 0
            q_keys = [hk]
            q_ed = ""
            for ed in ("完全版", "爱藏版", "新装版", "文库版", "全彩版"):
                if ed in (ts["name_cn"] + ts["name"]):
                    q_ed = ed if rng.random() < 0.7 else ""
                    break
            q_pub = ts["publisher"] if (ts["publisher"] and rng.random() < 0.35) else ""
            tiers = [1.0] * len(cands)
            labels = [1.0 if c == true_idx else 0.0 for c in cands]

        elif scenario < 0.58:
            # Scenario B: Normal / noisy / prefix / FTS5 / variant title + prefix/random distractors
            true_idx = rng.randrange(n_subj)
            ts = subjects[true_idx]
            k_cn, k_jp, k_alts, t_auths = subj_keys[true_idx]
            base_k = k_cn or k_jp
            if not base_k:
                continue
            tier_true = 1.0
            q_k = base_k
            noise_type = rng.random()
            if noise_type < 0.45:
                # Exact or alias
                q_k = rng.choice([k for k in [k_cn, k_jp] + k_alts if k])
                tier_true = 1.0
            elif noise_type < 0.70 and len(base_k) >= 4:
                # Prefix / truncated / extra suffix (Tier 2B / 2C)
                if rng.random() < 0.5:
                    q_k = base_k[: max(3, int(len(base_k) * rng.uniform(0.65, 0.9)))]
                    tier_true = 0.75
                else:
                    q_k = base_k + rng.choice(["完全版", "漫画", "篇", "第一部", "上下"])
                    tier_true = 0.5
            elif len(base_k) >= 4:
                # Typo / HK-TW variant 1-2 char substitution (Tier 2C FTS5)
                chars_k = list(base_k)
                idx_sub = rng.randrange(len(chars_k))
                chars_k[idx_sub] = rng.choice("之的物语物语传记战记学园恋爱异世界")
                q_k = "".join(chars_k)
                tier_true = 0.5
            q_keys = [q_k]
            q_authors = t_auths[:2] if (t_auths and rng.random() < 0.5) else []
            q_novel = 1.0 if ts["platform"] == 1002 else 0.0
            q_oneshot = not ts["is_series"]
            tv = ts["total_volumes"]
            q_vols = (tv if rng.random() < 0.4 else rng.randint(1, tv)) if (tv >= 2 and rng.random() < 0.6) else 0
            q_ch = 0
            q_ed = ""
            q_pub = ts["publisher"] if (ts["publisher"] and rng.random() < 0.3) else ""

            cands = [true_idx]
            tiers = [tier_true]
            # Mine prefix distractors
            p3 = base_k[:3]
            pool = by_prefix3.get(p3, [])
            if len(pool) > 1:
                for d in rng.sample(pool, min(4, len(pool))):
                    if d != true_idx and d not in cands:
                        cands.append(d)
                        tiers.append(0.75)
            while len(cands) < 4:
                d = rng.randrange(n_subj)
                if d != true_idx and d not in cands:
                    cands.append(d)
                    tiers.append(0.5)
            labels = [1.0] + [0.0] * (len(cands) - 1)

        elif scenario < 0.78 and multi_work_authors:
            # Scenario C: Tier 2D Author-anchored retrieval (HK/TW alternate title diff, same author!)
            ak = rng.choice(multi_work_authors)
            works = by_author[ak]
            cands = rng.sample(works, min(6, len(works)))
            true_idx = cands[0]
            ts = subjects[true_idx]
            k_cn, k_jp, k_alts, t_auths = subj_keys[true_idx]
            base_k = k_cn or k_jp
            if len(base_k) < 3:
                continue
            # Mutate ~35% of characters to simulate HK/TW variant translation
            chars_k = list(base_k)
            for _ in range(max(1, len(chars_k) // 3)):
                chars_k[rng.randrange(len(chars_k))] = rng.choice("龙凤魔神剑士少年的奇幻冒险恋爱日记")
            q_keys = ["".join(chars_k)]
            q_authors = [ak]
            q_novel = 1.0 if ts["platform"] == 1002 else 0.0
            q_oneshot = not ts["is_series"]
            tv = ts["total_volumes"]
            q_vols = tv if (tv >= 2 and rng.random() < 0.7) else (rng.randint(1, max(1, tv)) if tv > 0 else 0)
            q_ch = 0
            q_ed = ""
            q_pub = ts["publisher"] if (ts["publisher"] and rng.random() < 0.3) else ""
            tiers = [0.25] * len(cands)
            labels = [1.0] + [0.0] * (len(cands) - 1)

        else:
            # Scenario D: Hard Out-Of-Distribution (OOD) / Unmatched negative group!
            # No candidate is a true match (wrong author, wrong volume overflow, or unrelated prefix/short title)
            d0 = rng.randrange(n_subj)
            s0 = subjects[d0]
            k0 = subj_keys[d0][0] or subj_keys[d0][1]
            if not k0:
                continue
            ood_kind = rng.random()
            if ood_kind < 0.45:
                # Same/similar title, WRONG author (classic false positive trap!)
                q_keys = [k0]
                wrong_s = subjects[rng.randrange(n_subj)]
                q_authors = [norm_key_py(a) for a in wrong_s["authors"][:1] if len(norm_key_py(a)) >= 2]
                if not q_authors or any(a in subj_keys[d0][3] for a in q_authors):
                    q_authors = ["不知名作者甲"]
                q_vols = (s0["total_volumes"] + rng.randint(5, 20)) if (s0["status"] == "ENDED" and s0["total_volumes"] > 0) else 0
            elif ood_kind < 0.75:
                # Partial noisy overlap with unrelated OOD title
                q_keys = [k0[: max(2, len(k0) // 2)] + rng.choice(["物语外传", "异闻录", "新编", "同人志"])]
                q_authors = ["圈外画师乙"] if rng.random() < 0.5 else []
                q_vols = rng.randint(1, 10) if rng.random() < 0.4 else 0
            else:
                # Ended short work vs huge local volume count (capacity overflow!)
                q_keys = [k0]
                q_authors = []
                if s0["status"] == "ENDED" and s0["total_volumes"] > 0:
                    q_vols = s0["total_volumes"] + max(4, int(s0["total_volumes"] * 0.8))
                else:
                    q_keys = [k0 + "完全无关副标题篇"]
                    q_vols = 0
            q_novel = 0.0
            q_oneshot = False
            q_ch = 0
            q_ed = ""
            q_pub = ""
            cands = [d0]
            tiers = [0.75 if ood_kind >= 0.45 else 1.0]
            p3 = k0[:3]
            pool = by_prefix3.get(p3, [])
            for d in rng.sample(pool, min(3, len(pool))):
                if d not in cands:
                    cands.append(d)
                    tiers.append(0.5)
            labels = [0.0] * len(cands)

        # Compute per-candidate features + groupwise context (F28, F29, F30)
        group_feats = []
        raw_scores = []
        exacts = []
        rqs = []
        for ci, tr in zip(cands, tiers):
            fv, rb, ex = make_cand_raw_feats(
                q_keys, q_authors, q_pub, q_ed, q_novel, q_oneshot, q_vols, q_ch, ci, tr
            )
            group_feats.append(fv)
            raw_scores.append(rb)
            exacts.append(ex)
            rqs.append(float(fv[27]))

        exact_cnt = sum(1 for e in exacts if e)
        exact_cnt_norm = min(1.0, math.log1p(exact_cnt) / math.log1p(10.0))

        for i in range(len(cands)):
            if pos >= total_samples:
                break
            other_raw = max((raw_scores[j] for j in range(len(cands)) if j != i), default=0.0)
            other_rq = max((rqs[j] for j in range(len(cands)) if j != i and exacts[j]), default=0.0)
            fv = group_feats[i]
            fv[28] = exact_cnt_norm
            fv[29] = max(-1.0, min(1.0, raw_scores[i] - other_raw))
            fv[30] = max(-1.0, min(1.0, rqs[i] - other_rq))
            X[pos] = fv
            y[pos] = labels[i]
            gids[pos] = gid
            pos += 1

    print(
        f"[head_b] Generated {pos} samples ({gid} groups, pos_rate={y.mean():.3f}) in {time.time() - t0:.1f}s",
        flush=True,
    )
    return X, y, gids


class CalibratedPairwiseMLP(nn.Module):
    def __init__(self):
        super().__init__()
        self.l1 = nn.Linear(HEAD_B_DIM, HEAD_B_H1)
        self.l2 = nn.Linear(HEAD_B_H1, HEAD_B_H2)
        self.l3 = nn.Linear(HEAD_B_H2, 1)

    def forward(self, x: torch.Tensor) -> torch.Tensor:
        h = F.silu(self.l1(x))
        h = F.silu(self.l2(h))
        return self.l3(h).squeeze(-1)


def fit_platt_temperature(logits: np.ndarray, labels: np.ndarray) -> float:
    """Grid + Newton search for optimal temperature T > 0 minimizing validation BCE."""
    logits_t = torch.from_numpy(logits.astype(np.float64))
    labels_t = torch.from_numpy(labels.astype(np.float64))
    best_t = 1.0
    best_loss = float("inf")
    for t_cand in np.geomspace(0.25, 4.0, 120):
        loss = F.binary_cross_entropy_with_logits(logits_t / t_cand, labels_t).item()
        if loss < best_loss:
            best_loss = loss
            best_t = float(t_cand)
    # Fine grid around best_t
    for t_cand in np.linspace(max(0.15, best_t * 0.8), best_t * 1.25, 80):
        loss = F.binary_cross_entropy_with_logits(logits_t / t_cand, labels_t).item()
        if loss < best_loss:
            best_loss = loss
            best_t = float(t_cand)
    return best_t


def compute_ece(probs: np.ndarray, labels: np.ndarray, n_bins: int = 15) -> float:
    bins = np.linspace(0.0, 1.0, n_bins + 1)
    ece = 0.0
    n = len(labels)
    for i in range(n_bins):
        lo, hi = bins[i], bins[i + 1]
        mask = (probs >= lo) & (probs <= hi if i == n_bins - 1 else probs < hi)
        cnt = int(mask.sum())
        if cnt > 0:
            acc = float(labels[mask].mean())
            conf = float(probs[mask].mean())
            ece += (cnt / float(n)) * abs(acc - conf)
    return ece


def compute_roc_auc(scores: np.ndarray, labels: np.ndarray) -> float:
    order = np.argsort(scores)
    y_sorted = labels[order]
    n_pos = float((y_sorted > 0.5).sum())
    n_neg = float(len(y_sorted) - n_pos)
    if n_pos == 0 or n_neg == 0:
        return 0.5
    ranks = np.arange(1, len(y_sorted) + 1, dtype=np.float64)
    pos_rank_sum = float(ranks[y_sorted > 0.5].sum())
    return (pos_rank_sum - n_pos * (n_pos + 1.0) / 2.0) / (n_pos * n_neg)


# ============================================================================
# MASM v1 Binary Serialization & Exact Pure-NumPy Verification Engine
# ============================================================================


def export_masm_v1(
    path: Path,
    vocab_runes: List[int],
    head_a: FilenameMicroTCN,
    head_b: CalibratedPairwiseMLP,
    temperature: float,
) -> bytes:
    """Packs Head A (BN-folded, float16 weights, float32 biases & CRF) + Head B (float32) + CRC32."""
    buf = bytearray()

    # 64-byte Header
    buf += struct.pack(
        "<4sIIIIIIIIIIIIIIf",
        MASM_MAGIC,
        MASM_VERSION,
        head_a.channels,
        NUM_BLOCKS,
        KERNEL_SIZE,
        WINDOW_MAX,
        WINDOW_HEAD,
        WINDOW_TAIL,
        VOCAB_SIZE,
        HASH_BUCKETS,
        D_CHAR,
        D_HASH,
        D_STRUCT,
        NUM_TAGS,
        HEAD_B_DIM,
        float(temperature),
    )
    assert len(buf) == 64

    # Dilations & Vocab
    buf += struct.pack(f"<{NUM_BLOCKS}I", *DILATIONS)
    assert len(vocab_runes) == VOCAB_SIZE
    buf += struct.pack(f"<{VOCAB_SIZE}I", *vocab_runes)

    def write_f16(arr: np.ndarray):
        buf.extend(np.ascontiguousarray(arr, dtype=np.float16).tobytes())

    def write_f32(arr: np.ndarray):
        buf.extend(np.ascontiguousarray(arr, dtype=np.float32).tobytes())

    # Head A Embeddings
    write_f16(head_a.emb_char.weight.detach().cpu().numpy())
    write_f16(head_a.emb_uni.weight.detach().cpu().numpy())
    write_f16(head_a.emb_bi.weight.detach().cpu().numpy())

    # Head A Stem (BN folded) -> [C, D_IN]
    sw, sb = fold_conv_bn(head_a.stem, head_a.stem_bn)
    write_f16(sw.reshape(head_a.channels, D_IN))
    write_f32(sb)

    # Head A 5 TCN Blocks (BN folded)
    for blk in head_a.blocks:
        dw_w, dw_b = fold_conv_bn(blk.dw, blk.bn1)
        pw_w, pw_b = fold_conv_bn(blk.pw, blk.bn2)
        write_f16(dw_w.reshape(head_a.channels, KERNEL_SIZE))
        write_f32(dw_b)
        write_f16(pw_w.reshape(head_a.channels, head_a.channels))
        write_f32(pw_b)

    # Head A Classifier -> [NUM_TAGS, C]
    cw = head_a.cls.weight.detach().cpu().numpy().reshape(NUM_TAGS, head_a.channels)
    cb = head_a.cls.bias.detach().cpu().numpy()
    write_f16(cw)
    write_f32(cb)

    # Head A CRF
    write_f32(head_a.crf.start_trans.detach().cpu().numpy())
    write_f32(head_a.crf.end_trans.detach().cpu().numpy())
    write_f32(head_a.crf.trans.detach().cpu().numpy())

    # Head B (full float32)
    write_f32(head_b.l1.weight.detach().cpu().numpy())
    write_f32(head_b.l1.bias.detach().cpu().numpy())
    write_f32(head_b.l2.weight.detach().cpu().numpy())
    write_f32(head_b.l2.bias.detach().cpu().numpy())
    write_f32(head_b.l3.weight.detach().cpu().numpy())
    write_f32(head_b.l3.bias.detach().cpu().numpy())

    # CRC32 trailer
    crc = zlib.crc32(buf) & 0xFFFFFFFF
    buf += struct.pack("<I", crc)

    path.parent.mkdir(parents=True, exist_ok=True)
    with open(path, "wb") as f:
        f.write(buf)
    print(f"[export] Wrote MASM v1 model to {path} ({len(buf):,} bytes, CRC32=0x{crc:08x})", flush=True)
    return bytes(buf)


def load_masm_v1_numpy(blob: bytes) -> Dict[str, Any]:
    """Reference pure-NumPy MASM v1 loader + forward pass (mirrors Go 1-to-1)."""
    if len(blob) < 68 or blob[:4] != MASM_MAGIC:
        raise ValueError("invalid MASM magic")
    expected_crc = struct.unpack_from("<I", blob, len(blob) - 4)[0]
    actual_crc = zlib.crc32(blob[:-4]) & 0xFFFFFFFF
    if actual_crc != expected_crc:
        raise ValueError(f"CRC mismatch: {actual_crc:#x} != {expected_crc:#x}")

    hdr = struct.unpack_from("<4sIIIIIIIIIIIIIIf", blob, 0)
    (
        _, ver, channels, num_blocks, ksize, win_max, win_head, win_tail,
        vsize, hbuckets, d_char, d_hash, d_struct, n_tags, hb_dim, temp,
    ) = hdr
    assert ver == MASM_VERSION
    off = 64
    dilations = list(struct.unpack_from(f"<{num_blocks}I", blob, off))
    off += 4 * num_blocks
    vocab = list(struct.unpack_from(f"<{vsize}I", blob, off))
    off += 4 * vsize
    vocab_map = {cp: i for i, cp in enumerate(vocab) if cp != 0}

    def read_f16(shape: Tuple[int, ...]) -> np.ndarray:
        nonlocal off
        n = int(np.prod(shape))
        arr = np.frombuffer(blob, dtype=np.float16, count=n, offset=off).astype(np.float32).reshape(shape)
        off += n * 2
        return arr

    def read_f32(shape: Tuple[int, ...]) -> np.ndarray:
        nonlocal off
        n = int(np.prod(shape))
        arr = np.frombuffer(blob, dtype=np.float32, count=n, offset=off).copy().reshape(shape)
        off += n * 4
        return arr

    d_in = d_char + d_hash + d_struct
    m: Dict[str, Any] = {
        "channels": channels,
        "dilations": dilations,
        "ksize": ksize,
        "vocab": vocab,
        "vocab_map": vocab_map,
        "temp": temp,
        "e_char": read_f16((vsize, d_char)),
        "e_uni": read_f16((hbuckets, d_hash)),
        "e_bi": read_f16((hbuckets, d_hash)),
        "stem_w": read_f16((channels, d_in)),
        "stem_b": read_f32((channels,)),
        "blocks": [],
    }
    for _ in range(num_blocks):
        m["blocks"].append(
            {
                "dw_w": read_f16((channels, ksize)),
                "dw_b": read_f32((channels,)),
                "pw_w": read_f16((channels, channels)),
                "pw_b": read_f32((channels,)),
            }
        )
    m["cls_w"] = read_f16((n_tags, channels))
    m["cls_b"] = read_f32((n_tags,))
    m["crf_start"] = read_f32((n_tags,))
    m["crf_end"] = read_f32((n_tags,))
    m["crf_trans"] = read_f32((n_tags, n_tags))
    m["hb_l1_w"] = read_f32((HEAD_B_H1, hb_dim))
    m["hb_l1_b"] = read_f32((HEAD_B_H1,))
    m["hb_l2_w"] = read_f32((HEAD_B_H2, HEAD_B_H1))
    m["hb_l2_b"] = read_f32((HEAD_B_H2,))
    m["hb_l3_w"] = read_f32((1, HEAD_B_H2))
    m["hb_l3_b"] = read_f32((1,))
    assert off == len(blob) - 4, f"trailing bytes: off={off} vs {len(blob)-4}"
    return m


def silu_np(x: np.ndarray) -> np.ndarray:
    return x / (1.0 + np.exp(-x))


def infer_head_a_np(m: Dict[str, Any], text: str) -> Tuple[np.ndarray, List[int]]:
    char_ids, uni_ids, bi_l_ids, bi_r_ids, struct_f = extract_head_a_features(text, m["vocab_map"])
    L = len(char_ids)
    e_c = m["e_char"][char_ids]
    e_h = m["e_uni"][uni_ids] + 0.5 * (m["e_bi"][bi_l_ids] + m["e_bi"][bi_r_ids])
    x = np.concatenate([e_c, e_h, struct_f], axis=-1).astype(np.float32)  # [L, 48]
    # Stem: [L, C]
    x = silu_np(x @ m["stem_w"].T + m["stem_b"])
    ksize = m["ksize"]
    half = ksize // 2
    for blk, dil in zip(m["blocks"], m["dilations"]):
        # Depthwise 1D conv
        dw_out = np.broadcast_to(blk["dw_b"], (L, m["channels"])).copy()
        for k in range(ksize):
            shift = (k - half) * dil
            if shift == 0:
                dw_out += x * blk["dw_w"][:, k]
            elif shift > 0:
                if shift < L:
                    dw_out[: L - shift] += x[shift:] * blk["dw_w"][:, k]
            else:
                s = -shift
                if s < L:
                    dw_out[s:] += x[: L - s] * blk["dw_w"][:, k]
        h = silu_np(dw_out)
        pw_out = h @ blk["pw_w"].T + blk["pw_b"]
        x = silu_np(x + pw_out)
    emissions = (x @ m["cls_w"].T + m["cls_b"]).astype(np.float32)
    path = viterbi_decode_np(emissions, m["crf_start"], m["crf_end"], m["crf_trans"])
    return emissions, path


def infer_head_b_np(m: Dict[str, Any], feat: np.ndarray) -> Tuple[float, float]:
    h = silu_np(feat @ m["hb_l1_w"].T + m["hb_l1_b"])
    h = silu_np(h @ m["hb_l2_w"].T + m["hb_l2_b"])
    logit = float((h @ m["hb_l3_w"].T + m["hb_l3_b"])[0])
    prob = 1.0 / (1.0 + math.exp(-max(-40.0, min(40.0, logit / m["temp"]))))
    return logit, prob


# ============================================================================
# Training Loops
# ============================================================================


def build_domain_vocab(synth: BioSynthesizer, seed: int) -> List[int]:
    """Builds 512-slot domain character vocabulary (slot 0=UNK, slot 1=SEP)."""
    rng = random.Random(seed)
    cnt: collections.Counter[int] = collections.Counter()
    # Always include printable ASCII + key domain brackets/separators/CJK keywords
    must_have = (
        "[]【】［］()（）《》「」『』{}-–—_/／|｜·・×✕、,，:：~～+&;；.!? "
        "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz"
        "第卷册冊话話集部篇期巻全完未连载中上下前后番外传特典短篇"
        "完全爱藏愛蔵新装再编文库豪华典珍究终宽开合订彩数码电子"
        "汉化翻译翻訳扫图自购重嵌无修去码简体繁中港台日美英原版"
        "社组屋阁团原作画漫画脚本著出版社角川东立尖端青文集英讲谈小学白泉芳文"
    )
    for ch in must_have:
        cnt[ord(ch)] += 1_000_000
    for _ in range(40_000):
        s, _ = synth.sample(rng)
        for ch in s:
            if ch != SEP_CHAR:
                cnt[ord(ch)] += 1
    vocab = [0, ord(SEP_CHAR)]
    for cp, _ in cnt.most_common(VOCAB_SIZE * 2):
        if cp == 0 or cp == ord(SEP_CHAR):
            continue
        vocab.append(cp)
        if len(vocab) >= VOCAB_SIZE:
            break
    while len(vocab) < VOCAB_SIZE:
        vocab.append(0)
    return vocab


def make_bio_batch(
    synth: BioSynthesizer,
    vocab_map: Dict[int, int],
    rng: random.Random,
    batch_size: int,
) -> Tuple[torch.Tensor, torch.Tensor, torch.Tensor, torch.Tensor, torch.Tensor, torch.Tensor, torch.Tensor]:
    seqs = [synth.sample(rng) for _ in range(batch_size)]
    max_l = max(len(s) for s, _ in seqs)
    c_ids = np.zeros((batch_size, max_l), dtype=np.int64)
    u_ids = np.zeros((batch_size, max_l), dtype=np.int64)
    bl_ids = np.zeros((batch_size, max_l), dtype=np.int64)
    br_ids = np.zeros((batch_size, max_l), dtype=np.int64)
    sf = np.zeros((batch_size, max_l, D_STRUCT), dtype=np.float32)
    y = np.zeros((batch_size, max_l), dtype=np.int64)
    mask = np.zeros((batch_size, max_l), dtype=np.bool_)

    for i, (text, tags) in enumerate(seqs):
        ci, ui, bli, bri, st = extract_head_a_features(text, vocab_map)
        L = len(text)
        c_ids[i, :L] = ci
        u_ids[i, :L] = ui
        bl_ids[i, :L] = bli
        br_ids[i, :L] = bri
        sf[i, :L] = st
        y[i, :L] = tags
        mask[i, :L] = True

    return (
        torch.from_numpy(c_ids),
        torch.from_numpy(u_ids),
        torch.from_numpy(bl_ids),
        torch.from_numpy(br_ids),
        torch.from_numpy(sf),
        torch.from_numpy(y),
        torch.from_numpy(mask),
    )


class BioIterableDataset(torch.utils.data.IterableDataset):
    def __init__(self, synth: BioSynthesizer, vocab_map: Dict[int, int], total_batches: int, batch_size: int, seed: int):
        super().__init__()
        self.synth = synth
        self.vocab_map = vocab_map
        self.total_batches = total_batches
        self.batch_size = batch_size
        self.seed = seed

    def __iter__(self):
        info = torch.utils.data.get_worker_info()
        if info is None:
            wid, n_w = 0, 1
        else:
            wid, n_w = info.id, info.num_workers
        rng = random.Random(self.seed + wid * 10007)
        per_worker = (self.total_batches + n_w - 1) // n_w
        for b in range(per_worker):
            if wid + b * n_w >= self.total_batches:
                break
            yield make_bio_batch(self.synth, self.vocab_map, rng, self.batch_size)


def evaluate_head_a(
    model: FilenameMicroTCN,
    synth: BioSynthesizer,
    vocab_map: Dict[int, int],
    device: torch.device,
    n_samples: int = 2000,
    seed: int = 99991,
) -> Dict[str, float]:
    model.eval()
    rng = random.Random(seed)
    correct_tok = 0
    total_tok = 0
    title_exact = 0
    title_total = 0
    author_exact = 0
    author_total = 0

    def extract_span_set(text: str, tags: Sequence[int], b_tag: int, i_tag: int) -> set:
        spans = set()
        i = 0
        n = len(tags)
        while i < n:
            if tags[i] == b_tag:
                j = i + 1
                while j < n and tags[j] == i_tag:
                    j += 1
                spans.add(text[i:j].strip())
                i = j
            else:
                i += 1
        return spans

    with torch.no_grad():
        for _ in range(n_samples):
            text, gold = synth.sample(rng)
            ci, ui, bli, bri, st = extract_head_a_features(text, vocab_map)
            em = model.forward_emissions(
                torch.from_numpy(ci).unsqueeze(0).to(device),
                torch.from_numpy(ui).unsqueeze(0).to(device),
                torch.from_numpy(bli).unsqueeze(0).to(device),
                torch.from_numpy(bri).unsqueeze(0).to(device),
                torch.from_numpy(st).unsqueeze(0).to(device),
            )[0].cpu().numpy()
            pred = model.crf.viterbi_decode(em)
            for p, g in zip(pred, gold):
                total_tok += 1
                if p == g:
                    correct_tok += 1
            g_t = extract_span_set(text, gold, TAG_B_TITLE, TAG_I_TITLE)
            p_t = extract_span_set(text, pred, TAG_B_TITLE, TAG_I_TITLE)
            if g_t:
                title_total += 1
                if g_t == p_t:
                    title_exact += 1
            g_a = extract_span_set(text, gold, TAG_B_AUTHOR, TAG_I_AUTHOR)
            p_a = extract_span_set(text, pred, TAG_B_AUTHOR, TAG_I_AUTHOR)
            if g_a:
                author_total += 1
                if g_a == p_a:
                    author_exact += 1

    model.train()
    return {
        "token_acc": correct_tok / float(max(1, total_tok)),
        "title_exact": title_exact / float(max(1, title_total)),
        "author_exact": author_exact / float(max(1, author_total)),
    }


def train_head_a(
    channels: int,
    synth: BioSynthesizer,
    vocab_map: Dict[int, int],
    n_samples: int,
    batch_size: int,
    device: torch.device,
    seed: int,
    num_workers: int,
) -> Tuple[FilenameMicroTCN, Dict[str, float]]:
    t0 = time.time()
    torch.manual_seed(seed)
    model = FilenameMicroTCN(channels=channels).to(device)
    total_batches = max(1, n_samples // batch_size)
    ds = BioIterableDataset(synth, vocab_map, total_batches, batch_size, seed=seed + 100)
    loader = torch.utils.data.DataLoader(
        ds, batch_size=None, num_workers=num_workers, prefetch_factor=4 if num_workers > 0 else None
    )

    opt = torch.optim.AdamW(model.parameters(), lr=1.5e-3, weight_decay=1e-4)
    sched = torch.optim.lr_scheduler.OneCycleLR(
        opt, max_lr=2.5e-3, total_steps=total_batches, pct_start=0.05, anneal_strategy="cos"
    )

    model.train()
    running_loss = 0.0
    running_steps = 0
    best_window_loss = float("inf")
    best_state = None
    log_every = max(1, total_batches // 20)
    print(
        f"[head_a] Training C={channels} (fp32, per-token CRF) for {n_samples:,} samples ({total_batches:,} batches of {batch_size}) on {device}...",
        flush=True,
    )
    for step, batch in enumerate(loader, 1):
        ci, ui, bli, bri, sf, y, mask = [t.to(device, non_blocking=True) for t in batch]
        opt.zero_grad(set_to_none=True)
        em = model.forward_emissions(ci, ui, bli, bri, sf)
        loss = model.crf.neg_log_likelihood(em, y, mask)
        if not torch.isfinite(loss):
            print(f"[head_a C={channels}] WARN: non-finite loss at step {step}, skipping", flush=True)
            continue
        loss.backward()
        torch.nn.utils.clip_grad_norm_(model.parameters(), 1.0)
        opt.step()
        sched.step()
        running_loss += float(loss.item())
        running_steps += 1
        if step % log_every == 0 or step == total_batches:
            elapsed = time.time() - t0
            sps = (step * batch_size) / max(1e-3, elapsed)
            avg_loss = running_loss / max(1, running_steps)
            print(
                f"[head_a C={channels}] step {step}/{total_batches} "
                f"loss={avg_loss:.5f} "
                f"rate={sps:,.0f} samp/s elapsed={elapsed:.1f}s",
                flush=True,
            )
            if math.isfinite(avg_loss) and avg_loss < best_window_loss:
                best_window_loss = avg_loss
                best_state = {k: v.detach().cpu().clone() for k, v in model.state_dict().items()}
            running_loss = 0.0
            running_steps = 0

    if best_state is not None:
        model.load_state_dict(best_state)
        print(f"[head_a C={channels}] Restored best checkpoint (window_loss={best_window_loss:.5f})", flush=True)

    metrics = evaluate_head_a(model, synth, vocab_map, device, n_samples=2000)
    metrics["train_seconds"] = round(time.time() - t0, 2)
    print(f"[head_a C={channels}] Val metrics: {metrics}", flush=True)
    return model, metrics


def train_head_b(
    subjects: List[Dict[str, Any]],
    n_samples: int,
    device: torch.device,
    seed: int,
) -> Tuple[CalibratedPairwiseMLP, float, Dict[str, float]]:
    t0 = time.time()
    X, y, gids = build_head_b_dataset(subjects, n_samples, seed=seed + 500)

    # Split 90% train / 10% val by group id
    max_gid = int(gids.max())
    val_cutoff = int(max_gid * 0.90)
    tr_mask = gids <= val_cutoff
    va_mask = ~tr_mask

    X_tr = torch.from_numpy(X[tr_mask]).to(device)
    y_tr = torch.from_numpy(y[tr_mask]).to(device)
    X_va = torch.from_numpy(X[va_mask]).to(device)
    y_va_np = y[va_mask]

    torch.manual_seed(seed + 777)
    model = CalibratedPairwiseMLP().to(device)
    opt = torch.optim.AdamW(model.parameters(), lr=3e-3, weight_decay=1e-4)
    epochs = 14
    bs = 4096
    n_tr = X_tr.shape[0]
    steps_per_ep = (n_tr + bs - 1) // bs
    sched = torch.optim.lr_scheduler.CosineAnnealingLR(opt, T_max=epochs * steps_per_ep)

    print(f"[head_b] Training MLP (32->64->32->1) on {n_tr:,} train / {va_mask.sum():,} val...", flush=True)
    for ep in range(1, epochs + 1):
        model.train()
        perm = torch.randperm(n_tr, device=device)
        ep_loss = 0.0
        for s in range(0, n_tr, bs):
            idx = perm[s : s + bs]
            xb, yb = X_tr[idx], y_tr[idx]
            opt.zero_grad(set_to_none=True)
            logits = model(xb)
            loss = F.binary_cross_entropy_with_logits(logits, yb)
            loss.backward()
            torch.nn.utils.clip_grad_norm_(model.parameters(), 2.0)
            opt.step()
            sched.step()
            ep_loss += float(loss.item()) * len(idx)
        if ep in (1, 5, 10, epochs):
            print(f"[head_b] epoch {ep}/{epochs} train_bce={ep_loss / n_tr:.5f}", flush=True)

    model.eval()
    with torch.no_grad():
        val_logits = model(X_va).cpu().numpy()
    raw_probs = 1.0 / (1.0 + np.exp(-np.clip(val_logits, -40, 40)))
    raw_ece = compute_ece(raw_probs, y_va_np)
    temp = fit_platt_temperature(val_logits, y_va_np)
    cal_probs = 1.0 / (1.0 + np.exp(-np.clip(val_logits / temp, -40, 40)))
    cal_ece = compute_ece(cal_probs, y_va_np)
    auc = compute_roc_auc(cal_probs, y_va_np)
    acc = float(((cal_probs >= 0.5) == (y_va_np > 0.5)).mean())
    metrics = {
        "val_auc": round(auc, 5),
        "val_acc": round(acc, 5),
        "val_ece_raw": round(raw_ece, 5),
        "val_ece_cal": round(cal_ece, 5),
        "temperature": round(temp, 5),
        "train_seconds": round(time.time() - t0, 2),
    }
    print(f"[head_b] Val metrics: {metrics}", flush=True)
    return model, temp, metrics


# ============================================================================
# Cross-Language Golden Fixture Generator (20 Filenames + 10 Head B Vectors)
# ============================================================================

GOLDEN_FILENAMES = [
    "[灌篮高手][井上雄彦][东立][01-31完][Vol.moe]",
    "[尾田荣一郎][海贼王][东立][01-108未][bili]",
    "[死亡笔记][大场鸫×小畑健][东立][01-12完][DL版]",
    "[一拳超人][原作:ONE 作画:村田雄介][东立][01-29未]",
    "[电锯人][藤本树][完全版][01-11完][Zero无水印]",
    "[中国翻訳] (C103) [CircleA (AuthorB)] 星空下的约定 (Original) [DL版]",
    "[恶之华][押见修造][东立][01-11完]",
    "[某作品标题][某漫画家][恶之华]",
    "[乱马1/2][高桥留美子][青文][01-38完]",
    "[SPY×FAMILY][远藤达哉][东立][01-13未]",
    "005. 孤独摇滚 Vol.01-06 [滨路晶]",
    "Comic快楽天 2024年05月号 [中国翻訳][DL版]",
    "【进击的巨人】【谏山创】【全34卷】【台版】",
    "[手冢治虫] 火之鸟 (火の鳥) 爱藏版 01-12完 [自购]",
    "86 -不存在的战区- [安里朝都] [轻小说]",
    "[汉化组A] (COMITIA145) [社团X (画师Y)] 夏日物语 | Summer Story (Fate Grand Order) [中文][無修正]",
    "剑风传奇 / 烙印战士 - 三浦建太郎 [完全版]",
    "2.5次元的诱惑 [桥本悠] Vol.01-18",
    "[AAA][BBB] " + "超长同人志副标题测试文字" * 16 + " (Original) [中国翻訳][DL版][01-14完]",
    "BareTitleOnly",
]


def build_golden_fixture(blob: bytes) -> Dict[str, Any]:
    m = load_masm_v1_numpy(blob)
    fnv_vectors = [
        {"input": s, "fnv1a32": fnv1a_32(s.encode("utf-8"))}
        for s in ["", "a", "[", "完", "灌篮高手", "a\x00b", "灌\x00篮", "\x01\x00["]
    ]
    head_a_cases = []
    for text in GOLDEN_FILENAMES:
        emissions, path = infer_head_a_np(m, text)
        # Keep first 4 and last 4 position emission logits (rounded to 6 decimals) + full Viterbi path
        win, _ = apply_head_tail_window(text)
        sample_idx = sorted(set([0, min(1, len(win) - 1), len(win) // 2, len(win) - 1]))
        head_a_cases.append(
            {
                "input": text,
                "window_len": len(win),
                "viterbi_tags": path,
                "sample_logits": {
                    str(i): [round(float(v), 6) for v in emissions[i].tolist()]
                    for i in sample_idx
                },
            }
        )

    rng = np.random.RandomState(20260450)
    head_b_cases = []
    for i in range(10):
        if i == 0:
            vec = np.zeros(HEAD_B_DIM, dtype=np.float32)
            vec[0] = 0.88; vec[1] = 1.0; vec[4] = 1.0; vec[5] = 1.0; vec[6] = 1.0
            vec[7] = 1.0; vec[8] = 0.5; vec[9] = 1.0; vec[10] = 1.0; vec[11] = 1.0
            vec[12] = 1.0; vec[13] = 1.0; vec[14] = 1.0; vec[18] = 1.0; vec[19] = 1.0
            vec[22] = 1.0; vec[23] = 1.0; vec[26] = 0.85; vec[27] = 0.7; vec[29] = 0.4; vec[31] = 1.0
        elif i == 1:
            vec = np.zeros(HEAD_B_DIM, dtype=np.float32)
            vec[0] = 0.88; vec[1] = 1.0; vec[9] = 1.0; vec[10] = 1.0; vec[14] = 1.0
            vec[22] = 1.0; vec[24] = 0.9; vec[28] = 0.6; vec[29] = -0.3; vec[31] = 1.0
        else:
            vec = np.round(rng.uniform(-0.5, 1.0, size=(HEAD_B_DIM,)), 4).astype(np.float32)
        logit, prob = infer_head_b_np(m, vec)
        head_b_cases.append(
            {
                "features": [round(float(x), 6) for x in vec.tolist()],
                "logit": round(logit, 6),
                "prob": round(prob, 6),
            }
        )
    return {
        "masm_version": MASM_VERSION,
        "channels": m["channels"],
        "temperature": round(float(m["temp"]), 6),
        "fnv1a_vectors": fnv_vectors,
        "head_a_cases": head_a_cases,
        "head_b_cases": head_b_cases,
    }


def main():
    parser = argparse.ArgumentParser(description="Train MangaAlpha v4.5.0 ScrapeMicroEngine")
    parser.add_argument("--channels", type=int, default=64, choices=[64, 96])
    parser.add_argument("--bio-samples", type=int, default=3_000_000)
    parser.add_argument("--pair-samples", type=int, default=2_000_000)
    parser.add_argument("--batch-size", type=int, default=512)
    parser.add_argument("--num-workers", type=int, default=6)
    parser.add_argument("--seed", type=int, default=450)
    parser.add_argument("--mold", type=str, default="")
    parser.add_argument("--cache-dir", type=str, default="/content/cache")
    parser.add_argument("--out-dir", type=str, default="/content/out")
    args = parser.parse_args()

    t_all = time.time()
    device = torch.device("cuda" if torch.cuda.is_available() else "cpu")
    print(
        f"=== MangaAlpha v4.5.0 ScrapeMicroEngine Trainer ===\n"
        f"Device: {device} ({torch.cuda.get_device_name(0) if device.type == 'cuda' else 'CPU'})\n"
        f"Channels: {args.channels}, BIO samples: {args.bio_samples:,}, Pair samples: {args.pair_samples:,}",
        flush=True,
    )

    mold = None
    if args.mold and os.path.exists(args.mold):
        with open(args.mold, "r", encoding="utf-8") as f:
            mold = json.load(f)
        print(f"[mold] Loaded anonymized mold from {args.mold}", flush=True)

    corpora = load_public_corpora(Path(args.cache_dir))
    synth = BioSynthesizer(corpora, mold)

    vocab_runes = build_domain_vocab(synth, seed=args.seed)
    vocab_map = {cp: i for i, cp in enumerate(vocab_runes) if cp != 0}

    n_workers = min(args.num_workers, max(2, os.cpu_count() or 2))
    head_a, metrics_a = train_head_a(
        channels=args.channels,
        synth=synth,
        vocab_map=vocab_map,
        n_samples=args.bio_samples,
        batch_size=args.batch_size,
        device=device,
        seed=args.seed,
        num_workers=n_workers,
    )

    head_b, temperature, metrics_b = train_head_b(
        subjects=corpora["subjects"],
        n_samples=args.pair_samples,
        device=device,
        seed=args.seed,
    )

    out_dir = Path(args.out_dir)
    out_dir.mkdir(parents=True, exist_ok=True)
    masm_path = out_dir / f"scrape_micro_c{args.channels}.masm"
    blob = export_masm_v1(masm_path, vocab_runes, head_a, head_b, temperature)

    golden = build_golden_fixture(blob)
    golden_path = out_dir / f"golden_c{args.channels}.json"
    with open(golden_path, "w", encoding="utf-8") as f:
        json.dump(golden, f, ensure_ascii=False, indent=2)

    summary = {
        "channels": args.channels,
        "bio_samples": args.bio_samples,
        "pair_samples": args.pair_samples,
        "masm_bytes": len(blob),
        "head_a": metrics_a,
        "head_b": metrics_b,
        "total_seconds": round(time.time() - t_all, 2),
    }
    metrics_path = out_dir / f"metrics_c{args.channels}.json"
    with open(metrics_path, "w", encoding="utf-8") as f:
        json.dump(summary, f, ensure_ascii=False, indent=2)
    print(f"=== DONE C={args.channels} in {summary['total_seconds']}s ===\n{json.dumps(summary, indent=2)}", flush=True)


if __name__ == "__main__":
    main()
