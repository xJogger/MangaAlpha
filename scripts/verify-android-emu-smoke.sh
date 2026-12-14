#!/usr/bin/env bash
set -euo pipefail

usage() {
  cat <<'EOF'
Usage: verify-android-emu-smoke.sh --apk <apk_path> --flavor <standard|eink> --out-dir <output_dir> [options]

End-to-end install, launch, bookshelf/reader render, PNG pixel, and crash-free
smoke verification against an already-running Android device, KVM emulator, or
container runtime reachable via ADB.

Required arguments:
  --apk <path>         Path to the Android APK to install and verify
  --flavor <name>      App flavor: standard | eink
  --out-dir <dir>      Directory to store screenshots, smoke-summary.json, and logcat-tail.txt

Optional arguments:
  --server-bin <path>  Prebuilt mangaalpha server binary (default: auto-builds with CGO_ENABLED=0)
  --serial <serial>    ADB device serial (default: $ANDROID_SERIAL or the sole online ADB device)
  --server-url <url>   Explicit server origin reachable from Android (overrides adb reverse / 10.0.2.2)
  --self-test          Run embedded Python unit tests without ADB or APK and exit
  -h, --help           Show this help message
EOF
}

APK_PATH=""
FLAVOR=""
OUT_DIR=""
SERVER_BIN=""
SERIAL="${ANDROID_SERIAL:-}"
SERVER_URL=""
SELF_TEST=0

