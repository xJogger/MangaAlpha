"""Offline unit tests for scripts/heavy-verify/resource_matrix_runner.py."""

from __future__ import annotations

from contextlib import closing, redirect_stderr
import io
import os
from pathlib import Path
import sqlite3
import stat
import sys
import tempfile
import unittest

SCRIPT_DIR = Path(__file__).resolve().parent
if str(SCRIPT_DIR) not in sys.path:
    sys.path.insert(0, str(SCRIPT_DIR))

import resource_matrix_runner as rmr  # noqa: E402


class ResourceMatrixIsolationCommandTests(unittest.TestCase):
    def test_four_profile_commands_cpuset_gomaxprocs_and_memory_limits(self) -> None:
        server_cmd = ["/tmp/bin/mangaalpha", "--host=127.0.0.1", "--port=0", "--data-dir=/tmp/work/data"]

        # 1. p1_1c_768m: cpuset=0, GOMAXPROCS=1, MemoryMax=768M, MemorySwapMax=0
        cmd1, env1, meta1 = rmr.build_profile_command(
            rmr.PROFILE_SPECS["p1_1c_768m"],
            server_cmd,
            host_cpus=8,
            cgroup_mode="systemd-root",
            unit_name="ma-p1",
            has_taskset=True,
        )
        self.assertEqual(env1, {"GOMAXPROCS": "1"})
        self.assertEqual(
            cmd1[:11],
            [
                "systemd-run", "--scope", "--unit=ma-p1", "-q",
                "-p", "MemoryMax=768M",
                "-p", "MemorySwapMax=0",
                "--",
                "taskset", "-c",
            ],
        )
        self.assertEqual(cmd1[11:15], ["0", "env", "GOMAXPROCS=1", "/tmp/bin/mangaalpha"])
        self.assertTrue(meta1["cgroup_enforced"])
        self.assertEqual(meta1["cpuset"], "0")
        self.assertEqual(meta1["gomaxprocs"], 1)
        self.assertEqual(meta1["memory_max"], "768M")
        self.assertEqual(meta1["memory_swap_max"], "0")

        # 2. p2_8c_1g on 8-core host -> cpuset=0-7, GOMAXPROCS=8, MemoryMax=1024M, MemorySwapMax=0
        cmd2, env2, meta2 = rmr.build_profile_command(
            rmr.PROFILE_SPECS["p2_8c_1g"],
            server_cmd,
            host_cpus=8,
            cgroup_mode="systemd-sudo",
            unit_name="ma-p2",
            has_taskset=True,
            uid=1000,
            gid=1000,
        )
        self.assertEqual(env2, {"GOMAXPROCS": "8"})
        self.assertEqual(cmd2[:4], ["sudo", "-n", "systemd-run", "--scope"])
        self.assertIn("MemoryMax=1024M", cmd2)
        self.assertIn("MemorySwapMax=0", cmd2)
        self.assertIn("--uid=1000", cmd2)
        self.assertIn("--gid=1000", cmd2)
        self.assertEqual(meta2["cpuset"], "0-7")
        self.assertEqual(meta2["gomaxprocs"], 8)

        # 2b. p2_8c_1g clamped on a 4-core host -> cpuset=0-3, GOMAXPROCS=4
        cmd2_clamp, env2_clamp, meta2_clamp = rmr.build_profile_command(
            rmr.PROFILE_SPECS["p2_8c_1g"],
            server_cmd,
            host_cpus=4,
            cgroup_mode="systemd-user",
            unit_name="ma-p2-clamp",
            has_taskset=True,
        )
        self.assertEqual(cmd2_clamp[:3], ["systemd-run", "--user", "--scope"])
        self.assertEqual(env2_clamp, {"GOMAXPROCS": "4"})
        self.assertEqual(meta2_clamp["cpuset"], "0-3")
        self.assertEqual(meta2_clamp["gomaxprocs"], 4)

        # 3. p3_2c_4g -> cpuset=0-1, GOMAXPROCS=2, MemoryMax=4096M, MemorySwapMax=0
        cmd3, env3, meta3 = rmr.build_profile_command(
            rmr.PROFILE_SPECS["p3_2c_4g"],
            server_cmd,
            host_cpus=8,
            cgroup_mode="systemd-root",
            unit_name="ma-p3",
            has_taskset=True,
        )
        self.assertEqual(env3, {"GOMAXPROCS": "2"})
        self.assertIn("MemoryMax=4096M", cmd3)
        self.assertIn("MemorySwapMax=0", cmd3)
        self.assertEqual(meta3["cpuset"], "0-1")
        self.assertEqual(meta3["gomaxprocs"], 2)

        # 4. p4_8c_highmem_vma -> NO MemoryMax / NO systemd-run wrapper even when cgroup_mode="systemd-root"
        cmd4, env4, meta4 = rmr.build_profile_command(
            rmr.PROFILE_SPECS["p4_8c_highmem_vma"],
            server_cmd,
            host_cpus=8,
            cgroup_mode="systemd-root",
            unit_name="ma-p4",
            has_taskset=True,
        )
        self.assertEqual(env4, {"GOMAXPROCS": "8"})
        self.assertNotIn("systemd-run", cmd4)
        self.assertFalse(any("MemoryMax" in tok for tok in cmd4))
        self.assertEqual(cmd4[:5], ["taskset", "-c", "0-7", "env", "GOMAXPROCS=8"])
        self.assertFalse(meta4["cgroup_enforced"])
        self.assertIsNone(meta4["memory_max"])
        self.assertEqual(meta4["isolation_mode"], "unbounded-taskset")

    def test_cpuset_clamping_edge_cases(self) -> None:
        self.assertEqual(rmr.build_cpuset_spec(1, 16), ("0", 1))
        self.assertEqual(rmr.build_cpuset_spec(8, 16), ("0-7", 8))
        self.assertEqual(rmr.build_cpuset_spec(8, 3), ("0-2", 3))
        self.assertEqual(rmr.build_cpuset_spec(2, 1), ("0", 1))
        self.assertEqual(rmr.build_cpuset_spec(8, 0), ("0", 1))


