"""Android emulator/device smoke runner (standard & eink flavors)."""

from __future__ import annotations

import argparse
import json
import os
from pathlib import Path
import re
import secrets
import shutil
import signal
import sys
import tempfile
import time
import unittest

from .adb import (
    AdbClient,
    DEFAULT_REMOTE_SHOT,
    DEFAULT_REMOTE_UI_XML,
    _TerminationSignal,
    install_signal_handlers,
    resolve_adb_serial,
    resolve_network,
)
from .logcat_audit import (
    analyze_logcat,
    audit_stage_logcat_no_403,
    extract_logcat_delta,
    observe_app_pids,
)
from .png_io import verify_png_screenshot
from .server_fixture import (
    choose_temp_base,
    create_smoke_fixture_library,
    dir_allows_exec,
    ensure_server_binary,
    find_free_port,
    seed_smoke_server,
    start_temp_server,
    stop_temp_server,
    wait_server_health,
)
from .ui_xml import (
    dismiss_system_dialog_if_present,
    enter_text_in_node,
    find_editable_nodes,
    find_field_below_label,
    find_node_by_text,
    node_label,
    parse_ui_nodes,
    wait_for_ui_condition,
)

SERIES_TITLE = "Smoke Manga"
BOOK_TITLE = "Vol 01"
USERNAME = "smokeadmin"
REMOTE_SHOT = DEFAULT_REMOTE_SHOT
REMOTE_UI_XML = DEFAULT_REMOTE_UI_XML

ACTION_OPEN_SETTINGS = "io.github.xjogger.mangaalpha.OPEN_SETTINGS"
SETTINGS_ACTIVITY_TOKEN = "SettingsActivity"
EINK_ACTIVITY_TOKEN = "EinkBookshelfActivity"
MAIN_ACTIVITY_TOKEN = "StandardMihonActivity"
READER_SERVICE_TOKEN = "ReaderService"

_LOCAL_EINK_ERROR_PHRASES: tuple[str, ...] = (
    "连接失败",
    "连接服务器失败",
    "请求失败",
    "启动失败",
    "无法连接本机书库",
    "本机书库已停止",
    "守卫",
    "GUARD_COOKIE",
    "403 Forbidden",
    "404 Not Found",
)
_LOOPBACK_PORT_RE = re.compile(
    r"(?:https?://)?(?:127\.0\.0\.1|localhost|\[::1\]):\d+",
    re.IGNORECASE,
)
_STANDALONE_HTTP_403_404_RE = re.compile(
    r"(?:\bHTTP(?:/[0-9.]+)?[\s:_-]*(?:403|404)(?!\d)|(?<!\d)(?:403|404)(?!\d))",
    re.IGNORECASE,
)

FLAVOR_CONFIG = {
    "eink": {
        "package": "io.github.xjogger.mangaalpha.eink",
        "main_activity": "io.github.xjogger.mangaalpha.eink/io.github.xjogger.fakekomga115.EinkBookshelfActivity",
        "reader_activity_token": "NativeReaderActivity",
    },
    "standard": {
        "package": "io.github.xjogger.mangaalpha",
        "main_activity": "io.github.xjogger.mangaalpha/io.github.xjogger.fakekomga115.mihon.StandardMihonActivity",
        "reader_activity_token": "NativeReaderActivity",
    },
}


