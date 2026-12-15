#!/usr/bin/env bash
set -euo pipefail

usage() {
  cat <<'EOF'
Usage: verify-android-real-bubble.sh [options]

End-to-end Android KVM emulator verification for real-manga speech-bubble
magnifier dual trigger modes (TAP_WHEN_ENABLED vs LONG_PRESS_BUBBLE) and
single-page actions sheet conflict isolation.

Options:
  --apk <path>         Standard-edition Debug APK containing x86_64 JNI libs and
                       arch=4 S=384 assets/bubble_micro_unet_v2.mabm
  --server-bin <path>  Prebuilt mangaalpha server binary (default: auto-builds with CGO_ENABLED=0)
  --corpus-dir <dir>   Real bubble corpus directory containing manifest.json
                       (default: ${REAL_BUBBLE_CORPUS_DIR:-$HOME/.local/share/fake-komga-115/real-bubble-corpus})
  --require-corpus     Fail with exit code 1 if corpus directory or manifest.json is missing
                       (default: print [SKIP] and exit 0 when corpus is absent)
  --out-dir <dir>      Output directory for screenshots, android_emu_sheet.png,
                       android_real_bubble_summary.json, and logcat-tail.txt
                       (default: /dev/shm/ma-android-real-bubble or /tmp/ma-android-real-bubble)
  --serial <serial>    ADB device serial (default: $ANDROID_SERIAL or the sole online ADB device)
  --server-url <url>   Explicit server origin reachable from Android (overrides adb reverse / 10.0.2.2)
  --commit-sha <sha>   Optional git short commit SHA stamped on android_emu_sheet.png and summary JSON
                       (default: $MA_GIT_COMMIT_SHA or git rev-parse --short HEAD)
  --self-test          Run offline pure-Python unit tests without ADB, APK, or corpus and exit
  -h, --help           Show this help message
EOF
}

APK_PATH=""
SERVER_BIN=""
CORPUS_DIR="${REAL_BUBBLE_CORPUS_DIR:-${HOME}/.local/share/fake-komga-115/real-bubble-corpus}"
REQUIRE_CORPUS=0
OUT_DIR=""
SERIAL="${ANDROID_SERIAL:-}"
SERVER_URL=""
COMMIT_SHA=""
SELF_TEST=0

