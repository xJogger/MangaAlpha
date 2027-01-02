"""Android KVM emulator real-manga bubble magnifier dual-mode verification runner."""

from __future__ import annotations

import argparse
import json
import math
import os
from pathlib import Path
import re
import secrets
import shutil
import signal
import struct
import sys
import tempfile
import time
import unittest
from zipfile import BadZipFile, ZIP_STORED, ZipFile
import zlib

from .adb import (
    AdbClient,
    _TerminationSignal,
    install_signal_handlers,
    resolve_adb_serial,
    resolve_network,
)
from .logcat_audit import (
    CIRCUIT_BREAKER_MESSAGES,
    analyze_logcat,
    observe_app_pids,
)
from .png_io import (
    MAX_SHEET_HEIGHT,
    MAX_SHEET_WIDTH,
    build_contact_sheet,
    read_image_dimensions,
    verify_png_screenshot,
)
from .server_fixture import (
    choose_temp_base,
    ensure_server_binary,
    find_free_port,
    http_json,
    resolve_git_short_commit,
    seed_real_bubble_server,
    start_temp_server,
    stop_temp_server,
    wait_bubble_config,
    wait_server_health,
)
from .ui_xml import (
    detect_reader_viewport_bounds,
    enter_text_in_node,
    find_editable_nodes,
    find_node_by_text,
    node_label,
    parse_reader_page_indicator,
    parse_ui_nodes,
    wait_for_ui_condition,
)

SERIES_TITLE = "RealBubbleCorpus"
BOOK_TITLE = "RealBubbleTest"
USERNAME = "bubbleadmin"
PACKAGE_NAME = "io.github.xjogger.mangaalpha"
MAIN_ACTIVITY = "io.github.xjogger.mangaalpha/io.github.xjogger.fakekomga115.mihon.StandardMihonActivity"
READER_ACTIVITY_TOKEN = "NativeReaderActivity"

REMOTE_SHOT = "/data/local/tmp/ma_rb_shot.png"
REMOTE_UI_XML = "/data/local/tmp/ma_rb_ui.xml"

# Hard pre-check thresholds (matching BubbleRuntimeBudget STANDARD_MIN_RAM_BYTES = 3686 MiB).
MIN_MEMTOTAL_KB = 3774873
REQUIRED_X86_64_LIBS = (
    "lib/x86_64/libmangaresample.so",
    "lib/x86_64/libgojni.so",
)
REQUIRED_MABM_ASSET = "assets/bubble_micro_unet_v2.mabm"
REQUIRED_MABM_ARCH = 4
SUPPORTED_MABM_ARCHES = (4, 5)
REQUIRED_MABM_INPUT_SIZE = 384

X86_64_APK_ERROR_HINT = (
    "请传入含 x86_64 ABI 的 :app:assembleStandardDebug 双 ABI APK，"
    "严禁对 x86_64 KVM 模拟器传入纯 ARM64 包"
)
LOW_MEM_EMU_ERROR_HINT = (
    "请先启动 Android Emulator (API 34, >=4096MB RAM, 4 cores) 或通过 ANDROID_EMU_WRAPPER "
    "指定模拟器启动器（如 `--api 34 --memory 4352 --cores 4`），"
    "避免触发标准版 4GB 气泡硬件淘汰红线"
)

# Exact Chinese UI labels verified against Android reader Kotlin sources.
UI_NATURAL_STICKER_DESC = "原位放大的漫画气泡"
UI_CLASSIC_CLOSE_DESC = "关闭气泡放大"
UI_CLASSIC_IMAGE_DESC = "放大的漫画气泡"
UI_CLASSIC_PAGE_MENU_DESC = "页面菜单"
UI_ALL_BUBBLE_OVERLAY_DESCS = (
    UI_NATURAL_STICKER_DESC,
    UI_CLASSIC_CLOSE_DESC,
    UI_CLASSIC_IMAGE_DESC,
    UI_CLASSIC_PAGE_MENU_DESC,
)
UI_PAGE_ACTION_SAVE = "保存到相册"
UI_PAGE_ACTION_SHARE = "分享图片"
UI_PAGE_ACTION_COPY = "复制到剪贴板"
UI_CHROME_SETTINGS = "阅读设置"
UI_CHROME_BUBBLE = "气泡放大"
UI_TAB_GENERAL = "常规"
UI_STYLE_NATURAL = "原位气泡贴纸"
UI_STYLE_CLASSIC = "经典浮窗卡片"
UI_TRIGGER_TAP = "开启时轻点气泡"
UI_TRIGGER_LONG_PRESS = "长按气泡放大"

# Generic prototype buckets (strictly zero real manga/character/author/dialogue names).
CORE_PROTOTYPE_BUCKETS = (
    ("broken_small", ("broken", "breach", "open_rim", "small_broken", "gap", "leak", "破口", "缺口", "小泡")),
    ("half_burst", ("burst", "explosion", "half_burst", "jagged", "spiky", "爆炸", "半边", "锯齿")),
    ("urchin_360", ("urchin", "bristle", "radial", "360", "海胆", "放射", "刺泡", "毛刺")),
    ("dark_night", ("dark", "night", "black_bg", "inverted", "double_round", "夜空", "黑底", "双圆", "反白")),
    ("shojo_thin_hair", ("shojo", "thin", "fine_rim", "hair", "delicate", "细框", "黑发", "少女")),
)

PREFERRED_BLANK_CASE_IDS = ("blank_woods_4a",)
PREFERRED_BLANK_PAGE_IDS = ("book_c_p020",)


def log(msg: str) -> None:
    print(f"[real-bubble] {msg}", flush=True)


# ---------------------------------------------------------------------------
# Hard Pre-check 1: APK ABI & BubbleMicroUNet v4/v5 (.mabm arch=4|5, S=384) check
# ---------------------------------------------------------------------------

def compute_arch4_expected_layout(
    c0: int,
    c1: int,
    c2: int,
    c3: int,
    cb: int,
    n_bot: int,
    cr: int,
    out_ch: int,
    in_ch: int,
    d_attn: int,
    quant_mode: int,
) -> tuple[int, int, int, int]:
    w = in_ch * c0 * 9
    b = c0

    def ds_conv(ic: int, oc: int) -> tuple[int, int]:
        return ic * (9 + oc), ic + oc

    def ds_res(ch: int) -> tuple[int, int]:
        return ch * (9 + ch), 2 * ch

    layers = [
        ds_res(c0),
        ds_conv(c0, c1),
        ds_res(c1),
        ds_conv(c1, c2),
        ds_res(c2),
        ds_conv(c2, c3),
        ds_res(c3),
        ds_conv(c3, cb),
        *(ds_res(cb) for _ in range(n_bot)),
    ]
    if d_attn > 0:
        layers.append((3 * d_attn * cb, 3 * d_attn))
        layers.append((cb * d_attn, cb))
    layers.extend([
        ds_conv(cb + c3, c3),
        ds_conv(c3 + c2, c2),
        ds_conv(c2 + c1, c1),
        ((c1 + c0 + in_ch) * cr, cr),
        ds_res(cr),
        ds_res(cr),
        (cr * out_ch, out_ch),
    ])
    for dw, db in layers:
        w += dw
        b += db
    exp_scales = b if quant_mode == 1 else 0
    bytes_per_w = 1 if quant_mode == 1 else 2
    expected_bytes = 64 + exp_scales * 2 + w * bytes_per_w + b * 4
    return w, b, exp_scales, expected_bytes


def compute_arch5_expected_layout(
    c0: int,
    c1: int,
    c2: int,
    c3: int,
    cb: int,
    n_bot: int,
    cr: int,
    out_ch: int,
    in_ch: int,
    d_attn: int,
    quant_mode: int,
) -> tuple[int, int, int, int]:
    w = in_ch * c0 * 9
    b = c0

    def ds_conv(ic: int, oc: int) -> tuple[int, int]:
        return ic * (9 + oc), ic + oc

    def ds_res(ch: int) -> tuple[int, int]:
        return ch * (9 + ch), 2 * ch

    def ds_res_strip(ch: int) -> tuple[int, int]:
        return ch * (9 + 15 + 15 + ch), 4 * ch

    layers = [
        ds_res(c0),
        ds_conv(c0, c1),
        ds_res_strip(c1),
        ds_conv(c1, c2),
        ds_res_strip(c2),
        ds_conv(c2, c3),
        ds_res(c3),
        ds_conv(c3, cb),
        *(ds_res(cb) for _ in range(n_bot)),
    ]
    if d_attn > 0:
        layers.append((3 * d_attn * cb, 3 * d_attn))
        layers.append((cb * d_attn, cb))
    layers.extend([
        ds_conv(cb + c3, c3),
        ds_conv(c3 + c2, c2),
        ds_conv(c2 + c1, c1),
        ((c1 + c0 + in_ch) * cr, cr),
        ds_res(cr),
        ds_res(cr),
        (cr * out_ch, out_ch),
    ])
    for dw, db in layers:
        w += dw
        b += db
    exp_scales = b if quant_mode in (1, 2) else 0
    expected_bytes = 64 + exp_scales * 2 + w + b * 4
    return w, b, exp_scales, expected_bytes


def validate_mabm_v4_384(data: bytes, source_label: str = REQUIRED_MABM_ASSET) -> dict:
    # Parity with C++ bubbleComputeArch4ParamCounts / bubbleComputeArch5ParamCounts — INVARIANT(§6.15)
    if len(data) < 64 or data[:4] != b"MABM":
        raise RuntimeError(f"Invalid MABM header in {source_label} ({len(data)} bytes)")
    version, arch_id, input_size, weight_count, bias_count, expected_crc = struct.unpack_from("<6I", data, 4)
    if version != 2 or arch_id not in SUPPORTED_MABM_ARCHES or input_size != REQUIRED_MABM_INPUT_SIZE:
        raise RuntimeError(
            f"Unsupported MABM model in {source_label}: got version={version}, arch={arch_id}, S={input_size}; "
            f"expected version=2, arch in {SUPPORTED_MABM_ARCHES}, S={REQUIRED_MABM_INPUT_SIZE}"
        )
    c0, c1, c2, c3, cb, n_bot, cr, out_ch = struct.unpack_from("<8H", data, 28)
    in_ch, d_attn, num_heads, quant_mode = struct.unpack_from("<4H", data, 44)
    (scale_count,) = struct.unpack_from("<I", data, 52)
    if any(byte != 0 for byte in data[56:64]):
        raise RuntimeError(f"arch={arch_id} MABM reserved header bytes [56..63] must be zero in {source_label}")
    ch_align_mask = 1 if arch_id == 5 else 3
    if any(ch < 8 or ch > 768 or (ch & ch_align_mask) != 0 for ch in (c0, c1, c2, c3, cb)):
        raise RuntimeError(f"arch={arch_id} MABM invalid encoder/bottleneck channel spec in {source_label}")
    if n_bot < 1 or n_bot > 4 or cr < 8 or cr > 128 or (cr & ch_align_mask) != 0:
        raise RuntimeError(f"arch={arch_id} MABM invalid n_bot={n_bot} or cr={cr} in {source_label}")
    if out_ch < 1 or out_ch > 3 or in_ch != 5:
        raise RuntimeError(f"arch={arch_id} MABM invalid in_ch={in_ch} or out_ch={out_ch} in {source_label}")
    if d_attn == 0:
        if num_heads != 0:
            raise RuntimeError(f"arch={arch_id} MABM d_attn=0 requires num_heads=0, got {num_heads}")
    else:
        if (
            d_attn < 16
            or d_attn > 128
            or (d_attn & 3) != 0
            or num_heads not in (1, 2, 4, 8)
            or (d_attn % num_heads) != 0
        ):
            raise RuntimeError(f"arch={arch_id} MABM invalid MHSA d_attn={d_attn} num_heads={num_heads}")
    if arch_id == 4:
        if quant_mode not in (0, 1):
            raise RuntimeError(f"arch=4 MABM invalid quant_mode={quant_mode}")
        w, b, exp_scales, expected_bytes = compute_arch4_expected_layout(
            c0, c1, c2, c3, cb, n_bot, cr, out_ch, in_ch, d_attn, quant_mode
        )
    else:
        if quant_mode not in (1, 2):
            raise RuntimeError(f"arch=5 MABM invalid quant_mode={quant_mode}")
        w, b, exp_scales, expected_bytes = compute_arch5_expected_layout(
            c0, c1, c2, c3, cb, n_bot, cr, out_ch, in_ch, d_attn, quant_mode
        )
    if (weight_count, bias_count, scale_count, len(data)) != (w, b, exp_scales, expected_bytes):
        raise RuntimeError(
            f"arch={arch_id} MABM size mismatch in {source_label}: "
            f"header=({weight_count},{bias_count},{scale_count},{len(data)}) "
            f"expected=({w},{b},{exp_scales},{expected_bytes})"
        )
    if arch_id == 5 and quant_mode == 2:
        w_start = 64 + scale_count * 2
        if 0x80 in data[w_start : w_start + weight_count]:
            raise RuntimeError(
                f"arch=5 W8A8 MABM weight payload contains forbidden INT8_MIN (-128 / 0x80) in {source_label}"
            )
    actual_crc = zlib.crc32(data[64:]) & 0xFFFFFFFF
    if actual_crc != expected_crc:
        raise RuntimeError(
            f"arch={arch_id} MABM CRC32 mismatch in {source_label}: actual=0x{actual_crc:08x}, expected=0x{expected_crc:08x}"
        )
    return {
        "version": version,
        "arch": arch_id,
        "inputSize": input_size,
        "inChannels": in_ch,
        "outChannels": out_ch,
        "dAttn": d_attn,
        "numHeads": num_heads,
        "quantMode": quant_mode,
        "weightCount": weight_count,
        "biasCount": bias_count,
        "scaleCount": scale_count,
        "bytes": len(data),
        "crc32": f"0x{actual_crc:08x}",
    }


