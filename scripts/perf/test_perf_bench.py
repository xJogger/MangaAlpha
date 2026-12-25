"""Stdlib-only tests for the synthetic benchmark's deterministic pieces."""

from contextlib import closing, contextmanager, nullcontext
import http.client
import json
import os
from pathlib import Path
import sqlite3
import sys
import tempfile
import time
from types import SimpleNamespace
import unittest
from unittest.mock import MagicMock, Mock, patch
from urllib.error import HTTPError
from urllib.parse import urlsplit
import io
import xml.etree.ElementTree as ET

_SCRIPT_DIR = Path(__file__).resolve().parent
if str(_SCRIPT_DIR) not in sys.path:
    sys.path.insert(0, str(_SCRIPT_DIR))

from mock_webdav import DAV, STAT_KEYS, serve_in_thread
from perf_bench import (BenchError, DATABASE, FIXTURE_VERSION, Results, admin_suite,
                        arguments, browse_suite, classify, cold_copy, css_attr_value,
                        exit_code_for_report, json_report, main as perf_main,
                        markdown_report, percentile, run_order, run_server, run_version,
                        structural_gate)


class MockWebDAVTest(unittest.TestCase):
    def setUp(self):
        root = Path(self.enter_temporary())
        self.archive = root / "synthetic 50p.cbz"
        with self.archive.open("wb") as file:
            file.write(b"0123456789")
            file.truncate(1024 * 1024 + 17)
        (root / "synthetic folder").mkdir()
        self.root = root
        self.server = self.start_server()

    def enter_temporary(self):
        directory = tempfile.TemporaryDirectory()
        self.addCleanup(directory.cleanup)
        return directory.name

    def start_server(self, **options):
        manager = serve_in_thread(self.root, **options)
        server = manager.__enter__()
        self.addCleanup(manager.__exit__, None, None, None)
        return server

    def request(self, method, path="/dav/synthetic%2050p.cbz", authorized=True, server=None, **headers):
        if authorized:
            headers["Authorization"] = "Basic cGVyZmRhdjpwZXJmZGF2cGFzcw=="
        address = urlsplit((server or self.server).url)
        with closing(http.client.HTTPConnection(address.hostname, address.port, timeout=3)) as client:
            client.request(method, path, headers=headers)
            result = client.getresponse()
            return result.status, result.headers, result.read()

    def test_propfind_depth_auth_and_options(self):
        self.assertEqual(self.request("PROPFIND", "/dav", authorized=False)[0], 401)
        code, headers, _ = self.request("OPTIONS", "/dav")
        self.assertEqual(code, 200)
        self.assertEqual(headers["DAV"], "1")
        self.assertIn("PROPFIND", headers["Allow"])
        code, _, body = self.request("PROPFIND", "/dav", Depth="0")
        self.assertEqual(code, 207)
        shallow = ET.fromstring(body).findall(DAV + "response")
        self.assertEqual(len(shallow), 1)
        self.assertIsNotNone(shallow[0].find(".//" + DAV + "collection"))
        code, _, body = self.request("PROPFIND", "/dav", Depth="1")
        self.assertEqual(code, 207)
        entries = {node.findtext(DAV + "href"): node for node in ET.fromstring(body)}
        archive = entries["/dav/synthetic%2050p.cbz"]
        self.assertEqual(archive.findtext(".//" + DAV + "getcontentlength"), str(self.archive.stat().st_size))
        self.assertTrue(archive.findtext(".//" + DAV + "getlastmodified").endswith("GMT"))
        self.assertIsNotNone(entries["/dav/synthetic%20folder/"].find(".//" + DAV + "collection"))
        self.assertEqual(self.request("PROPFIND", "/dav", Depth="infinity")[0], 403)
        self.assertEqual(self.request("HEAD", "/dav/%2e%2e/fixture")[0], 404)
        self.assertEqual(self.server.snapshot()["propfindCount"], 4)

    def test_head_range_blocking_and_phase_reset(self):
        size = self.archive.stat().st_size
        code, headers, body = self.request("HEAD")
        self.assertEqual((code, headers["Content-Length"], body), (200, str(size), b""))
        code, headers, body = self.request("GET", Range="bytes=2-6")
        self.assertEqual((code, headers["Content-Range"], headers["Accept-Ranges"], body),
                         (206, f"bytes 2-6/{size}", "bytes", b"23456"))
        code, _, body = self.request("GET", Range="bytes=-3")
        self.assertEqual((code, body), (206, b"\0" * 3))
        code, headers, _ = self.request("GET", Range=f"bytes={size}-")
        self.assertEqual((code, headers["Content-Range"]), (416, f"bytes */{size}"))
        self.assertEqual(self.request("GET")[0], 403)
        counts = self.server.snapshot()
        self.assertEqual(counts, dict(propfindCount=0, headCount=1, rangeCount=3, rangeBytes=8,
                                     fullGetCount=1, fullGetViolations=1, totalRequests=5))
        self.server.reset()
        self.assertEqual(self.server.snapshot(), dict.fromkeys(STAT_KEYS, 0))
        self.assertEqual(counts["totalRequests"], 5)

    def test_allowed_full_get_still_records_violation(self):
        server = self.start_server(allow_full_get=True)
        code, _, body = self.request("GET", server=server)
        self.assertEqual((code, len(body)), (200, self.archive.stat().st_size))
        self.assertEqual(server.snapshot()["fullGetViolations"], 1)
        self.assertEqual(server.snapshot()["rangeBytes"], 0)

    def test_rtt_can_be_changed_while_running(self):
        self.server.configure(80)
        start = time.monotonic()
        self.assertEqual(self.request("GET", Range="bytes=0-0")[0], 206)
        self.assertGreaterEqual(time.monotonic() - start, 0.075)
        self.server.configure(0)
        self.assertEqual(self.server.delay, 0)
        for delay in (-1, float("inf"), float("nan")):
            with self.assertRaises(ValueError):
                self.server.configure(delay)

    def test_in_flight_transfer_stays_in_its_original_phase(self):
        old, _ = self.server.begin("GET", True)
        self.server.reset()
        self.server.add(old, "rangeBytes", 100)
        self.assertEqual(self.server.snapshot()["rangeBytes"], 0)
        self.assertEqual(old["rangeBytes"], 100)