def log(msg: str) -> None:
    print(f"[smoke] {msg}", flush=True)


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
        log_fn=log,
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
        log_fn=log,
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
        log_fn=log,
    )
    time.sleep(1.5)

    shot1_path = out_dir / "01-bookshelf.png"
    log(f"Capturing bookshelf screenshot -> {shot1_path}")
    adb.capture_screenshot(shot1_path)
    shot1_stats = verify_png_screenshot(shot1_path, "01-bookshelf")
    log(
        f"Bookshelf PNG verified: {shot1_stats['width']}x{shot1_stats['height']}, "
        f"span={shot1_stats['lumaSpan']}, contentSpan={shot1_stats['contentLumaSpan']}"
    )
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
        log_fn=log,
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
    log(
        f"Reader PNG verified: {shot2_stats['width']}x{shot2_stats['height']}, "
        f"span={shot2_stats['lumaSpan']}, contentSpan={shot2_stats['contentLumaSpan']}"
    )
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
        log_fn=log,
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
        adb, xml_path, login_or_bypass, timeout_sec=50.0, desc="WebView SPA login form", log_fn=log
    )
    observe_app_pids(adb, package, tracked_app_pids, last_live_pids, "standard:after_connect")
    if kind == "bypass":
        log("Dismissing legacy WebView warning via '仍尝试继续打开' ...")
        adb.tap(payload["cx"], payload["cy"])
        (kind, payload), _ = wait_for_ui_condition(
            adb, xml_path, login_or_bypass, timeout_sec=40.0, desc="WebView SPA login form after bypass", log_fn=log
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
        log_fn=log,
    )
    time.sleep(1.5)

    shot1_path = out_dir / "01-bookshelf.png"
    log(f"Capturing bookshelf screenshot -> {shot1_path}")
    adb.capture_screenshot(shot1_path)
    shot1_stats = verify_png_screenshot(shot1_path, "01-bookshelf")
    log(
        f"Bookshelf PNG verified: {shot1_stats['width']}x{shot1_stats['height']}, "
        f"span={shot1_stats['lumaSpan']}, contentSpan={shot1_stats['contentLumaSpan']}"
    )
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
        log_fn=log,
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
    log(
        f"Reader PNG verified: {shot2_stats['width']}x{shot2_stats['height']}, "
        f"span={shot2_stats['lumaSpan']}, contentSpan={shot2_stats['contentLumaSpan']}"
    )
    observe_app_pids(adb, package, tracked_app_pids, last_live_pids, "standard:reader_rendered")

    # Trigger one page turn tap
    adb.tap(int(screen_w * 0.18), int(screen_h * 0.50))
    time.sleep(1.5)
    observe_app_pids(adb, package, tracked_app_pids, last_live_pids, "standard:after_page_turn")

    # Stage 5: Local embedded Go server + native E-Ink bookshelf roundtrip (zero 403/404,
    # ReaderService liveness in E-Ink & after returning to standard color mode).
    local_eink_roundtrip = drive_standard_local_eink_roundtrip(
        adb,
        device,
        out_dir,
        work_dir,
        tracked_app_pids,
        last_live_pids,
    )

    return {
        "launch": launch_metrics,
        "screenshots": [shot1_stats, shot2_stats, *local_eink_roundtrip["screenshots"]],
        "finalActivity": adb.resumed_activity(),
        "pageTurnTriggered": True,
        "trackedAppPids": sorted(tracked_app_pids),
        "lastLivePids": sorted(last_live_pids),
        "localEinkRoundtrip": local_eink_roundtrip,
    }


def parse_reader_service_status(
    dumpsys_text: str,
    package: str,
    service_token: str = READER_SERVICE_TOKEN,
) -> dict:
    """Parse `dumpsys activity services <package>` output for ReaderService liveness."""
    blocks: list[list[str]] = []
    current: list[str] | None = None
    for raw_line in (dumpsys_text or "").splitlines():
        stripped = raw_line.strip()
        if stripped.startswith("* ServiceRecord{"):
            if current is not None:
                blocks.append(current)
            current = [raw_line]
            continue
        if current is not None:
            if (
                stripped.startswith("User ")
                or stripped.startswith("Connection bindings")
                or stripped.startswith("Restarting services")
                or stripped.startswith("Active services")
            ):
                blocks.append(current)
                current = None
            else:
                current.append(raw_line)
    if current is not None:
        blocks.append(current)

    matched_records: list[dict] = []
    for blk in blocks:
        header = blk[0]
        body = "\n".join(blk)
        if service_token not in header:
            continue
        if package and package not in header and f"packageName={package}" not in body:
            continue
        app_is_null = re.search(r"\bapp=null\b", body) is not None
        destroying = re.search(r"\bdestroying=true\b", body) is not None
        is_foreground = re.search(r"\bisForeground=true\b", body) is not None
        m_crash = re.search(r"\bcrashCount=(\d+)\b", body)
        crash_count = int(m_crash.group(1)) if m_crash else 0
        m_pid = re.search(r"\bapp=ProcessRecord\{[^\s}]+\s+(\d+):", body)
        service_pid = int(m_pid.group(1)) if m_pid else None
        has_process_record = service_pid is not None or (
            re.search(r"\bapp=ProcessRecord\{", body) is not None
        )
        alive = has_process_record and not app_is_null and not destroying and crash_count == 0
        matched_records.append({
            "found": True,
            "alive": alive,
            "isForeground": is_foreground,
            "servicePid": service_pid,
            "crashCount": crash_count,
            "destroying": destroying,
            "appIsNull": app_is_null,
        })

    if not matched_records:
        return {
            "found": False,
            "alive": False,
            "isForeground": False,
            "servicePid": None,
            "crashCount": 0,
            "destroying": False,
            "appIsNull": False,
        }
    for rec in matched_records:
        if rec["crashCount"] > 0:
            return rec
    for rec in matched_records:
        if rec["alive"]:
            return rec
    return matched_records[0]


