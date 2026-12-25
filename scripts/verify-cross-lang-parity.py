#!/usr/bin/env python3
"""Cross-language differential parity verifier (Go <-> Node.js <-> optional LuaJIT).

Executes a single-process JSONL pipeline over 2,000 deterministic samples covering:
  1. `natsort.Less` (full/halfwidth digits, ultra-long leading zeros, >uint64,
     macOS NFD kana dakuten, Romaji/Kanji mixed, empty strings)
  2. `cjk.CanonicalizeUnicode` (macOS NFD kana, halfwidth katakana + voiced marks,
     Kangxi & CJK Radicals Supplement, non-NFKC preservation of ①/½/Ⅱ/²/℃, empty)
  3. `einkimg.ParseQuery` / `Normalize` / `AppliedOps` / `EffectiveFormat` /
     `CanonicalHash` (presets, aliases, fmt=jpeg dither stripping, golden contract
     vectors, invalid-parameter rejection)
  4. `ResolveScaleAdaptiveSpatial` (Go `internal/einkimg` vs real TypeScript
     `web/reader/host/ReaderFilterTypes.ts`) + direct odd-prime pixel parity
     (`<= 2 LSB`, Go `einkimg.RenderRegion` vs JS `runSpatialPipeline`)
  5. Optional read-only LuaJIT cross-check against sibling `../mangaalpha.koplugin`
     (cleanly prints `SKIP (peer koplugin absent)` when sibling repo is absent).
"""

from __future__ import annotations

import argparse
import json
import os
from pathlib import Path
import shutil
import subprocess
import sys
import tempfile
import time
from typing import Any


class _Lcg:
    def __init__(self, seed: int = 0x4D41434C) -> None:
        self.state = seed & 0xFFFFFFFF

    def next_u32(self) -> int:
        self.state = (self.state * 1664525 + 1013904223) & 0xFFFFFFFF
        return self.state

    def choice(self, seq: list[Any] | tuple[Any, ...]) -> Any:
        return seq[self.next_u32() % len(seq)]


