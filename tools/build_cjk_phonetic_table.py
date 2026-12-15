#!/usr/bin/env python3
"""
Deterministic builder for MangaAlpha's compact ~25 KB CJK Mandarin + Cantonese
48-token coarse phonetic table (internal/bangumi/assets/cjk_phonetic_v2.bin.gz).

Source: Official Unicode Consortium Unihan_Readings.txt (kMandarin + kCantonese).
Zero LLM, 100% reproducible.

Binary format ("PHON" v2, gzipped):
  Header (16B): "PHON" | u32(2) | u32(base_rune=0x4E00) | u32(count=20992)
  Body:         count * uint16 LE, packed as:
                  bits 0..5   : mandarin final token (0..47; 0 = unmapped)
                  bits 6..9   : mandarin initial token (0..15; 0 = vowel-only / none)
                  bits 10..13 : cantonese coarse initial token (0..15; 0 = same as mandarin or none)
                  bits 14..15 : reserved (0)
  Trailer (4B): IEEE CRC32 (uint32 LE) over all uncompressed bytes before trailer.
"""

from __future__ import annotations

import argparse
import gzip
import io
import re
import struct
import unicodedata
import urllib.request
import zipfile
import zlib
from pathlib import Path
from typing import Dict, Tuple

UNIHAN_URL = "https://www.unicode.org/Public/UCD/latest/ucd/Unihan.zip"
USER_AGENT = "MangaAlphaPhoneticBuilder/2.0 (https://github.com/xJogger/fake-komga-115)"

BASE_RUNE = 0x4E00
RUNE_COUNT = 0x9FFF - 0x4E00 + 1  # 20,992 BMP CJK Unified Ideographs

# Must match internal/bangumi/phonetic.go and tools/colab_train_scrape_v2.py byte-for-byte!
TOK_PAD = 0
TOK_UNK = 1
TOK_K = 2
TOK_T = 3
TOK_P = 4
TOK_S = 5
TOK_J = 6
TOK_H = 7
TOK_M = 8
TOK_N = 9
TOK_R = 10
TOK_W = 11
TOK_Y = 12
TOK_F = 13
TOK_Z = 14
TOK_NG = 15

TOK_A = 16
TOK_I = 17
TOK_U = 18
TOK_E = 19
TOK_O = 20
TOK_AI = 21
TOK_EI = 22
TOK_AO = 23
TOK_OU = 24
TOK_AN = 25
TOK_EN = 26
TOK_ANG = 27
TOK_ENG = 28
TOK_IA = 29
TOK_IE = 30
TOK_IU = 31
TOK_UA = 32
TOK_UO = 33
TOK_UI = 34
TOK_IAN = 35
TOK_UAN = 36
TOK_ONG = 37

MAND_INITIALS = [
    ("zh", TOK_S), ("ch", TOK_S), ("sh", TOK_S),
    ("k", TOK_K), ("g", TOK_K),
    ("t", TOK_T), ("d", TOK_T),
    ("p", TOK_P), ("b", TOK_P),
    ("s", TOK_S), ("c", TOK_S), ("x", TOK_S),
    ("z", TOK_Z),
    ("j", TOK_J), ("q", TOK_J),
    ("h", TOK_H), ("f", TOK_F),
    ("m", TOK_M), ("n", TOK_N),
    ("r", TOK_R), ("l", TOK_R),
    ("w", TOK_W), ("y", TOK_Y),
]

CANT_INITIALS = [
    ("gw", TOK_K), ("kw", TOK_K), ("ng", TOK_NG),
    ("k", TOK_K), ("g", TOK_K),
    ("t", TOK_T), ("d", TOK_T),
    ("p", TOK_P), ("b", TOK_P),
    ("s", TOK_S), ("c", TOK_S), ("z", TOK_Z),
    ("j", TOK_Y), ("h", TOK_H), ("f", TOK_F),
    ("m", TOK_M), ("n", TOK_N), ("l", TOK_R),
    ("w", TOK_W),
]

MAND_FINALS: Dict[str, int] = {
    "a": TOK_A,
    "i": TOK_I,
    "u": TOK_U, "v": TOK_U, "ü": TOK_U,
    "e": TOK_E, "er": TOK_E,
    "o": TOK_O,
    "ai": TOK_AI,
    "ei": TOK_EI,
    "ao": TOK_AO,
    "ou": TOK_OU,
    "an": TOK_AN,
    "en": TOK_EN, "in": TOK_EN, "un": TOK_EN, "vn": TOK_EN, "ün": TOK_EN,
    "ang": TOK_ANG,
    "eng": TOK_ENG, "ing": TOK_ENG,
    "ia": TOK_IA, "iang": TOK_ANG,
    "ie": TOK_IE, "ve": TOK_IE, "üe": TOK_IE, "ue": TOK_IE,
    "iu": TOK_IU, "iou": TOK_IU, "iao": TOK_AO,
    "ua": TOK_UA, "uai": TOK_AI, "uang": TOK_ANG,
    "uo": TOK_UO,
    "ui": TOK_UI, "uei": TOK_UI,
    "ian": TOK_IAN, "van": TOK_IAN, "üan": TOK_IAN,
    "uan": TOK_UAN,
    "ong": TOK_ONG, "iong": TOK_ONG,
}


