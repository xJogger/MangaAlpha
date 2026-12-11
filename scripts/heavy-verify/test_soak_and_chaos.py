"""Unit and real-process smoke E2E tests for scripts/heavy-verify/soak_and_chaos.py."""

from __future__ import annotations

from contextlib import closing
import json
import os
from pathlib import Path
import shutil
import sqlite3
import subprocess
import sys
import tempfile
import unittest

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
            CREATE TABLE books (
                id TEXT PRIMARY KEY,
                library_id TEXT NOT NULL REFERENCES libraries(id)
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
            INSERT INTO books(id, library_id) VALUES ('book-1', 'lib-1');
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
                conn.execute("INSERT INTO books(id, library_id) VALUES ('orphan-book', 'missing-lib')")
            res = sc.audit_sqlite_invariants(db)
            self.assertFalse(res["passed"])
            self.assertEqual(res["foreignKeyViolations"], 1)
            self.assertTrue(any("foreign_key_violations" in f for f in res["failures"]))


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
            self.assertEqual(report["soak"]["webdavStats"]["fullGetViolations"], 0)
            self.assertGreater(report["chaos"]["stormCounts"]["progressWrites"], 0)
            self.assertGreater(report["chaos"]["stormCounts"]["ingestNotifies"], 0)
            self.assertEqual(report["audit"]["integrityCheck"], ["ok"])
            self.assertEqual(report["audit"]["foreignKeyViolations"], 0)
            self.assertEqual(report["audit"]["globalRollupDiff"], {})
            self.assertEqual(report["audit"]["cacheRollupDiff"], {})
            self.assertEqual(report["audit"]["nonTerminalIngestLogs"], 0)
            self.assertGreater(report["audit"]["totalIngestLogs"], 0)
            self.assertFalse(report["panicDetected"])
        finally:
            shutil.rmtree(work_tmp, ignore_errors=True)
            shutil.rmtree(out_tmp, ignore_errors=True)
            shutil.rmtree(bin_tmp, ignore_errors=True)
            shutil.rmtree(gocache_tmp, ignore_errors=True)


if __name__ == "__main__":
    unittest.main()
