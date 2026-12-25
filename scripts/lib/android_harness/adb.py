"""ADB command wrappers, device/network resolution, and graceful signal handling."""

from __future__ import annotations

import os
from pathlib import Path
import re
import shlex
import shutil
import signal
import subprocess
import time
from typing import Callable
from urllib.parse import urlsplit

DEFAULT_REMOTE_SHOT = "/data/local/tmp/ma_shot.png"
DEFAULT_REMOTE_UI_XML = "/data/local/tmp/ma_ui.xml"


class _TerminationSignal(BaseException):
    def __init__(self, signum: int):
        super().__init__(f"terminated by signal {signum}")
        self.signum = signum


TerminationSignal = _TerminationSignal


def install_signal_handlers():
    """Register SIGINT/SIGTERM handlers that raise _TerminationSignal so finally: cleans up."""
    prev_int = signal.getsignal(signal.SIGINT)
    prev_term = signal.getsignal(signal.SIGTERM)

    def _on_signal(signum, _frame):
        raise _TerminationSignal(signum)

    signal.signal(signal.SIGINT, _on_signal)
    signal.signal(signal.SIGTERM, _on_signal)
    return prev_int, prev_term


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


def resolve_adb_serial(
    explicit_serial: str = "",
    *,
    no_device_hint: str = "No online ADB device found. Start a device/emulator or pass --serial.",
) -> str:
    if not shutil.which("adb"):
        raise RuntimeError("Required command not found in PATH: adb")
    candidate = (explicit_serial or "").strip() or (os.environ.get("ANDROID_SERIAL") or "").strip()
    if candidate:
        return candidate
    out = run_cmd(["adb", "devices"], timeout=15, check=True).stdout or ""
    online = []
    for line in out.splitlines()[1:]:
        parts = line.split()
        if len(parts) >= 2 and parts[1] == "device":
            online.append(parts[0])
    if len(online) == 1:
        return online[0]
    if not online:
        raise RuntimeError(no_device_hint)
    raise RuntimeError(
        f"Multiple online ADB devices found ({' '.join(online)}). Specify --serial or ANDROID_SERIAL."
    )


def resolve_network(adb: "AdbClient", port: int, explicit_url: str = "") -> tuple[str, int, str, str, bool]:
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