def find_local_eink_ui_error(nodes: list[dict]) -> str | None:
    """Return offending UI label if any non-system node shows a 403/404/connection/guard error."""
    for n in nodes:
        if n.get("pkg") == "com.android.systemui":
            continue
        label = node_label(n)
        if not label:
            continue
        sanitized = _LOOPBACK_PORT_RE.sub("", label)
        sanitized_low = sanitized.lower()
        for phrase in _LOCAL_EINK_ERROR_PHRASES:
            if phrase.lower() in sanitized_low:
                return label
        if _STANDALONE_HTTP_403_404_RE.search(sanitized):
            return label
    return None


def classify_local_eink_ui_state(nodes: list[dict]) -> dict | None:
    """Classify settled local-mode EinkBookshelfActivity UI; raise immediately on visible error."""
    err = find_local_eink_ui_error(nodes)
    if err:
        raise RuntimeError(f"Local E-Ink screen displayed error: '{err}'")

    return_btn = find_node_by_text(nodes, "返回标准彩色模式")
    settings_btn = find_node_by_text(nodes, ["设置", "设置·新"], exact=True)

    if find_node_by_text(nodes, "本机书库尚未初始化管理员") or (
        find_node_by_text(nodes, "本机内嵌书库") and find_node_by_text(nodes, "连接检测")
    ):
        return {
            "stage": "server_setup_unclaimed",
            "returnButton": return_btn,
            "settingsButton": settings_btn,
        }

    if find_node_by_text(nodes, "登录书库") and find_node_by_text(nodes, ["用户名", "登录"]):
        return {
            "stage": "login",
            "returnButton": return_btn,
            "settingsButton": settings_btn,
        }

    if (
        find_node_by_text(nodes, "首页", exact=True)
        and find_node_by_text(nodes, "书库", exact=True)
        and settings_btn
    ):
        return {
            "stage": "shelf",
            "returnButton": return_btn,
            "settingsButton": settings_btn,
        }

    return None


def classify_standard_return_ui_state(nodes: list[dict]) -> dict | None:
    """Classify StandardMihonActivity UI after returning from native E-Ink to standard color mode."""
    err = find_local_eink_ui_error(nodes)
    if err:
        raise RuntimeError(f"Standard color mode return screen displayed error: '{err}'")

    bypass = find_node_by_text(nodes, "仍尝试继续打开")
    if bypass:
        return {"stage": "bypass", "bypassButton": bypass}

    if find_node_by_text(
        nodes,
        ["初始化管理员账号", "完成初始化并进入书架", "服务器尚未初始化管理员", "打开初始化向导（/setup）"],
    ):
        return {"stage": "setup"}

    if find_node_by_text(nodes, ["登录书架", "登录 MangaAlpha"]):
        return {"stage": "login"}

    if (
        find_node_by_text(nodes, [SERIES_TITLE, "浏览书库"])
        or (find_node_by_text(nodes, "书架", exact=True) and find_node_by_text(nodes, "历史", exact=True))
        or (
            find_node_by_text(nodes, "首页", exact=True)
            and find_node_by_text(nodes, "书库", exact=True)
            and find_node_by_text(nodes, "设置", exact=True)
        )
    ):
        return {"stage": "shelf"}

    return None


def wait_for_resumed_activity(
    adb: AdbClient,
    xml_path: Path,
    expected_token: str,
    timeout_sec: float = 30.0,
    *,
    desc: str = "",
    log_fn=log,
) -> str:
    """Poll resumed_activity until `expected_token` matches, auto-dismissing system dialogs."""
    deadline = time.monotonic() + timeout_sec
    last_resumed = ""
    while time.monotonic() < deadline:
        last_resumed = adb.resumed_activity()
        if expected_token in last_resumed:
            return last_resumed
        if any(
            tok in last_resumed.lower()
            for tok in ("permissioncontroller", "grantpermissions", "systemui", "resolveractivity")
        ) or not last_resumed:
            try:
                nodes = parse_ui_nodes(adb.dump_ui_xml(xml_path, retries=1, retry_delay=0.3))
                dismiss_system_dialog_if_present(adb, nodes, log_fn=log_fn)
            except Exception:
                pass
        time.sleep(0.6)
    label = desc or expected_token
    raise RuntimeError(f"{label} did not become active within {timeout_sec:.1f}s (resumed='{last_resumed}')")


def wait_for_reader_service_alive(
    adb: AdbClient,
    package: str,
    timeout_sec: float = 15.0,
    *,
    step_label: str = "reader_service",
) -> dict:
    """Poll `dumpsys activity services <package>` until ReaderService is live with zero crashes."""
    deadline = time.monotonic() + max(0.0, timeout_sec)
    last_status = parse_reader_service_status("", package)
    while True:
        raw = adb.dumpsys_services(package)
        last_status = parse_reader_service_status(raw, package)
        if last_status["crashCount"] > 0:
            raise RuntimeError(
                f"[{step_label}] ReaderService recorded crashCount={last_status['crashCount']}"
            )
        if last_status["alive"]:
            return last_status
        if time.monotonic() >= deadline:
            break
        time.sleep(0.6)
    raise RuntimeError(f"[{step_label}] ReaderService is not alive in dumpsys: {last_status}")


