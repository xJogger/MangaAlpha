"""Unit and real-process smoke E2E tests for scripts/heavy-verify/soak_and_chaos.py."""

from __future__ import annotations

from contextlib import closing, redirect_stderr
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
import io
import json
import os
from pathlib import Path
import shutil
import sqlite3
import subprocess
import sys
import tempfile
import threading
import unittest
from unittest import mock

SCRIPT_DIR = Path(__file__).resolve().parent
REPO_ROOT = SCRIPT_DIR.parent.parent
if str(SCRIPT_DIR) not in sys.path:
    sys.path.insert(0, str(SCRIPT_DIR))

import soak_and_chaos as sc  # noqa: E402


def _create_minimal_audit_db(path: Path) -> None:
    with closing(sqlite3.connect(path)) as conn, conn:
        conn.executescript(
            """
            PRAGMA foreign_keys = ON;
            CREATE TABLE libraries (
                id TEXT PRIMARY KEY
            );
            CREATE TABLE series (
                id TEXT PRIMARY KEY,
                library_id TEXT NOT NULL REFERENCES libraries(id),
                books_count INTEGER NOT NULL DEFAULT 0
            );
            CREATE TABLE books (
                id TEXT PRIMARY KEY,
                series_id TEXT NOT NULL REFERENCES series(id),
                library_id TEXT NOT NULL REFERENCES libraries(id)
            );
            CREATE TABLE shelf_revision (
                id INTEGER PRIMARY KEY CHECK(id=1),
                catalog INTEGER NOT NULL DEFAULT 0,
                progress INTEGER NOT NULL DEFAULT 0,
                bulk_mode INTEGER NOT NULL DEFAULT 0
            );
            CREATE TABLE zip_indexes (
                book_id TEXT PRIMARY KEY,
                version TEXT NOT NULL,
                page_count INTEGER NOT NULL,
                index_json TEXT NOT NULL
            );
            CREATE TABLE series_thumbnails (
                series_id TEXT PRIMARY KEY,
                size INTEGER NOT NULL
            );
            CREATE TABLE book_download_stats (
                book_id TEXT PRIMARY KEY,
                bytes INTEGER NOT NULL,
                duration_ns INTEGER NOT NULL,
                samples INTEGER NOT NULL
            );
            CREATE TABLE cache_entries (
                cache_key TEXT PRIMARY KEY,
                cache_type TEXT NOT NULL,
                size INTEGER NOT NULL
            );
            CREATE TABLE global_stats_rollup (
                id INTEGER PRIMARY KEY CHECK(id=1),
                initialized INTEGER NOT NULL DEFAULT 1,
                zip_index_count INTEGER NOT NULL DEFAULT 0,
                thumb_count INTEGER NOT NULL DEFAULT 0,
                thumb_bytes INTEGER NOT NULL DEFAULT 0,
                dl_bytes INTEGER NOT NULL DEFAULT 0,
                dl_duration_ns INTEGER NOT NULL DEFAULT 0,
                dl_samples INTEGER NOT NULL DEFAULT 0
            );
            CREATE TABLE cache_stats_rollup (
                cache_type TEXT PRIMARY KEY,
                file_count INTEGER NOT NULL DEFAULT 0,
                total_bytes INTEGER NOT NULL DEFAULT 0
            );
            CREATE TABLE external_ingest_logs (
                seq INTEGER PRIMARY KEY AUTOINCREMENT,
                ingest_id TEXT NOT NULL UNIQUE,
                status TEXT NOT NULL
            );

            INSERT INTO libraries(id) VALUES ('lib-1');
            INSERT INTO series(id, library_id, books_count) VALUES ('s-1', 'lib-1', 1), ('s-empty', 'lib-1', 0);
            INSERT INTO books(id, series_id, library_id) VALUES ('book-1', 's-1', 'lib-1');
            INSERT INTO shelf_revision(id, catalog, progress, bulk_mode) VALUES (1, 10, 2, 0);
            INSERT INTO zip_indexes(book_id, version, page_count, index_json)
                VALUES ('book-1', 'v1', 10, '[]');
            INSERT INTO series_thumbnails(series_id, size) VALUES ('s-1', 4096), ('s-2', 2048);
            INSERT INTO book_download_stats(book_id, bytes, duration_ns, samples)
                VALUES ('book-1', 1048576, 50000000, 4);
            INSERT INTO cache_entries(cache_key, cache_type, size)
                VALUES ('k1', 'range', 65536), ('k2', 'range', 32768), ('k3', 'page', 12000);
            INSERT INTO global_stats_rollup(
                id, initialized, zip_index_count, thumb_count, thumb_bytes,
                dl_bytes, dl_duration_ns, dl_samples
            ) VALUES (1, 1, 1, 2, 6144, 1048576, 50000000, 4);
            INSERT INTO cache_stats_rollup(cache_type, file_count, total_bytes)
                VALUES ('range', 2, 98304), ('page', 1, 12000);
            INSERT INTO external_ingest_logs(ingest_id, status)
                VALUES ('ing-1', 'success'), ('ing-2', 'canceled');
            """
        )