class AdbClient:
    def __init__(
        self,
        serial: str,
        *,
        remote_shot: str = DEFAULT_REMOTE_SHOT,
        remote_ui_xml: str = DEFAULT_REMOTE_UI_XML,
        log_fn: Callable[[str], None] | None = None,
    ):
        self.serial = serial
        self.remote_shot = remote_shot
        self.remote_ui_xml = remote_ui_xml
        self._log_fn = log_fn

    def _log(self, msg: str) -> None:
        if self._log_fn is not None:
            self._log_fn(msg)

    def cmd(self, *args, timeout=60, check=True):
        return run_cmd(["adb", "-s", self.serial, *args], timeout=timeout, check=check)

    def shell(self, *args, timeout=60, check=True):
        return self.cmd("shell", *args, timeout=timeout, check=check)

    def prop(self, name: str) -> str:
        res = self.shell("getprop", name, check=False)
        return (res.stdout or "").strip()

    def meminfo(self) -> str:
        res = self.shell("cat", "/proc/meminfo", timeout=15, check=True)
        return res.stdout or ""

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
        win_dump = self.shell("dumpsys", "window", check=False).stdout or ""
        if "mDreamingLockscreen=true" in win_dump or "isStatusBarKeyguard=true" in win_dump:
            self.swipe(
                screen_w // 2,
                int(screen_h * 0.85),
                screen_w // 2,
                int(screen_h * 0.25),
                250,
                check=False,
            )
            time.sleep(0.5)

    def install_apk(self, apk_path: str, package: str) -> None:
        self._log(f"Installing APK ({Path(apk_path).name}) onto {self.serial} ...")
        res = self.cmd("install", "-r", "-d", apk_path, timeout=180, check=False)
        combined = f"{res.stdout}\n{res.stderr}"
        if res.returncode == 0 and "Failure" not in combined:
            self._log("APK installed via 'adb install -r -d'.")
            return
        if "Unknown option" in combined or "illegal option" in combined or "usage:" in combined.lower():
            res = self.cmd("install", "-r", apk_path, timeout=180, check=False)
            combined = f"{res.stdout}\n{res.stderr}"
            if res.returncode == 0 and "Failure" not in combined:
                self._log("APK installed via 'adb install -r'.")
                return
        self._log(f"Direct install returned error, retrying clean uninstall+install: {combined.strip()}")
        self.cmd("uninstall", package, timeout=60, check=False)
        res = self.cmd("install", apk_path, timeout=180, check=False)
        combined = f"{res.stdout}\n{res.stderr}"
        if res.returncode != 0 or "Failure" in combined:
            raise RuntimeError(f"Failed to install APK {apk_path}: {combined.strip()}")
        self._log("APK installed cleanly after uninstall.")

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

    def start_activity_action(self, action: str, component: str) -> dict:
        res = self.shell("am", "start", "-W", "-a", action, "-n", component, timeout=30, check=True)
        out = f"{res.stdout}\n{res.stderr}"
        if "Error:" in out or "Exception" in out:
            raise RuntimeError(f"am start -a {action} failed for {component}: {out.strip()}")
        return parse_am_start_output(out)

    def dumpsys_services(self, package: str) -> str:
        res = self.shell("dumpsys", "activity", "services", package, timeout=15, check=False)
        return res.stdout or ""

    def tap(self, x: int, y: int) -> None:
        self.shell("input", "tap", str(int(x)), str(int(y)), timeout=15, check=True)

    def swipe(self, x1: int, y1: int, x2: int, y2: int, duration_ms: int, *, check: bool = True) -> None:
        self.shell(
            "input",
            "swipe",
            str(int(x1)),
            str(int(y1)),
            str(int(x2)),
            str(int(y2)),
            str(int(duration_ms)),
            timeout=20,
            check=check,
        )

    def long_press(self, x: int, y: int, duration_ms: int = 650) -> None:
        self.swipe(x, y, x, y, duration_ms)

    def keyevent(self, code: str) -> None:
        self.shell("input", "keyevent", str(code), timeout=15, check=True)

    def input_text(self, text: str) -> None:
        # Use single-quoted argument so Android /system/bin/sh passes URLs/colons/slashes verbatim.
        quoted = shlex.quote(text)
        self.shell(f"input text {quoted}", timeout=20, check=True)

    def capture_screenshot(self, local_path: Path) -> None:
        # Capture to device temp file and pull to avoid API 23 exec-out CRLF corruption.
        self.shell("rm", "-f", self.remote_shot, check=False)
        self.shell("screencap", "-p", self.remote_shot, timeout=30, check=True)
        try:
            self.cmd("pull", self.remote_shot, str(local_path), timeout=30, check=True)
        finally:
            self.shell("rm", "-f", self.remote_shot, check=False)

    def is_ime_shown(self) -> bool:
        out = self.shell("dumpsys", "input_method", timeout=15, check=False).stdout or ""
        return "mInputShown=true" in out

    def hide_keyboard_if_shown(self) -> None:
        if self.is_ime_shown():
            self.keyevent("KEYCODE_BACK")
            time.sleep(0.5)

    def dump_ui_xml(self, local_xml: Path, *, retries: int = 5, retry_delay: float = 0.7) -> str:
        last_err = ""
        for _ in range(retries):
            self.shell("rm", "-f", self.remote_ui_xml, check=False)
            res = self.shell("uiautomator", "dump", self.remote_ui_xml, timeout=25, check=False)
            out_text = res.stdout or ""
            if res.returncode == 0 and ("UI hierchary dumped to:" in out_text or "dumped to:" in out_text):
                pull = self.cmd("pull", self.remote_ui_xml, str(local_xml), timeout=20, check=False)
                self.shell("rm", "-f", self.remote_ui_xml, check=False)
                if pull.returncode == 0 and local_xml.is_file() and local_xml.stat().st_size > 20:
                    return local_xml.read_text(encoding="utf-8", errors="replace")
            last_err = f"rc={res.returncode} stdout={out_text.strip()} stderr={(res.stderr or '').strip()}"
            time.sleep(retry_delay)
        raise RuntimeError(f"uiautomator dump failed after retries: {last_err}")

    def find_pids(self, package: str) -> list[int]:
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