while [[ $# -gt 0 ]]; do
  case "$1" in
    --apk)
      [[ $# -ge 2 ]] || { echo "ERROR: --apk requires a value" >&2; exit 2; }
      APK_PATH="$2"
      shift 2
      ;;
    --flavor)
      [[ $# -ge 2 ]] || { echo "ERROR: --flavor requires a value" >&2; exit 2; }
      FLAVOR="$2"
      shift 2
      ;;
    --out-dir)
      [[ $# -ge 2 ]] || { echo "ERROR: --out-dir requires a value" >&2; exit 2; }
      OUT_DIR="$2"
      shift 2
      ;;
    --server-bin)
      [[ $# -ge 2 ]] || { echo "ERROR: --server-bin requires a value" >&2; exit 2; }
      SERVER_BIN="$2"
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

dir_allows_exec() {
  local dir="$1"
  local probe=""
  probe="$(mktemp "${dir%/}/.exec-probe.XXXXXXXX")" || return 1
  printf '#!/bin/sh\nexit 0\n' > "${probe}"
  chmod +x "${probe}" 2>/dev/null || { rm -f -- "${probe}"; return 1; }
  if [[ -x "${probe}" ]] && "${probe}" 2>/dev/null; then
    rm -f -- "${probe}"
    return 0
  fi
  rm -f -- "${probe}"
  return 1
}

PY_ARGS=()
if [[ "${SELF_TEST}" -eq 1 ]]; then
  if ! command -v python3 >/dev/null 2>&1; then
    echo "ERROR: Required command not found in PATH: python3" >&2
    exit 1
  fi
  PY_ARGS=(--self-test)
else
  if [[ -z "${APK_PATH}" || -z "${FLAVOR}" || -z "${OUT_DIR}" ]]; then
    echo "ERROR: --apk, --flavor, and --out-dir are required." >&2
    usage >&2
    exit 2
  fi

  if [[ "${FLAVOR}" != "standard" && "${FLAVOR}" != "eink" ]]; then
    echo "ERROR: --flavor must be 'standard' or 'eink', got: ${FLAVOR}" >&2
    exit 2
  fi

  if [[ ! -f "${APK_PATH}" ]]; then
    echo "ERROR: APK file not found: ${APK_PATH}" >&2
    exit 1
  fi

  for cmd in adb python3; do
    if ! command -v "${cmd}" >/dev/null 2>&1; then
      echo "ERROR: Required command not found in PATH: ${cmd}" >&2
      exit 1
    fi
  done

  if [[ -n "${SERVER_BIN}" ]]; then
    if [[ ! -f "${SERVER_BIN}" ]]; then
      echo "ERROR: --server-bin file not found: ${SERVER_BIN}" >&2
      exit 1
    fi
    if [[ ! -x "${SERVER_BIN}" ]]; then
      echo "ERROR: --server-bin is not executable (check chmod +x and ensure it is not on a noexec mount such as /dev/shm): ${SERVER_BIN}" >&2
      exit 1
    fi
  fi

  if [[ -z "${SERIAL}" ]]; then
    adb_devices_out="$(adb devices)"
    online_devices=()
    while IFS= read -r dev_line; do
      [[ -n "${dev_line}" ]] && online_devices+=("${dev_line}")
    done <<< "$(awk 'NR > 1 && $2 == "device" { print $1 }' <<< "${adb_devices_out}")"
    if [[ "${#online_devices[@]}" -eq 1 ]]; then
      SERIAL="${online_devices[0]}"
    elif [[ "${#online_devices[@]}" -eq 0 ]]; then
      echo "ERROR: No online ADB device found. Start a device/emulator or pass --serial." >&2
      exit 1
    else
      echo "ERROR: Multiple online ADB devices found (${online_devices[*]}). Specify --serial or ANDROID_SERIAL." >&2
      exit 1
    fi
  fi

  SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
  REPO_ROOT="$(cd "${SCRIPT_DIR}/.." && pwd)"

  if [[ -n "${TMPDIR:-}" ]]; then
    TEMP_BASE="${TMPDIR}"
  elif [[ -d /dev/shm && -w /dev/shm ]]; then
    TEMP_BASE="/dev/shm"
  else
    TEMP_BASE="/tmp"
  fi

  WORK_DIR="$(mktemp -d "${TEMP_BASE%/}/mangaalpha-emu-smoke.XXXXXXXX")"

  mkdir -p -- "${OUT_DIR}"
  APK_ABS="$(python3 -c 'import os, sys; print(os.path.abspath(sys.argv[1]))' "${APK_PATH}")"
  OUT_ABS="$(python3 -c 'import os, sys; print(os.path.abspath(sys.argv[1]))' "${OUT_DIR}")"

  if [[ -z "${SERVER_BIN}" ]]; then
    if ! command -v go >/dev/null 2>&1; then
      echo "ERROR: --server-bin not provided and 'go' not found in PATH." >&2
      exit 1
    fi
    if dir_allows_exec "${WORK_DIR}"; then
      SERVER_BIN="${WORK_DIR}/mangaalpha"
    else
      EXEC_DIR="$(mktemp -d "/tmp/mangaalpha-emu-bin.XXXXXXXX")"
      SERVER_BIN="${EXEC_DIR}/mangaalpha"
    fi
    echo "[smoke] Building temporary mangaalpha server into ${SERVER_BIN} ..."
    (
      cd "${REPO_ROOT}"
      CGO_ENABLED=0 go build -o "${SERVER_BIN}" ./cmd/server
    )
  else
    SERVER_BIN="$(python3 -c 'import os, sys; print(os.path.abspath(sys.argv[1]))' "${SERVER_BIN}")"
  fi

  PY_ARGS=(
    --apk "${APK_ABS}"
    --flavor "${FLAVOR}"
    --out-dir "${OUT_ABS}"
    --server-bin "${SERVER_BIN}"
    --serial "${SERIAL}"
    --work-dir "${WORK_DIR}"
    --server-url "${SERVER_URL}"
  )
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
import signal
import socket
import struct
import subprocess
import sys
import tempfile
import time
import unittest
from urllib.error import HTTPError, URLError
from urllib.parse import urlsplit
import urllib.request
import xml.etree.ElementTree as ET
from zipfile import ZIP_STORED, ZipFile
import zlib


SERIES_TITLE = "Smoke Manga"
BOOK_TITLE = "Vol 01"
USERNAME = "smokeadmin"
REMOTE_SHOT = "/data/local/tmp/ma_shot.png"
REMOTE_UI_XML = "/data/local/tmp/ma_ui.xml"

FLAVOR_CONFIG = {
    "eink": {
        "package": "io.github.xjogger.mangaalpha.eink",
        "main_activity": "io.github.xjogger.mangaalpha.eink/io.github.xjogger.fakekomga115.EinkBookshelfActivity",
        "reader_activity_token": "NativeReaderActivity",
    },
    "standard": {
        "package": "io.github.xjogger.mangaalpha",
        "main_activity": "io.github.xjogger.mangaalpha/io.github.xjogger.fakekomga115.MainActivity",
        "reader_activity_token": "NativeReaderActivity",
    },
}


class _TerminationSignal(BaseException):
    def __init__(self, signum: int):
        super().__init__(f"terminated by signal {signum}")
        self.signum = signum


def install_signal_handlers():
    """Register SIGINT/SIGTERM handlers that raise _TerminationSignal so finally: cleans up."""
    prev_int = signal.getsignal(signal.SIGINT)
    prev_term = signal.getsignal(signal.SIGTERM)

    def _on_signal(signum, _frame):
        raise _TerminationSignal(signum)

    signal.signal(signal.SIGINT, _on_signal)
    signal.signal(signal.SIGTERM, _on_signal)
    return prev_int, prev_term


def parse_am_start_output(output: str) -> dict:
    """Parse `am start -W` output for cold-start launch telemetry."""
    status = ""
    launch_state = ""
    total_time_ms = None
    wait_time_ms = None
    this_time_ms = None
    for raw_line in (output or "").splitlines():
        line = raw_line.strip()
        if ":" not in line:
            continue
        key, val = line.split(":", 1)
        key = key.strip()
        val = val.strip()
        if key == "Status":
            status = val
        elif key == "LaunchState":
            launch_state = val
        elif key == "TotalTime":
            m = re.match(r"^(\d+)$", val)
            if m:
                total_time_ms = int(m.group(1))
        elif key == "WaitTime":
            m = re.match(r"^(\d+)$", val)
            if m:
                wait_time_ms = int(m.group(1))
        elif key == "ThisTime":
            m = re.match(r"^(\d+)$", val)
            if m:
                this_time_ms = int(m.group(1))
    return {
        "status": status,
        "launchState": launch_state,
        "coldStartTotalTimeMs": total_time_ms,
        "coldStartWaitTimeMs": wait_time_ms,
        "thisTimeMs": this_time_ms,
    }


def log(msg: str) -> None:
    print(f"[smoke] {msg}", flush=True)


def run_cmd(cmd, *, timeout=60, check=True, capture=True):
    proc = subprocess.run(
        cmd,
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
        # Ensure AOSP/Redroid WebView exposes HTML nodes to uiautomator dump
        # and disable system animations so uiautomator reaches idle state cleanly.
        self.shell("settings", "put", "secure", "accessibility_enabled", "1", check=False)
        self.shell("settings", "put", "global", "window_animation_scale", "0", check=False)
        self.shell("settings", "put", "global", "transition_animation_scale", "0", check=False)
        self.shell("settings", "put", "global", "animator_duration_scale", "0", check=False)
        self.shell("input", "keyevent", "KEYCODE_WAKEUP", check=False)
        self.shell("wm", "dismiss-keyguard", check=False)
        win_dump = (self.shell("dumpsys", "window", check=False).stdout or "")
        if "mDreamingLockscreen=true" in win_dump or "isStatusBarKeyguard=true" in win_dump:
            self.shell(
                "input", "swipe",
                str(screen_w // 2), str(int(screen_h * 0.85)),
                str(screen_w // 2), str(int(screen_h * 0.25)),
                "250",
                check=False,
            )
            time.sleep(0.5)

    def install_apk(self, apk_path: str, package: str) -> None:
        log(f"Installing APK ({Path(apk_path).name}) onto {self.serial} ...")
        res = self.cmd("install", "-r", "-d", apk_path, timeout=180, check=False)
        combined = f"{res.stdout}\n{res.stderr}"
        if res.returncode == 0 and "Failure" not in combined:
            log("APK installed via 'adb install -r -d'.")
            return
        if "Unknown option" in combined or "illegal option" in combined or "usage:" in combined.lower():
            res = self.cmd("install", "-r", apk_path, timeout=180, check=False)
            combined = f"{res.stdout}\n{res.stderr}"
            if res.returncode == 0 and "Failure" not in combined:
                log("APK installed via 'adb install -r'.")
                return
        log(f"Direct install returned error, retrying clean uninstall+install: {combined.strip()}")
        self.cmd("uninstall", package, timeout=60, check=False)
        res = self.cmd("install", apk_path, timeout=180, check=False)
        combined = f"{res.stdout}\n{res.stderr}"
        if res.returncode != 0 or "Failure" in combined:
            raise RuntimeError(f"Failed to install APK {apk_path}: {combined.strip()}")
        log("APK installed cleanly after uninstall.")

    def clear_app_data(self, package: str) -> None:
        self.shell("pm", "clear", package, timeout=30, check=False)

    def setup_reverse(self, port: int) -> bool:
        res = self.cmd("reverse", f"tcp:{port}", f"tcp:{port}", timeout=15, check=False)
        return res.returncode == 0

    def remove_reverse(self, port: int) -> None:
        self.cmd("reverse", "--remove", f"tcp:{port}", timeout=10, check=False)

    def clear_logcat(self) -> None:
        self.cmd("logcat", "-c", timeout=15, check=False)

    def dump_logcat(self) -> str:
        res = self.cmd("logcat", "-d", "-v", "threadtime", timeout=30, check=False)
        return res.stdout or ""

    def start_activity(self, component: str) -> dict:
        res = self.shell("am", "start", "-W", "-n", component, timeout=30, check=True)
        out = f"{res.stdout}\n{res.stderr}"
        if "Error:" in out or "Exception" in out:
            raise RuntimeError(f"am start failed for {component}: {out.strip()}")
        return parse_am_start_output(out)

    def tap(self, x: int, y: int) -> None:
        self.shell("input", "tap", str(x), str(y), timeout=15, check=True)

    def keyevent(self, code: str) -> None:
        self.shell("input", "keyevent", str(code), timeout=15, check=True)

    def input_text(self, text: str) -> None:
        # Use single-quoted argument so Android /system/bin/sh passes URLs/colons/slashes verbatim.
        quoted = shlex.quote(text)
        self.shell(f"input text {quoted}", timeout=20, check=True)

    def capture_screenshot(self, local_path: Path) -> None:
        # Capture to device temp file and pull to avoid API 23 exec-out CRLF corruption.
        self.shell("rm", "-f", REMOTE_SHOT, check=False)
        self.shell("screencap", "-p", REMOTE_SHOT, timeout=30, check=True)
        try:
            self.cmd("pull", REMOTE_SHOT, str(local_path), timeout=30, check=True)
        finally:
            self.shell("rm", "-f", REMOTE_SHOT, check=False)

    def is_ime_shown(self) -> bool:
        out = (self.shell("dumpsys", "input_method", timeout=15, check=False).stdout or "")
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
            time.sleep(0.7)
        raise RuntimeError(f"uiautomator dump failed after retries: {last_err}")

    def find_pids(self, package: str) -> list:
        # Prefer `ps` exact process-name matching (`<package>` or `<package>:<suffix>`) over `pidof`:
        # Android 6.0 (API 23) ships a buggy `pidof` that can return every kernel/system PID (1, 2, ...).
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
            tokens = [tok for tok in (res.stdout or "").strip().split() if tok.isdigit()]
            pids = [int(t) for t in tokens]
            if pids and 1 not in pids:
                return pids
        return []

    def resumed_activity(self) -> str:
        for cmd_args in (
            ("dumpsys", "activity", "activities"),
            ("dumpsys", "window", "windows"),
        ):
            out = (self.shell(*cmd_args, timeout=15, check=False).stdout or "")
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


def parse_ui_nodes(xml_text: str) -> list:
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
            "focused": elem.attrib.get("focused") == "true",
            "bounds": bounds,
            "cx": (x1 + x2) // 2,
            "cy": (y1 + y2) // 2,
            "w": x2 - x1,
            "h": y2 - y1,
        })
    return nodes


def node_label(node: dict) -> str:
    return f"{node['text']} {node['desc']}".strip()


def find_node_by_text(nodes: list, targets, *, exact=False, clickable_only=False, prefer_bottom=False):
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
        # Prefer clickable nodes and smaller (more specific) bounds.
        matches.sort(key=lambda item: (0 if item["clickable"] else 1, item["w"] * item["h"]))
    return matches[0]


def find_editable_nodes(nodes: list) -> list:
    edits = [
        n for n in nodes
        if n["cls"] == "android.widget.EditText"
        or n["editable"]
        or n["password"]
    ]
    # Deduplicate overlapping boxes (e.g., EditText wrapper + inner node).
    edits.sort(key=lambda n: (n["bounds"][1], n["bounds"][0], n["w"] * n["h"]))
    deduped = []
    for n in edits:
        if deduped:
            prev = deduped[-1]
            if abs(prev["cy"] - n["cy"]) < 24 and abs(prev["cx"] - n["cx"]) < 40:
                continue
        deduped.append(n)
    return deduped


def find_field_below_label(nodes: list, label_text: str, screen_w: int, screen_h: int):
    label = find_node_by_text(nodes, label_text)
    if not label:
        return None
    lx1, ly1, lx2, ly2 = label["bounds"]
    # First check for a focusable/editable node directly beneath the label.
    candidates = []
    for n in nodes:
        x1, y1, x2, y2 = n["bounds"]
        if y1 >= ly2 - 12 and y1 <= ly2 + max(180, screen_h // 8) and n["h"] >= 28 and n["h"] <= max(260, screen_h // 5):
            if n["cls"] == "android.widget.EditText" or n["editable"] or n["focusable"]:
                candidates.append(n)
    if candidates:
        candidates.sort(key=lambda n: (n["bounds"][1], -(n["w"])))
        return candidates[0]
    # Synthetic tap target directly underneath the label text.
    tap_y = min(screen_h - 40, ly2 + max(48, label["h"] * 2))
    tap_x = max(40, min(screen_w - 40, (lx1 + lx2) // 2))
    return {"cx": tap_x, "cy": tap_y, "bounds": (lx1, ly2, lx2, tap_y + 20), "text": "", "synthetic": True}


def find_free_port() -> int:
    with socket.socket(socket.AF_INET, socket.SOCK_STREAM) as s:
        s.bind(("0.0.0.0", 0))
        return s.getsockname()[1]


def make_comic_page_png(page_num: int, width: int = 720, height: int = 1024) -> bytes:
    """Create a high-contrast black-and-white geometric manga fixture PNG using stdlib only."""
    def chunk(kind: bytes, payload: bytes) -> bytes:
        return struct.pack(">I", len(payload)) + kind + payload + struct.pack(">I", zlib.crc32(kind + payload) & 0xFFFFFFFF)

    white = b"\xff\xff\xff"
    black = b"\x00\x00\x00"
    gray = b"\x40\x40\x40"

    rows = []
    border = 24
    frame = 40
    mid_y = height // 2
    bubble_cx = width // 2
    bubble_cy = height // 3
    bubble_rx = width // 4
    bubble_ry = height // 10

    for y in range(height):
        row = bytearray(1 + width * 3)
        row[0] = 0  # PNG filter type None
        if y < border or y >= height - border:
            row[1:] = white * width
        elif y < frame or y >= height - frame:
            row[1 : 1 + border * 3] = white * border
            row[1 + border * 3 : 1 + (width - border) * 3] = black * (width - 2 * border)
            row[1 + (width - border) * 3 :] = white * border
        else:
            # Fill interior row.
            for x in range(width):
                off = 1 + x * 3
                if x < border or x >= width - border:
                    px = white
                elif x < frame or x >= width - frame:
                    px = black
                elif abs(y - mid_y) < 10:
                    px = black
                else:
                    # Speech bubble region in upper panel with horizontal black "text" bars.
                    dx = (x - bubble_cx) / float(bubble_rx)
                    dy = (y - bubble_cy) / float(bubble_ry)
                    dist2 = dx * dx + dy * dy
                    if dist2 <= 1.0:
                        if dist2 >= 0.84:
                            px = black
                        elif abs(dx) < 0.65 and ((y - bubble_cy + 36) % 24) < 6 and abs(dy) < 0.55:
                            px = black
                        else:
                            px = white
                    elif y < mid_y:
                        # High-contrast checkerboard pattern varied by page_num.
                        tile = 32 + page_num * 8
                        px = black if (((x // tile) + (y // tile) + page_num) % 2 == 0) else white
                    else:
                        # Bold diagonal geometric stripes in lower panel.
                        stripe = ((x + y * (1 if page_num % 2 == 1 else -1)) // 28 + page_num) % 3
                        px = black if stripe == 0 else (gray if stripe == 1 and page_num == 2 else white)
                row[off : off + 3] = px
        rows.append(bytes(row))

    raw = b"".join(rows)
    ihdr = struct.pack(">IIBBBBB", width, height, 8, 2, 0, 0, 0)
    return (
        b"\x89PNG\r\n\x1a\n"
        + chunk(b"IHDR", ihdr)
        + chunk(b"IDAT", zlib.compress(raw, level=6))
        + chunk(b"IEND", b"")
    )


def create_fixture_library(lib_dir: Path) -> Path:
    series_dir = lib_dir / SERIES_TITLE
    series_dir.mkdir(parents=True, exist_ok=True)
    cbz_path = series_dir / f"{BOOK_TITLE}.cbz"
    with ZipFile(cbz_path, "w", compression=ZIP_STORED) as zf:
        for page_idx in range(1, 4):
            zf.writestr(f"{page_idx:03d}.png", make_comic_page_png(page_idx))
    return cbz_path


def http_json(opener, base_url: str, method: str, path: str, body=None, timeout: float = 20.0):
    data = json.dumps(body).encode("utf-8") if body is not None else None
    headers = {
        "Origin": base_url,
        "X-FK115-UI": "1",
    }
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


def seed_server(base_url: str, lib_dir: Path, password: str) -> dict:
    jar = http.cookiejar.CookieJar()
    opener = urllib.request.build_opener(urllib.request.HTTPCookieProcessor(jar))

    log("Completing initial /admin/api/auth/setup ...")
    http_json(opener, base_url, "POST", "/admin/api/auth/setup", {
        "username": USERNAME,
        "password": password,
    })

    log("Creating local fixture library and triggering scan ...")
    lib = http_json(opener, base_url, "POST", "/api/agent/v1/libraries", {
        "name": "Smoke Library",
        "providerType": "local",
        "rootPath": str(lib_dir),
    })
    lib_id = lib["id"]
    http_json(opener, base_url, "POST", f"/api/agent/v1/libraries/{lib_id}/scan", {})

    deadline = time.monotonic() + 25.0
    series = None
    while time.monotonic() < deadline:
        page = http_json(opener, base_url, "GET", "/api/v1/series?size=10")
        if page and page.get("totalElements", 0) >= 1 and page.get("content"):
            series = page["content"][0]
            break
        time.sleep(0.2)
    if not series:
        raise RuntimeError("Fixture library scan did not populate series within timeout")

    series_id = series["id"]
    books_page = http_json(opener, base_url, "GET", f"/api/v1/series/{series_id}/books")
    if not books_page or not books_page.get("content"):
        raise RuntimeError(f"No books returned for series {series_id}")
    book = books_page["content"][0]
    pages_count_before_read = (book.get("media") or {}).get("pagesCount", 0)
    if pages_count_before_read != 0:
        raise RuntimeError(
            f"Invariant violation: scan/browse implicitly indexed archive pages (pagesCount={pages_count_before_read})"
        )

    return {
        "libraryId": lib_id,
        "seriesId": series_id,
        "seriesTitle": series.get("name") or SERIES_TITLE,
        "bookId": book["id"],
        "bookTitle": book.get("name") or BOOK_TITLE,
        "pages": 3,
    }


def _unfilter_scanline(filter_type: int, raw: memoryview, prev: bytearray, bpp: int, stride: int) -> bytearray:
    if filter_type == 0:
        return bytearray(raw)
    cur = bytearray(stride)
    if filter_type == 1:  # Sub
        for i in range(bpp):
            cur[i] = raw[i]
        for i in range(bpp, stride):
            cur[i] = (raw[i] + cur[i - bpp]) & 0xFF
    elif filter_type == 2:  # Up
        for i in range(stride):
            cur[i] = (raw[i] + prev[i]) & 0xFF
    elif filter_type == 3:  # Average
        for i in range(bpp):
            cur[i] = (raw[i] + (prev[i] >> 1)) & 0xFF
        for i in range(bpp, stride):
            cur[i] = (raw[i] + ((cur[i - bpp] + prev[i]) >> 1)) & 0xFF
    elif filter_type == 4:  # Paeth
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


def verify_png_screenshot(path: Path, label: str) -> dict:
    if not path.is_file():
        raise RuntimeError(f"[{label}] Screenshot file missing: {path}")
    data = path.read_bytes()
    if len(data) < 64:
        raise RuntimeError(f"[{label}] Screenshot too small ({len(data)} bytes): {path}")
    if data[:8] != b"\x89PNG\r\n\x1a\n":
        raise RuntimeError(f"[{label}] Invalid PNG signature in {path}: {data[:8]!r}")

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
            if length != 13:
                raise RuntimeError(f"[{label}] Invalid IHDR length {length}")
            width, height, bit_depth, color_type, compression, filter_method, interlace = struct.unpack(
                ">IIBBBBB", payload
            )
            if compression != 0 or filter_method != 0:
                raise RuntimeError(f"[{label}] Invalid PNG compression/filter header")
        elif ctype == b"PLTE":
            palette = payload
        elif ctype == b"IDAT":
            idat_parts.append(payload)
        elif ctype == b"IEND":
            saw_iend = True
            break

    if width is None or not idat_parts or not saw_iend:
        raise RuntimeError(f"[{label}] Incomplete PNG structure (IHDR/IDAT/IEND missing) in {path}")
    if width <= 200 or height <= 200:
        raise RuntimeError(f"[{label}] Screenshot dimensions too small: {width}x{height} (expected > 200x200)")
    if bit_depth != 8 or interlace != 0:
        raise RuntimeError(f"[{label}] Unexpected PNG format: bit_depth={bit_depth}, interlace={interlace}")

    channels_by_type = {0: 1, 2: 3, 3: 1, 4: 2, 6: 4}
    if color_type not in channels_by_type:
        raise RuntimeError(f"[{label}] Unsupported PNG color_type={color_type}")
    bpp = channels_by_type[color_type]

    try:
        raw_pixels = zlib.decompress(b"".join(idat_parts))
    except zlib.error as err:
        raise RuntimeError(f"[{label}] Corrupted PNG IDAT zlib stream in {path}: {err}") from err

    stride = width * bpp
    expected_len = height * (1 + stride)
    if len(raw_pixels) != expected_len:
        raise RuntimeError(
            f"[{label}] Decompressed IDAT size mismatch: got {len(raw_pixels)}, expected {expected_len}"
        )

    raw_mv = memoryview(raw_pixels)
    prev = bytearray(stride)
    step_x = max(1, width // 180)
    step_y = max(1, height // 320)
    y_content_lo = int(height * 0.12)
    y_content_hi = int(height * 0.90)

    luma_hist = [0] * 256
    rgb_buckets = {}
    content_luma_hist = [0] * 256
    content_rgb_buckets = {}
    total_samples = 0
    content_samples = 0

    for y in range(height):
        row_offset = y * (1 + stride)
        ftype = raw_pixels[row_offset]
        cur = _unfilter_scanline(ftype, raw_mv[row_offset + 1 : row_offset + 1 + stride], prev, bpp, stride)
        prev = cur

        if y % step_y != 0:
            continue
        in_content = y_content_lo <= y < y_content_hi
        for x in range(0, width, step_x):
            off = x * bpp
            if color_type == 6 or color_type == 2:
                r, g, b = cur[off], cur[off + 1], cur[off + 2]
            elif color_type == 0 or color_type == 4:
                r = g = b = cur[off]
            else:  # indexed color_type == 3
                idx = cur[off] * 3
                if palette is not None and idx + 3 <= len(palette):
                    r, g, b = palette[idx], palette[idx + 1], palette[idx + 2]
                else:
                    r = g = b = cur[off]

            luma = (77 * r + 150 * g + 29 * b) >> 8
            bucket = (r >> 5, g >> 5, b >> 5)
            luma_hist[luma] += 1
            rgb_buckets[bucket] = rgb_buckets.get(bucket, 0) + 1
            total_samples += 1
            if in_content:
                content_luma_hist[luma] += 1
                content_rgb_buckets[bucket] = content_rgb_buckets.get(bucket, 0) + 1
                content_samples += 1

    def summarize(hist, buckets, count):
        if count <= 0:
            return {
                "lumaMin": 0, "lumaMax": 0, "lumaSpan": 0, "lumaMean": 0.0,
                "lumaStd": 0.0, "entropyBits": 0.0, "darkRatio": 0.0, "lightRatio": 0.0,
                "nonDominantRatio": 0.0, "distinctBuckets": 0,
            }
        l_min = next(i for i, c in enumerate(hist) if c > 0)
        l_max = next(i for i in range(255, -1, -1) if hist[i] > 0)
        mean = sum(i * c for i, c in enumerate(hist)) / count
        var = sum(((i - mean) ** 2) * c for i, c in enumerate(hist)) / count
        std = math.sqrt(var)
        entropy = 0.0
        for c in buckets.values():
            p = c / count
            entropy -= p * math.log2(p)
        dark = sum(hist[:80]) / count
        light = sum(hist[176:]) / count
        max_bucket = max(buckets.values())
        non_dom = 1.0 - (max_bucket / count)
        # Significant buckets: at least 0.1% of sampled pixels
        sig_threshold = max(2, int(count * 0.001))
        distinct_sig = sum(1 for c in buckets.values() if c >= sig_threshold)
        return {
            "lumaMin": l_min,
            "lumaMax": l_max,
            "lumaSpan": l_max - l_min,
            "lumaMean": round(mean, 2),
            "lumaStd": round(std, 2),
            "entropyBits": round(entropy, 3),
            "darkRatio": round(dark, 4),
            "lightRatio": round(light, 4),
            "nonDominantRatio": round(non_dom, 4),
            "distinctBuckets": distinct_sig,
        }

    full_stats = summarize(luma_hist, rgb_buckets, total_samples)
    content_stats = summarize(content_luma_hist, content_rgb_buckets, content_samples)

    if full_stats["lumaSpan"] < 32 or full_stats["distinctBuckets"] < 2 or full_stats["nonDominantRatio"] < 0.005:
        raise RuntimeError(
            f"[{label}] Screenshot appears blank/solid color: {full_stats} (file={path})"
        )
    if (
        content_stats["lumaSpan"] < 32
        or content_stats["distinctBuckets"] < 2
        or content_stats["nonDominantRatio"] < 0.003
    ):
        raise RuntimeError(
            f"[{label}] Main content region (12%-90% Y) appears blank/solid dead screen: "
            f"{content_stats} (full={full_stats}, file={path})"
        )

    return {
        "file": path.name,
        "path": str(path),
        "fileBytes": len(data),
        "width": width,
        "height": height,
        "colorType": color_type,
        "bitDepth": bit_depth,
        **full_stats,
        "contentLumaSpan": content_stats["lumaSpan"],
        "contentNonDominantRatio": content_stats["nonDominantRatio"],
        "contentDistinctBuckets": content_stats["distinctBuckets"],
        "contentLumaStd": content_stats["lumaStd"],
    }


def dismiss_system_dialog_if_present(adb: AdbClient, nodes: list) -> bool:
    for btn_text in ("Wait", "等待", "OK", "确定", "Allow", "允许", "Got it", "知道了", "Close", "关闭"):
        # Only dismiss dialogs owned by Android system packages, never our own app.
        for n in nodes:
            if n["pkg"] in ("android", "com.android.systemui", "com.google.android.permissioncontroller", "com.android.permissioncontroller"):
                if n["text"].strip() == btn_text and n["clickable"]:
                    log(f"Dismissing system dialog button '{btn_text}' from {n['pkg']}")
                    adb.tap(n["cx"], n["cy"])
                    time.sleep(0.8)
                    return True
    return False


def wait_for_ui_condition(adb: AdbClient, xml_path: Path, predicate, timeout_sec: float, desc: str):
    deadline = time.monotonic() + timeout_sec
    last_nodes = []
    last_xml = ""
    while time.monotonic() < deadline:
        try:
            xml_text = adb.dump_ui_xml(xml_path)
            last_xml = xml_text
            nodes = parse_ui_nodes(xml_text)
            last_nodes = nodes
            if dismiss_system_dialog_if_present(adb, nodes):
                continue
            result = predicate(nodes)
            if result:
                return result, nodes
        except Exception as err:
            log(f"Transient UI poll error while waiting for {desc}: {err}")
        time.sleep(0.8)
    sample_texts = [node_label(n) for n in last_nodes if node_label(n)][:25]
    raise RuntimeError(
        f"Timed out after {timeout_sec:.0f}s waiting for {desc}. "
        f"Visible UI labels: {sample_texts}"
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
    """Sample live PIDs for `package`, merge into `tracked_pids`, and fail-closed on death/unexpected restart."""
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


def drive_eink_flow(
    adb: AdbClient,
    device: dict,
    out_dir: Path,
    work_dir: Path,
    server_url: str,
    password: str,
) -> dict:
    xml_path = work_dir / "ui.xml"
    screen_w, screen_h = device["screenWidth"], device["screenHeight"]
    cfg = FLAVOR_CONFIG["eink"]
    package = cfg["package"]
    tracked_app_pids: set[int] = set()
    last_live_pids: set[int] = set()

    log(f"Cold launching {cfg['main_activity']} ...")
    launch_metrics = adb.start_activity(cfg["main_activity"])
    log(
        f"Cold start metrics: launchState={launch_metrics['launchState'] or 'unknown'} "
        f"totalTimeMs={launch_metrics['coldStartTotalTimeMs']} "
        f"waitTimeMs={launch_metrics['coldStartWaitTimeMs']}"
    )
    observe_app_pids(adb, package, tracked_app_pids, last_live_pids, "eink:after_launch", wait_timeout_sec=10.0)

    # Stage 1: Server setup screen
    log("Waiting for E-Ink server setup screen ...")
    _, nodes = wait_for_ui_condition(
        adb,
        xml_path,
        lambda ns: find_node_by_text(ns, ["连接检测", "配置远端书库服务器", "服务器地址"]),
        timeout_sec=60.0,
        desc="E-Ink server setup screen",
    )
    observe_app_pids(adb, package, tracked_app_pids, last_live_pids, "eink:server_setup")

    edits = find_editable_nodes(nodes)
    url_field = edits[0] if edits else find_field_below_label(nodes, "服务器地址", screen_w, screen_h)
    if not url_field:
        raise RuntimeError("Could not locate server URL input field on E-Ink setup screen")
    log(f"Entering server URL {server_url} at ({url_field['cx']}, {url_field['cy']}) ...")
    enter_text_in_node(adb, url_field, server_url)

    # Re-dump to locate the connect button accurately; hide IME safely if it covers the button.
    adb.hide_keyboard_if_shown()
    xml_text = adb.dump_ui_xml(xml_path)
    nodes = parse_ui_nodes(xml_text)
    connect_btn = find_node_by_text(nodes, "连接检测")
    if connect_btn and connect_btn["bounds"][3] < screen_h - 40:
        log(f"Tapping '连接检测' at ({connect_btn['cx']}, {connect_btn['cy']}) ...")
        adb.tap(connect_btn["cx"], connect_btn["cy"])
    else:
        log("Submitting server URL via KEYCODE_ENTER ...")
        adb.keyevent("KEYCODE_ENTER")

    # Stage 2: Login screen
    log("Waiting for E-Ink login screen ...")
    _, nodes = wait_for_ui_condition(
        adb,
        xml_path,
        lambda ns: find_node_by_text(ns, ["登录书库", "用户名"]),
        timeout_sec=40.0,
        desc="E-Ink login screen",
    )
    observe_app_pids(adb, package, tracked_app_pids, last_live_pids, "eink:login_screen")

    edits = find_editable_nodes(nodes)
    if len(edits) >= 2:
        user_field, pass_field = edits[0], edits[1]
    else:
        user_field = find_field_below_label(nodes, "用户名", screen_w, screen_h)
        pass_field = find_field_below_label(nodes, "密码", screen_w, screen_h)
    if not user_field or not pass_field:
        raise RuntimeError(f"Could not locate username/password fields on E-Ink login screen (edits={len(edits)})")

    log("Entering credentials on E-Ink login screen ...")
    enter_text_in_node(adb, user_field, USERNAME)
    # Re-fetch nodes after username entry in case IME adjusted scroll position.
    nodes = parse_ui_nodes(adb.dump_ui_xml(xml_path))
    edits_after = find_editable_nodes(nodes)
    if len(edits_after) >= 2:
        pass_field = edits_after[1]
    else:
        pass_field = find_field_below_label(nodes, "密码", screen_w, screen_h) or pass_field
    enter_text_in_node(adb, pass_field, password)

    adb.hide_keyboard_if_shown()
    nodes = parse_ui_nodes(adb.dump_ui_xml(xml_path))
    login_btn = find_node_by_text(nodes, "登录", exact=True, prefer_bottom=True)
    if login_btn and login_btn["bounds"][3] < screen_h - 40:
        log(f"Tapping '登录' at ({login_btn['cx']}, {login_btn['cy']}) ...")
        adb.tap(login_btn["cx"], login_btn["cy"])
    else:
        log("Submitting login via KEYCODE_ENTER ...")
        adb.keyevent("KEYCODE_ENTER")
        time.sleep(1.5)
        nodes = parse_ui_nodes(adb.dump_ui_xml(xml_path))
        if find_node_by_text(nodes, "登录书库"):
            login_btn = find_node_by_text(nodes, "登录", exact=True, prefer_bottom=True)
            if login_btn:
                log(f"Retrying tap on '登录' at ({login_btn['cx']}, {login_btn['cy']}) ...")
                adb.tap(login_btn["cx"], login_btn["cy"])

    # Stage 3: Bookshelf rendered with fixture series
    log(f"Waiting for E-Ink bookshelf to render '{SERIES_TITLE}' ...")
    series_node, _ = wait_for_ui_condition(
        adb,
        xml_path,
        lambda ns: find_node_by_text(ns, SERIES_TITLE),
        timeout_sec=45.0,
        desc=f"E-Ink bookshelf showing '{SERIES_TITLE}'",
    )
    time.sleep(1.5)

    shot1_path = out_dir / "01-bookshelf.png"
    log(f"Capturing bookshelf screenshot -> {shot1_path}")
    adb.capture_screenshot(shot1_path)
    shot1_stats = verify_png_screenshot(shot1_path, "01-bookshelf")
    log(f"Bookshelf PNG verified: {shot1_stats['width']}x{shot1_stats['height']}, span={shot1_stats['lumaSpan']}, contentSpan={shot1_stats['contentLumaSpan']}")
    observe_app_pids(adb, package, tracked_app_pids, last_live_pids, "eink:bookshelf_rendered")

    # Stage 4: Series detail -> NativeReaderActivity
    log(f"Tapping series '{SERIES_TITLE}' at ({series_node['cx']}, {series_node['cy']}) ...")
    adb.tap(series_node["cx"], series_node["cy"])

    read_btn, _ = wait_for_ui_condition(
        adb,
        xml_path,
        lambda ns: find_node_by_text(ns, ["开始阅读", "继续阅读", BOOK_TITLE]),
        timeout_sec=30.0,
        desc="E-Ink series detail with read action",
    )
    log(f"Opening native reader via '{node_label(read_btn)}' at ({read_btn['cx']}, {read_btn['cy']}) ...")
    adb.tap(read_btn["cx"], read_btn["cy"])

    deadline = time.monotonic() + 30.0
    resumed = ""
    while time.monotonic() < deadline:
        resumed = adb.resumed_activity()
        if cfg["reader_activity_token"] in resumed:
            break
        time.sleep(0.6)
    if cfg["reader_activity_token"] not in resumed:
        raise RuntimeError(f"NativeReaderActivity did not become active (resumed='{resumed}')")
    log(f"NativeReaderActivity active: {resumed}")

    # Wait for page decode & render to finish (no loading or error overlay).
    time.sleep(3.5)
    try:
        reader_nodes = parse_ui_nodes(adb.dump_ui_xml(xml_path))
        err_node = find_node_by_text(reader_nodes, ["加载失败", "无法创建临时图片缓存", "重试"])
        if err_node:
            raise RuntimeError(f"NativeReaderActivity displayed error overlay: '{node_label(err_node)}'")
    except RuntimeError:
        raise
    except Exception:
        pass

    shot2_path = out_dir / "02-reader.png"
    log(f"Capturing native reader screenshot -> {shot2_path}")
    adb.capture_screenshot(shot2_path)
    shot2_stats = verify_png_screenshot(shot2_path, "02-reader")
    log(f"Reader PNG verified: {shot2_stats['width']}x{shot2_stats['height']}, span={shot2_stats['lumaSpan']}, contentSpan={shot2_stats['contentLumaSpan']}")
    observe_app_pids(adb, package, tracked_app_pids, last_live_pids, "eink:reader_rendered")

    # Trigger one page turn tap to exercise paging & JNI resample path under real Android runtime.
    adb.tap(int(screen_w * 0.18), int(screen_h * 0.50))
    time.sleep(1.5)
    observe_app_pids(adb, package, tracked_app_pids, last_live_pids, "eink:after_page_turn")

    return {
        "launch": launch_metrics,
        "screenshots": [shot1_stats, shot2_stats],
        "finalActivity": adb.resumed_activity(),
        "pageTurnTriggered": True,
        "trackedAppPids": sorted(tracked_app_pids),
        "lastLivePids": sorted(last_live_pids),
    }


def drive_standard_flow(
    adb: AdbClient,
    device: dict,
    out_dir: Path,
    work_dir: Path,
    server_url: str,
    password: str,
) -> dict:
    xml_path = work_dir / "ui.xml"
    screen_w, screen_h = device["screenWidth"], device["screenHeight"]
    cfg = FLAVOR_CONFIG["standard"]
    package = cfg["package"]
    tracked_app_pids: set[int] = set()
    last_live_pids: set[int] = set()

    log(f"Cold launching {cfg['main_activity']} ...")
    launch_metrics = adb.start_activity(cfg["main_activity"])
    log(
        f"Cold start metrics: launchState={launch_metrics['launchState'] or 'unknown'} "
        f"totalTimeMs={launch_metrics['coldStartTotalTimeMs']} "
        f"waitTimeMs={launch_metrics['coldStartWaitTimeMs']}"
    )
    observe_app_pids(adb, package, tracked_app_pids, last_live_pids, "standard:after_launch", wait_timeout_sec=10.0)

    # Stage 1: Native bootstrap remote server screen
    log("Waiting for Standard bootstrap screen ...")
    _, nodes = wait_for_ui_condition(
        adb,
        xml_path,
        lambda ns: find_node_by_text(ns, ["连接服务器", "连接远程服务器"]),
        timeout_sec=45.0,
        desc="Standard bootstrap screen",
    )
    observe_app_pids(adb, package, tracked_app_pids, last_live_pids, "standard:bootstrap_screen")
    edits = find_editable_nodes(nodes)
    if not edits:
        raise RuntimeError("Could not find server URL EditText on Standard bootstrap screen")
    log(f"Entering server URL {server_url} ...")
    enter_text_in_node(adb, edits[0], server_url)

    adb.hide_keyboard_if_shown()
    nodes = parse_ui_nodes(adb.dump_ui_xml(xml_path))
    connect_btn = find_node_by_text(nodes, "连接服务器")
    if not connect_btn:
        raise RuntimeError("Could not find '连接服务器' button on Standard bootstrap screen")
    log(f"Tapping '连接服务器' at ({connect_btn['cx']}, {connect_btn['cy']}) ...")
    adb.tap(connect_btn["cx"], connect_btn["cy"])

    # Stage 2: WebView SPA /login (handle legacy WebView bypass prompt if any)
    log("Waiting for WebView SPA login form ...")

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
        adb, xml_path, login_or_bypass, timeout_sec=50.0, desc="WebView SPA login form"
    )
    observe_app_pids(adb, package, tracked_app_pids, last_live_pids, "standard:after_connect")
    if kind == "bypass":
        log("Dismissing legacy WebView warning via '仍尝试继续打开' ...")
        adb.tap(payload["cx"], payload["cy"])
        (kind, payload), _ = wait_for_ui_condition(
            adb, xml_path, login_or_bypass, timeout_sec=40.0, desc="WebView SPA login form after bypass"
        )

    if kind == "login":
        edits, _ = payload
        log("Entering credentials in WebView SPA login form ...")
        enter_text_in_node(adb, edits[0], USERNAME)
        nodes = parse_ui_nodes(adb.dump_ui_xml(xml_path))
        edits_after = find_editable_nodes(nodes)
        pass_node = edits_after[1] if len(edits_after) >= 2 else edits[1]
        enter_text_in_node(adb, pass_node, password)

        adb.hide_keyboard_if_shown()
        nodes = parse_ui_nodes(adb.dump_ui_xml(xml_path))
        submit_btn = find_node_by_text(nodes, "登录", exact=True, prefer_bottom=True)
        if submit_btn and submit_btn["bounds"][3] < screen_h - 40:
            log(f"Tapping WebView '登录' at ({submit_btn['cx']}, {submit_btn['cy']}) ...")
            adb.tap(submit_btn["cx"], submit_btn["cy"])
        else:
            log("Submitting WebView login via KEYCODE_ENTER ...")
            adb.keyevent("KEYCODE_ENTER")
            time.sleep(1.5)
            nodes = parse_ui_nodes(adb.dump_ui_xml(xml_path))
            submit_btn = find_node_by_text(nodes, "登录", exact=True, prefer_bottom=True)
            if submit_btn and not find_node_by_text(nodes, SERIES_TITLE):
                adb.tap(submit_btn["cx"], submit_btn["cy"])

    # Stage 3: WebView Bookshelf showing fixture series
    log(f"Waiting for WebView bookshelf to render '{SERIES_TITLE}' ...")
    series_node, _ = wait_for_ui_condition(
        adb,
        xml_path,
        lambda ns: find_node_by_text(ns, SERIES_TITLE),
        timeout_sec=50.0,
        desc=f"Standard WebView bookshelf showing '{SERIES_TITLE}'",
    )
    time.sleep(1.5)

    shot1_path = out_dir / "01-bookshelf.png"
    log(f"Capturing bookshelf screenshot -> {shot1_path}")
    adb.capture_screenshot(shot1_path)
    shot1_stats = verify_png_screenshot(shot1_path, "01-bookshelf")
    log(f"Bookshelf PNG verified: {shot1_stats['width']}x{shot1_stats['height']}, span={shot1_stats['lumaSpan']}, contentSpan={shot1_stats['contentLumaSpan']}")
    observe_app_pids(adb, package, tracked_app_pids, last_live_pids, "standard:bookshelf_rendered")

    # Stage 4: Open series detail -> launch NativeReaderActivity via ReaderLaunchInterceptor
    log(f"Tapping series '{SERIES_TITLE}' at ({series_node['cx']}, {series_node['cy']}) ...")
    adb.tap(series_node["cx"], series_node["cy"])

    read_btn, _ = wait_for_ui_condition(
        adb,
        xml_path,
        lambda ns: find_node_by_text(ns, ["开始阅读", "继续阅读", "立即在线阅读", BOOK_TITLE]),
        timeout_sec=35.0,
        desc="Standard series detail with read action",
    )
    log(f"Opening native reader via '{node_label(read_btn)}' at ({read_btn['cx']}, {read_btn['cy']}) ...")
    adb.tap(read_btn["cx"], read_btn["cy"])

    deadline = time.monotonic() + 30.0
    resumed = ""
    while time.monotonic() < deadline:
        resumed = adb.resumed_activity()
        if cfg["reader_activity_token"] in resumed:
            break
        time.sleep(0.6)
    if cfg["reader_activity_token"] not in resumed:
        raise RuntimeError(f"NativeReaderActivity did not become active (resumed='{resumed}')")
    log(f"NativeReaderActivity active: {resumed}")

    time.sleep(3.5)
    try:
        reader_nodes = parse_ui_nodes(adb.dump_ui_xml(xml_path))
        err_node = find_node_by_text(reader_nodes, ["加载失败", "无法创建临时图片缓存", "重试"])
        if err_node:
            raise RuntimeError(f"NativeReaderActivity displayed error overlay: '{node_label(err_node)}'")
    except RuntimeError:
        raise
    except Exception:
        pass

    shot2_path = out_dir / "02-reader.png"
    log(f"Capturing native reader screenshot -> {shot2_path}")
    adb.capture_screenshot(shot2_path)
    shot2_stats = verify_png_screenshot(shot2_path, "02-reader")
    log(f"Reader PNG verified: {shot2_stats['width']}x{shot2_stats['height']}, span={shot2_stats['lumaSpan']}, contentSpan={shot2_stats['contentLumaSpan']}")
    observe_app_pids(adb, package, tracked_app_pids, last_live_pids, "standard:reader_rendered")

    # Trigger one page turn tap
    adb.tap(int(screen_w * 0.18), int(screen_h * 0.50))
    time.sleep(1.5)
    observe_app_pids(adb, package, tracked_app_pids, last_live_pids, "standard:after_page_turn")

    return {
        "launch": launch_metrics,
        "screenshots": [shot1_stats, shot2_stats],
        "finalActivity": adb.resumed_activity(),
        "pageTurnTriggered": True,
        "trackedAppPids": sorted(tracked_app_pids),
        "lastLivePids": sorted(last_live_pids),
    }


def _is_uiautomator_cli_teardown_fatal(lines: list[str], idx: int, package: str) -> bool:
    """Return True only for AOSP `uiautomator dump` CLI teardown races outside the app under test."""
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
            proc_name = m_proc.group(1).strip()
            return proc_name in ("", "null", "(null)", "com.android.commands.uiautomator")
    # Android 14+ bare CLI app_process (`uiautomator dump`) omits `Process:` and logs only
    # `AndroidRuntime: PID: <pid>` while shutting down its VM during an incoming accessibility callback.
    has_bare_pid = any(re.search(r"AndroidRuntime:\s*PID:\s*\d+\s*$", follow) for follow in window)
    has_a11y_marker = any(
        tok in joined
        for tok in (
            "android.app.UiAutomation",
            "com.android.commands.uiautomator",
            "android.accessibilityservice.",
            "android.view.accessibility.Accessibility",
        )
    )
    if has_bare_pid and has_a11y_marker:
        return True
    if pid is not None:
        prev_same_pid = []
        for prev in lines[max(0, idx - 25) : idx]:
            m_ppid = re.match(r"^\d{2}-\d{2}\s+\d{2}:\d{2}:\d{2}\.\d+\s+(\d+)\s+\d+\s+", prev)
            if m_ppid and m_ppid.group(1) == pid:
                prev_same_pid.append(prev)
        prev_joined = "\n".join(prev_same_pid)
        if "AccessibilityNodeInfoDumper" in prev_joined or "AndroidRuntime: Shutting down VM" in prev_joined:
            return has_bare_pid or has_a11y_marker or not window
    return "android.app.UiAutomation" in joined or "com.android.commands.uiautomator" in joined or not window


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
    m = _TOMBSTONE_PID_RE.search(text)
    if m:
        return int(m.group(1))
    m = _EXPLICIT_PID_RE.search(text)
    if m:
        return int(m.group(1))
    m = _LIBC_INLINE_PID_RE.search(text)
    if m:
        return int(m.group(1))
    return None


def _app_symbol_keywords(package: str) -> tuple[str, ...]:
    kws = [
        "io.github.xjogger",
        "fakekomga115",
        "libmangaresample",
        "libgojni",
    ]
    if package and package.lower() not in kws:
        kws.insert(0, package.lower())
    return tuple(kws)


def _classify_external_crash(
    lines: list[str],
    idx: int,
    app_pid_set: set[int],
    app_keywords: tuple[str, ...],
) -> tuple[bool, int | None]:
    """Return (True, crash_pid) ONLY when Fail-Closed dual checks prove an unrelated external process crashed."""
    if not app_pid_set:
        return False, None

    header_pid, tag, msg = _parse_threadtime_line(lines[idx])
    dumper = _is_dumper_tag(tag)

    # If the emitting process itself is one of the tracked app PIDs, always fail.
    if header_pid is not None and header_pid in app_pid_set:
        return False, header_pid

    crash_pid: int | None = None
    extra_pids: set[int] = set()
    tombstone_header_lines: list[str] = []

    if dumper:
        # Tombstone dumper (DEBUG / crash_dump / tombstoned): header_pid is the dumper,
        # never the crashed process. Must locate explicit `pid: <N>` inside the current tombstone.
        preferred_pid: int | None = None
        fallback_pid: int | None = _extract_explicit_pid(msg)
        m_tomb = _TOMBSTONE_PID_RE.search(msg)
        if m_tomb:
            preferred_pid = int(m_tomb.group(1))
        if fallback_pid is not None:
            extra_pids.add(fallback_pid)

        # Scan backward within the same tombstone (up to 35 lines, stop at `*** *** ***` inclusive).
        back_start = max(0, idx - 35)
        for j in range(idx - 1, back_start - 1, -1):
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

        if preferred_pid is None and fallback_pid is None:
            # Fallback: scan forward up to 15 lines in the same tombstone in case of truncated head.
            fwd_end = min(len(lines), idx + 16)
            for j in range(idx + 1, fwd_end):
                lp, _ltag, lmsg = _parse_threadtime_line(lines[j])
                if header_pid is not None:
                    if lp is not None and lp != header_pid:
                        continue
                elif lp is not None:
                    continue
                if "*** *** ***" in lmsg:
                    break
                mt = _TOMBSTONE_PID_RE.search(lmsg)
                if mt:
                    p = int(mt.group(1))
                    extra_pids.add(p)
                    preferred_pid = p
                    break
                found = _extract_explicit_pid(lmsg)
                if found is not None:
                    extra_pids.add(found)
                    fallback_pid = found
                    break

        crash_pid = preferred_pid if preferred_pid is not None else fallback_pid
    else:
        explicit_pid = _extract_explicit_pid(msg)
        if explicit_pid is None:
            # Check immediate follow-up lines (e.g. `AndroidRuntime: Process: ..., PID: 1234` or `PID: 1234`).
            for j in range(idx + 1, min(len(lines), idx + 6)):
                lp, _ltag, lmsg = _parse_threadtime_line(lines[j])
                if header_pid is not None:
                    if lp is not None and lp != header_pid:
                        continue
                elif lp is not None:
                    continue
                found = _extract_explicit_pid(lmsg)
                if found is not None:
                    explicit_pid = found
                    break
        if explicit_pid is None:
            # Check closely preceding lines (e.g. `UnsatisfiedLinkError` logged after `PID: 1234`).
            for j in range(idx - 1, max(-1, idx - 6), -1):
                lp, _ltag, lmsg = _parse_threadtime_line(lines[j])
                if header_pid is not None:
                    if lp is not None and lp != header_pid:
                        continue
                elif lp is not None:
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

    # Build context window `lines[max(0, idx - 5) : min(len(lines), idx + 30)]` scoped to
    # crash-associated lines (same header_pid, same crash_pid, non-threadtime lines, tombstone
    # dumper lines, or explicit `pid <crash_pid>` references) plus tombstone header lines.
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

    window_lower = "\n".join(window_lines).lower()
    if any(kw in window_lower for kw in app_keywords):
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
    checks = {
        "fatalExceptions": [],
        "unsatisfiedLinkErrors": [],
        "fatalSignalCount": [],
        "sigsegvCount": [],
        "backtraceCount": [],
        "anrCount": [],
    }
    ignored_uiautomation = 0
    ignored_external_fatals = 0
    app_pid_set = {int(p) for p in app_pids if int(p) > 0} if app_pids is not None else None
    app_keywords = _app_symbol_keywords(package)
    last_ignored_by_key: dict[tuple[int | None, str], int] = {}

    for idx, ln in enumerate(lines):
        if anr_re.search(ln):
            checks["anrCount"].append(ln)

        matched_categories = []
        if "FATAL EXCEPTION" in ln:
            matched_categories.append("fatalExceptions")
        if "UnsatisfiedLinkError" in ln:
            matched_categories.append("unsatisfiedLinkErrors")
        if "Fatal signal" in ln:
            matched_categories.append("fatalSignalCount")
        if "SIGSEGV" in ln:
            matched_categories.append("sigsegvCount")
        if "backtrace:" in ln:
            matched_categories.append("backtraceCount")

        if not matched_categories:
            continue

        if app_pid_set is None:
            # Backward-compatible mode for legacy callers without app_pids.
            for cat in matched_categories:
                if cat == "fatalExceptions" and _is_uiautomator_cli_teardown_fatal(lines, idx, package):
                    ignored_uiautomation += 1
                    ignored_external_fatals += 1
                else:
                    checks[cat].append(ln)
            continue

        is_external, crash_pid = _classify_external_crash(lines, idx, app_pid_set, app_keywords)
        if not is_external:
            for cat in matched_categories:
                checks[cat].append(ln)
            continue

        is_java = "fatalExceptions" in matched_categories or "unsatisfiedLinkErrors" in matched_categories
        event_kind = "java" if is_java else "native"
        event_key = (crash_pid, event_kind)
        prev_idx = last_ignored_by_key.get(event_key)
        if prev_idx is None or idx - prev_idx > 60:
            ignored_external_fatals += 1
            if "fatalExceptions" in matched_categories and (
                "FATAL EXCEPTION: UiAutomation" in ln or _is_uiautomator_cli_teardown_fatal(lines, idx, package)
            ):
                ignored_uiautomation += 1
        last_ignored_by_key[event_key] = idx

    failures = {k: v[:10] for k, v in checks.items() if v}
    if failures:
        excerpt = "\n".join(f"  {k} ({len(checks[k])}):\n    " + "\n    ".join(v) for k, v in failures.items())
        raise RuntimeError(f"Crash/ANR indicators detected in logcat:\n{excerpt}")

    return {
        "totalLines": len(lines),
        "fatalExceptions": 0,
        "ignoredUiAutomationFatals": ignored_uiautomation,
        "ignoredExternalProcessFatals": ignored_external_fatals,
        "unsatisfiedLinkErrors": 0,
        "fatalSignalCount": 0,
        "sigsegvCount": 0,
        "backtraceCount": 0,
        "anrCount": 0,
        "tailFile": str(tail_path),
    }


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


def run_self_tests() -> int:
    class SmokeHelperTests(unittest.TestCase):
        def test_parse_am_start_output_full_and_api23(self) -> None:
            out_a14 = (
                "Starting: Intent { cmp=io.github.xjogger.mangaalpha/io.github.xjogger.fakekomga115.MainActivity }\n"
                "Status: ok\n"
                "LaunchState: COLD\n"
                "Activity: io.github.xjogger.mangaalpha/io.github.xjogger.fakekomga115.MainActivity\n"
                "TotalTime: 842\n"
                "WaitTime: 879\n"
                "Complete\n"
            )
            parsed = parse_am_start_output(out_a14)
            self.assertEqual(parsed["status"], "ok")
            self.assertEqual(parsed["launchState"], "COLD")
            self.assertEqual(parsed["coldStartTotalTimeMs"], 842)
            self.assertEqual(parsed["coldStartWaitTimeMs"], 879)
            self.assertIsNone(parsed["thisTimeMs"])

            out_a23 = (
                "Starting: Intent { cmp=io.github.xjogger.mangaalpha.eink/.EinkBookshelfActivity }\r\n"
                "Status: ok\r\n"
                "Activity: io.github.xjogger.mangaalpha.eink/.EinkBookshelfActivity\r\n"
                "ThisTime: 510\r\n"
                "TotalTime: 510\r\n"
                "WaitTime: 545\r\n"
                "Complete\r\n"
            )
            parsed23 = parse_am_start_output(out_a23)
            self.assertEqual(parsed23["launchState"], "")
            self.assertEqual(parsed23["coldStartTotalTimeMs"], 510)
            self.assertEqual(parsed23["coldStartWaitTimeMs"], 545)
            self.assertEqual(parsed23["thisTimeMs"], 510)

            parsed_empty = parse_am_start_output("")
            self.assertEqual(parsed_empty["launchState"], "")
            self.assertIsNone(parsed_empty["coldStartTotalTimeMs"])
            self.assertIsNone(parsed_empty["coldStartWaitTimeMs"])

        def test_start_activity_returns_parsed_metrics_and_detects_error(self) -> None:
            client = AdbClient("emulator-5554")

            def fake_ok(*args, **kwargs):
                return subprocess.CompletedProcess(
                    args,
                    0,
                    stdout="Status: ok\nLaunchState: COLD\nTotalTime: 615\nWaitTime: 640\nComplete\n",
                    stderr="",
                )

            client.shell = fake_ok
            metrics = client.start_activity("pkg/.MainActivity")
            self.assertEqual(metrics["launchState"], "COLD")
            self.assertEqual(metrics["coldStartTotalTimeMs"], 615)
            self.assertEqual(metrics["coldStartWaitTimeMs"], 640)

            def fake_err(*args, **kwargs):
                return subprocess.CompletedProcess(
                    args, 0, stdout="Error: Activity class {pkg/.Missing} does not exist.\n", stderr=""
                )

            client.shell = fake_err
            with self.assertRaises(RuntimeError):
                client.start_activity("pkg/.Missing")

        def test_prepare_screen_enables_accessibility_and_disables_animations(self) -> None:
            client = AdbClient("127.0.0.1:5555")
            calls = []

            def fake_shell(*args, **kwargs):
                calls.append((args, kwargs.get("check", True)))
                return subprocess.CompletedProcess(args, 0, stdout="", stderr="")

            client.shell = fake_shell
            client.prepare_screen(1080, 1920)
            self.assertEqual(
                calls[:4],
                [
                    (("settings", "put", "secure", "accessibility_enabled", "1"), False),
                    (("settings", "put", "global", "window_animation_scale", "0"), False),
                    (("settings", "put", "global", "transition_animation_scale", "0"), False),
                    (("settings", "put", "global", "animator_duration_scale", "0"), False),
                ],
            )
            self.assertEqual(calls[4], (("input", "keyevent", "KEYCODE_WAKEUP"), False))
            self.assertEqual(calls[5], (("wm", "dismiss-keyguard"), False))

        def test_analyze_logcat_clean_and_fatal_signal_detection(self) -> None:
            pkg = "io.github.xjogger.mangaalpha.eink"
            with tempfile.TemporaryDirectory(prefix="ma-emu-self-test-") as td:
                tail = Path(td) / "logcat-tail.txt"
                clean_log = (
                    "04-12 10:00:00.001  1000  1000 I ActivityTaskManager: Displayed io.github.xjogger.mangaalpha.eink/.EinkBookshelfActivity: +450ms\n"
                    "04-12 10:00:01.000  1234  1234 E ActivityManager: ANR in com.unrelated.app\n"
                )
                stats = analyze_logcat(clean_log, pkg, tail)
                self.assertEqual(stats["fatalSignalCount"], 0)
                self.assertEqual(stats["sigsegvCount"], 0)
                self.assertEqual(stats["anrCount"], 0)
                self.assertEqual(stats["ignoredUiAutomationFatals"], 0)
                self.assertEqual(stats["totalLines"], 2)

                uiauto_teardown = (
                    clean_log
                    + "12-12 18:51:33.775  2686  2763 E AndroidRuntime: FATAL EXCEPTION: UiAutomation\n"
                    + "12-12 18:51:33.775  2686  2763 E AndroidRuntime: Process: (null), PID: 2686\n"
                    + "12-12 18:51:33.775  2686  2763 E AndroidRuntime: java.lang.RuntimeException: android.os.DeadObjectException\n"
                    + "12-12 18:51:33.775  2686  2763 E AndroidRuntime: \tat android.app.UiAutomation$IAccessibilityServiceClientImpl.onAccessibilityEvent(UiAutomation.java:1620)\n"
                )
                u_stats = analyze_logcat(uiauto_teardown, pkg, tail)
                self.assertEqual(u_stats["fatalExceptions"], 0)
                self.assertEqual(u_stats["ignoredUiAutomationFatals"], 1)

                uiauto_api34_bare_pid = (
                    clean_log
                    + "12-13 17:24:11.040  2631  2631 W AccessibilityNodeInfoDumper: Fetch time: 10ms\n"
                    + "12-13 17:24:11.042  2631  2631 D AndroidRuntime: Shutting down VM\n"
                    + "12-13 17:24:11.042  2631  2711 E AndroidRuntime: FATAL EXCEPTION: UiAutomation\n"
                    + "12-13 17:24:11.042  2631  2711 E AndroidRuntime: PID: 2631\n"
                    + "12-13 17:24:11.042  2631  2711 E AndroidRuntime: java.lang.RuntimeException: Bad file descriptor\n"
                    + "12-13 17:24:11.042  2631  2711 E AndroidRuntime: \tat android.accessibilityservice.AccessibilityService$IAccessibilityServiceClientWrapper.lambda$onAccessibilityEvent$2(AccessibilityService.java:2925)\n"
                )
                u34_stats = analyze_logcat(uiauto_api34_bare_pid, pkg, tail)
                self.assertEqual(u34_stats["fatalExceptions"], 0)
                self.assertEqual(u34_stats["ignoredUiAutomationFatals"], 1)

                uiauto_in_app = (
                    clean_log
                    + "12-12 18:51:33.775  2502  2510 E AndroidRuntime: FATAL EXCEPTION: UiAutomation\n"
                    + f"12-12 18:51:33.775  2502  2510 E AndroidRuntime: Process: {pkg}, PID: 2502\n"
                )
                with self.assertRaises(RuntimeError):
                    analyze_logcat(uiauto_in_app, pkg, tail)

                for label, bad_line in (
                    ("sigill_fatal_signal", "04-12 10:00:02.000  2000  2000 F libc    : Fatal signal 4 (SIGILL), code 1 (ILL_ILLOPC), fault addr 0x1234"),
                    ("sigabrt_fatal_signal", "04-12 10:00:02.100  2000  2000 F libc    : Fatal signal 6 (SIGABRT), code -1 (SI_QUEUE) in tid 2000"),
                    ("fatal_exception", "04-12 10:00:02.200  2000  2000 E AndroidRuntime: FATAL EXCEPTION: main"),
                    ("unsatisfied_link", "04-12 10:00:02.300  2000  2000 E AndroidRuntime: java.lang.UnsatisfiedLinkError: dlopen failed"),
                    ("sigsegv", "04-12 10:00:02.400  2000  2000 F DEBUG   : signal 11 (SIGSEGV), code 1"),
                    ("backtrace", "04-12 10:00:02.500  2000  2000 F DEBUG   : backtrace:"),
                    ("pkg_anr", f"04-12 10:00:02.600  1000  1000 E ActivityManager: ANR in {pkg} (reason)"),
                ):
                    with self.subTest(case=label):
                        with self.assertRaises(RuntimeError) as ctx:
                            analyze_logcat(clean_log + bad_line + "\n", pkg, tail)
                        if "fatal_signal" in label:
                            self.assertIn("fatalSignalCount", str(ctx.exception))

        def test_png_verification_and_ui_node_parsing(self) -> None:
            with tempfile.TemporaryDirectory(prefix="ma-emu-png-test-") as td:
                valid_png = Path(td) / "valid.png"
                valid_png.write_bytes(make_comic_page_png(1, width=320, height=480))
                stats = verify_png_screenshot(valid_png, "valid")
                self.assertEqual(stats["width"], 320)
                self.assertEqual(stats["height"], 480)
                self.assertGreaterEqual(stats["lumaSpan"], 32)

                # Construct a solid white 240x320 PNG that must be rejected as blank.
                w, h = 240, 320
                raw = b"".join(b"\x00" + (b"\xff\xff\xff" * w) for _ in range(h))

                def chunk(kind: bytes, payload: bytes) -> bytes:
                    return struct.pack(">I", len(payload)) + kind + payload + struct.pack(">I", zlib.crc32(kind + payload) & 0xFFFFFFFF)

                blank_bytes = (
                    b"\x89PNG\r\n\x1a\n"
                    + chunk(b"IHDR", struct.pack(">IIBBBBB", w, h, 8, 2, 0, 0, 0))
                    + chunk(b"IDAT", zlib.compress(raw))
                    + chunk(b"IEND", b"")
                )
                blank_png = Path(td) / "blank.png"
                blank_png.write_bytes(blank_bytes)
                with self.assertRaises(RuntimeError):
                    verify_png_screenshot(blank_png, "blank")

            sample_xml = (
                '<hierarchy rotation="0">'
                '<node text="" content-desc="" class="android.widget.EditText" package="pkg" '
                'clickable="true" focusable="true" editable="true" bounds="[40,200][1000,320]" />'
                '<node text="连接检测" content-desc="" class="android.widget.Button" package="pkg" '
                'clickable="true" focusable="true" bounds="[40,360][1000,480]" />'
                "</hierarchy>"
            )
            nodes = parse_ui_nodes(sample_xml)
            self.assertEqual(len(find_editable_nodes(nodes)), 1)
            btn = find_node_by_text(nodes, "连接检测")
            self.assertIsNotNone(btn)
            self.assertEqual(btn["cx"], 520)

        def test_sigterm_handler_executes_finally_and_cleans_subprocess(self) -> None:
            prev_int, prev_term = install_signal_handlers()
            reverse_removed = []
            child = None
            finally_ran = False
            caught_signum = None
            try:
                try:
                    child = subprocess.Popen(
                        [sys.executable, "-c", "import time; time.sleep(30)"],
                        stdout=subprocess.DEVNULL,
                        stderr=subprocess.DEVNULL,
                    )
                    os.kill(os.getpid(), signal.SIGTERM)
                except _TerminationSignal as sig_err:
                    caught_signum = sig_err.signum
                finally:
                    finally_ran = True
                    reverse_removed.append(12345)
                    if child is not None and child.poll() is None:
                        child.terminate()
                        try:
                            child.wait(timeout=5.0)
                        except subprocess.TimeoutExpired:
                            child.kill()
                            child.wait(timeout=5.0)
            finally:
                signal.signal(signal.SIGINT, prev_int)
                signal.signal(signal.SIGTERM, prev_term)

            self.assertEqual(caught_signum, signal.SIGTERM)
            self.assertTrue(finally_ran)
            self.assertEqual(reverse_removed, [12345])
            self.assertIsNotNone(child)
            self.assertIsNotNone(child.poll())

        def test_analyze_logcat_fail_closed_app_pid_match(self) -> None:
            pkg = "io.github.xjogger.mangaalpha.eink"
            with tempfile.TemporaryDirectory(prefix="ma-emu-pid-test-") as td:
                tail = Path(td) / "logcat-tail.txt"
                # 1. Java crash in tracked app PID even with zero package/JNI keywords in log.
                app_java_crash = (
                    "04-12 10:00:05.000  2502  2510 E AndroidRuntime: FATAL EXCEPTION: WorkerThread\n"
                    "04-12 10:00:05.000  2502  2510 E AndroidRuntime: PID: 2502\n"
                    "04-12 10:00:05.000  2502  2510 E AndroidRuntime: java.lang.IllegalStateException: opaque\n"
                )
                with self.assertRaises(RuntimeError) as ctx:
                    analyze_logcat(app_java_crash, pkg, tail, app_pids={2502})
                self.assertIn("fatalExceptions", str(ctx.exception))

                # 2. Native tombstone printed by crash_dump64 (PID 9876) for tracked app PID 2502
                #    with 14 register lines between `pid: 2502` and `backtrace:` and zero app symbols.
                regs = "".join(
                    f"04-12 10:00:06.050  9876  9876 F DEBUG   :     x{i} 0000000000000000\n"
                    for i in range(14)
                )
                app_tombstone = (
                    "04-12 10:00:06.050  9876  9876 F DEBUG   : *** *** *** *** *** *** *** *** *** *** *** *** *** *** *** ***\n"
                    "04-12 10:00:06.050  9876  9876 F DEBUG   : pid: 2502, tid: 2515, name: RenderThread  >>> /system/bin/app_process64 <<<\n"
                    + regs
                    + "04-12 10:00:06.051  9876  9876 F DEBUG   : backtrace:\n"
                    + "04-12 10:00:06.051  9876  9876 F DEBUG   :       #00 pc 0000000000012345  /system/lib64/libc.so\n"
                )
                with self.assertRaises(RuntimeError) as ctx2:
                    analyze_logcat(app_tombstone, pkg, tail, app_pids={2502})
                self.assertIn("backtraceCount", str(ctx2.exception))

        def test_analyze_logcat_fail_closed_symbol_fallback_for_untracked_pid(self) -> None:
            pkg = "io.github.xjogger.mangaalpha"
            with tempfile.TemporaryDirectory(prefix="ma-emu-sym-test-") as td:
                tail = Path(td) / "logcat-tail.txt"
                cases = (
                    (
                        "early_app_pkg_java_crash",
                        "04-12 10:00:02.000  7777  7780 E AndroidRuntime: FATAL EXCEPTION: main\n"
                        "04-12 10:00:02.000  7777  7780 E AndroidRuntime: Process: io.github.xjogger.mangaalpha:worker, PID: 7777\n"
                        "04-12 10:00:02.000  7777  7780 E AndroidRuntime: java.lang.RuntimeException: early boom\n",
                    ),
                    (
                        "fakekomga115_stack_frame",
                        "04-12 10:00:02.000  7778  7781 E AndroidRuntime: FATAL EXCEPTION: main\n"
                        "04-12 10:00:02.000  7778  7781 E AndroidRuntime: PID: 7778\n"
                        "04-12 10:00:02.000  7778  7781 E AndroidRuntime: \tat io.github.xjogger.fakekomga115.MainActivity.onCreate(MainActivity.kt:42)\n",
                    ),
                    (
                        "libmangaresample_jni_tombstone",
                        "04-12 10:00:02.000  7779  7782 F libc    : Fatal signal 11 (SIGSEGV), code 1 (SEGV_MAPERR), fault addr 0x0 in tid 7782, pid 7779\n"
                        "04-12 10:00:02.050  9876  9876 F DEBUG   : *** *** *** *** *** *** *** *** *** *** *** *** *** *** *** ***\n"
                        "04-12 10:00:02.050  9876  9876 F DEBUG   : pid: 7779, tid: 7782, name: worker  >>> com.unknown.proc <<<\n"
                        "04-12 10:00:02.050  9876  9876 F DEBUG   : signal 11 (SIGSEGV), code 1 (SEGV_MAPERR), fault addr 0x0\n"
                        "04-12 10:00:02.051  9876  9876 F DEBUG   : backtrace:\n"
                        "04-12 10:00:02.051  9876  9876 F DEBUG   :       #00 pc 0000000000012345  /data/app/lib/arm64/libmangaresample.so\n",
                    ),
                    (
                        "libgojni_unsatisfied_link",
                        "04-12 10:00:02.300  7780  7780 E AndroidRuntime: java.lang.UnsatisfiedLinkError: dlopen failed: library \"libgojni.so\" not found\n",
                    ),
                    (
                        "package_anr_from_system_server",
                        f"04-12 10:00:02.600  1000  1000 E ActivityManager: ANR in {pkg} (Input dispatching timed out)\n",
                    ),
                )
                for label, log_text in cases:
                    with self.subTest(case=label):
                        with self.assertRaises(RuntimeError):
                            analyze_logcat(log_text, pkg, tail, app_pids={2502})

        def test_analyze_logcat_fail_closed_empty_app_pids_and_missing_crash_pid(self) -> None:
            pkg = "io.github.xjogger.mangaalpha.eink"
            with tempfile.TemporaryDirectory(prefix="ma-emu-fc-test-") as td:
                tail = Path(td) / "logcat-tail.txt"
                external_gms = (
                    "12-13 17:24:15.100  3100  3150 E AndroidRuntime: FATAL EXCEPTION: AsyncTask #1\n"
                    "12-13 17:24:15.100  3100  3150 E AndroidRuntime: Process: com.google.android.gms, PID: 3100\n"
                    "12-13 17:24:15.100  3100  3150 E AndroidRuntime: java.lang.IllegalStateException: gms crash\n"
                )
                # Empty set `set()` must never exempt any fatal (distinct from `app_pids=None`).
                with self.assertRaises(RuntimeError):
                    analyze_logcat(external_gms, pkg, tail, app_pids=set())

                # Non-threadtime crash with no PID: must fail-closed even when app_pids is populated.
                no_pid_crash = (
                    "04-12 10:00:00.001  1000  1000 I ActivityManager: unrelated line\n"
                    "E AndroidRuntime: FATAL EXCEPTION: main\n"
                    "E AndroidRuntime: java.lang.RuntimeException: no pid header\n"
                )
                with self.assertRaises(RuntimeError):
                    analyze_logcat(no_pid_crash, pkg, tail, app_pids={2502})

                # Bare DEBUG tombstone line without a `pid:` header must fail-closed (never trust dumper PID).
                bare_debug = "04-12 10:00:02.500  9876  9876 F DEBUG   : backtrace:\n"
                with self.assertRaises(RuntimeError):
                    analyze_logcat(bare_debug, pkg, tail, app_pids={2502})

        def test_analyze_logcat_ignores_unrelated_external_process_fatals(self) -> None:
            pkg = "io.github.xjogger.mangaalpha.eink"
            with tempfile.TemporaryDirectory(prefix="ma-emu-ext-test-") as td:
                tail = Path(td) / "logcat-tail.txt"
                # Include interleaved normal ActivityTaskManager log containing `<package>` AND `+450ms`
                # right next to external crashes (including PID 450) to prove zero false collision.
                mixed_external_log = (
                    f"04-12 10:00:00.001  1000  1000 I ActivityTaskManager: Displayed {pkg}/.EinkBookshelfActivity: +450ms\n"
                    "12-13 17:24:11.040  2631  2631 W AccessibilityNodeInfoDumper: Fetch time: 10ms\n"
                    "12-13 17:24:11.042  2631  2631 D AndroidRuntime: Shutting down VM\n"
                    "12-13 17:24:11.042  2631  2711 E AndroidRuntime: FATAL EXCEPTION: UiAutomation\n"
                    "12-13 17:24:11.042  2631  2711 E AndroidRuntime: PID: 2631\n"
                    "12-13 17:24:11.042  2631  2711 E AndroidRuntime: java.lang.RuntimeException: Bad file descriptor\n"
                    "12-13 17:24:15.100   450   455 E AndroidRuntime: FATAL EXCEPTION: AsyncTask #1\n"
                    "12-13 17:24:15.100   450   455 E AndroidRuntime: Process: com.google.android.gms, PID: 450\n"
                    "12-13 17:24:15.100   450   455 E AndroidRuntime: java.lang.IllegalStateException: gms background crash\n"
                    "12-13 17:24:18.000  3333  3340 F libc    : Fatal signal 11 (SIGSEGV), code 1 (SEGV_MAPERR), fault addr 0x0 in tid 3340, pid 3333\n"
                    "12-13 17:24:18.050  9876  9876 F DEBUG   : *** *** *** *** *** *** *** *** *** *** *** *** *** *** *** ***\n"
                    "12-13 17:24:18.050  9876  9876 F DEBUG   : pid: 3333, tid: 3340, name: binder  >>> com.unrelated.daemon <<<\n"
                    "12-13 17:24:18.050  9876  9876 F DEBUG   : signal 11 (SIGSEGV), code 1 (SEGV_MAPERR), fault addr 0x0\n"
                    "12-13 17:24:18.051  9876  9876 F DEBUG   : backtrace:\n"
                    "12-13 17:24:18.051  9876  9876 F DEBUG   :       #00 pc 0000000000012345  /system/lib64/libbinder.so\n"
                )
                stats = analyze_logcat(mixed_external_log, pkg, tail, app_pids={2502})
                self.assertEqual(stats["fatalExceptions"], 0)
                self.assertEqual(stats["fatalSignalCount"], 0)
                self.assertEqual(stats["sigsegvCount"], 0)
                self.assertEqual(stats["backtraceCount"], 0)
                self.assertEqual(stats["ignoredUiAutomationFatals"], 1)
                self.assertEqual(stats["ignoredExternalProcessFatals"], 3)

        def test_observe_app_pids_tracks_survival_multiprocess_and_detects_death_or_restart(self) -> None:
            pkg = "io.github.xjogger.mangaalpha"
            client = AdbClient("emulator-5554")
            pid_sequence = [
                [2502],           # launch
                [2502],           # steady single process
                [2502, 2600],     # secondary process spawns while main survives
                [2502],           # secondary exits while main survives
                [3199],           # unexpected restart (disjoint PID -> must fail)
                [],               # unexpected death (empty -> must fail)
                [4100],           # explicit allow_restart=True -> must pass
            ]
            idx = 0

            def fake_find_pids(_package: str):
                nonlocal idx
                res = pid_sequence[idx]
                idx += 1
                return res

            client.find_pids = fake_find_pids
            tracked: set[int] = set()
            live: set[int] = set()

            self.assertEqual(observe_app_pids(client, pkg, tracked, live, "after_launch"), {2502})
            self.assertEqual(tracked, {2502})
            self.assertEqual(live, {2502})

            self.assertEqual(observe_app_pids(client, pkg, tracked, live, "bookshelf"), {2502})
            self.assertEqual(observe_app_pids(client, pkg, tracked, live, "webview_spawn"), {2502, 2600})
            self.assertEqual(tracked, {2502, 2600})
            self.assertEqual(live, {2502, 2600})

            self.assertEqual(observe_app_pids(client, pkg, tracked, live, "reader"), {2502})
            self.assertEqual(tracked, {2502, 2600})
            self.assertEqual(live, {2502})

            with self.assertRaises(RuntimeError) as restart_ctx:
                observe_app_pids(client, pkg, tracked, live, "after_page_turn")
            self.assertIn("after_page_turn", str(restart_ctx.exception))
            self.assertIn("restarted", str(restart_ctx.exception))
            self.assertIn(3199, tracked)

            with self.assertRaises(RuntimeError) as dead_ctx:
                observe_app_pids(client, pkg, tracked, live, "post_flow")
            self.assertIn("post_flow", str(dead_ctx.exception))
            self.assertIn("not running", str(dead_ctx.exception))

            self.assertEqual(
                observe_app_pids(client, pkg, tracked, live, "explicit_restart", allow_restart=True),
                {4100},
            )
            self.assertEqual(tracked, {2502, 2600, 3199, 4100})
            self.assertEqual(live, {4100})

        def test_find_pids_prefers_exact_ps_and_rejects_buggy_api23_pidof(self) -> None:
            pkg = "io.github.xjogger.mangaalpha.eink"
            client = AdbClient("emulator-5554")
            api23_ps_out = (
                "USER     PID   PPID  VSIZE  RSS     WCHAN    PC        NAME\n"
                "root      1     0     1234   567   SyS_epoll  00000000 S /init\n"
                "u0_a58    2896  1231  900000 45000 futex_wait 00000000 S io.github.xjogger.mangaalpha.eink\n"
                "u0_a58    2910  1231  800000 32000 futex_wait 00000000 S io.github.xjogger.mangaalpha.eink:worker\n"
                "u0_a59    2999  1231  800000 32000 futex_wait 00000000 S io.github.xjogger.mangaalpha.eink.other\n"
            )

            def fake_shell_api23(*args, **kwargs):
                if args == ("ps", "-A"):
                    return subprocess.CompletedProcess(args, 1, "", "bad pid '-A'")
                if args == ("ps",):
                    return subprocess.CompletedProcess(args, 0, api23_ps_out, "")
                if args[:1] == ("pidof",):
                    return subprocess.CompletedProcess(args, 0, "1 2 3 4 2896\n", "")
                return subprocess.CompletedProcess(args, 1, "", "")

            client.shell = fake_shell_api23
            self.assertEqual(client.find_pids(pkg), [2896, 2910])

            # If `ps` yields nothing and buggy API 23 `pidof` dumps PID 1, must fail closed to [].
            def fake_shell_buggy_pidof(*args, **kwargs):
                if args[:1] == ("ps",):
                    return subprocess.CompletedProcess(args, 1, "", "ps failed")
                if args[:1] == ("pidof",):
                    return subprocess.CompletedProcess(args, 0, "1 2 3 4 2896\n", "")
                return subprocess.CompletedProcess(args, 1, "", "")

            client.shell = fake_shell_buggy_pidof
            self.assertEqual(client.find_pids(pkg), [])

    suite = unittest.defaultTestLoader.loadTestsFromTestCase(SmokeHelperTests)
    result = unittest.TextTestRunner(verbosity=2).run(suite)
    return 0 if result.wasSuccessful() else 1


def main() -> int:
    if "--self-test" in sys.argv[1:]:
        return run_self_tests()

    parser = argparse.ArgumentParser()
    parser.add_argument("--apk", required=True)
    parser.add_argument("--flavor", required=True, choices=("standard", "eink"))
    parser.add_argument("--out-dir", required=True)
    parser.add_argument("--server-bin", required=True)
    parser.add_argument("--serial", required=True)
    parser.add_argument("--work-dir", required=True)
    parser.add_argument("--server-url", default="")
    args = parser.parse_args()

    prev_sigint, prev_sigterm = install_signal_handlers()

    started_at = time.monotonic()
    out_dir = Path(args.out_dir)
    work_dir = Path(args.work_dir)
    out_dir.mkdir(parents=True, exist_ok=True)
    cfg = FLAVOR_CONFIG[args.flavor]
    package = cfg["package"]

    adb = AdbClient(args.serial)
    device = {"serial": args.serial}
    used_reverse = False
    bind_port = 0
    server_proc = None
    server_log = None

    try:
        adb.wait_boot_ready()
        device = adb.device_info()
        log(
            f"Target device ready: serial={device['serial']} sdk={device['sdkInt']} "
            f"release={device['androidRelease']} abi={device['abi']} screen={device['screenWidth']}x{device['screenHeight']}"
        )

        port = find_free_port()
        bind_host, bind_port, device_server_url, net_mode, used_reverse = resolve_network(
            adb, port, args.server_url
        )
        host_server_url = f"http://127.0.0.1:{bind_port}"
        log(f"Network mode={net_mode}, bind={bind_host}:{bind_port}, device_url={device_server_url}")

        data_dir = work_dir / "data"
        lib_dir = work_dir / "library"
        data_dir.mkdir(parents=True, exist_ok=True)
        create_fixture_library(lib_dir)

        server_log_path = work_dir / "server.log"
        server_log = server_log_path.open("w", encoding="utf-8")
        password = f"Smoke{secrets.token_hex(4)}"

        server_proc = subprocess.Popen(
            [
                args.server_bin,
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
        log(f"Temporary mangaalpha server healthy at {host_server_url}")

        fixture_info = seed_server(host_server_url, lib_dir, password)
        log(f"Fixture seeded: seriesId={fixture_info['seriesId']} bookId={fixture_info['bookId']}")

        adb.install_apk(args.apk, package)
        adb.clear_app_data(package)
        adb.prepare_screen(device["screenWidth"], device["screenHeight"])
        adb.clear_logcat()

        if args.flavor == "eink":
            flow = drive_eink_flow(adb, device, out_dir, work_dir, device_server_url, password)
        else:
            flow = drive_standard_flow(adb, device, out_dir, work_dir, device_server_url, password)

        tracked_app_pids = {int(p) for p in (flow.get("trackedAppPids") or [])}
        last_live_pids = {int(p) for p in (flow.get("lastLivePids") or [])}
        alive_pids = sorted(
            observe_app_pids(adb, package, tracked_app_pids, last_live_pids, "post_flow_liveness")
        )
        log(f"Verified process alive: {package} alive_pids={alive_pids} tracked_pids={sorted(tracked_app_pids)}")

        logcat_text = adb.dump_logcat()
        logcat_stats = analyze_logcat(
            logcat_text,
            package,
            out_dir / "logcat-tail.txt",
            app_pids=tracked_app_pids,
        )
        log(
            f"Logcat clean ({logcat_stats['totalLines']} lines, "
            f"ignoredExternalProcessFatals={logcat_stats['ignoredExternalProcessFatals']}, "
            f"ignoredUiAutomationFatals={logcat_stats['ignoredUiAutomationFatals']}): "
            "0 FATAL EXCEPTION, 0 UnsatisfiedLinkError, 0 Fatal signal, 0 SIGSEGV, 0 backtrace, 0 ANR."
        )

        duration = round(time.monotonic() - started_at, 2)
        launch_info = flow.get("launch") or {}
        summary = {
            "status": "passed",
            "flavor": args.flavor,
            "package": package,
            "mainActivity": cfg["main_activity"],
            "apkPath": args.apk,
            "device": device,
            "network": {
                "mode": net_mode,
                "serverUrl": device_server_url,
            },
            "fixture": fixture_info,
            "launchState": launch_info.get("launchState") or "",
            "coldStartTotalTimeMs": launch_info.get("coldStartTotalTimeMs"),
            "coldStartWaitTimeMs": launch_info.get("coldStartWaitTimeMs"),
            "runtime": {
                "alivePids": alive_pids,
                "trackedAppPids": sorted(tracked_app_pids),
                "finalActivity": flow["finalActivity"],
                "pageTurnTriggered": flow["pageTurnTriggered"],
                "launchState": launch_info.get("launchState") or "",
                "coldStartTotalTimeMs": launch_info.get("coldStartTotalTimeMs"),
                "coldStartWaitTimeMs": launch_info.get("coldStartWaitTimeMs"),
            },
            "screenshots": flow["screenshots"],
            "logcat": logcat_stats,
            "durationSeconds": duration,
        }
        summary_path = out_dir / "smoke-summary.json"
        summary_path.write_text(json.dumps(summary, indent=2, ensure_ascii=False) + "\n", encoding="utf-8")
        log(f"ALL SMOKE CHECKS PASSED in {duration}s. Summary: {summary_path}")
        return 0
    except (_TerminationSignal, KeyboardInterrupt) as sig_err:
        signum = sig_err.signum if isinstance(sig_err, _TerminationSignal) else signal.SIGINT
        print(f"[smoke] Interrupted by signal {signum}; cleaning up...", file=sys.stderr, flush=True)
        return 128 + int(signum)
    except Exception as err:
        # Always preserve diagnostics and a structured failure summary before exiting.
        try:
            logcat_text = adb.dump_logcat()
            tail_lines = logcat_text.splitlines()[-4000:]
            (out_dir / "logcat-tail.txt").write_text("\n".join(tail_lines) + "\n", encoding="utf-8")
        except Exception:
            pass
        try:
            fail_shot = out_dir / "failure-screen.png"
            adb.capture_screenshot(fail_shot)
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
        try:
            fail_summary = {
                "status": "failed",
                "flavor": args.flavor,
                "package": package,
                "apkPath": args.apk,
                "device": device,
                "error": str(err),
                "durationSeconds": round(time.monotonic() - started_at, 2),
            }
            (out_dir / "smoke-summary.json").write_text(
                json.dumps(fail_summary, indent=2, ensure_ascii=False) + "\n", encoding="utf-8"
            )
        except Exception:
            pass
        print(f"[smoke] FAIL: {err}", file=sys.stderr, flush=True)
        return 1
    finally:
        # Ignore secondary signals during cleanup so teardown completes deterministically.
        signal.signal(signal.SIGINT, signal.SIG_IGN)
        signal.signal(signal.SIGTERM, signal.SIG_IGN)
        if used_reverse and bind_port > 0:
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