class AdminBenchmarkTest(unittest.TestCase):
    def test_pages_record_their_own_api_visible_time_and_gates(self):
        routes = {
            "/admin": ("overview", "/admin/api/status", {}),
            "/admin?tab=settings": ("settings", "/admin/api/cache", {"rangeCount": 1}),
            "/admin?tab=libraries": ("libraries", "/admin/api/libraries", {"fullGetCount": 1}),
            "/admin?tab=jobs": ("jobs", "/admin/api/scans", {}),
        }
        visited = []
        session, dav = MagicMock(), Mock()

        def goto(route):
            visited.append(route)

        @contextmanager
        def expect_response(matches):
            response = SimpleNamespace()
            yield response
            path = routes[visited[-1]][1]
            response.value = SimpleNamespace(url=f"http://localhost{path}?limit=25", ok=True)
            self.assertTrue(matches(response.value))
            self.assertFalse(matches(SimpleNamespace(url="http://localhost/admin/api/auth/status")))

        def network_records(path):
            self.assertEqual(path, routes[visited[-1]][1])
            return [{"ms": 41, "status": 200}]

        session.goto.side_effect = goto
        session.page.expect_response.side_effect = expect_response
        session.page.is_closed.return_value = False
        session.page.locator.return_value.all_inner_texts.return_value = ["5", "240", "2400"]
        session.network.for_path.side_effect = network_records
        session.network.counters.side_effect = lambda: {"http5xxCount": int(visited[-1].endswith("jobs"))}
        dav.snapshot.side_effect = lambda: {**dict.fromkeys(STAT_KEYS, 0), **routes[visited[-1]][2]}

        results = Results()
        admin_suite(session, dav, results, "lan", "candidate", 1, TimeoutError)
        report = results.report("smoke", 1, False)
        self.assertEqual(visited, list(routes))
        self.assertEqual(session.page.locator.return_value.first.wait_for.call_count, 4)
        self.assertEqual({row["scenario"]: row["candidate"] for row in report["gates"]}, {
            "admin.overview": [], "admin.settings": ["archive_read_during_browse"],
            "admin.libraries": ["archive_read_during_browse"], "admin.jobs": ["http_5xx"],
        })
        for name, _, _ in routes.values():
            rows = {row["metric"]: row for row in report["metrics"] if row["scenario"] == f"admin.{name}"}
            self.assertEqual(rows["api_response"]["candidate"]["p95"], 41)
            self.assertGreaterEqual(rows[f"{name}_visible"]["candidate"]["p95"], 0)

    def test_admin_runs_once_after_login_before_warmup(self):
        events = []
        results, dav = Results(), Mock(url="http://localhost/dav")
        session = Mock()
        session.network.total_5xx = 0
        session.login.side_effect = lambda *_: events.append("login")

        def run_reader(_session, _dav, _results, _profile, _version, _number, _assets, low, *_):
            events.append("low" if low else "read")

        with tempfile.TemporaryDirectory() as directory:
            binary = Path(directory) / "fixture-server"
            binary.touch()
            args = SimpleNamespace(candidate_binary=binary, startup_timeout=1, timeout=1)
            fixtures = (Path(directory), {"schemaVersion": FIXTURE_VERSION}, {}, [], "search")
            with patch.multiple(
                "perf_bench",
                cold_copy=Mock(return_value=binary.parent),
                run_server=Mock(side_effect=lambda *_: nullcontext(("http://localhost", 1))),
                Session=Mock(return_value=session),
                admin_suite=Mock(side_effect=lambda *_: events.append("admin")),
                browse_suite=Mock(side_effect=lambda *_: events.append("browse")),
                reader_suite=run_reader,
            ):
                run_version(None, args, fixtures, dav, results, "lan", "candidate", 1, TimeoutError)
        self.assertEqual(events, ["login", "admin", "browse", "read", "login", "low"])

    def test_admin_metrics_use_api_and_browser_thresholds(self):
        results = Results()
        for number, (api, visible) in enumerate(((55, 520), (40, 400), (55, 520)), 1):
            for version, a, b in (("baseline", 40, 400), ("candidate", api, visible)):
                results.record("lan", "admin.overview", version, number, [
                    ("api_response", "api", "ms", [a]),
                    ("overview_visible", "browser", "ms", [b]),
                ])
        rows = {row["metric"]: row for row in results.report("smoke", 3, True)["metrics"]}
        self.assertEqual(rows["api_response"]["threshold"], ">20% & >10 ms (≥2 轮)")
        self.assertEqual(rows["overview_visible"]["threshold"], ">20% & >100 ms (≥2 轮)")
        self.assertEqual({row["status"] for row in rows.values()}, {"REGRESSION"})


