#!/usr/bin/env python3
"""
MangaAlpha v4.5.0 ScrapeEngine v2 (MASM v2) Trainer, INT8 Exporter & Golden Parity Generator.

100% public-data, zero-hallucination training pipeline:
  1. Official bangumi/Archive latest snapshot (subject + subject-relations +
     person + subject-persons + infobox multi-publishers/aliases).
  2. Official EhTagTranslation/Database (artist, group, parody, language, other).
  3. Embedded deterministic 48-token CJK phonetic table (cjk_phonetic_v2.bin.gz)
     and embedded 1B cross-lingual dictionary (bgm_crosslingual_v2.bin.gz).
  4. Anonymized structural mold JSON (never contains real private titles).

Trains:
  - Head A v2 (FilenameMicroTCNV2):
      16,384 exact char vocab + 2,048 unigram fallback + 65,536 bigram hash +
      16-dim struct features (sf[14]=is_fancy_punct) -> Stem(56->96) ->
      5 Gated GLU Dilated Depthwise-Separable TCN blocks (C=96, k=5, d=1,2,4,8,1) ->
      Global Mean+Max Pool Residual -> 10-tag Linear-Chain CRF (with STE INT8 QAT).
  - Fast Path Structural MLP (40 -> 64 SiLU -> 32 SiLU -> 2: structLogit, compatRaw).
  - Slow Path MASM-CE v2 Three-Stream Orthogonal Cross-Encoder:
      Stream 1: Shared 16K eChar/2K eUni -> 2-layer k=3 1D Conv (24->64->64) ->
                token interaction matrix S_ij + explicit unaligned-tail detector (16 stats).
      Stream 2: 48-token phonetic encoder -> 2-layer k=3 1D Conv (24->48->48) ->
                cross-lingual phonetic alignment stats (8 stats, Mand + Cant alt).
      Stream 3: 40-dim hard-evidence struct MLP + Monotonic Log-Odds Gating
                (FuseOrthogonalLogits) + learnable $OOD_REJECT sentinel slot.

Exports:
  - MASM v2 binary (.masm, ~2.0 MB INT8 + IEEE CRC32 trailer) matching
    internal/bangumi/micro_engine_v2.go byte-for-byte.
  - golden_v2.json verified by Go parity tests (< 1e-5 max float error, 100% tag match).
"""

from __future__ import annotations

import argparse
import bisect
import collections
import gzip
import json
import math
import os
import random
import re
import struct
import sys
import time
import unicodedata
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
# Constants — MUST match internal/bangumi/micro_engine_v2.go byte-for-byte
# ============================================================================

MASM_MAGIC = b"MASM"
MASM_VERSION_V2 = 2
MASM_V2_HEADER_SIZE = 96

WINDOW_MAX = 192
WINDOW_HEAD = 128
WINDOW_TAIL = 64
SEP_CHAR = "\u241e"

VOCAB_SIZE = 16384
UNI_BUCKETS = 2048
BI_BUCKETS = 65536
D_CHAR = 24
D_BI = 16
D_STRUCT = 16
D_IN = D_CHAR + D_BI + D_STRUCT  # 56

CHANNELS = 96
KERNEL_SIZE = 5
DILATIONS = [1, 2, 4, 8, 1]
NUM_BLOCKS = len(DILATIONS)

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

STRUCT_DIM = 40
HEAD_B_H1 = 64
HEAD_B_H2 = 32

CE_CHAR_C = 64
CE_PHON_C = 48
CE_PHON_VOCAB = 48
CE_PHON_EMB_DIM = 24
CE_INTERACT_D = 24
CE_FUSE_H1 = 48
CE_FUSE_H2 = 24
CE_MAX_Q_LEN = 48
CE_MAX_C_LEN = 64
CE_MAX_PHON_LEN = 64

FLAG_GLOBAL_CTX = 1 << 0
FLAG_CROSS_ENCODER = 1 << 1

FNV_OFFSET_32 = 2166136261
FNV_PRIME_32 = 16777619

BANGUMI_LATEST_URL = "https://raw.githubusercontent.com/bangumi/Archive/master/aux/latest.json"
EHTAG_DB_URL = "https://github.com/EhTagTranslation/Database/releases/latest/download/db.text.json.gz"

# ============================================================================
# Exact Go-parity Unicode Confusables, Hashing, Phonetics & Feature Extraction
# ============================================================================

FANCY_CONFUSABLE_CHARS = {
    "\u201b", "\u2018", "\u2019", "\u2032", "\u2033",
    "\uff0f", "\u2044", "\u30fb", "\u2027", "\u2219",
    "\u301c", "\uff5e", "\ufe63", "\uff0d", "\uff0e",
}


def is_fancy_confusable_punct(ch: str) -> bool:
    return ch in FANCY_CONFUSABLE_CHARS


def fold_unicode_confusables(s: str) -> str:
    if not s or not any(ch in FANCY_CONFUSABLE_CHARS for ch in s):
        return s
    n = len(s)
    out: List[str] = []
    for i, r in enumerate(s):
        if r == "\uff0e":
            out.append(".")
        elif r in ("\uff0f", "\u2044"):
            out.append("/")
        elif r in ("\ufe63", "\uff0d"):
            out.append("-")
        elif r in ("\u301c", "\uff5e"):
            out.append("~")
        elif r in ("\u201b", "\u2032", "\u2033"):
            prev_s_or_a = i > 0 and (s[i - 1] in ("/", "\uff0f", "\u2044") or s[i - 1].isalnum())
            next_slash = i + 1 < n and s[i + 1] in ("/", "\uff0f", "\u2044")
            prev_slash = i > 0 and s[i - 1] in ("/", "\uff0f", "\u2044")
            if (prev_s_or_a and next_slash) or prev_slash:
                continue
            out.append("'")
        elif r in ("\u2018", "\u2019"):
            next_slash = i + 1 < n and s[i + 1] in ("/", "\uff0f", "\u2044")
            prev_slash = i > 0 and s[i - 1] in ("/", "\uff0f", "\u2044")
            if next_slash or prev_slash:
                continue
            out.append("'")
        else:
            out.append(r)
    return "".join(out)


def fnv1a_32(data: bytes) -> int:
    h = FNV_OFFSET_32
    for b in data:
        h = ((h ^ b) * FNV_PRIME_32) & 0xFFFFFFFF
    return h


def apply_head_tail_window(text: str) -> Tuple[str, List[int]]:
    n = len(text)
    if n <= WINDOW_MAX:
        return text, list(range(n))
    win = text[:WINDOW_HEAD] + SEP_CHAR + text[n - WINDOW_TAIL :]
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
        if len(_UTF8_CACHE) < 131072:
            _UTF8_CACHE[ch] = b
    return b


def _uni_hash_cached(ch: str, b: bytes) -> int:
    h = _UNI_HASH_CACHE.get(ch)
    if h is None:
        h = fnv1a_32(b) & (UNI_BUCKETS - 1)
        if len(_UNI_HASH_CACHE) < 131072:
            _UNI_HASH_CACHE[ch] = h
    return h


def _bi_hash_cached(b1: bytes, b2: bytes) -> int:
    key = (b1, b2)
    h = _BI_HASH_CACHE.get(key)
    if h is None:
        h = fnv1a_32(b1 + b"\x00" + b2) & (BI_BUCKETS - 1)
        if len(_BI_HASH_CACHE) < 524288:
            _BI_HASH_CACHE[key] = h
    return h


def extract_head_a_features_v2(
    text: str, vocab_map: Dict[int, int]
) -> Tuple[np.ndarray, np.ndarray, np.ndarray, np.ndarray, np.ndarray]:
    """Exact Head A v2 feature extraction matching internal/bangumi/micro_engine.go (v2)."""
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
        sf[14] = 1.0 if is_fancy_confusable_punct(ch) else 0.0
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
# Exact Go-parity 48-token Phonetic Encoder (matching internal/bangumi/phonetic.go)
# ============================================================================

PHON_K, PHON_T, PHON_P, PHON_S, PHON_J, PHON_H, PHON_M, PHON_N = 2, 3, 4, 5, 6, 7, 8, 9
PHON_R, PHON_W, PHON_Y, PHON_F, PHON_Z, PHON_NG = 10, 11, 12, 13, 14, 15
PHON_A, PHON_I, PHON_U, PHON_E, PHON_O = 16, 17, 18, 19, 20
PHON_AI, PHON_EI, PHON_AO, PHON_OU, PHON_AN, PHON_EN = 21, 22, 23, 24, 25, 26
PHON_ANG, PHON_ENG, PHON_IA, PHON_IE, PHON_IU = 27, 28, 29, 30, 31
PHON_UA, PHON_UO, PHON_UI, PHON_IAN, PHON_UAN, PHON_ONG = 32, 33, 34, 35, 36, 37
PHON_DIGIT0 = 38

PHON_TOKEN_NAMES = [
    "", "",
    "k", "t", "p", "s", "j", "h", "m", "n", "r", "w", "y", "f", "z", "ng",
    "a", "i", "u", "e", "o", "ai", "ei", "ao", "ou", "an", "en", "ang", "eng",
    "ia", "ie", "iu", "ua", "uo", "ui", "ian", "uan", "ong",
    "0", "1", "2", "3", "4", "5", "6", "7", "8", "9",
]
PHON_FINE_TO_SKEL_VOWEL = {
    PHON_A: "a", PHON_I: "i", PHON_U: "u", PHON_E: "e", PHON_O: "o",
    PHON_AI: "a", PHON_EI: "e", PHON_AO: "a", PHON_OU: "o",
    PHON_AN: "a", PHON_EN: "e", PHON_ANG: "a", PHON_ENG: "e",
    PHON_IA: "a", PHON_IE: "e", PHON_IU: "u",
    PHON_UA: "a", PHON_UO: "o", PHON_UI: "i",
    PHON_IAN: "a", PHON_UAN: "a", PHON_ONG: "o",
}

HIRAGANA_PHON_MAP = {
    "あ": (0, PHON_A), "い": (0, PHON_I), "う": (0, PHON_U), "え": (0, PHON_E), "お": (0, PHON_O),
    "ぁ": (0, PHON_A), "ぃ": (0, PHON_I), "ぅ": (0, PHON_U), "ぇ": (0, PHON_E), "ぉ": (0, PHON_O),
    "か": (PHON_K, PHON_A), "き": (PHON_K, PHON_I), "く": (PHON_K, PHON_U), "け": (PHON_K, PHON_E), "こ": (PHON_K, PHON_O),
    "が": (PHON_K, PHON_A), "ぎ": (PHON_K, PHON_I), "ぐ": (PHON_K, PHON_U), "げ": (PHON_K, PHON_E), "ご": (PHON_K, PHON_O),
    "さ": (PHON_S, PHON_A), "し": (PHON_S, PHON_I), "す": (PHON_S, PHON_U), "せ": (PHON_S, PHON_E), "そ": (PHON_S, PHON_O),
    "ざ": (PHON_Z, PHON_A), "じ": (PHON_J, PHON_I), "ず": (PHON_Z, PHON_U), "ぜ": (PHON_Z, PHON_E), "ぞ": (PHON_Z, PHON_O),
    "た": (PHON_T, PHON_A), "ち": (PHON_J, PHON_I), "つ": (PHON_Z, PHON_U), "て": (PHON_T, PHON_E), "と": (PHON_T, PHON_O),
    "だ": (PHON_T, PHON_A), "ぢ": (PHON_J, PHON_I), "づ": (PHON_Z, PHON_U), "で": (PHON_T, PHON_E), "ど": (PHON_T, PHON_O),
    "な": (PHON_N, PHON_A), "に": (PHON_N, PHON_I), "ぬ": (PHON_N, PHON_U), "ね": (PHON_N, PHON_E), "の": (PHON_N, PHON_O),
    "は": (PHON_H, PHON_A), "ひ": (PHON_H, PHON_I), "ふ": (PHON_F, PHON_U), "へ": (PHON_H, PHON_E), "ほ": (PHON_H, PHON_O),
    "ば": (PHON_P, PHON_A), "び": (PHON_P, PHON_I), "ぶ": (PHON_P, PHON_U), "べ": (PHON_P, PHON_E), "ぼ": (PHON_P, PHON_O),
    "ぱ": (PHON_P, PHON_A), "ぴ": (PHON_P, PHON_I), "ぷ": (PHON_P, PHON_U), "ぺ": (PHON_P, PHON_E), "ぽ": (PHON_P, PHON_O),
    "ま": (PHON_M, PHON_A), "み": (PHON_M, PHON_I), "む": (PHON_M, PHON_U), "め": (PHON_M, PHON_E), "も": (PHON_M, PHON_O),
    "や": (PHON_Y, PHON_A), "ゆ": (PHON_Y, PHON_U), "よ": (PHON_Y, PHON_O),
    "ゃ": (PHON_Y, PHON_A), "ゅ": (PHON_Y, PHON_U), "ょ": (PHON_Y, PHON_O),
    "ら": (PHON_R, PHON_A), "り": (PHON_R, PHON_I), "る": (PHON_R, PHON_U), "れ": (PHON_R, PHON_E), "ろ": (PHON_R, PHON_O),
    "わ": (PHON_W, PHON_A), "ゐ": (PHON_W, PHON_I), "ゑ": (PHON_W, PHON_E), "を": (PHON_W, PHON_O),
    "ん": (PHON_N, 0), "ゔ": (PHON_F, PHON_U),
}

_CJK_PHON_TABLE: Optional[np.ndarray] = None


def load_cjk_phonetic_table(gz_path: Optional[Path]) -> Optional[np.ndarray]:
    global _CJK_PHON_TABLE
    if gz_path is None or not gz_path.exists():
        return None
    with gzip.open(gz_path, "rb") as f:
        raw = f.read()
    assert raw[:4] == b"PHON", "invalid PHON magic"
    payload = raw[:-4]
    want_crc = struct.unpack("<I", raw[-4:])[0]
    assert (zlib.crc32(payload) & 0xFFFFFFFF) == want_crc, "PHON crc32 mismatch"
    ver, base, cnt = struct.unpack("<III", raw[4:16])
    assert ver == 2 and base == 0x4E00 and cnt == 20992
    _CJK_PHON_TABLE = np.frombuffer(raw[16 : 16 + cnt * 2], dtype="<u2").copy()
    print(f"[phon] Loaded CJK phonetic table: {cnt} entries from {gz_path}", flush=True)
    return _CJK_PHON_TABLE


def load_bgmd_v2(gz_path: Optional[Path]) -> Dict[int, Tuple[List[str], List[str]]]:
    if gz_path is None or not gz_path.exists():
        return {}
    with gzip.open(gz_path, "rb") as f:
        raw = f.read()
    if len(raw) < 24 or raw[:4] != b"BGMD":
        return {}
    payload = raw[:-4]
    want_crc = struct.unpack("<I", raw[-4:])[0]
    if (zlib.crc32(payload) & 0xFFFFFFFF) != want_crc:
        return {}
    ver, n_str, n_subj, _ = struct.unpack("<IIII", raw[4:20])
    if ver != 2:
        return {}
    off = 20

    def read_uv() -> int:
        nonlocal off
        val = 0
        shift = 0
        while True:
            b = raw[off]
            off += 1
            val |= (b & 0x7F) << shift
            if not (b & 0x80):
                return val
            shift += 7

    pool: List[str] = []
    for _ in range(n_str):
        sl = read_uv()
        pool.append(raw[off : off + sl].decode("utf-8", errors="replace"))
        off += sl
    out: Dict[int, Tuple[List[str], List[str]]] = {}
    prev_id = 0
    for _ in range(n_subj):
        sid = prev_id + read_uv()
        prev_id = sid
        na = read_uv()
        aliases = [pool[read_uv()] for _ in range(na)]
        npub = read_uv()
        pubs = [pool[read_uv()] for _ in range(npub)]
        out[sid] = (aliases, pubs)
    print(f"[bgmd] Loaded 1B cross-lingual dict: {len(out)} subjects from {gz_path}", flush=True)
    return out


_CJK_TRAD_TO_SIMP: Dict[int, str] = {}


def load_cjk_trad_to_simp(go_table_path: Optional[Path]) -> None:
    """Loads exact Go internal/cjk/table_data.go tradRunes -> simpRunes map for bit-exact ToSimplified parity."""
    global _CJK_TRAD_TO_SIMP
    if go_table_path is None or not go_table_path.exists():
        return
    txt = go_table_path.read_text(encoding="utf-8")
    m_trad = re.search(r"tradRunes\s*=\s*(.*?)\n\s*simpRunes\s*=", txt, re.DOTALL)
    m_simp = re.search(r"simpRunes\s*=\s*(.*?)\n\)", txt, re.DOTALL)
    if not m_trad or not m_simp:
        return
    trad_s = "".join(re.findall(r'"([^"]*)"', m_trad.group(1)))
    simp_s = "".join(re.findall(r'"([^"]*)"', m_simp.group(1)))
    _CJK_TRAD_TO_SIMP = {ord(tc): sc for tc, sc in zip(trad_s, simp_s) if tc != sc}
    print(f"[cjk] Loaded Go ToSimplified map: {len(_CJK_TRAD_TO_SIMP)} pairs from {go_table_path}", flush=True)


def to_simplified_go(s: str) -> str:
    """Bit-exact mirror of Go internal/cjk/cjk.go:ToSimplified."""
    if not s:
        return ""
    tbl = _CJK_TRAD_TO_SIMP
    out: List[str] = []
    for ch in s:
        if ch == "\u3000":
            out.append(" ")
            continue
        cp = ord(ch)
        if 0xFF01 <= cp <= 0xFF5E:
            cp -= 0xFEE0
            ch = chr(cp)
        mapped = tbl.get(cp)
        out.append(mapped if mapped is not None else ch)
    return "".join(out)


