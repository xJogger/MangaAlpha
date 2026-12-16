"""Android emulator/device smoke runner (standard & eink flavors)."""

from __future__ import annotations

import argparse
import json
import os
from pathlib import Path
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
from .logcat_audit import analyze_logcat, observe_app_pids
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

    return {
        "launch": launch_metrics,
        "screenshots": [shot1_stats, shot2_stats],
        "finalActivity": adb.resumed_activity(),
        "pageTurnTriggered": True,
        "trackedAppPids": sorted(tracked_app_pids),
        "lastLivePids": sorted(last_live_pids),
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
    for pattern in ("test_logcat_audit.py", "test_png_and_ui.py"):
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