def find_or_scroll_node_by_text(
    adb: AdbClient,
    xml_path: Path,
    targets,
    screen_w: int,
    screen_h: int,
    *,
    exact: bool = False,
    max_scrolls: int = 3,
) -> tuple[dict | None, list[dict]]:
    """Locate a tappable node on screen, scrolling vertically down if needed."""
    last_node = None
    last_nodes: list[dict] = []
    for attempt in range(max_scrolls + 1):
        nodes = parse_ui_nodes(adb.dump_ui_xml(xml_path))
        last_nodes = nodes
        node = find_node_by_text(nodes, targets, exact=exact)
        if node is not None:
            last_node = node
            if node["bounds"][1] >= 0 and node["bounds"][3] <= screen_h - 24:
                return node, nodes
        if attempt < max_scrolls:
            adb.swipe(
                screen_w // 2,
                int(screen_h * 0.72),
                screen_w // 2,
                int(screen_h * 0.28),
                300,
            )
            time.sleep(0.6)
    return last_node, last_nodes


def _open_standard_settings_activity(
    adb: AdbClient,
    xml_path: Path,
    cfg: dict,
    screen_w: int,
    screen_h: int,
) -> str:
    """Open Standard Mihon Settings tab via UI first, falling back to exported OPEN_SETTINGS shortcut."""
    if SETTINGS_ACTIVITY_TOKEN in adb.resumed_activity():
        return "already_open"

    ui_opened = False
    try:
        # Exit SeriesDetail overlay if needed so bottom 4-Tab navigation bar is visible.
        initial_nodes = parse_ui_nodes(adb.dump_ui_xml(xml_path))
        if (
            not find_node_by_text(initial_nodes, "设置", exact=True)
            and not find_node_by_text(initial_nodes, ["启动本机内嵌服务器", "手机端设置", "打开手机端设置"])
            and find_node_by_text(initial_nodes, ["继续阅读", "加入收藏夹", "批量离线"])
        ):
            log("Exiting series detail overlay via KEYCODE_BACK to expose 4-Tab bottom bar ...")
            adb.keyevent("KEYCODE_BACK")
            time.sleep(0.6)

        def settings_entry_node(ns):
            if find_node_by_text(ns, ["启动本机内嵌服务器", "本机内嵌 Go 服务器"]):
                return ("already_settings_tab", None)
            tab = find_node_by_text(ns, "设置", exact=True)
            if tab:
                return ("mihon_settings_tab", tab)
            direct = find_node_by_text(ns, ["手机端设置", "打开手机端设置"])
            if direct:
                return ("legacy_settings", direct)
            return None

        (kind, node), _ = wait_for_ui_condition(
            adb,
            xml_path,
            settings_entry_node,
            timeout_sec=12.0,
            desc="Standard Settings tab or settings entry",
            log_fn=log,
        )
        if kind == "already_settings_tab":
            return "already_open"
        if kind == "mihon_settings_tab":
            log(f"Tapping bottom tab '设置' at ({node['cx']}, {node['cy']}) ...")
            adb.tap(node["cx"], node["cy"])
            wait_for_ui_condition(
                adb,
                xml_path,
                lambda ns: find_node_by_text(ns, ["启动本机内嵌服务器", "本机内嵌 Go 服务器", "切换为电纸书模式"]),
                timeout_sec=12.0,
                desc="StandardMihonActivity Settings tab",
                log_fn=log,
            )
            ui_opened = True
        else:
            log(f"Tapping '{node_label(node)}' at ({node['cx']}, {node['cy']}) ...")
            adb.tap(node["cx"], node["cy"])
            wait_for_resumed_activity(
                adb,
                xml_path,
                SETTINGS_ACTIVITY_TOKEN,
                timeout_sec=12.0,
                desc="SettingsActivity via UI",
            )
            ui_opened = True
    except Exception as ui_err:
        log(f"UI settings navigation did not reach Settings tab ({ui_err}); trying exported shortcut ...")

    if ui_opened:
        return "ui"

    adb.start_activity_action(ACTION_OPEN_SETTINGS, cfg["main_activity"])
    wait_for_ui_condition(
        adb,
        xml_path,
        lambda ns: (
            SETTINGS_ACTIVITY_TOKEN in adb.resumed_activity()
            or find_node_by_text(ns, ["启动本机内嵌服务器", "本机内嵌 Go 服务器", "以电纸书原生纯黑白书架打开本机书库"])
        ),
        timeout_sec=15.0,
        desc="Settings tab or SettingsActivity via OPEN_SETTINGS shortcut",
        log_fn=log,
    )
    return "shortcut"


