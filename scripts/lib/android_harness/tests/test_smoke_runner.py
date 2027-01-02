"""Offline unit tests for Stage 5 (standard:local_eink_roundtrip) helpers, logcat 403 audit, and flow."""

from __future__ import annotations

from pathlib import Path
import tempfile
import unittest
from unittest.mock import patch

from android_harness.logcat_audit import (
    audit_stage_logcat_no_403,
    extract_logcat_delta,
)
from android_harness.png_io import make_comic_page_png
from android_harness.smoke_runner import (
    ACTION_OPEN_SETTINGS,
    FLAVOR_CONFIG,
    classify_local_eink_ui_state,
    classify_standard_return_ui_state,
    drive_standard_local_eink_roundtrip,
    find_local_eink_ui_error,
    parse_reader_service_status,
)
from android_harness.ui_xml import parse_ui_nodes

STANDARD_PKG = FLAVOR_CONFIG["standard"]["package"]

DUMPSYS_ALIVE_FG = """\
ACTIVITY MANAGER SERVICES (dumpsys activity services)
  User 0 active services:
  * ServiceRecord{a1b2c3d u0 io.github.xjogger.mangaalpha/io.github.xjogger.fakekomga115.ReaderService}
    intent={cmp=io.github.xjogger.mangaalpha/io.github.xjogger.fakekomga115.ReaderService}
    packageName=io.github.xjogger.mangaalpha
    processName=io.github.xjogger.mangaalpha
    app=ProcessRecord{e4f5a6b 2502:io.github.xjogger.mangaalpha/u0a123}
    isForeground=true foregroundId=1
    startRequested=true delayedStop=false stopIfKilled=false callStart=true lastStartId=1
"""

DUMPSYS_NOTHING = """\
ACTIVITY MANAGER SERVICES (dumpsys activity services)
  User 0 active services:
  (nothing)
"""


def _xml_doc(*nodes_xml: str) -> str:
    return '<hierarchy rotation="0">' + "".join(nodes_xml) + "</hierarchy>"


def _node(
    text: str,
    bounds: str = "[40,120][960,220]",
    *,
    pkg: str = STANDARD_PKG,
    cls: str = "android.widget.TextView",
    clickable: bool = True,
    desc: str = "",
) -> str:
    c = "true" if clickable else "false"
    return (
        f'<node text="{text}" content-desc="{desc}" class="{cls}" '
        f'package="{pkg}" clickable="{c}" focusable="{c}" bounds="{bounds}" />'
    )