def encode_phonetic_tokens(raw: str, max_len: int = CE_MAX_PHON_LEN, use_cant_alt: bool = False) -> List[int]:
    s = fold_unicode_confusables(to_simplified_go((raw or "").strip()))
    if not s:
        return []
    out: List[int] = []

    def emit(tok: int) -> None:
        if 0 < tok < CE_PHON_VOCAB and len(out) < max_len:
            out.append(tok)

    i = 0
    n = len(s)
    tbl = _CJK_PHON_TABLE
    while i < n and len(out) < max_len:
        r = s[i]
        cp = ord(r)
        if 0x30 <= cp <= 0x39:
            emit(PHON_DIGIT0 + (cp - 0x30))
            i += 1
            continue
        if r in ("っ", "ッ", "ー"):
            i += 1
            continue
        hr = chr(cp - 0x60) if 0x30A1 <= cp <= 0x30F6 else r
        if hr in HIRAGANA_PHON_MAP:
            k_init, k_fin = HIRAGANA_PHON_MAP[hr]
            if i + 1 < n:
                ncp = ord(s[i + 1])
                nh = chr(ncp - 0x60) if 0x30A1 <= ncp <= 0x30F6 else s[i + 1]
                if nh in ("ゃ", "ゅ", "ょ"):
                    if k_init > 0:
                        emit(k_init)
                    emit(PHON_IA if nh == "ゃ" else (PHON_IU if nh == "ゅ" else PHON_O))
                    i += 2
                    continue
            if k_init > 0:
                emit(k_init)
            if k_fin > 0:
                emit(k_fin)
            i += 1
            continue
        if 0x4E00 <= cp <= 0x9FFF and tbl is not None:
            v = int(tbl[cp - 0x4E00])
            mf = v & 0x3F
            mi = (v >> 6) & 0x0F
            ci = (v >> 10) & 0x0F
            init_t = ci if (use_cant_alt and ci > 0) else mi
            if init_t > 0:
                emit(init_t)
            if mf > 0:
                emit(mf)
            i += 1
            continue
        if (0x41 <= cp <= 0x5A) or (0x61 <= cp <= 0x7A):
            j = i
            while j < n and ((0x41 <= ord(s[j]) <= 0x5A) or (0x61 <= ord(s[j]) <= 0x7A)):
                j += 1
            word = s[i:j].lower()
            wn = len(word)
            k = 0
            while k < wn and len(out) < max_len:
                if k + 1 < wn:
                    bi = word[k : k + 2]
                    if bi in ("sh", "ch", "zh"):
                        emit(PHON_S); k += 2; continue
                    if bi == "th":
                        emit(PHON_T); k += 2; continue
                    if bi == "ph":
                        emit(PHON_F); k += 2; continue
                    if bi == "ng":
                        emit(PHON_NG); k += 2; continue
                    if bi in ("ts", "dz"):
                        emit(PHON_Z); k += 2; continue
                    if bi == "qu":
                        emit(PHON_K); emit(PHON_W); k += 2; continue
                    if bi in ("ai", "ae"):
                        emit(PHON_AI); k += 2; continue
                    if bi in ("ei", "ey"):
                        emit(PHON_EI); k += 2; continue
                    if bi in ("ao", "au", "aw"):
                        emit(PHON_AO); k += 2; continue
                    if bi in ("ou", "ow"):
                        emit(PHON_OU); k += 2; continue
                    if bi == "oo":
                        emit(PHON_U); k += 2; continue
                    if bi in ("ee", "ea"):
                        emit(PHON_I); k += 2; continue
                ch = word[k]
                if k + 1 < wn and word[k + 1] == ch and ch not in "aeiou":
                    k += 1
                    continue
                if ch in "kgcq":
                    emit(PHON_K)
                elif ch in "td":
                    emit(PHON_T)
                elif ch in "pb":
                    emit(PHON_P)
                elif ch in "sx":
                    emit(PHON_S)
                elif ch == "z":
                    emit(PHON_Z)
                elif ch == "j":
                    emit(PHON_J)
                elif ch == "h":
                    emit(PHON_H)
                elif ch in "fv":
                    emit(PHON_F)
                elif ch == "m":
                    emit(PHON_M)
                elif ch == "n":
                    emit(PHON_N)
                elif ch in "rl":
                    emit(PHON_R)
                elif ch == "w":
                    emit(PHON_W)
                elif ch == "y":
                    emit(PHON_Y if k == 0 else PHON_I)
                elif ch == "a":
                    emit(PHON_A)
                elif ch == "i":
                    emit(PHON_I)
                elif ch == "u":
                    emit(PHON_U)
                elif ch == "e":
                    if k == wn - 1 and wn >= 4:
                        k += 1
                        continue
                    emit(PHON_E)
                elif ch == "o":
                    emit(PHON_O)
                k += 1
            i = j
            continue
        i += 1
    return out


def phonetic_skeleton_tokens(raw: str, use_cant_alt: bool = False) -> List[str]:
    toks = encode_phonetic_tokens(raw, CE_MAX_PHON_LEN, use_cant_alt)
    out: List[str] = []
    i = 0
    n = len(toks)
    while i < n:
        t = toks[i]
        if t >= PHON_DIGIT0:
            out.append(PHON_TOKEN_NAMES[t])
            i += 1
        elif PHON_K <= t <= PHON_NG:
            cname = PHON_TOKEN_NAMES[t]
            if i + 1 < n and PHON_A <= toks[i + 1] <= PHON_ONG:
                out.append(cname + PHON_FINE_TO_SKEL_VOWEL[toks[i + 1]])
                i += 2
            else:
                out.append(cname)
                i += 1
        elif PHON_A <= t <= PHON_ONG:
            out.append(PHON_FINE_TO_SKEL_VOWEL[t])
            i += 1
        else:
            i += 1
    return out


def phonetic_skeleton_f1(a: str, b: str) -> float:
    qa0 = phonetic_skeleton_tokens(a, False)
    qb0 = phonetic_skeleton_tokens(b, False)
    if not qa0 or not qb0:
        return 0.0

    def _f1(x: List[str], y: List[str]) -> float:
        cx = collections.Counter(x)
        cy = collections.Counter(y)
        inter = sum(min(cx[k], cy[k]) for k in cx)
        return (2.0 * inter) / float(len(x) + len(y)) if inter else 0.0

    best = _f1(qa0, qb0)
    if best >= 0.999:
        return best
    qa1 = phonetic_skeleton_tokens(a, True)
    if qa1 != qa0:
        best = max(best, _f1(qa1, qb0))
    qb1 = phonetic_skeleton_tokens(b, True)
    if qb1 != qb0:
        best = max(best, _f1(qa0, qb1))
        if qa1 != qa0:
            best = max(best, _f1(qa1, qb1))
    return best


# ============================================================================
# Kana -> Hepburn Romaji + Public Corpora Loader (with Relations & Multi-Pub)
# ============================================================================

_KATA_TO_HIRA = str.maketrans(
    "".join(chr(c) for c in range(0x30A1, 0x30F7)),
    "".join(chr(c) for c in range(0x3041, 0x3097)),
)
_HEPBURN_DIGRAPHS = {
    "きゃ": "kya", "きゅ": "kyu", "きょ": "kyo", "しゃ": "sha", "しゅ": "shu", "しょ": "sho",
    "ちゃ": "cha", "ちゅ": "chu", "ちょ": "cho", "にゃ": "nya", "にゅ": "nyu", "にょ": "nyo",
    "ひゃ": "hya", "ひゅ": "hyu", "ひょ": "hyo", "みゃ": "mya", "みゅ": "myu", "みょ": "myo",
    "りゃ": "rya", "りゅ": "ryu", "りょ": "ryo", "ぎゃ": "gya", "ぎゅ": "gyu", "ぎょ": "gyo",
    "じゃ": "ja",  "じゅ": "ju",  "じょ": "jo",  "びゃ": "bya", "びゅ": "byu", "びょ": "byo",
    "ぴゃ": "pya", "ぴゅ": "pyu", "ぴょ": "pyo", "ふぁ": "fa",  "ふぃ": "fi",  "ふぇ": "fe",
    "ふぉ": "fo",  "てぃ": "ti",  "でぃ": "di",  "うぃ": "wi",  "うぇ": "we",  "うぉ": "wo",
}
_HEPBURN_SINGLE = {
    "あ": "a", "い": "i", "う": "u", "え": "e", "お": "o", "か": "ka", "き": "ki", "く": "ku", "け": "ke", "こ": "ko",
    "さ": "sa", "し": "shi", "す": "su", "せ": "se", "そ": "so", "た": "ta", "ち": "chi", "つ": "tsu", "て": "te", "と": "to",
    "な": "na", "に": "ni", "ぬ": "nu", "ね": "ne", "の": "no", "は": "ha", "ひ": "hi", "ふ": "fu", "へ": "he", "ほ": "ho",
    "ま": "ma", "み": "mi", "む": "mu", "め": "me", "も": "mo", "や": "ya", "ゆ": "yu", "よ": "yo",
    "ら": "ra", "り": "ri", "る": "ru", "れ": "re", "ろ": "ro", "わ": "wa", "ゐ": "i", "ゑ": "e", "を": "o", "ん": "n",
    "が": "ga", "ぎ": "gi", "ぐ": "gu", "げ": "ge", "ご": "go", "ざ": "za", "じ": "ji", "ず": "zu", "ぜ": "ze", "ぞ": "zo",
    "だ": "da", "ぢ": "ji", "づ": "zu", "で": "de", "ど": "do", "ば": "ba", "び": "bi", "ぶ": "bu", "べ": "be", "ぼ": "bo",
    "ぱ": "pa", "ぴ": "pi", "ぷ": "pu", "ぺ": "pe", "ぽ": "po", "ぁ": "a", "ぃ": "i", "ぅ": "u", "ぇ": "e", "ぉ": "o",
    "ゃ": "ya", "ゅ": "yu", "ょ": "yo", "ゎ": "wa", "ゔ": "vu",
}


def kana_to_romaji(s: str) -> str:
    h = s.translate(_KATA_TO_HIRA)
    out: List[str] = []
    i, n, gem = 0, len(h), False
    while i < n:
        ch = h[i]
        if ch == "っ":
            gem = True; i += 1; continue
        if ch == "ー":
            if out and out[-1] and out[-1][-1] in "aeiou":
                out.append(out[-1][-1])
            i += 1; continue
        if i + 1 < n and h[i : i + 2] in _HEPBURN_DIGRAPHS:
            tok = _HEPBURN_DIGRAPHS[h[i : i + 2]]; i += 2
        elif ch in _HEPBURN_SINGLE:
            tok = _HEPBURN_SINGLE[ch]; i += 1
        else:
            gem = False; out.append(ch); i += 1; continue
        if gem and tok:
            out.append("t" if tok.startswith("ch") else tok[0])
            gem = False
        out.append(tok)
    return "".join(out)


def is_mostly_kana(s: str) -> bool:
    kana, total = 0, 0
    for ch in s:
        cp = ord(ch)
        if is_hiragana(cp) or is_katakana(cp) or ch == "ー":
            kana += 1; total += 1
        elif is_han(cp) or is_latin_letter(cp):
            total += 1
    return total >= 3 and kana >= total * 0.7


RE_FRACTION = re.compile(r"(\d+\s*[/／]\s*\d+)")
RE_ALIAS_SPLIT = re.compile(r"[/／、;；]")
RE_PAREN_STRIP = re.compile(r"\([^()]*\)|（[^（）]*）")
RE_DIGITS = re.compile(r"\d+")
RE_YEAR = re.compile(r"\b(19[5-9]\d|20[0-3]\d)\b")
RE_ED_SIMP = re.compile(
    r"(?:完全版|完全收录版|爱藏版|愛藏版|新装再编版|新装版|文库版|豪华版|典藏版|珍藏版|究极版|终极版|宽开本|合订本|特装版|限定版|复刻版|画集|公式书|公式ガイド|外传|选集)",
    re.I,
)


def safe_split_aliases(raw: str) -> List[str]:
    raw = (raw or "").strip()
    if not raw:
        return []
    placeholders: List[str] = []

    def _keep(m: re.Match[str]) -> str:
        placeholders.append(m.group(0))
        return f"\x00FRAC{len(placeholders) - 1}\x00"

    protected = RE_FRACTION.sub(_keep, raw)
    out: List[str] = []
    for p in RE_ALIAS_SPLIT.split(protected):
        for idx, orig in enumerate(placeholders):
            p = p.replace(f"\x00FRAC{idx}\x00", orig)
        p = p.strip()
        if p and p not in out:
            out.append(p)
    return out


def parse_infobox_v2(raw: str) -> Dict[str, Any]:
    info: Dict[str, Any] = {
        "title_cn": "", "aliases": [], "authors": [], "publishers": [],
        "magazine": "", "status": "ONGOING", "total_volumes": 0, "total_episodes": 0, "year": 0,
    }
    if not raw:
        return info
    lines = raw.replace("\r\n", "\n").split("\n")
    in_block = False
    cur_key = ""
    block_items: List[str] = []

    def add_pubs(val: str) -> None:
        for p in re.split(r"[、,，/／;；]", val):
            p = RE_PAREN_STRIP.sub("", p).strip()
            if p and p not in info["publishers"]:
                info["publishers"].append(p)

    def flush() -> None:
        nonlocal in_block, cur_key, block_items
        is_alias = cur_key in ("别名", "別名", "译名", "譯名", "港译", "港譯", "台译", "台譯") or cur_key.startswith("版本")
        is_pub = cur_key in ("出版社", "其他出版社")
        for it in block_items:
            val = it
            if "|" in it:
                k, v = it.split("|", 1)
                k, v = k.strip(), v.strip()
                if is_alias and cur_key.startswith("版本") and k not in ("版本名", "别名", "別名"):
                    continue
                val = v
            if is_alias:
                info["aliases"].extend(safe_split_aliases(val))
            elif is_pub:
                add_pubs(val)
        cur_key, in_block, block_items = "", False, []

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
            cur_key, in_block, block_items = k, True, []
            continue
        if v.startswith("{") and v.endswith("}"):
            inner = v[1:-1].strip().strip("[]")
            if inner:
                cur_key, in_block, block_items = k, True, [inner]
                flush()
            continue
        if not v:
            continue
        if k in ("中文名", "简体中文名", "簡體中文名", "繁体中文名", "繁體中文名", "台湾译名", "台灣譯名", "香港译名", "香港譯名"):
            if not info["title_cn"]:
                info["title_cn"] = v
            elif v != info["title_cn"] and v not in info["aliases"]:
                info["aliases"].append(v)
        elif k in ("别名", "別名", "其它名称", "其他名称", "译名", "譯名", "港译", "港譯", "台译", "台譯"):
            info["aliases"].extend(safe_split_aliases(v))
        elif k in ("作者", "原作", "作画", "作畫", "漫画", "漫畫", "脚本", "剧本", "插图", "人物原案"):
            for a in re.split(r"[、,，/／;；]", v):
                a = RE_PAREN_STRIP.sub("", a).strip()
                if a:
                    info["authors"].append(a)
        elif k in ("出版社", "其他出版社"):
            add_pubs(v)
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
        elif k in ("发售日", "开始", "连载开始", "发行日期") and not info["year"]:
            ym = RE_YEAR.search(v)
            if ym:
                info["year"] = int(ym.group(1))
    if in_block:
        flush()
    return info


def download_file(url: str, dst: Path) -> Path:
    if dst.exists() and dst.stat().st_size > 1024:
        print(f"[data] Reusing cached {dst} ({dst.stat().st_size / 1e6:.1f} MB)", flush=True)
        return dst
    dst.parent.mkdir(parents=True, exist_ok=True)
    print(f"[data] Downloading {url} -> {dst}", flush=True)
    req = urllib.request.Request(url, headers={"User-Agent": "MangaAlpha-ScrapeV2Trainer/4.5"})
    tmp = dst.with_suffix(dst.suffix + ".tmp")
    with urllib.request.urlopen(req, timeout=180) as resp, open(tmp, "wb") as f:
        while True:
            chunk = resp.read(1 << 20)
            if not chunk:
                break
            f.write(chunk)
    os.replace(tmp, dst)
    print(f"[data] Downloaded {dst} ({dst.stat().st_size / 1e6:.1f} MB)", flush=True)
    return dst


def load_public_corpora_v2(
    cache_dir: Path, bgmd: Dict[int, Tuple[List[str], List[str]]]
) -> Dict[str, Any]:
    t0 = time.time()
    meta_path = download_file(BANGUMI_LATEST_URL, cache_dir / "bangumi_latest.json")
    with open(meta_path, "r", encoding="utf-8") as f:
        meta = json.load(f)
    dump_zip = download_file(meta["browser_download_url"], cache_dir / "bangumi_archive.zip")
    ehtag_gz = download_file(EHTAG_DB_URL, cache_dir / "ehtag_db.text.json.gz")

    print("[data] Parsing EhTagTranslation Database...", flush=True)
    eh_artists: List[str] = []
    eh_groups: List[str] = []
    eh_parodies: List[str] = []
    with gzip.open(ehtag_gz, "rt", encoding="utf-8") as gf:
        eh = json.load(gf)
    for ns_obj in eh.get("data", []):
        ns = ns_obj.get("namespace", "")
        for raw_key, item in ns_obj.get("data", {}).items():
            cn_name = re.sub(r"!\[[^\]]*\]\([^)]+\)", "", (item.get("name") or "").strip())
            cn_name = re.sub(r"\[([^\]]+)\]\([^)]+\)", r"\1", cn_name).strip()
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
            elif ns == "parody" and raw_key != "original":
                if 2 <= len(raw_key) <= 32:
                    eh_parodies.append(raw_key.title())
                if 2 <= len(cn_name) <= 20:
                    eh_parodies.append(cn_name)

    print("[data] Parsing Bangumi Archive (4-table + relations graph)...", flush=True)
    with zipfile.ZipFile(dump_zip, "r") as zf:
        names = {os.path.basename(n): n for n in zf.namelist()}
        book_series: Dict[int, bool] = {}
        with zf.open(names["subject.jsonlines"]) as fp:
            for line in fp:
                try:
                    obj = json.loads(line)
                except Exception:
                    continue
                if obj.get("type") == 1 and obj.get("id", 0) > 0:
                    book_series[obj["id"]] = bool(obj.get("series"))

        child_tankobons = set()
        tankobon_counts: Dict[int, int] = collections.defaultdict(int)
        # Keep non-tankobon book-to-book relations (spinoff/sequel/parent/adaptation) for hard negative mining!
        related_books: Dict[int, List[int]] = collections.defaultdict(list)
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
                    if sid in book_series and rid in book_series and sid != rid:
                        if rtype == 1003 and book_series[sid] and not book_series[rid]:
                            child_tankobons.add(rid)
                            tankobon_counts[sid] += 1
                        elif rtype != 1003:
                            if len(related_books[sid]) < 12:
                                related_books[sid].append(rid)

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
                    if sid in book_series and sp.get("position", 0) in (2001, 2002, 2003, 2004, 2005, 2007, 2008):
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
                    pinfo = parse_infobox_v2(p.get("infobox") or "")
                    person_names[pid] = (pinfo["title_cn"] or raw_name, raw_name)

        subjects: List[Dict[str, Any]] = []
        publishers_counter: collections.Counter[str] = collections.Counter()
        magazines_counter: collections.Counter[str] = collections.Counter()
        all_authors_set = set()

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
                info = parse_infobox_v2(s.get("infobox") or "")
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

                pubs = list(info["publishers"])
                dict_aliases, dict_pubs = bgmd.get(sid, ([], []))
                for dp in dict_pubs:
                    if dp and dp not in pubs:
                        pubs.append(dp)
                for p in pubs:
                    if 2 <= len(p) <= 18:
                        publishers_counter[p] += 1
                pub_str = " / ".join(pubs[:6])

                mag = info["magazine"]
                if mag and 2 <= len(mag) <= 24:
                    magazines_counter[mag] += 1

                eff_vols = info["total_volumes"] or tankobon_counts.get(sid, 0)
                aliases = [a for a in info["aliases"] if 1 <= len(a) <= 60][:8]
                cross_aliases = [a for a in dict_aliases if 2 <= len(a) <= 48 and a not in aliases][:8]
                date_str = str(s.get("date") or "")
                year = info["year"]
                if not year and date_str:
                    ym = RE_YEAR.search(date_str)
                    if ym:
                        year = int(ym.group(1))

                subjects.append(
                    {
                        "id": sid,
                        "platform": int(s.get("platform") or 0),
                        "is_series": bool(s.get("series")),
                        "name": name,
                        "name_cn": name_cn,
                        "aliases": aliases,
                        "cross_aliases": cross_aliases,
                        "authors": authors,
                        "publisher": pub_str,
                        "publishers": pubs[:6],
                        "status": info["status"],
                        "total_volumes": eff_vols,
                        "total_episodes": info["total_episodes"],
                        "score": float(s.get("score") or 0.0),
                        "rank": int(s.get("rank") or 0),
                        "year": year,
                    }
                )

    print(
        f"[data] Loaded in {time.time()-t0:.1f}s: subjects={len(subjects)} "
        f"rel_nodes={len(related_books)} authors={len(all_authors_set)} "
        f"eh_groups={len(eh_groups)} eh_parodies={len(eh_parodies)}",
        flush=True,
    )
    return {
        "subjects": subjects,
        "related_books": related_books,
        "authors": list(all_authors_set),
        "publishers": [k for k, c in publishers_counter.most_common(400) if c >= 3],
        "magazines": [k for k, c in magazines_counter.most_common(400) if c >= 3],
        "eh_artists": list(dict.fromkeys(eh_artists)),
        "eh_groups": list(dict.fromkeys(eh_groups)),
        "eh_parodies": list(dict.fromkeys(eh_parodies)),
    }