class ResultTest(unittest.TestCase):
    def test_regression_requires_both_thresholds_and_two_rounds(self):
        self.assertEqual(classify(5 / .21, 5 / .21 + 5, [(5 / .21, 5 / .21 + 5)] * 3, "api"), "OK")
        old = 120 / .21
        self.assertEqual(classify(old, old + 120, [(old, old + 120), (old, old), (old, old)], "browser"), "OK")
        self.assertEqual(classify(old, old + 120, [(old, old + 120), (old, old), (old, old + 120)], "browser"),
                         "REGRESSION")
        self.assertEqual(classify(100, 120, [(100, 120)] * 3, "api"), "OK")
        self.assertEqual(classify(30, 40, [(30, 40)] * 3, "api"), "OK")
        self.assertEqual(classify(200, 300, [(200, 300)] * 3, "browser"), "OK")
        self.assertEqual(classify(50, 65, [(50, 65)] * 3, "api"), "REGRESSION")
        self.assertEqual(classify(100, 49, [], "browser"), "IMPROVED")
        self.assertEqual(classify(100, 50, [], "browser"), "OK")
        self.assertEqual(classify(None, None, [], "browser", structural_ok=False), "FAIL")

    def test_structure_overrides_timing(self):
        counts = dict.fromkeys(STAT_KEYS, 0)
        self.assertFalse(structural_gate(counts, 0, browsing=True))
        counts["rangeCount"] = counts["fullGetCount"] = counts["fullGetViolations"] = 1
        self.assertEqual(set(structural_gate(counts, 1, browsing=True, low_headers_ok=False)),
                         {"archive_read_during_browse", "full_archive_get", "http_5xx", "low_bandwidth_header"})
        self.assertEqual(structural_gate(counts, 0), ["full_archive_get"])

    def test_interleaving(self):
        self.assertEqual(list(run_order(3, True)),
                         [(1, ("baseline", "candidate")), (2, ("candidate", "baseline")),
                          (3, ("baseline", "candidate"))])
        self.assertEqual(list(run_order(2, False)), [(1, ("candidate",)), (2, ("candidate",))])

    def test_aggregate_reports_and_privacy(self):
        results = Results()
        results.skip("lan", "reader.local.low.cold", "baseline")
        for n, pairs in enumerate(((400, 525), (400, 400), (400, 525)), 1):
            for version, duration in zip(("baseline", "candidate"), pairs):
                results.record("lan", "home", version, n, [
                    ("first_card", "browser", "ms", [duration]),
                ], {"rangeBytes": 0})
        results.record("wan", "series.big", "candidate", 1, [], failures=["http_5xx"])
        results.record("lan", "reader.local.low.cold", "candidate", 1, [
            ("decoded", "browser", "ms", [600]),
        ])
        report = results.report("smoke", 3, True)
        self.assertEqual(report["status"], "FAIL")
        first_card = next(row for row in report["metrics"] if row["metric"] == "first_card")
        self.assertEqual(first_card["status"], "REGRESSION")
        self.assertEqual(first_card["deltaMs"], 125)
        self.assertEqual(first_card["deltaPct"], 31.25)
        self.assertEqual(first_card["candidate"]["max"], 525)
        self.assertEqual(first_card["candidate"]["p99"], round(percentile([400, 525, 525], 0.99), 2))
        self.assertEqual(first_card["candidate"]["p99_ms"], first_card["candidate"]["p99"])
        range_bytes = next(row for row in report["metrics"] if row["metric"] == "rangeBytes")
        self.assertEqual(range_bytes["candidate"]["p99"], 0.0)
        self.assertNotIn("p99_ms", range_bytes["candidate"])
        self.assertEqual(percentile([100, 200, 300], 0.95), 290)
        self.assertEqual(percentile([100, 200, 300], 0.99), 298)
        self.assertEqual(set(row["status"] for row in report["gates"]), {"OK", "FAIL", "SKIPPED"})
        self.assertEqual(json.loads(json_report(report)), report)
        self.assertIn("基线 P95", markdown_report(report))
        self.assertIn("| P50 | P95 | P99 | Max | 均值 |", markdown_report(report))
        self.assertIn("🔴 REGRESSION", markdown_report(report))
        for output in (json_report(report), markdown_report(report)):
            self.assertNotIn("/home/", output)
            self.assertNotRegex(output, r'\b(?:10\.\d+\.\d+\.\d+|172\.(?:1[6-9]|2\d|3[01])\.\d+\.\d+|192\.168\.\d+\.\d+)\b')
            self.assertNotIn("Authorization", output)

    def test_clone_rebinds_dav_and_removes_only_clone_caches(self):
        for column in ("url", "base_url"):
            with self.subTest(column=column), tempfile.TemporaryDirectory() as work:
                root = Path(work)
                fixture = root / "fixture"
                archives = fixture / "archives"
                archives.mkdir(parents=True)
                master = fixture / "data"
                (master / "cache").mkdir(parents=True)
                (master / "cache" / "chunk").touch()
                with closing(sqlite3.connect(master / DATABASE)) as db, db:
                    db.execute(f"CREATE TABLE webdav_accounts({column} TEXT)")
                    db.execute("INSERT INTO webdav_accounts VALUES('stale')")
                    db.execute("CREATE TABLE libraries(id TEXT, provider_type TEXT, root_path TEXT)")
                    db.execute("INSERT INTO libraries VALUES('lib','local','archives/books')")
                    db.execute("CREATE TABLE settings(key TEXT PRIMARY KEY,value TEXT,updated_at TEXT)")
                    db.execute("CREATE TABLE zip_indexes(version TEXT)")
                    db.execute("INSERT INTO zip_indexes VALUES('old')")
                    db.execute("CREATE TABLE cache_entries(size INTEGER)")
                    db.execute("INSERT INTO cache_entries VALUES(100)")
                    db.execute("CREATE TABLE downurl_cache(file_id TEXT)")
                    db.execute("INSERT INTO downurl_cache VALUES('old')")
                bangumi = master / "bangumi" / "bangumi-archive.db"
                bangumi.parent.mkdir()
                bangumi.touch()
                server_url = "http://127.0.0.1:12345/dav"
                run = root / "run"
                run.mkdir()
                data = cold_copy(fixture, run, server_url)
                self.assertFalse((data / "cache").exists())
                self.assertTrue((master / "cache" / "chunk").is_file())
                if os.name == "posix":
                    self.assertEqual(data.stat().st_mode & 0o777, 0o700)
                with closing(sqlite3.connect(data / DATABASE)) as db:
                    self.assertEqual(db.execute(f"SELECT {column} FROM webdav_accounts").fetchone()[0], server_url)
                    self.assertEqual(db.execute("SELECT root_path FROM libraries").fetchone()[0],
                                     str(archives / "books"))
                    self.assertEqual(db.execute("SELECT COUNT(*) FROM zip_indexes").fetchone()[0], 0)
                    self.assertEqual(db.execute("SELECT COUNT(*) FROM cache_entries").fetchone()[0], 0)
                with closing(sqlite3.connect(master / DATABASE)) as db:
                    self.assertEqual(db.execute(f"SELECT {column} FROM webdav_accounts").fetchone()[0], "stale")
                    self.assertEqual(db.execute("SELECT version FROM zip_indexes").fetchone()[0], "old")
                data = cold_copy(fixture, root / "run-v2", server_url, keep_seeded_caches=True)
                self.assertTrue((data / "bangumi" / bangumi.name).is_file())
                self.assertFalse((data / "cache").exists())
                with closing(sqlite3.connect(data / DATABASE)) as db:
                    self.assertEqual(db.execute("SELECT version FROM zip_indexes").fetchone()[0], "old")
                    self.assertEqual(db.execute("SELECT size FROM cache_entries").fetchone()[0], 100)
                    self.assertEqual(db.execute("SELECT COUNT(*) FROM downurl_cache").fetchone()[0], 0)

    def test_timing_regression_policy_fail_vs_warn(self):
        # Timing-only REGRESSION report (all structural gates OK).
        reg_results = Results()
        for n, pairs in enumerate(((400, 525), (400, 400), (400, 525)), 1):
            for version, duration in zip(("baseline", "candidate"), pairs):
                reg_results.record("lan", "home", version, n, [
                    ("first_card", "browser", "ms", [duration]),
                ], {"rangeBytes": 0})
        reg_report = reg_results.report("smoke", 3, True)
        self.assertEqual(reg_report["status"], "REGRESSION")

        # Structural FAIL report (must fail under both fail and warn policies).
        fail_results = Results()
        fail_results.record("wan", "series.big", "candidate", 1, [
            ("details_visible", "browser", "ms", [120]),
        ], failures=["archive_read_during_browse"])
        fail_report = fail_results.report("smoke", 1, False)
        self.assertEqual(fail_report["status"], "FAIL")

        # Clean OK report.
        ok_results = Results()
        ok_results.record("lan", "home", "candidate", 1, [
            ("first_card", "browser", "ms", [100]),
        ])
        ok_report = ok_results.report("smoke", 1, False)
        self.assertEqual(ok_report["status"], "OK")

        # Default CLI policy must remain 'fail' for backwards compatibility.
        parsed_default = arguments(["--candidate-binary", "/tmp/bin", "--fixture-dir", "/tmp/fix"])
        self.assertEqual(parsed_default.timing_regression_policy, "fail")
        parsed_warn = arguments([
            "--candidate-binary", "/tmp/bin", "--fixture-dir", "/tmp/fix",
            "--timing-regression-policy", "warn",
        ])
        self.assertEqual(parsed_warn.timing_regression_policy, "warn")

        # Exit code matrix.
        self.assertEqual(exit_code_for_report(fail_report, "fail"), 1)
        self.assertEqual(exit_code_for_report(fail_report, "warn"), 1)
        self.assertEqual(exit_code_for_report(reg_report, "fail"), 1)
        self.assertEqual(exit_code_for_report(reg_report, "warn"), 0)
        self.assertEqual(exit_code_for_report(ok_report, "fail"), 0)
        self.assertEqual(exit_code_for_report(ok_report, "warn"), 0)

        # Markdown rendering: warn + REGRESSION adds top > [!WARNING] summary block.
        md_warn_reg = markdown_report(reg_report, timing_regression_policy="warn")
        self.assertTrue(md_warn_reg.startswith("> [!WARNING]\n"), md_warn_reg[:200])
        self.assertIn("lan / home / first_card (ms)", md_warn_reg)
        self.assertIn("🟡 REGRESSION (WARN)", md_warn_reg)
        self.assertNotIn("> [!WARNING]", markdown_report(reg_report, timing_regression_policy="fail"))
        self.assertNotIn("> [!WARNING]", markdown_report(fail_report, timing_regression_policy="warn"))
        self.assertNotIn("> [!WARNING]", markdown_report(ok_report, timing_regression_policy="warn"))

        # End-to-end main() CLI verification across FAIL / REGRESSION / OK under warn & fail.
        with tempfile.TemporaryDirectory() as work:
            root = Path(work)
            for label, report, policy, want_rc, want_warn in (
                ("fail-warn", fail_report, "warn", 1, False),
                ("fail-fail", fail_report, "fail", 1, False),
                ("reg-warn", reg_report, "warn", 0, True),
                ("reg-fail", reg_report, "fail", 1, False),
                ("ok-warn", ok_report, "warn", 0, False),
            ):
                out_md = root / f"{label}.md"
                out_json = root / f"{label}.json"
                with patch("perf_bench.benchmark", return_value=report):
                    rc = perf_main([
                        "--candidate-binary", str(root / "bin"),
                        "--fixture-dir", str(root / "fix"),
                        "--timing-regression-policy", policy,
                        "--out-md", str(out_md),
                        "--out-json", str(out_json),
                    ])
                self.assertEqual(rc, want_rc, label)
                md_text = out_md.read_text(encoding="utf-8")
                self.assertEqual(md_text.startswith("> [!WARNING]\n"), want_warn, label)
                self.assertEqual(json.loads(out_json.read_text(encoding="utf-8"))["status"], report["status"])


