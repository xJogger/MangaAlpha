"""Stdlib-only tests for the synthetic benchmark's deterministic pieces."""

from contextlib import closing, contextmanager, nullcontext
import http.client
import json
import os
from pathlib import Path
import sqlite3
import tempfile
import time
from types import SimpleNamespace
import unittest
from unittest.mock import MagicMock, Mock, patch
from urllib.parse import urlsplit
import xml.etree.ElementTree as ET

from mock_webdav import DAV, STAT_KEYS, serve_in_thread
from perf_bench import (DATABASE, Results, admin_suite, arguments, classify, cold_copy,
                        exit_code_for_report, json_report, main as perf_main,
                        markdown_report, percentile, run_order, run_version, structural_gate)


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
            fixtures = (Path(directory), {"schemaVersion": 2}, {}, [], "search")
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
        self.assertEqual(percentile([100, 200, 300], 0.95), 290)
        self.assertEqual(set(row["status"] for row in report["gates"]), {"OK", "FAIL", "SKIPPED"})
        self.assertEqual(json.loads(json_report(report)), report)
        self.assertIn("基线 P95", markdown_report(report))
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


if __name__ == "__main__":
    unittest.main()