def _prefer_ram_temp_parent() -> Path | None:
    shm = Path("/dev/shm")
    if shm.is_dir() and os.access(shm, os.W_OK | os.X_OK):
        return shm
    return None


class SoakAndChaosUnitTests(unittest.TestCase):
    def test_build_dm_delay_table_and_validation(self) -> None:
        table = sc.build_dm_delay_table(62914560, "/dev/loop7", 10, 14)
        self.assertEqual(table, "0 62914560 delay /dev/loop7 0 10 /dev/loop7 0 14")

        table_zero = sc.build_dm_delay_table(2048, "/dev/loop0", 0, 0)
        self.assertEqual(table_zero, "0 2048 delay /dev/loop0 0 0 /dev/loop0 0 0")

        self.assertEqual(sc.parse_blockdev_sectors("62914560\n"), 62914560)
        with self.assertRaises(ValueError):
            sc.build_dm_delay_table(0, "/dev/loop0")
        with self.assertRaises(ValueError):
            sc.build_dm_delay_table(1024, "loop0")
        with self.assertRaises(ValueError):
            sc.build_dm_delay_table(1024, "/dev/loop0", -1, 10)
        with self.assertRaises(ValueError):
            sc.parse_blockdev_sectors("not-a-number")

    def test_summarize_latencies_p99_and_slow_disk_reader_gate(self) -> None:
        empty = sc.summarize_latencies([])
        self.assertEqual(empty["p99Ms"], 0.0)
        self.assertEqual(empty["p99_ms"], 0.0)

        samples = [float(i) for i in range(1, 101)]
        summary = sc.summarize_latencies(samples)
        self.assertEqual(summary["count"], 100)
        self.assertEqual(summary["p50Ms"], 50.5)
        self.assertEqual(summary["p95Ms"], 95.05)
        self.assertEqual(summary["p99Ms"], 99.01)
        self.assertEqual(summary["p99_ms"], 99.01)

        soak_ok = {"metrics": {"buckets": {"reader_image": {"count": 100, "p99Ms": 79.5, "p99_ms": 79.5}}}}
        gate_ok, fail_ok = sc.evaluate_reader_p99_gate(soak_ok, {"mode": "dm-delay"})
        self.assertTrue(gate_ok["passed"])
        self.assertTrue(gate_ok["enforced"])
        self.assertEqual(gate_ok["limitMs"], 80.0)
        self.assertEqual(fail_ok, [])

        soak_slow = {"metrics": {"buckets": {"reader_image": {"count": 100, "p99Ms": 80.5, "p99_ms": 80.5}}}}
        gate_fail, fail_dm = sc.evaluate_reader_p99_gate(soak_slow, {"mode": "dm-delay"})
        self.assertFalse(gate_fail["passed"])
        self.assertTrue(gate_fail["enforced"])
        self.assertEqual(fail_dm, ["reader_image_p99_exceeded:80.5>80.0"])

        # Advisory in direct-fs unless enforce_on_direct_fs=True.
        gate_adv, fail_adv = sc.evaluate_reader_p99_gate(soak_slow, {"mode": "direct-fs"})
        self.assertTrue(gate_adv["passed"])
        self.assertFalse(gate_adv["enforced"])
        self.assertEqual(fail_adv, [])

        gate_strict, fail_strict = sc.evaluate_reader_p99_gate(
            soak_slow, {"mode": "direct-fs"}, enforce_on_direct_fs=True
        )
        self.assertFalse(gate_strict["passed"])
        self.assertTrue(gate_strict["enforced"])
        self.assertEqual(fail_strict, ["reader_image_p99_exceeded:80.5>80.0"])

    def test_audit_sqlite_passes_exact_rollup(self) -> None:
        with tempfile.TemporaryDirectory(prefix="ma-audit-ok-") as tmp:
            db = Path(tmp) / "test.db"
            _create_minimal_audit_db(db)
            res = sc.audit_sqlite_invariants(db)
            self.assertTrue(res["passed"], res)
            self.assertEqual(res["failures"], [])
            self.assertEqual(res["integrityCheck"], ["ok"])
            self.assertEqual(res["foreignKeyViolations"], 0)
            self.assertEqual(res["globalRollupDiff"], {})
            self.assertEqual(res["cacheRollupDiff"], {})
            self.assertEqual(res["nonTerminalIngestLogs"], 0)
            self.assertEqual(res["totalIngestLogs"], 2)
            self.assertEqual(res["shelfRevisionBulkMode"], 0)
            self.assertEqual(res["seriesBooksCountDrift"], 0)
            self.assertEqual(res["seriesBooksCountDriftSamples"], [])

    def test_audit_detects_one_byte_global_rollup_drift(self) -> None:
        with tempfile.TemporaryDirectory(prefix="ma-audit-gdrift-") as tmp:
            db = Path(tmp) / "test.db"
            _create_minimal_audit_db(db)
            with closing(sqlite3.connect(db)) as conn, conn:
                conn.execute("UPDATE global_stats_rollup SET dl_bytes = dl_bytes + 1 WHERE id = 1")
            res = sc.audit_sqlite_invariants(db)
            self.assertFalse(res["passed"])
            self.assertIn("dl_bytes", res["globalRollupDiff"])
            self.assertEqual(res["globalRollupDiff"]["dl_bytes"]["delta"], 1)
            self.assertTrue(any("global_stats_rollup_drift" in f for f in res["failures"]))

            # Also verify 1-row zip_index_count drift is caught.
            with closing(sqlite3.connect(db)) as conn, conn:
                conn.execute("UPDATE global_stats_rollup SET dl_bytes = dl_bytes - 1, zip_index_count = 2 WHERE id = 1")
            res2 = sc.audit_sqlite_invariants(db)
            self.assertFalse(res2["passed"])
            self.assertIn("zip_index_count", res2["globalRollupDiff"])
            self.assertEqual(res2["globalRollupDiff"]["zip_index_count"]["delta"], 1)

    def test_audit_detects_one_byte_cache_rollup_drift(self) -> None:
        with tempfile.TemporaryDirectory(prefix="ma-audit-cdrift-") as tmp:
            db = Path(tmp) / "test.db"
            _create_minimal_audit_db(db)
            with closing(sqlite3.connect(db)) as conn, conn:
                conn.execute(
                    "UPDATE cache_stats_rollup SET total_bytes = total_bytes - 1 WHERE cache_type = 'range'"
                )
            res = sc.audit_sqlite_invariants(db)
            self.assertFalse(res["passed"])
            self.assertIn("range", res["cacheRollupDiff"])
            self.assertEqual(res["cacheRollupDiff"]["range"]["deltaBytes"], -1)
            self.assertTrue(any("cache_stats_rollup_drift" in f for f in res["failures"]))

    def test_audit_detects_non_terminal_ingest_logs(self) -> None:
        for bad_status in ("queued", "running", "waiting_scan", "retrying"):
            with self.subTest(status=bad_status):
                with tempfile.TemporaryDirectory(prefix="ma-audit-ingest-") as tmp:
                    db = Path(tmp) / "test.db"
                    _create_minimal_audit_db(db)
                    with closing(sqlite3.connect(db)) as conn, conn:
                        conn.execute(
                            "INSERT INTO external_ingest_logs(ingest_id, status) VALUES ('ing-bad', ?)",
                            (bad_status,),
                        )
                    res = sc.audit_sqlite_invariants(db)
                    self.assertFalse(res["passed"])
                    self.assertEqual(res["nonTerminalIngestLogs"], 1)
                    self.assertTrue(any("non_terminal_external_ingest_logs" in f for f in res["failures"]))

    def test_audit_detects_foreign_key_violation(self) -> None:
        with tempfile.TemporaryDirectory(prefix="ma-audit-fk-") as tmp:
            db = Path(tmp) / "test.db"
            _create_minimal_audit_db(db)
            with closing(sqlite3.connect(db)) as conn, conn:
                conn.execute("PRAGMA foreign_keys = OFF")
                conn.execute(
                    "INSERT INTO books(id, series_id, library_id) VALUES ('orphan-book', 's-1', 'missing-lib')"
                )
            res = sc.audit_sqlite_invariants(db)
            self.assertFalse(res["passed"])
            self.assertEqual(res["foreignKeyViolations"], 1)
            self.assertTrue(any("foreign_key_violations" in f for f in res["failures"]))

    def test_audit_detects_stuck_shelf_revision_bulk_mode(self) -> None:
        with tempfile.TemporaryDirectory(prefix="ma-audit-bulk-") as tmp:
            db = Path(tmp) / "test.db"
            _create_minimal_audit_db(db)
            with closing(sqlite3.connect(db)) as conn, conn:
                conn.execute("UPDATE shelf_revision SET bulk_mode = 1 WHERE id = 1")
            res = sc.audit_sqlite_invariants(db)
            self.assertFalse(res["passed"])
            self.assertEqual(res["shelfRevisionBulkMode"], 1)
            self.assertIn("shelf_revision_stuck_bulk_mode:1", res["failures"])

    def test_audit_detects_series_books_count_drift(self) -> None:
        with tempfile.TemporaryDirectory(prefix="ma-audit-bcount-") as tmp:
            db = Path(tmp) / "test.db"
            _create_minimal_audit_db(db)
            with closing(sqlite3.connect(db)) as conn, conn:
                conn.execute("UPDATE series SET books_count = 2 WHERE id = 's-1'")
                conn.execute("UPDATE series SET books_count = 1 WHERE id = 's-empty'")
            res = sc.audit_sqlite_invariants(db)
            self.assertFalse(res["passed"])
            self.assertEqual(res["seriesBooksCountDrift"], 2)
            self.assertIn("series_books_count_drift:2", res["failures"])
            samples = {s["seriesId"]: s for s in res["seriesBooksCountDriftSamples"]}
            self.assertEqual(samples["s-1"], {"seriesId": "s-1", "booksCount": 2, "actualCount": 1})
            self.assertEqual(samples["s-empty"], {"seriesId": "s-empty", "booksCount": 1, "actualCount": 0})

    def test_managed_workspace_dm_delay_fallback_and_require_flag(self) -> None:
        with tempfile.TemporaryDirectory(prefix="ma-dm-fallback-") as tmp:
            base = Path(tmp)
            # Non-root without --require-dm-delay degrades cleanly to direct-fs with [WARN].
            err_buf = io.StringIO()
            with mock.patch.object(sc.os, "geteuid", return_value=1000), redirect_stderr(err_buf):
                with sc.managed_workspace(
                    use_dm_delay=True,
                    work_dir=base,
                    image_size_gb=1,
                    read_delay_ms=10,
                    write_delay_ms=14,
                    require_dm_delay=False,
                ) as (ws, disk_info):
                    self.assertTrue(ws.is_dir())
                    self.assertEqual(disk_info["mode"], "direct-fs")
                    self.assertIn("fallbackReason", disk_info)
            self.assertIn("[WARN]", err_buf.getvalue())

            # Non-root WITH --require-dm-delay fails hard.
            with mock.patch.object(sc.os, "geteuid", return_value=1000):
                with self.assertRaises(RuntimeError):
                    with sc.managed_workspace(
                        use_dm_delay=True,
                        work_dir=base,
                        image_size_gb=1,
                        read_delay_ms=10,
                        write_delay_ms=14,
                        require_dm_delay=True,
                    ):
                        pass

            # Root without dm_delay / dmsetup target also falls back smoothly unless required.
            err_buf2 = io.StringIO()
            fake_targets = subprocess.CompletedProcess(["dmsetup", "targets"], 0, stdout="linear v1.4.0\n", stderr="")
            with (
                mock.patch.object(sc.os, "geteuid", return_value=0),
                mock.patch.object(sc.shutil, "which", side_effect=lambda name: None if name == "modprobe" else f"/sbin/{name}"),
                mock.patch.object(sc, "_run_cmd", return_value=fake_targets),
                redirect_stderr(err_buf2),
            ):
                with sc.managed_workspace(
                    use_dm_delay=True,
                    work_dir=base,
                    image_size_gb=1,
                    read_delay_ms=10,
                    write_delay_ms=14,
                    require_dm_delay=False,
                ) as (ws, disk_info):
                    self.assertTrue(ws.is_dir())
                    self.assertEqual(disk_info["mode"], "direct-fs")
                    self.assertIn("dm_delay", disk_info["fallbackReason"])
            self.assertIn("[WARN]", err_buf2.getvalue())

    def test_wait_for_health_upgrade_complete_polling_omitted_timeout_and_exit(self) -> None:
        responses: list[dict[str, object]] = [
            {"service": "mangaalpha", "status": "ok", "upgrading": True, "upgradePercent": 20},
            {"service": "mangaalpha", "status": "ok", "upgrading": True, "upgradePercent": 80},
            {"service": "mangaalpha", "status": "ok", "upgrading": False, "upgradePercent": 100},
        ]
        call_idx = [0]

        class _HealthHandler(BaseHTTPRequestHandler):
            def log_message(self, *args):
                pass

            def do_GET(self):
                idx = min(call_idx[0], len(responses) - 1)
                call_idx[0] += 1
                body = json.dumps(responses[idx]).encode("utf-8")
                self.send_response(200)
                self.send_header("Content-Type", "application/json")
                self.send_header("Content-Length", str(len(body)))
                self.end_headers()
                self.wfile.write(body)

        with ThreadingHTTPServer(("127.0.0.1", 0), _HealthHandler) as srv:
            th = threading.Thread(target=srv.serve_forever, kwargs={"poll_interval": 0.02}, daemon=True)
            th.start()
            origin = f"http://127.0.0.1:{srv.server_port}"
            try:
                # 1. Polls through upgrading=True until upgrading=False.
                ms, payload = sc.wait_for_health_upgrade_complete(origin, timeout=5.0, poll_interval=0.01)
                self.assertGreaterEqual(ms, 0.0)
                self.assertIs(payload.get("upgrading"), False)
                self.assertEqual(call_idx[0], 3)

                # 2. Omitted "upgrading" field is treated as ready (legacy server compatibility).
                responses[:] = [{"service": "mangaalpha", "status": "ok"}]
                call_idx[0] = 0
                _, payload2 = sc.wait_for_health_upgrade_complete(origin, timeout=2.0, poll_interval=0.01)
                self.assertEqual(payload2, {"service": "mangaalpha", "status": "ok"})
                self.assertEqual(call_idx[0], 1)

                # 3. Stuck upgrading=True raises RuntimeError after timeout.
                responses[:] = [{"service": "mangaalpha", "status": "ok", "upgrading": True}]
                call_idx[0] = 0
                with self.assertRaises(RuntimeError) as ctx_to:
                    sc.wait_for_health_upgrade_complete(origin, timeout=0.12, poll_interval=0.02)
                self.assertIn("upgrade maintenance gate did not finish", str(ctx_to.exception))

                # 4. Premature process exit via check_alive aborts immediately without waiting timeout.
                def _dead():
                    raise RuntimeError("server crashed during upgrade")

                with self.assertRaises(RuntimeError) as ctx_dead:
                    sc.wait_for_health_upgrade_complete(origin, timeout=10.0, poll_interval=0.02, check_alive=_dead)
                self.assertIn("server crashed during upgrade", str(ctx_dead.exception))
            finally:
                srv.shutdown()
                th.join(timeout=5)