def _launch_local_eink_from_standard_settings(
    adb: AdbClient,
    xml_path: Path,
    package: str,
    screen_w: int,
    screen_h: int,
) -> None:
    """Start local embedded Go server and switch into native EinkBookshelfActivity."""
    adb.hide_keyboard_if_shown()
    if SETTINGS_ACTIVITY_TOKEN in adb.resumed_activity():
        local_eink_btn, _ = find_or_scroll_node_by_text(
            adb,
            xml_path,
            "以电纸书原生纯黑白书架打开本机书库",
            screen_w,
            screen_h,
            max_scrolls=3,
        )
        if not local_eink_btn:
            raise RuntimeError("Could not find '以电纸书原生纯黑白书架打开本机书库' button in SettingsActivity")
        log(
            f"Tapping '以电纸书原生纯黑白书架打开本机书库' at ({local_eink_btn['cx']}, {local_eink_btn['cy']}) ..."
        )
        adb.tap(local_eink_btn["cx"], local_eink_btn["cy"])
        return

    start_local_btn, _ = find_or_scroll_node_by_text(
        adb,
        xml_path,
        "启动本机内嵌服务器",
        screen_w,
        screen_h,
        max_scrolls=4,
    )
    if start_local_btn:
        log(f"Tapping '启动本机内嵌服务器' at ({start_local_btn['cx']}, {start_local_btn['cy']}) ...")
        adb.tap(start_local_btn["cx"], start_local_btn["cy"])
        wait_for_reader_service_alive(
            adb,
            package,
            timeout_sec=20.0,
            step_label="standard:local_server_started",
        )
        # Wait for local probe to settle on Setup (unclaimed) or Settings before switching to E-Ink.
        wait_for_ui_condition(
            adb,
            xml_path,
            lambda ns: find_node_by_text(ns, ["切换为电纸书模式", "服务器尚未初始化管理员", "停止服务"]),
            timeout_sec=45.0,
            desc="StandardMihonActivity local embedded server ready",
            log_fn=log,
        )

    switch_eink_btn, _ = find_or_scroll_node_by_text(
        adb,
        xml_path,
        "切换为电纸书模式",
        screen_w,
        screen_h,
        max_scrolls=5,
    )
    if not switch_eink_btn:
        raise RuntimeError("Could not find '切换为电纸书模式' button in StandardMihonActivity")
    log(f"Tapping '切换为电纸书模式' at ({switch_eink_btn['cx']}, {switch_eink_btn['cy']}) ...")
    adb.tap(switch_eink_btn["cx"], switch_eink_btn["cy"])