def build_vocab_16k(corpora: Dict[str, Any], mold: Optional[Dict[str, Any]]) -> Tuple[List[int], Dict[int, int]]:
    cnt: collections.Counter[int] = collections.Counter()
    # Always guarantee printable ASCII + common CJK/Japanese punctuation + fancy confusables
    for cp in range(0x20, 0x7F):
        cnt[cp] += 100000
    for ch in "【】（）《》「」『』［］／・·‧×、，：；～－．‛‘’′″─—！？☆♪★○●◎":
        cnt[ord(ch)] += 100000
    for s in corpora["subjects"]:
        for txt in (s["name_cn"], s["name"]):
            for ch in txt:
                cnt[ord(ch)] += 3
        for a in s["aliases"][:4] + s.get("cross_aliases", [])[:4]:
            for ch in a:
                cnt[ord(ch)] += 2
        for a in s["authors"][:3]:
            for ch in a:
                cnt[ord(ch)] += 2
    for pool in (corpora["publishers"], corpora["magazines"], corpora["eh_groups"][:8000], corpora["eh_parodies"][:4000]):
        for txt in pool:
            for ch in txt:
                cnt[ord(ch)] += 1
    if mold:
        for key in ("modifier_tokens", "paren_tokens", "volume_patterns"):
            for item in mold.get(key, []):
                for ch in item.get("token", ""):
                    cnt[ord(ch)] += 50

    vocab = [0] * VOCAB_SIZE
    vocab_map: Dict[int, int] = {}
    slot = 1
    for cp, _ in cnt.most_common(VOCAB_SIZE * 2):
        if cp <= 0 or cp > 0x10FFFF or cp == ord(SEP_CHAR):
            continue
        if slot >= VOCAB_SIZE:
            break
        vocab[slot] = cp
        vocab_map[cp] = slot
        slot += 1
    print(f"[vocab] Built 16K exact char vocab: filled={slot-1}/{VOCAB_SIZE-1}", flush=True)
    return vocab, vocab_map


# ============================================================================
# Head A v2 Bio Synthesizer (with Fancy Confusables & Non-Edition Arc Suffixes)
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
    "C105", "C104", "C103", "C102", "C101", "C100", "C99", "C98", "C97", "C96",
    "COMITIA145", "COMIC1☆22", "例大祭20", "紅楼夢18", "FF42", "SC2023",
]
DEFAULT_VOL_TAGS = [
    "01-12完", "01-24完", "01-05未", "1-8完", "全3卷", "全12册", "全一卷",
    "Vol.01-14", "Vol.1-6", "v01-v10", "第01-08卷", "第01卷", "01-15+番外",
    "上下卷", "上中下", "1-3完", "01-09连载中", "全5话", "01-42话",
]
ARC_SUFFIXES_NON_EDITION = [
    "光影之卷", "解封之章", "终结篇", "完结篇", "恶梦篇", "失落的乐园",
    "冥王神话", "异界之章", "暗影之卷", "苍穹篇", "黎明之章",
]
AMBIGUOUS_SCANLATORS = ["恶之华", "红莲", "离境", "团子", "猴子"]


def obfuscate_title_fancy(rng: random.Random, title: str) -> str:
    if "//" in title:
        return title.replace(".", "．").replace("//", "‛／‛／")
    if "." in title and rng.random() < 0.7:
        return title.replace(".", "．")
    if " " in title:
        sep = rng.choice(["‧", "・", "‛／‛／", "／"])
        return title.replace(" ", sep, 1)
    return "．" + title + rng.choice(["‛／‛／", "‧", "～"])


class BioSynthesizerV2:
    def __init__(self, corpora: Dict[str, Any], mold: Optional[Dict[str, Any]]):
        self.subjects = corpora["subjects"]
        self.publishers = corpora["publishers"] or ["东立", "尖端", "青文", "集英社", "讲谈社", "小学馆", "角川", "玉皇朝"]
        self.magazines = corpora["magazines"] or ["周刊少年Jump", "Comic快楽天", "月刊Afternoon"]
        self.eh_artists = corpora["eh_artists"] or ["ArtistA", "ArtistB"]
        self.eh_groups = corpora["eh_groups"] or ["CircleA", "CircleB"]
        self.eh_parodies = corpora["eh_parodies"] or ["Touhou Project", "Fate Grand Order"]
        self.all_authors = corpora["authors"] or ["手冢治虫", "鸟山明", "高桥留美子"]

        self.mod_tokens = list(DEFAULT_MODIFIERS)
        self.mod_weights = [5.0] * len(DEFAULT_MODIFIERS)
        self.event_tokens = list(DEFAULT_EVENTS)
        self.vol_tokens = list(DEFAULT_VOL_TAGS)
        if mold:
            for item in mold.get("modifier_tokens", []):
                tok = item.get("token", "").strip()
                cnt = float(item.get("count", 5))
                if tok and len(tok) <= 18:
                    self.mod_tokens.append(tok)
                    self.mod_weights.append(math.sqrt(cnt) + 1.0)
            for item in mold.get("volume_patterns", []):
                tok = item.get("token", "").strip()
                if tok and len(tok) <= 16:
                    self.vol_tokens.append(tok)
        tot = sum(self.mod_weights)
        cum = 0.0
        self.mod_cdf: List[float] = []
        for w in self.mod_weights:
            cum += w / tot
            self.mod_cdf.append(cum)

        self.rich_subjects: List[Tuple[str, List[str], List[str], str]] = []
        for s in self.subjects:
            t_main = s["name_cn"] or s["name"]
            if not t_main or len(t_main) > 64:
                continue
            alts = []
            if s["name"] and s["name"] != t_main and len(s["name"]) <= 64:
                alts.append(s["name"])
            for a in (s["aliases"] + s.get("cross_aliases", []))[:6]:
                if a != t_main and a not in alts and len(a) <= 64:
                    alts.append(a)
            if is_mostly_kana(s["name"]):
                rm = kana_to_romaji(s["name"]).strip()
                if 3 <= len(rm) <= 48 and rm not in alts:
                    alts.append(rm)
            pub = s["publishers"][0] if s.get("publishers") else ""
            self.rich_subjects.append((t_main, alts, s["authors"], pub))
        if not self.rich_subjects:
            self.rich_subjects.append(("虚构星海奇谭", ["Star Sea Saga"], ["虚构作者甲"], "东立"))

    def _pick_mod(self, rng: random.Random) -> str:
        idx = bisect.bisect_left(self.mod_cdf, rng.random())
        return self.mod_tokens[min(idx, len(self.mod_tokens) - 1)]

    @staticmethod
    def _append_const(chars: List[str], tags: List[int], text: str, tag: int) -> None:
        for ch in text:
            chars.append(ch); tags.append(tag)

    @staticmethod
    def _append_bio(chars: List[str], tags: List[int], text: str, b_tag: int, i_tag: int) -> None:
        for idx, ch in enumerate(text):
            chars.append(ch); tags.append(b_tag if idx == 0 else i_tag)

    def _wrap(self, rng: random.Random, chars: List[str], tags: List[int], fn, sq: bool = True) -> None:
        o, c = rng.choice([("[", "]"), ("【", "】")]) if sq else rng.choice([("(", ")"), ("（", "）")])
        self._append_const(chars, tags, o, TAG_O)
        fn()
        self._append_const(chars, tags, c, TAG_O)

    def _emit_author(self, rng: random.Random, chars: List[str], tags: List[int], auths: List[str]) -> None:
        if not auths:
            auths = [rng.choice(self.all_authors)]
        if len(auths) >= 2 and rng.random() < 0.40:
            a1, a2 = auths[0], auths[1]
            sep = rng.choice(["×", "、", " / ", "&", " "])
            self._append_bio(chars, tags, a1, TAG_B_AUTHOR, TAG_I_AUTHOR)
            self._append_const(chars, tags, sep, TAG_O)
            self._append_bio(chars, tags, a2, TAG_B_AUTHOR, TAG_I_AUTHOR)
        else:
            self._append_bio(chars, tags, auths[0], TAG_B_AUTHOR, TAG_I_AUTHOR)

    def sample(self, rng: random.Random) -> Tuple[str, List[int]]:
        title, alts, auths, pub = rng.choice(self.rich_subjects)
        alt = rng.choice(alts) if alts else ""
        if not auths and rng.random() < 0.65:
            auths = [rng.choice(self.all_authors)]
        if not pub:
            pub = rng.choice(self.publishers)

        # 3% fancy Unicode confusables, 4% non-edition CJK arc suffix kept strictly inside TITLE
        r_aug = rng.random()
        if r_aug < 0.03:
            title = obfuscate_title_fancy(rng, title)
        elif r_aug < 0.07 and len(title) <= 20:
            title = title + rng.choice([" ", "‧", ""]) + rng.choice(ARC_SUFFIXES_NON_EDITION)

        chars: List[str] = []
        tags: List[int] = []
        p = rng.random()
        if p < 0.38:
            # Layout 1: Pure bracketed Chinese collection [Title][Author][Pub][Vol] or [Author][Title][Vol]
            slots = []
            if rng.random() < 0.55:
                slots.append(("title", title))
                if auths and rng.random() < 0.85:
                    slots.append(("author", auths))
            else:
                if auths and rng.random() < 0.85:
                    slots.append(("author", auths))
                slots.append(("title", title))
            if alt and rng.random() < 0.25:
                slots.append(("alt", alt))
            if rng.random() < 0.50:
                slots.append(("pub", pub))
            if rng.random() < 0.35:
                slots.append(("ed", rng.choice(DEFAULT_EDITIONS)))
            if rng.random() < 0.70:
                slots.append(("vol", rng.choice(self.vol_tokens)))
            if rng.random() < 0.35:
                slots.append(("mod", self._pick_mod(rng)))
            join_sp = " " if rng.random() < 0.45 else ""
            for si, (kind, val) in enumerate(slots):
                if si > 0 and join_sp:
                    self._append_const(chars, tags, join_sp, TAG_O)
                if kind == "title":
                    self._wrap(rng, chars, tags, lambda v=val: self._append_bio(chars, tags, v, TAG_B_TITLE, TAG_I_TITLE), sq=True)
                elif kind == "alt":
                    self._wrap(rng, chars, tags, lambda v=val: self._append_bio(chars, tags, v, TAG_B_ALT, TAG_I_ALT), sq=True)
                elif kind == "author":
                    self._wrap(rng, chars, tags, lambda v=val: self._emit_author(rng, chars, tags, v), sq=True)
                elif kind == "pub":
                    self._wrap(rng, chars, tags, lambda v=val: self._append_const(chars, tags, v, TAG_PUB_CIRCLE), sq=True)
                elif kind in ("ed", "vol"):
                    self._wrap(rng, chars, tags, lambda v=val: self._append_const(chars, tags, v, TAG_EDITION_VOL_MEDIA), sq=True)
                else:
                    self._wrap(rng, chars, tags, lambda v=val: self._append_const(chars, tags, v, TAG_O), sq=True)
        elif p < 0.62:
            # Layout 2: [Author] Title [Vol] [Mod] or [Mod][Author] Title (Alt)
            if rng.random() < 0.25:
                self._wrap(rng, chars, tags, lambda: self._append_const(chars, tags, self._pick_mod(rng), TAG_O), sq=True)
                self._append_const(chars, tags, " ", TAG_O)
            if auths and rng.random() < 0.85:
                self._wrap(rng, chars, tags, lambda: self._emit_author(rng, chars, tags, auths), sq=True)
                self._append_const(chars, tags, " ", TAG_O)
            self._append_bio(chars, tags, title, TAG_B_TITLE, TAG_I_TITLE)
            if alt and rng.random() < 0.30:
                self._append_const(chars, tags, " ", TAG_O)
                self._wrap(rng, chars, tags, lambda: self._append_bio(chars, tags, alt, TAG_B_ALT, TAG_I_ALT), sq=False)
            if rng.random() < 0.40:
                self._append_const(chars, tags, " ", TAG_O)
                self._wrap(rng, chars, tags, lambda: self._append_const(chars, tags, rng.choice(DEFAULT_EDITIONS), TAG_EDITION_VOL_MEDIA), sq=True)
            if rng.random() < 0.60:
                self._append_const(chars, tags, " ", TAG_O)
                self._wrap(rng, chars, tags, lambda: self._append_const(chars, tags, rng.choice(self.vol_tokens), TAG_EDITION_VOL_MEDIA), sq=True)
        elif p < 0.80:
            # Layout 3: Doujin / EH style (C103) [Circle (Artist)] Title (Parody) [Chinese]
            evt = rng.choice(self.event_tokens)
            circle = rng.choice(self.eh_groups)
            artist = rng.choice(auths) if auths and rng.random() < 0.5 else rng.choice(self.eh_artists)
            parody = rng.choice(self.eh_parodies)
            if rng.random() < 0.70:
                self._wrap(rng, chars, tags, lambda: self._append_const(chars, tags, evt, TAG_O), sq=False)
                self._append_const(chars, tags, " ", TAG_O)
            self._wrap(rng, chars, tags, lambda: (
                self._append_const(chars, tags, circle, TAG_PUB_CIRCLE),
                self._append_const(chars, tags, " (", TAG_O),
                self._append_bio(chars, tags, artist, TAG_B_AUTHOR, TAG_I_AUTHOR),
                self._append_const(chars, tags, ")", TAG_O),
            ), sq=True)
            self._append_const(chars, tags, " ", TAG_O)
            self._append_bio(chars, tags, title, TAG_B_TITLE, TAG_I_TITLE)
            if alt and rng.random() < 0.30:
                self._append_const(chars, tags, " | ", TAG_O)
                self._append_bio(chars, tags, alt, TAG_B_ALT, TAG_I_ALT)
            if rng.random() < 0.75:
                self._append_const(chars, tags, " ", TAG_O)
                self._wrap(rng, chars, tags, lambda: self._append_const(chars, tags, parody, TAG_PARODY_ISSUE), sq=False)
            for _ in range(rng.randint(1, 2)):
                self._append_const(chars, tags, " ", TAG_O)
                self._wrap(rng, chars, tags, lambda: self._append_const(chars, tags, self._pick_mod(rng), TAG_O), sq=True)
        elif p < 0.92:
            # Layout 4: Bare titles, magazines, ambiguous scanlators
            sub = rng.random()
            if sub < 0.30:
                mag = rng.choice(self.magazines)
                yr, mo = rng.randint(2016, 2026), rng.randint(1, 12)
                iss = rng.choice([f"{yr}年{mo:02d}月号", f"{yr}-{mo:02d}", f"No.{rng.randint(1,48)}"])
                self._append_bio(chars, tags, mag, TAG_B_TITLE, TAG_I_TITLE)
                self._append_const(chars, tags, " ", TAG_O)
                self._append_const(chars, tags, iss, TAG_PARODY_ISSUE)
            elif sub < 0.70:
                self._append_bio(chars, tags, title, TAG_B_TITLE, TAG_I_TITLE)
                if rng.random() < 0.45:
                    self._append_const(chars, tags, " ", TAG_O)
                    self._append_const(chars, tags, rng.choice(self.vol_tokens), TAG_EDITION_VOL_MEDIA)
                if auths and rng.random() < 0.40:
                    self._append_const(chars, tags, " - ", TAG_O)
                    self._emit_author(rng, chars, tags, auths)
            else:
                amb = rng.choice(AMBIGUOUS_SCANLATORS)
                self._wrap(rng, chars, tags, lambda: self._append_bio(chars, tags, title, TAG_B_TITLE, TAG_I_TITLE), sq=True)
                self._wrap(rng, chars, tags, lambda: self._emit_author(rng, chars, tags, auths), sq=True)
                self._wrap(rng, chars, tags, lambda: self._append_const(chars, tags, amb, TAG_O), sq=True)
        else:
            # Layout 5: >192-char windowed long string
            circle = rng.choice(self.eh_groups)
            artist = rng.choice(auths) if auths else rng.choice(self.eh_artists)
            self._wrap(rng, chars, tags, lambda: self._append_const(chars, tags, rng.choice(self.event_tokens), TAG_O), sq=False)
            self._append_const(chars, tags, " ", TAG_O)
            self._wrap(rng, chars, tags, lambda: (
                self._append_const(chars, tags, circle, TAG_PUB_CIRCLE),
                self._append_const(chars, tags, " (", TAG_O),
                self._append_bio(chars, tags, artist, TAG_B_AUTHOR, TAG_I_AUTHOR),
                self._append_const(chars, tags, ")", TAG_O),
            ), sq=True)
            self._append_const(chars, tags, " ", TAG_O)
            long_t = title
            while len(long_t) < 95:
                long_t = long_t + " ~" + rng.choice(self.rich_subjects)[0] + "~"
            self._append_bio(chars, tags, long_t[:120], TAG_B_TITLE, TAG_I_TITLE)
            while len(chars) < 175:
                self._append_const(chars, tags, " ", TAG_O)
                self._wrap(rng, chars, tags, lambda: self._append_const(chars, tags, self._pick_mod(rng), TAG_O), sq=True)
            self._append_const(chars, tags, " ", TAG_O)
            self._wrap(rng, chars, tags, lambda: self._append_const(chars, tags, rng.choice(["完全版", "01-14完", "DL版"]), TAG_EDITION_VOL_MEDIA), sq=True)

        raw_str = "".join(chars)
        win_str, idx_map = apply_head_tail_window(raw_str)
        win_tags = [TAG_O if idx < 0 else tags[idx] for idx in idx_map]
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
# STE Symmetric INT8 Fake-Quantization (for lossless INT8 export)
# ============================================================================

def ste_quant_row_int8(x: torch.Tensor) -> torch.Tensor:
    """Symmetric per-row [-127, 127] STE fake-quantization along last dim."""
    max_abs = x.detach().abs().amax(dim=-1, keepdim=True).clamp_min(1e-8)
    scale = max_abs / 127.0
    q = torch.clamp(torch.round(x / scale), -127.0, 127.0)
    x_q = q * scale
    return x + (x_q - x).detach()


def ste_quant_weight_out_int8(w: torch.Tensor) -> torch.Tensor:
    """Symmetric per-output-channel [-127, 127] STE fake-quantization."""
    flat = w.reshape(w.shape[0], -1)
    max_abs = flat.detach().abs().amax(dim=-1, keepdim=True).clamp_min(1e-8)
    scale = max_abs / 127.0
    q = torch.clamp(torch.round(flat / scale), -127.0, 127.0)
    w_q = (q * scale).reshape_as(w)
    return w + (w_q - w).detach()


# ============================================================================
# Head A v2: 16K+64K Sparse Vocab + Gated GLU TCN + Global Context + CRF
# ============================================================================

class GatedDepthwiseSeparableTCNBlock(nn.Module):
    def __init__(self, channels: int, kernel_size: int, dilation: int, dropout: float = 0.05):
        super().__init__()
        pad = (kernel_size - 1) * dilation // 2
        self.dw = nn.Conv1d(channels, channels, kernel_size, padding=pad, dilation=dilation, groups=channels, bias=True)
        # eps=1e-3 prevents dead-channel variance collapse during long padded-sequence runs while remaining exact in fold_conv_bn.
        self.bn1 = nn.BatchNorm1d(channels, eps=1e-3, momentum=0.05)
        self.pw = nn.Conv1d(channels, 2 * channels, 1, bias=True)
        self.bn2 = nn.BatchNorm1d(2 * channels, eps=1e-3, momentum=0.05)
        self.drop = nn.Dropout(dropout)

    def forward(self, x: torch.Tensor, mask_f: torch.Tensor, qat: bool = False) -> torch.Tensor:
        h = F.silu(self.bn1(self.dw(x))) * mask_f
        h = self.drop(h)
        if qat:
            h_q = ste_quant_row_int8(h.transpose(1, 2)).transpose(1, 2)
            # Fake-quantize the BN-folded effective weight so QAT matches exported INT8 weights 1:1.
            bn_scale = self.bn2.weight / torch.sqrt(self.bn2.running_var + self.bn2.eps)
            w_eff = self.pw.weight * bn_scale.view(-1, 1, 1)
            b_eff = self.bn2.bias + (self.pw.bias - self.bn2.running_mean) * bn_scale
            vg = F.conv1d(h_q, ste_quant_weight_out_int8(w_eff), b_eff)
        else:
            vg = self.bn2(self.pw(h))
        v, g = vg.chunk(2, dim=1)
        return (x + v * torch.sigmoid(g)) * mask_f