def validate_apk_precheck(apk_path: Path) -> dict:
    """Strictly verify x86_64 JNI libraries and arch=4|5 S=384 .mabm inside the APK."""
    if not apk_path.is_file():
        raise RuntimeError(f"APK file not found: {apk_path}")
    try:
        zf = ZipFile(apk_path, "r")
    except BadZipFile as err:
        raise RuntimeError(f"APK is not a valid ZIP archive: {apk_path}: {err}") from err

    with zf:
        infos = {info.filename: info for info in zf.infolist()}
        present_abis = sorted({
            parts[1]
            for name in infos
            for parts in (name.split("/"),)
            if len(parts) >= 3 and parts[0] == "lib" and parts[2].endswith(".so")
        })
        missing_x86 = [
            lib for lib in REQUIRED_X86_64_LIBS if lib not in infos or infos[lib].file_size <= 0
        ]
        if missing_x86:
            raise RuntimeError(
                f"APK ABI 预检失败（缺失 {', '.join(missing_x86)}，当前 APK 仅含 ABI: {present_abis or ['none']}）："
                f"{X86_64_APK_ERROR_HINT}"
            )

        if REQUIRED_MABM_ASSET not in infos or infos[REQUIRED_MABM_ASSET].file_size < 64:
            raise RuntimeError(
                f"APK 权重预检失败：缺失 {REQUIRED_MABM_ASSET}（请传入标准版 standardDebug APK，严禁传入 eink 包）"
            )
        mabm_bytes = zf.read(REQUIRED_MABM_ASSET)
        mabm_info = validate_mabm_v4_384(mabm_bytes, REQUIRED_MABM_ASSET)

        return {
            "apkName": apk_path.name,
            "abis": present_abis,
            "x86_64Libs": {lib: infos[lib].file_size for lib in REQUIRED_X86_64_LIBS},
            "mabm": mabm_info,
        }


# ---------------------------------------------------------------------------
# Hard Pre-check 2: 4GB RAM MemTotal pre-check (>= 3774873 kB / >= 3686 MiB)
# ---------------------------------------------------------------------------

def parse_memtotal_kb(meminfo_text: str) -> int:
    m = re.search(r"^\s*MemTotal\s*:\s*(\d+)\s*kB\b", meminfo_text or "", re.IGNORECASE | re.MULTILINE)
    if not m:
        raise RuntimeError("Failed to parse MemTotal from /proc/meminfo")
    return int(m.group(1))


def validate_emulator_ram(meminfo_text: str, low_ram_prop: str = "") -> dict:
    mem_total_kb = parse_memtotal_kb(meminfo_text)
    mem_total_mib = round(mem_total_kb / 1024.0, 1)
    if mem_total_kb < MIN_MEMTOTAL_KB:
        raise RuntimeError(
            f"模拟器内存不足：MemTotal={mem_total_kb} kB ({mem_total_mib} MiB) < {MIN_MEMTOTAL_KB} kB (3686 MiB)。"
            f"{LOW_MEM_EMU_ERROR_HINT}"
        )
    if (low_ram_prop or "").strip().lower() == "true":
        raise RuntimeError(
            f"模拟器标记了 ro.config.low_ram=true，会触发标准版气泡硬件淘汰红线。{LOW_MEM_EMU_ERROR_HINT}"
        )
    return {
        "memTotalKb": mem_total_kb,
        "memTotalMiB": mem_total_mib,
        "minRequiredKb": MIN_MEMTOTAL_KB,
        "lowRamProp": (low_ram_prop or "").strip(),
    }


def check_corpus_presence(corpus_dir: Path, require_corpus: bool) -> tuple[bool, str]:
    manifest_path = corpus_dir / "manifest.json"
    if corpus_dir.is_dir() and manifest_path.is_file():
        return True, str(manifest_path)
    if require_corpus:
        raise RuntimeError(f"Real bubble corpus missing (directory or manifest.json not found): {corpus_dir}")
    return False, (
        f"[SKIP] Real bubble corpus not found at {corpus_dir} (missing manifest.json); "
        "pass --require-corpus to fail instead of skipping."
    )


# ---------------------------------------------------------------------------
# Corpus manifest parsing, prototype bucketing, and CBZ assembly
# ---------------------------------------------------------------------------

def _canonical_page_stem(ref: str) -> str:
    cleaned = str(ref or "").strip().replace("\\", "/")
    if not cleaned:
        return ""
    name = cleaned.rsplit("/", 1)[-1]
    return Path(name).stem if "." in name else name


def _extract_case_xy(case: dict, img_w: int = 0, img_h: int = 0) -> tuple[float, float] | None:
    nx = ny = None
    if "nx" in case and "ny" in case:
        nx, ny = case["nx"], case["ny"]
    elif "tapNx" in case and "tapNy" in case:
        nx, ny = case["tapNx"], case["tapNy"]
    else:
        for container_key in ("tap", "point", "anchor", "coord", "coords"):
            val = case.get(container_key)
            if isinstance(val, (list, tuple)) and len(val) >= 2:
                nx, ny = val[0], val[1]
                break
            if isinstance(val, dict):
                if "nx" in val and "ny" in val:
                    nx, ny = val["nx"], val["ny"]
                    break
                if "x" in val and "y" in val:
                    nx, ny = val["x"], val["y"]
                    break
        if nx is None and "tapX" in case and "tapY" in case:
            nx, ny = case["tapX"], case["tapY"]
        elif nx is None and "x" in case and "y" in case:
            nx, ny = case["x"], case["y"]

    if nx is None or ny is None:
        return None
    try:
        fx = float(nx)
        fy = float(ny)
    except (TypeError, ValueError):
        return None
    if not (math.isfinite(fx) and math.isfinite(fy)):
        return None
    if (fx > 1.0 or fy > 1.0) and img_w > 0 and img_h > 0:
        fx = fx / float(img_w)
        fy = fy / float(img_h)
    if not (0.0 <= fx <= 1.0 and 0.0 <= fy <= 1.0):
        return None
    return (fx, fy)


def _classify_prototype_bucket(case: dict) -> str:
    tokens = []
    for k in (
        "prototype",
        "archetype",
        "category",
        "type",
        "kind",
        "group",
        "id",
        "caseId",
        "name",
        "label",
        "description",
    ):
        v = case.get(k)
        if isinstance(v, str) and v.strip():
            tokens.append(v.strip().lower())
    tags = case.get("tags")
    if isinstance(tags, list):
        for t in tags:
            if isinstance(t, str) and t.strip():
                tokens.append(t.strip().lower())
    blob = " ".join(tokens)
    for bucket_name, keywords in CORE_PROTOTYPE_BUCKETS:
        if any(kw in blob for kw in keywords):
            return bucket_name
    for k in ("prototype", "archetype", "category", "kind", "type"):
        v = case.get(k)
        if isinstance(v, str) and v.strip():
            return re.sub(r"[^a-z0-9_]+", "_", v.strip().lower()).strip("_") or "generic"
    return "generic"


def _resolve_page_file(corpus_dir: Path, ref: str, page_index_hints: dict[str, str]) -> Path | None:
    if not ref:
        return None
    stem = _canonical_page_stem(ref)
    candidates = []
    if ref in page_index_hints:
        candidates.append(page_index_hints[ref])
    if stem in page_index_hints:
        candidates.append(page_index_hints[stem])
    candidates.append(ref)
    if stem and stem != ref:
        candidates.append(stem)

    exts = ("", ".png", ".jpg", ".jpeg", ".webp")
    subdirs = ("", "pages", "images", "img")
    for cand in candidates:
        rel = str(cand).strip().lstrip("/")
        if not rel:
            continue
        for sub in subdirs:
            base = (corpus_dir / sub / rel) if sub else (corpus_dir / rel)
            if base.is_file():
                return base
            if not base.suffix:
                for ext in exts[1:]:
                    with_ext = base.with_suffix(ext)
                    if with_ext.is_file():
                        return with_ext

    if stem:
        for root_dir in (corpus_dir, *(p for p in corpus_dir.iterdir() if p.is_dir())):
            for child in sorted(root_dir.iterdir()):
                if child.is_file() and child.suffix.lower() in (".png", ".jpg", ".jpeg", ".webp"):
                    if child.stem == stem or child.name == ref:
                        return child
    return None


def _normalize_case_record(
    raw: dict, idx: int, *, is_negative: bool, corpus_dir: Path, hints: dict[str, str]
) -> dict | None:
    if not isinstance(raw, dict):
        return None
    page_ref = ""
    for k in ("page", "pageId", "pageName", "image", "file", "imagePath", "path"):
        v = raw.get(k)
        if isinstance(v, str) and v.strip():
            page_ref = v.strip()
            break
    if not page_ref:
        return None
    file_path = _resolve_page_file(corpus_dir, page_ref, hints)
    if file_path is None:
        return None
    w, h = read_image_dimensions(file_path)
    xy = _extract_case_xy(raw, w, h)
    if xy is None:
        return None
    case_id = ""
    for k in ("id", "caseId", "name", "label"):
        v = raw.get(k)
        if isinstance(v, str) and v.strip():
            case_id = v.strip()
            break
    if not case_id:
        case_id = f"{'neg' if is_negative else 'pos'}_{idx:02d}"
    return {
        "id": case_id,
        "pageName": _canonical_page_stem(page_ref) or file_path.stem,
        "filePath": file_path,
        "width": w,
        "height": h,
        "nx": xy[0],
        "ny": xy[1],
        "isNegative": is_negative,
        "bucket": "blank_negative" if is_negative else _classify_prototype_bucket(raw),
    }


def _pick_blank_case(
    negatives: list[dict], positives: list[dict], preferred_stems: set[str] | None = None
) -> dict | None:
    if negatives:
        for c in negatives:
            if c["id"] in PREFERRED_BLANK_CASE_IDS or "blank_woods" in c["id"].lower():
                return c
        for c in negatives:
            if c["pageName"] in PREFERRED_BLANK_PAGE_IDS:
                return c
        if preferred_stems:
            for c in negatives:
                if c["pageName"] in preferred_stems:
                    return c
        return negatives[0]
    if positives:
        ref = positives[-1]
        return {
            "id": "fallback_blank_corner",
            "pageName": ref["pageName"],
            "filePath": ref["filePath"],
            "width": ref["width"],
            "height": ref["height"],
            "nx": 0.05,
            "ny": 0.05,
            "isNegative": True,
            "bucket": "blank_negative",
            "pageIndex": ref.get("pageIndex", 1),
        }
    return None


