#!/usr/bin/env python3
"""Cross-language differential parity verifier (Go <-> Node.js <-> optional LuaJIT).

Executes a single-process JSONL pipeline over 2,000+ deterministic samples covering:
  1. `natsort` — Go(prod: internal/natsort.Less) <-> JS(ref-oracle)
  2. `cjk` — Go(prod: internal/cjk.CanonicalizeUnicode) <-> JS(ref-oracle)
  3. `spa_nfkc` — Python(unicodedata.NFKC) <-> JS(prod: 25-detail-modals-book.js)
  4. `eink_params` — Go(prod: internal/einkimg.ParseQuery) <-> JS(ref-oracle)
     (low-level pixel-crop subrect & strict validation)
  5. `eink_offload` — Go(prod: internal/httpserver.parseEinkOffloadQuery) <->
     JS(ref-oracle) <-> optional LuaJIT(prod: reader/offload_client.lua)
     (preserves normalized float subrect, golden contract cases, presets, loose
     clamping, and 200+ real LuaJIT buildSlotOffloadPlan/makeRawCacheKey plans)
  6. `scale_adaptive` — Go(prod: internal/einkimg.ResolveScaleAdaptiveSpatial) <->
     JS(prod: web/reader/host/ReaderFilterTypes.ts)
  7. `filter_normalize` — Python(spec-oracle) <->
     JS(prod: web/reader/host/ReaderFilterTypes.ts sanitizeMangaFilter +
     computeTargetFilterSize + getMangaFilterSignature)
  8. `odd_prime_render` — Go(prod: internal/einkimg.RenderRegion) <->
     JS(prod: scripts/export-filter-golden.cjs runSpatialPipeline), <= 2 LSB
"""

from __future__ import annotations

import argparse
import json
import math
import os
from pathlib import Path
import shutil
import subprocess
import sys
import tempfile
import time
from typing import Any
import unicodedata


class _Lcg:
    def __init__(self, seed: int = 0x4D41434C) -> None:
        self.state = seed & 0xFFFFFFFF

    def next_u32(self) -> int:
        self.state = (self.state * 1664525 + 1013904223) & 0xFFFFFFFF
        return self.state

    def choice(self, seq: list[Any] | tuple[Any, ...]) -> Any:
        return seq[self.next_u32() % len(seq)]


def _build_full_caps(pipeline_rev: int = 2) -> dict[str, Any]:
    dithers = ["none", "floyd16", "bayer16"]
    resamplers = ["catmullrom", "mitchell", "lanczos3", "area"]
    ops = [
        "crop", "part", "subrect", "rotate", "descreen", "resample", "usm",
        "levels", "gamma", "invert", "grayscale", "anti_rainbow", "dither",
    ]
    if pipeline_rev >= 2:
        dithers.append("atkinson16")
        resamplers.extend(["spline36", "bilinear"])
        ops.append("descreen_adaptive")
    return {
        "koreader_settings": True,
        "eink_offload_v1": {
            "enabled": True,
            "version": 1,
            "pipeline_rev": pipeline_rev,
            "presets": ["balanced", "crisp_bw", "fast", "custom"],
            "ops": ops,
            "applied_ops_tokens": ["cropped", "rotated", "filtered", "fitted", "dithered"],
            "resamplers": resamplers,
            "dithers": dithers,
            "formats": ["auto", "png", "jpeg"],
            "max_edge": 3200,
            "max_pixels": 40000000,
        },
    }


def _fallback_query_from_lua_case(lc: dict[str, Any]) -> dict[str, str]:
    """Compute a valid HTTP eink_offload query from a luaCase when peer koplugin is absent."""
    eff = lc["eff"]
    slot = lc["slot"]
    ctx = lc["ctx"]
    so = eff.get("server_offload")
    if isinstance(so, dict):
        mode = str(so.get("mode", "auto"))
        anti_moire = str(so.get("anti_moire", "auto"))
        dither = str(so.get("dither", "floyd16"))
        sharpen = str(so.get("sharpen", "standard"))
        anti_rainbow = bool(so.get("anti_rainbow", False))
        custom = so.get("custom") if isinstance(so.get("custom"), dict) else {}
    elif isinstance(so, str):
        mode, anti_moire, dither, sharpen, anti_rainbow, custom = so, "auto", "floyd16", "standard", False, {}
    else:
        mode, anti_moire, dither, sharpen, anti_rainbow, custom = "off", "auto", "floyd16", "standard", False, {}

    is_color = bool(ctx.get("is_color_screen", False))
    want_color = is_color and not bool(eff.get("grayscale_mode", False))
    preset = ("balanced" if want_color else "crisp_bw") if mode in ("auto", "off") else mode
    sw = int(ctx.get("screen_w", 1404))
    sh = int(ctx.get("screen_h", 1872))
    if slot.get("kind") == "dual":
        sw = sw // 2
    fit_map = {"fit_width": "width", "fit_height": "height", "original": "original"}
    q: dict[str, str] = {
        "eink": "1",
        "eink_preset": preset,
        "w": str(max(64, min(3200, sw))),
        "h": str(max(64, min(3200, sh))),
        "fit": fit_map.get(str(eff.get("scale_type", "fit_screen")), "contain"),
        "crop": "1" if eff.get("auto_crop") else "0",
        "gray": "0" if want_color else "1",
    }
    if q["gray"] == "0" and anti_rainbow:
        q["anti_rainbow"] = "1"
    if isinstance(slot.get("subrect"), dict):
        sr = slot["subrect"]
        q["subrect"] = f"{sr['x']:.6f},{sr['y']:.6f},{sr['w']:.6f},{sr['h']:.6f}"
    elif isinstance(slot.get("subrect"), str) and slot["subrect"]:
        q["subrect"] = slot["subrect"]
    elif slot.get("half_side") in ("left", "right"):
        q["part"] = str(slot["half_side"])
    if int(slot.get("rotate_deg", 0) or 0) in (90, 180, 270):
        q["rotate"] = str(int(slot["rotate_deg"]))
    if eff.get("level_enabled"):
        q["levels"] = f"{eff.get('level_black', 12)},{eff.get('level_white', 88)},{eff.get('level_center', 46)}"
        if eff.get("gamma") and abs(float(eff["gamma"]) - 1.0) > 1e-4:
            q["gamma"] = f"{float(eff['gamma']):.3g}"
    if eff.get("invert_colors"):
        q["invert"] = "1"
    if anti_moire == "auto":
        q["resample"] = "mitchell"
        q["descreen"] = "25"
        q["descreen_adaptive"] = "1"
    elif anti_moire == "pure":
        q["resample"] = "mitchell"
        q["descreen"] = "0"
    elif anti_moire == "strong":
        q["resample"] = "mitchell"
        q["descreen"] = "45"
        q["descreen_adaptive"] = "0"
    elif anti_moire == "off":
        q["resample"] = "bilinear"
        q["descreen"] = "0"
    if sharpen == "soft":
        q["usm"] = "20"
    elif sharpen == "strong":
        q["usm"] = "65"
    elif sharpen == "off":
        q["usm"] = "0"
    if q["gray"] == "1" and dither in ("none", "floyd16", "atkinson16", "bayer16"):
        q["dither"] = dither
    if preset == "custom" and custom:
        for ck in ("descreen", "resample", "usm", "fmt", "dither", "q"):
            if ck in custom and custom[ck] is not None:
                q[ck] = str(custom[ck])
    return q