def drive_standard_local_eink_roundtrip(
    adb: AdbClient,
    device: dict,
    out_dir: Path,
    work_dir: Path,
    tracked_app_pids: set[int],
    last_live_pids: set[int],
) -> dict:
    """Stage 5 (`standard:local_eink_roundtrip`): LOCAL embedded server + E-Ink bookshelf -> return to standard color."""
    xml_path = work_dir / "ui.xml"
    screen_w, screen_h = device["screenWidth"], device["screenHeight"]
    cfg = FLAVOR_CONFIG["standard"]
    package = cfg["package"]

    log("Stage 5 (standard:local_eink_roundtrip): snapshotting logcat and exiting NativeReaderActivity ...")
    logcat_before = adb.dump_logcat()

    for _ in range(4):
        if cfg["reader_activity_token"] not in adb.resumed_activity():
            break
        try:
            dismiss_system_dialog_if_present(
                adb,
                parse_ui_nodes(adb.dump_ui_xml(xml_path)),
                log_fn=log,
            )
        except Exception:
            pass
        if cfg["reader_activity_token"] not in adb.resumed_activity():
            break
        adb.keyevent("KEYCODE_BACK")
        time.sleep(0.8)
    wait_for_resumed_activity(
        adb,
        xml_path,
        MAIN_ACTIVITY_TOKEN,
        timeout_sec=15.0,
        desc="StandardMihonActivity after closing NativeReaderActivity",
    )
    observe_app_pids(adb, package, tracked_app_pids, last_live_pids, "standard:local_eink_back_to_main")

    settings_entry = _open_standard_settings_activity(adb, xml_path, cfg, screen_w, screen_h)
    observe_app_pids(adb, package, tracked_app_pids, last_live_pids, "standard:local_eink_settings_opened")

    _launch_local_eink_from_standard_settings(adb, xml_path, package, screen_w, screen_h)

    eink_resumed = wait_for_resumed_activity(
        adb,
        xml_path,
        EINK_ACTIVITY_TOKEN,
        timeout_sec=30.0,
        desc="EinkBookshelfActivity in LOCAL + einkMode",
    )
    log(f"EinkBookshelfActivity active: {eink_resumed}")
    observe_app_pids(adb, package, tracked_app_pids, last_live_pids, "standard:local_eink_entered")

    svc_in_eink = wait_for_reader_service_alive(
        adb,
        package,
        timeout_sec=20.0,
        step_label="standard:local_eink_entered",
    )
    log(
        f"ReaderService verified alive in E-Ink mode: pid={svc_in_eink['servicePid']} "
        f"foreground={svc_in_eink['isForeground']}"
    )

    log("Waiting for EinkBookshelfActivity to complete first handshake with local 127.0.0.1 Go server ...")
    eink_ui_state, _ = wait_for_ui_condition(
        adb,
        xml_path,
        classify_local_eink_ui_state,
        timeout_sec=60.0,
        desc="EinkBookshelfActivity local 127.0.0.1 handshake",
        reraise_runtime_error=True,
        log_fn=log,
    )
    log(f"Local E-Ink handshake settled in stage='{eink_ui_state['stage']}' (zero 403/404/guard errors)")

    time.sleep(1.0)
    eink_resumed_after_handshake = adb.resumed_activity()
    if EINK_ACTIVITY_TOKEN not in eink_resumed_after_handshake:
        raise RuntimeError(
            f"Expected EinkBookshelfActivity to remain foreground after handshake (resumed='{eink_resumed_after_handshake}')"
        )
    svc_in_eink = wait_for_reader_service_alive(
        adb,
        package,
        timeout_sec=5.0,
        step_label="standard:local_eink_handshake_ok",
    )
    observe_app_pids(adb, package, tracked_app_pids, last_live_pids, "standard:local_eink_handshake_ok")

    shot3_path = out_dir / "03-standard-local-eink.png"
    log(f"Capturing local E-Ink screenshot -> {shot3_path}")
    adb.capture_screenshot(shot3_path)
    shot3_stats = verify_png_screenshot(shot3_path, "03-standard-local-eink")
    log(
        f"Local E-Ink PNG verified: {shot3_stats['width']}x{shot3_stats['height']}, "
        f"span={shot3_stats['lumaSpan']}, contentSpan={shot3_stats['contentLumaSpan']}"
    )

    # Return from native E-Ink bookshelf back to standard color mode.
    if eink_ui_state["stage"] == "shelf":
        settings_btn = eink_ui_state.get("settingsButton")
        if not settings_btn:
            raise RuntimeError("Could not find top-bar '设置' button on E-Ink shelf screen")
        log(f"Opening E-Ink Settings via '{node_label(settings_btn)}' at ({settings_btn['cx']}, {settings_btn['cy']}) ...")
        adb.tap(settings_btn["cx"], settings_btn["cy"])
        _, settings_nodes = wait_for_ui_condition(
            adb,
            xml_path,
            lambda ns: find_node_by_text(ns, ["返回标准彩色模式", "墨水屏设置", "账户与服务器"]),
            timeout_sec=15.0,
            desc="E-Ink Settings screen",
            log_fn=log,
        )
        return_btn = find_node_by_text(settings_nodes, "返回标准彩色模式")
        if not return_btn:
            next_btn = find_node_by_text(settings_nodes, "下一页")
            if next_btn:
                log("Paging E-Ink Settings to locate '返回标准彩色模式' ...")
                adb.tap(next_btn["cx"], next_btn["cy"])
                return_btn, _ = wait_for_ui_condition(
                    adb,
                    xml_path,
                    lambda ns: find_node_by_text(ns, "返回标准彩色模式"),
                    timeout_sec=10.0,
                    desc="E-Ink Settings '返回标准彩色模式' button",
                    log_fn=log,
                )
    else:
        return_btn = eink_ui_state.get("returnButton")
        if not return_btn or return_btn["bounds"][3] > screen_h - 24:
            return_btn, _ = find_or_scroll_node_by_text(
                adb,
                xml_path,
                "返回标准彩色模式",
                screen_w,
                screen_h,
                max_scrolls=2,
            )
    if not return_btn:
        raise RuntimeError("Could not locate '返回标准彩色模式' button in EinkBookshelfActivity")

    log(f"Tapping '返回标准彩色模式' at ({return_btn['cx']}, {return_btn['cy']}) ...")
    adb.tap(return_btn["cx"], return_btn["cy"])

    return_resumed = wait_for_resumed_activity(
        adb,
        xml_path,
        MAIN_ACTIVITY_TOKEN,
        timeout_sec=30.0,
        desc="StandardMihonActivity after returning to standard color mode",
    )
    log(f"Returned to StandardMihonActivity: {return_resumed}")

    return_ui_state, _ = wait_for_ui_condition(
        adb,
        xml_path,
        classify_standard_return_ui_state,
        timeout_sec=45.0,
        desc="Standard color mode UI after returning from local E-Ink",
        reraise_runtime_error=True,
        log_fn=log,
    )
    if return_ui_state["stage"] == "bypass":
        bypass_btn = return_ui_state["bypassButton"]
        log("Dismissing legacy WebView warning via '仍尝试继续打开' ...")
        adb.tap(bypass_btn["cx"], bypass_btn["cy"])

        def _after_bypass(ns: list[dict]) -> dict | None:
            st = classify_standard_return_ui_state(ns)
            return st if (st and st["stage"] != "bypass") else None

        return_ui_state, _ = wait_for_ui_condition(
            adb,
            xml_path,
            _after_bypass,
            timeout_sec=40.0,
            desc="Standard color mode UI after legacy WebView bypass",
            reraise_runtime_error=True,
            log_fn=log,
        )
    log(f"Standard color mode settled in stage='{return_ui_state['stage']}'")

    time.sleep(1.5)
    return_resumed = wait_for_resumed_activity(
        adb,
        xml_path,
        MAIN_ACTIVITY_TOKEN,
        timeout_sec=10.0,
        desc="StandardMihonActivity active after standard color mode render",
    )
    svc_after_return = wait_for_reader_service_alive(
        adb,
        package,
        timeout_sec=10.0,
        step_label="standard:local_eink_after_return",
    )
    log(
        f"ReaderService remained alive after return to standard color mode: "
        f"pid={svc_after_return['servicePid']} foreground={svc_after_return['isForeground']}"
    )
    observe_app_pids(adb, package, tracked_app_pids, last_live_pids, "standard:local_eink_returned_color")

    shot4_path = out_dir / "04-standard-return-color.png"
    log(f"Capturing standard color return screenshot -> {shot4_path}")
    adb.capture_screenshot(shot4_path)
    shot4_stats = verify_png_screenshot(shot4_path, "04-standard-return-color")
    log(
        f"Standard color return PNG verified: {shot4_stats['width']}x{shot4_stats['height']}, "
        f"span={shot4_stats['lumaSpan']}, contentSpan={shot4_stats['contentLumaSpan']}"
    )

    logcat_after = adb.dump_logcat()
    stage5_delta = extract_logcat_delta(logcat_before, logcat_after)
    stage5_logcat_stats = audit_stage_logcat_no_403(
        stage5_delta,
        package,
        app_pids=tracked_app_pids,
        stage_label="standard:local_eink_roundtrip",
    )
    log(
        f"Stage 5 logcat clean ({stage5_logcat_stats['stageLines']} lines, "
        "0 FATAL EXCEPTION, 0 uncaught exceptions, 0 HTTP 403, 0 guard errors)."
    )

    return {
        "settingsEntryPath": settings_entry,
        "einkActivityObserved": True,
        "einkResumedActivity": eink_resumed_after_handshake,
        "einkUiStage": eink_ui_state["stage"],
        "readerServiceAliveInEink": True,
        "readerServicePidInEink": svc_in_eink.get("servicePid"),
        "readerServiceAliveAfterReturn": True,
        "readerServicePidAfterReturn": svc_after_return.get("servicePid"),
        "returnedToMainActivity": True,
        "returnResumedActivity": return_resumed,
        "returnUiStage": return_ui_state["stage"],
        "logcatAudit": stage5_logcat_stats,
        "screenshots": [shot3_stats, shot4_stats],
    }