def load_corpus_and_plan_cbz(corpus_dir: Path, cbz_out_path: Path) -> dict:
    manifest_path = corpus_dir / "manifest.json"
    if not manifest_path.is_file():
        raise RuntimeError(f"manifest.json not found in {corpus_dir}")
    manifest = json.loads(manifest_path.read_text(encoding="utf-8"))
    if not isinstance(manifest, dict):
        raise RuntimeError(f"manifest.json must be a JSON object: {manifest_path}")

    page_hints: dict[str, str] = {}
    raw_pages = manifest.get("pages")
    if isinstance(raw_pages, dict):
        for k, v in raw_pages.items():
            if isinstance(v, str):
                page_hints[k] = v
                page_hints[_canonical_page_stem(k)] = v
            elif isinstance(v, dict):
                fpath = v.get("file") or v.get("path") or v.get("image") or v.get("imagePath")
                if isinstance(fpath, str):
                    page_hints[k] = fpath
                    page_hints[_canonical_page_stem(k)] = fpath
    elif isinstance(raw_pages, list):
        for entry in raw_pages:
            if isinstance(entry, dict):
                pid = entry.get("id") or entry.get("page") or entry.get("pageId") or entry.get("name")
                fpath = entry.get("file") or entry.get("path") or entry.get("image") or entry.get("imagePath")
                if isinstance(pid, str) and isinstance(fpath, str):
                    page_hints[pid] = fpath
                    page_hints[_canonical_page_stem(pid)] = fpath

    positives: list[dict] = []
    negatives: list[dict] = []

    raw_pos = manifest.get("positiveCases") or manifest.get("positives") or []
    if isinstance(raw_pos, list):
        for i, item in enumerate(raw_pos):
            rec = _normalize_case_record(item, i, is_negative=False, corpus_dir=corpus_dir, hints=page_hints)
            if rec is not None:
                positives.append(rec)

    for neg_key in ("negativeCases", "blankCases", "nonBubbleCases", "falsePositiveCases", "negatives"):
        raw_neg = manifest.get(neg_key)
        if isinstance(raw_neg, list):
            for i, item in enumerate(raw_neg):
                rec = _normalize_case_record(item, i, is_negative=True, corpus_dir=corpus_dir, hints=page_hints)
                if rec is not None:
                    negatives.append(rec)

    raw_unified = manifest.get("cases")
    if isinstance(raw_unified, list):
        seen_ids = {c["id"] for c in positives + negatives}
        for i, item in enumerate(raw_unified):
            if not isinstance(item, dict):
                continue
            exp_val = str(item.get("expected") or item.get("expect") or "").strip().lower()
            is_neg = (
                item.get("isNegative") is True
                or item.get("negative") is True
                or item.get("expectBubble") is False
                or exp_val in ("reject", "none", "negative", "blank", "page_menu")
            )
            rec = _normalize_case_record(item, i, is_negative=is_neg, corpus_dir=corpus_dir, hints=page_hints)
            if rec is not None and rec["id"] not in seen_ids:
                seen_ids.add(rec["id"])
                (negatives if is_neg else positives).append(rec)

    if not positives:
        raise RuntimeError(f"No valid positive bubble cases resolved from {manifest_path}")

    selected_pages: list[tuple[str, Path, int, int]] = []
    selected_stems: set[str] = set()

    def add_page(ref_or_stem: str, path_hint: Path | None = None, dims: tuple[int, int] | None = None) -> None:
        stem = _canonical_page_stem(ref_or_stem)
        if not stem or stem in selected_stems:
            return
        fp = (
            path_hint
            if (path_hint is not None and path_hint.is_file())
            else _resolve_page_file(corpus_dir, ref_or_stem, page_hints)
        )
        if fp is None:
            return
        w, h = dims if dims is not None else read_image_dimensions(fp)
        selected_stems.add(stem)
        selected_pages.append((stem, fp, w, h))

    raw_selected = manifest.get("androidSelectedPages")
    if isinstance(raw_selected, list) and raw_selected:
        for item in raw_selected:
            if isinstance(item, str):
                add_page(item)
            elif isinstance(item, dict):
                ref = item.get("page") or item.get("pageId") or item.get("name") or item.get("file") or ""
                if ref:
                    add_page(str(ref))
    else:
        covered_buckets: set[str] = set()
        for bucket_name, _ in CORE_PROTOTYPE_BUCKETS:
            for c in positives:
                if c["bucket"] == bucket_name and c["pageName"] not in selected_stems:
                    add_page(c["pageName"], c["filePath"], (c["width"], c["height"]))
                    covered_buckets.add(bucket_name)
                    break
        for c in positives:
            if len(selected_pages) >= 9:
                break
            if c["bucket"] not in covered_buckets and c["pageName"] not in selected_stems:
                add_page(c["pageName"], c["filePath"], (c["width"], c["height"]))
                covered_buckets.add(c["bucket"])
        for neg in negatives:
            if neg["id"] in PREFERRED_BLANK_CASE_IDS or neg["pageName"] in PREFERRED_BLANK_PAGE_IDS:
                add_page(neg["pageName"], neg["filePath"], (neg["width"], neg["height"]))
        for neg in negatives:
            if len(selected_pages) < 10:
                add_page(neg["pageName"], neg["filePath"], (neg["width"], neg["height"]))
                break
        for c in positives:
            if len(selected_pages) >= 10:
                break
            if c["pageName"] not in selected_stems:
                add_page(c["pageName"], c["filePath"], (c["width"], c["height"]))

    blank_case = _pick_blank_case(negatives, positives, selected_stems)
    if blank_case is not None and blank_case["pageName"] not in selected_stems:
        add_page(blank_case["pageName"], blank_case["filePath"], (blank_case["width"], blank_case["height"]))

    if not selected_pages:
        raise RuntimeError(f"Failed to resolve any image pages for RealBubbleTest.cbz from {corpus_dir}")

    if len(selected_pages) == 1:
        stem0, fp0, w0, h0 = selected_pages[0]
        selected_pages.append((f"{stem0}_dup2", fp0, w0, h0))

    cbz_out_path.parent.mkdir(parents=True, exist_ok=True)
    page_map: dict[str, dict] = {}
    pages_ordered: list[dict] = []
    with ZipFile(cbz_out_path, "w", compression=ZIP_STORED) as zf:
        for idx, (stem, fp, w, h) in enumerate(selected_pages, start=1):
            ext = fp.suffix.lower() if fp.suffix else ".png"
            entry_name = f"{idx:03d}{ext}"
            zf.writestr(entry_name, fp.read_bytes())
            rec = {
                "pageIndex": idx,
                "pageName": stem,
                "archiveEntry": entry_name,
                "width": w,
                "height": h,
            }
            page_map[stem] = rec
            pages_ordered.append(rec)

    packaged_pos = []
    for c in positives:
        info = page_map.get(c["pageName"])
        if info is not None:
            packaged_pos.append({**c, "pageIndex": info["pageIndex"]})
    packaged_neg = []
    for c in negatives:
        info = page_map.get(c["pageName"])
        if info is not None:
            packaged_neg.append({**c, "pageIndex": info["pageIndex"]})

    if not packaged_pos:
        raise RuntimeError("None of positiveCases belong to the packaged androidSelectedPages CBZ")

    return {
        "cbzPath": cbz_out_path,
        "pageCount": len(pages_ordered),
        "pageMap": page_map,
        "pagesOrdered": pages_ordered,
        "positives": packaged_pos,
        "negatives": packaged_neg,
    }


# ---------------------------------------------------------------------------
# Fit-Screen coordinate mapping & test-slot selection
# ---------------------------------------------------------------------------

def map_normalized_to_screen(
    nx: float,
    ny: float,
    img_w: int,
    img_h: int,
    vp_bounds: tuple[int, int, int, int],
) -> dict:
    """Map normalized page coordinates (nx, ny) in [0, 1] onto Fit-Screen centered screen px."""
    vp_x1, vp_y1, vp_x2, vp_y2 = vp_bounds
    vp_w = max(1, vp_x2 - vp_x1)
    vp_h = max(1, vp_y2 - vp_y1)
    scale = min(vp_w / float(max(1, img_w)), vp_h / float(max(1, img_h)))
    disp_w = img_w * scale
    disp_h = img_h * scale
    img_left = vp_x1 + (vp_w - disp_w) / 2.0
    img_top = vp_y1 + (vp_h - disp_h) / 2.0
    clamped_nx = max(0.0, min(1.0, float(nx)))
    clamped_ny = max(0.0, min(1.0, float(ny)))
    sx = int(round(img_left + clamped_nx * disp_w))
    sy = int(round(img_top + clamped_ny * disp_h))
    sx = max(vp_x1 + 1, min(vp_x2 - 2, sx))
    sy = max(vp_y1 + 1, min(vp_y2 - 2, sy))
    x_frac = (sx - vp_x1) / float(vp_w)
    if x_frac < 0.33:
        zone = "left_edge"
    elif x_frac > 0.66:
        zone = "right_edge"
    else:
        zone = "center"
    return {
        "x": sx,
        "y": sy,
        "xFrac": round(x_frac, 4),
        "zone": zone,
        "imageRect": (round(img_left, 1), round(img_top, 1), round(img_left + disp_w, 1), round(img_top + disp_h, 1)),
    }


def select_execution_matrix(
    packaged: dict,
    vp_bounds: tuple[int, int, int, int],
) -> dict:
    """Pick Mode A (edge/center/blank) and Mode B (return/4-5 prototypes/blank) cases deterministically."""
    positives = packaged["positives"]
    negatives = packaged["negatives"]
    total_pages = packaged["pageCount"]

    annotated = []
    for c in positives:
        pt = map_normalized_to_screen(c["nx"], c["ny"], c["width"], c["height"], vp_bounds)
        annotated.append({**c, "screen": pt})

    def is_safe_rtl_edge_turn(item: dict) -> bool:
        z = item["screen"]["zone"]
        p = item["pageIndex"]
        if z == "left_edge":
            return p < total_pages
        if z == "right_edge":
            return p > 1
        return False

    edge_candidates = [c for c in annotated if c["screen"]["zone"] in ("left_edge", "right_edge")]
    edge_safe = [c for c in edge_candidates if is_safe_rtl_edge_turn(c)]
    edge_pool = edge_safe or edge_candidates or annotated
    edge_pool_sorted = sorted(
        edge_pool,
        key=lambda c: (
            0 if c["bucket"] in ("broken_small", "urchin_360", "half_burst") else 1,
            0 if (c["screen"]["xFrac"] < 0.30 or c["screen"]["xFrac"] > 0.70) else 1,
            c["pageIndex"],
        ),
    )
    edge_case = edge_pool_sorted[0]

    center_candidates = [c for c in annotated if c["screen"]["zone"] == "center"]
    center_pool = center_candidates or annotated
    center_pool_sorted = sorted(
        center_pool,
        key=lambda c: (
            0 if c["id"] != edge_case["id"] else 1,
            0 if c["bucket"] != edge_case["bucket"] else 1,
            0 if c["bucket"] in ("urchin_360", "half_burst", "broken_small") else 1,
            0 if (0.36 <= c["screen"]["xFrac"] <= 0.64) else 1,
            c["pageIndex"],
        ),
    )
    center_case = center_pool_sorted[0]

    proto_cases: list[dict] = []
    used_ids: set[str] = set()
    for bucket_name, _ in CORE_PROTOTYPE_BUCKETS:
        matches = [c for c in annotated if c["bucket"] == bucket_name and c["id"] not in used_ids]
        if matches:
            pick = matches[0]
            proto_cases.append(pick)
            used_ids.add(pick["id"])
    seen_pages = {c["pageIndex"] for c in proto_cases}
    for c in annotated:
        if len(proto_cases) >= 5:
            break
        if c["id"] not in used_ids and c["pageIndex"] not in seen_pages:
            proto_cases.append(c)
            used_ids.add(c["id"])
            seen_pages.add(c["pageIndex"])
    for c in annotated:
        if len(proto_cases) >= 5:
            break
        if c["id"] not in used_ids:
            proto_cases.append(c)
            used_ids.add(c["id"])

    blank_raw = _pick_blank_case(negatives, positives)
    assert blank_raw is not None
    if "pageIndex" not in blank_raw:
        blank_info = packaged["pageMap"].get(blank_raw["pageName"])
        blank_raw = {**blank_raw, "pageIndex": blank_info["pageIndex"] if blank_info else 1}
    blank_case = {
        **blank_raw,
        "screen": map_normalized_to_screen(
            blank_raw["nx"], blank_raw["ny"], blank_raw["width"], blank_raw["height"], vp_bounds
        ),
    }

    return {
        "edgeCase": edge_case,
        "centerCase": center_case,
        "prototypeCases": proto_cases,
        "classicCardCase": proto_cases[0] if proto_cases else edge_case,
        "blankCase": blank_case,
    }