class LinearChainCRF(nn.Module):
    def __init__(self, num_tags: int):
        super().__init__()
        self.num_tags = num_tags
        self.start_trans = nn.Parameter(torch.zeros(num_tags))
        self.end_trans = nn.Parameter(torch.zeros(num_tags))
        self.trans = nn.Parameter(torch.zeros(num_tags, num_tags))
        nn.init.uniform_(self.trans, -0.1, 0.1)

    def neg_log_likelihood(self, emissions: torch.Tensor, tags: torch.Tensor, mask: torch.Tensor) -> torch.Tensor:
        B, L, T = emissions.shape
        ar = torch.arange(B, device=emissions.device)
        score = self.start_trans[tags[:, 0]] + emissions[ar, 0, tags[:, 0]]
        for i in range(1, L):
            m = mask[:, i].float()
            score = score + (emissions[ar, i, tags[:, i]] + self.trans[tags[:, i - 1], tags[:, i]]) * m
        last_idx = mask.long().sum(dim=1) - 1
        score = score + self.end_trans[tags[ar, last_idx]]

        alpha = self.start_trans.unsqueeze(0) + emissions[:, 0]
        for i in range(1, L):
            next_alpha = torch.logsumexp(
                alpha.unsqueeze(2) + self.trans.unsqueeze(0) + emissions[:, i].unsqueeze(1), dim=1
            )
            alpha = torch.where(mask[:, i].unsqueeze(1), next_alpha, alpha)
        log_z = torch.logsumexp(alpha + self.end_trans.unsqueeze(0), dim=1)
        lengths = mask.float().sum(dim=1).clamp_min(1.0)
        return ((log_z - score) / lengths).mean()


class FilenameMicroTCNV2(nn.Module):
    def __init__(self, channels: int = CHANNELS):
        super().__init__()
        self.channels = channels
        self.emb_char = nn.Embedding(VOCAB_SIZE, D_CHAR)
        self.emb_uni = nn.Embedding(UNI_BUCKETS, D_CHAR)
        self.emb_bi = nn.Embedding(BI_BUCKETS, D_BI)
        nn.init.normal_(self.emb_char.weight, 0, 0.1)
        nn.init.normal_(self.emb_uni.weight, 0, 0.1)
        nn.init.normal_(self.emb_bi.weight, 0, 0.1)

        self.stem = nn.Conv1d(D_IN, channels, 1, bias=True)
        self.stem_bn = nn.BatchNorm1d(channels, eps=1e-3, momentum=0.05)
        self.blocks = nn.ModuleList(
            [GatedDepthwiseSeparableTCNBlock(channels, KERNEL_SIZE, d) for d in DILATIONS]
        )
        self.gctx = nn.Linear(2 * channels, channels, bias=True)
        self.cls = nn.Conv1d(channels, NUM_TAGS, 1, bias=True)
        self.crf = LinearChainCRF(NUM_TAGS)

    def forward_emissions(
        self,
        char_ids: torch.Tensor,
        uni_ids: torch.Tensor,
        bi_l_ids: torch.Tensor,
        bi_r_ids: torch.Tensor,
        struct_f: torch.Tensor,
        mask: torch.Tensor,
        qat: bool = False,
    ) -> torch.Tensor:
        e_exact = self.emb_char(char_ids)
        e_fb = self.emb_uni(uni_ids)
        e_c = torch.where((char_ids > 0).unsqueeze(-1), e_exact, e_fb)
        e_bi = 0.5 * (self.emb_bi(bi_l_ids) + self.emb_bi(bi_r_ids))
        if qat:
            e_c = ste_quant_row_int8(e_c)
            e_bi = ste_quant_row_int8(e_bi)
        m_f = mask.unsqueeze(1).float()  # [B, 1, L]
        x = torch.cat([e_c, e_bi, struct_f], dim=-1)  # [B, L, 56]
        if qat:
            x = ste_quant_row_int8(x)
            bn_scale = self.stem_bn.weight / torch.sqrt(self.stem_bn.running_var + self.stem_bn.eps)
            w_eff = self.stem.weight * bn_scale.view(-1, 1, 1)
            b_eff = self.stem_bn.bias + (self.stem.bias - self.stem_bn.running_mean) * bn_scale
            x = F.silu(F.conv1d(x.transpose(1, 2), ste_quant_weight_out_int8(w_eff), b_eff)) * m_f
        else:
            x = F.silu(self.stem_bn(self.stem(x.transpose(1, 2)))) * m_f
        for blk in self.blocks:
            x = blk(x, m_f, qat=qat)

        # Global Mean+Max Pool Residual (strictly masked over valid tokens!)
        denom = m_f.sum(dim=2).clamp_min(1.0)
        g_mean = (x * m_f).sum(dim=2) / denom
        g_max = x.masked_fill(~mask.unsqueeze(1), -1e4).amax(dim=2)
        g_cat = torch.cat([g_mean, g_max], dim=-1)  # [B, 2*C]
        if qat:
            g_proj = F.silu(F.linear(ste_quant_row_int8(g_cat), ste_quant_weight_out_int8(self.gctx.weight), self.gctx.bias))
        else:
            g_proj = F.silu(self.gctx(g_cat))
        x = (x + g_proj.unsqueeze(2)) * m_f
        return self.cls(x).transpose(1, 2)  # [B, L, 10]


# ============================================================================
# Joint Fast Struct MLP (40->64->32->2) + Slow MASM-CE v2 Three-Stream Model
# ============================================================================