def _build_samples(repo_root: Path, total_samples: int) -> tuple[list[dict[str, Any]], int]:
    rng = _Lcg(0x4D41434C)

    n_natsort = max(40, (total_samples * 28) // 100)
    n_cjk = max(40, (total_samples * 28) // 100)
    n_spa_nfkc = max(20, (total_samples * 6) // 100)
    n_eink_params = max(30, (total_samples * 11) // 100)
    n_eink_offload = max(40, (total_samples * 14) // 100)
    n_filter_norm = max(20, (total_samples * 4) // 100)
    n_odd_render = min(10, max(4, total_samples // 200))
    n_scale = max(20, total_samples - n_natsort - n_cjk - n_spa_nfkc - n_eink_params - n_eink_offload - n_filter_norm - n_odd_render)

    samples: list[dict[str, Any]] = []
    next_id = 1

    def add(item: dict[str, Any]) -> None:
        nonlocal next_id
        item["id"] = next_id
        next_id += 1
        samples.append(item)

    # ------------------------------------------------------------------
    # 1. natsort samples: Go(prod) <-> JS(ref-oracle)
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
    natsort_count = min(len(fixed_natsort_pairs), n_natsort)
    while natsort_count < n_natsort:
        p1 = rng.choice(prefixes)
        p2 = p1 if (rng.next_u32() % 3) != 0 else rng.choice(prefixes)
        n1 = rng.choice(num_tokens)
        n2 = rng.choice(num_tokens)
        s1 = rng.choice(suffixes)
        s2 = rng.choice(suffixes)
        add({"op": "natsort", "a": f"{p1}{n1}{s1}", "b": f"{p2}{n2}{s2}"})
        natsort_count += 1

    # ------------------------------------------------------------------
    # 2. cjk Unicode canonicalization samples: Go(prod) <-> JS(ref-oracle)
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
    cjk_count = min(len(fixed_cjk_texts), n_cjk)
    while cjk_count < n_cjk:
        parts = [rng.choice(cjk_frags) for _ in range(1 + (rng.next_u32() % 6))]
        add({"op": "cjk", "text": "".join(parts)})
        cjk_count += 1

    # ------------------------------------------------------------------
    # 3. spa_nfkc samples: Python(unicodedata.NFKC) <-> JS(prod: 25-detail-modals-book.js)
    # ------------------------------------------------------------------
    fixed_nfkc = [
        "",
        "   ",
        "  Ｖｏｌ．０１  ",
        "ｶﾞﾝﾀﾞﾑ ① Ⅱ ½ ² ℃",
        "か\u3099き\u3099　ハ\u309aヒ\u309a",
        "  Cafe\u0301  ＡＢＣ１２３  ",
        "⿓珠 ⺮林 ㌀ ™ №",
        "  \t\n第１０巻（特装版）\n ",
    ]
    for txt in fixed_nfkc[:n_spa_nfkc]:
        add({"op": "spa_nfkc", "text": txt})
    nfkc_count = min(len(fixed_nfkc), n_spa_nfkc)
    while nfkc_count < n_spa_nfkc:
        parts = [rng.choice(cjk_frags) for _ in range(1 + (rng.next_u32() % 5))]
        pad_l = " " * (rng.next_u32() % 3)
        pad_r = "\t" if (rng.next_u32() % 4) == 0 else ""
        add({"op": "spa_nfkc", "text": f"{pad_l}{''.join(parts)}{pad_r}"})
        nfkc_count += 1

    # ------------------------------------------------------------------
    # 4. eink_params samples: Go(prod: internal/einkimg.ParseQuery) <-> JS(ref-oracle)
    #    (low-level pixel-crop subrect + strict parameter validation)
    # ------------------------------------------------------------------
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
    eink_params_count = 0
    for qm in fixed_eink_queries:
        if eink_params_count >= n_eink_params:
            break
        add({"op": "eink_params", "query": qm})
        eink_params_count += 1

    presets = ["", "custom", "balanced", "crisp_bw", "fast"]
    kernels = ["catmullrom", "bicubic", "mitchell", "lanczos3", "spline36", "bilinear", "area"]
    dithers = ["none", "floyd16", "atkinson16", "bayer16"]
    fmts = ["auto", "png", "jpeg", "jpg"]
    fits = ["contain", "width", "height", "cover", "original"]
    parts = ["full", "left", "right"]
    rotates = ["0", "90", "180", "270", "-90"]
    bools = ["0", "1", "true", "false"]
    while eink_params_count < n_eink_params:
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
        eink_params_count += 1

    # ------------------------------------------------------------------
    # 5. eink_offload samples: Go(prod: internal/httpserver.parseEinkOffloadQuery)
    #    <-> JS(ref-oracle) <-> optional LuaJIT(prod: reader/offload_client.lua)
    # ------------------------------------------------------------------
    eink_offload_count = 0
    lua_case_count = 0
    golden_path = repo_root / "tests" / "contracts" / "eink_offload" / "offload_presets_and_query.golden.json"
    if golden_path.is_file():
        gdoc = json.loads(golden_path.read_text(encoding="utf-8"))
        for gc in gdoc.get("cases", []):
            if eink_offload_count >= n_eink_offload:
                break
            hdrs = gc.get("expectedHeaders") or {}
            ct = str(gc.get("expectedContentType") or "")
            add({
                "op": "eink_offload",
                "source": "golden_case",
                "name": str(gc.get("name") or ""),
                "rawQuery": str(gc.get("query") or ""),
                "expectedPreset": str(hdrs.get("X-MA-Offload-Preset") or ""),
                "expectedAppliedOpsHeader": str(hdrs.get("X-MA-Applied-Ops") or ""),
                "expectedFormat": "png" if ct == "image/png" else ("jpeg" if ct == "image/jpeg" else ""),
            })
            eink_offload_count += 1
        for pname, pspec in sorted((gdoc.get("presets") or {}).items()):
            if eink_offload_count >= n_eink_offload:
                break
            add({
                "op": "eink_offload",
                "source": "golden_preset",
                "name": f"preset_{pname}_gray",
                "rawQuery": f"eink=1&eink_preset={pname}",
                "expectedPreset": pname,
                "expectedFormat": "png" if pspec.get("effectiveMimeGray") == "image/png" else "jpeg",
            })
            eink_offload_count += 1
            if eink_offload_count >= n_eink_offload:
                break
            add({
                "op": "eink_offload",
                "source": "golden_preset",
                "name": f"preset_{pname}_color",
                "rawQuery": f"eink=1&eink_preset={pname}&gray=0",
                "expectedPreset": pname,
                "expectedFormat": "png" if pspec.get("effectiveMimeColor") == "image/png" else "jpeg",
            })
            eink_offload_count += 1

    # Fixed HTTP offload edge cases: normalized float subrects, invalid subrects, loose clamping.
    fixed_offload_raw: list[str] = [
        "eink=1&eink_preset=balanced&subrect=0,0.25,1,0.5&part=right&crop=1",
        "eink=1&eink_preset=crisp_bw&subrect=-0.1,0.1,0.6,0.4&w=1404&h=1872",
        "eink=1&eink_preset=balanced&subrect=0,0,0,1",
        "eink=1&eink_preset=balanced&subrect=1.2,0,0.5,0.5",
        "eink=1&eink_preset=balanced&subrect=0.5,0.5,-0.1,0.2",
        "eink=1&eink_preset=balanced&subrect=bad,0,1,1",
        "eink=1&eink_preset=balanced&subrect=0,0.5,1",
        "eink=1&eink_preset=unknown_fallback&w=99999&h=30&rotate=-90&gamma=9.5&q=20",
        "eink=1&eink_preset=crisp_bw&fmt=jpeg",
        "eink=1&eink_preset=crisp_bw&fmt=jpeg&dither=atkinson16",
        "eink=1&eink_preset=balanced&levels=10,90,45&auto_levels=1",
        "eink=1&eink_preset=balanced&levels=0,100,50&auto_levels=1",
        "eink=1&eink_preset=fast&descreen=25",
        "eink=1&eink_preset=fast&descreen=25&descreen_adaptive=0",
        "eink=1&eink_preset=custom&descreen=25",
        "eink=1&eink_preset=balanced&gray=0&dither=floyd16&anti_rainbow=1",
        "eink=1&eink_preset=crisp_bw&resample=bicubic&rotate=45&fit=stretch",
    ]
    for rq in fixed_offload_raw:
        if eink_offload_count >= n_eink_offload:
            break
        add({"op": "eink_offload", "source": "http_edge", "rawQuery": rq})
        eink_offload_count += 1

    # 200+ deterministic LuaJIT/KOReader slot offload plans (tested directly in LuaJIT
    # when peer koplugin is present, and via Go parseEinkOffloadQuery + JS in all envs).
    caps_rev2 = _build_full_caps(2)
    caps_rev1 = _build_full_caps(1)
    lua_modes = ["auto", "crisp_bw", "balanced", "fast", "custom"]
    lua_anti_moire = ["auto", "pure", "strong", "off"]
    lua_dithers = ["floyd16", "atkinson16", "bayer16", "none", "preset"]
    lua_sharpen = ["standard", "soft", "strong", "off"]
    lua_scale_types = ["fit_screen", "fit_width", "fit_height", "original"]
    lua_slot_kinds = ["single", "dual", "split", "strip"]
    lua_rotates = [0, 90, 180, 270]
    lua_custom_resamples = ["catmullrom", "bicubic", "mitchell", "lanczos3", "spline36", "bilinear", "area"]
    lua_custom_fmts = ["auto", "png", "jpeg"]

    fixed_lua_cases: list[dict[str, Any]] = [
        # Disabled mode ("off"): LuaJIT must return enabled=false & legacy raw cache key.
        {
            "slot": {"kind": "single"},
            "item": {"page": 1, "width": 1200, "height": 1800},
            "eff": {"server_offload": {"mode": "off"}, "auto_crop": True},
            "ctx": {"capabilities": caps_rev2, "screen_w": 1404, "screen_h": 1872, "is_color_screen": False},
        },
        # Legacy pipeline_rev=1 server antiblur guard.
        {
            "slot": {"kind": "single"},
            "item": {"page": 2, "width": 1200, "height": 1800},
            "eff": {
                "server_offload": {"mode": "auto", "anti_moire": "auto", "dither": "atkinson16", "sharpen": "standard"},
                "auto_crop": True,
                "scale_type": "fit_screen",
            },
            "ctx": {"capabilities": caps_rev1, "screen_w": 1404, "screen_h": 1872, "is_color_screen": False},
        },
        # Strip slot with normalized float subrect.
        {
            "slot": {"kind": "strip", "subrect": {"x": 0.0, "y": 0.25, "w": 1.0, "h": 0.5}},
            "item": {"page": 3, "width": 800, "height": 3600},
            "eff": {
                "server_offload": {"mode": "balanced", "anti_moire": "auto", "dither": "preset", "sharpen": "standard"},
                "auto_crop": True,
                "scale_type": "fit_width",
            },
            "ctx": {"capabilities": caps_rev2, "screen_w": 1264, "screen_h": 1680, "is_color_screen": False},
        },
        # Color Kaleido screen with anti_rainbow=true.
        {
            "slot": {"kind": "split", "half_side": "left"},
            "item": {"page": 4, "width": 2400, "height": 1600, "side": "left"},
            "eff": {
                "server_offload": {"mode": "auto", "anti_moire": "auto", "dither": "floyd16", "sharpen": "soft", "anti_rainbow": True},
                "auto_crop": True,
                "grayscale_mode": False,
                "scale_type": "fit_screen",
            },
            "ctx": {"capabilities": caps_rev2, "screen_w": 1264, "screen_h": 1680, "is_color_screen": True},
        },
        # Custom mode with fmt=jpeg stripping implicit dither + manual levels & invert.
        {
            "slot": {"kind": "single", "rotate_deg": 90},
            "item": {"page": 5, "width": 1600, "height": 1200},
            "eff": {
                "server_offload": {
                    "mode": "custom",
                    "anti_moire": "strong",
                    "dither": "preset",
                    "sharpen": "strong",
                    "custom": {"descreen": 30, "resample": "spline36", "usm": 45, "fmt": "jpeg", "q": 84},
                },
                "auto_crop": False,
                "level_enabled": True,
                "level_black": 8,
                "level_white": 92,
                "level_center": 48,
                "gamma": 1.25,
                "invert_colors": True,
                "scale_type": "fit_screen",
            },
            "ctx": {"capabilities": caps_rev2, "screen_w": 1404, "screen_h": 1872, "is_color_screen": False},
        },
    ]

    for lc in fixed_lua_cases:
        if eink_offload_count >= n_eink_offload:
            break
        add({
            "op": "eink_offload",
            "source": "lua_plan",
            "luaCase": lc,
            "query": _fallback_query_from_lua_case(lc),
        })
        eink_offload_count += 1
        lua_case_count += 1

    while eink_offload_count < n_eink_offload:
        is_off = (rng.next_u32() % 45) == 0
        mode = "off" if is_off else rng.choice(lua_modes)
        rev = 1 if (rng.next_u32() % 5) == 0 else 2
        caps = caps_rev1 if rev == 1 else caps_rev2
        is_color = (rng.next_u32() % 3) == 0
        gray_force = (rng.next_u32() % 3) == 0
        kind = rng.choice(lua_slot_kinds)
        slot_obj: dict[str, Any] = {"kind": kind}
        item_obj: dict[str, Any] = {"page": 1 + (rng.next_u32() % 40), "width": 1200, "height": 1800}
        if kind == "split":
            side = rng.choice(["left", "right"])
            slot_obj["half_side"] = side
            item_obj["side"] = side
        elif kind == "strip":
            y0 = round((rng.next_u32() % 60) / 100.0, 2)
            h0 = round(0.15 + (rng.next_u32() % 35) / 100.0, 2)
            slot_obj["subrect"] = {"x": 0.0, "y": y0, "w": 1.0, "h": min(1.0 - y0, h0)}
        rot = rng.choice(lua_rotates) if (rng.next_u32() % 4) == 0 else 0
        if rot:
            slot_obj["rotate_deg"] = rot

        so_cfg: dict[str, Any] = {
            "mode": mode,
            "anti_moire": rng.choice(lua_anti_moire),
            "dither": rng.choice(lua_dithers),
            "sharpen": rng.choice(lua_sharpen),
            "anti_rainbow": (rng.next_u32() % 2) == 0,
        }
        if mode == "custom":
            custom_obj: dict[str, Any] = {
                "descreen": rng.choice([0, 15, 25, 45]),
                "resample": rng.choice(lua_custom_resamples),
                "usm": rng.choice([0, 25, 45, 70]),
                "fmt": rng.choice(lua_custom_fmts),
                "q": rng.choice([72, 82, 85, 92]),
            }
            if (rng.next_u32() % 2) == 0:
                custom_obj["dither"] = rng.choice(dithers)
            if (rng.next_u32() % 3) == 0:
                custom_obj["descreen_adaptive"] = (rng.next_u32() % 2) == 0
            so_cfg["custom"] = custom_obj

        eff_obj: dict[str, Any] = {
            "server_offload": so_cfg,
            "auto_crop": (rng.next_u32() % 2) == 0,
            "grayscale_mode": gray_force,
            "scale_type": rng.choice(lua_scale_types),
            "invert_colors": (rng.next_u32() % 5) == 0,
        }
        if (rng.next_u32() % 4) == 0:
            lb = int(rng.next_u32() % 25)
            lw = int(75 + (rng.next_u32() % 26))
            lc_mid = int(35 + (rng.next_u32() % 31))
            eff_obj["level_enabled"] = True
            eff_obj["level_black"] = lb
            eff_obj["level_white"] = lw
            eff_obj["level_center"] = lc_mid
            if (rng.next_u32() % 2) == 0:
                eff_obj["gamma"] = rng.choice([0.85, 1.0, 1.2, 1.5])

        lc = {
            "slot": slot_obj,
            "item": item_obj,
            "eff": eff_obj,
            "ctx": {
                "capabilities": caps,
                "screen_w": rng.choice([758, 1072, 1264, 1404, 1872]),
                "screen_h": rng.choice([1024, 1448, 1680, 1872, 2400]),
                "is_color_screen": is_color,
            },
        }
        add({
            "op": "eink_offload",
            "source": "lua_plan",
            "luaCase": lc,
            "query": _fallback_query_from_lua_case(lc),
        })
        eink_offload_count += 1
        lua_case_count += 1

    # ------------------------------------------------------------------
    # 6. scale_adaptive geometry samples:
    #    Go(prod: internal/einkimg) <-> JS(prod: web/reader/host/ReaderFilterTypes.ts)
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
    scale_count = 0
    for sw, sh, dw, dh, ds, usm, adap in fixed_scale[:n_scale]:
        add({
            "op": "scale_adaptive",
            "srcW": sw, "srcH": sh, "dstW": dw, "dstH": dh,
            "descreen": ds, "usm": usm, "adaptive": adap,
        })
        scale_count += 1
    while scale_count < n_scale:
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
        scale_count += 1

    # ------------------------------------------------------------------
    # 7. filter_normalize samples:
    #    Python(spec-oracle) <-> JS(prod: web/reader/host/ReaderFilterTypes.ts)
    # ------------------------------------------------------------------
    interps = ["lanczos3", "spline36", "mitchell", "bicubic", "bilinear", "area", "invalid_interp"]
    filter_norm_count = 0
    while filter_norm_count < n_filter_norm:
        raw_black = int((rng.next_u32() % 130) - 10)
        raw_white = int((rng.next_u32() % 130) - 10)
        raw_min = int((rng.next_u32() % 120) - 10)
        raw_max = int((rng.next_u32() % 120) - 10)
        add({
            "op": "filter_normalize",
            "rawFilter": {
                "antiMoire": {
                    "enabled": (rng.next_u32() % 2) == 0,
                    "interpolation": rng.choice(interps),
                    "descreen": int((rng.next_u32() % 140) - 15),
                    "scaleAdaptive": (rng.next_u32() % 3) != 0,
                    "dotKeep": (rng.next_u32() % 4) == 0,
                    "sharpenEnabled": (rng.next_u32() % 2) == 0,
                    "sharpenAmount": int((rng.next_u32() % 250) - 20),
                    "sharpenRadius": round(((rng.next_u32() % 45) - 2) / 10.0, 2),
                    "sharpenThreshold": int((rng.next_u32() % 30) - 3),
                },
                "level": {
                    "enabled": (rng.next_u32() % 2) == 0,
                    "black": raw_black,
                    "white": raw_white,
                    "center": int((rng.next_u32() % 120) - 10),
                    "minimum": raw_min,
                    "maximum": raw_max,
                },
                "monochrome": {
                    "enabled": (rng.next_u32() % 4) == 0,
                    "intensity": int((rng.next_u32() % 140) - 10),
                    "tintColor": rng.choice(["#AABBCC", "#ffffff", "not-a-color"]),
                },
            },
            "dims": {
                "origW": rng.choice([800, 1200, 2400, 1200]),
                "origH": rng.choice([1200, 1600, 3200, 40000]),
                "scaleMode": rng.choice(["WIDTH", "HEIGHT", "SCREEN", "ORIGINAL"]),
                "readingMode": rng.choice(["SINGLE_PAGE", "DOUBLE_PAGE", "WEBTOON"]),
                "doublePage": (rng.next_u32() % 4) == 0,
                "stretch": (rng.next_u32() % 2) == 0,
                "vpW": rng.choice([390, 820, 1440]),
                "vpH": rng.choice([844, 1180, 900]),
                "dpr": rng.choice([1, 2, 3, 4.5]),
                "dotKeep": (rng.next_u32() % 3) == 0,
                "antiMoireEnabled": (rng.next_u32() % 3) != 0,
            },
        })
        filter_norm_count += 1

    # ------------------------------------------------------------------
    # 8. odd_prime_render direct Go <-> JS pixel parity samples (<= 2 LSB)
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
    return samples, lua_case_count


NODE_EVALUATOR_JS = r"""
const fs = require('node:fs');
const path = require('node:path');
const crypto = require('node:crypto');
const vm = require('node:vm');
const { pathToFileURL } = require('node:url');

const repoRoot = process.argv[2];
const inPath = process.argv[3];
const outPath = process.argv[4];

function isASCIIDigitChar(ch) {
  if (!ch || ch.length !== 1) return false;
  const code = ch.charCodeAt(0);
  return code >= 48 && code <= 57;
}

function compareASCIIDigitRuns(a, b) {
  let aStart = 0;
  while (aStart < a.length && a[aStart] === '0') aStart += 1;
  let bStart = 0;
  while (bStart < b.length && b[bStart] === '0') bStart += 1;
  const aTrimLen = a.length - aStart;
  const bTrimLen = b.length - bStart;
  if (aTrimLen !== bTrimLen) return aTrimLen < bTrimLen ? -1 : 1;
  for (let k = 0; k < aTrimLen; k += 1) {
    const ca = a[aStart + k];
    const cb = b[bStart + k];
    if (ca !== cb) return ca < cb ? -1 : 1;
  }
  if (a.length !== b.length) return a.length < b.length ? -1 : 1;
  return 0;
}

function natsortLess(a, b) {
  const ar = Array.from(a.toLowerCase());
  const br = Array.from(b.toLowerCase());
  for (let i = 0, j = 0; i < ar.length && j < br.length; ) {
    if (isASCIIDigitChar(ar[i]) && isASCIIDigitChar(br[j])) {
      let ai = i;
      let aj = j;
      while (ai < ar.length && isASCIIDigitChar(ar[ai])) ai += 1;
      while (aj < br.length && isASCIIDigitChar(br[aj])) aj += 1;
      const cmp = compareASCIIDigitRuns(ar.slice(i, ai), br.slice(j, aj));
      if (cmp !== 0) return cmp < 0;
      i = ai;
      j = aj;
      continue;
    }
    if (ar[i] !== br[j]) return ar[i].codePointAt(0) < br[j].codePointAt(0);
    i += 1;
    j += 1;
  }
  return ar.length < br.length;
}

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
  const norm = v === 0 ? 0 : v;
  F64_VIEW.setFloat64(0, norm, false);
  return F64_VIEW.getBigUint64(0, false).toString(10);
}

function parseBoolFlag(raw) {
  const s = String(raw).trim().toLowerCase();
  if (s === '1' || s === 'true' || s === 'yes' || s === 'on') return true;
  if (s === '0' || s === 'false' || s === 'no' || s === 'off') return false;
  throw new Error(`invalid bool ${raw}`);
}

function parseLooseBoolFlag(raw) {
  const s = String(raw).trim().toLowerCase();
  if (s === '1' || s === 'true' || s === 'yes' || s === 'on') return [true, true];
  if (s === '0' || s === 'false' || s === 'no' || s === 'off') return [false, true];
  return [false, false];
}

function parseIntStrict(raw) {
  const s = String(raw).trim();
  if (!/^[+-]?[0-9]+$/.test(s)) throw new Error(`invalid int ${raw}`);
  const v = Number(s);
  if (!Number.isSafeInteger(v)) throw new Error(`invalid int ${raw}`);
  return v;
}

function parseLooseInt(raw) {
  const s = String(raw).trim();
  if (!/^[+-]?[0-9]+$/.test(s)) return [0, false];
  const v = Number(s);
  if (!Number.isSafeInteger(v) || v < -2147483648 || v > 2147483647) return [0, false];
  return [v, true];
}

function parseFloatStrict(raw) {
  const s = String(raw).trim();
  if (s === '' || !Number.isFinite(Number(s))) throw new Error(`invalid float ${raw}`);
  return Number(s);
}

function parseLooseFloat(raw) {
  const s = String(raw).trim();
  if (s === '') return [0, false];
  const v = Number(s);
  if (!Number.isFinite(v)) return [0, false];
  return [v, true];
}

function clamp(v, lo, hi) {
  return v < lo ? lo : v > hi ? hi : v;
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

function expandHttpOffloadPresetJs(raw) {
  const n = String(raw || '').trim().toLowerCase();
  const target = (n === 'balanced' || n === 'crisp_bw' || n === 'fast' || n === 'custom') ? n : 'balanced';
  const p = expandPresetJs(target);
  p.gray = true;
  return p;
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

// 1:1 mirror of internal/httpserver/eink_offload.go parseEinkOffloadQuery + CanonicalHash.
function evalEinkOffloadHttpJs(rawQuery, queryObj) {
  try {
    let get;
    if (typeof rawQuery === 'string' && rawQuery.length > 0) {
      const usp = new URLSearchParams(rawQuery);
      get = (k) => {
        const v = usp.get(k);
        return v == null ? '' : String(v).trim();
      };
    } else {
      get = (k) => (queryObj && Object.prototype.hasOwnProperty.call(queryObj, k) && queryObj[k] != null ? String(queryObj[k]).trim() : '');
    }

    const presetRaw = get('eink_preset') || get('preset');
    const p = expandHttpOffloadPresetJs(presetRaw);

    if (get('w')) {
      const [v, ok] = parseLooseInt(get('w'));
      if (ok) p.width = v > 0 ? clamp(v, 64, 3200) : 0;
    }
    if (get('h')) {
      const [v, ok] = parseLooseInt(get('h'));
      if (ok) p.height = v > 0 ? clamp(v, 64, 3200) : 0;
    }
    if (get('fit')) {
      const f = get('fit').toLowerCase();
      if (['contain', 'width', 'height', 'original'].includes(f)) p.fit = f;
    }
    if (get('crop')) {
      const [b, ok] = parseLooseBoolFlag(get('crop'));
      if (ok) p.crop = b;
    }
    if (get('part')) {
      const pt = get('part').toLowerCase();
      if (['full', 'left', 'right'].includes(pt)) p.part = pt;
    }

    let subrect = null;
    if (get('subrect')) {
      const segs = get('subrect').split(',');
      if (segs.length !== 4) throw new Error('malformed subrect');
      const vals = [];
      for (const seg of segs) {
        const [v, ok] = parseLooseFloat(seg);
        if (!ok) throw new Error('non-finite subrect');
        vals.push(v);
      }
      if (vals[2] <= 0 || vals[3] <= 0) throw new Error('empty subrect');
      const x0 = clamp(vals[0], 0, 1);
      const y0 = clamp(vals[1], 0, 1);
      const x1 = clamp(vals[0] + vals[2], 0, 1);
      const y1 = clamp(vals[1] + vals[3], 0, 1);
      if (x1 <= x0 || y1 <= y0) throw new Error('empty subrect');
      subrect = { x: x0, y: y0, w: x1 - x0, h: y1 - y0 };
      p.part = 'full';
    }

    if (get('rotate')) {
      const [v, ok] = parseLooseInt(get('rotate'));
      if (ok) {
        if (v === 0 || v === 90 || v === 180 || v === 270) p.rotate = v;
        else if (v === -90) p.rotate = 270;
      }
    }

    let explicitDescreen = false;
    if (get('descreen')) {
      const [v, ok] = parseLooseInt(get('descreen'));
      if (ok) {
        p.descreen = clamp(v, 0, 100);
        explicitDescreen = true;
      }
    }
    let explicitAdaptive = false;
    if (get('descreen_adaptive')) {
      const [b, ok] = parseLooseBoolFlag(get('descreen_adaptive'));
      if (ok) {
        p.descreenAdaptive = b;
        explicitAdaptive = true;
      }
    }
    if (p.preset !== 'custom' && explicitDescreen && !explicitAdaptive && p.descreen > 0) {
      p.descreenAdaptive = true;
    }

    const resampleRaw = (get('resample') || get('kernel')).toLowerCase();
    if (resampleRaw) {
      if (resampleRaw === 'catmullrom' || resampleRaw === 'bicubic') p.kernel = 'catmullrom';
      else if (['mitchell', 'lanczos3', 'spline36', 'bilinear', 'area'].includes(resampleRaw)) p.kernel = resampleRaw;
    }
    if (get('usm')) {
      const [v, ok] = parseLooseInt(get('usm'));
      if (ok) p.usm = clamp(v, 0, 200);
    }
    if (get('usm_r')) {
      const [v, ok] = parseLooseFloat(get('usm_r'));
      if (ok) p.usmR = clamp(v, 0.3, 3.0);
    }
    if (get('usm_t')) {
      const [v, ok] = parseLooseInt(get('usm_t'));
      if (ok) p.usmT = clamp(v, 0, 20);
    }
    if (get('gray')) {
      const [b, ok] = parseLooseBoolFlag(get('gray'));
      if (ok) p.gray = b;
    }
    if (get('auto_levels')) {
      const [b, ok] = parseLooseBoolFlag(get('auto_levels'));
      if (ok) p.autoLevels = b;
    }
    if (get('levels')) {
      const parts = get('levels').split(',');
      if (parts.length === 2 || parts.length === 3) {
        const [b0, okB] = parseLooseFloat(parts[0]);
        const [w0, okW] = parseLooseFloat(parts[1]);
        const [c0, okC] = parts.length === 3 ? parseLooseFloat(parts[2]) : [50.0, true];
        if (okB && okW && okC) {
          let b = clamp(b0, 0, 100);
          let w = clamp(w0, 0, 100);
          const c = clamp(c0, 5, 95);
          if (b < w) {
            b = clamp(b, 0, 95);
            w = clamp(w, Math.max(5, b + 5), 100);
            const isId = Math.abs(b) <= 1e-6 && Math.abs(w - 100) <= 1e-6 && Math.abs(c - 50) <= 1e-6;
            if (!isId) {
              p.levels = { black: b, white: w, center: c };
              p.autoLevels = false;
            }
          }
        }
      }
    }
    if (get('gamma')) {
      const [v0, ok] = parseLooseFloat(get('gamma'));
      if (ok) {
        let v = clamp(v0, 0.1, 4.0);
        if (Math.abs(v - 1.0) <= 1e-6) v = 1.0;
        p.gamma = v;
      }
    }
    if (get('invert')) {
      const [b, ok] = parseLooseBoolFlag(get('invert'));
      if (ok) p.invert = b;
    }
    if (get('anti_rainbow')) {
      const [b, ok] = parseLooseBoolFlag(get('anti_rainbow'));
      if (ok) p.antiRainbow = b;
    }
    let explicitDither = false;
    if (get('dither')) {
      const d = get('dither').toLowerCase();
      if (['none', 'floyd16', 'atkinson16', 'bayer16'].includes(d)) {
        p.dither = d;
        explicitDither = true;
      }
    }
    if (get('fmt')) {
      const f = get('fmt').toLowerCase();
      if (['auto', 'png', 'jpeg'].includes(f)) p.format = f;
      else if (f === 'jpg') p.format = 'jpeg';
    }
    if (get('q')) {
      const [v, ok] = parseLooseInt(get('q'));
      if (ok) p.quality = clamp(v, 50, 95);
    }

    if (!p.gray) {
      p.dither = 'none';
    } else {
      p.antiRainbow = false;
      if (p.format === 'jpeg' && !explicitDither) p.dither = 'none';
    }

    if (p.levels.black === 0 && p.levels.white === 0 && p.levels.center === 0) {
      p.levels = { black: 0, white: 100, center: 50 };
    }
    if (p.gamma === 0 || Math.abs(p.gamma - 1.0) <= 1e-9) p.gamma = 1.0;

    const effFormat = p.format === 'png' ? 'png' : p.format === 'jpeg' ? 'jpeg' : (p.gray && p.dither !== 'none' ? 'png' : 'jpeg');
    const levelsIdentity = Math.abs(p.levels.black) <= 1e-6 && Math.abs(p.levels.white - 100) <= 1e-6 && Math.abs(p.levels.center - 50) <= 1e-6;
    const appliedOps = {
      cropped: p.crop || p.part !== 'full' || subrect !== null,
      rotated: p.rotate !== 0,
      filtered: p.gray || p.autoLevels || !levelsIdentity || Math.abs(p.gamma - 1.0) > 1e-6 || p.invert || p.descreen > 0 || p.usm > 0 || p.antiRainbow,
      fitted: (p.width > 0 || p.height > 0) && p.fit !== 'original',
      dithered: p.gray && p.dither !== 'none',
    };
    const tokens = [];
    if (appliedOps.cropped) tokens.push('cropped');
    if (appliedOps.rotated) tokens.push('rotated');
    if (appliedOps.filtered) tokens.push('filtered');
    if (appliedOps.fitted) tokens.push('fitted');
    if (appliedOps.dithered) tokens.push('dithered');
    const appliedOpsHeader = tokens.length ? tokens.join(',') : 'none';

    const effDither = p.gray ? p.dither : 'none';
    const effAntiRainbow = !p.gray && p.antiRainbow;
    const effQuality = effFormat === 'jpeg' ? p.quality : 0;
    const effUsmRadBits = p.usm > 0 ? float64BitsStr(p.usmR) : '0';
    const effUsmThresh = p.usm > 0 ? p.usmT : 0;
    const effW = p.fit === 'original' ? 0 : p.width;
    const effH = p.fit === 'original' ? 0 : p.height;
    const srJson = subrect
      ? `[${float64BitsStr(subrect.x)},${float64BitsStr(subrect.y)},${float64BitsStr(subrect.w)},${float64BitsStr(subrect.h)}]`
      : 'null';
    const canonicalJson =
      `{"V":"einkv2","Preset":${JSON.stringify(p.preset)},"W":${effW},"H":${effH},"Fit":${JSON.stringify(p.fit)},` +
      `"Crop":${p.crop},"Part":${JSON.stringify(p.part)},"Subrect":${srJson},"Rotate":${p.rotate},` +
      `"Kernel":${JSON.stringify(p.kernel)},"Gray":${p.gray},"AutoLevels":${p.autoLevels},` +
      `"LvlB":${float64BitsStr(p.levels.black)},"LvlW":${float64BitsStr(p.levels.white)},"LvlC":${float64BitsStr(p.levels.center)},` +
      `"Gamma":${float64BitsStr(p.gamma)},"Invert":${p.invert},"Descreen":${p.descreen},"DescreenAdaptive":${p.descreenAdaptive},` +
      `"USMAmount":${p.usm},"USMRadius":${effUsmRadBits},"USMThreshold":${effUsmThresh},"AntiRainbow":${effAntiRainbow},` +
      `"Dither":${JSON.stringify(effDither)},"Format":${JSON.stringify(effFormat)},"Quality":${effQuality}}`;
    const canonicalHash = crypto.createHash('sha256').update(canonicalJson).digest('hex');

    const out = {
      preset: p.preset,
      w: p.width,
      h: p.height,
      fit: p.fit,
      crop: p.crop,
      part: p.part,
      rotate: p.rotate,
      kernel: p.kernel,
      gray: p.gray,
      autoLevels: p.autoLevels,
      levels: p.levels,
      gamma: p.gamma,
      invert: p.invert,
      descreen: p.descreen,
      descreenAdaptive: p.descreenAdaptive,
      usm: p.usm,
      usmR: p.usmR,
      usmT: p.usmT,
      antiRainbow: p.antiRainbow,
      dither: p.dither,
      format: effFormat,
      quality: p.quality,
      appliedOps,
      appliedOpsHeader,
      canonicalHash,
    };
    if (subrect) out.subrect = subrect;
    return out;
  } catch (err) {
    return { error: String(err && err.message ? err.message : err) };
  }
}

function loadSpaNfkcNormalizer(repoRootDir) {
  const modalPath = path.join(repoRootDir, 'internal/httpserver/static/ui/src/25-detail-modals-book.js');
  const src = fs.readFileSync(modalPath, 'utf8');
  const m = src.match(/const\s+normalized\s*=\s*(\(value\)\s*=>\s*String\([^;\n]+\));/);
  if (!m) {
    throw new Error('failed to extract production NFKC normalizer from 25-detail-modals-book.js');
  }
  return vm.runInNewContext(`(${m[1]})`);
}

function buildOddPrimeRgbaJs(w, h, seed) {
  const buf = new Uint8Array(w * h * 4);
  const denX = Math.max(1, w - 1);
  const denY = Math.max(1, h - 1);
  const clampByte = (v) => (v <= 0 ? 0 : v >= 255 ? 255 : Math.round(v));
  for (let y = 0; y < h; y += 1) {
    const fy = y / denY;
    for (let x = 0; x < w; x += 1) {
      const fx = x / denX;
      const phase = (x * 37 + y * 91 + seed * 131) & 0xff;
      let r = clampByte(30 + 180 * fx + 30 * Math.sin((x + y + seed) * 0.35));
      let g = clampByte(25 + 190 * fy + 25 * Math.cos((x * 2 - y + seed) * 0.27));
      let b = clampByte(40 + 140 * 0.5 * (fx + fy) + (phase % 32));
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
  const {
    resolveScaleAdaptiveSpatial,
    sanitizeMangaFilter,
    computeTargetFilterSize,
    getMangaFilterSignature,
  } = await import(filterTypesUrl);
  const { runSpatialPipeline, rgbaBytesToHex } = require(path.join(repoRoot, 'scripts/export-filter-golden.cjs'));
  const spaNfkcNormalize = loadSpaNfkcNormalizer(repoRoot);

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
    } else if (r.op === 'spa_nfkc') {
      resp.normalized = spaNfkcNormalize(r.text);
      resp.idempotent = spaNfkcNormalize(resp.normalized) === resp.normalized;
    } else if (r.op === 'eink_params') {
      Object.assign(resp, evalEinkParamsJs(r.query));
    } else if (r.op === 'eink_offload') {
      Object.assign(resp, evalEinkOffloadHttpJs(r.rawQuery, r.query));
    } else if (r.op === 'scale_adaptive') {
      const res = resolveScaleAdaptiveSpatial(r.srcW, r.srcH, r.dstW, r.dstH, r.descreen, r.usm, r.adaptive);
      resp.effSigma = res.effSigma;
      resp.hasDescreen = res.hasDescreen;
      resp.effUSM = res.effUSM;
    } else if (r.op === 'filter_normalize') {
      const sanitized = sanitizeMangaFilter(r.rawFilter);
      const idemp = sanitizeMangaFilter(sanitized);
      const sig1 = getMangaFilterSignature(sanitized);
      const sig2 = getMangaFilterSignature(idemp);
      const d = r.dims;
      const target = computeTargetFilterSize(
        d.origW, d.origH, d.scaleMode, d.readingMode, d.doublePage,
        undefined, d.stretch, 0, 0, { width: d.vpW, height: d.vpH }, d.dpr,
        { antiMoireEnabled: d.antiMoireEnabled, dotKeep: d.dotKeep },
      );
      resp.sanitized = sanitized;
      resp.idempotent = JSON.stringify(sanitized) === JSON.stringify(idemp) && sig1 === sig2;
      resp.signature = sig1;
      resp.target = target;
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
local koplugin_repo = arg[1]
local repo_root = arg[2]
local samples_path = arg[3]
local lua_out_path = arg[4]
local min_expected = tonumber(arg[5]) or 1

package.path = koplugin_repo .. "/?.lua;" .. koplugin_repo .. "/?/init.lua;" .. package.path
local ok, offload = pcall(require, "reader.offload_client")
if not ok then
    ok, offload = pcall(require, "offload_client")
end
if not ok then
    io.stderr:write("LuaJIT failed to load offload_client.lua: " .. tostring(offload) .. "\n")
    os.exit(1)
end
assert(type(offload) == "table", "offload_client.lua must return a table")

-- Hard assertions: never silently skip missing APIs.
assert(type(offload.parseCapabilities) == "function", "missing offload.parseCapabilities")
assert(type(offload.normalizeOffloadConfig) == "function", "missing offload.normalizeOffloadConfig")
assert(type(offload.buildSlotOffloadPlan) == "function", "missing offload.buildSlotOffloadPlan")
assert(type(offload.makeRawCacheKey) == "function", "missing offload.makeRawCacheKey")

-- Minimal dependency-free RFC 8259 JSON parser & serializer for stock LuaJIT.
local json_decode
do
    local parse_val
    local function skip_ws(s, i)
        local _, e = s:find("^[ \t\r\n]*", i)
        return e + 1
    end
    local function parse_str(s, i)
        i = i + 1
        local out = {}
        local n = #s
        while i <= n do
            local b = s:byte(i)
            if b == 34 then
                return table.concat(out), i + 1
            elseif b == 92 then
                i = i + 1
                local esc = s:sub(i, i)
                if esc == '"' or esc == '\\' or esc == '/' then out[#out + 1] = esc
                elseif esc == 'b' then out[#out + 1] = '\b'
                elseif esc == 'f' then out[#out + 1] = '\f'
                elseif esc == 'n' then out[#out + 1] = '\n'
                elseif esc == 'r' then out[#out + 1] = '\r'
                elseif esc == 't' then out[#out + 1] = '\t'
                elseif esc == 'u' then
                    local hex = s:sub(i + 1, i + 4)
                    local cp = tonumber(hex, 16)
                    assert(cp, "invalid \\u escape")
                    if cp < 0x80 then
                        out[#out + 1] = string.char(cp)
                    elseif cp < 0x800 then
                        out[#out + 1] = string.char(0xC0 + math.floor(cp / 64), 0x80 + (cp % 64))
                    else
                        out[#out + 1] = string.char(
                            0xE0 + math.floor(cp / 4096),
                            0x80 + (math.floor(cp / 64) % 64),
                            0x80 + (cp % 64)
                        )
                    end
                    i = i + 4
                else
                    error("invalid escape \\" .. esc)
                end
                i = i + 1
            else
                local j = s:find('[\\"]', i)
                if not j then error("unterminated string") end
                out[#out + 1] = s:sub(i, j - 1)
                i = j
            end
        end
        error("unterminated string")
    end
    local function parse_num(s, i)
        local _, e = s:find("^-?%d+%.?%d*[eE]?[+-]?%d*", i)
        local v = tonumber(s:sub(i, e))
        assert(v ~= nil, "invalid number at " .. tostring(i))
        return v, e + 1
    end
    local function parse_arr(s, i)
        local res = {}
        i = skip_ws(s, i + 1)
        if s:byte(i) == 93 then return res, i + 1 end
        local idx = 1
        while true do
            local v
            v, i = parse_val(s, i)
            res[idx] = v
            idx = idx + 1
            i = skip_ws(s, i)
            local b = s:byte(i)
            if b == 93 then return res, i + 1 end
            assert(b == 44, "expected ',' or ']' in array")
            i = skip_ws(s, i + 1)
        end
    end
    local function parse_obj(s, i)
        local res = {}
        i = skip_ws(s, i + 1)
        if s:byte(i) == 125 then return res, i + 1 end
        while true do
            assert(s:byte(i) == 34, "expected string key in object")
            local k, v
            k, i = parse_str(s, i)
            i = skip_ws(s, i)
            assert(s:byte(i) == 58, "expected ':' in object")
            i = skip_ws(s, i + 1)
            v, i = parse_val(s, i)
            res[k] = v
            i = skip_ws(s, i)
            local b = s:byte(i)
            if b == 125 then return res, i + 1 end
            assert(b == 44, "expected ',' or '}' in object")
            i = skip_ws(s, i + 1)
        end
    end
    parse_val = function(s, i)
        i = skip_ws(s, i)
        local b = s:byte(i)
        if b == 34 then return parse_str(s, i)
        elseif b == 123 then return parse_obj(s, i)
        elseif b == 91 then return parse_arr(s, i)
        elseif s:sub(i, i + 3) == "true" then return true, i + 4
        elseif s:sub(i, i + 4) == "false" then return false, i + 5
        elseif s:sub(i, i + 3) == "null" then return nil, i + 4
        else return parse_num(s, i)
        end
    end
    json_decode = function(s)
        local v = parse_val(s, 1)
        return v
    end
end

local function json_escape(s)
    return '"' .. tostring(s):gsub('[\\"\n\r\t]', {
        ['\\'] = '\\\\', ['"'] = '\\"', ['\n'] = '\\n', ['\r'] = '\\r', ['\t'] = '\\t'
    }) .. '"'
end

local function json_encode(val)
    local tv = type(val)
    if val == nil then return "null"
    elseif tv == "boolean" then return val and "true" or "false"
    elseif tv == "number" then return tostring(val)
    elseif tv == "string" then return json_escape(val)
    elseif tv == "table" then
        local keys = {}
        for k in pairs(val) do keys[#keys + 1] = tostring(k) end
        table.sort(keys)
        local parts = {}
        for i = 1, #keys do
            local k = keys[i]
            parts[i] = json_escape(k) .. ":" .. json_encode(val[k])
        end
        return "{" .. table.concat(parts, ",") .. "}"
    end
    error("unsupported json type " .. tv)
end

-- 1. Cross-check parseCapabilities against auth_status_capabilities.golden.json.
local auth_fh = assert(io.open(repo_root .. "/tests/contracts/eink_offload/auth_status_capabilities.golden.json", "rb"))
local auth_doc = json_decode(auth_fh:read("*a"))
auth_fh:close()

local caps_api = offload.parseCapabilities(auth_doc.authenticatedApiKey)
assert(caps_api.offload_enabled == true, "authenticatedApiKey offload_enabled must be true")
assert(caps_api.koreader_settings == true, "authenticatedApiKey koreader_settings must be true")
assert(caps_api.version == 1 and caps_api.pipeline_rev == 2, "authenticatedApiKey version/pipeline_rev mismatch")
assert(caps_api.max_edge == 3200 and caps_api.max_pixels == 40000000, "authenticatedApiKey caps limits mismatch")
assert(caps_api.dithers_set and caps_api.dithers_set.atkinson16 == true, "atkinson16 capability missing")
assert(caps_api.resamplers_set and caps_api.resamplers_set.spline36 == true and caps_api.resamplers_set.bilinear == true, "rev2 resamplers missing")

local caps_dis = offload.parseCapabilities(auth_doc.authenticatedOffloadDisabled)
assert(caps_dis.offload_enabled == false and caps_dis.koreader_settings == true, "disabled offload caps mismatch")

local caps_unauth = offload.parseCapabilities(auth_doc.unauthenticated)
assert(caps_unauth.offload_enabled == false and caps_unauth.koreader_settings == false, "unauthenticated caps mismatch")

-- 2. Cross-check parseResponseHeaders (when exported) on offload_presets_and_query.golden.json.
if type(offload.parseResponseHeaders) == "function" then
    local gp_fh = assert(io.open(repo_root .. "/tests/contracts/eink_offload/offload_presets_and_query.golden.json", "rb"))
    local gp_doc = json_decode(gp_fh:read("*a"))
    gp_fh:close()
    for i = 1, #gp_doc.cases do
        local gc = gp_doc.cases[i]
        local parsed_hdr = offload.parseResponseHeaders(gc.expectedHeaders)
        assert(parsed_hdr.fallback == false, "golden case should not be fallback: " .. tostring(gc.name))
        assert(parsed_hdr.preset == gc.expectedHeaders["X-MA-Offload-Preset"], "golden header preset mismatch: " .. tostring(gc.name))
    end
end

-- 3. Evaluate EVERY eink_offload luaCase sample from samples.jsonl through real
--    normalizeOffloadConfig + buildSlotOffloadPlan + makeRawCacheKey.
local in_fh = assert(io.open(samples_path, "rb"))
local out_fh = assert(io.open(lua_out_path, "wb"))
local processed = 0
local enabled_count = 0
local disabled_count = 0

for line in in_fh:lines() do
    if line ~= "" then
        local sample = json_decode(line)
        if sample.op == "eink_offload" and type(sample.luaCase) == "table" then
            local lc = sample.luaCase
            local norm_cfg = offload.normalizeOffloadConfig(lc.eff and lc.eff.server_offload or nil)
            assert(type(norm_cfg) == "table" and type(norm_cfg.mode) == "string", "normalizeOffloadConfig failed")
            assert(type(norm_cfg.anti_moire) == "string" and type(norm_cfg.dither) == "string", "normalizeOffloadConfig axes missing")
            assert(type(norm_cfg.sharpen) == "string" and type(norm_cfg.custom) == "table", "normalizeOffloadConfig sharpen/custom missing")

            local caps = offload.parseCapabilities(lc.ctx and lc.ctx.capabilities or nil)
            local plan_ctx = {
                capabilities = caps,
                screen_w = lc.ctx and lc.ctx.screen_w or 1404,
                screen_h = lc.ctx and lc.ctx.screen_h or 1872,
                is_color_screen = lc.ctx and lc.ctx.is_color_screen == true or false,
                offload_cfg = norm_cfg,
            }
            local plan = offload.buildSlotOffloadPlan(lc.slot, lc.item, lc.eff, plan_ctx)
            assert(type(plan) == "table" and type(plan.query) == "table", "buildSlotOffloadPlan must return plan table")

            -- Deterministic makeRawCacheKey check + parameter-sensitivity check.
            local k1 = offload.makeRawCacheKey("b_parity", 13, plan)
            local k2 = offload.makeRawCacheKey("b_parity", 13, plan)
            assert(k1 == k2, "makeRawCacheKey must be deterministic")
            local k_other_page = offload.makeRawCacheKey("b_parity", 14, plan)
            assert(k_other_page ~= k1, "makeRawCacheKey must vary by page number")

            if plan.enabled == true then
                enabled_count = enabled_count + 1
                assert(k1:find("^b_parity:13:eink:") ~= nil, "enabled makeRawCacheKey missing :eink: prefix")
                assert(type(plan.cache_sig) == "string" and #plan.cache_sig > 0, "enabled plan must produce non-empty cache_sig")

                -- Toggle invert_colors and verify makeRawCacheKey changes.
                local eff_mut = {}
                for ek, ev in pairs(lc.eff) do eff_mut[ek] = ev end
                eff_mut.invert_colors = not (lc.eff.invert_colors == true)
                local plan_mut = offload.buildSlotOffloadPlan(lc.slot, lc.item, eff_mut, plan_ctx)
                local k_mut = offload.makeRawCacheKey("b_parity", 13, plan_mut)
                assert(k_mut ~= k1, "makeRawCacheKey must be sensitive to invert_colors mutation")
            else
                disabled_count = disabled_count + 1
                assert(k1 == "b_parity:13", "disabled makeRawCacheKey must preserve legacy base key")
            end

            local q_str = {}
            for qk, qv in pairs(plan.query) do
                q_str[tostring(qk)] = tostring(qv)
            end
            out_fh:write(json_encode({
                id = sample.id,
                enabled = plan.enabled == true,
                preset = plan.preset or "",
                cache_sig = plan.cache_sig or "",
                raw_cache_key = k1,
                is_sliced = plan.is_sliced == true,
                compat_antiblur_active = plan.compat_antiblur_active == true,
                pipeline_rev = plan.pipeline_rev or 0,
                query = q_str,
            }) .. "\n")
            processed = processed + 1
        end
    end
end

in_fh:close()
out_fh:close()

assert(processed >= min_expected, string.format("LuaJIT processed %d < min_expected %d samples", processed, min_expected))
assert(enabled_count > 0, "LuaJIT must exercise enabled offload plans")
assert(disabled_count > 0, "LuaJIT must exercise disabled offload plans")
print(string.format("LUAJIT_KOPLUGIN_OK %d %d %d", processed, enabled_count, disabled_count))
"""


def _check_filter_normalize_py(sample: dict[str, Any], jr: dict[str, Any]) -> str | None:
    if not jr.get("idempotent"):
        return "sanitizeMangaFilter/getMangaFilterSignature is not idempotent"
    san = jr.get("sanitized") or {}
    am = san.get("antiMoire") or {}
    lv = san.get("level") or {}
    mo = san.get("monochrome") or {}
    if am.get("interpolation") not in ("lanczos3", "spline36", "mitchell", "bicubic", "bilinear", "area"):
        return f"invalid sanitized interpolation {am.get('interpolation')!r}"
    if not (0 <= am.get("descreen", -1) <= 100):
        return f"descreen out of range: {am.get('descreen')}"
    if not (0 <= am.get("sharpenAmount", -1) <= 200):
        return f"sharpenAmount out of range: {am.get('sharpenAmount')}"
    if not (0.3 <= float(am.get("sharpenRadius", 0)) <= 3.0):
        return f"sharpenRadius out of range: {am.get('sharpenRadius')}"
    if not (0 <= am.get("sharpenThreshold", -1) <= 20):
        return f"sharpenThreshold out of range: {am.get('sharpenThreshold')}"
    if not (0 <= lv.get("black", -1) <= 95 and 5 <= lv.get("white", -1) <= 100 and lv["white"] >= lv["black"] + 5):
        return f"level black/white invariant broken: {lv}"
    if not (5 <= lv.get("center", -1) <= 95):
        return f"level center out of range: {lv}"
    if not (0 <= lv.get("minimum", -1) <= 95 and 5 <= lv.get("maximum", -1) <= 100 and lv["maximum"] >= lv["minimum"] + 1):
        return f"level min/max invariant broken: {lv}"
    if not (0 <= mo.get("intensity", -1) <= 100):
        return f"monochrome intensity out of range: {mo}"
    tint = str(mo.get("tintColor") or "")
    if len(tint) != 7 or not tint.startswith("#") or tint != tint.lower():
        return f"invalid monochrome tintColor: {tint!r}"
    tgt = jr.get("target") or {}
    tw, th = int(tgt.get("width", 0)), int(tgt.get("height", 0))
    d = sample["dims"]
    if tw < 1 or th < 1 or tw > 8192 or th > 8192 or tw * th > 32_000_000:
        return f"target dimensions exceeded hard caps: {tw}x{th}"
    if (not d["stretch"] or d["dotKeep"]) and (tw > d["origW"] or th > d["origH"]):
        return f"upscaled despite !stretch/dotKeep: {tw}x{th} > {d['origW']}x{d['origH']}"
    return None


def _compare_results(
    samples: list[dict[str, Any]],
    go_einkimg_map: dict[int, dict[str, Any]],
    go_offload_map: dict[int, dict[str, Any]],
    js_map: dict[int, dict[str, Any]],
    lua_map: dict[int, dict[str, Any]],
) -> tuple[dict[str, int], list[str], int]:
    counts: dict[str, int] = {}
    mismatches: list[str] = []
    max_pixel_diff = 0

    for s in samples:
        sid = int(s["id"])
        op = str(s["op"])
        counts[op] = counts.get(op, 0) + 1
        jr = js_map.get(sid)

        if op == "spa_nfkc":
            if jr is None:
                mismatches.append(f"id={sid} (spa_nfkc): missing js output")
                continue
            want = unicodedata.normalize("NFKC", str(s["text"])).lower().strip()
            if jr.get("normalized") != want or not jr.get("idempotent", False):
                mismatches.append(
                    f"id={sid} spa_nfkc ({s['text']!r}): py={want!r} js={jr.get('normalized')!r} idemp={jr.get('idempotent')}"
                )
            continue

        if op == "filter_normalize":
            if jr is None:
                mismatches.append(f"id={sid} (filter_normalize): missing js output")
                continue
            err = _check_filter_normalize_py(s, jr)
            if err:
                mismatches.append(f"id={sid} filter_normalize: {err}")
            continue

        if op == "eink_offload":
            gr = go_offload_map.get(sid)
            if gr is None or jr is None:
                mismatches.append(f"id={sid} (eink_offload): missing output (go={gr is not None}, js={jr is not None})")
                continue
            g_err = bool(gr.get("error"))
            j_err = bool(jr.get("error"))
            if g_err != j_err:
                mismatches.append(
                    f"id={sid} eink_offload ({s.get('rawQuery') or s.get('query')}): "
                    f"go_err={gr.get('error')!r} js_err={jr.get('error')!r}"
                )
                continue
            if not g_err:
                for key in (
                    "preset", "w", "h", "fit", "crop", "part", "rotate", "kernel",
                    "gray", "autoLevels", "invert", "descreen", "descreenAdaptive",
                    "usm", "usmT", "antiRainbow", "dither", "format", "quality",
                    "appliedOps", "appliedOpsHeader", "canonicalHash",
                ):
                    if gr.get(key) != jr.get(key):
                        mismatches.append(
                            f"id={sid} eink_offload.{key} ({s.get('rawQuery') or s.get('query')}): "
                            f"go={gr.get(key)!r} js={jr.get(key)!r}"
                        )
                        break
                else:
                    # Check float fields (gamma, usmR, levels, subrect).
                    if abs(float(gr.get("gamma", 1.0)) - float(jr.get("gamma", 1.0))) > 1e-9:
                        mismatches.append(f"id={sid} eink_offload.gamma: go={gr.get('gamma')} js={jr.get('gamma')}")
                    elif abs(float(gr.get("usmR", 1.0)) - float(jr.get("usmR", 1.0))) > 1e-9:
                        mismatches.append(f"id={sid} eink_offload.usmR: go={gr.get('usmR')} js={jr.get('usmR')}")
                    else:
                        gsr, jsr = gr.get("subrect"), jr.get("subrect")
                        if (gsr is None) != (jsr is None):
                            mismatches.append(f"id={sid} eink_offload.subrect presence mismatch: go={gsr} js={jsr}")
                        elif gsr is not None and jsr is not None:
                            for fk in ("x", "y", "w", "h"):
                                if abs(float(gsr[fk]) - float(jsr[fk])) > 1e-9:
                                    mismatches.append(f"id={sid} eink_offload.subrect.{fk}: go={gsr} js={jsr}")
                                    break

                # Assert golden contract expectations directly against Go parseEinkOffloadQuery.
                if s.get("expectedPreset") and gr.get("preset") != s["expectedPreset"]:
                    mismatches.append(
                        f"id={sid} golden({s.get('name')}) preset: go={gr.get('preset')!r} want={s['expectedPreset']!r}"
                    )
                if s.get("expectedAppliedOpsHeader") and gr.get("appliedOpsHeader") != s["expectedAppliedOpsHeader"]:
                    mismatches.append(
                        f"id={sid} golden({s.get('name')}) appliedOpsHeader: "
                        f"go={gr.get('appliedOpsHeader')!r} want={s['expectedAppliedOpsHeader']!r}"
                    )
                if s.get("expectedFormat") and gr.get("format") != s["expectedFormat"]:
                    mismatches.append(
                        f"id={sid} golden({s.get('name')}) format: go={gr.get('format')!r} want={s['expectedFormat']!r}"
                    )

            # Assert real LuaJIT plan <-> Go parseEinkOffloadQuery parity when koplugin ran.
            lr = lua_map.get(sid)
            if lr is not None and lr.get("enabled"):
                if g_err:
                    mismatches.append(f"id={sid} LuaJIT->Go: Go rejected valid LuaJIT plan {lr.get('query')}: {gr.get('error')}")
                    continue
                lq = lr.get("query") or {}
                if gr.get("preset") != lr.get("preset"):
                    mismatches.append(f"id={sid} LuaJIT->Go preset: lua={lr.get('preset')!r} go={gr.get('preset')!r}")
                elif gr.get("gray") != (str(lq.get("gray", "1")) == "1"):
                    mismatches.append(f"id={sid} LuaJIT->Go gray: lua={lq.get('gray')!r} go={gr.get('gray')!r}")
                elif gr.get("crop") != (str(lq.get("crop", "0")) == "1"):
                    mismatches.append(f"id={sid} LuaJIT->Go crop: lua={lq.get('crop')!r} go={gr.get('crop')!r}")
                elif gr.get("fit") != str(lq.get("fit", "contain")):
                    mismatches.append(f"id={sid} LuaJIT->Go fit: lua={lq.get('fit')!r} go={gr.get('fit')!r}")
                elif gr.get("invert") != (str(lq.get("invert", "0")) == "1"):
                    mismatches.append(f"id={sid} LuaJIT->Go invert: lua={lq.get('invert')!r} go={gr.get('invert')!r}")
                elif gr.get("rotate") != int(lq.get("rotate", "0")):
                    mismatches.append(f"id={sid} LuaJIT->Go rotate: lua={lq.get('rotate')!r} go={gr.get('rotate')!r}")
                elif "subrect" in lq:
                    gsr = gr.get("subrect")
                    lvals = [float(v) for v in str(lq["subrect"]).split(",")]
                    if not gsr or gr.get("part") != "full":
                        mismatches.append(f"id={sid} LuaJIT->Go subrect/part mismatch: lq={lq} go={gr}")
                    elif any(abs(float(gsr[k]) - lvals[i]) > 1e-4 for i, k in enumerate(("x", "y", "w", "h"))):
                        mismatches.append(f"id={sid} LuaJIT->Go subrect values mismatch: lua={lvals} go={gsr}")
                elif "part" in lq and gr.get("part") != str(lq["part"]):
                    mismatches.append(f"id={sid} LuaJIT->Go part: lua={lq.get('part')!r} go={gr.get('part')!r}")
                elif "descreen" in lq and gr.get("descreen") != int(lq["descreen"]):
                    mismatches.append(f"id={sid} LuaJIT->Go descreen: lua={lq.get('descreen')!r} go={gr.get('descreen')!r}")
                elif "resample" in lq:
                    want_k = "catmullrom" if lq["resample"] == "bicubic" else lq["resample"]
                    if gr.get("kernel") != want_k:
                        mismatches.append(f"id={sid} LuaJIT->Go kernel: lua={lq.get('resample')!r} go={gr.get('kernel')!r}")
                if "dither" in lq:
                    want_d = lq["dither"] if gr.get("gray") else "none"
                    if gr.get("dither") != want_d:
                        mismatches.append(f"id={sid} LuaJIT->Go dither: lua={lq.get('dither')!r} go={gr.get('dither')!r}")
                if lr.get("compat_antiblur_active") and lr.get("preset") != "custom" and "descreen_adaptive" in lq:
                    mismatches.append(f"id={sid} LuaJIT rev1 compat emitted descreen_adaptive unexpectedly: {lq}")
            continue

        gr = go_einkimg_map.get(sid)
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
                mismatches.append(f"id={sid} scale_adaptive ({s}): go={gr} js={jr}")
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

    samples, expected_lua_cases = _build_samples(repo_root, args.samples)

    with tempfile.TemporaryDirectory(prefix="ma-cross-lang-parity-") as td:
        td_path = Path(td)
        lua_in_jsonl = td_path / "lua_samples.jsonl"
        lua_out_jsonl = td_path / "lua_out.jsonl"
        einkimg_in_jsonl = td_path / "einkimg_in.jsonl"
        einkimg_out_jsonl = td_path / "go_einkimg_out.jsonl"
        offload_in_jsonl = td_path / "offload_in.jsonl"
        offload_out_jsonl = td_path / "go_offload_out.jsonl"
        node_in_jsonl = td_path / "node_in.jsonl"
        js_out_jsonl = td_path / "js_out.jsonl"
        node_script = td_path / "eval_node.cjs"

        # 1. Optional read-only LuaJIT check FIRST so its real buildSlotOffloadPlan queries
        #    are directly cross-checked by Go `parseEinkOffloadQuery` and Node.js!
        lua_map: dict[int, dict[str, Any]] = {}
        luajit_status = "SKIP (peer koplugin absent)"
        offload_lua = koplugin_repo / "reader" / "offload_client.lua"
        if not offload_lua.is_file():
            offload_lua = koplugin_repo / "offload_client.lua"
        if offload_lua.is_file():
            luajit_bin = shutil.which("luajit")
            if not luajit_bin:
                luajit_status = "SKIP (luajit not installed)"
            else:
                with lua_in_jsonl.open("w", encoding="utf-8") as fh:
                    for item in samples:
                        if item["op"] == "eink_offload" and "luaCase" in item:
                            fh.write(json.dumps(item, ensure_ascii=False) + "\n")
                lua_script = td_path / "check_koplugin.lua"
                lua_script.write_text(LUA_KOPLUGIN_CHECK, encoding="utf-8")
                lua_proc = subprocess.run(
                    [
                        luajit_bin,
                        str(lua_script),
                        str(koplugin_repo),
                        str(repo_root),
                        str(lua_in_jsonl),
                        str(lua_out_jsonl),
                        str(expected_lua_cases),
                    ],
                    capture_output=True,
                    text=True,
                )
                if lua_proc.returncode != 0 or "LUAJIT_KOPLUGIN_OK" not in lua_proc.stdout:
                    sys.stderr.write("[FAIL] LuaJIT koplugin parity failed:\n")
                    sys.stderr.write(lua_proc.stdout + lua_proc.stderr)
                    return 1
                lua_map = {
                    int(row["id"]): row
                    for row in (json.loads(line) for line in lua_out_jsonl.read_text(encoding="utf-8").splitlines() if line.strip())
                }
                # Feed real LuaJIT-produced `plan.query` tables directly into Go + Node evaluators.
                for item in samples:
                    lr = lua_map.get(int(item["id"]))
                    if lr and lr.get("enabled") and isinstance(lr.get("query"), dict):
                        item["query"] = lr["query"]
                rel_lua = offload_lua.relative_to(koplugin_repo).as_posix()
                enabled_n = sum(1 for v in lua_map.values() if v.get("enabled"))
                luajit_status = f"PASS ({rel_lua}, {len(lua_map)} plans/{enabled_n} enabled)"

        # Write domain-routed JSONL files for Go (internal/einkimg + internal/httpserver) & Node.js.
        einkimg_ops = {"natsort", "cjk", "eink_params", "scale_adaptive", "odd_prime_render"}
        with (
            einkimg_in_jsonl.open("w", encoding="utf-8") as fh_einkimg,
            offload_in_jsonl.open("w", encoding="utf-8") as fh_offload,
            node_in_jsonl.open("w", encoding="utf-8") as fh_node,
        ):
            for item in samples:
                # Strip bulky luaCase before sending to Go/Node JSONL pipelines.
                compact = {k: v for k, v in item.items() if k != "luaCase"}
                line = json.dumps(compact, ensure_ascii=False) + "\n"
                fh_node.write(line)
                if item["op"] in einkimg_ops:
                    fh_einkimg.write(line)
                elif item["op"] == "eink_offload":
                    fh_offload.write(line)

        node_script.write_text(NODE_EVALUATOR_JS, encoding="utf-8")

        # 2. Run Go (both internal/einkimg and internal/httpserver in a single `go test` invocation)
        #    and Node.js concurrently to keep total wall-clock runtime < 5s.
        go_env = dict(os.environ)
        go_env["MA_CROSS_LANG_PARITY_IN"] = str(einkimg_in_jsonl)
        go_env["MA_CROSS_LANG_PARITY_OUT"] = str(einkimg_out_jsonl)
        go_env["MA_CROSS_LANG_OFFLOAD_IN"] = str(offload_in_jsonl)
        go_env["MA_CROSS_LANG_OFFLOAD_OUT"] = str(offload_out_jsonl)

        node_proc = subprocess.Popen(
            ["node", "--experimental-strip-types", str(node_script), str(repo_root), str(node_in_jsonl), str(js_out_jsonl)],
            cwd=str(repo_root),
            stdout=subprocess.PIPE,
            stderr=subprocess.PIPE,
            text=True,
        )
        go_proc = subprocess.run(
            [
                "go", "test", "-count=1",
                "./internal/einkimg", "./internal/httpserver",
                "-run", "^(TestCrossLangParityHelper|TestCrossLangEinkOffloadParityDriver)$",
            ],
            cwd=str(repo_root),
            env=go_env,
            capture_output=True,
            text=True,
        )
        node_stdout, node_stderr = node_proc.communicate()

        if go_proc.returncode != 0:
            sys.stderr.write("[FAIL] Go parity evaluator failed:\n")
            sys.stderr.write(go_proc.stdout + go_proc.stderr)
            return 1
        if node_proc.returncode != 0:
            sys.stderr.write("[FAIL] Node.js parity evaluator failed:\n")
            sys.stderr.write(node_stdout + node_stderr)
            return 1

        go_einkimg_map = {
            int(row["id"]): row
            for row in (json.loads(line) for line in einkimg_out_jsonl.read_text(encoding="utf-8").splitlines() if line.strip())
        }
        go_offload_map = {
            int(row["id"]): row
            for row in (json.loads(line) for line in offload_out_jsonl.read_text(encoding="utf-8").splitlines() if line.strip())
        }
        js_map = {
            int(row["id"]): row
            for row in (json.loads(line) for line in js_out_jsonl.read_text(encoding="utf-8").splitlines() if line.strip())
        }

    counts, mismatches, max_pixel_diff = _compare_results(samples, go_einkimg_map, go_offload_map, js_map, lua_map)
    elapsed = time.monotonic() - t0

    provenance = {
        "natsort": "Go(prod)<->JS(ref-oracle)",
        "cjk": "Go(prod)<->JS(ref-oracle)",
        "spa_nfkc": "Py(ref)<->JS(prod:25-detail-modals-book.js)",
        "eink_params": "Go(prod:einkimg)<->JS(ref-oracle)",
        "eink_offload": (
            "Go(prod:httpserver)<->JS(ref-oracle)<->LuaJIT(prod)"
            if lua_map
            else "Go(prod:httpserver)<->JS(ref-oracle)"
        ),
        "scale_adaptive": "Go(prod:einkimg)<->JS(prod:ReaderFilterTypes.ts)",
        "filter_normalize": "Py(ref)<->JS(prod:ReaderFilterTypes.ts)",
        "odd_prime_render": "Go(prod:einkimg)<->JS(prod:export-filter-golden.cjs)",
    }
    summary_parts = ", ".join(f"{k}[{provenance.get(k, '?')}]={v}" for k, v in sorted(counts.items()))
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