# ---------------------------------------------------------------------------
# Bubble-specific UI queries & ReaderDriver
# ---------------------------------------------------------------------------

def find_any_bubble_overlay(nodes: list[dict]) -> dict | None:
    return find_node_by_text(nodes, list(UI_ALL_BUBBLE_OVERLAY_DESCS), exact=True)


def find_page_actions_sheet(nodes: list[dict], expected_page: int | None = None) -> dict | None:
    save_node = find_node_by_text(nodes, UI_PAGE_ACTION_SAVE, exact=True)
    if save_node is None:
        return None
    if expected_page is not None:
        page_hdr = find_node_by_text(nodes, f"第 {expected_page} 页", exact=True)
        if page_hdr is None:
            return None
    return save_node


def check_ui_for_circuit_breaker(nodes: list[dict], context_label: str) -> None:
    for msg in CIRCUIT_BREAKER_MESSAGES:
        hit = find_node_by_text(nodes, msg)
        if hit is not None:
            raise RuntimeError(
                f"[{context_label}] Circuit-breaker/hardware degradation UI detected: '{node_label(hit)}'"
            )


def _wait_ui(adb: AdbClient, xml_path: Path, predicate, timeout_sec: float, desc: str, poll_sec: float = 0.5):
    return wait_for_ui_condition(
        adb,
        xml_path,
        predicate,
        timeout_sec,
        desc,
        poll_sec=poll_sec,
        pre_check=check_ui_for_circuit_breaker,
        reraise_runtime_error=True,
        log_fn=log,
    )


def _verify_rb_screenshot(path: Path, label: str) -> dict:
    return verify_png_screenshot(
        path,
        label,
        min_luma_span=24,
        min_non_dominant=0.003,
        min_content_non_dominant=0.002,
    )


