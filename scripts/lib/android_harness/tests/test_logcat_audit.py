"""Unit tests for ADB helpers, signal cleanup, PID observation, and fail-closed logcat audit."""

from __future__ import annotations

import os
from pathlib import Path
import signal
import subprocess
import sys
import tempfile
import unittest

from android_harness.adb import (
    AdbClient,
    _TerminationSignal,
    install_signal_handlers,
    parse_am_start_output,
)
from android_harness.logcat_audit import (
    CIRCUIT_BREAKER_MESSAGES,
    analyze_logcat,
    observe_app_pids,
)
from android_harness.real_bubble_runner import PACKAGE_NAME


class AdbAndLogcatAuditTests(unittest.TestCase):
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

    def test_analyze_logcat_fail_closed_app_pid_match(self) -> None:
        pkg = "io.github.xjogger.mangaalpha.eink"
        with tempfile.TemporaryDirectory(prefix="ma-emu-pid-test-") as td:
            tail = Path(td) / "logcat-tail.txt"
            app_java_crash = (
                "04-12 10:00:05.000  2502  2510 E AndroidRuntime: FATAL EXCEPTION: WorkerThread\n"
                "04-12 10:00:05.000  2502  2510 E AndroidRuntime: PID: 2502\n"
                "04-12 10:00:05.000  2502  2510 E AndroidRuntime: java.lang.IllegalStateException: opaque\n"
            )
            with self.assertRaises(RuntimeError) as ctx:
                analyze_logcat(app_java_crash, pkg, tail, app_pids={2502})
            self.assertIn("fatalExceptions", str(ctx.exception))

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
                    '04-12 10:00:02.300  7780  7780 E AndroidRuntime: java.lang.UnsatisfiedLinkError: dlopen failed: library "libgojni.so" not found\n',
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
            with self.assertRaises(RuntimeError):
                analyze_logcat(external_gms, pkg, tail, app_pids=set())

            no_pid_crash = (
                "04-12 10:00:00.001  1000  1000 I ActivityManager: unrelated line\n"
                "E AndroidRuntime: FATAL EXCEPTION: main\n"
                "E AndroidRuntime: java.lang.RuntimeException: no pid header\n"
            )
            with self.assertRaises(RuntimeError):
                analyze_logcat(no_pid_crash, pkg, tail, app_pids={2502})

            bare_debug = "04-12 10:00:02.500  9876  9876 F DEBUG   : backtrace:\n"
            with self.assertRaises(RuntimeError):
                analyze_logcat(bare_debug, pkg, tail, app_pids={2502})

    def test_analyze_logcat_ignores_unrelated_external_process_fatals(self) -> None:
        pkg = "io.github.xjogger.mangaalpha.eink"
        with tempfile.TemporaryDirectory(prefix="ma-emu-ext-test-") as td:
            tail = Path(td) / "logcat-tail.txt"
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

    def test_logcat_oom_circuit_breaker_and_pid_attribution(self) -> None:
        with tempfile.TemporaryDirectory(prefix="ma-rb-logcat-test-") as td:
            tail = Path(td) / "logcat-tail.txt"
            clean = (
                f"12-15 12:00:00.100  2100  2100 I ActivityTaskManager: Displayed {PACKAGE_NAME}/.MainActivity: +320ms\n"
                "12-15 12:00:02.000  9999  9999 E AndroidRuntime: FATAL EXCEPTION: AsyncTask\n"
                "12-15 12:00:02.000  9999  9999 E AndroidRuntime: Process: com.unrelated.bg, PID: 9999\n"
                "12-15 12:00:02.000  9999  9999 E AndroidRuntime: java.lang.OutOfMemoryError: external\n"
            )
            ok = analyze_logcat(
                clean,
                PACKAGE_NAME,
                tail,
                app_pids={2100},
                check_oom=True,
                circuit_breaker_messages=CIRCUIT_BREAKER_MESSAGES,
            )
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
                        analyze_logcat(
                            clean + bad_line + "\n",
                            PACKAGE_NAME,
                            tail,
                            app_pids={2100},
                            check_oom=True,
                            circuit_breaker_messages=CIRCUIT_BREAKER_MESSAGES,
                        )


if __name__ == "__main__":
    unittest.main()