class ResourceMatrixEvaluatorsTests(unittest.TestCase):
    def test_p1_single_core_anti_starvation_p99_judgement(self) -> None:
        # 100 samples all < 500ms -> PASS
        good = [12.5] * 98 + [120.0, 420.0]
        res_ok = rmr.evaluate_p1_probe_latencies(good, probe_errors=0, p99_limit_ms=500.0)
        self.assertTrue(res_ok["passed"], res_ok)
        self.assertEqual(res_ok["count"], 100)
        self.assertLess(res_ok["p99_ms"], 500.0)
        self.assertEqual(res_ok["failures"], [])

        # Spike pushing P99 >= 500ms -> FAIL
        slow = [15.0] * 98 + [510.0, 620.0]
        res_slow = rmr.evaluate_p1_probe_latencies(slow, probe_errors=0, p99_limit_ms=500.0)
        self.assertFalse(res_slow["passed"])
        self.assertGreaterEqual(res_slow["p99_ms"], 500.0)
        self.assertTrue(any("p1_probe_p99_exceeded" in f for f in res_slow["failures"]))

        # Exact boundary 500.0ms -> FAIL (contract is strictly < 500ms)
        border = [500.0] * 10
        res_border = rmr.evaluate_p1_probe_latencies(border, probe_errors=0, p99_limit_ms=500.0)
        self.assertFalse(res_border["passed"])

        # Probe errors > 0 -> FAIL even if latency is low
        res_err = rmr.evaluate_p1_probe_latencies([10.0, 20.0], probe_errors=1, p99_limit_ms=500.0)
        self.assertFalse(res_err["passed"])
        self.assertIn("p1_probe_errors:1", res_err["failures"])

        # Zero samples -> FAIL
        res_empty = rmr.evaluate_p1_probe_latencies([], probe_errors=0, p99_limit_ms=500.0)
        self.assertFalse(res_empty["passed"])
        self.assertIn("p1_probe_zero_samples", res_empty["failures"])

    def test_cgroup_oom_kill_and_memory_ceiling_fail_red(self) -> None:
        events = rmr.parse_cgroup_memory_events(
            "low 0\nhigh 12\nmax 3\noom 1\noom_kill 1\noom_group_kill 0\n"
        )
        self.assertEqual(events["oom_kill"], 1)
        self.assertEqual(events["max"], 3)

        # oom_kill > 0 MUST fail red even when peak RSS and cgroup peak look under limit!
        oom_fails = rmr.evaluate_cgroup_memory_limits(
            oom_kill=1,
            peak_rss_mib=500.0,
            cgroup_memory_peak_mib=760.0,
            memory_limit_mib=768,
        )
        self.assertIn("cgroup_oom_kill:1", oom_fails)

        # Kernel page_counter_charge batch jitter (<= limit + 4.0 MiB) on cgroup_memory_peak_mib PASSES
        # when oom_kill == 0 and process peak_rss_mib <= memory_limit_mib.
        jitter_ok = rmr.evaluate_cgroup_memory_limits(
            oom_kill=0,
            peak_rss_mib=620.0,
            cgroup_memory_peak_mib=768.25,
            memory_limit_mib=768,
        )
        self.assertEqual(jitter_ok, [])

        # Exceeding the +4.0 MiB cgroup jitter margin (e.g. 773.0 MiB > 772.0 MiB) MUST fail!
        cg_over_fails = rmr.evaluate_cgroup_memory_limits(
            oom_kill=0,
            peak_rss_mib=620.0,
            cgroup_memory_peak_mib=773.0,
            memory_limit_mib=768,
        )
        self.assertEqual(len(cg_over_fails), 1)
        self.assertTrue(any("cgroup_memory_peak_exceeded" in f for f in cg_over_fails))

        # Process peak_rss_mib remains strictly capped at memory_limit_mib (zero jitter margin).
        rss_strict_fails = rmr.evaluate_cgroup_memory_limits(
            oom_kill=0,
            peak_rss_mib=768.25,
            cgroup_memory_peak_mib=768.25,
            memory_limit_mib=768,
        )
        self.assertEqual(len(rss_strict_fails), 1)
        self.assertTrue(any("peak_rss_exceeded" in f for f in rss_strict_fails))

        # Peak RSS exceeding MemoryMax AND cgroup peak exceeding MemoryMax + 4.0 MiB MUST report both!
        rss_fails = rmr.evaluate_cgroup_memory_limits(
            oom_kill=0,
            peak_rss_mib=769.5,
            cgroup_memory_peak_mib=773.0,
            memory_limit_mib=768,
        )
        self.assertTrue(any("peak_rss_exceeded" in f for f in rss_fails))
        self.assertTrue(any("cgroup_memory_peak_exceeded" in f for f in rss_fails))

        # Clean run within 768 MiB and 0 oom_kill -> PASS
        ok_fails = rmr.evaluate_cgroup_memory_limits(
            oom_kill=0,
            peak_rss_mib=412.0,
            cgroup_memory_peak_mib=680.5,
            memory_limit_mib=768,
        )
        self.assertEqual(ok_fails, [])

        self.assertEqual(
            rmr.parse_cgroup_v2_self_path("0::/system.slice/ma-resmat-p1.scope\n"),
            "/system.slice/ma-resmat-p1.scope",
        )

    def test_vm_max_map_count_restores_original_value_on_normal_exception_and_signal(self) -> None:
        kernel_val = [65530]
        writes: list[int] = []

        def fake_read() -> int:
            return kernel_val[0]

        def fake_write(val: int) -> None:
            writes.append(val)
            kernel_val[0] = val

        # 1. Normal path lowers to 16384 and restores to 65530.
        with rmr.temporary_vm_max_map_count(16384, read_fn=fake_read, write_fn=fake_write) as st:
            self.assertTrue(st["applied"])
            self.assertEqual(kernel_val[0], 16384)
        self.assertEqual(kernel_val[0], 65530)
        self.assertEqual(st["restored_max_map_count"], 65530)
        self.assertEqual(writes, [16384, 65530])

        # 2. Exception raised inside body -> 100% restored in finally!
        writes.clear()
        with self.assertRaises(RuntimeError):
            with rmr.temporary_vm_max_map_count(16384, read_fn=fake_read, write_fn=fake_write):
                self.assertEqual(kernel_val[0], 16384)
                raise RuntimeError("simulated workload crash under low VMA")
        self.assertEqual(kernel_val[0], 65530)
        self.assertEqual(writes, [16384, 65530])

        # 3. Signal / KeyboardInterrupt inside body -> 100% restored in finally!
        writes.clear()
        with self.assertRaises(KeyboardInterrupt):
            with rmr.temporary_vm_max_map_count(16384, read_fn=fake_read, write_fn=fake_write):
                self.assertEqual(kernel_val[0], 16384)
                raise KeyboardInterrupt("simulated SIGTERM")
        self.assertEqual(kernel_val[0], 65530)
        self.assertEqual(writes, [16384, 65530])

        # 4. Non-root permission failure without --require-sysctl degrades cleanly; with --require-sysctl fails hard.
        def denied_write(_val: int) -> None:
            raise PermissionError("sudo password required")

        err_buf = io.StringIO()
        with redirect_stderr(err_buf):
            with rmr.temporary_vm_max_map_count(
                16384, read_fn=fake_read, write_fn=denied_write, require_sysctl=False
            ) as st_fallback:
                self.assertFalse(st_fallback["applied"])
        self.assertIn("[WARN]", err_buf.getvalue())

        with self.assertRaises(RuntimeError):
            with rmr.temporary_vm_max_map_count(
                16384, read_fn=fake_read, write_fn=denied_write, require_sysctl=True
            ):
                pass

    def test_log_scanner_intercepts_error_sqlite_busy_sqlite_nomem_panic_and_parses_cache_tier(self) -> None:
        clean_log = "\n".join(
            [
                'time=2026-12-23T00:00:00Z level=INFO msg="database ready" duration_ms=12 heavy_cache_budget_mib=512 max_map_count=65530',
                'time=2026-12-23T00:00:01Z level=INFO msg="heavy sqlite task connection configured" cache_size_kib=524288 cache_size_mib=512 max_map_count=65530',
                'time=2026-12-23T00:00:05Z level=INFO msg="startup upgrade gate ready" elapsed_ms=4200',
            ]
        )
        clean_audit = rmr.scan_server_log(clean_log)
        self.assertEqual(rmr.evaluate_log_audit(clean_audit, profile_name="p4a"), [])
        self.assertEqual(len(clean_audit["adaptive_cache_events"]), 2)
        self.assertEqual(clean_audit["adaptive_cache_events"][0], {"cache_mib": 512, "max_map_count": 65530})

        # Adaptive cache tier assertion on 32 GiB host: 512 MiB passes, 128 MiB fails!
        exp_hi, fails_hi_ok = rmr.evaluate_adaptive_cache_tier(
            host_mem_total_mib=32768.0,
            host_mem_available_mib=24000.0,
            original_max_map_count=65530,
            observed_cache_mib=512,
        )
        self.assertTrue(exp_hi)
        self.assertEqual(fails_hi_ok, [])

        _, fails_hi_low = rmr.evaluate_adaptive_cache_tier(
            host_mem_total_mib=32768.0,
            host_mem_available_mib=24000.0,
            original_max_map_count=65530,
            observed_cache_mib=128,
        )
        self.assertTrue(any("p4a_adaptive_cache_below_tier" in f for f in fails_hi_low))

        # Dirty logs MUST intercept ERROR, SQLITE_BUSY, SQLITE_NOMEM, out of memory (7), and panic/mmap!
        dirty_log = "\n".join(
            [
                'time=2026-12-23T00:00:01Z level=ERROR msg="upgrade failed" err="SQLITE_BUSY: database is locked"',
                'time=2026-12-23T00:00:02Z level=WARN msg="mmap failed" err="SQLITE_NOMEM: out of memory (7)"',
                "panic: runtime: out of memory",
            ]
        )
        dirty_audit = rmr.scan_server_log(dirty_log)
        self.assertEqual(dirty_audit["error_count"], 1)
        self.assertEqual(dirty_audit["sqlite_busy_count"], 1)
        self.assertEqual(dirty_audit["sqlite_nomem_count"], 1)
        self.assertEqual(dirty_audit["panic_count"], 1)
        dirty_fails = rmr.evaluate_log_audit(dirty_audit, profile_name="p2_8c_1g")
        self.assertEqual(len(dirty_fails), 4)

    def test_rebind_cloned_fixture_paths_isolates_master_from_profile_clone(self) -> None:
        with tempfile.TemporaryDirectory(prefix="ma-resmat-rebind-") as td:
            root = Path(td)
            master = root / "seed-master"
            work = root / "profile-work"
            (master / "data").mkdir(parents=True)
            db_path = master / "data" / rmr.DATABASE_NAME
            with closing(sqlite3.connect(db_path)) as conn, conn:
                conn.executescript(
                    """
                    CREATE TABLE libraries (id TEXT PRIMARY KEY, root_path TEXT NOT NULL);
                    CREATE TABLE metadata_sources (id TEXT PRIMARY KEY, local_path TEXT NOT NULL, sidecar_path TEXT NOT NULL);
                    """
                )
                conn.execute(
                    "INSERT INTO libraries(id, root_path) VALUES ('perf-main', ?), ('perf-fossil', '/perf-fossil/local')",
                    (str(master.resolve() / "catalog" / "main"),),
                )
                conn.execute(
                    "INSERT INTO metadata_sources(id, local_path, sidecar_path) VALUES ('perf_legacy_gallery', ?, ?)",
                    (
                        str(master.resolve() / "data" / "extmeta" / "synth" / "upstream.sqlite"),
                        str(master.resolve() / "data" / "extmeta" / "perf_legacy_gallery.index.db"),
                    ),
                )

            rmr.clone_fixture_dir(master, work)

            # Verify clone points inside profile-work/, while seed-master/ stays untouched!
            with closing(sqlite3.connect(work / "data" / rmr.DATABASE_NAME)) as conn:
                lib_map = dict(conn.execute("SELECT id, root_path FROM libraries").fetchall())
                src_row = conn.execute(
                    "SELECT local_path, sidecar_path FROM metadata_sources WHERE id = 'perf_legacy_gallery'"
                ).fetchone()
            self.assertEqual(lib_map["perf-main"], str(work.resolve() / "catalog" / "main"))
            self.assertEqual(lib_map["perf-fossil"], "/perf-fossil/local")
            self.assertEqual(src_row[0], str(work.resolve() / "data" / "extmeta" / "synth" / "upstream.sqlite"))
            self.assertEqual(src_row[1], str(work.resolve() / "data" / "extmeta" / "perf_legacy_gallery.index.db"))

            with closing(sqlite3.connect(master / "data" / rmr.DATABASE_NAME)) as conn:
                master_sidecar = conn.execute(
                    "SELECT sidecar_path FROM metadata_sources WHERE id = 'perf_legacy_gallery'"
                ).fetchone()[0]
            self.assertTrue(master_sidecar.startswith(str(master.resolve())))

    def test_runner_executable_bit_meminfo_profiles_and_markdown_render(self) -> None:
        runner_path = SCRIPT_DIR / "resource_matrix_runner.py"
        mode = stat.S_IMODE(runner_path.stat().st_mode)
        self.assertTrue(bool(mode & stat.S_IXUSR), f"resource_matrix_runner.py must be executable (mode={oct(mode)})")

        mem = rmr.parse_proc_meminfo("MemTotal:       33554432 kB\nMemAvailable:   25165824 kB\n")
        self.assertEqual(mem["mem_total_mib"], 32768.0)
        self.assertEqual(mem["mem_available_mib"], 24576.0)

        self.assertEqual(rmr.parse_selected_profiles("all"), list(rmr.PROFILE_ORDER))
        self.assertEqual(rmr.parse_selected_profiles("p1_1c_768m,p4_8c_highmem_vma"), ["p1_1c_768m", "p4_8c_highmem_vma"])
        with self.assertRaises(ValueError):
            rmr.parse_selected_profiles("p9_invalid")

        sample_report = {
            "passed": True,
            "scale": "c1",
            "seed": 20261203,
            "host_cpus": 8,
            "host_mem_total_mib": 32768.0,
            "seed_elapsed_sec": 42.1,
            "total_elapsed_sec": 180.5,
            "profiles": {
                "p1_1c_768m": {
                    "passed": True,
                    "elapsed_sec": 95.0,
                    "health_ms": 210.0,
                    "peak_rss_mib": 310.0,
                    "cgroup_memory_peak_mib": 580.0,
                    "probe_p99_ms": 42.5,
                    "oom_kill": 0,
                    "isolation": {"isolation_mode": "systemd-sudo"},
                }
            },
            "failures": [],
        }
        md = rmr.render_markdown_report(sample_report)
        self.assertIn("`p1_1c_768m`", md)
        self.assertIn("42.5", md)
        self.assertIn("580.0", md)

    def test_resolve_expected_cgroup_dir_ignores_parent_session_cgroup_before_scope_attach(self) -> None:
        with tempfile.TemporaryDirectory(prefix="ma-cg-scope-test-") as td:
            cg_root = Path(td)
            parent_session = cg_root / "user.slice" / "user-1000.slice" / "session-1.scope"
            parent_session.mkdir(parents=True)
            (parent_session / "memory.peak").write_text(str(5650 * 1024 * 1024), encoding="utf-8")

            # Before systemd-run attaches the transient scope, /proc/<sudo_pid>/cgroup points to session-1.scope;
            # must return None rather than reading parent session's 5650 MiB perfseed page-cache peak!
            res_before = rmr._resolve_expected_cgroup_dir(
                "/user.slice/user-1000.slice/session-1.scope",
                expected_unit_name="ma-resmat-p1-1c-768m-1234-p1",
                cgroup_root=cg_root,
            )
            self.assertIsNone(res_before)

            # Once system.slice/<unit>.scope exists, resolve directly to it (even if /proc/<sudo_pid> hasn't caught up)
            target_scope = cg_root / "system.slice" / "ma-resmat-p1-1c-768m-1234-p1.scope"
            target_scope.mkdir(parents=True)
            (target_scope / "memory.peak").write_text(str(760 * 1024 * 1024), encoding="utf-8")
            res_direct = rmr._resolve_expected_cgroup_dir(
                "/user.slice/user-1000.slice/session-1.scope",
                expected_unit_name="ma-resmat-p1-1c-768m-1234-p1",
                cgroup_root=cg_root,
            )
            self.assertEqual(res_direct, target_scope)

            # Matching /proc/<child_pid>/cgroup directly also resolves cleanly
            res_matched = rmr._resolve_expected_cgroup_dir(
                "/system.slice/ma-resmat-p1-1c-768m-1234-p1.scope",
                expected_unit_name="ma-resmat-p1-1c-768m-1234-p1",
                cgroup_root=cg_root,
            )
            self.assertEqual(res_matched, target_scope)


if __name__ == "__main__":
    unittest.main()