class _FakeRoundtripAdb:
    """In-memory state machine simulating Android 14 standard APK Stage 5 roundtrip without ADB."""

    def __init__(
        self,
        *,
        mode: str = "ui_unclaimed",
        fail_eink_403_ui: bool = False,
        kill_service_on_return: bool = False,
        inject_logcat_403: bool = False,
        immersive_cling: bool = False,
    ) -> None:
        self.mode = mode
        self.fail_eink_403_ui = fail_eink_403_ui
        self.kill_service_on_return = kill_service_on_return
        self.inject_logcat_403 = inject_logcat_403
        self.immersive_cling = immersive_cling

        self.screen = "reader"
        self.eink_checking_polls = 0
        self.service_alive = False
        self.return_permission_pending = (mode == "ui_unclaimed")
        self.return_bypass_pending = (mode == "shortcut_shelf_bypass")
        self.taps: list[tuple[int, int]] = []
        self.keyevents: list[str] = []
        self.shortcut_calls: list[tuple[str, str]] = []
        self.logcat_lines: list[str] = [
            f"12-25 12:00:00.100  2502  2502 I ActivityTaskManager: Displayed {STANDARD_PKG}/.NativeReaderActivity: +220ms"
        ]

    def find_pids(self, package: str) -> list[int]:
        return [2502] if package == STANDARD_PKG else []

    def hide_keyboard_if_shown(self) -> None:
        pass

    def swipe(self, x1: int, y1: int, x2: int, y2: int, duration_ms: int, *, check: bool = True) -> None:
        pass

    def keyevent(self, code: str) -> None:
        self.keyevents.append(code)
        if code == "KEYCODE_BACK" and self.screen == "reader" and not self.immersive_cling:
            self.screen = "main_series"

    def start_activity_action(self, action: str, component: str) -> dict:
        self.shortcut_calls.append((action, component))
        if action == ACTION_OPEN_SETTINGS:
            self.screen = "mihon_settings"
        return {"status": "ok", "launchState": "HOT", "coldStartTotalTimeMs": 120, "coldStartWaitTimeMs": 130}

    def resumed_activity(self) -> str:
        mapping = {
            "reader": f"{STANDARD_PKG}/io.github.xjogger.fakekomga115.NativeReaderActivity",
            "main_series": f"{STANDARD_PKG}/io.github.xjogger.fakekomga115.mihon.StandardMihonActivity",
            "mihon_settings": f"{STANDARD_PKG}/io.github.xjogger.fakekomga115.mihon.StandardMihonActivity",
            "mihon_local_setup": f"{STANDARD_PKG}/io.github.xjogger.fakekomga115.mihon.StandardMihonActivity",
            "eink_checking": f"{STANDARD_PKG}/io.github.xjogger.fakekomga115.EinkBookshelfActivity",
            "eink_settled": f"{STANDARD_PKG}/io.github.xjogger.fakekomga115.EinkBookshelfActivity",
            "eink_settings": f"{STANDARD_PKG}/io.github.xjogger.fakekomga115.EinkBookshelfActivity",
            "permission_dialog": "com.google.android.permissioncontroller/com.android.permissioncontroller.permission.ui.GrantPermissionsActivity",
            "main_return_bypass": f"{STANDARD_PKG}/io.github.xjogger.fakekomga115.mihon.StandardMihonActivity",
            "main_return_settled": f"{STANDARD_PKG}/io.github.xjogger.fakekomga115.mihon.StandardMihonActivity",
        }
        return mapping[self.screen]

    def dumpsys_services(self, package: str) -> str:
        if package == STANDARD_PKG and self.service_alive:
            return DUMPSYS_ALIVE_FG
        return DUMPSYS_NOTHING

    def dump_logcat(self) -> str:
        return "\n".join(self.logcat_lines) + "\n"

    def capture_screenshot(self, local_path: Path) -> None:
        local_path.write_bytes(make_comic_page_png(1, width=320, height=480))

    def dump_ui_xml(self, local_xml: Path, *, retries: int = 5, retry_delay: float = 0.7) -> str:
        if self.screen == "reader":
            if self.immersive_cling:
                xml = _xml_doc(
                    _node("Viewing full screen", "[0,137][1080,327]", pkg="android", clickable=False),
                    _node("GOT IT", "[744,464][975,590]", pkg="android", cls="android.widget.Button"),
                )
            else:
                xml = _xml_doc(_node("2 / 3", "[480,2300][600,2360]", clickable=False))
        elif self.screen == "main_series":
            if self.mode == "shortcut_shelf_bypass":
                xml = _xml_doc(_node("Smoke Manga", "[40,120][400,200]", clickable=False))
            else:
                xml = _xml_doc(
                    _node("Smoke Manga", "[40,120][400,200]", clickable=False),
                    _node("首页", "[20,1780][240,1880]"),
                    _node("书库", "[280,1780][500,1880]"),
                    _node("收藏", "[540,1780][760,1880]"),
                    _node("设置", "[820,1780][1040,1880]"),
                )
        elif self.screen == "mihon_settings":
            xml = _xml_doc(
                _node("设置", "[40,80][260,140]", clickable=False),
                _node("本机内嵌 Go 服务器", "[40,200][520,260]", clickable=False),
                _node("启动本机内嵌服务器", "[40,320][1040,420]", cls="android.widget.Button"),
                _node("切换为电纸书模式", "[40,700][1040,820]", cls="android.widget.Button"),
            )
        elif self.screen == "mihon_local_setup":
            xml = _xml_doc(
                _node("服务器尚未初始化管理员", "[40,200][800,280]", clickable=False),
                _node("打开初始化向导（/setup）", "[40,320][1040,420]", cls="android.widget.Button"),
                _node("切换为电纸书模式", "[40,700][1040,820]", cls="android.widget.Button"),
            )
        elif self.screen == "eink_checking":
            self.eink_checking_polls += 1
            if self.eink_checking_polls >= 2:
                self.screen = "eink_settled"
                return self.dump_ui_xml(local_xml)
            xml = _xml_doc(
                _node("正在启动本机内嵌书库…", "[100,800][980,880]", clickable=False),
                _node("返回标准彩色模式", "[200,1000][880,1100]"),
            )
        elif self.screen == "eink_settled":
            if self.fail_eink_403_ui:
                xml = _xml_doc(
                    _node("请求失败（HTTP 403）", "[100,800][980,880]", clickable=False),
                    _node("返回标准彩色模式", "[200,1000][880,1100]"),
                )
            elif self.mode == "shortcut_shelf_bypass":
                xml = _xml_doc(
                    _node("最近添加", "[40,80][240,150]"),
                    _node("设置", "[880,80][1040,150]"),
                    _node("首页", "[20,1780][200,1890]"),
                    _node("书库", "[220,1780][400,1890]"),
                )
            else:
                xml = _xml_doc(
                    _node("MangaAlpha 墨水屏", "[40,80][500,150]", clickable=False),
                    _node("本机内嵌书库", "[40,180][400,240]", clickable=False),
                    _node("本机地址：127.0.0.1:40312", "[40,260][600,320]", clickable=False),
                    _node("本机书库尚未初始化管理员", "[40,360][800,430]", clickable=False),
                    _node("连接检测", "[40,600][1040,700]"),
                    _node("返回标准彩色模式", "[40,820][520,920]"),
                    _node("打开手机端设置", "[560,820][1040,920]"),
                )
        elif self.screen == "eink_settings":
            xml = _xml_doc(
                _node("墨水屏设置", "[40,80][380,150]", clickable=False),
                _node("账户与服务器", "[40,220][420,280]", clickable=False),
                _node("返回标准彩色模式", "[40,900][520,1000]"),
            )
        elif self.screen == "permission_dialog":
            xml = _xml_doc(
                _node(
                    "Allow",
                    "[540,1100][960,1200]",
                    pkg="com.google.android.permissioncontroller",
                    cls="android.widget.Button",
                )
            )
        elif self.screen == "main_return_bypass":
            xml = _xml_doc(
                _node("仍尝试继续打开", "[200,900][880,1000]", cls="android.widget.Button"),
            )
        else:  # main_return_settled
            if self.mode == "shortcut_shelf_bypass":
                xml = _xml_doc(
                    _node("首页", "[40,1780][200,1880]"),
                    _node("书库", "[320,1780][480,1880]"),
                    _node("设置", "[840,1780][1000,1880]"),
                )
            else:
                xml = _xml_doc(
                    _node("服务器尚未初始化管理员", "[80,240][700,320]", clickable=False),
                    _node("打开初始化向导（/setup）", "[80,980][1000,1080]", cls="android.widget.Button"),
                )
        local_xml.write_text(xml, encoding="utf-8")
        return xml

    def tap(self, x: int, y: int) -> None:
        self.taps.append((x, y))
        if self.screen == "reader" and self.immersive_cling and x >= 700 and 450 <= y <= 600:
            self.immersive_cling = False
        elif self.screen == "main_series" and x >= 800 and y >= 1700:
            self.screen = "mihon_settings"
        elif self.screen == "mihon_settings" and 300 <= y <= 450:
            self.service_alive = True
            self.screen = "mihon_local_setup"
        elif self.screen in ("mihon_settings", "mihon_local_setup") and 650 <= y <= 850:
            self.service_alive = True
            self.screen = "eink_checking"
            self.logcat_lines.append(
                f"12-25 12:00:05.100  2502  2502 I ActivityTaskManager: Displayed {STANDARD_PKG}/.EinkBookshelfActivity: +180ms"
            )
            if self.inject_logcat_403:
                self.logcat_lines.append(
                    "12-25 12:00:06.200  2502  2560 E EinkBookshelfApi: HTTP 403 Forbidden on http://127.0.0.1:40312/admin/api/auth/status"
                )
        elif self.screen == "eink_settled":
            if self.mode == "shortcut_shelf_bypass" and x >= 850 and y <= 200:
                self.screen = "eink_settings"
            elif y >= 780:
                self._transition_return_to_main()
        elif self.screen == "eink_settings" and y >= 850:
            self._transition_return_to_main()
        elif self.screen == "permission_dialog":
            self.return_permission_pending = False
            self.screen = "main_return_bypass" if self.return_bypass_pending else "main_return_settled"
        elif self.screen == "main_return_bypass":
            self.return_bypass_pending = False
            self.screen = "main_return_settled"

    def _transition_return_to_main(self) -> None:
        if self.kill_service_on_return:
            self.service_alive = False
        if self.return_permission_pending:
            self.screen = "permission_dialog"
        elif self.return_bypass_pending:
            self.screen = "main_return_bypass"
        else:
            self.screen = "main_return_settled"
        self.logcat_lines.append(
            f"12-25 12:00:10.300  2502  2502 I ActivityTaskManager: Displayed {STANDARD_PKG}/.mihon.StandardMihonActivity: +140ms"
        )