class ReadinessAndTagBenchmarkTest(unittest.TestCase):
    def test_fixture_version_and_css_attr_escaping(self):
        self.assertEqual(FIXTURE_VERSION, 3)
        self.assertEqual(css_attr_value('Tag"1\\a'), 'Tag\\"1\\\\a')
        self.assertEqual(css_attr_value("line1\nline2\r"), "line1\\a line2\\d ")

    def test_run_server_polls_health_until_upgrading_clears_before_auth_status(self):
        def make_resp(payload, status=200):
            raw = io.BytesIO(json.dumps(payload).encode("utf-8"))
            raw.status = status
            return raw

        for label, health_responses in (
            ("upgrading_then_done", [
                {"service": "mangaalpha", "status": "ok", "upgrading": True},
                {"service": "mangaalpha", "status": "ok", "upgrading": True},
                {"service": "mangaalpha", "status": "ok", "upgrading": False},
            ]),
            ("legacy_health_without_upgrading_key", [
                {"status": "ok"},
            ]),
        ):
            with self.subTest(label=label), tempfile.TemporaryDirectory() as work:
                root = Path(work)
                data = root / "data"
                data.mkdir()
                binary = root / "server"
                binary.touch()
                requested = []
                health_iter = iter(health_responses)
                upgrading_state = {"done": False}

                class FakeOpener:
                    def open(self, url, timeout=2):
                        path = urlsplit(url).path
                        requested.append(path)
                        if path == "/health":
                            payload = next(health_iter)
                            if not payload.get("upgrading"):
                                upgrading_state["done"] = True
                            return make_resp(payload)
                        if path == "/admin/api/auth/status":
                            if not upgrading_state["done"]:
                                raise HTTPError(url, 503, "maintenance", hdrs=None, fp=None)
                            return make_resp({"claimed": True})
                        raise AssertionError(f"unexpected URL {url}")

                class FakeProcess:
                    def __init__(self, stdout):
                        stdout.write(b'level=INFO msg="server listening" address=127.0.0.1:43210\n')
                        stdout.flush()
                        self._code = None

                    def poll(self):
                        return self._code

                    def terminate(self):
                        self._code = 0

                    def wait(self, timeout=None):
                        self._code = 0
                        return 0

                with patch("perf_bench.build_opener", return_value=FakeOpener()), \
                     patch("perf_bench.subprocess.Popen", side_effect=lambda *a, **kw: FakeProcess(kw["stdout"])), \
                     patch("perf_bench.time.sleep", return_value=None):
                    with run_server(binary, data, timeout=5) as (origin, startup_ms):
                        self.assertEqual(origin, "http://127.0.0.1:43210")
                        self.assertGreaterEqual(startup_ms, 0)

                self.assertEqual(requested[-1], "/admin/api/auth/status")
                self.assertEqual(requested.count("/admin/api/auth/status"), 1)
                self.assertEqual(requested.count("/health"), len(health_responses))

    def test_run_server_still_raises_http_5xx_after_health_ready(self):
        with tempfile.TemporaryDirectory() as work:
            root = Path(work)
            data = root / "data"
            data.mkdir()
            binary = root / "server"
            binary.touch()

            class FakeOpener:
                def open(self, url, timeout=2):
                    path = urlsplit(url).path
                    if path == "/health":
                        raw = io.BytesIO(json.dumps({"status": "ok", "upgrading": False}).encode("utf-8"))
                        raw.status = 200
                        return raw
                    raise HTTPError(url, 500, "internal error", hdrs=None, fp=None)

            class FakeProcess:
                def __init__(self, stdout):
                    stdout.write(b'level=INFO msg="server listening" address=127.0.0.1:43211\n')
                    stdout.flush()
                    self._code = None

                def poll(self):
                    return self._code

                def terminate(self):
                    self._code = 0

                def wait(self, timeout=None):
                    self._code = 0
                    return 0

            with patch("perf_bench.build_opener", return_value=FakeOpener()), \
                 patch("perf_bench.subprocess.Popen", side_effect=lambda *a, **kw: FakeProcess(kw["stdout"])), \
                 patch("perf_bench.time.sleep", return_value=None):
                with self.assertRaises(BenchError) as ctx:
                    with run_server(binary, data, timeout=5):
                        pass
            self.assertEqual(str(ctx.exception), "http_5xx")

    def test_browse_suite_tag_picker_resets_round2_handles_cache_and_matches_exact_tag_name(self):
        events = []
        queried_selectors = []
        clicked_buttons = []
        state = {
            "url": "http://127.0.0.1:8080/libraries",
            "top_items": ["Tag10", "CommonTag"],
            "visible_items": [],
            "tag_search_queries": [],
        }

        class FakeLocator:
            def __init__(self, selector, parent=None):
                self.selector = selector
                self.parent = parent

            @property
            def first(self):
                return self

            def wait_for(self, **kwargs):
                events.append(("wait_for", self.selector))

            def count(self):
                if self.selector == "#f-tag":
                    return 1
                if self.selector.startswith('.tax-picker-item[data-tax-name="'):
                    queried_selectors.append(self.selector)
                    name = self.selector[len('.tax-picker-item[data-tax-name="'):-2]
                    return 1 if name in state["visible_items"] else 0
                return 0

            def is_hidden(self):
                return False

            def evaluate(self, expr):
                if self.selector == "#f-tag":
                    return "BUTTON"
                return True

            def click(self):
                events.append(("click", self.selector))
                if self.selector == "#f-tag":
                    # Simulate frontend memory cache: populates popover items WITHOUT issuing HTTP request
                    state["visible_items"] = list(state["top_items"])
                elif self.selector == 'button.tax-picker-inc[data-tax-act="include"]':
                    clicked_buttons.append((self.parent.selector, self.selector))
                    name = self.parent.selector[len('.tax-picker-item[data-tax-name="'):-2]
                    state["url"] = f"http://127.0.0.1:8080/libraries?tag_all={name}"
                    state["last_response_url"] = f"http://127.0.0.1:8080/api/v1/series?tag_all={name}"

            def fill(self, value):
                events.append(("fill", self.selector, value))
                if self.selector == ".tax-picker-search":
                    state["tag_search_queries"].append(value)
                    state["visible_items"] = [value]
                    state["last_tag_search_url"] = f"http://127.0.0.1:8080/admin/api/bookshelf/tags?q={value}"

            def locator(self, child_selector):
                return FakeLocator(child_selector, parent=self)

        class FakePage:
            @property
            def url(self):
                return state["url"]

            def is_closed(self):
                return False

            def locator(self, selector):
                return FakeLocator(selector)

            def add_init_script(self, _):
                pass

            def wait_for_function(self, _):
                pass

            def evaluate(self, _):
                return {"fcp": 10, "card": 20, "ready": 30}

            @contextmanager
            def expect_response(self, predicate):
                box = SimpleNamespace()
                yield box
                if state.get("last_tag_search_url"):
                    url = state.pop("last_tag_search_url")
                    resp = SimpleNamespace(url=url, ok=True, json=lambda: {"items": [{"name": "Tag1", "count": 1}]})
                    if not predicate(resp):
                        raise AssertionError(f"predicate rejected {url}")
                    box.value = resp
                    return
                if state.get("last_response_url"):
                    url = state.pop("last_response_url")
                    resp = SimpleNamespace(url=url, ok=True, json=lambda: {})
                    if not predicate(resp):
                        raise AssertionError(f"predicate rejected {url}")
                    box.value = resp
                    return
                resp = SimpleNamespace(
                    url="http://127.0.0.1:8080/api/v1/series?page=0",
                    ok=True,
                    json=lambda: {"previousBookId": "b0", "nextBookId": "b2"},
                )
                box.value = resp

        gotos = []
        session = SimpleNamespace(
            page=FakePage(),
            timeout=5,
            network=SimpleNamespace(
                clear=lambda: None,
                idle=lambda _p, _t: True,
                counters=lambda: {"requestCount": 1, "responseBytes": 100, "apiRequestCount": 1, "apiResponseBytes": 50, "http5xxCount": 0},
                for_path=lambda *paths: [{"ms": 12, "status": 200}],
            ),
            goto=lambda path: (
                gotos.append(path),
                state.__setitem__("url", f"http://127.0.0.1:8080{path}"),
                state.__setitem__("last_response_url", "http://127.0.0.1:8080/api/v1/series" if path == "/libraries" else None),
            ),
            settings=lambda _: None,
            call=lambda path, *a, **kw: {"totalPages": 10} if "/series" in path else {},
        )
        dav = SimpleNamespace(reset=lambda: None, snapshot=lambda: dict.fromkeys(STAT_KEYS, 0))
        slots = {
            "bigSeriesId": "s-big", "medianSeriesId": "s-med", "oneshotSeriesId": "s-one", "unionSeriesId": "s-uni",
            "firstBookId": "b-1", "midBookId": "b-2", "lastBookId": "b-3", "unionBookId": "b-u",
        }
        results = Results()

        tag_scenes = []
        from perf_bench import shelf_scene as real_shelf_scene

        def tracked_shelf_scene(sess, phase, path="/libraries", action=None, **expected):
            if "tag_all" in expected or "tag" in expected:
                tag_scenes.append((expected, state["url"]))
                return real_shelf_scene(sess, phase, path=path, action=action, **expected)
            phase.api_paths = ("/api/v1/series",)
            if action is None:
                sess.goto(path)

        with patch("perf_bench.shelf_scene", side_effect=tracked_shelf_scene), \
             patch("perf_bench.wait_cover", return_value=None), \
             patch("perf_bench.book_ready", return_value=None), \
             patch("perf_bench.SERIES", {}), \
             patch("perf_bench.BOOKS", {}):
            browse_suite(session, dav, results, "lan", "candidate", 1, slots, ["CommonTag", "Tag1"], "query", TimeoutError)

        # Round 1 picked CommonTag from cache without expect_response on #f-tag click;
        # Round 2 saw tag_all in URL, reset to /libraries, refused to false-match Tag10 for Tag1, and searched Tag1.
        self.assertEqual(tag_scenes, [
            ({"tag_all": "CommonTag"}, "http://127.0.0.1:8080/libraries"),
            ({"tag_all": "Tag1"}, "http://127.0.0.1:8080/libraries"),
        ])
        self.assertIn('.tax-picker-item[data-tax-name="CommonTag"]', queried_selectors)
        self.assertIn('.tax-picker-item[data-tax-name="Tag1"]', queried_selectors)
        self.assertIn(("wait_for", ".tax-picker-item, .tax-picker-error"), events)
        self.assertEqual(clicked_buttons, [
            ('.tax-picker-item[data-tax-name="CommonTag"]', 'button.tax-picker-inc[data-tax-act="include"]'),
            ('.tax-picker-item[data-tax-name="Tag1"]', 'button.tax-picker-inc[data-tax-act="include"]'),
        ])
        self.assertEqual(state["tag_search_queries"], ["Tag1"])
        report = results.report("smoke", 1, False)
        self.assertEqual(report["status"], "OK", report)


if __name__ == "__main__":
    unittest.main()