class SoakAndChaosSmokeE2ETest(unittest.TestCase):
    def test_smoke_e2e_soak_and_sigkill_zero_drift(self) -> None:
        go_bin = shutil.which("go")
        if go_bin is None and not (os.environ.get("MANGAALPHA_BIN") and os.environ.get("PERFSEED_BIN")):
            self.skipTest("go toolchain not available to build smoke binaries")

        ram_parent = _prefer_ram_temp_parent()
        work_tmp = Path(tempfile.mkdtemp(prefix="ma-smoke-work-", dir=str(ram_parent) if ram_parent else None))
        out_tmp = Path(tempfile.mkdtemp(prefix="ma-smoke-out-", dir=str(ram_parent) if ram_parent else None))
        # Executable binaries must live on an exec-enabled filesystem (e.g. /tmp), not noexec /dev/shm.
        bin_tmp = Path(tempfile.mkdtemp(prefix="ma-smoke-bins-"))
        gocache_tmp = Path(tempfile.mkdtemp(prefix="ma-smoke-gocache-", dir=str(ram_parent) if ram_parent else None))
        try:
            mangaalpha_bin = Path(os.environ["MANGAALPHA_BIN"]) if os.environ.get("MANGAALPHA_BIN") else bin_tmp / "mangaalpha"
            perfseed_bin = Path(os.environ["PERFSEED_BIN"]) if os.environ.get("PERFSEED_BIN") else bin_tmp / "perfseed"

            build_env = os.environ.copy()
            build_env["CGO_ENABLED"] = "0"
            build_env["GOCACHE"] = str(gocache_tmp)
            build_env["GOTMPDIR"] = str(bin_tmp)

            if not mangaalpha_bin.is_file():
                subprocess.run(
                    [go_bin, "build", "-o", str(mangaalpha_bin), "./cmd/server"],
                    cwd=str(REPO_ROOT),
                    env=build_env,
                    check=True,
                )
            if not perfseed_bin.is_file():
                subprocess.run(
                    [go_bin, "build", "-o", str(perfseed_bin), "./cmd/perfseed"],
                    cwd=str(REPO_ROOT),
                    env=build_env,
                    check=True,
                )

            rc = sc.main(
                [
                    "--mangaalpha-bin",
                    str(mangaalpha_bin),
                    "--perfseed-bin",
                    str(perfseed_bin),
                    "--scale",
                    "smoke",
                    "--no-dm-delay",
                    "--soak-seconds",
                    "8",
                    "--chaos-storm-seconds",
                    "3",
                    "--threads",
                    "2",
                    "--work-dir",
                    str(work_tmp),
                    "--out-dir",
                    str(out_tmp),
                ]
            )
            report_json = out_tmp / "soak-chaos-report.json"
            report_md = out_tmp / "soak-chaos-report.md"
            self.assertTrue(report_json.is_file(), "missing soak-chaos-report.json")
            self.assertTrue(report_md.is_file(), "missing soak-chaos-report.md")
            report = json.loads(report_json.read_text(encoding="utf-8"))

            self.assertEqual(rc, 0, f"smoke soak+chaos failed: {json.dumps(report, indent=2)}")
            self.assertTrue(report["passed"])
            self.assertTrue(report["browseZeroUnpack"]["passed"])
            self.assertEqual(report["soak"]["metrics"]["totalUnexpected5xx"], 0)
            self.assertIn("readerP99Gate", report)
            self.assertIn("p99_ms", report["readerP99Gate"])
            for bucket in report["soak"]["metrics"]["buckets"].values():
                self.assertIn("p99Ms", bucket)
                self.assertIn("p99_ms", bucket)
                self.assertEqual(bucket["p99Ms"], bucket["p99_ms"])
                self.assertGreaterEqual(bucket["p99_ms"], bucket["p95Ms"])
                self.assertLessEqual(bucket["p99_ms"], bucket["maxMs"])
            self.assertIn("P99 (ms)", report_md.read_text(encoding="utf-8"))
            self.assertEqual(report["soak"]["webdavStats"]["fullGetViolations"], 0)
            self.assertGreater(report["chaos"]["stormCounts"]["progressWrites"], 0)
            self.assertGreater(report["chaos"]["stormCounts"]["ingestNotifies"], 0)
            self.assertEqual(report["audit"]["integrityCheck"], ["ok"])
            self.assertEqual(report["audit"]["foreignKeyViolations"], 0)
            self.assertEqual(report["audit"]["globalRollupDiff"], {})
            self.assertEqual(report["audit"]["cacheRollupDiff"], {})
            self.assertEqual(report["audit"]["nonTerminalIngestLogs"], 0)
            self.assertGreater(report["audit"]["totalIngestLogs"], 0)
            self.assertEqual(report["audit"]["shelfRevisionBulkMode"], 0)
            self.assertEqual(report["audit"]["seriesBooksCountDrift"], 0)
            self.assertGreaterEqual(report["bootUpgradeWaitMs"], 0.0)
            self.assertGreaterEqual(report["chaos"]["restartUpgradeWaitMs"], 0.0)
            self.assertTrue(report["canaryVerify"]["passed"], report["canaryVerify"])
            self.assertEqual(report["canaryVerify"]["shortIdV1Ready"], "1")
            self.assertEqual(report["canaryVerify"]["seriesSortKeysV2"], "1")
            self.assertEqual(
                report["canaryVerify"]["emptyShortIdCounts"],
                {"libraries": 0, "series": 0, "books": 0, "collections": 0, "readlists": 0},
            )
            self.assertFalse(report["panicDetected"])

            # Verify real SIGKILL mid-UpgradeMaintenanceGate recovery: start on a fresh
            # legacy fixture, SIGKILL immediately after /health==200, restart, wait for
            # upgrading==false, and assert zero-drift audit + canaryprep verify PASS.
            mid_dir = work_tmp / "mid-upgrade-crash"
            subprocess.run(
                [
                    str(perfseed_bin),
                    "--scale",
                    "smoke",
                    "--out-dir",
                    str(mid_dir),
                    "--with-legacy-aux-dbs",
                    "--legacy-bgm-subjects",
                    "200",
                    "--legacy-bgm-relations",
                    "200",
                    "--legacy-extmeta-rows",
                    "200",
                ],
                check=True,
                stdin=subprocess.DEVNULL,
                capture_output=True,
                text=True,
                env=sc.clean_process_env(),
            )
            mid_data = mid_dir / "data"

            canaryprep_bin, canaryprep_tmp = sc.resolve_canaryprep_bin(None, perfseed_bin)
            srv = sc.ServerHandle(mangaalpha_bin, mid_data, work_tmp / "mid-crash-server.log")
            try:
                srv.start(timeout=60.0)
                srv.kill_sigkill()
                srv.start(timeout=60.0)
                _, health_after = srv.wait_for_upgrade_ready(timeout=120.0)
                self.assertIs(health_after.get("upgrading"), False)
                converged, _, verify_live = sc.wait_for_canaryprep_upgrades(canaryprep_bin, mid_data, timeout=120.0)
                self.assertTrue(converged, verify_live)
                srv.stop_graceful(timeout=30.0)
                mid_verify_rc, mid_verify = sc.run_canaryprep_verify(canaryprep_bin, mid_data, expect_upgraded=True)
                self.assertEqual(mid_verify_rc, 0, mid_verify)
                self.assertTrue(mid_verify.get("passed"), mid_verify)
                self.assertEqual(mid_verify.get("shortIdV1Ready"), "1")
                self.assertEqual(mid_verify.get("seriesSortKeysV2"), "1")
                self.assertEqual(
                    mid_verify.get("emptyShortIdCounts"),
                    {"libraries": 0, "series": 0, "books": 0, "collections": 0, "readlists": 0},
                )
            finally:
                srv.stop_graceful(timeout=15.0)
                if canaryprep_tmp is not None:
                    shutil.rmtree(canaryprep_tmp, ignore_errors=True)

            mid_audit = sc.audit_sqlite_invariants(mid_data / sc.DATABASE_NAME)
            self.assertTrue(mid_audit["passed"], mid_audit)
            self.assertEqual(mid_audit["shelfRevisionBulkMode"], 0)
            self.assertEqual(mid_audit["seriesBooksCountDrift"], 0)
        finally:
            shutil.rmtree(work_tmp, ignore_errors=True)
            shutil.rmtree(out_tmp, ignore_errors=True)
            shutil.rmtree(bin_tmp, ignore_errors=True)
            shutil.rmtree(gocache_tmp, ignore_errors=True)


if __name__ == "__main__":
    unittest.main()