while [[ $# -gt 0 ]]; do
  case "$1" in
    --apk)
      [[ $# -ge 2 ]] || { echo "ERROR: --apk requires a value" >&2; exit 2; }
      APK_PATH="$2"
      shift 2
      ;;
    --server-bin)
      [[ $# -ge 2 ]] || { echo "ERROR: --server-bin requires a value" >&2; exit 2; }
      SERVER_BIN="$2"
      shift 2
      ;;
    --corpus-dir)
      [[ $# -ge 2 ]] || { echo "ERROR: --corpus-dir requires a value" >&2; exit 2; }
      CORPUS_DIR="$2"
      shift 2
      ;;
    --require-corpus)
      REQUIRE_CORPUS=1
      shift
      ;;
    --out-dir)
      [[ $# -ge 2 ]] || { echo "ERROR: --out-dir requires a value" >&2; exit 2; }
      OUT_DIR="$2"
      shift 2
      ;;
    --serial)
      [[ $# -ge 2 ]] || { echo "ERROR: --serial requires a value" >&2; exit 2; }
      SERIAL="$2"
      shift 2
      ;;
    --server-url)
      [[ $# -ge 2 ]] || { echo "ERROR: --server-url requires a value" >&2; exit 2; }
      SERVER_URL="$2"
      shift 2
      ;;
    --commit-sha)
      [[ $# -ge 2 ]] || { echo "ERROR: --commit-sha requires a value" >&2; exit 2; }
      COMMIT_SHA="$2"
      shift 2
      ;;
    --self-test)
      SELF_TEST=1
      shift
      ;;
    -h|--help)
      usage
      exit 0
      ;;
    *)
      echo "ERROR: Unknown argument: $1" >&2
      usage >&2
      exit 2
      ;;
  esac
done

if ! command -v python3 >/dev/null 2>&1; then
  echo "ERROR: Required command not found in PATH: python3" >&2
  exit 1
fi

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "${SCRIPT_DIR}/.." && pwd)"

WORK_DIR=""
EXEC_DIR=""
cleanup() {
  local rc=$?
  if [[ -n "${WORK_DIR}" ]]; then
    rm -rf -- "${WORK_DIR}" || true
  fi
  if [[ -n "${EXEC_DIR}" ]]; then
    rm -rf -- "${EXEC_DIR}" || true
  fi
  return "${rc}"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

PY_ARGS=()
if [[ "${SELF_TEST}" -eq 1 ]]; then
  PY_ARGS=(--self-test)
else
  if [[ -n "${TMPDIR:-}" ]]; then
    TEMP_BASE="${TMPDIR}"
  elif [[ -d /dev/shm && -w /dev/shm ]]; then
    TEMP_BASE="/dev/shm"
  else
    TEMP_BASE="/tmp"
  fi
  WORK_DIR="$(mktemp -d "${TEMP_BASE%/}/ma-android-real-bubble.XXXXXXXX")"
  EXEC_DIR="$(mktemp -d "/tmp/ma-real-bubble-bin.XXXXXXXX")"

  if [[ -z "${COMMIT_SHA}" ]]; then
    COMMIT_SHA="${MA_GIT_COMMIT_SHA:-}"
  fi
  if [[ -z "${COMMIT_SHA}" ]]; then
    COMMIT_SHA="$(git -C "${REPO_ROOT}" rev-parse --short HEAD 2>/dev/null || true)"
  fi
  if [[ -z "${COMMIT_SHA}" ]]; then
    COMMIT_SHA="unknown"
  fi
  export MA_GIT_COMMIT_SHA="${COMMIT_SHA}"

  PY_ARGS=(
    --repo-root "${REPO_ROOT}"
    --work-dir "${WORK_DIR}"
    --exec-dir "${EXEC_DIR}"
    --corpus-dir "${CORPUS_DIR}"
    --apk "${APK_PATH}"
    --server-bin "${SERVER_BIN}"
    --out-dir "${OUT_DIR}"
    --serial "${SERIAL}"
    --server-url "${SERVER_URL}"
    --commit-sha "${COMMIT_SHA}"
  )
  if [[ "${REQUIRE_CORPUS}" -eq 1 ]]; then
    PY_ARGS+=(--require-corpus)
  fi
fi

PYTHONDONTWRITEBYTECODE=1 python3 - "${PY_ARGS[@]}" <<'PYEOF'
from __future__ import annotations

import argparse
import http.cookiejar
import json
import math
import os
from pathlib import Path
import re
import secrets
import shlex
import shutil
import signal
import socket
import struct
import subprocess
import sys
import tempfile
import time
import unittest
from urllib.error import HTTPError
from urllib.parse import urlsplit
import urllib.request
import xml.etree.ElementTree as ET
from zipfile import BadZipFile, ZIP_STORED, ZipFile
import zlib


SERIES_TITLE = "RealBubbleCorpus"
BOOK_TITLE = "RealBubbleTest"
USERNAME = "bubbleadmin"
PACKAGE_NAME = "io.github.xjogger.mangaalpha"
MAIN_ACTIVITY = "io.github.xjogger.mangaalpha/io.github.xjogger.fakekomga115.MainActivity"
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
REQUIRED_MABM_INPUT_SIZE = 384

X86_64_APK_ERROR_HINT = (
    "请传入含 x86_64 ABI 的 :app:assembleStandardDebug 双 ABI APK，"
    "严禁对 x86_64 KVM 模拟器传入纯 ARM64 包"
)
LOW_MEM_EMU_ERROR_HINT = (
    "请先启动 Android Emulator (API 34, >=4096MB RAM, 4 cores) 或通过 ANDROID_EMU_WRAPPER 指定模拟器启动器（如 `--api 34 --memory 4352 --cores 4`），"
    "避免触发标准版 4GB 气泡硬件淘汰红线"
)

# Exact Chinese UI labels verified against Android reader Kotlin sources:
# - ReaderAppBars.kt: contentDescription="气泡放大" / "阅读设置" / "返回"
# - ReaderSettingsSheet.kt: Tab "常规", switch "气泡点击放大", chips "原位气泡贴纸" / "经典浮窗卡片",
#   "开启时轻点气泡" / "长按气泡放大"
# - NaturalBubbleStickerOverlay.kt: contentDescription="原位放大的漫画气泡"
# - ReaderBubbleMagnifierOverlay.kt: contentDescription="放大的漫画气泡" / "关闭气泡放大" / "页面菜单"
# - ReaderPageActionsSheet.kt: title "第 X 页", actions "保存到相册" / "分享图片" / "复制到剪贴板" / "设为本卷封面"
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

CIRCUIT_BREAKER_MESSAGES = (
    "DISABLED_INSUFFICIENT_RAM",
    "当前设备内存低于 4GB，不支持智能气泡放大",
    "设备可用内存不足，已自动关闭气泡放大",
    "内存紧张，已自动关闭气泡放大以保障阅读流畅",
    "当前设备暂不支持原生气泡检测，已自动关闭气泡放大",
    "气泡检测暂时不可用，已自动关闭气泡放大",
)

# Contact sheet strict upper bounds.
MAX_SHEET_WIDTH = 1800
MAX_SHEET_HEIGHT = 2400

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


class _TerminationSignal(BaseException):
    def __init__(self, signum: int):
        super().__init__(f"terminated by signal {signum}")
        self.signum = signum


def install_signal_handlers():
    prev_int = signal.getsignal(signal.SIGINT)
    prev_term = signal.getsignal(signal.SIGTERM)

    def _on_signal(signum, _frame):
        raise _TerminationSignal(signum)

    signal.signal(signal.SIGINT, _on_signal)
    signal.signal(signal.SIGTERM, _on_signal)
    return prev_int, prev_term


def log(msg: str) -> None:
    print(f"[real-bubble] {msg}", flush=True)


def run_cmd(cmd, *, timeout=60, check=True, capture=True, cwd=None, env=None):
    proc = subprocess.run(
        cmd,
        cwd=cwd,
        env=env,
        stdout=subprocess.PIPE if capture else None,
        stderr=subprocess.PIPE if capture else None,
        timeout=timeout,
        text=True,
        errors="replace",
    )
    if check and proc.returncode != 0:
        raise RuntimeError(
            f"Command failed (rc={proc.returncode}): {' '.join(cmd)}\n"
            f"stdout: {(proc.stdout or '').strip()}\n"
            f"stderr: {(proc.stderr or '').strip()}"
        )
    return proc


# ---------------------------------------------------------------------------
# Hard Pre-check 1: APK ABI & BubbleMicroUNet v4 (.mabm arch=4, S=384) check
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


def validate_mabm_v4_384(data: bytes, source_label: str = REQUIRED_MABM_ASSET) -> dict:
    if len(data) < 64 or data[:4] != b"MABM":
        raise RuntimeError(f"Invalid MABM header in {source_label} ({len(data)} bytes)")
    version, arch_id, input_size, weight_count, bias_count, expected_crc = struct.unpack_from("<6I", data, 4)
    if version != 2 or arch_id != REQUIRED_MABM_ARCH or input_size != REQUIRED_MABM_INPUT_SIZE:
        raise RuntimeError(
            f"Unsupported MABM model in {source_label}: got version={version}, arch={arch_id}, S={input_size}; "
            f"expected version=2, arch={REQUIRED_MABM_ARCH}, S={REQUIRED_MABM_INPUT_SIZE}"
        )
    c0, c1, c2, c3, cb, n_bot, cr, out_ch = struct.unpack_from("<8H", data, 28)
    in_ch, d_attn, num_heads, quant_mode = struct.unpack_from("<4H", data, 44)
    (scale_count,) = struct.unpack_from("<I", data, 52)
    if any(byte != 0 for byte in data[56:64]):
        raise RuntimeError(f"arch=4 MABM reserved header bytes [56..63] must be zero in {source_label}")
    if any(ch < 8 or ch > 512 or (ch & 3) != 0 for ch in (c0, c1, c2, c3, cb)):
        raise RuntimeError(f"arch=4 MABM invalid encoder/bottleneck channel spec in {source_label}")
    if n_bot < 1 or n_bot > 4 or cr < 8 or cr > 128 or (cr & 3) != 0:
        raise RuntimeError(f"arch=4 MABM invalid n_bot={n_bot} or cr={cr} in {source_label}")
    if out_ch < 1 or out_ch > 3 or in_ch != 5:
        raise RuntimeError(f"arch=4 MABM invalid in_ch={in_ch} or out_ch={out_ch} in {source_label}")
    if d_attn == 0:
        if num_heads != 0:
            raise RuntimeError(f"arch=4 MABM d_attn=0 requires num_heads=0, got {num_heads}")
    else:
        if d_attn < 16 or d_attn > 128 or (d_attn & 3) != 0 or num_heads not in (1, 2, 4, 8) or (d_attn % num_heads) != 0:
            raise RuntimeError(f"arch=4 MABM invalid MHSA d_attn={d_attn} num_heads={num_heads}")
    if quant_mode not in (0, 1):
        raise RuntimeError(f"arch=4 MABM invalid quant_mode={quant_mode}")

    w, b, exp_scales, expected_bytes = compute_arch4_expected_layout(
        c0, c1, c2, c3, cb, n_bot, cr, out_ch, in_ch, d_attn, quant_mode
    )
    if (weight_count, bias_count, scale_count, len(data)) != (w, b, exp_scales, expected_bytes):
        raise RuntimeError(
            f"arch=4 MABM size mismatch in {source_label}: "
            f"header=({weight_count},{bias_count},{scale_count},{len(data)}) "
            f"expected=({w},{b},{exp_scales},{expected_bytes})"
        )
    actual_crc = zlib.crc32(data[64:]) & 0xFFFFFFFF
    if actual_crc != expected_crc:
        raise RuntimeError(
            f"arch=4 MABM CRC32 mismatch in {source_label}: actual=0x{actual_crc:08x}, expected=0x{expected_crc:08x}"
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
    """Strictly verify x86_64 JNI libraries and arch=4 S=384 .mabm inside the APK."""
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
            lib for lib in REQUIRED_X86_64_LIBS
            if lib not in infos or infos[lib].file_size <= 0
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


def resolve_adb_serial(explicit_serial: str) -> str:
    if not shutil.which("adb"):
        raise RuntimeError("Required command not found in PATH: adb")
    if explicit_serial.strip():
        return explicit_serial.strip()
    out = run_cmd(["adb", "devices"], timeout=15, check=True).stdout or ""
    online = []
    for line in out.splitlines()[1:]:
        parts = line.split()
        if len(parts) >= 2 and parts[1] == "device":
            online.append(parts[0])
    if len(online) == 1:
        return online[0]
    if not online:
        raise RuntimeError(
            "No online ADB device found. Start an x86_64 KVM emulator with >= 4352 MiB RAM or pass --serial."
        )
    raise RuntimeError(f"Multiple online ADB devices found ({' '.join(online)}). Specify --serial or ANDROID_SERIAL.")


def ensure_server_binary(server_bin_arg: str, repo_root: Path, exec_dir: Path) -> Path:
    if server_bin_arg.strip():
        p = Path(server_bin_arg).resolve()
        if not p.is_file():
            raise RuntimeError(f"--server-bin file not found: {p}")
        if not os.access(p, os.X_OK):
            raise RuntimeError(
                f"--server-bin is not executable (check chmod +x and ensure not on a noexec mount): {p}"
            )
        return p
    if not shutil.which("go"):
        raise RuntimeError("--server-bin not provided and 'go' not found in PATH.")
    built = exec_dir / "mangaalpha"
    log(f"Building temporary mangaalpha server into {built} ...")
    env = dict(os.environ, CGO_ENABLED="0")
    run_cmd(["go", "build", "-o", str(built), "./cmd/server"], cwd=str(repo_root), env=env, timeout=180, check=True)
    return built


# ---------------------------------------------------------------------------
# Image dimension reader (PNG / JPEG / WebP, 100% pure Python stdlib)
# ---------------------------------------------------------------------------

def read_image_dimensions(path: Path) -> tuple[int, int]:
    data = path.read_bytes()
    if len(data) < 24:
        raise RuntimeError(f"Image file too small ({len(data)} bytes): {path}")

    # PNG
    if data[:8] == b"\x89PNG\r\n\x1a\n" and data[12:16] == b"IHDR":
        w, h = struct.unpack(">II", data[16:24])
        if w > 0 and h > 0:
            return int(w), int(h)

    # JPEG
    if data[:2] == b"\xff\xd8":
        pos = 2
        n = len(data)
        while pos + 4 <= n:
            if data[pos] != 0xFF:
                pos += 1
                continue
            while pos < n and data[pos] == 0xFF:
                pos += 1
            if pos >= n:
                break
            marker = data[pos]
            pos += 1
            if marker in (0xD8, 0xD9, 0x01) or (0xD0 <= marker <= 0xD7):
                continue
            if pos + 2 > n:
                break
            seg_len = struct.unpack(">H", data[pos : pos + 2])[0]
            if seg_len < 2 or pos + seg_len > n:
                break
            if marker in (0xC0, 0xC1, 0xC2, 0xC3, 0xC5, 0xC6, 0xC7, 0xC9, 0xCA, 0xCB, 0xCD, 0xCE, 0xCF):
                if pos + 7 <= n:
                    h, w = struct.unpack(">HH", data[pos + 3 : pos + 7])
                    if w > 0 and h > 0:
                        return int(w), int(h)
            pos += seg_len

    # WebP (RIFF....WEBP)
    if len(data) >= 30 and data[:4] == b"RIFF" and data[8:12] == b"WEBP":
        chunk_id = data[12:16]
        if chunk_id == b"VP8 " and len(data) >= 30 and data[23:26] == b"\x9d\x01\x2a":
            w, h = struct.unpack("<HH", data[26:30])
            w &= 0x3FFF
            h &= 0x3FFF
            if w > 0 and h > 0:
                return int(w), int(h)
        elif chunk_id == b"VP8L" and len(data) >= 25 and data[20] == 0x2F:
            bits = struct.unpack("<I", data[21:25])[0]
            w = (bits & 0x3FFF) + 1
            h = ((bits >> 14) & 0x3FFF) + 1
            if w > 0 and h > 0:
                return int(w), int(h)
        elif chunk_id == b"VP8X" and len(data) >= 30:
            w = 1 + int.from_bytes(data[24:27], "little")
            h = 1 + int.from_bytes(data[27:30], "little")
            if w > 0 and h > 0:
                return int(w), int(h)

    raise RuntimeError(f"Unsupported or unreadable image dimensions for {path}")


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
    for k in ("prototype", "archetype", "category", "type", "kind", "group", "id", "caseId", "name", "label", "description"):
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


def _normalize_case_record(raw: dict, idx: int, *, is_negative: bool, corpus_dir: Path, hints: dict[str, str]) -> dict | None:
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


def _pick_blank_case(negatives: list[dict], positives: list[dict], preferred_stems: set[str] | None = None) -> dict | None:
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
        fp = path_hint if (path_hint is not None and path_hint.is_file()) else _resolve_page_file(corpus_dir, ref_or_stem, page_hints)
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
# ADB client & UIAutomator helpers (reusing proven smoke-harness primitives)
# ---------------------------------------------------------------------------

def parse_am_start_output(output: str) -> dict:
    status = ""
    launch_state = ""
    total_time_ms = None
    wait_time_ms = None
    for raw_line in (output or "").splitlines():
        line = raw_line.strip()
        if ":" not in line:
            continue
        key, val = line.split(":", 1)
        key, val = key.strip(), val.strip()
        if key == "Status":
            status = val
        elif key == "LaunchState":
            launch_state = val
        elif key == "TotalTime" and val.isdigit():
            total_time_ms = int(val)
        elif key == "WaitTime" and val.isdigit():
            wait_time_ms = int(val)
    return {
        "status": status,
        "launchState": launch_state,
        "coldStartTotalTimeMs": total_time_ms,
        "coldStartWaitTimeMs": wait_time_ms,
    }


class AdbClient:
    def __init__(self, serial: str):
        self.serial = serial

    def cmd(self, *args, timeout=60, check=True):
        return run_cmd(["adb", "-s", self.serial, *args], timeout=timeout, check=check)

    def shell(self, *args, timeout=60, check=True):
        return self.cmd("shell", *args, timeout=timeout, check=check)

    def prop(self, name: str) -> str:
        res = self.shell("getprop", name, check=False)
        return (res.stdout or "").strip()

    def wait_boot_ready(self, timeout_sec: float = 90.0) -> None:
        deadline = time.monotonic() + timeout_sec
        while time.monotonic() < deadline:
            if self.prop("sys.boot_completed") == "1":
                return
            time.sleep(1.0)
        raise RuntimeError(f"Device {self.serial} did not finish booting within {timeout_sec}s")

    def meminfo(self) -> str:
        res = self.shell("cat", "/proc/meminfo", timeout=15, check=True)
        return res.stdout or ""

    def device_info(self) -> dict:
        sdk_raw = self.prop("ro.build.version.sdk")
        try:
            sdk_int = int(sdk_raw)
        except ValueError:
            sdk_int = 0
        wm_out = (self.shell("wm", "size", check=False).stdout or "").strip()
        screen_w, screen_h = 1080, 1920
        matches = re.findall(r"(\d+)x(\d+)", wm_out)
        if matches:
            screen_w, screen_h = int(matches[-1][0]), int(matches[-1][1])
        return {
            "serial": self.serial,
            "sdkInt": sdk_int,
            "androidRelease": self.prop("ro.build.version.release"),
            "abi": self.prop("ro.product.cpu.abi"),
            "abilist": self.prop("ro.product.cpu.abilist"),
            "model": self.prop("ro.product.model"),
            "screenWidth": screen_w,
            "screenHeight": screen_h,
        }

    def prepare_screen(self, screen_w: int, screen_h: int) -> None:
        self.shell("settings", "put", "secure", "accessibility_enabled", "1", check=False)
        self.shell("settings", "put", "global", "window_animation_scale", "0", check=False)
        self.shell("settings", "put", "global", "transition_animation_scale", "0", check=False)
        self.shell("settings", "put", "global", "animator_duration_scale", "0", check=False)
        self.shell("input", "keyevent", "KEYCODE_WAKEUP", check=False)
        self.shell("wm", "dismiss-keyguard", check=False)
        win_dump = self.shell("dumpsys", "window", check=False).stdout or ""
        if "mDreamingLockscreen=true" in win_dump or "isStatusBarKeyguard=true" in win_dump:
            self.swipe(screen_w // 2, int(screen_h * 0.85), screen_w // 2, int(screen_h * 0.25), 250)
            time.sleep(0.5)

    def install_apk(self, apk_path: str, package: str) -> None:
        log(f"Installing APK ({Path(apk_path).name}) onto {self.serial} ...")
        res = self.cmd("install", "-r", "-d", apk_path, timeout=180, check=False)
        combined = f"{res.stdout}\n{res.stderr}"
        if res.returncode == 0 and "Failure" not in combined:
            log("APK installed via 'adb install -r -d'.")
            return
        log(f"Direct install failed, retrying clean uninstall+install: {combined.strip()}")
        self.cmd("uninstall", package, timeout=60, check=False)
        res = self.cmd("install", apk_path, timeout=180, check=False)
        combined = f"{res.stdout}\n{res.stderr}"
        if res.returncode != 0 or "Failure" in combined:
            raise RuntimeError(f"Failed to install APK {apk_path}: {combined.strip()}")
        log("APK installed cleanly after uninstall.")

    def clear_app_data(self, package: str) -> None:
        self.shell("pm", "clear", package, timeout=30, check=False)

    def setup_reverse(self, port: int) -> bool:
        return self.cmd("reverse", f"tcp:{port}", f"tcp:{port}", timeout=15, check=False).returncode == 0

    def remove_reverse(self, port: int) -> None:
        self.cmd("reverse", "--remove", f"tcp:{port}", timeout=10, check=False)

    def clear_logcat(self) -> None:
        self.cmd("logcat", "-c", timeout=15, check=False)

    def dump_logcat(self) -> str:
        return self.cmd("logcat", "-d", "-v", "threadtime", timeout=30, check=False).stdout or ""

    def start_activity(self, component: str) -> dict:
        res = self.shell("am", "start", "-W", "-n", component, timeout=30, check=True)
        out = f"{res.stdout}\n{res.stderr}"
        if "Error:" in out or "Exception" in out:
            raise RuntimeError(f"am start failed for {component}: {out.strip()}")
        return parse_am_start_output(out)

    def tap(self, x: int, y: int) -> None:
        self.shell("input", "tap", str(int(x)), str(int(y)), timeout=15, check=True)

    def swipe(self, x1: int, y1: int, x2: int, y2: int, duration_ms: int) -> None:
        self.shell(
            "input",
            "swipe",
            str(int(x1)),
            str(int(y1)),
            str(int(x2)),
            str(int(y2)),
            str(int(duration_ms)),
            timeout=20,
            check=True,
        )

    def long_press(self, x: int, y: int, duration_ms: int = 650) -> None:
        self.swipe(x, y, x, y, duration_ms)

    def keyevent(self, code: str) -> None:
        self.shell("input", "keyevent", str(code), timeout=15, check=True)

    def input_text(self, text: str) -> None:
        self.shell(f"input text {shlex.quote(text)}", timeout=20, check=True)

    def capture_screenshot(self, local_path: Path) -> None:
        self.shell("rm", "-f", REMOTE_SHOT, check=False)
        self.shell("screencap", "-p", REMOTE_SHOT, timeout=30, check=True)
        try:
            self.cmd("pull", REMOTE_SHOT, str(local_path), timeout=30, check=True)
        finally:
            self.shell("rm", "-f", REMOTE_SHOT, check=False)

    def is_ime_shown(self) -> bool:
        out = self.shell("dumpsys", "input_method", timeout=15, check=False).stdout or ""
        return "mInputShown=true" in out

    def hide_keyboard_if_shown(self) -> None:
        if self.is_ime_shown():
            self.keyevent("KEYCODE_BACK")
            time.sleep(0.5)

    def dump_ui_xml(self, local_xml: Path) -> str:
        last_err = ""
        for _ in range(5):
            self.shell("rm", "-f", REMOTE_UI_XML, check=False)
            res = self.shell("uiautomator", "dump", REMOTE_UI_XML, timeout=25, check=False)
            out_text = res.stdout or ""
            if res.returncode == 0 and ("UI hierchary dumped to:" in out_text or "dumped to:" in out_text):
                pull = self.cmd("pull", REMOTE_UI_XML, str(local_xml), timeout=20, check=False)
                self.shell("rm", "-f", REMOTE_UI_XML, check=False)
                if pull.returncode == 0 and local_xml.is_file() and local_xml.stat().st_size > 20:
                    return local_xml.read_text(encoding="utf-8", errors="replace")
            last_err = f"rc={res.returncode} stdout={out_text.strip()} stderr={(res.stderr or '').strip()}"
            time.sleep(0.6)
        raise RuntimeError(f"uiautomator dump failed after retries: {last_err}")

    def find_pids(self, package: str) -> list[int]:
        for ps_args in (("ps", "-A"), ("ps",)):
            ps_res = self.shell(*ps_args, timeout=15, check=False)
            if ps_res.returncode != 0:
                continue
            lines = (ps_res.stdout or "").splitlines()
            if not lines:
                continue
            pid_col = 1
            header_parts = lines[0].split()
            if "PID" in header_parts:
                pid_col = header_parts.index("PID")
            elif len(lines) == 1:
                continue
            pids = []
            for line in lines[1:]:
                parts = line.split()
                if len(parts) <= pid_col + 1:
                    continue
                proc_name = parts[-1]
                if proc_name != package and not proc_name.startswith(package + ":"):
                    continue
                if parts[pid_col].isdigit():
                    pid = int(parts[pid_col])
                    if pid > 1 and pid not in pids:
                        pids.append(pid)
            if pids:
                return pids
        res = self.shell("pidof", package, timeout=10, check=False)
        if res.returncode == 0:
            pids = [int(tok) for tok in (res.stdout or "").strip().split() if tok.isdigit()]
            if pids and 1 not in pids:
                return pids
        return []

    def resumed_activity(self) -> str:
        for cmd_args in (
            ("dumpsys", "activity", "activities"),
            ("dumpsys", "window", "windows"),
        ):
            out = self.shell(*cmd_args, timeout=15, check=False).stdout or ""
            for pattern in (
                r"topResumedActivity=ActivityRecord\{[^}]*\s([^\s}]+)\s+t\d+\}",
                r"mResumedActivity:\s*ActivityRecord\{[^}]*\s([^\s}]+)\s+t\d+\}",
                r"ResumedActivity:\s*ActivityRecord\{[^}]*\s([^\s}]+)\s+t\d+\}",
                r"mFocusedActivity:\s*ActivityRecord\{[^}]*\s([^\s}]+)\s+t\d+\}",
                r"mCurrentFocus=Window\{[^}]*\s([^\s}]+)\}",
            ):
                m = re.search(pattern, out)
                if m:
                    return m.group(1)
        return ""


def parse_bounds(bounds_str: str):
    m = re.match(r"^\[(\d+),(\d+)\]\[(\d+),(\d+)\]$", bounds_str or "")
    if not m:
        return None
    x1, y1, x2, y2 = int(m.group(1)), int(m.group(2)), int(m.group(3)), int(m.group(4))
    if x2 <= x1 or y2 <= y1:
        return None
    return (x1, y1, x2, y2)


def parse_ui_nodes(xml_text: str) -> list[dict]:
    nodes = []
    try:
        root = ET.fromstring(xml_text)
    except ET.ParseError:
        return nodes
    for elem in root.iter("node"):
        bounds = parse_bounds(elem.attrib.get("bounds", ""))
        if not bounds:
            continue
        x1, y1, x2, y2 = bounds
        nodes.append({
            "text": elem.attrib.get("text", ""),
            "desc": elem.attrib.get("content-desc", ""),
            "cls": elem.attrib.get("class", ""),
            "res_id": elem.attrib.get("resource-id", ""),
            "pkg": elem.attrib.get("package", ""),
            "clickable": elem.attrib.get("clickable") == "true",
            "focusable": elem.attrib.get("focusable") == "true",
            "editable": elem.attrib.get("editable") == "true",
            "password": elem.attrib.get("password") == "true",
            "selected": elem.attrib.get("selected") == "true",
            "checked": elem.attrib.get("checked") == "true",
            "bounds": bounds,
            "cx": (x1 + x2) // 2,
            "cy": (y1 + y2) // 2,
            "w": x2 - x1,
            "h": y2 - y1,
        })
    return nodes


def node_label(node: dict) -> str:
    return f"{node['text']} {node['desc']}".strip()


def find_node_by_text(nodes: list[dict], targets, *, exact=False, clickable_only=False, prefer_bottom=False):
    if isinstance(targets, str):
        targets = [targets]
    matches = []
    for n in nodes:
        if clickable_only and not n["clickable"]:
            continue
        candidates = [n["text"].strip(), n["desc"].strip()]
        hit = False
        for t in targets:
            for c in candidates:
                if not c:
                    continue
                if exact and c == t:
                    hit = True
                elif not exact and t in c:
                    hit = True
                if hit:
                    break
            if hit:
                break
        if hit:
            matches.append(n)
    if not matches:
        return None
    if prefer_bottom:
        matches.sort(key=lambda item: (item["bounds"][1], item["bounds"][0]), reverse=True)
    else:
        matches.sort(key=lambda item: (0 if item["clickable"] else 1, item["w"] * item["h"]))
    return matches[0]


def find_editable_nodes(nodes: list[dict]) -> list[dict]:
    edits = [
        n for n in nodes
        if n["cls"] == "android.widget.EditText" or n["editable"] or n["password"]
    ]
    edits.sort(key=lambda n: (n["bounds"][1], n["bounds"][0], n["w"] * n["h"]))
    deduped = []
    for n in edits:
        if deduped:
            prev = deduped[-1]
            if abs(prev["cy"] - n["cy"]) < 24 and abs(prev["cx"] - n["cx"]) < 40:
                continue
        deduped.append(n)
    return deduped


def detect_reader_viewport_bounds(nodes: list[dict], screen_w: int, screen_h: int) -> tuple[int, int, int, int]:
    """Locate the SubsamplingScaleImageView / pager viewport bounds in UIAutomator XML."""
    min_w = int(screen_w * 0.5)
    min_h = int(screen_h * 0.5)
    ssiv = []
    pagers = []
    for n in nodes:
        if n["w"] < min_w or n["h"] < min_h:
            continue
        cls_low = n["cls"].lower()
        if "subsamplingscaleimageview" in cls_low:
            ssiv.append(n)
        elif "viewpager" in cls_low or "recyclerview" in cls_low:
            pagers.append(n)
    for pool in (ssiv, pagers):
        if pool:
            pool.sort(key=lambda item: item["w"] * item["h"])
            return pool[0]["bounds"]
    return (0, 0, screen_w, screen_h)


def parse_reader_page_indicator(nodes: list[dict], expected_total: int | None = None) -> tuple[int, int] | None:
    """Parse ReaderPageIndicator text `{page} / {total}` (exact semantics from ReaderPageIndicator.kt)."""
    for n in nodes:
        txt = n["text"].strip()
        m = re.match(r"^(\d+)(?:①|②)?\s*/\s*(\d+)$", txt)
        if m:
            cur_p, tot_p = int(m.group(1)), int(m.group(2))
            if expected_total is None or tot_p == expected_total:
                return (cur_p, tot_p)
    return None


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
            raise RuntimeError(f"[{context_label}] Circuit-breaker/hardware degradation UI detected: '{node_label(hit)}'")


def dismiss_system_dialog_if_present(adb: AdbClient, nodes: list[dict]) -> bool:
    for btn_text in ("Wait", "等待", "OK", "确定", "Allow", "允许", "Got it", "知道了", "Close", "关闭"):
        btn_lower = btn_text.lower()
        for n in nodes:
            if n["pkg"] in (
                "android",
                "com.android.systemui",
                "com.google.android.permissioncontroller",
                "com.android.permissioncontroller",
            ):
                if n["text"].strip().lower() == btn_lower and n["clickable"]:
                    log(f"Dismissing system dialog '{n['text'].strip()}' from {n['pkg']}")
                    adb.tap(n["cx"], n["cy"])
                    time.sleep(0.8)
                    return True
    return False


def wait_for_ui_condition(adb: AdbClient, xml_path: Path, predicate, timeout_sec: float, desc: str, poll_sec: float = 0.5):
    deadline = time.monotonic() + timeout_sec
    last_nodes: list[dict] = []
    while time.monotonic() < deadline:
        try:
            xml_text = adb.dump_ui_xml(xml_path)
            nodes = parse_ui_nodes(xml_text)
            last_nodes = nodes
            if dismiss_system_dialog_if_present(adb, nodes):
                continue
            check_ui_for_circuit_breaker(nodes, desc)
            result = predicate(nodes)
            if result:
                return result, nodes
        except RuntimeError:
            raise
        except Exception as err:
            log(f"Transient UI poll error while waiting for {desc}: {err}")
        time.sleep(poll_sec)
    sample_texts = [node_label(n) for n in last_nodes if node_label(n)][:25]
    raise RuntimeError(
        f"Timed out after {timeout_sec:.1f}s waiting for {desc}. Visible UI labels: {sample_texts}"
    )


def enter_text_in_node(adb: AdbClient, node: dict, value: str) -> None:
    adb.tap(node["cx"], node["cy"])
    time.sleep(0.6)
    adb.input_text(value)
    time.sleep(0.4)


def observe_app_pids(
    adb: AdbClient,
    package: str,
    tracked_pids: set[int],
    last_live_pids: set[int],
    step_label: str,
    *,
    allow_restart: bool = False,
    wait_timeout_sec: float = 0.0,
) -> set[int]:
    deadline = time.monotonic() + max(0.0, wait_timeout_sec)
    current_pids: set[int] = set()
    while True:
        raw_pids = adb.find_pids(package) or []
        current_pids = {int(p) for p in raw_pids if int(p) > 0}
        if current_pids or time.monotonic() >= deadline:
            break
        time.sleep(0.25)

    if not current_pids:
        raise RuntimeError(
            f"[{step_label}] App process '{package}' is not running "
            f"(previous live pids={sorted(last_live_pids)}, tracked={sorted(tracked_pids)})"
        )
    if last_live_pids and not allow_restart and current_pids.isdisjoint(last_live_pids):
        tracked_pids.update(current_pids)
        raise RuntimeError(
            f"[{step_label}] App process '{package}' unexpectedly restarted or died "
            f"(previous live pids={sorted(last_live_pids)}, current pids={sorted(current_pids)})"
        )
    tracked_pids.update(current_pids)
    last_live_pids.clear()
    last_live_pids.update(current_pids)
    return set(current_pids)


# ---------------------------------------------------------------------------
# Temporary Go server helpers & settings introspection
# ---------------------------------------------------------------------------

def find_free_port() -> int:
    with socket.socket(socket.AF_INET, socket.SOCK_STREAM) as s:
        s.bind(("0.0.0.0", 0))
        return s.getsockname()[1]


def resolve_network(adb: AdbClient, port: int, explicit_url: str):
    if explicit_url:
        cleaned = explicit_url.strip().rstrip("/")
        if "{port}" in cleaned:
            cleaned = cleaned.replace("{port}", str(port))
        parsed = urlsplit(cleaned)
        if not parsed.scheme or not parsed.hostname:
            raise RuntimeError(f"Invalid --server-url: {explicit_url}")
        if parsed.port is None:
            device_url = f"{parsed.scheme}://{parsed.hostname}:{port}"
            bind_port = port
        else:
            device_url = f"{parsed.scheme}://{parsed.hostname}:{parsed.port}"
            bind_port = parsed.port
        bind_host = "127.0.0.1" if parsed.hostname in ("127.0.0.1", "localhost") else "0.0.0.0"
        return bind_host, bind_port, device_url, "explicit", False

    if adb.setup_reverse(port):
        return "127.0.0.1", port, f"http://127.0.0.1:{port}", "adb_reverse", True
    return "0.0.0.0", port, f"http://10.0.2.2:{port}", "emulator_gateway", False


def http_json(opener, base_url: str, method: str, path: str, body=None, user_id: str = "", timeout: float = 20.0):
    data = json.dumps(body).encode("utf-8") if body is not None else None
    headers = {
        "Origin": base_url,
        "X-FK115-UI": "1",
    }
    if user_id:
        headers["X-FK115-User-Id"] = user_id
    if data is not None:
        headers["Content-Type"] = "application/json"
    req = urllib.request.Request(base_url + path, data=data, headers=headers, method=method)
    try:
        with opener.open(req, timeout=timeout) as resp:
            raw = resp.read().decode("utf-8", errors="replace")
            if resp.status == 204 or not raw.strip():
                return None
            return json.loads(raw)
    except HTTPError as err:
        detail = err.read().decode("utf-8", errors="replace")
        raise RuntimeError(f"HTTP {err.code} on {method} {path}: {detail}") from err


def wait_server_health(base_url: str, server_proc, timeout_sec: float = 25.0) -> None:
    deadline = time.monotonic() + timeout_sec
    last_err = ""
    while time.monotonic() < deadline:
        if server_proc.poll() is not None:
            raise RuntimeError(f"Temporary mangaalpha server exited prematurely with code {server_proc.returncode}")
        try:
            with urllib.request.urlopen(base_url + "/health", timeout=2.0) as resp:
                if resp.status == 200:
                    return
        except Exception as err:
            last_err = str(err)
        time.sleep(0.25)
    raise RuntimeError(f"Server did not become healthy at {base_url}/health: {last_err}")


def seed_server(base_url: str, lib_dir: Path, password: str) -> tuple[dict, object]:
    jar = http.cookiejar.CookieJar()
    opener = urllib.request.build_opener(urllib.request.HTTPCookieProcessor(jar))

    log("Completing initial /admin/api/auth/setup ...")
    http_json(opener, base_url, "POST", "/admin/api/auth/setup", {
        "username": USERNAME,
        "password": password,
    })
    me = http_json(opener, base_url, "GET", "/api/v1/users/me") or {}
    user_id = str(me.get("id") or "")

    log("Creating local corpus library and triggering scan ...")
    lib = http_json(opener, base_url, "POST", "/api/agent/v1/libraries", {
        "name": "Real Bubble Test Library",
        "providerType": "local",
        "rootPath": str(lib_dir),
    }, user_id=user_id)
    lib_id = lib["id"]
    http_json(opener, base_url, "POST", f"/api/agent/v1/libraries/{lib_id}/scan", {}, user_id=user_id)

    deadline = time.monotonic() + 25.0
    series = None
    while time.monotonic() < deadline:
        page = http_json(opener, base_url, "GET", "/api/v1/series?size=10", user_id=user_id)
        if page and page.get("totalElements", 0) >= 1 and page.get("content"):
            series = page["content"][0]
            break
        time.sleep(0.2)
    if not series:
        raise RuntimeError("Corpus library scan did not populate series within timeout")

    series_id = series["id"]
    books_page = http_json(opener, base_url, "GET", f"/api/v1/series/{series_id}/books", user_id=user_id)
    if not books_page or not books_page.get("content"):
        raise RuntimeError(f"No books returned for series {series_id}")
    book = books_page["content"][0]
    pages_count_before_read = (book.get("media") or {}).get("pagesCount", 0)
    if pages_count_before_read != 0:
        raise RuntimeError(
            f"Invariant violation: scan/browse implicitly indexed archive pages (pagesCount={pages_count_before_read})"
        )

    # Lock deterministic Fit-Screen geometry (cropBordersPager=false so raw image (nx, ny) maps 1:1).
    # Deliberately leave bubbleConfig untouched so all bubble mode switches run through real Android UI.
    http_json(
        opener,
        base_url,
        "PATCH",
        "/api/v1/client-settings/user",
        {
            "android.reader.global": {
                "allowUnauthenticated": False,
                "changes": {
                    "cropBordersPager": False,
                    "pageTransitions": False,
                    "showPageNumber": True,
                    "fullscreen": True,
                    "mode": "RIGHT_TO_LEFT",
                    "spreadCombine": "NONE",
                    "scaleType": "FIT_SCREEN",
                },
            }
        },
        user_id=user_id,
    )

    info = {
        "userId": user_id,
        "libraryId": lib_id,
        "seriesId": series_id,
        "seriesTitle": series.get("name") or SERIES_TITLE,
        "bookId": book["id"],
        "bookTitle": book.get("name") or BOOK_TITLE,
    }
    return info, opener


def fetch_effective_bubble_config(opener, base_url: str, series_id: str, user_id: str) -> dict:
    """Read synced Android bubbleConfig from the temporary server to cross-check UI mutations."""
    raw = http_json(opener, base_url, "GET", "/api/v1/client-settings/user/list", user_id=user_id) or {}

    def unpack(key: str) -> dict:
        entry = raw.get(key)
        if not isinstance(entry, dict):
            return {}
        val = entry.get("value")
        if isinstance(val, dict):
            return val
        if isinstance(val, str):
            try:
                parsed = json.loads(val)
                return parsed if isinstance(parsed, dict) else {}
            except Exception:
                return {}
        return {}

    series_cfg = unpack(f"android.reader.series.{series_id}").get("bubbleConfig")
    global_cfg = unpack("android.reader.global").get("bubbleConfig")
    eff = series_cfg if isinstance(series_cfg, dict) else (global_cfg if isinstance(global_cfg, dict) else {})
    return {
        "enabled": bool(eff.get("enabled", False)),
        "triggerMode": str(eff.get("triggerMode", "TAP_WHEN_ENABLED")),
        "displayStyle": str(eff.get("displayStyle", "NATURAL_STICKER")),
    }


def wait_bubble_config(
    opener,
    base_url: str,
    series_id: str,
    user_id: str,
    *,
    enabled: bool | None = None,
    trigger_mode: str | None = None,
    display_style: str | None = None,
    timeout_sec: float = 8.0,
) -> dict:
    deadline = time.monotonic() + timeout_sec
    last = {}
    while time.monotonic() < deadline:
        last = fetch_effective_bubble_config(opener, base_url, series_id, user_id)
        ok = True
        if enabled is not None and last["enabled"] != enabled:
            ok = False
        if trigger_mode is not None and last["triggerMode"] != trigger_mode:
            ok = False
        if display_style is not None and last["displayStyle"] != display_style:
            ok = False
        if ok:
            return last
        time.sleep(0.35)
    raise RuntimeError(
        f"Bubble config did not sync expected state "
        f"(want enabled={enabled}, triggerMode={trigger_mode}, displayStyle={display_style}; got={last})"
    )


# ---------------------------------------------------------------------------
# Pure-Python PNG verification, decoding, and <= 1800x2400 contact sheet
# ---------------------------------------------------------------------------

def _unfilter_scanline(filter_type: int, raw: memoryview, prev: bytearray, bpp: int, stride: int) -> bytearray:
    if filter_type == 0:
        return bytearray(raw)
    cur = bytearray(stride)
    if filter_type == 1:
        cur[:bpp] = raw[:bpp]
        for i in range(bpp, stride):
            cur[i] = (raw[i] + cur[i - bpp]) & 0xFF
    elif filter_type == 2:
        for i in range(stride):
            cur[i] = (raw[i] + prev[i]) & 0xFF
    elif filter_type == 3:
        for i in range(bpp):
            cur[i] = (raw[i] + (prev[i] >> 1)) & 0xFF
        for i in range(bpp, stride):
            cur[i] = (raw[i] + ((cur[i - bpp] + prev[i]) >> 1)) & 0xFF
    elif filter_type == 4:
        for i in range(bpp):
            cur[i] = (raw[i] + prev[i]) & 0xFF
        for i in range(bpp, stride):
            a = cur[i - bpp]
            b = prev[i]
            c = prev[i - bpp]
            p = a + b - c
            pa = p - a if p >= a else a - p
            pb = p - b if p >= b else b - p
            pc = p - c if p >= c else c - p
            if pa <= pb and pa <= pc:
                pr = a
            elif pb <= pc:
                pr = b
            else:
                pr = c
            cur[i] = (raw[i] + pr) & 0xFF
    else:
        raise RuntimeError(f"Unsupported PNG filter type: {filter_type}")
    return cur


def _decode_png_struct(path: Path, label: str):
    if not path.is_file():
        raise RuntimeError(f"[{label}] Screenshot file missing: {path}")
    data = path.read_bytes()
    if len(data) < 64 or data[:8] != b"\x89PNG\r\n\x1a\n":
        raise RuntimeError(f"[{label}] Invalid PNG header/size ({len(data)} bytes): {path}")

    pos = 8
    width = height = bit_depth = color_type = interlace = None
    palette = None
    idat_parts = []
    saw_iend = False
    while pos + 12 <= len(data):
        length = struct.unpack(">I", data[pos : pos + 4])[0]
        ctype = data[pos + 4 : pos + 8]
        chunk_start = pos + 8
        chunk_end = chunk_start + length
        if chunk_end + 4 > len(data):
            raise RuntimeError(f"[{label}] Truncated PNG chunk {ctype!r} in {path}")
        payload = data[chunk_start:chunk_end]
        expected_crc = struct.unpack(">I", data[chunk_end : chunk_end + 4])[0]
        actual_crc = zlib.crc32(ctype + payload) & 0xFFFFFFFF
        if actual_crc != expected_crc:
            raise RuntimeError(f"[{label}] PNG CRC mismatch in chunk {ctype!r} of {path}")
        pos = chunk_end + 4
        if ctype == b"IHDR":
            width, height, bit_depth, color_type, comp, filt, interlace = struct.unpack(">IIBBBBB", payload)
            if comp != 0 or filt != 0:
                raise RuntimeError(f"[{label}] Invalid IHDR compression/filter")
        elif ctype == b"PLTE":
            palette = payload
        elif ctype == b"IDAT":
            idat_parts.append(payload)
        elif ctype == b"IEND":
            saw_iend = True
            break

    if width is None or not idat_parts or not saw_iend:
        raise RuntimeError(f"[{label}] Incomplete PNG structure in {path}")
    if bit_depth != 8 or interlace != 0:
        raise RuntimeError(f"[{label}] Unsupported PNG bit_depth={bit_depth} interlace={interlace}")
    channels = {0: 1, 2: 3, 3: 1, 4: 2, 6: 4}
    if color_type not in channels:
        raise RuntimeError(f"[{label}] Unsupported PNG color_type={color_type}")
    bpp = channels[color_type]
    raw_pixels = zlib.decompress(b"".join(idat_parts))
    stride = width * bpp
    if len(raw_pixels) != height * (1 + stride):
        raise RuntimeError(f"[{label}] PNG IDAT size mismatch")
    return width, height, color_type, bpp, palette, raw_pixels, len(data)


def verify_png_screenshot(path: Path, label: str) -> dict:
    width, height, color_type, bpp, palette, raw_pixels, file_bytes = _decode_png_struct(path, label)
    if width <= 200 or height <= 200:
        raise RuntimeError(f"[{label}] Screenshot too small: {width}x{height}")

    raw_mv = memoryview(raw_pixels)
    stride = width * bpp
    prev = bytearray(stride)
    step_x = max(1, width // 180)
    step_y = max(1, height // 320)
    y_lo = int(height * 0.12)
    y_hi = int(height * 0.90)

    luma_hist = [0] * 256
    rgb_buckets: dict[tuple[int, int, int], int] = {}
    c_hist = [0] * 256
    c_buckets: dict[tuple[int, int, int], int] = {}
    total_samples = 0
    c_samples = 0

    for y in range(height):
        row_off = y * (1 + stride)
        cur = _unfilter_scanline(raw_pixels[row_off], raw_mv[row_off + 1 : row_off + 1 + stride], prev, bpp, stride)
        prev = cur
        if y % step_y != 0:
            continue
        in_c = y_lo <= y < y_hi
        for x in range(0, width, step_x):
            off = x * bpp
            if color_type in (2, 6):
                r, g, b = cur[off], cur[off + 1], cur[off + 2]
            elif color_type in (0, 4):
                r = g = b = cur[off]
            else:
                pidx = cur[off] * 3
                if palette is not None and pidx + 3 <= len(palette):
                    r, g, b = palette[pidx], palette[pidx + 1], palette[pidx + 2]
                else:
                    r = g = b = cur[off]
            luma = (77 * r + 150 * g + 29 * b) >> 8
            bucket = (r >> 5, g >> 5, b >> 5)
            luma_hist[luma] += 1
            rgb_buckets[bucket] = rgb_buckets.get(bucket, 0) + 1
            total_samples += 1
            if in_c:
                c_hist[luma] += 1
                c_buckets[bucket] = c_buckets.get(bucket, 0) + 1
                c_samples += 1

    def summarize(hist, buckets, count):
        if count <= 0:
            return {"lumaSpan": 0, "nonDominantRatio": 0.0, "distinctBuckets": 0}
        l_min = next(i for i, c in enumerate(hist) if c > 0)
        l_max = next(i for i in range(255, -1, -1) if hist[i] > 0)
        max_b = max(buckets.values())
        sig = max(2, int(count * 0.001))
        return {
            "lumaSpan": l_max - l_min,
            "nonDominantRatio": round(1.0 - max_b / count, 4),
            "distinctBuckets": sum(1 for c in buckets.values() if c >= sig),
        }

    full_stats = summarize(luma_hist, rgb_buckets, total_samples)
    c_stats = summarize(c_hist, c_buckets, c_samples)
    if full_stats["lumaSpan"] < 24 or full_stats["distinctBuckets"] < 2 or full_stats["nonDominantRatio"] < 0.003:
        raise RuntimeError(f"[{label}] Screenshot appears blank/solid: {full_stats} ({path})")
    if c_stats["lumaSpan"] < 24 or c_stats["distinctBuckets"] < 2 or c_stats["nonDominantRatio"] < 0.002:
        raise RuntimeError(f"[{label}] Main content region appears blank/solid: {c_stats} ({path})")
    return {
        "file": path.name,
        "path": str(path),
        "fileBytes": file_bytes,
        "width": width,
        "height": height,
        **full_stats,
        "contentLumaSpan": c_stats["lumaSpan"],
    }


def _encode_png_rgb(width: int, height: int, rgb: bytearray) -> bytes:
    def chunk(kind: bytes, payload: bytes) -> bytes:
        return struct.pack(">I", len(payload)) + kind + payload + struct.pack(">I", zlib.crc32(kind + payload) & 0xFFFFFFFF)

    stride = width * 3
    raw = bytearray(height * (1 + stride))
    mv_src = memoryview(rgb)
    for y in range(height):
        dst_off = y * (1 + stride)
        raw[dst_off] = 0
        raw[dst_off + 1 : dst_off + 1 + stride] = mv_src[y * stride : (y + 1) * stride]
    ihdr = struct.pack(">IIBBBBB", width, height, 8, 2, 0, 0, 0)
    return b"\x89PNG\r\n\x1a\n" + chunk(b"IHDR", ihdr) + chunk(b"IDAT", zlib.compress(bytes(raw), level=6)) + chunk(b"IEND", b"")


def _load_and_scale_png_rgb_pure_python(path: Path, target_w: int, target_h: int) -> bytearray:
    width, height, color_type, bpp, palette, raw_pixels, _ = _decode_png_struct(path, path.name)
    raw_mv = memoryview(raw_pixels)
    stride = width * bpp
    prev = bytearray(stride)

    y_map = [min(height - 1, (dy * height) // target_h) for dy in range(target_h)]
    x_map = [min(width - 1, (dx * width) // target_w) for dx in range(target_w)]
    needed_rows: dict[int, list[int]] = {}
    for dy, sy in enumerate(y_map):
        needed_rows.setdefault(sy, []).append(dy)
    max_needed_y = max(needed_rows.keys()) if needed_rows else -1

    out = bytearray(target_w * target_h * 3)
    for sy in range(max_needed_y + 1):
        row_off = sy * (1 + stride)
        cur = _unfilter_scanline(raw_pixels[row_off], raw_mv[row_off + 1 : row_off + 1 + stride], prev, bpp, stride)
        prev = cur
        dst_rows = needed_rows.get(sy)
        if not dst_rows:
            continue
        row_rgb = bytearray(target_w * 3)
        if color_type in (2, 6):
            for dx, sx in enumerate(x_map):
                soff = sx * bpp
                doff = dx * 3
                row_rgb[doff] = cur[soff]
                row_rgb[doff + 1] = cur[soff + 1]
                row_rgb[doff + 2] = cur[soff + 2]
        elif color_type in (0, 4):
            for dx, sx in enumerate(x_map):
                v = cur[sx * bpp]
                doff = dx * 3
                row_rgb[doff] = v
                row_rgb[doff + 1] = v
                row_rgb[doff + 2] = v
        else:
            for dx, sx in enumerate(x_map):
                pidx = cur[sx] * 3
                doff = dx * 3
                if palette is not None and pidx + 3 <= len(palette):
                    row_rgb[doff] = palette[pidx]
                    row_rgb[doff + 1] = palette[pidx + 1]
                    row_rgb[doff + 2] = palette[pidx + 2]
                else:
                    v = cur[sx]
                    row_rgb[doff] = row_rgb[doff + 1] = row_rgb[doff + 2] = v
        row_bytes = bytes(row_rgb)
        for dy in dst_rows:
            off = dy * target_w * 3
            out[off : off + target_w * 3] = row_bytes
    return out


def _load_and_scale_png_rgb(path: Path, target_w: int, target_h: int, *, force_pure_python: bool = False) -> bytearray:
    if not force_pure_python:
        try:
            from PIL import Image  # type: ignore

            with Image.open(path) as im:
                rgb_im = im.convert("RGB").resize((target_w, target_h), Image.Resampling.LANCZOS)
                return bytearray(rgb_im.tobytes())
        except Exception:
            pass
    return _load_and_scale_png_rgb_pure_python(path, target_w, target_h)


# Compact 5x7 ASCII bitmap font (rows as 5-bit integers, MSB on left).
_FONT_5X7: dict[str, tuple[int, ...]] = {
    " ": (0, 0, 0, 0, 0, 0, 0),
    "!": (4, 4, 4, 4, 4, 0, 4),
    "%": (25, 25, 2, 4, 8, 19, 19),
    "(": (2, 4, 8, 8, 8, 4, 2),
    ")": (8, 4, 2, 2, 2, 4, 8),
    "+": (0, 4, 4, 31, 4, 4, 0),
    "-": (0, 0, 0, 31, 0, 0, 0),
    ".": (0, 0, 0, 0, 0, 12, 12),
    "/": (1, 1, 2, 4, 8, 16, 16),
    ":": (0, 12, 12, 0, 12, 12, 0),
    "=": (0, 0, 31, 0, 31, 0, 0),
    "[": (14, 8, 8, 8, 8, 8, 14),
    "]": (14, 2, 2, 2, 2, 2, 14),
    "_": (0, 0, 0, 0, 0, 0, 31),
    "|": (4, 4, 4, 4, 4, 4, 4),
    "0": (14, 17, 19, 21, 25, 17, 14),
    "1": (4, 12, 4, 4, 4, 4, 14),
    "2": (14, 17, 1, 2, 4, 8, 31),
    "3": (30, 1, 1, 14, 1, 1, 30),
    "4": (2, 6, 10, 18, 31, 2, 2),
    "5": (31, 16, 30, 1, 1, 17, 14),
    "6": (14, 16, 30, 17, 17, 17, 14),
    "7": (31, 1, 2, 4, 8, 8, 8),
    "8": (14, 17, 17, 14, 17, 17, 14),
    "9": (14, 17, 17, 15, 1, 1, 14),
    "A": (14, 17, 17, 31, 17, 17, 17),
    "B": (30, 17, 17, 30, 17, 17, 30),
    "C": (14, 17, 16, 16, 16, 17, 14),
    "D": (28, 18, 17, 17, 17, 18, 28),
    "E": (31, 16, 16, 30, 16, 16, 31),
    "F": (31, 16, 16, 30, 16, 16, 16),
    "G": (14, 17, 16, 23, 17, 17, 15),
    "H": (17, 17, 17, 31, 17, 17, 17),
    "I": (14, 4, 4, 4, 4, 4, 14),
    "J": (7, 2, 2, 2, 18, 18, 12),
    "K": (17, 18, 20, 24, 20, 18, 17),
    "L": (16, 16, 16, 16, 16, 16, 31),
    "M": (17, 27, 21, 21, 17, 17, 17),
    "N": (17, 25, 21, 19, 17, 17, 17),
    "O": (14, 17, 17, 17, 17, 17, 14),
    "P": (30, 17, 17, 30, 16, 16, 16),
    "Q": (14, 17, 17, 17, 21, 18, 13),
    "R": (30, 17, 17, 30, 20, 18, 17),
    "S": (15, 16, 16, 14, 1, 1, 30),
    "T": (31, 4, 4, 4, 4, 4, 4),
    "U": (17, 17, 17, 17, 17, 17, 14),
    "V": (17, 17, 17, 17, 17, 10, 4),
    "W": (17, 17, 17, 21, 21, 27, 17),
    "X": (17, 17, 10, 4, 10, 17, 17),
    "Y": (17, 17, 10, 4, 4, 4, 4),
    "Z": (31, 1, 2, 4, 8, 16, 31),
}


def _fill_rect_rgb(canvas: bytearray, cw: int, ch: int, x: int, y: int, w: int, h: int, color: tuple[int, int, int]) -> None:
    x0 = max(0, x)
    y0 = max(0, y)
    x1 = min(cw, x + w)
    y1 = min(ch, y + h)
    if x1 <= x0 or y1 <= y0:
        return
    row_patch = bytes(color) * (x1 - x0)
    for ry in range(y0, y1):
        off = (ry * cw + x0) * 3
        canvas[off : off + len(row_patch)] = row_patch


def _draw_text_5x7(
    canvas: bytearray,
    cw: int,
    ch: int,
    x: int,
    y: int,
    text: str,
    color: tuple[int, int, int],
    *,
    scale: int = 2,
    max_x: int | None = None,
) -> None:
    cursor_x = x
    limit_x = cw if max_x is None else min(cw, max_x)
    step_x = 6 * scale
    for ch_raw in text.upper():
        glyph = _FONT_5X7.get(ch_raw, _FONT_5X7["-"])
        if cursor_x + 5 * scale > limit_x:
            break
        for gy, row_bits in enumerate(glyph):
            for gx in range(5):
                if row_bits & (1 << (4 - gx)):
                    _fill_rect_rgb(
                        canvas,
                        cw,
                        ch,
                        cursor_x + gx * scale,
                        y + gy * scale,
                        scale,
                        scale,
                        color,
                    )
        cursor_x += step_x


def resolve_git_short_commit(repo_root: Path, explicit_sha: str | None = None) -> str:
    if explicit_sha and explicit_sha.strip():
        return explicit_sha.strip()
    env_sha = (os.environ.get("MA_GIT_COMMIT_SHA") or "").strip()
    if env_sha:
        return env_sha
    try:
        out = subprocess.check_output(
            ["git", "-C", str(repo_root), "rev-parse", "--short", "HEAD"],
            stderr=subprocess.DEVNULL,
            timeout=5,
        )
        return out.decode("utf-8", errors="replace").strip() or "unknown"
    except Exception:
        return "unknown"


def build_contact_sheet(
    tiles: list[dict],
    out_path: Path,
    *,
    max_width: int = MAX_SHEET_WIDTH,
    max_height: int = MAX_SHEET_HEIGHT,
    force_pure_python: bool = False,
    commit_sha: str = "unknown",
) -> dict:
    """Stitch screenshots into a labeled contact sheet strictly <= max_width x max_height."""
    valid_tiles = [t for t in tiles if t.get("path") and Path(t["path"]).is_file()]
    if not valid_tiles:
        raise RuntimeError("No valid screenshot tiles provided for contact sheet")

    n = len(valid_tiles)
    if n <= 1:
        cols = 1
    elif n <= 4:
        cols = 2
    elif n <= 9:
        cols = 3
    elif n <= 16:
        cols = 4
    else:
        cols = math.ceil(math.sqrt(n))
    rows = math.ceil(n / cols)

    banner_h = 40
    outer_pad = 16
    tile_gap = 12
    header_h = 34
    border_px = 2

    ref_w, ref_h = read_image_dimensions(Path(valid_tiles[0]["path"]))
    max_tile_w = (max_width - 2 * outer_pad - (cols - 1) * tile_gap) // cols
    max_tile_h = (max_height - banner_h - 2 * outer_pad - (rows - 1) * tile_gap) // rows
    max_img_w = max(48, max_tile_w - 2 * border_px)
    max_img_h = max(48, max_tile_h - header_h - 2 * border_px)

    scale = min(max_img_w / float(ref_w), max_img_h / float(ref_h), 1.0)
    tile_img_w = max(48, int(ref_w * scale))
    tile_img_h = max(48, int(ref_h * scale))
    tile_w = tile_img_w + 2 * border_px
    tile_h = tile_img_h + header_h + 2 * border_px

    sheet_w = 2 * outer_pad + cols * tile_w + (cols - 1) * tile_gap
    sheet_h = banner_h + 2 * outer_pad + rows * tile_h + (rows - 1) * tile_gap
    if sheet_w > max_width or sheet_h > max_height:
        raise RuntimeError(f"Computed contact sheet {sheet_w}x{sheet_h} exceeds {max_width}x{max_height}")

    bg_color = (24, 26, 30)
    canvas = bytearray(bytes(bg_color) * (sheet_w * sheet_h))

    # High-contrast top banner displaying commit SHA & pass summary.
    banner_bg = (16, 22, 30)
    banner_border = (56, 68, 84)
    _fill_rect_rgb(canvas, sheet_w, sheet_h, 0, 0, sheet_w, banner_h, banner_bg)
    _fill_rect_rgb(canvas, sheet_w, sheet_h, 0, banner_h - 2, sheet_w, 2, banner_border)
    pass_count = sum(1 for t in valid_tiles if str(t.get("status", "pass")).lower() == "pass")
    safe_sha = re.sub(r"[^A-Za-z0-9._+-]", "", (commit_sha or "").strip()) or "unknown"
    banner_text = f"ANDROID REAL-MANGA BUBBLE SHEET | COMMIT={safe_sha} | {pass_count}/{n} PASS"
    banner_scale = 2 if (len(banner_text) * 12 + 2 * outer_pad <= sheet_w) else 1
    banner_text_y = max(2, (banner_h - 2 - 7 * banner_scale) // 2)
    _draw_text_5x7(
        canvas,
        sheet_w,
        sheet_h,
        outer_pad,
        banner_text_y,
        banner_text,
        (245, 248, 252),
        scale=banner_scale,
        max_x=sheet_w - outer_pad,
    )

    for idx, tile in enumerate(valid_tiles):
        r = idx // cols
        c = idx % cols
        tx = outer_pad + c * (tile_w + tile_gap)
        ty = banner_h + outer_pad + r * (tile_h + tile_gap)

        status = str(tile.get("status", "pass")).lower()
        if status == "pass":
            hdr_color = (30, 126, 62)
            tag = "PASS"
        elif status == "fail":
            hdr_color = (188, 42, 42)
            tag = "FAIL"
        else:
            hdr_color = (156, 106, 20)
            tag = "INFO"

        _fill_rect_rgb(canvas, sheet_w, sheet_h, tx, ty, tile_w, tile_h, hdr_color)
        _fill_rect_rgb(canvas, sheet_w, sheet_h, tx + border_px, ty + border_px, tile_img_w, header_h, hdr_color)
        label_ascii = re.sub(r"[^A-Za-z0-9 \[\]()_.:/+=-]", " ", str(tile.get("label", f"TILE-{idx + 1}")))
        title_str = f"[{tag}] {label_ascii}".strip()
        text_scale = 2 if tile_img_w >= 280 else 1
        text_y = ty + border_px + max(2, (header_h - 7 * text_scale) // 2)
        _draw_text_5x7(
            canvas,
            sheet_w,
            sheet_h,
            tx + border_px + 6,
            text_y,
            title_str,
            (255, 255, 255),
            scale=text_scale,
            max_x=tx + border_px + tile_img_w - 4,
        )

        img_rgb = _load_and_scale_png_rgb(
            Path(tile["path"]),
            tile_img_w,
            tile_img_h,
            force_pure_python=force_pure_python,
        )
        img_y0 = ty + border_px + header_h
        img_x0 = tx + border_px
        row_bytes = tile_img_w * 3
        mv_img = memoryview(img_rgb)
        for dy in range(tile_img_h):
            dst_off = ((img_y0 + dy) * sheet_w + img_x0) * 3
            canvas[dst_off : dst_off + row_bytes] = mv_img[dy * row_bytes : (dy + 1) * row_bytes]

    out_path.parent.mkdir(parents=True, exist_ok=True)
    out_path.write_bytes(_encode_png_rgb(sheet_w, sheet_h, canvas))
    return {
        "path": str(out_path),
        "file": out_path.name,
        "width": sheet_w,
        "height": sheet_h,
        "bannerHeight": banner_h,
        "commit": safe_sha,
        "cols": cols,
        "rows": rows,
        "tileCount": n,
        "tileImageWidth": tile_img_w,
        "tileImageHeight": tile_img_h,
    }


# ---------------------------------------------------------------------------
# Fail-closed PID-attributed logcat analyzer (extended for OOM & circuit-breaker)
# ---------------------------------------------------------------------------

_THREADTIME_LINE_RE = re.compile(
    r"^\d{2}-\d{2}\s+\d{2}:\d{2}:\d{2}\.\d+\s+(\d+)\s+\d+\s+[VDIWEFA]\s+([^:\r\n]+?)\s*:\s*(.*)$"
)
_TOMBSTONE_PID_RE = re.compile(r"\bpid\s*:\s*(\d+)\s*,\s*tid\s*:\s*\d+", re.IGNORECASE)
_EXPLICIT_PID_RE = re.compile(r"\b(?:PID|pid)\s*:\s*(\d+)\b")
_LIBC_INLINE_PID_RE = re.compile(r",\s*pid\s+(\d+)\b", re.IGNORECASE)


def _parse_threadtime_line(line: str) -> tuple[int | None, str, str]:
    m = _THREADTIME_LINE_RE.match(line)
    if not m:
        return None, "", line
    return int(m.group(1)), m.group(2).strip(), m.group(3)


def _is_dumper_tag(tag: str) -> bool:
    lower = tag.strip().lower()
    return lower == "debug" or lower.startswith("tombstone") or lower.startswith("crash_dump")


def _extract_explicit_pid(text: str) -> int | None:
    for pat in (_TOMBSTONE_PID_RE, _EXPLICIT_PID_RE, _LIBC_INLINE_PID_RE):
        m = pat.search(text)
        if m:
            return int(m.group(1))
    return None


def _app_symbol_keywords(package: str) -> tuple[str, ...]:
    kws = ["io.github.xjogger", "fakekomga115", "libmangaresample", "libgojni"]
    if package and package.lower() not in kws:
        kws.insert(0, package.lower())
    return tuple(kws)


def _is_uiautomator_cli_teardown_fatal(lines: list[str], idx: int, package: str) -> bool:
    line = lines[idx]
    if "FATAL EXCEPTION: UiAutomation" not in line:
        return False
    m_pid = re.match(r"^\d{2}-\d{2}\s+\d{2}:\d{2}:\d{2}\.\d+\s+(\d+)\s+\d+\s+", line)
    pid = m_pid.group(1) if m_pid else None
    window = []
    for follow in lines[idx + 1 : idx + 40]:
        if pid is not None:
            m_fpid = re.match(r"^\d{2}-\d{2}\s+\d{2}:\d{2}:\d{2}\.\d+\s+(\d+)\s+\d+\s+", follow)
            if m_fpid and m_fpid.group(1) != pid:
                continue
        window.append(follow)
        if len(window) >= 16:
            break
    joined = "\n".join(window)
    if package in joined or "io.github.xjogger" in joined:
        return False
    for follow in window:
        m_proc = re.search(r"Process:\s*([^,\r\n]*)", follow)
        if m_proc:
            return m_proc.group(1).strip() in ("", "null", "(null)", "com.android.commands.uiautomator")
    return "android.app.UiAutomation" in joined or "com.android.commands.uiautomator" in joined or "android.accessibilityservice." in joined


def _classify_external_crash(
    lines: list[str],
    idx: int,
    app_pid_set: set[int],
    app_keywords: tuple[str, ...],
) -> tuple[bool, int | None]:
    if not app_pid_set:
        return False, None
    header_pid, tag, msg = _parse_threadtime_line(lines[idx])
    dumper = _is_dumper_tag(tag)
    if header_pid is not None and header_pid in app_pid_set:
        return False, header_pid

    crash_pid: int | None = None
    extra_pids: set[int] = set()
    tombstone_header_lines: list[str] = []

    if dumper:
        preferred_pid: int | None = None
        fallback_pid: int | None = _extract_explicit_pid(msg)
        m_tomb = _TOMBSTONE_PID_RE.search(msg)
        if m_tomb:
            preferred_pid = int(m_tomb.group(1))
        if fallback_pid is not None:
            extra_pids.add(fallback_pid)
        for j in range(idx - 1, max(0, idx - 35) - 1, -1):
            lp, _ltag, lmsg = _parse_threadtime_line(lines[j])
            if header_pid is not None:
                if lp is not None and lp != header_pid:
                    continue
            elif lp is not None:
                continue
            tombstone_header_lines.append(lines[j])
            mt = _TOMBSTONE_PID_RE.search(lmsg)
            if mt:
                p = int(mt.group(1))
                extra_pids.add(p)
                if preferred_pid is None:
                    preferred_pid = p
            else:
                found = _extract_explicit_pid(lmsg)
                if found is not None:
                    extra_pids.add(found)
                    if fallback_pid is None:
                        fallback_pid = found
            if "*** *** ***" in lmsg:
                break
        crash_pid = preferred_pid if preferred_pid is not None else fallback_pid
    else:
        explicit_pid = _extract_explicit_pid(msg)
        if explicit_pid is None:
            for j in range(idx + 1, min(len(lines), idx + 6)):
                lp, _ltag, lmsg = _parse_threadtime_line(lines[j])
                if header_pid is not None and lp is not None and lp != header_pid:
                    continue
                found = _extract_explicit_pid(lmsg)
                if found is not None:
                    explicit_pid = found
                    break
        if header_pid is not None:
            extra_pids.add(header_pid)
        if explicit_pid is not None:
            extra_pids.add(explicit_pid)
        crash_pid = explicit_pid if explicit_pid is not None else header_pid

    if crash_pid is None:
        return False, None
    if crash_pid in app_pid_set or (extra_pids & app_pid_set):
        return False, crash_pid

    win_start = max(0, idx - 5)
    win_end = min(len(lines), idx + 30)
    crash_pid_ref_re = re.compile(rf"\bpid(?:\s*[:=]\s*|\s+){crash_pid}\b", re.IGNORECASE)
    window_lines: list[str] = list(tombstone_header_lines)
    for j in range(win_start, win_end):
        raw = lines[j]
        if j == idx:
            window_lines.append(raw)
            continue
        lp, ltag, lmsg = _parse_threadtime_line(raw)
        if (
            lp is None
            or (header_pid is not None and lp == header_pid)
            or lp == crash_pid
            or _is_dumper_tag(ltag)
            or crash_pid_ref_re.search(lmsg) is not None
        ):
            window_lines.append(raw)
    if any(kw in "\n".join(window_lines).lower() for kw in app_keywords):
        return False, crash_pid
    return True, crash_pid


def analyze_logcat(
    logcat_text: str,
    package: str,
    tail_path: Path,
    app_pids: set[int] | list[int] | None = None,
) -> dict:
    lines = logcat_text.splitlines()
    tail_lines = lines[-4000:] if len(lines) > 4000 else lines
    tail_path.write_text("\n".join(tail_lines) + ("\n" if tail_lines else ""), encoding="utf-8")

    anr_re = re.compile(r"ANR in\s+" + re.escape(package) + r"(?:\b|\s|$)")
    checks: dict[str, list[str]] = {
        "fatalExceptions": [],
        "unsatisfiedLinkErrors": [],
        "fatalSignalCount": [],
        "sigsegvCount": [],
        "backtraceCount": [],
        "anrCount": [],
        "oomCount": [],
        "circuitBreakerCount": [],
    }
    ignored_external_fatals = 0
    app_pid_set = {int(p) for p in app_pids if int(p) > 0} if app_pids is not None else None
    app_keywords = _app_symbol_keywords(package)
    last_ignored_by_key: dict[tuple[int | None, str], int] = {}

    for idx, ln in enumerate(lines):
        if anr_re.search(ln):
            checks["anrCount"].append(ln)
        if any(marker in ln for marker in CIRCUIT_BREAKER_MESSAGES):
            checks["circuitBreakerCount"].append(ln)

        matched = []
        if "FATAL EXCEPTION" in ln:
            matched.append("fatalExceptions")
        if "UnsatisfiedLinkError" in ln:
            matched.append("unsatisfiedLinkErrors")
        if "Fatal signal" in ln:
            matched.append("fatalSignalCount")
        if "SIGSEGV" in ln:
            matched.append("sigsegvCount")
        if "backtrace:" in ln:
            matched.append("backtraceCount")
        if "OutOfMemoryError" in ln:
            matched.append("oomCount")
        if not matched:
            continue

        if app_pid_set is None:
            for cat in matched:
                if cat == "fatalExceptions" and _is_uiautomator_cli_teardown_fatal(lines, idx, package):
                    ignored_external_fatals += 1
                else:
                    checks[cat].append(ln)
            continue

        is_external, crash_pid = _classify_external_crash(lines, idx, app_pid_set, app_keywords)
        if not is_external:
            for cat in matched:
                checks[cat].append(ln)
            continue

        event_key = (crash_pid, "java" if ("fatalExceptions" in matched or "oomCount" in matched) else "native")
        prev_idx = last_ignored_by_key.get(event_key)
        if prev_idx is None or idx - prev_idx > 60:
            ignored_external_fatals += 1
        last_ignored_by_key[event_key] = idx

    failures = {k: v[:10] for k, v in checks.items() if v}
    if failures:
        excerpt = "\n".join(f"  {k} ({len(checks[k])}):\n    " + "\n    ".join(v) for k, v in failures.items())
        raise RuntimeError(f"Crash / OOM / degradation indicators detected in logcat:\n{excerpt}")

    return {
        "totalLines": len(lines),
        "fatalExceptions": 0,
        "unsatisfiedLinkErrors": 0,
        "fatalSignalCount": 0,
        "sigsegvCount": 0,
        "backtraceCount": 0,
        "anrCount": 0,
        "oomCount": 0,
        "circuitBreakerCount": 0,
        "ignoredExternalProcessFatals": ignored_external_fatals,
        "tailFile": str(tail_path),
    }


# ---------------------------------------------------------------------------
# Reader navigation & dual-trigger verification driver
# ---------------------------------------------------------------------------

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
        nodes = parse_ui_nodes(self.adb.dump_ui_xml(self.xml_path))
        check_ui_for_circuit_breaker(nodes, "ui_dump")
        return nodes

    def capture_tile(self, filename: str, label: str, status: str = "pass") -> dict:
        shot_path = self.out_dir / filename
        self.adb.capture_screenshot(shot_path)
        stats = verify_png_screenshot(shot_path, filename)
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
        wait_for_ui_condition(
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
        log(f"[nav/calibrate] after {key}: page={p} trans={trans} labels={[node_label(n) for n in nodes if node_label(n)][:8]}")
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
            _, nodes = wait_for_ui_condition(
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
            _, nodes = wait_for_ui_condition(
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
        tab_general, _ = wait_for_ui_condition(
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
        wait_for_ui_condition(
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
        wait_for_ui_condition(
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

        _, nodes = wait_for_ui_condition(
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

        (kind, payload), _ = wait_for_ui_condition(
            self.adb, self.xml_path, login_or_bypass, timeout_sec=50.0, desc="WebView SPA login form"
        )
        self.check_pids("standard:after_connect")
        if kind == "bypass":
            self.adb.tap(payload["cx"], payload["cy"])
            (kind, payload), _ = wait_for_ui_condition(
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

        series_node, _ = wait_for_ui_condition(
            self.adb,
            self.xml_path,
            lambda ns: find_node_by_text(ns, SERIES_TITLE),
            timeout_sec=50.0,
            desc=f"Bookshelf showing '{SERIES_TITLE}'",
        )
        self.check_pids("standard:bookshelf")
        self.adb.tap(series_node["cx"], series_node["cy"])

        read_btn, _ = wait_for_ui_condition(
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

        _, reader_nodes = wait_for_ui_condition(
            self.adb,
            self.xml_path,
            lambda ns: (
                (p := parse_reader_page_indicator(ns, self.total_pages)) is not None and p[0] == 1
            ),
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

        book_after = http_json(
            self.opener,
            self.host_server_url,
            "GET",
            f"/api/v1/books/{self.fixture['bookId']}",
            user_id=self.fixture["userId"],
        ) or {}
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

            wait_for_ui_condition(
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
        log(f"[Mode A/blank_lp] Navigating to p{bp} ({blank['pageName']}), long-pressing blank '{blank['id']}' at ({bx}, {by}) ...")
        self.navigate_to_page(bp)
        self.adb.long_press(bx, by, 650)
        time.sleep(0.4)
        _, menu_nodes = wait_for_ui_condition(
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
        wait_for_ui_condition(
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
        _, chrome_nodes = wait_for_ui_condition(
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
            _, turned_nodes = wait_for_ui_condition(
                self.adb,
                self.xml_path,
                lambda ns: (
                    (p := parse_reader_page_indicator(ns, self.total_pages)) is not None and p[0] == expected_after
                ),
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
        # Record per-prototype failures cleanly so all remaining prototypes + classic_card + B4 blank_woods still run.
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

                wait_for_ui_condition(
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

        wait_for_ui_condition(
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
        wait_for_ui_condition(
            self.adb,
            self.xml_path,
            lambda ns: find_page_actions_sheet(ns, expected_page=cp2) is not None
            and find_node_by_text(ns, UI_CLASSIC_CLOSE_DESC, exact=True) is None,
            timeout_sec=6.0,
            desc="classic card '页面菜单' opening ReaderPageActionsSheet",
            poll_sec=0.3,
        )
        self.adb.keyevent("KEYCODE_BACK")
        wait_for_ui_condition(
            self.adb,
            self.xml_path,
            lambda ns: find_page_actions_sheet(ns) is None,
            timeout_sec=6.0,
            desc="ReaderPageActionsSheet dismissed after classic card menu entry",
            poll_sec=0.3,
        )

        # Switch back to default '原位气泡贴纸' before Step B4 (1:1 repro of 01:31.0 in default style).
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

        _, blank_nodes = wait_for_ui_condition(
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
        wait_for_ui_condition(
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


# ---------------------------------------------------------------------------
# Embedded offline self-tests (--self-test)
# ---------------------------------------------------------------------------

def _make_synthetic_mabm_v4(
    *,
    arch_id: int = 4,
    input_size: int = 384,
    corrupt_crc: bool = False,
) -> bytes:
    c0, c1, c2, c3, cb, n_bot, cr, out_ch = 8, 8, 8, 8, 8, 1, 8, 3
    in_ch, d_attn, num_heads, quant_mode = 5, 16, 4, 1
    w, b, exp_scales, _ = compute_arch4_expected_layout(
        c0, c1, c2, c3, cb, n_bot, cr, out_ch, in_ch, d_attn, quant_mode
    )
    payload = bytes(exp_scales * 2 + w * 1 + b * 4)
    crc = zlib.crc32(payload) & 0xFFFFFFFF
    if corrupt_crc:
        crc ^= 0x1
    header = bytearray(64)
    header[0:4] = b"MABM"
    struct.pack_into("<6I", header, 4, 2, arch_id, input_size, w, b, crc)
    struct.pack_into("<8H", header, 28, c0, c1, c2, c3, cb, n_bot, cr, out_ch)
    struct.pack_into("<4H", header, 44, in_ch, d_attn, num_heads, quant_mode)
    struct.pack_into("<I", header, 52, exp_scales)
    return bytes(header) + payload


def _make_synthetic_png_bytes(width: int, height: int, seed: int = 1) -> bytes:
    rgb = bytearray(width * height * 3)
    for y in range(height):
        for x in range(width):
            off = (y * width + x) * 3
            if ((x // 24) + (y // 24) + seed) % 2 == 0:
                rgb[off] = 240
                rgb[off + 1] = 240
                rgb[off + 2] = 240
            else:
                rgb[off] = (30 + seed * 17) & 0xFF
                rgb[off + 1] = (40 + seed * 29) & 0xFF
                rgb[off + 2] = (50 + seed * 41) & 0xFF
    return _encode_png_rgb(width, height, rgb)


def _make_synthetic_jpeg_header(width: int, height: int) -> bytes:
    # Minimal SOI + SOF0 segment + EOI sufficient for dimension parsing.
    sof_body = struct.pack(">BHHB", 8, height, width, 3) + b"\x01\x11\x00\x02\x11\x01\x03\x11\x01"
    return b"\xff\xd8\xff\xc0" + struct.pack(">H", len(sof_body) + 2) + sof_body + b"\xff\xd9" + (b"\x00" * 16)


def _make_synthetic_webp_vp8x_header(width: int, height: int) -> bytes:
    payload = b"\x00\x00\x00\x00" + (width - 1).to_bytes(3, "little") + (height - 1).to_bytes(3, "little")
    return b"RIFF" + struct.pack("<I", 4 + 8 + len(payload)) + b"WEBP" + b"VP8X" + struct.pack("<I", len(payload)) + payload


def run_self_tests() -> int:
    class RealBubbleSelfTests(unittest.TestCase):
        def test_apk_precheck_accepts_dual_abi_x86_64_and_rejects_arm64_only_or_bad_mabm(self) -> None:
            valid_mabm = _make_synthetic_mabm_v4(arch_id=4, input_size=384)
            with tempfile.TemporaryDirectory(prefix="ma-rb-apk-test-") as td:
                root = Path(td)

                good_apk = root / "app-standard-debug.apk"
                with ZipFile(good_apk, "w", compression=ZIP_STORED) as zf:
                    zf.writestr("lib/arm64-v8a/libmangaresample.so", b"\x7fELFarm64")
                    zf.writestr("lib/arm64-v8a/libgojni.so", b"\x7fELFarm64go")
                    zf.writestr("lib/x86_64/libmangaresample.so", b"\x7fELFx86_64")
                    zf.writestr("lib/x86_64/libgojni.so", b"\x7fELFx86_64go")
                    zf.writestr(REQUIRED_MABM_ASSET, valid_mabm)
                info = validate_apk_precheck(good_apk)
                self.assertIn("x86_64", info["abis"])
                self.assertEqual(info["mabm"]["arch"], 4)
                self.assertEqual(info["mabm"]["inputSize"], 384)

                arm64_apk = root / "mangaalpha-arm64.apk"
                with ZipFile(arm64_apk, "w", compression=ZIP_STORED) as zf:
                    zf.writestr("lib/arm64-v8a/libmangaresample.so", b"\x7fELFarm64")
                    zf.writestr("lib/arm64-v8a/libgojni.so", b"\x7fELFarm64go")
                    zf.writestr(REQUIRED_MABM_ASSET, valid_mabm)
                with self.assertRaises(RuntimeError) as ctx:
                    validate_apk_precheck(arm64_apk)
                self.assertIn(":app:assembleStandardDebug", str(ctx.exception))
                self.assertIn("严禁对 x86_64 KVM 模拟器传入纯 ARM64 包", str(ctx.exception))

                partial_apk = root / "partial-x86.apk"
                with ZipFile(partial_apk, "w", compression=ZIP_STORED) as zf:
                    zf.writestr("lib/x86_64/libmangaresample.so", b"\x7fELFx86_64")
                    zf.writestr(REQUIRED_MABM_ASSET, valid_mabm)
                with self.assertRaises(RuntimeError) as ctx2:
                    validate_apk_precheck(partial_apk)
                self.assertIn("lib/x86_64/libgojni.so", str(ctx2.exception))

                no_mabm_apk = root / "no-mabm.apk"
                with ZipFile(no_mabm_apk, "w", compression=ZIP_STORED) as zf:
                    zf.writestr("lib/x86_64/libmangaresample.so", b"\x7fELFx86_64")
                    zf.writestr("lib/x86_64/libgojni.so", b"\x7fELFx86_64go")
                with self.assertRaises(RuntimeError) as ctx3:
                    validate_apk_precheck(no_mabm_apk)
                self.assertIn(REQUIRED_MABM_ASSET, str(ctx3.exception))

                for label, bad_blob in (
                    ("wrong_size_256", _make_synthetic_mabm_v4(arch_id=4, input_size=256)),
                    ("wrong_arch_3", _make_synthetic_mabm_v4(arch_id=3, input_size=384)),
                    ("corrupt_crc", _make_synthetic_mabm_v4(arch_id=4, input_size=384, corrupt_crc=True)),
                ):
                    with self.subTest(case=label):
                        bad_apk = root / f"{label}.apk"
                        with ZipFile(bad_apk, "w", compression=ZIP_STORED) as zf:
                            zf.writestr("lib/x86_64/libmangaresample.so", b"\x7fELFx86_64")
                            zf.writestr("lib/x86_64/libgojni.so", b"\x7fELFx86_64go")
                            zf.writestr(REQUIRED_MABM_ASSET, bad_blob)
                        with self.assertRaises(RuntimeError):
                            validate_apk_precheck(bad_apk)

        def test_emulator_ram_precheck_threshold(self) -> None:
            ok_4352 = validate_emulator_ram("MemTotal:        4456448 kB\nMemFree:         2000000 kB\n")
            self.assertEqual(ok_4352["memTotalKb"], 4456448)

            ok_exact = validate_emulator_ram(f"MemTotal: {MIN_MEMTOTAL_KB} kB\n")
            self.assertEqual(ok_exact["memTotalKb"], MIN_MEMTOTAL_KB)

            with self.assertRaises(RuntimeError) as low_ctx:
                validate_emulator_ram(f"MemTotal: {MIN_MEMTOTAL_KB - 1} kB\n")
            self.assertIn("ANDROID_EMU_WRAPPER", str(low_ctx.exception))
            self.assertIn("--api 34 --memory 4352 --cores 4", str(low_ctx.exception))

            with self.assertRaises(RuntimeError) as two_gb_ctx:
                validate_emulator_ram("MemTotal:        2097152 kB\n")
            self.assertIn("4GB", str(two_gb_ctx.exception))

            with self.assertRaises(RuntimeError):
                validate_emulator_ram("MemTotal:        4456448 kB\n", low_ram_prop="true")

            with self.assertRaises(RuntimeError):
                validate_emulator_ram("MemFree: 1234 kB\n")

        def test_corpus_presence_skip_vs_require(self) -> None:
            with tempfile.TemporaryDirectory(prefix="ma-rb-corpus-check-") as td:
                missing_dir = Path(td) / "does-not-exist"
                present, msg = check_corpus_presence(missing_dir, require_corpus=False)
                self.assertFalse(present)
                self.assertIn("[SKIP]", msg)

                with self.assertRaises(RuntimeError):
                    check_corpus_presence(missing_dir, require_corpus=True)

                empty_dir = Path(td) / "empty-dir"
                empty_dir.mkdir()
                present2, msg2 = check_corpus_presence(empty_dir, require_corpus=False)
                self.assertFalse(present2)
                self.assertIn("[SKIP]", msg2)
                with self.assertRaises(RuntimeError):
                    check_corpus_presence(empty_dir, require_corpus=True)

                (empty_dir / "manifest.json").write_text("{}", encoding="utf-8")
                present3, _ = check_corpus_presence(empty_dir, require_corpus=True)
                self.assertTrue(present3)

        def test_image_dimension_parsers_png_jpeg_webp(self) -> None:
            with tempfile.TemporaryDirectory(prefix="ma-rb-dims-") as td:
                root = Path(td)
                png_p = root / "a.png"
                png_p.write_bytes(_make_synthetic_png_bytes(640, 960, seed=1))
                self.assertEqual(read_image_dimensions(png_p), (640, 960))

                jpg_p = root / "b.jpg"
                jpg_p.write_bytes(_make_synthetic_jpeg_header(1200, 1750))
                self.assertEqual(read_image_dimensions(jpg_p), (1200, 1750))

                webp_p = root / "c.webp"
                webp_p.write_bytes(_make_synthetic_webp_vp8x_header(1080, 1520))
                self.assertEqual(read_image_dimensions(webp_p), (1080, 1520))

        def test_manifest_cbz_assembly_and_fit_screen_mapping(self) -> None:
            with tempfile.TemporaryDirectory(prefix="ma-rb-manifest-test-") as td:
                corpus = Path(td) / "corpus"
                pages_dir = corpus / "pages"
                pages_dir.mkdir(parents=True)
                page_specs = [
                    ("book_a_p001", 800, 1200, "broken_small", 0.18, 0.28),
                    ("book_a_p002", 800, 1200, "half_burst", 0.50, 0.42),
                    ("book_b_p003", 900, 1200, "urchin_360", 0.52, 0.55),
                    ("book_b_p004", 800, 1200, "dark_night", 0.80, 0.35),
                    ("book_c_p005", 800, 1200, "shojo_thin_hair", 0.45, 0.62),
                    ("book_c_p020", 800, 1200, None, None, None),
                ]
                pos_cases = []
                for idx, (stem, w, h, proto, nx, ny) in enumerate(page_specs, start=1):
                    (pages_dir / f"{stem}.png").write_bytes(_make_synthetic_png_bytes(w, h, seed=idx))
                    if proto is not None:
                        pos_cases.append({
                            "id": f"case_{proto}",
                            "page": stem,
                            "prototype": proto,
                            "nx": nx,
                            "ny": ny,
                        })
                manifest = {
                    "positiveCases": pos_cases,
                    "negativeCases": [
                        {"id": "blank_woods_4a", "page": "book_c_p020", "nx": 0.48, "ny": 0.64}
                    ],
                }
                (corpus / "manifest.json").write_text(json.dumps(manifest), encoding="utf-8")

                cbz_path = Path(td) / "RealBubbleTest.cbz"
                packaged = load_corpus_and_plan_cbz(corpus, cbz_path)
                self.assertEqual(packaged["pageCount"], 6)
                self.assertTrue(cbz_path.is_file())
                self.assertIn("book_c_p020", packaged["pageMap"])

                # Also verify explicit androidSelectedPages honors ordering and still retains blank page.
                manifest["androidSelectedPages"] = ["book_b_p004", "book_a_p001", "book_a_p002"]
                (corpus / "manifest.json").write_text(json.dumps(manifest), encoding="utf-8")
                packaged_sel = load_corpus_and_plan_cbz(corpus, Path(td) / "Selected.cbz")
                self.assertEqual(packaged_sel["pageMap"]["book_b_p004"]["pageIndex"], 1)
                self.assertEqual(packaged_sel["pageMap"]["book_a_p001"]["pageIndex"], 2)
                self.assertIn("book_c_p020", packaged_sel["pageMap"])

                vp = (0, 60, 1080, 2340)
                pt = map_normalized_to_screen(0.5, 0.5, 800, 1200, vp)
                self.assertEqual((pt["x"], pt["y"]), (540, 1200))
                self.assertEqual(pt["zone"], "center")

                pt_top = map_normalized_to_screen(0.1, 0.0, 800, 1200, vp)
                self.assertEqual(pt_top["x"], 108)
                self.assertEqual(pt_top["y"], 390)
                self.assertEqual(pt_top["zone"], "left_edge")

                matrix = select_execution_matrix(packaged, vp)
                self.assertEqual(len(matrix["prototypeCases"]), 5)
                self.assertEqual(matrix["blankCase"]["id"], "blank_woods_4a")
                self.assertEqual(matrix["edgeCase"]["screen"]["zone"], "left_edge")
                self.assertEqual(matrix["centerCase"]["screen"]["zone"], "center")

        def test_contact_sheet_generation_bounds_and_headers(self) -> None:
            with tempfile.TemporaryDirectory(prefix="ma-rb-sheet-test-") as td:
                root = Path(td)
                tiles = []
                for i in range(10):
                    p = root / f"shot_{i:02d}.png"
                    p.write_bytes(_make_synthetic_png_bytes(360, 800, seed=i + 1))
                    tiles.append({
                        "path": str(p),
                        "label": f"CASE {i + 1} P{i + 1}",
                        "status": "fail" if i == 9 else "pass",
                    })
                sheet_path = root / "android_emu_sheet.png"
                meta = build_contact_sheet(tiles, sheet_path, force_pure_python=True, commit_sha="abc1234")
                self.assertLessEqual(meta["width"], MAX_SHEET_WIDTH)
                self.assertLessEqual(meta["height"], MAX_SHEET_HEIGHT)
                self.assertEqual(meta["tileCount"], 10)
                self.assertEqual(meta["commit"], "abc1234")
                self.assertEqual(meta["bannerHeight"], 40)
                stats = verify_png_screenshot(sheet_path, "android_emu_sheet")
                self.assertEqual(stats["width"], meta["width"])
                self.assertEqual(stats["height"], meta["height"])
                self.assertLessEqual(stats["width"], MAX_SHEET_WIDTH)
                self.assertLessEqual(stats["height"], MAX_SHEET_HEIGHT)

                # Inspect decoded sheet to verify top commit banner + green header on tile 0 + red header on tile 9.
                sw, sh, _ct, bpp, _pal, raw_px, _ = _decode_png_struct(sheet_path, "sheet_color_check")
                stride = sw * bpp
                banner_h = meta["bannerHeight"]
                # Top banner background at (4, 4) -> (16, 22, 30); bottom divider at (4, banner_h - 2) -> (56, 68, 84)
                off_banner_bg = 4 * (1 + stride) + 1 + 4 * bpp
                self.assertEqual((raw_px[off_banner_bg], raw_px[off_banner_bg + 1], raw_px[off_banner_bg + 2]), (16, 22, 30))
                off_banner_div = (banner_h - 2) * (1 + stride) + 1 + 4 * bpp
                self.assertEqual((raw_px[off_banner_div], raw_px[off_banner_div + 1], raw_px[off_banner_div + 2]), (56, 68, 84))
                # Verify bright white banner glyphs (245, 248, 252) are actually rendered inside the top banner.
                banner_white_px = 0
                for by in range(banner_h - 2):
                    row_base = by * (1 + stride) + 1
                    for bx in range(sw):
                        off = row_base + bx * bpp
                        if (raw_px[off], raw_px[off + 1], raw_px[off + 2]) == (245, 248, 252):
                            banner_white_px += 1
                self.assertGreater(banner_white_px, 200, "expected rendered commit banner text pixels")

                # Tile 0 top-left border at (16, banner_h + 16) -> solid green (30, 126, 62)
                off0 = (banner_h + 16) * (1 + stride) + 1 + 16 * bpp
                self.assertEqual((raw_px[off0], raw_px[off0 + 1], raw_px[off0 + 2]), (30, 126, 62))
                # Tile 9 is row=2, col=1 -> red header border (188, 42, 42)
                tile_w = meta["tileImageWidth"] + 4
                tile_h = meta["tileImageHeight"] + 34 + 4
                tx9 = 16 + 1 * (tile_w + 12)
                ty9 = banner_h + 16 + 2 * (tile_h + 12)
                off9 = ty9 * (1 + stride) + 1 + tx9 * bpp
                self.assertEqual((raw_px[off9], raw_px[off9 + 1], raw_px[off9 + 2]), (188, 42, 42))

                # Also verify high-res phone screenshots (1080x2400) stay strictly <= 1800x2400 with banner deducted.
                tall_tiles = []
                for i in range(4):
                    tp = root / f"tall_{i}.png"
                    tp.write_bytes(_make_synthetic_png_bytes(1080, 2400, seed=i + 20))
                    tall_tiles.append({"path": str(tp), "label": f"TALL {i}", "status": "pass"})
                tall_meta = build_contact_sheet(tall_tiles, root / "tall_sheet.png", force_pure_python=True, commit_sha="abc1234")
                self.assertLessEqual(tall_meta["width"], MAX_SHEET_WIDTH)
                self.assertLessEqual(tall_meta["height"], MAX_SHEET_HEIGHT)

        def test_resolve_git_short_commit_priority(self) -> None:
            prev_env = os.environ.get("MA_GIT_COMMIT_SHA")
            try:
                with tempfile.TemporaryDirectory(prefix="ma-nogit-android-") as td:
                    nogit = Path(td)
                    os.environ["MA_GIT_COMMIT_SHA"] = "env5678"
                    self.assertEqual(resolve_git_short_commit(nogit, "cli1234"), "cli1234")
                    self.assertEqual(resolve_git_short_commit(nogit, ""), "env5678")
                    os.environ.pop("MA_GIT_COMMIT_SHA", None)
                    self.assertEqual(resolve_git_short_commit(nogit, ""), "unknown")
            finally:
                if prev_env is None:
                    os.environ.pop("MA_GIT_COMMIT_SHA", None)
                else:
                    os.environ["MA_GIT_COMMIT_SHA"] = prev_env

        def test_logcat_oom_circuit_breaker_and_pid_attribution(self) -> None:
            with tempfile.TemporaryDirectory(prefix="ma-rb-logcat-test-") as td:
                tail = Path(td) / "logcat-tail.txt"
                clean = (
                    f"12-15 12:00:00.100  2100  2100 I ActivityTaskManager: Displayed {PACKAGE_NAME}/.MainActivity: +320ms\n"
                    "12-15 12:00:02.000  9999  9999 E AndroidRuntime: FATAL EXCEPTION: AsyncTask\n"
                    "12-15 12:00:02.000  9999  9999 E AndroidRuntime: Process: com.unrelated.bg, PID: 9999\n"
                    "12-15 12:00:02.000  9999  9999 E AndroidRuntime: java.lang.OutOfMemoryError: external\n"
                )
                ok = analyze_logcat(clean, PACKAGE_NAME, tail, app_pids={2100})
                self.assertEqual(ok["oomCount"], 0)
                self.assertEqual(ok["circuitBreakerCount"], 0)

                for bad_label, bad_line in (
                    ("app_oom", "12-15 12:00:03.000  2100  2110 E AndroidRuntime: java.lang.OutOfMemoryError: Failed to allocate"),
                    ("ram_gate", "12-15 12:00:03.100  2100  2100 W BubbleBudget: tier=DISABLED_INSUFFICIENT_RAM"),
                    ("cb_msg", "12-15 12:00:03.200  2100  2100 W Toast: 内存紧张，已自动关闭气泡放大以保障阅读流畅"),
                    ("sigsegv", "12-15 12:00:03.300  2100  2120 F libc    : Fatal signal 11 (SIGSEGV), code 1"),
                ):
                    with self.subTest(case=bad_label):
                        with self.assertRaises(RuntimeError):
                            analyze_logcat(clean + bad_line + "\n", PACKAGE_NAME, tail, app_pids={2100})

        def test_ui_node_helpers(self) -> None:
            xml = (
                '<hierarchy rotation="0">'
                '<node text="" content-desc="" class="com.davemorrissey.labs.subscaleview.SubsamplingScaleImageView" '
                'package="io.github.xjogger.mangaalpha" clickable="false" bounds="[0,48][1080,2352]" />'
                '<node text="3 / 9" content-desc="" class="android.widget.TextView" '
                'package="io.github.xjogger.mangaalpha" clickable="false" bounds="[480,2280][600,2330]" />'
                '<node text="" content-desc="原位放大的漫画气泡" class="android.view.View" '
                'package="io.github.xjogger.mangaalpha" clickable="true" bounds="[120,400][960,1100]" />'
                '<node text="第 3 页" content-desc="" class="android.widget.TextView" '
                'package="io.github.xjogger.mangaalpha" clickable="false" bounds="[40,1500][300,1560]" />'
                '<node text="保存到相册" content-desc="" class="android.widget.TextView" '
                'package="io.github.xjogger.mangaalpha" clickable="true" bounds="[40,1600][600,1680]" />'
                "</hierarchy>"
            )
            nodes = parse_ui_nodes(xml)
            self.assertEqual(detect_reader_viewport_bounds(nodes, 1080, 2400), (0, 48, 1080, 2352))
            self.assertEqual(parse_reader_page_indicator(nodes, 9), (3, 9))
            self.assertIsNotNone(find_any_bubble_overlay(nodes))
            self.assertIsNotNone(find_page_actions_sheet(nodes, expected_page=3))
            self.assertIsNone(find_page_actions_sheet(nodes, expected_page=4))

    suite = unittest.defaultTestLoader.loadTestsFromTestCase(RealBubbleSelfTests)
    result = unittest.TextTestRunner(verbosity=2).run(suite)
    return 0 if result.wasSuccessful() else 1


def main() -> int:
    if "--self-test" in sys.argv[1:]:
        return run_self_tests()

    parser = argparse.ArgumentParser()
    parser.add_argument("--repo-root", required=True)
    parser.add_argument("--work-dir", required=True)
    parser.add_argument("--exec-dir", required=True)
    parser.add_argument("--corpus-dir", required=True)
    parser.add_argument("--require-corpus", action="store_true")
    parser.add_argument("--apk", default="")
    parser.add_argument("--server-bin", default="")
    parser.add_argument("--out-dir", default="")
    parser.add_argument("--serial", default="")
    parser.add_argument("--server-url", default="")
    parser.add_argument("--commit-sha", default="")
    args = parser.parse_args()

    prev_sigint, prev_sigterm = install_signal_handlers()
    started_at = time.monotonic()

    repo_root = Path(args.repo_root).resolve()
    commit_sha = resolve_git_short_commit(repo_root, args.commit_sha)
    work_dir = Path(args.work_dir).resolve()
    exec_dir = Path(args.exec_dir).resolve()
    corpus_dir = Path(args.corpus_dir).expanduser().resolve()

    if args.out_dir.strip():
        out_dir = Path(args.out_dir).expanduser().resolve()
    elif os.path.isdir("/dev/shm") and os.access("/dev/shm", os.W_OK):
        out_dir = Path("/dev/shm/ma-android-real-bubble")
    else:
        out_dir = Path("/tmp/ma-android-real-bubble")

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
                        {"status": "skipped", "commit": commit_sha, "reason": "corpus_missing", "corpusDir": str(corpus_dir)},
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
        serial = resolve_adb_serial(args.serial)
        adb = AdbClient(serial)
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

        # Step 4: Ensure Go server binary & assemble temporary RealBubbleTest.cbz.
        out_dir.mkdir(parents=True, exist_ok=True)
        server_bin = ensure_server_binary(args.server_bin, repo_root, exec_dir)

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

        server_log = (work_dir / "server.log").open("w", encoding="utf-8")
        password = f"Bubble{secrets.token_hex(4)}"
        server_proc = subprocess.Popen(
            [
                str(server_bin),
                "-host", bind_host,
                "-port", str(bind_port),
                "-data-dir", str(data_dir),
                "-no-tray",
                "-open-browser=false",
            ],
            stdout=server_log,
            stderr=subprocess.STDOUT,
        )
        wait_server_health(host_server_url, server_proc)
        fixture_info, opener = seed_server(host_server_url, lib_dir, password)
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
        )
        log(
            f"Logcat clean ({logcat_stats['totalLines']} lines, "
            f"ignoredExternal={logcat_stats['ignoredExternalProcessFatals']}): "
            "0 SIGSEGV, 0 Fatal signal, 0 FATAL EXCEPTION, 0 OOM, 0 DISABLED_INSUFFICIENT_RAM, 0 circuit-breaker."
        )

        sheet_meta = build_contact_sheet(driver.sheet_tiles, out_dir / "android_emu_sheet.png", commit_sha=commit_sha)
        verify_png_screenshot(out_dir / "android_emu_sheet.png", "android_emu_sheet")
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
        summary_path = out_dir / "android_real_bubble_summary.json"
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
                if (work_dir / "ui.xml").is_file():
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
                sheet_meta = build_contact_sheet(driver.sheet_tiles, out_dir / "android_emu_sheet.png", commit_sha=commit_sha)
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
        if server_proc is not None:
            if server_proc.poll() is None:
                server_proc.terminate()
                try:
                    server_proc.wait(timeout=5.0)
                except subprocess.TimeoutExpired:
                    server_proc.kill()
                    server_proc.wait(timeout=5.0)
        if server_log is not None:
            try:
                server_log.close()
            except Exception:
                pass
        signal.signal(signal.SIGINT, prev_sigint)
        signal.signal(signal.SIGTERM, prev_sigterm)


if __name__ == "__main__":
    sys.exit(main())
PYEOF