class Stage5SmokeRunnerTests(unittest.TestCase):
    def test_parse_reader_service_status_variants(self) -> None:
        alive = parse_reader_service_status(DUMPSYS_ALIVE_FG, STANDARD_PKG)
        self.assertTrue(alive["found"])
        self.assertTrue(alive["alive"])
        self.assertTrue(alive["isForeground"])
        self.assertEqual(alive["servicePid"], 2502)
        self.assertEqual(alive["crashCount"], 0)

        missing = parse_reader_service_status(DUMPSYS_NOTHING, STANDARD_PKG)
        self.assertFalse(missing["found"])
        self.assertFalse(missing["alive"])

        app_null = parse_reader_service_status(
            DUMPSYS_ALIVE_FG.replace(
                "app=ProcessRecord{e4f5a6b 2502:io.github.xjogger.mangaalpha/u0a123}",
                "app=null",
            ),
            STANDARD_PKG,
        )
        self.assertTrue(app_null["found"])
        self.assertFalse(app_null["alive"])
        self.assertTrue(app_null["appIsNull"])

        # AOSP omits the `app=` line entirely when ServiceRecord.app == null.
        omitted_app = parse_reader_service_status(
            DUMPSYS_ALIVE_FG.replace(
                "    app=ProcessRecord{e4f5a6b 2502:io.github.xjogger.mangaalpha/u0a123}\n",
                "",
            ),
            STANDARD_PKG,
        )
        self.assertTrue(omitted_app["found"])
        self.assertFalse(omitted_app["alive"])

        destroying = parse_reader_service_status(
            DUMPSYS_ALIVE_FG + "    destroying=true\n",
            STANDARD_PKG,
        )
        self.assertTrue(destroying["found"])
        self.assertFalse(destroying["alive"])
        self.assertTrue(destroying["destroying"])

        crashed = parse_reader_service_status(
            DUMPSYS_ALIVE_FG + "    crashCount=1\n",
            STANDARD_PKG,
        )
        self.assertTrue(crashed["found"])
        self.assertFalse(crashed["alive"])
        self.assertEqual(crashed["crashCount"], 1)

        other_pkg = parse_reader_service_status(
            DUMPSYS_ALIVE_FG.replace(STANDARD_PKG, "com.other.unrelated"),
            STANDARD_PKG,
        )
        self.assertFalse(other_pkg["found"])
        self.assertFalse(other_pkg["alive"])

        multi_block = (
            "ACTIVITY MANAGER SERVICES (dumpsys activity services)\n"
            "  User 0 active services:\n"
            "  * ServiceRecord{111 u0 com.other.pkg/.OtherService}\n"
            "    destroying=true\n"
            "    crashCount=2\n"
            + DUMPSYS_ALIVE_FG.split("User 0 active services:\n", 1)[1]
        )
        parsed_multi = parse_reader_service_status(multi_block, STANDARD_PKG)
        self.assertTrue(parsed_multi["alive"])
        self.assertEqual(parsed_multi["servicePid"], 2502)

    def test_local_eink_ui_state_and_error_detection(self) -> None:
        # Checking screen must stay pending (None), even though escape button is present.
        checking_nodes = parse_ui_nodes(
            _xml_doc(
                _node("正在启动本机内嵌书库…", clickable=False),
                _node("返回标准彩色模式"),
            )
        )
        self.assertIsNone(classify_local_eink_ui_state(checking_nodes))

        # Ephemeral loopback ports containing 403/404 must NOT trigger false positives.
        setup_nodes = parse_ui_nodes(
            _xml_doc(
                _node("本机内嵌书库", clickable=False),
                _node("本机地址：127.0.0.1:40312", clickable=False),
                _node("备用：http://localhost:44042", clickable=False),
                _node("本机书库尚未初始化管理员", clickable=False),
                _node("连接检测"),
                _node("返回标准彩色模式"),
                _node("403", pkg="com.android.systemui", clickable=False),
            )
        )
        self.assertIsNone(find_local_eink_ui_error(setup_nodes))
        st_setup = classify_local_eink_ui_state(setup_nodes)
        self.assertIsNotNone(st_setup)
        self.assertEqual(st_setup["stage"], "server_setup_unclaimed")
        self.assertIsNotNone(st_setup["returnButton"])

        login_nodes = parse_ui_nodes(
            _xml_doc(
                _node("登录书库", clickable=False),
                _node("用户名", clickable=False),
                _node("返回标准彩色模式"),
            )
        )
        st_login = classify_local_eink_ui_state(login_nodes)
        self.assertEqual(st_login["stage"], "login")

        shelf_nodes = parse_ui_nodes(
            _xml_doc(
                _node("首页"),
                _node("书库"),
                _node("设置"),
            )
        )
        st_shelf = classify_local_eink_ui_state(shelf_nodes)
        self.assertEqual(st_shelf["stage"], "shelf")
        self.assertIsNotNone(st_shelf["settingsButton"])

        for bad_text in (
            "请求失败（HTTP 403）",
            "HTTP 404",
            "403 Forbidden",
            "错误403",
            "连接失败，请重试",
            "守卫 Cookie 缺失",
            "GUARD_COOKIE",
            "本机书库已停止",
        ):
            with self.subTest(bad_text=bad_text):
                err_nodes = parse_ui_nodes(_xml_doc(_node(bad_text, clickable=False)))
                self.assertEqual(find_local_eink_ui_error(err_nodes), bad_text)
                with self.assertRaises(RuntimeError):
                    classify_local_eink_ui_state(err_nodes)

        # Standard return UI classification
        self.assertIsNone(
            classify_standard_return_ui_state(parse_ui_nodes(_xml_doc(_node("正在连接本机书库…", clickable=False))))
        )
        self.assertEqual(
            classify_standard_return_ui_state(parse_ui_nodes(_xml_doc(_node("仍尝试继续打开"))))["stage"],
            "bypass",
        )
        self.assertEqual(
            classify_standard_return_ui_state(parse_ui_nodes(_xml_doc(_node("初始化管理员账号", clickable=False))))["stage"],
            "setup",
        )
        self.assertEqual(
            classify_standard_return_ui_state(parse_ui_nodes(_xml_doc(_node("登录书架", clickable=False))))["stage"],
            "login",
        )
        self.assertEqual(
            classify_standard_return_ui_state(parse_ui_nodes(_xml_doc(_node("服务器尚未初始化管理员", clickable=False))))["stage"],
            "setup",
        )
        self.assertEqual(
            classify_standard_return_ui_state(parse_ui_nodes(_xml_doc(_node("登录 MangaAlpha", clickable=False))))["stage"],
            "login",
        )
        self.assertEqual(
            classify_standard_return_ui_state(
                parse_ui_nodes(_xml_doc(_node("首页"), _node("书库"), _node("设置")))
            )["stage"],
            "shelf",
        )
        self.assertEqual(
            classify_standard_return_ui_state(parse_ui_nodes(_xml_doc(_node("书架"), _node("历史"))))["stage"],
            "shelf",
        )
        with self.assertRaises(RuntimeError):
            classify_standard_return_ui_state(parse_ui_nodes(_xml_doc(_node("无法连接本机书库", clickable=False))))

    def test_extract_logcat_delta_and_stage_403_audit(self) -> None:
        before = "L1\nL2\nL3\nL4\n"
        after = "L1\nL2\nL3\nL4\nL5\nL6\n"
        self.assertEqual(extract_logcat_delta(before, after), "L5\nL6")
        self.assertEqual(extract_logcat_delta(before, before), "")

        # Ring buffer trimmed L1 but retains L2..L4 overlap
        after_trimmed = "L2\nL3\nL4\nL5\nL6\n"
        self.assertEqual(extract_logcat_delta(before, after_trimmed), "L5\nL6")

        # Complete wrap falls back to auditing all retained lines
        self.assertEqual(extract_logcat_delta(before, "X1\nX2\n"), "X1\nX2")

        clean_stage = (
            f"12-25 12:00:01.000  2502  2502 I ReaderService: loopback server ready on 127.0.0.1:40312\n"
            f"12-25 12:00:01.500  8888  8890 W OtherApp: HTTP 403 Forbidden from unrelated service\n"
            f"12-25 12:00:02.000  7777  7780 E AndroidRuntime: FATAL EXCEPTION: AsyncTask #1\n"
            f"12-25 12:00:02.000  7777  7780 E AndroidRuntime: Process: com.unrelated.app, PID: 7777\n"
            f"12-25 12:00:02.000  7777  7780 E AndroidRuntime: java.lang.IllegalStateException: ext\n"
        )
        stats = audit_stage_logcat_no_403(clean_stage, STANDARD_PKG, app_pids={2502})
        self.assertEqual(stats["http403Count"], 0)
        self.assertEqual(stats["guardErrorCount"], 0)
        self.assertEqual(stats["fatalExceptions"], 0)
        self.assertEqual(stats["ignoredExternalHttp403"], 1)
        self.assertEqual(stats["ignoredExternalProcessFatals"], 1)

        bad_cases = (
            ("app_http_403", "12-25 12:00:03.000  2502  2510 W EinkApi: request failed HTTP 403"),
            ("app_403_forbidden", "12-25 12:00:03.100  2502  2510 W OriginWebRequests: 403 Forbidden"),
            ("app_status_403", "12-25 12:00:03.200  2502  2510 W GoServer: request completed status=403"),
            ("app_guard_cookie", "12-25 12:00:03.300  2502  2510 W MainActivity: main_frame_error GUARD_COOKIE"),
            ("app_eink_404", "12-25 12:00:03.400  2502  2510 W EinkBookshelf: EinkHttpException: HTTP 404"),
            ("app_fatal", "12-25 12:00:03.500  2502  2510 E AndroidRuntime: FATAL EXCEPTION: main"),
            ("app_uncaught", "12-25 12:00:03.600  2502  2510 E System.err: UncaughtException in coroutine"),
            (
                "symbol_attributed_403",
                f"12-25 12:00:03.700  9999  9999 W Proxy: {STANDARD_PKG} received 403 Forbidden",
            ),
        )
        for label, bad_line in bad_cases:
            with self.subTest(case=label):
                with self.assertRaises(RuntimeError):
                    audit_stage_logcat_no_403(clean_stage + bad_line + "\n", STANDARD_PKG, app_pids={2502})

        # Empty app_pids must fail closed on 403 lines too.
        with self.assertRaises(RuntimeError):
            audit_stage_logcat_no_403(
                "12-25 12:00:03.800  8888  8890 W AnyTag: HTTP 403 Forbidden\n",
                STANDARD_PKG,
                app_pids=set(),
            )

    @patch("android_harness.smoke_runner.time.sleep", return_value=None)
    @patch("android_harness.ui_xml.time.sleep", return_value=None)
    def test_drive_standard_local_eink_roundtrip_ui_and_shortcut_paths(self, _ui_sleep, _smoke_sleep) -> None:
        device = {"screenWidth": 1080, "screenHeight": 1920}

        # Happy path A: pure WebView UI -> SettingsActivity -> EinkBookshelfActivity (unclaimed)
        # -> permission dialog dismissed -> MainActivity setup, ReaderService alive throughout.
        with tempfile.TemporaryDirectory(prefix="ma-stage5-ui-") as td:
            root = Path(td)
            out_dir = root / "out"
            work_dir = root / "work"
            out_dir.mkdir()
            work_dir.mkdir()
            fake_adb = _FakeRoundtripAdb(mode="ui_unclaimed", immersive_cling=True)
            tracked = {2502}
            live = {2502}
            metrics = drive_standard_local_eink_roundtrip(fake_adb, device, out_dir, work_dir, tracked, live)
            self.assertFalse(fake_adb.immersive_cling)
            self.assertEqual(metrics["settingsEntryPath"], "ui")
            self.assertEqual(fake_adb.shortcut_calls, [])
            self.assertTrue(metrics["einkActivityObserved"])
            self.assertEqual(metrics["einkUiStage"], "server_setup_unclaimed")
            self.assertTrue(metrics["readerServiceAliveInEink"])
            self.assertEqual(metrics["readerServicePidInEink"], 2502)
            self.assertTrue(metrics["readerServiceAliveAfterReturn"])
            self.assertEqual(metrics["readerServicePidAfterReturn"], 2502)
            self.assertTrue(metrics["returnedToMainActivity"])
            self.assertEqual(metrics["returnUiStage"], "setup")
            self.assertEqual(len(metrics["screenshots"]), 2)
            self.assertTrue((out_dir / "03-standard-local-eink.png").is_file())
            self.assertTrue((out_dir / "04-standard-return-color.png").is_file())
            self.assertEqual(metrics["logcatAudit"]["http403Count"], 0)

        # Happy path B: shortcut fallback -> EinkBookshelfActivity shelf -> Settings -> return
        # -> legacy WebView bypass -> MainActivity shelf.
        with tempfile.TemporaryDirectory(prefix="ma-stage5-shelf-") as td:
            root = Path(td)
            out_dir = root / "out"
            work_dir = root / "work"
            out_dir.mkdir()
            work_dir.mkdir()
            fake_adb = _FakeRoundtripAdb(mode="shortcut_shelf_bypass")
            # Shorten timeout inside _open_standard_settings_activity via fake monotonic not needed;
            # override wait_for_ui_condition only for the initial nav miss so test runs instantaneously.
            real_wait = __import__("android_harness.smoke_runner", fromlist=["wait_for_ui_condition"]).wait_for_ui_condition

            def fast_wait(adb, xml_path, predicate, timeout_sec, desc, **kwargs):
                if "Settings tab or settings entry" in desc:
                    raise RuntimeError("nav not exposed in test fixture")
                return real_wait(adb, xml_path, predicate, timeout_sec, desc, **kwargs)

            with patch("android_harness.smoke_runner.wait_for_ui_condition", side_effect=fast_wait):
                metrics = drive_standard_local_eink_roundtrip(fake_adb, device, out_dir, work_dir, {2502}, {2502})
            self.assertEqual(metrics["settingsEntryPath"], "shortcut")
            self.assertEqual(len(fake_adb.shortcut_calls), 1)
            self.assertEqual(metrics["einkUiStage"], "shelf")
            self.assertEqual(metrics["returnUiStage"], "shelf")
            self.assertTrue(metrics["readerServiceAliveInEink"])
            self.assertTrue(metrics["readerServiceAliveAfterReturn"])

    @patch("android_harness.smoke_runner.time.sleep", return_value=None)
    @patch("android_harness.ui_xml.time.sleep", return_value=None)
    def test_drive_standard_local_eink_roundtrip_fails_closed(self, _ui_sleep, _smoke_sleep) -> None:
        device = {"screenWidth": 1080, "screenHeight": 1920}

        # Case 1: UI displays HTTP 403 in local E-Ink screen
        with tempfile.TemporaryDirectory(prefix="ma-stage5-403ui-") as td:
            root = Path(td)
            (root / "out").mkdir()
            (root / "work").mkdir()
            fake_adb = _FakeRoundtripAdb(mode="ui_unclaimed", fail_eink_403_ui=True)
            with self.assertRaises(RuntimeError) as ctx:
                drive_standard_local_eink_roundtrip(fake_adb, device, root / "out", root / "work", {2502}, {2502})
            self.assertIn("403", str(ctx.exception))

        # Case 2: ReaderService killed when returning to MainActivity
        with tempfile.TemporaryDirectory(prefix="ma-stage5-svcdead-") as td:
            root = Path(td)
            (root / "out").mkdir()
            (root / "work").mkdir()
            fake_adb = _FakeRoundtripAdb(mode="ui_unclaimed", kill_service_on_return=True)
            with patch(
                "android_harness.smoke_runner.wait_for_reader_service_alive",
                side_effect=lambda adb, pkg, timeout_sec=15.0, *, step_label="": (
                    __import__("android_harness.smoke_runner", fromlist=["wait_for_reader_service_alive"])
                    .parse_reader_service_status(adb.dumpsys_services(pkg), pkg)
                    if __import__("android_harness.smoke_runner", fromlist=["parse_reader_service_status"])
                    .parse_reader_service_status(adb.dumpsys_services(pkg), pkg)["alive"]
                    else (_ for _ in ()).throw(RuntimeError(f"[{step_label}] ReaderService is not alive"))
                ),
            ):
                with self.assertRaises(RuntimeError) as ctx2:
                    drive_standard_local_eink_roundtrip(fake_adb, device, root / "out", root / "work", {2502}, {2502})
                self.assertIn("standard:local_eink_after_return", str(ctx2.exception))

        # Case 3: Logcat emits HTTP 403 during Stage 5
        with tempfile.TemporaryDirectory(prefix="ma-stage5-403log-") as td:
            root = Path(td)
            (root / "out").mkdir()
            (root / "work").mkdir()
            fake_adb = _FakeRoundtripAdb(mode="ui_unclaimed", inject_logcat_403=True)
            with self.assertRaises(RuntimeError) as ctx3:
                drive_standard_local_eink_roundtrip(fake_adb, device, root / "out", root / "work", {2502}, {2502})
            self.assertIn("http403Count", str(ctx3.exception))


if __name__ == "__main__":
    unittest.main()