class ReaderDriver:
    def __init__(
        self,
        adb: AdbClient,
        device: dict,
        out_dir: Path,
        work_dir: Path,
        opener,
        host_server_url: str,
        fixture: dict,
        total_pages: int,
    ):
        self.adb = adb
        self.device = device
        self.screen_w = device["screenWidth"]
        self.screen_h = device["screenHeight"]
        self.out_dir = out_dir
        self.work_dir = work_dir
        self.xml_path = work_dir / "ui.xml"
        self.opener = opener
        self.host_server_url = host_server_url
        self.fixture = fixture
        self.total_pages = total_pages
        self.tracked_pids: set[int] = set()
        self.last_live_pids: set[int] = set()
        self.vp_bounds: tuple[int, int, int, int] = (0, 0, self.screen_w, self.screen_h)
        self.nav_strategy = "auto"  # 'keycode' | 'rtl_swipe' | 'ltr_swipe'
        self.is_rtl = True
        self.sheet_tiles: list[dict] = []

    def check_pids(self, label: str, *, wait_timeout_sec: float = 0.0) -> set[int]:
        return observe_app_pids(
            self.adb,
            PACKAGE_NAME,
            self.tracked_pids,
            self.last_live_pids,
            label,
            wait_timeout_sec=wait_timeout_sec,
        )

    def dump_nodes(self) -> list[dict]:
        nodes = parse_ui_nodes(self.adb.dump_ui_xml(self.xml_path, retry_delay=0.6))
        check_ui_for_circuit_breaker(nodes, "ui_dump")
        return nodes

    def capture_tile(self, filename: str, label: str, status: str = "pass") -> dict:
        shot_path = self.out_dir / filename
        self.adb.capture_screenshot(shot_path)
        stats = _verify_rb_screenshot(shot_path, filename)
        self.sheet_tiles.append({"path": str(shot_path), "label": label, "status": status})
        log(f"Captured {filename} ({stats['width']}x{stats['height']}, span={stats['lumaSpan']})")
        return stats

    def ensure_reader_foreground(self) -> None:
        resumed = self.adb.resumed_activity()
        if READER_ACTIVITY_TOKEN not in resumed:
            raise RuntimeError(f"Expected {READER_ACTIVITY_TOKEN} in foreground, got '{resumed}'")

    def current_page(self, nodes: list[dict] | None = None) -> int | None:
        ns = nodes if nodes is not None else self.dump_nodes()
        parsed = parse_reader_page_indicator(ns, self.total_pages)
        return parsed[0] if parsed else None

    def open_chrome_safely(self) -> list[dict]:
        """Reveal ReaderTopBar / ReaderBottomBar even if Mode A bubble zoom is enabled."""
        nodes = self.dump_nodes()
        if find_node_by_text(nodes, UI_CHROME_SETTINGS, exact=True):
            return nodes
        vp_x1, vp_y1, vp_x2, vp_y2 = self.vp_bounds
        vp_cx = (vp_x1 + vp_x2) // 2
        vp_h = vp_y2 - vp_y1
        probe_ys = (
            vp_y1 + int(vp_h * 0.12),
            vp_y1 + int(vp_h * 0.88),
            vp_y1 + int(vp_h * 0.50),
            vp_y1 + int(vp_h * 0.25),
        )
        for py in probe_ys:
            self.adb.tap(vp_cx, py)
            time.sleep(0.55)
            nodes = self.dump_nodes()
            if find_node_by_text(nodes, UI_CHROME_SETTINGS, exact=True):
                return nodes
            if find_any_bubble_overlay(nodes):
                self.adb.tap(vp_x1 + int((vp_x2 - vp_x1) * 0.08), vp_y1 + vp_h // 2)
                time.sleep(0.45)
        raise RuntimeError("Failed to open reader top/bottom chrome bars")

    def close_chrome_safely(self) -> None:
        nodes = self.dump_nodes()
        if not find_node_by_text(nodes, UI_CHROME_SETTINGS, exact=True):
            return
        vp_x1, vp_y1, vp_x2, vp_y2 = self.vp_bounds
        self.adb.tap((vp_x1 + vp_x2) // 2, (vp_y1 + vp_y2) // 2)
        _wait_ui(
            self.adb,
            self.xml_path,
            lambda ns: find_node_by_text(ns, UI_CHROME_SETTINGS, exact=True) is None
            and parse_reader_page_indicator(ns, self.total_pages) is not None,
            timeout_sec=10.0,
            desc="reader chrome hidden and page indicator visible",
            poll_sec=0.35,
        )

    def _swipe_step(self, direction: str) -> None:
        vp_x1, vp_y1, vp_x2, vp_y2 = self.vp_bounds
        vp_w = max(1, vp_x2 - vp_x1)
        cy = vp_y1 + (vp_y2 - vp_y1) // 2
        lx = vp_x1 + int(vp_w * 0.18)
        rx = vp_x1 + int(vp_w * 0.82)
        if direction == "l2r":
            self.adb.swipe(lx, cy, rx, cy, 220)
        else:
            self.adb.swipe(rx, cy, lx, cy, 220)

    def _is_on_transition_card(self, nodes: list[dict]) -> str | None:
        if find_node_by_text(nodes, "已是第一卷"):
            return "prev_vol"
        if find_node_by_text(nodes, "已是最后一卷"):
            return "next_vol"
        return None

    def _calibrate_nav_strategy(self, cur: int, want_forward: bool) -> int:
        """Probe KEYCODE_PAGE_DOWN/UP, RTL swipe (L->R), and LTR swipe (R->L) once to lock reliable stepping."""
        expected = cur + (1 if want_forward else -1)
        key = "KEYCODE_PAGE_DOWN" if want_forward else "KEYCODE_PAGE_UP"
        log(f"[nav/calibrate] probing {key} from p{cur} -> p{expected}")
        self.adb.keyevent(key)
        time.sleep(1.2)
        nodes = self.dump_nodes()
        p = parse_reader_page_indicator(nodes, self.total_pages)
        trans = self._is_on_transition_card(nodes)
        log(
            f"[nav/calibrate] after {key}: page={p} trans={trans} "
            f"labels={[node_label(n) for n in nodes if node_label(n)][:8]}"
        )
        if p is not None and p[0] == expected and trans is None:
            self.nav_strategy = "keycode"
            return p[0]

        if trans is not None:
            for rec_dir in ("l2r", "r2l"):
                self._swipe_step(rec_dir)
                time.sleep(0.9)
                nodes = self.dump_nodes()
                if self._is_on_transition_card(nodes) is None:
                    p = parse_reader_page_indicator(nodes, self.total_pages)
                    log(f"[nav/calibrate] recovered from {trans} via swipe({rec_dir}), now page={p}")
                    if p is not None and p[0] == expected:
                        self.nav_strategy = "rtl_swipe" if (rec_dir == "l2r") == want_forward else "ltr_swipe"
                        self.is_rtl = self.nav_strategy == "rtl_swipe"
                        log(f"[nav/calibrate] locked nav_strategy={self.nav_strategy} is_rtl={self.is_rtl}")
                        return p[0]
                    break

        for sw_dir in (("l2r", "r2l") if want_forward else ("r2l", "l2r")):
            log(f"[nav/calibrate] probing swipe({sw_dir}) for want_forward={want_forward}")
            self._swipe_step(sw_dir)
            time.sleep(1.1)
            nodes = self.dump_nodes()
            p = parse_reader_page_indicator(nodes, self.total_pages)
            trans = self._is_on_transition_card(nodes)
            log(f"[nav/calibrate] after swipe({sw_dir}): page={p} trans={trans}")
            if p is not None and p[0] == expected and trans is None:
                self.nav_strategy = "rtl_swipe" if (sw_dir == "l2r") == want_forward else "ltr_swipe"
                self.is_rtl = self.nav_strategy == "rtl_swipe"
                log(f"[nav/calibrate] locked nav_strategy={self.nav_strategy} is_rtl={self.is_rtl}")
                return p[0]
            if trans is not None:
                opp = "r2l" if sw_dir == "l2r" else "l2r"
                self._swipe_step(opp)
                time.sleep(0.9)

        raise RuntimeError(f"Failed to calibrate page turn from p{cur} to p{expected}")

    def navigate_to_page(self, target_page: int) -> None:
        """Deterministically navigate to 1-based target_page (auto-calibrated keycode/RTL/LTR swipe)."""
        if target_page < 1 or target_page > self.total_pages:
            raise RuntimeError(f"Requested page {target_page} out of bounds 1..{self.total_pages}")
        self.close_chrome_safely()
        nodes = self.dump_nodes()
        if find_any_bubble_overlay(nodes):
            self.dismiss_bubble_via_margin_tap()
        if find_page_actions_sheet(nodes):
            self.adb.keyevent("KEYCODE_BACK")
            time.sleep(0.45)

        cur = self.current_page()
        pre_labels = [node_label(n) for n in nodes if node_label(n)][:12]
        log(f"[nav] target={target_page} cur={cur} strategy={self.nav_strategy} pre_labels={pre_labels}")
        if cur is None:
            _, nodes = _wait_ui(
                self.adb,
                self.xml_path,
                lambda ns: parse_reader_page_indicator(ns, self.total_pages) is not None,
                timeout_sec=12.0,
                desc="page indicator visible before navigation",
                poll_sec=0.35,
            )
            cur = parse_reader_page_indicator(nodes, self.total_pages)[0]

        steps = 0
        max_steps = self.total_pages + 4
        while cur != target_page:
            steps += 1
            if steps > max_steps:
                raise RuntimeError(f"Failed to reach page {target_page} (stuck at {cur})")
            want_forward = target_page > cur
            expected_next = cur + (1 if want_forward else -1)
            if self.nav_strategy == "auto":
                cur = self._calibrate_nav_strategy(cur, want_forward)
                continue
            if self.nav_strategy == "keycode":
                self.adb.keyevent("KEYCODE_PAGE_DOWN" if want_forward else "KEYCODE_PAGE_UP")
            elif self.nav_strategy == "rtl_swipe":
                self._swipe_step("l2r" if want_forward else "r2l")
            else:
                self._swipe_step("r2l" if want_forward else "l2r")
            _, nodes = _wait_ui(
                self.adb,
                self.xml_path,
                lambda ns, want=expected_next: (
                    self._is_on_transition_card(ns) is None
                    and (p := parse_reader_page_indicator(ns, self.total_pages)) is not None
                    and p[0] == want
                ),
                timeout_sec=12.0,
                desc=f"page indicator advancing to {expected_next}/{self.total_pages} ({self.nav_strategy})",
                poll_sec=0.25,
            )
            cur = expected_next
        time.sleep(0.55)

    def open_general_settings_and_tap_chip(self, chip_text: str) -> None:
        self.open_chrome_safely()
        nodes = self.dump_nodes()
        settings_btn = find_node_by_text(nodes, UI_CHROME_SETTINGS, exact=True)
        if not settings_btn:
            raise RuntimeError("Reader settings button ('阅读设置') not found in bottom bar")
        self.adb.tap(settings_btn["cx"], settings_btn["cy"])
        tab_general, _ = _wait_ui(
            self.adb,
            self.xml_path,
            lambda ns: find_node_by_text(ns, UI_TAB_GENERAL, exact=True),
            timeout_sec=15.0,
            desc="ReaderSettingsSheet '常规' tab",
            poll_sec=0.35,
        )
        self.adb.tap(tab_general["cx"], tab_general["cy"])
        time.sleep(0.45)

        safe_top = max(140, tab_general["bounds"][3] + 12)
        safe_bottom = self.screen_h - 60
        scroll_span = max(200, safe_bottom - safe_top)
        swipe_lo = int(safe_bottom - scroll_span * 0.14)
        swipe_hi = int(safe_top + scroll_span * 0.14)

        found = None
        for attempt in range(9):
            nodes = self.dump_nodes()
            cand = find_node_by_text(nodes, chip_text, exact=True)
            if cand is not None and cand["bounds"][1] >= safe_top and cand["bounds"][3] <= safe_bottom:
                found = cand
                break
            if attempt < 5:
                self.adb.swipe(self.screen_w // 2, swipe_lo, self.screen_w // 2, swipe_hi, 280)
            else:
                self.adb.swipe(self.screen_w // 2, swipe_hi, self.screen_w // 2, swipe_lo, 280)
            time.sleep(0.45)

        if found is None:
            raise RuntimeError(f"Could not locate '{chip_text}' chip in ReaderSettingsSheet -> 常规")
        log(f"Tapping settings chip '{chip_text}' at ({found['cx']}, {found['cy']}) ...")
        self.adb.tap(found["cx"], found["cy"])
        time.sleep(0.45)

        self.adb.keyevent("KEYCODE_BACK")
        _wait_ui(
            self.adb,
            self.xml_path,
            lambda ns: find_node_by_text(ns, UI_TAB_GENERAL, exact=True) is None,
            timeout_sec=10.0,
            desc="ReaderSettingsSheet dismissed",
            poll_sec=0.35,
        )
        self.close_chrome_safely()

    def dismiss_bubble_via_margin_tap(self) -> None:
        vp_x1, vp_y1, vp_x2, vp_y2 = self.vp_bounds
        tx = vp_x1 + max(12, int((vp_x2 - vp_x1) * 0.08))
        ty = vp_y1 + (vp_y2 - vp_y1) // 2
        self.adb.tap(tx, ty)
        _wait_ui(
            self.adb,
            self.xml_path,
            lambda ns: find_any_bubble_overlay(ns) is None,
            timeout_sec=8.0,
            desc="bubble overlay dismissed by 1A single tap",
            poll_sec=0.3,
        )

    def launch_and_enter_reader(self, device_server_url: str, password: str) -> dict:
        log(f"Cold launching {MAIN_ACTIVITY} ...")
        launch_metrics = self.adb.start_activity(MAIN_ACTIVITY)
        self.check_pids("standard:after_launch", wait_timeout_sec=10.0)

        _, nodes = _wait_ui(
            self.adb,
            self.xml_path,
            lambda ns: find_node_by_text(ns, ["连接服务器", "连接远程服务器"]),
            timeout_sec=45.0,
            desc="Standard bootstrap screen",
        )
        self.check_pids("standard:bootstrap_screen")
        edits = find_editable_nodes(nodes)
        if not edits:
            raise RuntimeError("Could not find server URL EditText on Standard bootstrap screen")
        enter_text_in_node(self.adb, edits[0], device_server_url)
        self.adb.hide_keyboard_if_shown()
        nodes = self.dump_nodes()
        connect_btn = find_node_by_text(nodes, "连接服务器")
        if not connect_btn:
            raise RuntimeError("Could not find '连接服务器' button")
        self.adb.tap(connect_btn["cx"], connect_btn["cy"])

        def login_or_bypass(ns):
            bypass = find_node_by_text(ns, "仍尝试继续打开")
            if bypass:
                return ("bypass", bypass)
            btn = find_node_by_text(ns, "登录", exact=True)
            ed = find_editable_nodes(ns)
            if btn and len(ed) >= 2:
                return ("login", (ed, btn))
            if find_node_by_text(ns, SERIES_TITLE):
                return ("shelf", None)
            return None

        (kind, payload), _ = _wait_ui(
            self.adb, self.xml_path, login_or_bypass, timeout_sec=50.0, desc="WebView SPA login form"
        )
        self.check_pids("standard:after_connect")
        if kind == "bypass":
            self.adb.tap(payload["cx"], payload["cy"])
            (kind, payload), _ = _wait_ui(
                self.adb, self.xml_path, login_or_bypass, timeout_sec=40.0, desc="WebView SPA login after bypass"
            )
        if kind == "login":
            edits, _ = payload
            enter_text_in_node(self.adb, edits[0], USERNAME)
            nodes = self.dump_nodes()
            edits_after = find_editable_nodes(nodes)
            pass_node = edits_after[1] if len(edits_after) >= 2 else edits[1]
            enter_text_in_node(self.adb, pass_node, password)
            self.adb.hide_keyboard_if_shown()
            nodes = self.dump_nodes()
            submit_btn = find_node_by_text(nodes, "登录", exact=True, prefer_bottom=True)
            if submit_btn and submit_btn["bounds"][3] < self.screen_h - 40:
                self.adb.tap(submit_btn["cx"], submit_btn["cy"])
            else:
                self.adb.keyevent("KEYCODE_ENTER")
                time.sleep(1.5)
                nodes = self.dump_nodes()
                submit_btn = find_node_by_text(nodes, "登录", exact=True, prefer_bottom=True)
                if submit_btn and not find_node_by_text(nodes, SERIES_TITLE):
                    self.adb.tap(submit_btn["cx"], submit_btn["cy"])

        series_node, _ = _wait_ui(
            self.adb,
            self.xml_path,
            lambda ns: find_node_by_text(ns, SERIES_TITLE),
            timeout_sec=50.0,
            desc=f"Bookshelf showing '{SERIES_TITLE}'",
        )
        self.check_pids("standard:bookshelf")
        self.adb.tap(series_node["cx"], series_node["cy"])

        read_btn, _ = _wait_ui(
            self.adb,
            self.xml_path,
            lambda ns: find_node_by_text(ns, ["开始阅读", "继续阅读", "立即在线阅读", BOOK_TITLE]),
            timeout_sec=35.0,
            desc="Series detail read action",
        )
        self.adb.tap(read_btn["cx"], read_btn["cy"])

        deadline = time.monotonic() + 30.0
        resumed = ""
        while time.monotonic() < deadline:
            resumed = self.adb.resumed_activity()
            if READER_ACTIVITY_TOKEN in resumed:
                break
            time.sleep(0.5)
        if READER_ACTIVITY_TOKEN not in resumed:
            raise RuntimeError(f"{READER_ACTIVITY_TOKEN} did not become active (resumed='{resumed}')")
        log(f"{READER_ACTIVITY_TOKEN} active: {resumed}")

        _, reader_nodes = _wait_ui(
            self.adb,
            self.xml_path,
            lambda ns: (p := parse_reader_page_indicator(ns, self.total_pages)) is not None and p[0] == 1,
            timeout_sec=30.0,
            desc=f"NativeReaderActivity showing page 1/{self.total_pages}",
            poll_sec=0.45,
        )
        err_node = find_node_by_text(reader_nodes, ["加载失败", "无法创建临时图片缓存", "重试"])
        if err_node:
            raise RuntimeError(f"NativeReaderActivity displayed error overlay: '{node_label(err_node)}'")

        self.vp_bounds = detect_reader_viewport_bounds(reader_nodes, self.screen_w, self.screen_h)
        log(f"Detected reader viewport bounds: {self.vp_bounds}")
        time.sleep(0.8)
        self.check_pids("standard:reader_ready")

        book_after = (
            http_json(
                self.opener,
                self.host_server_url,
                "GET",
                f"/api/v1/books/{self.fixture['bookId']}",
                user_id=self.fixture["userId"],
            )
            or {}
        )
        server_pages = (book_after.get("media") or {}).get("pagesCount", 0)
        if server_pages != self.total_pages:
            raise RuntimeError(f"Expected book pagesCount={self.total_pages} after opening reader, got {server_pages}")

        return launch_metrics

    def run_mode_a(self, matrix: dict) -> dict:
        log("=== Mode A (TAP_WHEN_ENABLED / 开启时轻点气泡) ===")
        results: dict = {"cases": []}

        # Step A1: Reveal chrome, tap '气泡放大', confirm synced enabled=True & TAP_WHEN_ENABLED, hide chrome.
        nodes = self.open_chrome_safely()
        bubble_btn = find_node_by_text(nodes, UI_CHROME_BUBBLE, exact=True)
        if not bubble_btn:
            raise RuntimeError(
                "Bottom bar '气泡放大' button is missing! Check 4GB RAM threshold or hardware bubble gate."
            )
        log(f"Tapping bottom bar '{UI_CHROME_BUBBLE}' at ({bubble_btn['cx']}, {bubble_btn['cy']}) ...")
        self.adb.tap(bubble_btn["cx"], bubble_btn["cy"])
        cfg = wait_bubble_config(
            self.opener,
            self.host_server_url,
            self.fixture["seriesId"],
            self.fixture["userId"],
            enabled=True,
            trigger_mode="TAP_WHEN_ENABLED",
            display_style="NATURAL_STICKER",
        )
        log(f"Confirmed synced bubbleConfig for Mode A: {cfg}")
        self.close_chrome_safely()
        self.check_pids("modeA:enabled")

        # Step A2: Single-tap real bubbles (1 edge hotzone + 1 center hotzone) -> sticker opens, no chrome -> 1A dismiss.
        for slot_tag, case in (("edge_tap", matrix["edgeCase"]), ("center_tap", matrix["centerCase"])):
            p_idx = case["pageIndex"]
            sx, sy = case["screen"]["x"], case["screen"]["y"]
            log(
                f"[Mode A/{slot_tag}] Navigating to p{p_idx} ({case['pageName']}), "
                f"tapping bubble '{case['id']}' ({case['bucket']}) at ({sx}, {sy}) zone={case['screen']['zone']} ..."
            )
            self.navigate_to_page(p_idx)
            self.adb.tap(sx, sy)

            _wait_ui(
                self.adb,
                self.xml_path,
                lambda ns: find_node_by_text(ns, UI_NATURAL_STICKER_DESC, exact=True),
                timeout_sec=12.0,
                desc=f"Mode A {slot_tag} natural bubble sticker ('{UI_NATURAL_STICKER_DESC}')",
                poll_sec=0.35,
            )
            time.sleep(0.4)
            open_nodes = self.dump_nodes()
            if find_node_by_text(open_nodes, UI_NATURAL_STICKER_DESC, exact=True) is None:
                raise RuntimeError(f"[Mode A/{slot_tag}] Bubble sticker vanished during 400ms stability dwell")
            if find_node_by_text(open_nodes, UI_CHROME_SETTINGS, exact=True) is not None:
                raise RuntimeError(f"[Mode A/{slot_tag}] Reader chrome unexpectedly opened on bubble tap")
            if find_page_actions_sheet(open_nodes) is not None:
                raise RuntimeError(f"[Mode A/{slot_tag}] Page actions sheet unexpectedly opened on bubble tap")

            shot = self.capture_tile(
                f"modeA_{slot_tag}.png",
                f"A2 {slot_tag} {case['bucket']} p{p_idx}",
                status="pass",
            )

            self.dismiss_bubble_via_margin_tap()
            after_nodes = self.dump_nodes()
            if find_any_bubble_overlay(after_nodes) is not None:
                raise RuntimeError(f"[Mode A/{slot_tag}] Bubble overlay still open after 1A dismiss")
            if find_node_by_text(after_nodes, UI_CHROME_SETTINGS, exact=True) is not None:
                raise RuntimeError(f"[Mode A/{slot_tag}] Reader chrome unexpectedly opened on 1A dismiss")
            after_page = self.current_page(after_nodes)
            if after_page != p_idx:
                raise RuntimeError(f"[Mode A/{slot_tag}] 1A dismiss flipped page: expected p{p_idx}, got p{after_page}")
            self.check_pids(f"modeA:{slot_tag}")
            results["cases"].append({
                "slot": slot_tag,
                "caseId": case["id"],
                "pageName": case["pageName"],
                "pageIndex": p_idx,
                "bucket": case["bucket"],
                "tap": [sx, sy],
                "zone": case["screen"]["zone"],
                "screenshot": shot["file"],
                "passed": True,
            })

        # Step A3: Long-press blank-woods point in Mode A -> single-page actions sheet ('第 X 页' + '保存到相册').
        blank = matrix["blankCase"]
        bp = blank["pageIndex"]
        bx, by = blank["screen"]["x"], blank["screen"]["y"]
        log(
            f"[Mode A/blank_lp] Navigating to p{bp} ({blank['pageName']}), "
            f"long-pressing blank '{blank['id']}' at ({bx}, {by}) ..."
        )
        self.navigate_to_page(bp)
        self.adb.long_press(bx, by, 650)
        time.sleep(0.4)
        _, menu_nodes = _wait_ui(
            self.adb,
            self.xml_path,
            lambda ns: find_page_actions_sheet(ns, expected_page=bp),
            timeout_sec=6.0,
            desc=f"Mode A single-page actions sheet ('第 {bp} 页' + '{UI_PAGE_ACTION_SAVE}')",
            poll_sec=0.35,
        )
        if find_any_bubble_overlay(menu_nodes) is not None:
            raise RuntimeError("[Mode A/blank_lp] Bubble overlay unexpectedly opened on blank long-press")
        blank_shot = self.capture_tile("modeA_blank_menu.png", f"A3 BLANK MENU p{bp}", status="pass")
        self.adb.keyevent("KEYCODE_BACK")
        _wait_ui(
            self.adb,
            self.xml_path,
            lambda ns: find_page_actions_sheet(ns) is None,
            timeout_sec=8.0,
            desc="Mode A page actions sheet dismissed",
            poll_sec=0.3,
        )
        self.ensure_reader_foreground()
        self.check_pids("modeA:blank_lp")
        results["blankLongPress"] = {
            "caseId": blank["id"],
            "pageName": blank["pageName"],
            "pageIndex": bp,
            "tap": [bx, by],
            "screenshot": blank_shot["file"],
            "passed": True,
        }
        return results

    def run_mode_b(self, matrix: dict) -> dict:
        log("=== Mode B (LONG_PRESS_BUBBLE / 长按气泡放大) ===")
        results: dict = {"gestureReturn": {}, "prototypes": []}

        # Step B1: Open ReaderSettingsSheet -> 常规 -> switch trigger mode to '长按气泡放大'.
        self.open_general_settings_and_tap_chip(UI_TRIGGER_LONG_PRESS)
        cfg = wait_bubble_config(
            self.opener,
            self.host_server_url,
            self.fixture["seriesId"],
            self.fixture["userId"],
            enabled=True,
            trigger_mode="LONG_PRESS_BUBBLE",
            display_style="NATURAL_STICKER",
        )
        log(f"Confirmed synced bubbleConfig for Mode B: {cfg}")
        self.check_pids("modeB:switched")

        # Step B2a: Single tap on center real bubble -> NO bubble overlay, reader chrome opens normally!
        center = matrix["centerCase"]
        cp = center["pageIndex"]
        cx, cy = center["screen"]["x"], center["screen"]["y"]
        log(f"[Mode B/tap_center] Navigating to p{cp}, single-tapping center bubble '{center['id']}' at ({cx}, {cy}) ...")
        self.navigate_to_page(cp)
        self.adb.tap(cx, cy)
        _, chrome_nodes = _wait_ui(
            self.adb,
            self.xml_path,
            lambda ns: find_node_by_text(ns, UI_CHROME_SETTINGS, exact=True),
            timeout_sec=6.0,
            desc="Mode B center bubble single-tap opening reader chrome",
            poll_sec=0.35,
        )
        if find_any_bubble_overlay(chrome_nodes) is not None:
            raise RuntimeError("[Mode B/tap_center] Bubble overlay erroneously popped up on single tap!")
        self.close_chrome_safely()
        results["gestureReturn"]["centerTapOpenedChrome"] = True

        # Step B2b: Single tap on edge real bubble -> NO bubble overlay, page flips normally!
        edge = matrix["edgeCase"]
        ep = edge["pageIndex"]
        ex, ey = edge["screen"]["x"], edge["screen"]["y"]
        ezone = edge["screen"]["zone"]
        left_delta = 1 if self.is_rtl else -1
        delta = left_delta if ezone == "left_edge" else (-left_delta if ezone == "right_edge" else 0)
        expected_after = (ep + delta) if (delta != 0 and 1 <= ep + delta <= self.total_pages) else None
        log(
            f"[Mode B/tap_edge] Navigating to p{ep}, single-tapping edge bubble '{edge['id']}' "
            f"at ({ex}, {ey}) zone={ezone} (expect page -> {expected_after}) ..."
        )
        self.navigate_to_page(ep)
        self.adb.tap(ex, ey)
        if expected_after is not None:
            _, turned_nodes = _wait_ui(
                self.adb,
                self.xml_path,
                lambda ns: (p := parse_reader_page_indicator(ns, self.total_pages)) is not None and p[0] == expected_after,
                timeout_sec=8.0,
                desc=f"Mode B edge bubble single-tap flipping page {ep} -> {expected_after}",
                poll_sec=0.3,
            )
            if find_any_bubble_overlay(turned_nodes) is not None:
                raise RuntimeError("[Mode B/tap_edge] Bubble overlay erroneously popped up on edge single tap!")
            results["gestureReturn"]["edgeTapTurnedPage"] = {"from": ep, "to": expected_after}
        else:
            time.sleep(0.8)
            check_nodes = self.dump_nodes()
            if find_any_bubble_overlay(check_nodes) is not None:
                raise RuntimeError("[Mode B/tap_edge] Bubble overlay erroneously popped up on edge single tap!")
            results["gestureReturn"]["edgeTapTurnedPage"] = {"from": ep, "to": self.current_page(check_nodes)}
        self.check_pids("modeB:gesture_return")

        # Step B3: 4-5 core prototypes 650ms long-press & release (default NATURAL_STICKER / MicroUNet v4).
        mode_b_failures: list[str] = []
        for idx, proto in enumerate(matrix["prototypeCases"], start=1):
            pp = proto["pageIndex"]
            px, py = proto["screen"]["x"], proto["screen"]["y"]
            log(
                f"[Mode B/proto {idx}/{len(matrix['prototypeCases'])}] Navigating to p{pp} ({proto['pageName']}), "
                f"650ms long-pressing '{proto['id']}' ({proto['bucket']}) at ({px}, {py}) ..."
            )
            try:
                self.navigate_to_page(pp)
                self.adb.long_press(px, py, 650)
                time.sleep(0.4)

                def sticker_or_conflict(ns):
                    if find_page_actions_sheet(ns) is not None:
                        raise RuntimeError(
                            f"[Mode B/proto {idx} '{proto['id']}'] Single-page menu erroneously popped up instead of bubble sticker!"
                        )
                    return find_node_by_text(ns, UI_NATURAL_STICKER_DESC, exact=True)

                _wait_ui(
                    self.adb,
                    self.xml_path,
                    sticker_or_conflict,
                    timeout_sec=10.0,
                    desc=f"Mode B proto {idx} natural bubble sticker ('{UI_NATURAL_STICKER_DESC}')",
                    poll_sec=0.35,
                )
                time.sleep(0.4)
                settled_nodes = self.dump_nodes()
                if find_node_by_text(settled_nodes, UI_NATURAL_STICKER_DESC, exact=True) is None:
                    raise RuntimeError(f"[Mode B/proto {idx}] Bubble sticker collapsed during 400ms post-release dwell!")
                if find_page_actions_sheet(settled_nodes) is not None:
                    raise RuntimeError(f"[Mode B/proto {idx}] Single-page menu leaked simultaneously with bubble sticker!")

                shot = self.capture_tile(
                    f"modeB_proto_{idx:02d}_{proto['bucket']}.png",
                    f"B3-{idx} {proto['bucket']} p{pp}",
                    status="pass",
                )
                self.dismiss_bubble_via_margin_tap()
                after_p = self.current_page()
                if after_p != pp:
                    raise RuntimeError(f"[Mode B/proto {idx}] Dismiss changed page {pp} -> {after_p}")
                self.check_pids(f"modeB:proto_{idx}")
                results["prototypes"].append({
                    "index": idx,
                    "caseId": proto["id"],
                    "pageName": proto["pageName"],
                    "pageIndex": pp,
                    "bucket": proto["bucket"],
                    "tap": [px, py],
                    "screenshot": shot["file"],
                    "passed": True,
                })
            except RuntimeError as proto_err:
                log(f"[FAIL] {proto_err}")
                mode_b_failures.append(str(proto_err))
                fail_shot = self.capture_tile(
                    f"modeB_proto_{idx:02d}_{proto['bucket']}_fail.png",
                    f"B3-{idx} {proto['bucket']} p{pp}",
                    status="fail",
                )
                cur_nodes = self.dump_nodes()
                if find_page_actions_sheet(cur_nodes) is not None:
                    self.adb.keyevent("KEYCODE_BACK")
                    time.sleep(0.5)
                elif find_any_bubble_overlay(cur_nodes) is not None:
                    try:
                        self.dismiss_bubble_via_margin_tap()
                    except Exception:
                        self.adb.keyevent("KEYCODE_BACK")
                        time.sleep(0.5)
                self.ensure_reader_foreground()
                self.check_pids(f"modeB:proto_{idx}_fail")
                results["prototypes"].append({
                    "index": idx,
                    "caseId": proto["id"],
                    "pageName": proto["pageName"],
                    "pageIndex": pp,
                    "bucket": proto["bucket"],
                    "tap": [px, py],
                    "screenshot": fail_shot["file"],
                    "passed": False,
                    "error": str(proto_err),
                })

        # Step B3b: Classic card ('经典浮窗卡片') control-bar & '页面菜单' conflict isolation check.
        classic_case = matrix["classicCardCase"]
        log("[Mode B/classic_card] Switching displayStyle to '经典浮窗卡片' to verify '关闭气泡放大' + '页面菜单' bar ...")
        self.open_general_settings_and_tap_chip(UI_STYLE_CLASSIC)
        wait_bubble_config(
            self.opener,
            self.host_server_url,
            self.fixture["seriesId"],
            self.fixture["userId"],
            enabled=True,
            trigger_mode="LONG_PRESS_BUBBLE",
            display_style="CLASSIC_CARD",
        )
        cp2 = classic_case["pageIndex"]
        cx2, cy2 = classic_case["screen"]["x"], classic_case["screen"]["y"]
        self.navigate_to_page(cp2)
        self.adb.long_press(cx2, cy2, 650)
        time.sleep(0.4)

        def classic_card_or_conflict(ns):
            if find_page_actions_sheet(ns) is not None:
                raise RuntimeError("[Mode B/classic_card] Single-page menu popped up instead of classic bubble card!")
            return find_node_by_text(ns, UI_CLASSIC_CLOSE_DESC, exact=True)

        _wait_ui(
            self.adb,
            self.xml_path,
            classic_card_or_conflict,
            timeout_sec=10.0,
            desc=f"Mode B classic bubble card ('{UI_CLASSIC_CLOSE_DESC}')",
            poll_sec=0.35,
        )
        time.sleep(0.4)
        card_nodes = self.dump_nodes()
        close_btn = find_node_by_text(card_nodes, UI_CLASSIC_CLOSE_DESC, exact=True)
        page_menu_btn = find_node_by_text(card_nodes, UI_CLASSIC_PAGE_MENU_DESC, exact=True)
        if close_btn is None:
            raise RuntimeError("[Mode B/classic_card] '关闭气泡放大' disappeared during 400ms dwell!")
        if page_menu_btn is None:
            raise RuntimeError(
                f"[Mode B/classic_card] Control bar missing page-menu button ('{UI_CLASSIC_PAGE_MENU_DESC}') in LONG_PRESS_BUBBLE mode!"
            )
        if find_page_actions_sheet(card_nodes) is not None:
            raise RuntimeError("[Mode B/classic_card] Single-page menu leaked simultaneously with classic bubble card!")

        classic_shot = self.capture_tile("modeB_classic_card_bar.png", f"B3B CLASSIC BAR p{cp2}", status="pass")

        log(f"[Mode B/classic_card] Tapping '{UI_CLASSIC_PAGE_MENU_DESC}' at ({page_menu_btn['cx']}, {page_menu_btn['cy']}) ...")
        self.adb.tap(page_menu_btn["cx"], page_menu_btn["cy"])
        _wait_ui(
            self.adb,
            self.xml_path,
            lambda ns: find_page_actions_sheet(ns, expected_page=cp2) is not None
            and find_node_by_text(ns, UI_CLASSIC_CLOSE_DESC, exact=True) is None,
            timeout_sec=6.0,
            desc="classic card '页面菜单' opening ReaderPageActionsSheet",
            poll_sec=0.3,
        )
        self.adb.keyevent("KEYCODE_BACK")
        _wait_ui(
            self.adb,
            self.xml_path,
            lambda ns: find_page_actions_sheet(ns) is None,
            timeout_sec=6.0,
            desc="ReaderPageActionsSheet dismissed after classic card menu entry",
            poll_sec=0.3,
        )

        # Switch back to default '原位气泡贴纸' before Step B4.
        self.open_general_settings_and_tap_chip(UI_STYLE_NATURAL)
        wait_bubble_config(
            self.opener,
            self.host_server_url,
            self.fixture["seriesId"],
            self.fixture["userId"],
            enabled=True,
            trigger_mode="LONG_PRESS_BUBBLE",
            display_style="NATURAL_STICKER",
        )
        self.check_pids("modeB:classic_card")
        results["classicCardControlBar"] = {
            "caseId": classic_case["id"],
            "pageIndex": cp2,
            "closeButtonVerified": True,
            "pageMenuButtonDesc": UI_CLASSIC_PAGE_MENU_DESC,
            "pageMenuTransitionVerified": True,
            "screenshot": classic_shot["file"],
            "passed": True,
        }

        # Step B4: Blank woods (blank_woods_4a on book_c_p020) 650ms long-press -> ZERO false sticker, MUST open page menu!
        blank = matrix["blankCase"]
        bp = blank["pageIndex"]
        bx, by = blank["screen"]["x"], blank["screen"]["y"]
        log(
            f"[Mode B/blank_woods] Navigating to p{bp} ({blank['pageName']}), "
            f"650ms long-pressing blank '{blank['id']}' at ({bx}, {by}) ..."
        )
        self.navigate_to_page(bp)
        self.adb.long_press(bx, by, 650)
        time.sleep(0.4)

        def blank_menu_or_false_sticker(ns):
            bad_bubble = find_any_bubble_overlay(ns)
            if bad_bubble is not None:
                raise RuntimeError(
                    f"[Mode B/blank_woods] False-positive bubble overlay popped up on blank woods! "
                    f"(node='{node_label(bad_bubble)}')"
                )
            return find_page_actions_sheet(ns, expected_page=bp)

        _, blank_nodes = _wait_ui(
            self.adb,
            self.xml_path,
            blank_menu_or_false_sticker,
            timeout_sec=6.0,
            desc=f"Mode B blank-woods single-page actions sheet ('第 {bp} 页' + '{UI_PAGE_ACTION_SAVE}')",
            poll_sec=0.35,
        )
        if find_any_bubble_overlay(blank_nodes) is not None:
            raise RuntimeError("[Mode B/blank_woods] False-positive bubble overlay coexisted with page menu!")

        blank_shot = self.capture_tile("modeB_blank_woods_menu.png", f"B4 BLANK WOODS p{bp}", status="pass")
        self.adb.keyevent("KEYCODE_BACK")
        _wait_ui(
            self.adb,
            self.xml_path,
            lambda ns: find_page_actions_sheet(ns) is None,
            timeout_sec=8.0,
            desc="Mode B blank-woods page actions sheet dismissed",
            poll_sec=0.3,
        )
        self.ensure_reader_foreground()
        self.check_pids("modeB:blank_woods")
        results["blankWoodsLongPress"] = {
            "caseId": blank["id"],
            "pageName": blank["pageName"],
            "pageIndex": bp,
            "tap": [bx, by],
            "falseStickerCount": 0,
            "pageActionsMenuOpened": True,
            "screenshot": blank_shot["file"],
            "passed": True,
        }
        results["failures"] = mode_b_failures
        return results


def default_corpus_dir() -> str:
    return os.environ.get("REAL_BUBBLE_CORPUS_DIR") or str(
        Path.home() / ".local" / "share" / "fake-komga-115" / "real-bubble-corpus"
    )


def build_arg_parser() -> argparse.ArgumentParser:
    parser = argparse.ArgumentParser(
        prog="verify-android-real-bubble.sh",
        description=(
            "End-to-end Android KVM emulator verification for real-manga speech-bubble "
            "magnifier dual trigger modes (TAP_WHEN_ENABLED vs LONG_PRESS_BUBBLE) and "
            "single-page actions sheet conflict isolation."
        ),
    )
    parser.add_argument(
        "--apk",
        default="",
        help="Standard-edition Debug APK containing x86_64 JNI libs and arch=4 S=384 assets/bubble_micro_unet_v2.mabm",
    )
    parser.add_argument(
        "--server-bin",
        default="",
        help="Prebuilt mangaalpha server binary (default: auto-builds with CGO_ENABLED=0)",
    )
    parser.add_argument(
        "--corpus-dir",
        default=default_corpus_dir(),
        help="Real bubble corpus directory containing manifest.json",
    )
    parser.add_argument(
        "--require-corpus",
        action="store_true",
        help="Fail with exit code 1 if corpus directory or manifest.json is missing",
    )
    parser.add_argument(
        "--out-dir",
        default="",
        help="Output directory for screenshots, android_emu_sheet.png, android_real_bubble_summary.json, and logcat-tail.txt",
    )
    parser.add_argument(
        "--serial",
        default=os.environ.get("ANDROID_SERIAL", ""),
        help="ADB device serial (default: $ANDROID_SERIAL or the sole online ADB device)",
    )
    parser.add_argument(
        "--server-url",
        default="",
        help="Explicit server origin reachable from Android (overrides adb reverse / 10.0.2.2)",
    )
    parser.add_argument(
        "--commit-sha",
        default="",
        help="Optional git short commit SHA stamped on android_emu_sheet.png and summary JSON",
    )
    parser.add_argument(
        "--ratchet-baseline",
        nargs="?",
        const="__AUTO__",
        default=None,
        help="Path to known_limitations.json ratchet baseline (auto-enabled when <corpus-dir>/known_limitations.json exists)",
    )
    parser.add_argument(
        "--no-ratchet",
        action="store_true",
        help="Disable ratchet baseline evaluation even when known_limitations.json exists",
    )
    parser.add_argument(
        "--tighten-ratchet",
        action="store_true",
        help="One-way delete newly-PASS entries from known_limitations.json",
    )
    parser.add_argument(
        "--init-ratchet-baseline",
        action="store_true",
        help="Initialize known_limitations.json from current run (refuses if any zero-tolerance violation exists)",
    )
    parser.add_argument("--repo-root", default="", help=argparse.SUPPRESS)
    parser.add_argument("--work-dir", default="", help=argparse.SUPPRESS)
    parser.add_argument("--exec-dir", default="", help=argparse.SUPPRESS)
    parser.add_argument(
        "--self-test",
        action="store_true",
        help="Run offline pure-Python unit tests without ADB, APK, or corpus and exit",
    )
    return parser


def run_self_tests() -> int:
    tests_dir = Path(__file__).resolve().parent / "tests"
    suite = unittest.defaultTestLoader.discover(start_dir=str(tests_dir), pattern="test_*.py")
    result = unittest.TextTestRunner(verbosity=2).run(suite)
    return 0 if result.wasSuccessful() else 1


def main(argv: list[str] | None = None) -> int:
    parser = build_arg_parser()
    args = parser.parse_args(argv)
    if args.self_test:
        return run_self_tests()

    prev_sigint, prev_sigterm = install_signal_handlers()
    started_at = time.monotonic()

    repo_root = Path(args.repo_root).resolve() if args.repo_root else Path(__file__).resolve().parents[3]
    commit_sha = resolve_git_short_commit(repo_root, args.commit_sha)
    os.environ["MA_GIT_COMMIT_SHA"] = commit_sha

    corpus_dir = Path(args.corpus_dir).expanduser().resolve()

    if args.out_dir.strip():
        out_dir = Path(args.out_dir).expanduser().resolve()
    elif os.path.isdir("/dev/shm") and os.access("/dev/shm", os.W_OK):
        out_dir = Path("/dev/shm/ma-android-real-bubble")
    else:
        out_dir = Path("/tmp/ma-android-real-bubble")

    owned_work_dir: Path | None = None
    owned_exec_dir: Path | None = None
    work_dir: Path | None = None
    adb: AdbClient | None = None
    device: dict = {}
    apk_check: dict = {}
    ram_check: dict = {}
    used_reverse = False
    bind_port = 0
    server_proc = None
    server_log = None
    driver: ReaderDriver | None = None

    try:
        # Step 1: Corpus availability gate (runs before APK / ADB / Go build).
        present, msg = check_corpus_presence(corpus_dir, args.require_corpus)
        if not present:
            print(msg, flush=True)
            if args.out_dir.strip():
                out_dir.mkdir(parents=True, exist_ok=True)
                (out_dir / "android_real_bubble_summary.json").write_text(
                    json.dumps(
                        {
                            "status": "skipped",
                            "commit": commit_sha,
                            "reason": "corpus_missing",
                            "corpusDir": str(corpus_dir),
                        },
                        indent=2,
                        ensure_ascii=False,
                    )
                    + "\n",
                    encoding="utf-8",
                )
            return 0

        if not args.apk.strip():
            raise RuntimeError("--apk is required when corpus is present.")
        apk_path = Path(args.apk).expanduser().resolve()

        # Step 2: Hard Pre-check 1 (fast fail on ARM64-only APK or bad .mabm before ADB / Go build).
        apk_check = validate_apk_precheck(apk_path)
        log(
            f"APK pre-check passed: abis={apk_check['abis']}, "
            f"mabm=arch{apk_check['mabm']['arch']}/S{apk_check['mabm']['inputSize']} "
            f"({apk_check['mabm']['bytes']} B, crc={apk_check['mabm']['crc32']})"
        )

        # Step 3: ADB serial resolution & Hard Pre-check 2 (4GB RAM >= 3774873 kB).
        serial = resolve_adb_serial(
            args.serial,
            no_device_hint="No online ADB device found. Start an x86_64 KVM emulator with >= 4352 MiB RAM or pass --serial.",
        )
        adb = AdbClient(serial, remote_shot=REMOTE_SHOT, remote_ui_xml=REMOTE_UI_XML, log_fn=log)
        device = {"serial": serial}
        adb.wait_boot_ready()
        adb.shell("settings", "put", "secure", "immersive_mode_confirmations", "confirmed", check=False)
        ram_check = validate_emulator_ram(adb.meminfo(), adb.prop("ro.config.low_ram"))
        device = adb.device_info()
        log(
            f"Emulator RAM & device ready: serial={device['serial']} sdk={device['sdkInt']} "
            f"abi={device['abi']} screen={device['screenWidth']}x{device['screenHeight']} "
            f"MemTotal={ram_check['memTotalKb']} kB ({ram_check['memTotalMiB']} MiB)"
        )

        # Step 4: Ensure temporary dirs, Go server binary, and temporary RealBubbleTest.cbz.
        if args.work_dir:
            work_dir = Path(args.work_dir).expanduser().resolve()
            work_dir.mkdir(parents=True, exist_ok=True)
        else:
            owned_work_dir = Path(tempfile.mkdtemp(prefix="ma-android-real-bubble.", dir=choose_temp_base()))
            work_dir = owned_work_dir

        if args.exec_dir:
            exec_dir = Path(args.exec_dir).expanduser().resolve()
            exec_dir.mkdir(parents=True, exist_ok=True)
        else:
            owned_exec_dir = Path(tempfile.mkdtemp(prefix="ma-real-bubble-bin.", dir="/tmp"))
            exec_dir = owned_exec_dir

        out_dir.mkdir(parents=True, exist_ok=True)
        server_bin = ensure_server_binary(args.server_bin, repo_root, exec_dir, log_fn=log)

        data_dir = work_dir / "data"
        lib_dir = work_dir / "library"
        data_dir.mkdir(parents=True, exist_ok=True)
        cbz_path = lib_dir / SERIES_TITLE / f"{BOOK_TITLE}.cbz"
        packaged = load_corpus_and_plan_cbz(corpus_dir, cbz_path)
        log(
            f"Packaged {cbz_path.name} with {packaged['pageCount']} pages "
            f"(positives={len(packaged['positives'])}, negatives={len(packaged['negatives'])})"
        )

        # Step 5: Launch temporary Go server & configure adb reverse.
        port = find_free_port()
        bind_host, bind_port, device_server_url, net_mode, used_reverse = resolve_network(
            adb, port, args.server_url
        )
        host_server_url = f"http://127.0.0.1:{bind_port}"
        log(f"Network mode={net_mode}, bind={bind_host}:{bind_port}, device_url={device_server_url}")

        password = f"Bubble{secrets.token_hex(4)}"
        server_proc, server_log = start_temp_server(
            server_bin, bind_host, bind_port, data_dir, work_dir / "server.log"
        )
        wait_server_health(host_server_url, server_proc)
        fixture_info, opener = seed_real_bubble_server(
            host_server_url,
            lib_dir,
            password,
            username=USERNAME,
            series_title=SERIES_TITLE,
            book_title=BOOK_TITLE,
            log_fn=log,
        )
        log(f"Fixture seeded: seriesId={fixture_info['seriesId']} bookId={fixture_info['bookId']}")

        # Step 6: Install APK, cold launch, login, enter NativeReaderActivity, and execute Mode A + Mode B.
        adb.install_apk(str(apk_path), PACKAGE_NAME)
        adb.clear_app_data(PACKAGE_NAME)
        adb.prepare_screen(device["screenWidth"], device["screenHeight"])
        adb.clear_logcat()

        driver = ReaderDriver(
            adb=adb,
            device=device,
            out_dir=out_dir,
            work_dir=work_dir,
            opener=opener,
            host_server_url=host_server_url,
            fixture=fixture_info,
            total_pages=packaged["pageCount"],
        )
        launch_metrics = driver.launch_and_enter_reader(device_server_url, password)
        matrix = select_execution_matrix(packaged, driver.vp_bounds)
        log(
            f"Execution matrix: edge={matrix['edgeCase']['id']}(p{matrix['edgeCase']['pageIndex']}), "
            f"center={matrix['centerCase']['id']}(p{matrix['centerCase']['pageIndex']}), "
            f"protos={[c['id'] for c in matrix['prototypeCases']]}, "
            f"blank={matrix['blankCase']['id']}(p{matrix['blankCase']['pageIndex']})"
        )

        mode_a = driver.run_mode_a(matrix)
        mode_b = driver.run_mode_b(matrix)

        # Step 7: Final PID liveness, logcat zero-crash/OOM/degradation audit, and contact sheet output.
        alive_pids = sorted(driver.check_pids("post_flow_liveness"))
        tracked_pids = sorted(driver.tracked_pids)
        log(f"Verified app process alive without restart: alive_pids={alive_pids}, tracked={tracked_pids}")

        logcat_stats = analyze_logcat(
            adb.dump_logcat(),
            PACKAGE_NAME,
            out_dir / "logcat-tail.txt",
            app_pids=driver.tracked_pids,
            check_oom=True,
            circuit_breaker_messages=CIRCUIT_BREAKER_MESSAGES,
        )
        log(
            f"Logcat clean ({logcat_stats['totalLines']} lines, "
            f"ignoredExternal={logcat_stats['ignoredExternalProcessFatals']}): "
            "0 SIGSEGV, 0 Fatal signal, 0 FATAL EXCEPTION, 0 OOM, 0 DISABLED_INSUFFICIENT_RAM, 0 circuit-breaker."
        )

        sheet_meta = build_contact_sheet(driver.sheet_tiles, out_dir / "android_emu_sheet.png", commit_sha=commit_sha)
        _verify_rb_screenshot(out_dir / "android_emu_sheet.png", "android_emu_sheet")
        log(
            f"Generated {sheet_meta['file']} ({sheet_meta['width']}x{sheet_meta['height']}, "
            f"{sheet_meta['tileCount']} tiles, commit={commit_sha})"
        )

        duration = round(time.monotonic() - started_at, 2)
        soft_failures = list(mode_b.get("failures") or [])
        overall_ok = len(soft_failures) == 0
        summary = {
            "status": "passed" if overall_ok else "failed",
            "commit": commit_sha,
            "package": PACKAGE_NAME,
            "device": device,
            "ramPrecheck": ram_check,
            "apkPrecheck": apk_check,
            "network": {"mode": net_mode, "serverUrl": device_server_url},
            "cbz": {
                "pageCount": packaged["pageCount"],
                "pageMap": {k: v["pageIndex"] for k, v in packaged["pageMap"].items()},
            },
            "viewportBounds": list(driver.vp_bounds),
            "navStrategy": driver.nav_strategy,
            "isRtl": driver.is_rtl,
            "launch": launch_metrics,
            "modeA": mode_a,
            "modeB": mode_b,
            "runtime": {
                "alivePids": alive_pids,
                "trackedAppPids": tracked_pids,
                "finalActivity": adb.resumed_activity(),
            },
            "logcat": logcat_stats,
            "contactSheet": sheet_meta,
            "durationSeconds": duration,
        }
        if not overall_ok:
            summary["error"] = "; ".join(soft_failures)

        ratchet_baseline_path: Path | None = None
        if not args.no_ratchet:
            if args.ratchet_baseline == "__AUTO__":
                ratchet_baseline_path = corpus_dir / "known_limitations.json"
            elif args.ratchet_baseline:
                ratchet_baseline_path = Path(args.ratchet_baseline).expanduser().resolve()
            elif args.tighten_ratchet or args.init_ratchet_baseline or (corpus_dir / "known_limitations.json").is_file():
                ratchet_baseline_path = corpus_dir / "known_limitations.json"

        summary_path = out_dir / "android_real_bubble_summary.json"
        if ratchet_baseline_path is not None:
            lib_dir = str(Path(__file__).resolve().parents[1])
            if lib_dir not in sys.path:
                sys.path.insert(0, lib_dir)
            from real_bubble_ratchet import (
                RatchetConfigError,
                apply_ratchet_workflow,
                extract_android_observations,
                format_ratchet_summary_text,
            )

            obs, scopes = extract_android_observations(summary)
            try:
                ev = apply_ratchet_workflow(
                    obs,
                    scopes,
                    ratchet_baseline_path,
                    tighten=args.tighten_ratchet,
                    init_baseline=args.init_ratchet_baseline,
                    commit=commit_sha,
                )
                summary["rawStatus"] = summary["status"]
                summary["status"] = "passed" if ev.passed else "failed"
                summary["verdict"] = ev.verdict
                summary["ratchet"] = ev.to_dict()
                summary_path.write_text(json.dumps(summary, indent=2, ensure_ascii=False) + "\n", encoding="utf-8")
                ratchet_text = format_ratchet_summary_text(ev)
                print(ratchet_text, file=sys.stdout if ev.passed else sys.stderr, flush=True)
                log(f"Ratchet finished ({ev.verdict}) in {duration}s. Summary: {summary_path}")
                return ev.exit_code
            except RatchetConfigError as cfg_err:
                summary["rawStatus"] = summary["status"]
                summary["status"] = "failed"
                summary["verdict"] = "VERDICT: FAIL (CONFIG_ERROR)"
                summary["ratchet"] = {
                    "verdict": "VERDICT: FAIL (CONFIG_ERROR)",
                    "passed": False,
                    "exitCode": 1,
                    "baselinePath": str(ratchet_baseline_path),
                    "error": str(cfg_err),
                }
                summary_path.write_text(json.dumps(summary, indent=2, ensure_ascii=False) + "\n", encoding="utf-8")
                print(f"[RATCHET CONFIG ERROR] {cfg_err}", file=sys.stderr, flush=True)
                return 1

        summary_path.write_text(json.dumps(summary, indent=2, ensure_ascii=False) + "\n", encoding="utf-8")
        if not overall_ok:
            log(f"COMPLETED WITH {len(soft_failures)} FAILURES in {duration}s. Summary: {summary_path}")
            return 1
        log(f"ALL REAL BUBBLE VERIFICATION CHECKS PASSED in {duration}s. Summary: {summary_path}")
        return 0
    except (_TerminationSignal, KeyboardInterrupt) as sig_err:
        signum = sig_err.signum if isinstance(sig_err, _TerminationSignal) else signal.SIGINT
        print(f"[real-bubble] Interrupted by signal {signum}; cleaning up...", file=sys.stderr, flush=True)
        return 128 + int(signum)
    except Exception as err:
        if adb is not None:
            try:
                out_dir.mkdir(parents=True, exist_ok=True)
                tail_lines = adb.dump_logcat().splitlines()[-4000:]
                (out_dir / "logcat-tail.txt").write_text("\n".join(tail_lines) + "\n", encoding="utf-8")
            except Exception:
                pass
            fail_shot = out_dir / "failure-screen.png"
            try:
                adb.capture_screenshot(fail_shot)
                if driver is not None:
                    driver.sheet_tiles.append({"path": str(fail_shot), "label": "FAILURE", "status": "fail"})
            except Exception:
                pass
            try:
                if work_dir is not None and (work_dir / "ui.xml").is_file():
                    (out_dir / "failure-ui.xml").write_text(
                        (work_dir / "ui.xml").read_text(encoding="utf-8", errors="replace"),
                        encoding="utf-8",
                    )
            except Exception:
                pass
        sheet_meta = None
        if driver is not None and driver.sheet_tiles:
            try:
                out_dir.mkdir(parents=True, exist_ok=True)
                sheet_meta = build_contact_sheet(
                    driver.sheet_tiles, out_dir / "android_emu_sheet.png", commit_sha=commit_sha
                )
            except Exception:
                pass
        if args.out_dir.strip() or adb is not None:
            try:
                out_dir.mkdir(parents=True, exist_ok=True)
                fail_summary = {
                    "status": "failed",
                    "commit": commit_sha,
                    "package": PACKAGE_NAME,
                    "device": device,
                    "ramPrecheck": ram_check,
                    "apkPrecheck": apk_check,
                    "error": str(err),
                    "contactSheet": sheet_meta,
                    "durationSeconds": round(time.monotonic() - started_at, 2),
                }
                (out_dir / "android_real_bubble_summary.json").write_text(
                    json.dumps(fail_summary, indent=2, ensure_ascii=False) + "\n",
                    encoding="utf-8",
                )
            except Exception:
                pass
        print(f"[real-bubble] FAIL: {err}", file=sys.stderr, flush=True)
        return 1
    finally:
        signal.signal(signal.SIGINT, signal.SIG_IGN)
        signal.signal(signal.SIGTERM, signal.SIG_IGN)
        if adb is not None and used_reverse and bind_port > 0:
            try:
                adb.remove_reverse(bind_port)
            except Exception:
                pass
        stop_temp_server(server_proc, server_log)
        for owned_dir in (owned_work_dir, owned_exec_dir):
            if owned_dir is not None:
                shutil.rmtree(owned_dir, ignore_errors=True)
        signal.signal(signal.SIGINT, prev_sigint)
        signal.signal(signal.SIGTERM, prev_sigterm)


if __name__ == "__main__":
    sys.exit(main())