def strip_tones(pinyin: str) -> str:
    nfd = unicodedata.normalize("NFD", pinyin.lower().strip())
    out = []
    for ch in nfd:
        if unicodedata.category(ch) == "Mn":
            continue
        if "a" <= ch <= "z":
            out.append(ch)
    return "".join(out)


def parse_mandarin(raw_syllable: str) -> Tuple[int, int]:
    s = strip_tones(raw_syllable)
    if not s:
        return 0, 0
    init_tok = 0
    rest = s
    for pref, tok in MAND_INITIALS:
        if s.startswith(pref):
            init_tok = tok
            rest = s[len(pref):]
            break
    if not rest:
        # e.g. bare "y"/"w" unlikely, fallback
        return init_tok, TOK_I
    fin_tok = MAND_FINALS.get(rest)
    if fin_tok is None:
        # Fallback by leading vowel
        if rest.startswith("a"):
            fin_tok = TOK_A
        elif rest.startswith("i"):
            fin_tok = TOK_I
        elif rest.startswith("u"):
            fin_tok = TOK_U
        elif rest.startswith("e"):
            fin_tok = TOK_E
        elif rest.startswith("o"):
            fin_tok = TOK_O
        else:
            fin_tok = TOK_A
    return init_tok, fin_tok


def parse_cantonese_init(raw_syllable: str) -> int:
    s = re.sub(r"[^a-z]", "", raw_syllable.lower().strip())
    if not s:
        return 0
    for pref, tok in CANT_INITIALS:
        if s.startswith(pref):
            return tok
    return 0


def main() -> None:
    ap = argparse.ArgumentParser()
    ap.add_argument("--work-dir", default="/tmp/bgm-crosslingual-work")
    ap.add_argument("--out", default="internal/bangumi/assets/cjk_phonetic_v2.bin.gz")
    args = ap.parse_args()

    work_dir = Path(args.work_dir)
    work_dir.mkdir(parents=True, exist_ok=True)
    zip_path = work_dir / "Unihan.zip"
    if not zip_path.exists() or zip_path.stat().st_size < 1_000_000:
        print(f"[download] {UNIHAN_URL}")
        req = urllib.request.Request(UNIHAN_URL, headers={"User-Agent": USER_AGENT})
        with urllib.request.urlopen(req, timeout=120) as resp:
            zip_path.write_bytes(resp.read())

    mandarin: Dict[int, Tuple[int, int]] = {}
    cantonese_init: Dict[int, int] = {}

    with zipfile.ZipFile(zip_path, "r") as zf:
        with zf.open("Unihan_Readings.txt") as rf:
            for raw_line in rf:
                line = raw_line.decode("utf-8", errors="ignore").strip()
                if not line or line.startswith("#"):
                    continue
                parts = line.split("\t")
                if len(parts) < 3 or not parts[0].startswith("U+"):
                    continue
                cp = int(parts[0][2:], 16)
                if cp < BASE_RUNE or cp >= BASE_RUNE + RUNE_COUNT:
                    continue
                key, val = parts[1], parts[2].strip()
                if key == "kMandarin":
                    first = val.split()[0]
                    mandarin[cp] = parse_mandarin(first)
                elif key == "kHanyuPinyin" and cp not in mandarin:
                    # Format: 10015.040:qīu,qiū
                    m = re.search(r":([^,\s]+)", val)
                    if m:
                        mandarin[cp] = parse_mandarin(m.group(1))
                elif key == "kCantonese":
                    first = val.split()[0]
                    ci = parse_cantonese_init(first)
                    if ci > 0:
                        cantonese_init[cp] = ci

    packed = bytearray()
    packed.extend(b"PHON")
    packed.extend(struct.pack("<III", 2, BASE_RUNE, RUNE_COUNT))
    mapped = 0
    cant_diff = 0
    for cp in range(BASE_RUNE, BASE_RUNE + RUNE_COUNT):
        mi, mf = mandarin.get(cp, (0, 0))
        ci = cantonese_init.get(cp, 0)
        if ci == mi:
            ci = 0
        elif ci > 0 and mf > 0:
            cant_diff += 1
        if mf > 0:
            mapped += 1
        val16 = (mf & 0x3F) | ((mi & 0x0F) << 6) | ((ci & 0x0F) << 10)
        packed.extend(struct.pack("<H", val16))

    crc = zlib.crc32(packed) & 0xFFFFFFFF
    packed.extend(struct.pack("<I", crc))

    out_path = Path(args.out)
    out_path.parent.mkdir(parents=True, exist_ok=True)
    with gzip.open(out_path, "wb", compresslevel=9) as gz:
        gz.write(packed)

    print(
        f"[PHON-v2 DONE] {out_path} mapped={mapped}/{RUNE_COUNT} cant_alt_init={cant_diff} "
        f"raw={len(packed)}B gz={out_path.stat().st_size}B"
    )
    # Sanity print sample characters
    for ch in "吉他高达钢弹拉欧雷奥叮当":
        cp = ord(ch)
        mi, mf = mandarin.get(cp, (0, 0))
        ci = cantonese_init.get(cp, 0)
        print(f"  {ch} (U+{cp:04X}): mand=({mi},{mf}) cant_init={ci}")


if __name__ == "__main__":
    main()