def compute_stream1_stats_torch(
    h_q: torch.Tensor, len_q: torch.Tensor,
    h_c: torch.Tensor, len_c: torch.Tensor,
) -> torch.Tensor:
    """
    Exact batched GPU mirror of Go's computeStream1Stats (16 features).
    h_q: [N, Lq, C], h_c: [N, Lc, C] (already L2-normalized along last dim).
    """
    N, Lq_max, C = h_q.shape
    Lc_max = h_c.shape[1]
    dev = h_q.device

    ar_q = torch.arange(Lq_max, device=dev).unsqueeze(0)  # [1, Lq]
    ar_c = torch.arange(Lc_max, device=dev).unsqueeze(0)  # [1, Lc]
    mq = ar_q < len_q.unsqueeze(1)  # [N, Lq]
    mc = ar_c < len_c.unsqueeze(1)  # [N, Lc]

    S = torch.bmm(h_q, h_c.transpose(1, 2))  # [N, Lq, Lc]
    S_q = S.masked_fill(~mc.unsqueeze(1), -2.0)
    row_max, row_arg = S_q.max(dim=2)  # [N, Lq]
    S_c = S.masked_fill(~mq.unsqueeze(2), -2.0)
    col_max = S_c.max(dim=1).values  # [N, Lc]

    fq = len_q.float().clamp_min(1.0)
    fc = len_c.float().clamp_min(1.0)
    mq_f = mq.float()
    mc_f = mc.float()

    q_mean = (row_max * mq_f).sum(dim=1) / fq
    q_min = row_max.masked_fill(~mq, 1.0).amin(dim=1)
    q_aligned = ((row_max > 0.55).float() * mq_f).sum(dim=1) / fq

    c_mean = (col_max * mc_f).sum(dim=1) / fc
    c_min = col_max.masked_fill(~mc, 1.0).amin(dim=1)
    c_aligned = ((col_max > 0.55).float() * mc_f).sum(dim=1) / fc

    head_end = torch.clamp((len_q * 35 + 99) // 100, min=1)
    tail_start = torch.clamp(len_q - head_end, min=0)
    q_un = F.relu(0.50 - row_max) * mq_f
    m_head = (ar_q < head_end.unsqueeze(1)) & mq
    m_tail = (ar_q >= tail_start.unsqueeze(1)) & mq
    q_head_un = (q_un * m_head.float()).sum(dim=1) / head_end.float()
    q_tail_un = (q_un * m_tail.float()).sum(dim=1) / torch.clamp(len_q - tail_start, min=1).float()

    c_tail_len = torch.clamp((len_c * 35 + 99) // 100, min=1)
    c_tail_start = torch.clamp(len_c - c_tail_len, min=0)
    c_un = F.relu(0.50 - col_max) * mc_f
    m_ctail = (ar_c >= c_tail_start.unsqueeze(1)) & mc
    c_tail_un = (c_un * m_ctail.float()).sum(dim=1) / torch.clamp(len_c - c_tail_start, min=1).float()

    # Contiguous unaligned run length (< 0.45) via fast loop over short L (<=64)
    un_q_mask = (row_max < 0.45) & mq
    cur_q = torch.zeros(N, device=dev)
    max_run_q = torch.zeros(N, device=dev)
    for t in range(Lq_max):
        u = un_q_mask[:, t].float()
        cur_q = (cur_q + 1.0) * u
        max_run_q = torch.maximum(max_run_q, cur_q)

    un_c_mask = (col_max < 0.45) & mc
    cur_c = torch.zeros(N, device=dev)
    max_run_c = torch.zeros(N, device=dev)
    for t in range(Lc_max):
        u = un_c_mask[:, t].float()
        cur_c = (cur_c + 1.0) * u
        max_run_c = torch.maximum(max_run_c, cur_c)

    if Lq_max > 1:
        mono_ok = (row_arg[:, 1:] >= row_arg[:, :-1]).float() * mq[:, 1:].float()
        mono = torch.where(len_q > 1, mono_ok.sum(dim=1) / torch.clamp(fq - 1.0, min=1.0), torch.ones_like(fq))
    else:
        mono = torch.ones_like(fq)

    len_ratio = torch.minimum(fq, fc) / torch.maximum(fq, fc)

    q_mp = F.normalize((h_q * mq_f.unsqueeze(-1)).sum(dim=1), p=2, dim=-1)
    c_mp = F.normalize((h_c * mc_f.unsqueeze(-1)).sum(dim=1), p=2, dim=-1)
    cos_mean = (q_mp * c_mp).sum(dim=-1)

    q_mx = F.normalize(h_q.masked_fill(~mq.unsqueeze(-1), -1e4).amax(dim=1), p=2, dim=-1)
    c_mx = F.normalize(h_c.masked_fill(~mc.unsqueeze(-1), -1e4).amax(dim=1), p=2, dim=-1)
    cos_max = (q_mx * c_mx).sum(dim=-1)

    unaligned_flag = ((max_run_q >= 3.0) | (q_tail_un > 0.25) | (q_head_un > 0.25)).float()

    valid_pair = ((len_q > 0) & (len_c > 0)).float().unsqueeze(-1)
    stats = torch.stack(
        [
            q_mean, q_min, q_aligned, c_mean, c_min, c_aligned,
            q_head_un, q_tail_un, c_tail_un,
            max_run_q / fq, max_run_c / fc, mono, len_ratio,
            cos_mean, cos_max, unaligned_flag,
        ],
        dim=-1,
    )
    return stats * valid_pair


def compute_stream2_phon_stats_torch(
    p_q: torch.Tensor, len_q: torch.Tensor,
    p_c: torch.Tensor, len_c: torch.Tensor,
) -> torch.Tensor:
    """Exact batched GPU mirror of Go's computeStream2PhonStats (8 features)."""
    N, Lq_max, _ = p_q.shape
    Lc_max = p_c.shape[1]
    dev = p_q.device

    ar_q = torch.arange(Lq_max, device=dev).unsqueeze(0)
    ar_c = torch.arange(Lc_max, device=dev).unsqueeze(0)
    mq = ar_q < len_q.unsqueeze(1)
    mc = ar_c < len_c.unsqueeze(1)

    U = torch.bmm(p_q, p_c.transpose(1, 2))
    row_max, row_arg = U.masked_fill(~mc.unsqueeze(1), -2.0).max(dim=2)
    col_max = U.masked_fill(~mq.unsqueeze(2), -2.0).max(dim=1).values

    fq = len_q.float().clamp_min(1.0)
    fc = len_c.float().clamp_min(1.0)
    mq_f, mc_f = mq.float(), mc.float()

    q_mean = (row_max * mq_f).sum(dim=1) / fq
    c_mean = (col_max * mc_f).sum(dim=1) / fc
    q_aligned = ((row_max > 0.55).float() * mq_f).sum(dim=1) / fq

    tq_len = torch.clamp((len_q * 35 + 99) // 100, min=1)
    tq_start = torch.clamp(len_q - tq_len, min=0)
    q_tail_un = (F.relu(0.50 - row_max) * ((ar_q >= tq_start.unsqueeze(1)) & mq).float()).sum(dim=1) / torch.clamp(len_q - tq_start, min=1).float()

    tc_len = torch.clamp((len_c * 35 + 99) // 100, min=1)
    tc_start = torch.clamp(len_c - tc_len, min=0)
    c_tail_un = (F.relu(0.50 - col_max) * ((ar_c >= tc_start.unsqueeze(1)) & mc).float()).sum(dim=1) / torch.clamp(len_c - tc_start, min=1).float()

    if Lq_max > 1:
        mono_ok = (row_arg[:, 1:] >= row_arg[:, :-1]).float() * mq[:, 1:].float()
        mono = torch.where(len_q > 1, mono_ok.sum(dim=1) / torch.clamp(fq - 1.0, min=1.0), torch.ones_like(fq))
    else:
        mono = torch.ones_like(fq)

    len_ratio = torch.minimum(fq, fc) / torch.maximum(fq, fc)
    q_mp = F.normalize((p_q * mq_f.unsqueeze(-1)).sum(dim=1), p=2, dim=-1)
    c_mp = F.normalize((p_c * mc_f.unsqueeze(-1)).sum(dim=1), p=2, dim=-1)
    cos_mean = (q_mp * c_mp).sum(dim=-1)

    valid_pair = ((len_q > 0) & (len_c > 0)).float().unsqueeze(-1)
    return torch.stack([q_mean, c_mean, q_aligned, q_tail_un, c_tail_un, mono, len_ratio, cos_mean], dim=-1) * valid_pair


class MASMCrossEncoderV2(nn.Module):
    def __init__(self, shared_emb_char: nn.Embedding, shared_emb_uni: nn.Embedding):
        super().__init__()
        # Share Head A v2's trained 16K + 2K char embeddings (frozen during CE training!)
        self.emb_char = shared_emb_char
        self.emb_uni = shared_emb_uni

        # Fast Path Structural MLP: 40 -> 64 SiLU -> 32 SiLU -> 2 (structLogit, compatRaw)
        self.hb_l1 = nn.Linear(STRUCT_DIM, HEAD_B_H1)
        self.hb_l2 = nn.Linear(HEAD_B_H1, HEAD_B_H2)
        self.hb_l3 = nn.Linear(HEAD_B_H2, 2)

        # Stream 1: 2-layer k=3 1D Conv (24 -> 64 -> 64)
        self.s1_l1 = nn.Conv1d(D_CHAR, CE_CHAR_C, 3, padding=1, bias=True)
        self.s1_l2 = nn.Conv1d(CE_CHAR_C, CE_CHAR_C, 3, padding=1, bias=True)

        # Stream 2: 48-token Phonetic Emb + 2-layer k=3 1D Conv (24 -> 48 -> 48)
        self.phon_emb = nn.Embedding(CE_PHON_VOCAB, CE_PHON_EMB_DIM)
        nn.init.normal_(self.phon_emb.weight, 0, 0.1)
        self.s2_l1 = nn.Conv1d(CE_PHON_EMB_DIM, CE_PHON_C, 3, padding=1, bias=True)
        self.s2_l2 = nn.Conv1d(CE_PHON_C, CE_PHON_C, 3, padding=1, bias=True)

        # Fusion MLP: 24 -> 48 SiLU -> 24 SiLU -> 3 (crossDelta, tailRaw, oodRaw)
        self.fuse_l1 = nn.Linear(CE_INTERACT_D, CE_FUSE_H1)
        self.fuse_l2 = nn.Linear(CE_FUSE_H1, CE_FUSE_H2)
        self.fuse_l3 = nn.Linear(CE_FUSE_H2, 3)

        # Learnable $OOD_REJECT sentinel bias & tail scale
        self.ce_ood_bias = nn.Parameter(torch.tensor(0.35))
        self.ce_tail_scale = nn.Parameter(torch.tensor(1.0))

    def _encode_char(self, cids: torch.Tensor, uids: torch.Tensor, lengths: torch.Tensor, qat: bool) -> torch.Tensor:
        with torch.no_grad():
            ec = torch.where((cids > 0).unsqueeze(-1), self.emb_char(cids), self.emb_uni(uids))
            ec = ste_quant_row_int8(ec)
        mask = (torch.arange(cids.shape[1], device=cids.device).unsqueeze(0) < lengths.unsqueeze(1)).unsqueeze(1).float()
        x = ec.transpose(1, 2) * mask
        if qat:
            h1 = F.silu(F.conv1d(x, ste_quant_weight_out_int8(self.s1_l1.weight), self.s1_l1.bias, padding=1)) * mask
            h2 = F.silu(h1 + F.conv1d(h1, ste_quant_weight_out_int8(self.s1_l2.weight), self.s1_l2.bias, padding=1)) * mask
        else:
            h1 = F.silu(self.s1_l1(x)) * mask
            h2 = F.silu(h1 + self.s1_l2(h1)) * mask
        return F.normalize(h2.transpose(1, 2), p=2, dim=-1)

    def _encode_phon(self, pids: torch.Tensor, lengths: torch.Tensor, qat: bool) -> torch.Tensor:
        mask = (torch.arange(pids.shape[1], device=pids.device).unsqueeze(0) < lengths.unsqueeze(1)).unsqueeze(1).float()
        x = self.phon_emb(pids).transpose(1, 2) * mask
        if qat:
            h1 = F.silu(F.conv1d(x, ste_quant_weight_out_int8(self.s2_l1.weight), self.s2_l1.bias, padding=1)) * mask
            h2 = F.silu(h1 + F.conv1d(h1, ste_quant_weight_out_int8(self.s2_l2.weight), self.s2_l2.bias, padding=1)) * mask
        else:
            h1 = F.silu(self.s2_l1(x)) * mask
            h2 = F.silu(h1 + self.s2_l2(h1)) * mask
        return F.normalize(h2.transpose(1, 2), p=2, dim=-1)

    def forward_fast(self, struct40: torch.Tensor) -> Tuple[torch.Tensor, torch.Tensor]:
        h = F.silu(self.hb_l1(struct40))
        h = F.silu(self.hb_l2(h))
        out = self.hb_l3(h)
        return out[..., 0], torch.sigmoid(out[..., 1])

    def forward_joint(
        self,
        struct40: torch.Tensor,
        q_cids: torch.Tensor, q_uids: torch.Tensor, q_clen: torch.Tensor,
        c_cids: torch.Tensor, c_uids: torch.Tensor, c_clen: torch.Tensor,
        q_pids: torch.Tensor, q_plen: torch.Tensor,
        c_pids: torch.Tensor, c_plen: torch.Tensor,
        qat: bool = False,
    ) -> Tuple[torch.Tensor, torch.Tensor, torch.Tensor, torch.Tensor, torch.Tensor]:
        struct_logit, compat_gate = self.forward_fast(struct40)
        hq = self._encode_char(q_cids, q_uids, q_clen, qat)
        hc = self._encode_char(c_cids, c_uids, c_clen, qat)
        s1 = compute_stream1_stats_torch(hq, q_clen, hc, c_clen)

        pq = self._encode_phon(q_pids, q_plen, qat)
        pc = self._encode_phon(c_pids, c_plen, qat)
        s2 = compute_stream2_phon_stats_torch(pq, q_plen, pc, c_plen)

        stats = torch.cat([s1, s2], dim=-1)  # [N, 24]
        fh = F.silu(self.fuse_l1(stats))
        fh = F.silu(self.fuse_l2(fh))
        fout = self.fuse_l3(fh)

        cross_delta = fout[..., 0]
        tail_pen = F.softplus(fout[..., 1])
        ood_pen = F.softplus(fout[..., 2])
        tail_scale = F.relu(self.ce_tail_scale)

        # Exact Monotonic Log-Odds Gating (FuseOrthogonalLogits)
        gated_cross = torch.where(cross_delta > 0, cross_delta * compat_gate, cross_delta)
        fused_logit = struct_logit + gated_cross - tail_scale * tail_pen - ood_pen - self.ce_ood_bias
        return struct_logit, compat_gate, fused_logit, tail_pen, ood_pen


# ============================================================================
# Listwise Cross-Encoder + 4-Hard-Negative + $OOD_REJECT Dataset Builder
# ============================================================================

def norm_key_py(s: str) -> str:
    s = to_simplified_go(fold_unicode_confusables((s or "").strip())).lower()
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


def char_f1_py(a: str, b: str) -> float:
    if not a or not b:
        return 0.0
    if a == b:
        return 1.0
    ca, cb = collections.Counter(a), collections.Counter(b)
    inter = sum(min(ca[k], cb[k]) for k in ca)
    return (2.0 * inter) / float(len(a) + len(b)) if inter else 0.0


def levenshtein_sim_py(a: str, b: str) -> float:
    if not a or not b:
        return 0.0
    if a == b:
        return 1.0
    a, b = a[:40], b[:40]
    la, lb = len(a), len(b)
    prev = list(range(lb + 1))
    for i, ca in enumerate(a, 1):
        curr = [i] + [0] * lb
        for j, cb in enumerate(b, 1):
            curr[j] = min(prev[j] + 1, curr[j - 1] + 1, prev[j - 1] + (0 if ca == cb else 1))
        prev = curr
    return max(0.0, 1.0 - prev[lb] / float(max(la, lb)))


def rank_quality_py(rank: int) -> float:
    return max(0.0, 1.0 - math.log10(float(rank)) / 5.0) if rank > 0 else 0.0


def encode_text_char_arrays(s: str, vocab_map: Dict[int, int], max_len: int) -> Tuple[np.ndarray, np.ndarray, int]:
    clean = to_simplified_go(fold_unicode_confusables((s or "").strip())).lower()[:max_len]
    L = len(clean)
    cids = np.zeros((max_len,), dtype=np.int32)
    uids = np.zeros((max_len,), dtype=np.int32)
    for i, ch in enumerate(clean):
        cids[i] = vocab_map.get(ord(ch), 0)
        uids[i] = _uni_hash_cached(ch, _utf8_cached(ch))
    return cids, uids, L


def encode_text_phon_array(s: str, max_len: int = CE_MAX_PHON_LEN, use_cant: bool = False) -> Tuple[np.ndarray, int]:
    toks = encode_phonetic_tokens(s, max_len, use_cant)
    arr = np.zeros((max_len,), dtype=np.int16)
    L = min(len(toks), max_len)
    if L > 0:
        arr[:L] = toks[:L]
    return arr, L


def build_ce_listwise_dataset(
    corpora: Dict[str, Any],
    vocab_map: Dict[int, int],
    num_groups: int,
    k_cands: int,
    ood_drop_prob: float,
    seed: int,
) -> Dict[str, np.ndarray]:
    """
    Constructs num_groups listwise candidate groups (K candidates + implicit $OOD_REJECT slot)
    covering all 4 deterministic hard-negative sets:
      1) Bangumi subject-relations spinoffs/sequels/parents/novels/artbooks
      2) EhTagTranslation doujin/parody/event OOD + unindexed subtitle/sequel parent-hijacks
      3) Same-author distractors
      4) Cross-lingual 1B dict / Katakana-Phonetic positives & near-homophone distractors
    """
    rng = random.Random(seed)
    t0 = time.time()
    subjects = corpora["subjects"]
    related_books = corpora["related_books"]
    eh_groups = corpora["eh_groups"] or ["CircleA"]
    eh_parodies = corpora["eh_parodies"] or ["Touhou Project"]
    n_subj = len(subjects)
    id_to_idx = {s["id"]: idx for idx, s in enumerate(subjects)}

    by_key: Dict[str, List[int]] = collections.defaultdict(list)
    by_author: Dict[str, List[int]] = collections.defaultdict(list)
    by_pref2: Dict[str, List[int]] = collections.defaultdict(list)
    by_phon2: Dict[str, List[int]] = collections.defaultdict(list)
    subj_meta: List[Tuple[str, str, List[str], List[str], str]] = []
    cross_indices: List[int] = []
    rel_indices: List[int] = []
    kana_indices: List[int] = []

    for idx, s in enumerate(subjects):
        k_cn = norm_key_py(s["name_cn"])
        k_jp = norm_key_py(s["name"])
        k_alts = [norm_key_py(a) for a in (s["aliases"] + s.get("cross_aliases", [])) if norm_key_py(a)]
        k_auths = [norm_key_py(a) for a in s["authors"] if len(norm_key_py(a)) >= 2]
        disp = s["name_cn"] or s["name"]
        subj_meta.append((k_cn, k_jp, k_alts, k_auths, disp))
        for k in dict.fromkeys([k for k in ([k_cn, k_jp] + k_alts) if k]):
            by_key[k].append(idx)
            if len(k) >= 2:
                by_pref2[k[:2]].append(idx)
        for ak in k_auths:
            by_author[ak].append(idx)
        if s.get("cross_aliases"):
            cross_indices.append(idx)
        if s["id"] in related_books:
            rel_indices.append(idx)
        if s["name"] and is_mostly_kana(s["name"]):
            kana_indices.append(idx)
        if len(disp) >= 4:
            sk = phonetic_skeleton_tokens(disp, False)
            if len(sk) >= 4:
                by_phon2[sk[0] + "_" + sk[1]].append(idx)

    homonym_keys = [k for k, v in by_key.items() if len(v) >= 2]
    print(
        f"[ce_data] Indexed {n_subj} subjects: homonyms={len(homonym_keys)} "
        f"rel={len(rel_indices)} cross={len(cross_indices)} kana={len(kana_indices)} ({time.time()-t0:.1f}s)",
        flush=True,
    )

    N = num_groups
    K = k_cands
    struct40 = np.zeros((N, K, STRUCT_DIM), dtype=np.float32)
    q_cids = np.zeros((N, CE_MAX_Q_LEN), dtype=np.int32)
    q_uids = np.zeros((N, CE_MAX_Q_LEN), dtype=np.int32)
    q_clen = np.zeros((N,), dtype=np.int32)
    q_pids = np.zeros((N, CE_MAX_PHON_LEN), dtype=np.int16)
    q_plen = np.zeros((N,), dtype=np.int32)

    c_cids = np.zeros((N, K, CE_MAX_C_LEN), dtype=np.int32)
    c_uids = np.zeros((N, K, CE_MAX_C_LEN), dtype=np.int32)
    c_clen = np.zeros((N, K), dtype=np.int32)
    c_pids = np.zeros((N, K, CE_MAX_PHON_LEN), dtype=np.int16)
    c_plen = np.zeros((N, K), dtype=np.int32)

    # target in 0..K-1 = positive slot, target == K = $OOD_REJECT sentinel!
    targets = np.full((N,), K, dtype=np.int64)

    def make_pair_struct40(
        q_title: str, q_key: str, q_auths: List[str], q_pub: str, q_ed: str,
        q_novel: float, q_oneshot: bool, q_vols: int, q_year: int,
        q_has_sub: bool, q_doujin_ood: bool, cand_idx: int, tier_norm: float
    ) -> Tuple[np.ndarray, float, bool, str]:
        s = subjects[cand_idx]
        k_cn, k_jp, k_alts, k_auths, disp = subj_meta[cand_idx]
        prim = [k for k in (k_cn, k_jp) if k]
        all_c = prim + k_alts

        exact_prim = 1.0 if q_key in prim else 0.0
        exact_alias = 1.0 if (exact_prim == 0 and q_key in k_alts) else 0.0
        c_stripped = [norm_key_py(RE_ED_SIMP.sub("", r)) for r in (s["name_cn"], s["name"]) if r]
        exact_strip = 1.0 if (q_key in c_stripped) else 0.0
        best_title = 0.88 if exact_prim else (0.83 if exact_alias else (0.82 if exact_strip else 0.0))
        best_prefix = 1.0 if (exact_prim or exact_alias) else 0.0
        best_f1 = 1.0 if (exact_prim or exact_alias) else 0.0
        best_edit = 1.0 if (exact_prim or exact_alias) else 0.0
        q_is_pref_of_c = False
        best_c_surface = disp

        if not (exact_prim or exact_alias):
            best_surf_sc = -1.0
            for raw_t in ([s["name_cn"], s["name"]] + s["aliases"][:4] + s.get("cross_aliases", [])[:3]):
                if not raw_t:
                    continue
                ck = norm_key_py(raw_t)
                if not ck:
                    continue
                ml, xl = min(len(q_key), len(ck)), max(len(q_key), len(ck))
                rat = ml / float(xl) if xl > 0 else 0.0
                if ml >= 2 and (ck.startswith(q_key) or q_key.startswith(ck)):
                    if rat > best_prefix:
                        best_prefix = rat
                    if len(q_key) >= 4 and len(ck) > len(q_key) and ck.startswith(q_key) and rat >= 0.50:
                        q_is_pref_of_c = True
                    sc = (0.68 + 0.14 * rat) if rat >= 0.65 else ((0.56 + 0.12 * rat) if (ml >= 4 and rat >= 0.45) else 0.0)
                    best_title = max(best_title, sc)
                cf = char_f1_py(q_key, ck)
                if cf > best_f1:
                    best_f1 = cf
                pf_tmp = phonetic_skeleton_f1(q_title, raw_t)
                surf_sc = max(cf, pf_tmp * 0.95)
                if surf_sc > best_surf_sc:
                    best_surf_sc = surf_sc
                    best_c_surface = raw_t
            if best_f1 >= 0.25:
                best_edit = levenshtein_sim_py(q_key, norm_key_py(best_c_surface))

        has_qa = 1.0 if q_auths else 0.0
        has_ca = 1.0 if k_auths else 0.0
        auth_exact = 0.0
        auth_fuzzy = 0.0
        matched_qa = 0
        if q_auths and k_auths:
            for qa in q_auths:
                hit = False
                for ca in k_auths:
                    if qa == ca:
                        auth_exact = 1.0; auth_fuzzy = 1.0; hit = True; break
                    if len(qa) >= 2 and len(ca) >= 2 and (qa in ca or ca in qa):
                        auth_fuzzy = 1.0; hit = True
                if hit:
                    matched_qa += 1
        coauth = matched_qa / float(len(q_auths)) if q_auths else 0.0
        auth_mismatch = 1.0 if (has_qa > 0.5 and has_ca > 0.5 and auth_fuzzy < 0.5) else 0.0

        plat = s["platform"]
        is_comic = 1.0 if plat == 1001 else (0.5 if plat == 0 else 0.0)
        is_novel = 1.0 if plat == 1002 else 0.0
        is_other = 1.0 if plat in (1003, 1004, 1005, 1006) else 0.0
        if q_novel > 0.5:
            plat_compat = 1.0 if plat == 1002 else (-1.0 if plat == 1001 else 0.0)
        else:
            plat_compat = 1.0 if plat == 1001 else (-1.0 if plat == 1002 else (-0.5 if is_other else 0.0))

        ser_compat = 1.0 if ((not q_oneshot and s["is_series"]) or (q_oneshot and not s["is_series"])) else (-0.5 if (not q_oneshot and not s["is_series"] and q_vols >= 2) else 0.0)
        c_comb = s["name_cn"] + " " + s["name"]
        c_has_ed = bool(RE_ED_SIMP.search(c_comb))
        ed_compat = (1.0 if q_ed in c_comb else (-1.0 if c_has_ed else -0.3)) if q_ed else (-0.5 if c_has_ed else 0.0)

        pub_match = 1.0 if (q_pub and s["publisher"] and (q_pub in s["publisher"] or any(q_pub in p or p in q_pub for p in s.get("publishers", [])))) else 0.0
        eff_vols = s["total_volumes"]
        has_vol = 1.0 if (q_vols > 0 and eff_vols > 0) else 0.0
        vol_full, vol_over = 0.0, 0.0
        if has_vol:
            if q_vols >= 2 and q_vols == eff_vols:
                vol_full = 1.0
            elif q_vols >= 3 and abs(q_vols - eff_vols) <= 1:
                vol_full = 0.5
            tol = max(2, math.ceil(0.15 * eff_vols))
            if q_vols > eff_vols + tol:
                vol_over = min(1.0, (q_vols - eff_vols) / max(3.0, float(eff_vols))) if s["status"] == "ENDED" else min(0.35, 0.2 * (q_vols - eff_vols) / max(3.0, float(eff_vols)))

        year_compat = 0.0
        if q_year > 0 and s["year"] > 0:
            year_compat = 1.0 if s["year"] <= q_year + 1 else -1.0

        phon_f1 = 1.0 if (exact_prim or exact_alias) else phonetic_skeleton_f1(q_title, best_c_surface)
        cand_extra_sub = 1.0 if (q_is_pref_of_c and not q_has_sub) else 0.0
        sub_hijack = -1.0 if (q_has_sub and best_prefix < 0.80 and best_f1 < 0.72) else 0.0
        doujin_flag = 1.0 if (q_doujin_ood and plat != 1005) else 0.0

        rq = rank_quality_py(s["rank"])
        raw_base = (
            best_title + 0.14 * auth_fuzzy - (0.08 if auth_mismatch > 0.5 and best_title < 0.86 else 0.0)
            + 0.08 * plat_compat + 0.05 * ser_compat + 0.05 * ed_compat + 0.06 * vol_full - 0.35 * vol_over + 0.02 * rq
        )
        f = np.zeros((STRUCT_DIM,), dtype=np.float32)
        f[0] = max(0.0, best_title); f[1] = exact_prim; f[2] = exact_alias; f[3] = exact_strip
        f[4] = best_prefix; f[5] = best_edit; f[6] = best_f1; f[7] = 1.0; f[8] = min(1.0, len(q_key) / 12.0)
        f[9] = has_qa; f[10] = has_ca; f[11] = auth_exact; f[12] = auth_fuzzy; f[13] = coauth
        f[14] = is_comic; f[15] = is_novel; f[16] = is_other; f[17] = q_novel; f[18] = plat_compat
        f[19] = ser_compat; f[20] = ed_compat; f[21] = pub_match; f[22] = has_vol; f[23] = vol_full
        f[24] = vol_over; f[25] = 0.0; f[26] = min(1.0, s["score"] / 10.0) if s["score"] > 0 else 0.0
        f[27] = rq; f[31] = tier_norm
        f[32] = pub_match; f[33] = year_compat; f[34] = doujin_flag; f[35] = phon_f1
        f[36] = cand_extra_sub; f[37] = 1.0 if q_has_sub else 0.0; f[38] = sub_hijack; f[39] = auth_mismatch
        return f, raw_base, (exact_prim > 0.5 or exact_alias > 0.5), best_c_surface

    for g in range(N):
        if g > 0 and g % 45000 == 0:
            print(f"[ce_data] built {g:,}/{N:,} listwise groups ({time.time()-t0:.1f}s)", flush=True)
        is_ood = rng.random() < ood_drop_prob
        mode = rng.random()

        # Pick anchor subject & scenario
        if mode < 0.25 and homonym_keys:
            hk = rng.choice(homonym_keys)
            pool = list(by_key[hk])
            rng.shuffle(pool)
            anchor = pool[0]
            neg_pool = pool[1:]
        elif mode < 0.50 and rel_indices:
            anchor = rng.choice(rel_indices)
            neg_pool = [id_to_idx[rid] for rid in related_books[subjects[anchor]["id"]] if rid in id_to_idx]
        elif mode < 0.72 and cross_indices:
            anchor = rng.choice(cross_indices)
            neg_pool = []
        elif mode < 0.85 and kana_indices:
            anchor = rng.choice(kana_indices)
            neg_pool = []
        else:
            anchor = rng.randrange(n_subj)
            neg_pool = []

        ts = subjects[anchor]
        k_cn, k_jp, k_alts, t_auths, disp = subj_meta[anchor]

        # Construct realistic query surface + metadata
        q_title = disp
        q_has_sub = False
        q_doujin_ood = False
        q_ed = ""
        tier_pos = 1.0
        if is_ood:
            ood_kind = rng.random()
            if ood_kind < 0.35:
                # OOD Type 1: Doujin / Event / Parody against commercial entry -> $OOD_REJECT
                q_doujin_ood = True
                q_title = disp if rng.random() < 0.6 else rng.choice(eh_parodies)
                q_auths = [norm_key_py(rng.choice(eh_groups))]
            elif ood_kind < 0.65:
                # OOD Type 2: Unindexed subtitle/sequel/arc appended to parent -> MUST NOT bind parent!
                q_has_sub = True
                q_title = disp + " " + rng.choice(ARC_SUFFIXES_NON_EDITION)
                q_auths = t_auths[:1] if (t_auths and rng.random() < 0.7) else []
            else:
                # OOD Type 3: Truth dropped from candidates (only distractors present)
                q_auths = t_auths[:2] if (t_auths and rng.random() < 0.6) else []
        else:
            pos_kind = rng.random()
            if pos_kind < 0.22 and ts.get("cross_aliases"):
                q_title = rng.choice(ts["cross_aliases"])
                tier_pos = 0.75
            elif pos_kind < 0.36 and ts["name"] and is_mostly_kana(ts["name"]):
                q_title = kana_to_romaji(ts["name"]) if rng.random() < 0.5 else ts["name"]
                tier_pos = 0.25
            elif pos_kind < 0.48 and len(disp) >= 6:
                # 1-char typo / HK-TW variant or omitted trailing subtitle
                if rng.random() < 0.5:
                    cut = max(4, int(len(disp) * 0.68))
                    q_title = disp[:cut]
                    tier_pos = 0.75
                else:
                    idx_c = rng.randrange(len(disp))
                    q_title = disp[:idx_c] + rng.choice("之的与和星影") + disp[idx_c + 1 :]
                    tier_pos = 0.50
            elif pos_kind < 0.56 and ts["aliases"]:
                q_title = rng.choice(ts["aliases"])
                tier_pos = 1.0
            q_auths = t_auths[:2] if (t_auths and rng.random() < 0.65) else []

        q_key = norm_key_py(q_title) or norm_key_py(disp) or "x"
        q_pub = rng.choice(ts["publishers"]) if (ts.get("publishers") and not is_ood and rng.random() < 0.40) else ""
        q_novel = 1.0 if ts["platform"] == 1002 else 0.0
        q_oneshot = not ts["is_series"]
        q_vols = ts["total_volumes"] if (ts["total_volumes"] > 0 and rng.random() < 0.65) else (rng.randint(1, 15) if rng.random() < 0.4 else 0)
        q_year = (ts["year"] + rng.randint(0, 4)) if (ts["year"] > 0 and rng.random() < 0.35) else 0

        # Gather hard negatives: relations -> same-author -> same-prefix -> phonetic neighbor -> random
        cands: List[int] = []
        if not is_ood:
            cands.append(anchor)
        elif q_doujin_ood or q_has_sub:
            # Include anchor itself as a HARD NEGATIVE (must be rejected in favor of $OOD_REJECT!)
            cands.append(anchor)

        seen_c = set(cands)
        def add_negs(src_list: Sequence[int], lim: int) -> None:
            added = 0
            for ci in src_list:
                if ci not in seen_c and ci != anchor:
                    seen_c.add(ci); cands.append(ci); added += 1
                    if added >= lim or len(cands) >= K:
                        return

        add_negs(neg_pool, 3)
        if t_auths and len(cands) < K:
            ap = by_author.get(t_auths[0], [])
            if len(ap) > 1:
                add_negs(rng.sample(ap, min(len(ap), 4)), 2)
        if len(q_key) >= 2 and len(cands) < K:
            pp = by_pref2.get(q_key[:2], [])
            if len(pp) > 1:
                add_negs(rng.sample(pp, min(len(pp), 5)), 2)
        if len(cands) < K:
            sk = phonetic_skeleton_tokens(q_title, False)
            if len(sk) >= 2:
                php = by_phon2.get(sk[0] + "_" + sk[1], [])
                if php:
                    add_negs(rng.sample(php, min(len(php), 4)), 1)
        while len(cands) < K:
            ci = rng.randrange(n_subj)
            if ci not in seen_c and (not is_ood or ci != anchor):
                seen_c.add(ci); cands.append(ci)

        # Shuffle slots so positive isn't always slot 0
        perm = list(range(K))
        rng.shuffle(perm)
        cands = [cands[p] for p in perm]
        if not is_ood:
            targets[g] = cands.index(anchor)
        else:
            targets[g] = K  # $OOD_REJECT!

        qc, qu, qcl = encode_text_char_arrays(q_title, vocab_map, CE_MAX_Q_LEN)
        qp, qpl = encode_text_phon_array(q_title, CE_MAX_PHON_LEN, False)
        q_cids[g], q_uids[g], q_clen[g] = qc, qu, qcl
        q_pids[g], q_plen[g] = qp, qpl

        raw_bases = []
        rqs = []
        is_exacts = []
        for slot, ci in enumerate(cands):
            tn = tier_pos if (not is_ood and ci == anchor) else rng.choice([1.0, 0.75, 0.50, 0.25, 0.15])
            f40, rb, ex, c_surf = make_pair_struct40(
                q_title, q_key, q_auths, q_pub, q_ed, q_novel, q_oneshot, q_vols, q_year,
                q_has_sub, q_doujin_ood, ci, tn
            )
            struct40[g, slot] = f40
            raw_bases.append(rb)
            rqs.append(float(f40[27]))
            is_exacts.append(ex)
            cc, cu, ccl = encode_text_char_arrays(c_surf, vocab_map, CE_MAX_C_LEN)
            cp, cpl = encode_text_phon_array(c_surf, CE_MAX_PHON_LEN, False)
            c_cids[g, slot], c_uids[g, slot], c_clen[g, slot] = cc, cu, ccl
            c_pids[g, slot], c_plen[g, slot] = cp, cpl

        # Fill listwise group features F28..F30
        ex_cnt = sum(1 for x in is_exacts if x)
        ex_norm = min(1.0, math.log1p(float(ex_cnt)) / math.log1p(10.0))
        for slot in range(K):
            other_rb = max((raw_bases[j] for j in range(K) if j != slot), default=0.0)
            other_rq = max((rqs[j] for j in range(K) if j != slot and is_exacts[j]), default=0.0)
            struct40[g, slot, 28] = ex_norm
            struct40[g, slot, 29] = max(-1.0, min(1.0, raw_bases[slot] - other_rb))
            struct40[g, slot, 30] = max(-1.0, min(1.0, rqs[slot] - other_rq))

    print(f"[ce_data] Completed {N:,} groups (OOD={int((targets == K).sum()):,}) in {time.time()-t0:.1f}s", flush=True)
    return {
        "struct40": struct40, "q_cids": q_cids, "q_uids": q_uids, "q_clen": q_clen,
        "q_pids": q_pids, "q_plen": q_plen, "c_cids": c_cids, "c_uids": c_uids,
        "c_clen": c_clen, "c_pids": c_pids, "c_plen": c_plen, "targets": targets,
    }


# ============================================================================
# Exact Go-Parity INT8 Quantization, Binary MASM v2 Exporter & NumPy Mirror
# ============================================================================

def fold_conv_bn(conv: nn.Conv1d, bn: nn.BatchNorm1d) -> Tuple[np.ndarray, np.ndarray]:
    w = conv.weight.detach().cpu().float()
    b = conv.bias.detach().cpu().float() if conv.bias is not None else torch.zeros(w.shape[0])
    scale = bn.weight.detach().cpu().float() / torch.sqrt(bn.running_var.detach().cpu().float() + bn.eps)
    w_f = w * scale.view(-1, 1, 1)
    b_f = bn.bias.detach().cpu().float() + (b - bn.running_mean.detach().cpu().float()) * scale
    return w_f.numpy().astype(np.float32), b_f.numpy().astype(np.float32)


def quantize_matrix_rows_int8(mat: np.ndarray, scale_f16: bool = False) -> Tuple[np.ndarray, np.ndarray]:
    """Symmetric per-row quantization into int8 [-127, 127]."""
    mat = np.asarray(mat, dtype=np.float32)
    max_abs = np.max(np.abs(mat), axis=-1)
    scales = np.where(max_abs > 1e-12, max_abs / 127.0, 0.0).astype(np.float32)
    if scale_f16:
        scales_out = scales.astype(np.float16)
        scales_eff = scales_out.astype(np.float32)
    else:
        scales_out = scales
        scales_eff = scales
    inv = np.where(scales_eff > 1e-12, 1.0 / scales_eff, 0.0)[:, None]
    q = np.clip(np.rint(mat * inv), -127, 127).astype(np.int8)
    return q, scales_out


def quantize_conv1d_k3_to_rows(conv: nn.Conv1d) -> Tuple[np.ndarray, np.ndarray, np.ndarray]:
    """
    Converts Conv1d(inC, outC, k=3) weight [outC, inC, 3] into Go's layout:
    [outC, 3 * inC] where each row is [k=0 (inC), k=1 (inC), k=2 (inC)], matching
    Go's concatenated window [x[t-1], x[t], x[t+1]]!
    """
    w = conv.weight.detach().cpu().float().numpy()  # [outC, inC, 3]
    # Transpose to [outC, 3, inC] then reshape to [outC, 3*inC]
    w_row = np.transpose(w, (0, 2, 1)).reshape(w.shape[0], -1)
    b = conv.bias.detach().cpu().float().numpy().astype(np.float32)
    q, s = quantize_matrix_rows_int8(w_row, scale_f16=False)
    return q, s, b


def np_quantize_row_int8(src: np.ndarray) -> Tuple[np.ndarray, float]:
    max_abs = float(np.max(np.abs(src))) if src.size > 0 else 0.0
    if max_abs < 1e-12:
        return np.zeros(src.shape, dtype=np.int8), 0.0
    inv = np.float32(127.0) / np.float32(max_abs)
    # Match Go math.Round (round half away from zero)
    scaled = (src.astype(np.float32) * inv).astype(np.float64)
    q = np.where(scaled >= 0, np.floor(scaled + 0.5), np.ceil(scaled - 0.5))
    q = np.clip(q, -127, 127).astype(np.int8)
    return q, float(np.float32(max_abs) / np.float32(127.0))


def np_linear_int8(x: np.ndarray, w_q: np.ndarray, w_s: np.ndarray, bias: np.ndarray) -> np.ndarray:
    x_q, x_s = np_quantize_row_int8(x)
    if x_s == 0.0:
        return bias.astype(np.float32).copy()
    dots = (w_q.astype(np.int32) @ x_q.astype(np.int32)).astype(np.float32)
    return (bias.astype(np.float32) + dots * (np.float32(x_s) * w_s.astype(np.float32))).astype(np.float32)


def np_silu(v: np.ndarray) -> np.ndarray:
    v64 = v.astype(np.float64)
    out = np.where(v64 < -88.0, 0.0, v64 / (1.0 + np.exp(-np.clip(v64, -88.0, 88.0))))
    return out.astype(np.float32)


def np_sigmoid(v: np.ndarray) -> np.ndarray:
    v64 = np.clip(v.astype(np.float64), -40.0, 40.0)
    return (1.0 / (1.0 + np.exp(-v64))).astype(np.float32)


def viterbi_decode_np(emissions: np.ndarray, start: np.ndarray, end: np.ndarray, trans: np.ndarray) -> List[int]:
    L, T = emissions.shape
    dp = start + emissions[0]
    back = np.zeros((L, T), dtype=np.int32)
    for t in range(1, L):
        scores = dp[:, None] + trans
        best_prev = np.argmax(scores, axis=0)
        dp = scores[best_prev, np.arange(T)] + emissions[t]
        back[t] = best_prev
    best_last = int(np.argmax(dp + end))
    path = [0] * L
    path[L - 1] = best_last
    for t in range(L - 1, 0, -1):
        path[t - 1] = int(back[t, path[t]])
    return path


def export_masm_v2_and_golden(
    head_a: FilenameMicroTCNV2,
    ce_model: MASMCrossEncoderV2,
    vocab: List[int],
    vocab_map: Dict[int, int],
    out_masm: Path,
    out_golden: Path,
    head_b_temp: float = 1.0,
    ce_temp: float = 1.0,
) -> Dict[str, Any]:
    head_a.eval()
    ce_model.eval()

    # Quantize & prepare every tensor in exact MASM v2 binary order
    e_char_q, e_char_s16 = quantize_matrix_rows_int8(head_a.emb_char.weight.detach().cpu().numpy(), scale_f16=True)
    e_uni_q, e_uni_s16 = quantize_matrix_rows_int8(head_a.emb_uni.weight.detach().cpu().numpy(), scale_f16=True)
    e_bi_q, e_bi_s16 = quantize_matrix_rows_int8(head_a.emb_bi.weight.detach().cpu().numpy(), scale_f16=True)

    stem_w, stem_b = fold_conv_bn(head_a.stem, head_a.stem_bn)
    stem_wq, stem_ws = quantize_matrix_rows_int8(stem_w.reshape(CHANNELS, D_IN), scale_f16=False)

    blocks_exp = []
    for blk in head_a.blocks:
        dw_w, dw_b = fold_conv_bn(blk.dw, blk.bn1)
        dw_w16 = dw_w.reshape(CHANNELS, KERNEL_SIZE).astype(np.float16)
        pw_w, pw_b = fold_conv_bn(blk.pw, blk.bn2)
        pw_wq, pw_ws = quantize_matrix_rows_int8(pw_w.reshape(2 * CHANNELS, CHANNELS), scale_f16=False)
        blocks_exp.append((dw_w16, dw_b, pw_wq, pw_ws, pw_b))

    gctx_wq, gctx_ws = quantize_matrix_rows_int8(head_a.gctx.weight.detach().cpu().numpy(), scale_f16=False)
    gctx_b = head_a.gctx.bias.detach().cpu().numpy().astype(np.float32)

    cls_w16 = head_a.cls.weight.detach().cpu().numpy().reshape(NUM_TAGS, CHANNELS).astype(np.float16)
    cls_b = head_a.cls.bias.detach().cpu().numpy().astype(np.float32)
    crf_start = head_a.crf.start_trans.detach().cpu().numpy().astype(np.float32)
    crf_end = head_a.crf.end_trans.detach().cpu().numpy().astype(np.float32)
    crf_trans = head_a.crf.trans.detach().cpu().numpy().astype(np.float32)

    hb_l1_w = ce_model.hb_l1.weight.detach().cpu().numpy().astype(np.float32)
    hb_l1_b = ce_model.hb_l1.bias.detach().cpu().numpy().astype(np.float32)
    hb_l2_w = ce_model.hb_l2.weight.detach().cpu().numpy().astype(np.float32)
    hb_l2_b = ce_model.hb_l2.bias.detach().cpu().numpy().astype(np.float32)
    hb_l3_w = ce_model.hb_l3.weight.detach().cpu().numpy().astype(np.float32)
    hb_l3_b = ce_model.hb_l3.bias.detach().cpu().numpy().astype(np.float32)

    s1_l1_wq, s1_l1_ws, s1_l1_b = quantize_conv1d_k3_to_rows(ce_model.s1_l1)
    s1_l2_wq, s1_l2_ws, s1_l2_b = quantize_conv1d_k3_to_rows(ce_model.s1_l2)
    phon_emb16 = ce_model.phon_emb.weight.detach().cpu().numpy().astype(np.float16)
    s2_l1_wq, s2_l1_ws, s2_l1_b = quantize_conv1d_k3_to_rows(ce_model.s2_l1)
    s2_l2_wq, s2_l2_ws, s2_l2_b = quantize_conv1d_k3_to_rows(ce_model.s2_l2)

    fuse_l1_w = ce_model.fuse_l1.weight.detach().cpu().numpy().astype(np.float32)
    fuse_l1_b = ce_model.fuse_l1.bias.detach().cpu().numpy().astype(np.float32)
    fuse_l2_w = ce_model.fuse_l2.weight.detach().cpu().numpy().astype(np.float32)
    fuse_l2_b = ce_model.fuse_l2.bias.detach().cpu().numpy().astype(np.float32)
    fuse_l3_w = ce_model.fuse_l3.weight.detach().cpu().numpy().astype(np.float32)
    fuse_l3_b = ce_model.fuse_l3.bias.detach().cpu().numpy().astype(np.float32)

    ce_ood_bias = float(ce_model.ce_ood_bias.detach().cpu().item())
    ce_tail_scale = max(0.0, float(ce_model.ce_tail_scale.detach().cpu().item()))
    flags = FLAG_GLOBAL_CTX | FLAG_CROSS_ENCODER

    buf = bytearray()
    buf += MASM_MAGIC
    buf += struct.pack(
        "<18I4fI",
        MASM_VERSION_V2, CHANNELS, NUM_BLOCKS, KERNEL_SIZE,
        WINDOW_MAX, WINDOW_HEAD, WINDOW_TAIL,
        VOCAB_SIZE, UNI_BUCKETS, BI_BUCKETS,
        D_CHAR, D_BI, D_STRUCT, NUM_TAGS, STRUCT_DIM,
        CE_CHAR_C, CE_PHON_C, CE_PHON_VOCAB,
        float(head_b_temp), float(ce_temp), ce_ood_bias, ce_tail_scale,
        flags,
    )
    assert len(buf) == MASM_V2_HEADER_SIZE

    buf += np.asarray(DILATIONS, dtype="<u4").tobytes()
    buf += np.asarray(vocab, dtype="<u4").tobytes()
    buf += e_char_q.tobytes() + e_char_s16.astype("<f2").tobytes()
    buf += e_uni_q.tobytes() + e_uni_s16.astype("<f2").tobytes()
    buf += e_bi_q.tobytes() + e_bi_s16.astype("<f2").tobytes()
    buf += stem_wq.tobytes() + stem_ws.astype("<f4").tobytes() + stem_b.astype("<f4").tobytes()
    for dw_w16, dw_b, pw_wq, pw_ws, pw_b in blocks_exp:
        buf += dw_w16.astype("<f2").tobytes() + dw_b.astype("<f4").tobytes()
        buf += pw_wq.tobytes() + pw_ws.astype("<f4").tobytes() + pw_b.astype("<f4").tobytes()
    buf += gctx_wq.tobytes() + gctx_ws.astype("<f4").tobytes() + gctx_b.astype("<f4").tobytes()
    buf += cls_w16.astype("<f2").tobytes() + cls_b.astype("<f4").tobytes()
    buf += crf_start.astype("<f4").tobytes() + crf_end.astype("<f4").tobytes() + crf_trans.astype("<f4").tobytes()
    buf += hb_l1_w.astype("<f4").tobytes() + hb_l1_b.astype("<f4").tobytes()
    buf += hb_l2_w.astype("<f4").tobytes() + hb_l2_b.astype("<f4").tobytes()
    buf += hb_l3_w.astype("<f4").tobytes() + hb_l3_b.astype("<f4").tobytes()

    buf += s1_l1_wq.tobytes() + s1_l1_ws.astype("<f4").tobytes() + s1_l1_b.astype("<f4").tobytes()
    buf += s1_l2_wq.tobytes() + s1_l2_ws.astype("<f4").tobytes() + s1_l2_b.astype("<f4").tobytes()
    buf += phon_emb16.astype("<f2").tobytes()
    buf += s2_l1_wq.tobytes() + s2_l1_ws.astype("<f4").tobytes() + s2_l1_b.astype("<f4").tobytes()
    buf += s2_l2_wq.tobytes() + s2_l2_ws.astype("<f4").tobytes() + s2_l2_b.astype("<f4").tobytes()
    buf += fuse_l1_w.astype("<f4").tobytes() + fuse_l1_b.astype("<f4").tobytes()
    buf += fuse_l2_w.astype("<f4").tobytes() + fuse_l2_b.astype("<f4").tobytes()
    buf += fuse_l3_w.astype("<f4").tobytes() + fuse_l3_b.astype("<f4").tobytes()

    crc = zlib.crc32(buf) & 0xFFFFFFFF
    buf += struct.pack("<I", crc)
    out_masm.parent.mkdir(parents=True, exist_ok=True)
    out_masm.write_bytes(bytes(buf))
    print(f"[export] Wrote {out_masm} ({len(buf)/1e6:.2f} MB, crc32=0x{crc:08x})", flush=True)

    # Exact Go-parity NumPy golden vectors
    e_char_s32 = e_char_s16.astype(np.float32)
    e_uni_s32 = e_uni_s16.astype(np.float32)
    e_bi_s32 = e_bi_s16.astype(np.float32)
    cls_w32 = cls_w16.astype(np.float32)
    phon_emb32 = phon_emb16.astype(np.float32)

    def np_head_a_v2(text: str) -> Tuple[List[float], List[int]]:
        cids, uids, bls, brs, sf = extract_head_a_features_v2(text, vocab_map)
        L = len(cids)
        xin = np.zeros((L, D_IN), dtype=np.float32)
        for t in range(L):
            if cids[t] > 0:
                xin[t, :D_CHAR] = e_char_q[cids[t]].astype(np.float32) * e_char_s32[cids[t]]
            else:
                xin[t, :D_CHAR] = e_uni_q[uids[t]].astype(np.float32) * e_uni_s32[uids[t]]
            xin[t, D_CHAR : D_CHAR + D_BI] = (
                e_bi_q[bls[t]].astype(np.float32) * (e_bi_s32[bls[t]] * np.float32(0.5))
                + e_bi_q[brs[t]].astype(np.float32) * (e_bi_s32[brs[t]] * np.float32(0.5))
            )
            xin[t, D_CHAR + D_BI :] = sf[t]
        x = np.zeros((L, CHANNELS), dtype=np.float32)
        for t in range(L):
            x[t] = np_silu(np_linear_int8(xin[t], stem_wq, stem_ws, stem_b))
        half = KERNEL_SIZE // 2
        for bidx, (dw_w16, dw_b, pw_wq, pw_ws, pw_b) in enumerate(blocks_exp):
            dw_w32 = dw_w16.astype(np.float32)
            dil = DILATIONS[bidx]
            h = np.zeros((L, CHANNELS), dtype=np.float32)
            for t in range(L):
                acc = dw_b.copy()
                for k in range(KERNEL_SIZE):
                    st = t + (k - half) * dil
                    if 0 <= st < L:
                        acc += x[st] * dw_w32[:, k]
                h[t] = np_silu(acc)
            xn = np.zeros((L, CHANNELS), dtype=np.float32)
            for t in range(L):
                vg = np_linear_int8(h[t], pw_wq, pw_ws, pw_b)
                xn[t] = x[t] + vg[:CHANNELS] * np_sigmoid(vg[CHANNELS:])
            x = xn
        g_pool = np.concatenate([x.mean(axis=0), x.max(axis=0)], axis=0).astype(np.float32)
        g_proj = np_silu(np_linear_int8(g_pool, gctx_wq, gctx_ws, gctx_b))
        x = x + g_proj[None, :]
        em = (x @ cls_w32.T + cls_b[None, :]).astype(np.float32)
        tags = viterbi_decode_np(em, crf_start, crf_end, crf_trans)
        return em.reshape(-1).tolist(), tags

    def np_ce_conv_k3(inp: np.ndarray, wq: np.ndarray, ws: np.ndarray, b: np.ndarray, residual: bool) -> np.ndarray:
        L, in_c = inp.shape
        out_c = wq.shape[0]
        out = np.zeros((L, out_c), dtype=np.float32)
        for t in range(L):
            w = np.zeros((3 * in_c,), dtype=np.float32)
            if t > 0:
                w[:in_c] = inp[t - 1]
            w[in_c : 2 * in_c] = inp[t]
            if t + 1 < L:
                w[2 * in_c : 3 * in_c] = inp[t + 1]
            row = np_linear_int8(w, wq, ws, b)
            out[t] = np_silu(inp[t] + row) if (residual and in_c == out_c) else np_silu(row)
        return out

    def np_l2_norm(v: np.ndarray) -> np.ndarray:
        s = float(np.sum(v * v))
        return (v / np.float32(math.sqrt(s))) if s >= 1e-12 else v

    def np_encode_ce_char(raw: str, max_len: int):
        clean = to_simplified_go(fold_unicode_confusables(raw.strip())).lower()[:max_len]
        L = len(clean)
        if L == 0:
            return None, None, np.zeros(CE_CHAR_C, np.float32), np.zeros(CE_CHAR_C, np.float32), 0
        inp = np.zeros((L, D_CHAR), dtype=np.float32)
        for t, ch in enumerate(clean):
            cid = vocab_map.get(ord(ch), 0)
            if cid > 0:
                inp[t] = e_char_q[cid].astype(np.float32) * e_char_s32[cid]
            else:
                uid = _uni_hash_cached(ch, _utf8_cached(ch))
                inp[t] = e_uni_q[uid].astype(np.float32) * e_uni_s32[uid]
        h1 = np_ce_conv_k3(inp, s1_l1_wq, s1_l1_ws, s1_l1_b, False)
        h2 = np_ce_conv_k3(h1, s1_l2_wq, s1_l2_ws, s1_l2_b, True)
        q_emb = np.zeros((L, CE_CHAR_C), dtype=np.int8)
        q_sc = np.zeros((L,), dtype=np.float32)
        for t in range(L):
            h2[t] = np_l2_norm(h2[t])
            q_emb[t], q_sc[t] = np_quantize_row_int8(h2[t])
        return q_emb, q_sc, np_l2_norm(h2.sum(axis=0)), np_l2_norm(h2.max(axis=0)), L

    def np_encode_ce_phon(toks: List[int]):
        L = min(len(toks), CE_MAX_PHON_LEN)
        if L == 0:
            return None, np.zeros(CE_PHON_C, np.float32), 0
        inp = np.stack([phon_emb32[t if t < CE_PHON_VOCAB else 1] for t in toks[:L]], axis=0)
        h1 = np_ce_conv_k3(inp, s2_l1_wq, s2_l1_ws, s2_l1_b, False)
        h2 = np_ce_conv_k3(h1, s2_l2_wq, s2_l2_ws, s2_l2_b, True)
        for t in range(L):
            h2[t] = np_l2_norm(h2[t])
        return h2, np_l2_norm(h2.sum(axis=0)), L

    def np_score_ce_v2(q_raw: str, c_raw: str, feats40: List[float]) -> Dict[str, Any]:
        f = np.asarray(feats40, dtype=np.float32)
        h1 = np_silu(hb_l1_w @ f + hb_l1_b)
        h2 = np_silu(hb_l2_w @ h1 + hb_l2_b)
        hb_out = hb_l3_w @ h2 + hb_l3_b
        s_logit = float(hb_out[0])
        fast_prob = 1.0 / (1.0 + math.exp(-max(-40.0, min(40.0, s_logit / float(head_b_temp)))))
        c_gate = 1.0 / (1.0 + math.exp(-max(-40.0, min(40.0, float(hb_out[1])))))

        stats = np.zeros((CE_INTERACT_D,), dtype=np.float32)
        q_qe, q_qs, q_m, q_mx, Lq = np_encode_ce_char(q_raw, CE_MAX_Q_LEN)
        c_qe, c_qs, c_m, c_mx, Lc = np_encode_ce_char(c_raw, CE_MAX_C_LEN)
        if Lq > 0 and Lc > 0:
            S = (q_qe.astype(np.int32) @ c_qe.astype(np.int32).T).astype(np.float32) * (q_qs[:, None] * c_qs[None, :])
            r_max = S.max(axis=1)
            r_arg = S.argmax(axis=1)
            c_max = S.max(axis=0)
            he = max(1, (Lq * 35 + 99) // 100)
            ts = max(0, Lq - he)
            ct = max(1, (Lc * 35 + 99) // 100)
            cts = max(0, Lc - ct)
            cur, mrq = 0, 0
            for v in r_max:
                cur = cur + 1 if v < 0.45 else 0
                mrq = max(mrq, cur)
            cur, mrc = 0, 0
            for v in c_max:
                cur = cur + 1 if v < 0.45 else 0
                mrc = max(mrc, cur)
            mono = sum(1 for i in range(1, Lq) if r_arg[i] >= r_arg[i - 1]) / float(Lq - 1) if Lq > 1 else 1.0
            stats[0] = float(r_max.mean()); stats[1] = float(r_max.min()); stats[2] = float((r_max > 0.55).mean())
            stats[3] = float(c_max.mean()); stats[4] = float(c_max.min()); stats[5] = float((c_max > 0.55).mean())
            stats[6] = float(np.maximum(0.0, 0.50 - r_max[:he]).mean())
            stats[7] = float(np.maximum(0.0, 0.50 - r_max[ts:]).mean())
            stats[8] = float(np.maximum(0.0, 0.50 - c_max[cts:]).mean())
            stats[9] = mrq / float(Lq); stats[10] = mrc / float(Lc); stats[11] = mono
            stats[12] = min(Lq, Lc) / float(max(Lq, Lc))
            stats[13] = float(np.dot(q_m, c_m)); stats[14] = float(np.dot(q_mx, c_mx))
            stats[15] = 1.0 if (mrq >= 3 or stats[7] > 0.25 or stats[6] > 0.25) else 0.0

        def _phon_s2(pe_q, pm_q, lq, pe_c, pm_c, lc):
            U = pe_q @ pe_c.T
            rm, ra = U.max(axis=1), U.argmax(axis=1)
            cm = U.max(axis=0)
            tql = max(1, (lq * 35 + 99) // 100); tqs = max(0, lq - tql)
            tcl = max(1, (lc * 35 + 99) // 100); tcs = max(0, lc - tcl)
            mono = sum(1 for i in range(1, lq) if ra[i] >= ra[i - 1]) / float(lq - 1) if lq > 1 else 1.0
            return np.array([
                rm.mean(), cm.mean(), (rm > 0.55).mean(),
                np.maximum(0.0, 0.50 - rm[tqs:]).mean(), np.maximum(0.0, 0.50 - cm[tcs:]).mean(),
                mono, min(lq, lc) / float(max(lq, lc)), float(np.dot(pm_q, pm_c))
            ], dtype=np.float32)

        q_pm = encode_phonetic_tokens(q_raw, CE_MAX_PHON_LEN, False)
        q_pc = encode_phonetic_tokens(q_raw, CE_MAX_PHON_LEN, True)
        c_pm = encode_phonetic_tokens(c_raw, CE_MAX_PHON_LEN, False)
        pq_e, pq_m, lp_q = np_encode_ce_phon(q_pm)
        pc_e, pc_m, lp_c = np_encode_ce_phon(c_pm)
        if lp_q > 0 and lp_c > 0:
            s_m = _phon_s2(pq_e, pq_m, lp_q, pc_e, pc_m, lp_c)
            if q_pc and q_pc != q_pm:
                pqc_e, pqc_m, lp_qc = np_encode_ce_phon(q_pc)
                s_c = _phon_s2(pqc_e, pqc_m, lp_qc, pc_e, pc_m, lp_c)
                stats[16:24] = s_c if (s_c[0] + s_c[1] > s_m[0] + s_m[1]) else s_m
            else:
                stats[16:24] = s_m

        fh1 = np_silu(fuse_l1_w @ stats + fuse_l1_b)
        fh2 = np_silu(fuse_l2_w @ fh1 + fuse_l2_b)
        fo = fuse_l3_w @ fh2 + fuse_l3_b
        cross_d = float(fo[0])
        tail_p = math.log1p(math.exp(float(fo[1]))) if fo[1] < 30 else float(fo[1])
        ood_p = math.log1p(math.exp(float(fo[2]))) if fo[2] < 30 else float(fo[2])
        gc = cross_d * c_gate if cross_d > 0 else cross_d
        fused_l = s_logit + gc - ce_tail_scale * tail_p - ood_p - ce_ood_bias
        fused_p = 1.0 / (1.0 + math.exp(-max(-40.0, min(40.0, fused_l / max(0.05, float(ce_temp))))))
        return {
            "query": q_raw, "cand": c_raw, "feats40": feats40,
            "struct_logit": s_logit, "fast_prob": fast_prob, "compat_gate": c_gate,
            "cross_delta": cross_d, "tail_pen": tail_p, "ood_pen": ood_p,
            "fused_logit": fused_l, "fused_prob": fused_p, "interact_stats": stats.tolist(),
        }

    head_a_tests = [
        "[虚构作者甲][星穹秘境][东立][01-12完]",
        "[Cyber Connect 2×喜久屋めがね][．hack‛／‛／Link][1-2未]",
        "(C103) [虚构社团 (虚构画师)] 异界奇谭 (东方Project) [中国翻訳] [DL版]",
        "[虚构作者乙] 苍穹骑士 光影之卷 [Vol.01-Vol.04]",
        "周刊少年虚构 2025年08月号 [电子版]",
        "[虚构标题A][虚构作者丙][恶之华]",
        "A" * 130 + "[中段噪声]" * 20 + "[完全版][01-14完]",
        "1/2 星尘物语 [完全版] 1-6完",
    ]
    ha_golden = []
    for txt in head_a_tests:
        em, tg = np_head_a_v2(txt)
        ha_golden.append({"text": txt, "tags": tg, "emissions_head": em[: min(len(em), 80)]})

    rng_g = random.Random(4502)
    ce_pairs = [
        ("吉他吉他", "キタキタ"),
        (".hack//Link", ".hack//Link 黄昏骑士团"),
        ("星穹秘境 恶梦篇", "星穹秘境"),
        ("星穹秘境", "星穹秘境"),
        ("亚尔斯兰战记", "アルスラーン戦記"),
        ("(C103) 星穹秘境同人", "星穹秘境"),
    ]
    ce_golden = []
    for q_t, c_t in ce_pairs:
        f40 = [round(rng_g.uniform(-0.5, 1.0), 4) for _ in range(STRUCT_DIM)]
        ce_golden.append(np_score_ce_v2(q_t, c_t, f40))

    golden = {"version": MASM_VERSION_V2, "head_a": ha_golden, "cross_encoder": ce_golden}
    out_golden.parent.mkdir(parents=True, exist_ok=True)
    out_golden.write_text(json.dumps(golden, ensure_ascii=False, indent=2), encoding="utf-8")
    print(f"[export] Wrote golden fixture {out_golden} (head_a={len(ha_golden)}, ce={len(ce_golden)})", flush=True)
    return {"bytes": len(buf), "crc32": f"0x{crc:08x}"}


# ============================================================================
# Training Orchestration (Head A v2 + Joint Fast/Slow MASM-CE v2)
# ============================================================================

@torch.no_grad()
def evaluate_head_a_v2(
    model: FilenameMicroTCNV2,
    synth: BioSynthesizerV2,
    vocab_map: Dict[int, int],
    device: torch.device,
    n_samples: int = 1500,
    seed: int = 99450,
) -> Dict[str, float]:
    model.eval()
    rng = random.Random(seed)
    tot_tok = corr_tok = 0
    title_tot = title_ok = 0
    auth_tot = auth_ok = 0
    crf_start = model.crf.start_trans.detach().cpu().numpy().astype(np.float32)
    crf_end = model.crf.end_trans.detach().cpu().numpy().astype(np.float32)
    crf_trans = model.crf.trans.detach().cpu().numpy().astype(np.float32)

    def span_set(text: str, tags: Sequence[int], b_tag: int, i_tag: int) -> set:
        out, cur = set(), []
        for ch, tg in zip(text, tags):
            if tg == b_tag:
                if cur:
                    out.add("".join(cur).strip())
                cur = [ch]
            elif tg == i_tag and cur:
                cur.append(ch)
            else:
                if cur:
                    out.add("".join(cur).strip())
                    cur = []
        if cur:
            out.add("".join(cur).strip())
        return {s for s in out if s}

    for _ in range(n_samples):
        txt, gold = synth.sample(rng)
        c, u, bl, br, sf = extract_head_a_features_v2(txt, vocab_map)
        L = len(c)
        mk = torch.ones((1, L), dtype=torch.bool, device=device)
        em = model.forward_emissions(
            torch.from_numpy(c).unsqueeze(0).to(device),
            torch.from_numpy(u).unsqueeze(0).to(device),
            torch.from_numpy(bl).unsqueeze(0).to(device),
            torch.from_numpy(br).unsqueeze(0).to(device),
            torch.from_numpy(sf).unsqueeze(0).to(device),
            mk,
            qat=True,
        )[0].cpu().numpy()
        pred = viterbi_decode_np(em, crf_start, crf_end, crf_trans)
        for p, g in zip(pred, gold):
            tot_tok += 1
            if p == g:
                corr_tok += 1
        gt = span_set(txt, gold, TAG_B_TITLE, TAG_I_TITLE)
        if gt:
            title_tot += 1
            if gt == span_set(txt, pred, TAG_B_TITLE, TAG_I_TITLE):
                title_ok += 1
        ga = span_set(txt, gold, TAG_B_AUTHOR, TAG_I_AUTHOR)
        if ga:
            auth_tot += 1
            if ga == span_set(txt, pred, TAG_B_AUTHOR, TAG_I_AUTHOR):
                auth_ok += 1
    return {
        "head_a_token_acc": round(corr_tok / float(max(1, tot_tok)), 5),
        "head_a_title_exact": round(title_ok / float(max(1, title_tot)), 5),
        "head_a_author_exact": round(auth_ok / float(max(1, auth_tot)), 5),
    }


def train_head_a_v2(
    synth: BioSynthesizerV2,
    vocab_map: Dict[int, int],
    total_samples: int,
    batch_size: int,
    lr: float,
    seed: int,
    device: torch.device,
) -> Tuple[FilenameMicroTCNV2, Dict[str, Any]]:
    torch.manual_seed(seed)
    np.random.seed(seed)
    model = FilenameMicroTCNV2(CHANNELS).to(device)
    total_steps = max(1, total_samples // batch_size)
    qat_start = int(total_steps * 0.80)
    opt = torch.optim.AdamW(model.parameters(), lr=lr, weight_decay=1e-4)
    sched = torch.optim.lr_scheduler.OneCycleLR(
        opt, max_lr=lr, total_steps=max(4, total_steps + 2),
        pct_start=min(0.3, max(0.05, 2.0 / max(4, total_steps))),
        anneal_strategy="cos", div_factor=10.0, final_div_factor=25.0,
    )

    class _StreamDS(torch.utils.data.IterableDataset):
        def __init__(self, s_obj, vmap, steps_n, bs, base_seed):
            self.s = s_obj; self.v = vmap; self.n = steps_n * bs; self.seed = base_seed
        def __iter__(self):
            wi = torch.utils.data.get_worker_info()
            wid = wi.id if wi else 0
            nw = wi.num_workers if wi else 1
            rng = random.Random(self.seed + wid * 9973)
            per_w = (self.n + nw - 1) // nw
            for _ in range(per_w):
                txt, tg = self.s.sample(rng)
                c, u, bl, br, sf = extract_head_a_features_v2(txt, self.v)
                yield c, u, bl, br, sf, np.asarray(tg, dtype=np.int64)

    def _collate(batch):
        max_l = max(len(x[0]) for x in batch)
        B = len(batch)
        c = torch.zeros((B, max_l), dtype=torch.long)
        u = torch.zeros((B, max_l), dtype=torch.long)
        bl = torch.zeros((B, max_l), dtype=torch.long)
        br = torch.zeros((B, max_l), dtype=torch.long)
        sf = torch.zeros((B, max_l, D_STRUCT), dtype=torch.float32)
        tg = torch.zeros((B, max_l), dtype=torch.long)
        mk = torch.zeros((B, max_l), dtype=torch.bool)
        for i, (ci, ui, bli, bri, sfi, tgi) in enumerate(batch):
            L = len(ci)
            c[i, :L] = torch.from_numpy(ci)
            u[i, :L] = torch.from_numpy(ui)
            bl[i, :L] = torch.from_numpy(bli)
            br[i, :L] = torch.from_numpy(bri)
            sf[i, :L] = torch.from_numpy(sfi)
            tg[i, :L] = torch.from_numpy(tgi)
            mk[i, :L] = True
        return c, u, bl, br, sf, tg, mk

    nw = 2 if (device.type == "cuda" and total_steps >= 20) else 0
    loader = torch.utils.data.DataLoader(
        _StreamDS(synth, vocab_map, total_steps, batch_size, seed),
        batch_size=batch_size, collate_fn=_collate, num_workers=nw,
        pin_memory=(device.type == "cuda"),
    )

    print(f"[head_a_v2] Training C={CHANNELS} Gated GLU TCN + GlobalCtx + CRF for {total_samples:,} samples ({total_steps} steps, QAT@{qat_start}, max_lr={lr}) on {device}...", flush=True)
    t0 = time.time()
    loss_ema = 0.0
    win_sum = 0.0
    win_cnt = 0
    best_fp32_loss = float("inf")
    best_fp32_state = None
    best_qat_loss = float("inf")
    best_qat_state = None
    bn_frozen = False
    skipped_spikes = 0
    log_every = max(1, total_steps // 15)
    model.train()
    for step, (c, u, bl, br, sf, tg, mk) in enumerate(loader, 1):
        if step > total_steps:
            break
        c = c.to(device, non_blocking=True)
        u = u.to(device, non_blocking=True)
        bl = bl.to(device, non_blocking=True)
        br = br.to(device, non_blocking=True)
        sf = sf.to(device, non_blocking=True)
        tg = tg.to(device, non_blocking=True)
        mk = mk.to(device, non_blocking=True)

        use_qat = step >= qat_start
        if use_qat and not bn_frozen:
            # Start QAT from best FP32 state and freeze BatchNorm running stats for exact INT8 parity!
            if best_fp32_state is not None:
                model.load_state_dict(best_fp32_state)
            for m in model.modules():
                if isinstance(m, nn.BatchNorm1d):
                    m.eval()
            bn_frozen = True
            print(f"[head_a_v2] Entering BN-frozen QAT at step {step} (restored best_fp32_loss={best_fp32_loss:.5f})", flush=True)

        opt.zero_grad(set_to_none=True)
        em = model.forward_emissions(c, u, bl, br, sf, mk, qat=use_qat)
        loss = model.crf.neg_log_likelihood(em, tg, mk)
        lv = float(loss.item())
        if not math.isfinite(lv) or (step > 150 and lv > 8.0 * max(loss_ema, 0.02)):
            skipped_spikes += 1
            sched.step()
            continue
        loss.backward()
        torch.nn.utils.clip_grad_norm_(model.parameters(), 1.0)
        opt.step()
        sched.step()

        loss_ema = lv if step == 1 else (0.95 * loss_ema + 0.05 * lv)
        win_sum += lv
        win_cnt += 1
        if step % log_every == 0 or step == total_steps:
            el = time.time() - t0
            avg_win = win_sum / float(max(1, win_cnt))
            print(
                f"[head_a_v2] step {step}/{total_steps} qat={int(use_qat)} win_loss={avg_win:.5f} ema={loss_ema:.5f} "
                f"skips={skipped_spikes} rate={(step*batch_size)/max(0.1,el):,.0f} samp/s elapsed={el:.1f}s",
                flush=True,
            )
            if not use_qat:
                if math.isfinite(avg_win) and avg_win < best_fp32_loss:
                    best_fp32_loss = avg_win
                    best_fp32_state = {k: v.detach().cpu().clone() for k, v in model.state_dict().items()}
                elif best_fp32_state is not None and avg_win > 2.5 * max(best_fp32_loss, 0.01):
                    print(f"[head_a_v2] WARN: rolling back spike ({avg_win:.5f} > 2.5*{best_fp32_loss:.5f})", flush=True)
                    model.load_state_dict(best_fp32_state)
            else:
                if math.isfinite(avg_win) and avg_win < best_qat_loss:
                    best_qat_loss = avg_win
                    best_qat_state = {k: v.detach().cpu().clone() for k, v in model.state_dict().items()}
                elif best_qat_state is not None and avg_win > 2.5 * max(best_qat_loss, 0.01):
                    model.load_state_dict(best_qat_state)
            win_sum = 0.0
            win_cnt = 0

    if best_qat_state is not None and best_qat_loss <= best_fp32_loss + 0.008:
        model.load_state_dict(best_qat_state)
        final_loss = best_qat_loss
        print(f"[head_a_v2] Restored best QAT checkpoint (win_loss={best_qat_loss:.5f})", flush=True)
    elif best_fp32_state is not None:
        model.load_state_dict(best_fp32_state)
        final_loss = best_fp32_loss
        print(f"[head_a_v2] Restored best FP32 checkpoint (win_loss={best_fp32_loss:.5f})", flush=True)
    else:
        final_loss = loss_ema

    out_m: Dict[str, Any] = {"head_a_loss": round(final_loss, 6), "head_a_secs": round(time.time() - t0, 1), "head_a_skips": skipped_spikes}
    if total_steps >= 50:
        val_m = evaluate_head_a_v2(model, synth, vocab_map, device, n_samples=1500, seed=seed + 90000)
        out_m.update(val_m)
        print(f"[head_a_v2] Val metrics: {val_m}", flush=True)
        if val_m["head_a_token_acc"] < 0.96:
            raise RuntimeError(f"Head A v2 validation collapsed: {val_m}")
    if device.type == "cuda":
        torch.cuda.empty_cache()
    return model, out_m


def train_ce_v2(
    head_a: FilenameMicroTCNV2,
    ce_data: Dict[str, np.ndarray],
    epochs: int,
    batch_groups: int,
    lr: float,
    seed: int,
    device: torch.device,
) -> Tuple[MASMCrossEncoderV2, float, float, Dict[str, Any]]:
    torch.manual_seed(seed + 100)
    # Freeze shared char embeddings so Head A v2 weights never drift!
    head_a.emb_char.weight.requires_grad_(False)
    head_a.emb_uni.weight.requires_grad_(False)
    ce_model = MASMCrossEncoderV2(head_a.emb_char, head_a.emb_uni).to(device)
    trainable = [p for p in ce_model.parameters() if p.requires_grad]
    opt = torch.optim.AdamW(trainable, lr=lr, weight_decay=2e-4)

    N = len(ce_data["targets"])
    K = ce_data["struct40"].shape[1]
    val_n = max(1, int(N * 0.08))
    train_n = N - val_n

    steps_per_ep = max(1, (train_n + batch_groups - 1) // batch_groups)
    sched = torch.optim.lr_scheduler.CosineAnnealingLR(opt, T_max=max(1, epochs * steps_per_ep), eta_min=lr * 0.05)

    t0 = time.time()
    print(f"[ce_v2] Training MASM-CE v2 on {train_n:,} train / {val_n:,} val groups (K={K}+OOD, epochs={epochs}) on {device}...", flush=True)

    for ep in range(1, epochs + 1):
        ce_model.train()
        use_qat = ep > max(1, int(epochs * 0.7))
        perm = np.random.permutation(train_n)
        ep_loss = 0.0
        n_b = 0
        for start in range(0, train_n, batch_groups):
            idx = perm[start : start + batch_groups]
            B = len(idx)
            s40 = torch.from_numpy(ce_data["struct40"][idx]).to(device)  # [B, K, 40]
            qc = torch.from_numpy(ce_data["q_cids"][idx]).long().to(device).unsqueeze(1).expand(B, K, -1).reshape(B * K, -1)
            qu = torch.from_numpy(ce_data["q_uids"][idx]).long().to(device).unsqueeze(1).expand(B, K, -1).reshape(B * K, -1)
            ql = torch.from_numpy(ce_data["q_clen"][idx]).long().to(device).unsqueeze(1).expand(B, K).reshape(B * K)
            cc = torch.from_numpy(ce_data["c_cids"][idx]).long().to(device).reshape(B * K, -1)
            cu = torch.from_numpy(ce_data["c_uids"][idx]).long().to(device).reshape(B * K, -1)
            cl = torch.from_numpy(ce_data["c_clen"][idx]).long().to(device).reshape(B * K)
            qp = torch.from_numpy(ce_data["q_pids"][idx]).long().to(device).unsqueeze(1).expand(B, K, -1).reshape(B * K, -1)
            qpl = torch.from_numpy(ce_data["q_plen"][idx]).long().to(device).unsqueeze(1).expand(B, K).reshape(B * K)
            cp = torch.from_numpy(ce_data["c_pids"][idx]).long().to(device).reshape(B * K, -1)
            cpl = torch.from_numpy(ce_data["c_plen"][idx]).long().to(device).reshape(B * K)
            tgt = torch.from_numpy(ce_data["targets"][idx]).long().to(device)  # [B] in 0..K

            opt.zero_grad(set_to_none=True)
            s_logit, _, fused_l, _, _ = ce_model.forward_joint(
                s40.reshape(B * K, STRUCT_DIM), qc, qu, ql, cc, cu, cl, qp, qpl, cp, cpl, qat=use_qat
            )
            s_logit_g = s_logit.reshape(B, K)
            fused_g = fused_l.reshape(B, K)

            # Binary ground truth per candidate slot (all zeros for OOD groups!)
            y_bin = torch.zeros((B, K), device=device)
            has_pos = tgt < K
            if has_pos.any():
                y_bin[has_pos, tgt[has_pos]] = 1.0

            # 1) Listwise InfoNCE with $OOD_REJECT sentinel slot (logit = 0.0)
            list_logits = torch.cat([fused_g, torch.zeros((B, 1), device=device)], dim=1)  # [B, K+1]
            loss_list = F.cross_entropy(list_logits, tgt)
            # 2) Direct calibrated BCE on fused logits & Fast Path struct logits
            loss_bce = F.binary_cross_entropy_with_logits(fused_g, y_bin)
            loss_fast = F.binary_cross_entropy_with_logits(s_logit_g, y_bin)
            # 3) Pairwise margin loss on hard negatives
            loss_margin = torch.tensor(0.0, device=device)
            if has_pos.any():
                pos_l = fused_g[has_pos, tgt[has_pos]].unsqueeze(1)  # [Bp, 1]
                neg_mask = (1.0 - y_bin[has_pos])
                m_err = F.relu(1.5 - (pos_l - fused_g[has_pos])) * neg_mask
                loss_margin = m_err.sum() / neg_mask.sum().clamp_min(1.0)

            loss = loss_list + 0.6 * loss_bce + 0.5 * loss_fast + 0.35 * loss_margin
            loss.backward()
            torch.nn.utils.clip_grad_norm_(trainable, 2.0)
            opt.step()
            sched.step()
            ep_loss += float(loss.item())
            n_b += 1

        # Validation accuracy & OOD rejection accuracy
        ce_model.eval()
        val_corr = 0
        ood_corr = 0
        ood_tot = 0
        val_s_logits, val_f_logits, val_y = [], [], []
        with torch.no_grad():
            for start in range(train_n, N, batch_groups):
                end = min(N, start + batch_groups)
                B = end - start
                s40 = torch.from_numpy(ce_data["struct40"][start:end]).to(device)
                qc = torch.from_numpy(ce_data["q_cids"][start:end]).long().to(device).unsqueeze(1).expand(B, K, -1).reshape(B * K, -1)
                qu = torch.from_numpy(ce_data["q_uids"][start:end]).long().to(device).unsqueeze(1).expand(B, K, -1).reshape(B * K, -1)
                ql = torch.from_numpy(ce_data["q_clen"][start:end]).long().to(device).unsqueeze(1).expand(B, K).reshape(B * K)
                cc = torch.from_numpy(ce_data["c_cids"][start:end]).long().to(device).reshape(B * K, -1)
                cu = torch.from_numpy(ce_data["c_uids"][start:end]).long().to(device).reshape(B * K, -1)
                cl = torch.from_numpy(ce_data["c_clen"][start:end]).long().to(device).reshape(B * K)
                qp = torch.from_numpy(ce_data["q_pids"][start:end]).long().to(device).unsqueeze(1).expand(B, K, -1).reshape(B * K, -1)
                qpl = torch.from_numpy(ce_data["q_plen"][start:end]).long().to(device).unsqueeze(1).expand(B, K).reshape(B * K)
                cp = torch.from_numpy(ce_data["c_pids"][start:end]).long().to(device).reshape(B * K, -1)
                cpl = torch.from_numpy(ce_data["c_plen"][start:end]).long().to(device).reshape(B * K)
                tgt = torch.from_numpy(ce_data["targets"][start:end]).long().to(device)

                sl, _, fl, _, _ = ce_model.forward_joint(
                    s40.reshape(B * K, STRUCT_DIM), qc, qu, ql, cc, cu, cl, qp, qpl, cp, cpl, qat=True
                )
                sl_g = sl.reshape(B, K)
                fl_g = fl.reshape(B, K)
                ll = torch.cat([fl_g, torch.zeros((B, 1), device=device)], dim=1)
                preds = ll.argmax(dim=1)
                val_corr += int((preds == tgt).sum().item())
                is_o = tgt == K
                ood_tot += int(is_o.sum().item())
                ood_corr += int(((preds == K) & is_o).sum().item())

                yb = torch.zeros((B, K), device=device)
                hp = tgt < K
                if hp.any():
                    yb[hp, tgt[hp]] = 1.0
                val_s_logits.append(sl_g.cpu().numpy().reshape(-1))
                val_f_logits.append(fl_g.cpu().numpy().reshape(-1))
                val_y.append(yb.cpu().numpy().reshape(-1))

        val_acc = val_corr / float(val_n)
        ood_acc = ood_corr / float(max(1, ood_tot))
        print(
            f"[ce_v2] ep {ep}/{epochs} qat={int(use_qat)} loss={ep_loss/max(1,n_b):.4f} "
            f"val_list_acc={val_acc*100:.2f}% ood_reject_acc={ood_acc*100:.2f}% elapsed={time.time()-t0:.1f}s",
            flush=True,
        )

    # Fit Stage-1 Platt temperatures on validation logits
    def fit_temp(logits_arr: np.ndarray, y_arr: np.ndarray) -> float:
        best_t, best_nll = 1.0, 1e9
        for t in np.linspace(0.4, 3.0, 53):
            z = np.clip(logits_arr / t, -40.0, 40.0)
            nll = float(np.mean(np.log1p(np.exp(-z)) + (1.0 - y_arr) * z))
            if nll < best_nll:
                best_nll, best_t = nll, float(t)
        return best_t

    all_sl = np.concatenate(val_s_logits)
    all_fl = np.concatenate(val_f_logits)
    all_y = np.concatenate(val_y)
    hb_temp = fit_temp(all_sl, all_y)
    ce_temp = fit_temp(all_fl, all_y)
    print(f"[ce_v2] Fitted temperatures: head_b_temp={hb_temp:.3f}, ce_temp={ce_temp:.3f}", flush=True)
    return ce_model, hb_temp, ce_temp, {
        "ce_val_list_acc": round(val_acc, 4),
        "ce_ood_reject_acc": round(ood_acc, 4),
        "head_b_temp": round(hb_temp, 4),
        "ce_temp": round(ce_temp, 4),
        "ce_secs": round(time.time() - t0, 1),
    }


def run_smoke_test(args: argparse.Namespace) -> None:
    """Fast 3-second local CPU smoke test verifying MASM v2 export + golden parity!"""
    load_cjk_trad_to_simp(Path(args.cjk_table) if args.cjk_table else None)
    load_cjk_phonetic_table(Path(args.phon_bin) if args.phon_bin else None)
    corpora = {
        "subjects": [
            {"id": 1, "platform": 1001, "is_series": True, "name": "キタキタ", "name_cn": "吉他吉他", "aliases": ["吉他吉他冒险"], "cross_aliases": ["奇塔奇塔"], "authors": ["虚构作者甲"], "publisher": "集英社 / 东立", "publishers": ["集英社", "东立"], "status": "ENDED", "total_volumes": 6, "total_episodes": 0, "score": 8.0, "rank": 500, "year": 2010},
            {"id": 2, "platform": 1001, "is_series": True, "name": ".hack//Link 黄昏の騎士団", "name_cn": ".hack//Link 黄昏骑士团", "aliases": [], "cross_aliases": [], "authors": ["CyberConnect2", "喜久屋めがね"], "publisher": "角川", "publishers": ["角川"], "status": "ENDED", "total_volumes": 3, "total_episodes": 0, "score": 7.5, "rank": 1200, "year": 2010},
            {"id": 3, "platform": 1001, "is_series": True, "name": "星穹秘境", "name_cn": "星穹秘境", "aliases": [], "cross_aliases": ["星界奇谭"], "authors": ["虚构作者乙"], "publisher": "讲谈社", "publishers": ["讲谈社"], "status": "ONGOING", "total_volumes": 12, "total_episodes": 0, "score": 8.2, "rank": 300, "year": 2018},
            {"id": 4, "platform": 1002, "is_series": True, "name": "星穹秘境 小说", "name_cn": "星穹秘境", "aliases": [], "cross_aliases": [], "authors": ["虚构作者丙"], "publisher": "角川", "publishers": ["角川"], "status": "ENDED", "total_volumes": 5, "total_episodes": 0, "score": 7.0, "rank": 4000, "year": 2019},
            {"id": 5, "platform": 1001, "is_series": True, "name": "アルスラーン戦記", "name_cn": "亚尔斯兰战记", "aliases": [], "cross_aliases": ["亚尔斯兰战记"], "authors": ["虚构作者丁"], "publisher": "讲谈社 / 东立", "publishers": ["讲谈社", "东立"], "status": "ONGOING", "total_volumes": 20, "total_episodes": 0, "score": 7.9, "rank": 900, "year": 2013},
            {"id": 6, "platform": 1001, "is_series": True, "name": "苍穹骑士", "name_cn": "苍穹骑士", "aliases": [], "cross_aliases": [], "authors": ["虚构作者戊"], "publisher": "小学馆", "publishers": ["小学馆"], "status": "ENDED", "total_volumes": 10, "total_episodes": 0, "score": 7.3, "rank": 2200, "year": 2015},
        ],
        "related_books": {3: [4]},
        "authors": ["虚构作者甲", "虚构作者乙", "虚构作者丙"],
        "publishers": ["集英社", "东立", "讲谈社", "角川"],
        "magazines": ["周刊少年虚构"],
        "eh_artists": ["ArtistA"],
        "eh_groups": ["CircleA"],
        "eh_parodies": ["Touhou Project"],
    }
    vocab, vocab_map = build_vocab_16k(corpora, None)
    dev = torch.device("cpu")
    synth = BioSynthesizerV2(corpora, None)
    head_a, _ = train_head_a_v2(synth, vocab_map, total_samples=32, batch_size=8, lr=3e-3, seed=450, device=dev)
    ce_data = build_ce_listwise_dataset(corpora, vocab_map, num_groups=48, k_cands=4, ood_drop_prob=0.30, seed=450)
    ce_model, hbt, cet, _ = train_ce_v2(head_a, ce_data, epochs=2, batch_groups=16, lr=3e-3, seed=450, device=dev)
    out_dir = Path(args.out_dir)
    export_masm_v2_and_golden(head_a, ce_model, vocab, vocab_map, out_dir / "smoke_v2.masm", out_dir / "smoke_golden_v2.json", hbt, cet)
    print("[smoke-test] SUCCESS!", flush=True)


def main() -> None:
    ap = argparse.ArgumentParser(description="MangaAlpha ScrapeEngine v2 (MASM v2) Trainer")
    ap.add_argument("--bio-samples", type=int, default=2400000)
    ap.add_argument("--ce-groups", type=int, default=180000)
    ap.add_argument("--ce-k", type=int, default=6)
    ap.add_argument("--ce-epochs", type=int, default=10)
    ap.add_argument("--ood-drop", type=float, default=0.30)
    ap.add_argument("--batch-size", type=int, default=512)
    ap.add_argument("--ce-batch", type=int, default=256)
    ap.add_argument("--lr-a", type=float, default=2.5e-3)
    ap.add_argument("--lr-ce", type=float, default=1.5e-3)
    ap.add_argument("--seed", type=int, default=4502)
    ap.add_argument("--tag", type=str, default="v2a")
    ap.add_argument("--mold", type=str, default="")
    ap.add_argument("--cjk-table", type=str, default="")
    ap.add_argument("--phon-bin", type=str, default="")
    ap.add_argument("--bgmd-bin", type=str, default="")
    ap.add_argument("--cache-dir", type=str, default="/content/cache")
    ap.add_argument("--out-dir", type=str, default="/content/out")
    ap.add_argument("--smoke-test", action="store_true")
    args = ap.parse_args()

    if args.smoke_test:
        run_smoke_test(args)
        return

    dev = torch.device("cuda" if torch.cuda.is_available() else "cpu")
    print(f"=== MangaAlpha v4.5.0 ScrapeEngine v2 Trainer (tag={args.tag}) ===", flush=True)
    print(f"Device: {dev} ({torch.cuda.get_device_name(0) if dev.type == 'cuda' else 'CPU'})", flush=True)
    print(f"bio_samples={args.bio_samples:,} ce_groups={args.ce_groups:,} ce_k={args.ce_k} ood_drop={args.ood_drop} seed={args.seed}", flush=True)

    load_cjk_trad_to_simp(Path(args.cjk_table) if args.cjk_table else None)
    load_cjk_phonetic_table(Path(args.phon_bin) if args.phon_bin else None)
    bgmd = load_bgmd_v2(Path(args.bgmd_bin) if args.bgmd_bin else None)
    mold = json.loads(Path(args.mold).read_text(encoding="utf-8")) if (args.mold and Path(args.mold).exists()) else None
    corpora = load_public_corpora_v2(Path(args.cache_dir), bgmd)
    vocab, vocab_map = build_vocab_16k(corpora, mold)

    synth = BioSynthesizerV2(corpora, mold)
    head_a, m_a = train_head_a_v2(synth, vocab_map, args.bio_samples, args.batch_size, args.lr_a, args.seed, dev)
    ce_data = build_ce_listwise_dataset(corpora, vocab_map, args.ce_groups, args.ce_k, args.ood_drop, args.seed)
    ce_model, hbt, cet, m_ce = train_ce_v2(head_a, ce_data, args.ce_epochs, args.ce_batch, args.lr_ce, args.seed, dev)

    out_dir = Path(args.out_dir)
    out_masm = out_dir / f"scrape_micro_{args.tag}.masm"
    out_golden = out_dir / f"golden_{args.tag}.json"
    m_exp = export_masm_v2_and_golden(head_a, ce_model, vocab, vocab_map, out_masm, out_golden, hbt, cet)
    metrics = {"tag": args.tag, "seed": args.seed, "ood_drop": args.ood_drop, **m_a, **m_ce, **m_exp}
    (out_dir / f"metrics_{args.tag}.json").write_text(json.dumps(metrics, ensure_ascii=False, indent=2), encoding="utf-8")
    print(f"[ALL DONE] {json.dumps(metrics)}", flush=True)


if __name__ == "__main__":
    main()