def build_arg_parser() -> argparse.ArgumentParser:
    parser = argparse.ArgumentParser(
        prog="verify-android-emu-smoke.sh",
        description=(
            "End-to-end install, launch, bookshelf/reader render, PNG pixel, and crash-free "
            "smoke verification against an already-running Android device, KVM emulator, or "
            "container runtime reachable via ADB."
        ),
    )
    parser.add_argument("--apk", default="", help="Path to the Android APK to install and verify")
    parser.add_argument("--flavor", default="", help="App flavor: standard | eink")
    parser.add_argument(
        "--out-dir",
        default="",
        help="Directory to store screenshots, smoke-summary.json, and logcat-tail.txt",
    )
    parser.add_argument(
        "--server-bin",
        default="",
        help="Prebuilt mangaalpha server binary (default: auto-builds with CGO_ENABLED=0)",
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
    parser.add_argument("--work-dir", default="", help=argparse.SUPPRESS)
    parser.add_argument("--repo-root", default="", help=argparse.SUPPRESS)
    parser.add_argument(
        "--self-test",
        action="store_true",
        help="Run embedded Python unit tests without ADB or APK and exit",
    )
    return parser


def run_self_tests() -> int:
    tests_dir = Path(__file__).resolve().parent / "tests"
    suite = unittest.TestSuite()
    loader = unittest.defaultTestLoader
    for pattern in ("test_logcat_audit.py", "test_png_and_ui.py", "test_smoke_runner.py"):
        suite.addTests(loader.discover(start_dir=str(tests_dir), pattern=pattern))
    result = unittest.TextTestRunner(verbosity=2).run(suite)
    return 0 if result.wasSuccessful() else 1


def main(argv: list[str] | None = None) -> int:
    parser = build_arg_parser()
    args = parser.parse_args(argv)
    if args.self_test:
        return run_self_tests()

    if not args.apk or not args.flavor or not args.out_dir:
        print("ERROR: --apk, --flavor, and --out-dir are required.", file=sys.stderr)
        parser.print_usage(sys.stderr)
        return 2

    if args.flavor not in ("standard", "eink"):
        print(f"ERROR: --flavor must be 'standard' or 'eink', got: {args.flavor}", file=sys.stderr)
        return 2

    apk_path = Path(args.apk).expanduser().resolve()
    if not apk_path.is_file():
        print(f"ERROR: APK file not found: {args.apk}", file=sys.stderr)
        return 1

    repo_root = Path(args.repo_root).resolve() if args.repo_root else Path(__file__).resolve().parents[3]
    out_dir = Path(args.out_dir).expanduser().resolve()
    cfg = FLAVOR_CONFIG[args.flavor]
    package = cfg["package"]

    owned_work_dir: Path | None = None
    owned_exec_dir: Path | None = None
    prev_sigint, prev_sigterm = install_signal_handlers()
    started_at = time.monotonic()

    adb: AdbClient | None = None
    device: dict = {}
    used_reverse = False
    bind_port = 0
    server_proc = None
    server_log = None
    work_dir: Path | None = None

    try:
        serial = resolve_adb_serial(args.serial)
        adb = AdbClient(serial, remote_shot=REMOTE_SHOT, remote_ui_xml=REMOTE_UI_XML, log_fn=log)
        device = {"serial": serial}

        if args.work_dir:
            work_dir = Path(args.work_dir).expanduser().resolve()
            work_dir.mkdir(parents=True, exist_ok=True)
        else:
            owned_work_dir = Path(tempfile.mkdtemp(prefix="mangaalpha-emu-smoke.", dir=choose_temp_base()))
            work_dir = owned_work_dir

        out_dir.mkdir(parents=True, exist_ok=True)

        if args.server_bin.strip():
            server_bin = ensure_server_binary(args.server_bin, repo_root, work_dir, log_fn=log)
        else:
            if dir_allows_exec(work_dir):
                exec_dir = work_dir
            else:
                owned_exec_dir = Path(tempfile.mkdtemp(prefix="mangaalpha-emu-bin.", dir="/tmp"))
                exec_dir = owned_exec_dir
            server_bin = ensure_server_binary("", repo_root, exec_dir, log_fn=log)

        adb.wait_boot_ready()
        device = adb.device_info()
        log(
            f"Target device ready: serial={device['serial']} sdk={device['sdkInt']} "
            f"release={device['androidRelease']} abi={device['abi']} "
            f"screen={device['screenWidth']}x{device['screenHeight']}"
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
        create_smoke_fixture_library(lib_dir, series_title=SERIES_TITLE, book_title=BOOK_TITLE)

        password = f"Smoke{secrets.token_hex(4)}"
        server_proc, server_log = start_temp_server(
            server_bin, bind_host, bind_port, data_dir, work_dir / "server.log"
        )
        wait_server_health(host_server_url, server_proc)
        log(f"Temporary mangaalpha server healthy at {host_server_url}")

        fixture_info = seed_smoke_server(
            host_server_url,
            lib_dir,
            password,
            username=USERNAME,
            series_title=SERIES_TITLE,
            book_title=BOOK_TITLE,
            log_fn=log,
        )
        log(f"Fixture seeded: seriesId={fixture_info['seriesId']} bookId={fixture_info['bookId']}")

        adb.install_apk(str(apk_path), package)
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
            "apkPath": str(apk_path),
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
        if flow.get("localEinkRoundtrip") is not None:
            summary["localEinkRoundtrip"] = flow["localEinkRoundtrip"]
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
        if adb is not None:
            try:
                out_dir.mkdir(parents=True, exist_ok=True)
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
                if work_dir is not None and (work_dir / "ui.xml").is_file():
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
                    "apkPath": str(apk_path),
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