def _build_samples(repo_root: Path, total_samples: int) -> list[dict[str, Any]]:
    rng = _Lcg(0x4D41434C)

    # Scale domain counts proportionally when --samples differs from default 2000.
    n_natsort = max(40, (total_samples * 35) // 100)
    n_cjk = max(40, (total_samples * 35) // 100)
    n_eink = max(30, (total_samples * 20) // 100)
    n_spatial = max(20, total_samples - n_natsort - n_cjk - n_eink)
    n_odd_render = min(10, max(4, n_spatial // 20))
    n_scale = n_spatial - n_odd_render

    samples: list[dict[str, Any]] = []
    next_id = 1

    def add(item: dict[str, Any]) -> None:
        nonlocal next_id
        item["id"] = next_id
        next_id += 1
        samples.append(item)

    # ------------------------------------------------------------------
    # 1. natsort samples
    # ------------------------------------------------------------------
    fixed_natsort_pairs: list[tuple[str, str]] = [
        ("", ""),
        ("", "0"),
        ("", "a"),
        ("0", "00"),
        ("00000000000000000000000001", "1"),
        ("00000000000000000000000012", "00012"),
        ("Vol.01", "Vol.1"),
        ("Vol.2", "Vol.10"),
        ("Vol.02", "Vol.2"),
        ("第０１巻", "第1巻"),
        ("第１０巻", "第2巻"),
        ("Ch.１２３", "Ch.123"),
        ("Ch.００７", "Ch.７"),
        ("18446744073709551615", "18446744073709551616"),
        ("999999999999999999999999999", "18446744073709551615"),
        ("000999999999999999999999999", "999999999999999999999999999"),
        ("か\u3099 10", "が 2"),
        ("か\u3099", "が"),
        ("ハ\u309a 01", "パ 1"),
        ("Naruto 第10巻", "naruto 第2巻"),
        ("Boku no Hero Vol.003", "boku no hero vol.3"),
        ("進撃の巨人 0001", "進撃の巨人 10"),
        ("A1b2", "a1B10"),
        ("item-000", "item-0"),
        ("item_9_a", "item_09_b"),
        ("①巻", "②巻"),
        ("ｶﾞ 01", "ガ 1"),
    ]
    for a, b in fixed_natsort_pairs[:n_natsort]:
        add({"op": "natsort", "a": a, "b": b})

    prefixes = [
        "", "Vol.", "Ch.", "第", "Episode ", "Manga_", "Naruto ", "naruto ",
        "か\u3099", "が", "ハ\u309a", "パ", "進撃 ", "One Piece ", "ｶﾞ", "ガ",
        "Bonus-", "EXTRA ", "番外編", "①",
    ]
    num_tokens = [
        "0", "00", "00000000000000000000", "1", "01", "0001", "2", "02",
        "9", "10", "010", "99", "100", "2026", "０", "０１", "１０", "１２３",
        "18446744073709551614", "18446744073709551615", "99999999999999999999999",
        "000000000000000000000000000007", "3.5", "03.05",
    ]
    suffixes = [
        "", "巻", "話", ".cbz", "a", "A", "b", " (raw)", " [JP]",
        "か\u3099", "が", " 001", " 1", " ２", "½",
    ]
    while len([s for s in samples if s["op"] == "natsort"]) < n_natsort:
        p1 = rng.choice(prefixes)
        p2 = p1 if (rng.next_u32() % 3) != 0 else rng.choice(prefixes)
        n1 = rng.choice(num_tokens)
        n2 = rng.choice(num_tokens)
        s1 = rng.choice(suffixes)
        s2 = rng.choice(suffixes)
        add({"op": "natsort", "a": f"{p1}{n1}{s1}", "b": f"{p2}{n2}{s2}"})

    # ------------------------------------------------------------------
    # 2. cjk Unicode canonicalization samples
    # ------------------------------------------------------------------
    fixed_cjk_texts: list[str] = [
        "",
        "ASCII Only Title 123",
        "か\u3099き\u3099く\u3099け\u3099こ\u3099",
        "は\u309aひ\u309aふ\u309aへ\u309aほ\u309a",
        "ウ\u3099ワ\u3099ヲ\u3099",
        "ｶﾞｷﾞｸﾞｹﾞｺﾞｻﾞｼﾞｽﾞｾﾞｿﾞ",
        "ﾊﾟﾋﾟﾌﾟﾍﾟﾎﾟｳﾞｱｲｳｴｵ",
        "｡｢｣､･ｦｧｨｩｪｫｬｭｮｯｰ",
        "AﾞBﾟ1ﾞ2ﾟ",
        "か\u309bは\u309cA\u309bB\u309c",
        "⼀⼆⼃⼄⼅⼇⼈⼉⼊⼋⿐⿑⿒⿓⿔⿕",
        "⺎⺐⺒⺓⺛⺟⺠⺥⺪⺮⺳⺹⺺⺻⺾⻁⻂⻃⻄⻅⻆⻇⻈⻉⻊⻋⻍⻏⻑⻕⻗⻘⻙⻚⻛⻜⻝⻞⻟⻢⻣⻤⻥⻦⻧⻨⻩⻪⻫⻬⻭⻮⻯⻰⻱⻲⻳",
        "⺅⺡⺖",  # non-standalone component fragments MUST remain untouched
        "①②③ ½ ¼ Ⅱ Ⅲ ² ³ ℃ ℉ ™ № ㌀",  # non-NFKC MUST remain untouched
        "Cafe\u0301 re\u0301sume\u0301 u\u0308ber",
        "\u1100\u1161\u11A8 \u1112\u1161\u11AB",  # Hangul Jamo NFD
        "ト\u3099ラコ\u3099ンホ\u309aール ① ⿓ ｶﾞﾝﾀﾞﾑ",
        "MacOS NFD ほ\u309aけもん ⺮林 ½ Ⅱ",
    ]
    for txt in fixed_cjk_texts[:n_cjk]:
        add({"op": "cjk", "text": txt})

    cjk_frags = [
        "", " ", "Manga", "Vol.12", "０１２", "①", "½", "Ⅱ", "²", "℃",
        "か\u3099", "が", "は\u309a", "ぱ", "ウ\u3099", "ヴ", "か\u309b", "は\u309c",
        "ｶﾞ", "ﾊﾟ", "ｳﾞ", "ｱｲｳ", "｡｢｣､･", "ﾞ", "ﾟ", "ｰ",
        "⼀", "⼆", "⼈", "⼑", "⼣", "⼧", "⼼", "⼿", "⽇", "⽉", "⽊", "⽔", "⽕",
        "⿓", "⿔", "⿕", "⻄", "⻛", "⻜", "⻢", "⻤", "⻥", "⻦", "⻰", "⻳",
        "⺅", "⺡", "⺖",
        "e\u0301", "a\u0308", "o\u0302", "n\u0303",
        "\u1100\u1161", "\u1102\u1165\u11AB",
        "進撃", "鬼滅", "咒術", "龍珠",
    ]
    while len([s for s in samples if s["op"] == "cjk"]) < n_cjk:
        parts = [rng.choice(cjk_frags) for _ in range(1 + (rng.next_u32() % 6))]
        add({"op": "cjk", "text": "".join(parts)})

    # ------------------------------------------------------------------
    # 3. eink_params samples (including golden contract queries)
    # ------------------------------------------------------------------
    golden_path = repo_root / "tests" / "contracts" / "eink_offload" / "offload_presets_and_query.golden.json"
    if golden_path.is_file():
        gdoc = json.loads(golden_path.read_text(encoding="utf-8"))
        for gc in gdoc.get("cases", []):
            raw_q = str(gc.get("query") or "")
            qmap: dict[str, str] = {}
            for pair in raw_q.split("&"):
                if "=" not in pair:
                    continue
                k, v = pair.split("=", 1)
                if k == "eink_preset":
                    qmap["preset"] = v
                elif k == "resample":
                    qmap["kernel"] = v
                elif k in (
                    "w", "h", "fit", "crop", "part", "rotate", "gray",
                    "auto_levels", "levels", "gamma", "invert", "descreen",
                    "descreen_adaptive", "usm", "usm_r", "usm_t", "anti_rainbow",
                    "dither", "fmt", "q",
                ):
                    qmap[k] = v
            add({"op": "eink_params", "query": qmap})

    fixed_eink_queries: list[dict[str, str]] = [
        {"preset": "crisp_bw"},
        {"preset": "crisp_bw", "fmt": "jpeg"},
        {"preset": "crisp_bw", "fmt": "jpg"},
        {"preset": "crisp_bw", "fmt": "jpeg", "dither": "atkinson16"},
        {"preset": "crisp_bw", "gray": "0", "anti_rainbow": "1"},
        {"preset": "balanced", "kernel": "bicubic", "rotate": "-90", "w": "1200", "h": "1600"},
        {"preset": "balanced", "fit": "original", "w": "1200", "h": "1600"},
        {"preset": "fast", "descreen": "35"},
        {"preset": "fast", "descreen": "35", "descreen_adaptive": "0"},
        {"preset": "custom", "descreen": "35"},
        {"preset": "custom", "levels": "5,95,45", "gamma": "1.2", "invert": "1"},
        {"preset": "custom", "levels": "0,100,50", "gamma": "1.0"},
        {"preset": "balanced", "subrect": "10,20,400,600", "part": "left"},
        # Invalid parameter cases (both engines must return error)
        {"preset": "unknown_preset"},
        {"preset": "balanced", "rotate": "45"},
        {"preset": "balanced", "kernel": "nearest_bad"},
        {"preset": "balanced", "dither": "ordered99"},
        {"preset": "balanced", "fmt": "webp"},
        {"preset": "balanced", "levels": "80,70,50"},
        {"preset": "balanced", "gamma": "0.05"},
        {"preset": "balanced", "q": "40"},
        {"preset": "balanced", "descreen": "120"},
        {"preset": "balanced", "usm": "250"},
        {"preset": "balanced", "usm_r": "4.5"},
        {"preset": "balanced", "usm_t": "25"},
        {"preset": "balanced", "subrect": "10,20,0,100"},
        {"preset": "balanced", "fit": "stretch"},
        {"preset": "balanced", "part": "middle"},
    ]
    for qm in fixed_eink_queries:
        if len([s for s in samples if s["op"] == "eink_params"]) >= n_eink:
            break
        add({"op": "eink_params", "query": qm})

    presets = ["", "custom", "balanced", "crisp_bw", "fast"]
    kernels = ["catmullrom", "bicubic", "mitchell", "lanczos3", "spline36", "bilinear", "area"]
    dithers = ["none", "floyd16", "atkinson16", "bayer16"]
    fmts = ["auto", "png", "jpeg", "jpg"]
    fits = ["contain", "width", "height", "cover", "original"]
    parts = ["full", "left", "right"]
    rotates = ["0", "90", "180", "270", "-90"]
    bools = ["0", "1", "true", "false"]
    while len([s for s in samples if s["op"] == "eink_params"]) < n_eink:
        qm = {"preset": rng.choice(presets)}
        if rng.next_u32() % 2 == 0:
            qm["w"] = str(rng.choice([0, 600, 1072, 1264, 1404, 1872]))
            qm["h"] = str(rng.choice([0, 800, 1448, 1680, 1872, 2400]))
        if rng.next_u32() % 3 == 0:
            qm["fit"] = rng.choice(fits)
        if rng.next_u32() % 3 == 0:
            qm["crop"] = rng.choice(bools)
        if rng.next_u32() % 3 == 0:
            qm["part"] = rng.choice(parts)
        if rng.next_u32() % 4 == 0:
            qm["rotate"] = rng.choice(rotates)
        if rng.next_u32() % 2 == 0:
            qm["kernel"] = rng.choice(kernels)
        if rng.next_u32() % 2 == 0:
            qm["gray"] = rng.choice(bools)
        if rng.next_u32() % 4 == 0:
            qm["auto_levels"] = rng.choice(bools)
        if rng.next_u32() % 5 == 0:
            b = int(rng.next_u32() % 20)
            w_lvl = int(80 + (rng.next_u32() % 21))
            c = int(35 + (rng.next_u32() % 31))
            qm["levels"] = f"{b},{w_lvl},{c}"
        if rng.next_u32() % 4 == 0:
            qm["gamma"] = rng.choice(["0.8", "1.0", "1.25", "1.6"])
        if rng.next_u32() % 4 == 0:
            qm["invert"] = rng.choice(bools)
        if rng.next_u32() % 2 == 0:
            qm["descreen"] = str(rng.choice([0, 15, 20, 25, 45, 75]))
        if rng.next_u32() % 3 == 0:
            qm["descreen_adaptive"] = rng.choice(bools)
        if rng.next_u32() % 2 == 0:
            qm["usm"] = str(rng.choice([0, 20, 30, 40, 80]))
        if rng.next_u32() % 4 == 0:
            qm["usm_r"] = rng.choice(["0.5", "1.0", "1.15", "1.8"])
        if rng.next_u32() % 4 == 0:
            qm["usm_t"] = str(rng.choice([0, 2, 4, 8]))
        if rng.next_u32() % 4 == 0:
            qm["anti_rainbow"] = rng.choice(bools)
        if rng.next_u32() % 3 == 0:
            qm["dither"] = rng.choice(dithers)
        if rng.next_u32() % 2 == 0:
            qm["fmt"] = rng.choice(fmts)
        if rng.next_u32() % 3 == 0:
            qm["q"] = str(rng.choice([70, 82, 85, 92]))
        if rng.next_u32() % 7 == 0:
            qm["subrect"] = f"{rng.next_u32() % 50},{rng.next_u32() % 50},{100 + rng.next_u32() % 300},{100 + rng.next_u32() % 300}"
        add({"op": "eink_params", "query": qm})

    # ------------------------------------------------------------------
    # 4. scale_adaptive geometry samples (Go einkimg vs real ReaderFilterTypes.ts)
    # ------------------------------------------------------------------
    primes = [
        7, 11, 13, 17, 19, 23, 29, 31, 37, 41, 43, 47, 53, 59, 61, 67, 71, 73,
        79, 83, 89, 97, 101, 127, 137, 199, 241, 659, 777, 1023, 1403, 1871, 2053,
    ]
    fixed_scale = [
        (1200, 1600, 1200, 1600, 25, 40, True),
        (1200, 1600, 1056, 1408, 25, 40, True),
        (1000, 1000, 850, 850, 25, 40, True),
        (1000, 1000, 800, 800, 25, 40, True),
        (1000, 1000, 720, 720, 25, 40, True),
        (1000, 1000, 550, 550, 25, 40, True),
        (2400, 3200, 1128, 1504, 25, 40, True),
        (19, 1023, 13, 697, 25, 40, True),
        (777, 31, 419, 17, 20, 30, True),
        (1403, 1871, 659, 879, 25, 40, True),
        (61, 2053, 37, 1249, 25, 35, True),
        (1200, 1600, 1200, 1600, 25, 40, False),
    ]
    for sw, sh, dw, dh, ds, usm, adap in fixed_scale[:n_scale]:
        add({
            "op": "scale_adaptive",
            "srcW": sw, "srcH": sh, "dstW": dw, "dstH": dh,
            "descreen": ds, "usm": usm, "adaptive": adap,
        })
    while len([s for s in samples if s["op"] == "scale_adaptive"]) < n_scale:
        sw = rng.choice(primes)
        sh = rng.choice(primes)
        r = 0.11 + (rng.next_u32() % 2390) / 1000.0
        dw = max(2, int(round(sw * r)))
        dh = max(2, int(round(sh * r)))
        add({
            "op": "scale_adaptive",
            "srcW": sw, "srcH": sh, "dstW": dw, "dstH": dh,
            "descreen": rng.choice([0, 15, 20, 25, 40, 55, 100]),
            "usm": rng.choice([0, 20, 30, 40, 85, 150]),
            "adaptive": (rng.next_u32() % 5) != 0,
        })

    # ------------------------------------------------------------------
    # 5. odd_prime_render direct Go <-> JS pixel parity samples (<= 2 LSB)
    # ------------------------------------------------------------------
    odd_render_cases = [
        (19, 1023, 13, 697, "mitchell", 25, 40, True, 1),
        (777, 31, 419, 17, "lanczos3", 20, 30, True, 2),
        (61, 509, 37, 311, "spline36", 25, 35, True, 4),
        (97, 131, 53, 71, "catmullrom", 20, 30, True, 5),
        (113, 89, 83, 67, "bilinear", 25, 40, True, 6),
        (137, 101, 61, 47, "area", 25, 40, True, 7),
        (73, 127, 109, 191, "mitchell", 25, 40, True, 8),
        (149, 107, 43, 31, "lanczos3", 40, 40, True, 9),
        (83, 179, 79, 173, "spline36", 25, 40, True, 10),
        (103, 97, 59, 53, "mitchell", 0, 30, False, 11),
    ]
    for sw, sh, dw, dh, kn, ds, usm, adap, seed in odd_render_cases[:n_odd_render]:
        add({
            "op": "odd_prime_render",
            "srcW": sw, "srcH": sh, "dstW": dw, "dstH": dh,
            "kernel": kn, "descreen": ds, "usm": usm, "adaptive": adap, "seed": seed,
        })

    assert len(samples) == total_samples, f"sample count mismatch: {len(samples)} != {total_samples}"
    return samples


NODE_EVALUATOR_JS = r"""
const fs = require('node:fs');
const path = require('node:path');
const crypto = require('node:crypto');
const { pathToFileURL } = require('node:url');

const repoRoot = process.argv[2];
const inPath = process.argv[3];
const outPath = process.argv[4];

// Exact Unicode General Category Nd check matching Go `unicode.IsDigit`.
const RE_ND = /^\p{Nd}$/u;

function parseUint64Go(str) {
  // Matches Go `strconv.ParseUint(s, 10, 64)` ignoring error:
  // - Non-ASCII digits return 0n
  // - Overflow > 2^64-1 clamps to 18446744073709551615n (MaxUint64)
  if (!/^[0-9]+$/.test(str)) return 0n;
  const maxU64 = 18446744073709551615n;
  let acc = 0n;
  for (let i = 0; i < str.length; i += 1) {
    acc = acc * 10n + BigInt(str.charCodeAt(i) - 48);
    if (acc > maxU64) return maxU64;
  }
  return acc;
}

function natsortLess(a, b) {
  const ar = Array.from(a.toLowerCase());
  const br = Array.from(b.toLowerCase());
  for (let i = 0, j = 0; i < ar.length && j < br.length; ) {
    if (RE_ND.test(ar[i]) && RE_ND.test(br[j])) {
      let ai = i;
      let aj = j;
      while (ai < ar.length && RE_ND.test(ar[ai])) ai += 1;
      while (aj < br.length && RE_ND.test(br[aj])) aj += 1;
      const an = parseUint64Go(ar.slice(i, ai).join(''));
      const bn = parseUint64Go(br.slice(j, aj).join(''));
      if (an !== bn) return an < bn;
      if (ai - i !== aj - j) return ai - i < aj - j;
      i = ai;
      j = aj;
      continue;
    }
    if (ar[i] !== br[j]) return ar[i].codePointAt(0) < br[j].codePointAt(0);
    i += 1;
    j += 1;
    if (i === ar.length || j === br.length) return ar.length < br.length;
  }
  return ar.length < br.length;
}

// Halfwidth Katakana table (U+FF61..U+FF9F), 1:1 with internal/cjk/unicode_norm.go.
const HW_KATAKANA = [
  0x3002, 0x300C, 0x300D, 0x3001, 0x30FB,
  0x30F2, 0x30A1, 0x30A3, 0x30A5, 0x30A7, 0x30A9, 0x30E3, 0x30E5, 0x30E7, 0x30C3,
  0x30FC,
  0x30A2, 0x30A4, 0x30A6, 0x30A8, 0x30AA,
  0x30AB, 0x30AD, 0x30AF, 0x30B1, 0x30B3,
  0x30B5, 0x30B7, 0x30B9, 0x30BB, 0x30BD,
  0x30BF, 0x30C1, 0x30C4, 0x30C6, 0x30C8,
  0x30CA, 0x30CB, 0x30CC, 0x30CD, 0x30CE,
  0x30CF, 0x30D2, 0x30D5, 0x30D8, 0x30DB,
  0x30DE, 0x30DF, 0x30E0, 0x30E1, 0x30E2,
  0x30E4, 0x30E6, 0x30E8,
  0x30E9, 0x30EA, 0x30EB, 0x30EC, 0x30ED,
  0x30EF, 0x30F3,
  0x309B, 0x309C,
];

const KANGXI_TO_HAN = [
  0x4E00, 0x4E28, 0x4E36, 0x4E3F, 0x4E59, 0x4E85, 0x4E8C, 0x4EA0,
  0x4EBA, 0x513F, 0x5165, 0x516B, 0x5182, 0x5196, 0x51AB, 0x51E0,
  0x51F5, 0x5200, 0x529B, 0x52F9, 0x5315, 0x531A, 0x5338, 0x5341,
  0x535C, 0x5369, 0x5382, 0x53B6, 0x53C8, 0x53E3, 0x56D7, 0x571F,
  0x58EB, 0x5902, 0x590A, 0x5915, 0x5927, 0x5973, 0x5B50, 0x5B80,
  0x5BF8, 0x5C0F, 0x5C22, 0x5C38, 0x5C6E, 0x5C71, 0x5DDB, 0x5DE5,
  0x5DF1, 0x5DFE, 0x5E72, 0x5E7A, 0x5E7F, 0x5EF4, 0x5EFE, 0x5F0B,
  0x5F13, 0x5F50, 0x5F61, 0x5F73, 0x5FC3, 0x6208, 0x6236, 0x624B,
  0x652F, 0x6534, 0x6587, 0x6597, 0x65A4, 0x65B9, 0x65E0, 0x65E5,
  0x66F0, 0x6708, 0x6728, 0x6B20, 0x6B62, 0x6B79, 0x6BB3, 0x6BCB,
  0x6BD4, 0x6BDB, 0x6C0F, 0x6C14, 0x6C34, 0x706B, 0x722A, 0x7236,
  0x723B, 0x723F, 0x7247, 0x7259, 0x725B, 0x72AC, 0x7384, 0x7389,
  0x74DC, 0x74E6, 0x7518, 0x751F, 0x7528, 0x7530, 0x758B, 0x7592,
  0x7676, 0x767D, 0x76AE, 0x76BF, 0x76EE, 0x77DB, 0x77E2, 0x77F3,
  0x793A, 0x79B8, 0x79BE, 0x7A74, 0x7ACB, 0x7AF9, 0x7C73, 0x7CF8,
  0x7F36, 0x7F51, 0x7F8A, 0x7FBD, 0x8001, 0x800C, 0x8012, 0x8033,
  0x807F, 0x8089, 0x81E3, 0x81EA, 0x81F3, 0x81FC, 0x820C, 0x821B,
  0x821F, 0x826E, 0x8272, 0x8278, 0x864D, 0x866B, 0x8840, 0x884C,
  0x8863, 0x897E, 0x898B, 0x89D2, 0x8A00, 0x8C37, 0x8C46, 0x8C55,
  0x8C78, 0x8C9D, 0x8D64, 0x8D70, 0x8DB3, 0x8EAB, 0x8ECA, 0x8F9B,
  0x8FB0, 0x8FB5, 0x9091, 0x9149, 0x91C6, 0x91CC, 0x91D1, 0x9577,
  0x9580, 0x961C, 0x96B6, 0x96B9, 0x96E8, 0x9751, 0x975E, 0x9762,
  0x9769, 0x97CB, 0x97ED, 0x97F3, 0x9801, 0x98A8, 0x98DB, 0x98DF,
  0x9996, 0x9999, 0x99AC, 0x9AA8, 0x9AD8, 0x9ADF, 0x9B25, 0x9B2F,
  0x9B32, 0x9B3C, 0x9B5A, 0x9CE5, 0x9E75, 0x9E7F, 0x9EA5, 0x9EBB,
  0x9EC3, 0x9ECD, 0x9ED1, 0x9EF9, 0x9EFD, 0x9F0E, 0x9F13, 0x9F20,
  0x9F3B, 0x9F4A, 0x9F52, 0x9F8D, 0x9F9C, 0x9FA0,
];

const RADICAL_SUPP = new Map([
  [0x2E8E, 0x5140], [0x2E90, 0x5C22], [0x2E92, 0x5DF3], [0x2E93, 0x5E7A],
  [0x2E9B, 0x65E1], [0x2E9F, 0x6BCD], [0x2EA0, 0x6C11], [0x2EA5, 0x722A],
  [0x2EAA, 0x758B], [0x2EAE, 0x7AF9], [0x2EB3, 0x7F51], [0x2EB9, 0x8001],
  [0x2EBA, 0x807F], [0x2EBB, 0x807F], [0x2EBE, 0x8278], [0x2EC1, 0x864E],
  [0x2EC2, 0x8863], [0x2EC3, 0x8980], [0x2EC4, 0x897F], [0x2EC5, 0x89C1],
  [0x2EC6, 0x89D2], [0x2EC7, 0x89D2], [0x2EC8, 0x8BA0], [0x2EC9, 0x8D1D],
  [0x2ECA, 0x8DB3], [0x2ECB, 0x8F66], [0x2ECD, 0x8FB6], [0x2ECF, 0x9091],
  [0x2ED1, 0x9577], [0x2ED5, 0x961C], [0x2ED7, 0x96E8], [0x2ED8, 0x9752],
  [0x2ED9, 0x97E6], [0x2EDA, 0x9875], [0x2EDB, 0x98CE], [0x2EDC, 0x98DE],
  [0x2EDD, 0x98DF], [0x2EDE, 0x98DF], [0x2EDF, 0x98DF], [0x2EE2, 0x9A6C],
  [0x2EE3, 0x9AA8], [0x2EE4, 0x9B3C], [0x2EE5, 0x9C7C], [0x2EE6, 0x9E1F],
  [0x2EE7, 0x5364], [0x2EE8, 0x9EA6], [0x2EE9, 0x9EC4], [0x2EEA, 0x9EFE],
  [0x2EEB, 0x9F50], [0x2EEC, 0x9F50], [0x2EED, 0x9F7F], [0x2EEE, 0x9F7F],
  [0x2EEF, 0x7ADC], [0x2EF0, 0x9F99], [0x2EF1, 0x9F9F], [0x2EF2, 0x9F9F],
  [0x2EF3, 0x9F9F],
]);

const DAKUTEN_BASES = new Set(Array.from('かきくけこさしすせそたちつてとはひふへほうゝカキクケコサシスセソタチツテトハヒフヘホウワヰヱヲヽ'));
const HANDAKUTEN_BASES = new Set(Array.from('はひふへほハヒフヘホ'));

function canonicalizeUnicode(input) {
  let stepA = '';
  let prev = '';
  for (const ch of input) {
    const cp = ch.codePointAt(0);
    if (cp === 0xFF9E || cp === 0x309B) {
      if (DAKUTEN_BASES.has(prev)) stepA += '\u3099';
      else if (cp === 0xFF9E) stepA += '\u309B';
      else stepA += ch;
      prev = '';
    } else if (cp === 0xFF9F || cp === 0x309C) {
      if (HANDAKUTEN_BASES.has(prev)) stepA += '\u309A';
      else if (cp === 0xFF9F) stepA += '\u309C';
      else stepA += ch;
      prev = '';
    } else if (cp >= 0xFF61 && cp <= 0xFF9D) {
      const mapped = String.fromCodePoint(HW_KATAKANA[cp - 0xFF61]);
      stepA += mapped;
      prev = mapped;
    } else {
      stepA += ch;
      prev = ch;
    }
  }
  const stepB = stepA.normalize('NFC');
  let out = '';
  for (const ch of stepB) {
    const cp = ch.codePointAt(0);
    if (cp >= 0x2F00 && cp <= 0x2FD5) out += String.fromCodePoint(KANGXI_TO_HAN[cp - 0x2F00]);
    else if (RADICAL_SUPP.has(cp)) out += String.fromCodePoint(RADICAL_SUPP.get(cp));
    else out += ch;
  }
  return out;
}

const F64_BUF = new ArrayBuffer(8);
const F64_VIEW = new DataView(F64_BUF);
function float64BitsStr(v) {
  F64_VIEW.setFloat64(0, v, false);
  return F64_VIEW.getBigUint64(0, false).toString(10);
}

function parseBoolFlag(raw) {
  const s = String(raw).trim().toLowerCase();
  if (s === '1' || s === 'true' || s === 'yes' || s === 'on') return true;
  if (s === '0' || s === 'false' || s === 'no' || s === 'off') return false;
  throw new Error(`invalid bool ${raw}`);
}

function parseIntStrict(raw) {
  const s = String(raw).trim();
  if (!/^[+-]?[0-9]+$/.test(s)) throw new Error(`invalid int ${raw}`);
  const v = Number(s);
  if (!Number.isSafeInteger(v)) throw new Error(`invalid int ${raw}`);
  return v;
}

function parseFloatStrict(raw) {
  const s = String(raw).trim();
  if (s === '' || !Number.isFinite(Number(s))) throw new Error(`invalid float ${raw}`);
  return Number(s);
}

function expandPresetJs(name) {
  const n = String(name || '').trim().toLowerCase();
  const base = {
    preset: 'custom', width: 0, height: 0, fit: 'contain', crop: false, part: 'full', subrect: null,
    rotate: 0, kernel: 'catmullrom', gray: false, autoLevels: false,
    levels: { black: 0, white: 100, center: 50 }, gamma: 1.0, invert: false,
    descreen: 0, descreenAdaptive: false, usm: 0, usmR: 1.0, usmT: 4,
    antiRainbow: false, dither: 'none', format: 'auto', quality: 85,
  };
  if (n === '' || n === 'custom') return base;
  if (n === 'balanced') {
    return { ...base, preset: 'balanced', crop: true, gray: true, autoLevels: true, kernel: 'mitchell', descreen: 20, descreenAdaptive: true, usm: 30, usmR: 1.10 };
  }
  if (n === 'crisp_bw') {
    return { ...base, preset: 'crisp_bw', crop: true, gray: true, autoLevels: true, kernel: 'mitchell', descreen: 25, descreenAdaptive: true, usm: 40, usmR: 1.15, dither: 'floyd16' };
  }
  if (n === 'fast') {
    return { ...base, preset: 'fast', crop: true, gray: true, autoLevels: true, kernel: 'catmullrom', quality: 82 };
  }
  throw new Error(`unknown preset ${name}`);
}

function evalEinkParamsJs(query) {
  try {
    const get = (k) => (query && Object.prototype.hasOwnProperty.call(query, k) ? String(query[k]).trim() : '');
    const p = expandPresetJs(get('preset'));
    if (get('w')) p.width = parseIntStrict(get('w'));
    if (get('h')) p.height = parseIntStrict(get('h'));
    if (get('fit')) p.fit = get('fit');
    if (get('crop')) p.crop = parseBoolFlag(get('crop'));
    if (get('part')) p.part = get('part');
    if (get('subrect')) {
      const parts = get('subrect').split(',');
      if (parts.length !== 4) throw new Error('invalid subrect');
      const v = parts.map(parseIntStrict);
      p.subrect = { x: v[0], y: v[1], w: v[2], h: v[3] };
    }
    if (get('rotate')) p.rotate = parseIntStrict(get('rotate'));
    if (get('kernel')) p.kernel = get('kernel');
    if (get('gray')) p.gray = parseBoolFlag(get('gray'));
    if (get('auto_levels')) p.autoLevels = parseBoolFlag(get('auto_levels'));
    if (get('levels')) {
      const parts = get('levels').split(',');
      if (parts.length !== 2 && parts.length !== 3) throw new Error('invalid levels');
      p.levels = {
        black: parseFloatStrict(parts[0]),
        white: parseFloatStrict(parts[1]),
        center: parts.length === 3 ? parseFloatStrict(parts[2]) : 50.0,
      };
    }
    if (get('gamma')) p.gamma = parseFloatStrict(get('gamma'));
    if (get('invert')) p.invert = parseBoolFlag(get('invert'));
    let explicitDescreen = false;
    if (get('descreen')) {
      p.descreen = parseIntStrict(get('descreen'));
      explicitDescreen = true;
    }
    let explicitAdaptive = false;
    if (get('descreen_adaptive')) {
      p.descreenAdaptive = parseBoolFlag(get('descreen_adaptive'));
      explicitAdaptive = true;
    }
    if (p.preset !== 'custom' && explicitDescreen && !explicitAdaptive && p.descreen > 0) {
      p.descreenAdaptive = true;
    }
    if (get('usm')) p.usm = parseIntStrict(get('usm'));
    if (get('usm_r')) p.usmR = parseFloatStrict(get('usm_r'));
    if (get('usm_t')) p.usmT = parseIntStrict(get('usm_t'));
    if (get('anti_rainbow')) p.antiRainbow = parseBoolFlag(get('anti_rainbow'));
    let explicitDither = false;
    if (get('dither')) {
      p.dither = get('dither');
      explicitDither = true;
    }
    if (get('fmt')) p.format = get('fmt');
    if (get('q')) p.quality = parseIntStrict(get('q'));
    if (!explicitDither) {
      const f = p.format.trim().toLowerCase();
      if (f === 'jpeg' || f === 'jpg') p.dither = 'none';
    }

    // Normalize + validate (1:1 with internal/einkimg/params.go).
    if (p.width < 0 || p.width > 32768 || p.height < 0 || p.height > 32768) throw new Error('bad dims');
    const fitL = p.fit.trim().toLowerCase();
    if (!['', 'contain', 'width', 'height', 'cover', 'original'].includes(fitL)) throw new Error('bad fit');
    p.fit = fitL || 'contain';
    const partL = p.part.trim().toLowerCase();
    if (!['', 'full', 'left', 'right'].includes(partL)) throw new Error('bad part');
    p.part = partL || 'full';
    if (p.subrect) {
      if (p.subrect.x < 0 || p.subrect.y < 0 || p.subrect.w <= 0 || p.subrect.h <= 0 || p.subrect.w > 32768 || p.subrect.h > 32768) {
        throw new Error('bad subrect');
      }
    }
    if (p.rotate === -90) p.rotate = 270;
    if (![0, 90, 180, 270].includes(p.rotate)) throw new Error('bad rotate');
    const knL = p.kernel.trim().toLowerCase();
    if (knL === '' || knL === 'catmullrom' || knL === 'bicubic') p.kernel = 'catmullrom';
    else if (['mitchell', 'lanczos3', 'spline36', 'bilinear', 'area'].includes(knL)) p.kernel = knL;
    else throw new Error('bad kernel');

    if (p.levels.black === 0 && p.levels.white === 0 && p.levels.center === 0) {
      p.levels = { black: 0, white: 100, center: 50 };
    } else {
      if (p.levels.black < 0 || p.levels.black > 95 || p.levels.white < 5 || p.levels.white > 100 ||
          p.levels.white < p.levels.black + 5 || p.levels.center < 5 || p.levels.center > 95) {
        throw new Error('bad levels');
      }
      if (p.levels.black === 0) p.levels.black = 0;
    }
    if (p.gamma === 0) p.gamma = 1.0;
    if (p.gamma < 0.1 || p.gamma > 10.0) throw new Error('bad gamma');
    if (Math.abs(p.gamma - 1.0) <= 1e-9) p.gamma = 1.0;
    if (p.descreen < 0 || p.descreen > 100) throw new Error('bad descreen');
    if (p.usm < 0 || p.usm > 200) throw new Error('bad usm');
    if (p.usmR === 0) p.usmR = 1.0;
    if (p.usmR < 0.3 || p.usmR > 3.0) throw new Error('bad usm_r');
    if (p.usmT < 0 || p.usmT > 20) throw new Error('bad usm_t');

    const dithL = p.dither.trim().toLowerCase();
    if (dithL === '' || dithL === 'none') p.dither = 'none';
    else if (['floyd16', 'atkinson16', 'bayer16'].includes(dithL)) p.dither = dithL;
    else throw new Error('bad dither');

    const fmtL = p.format.trim().toLowerCase();
    if (fmtL === '' || fmtL === 'auto') p.format = 'auto';
    else if (fmtL === 'png') p.format = 'png';
    else if (fmtL === 'jpeg' || fmtL === 'jpg') p.format = 'jpeg';
    else throw new Error('bad fmt');

    if (p.quality === 0) p.quality = 85;
    if (p.quality < 50 || p.quality > 95) throw new Error('bad quality');

    const effFormat = p.format === 'png' ? 'png' : p.format === 'jpeg' ? 'jpeg' : (p.gray && p.dither !== 'none' ? 'png' : 'jpeg');
    const levelsIdentity = Math.abs(p.levels.black) <= 1e-6 && Math.abs(p.levels.white - 100) <= 1e-6 && Math.abs(p.levels.center - 50) <= 1e-6;
    const appliedOps = {
      cropped: p.crop || p.part !== 'full' || p.subrect !== null,
      rotated: p.rotate !== 0,
      filtered: p.gray || p.autoLevels || !levelsIdentity || Math.abs(p.gamma - 1.0) > 1e-6 || p.invert || p.descreen > 0 || p.usm > 0 || p.antiRainbow,
      fitted: (p.width > 0 || p.height > 0) && p.fit !== 'original',
      dithered: p.gray && p.dither !== 'none',
    };

    const effDither = p.gray ? p.dither : 'none';
    const effAntiRainbow = !p.gray && p.antiRainbow;
    const effQuality = effFormat === 'jpeg' ? p.quality : 0;
    const effUsmRadBits = p.usm > 0 ? float64BitsStr(p.usmR) : '0';
    const effUsmThresh = p.usm > 0 ? p.usmT : 0;
    const effW = p.fit === 'original' ? 0 : p.width;
    const effH = p.fit === 'original' ? 0 : p.height;
    const subJson = p.subrect ? `{"x":${p.subrect.x},"y":${p.subrect.y},"w":${p.subrect.w},"h":${p.subrect.h}}` : 'null';
    const canonicalJson =
      `{"V":"einkimg-v2","Preset":${JSON.stringify(p.preset)},"W":${effW},"H":${effH},"Fit":${JSON.stringify(p.fit)},` +
      `"Crop":${p.crop},"Part":${JSON.stringify(p.part)},"Subrect":${subJson},"Rotate":${p.rotate},` +
      `"Kernel":${JSON.stringify(p.kernel)},"Gray":${p.gray},"AutoLevels":${p.autoLevels},` +
      `"LvlB":${float64BitsStr(p.levels.black)},"LvlW":${float64BitsStr(p.levels.white)},"LvlC":${float64BitsStr(p.levels.center)},` +
      `"Gamma":${float64BitsStr(p.gamma)},"Invert":${p.invert},"Descreen":${p.descreen},"DescreenAdaptive":${p.descreenAdaptive},` +
      `"USMAmount":${p.usm},"USMRadius":${effUsmRadBits},"USMThreshold":${effUsmThresh},"AntiRainbow":${effAntiRainbow},` +
      `"Dither":${JSON.stringify(effDither)},"Format":${JSON.stringify(effFormat)},"Quality":${effQuality}}`;
    const canonicalHash = crypto.createHash('sha256').update(canonicalJson).digest('hex');

    return {
      preset: p.preset,
      kernel: p.kernel,
      dither: p.dither,
      format: effFormat,
      gray: p.gray,
      descreen: p.descreen,
      descreenAdaptive: p.descreenAdaptive,
      usm: p.usm,
      antiRainbow: p.antiRainbow,
      appliedOps,
      canonicalHash,
    };
  } catch (err) {
    return { error: String(err && err.message ? err.message : err) };
  }
}

function buildOddPrimeRgbaJs(w, h, seed) {
  const buf = new Uint8Array(w * h * 4);
  const denX = Math.max(1, w - 1);
  const denY = Math.max(1, h - 1);
  const clamp = (v) => (v <= 0 ? 0 : v >= 255 ? 255 : Math.round(v));
  for (let y = 0; y < h; y += 1) {
    const fy = y / denY;
    for (let x = 0; x < w; x += 1) {
      const fx = x / denX;
      const phase = (x * 37 + y * 91 + seed * 131) & 0xff;
      let r = clamp(30 + 180 * fx + 30 * Math.sin((x + y + seed) * 0.35));
      let g = clamp(25 + 190 * fy + 25 * Math.cos((x * 2 - y + seed) * 0.27));
      let b = clamp(40 + 140 * 0.5 * (fx + fy) + (phase % 32));
      if ((x + y + seed) % 17 === 0) {
        r = 18;
        g = 22;
        b = 26;
      }
      const off = (y * w + x) * 4;
      buf[off] = r;
      buf[off + 1] = g;
      buf[off + 2] = b;
      buf[off + 3] = 255;
    }
  }
  return buf;
}

(async () => {
  const filterTypesUrl = pathToFileURL(path.join(repoRoot, 'web/reader/host/ReaderFilterTypes.ts')).href;
  const { resolveScaleAdaptiveSpatial } = await import(filterTypesUrl);
  const { runSpatialPipeline, rgbaBytesToHex } = require(path.join(repoRoot, 'scripts/export-filter-golden.cjs'));

  const lines = fs.readFileSync(inPath, 'utf8').split('\n').filter(Boolean);
  const outLines = [];
  for (const line of lines) {
    const r = JSON.parse(line);
    const resp = { id: r.id, op: r.op };
    if (r.op === 'natsort') {
      resp.lessAB = natsortLess(r.a, r.b);
      resp.lessBA = natsortLess(r.b, r.a);
    } else if (r.op === 'cjk') {
      resp.canonical = canonicalizeUnicode(r.text);
      resp.idempotent = canonicalizeUnicode(resp.canonical) === resp.canonical;
    } else if (r.op === 'eink_params') {
      Object.assign(resp, evalEinkParamsJs(r.query));
    } else if (r.op === 'scale_adaptive') {
      const res = resolveScaleAdaptiveSpatial(r.srcW, r.srcH, r.dstW, r.dstH, r.descreen, r.usm, r.adaptive);
      resp.effSigma = res.effSigma;
      resp.hasDescreen = res.hasDescreen;
      resp.effUSM = res.effUSM;
    } else if (r.op === 'odd_prime_render') {
      const src = buildOddPrimeRgbaJs(r.srcW, r.srcH, r.seed);
      const interp = r.kernel === 'catmullrom' ? 'bicubic' : r.kernel;
      const out = runSpatialPipeline(
        src,
        r.srcW,
        r.srcH,
        r.dstW,
        r.dstH,
        {
          enabled: true,
          interpolation: interp,
          descreen: r.descreen,
          scaleAdaptive: r.adaptive,
          dotKeep: false,
          sharpenEnabled: r.usm > 0,
          sharpenAmount: r.usm,
          sharpenRadius: 1.2,
          sharpenThreshold: 0,
        },
        resolveScaleAdaptiveSpatial,
      );
      resp.rgbaHex = rgbaBytesToHex(out);
    } else {
      throw new Error(`unknown op ${r.op}`);
    }
    outLines.push(JSON.stringify(resp));
  }
  fs.writeFileSync(outPath, `${outLines.join('\n')}\n`, 'utf8');
})().catch((err) => {
  console.error(err);
  process.exit(1);
});
"""


LUA_KOPLUGIN_CHECK = r"""
local repo = arg[1]
package.path = repo .. "/?.lua;" .. repo .. "/?/init.lua;" .. package.path
local ok, offload = pcall(require, "reader.offload_client")
if not ok then
    ok, offload = pcall(require, "offload_client")
end
if not ok then
    io.stderr:write("LuaJIT failed to load offload_client.lua: " .. tostring(offload) .. "\n")
    os.exit(1)
end
if type(offload) ~= "table" then
    io.stderr:write("offload_client.lua did not return a table\n")
    os.exit(1)
end
if type(offload.parseCapabilities) == "function" and type(offload.normalizeOffloadConfig) == "function" then
    local caps = offload.parseCapabilities({
        eink_offload_v1 = { enabled = true, version = 1, pipeline_rev = 2, max_edge = 3200, max_pixels = 24000000 }
    })
    assert(caps and caps.offload_enabled == true and caps.version == 1 and caps.pipeline_rev == 2, "parseCapabilities mismatch")
    local cfg = offload.normalizeOffloadConfig({
        mode = "crisp_bw",
        anti_moire = "auto",
        dither = "atkinson16",
        sharpen = "standard",
    })
    assert(cfg and cfg.mode == "crisp_bw" and cfg.dither == "atkinson16", "normalizeOffloadConfig mismatch")
end
print("LUAJIT_KOPLUGIN_OK")
"""


def _compare_results(
    samples: list[dict[str, Any]],
    go_map: dict[int, dict[str, Any]],
    js_map: dict[int, dict[str, Any]],
) -> tuple[dict[str, int], list[str], int]:
    counts: dict[str, int] = {}
    mismatches: list[str] = []
    max_pixel_diff = 0

    for s in samples:
        sid = int(s["id"])
        op = str(s["op"])
        counts[op] = counts.get(op, 0) + 1
        gr = go_map.get(sid)
        jr = js_map.get(sid)
        if gr is None or jr is None:
            mismatches.append(f"id={sid} ({op}): missing output (go={gr is not None}, js={jr is not None})")
            continue

        if op == "natsort":
            if gr.get("lessAB") != jr.get("lessAB") or gr.get("lessBA") != jr.get("lessBA"):
                mismatches.append(
                    f"id={sid} natsort ({s['a']!r}, {s['b']!r}): "
                    f"go=({gr.get('lessAB')},{gr.get('lessBA')}) js=({jr.get('lessAB')},{jr.get('lessBA')})"
                )
        elif op == "cjk":
            if gr.get("canonical") != jr.get("canonical") or not jr.get("idempotent", False):
                mismatches.append(
                    f"id={sid} cjk ({s['text']!r}): "
                    f"go={gr.get('canonical')!r} js={jr.get('canonical')!r} idempotent={jr.get('idempotent')}"
                )
        elif op == "eink_params":
            g_err = bool(gr.get("error"))
            j_err = bool(jr.get("error"))
            if g_err != j_err:
                mismatches.append(f"id={sid} eink_params ({s['query']}): go_err={gr.get('error')!r} js_err={jr.get('error')!r}")
            elif not g_err:
                for key in (
                    "preset", "kernel", "dither", "format", "gray", "descreen",
                    "descreenAdaptive", "usm", "antiRainbow", "appliedOps", "canonicalHash",
                ):
                    if gr.get(key) != jr.get(key):
                        mismatches.append(
                            f"id={sid} eink_params.{key} ({s['query']}): go={gr.get(key)!r} js={jr.get(key)!r}"
                        )
                        break
        elif op == "scale_adaptive":
            if (
                gr.get("hasDescreen") != jr.get("hasDescreen")
                or int(gr.get("effUSM", -1)) != int(jr.get("effUSM", -2))
                or abs(float(gr.get("effSigma", 0.0)) - float(jr.get("effSigma", 0.0))) > 1e-9
            ):
                mismatches.append(
                    f"id={sid} scale_adaptive ({s}): go={gr} js={jr}"
                )
        elif op == "odd_prime_render":
            g_hex = str(gr.get("rgbaHex") or "")
            j_hex = str(jr.get("rgbaHex") or "")
            if not g_hex or len(g_hex) != len(j_hex):
                mismatches.append(
                    f"id={sid} odd_prime_render ({s['srcW']}x{s['srcH']}->{s['dstW']}x{s['dstH']}): "
                    f"len mismatch go={len(g_hex)} js={len(j_hex)}"
                )
                continue
            gb = bytes.fromhex(g_hex)
            jb = bytes.fromhex(j_hex)
            case_max = 0
            for idx in range(len(gb)):
                d = abs(gb[idx] - jb[idx])
                if d > case_max:
                    case_max = d
            if case_max > max_pixel_diff:
                max_pixel_diff = case_max
            if case_max > 2:
                mismatches.append(
                    f"id={sid} odd_prime_render ({s['srcW']}x{s['srcH']}->{s['dstW']}x{s['dstH']} {s['kernel']}): "
                    f"maxAbsDiff={case_max} > 2 LSB"
                )
        else:
            mismatches.append(f"id={sid}: unknown op {op}")

    return counts, mismatches, max_pixel_diff


def main() -> int:
    parser = argparse.ArgumentParser(description="Cross-language differential parity verifier (Go <-> Node.js <-> optional LuaJIT).")
    parser.add_argument("--repo", default=str(Path(__file__).resolve().parents[1]), help="MangaAlpha repository root")
    parser.add_argument("--koplugin-repo", default="", help="Optional sibling mangaalpha.koplugin repository path")
    parser.add_argument("--samples", type=int, default=2000, help="Total number of JSONL samples (default: 2000)")
    args = parser.parse_args()

    t0 = time.monotonic()
    repo_root = Path(args.repo).resolve()
    koplugin_repo = (
        Path(args.koplugin_repo).resolve()
        if args.koplugin_repo
        else (repo_root.parent / "mangaalpha.koplugin")
    )

    samples = _build_samples(repo_root, args.samples)

    with tempfile.TemporaryDirectory(prefix="ma-cross-lang-parity-") as td:
        td_path = Path(td)
        in_jsonl = td_path / "samples.jsonl"
        go_out = td_path / "go_out.jsonl"
        js_out = td_path / "js_out.jsonl"
        node_script = td_path / "eval_node.cjs"

        with in_jsonl.open("w", encoding="utf-8") as fh:
            for item in samples:
                fh.write(json.dumps(item, ensure_ascii=False) + "\n")
        node_script.write_text(NODE_EVALUATOR_JS, encoding="utf-8")

        # 1. Single Go process invoking real production internal/natsort, internal/cjk, internal/einkimg.
        go_env = dict(os.environ)
        go_env["MA_CROSS_LANG_PARITY_IN"] = str(in_jsonl)
        go_env["MA_CROSS_LANG_PARITY_OUT"] = str(go_out)
        go_proc = subprocess.run(
            ["go", "test", "-count=1", "./internal/einkimg", "-run", "^TestCrossLangParityHelper$"],
            cwd=str(repo_root),
            env=go_env,
            capture_output=True,
            text=True,
        )
        if go_proc.returncode != 0:
            sys.stderr.write("[FAIL] Go parity evaluator failed:\n")
            sys.stderr.write(go_proc.stdout + go_proc.stderr)
            return 1

        # 2. Single Node.js process invoking real web/reader/host/ReaderFilterTypes.ts + JS evaluators.
        node_proc = subprocess.run(
            ["node", "--experimental-strip-types", str(node_script), str(repo_root), str(in_jsonl), str(js_out)],
            cwd=str(repo_root),
            capture_output=True,
            text=True,
        )
        if node_proc.returncode != 0:
            sys.stderr.write("[FAIL] Node.js parity evaluator failed:\n")
            sys.stderr.write(node_proc.stdout + node_proc.stderr)
            return 1

        go_map = {
            int(row["id"]): row
            for row in (json.loads(line) for line in go_out.read_text(encoding="utf-8").splitlines() if line.strip())
        }
        js_map = {
            int(row["id"]): row
            for row in (json.loads(line) for line in js_out.read_text(encoding="utf-8").splitlines() if line.strip())
        }

        # 3. Optional read-only LuaJIT check when sibling mangaalpha.koplugin exists.
        luajit_status = "SKIP (peer koplugin absent)"
        offload_lua = koplugin_repo / "reader" / "offload_client.lua"
        if not offload_lua.is_file():
            offload_lua = koplugin_repo / "offload_client.lua"
        if offload_lua.is_file():
            luajit_bin = shutil.which("luajit")
            if not luajit_bin:
                luajit_status = "SKIP (luajit not installed)"
            else:
                lua_script = td_path / "check_koplugin.lua"
                lua_script.write_text(LUA_KOPLUGIN_CHECK, encoding="utf-8")
                lua_proc = subprocess.run(
                    [luajit_bin, str(lua_script), str(koplugin_repo)],
                    capture_output=True,
                    text=True,
                )
                if lua_proc.returncode != 0 or "LUAJIT_KOPLUGIN_OK" not in lua_proc.stdout:
                    sys.stderr.write("[FAIL] LuaJIT koplugin parity failed:\n")
                    sys.stderr.write(lua_proc.stdout + lua_proc.stderr)
                    return 1
                rel_lua = offload_lua.relative_to(koplugin_repo).as_posix()
                luajit_status = f"PASS ({rel_lua})"

    counts, mismatches, max_pixel_diff = _compare_results(samples, go_map, js_map)
    elapsed = time.monotonic() - t0

    summary_parts = ", ".join(f"{k}={v}" for k, v in sorted(counts.items()))
    if mismatches:
        sys.stderr.write(
            f"[FAIL] Cross-language parity: {len(mismatches)}/{len(samples)} mismatch(es) "
            f"({summary_parts}, elapsed={elapsed:.2f}s)\n"
        )
        for line in mismatches[:20]:
            sys.stderr.write(f"  - {line}\n")
        return 1

    print(
        f"[PASS] Cross-language differential parity: {len(samples)}/{len(samples)} exact matches "
        f"({summary_parts}; odd_prime_max_diff={max_pixel_diff} LSB <= 2; "
        f"LuaJIT={luajit_status}; elapsed={elapsed:.2f}s)"
    )
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
