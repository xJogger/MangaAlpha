#!/usr/bin/env python3
"""MangaAlpha 4-profile Linux kernel-isolated resource-matrix verification runner.

# INVARIANT(§2.5, §2.9, §6.13)

Pure Python 3 standard library implementation (zero third-party pip dependencies).
Seeds a single synthetic legacy fixture via `cmd/perfseed --with-legacy-aux-dbs
--legacy-upgrade-pending`, clones it per profile with `cp -a --reflink=auto`
(rewriting DB path pointers to isolate each clone), runs 4 hardware profiles
sequentially with Linux `systemd-run --scope` (cgroup v2) + `taskset` + `sysctl`,
immediately deletes each clone after completion, and emits `resource-matrix.json`
plus `resource-matrix.md`.

Profiles:
  1. p1_1c_768m         : 1 CPU (cpuset 0, GOMAXPROCS=1), MemoryMax=768M, Swap=0
                          /health <= 3s, 2s concurrent probe P99 < 500ms,
                          3-DB upgrade <= 480s, oom_kill == 0, peak <= 768 MiB
  2. p2_8c_1g           : <=8 CPUs, MemoryMax=1024M, Swap=0
                          /health <= 3s, 3-DB upgrade + 8-way concurrent burst,
                          total <= 300s, oom_kill == 0, peak <= 1024 MiB
  3. p3_2c_4g           : <=2 CPUs, MemoryMax=4096M, Swap=0
                          /health <= 3s, 3-DB upgrade + mixed R/W load, clean
                          SIGTERM + warm restart (/health <= 3s, upgrading=false),
                          total <= 300s, oom_kill == 0
  4. p4_8c_highmem_vma  : <=8 CPUs, unbounded RAM, total <= 300s
                          Step 4a: default vm.max_map_count (65530), assert 512 MiB
                          adaptive cache tier on >=16 GiB hosts, measure peak RSS
                          & post-PRAGMA shrink_memory RSS drop.
                          Step 4b: temporary vm.max_map_count=16384 (100% restored
                          in try...finally + signal trap), concurrent pool R/W
                          stress, assert zero SQLITE_NOMEM / mmap failures.
"""

from __future__ import annotations

import argparse
import base64
from contextlib import closing, contextmanager
from dataclasses import dataclass
from datetime import datetime, timezone
from http.cookiejar import CookieJar
import json
import math
import os
from pathlib import Path
import re
import shutil
import signal
import sqlite3
import statistics
import subprocess
import sys
import tempfile
import threading
import time
from typing import Any, Callable, Iterator
from urllib.error import HTTPError, URLError
from urllib.parse import quote
from urllib.request import (
    HTTPCookieProcessor,
    HTTPRedirectHandler,
    ProxyHandler,
    Request,
    build_opener,
)


DATABASE_NAME = "fake-komga-115.db"
BANGUMI_DB_REL = Path("bangumi") / "bangumi-archive.db"
BANGUMI_FTS_REL = Path("bangumi") / "bangumi-archive.fts.db"
EXTMETA_SIDECAR_REL = Path("extmeta") / "perf_legacy_gallery.index.db"
VM_MAX_MAP_COUNT_PATH = Path("/proc/sys/vm/max_map_count")
DEFAULT_RESTORE_MAX_MAP_COUNT = 65530
CGROUP_MEMORY_PEAK_JITTER_MIB = 4.0

PROFILE_ORDER: tuple[str, ...] = (
    "p1_1c_768m",
    "p2_8c_1g",
    "p3_2c_4g",
    "p4_8c_highmem_vma",
)


@dataclass(frozen=True)
class ProfileSpec:
    name: str
    requested_cpus: int
    memory_max_mib: int | None
    memory_swap_max: str | None
    default_timeout_sec: float


PROFILE_SPECS: dict[str, ProfileSpec] = {
    "p1_1c_768m": ProfileSpec(
        name="p1_1c_768m",
        requested_cpus=1,
        memory_max_mib=768,
        memory_swap_max="0",
        default_timeout_sec=480.0,
    ),
    "p2_8c_1g": ProfileSpec(
        name="p2_8c_1g",
        requested_cpus=8,
        memory_max_mib=1024,
        memory_swap_max="0",
        default_timeout_sec=300.0,
    ),
    "p3_2c_4g": ProfileSpec(
        name="p3_2c_4g",
        requested_cpus=2,
        memory_max_mib=4096,
        memory_swap_max="0",
        default_timeout_sec=300.0,
    ),
    "p4_8c_highmem_vma": ProfileSpec(
        name="p4_8c_highmem_vma",
        requested_cpus=8,
        memory_max_mib=None,
        memory_swap_max=None,
        default_timeout_sec=300.0,
    ),
}

_RE_LISTEN_ADDR = re.compile(rb'msg="server listening" address=127\.0\.0\.1:(\d+)')
_RE_SLOG_ERROR = re.compile(r'(?:\blevel=ERROR\b|"level"\s*:\s*"ERROR")')
_RE_SQLITE_BUSY = re.compile(r"(?:SQLITE_BUSY|database is locked)", re.IGNORECASE)
_RE_SQLITE_NOMEM = re.compile(
    r"(?:SQLITE_NOMEM|out of memory\s*\(7\)|cannot allocate memory)",
    re.IGNORECASE,
)
_RE_PANIC_OR_MMAP = re.compile(
    r"(?:^panic:|fatal error:|runtime:\s*out of memory|runtime:\s*mmap|SIGSEGV|SIGBUS)",
    re.IGNORECASE,
)
_RE_CACHE_SIZE_MIB = re.compile(r"\b(?:cache_size_mib|heavy_cache_budget_mib)=(\d+)\b")
_RE_MAX_MAP_COUNT_LOG = re.compile(r"\bmax_map_count=(\d+)\b")


# ---------------------------------------------------------------------------
# Pure parsing, isolation-command building & evaluation helpers (unit-testable)
# ---------------------------------------------------------------------------


def percentile(samples: list[float], fraction: float) -> float:
    if not samples:
        return 0.0
    ordered = sorted(samples)
    idx = (len(ordered) - 1) * fraction
    lo = math.floor(idx)
    hi = math.ceil(idx)
    return ordered[lo] + (ordered[hi] - ordered[lo]) * (idx - lo)


def parse_proc_meminfo(content: str) -> dict[str, float]:
    """Parse MemTotal and MemAvailable (in MiB) from Linux /proc/meminfo."""
    vals_kib: dict[str, int] = {}
    for line in content.splitlines():
        if ":" not in line:
            continue
        key, rest = line.split(":", 1)
        parts = rest.split()
        if parts and parts[0].isdigit():
            vals_kib[key.strip()] = int(parts[0])
    total_kib = vals_kib.get("MemTotal", 0)
    avail_kib = vals_kib.get("MemAvailable", 0)
    if avail_kib <= 0 and "MemFree" in vals_kib:
        avail_kib = vals_kib.get("MemFree", 0) + vals_kib.get("Buffers", 0) + vals_kib.get("Cached", 0)
    return {
        "mem_total_mib": round(total_kib / 1024.0, 2),
        "mem_available_mib": round(avail_kib / 1024.0, 2),
    }


def read_host_meminfo() -> dict[str, float]:
    try:
        raw = Path("/proc/meminfo").read_text(encoding="utf-8", errors="replace")
        return parse_proc_meminfo(raw)
    except OSError:
        return {"mem_total_mib": 0.0, "mem_available_mib": 0.0}


def parse_cgroup_v2_self_path(content: str) -> str | None:
    """Extract unified cgroup v2 relative path from /proc/<pid>/cgroup."""
    for line in content.splitlines():
        stripped = line.strip()
        if stripped.startswith("0::"):
            rel = stripped[3:].strip()
            return rel if rel else "/"
    return None


def parse_cgroup_memory_events(content: str) -> dict[str, int]:
    """Parse Linux cgroup v2 memory.events key-value pairs."""
    out: dict[str, int] = {}
    for line in content.splitlines():
        parts = line.strip().split()
        if len(parts) == 2 and parts[1].isdigit():
            out[parts[0]] = int(parts[1])
    return out


def build_cpuset_spec(requested_cpus: int, host_cpus: int) -> tuple[str, int]:
    """Clamp requested CPU count to host_cpus and return (cpuset_str, effective_cpus)."""
    eff = max(1, min(int(requested_cpus), max(1, int(host_cpus))))
    if eff == 1:
        return "0", 1
    return f"0-{eff - 1}", eff


def build_profile_command(
    profile: ProfileSpec,
    server_cmd: list[str],
    *,
    host_cpus: int,
    cgroup_mode: str = "systemd-root",
    unit_name: str = "ma-resmat-test",
    has_taskset: bool = True,
    uid: int | None = None,
    gid: int | None = None,
) -> tuple[list[str], dict[str, str], dict[str, Any]]:
    """Construct the exact isolation wrapper command, env overrides, and metadata.

    cgroup_mode values:
      - "systemd-root" : systemd-run --scope (running as root)
      - "systemd-sudo" : sudo -n systemd-run --scope --uid=<uid> --gid=<gid>
      - "systemd-user" : systemd-run --user --scope
      - "none"         : no cgroup wrapper (taskset + GOMAXPROCS only)
    """
    cpuset_str, eff_cpus = build_cpuset_spec(profile.requested_cpus, host_cpus)
    env_overrides = {"GOMAXPROCS": str(eff_cpus)}

    inner: list[str] = []
    if has_taskset:
        inner.extend(["taskset", "-c", cpuset_str])
    inner.extend(["env", f"GOMAXPROCS={eff_cpus}"])
    inner.extend(server_cmd)

    use_cgroup = (profile.memory_max_mib is not None) and (cgroup_mode != "none")
    mem_max_str = f"{profile.memory_max_mib}M" if profile.memory_max_mib is not None else None
    swap_max_str = profile.memory_swap_max

    cmd: list[str]
    if use_cgroup:
        scope_args = [
            "systemd-run",
            "--scope",
            f"--unit={unit_name}",
            "-q",
            "-p",
            f"MemoryMax={mem_max_str}",
        ]
        if swap_max_str is not None:
            scope_args.extend(["-p", f"MemorySwapMax={swap_max_str}"])
        if cgroup_mode == "systemd-sudo":
            uid_val = os.getuid() if uid is None else uid
            gid_val = os.getgid() if gid is None else gid
            cmd = [
                "sudo",
                "-n",
                scope_args[0],
                *scope_args[1:],
                f"--uid={uid_val}",
                f"--gid={gid_val}",
                "--",
                *inner,
            ]
        elif cgroup_mode == "systemd-user":
            cmd = [scope_args[0], "--user", *scope_args[1:], "--", *inner]
        elif cgroup_mode == "systemd-root":
            cmd = [*scope_args, "--", *inner]
        else:
            raise ValueError(f"unsupported cgroup_mode: {cgroup_mode!r}")
        isolation_mode = cgroup_mode
    else:
        cmd = inner
        isolation_mode = "unbounded-taskset" if profile.memory_max_mib is None else "taskset-only"

    meta = {
        "cpuset": cpuset_str,
        "gomaxprocs": eff_cpus,
        "memory_max": mem_max_str,
        "memory_max_mib": profile.memory_max_mib,
        "memory_swap_max": swap_max_str,
        "cgroup_enforced": use_cgroup,
        "isolation_mode": isolation_mode,
        "unit_name": unit_name if use_cgroup else "",
        "taskset_enabled": has_taskset,
    }
    return cmd, env_overrides, meta


def scan_server_log(log_text: str) -> dict[str, Any]:
    """Scan MangaAlpha server logs for ERROR, SQLITE_BUSY, SQLITE_NOMEM, panics, and adaptive cache events."""
    error_lines: list[str] = []
    busy_lines: list[str] = []
    nomem_lines: list[str] = []
    panic_lines: list[str] = []
    adaptive_cache_events: list[dict[str, int]] = []

    for raw in log_text.splitlines():
        line = raw.strip()
        if not line:
            continue
        if _RE_SLOG_ERROR.search(line):
            error_lines.append(line[:240])
        if _RE_SQLITE_BUSY.search(line):
            busy_lines.append(line[:240])
        if _RE_SQLITE_NOMEM.search(line):
            nomem_lines.append(line[:240])
        if _RE_PANIC_OR_MMAP.search(line):
            panic_lines.append(line[:240])

        m_cache = _RE_CACHE_SIZE_MIB.search(line)
        if m_cache:
            ev: dict[str, int] = {"cache_mib": int(m_cache.group(1))}
            m_vma = _RE_MAX_MAP_COUNT_LOG.search(line)
            if m_vma:
                ev["max_map_count"] = int(m_vma.group(1))
            adaptive_cache_events.append(ev)

    return {
        "error_count": len(error_lines),
        "sqlite_busy_count": len(busy_lines),
        "sqlite_nomem_count": len(nomem_lines),
        "panic_count": len(panic_lines),
        "error_samples": error_lines[:5],
        "sqlite_busy_samples": busy_lines[:5],
        "sqlite_nomem_samples": nomem_lines[:5],
        "panic_samples": panic_lines[:5],
        "adaptive_cache_events": adaptive_cache_events,
    }


def evaluate_p1_probe_latencies(
    latencies_ms: list[float],
    probe_errors: int,
    *,
    p99_limit_ms: float = 500.0,
) -> dict[str, Any]:
    """Summarize and judge single-core anti-starvation probe latencies."""
    failures: list[str] = []
    count = len(latencies_ms)
    if count == 0:
        failures.append("p1_probe_zero_samples")
        return {
            "passed": False,
            "count": 0,
            "p50_ms": 0.0,
            "p95_ms": 0.0,
            "p99_ms": 0.0,
            "max_ms": 0.0,
            "errors": int(probe_errors),
            "p99_limit_ms": p99_limit_ms,
            "failures": failures,
        }
    p50 = round(percentile(latencies_ms, 0.50), 2)
    p95 = round(percentile(latencies_ms, 0.95), 2)
    p99 = round(percentile(latencies_ms, 0.99), 2)
    mx = round(max(latencies_ms), 2)
    if probe_errors > 0:
        failures.append(f"p1_probe_errors:{probe_errors}")
    if p99 >= p99_limit_ms:
        failures.append(f"p1_probe_p99_exceeded:{p99}ms>={p99_limit_ms}ms")
    return {
        "passed": len(failures) == 0,
        "count": count,
        "p50_ms": p50,
        "p95_ms": p95,
        "p99_ms": p99,
        "max_ms": mx,
        "errors": int(probe_errors),
        "p99_limit_ms": p99_limit_ms,
        "failures": failures,
    }


def evaluate_cgroup_memory_limits(
    *,
    oom_kill: int,
    peak_rss_mib: float,
    cgroup_memory_peak_mib: float | None,
    memory_limit_mib: int | None,
    cgroup_peak_jitter_mib: float = CGROUP_MEMORY_PEAK_JITTER_MIB,
) -> list[str]:
    """Validate cgroup OOM kills and memory peak against profile ceiling.

    Keeps `oom_kill == 0` and process `peak_rss_mib <= memory_limit_mib` strict
    while allowing a bounded `cgroup_peak_jitter_mib` (+4.0 MiB default) margin
    for kernel `page_counter_charge` batching overshoot on `memory.peak`.
    """
    failures: list[str] = []
    if oom_kill > 0:
        failures.append(f"cgroup_oom_kill:{oom_kill}")
    if memory_limit_mib is not None:
        if peak_rss_mib > float(memory_limit_mib):
            failures.append(f"peak_rss_exceeded:{peak_rss_mib}MiB>{memory_limit_mib}MiB")
        cgroup_ceiling_mib = float(memory_limit_mib) + float(cgroup_peak_jitter_mib)
        if cgroup_memory_peak_mib is not None and cgroup_memory_peak_mib > cgroup_ceiling_mib:
            failures.append(
                f"cgroup_memory_peak_exceeded:{cgroup_memory_peak_mib}MiB>{cgroup_ceiling_mib:.1f}MiB"
                f"(limit={memory_limit_mib}MiB+{cgroup_peak_jitter_mib:.1f}MiB)"
            )
    return failures


def evaluate_adaptive_cache_tier(
    *,
    host_mem_total_mib: float,
    host_mem_available_mib: float,
    original_max_map_count: int,
    observed_cache_mib: int | None,
    highmem_threshold_mib: int = 16384,
    expected_highmem_cache_mib: int = 512,
) -> tuple[bool, list[str]]:
    """Assert high-RAM hosts (>=16 GiB with default vm.max_map_count) reach the 512 MiB heavy tier."""
    failures: list[str] = []
    highmem_expected = (
        host_mem_total_mib >= float(highmem_threshold_mib)
        and (host_mem_available_mib <= 0.0 or host_mem_available_mib >= 3584.0)
        and (original_max_map_count == 0 or original_max_map_count >= 54000)
    )
    if highmem_expected:
        if observed_cache_mib is None:
            failures.append("p4a_missing_adaptive_cache_log")
        elif observed_cache_mib < expected_highmem_cache_mib:
            failures.append(
                f"p4a_adaptive_cache_below_tier:{observed_cache_mib}MiB<{expected_highmem_cache_mib}MiB"
            )
    return highmem_expected, failures


def evaluate_log_audit(log_audit: dict[str, Any], *, profile_name: str) -> list[str]:
    failures: list[str] = []
    if log_audit.get("error_count", 0) > 0:
        failures.append(f"{profile_name}_log_errors:{log_audit['error_count']}")
    if log_audit.get("sqlite_busy_count", 0) > 0:
        failures.append(f"{profile_name}_sqlite_busy:{log_audit['sqlite_busy_count']}")
    if log_audit.get("sqlite_nomem_count", 0) > 0:
        failures.append(f"{profile_name}_sqlite_nomem:{log_audit['sqlite_nomem_count']}")
    if log_audit.get("panic_count", 0) > 0:
        failures.append(f"{profile_name}_panic_or_mmap:{log_audit['panic_count']}")
    return failures


# ---------------------------------------------------------------------------
# Sysctl vm.max_map_count guard with guaranteed restore on exception/signal
# ---------------------------------------------------------------------------


def read_vm_max_map_count(path: Path = VM_MAX_MAP_COUNT_PATH) -> int:
    raw = path.read_text(encoding="utf-8").strip()
    if not raw.isdigit():
        raise ValueError(f"invalid vm.max_map_count value: {raw!r}")
    return int(raw)


def _default_sysctl_write_max_map_count(value: int) -> None:
    arg = f"vm.max_map_count={int(value)}"
    if os.geteuid() == 0:
        cmd = ["sysctl", "-w", arg]
    else:
        cmd = ["sudo", "-n", "sysctl", "-w", arg]
    res = subprocess.run(cmd, stdin=subprocess.DEVNULL, capture_output=True, text=True)
    if res.returncode != 0:
        detail = (res.stderr or res.stdout or "").strip()
        raise PermissionError(f"{' '.join(cmd)} failed (rc={res.returncode}): {detail}")


@contextmanager
def temporary_vm_max_map_count(
    target_value: int,
    *,
    read_fn: Callable[[], int] = read_vm_max_map_count,
    write_fn: Callable[[int], None] = _default_sysctl_write_max_map_count,
    require_sysctl: bool = False,
) -> Iterator[dict[str, Any]]:
    """Temporarily lower vm.max_map_count and unconditionally restore original value in finally."""
    # INVARIANT(§2.5, §6.13): always restore host vm.max_map_count even on exception or SIGINT/SIGTERM.
    try:
        original_val = int(read_fn())
    except Exception:
        original_val = DEFAULT_RESTORE_MAX_MAP_COUNT

    state: dict[str, Any] = {
        "original_max_map_count": original_val,
        "target_max_map_count": int(target_value),
        "applied": False,
        "restored_max_map_count": original_val,
        "restore_error": "",
    }

    applied = False
    prev_sigint = signal.getsignal(signal.SIGINT)
    prev_sigterm = signal.getsignal(signal.SIGTERM)
    in_main_thread = threading.current_thread() is threading.main_thread()

    def _handle_signal(signum: int, _frame: Any) -> None:
        raise KeyboardInterrupt(f"interrupted by signal {signum}")

    if in_main_thread:
        signal.signal(signal.SIGINT, _handle_signal)
        signal.signal(signal.SIGTERM, _handle_signal)

    try:
        try:
            write_fn(int(target_value))
            applied = True
            state["applied"] = True
        except Exception as exc:
            if require_sysctl:
                raise RuntimeError(
                    f"--require-sysctl set, but failed to set vm.max_map_count={target_value}: {exc}"
                ) from exc
            print(
                f"[WARN] unable to apply sysctl vm.max_map_count={target_value} ({exc}); "
                "continuing Step 4b pool stress with host vm.max_map_count.",
                file=sys.stderr,
                flush=True,
            )
        yield state
    finally:
        if applied:
            try:
                write_fn(original_val)
                try:
                    state["restored_max_map_count"] = int(read_fn())
                except Exception:
                    state["restored_max_map_count"] = original_val
            except Exception as restore_exc:
                state["restore_error"] = str(restore_exc)
                print(
                    f"[ERROR] failed to restore vm.max_map_count={original_val}: {restore_exc}",
                    file=sys.stderr,
                    flush=True,
                )
        if in_main_thread:
            signal.signal(signal.SIGINT, prev_sigint)
            signal.signal(signal.SIGTERM, prev_sigterm)


# ---------------------------------------------------------------------------
# Environment probing, fixture cloning & read-only multi-DB verification
# ---------------------------------------------------------------------------


def clean_process_env(extra: dict[str, str] | None = None) -> dict[str, str]:
    keep = {
        "PATH", "HOME", "LANG", "LC_ALL", "TMPDIR", "TEMP", "TMP",
        "LD_LIBRARY_PATH", "TZ", "XDG_RUNTIME_DIR", "DBUS_SESSION_BUS_ADDRESS",
    }
    env = {k: v for k, v in os.environ.items() if k.upper() in keep}
    if extra:
        env.update(extra)
    return env


def detect_cgroup_mode() -> str:
    """Probe available systemd-run --scope cgroup v2 isolation mode."""
    if shutil.which("systemd-run") is None or not Path("/sys/fs/cgroup/cgroup.controllers").is_file():
        return "none"

    if os.geteuid() == 0:
        res = subprocess.run(
            ["systemd-run", "--scope", "-q", "-p", "MemoryMax=256M", "-p", "MemorySwapMax=0", "--", "true"],
            stdin=subprocess.DEVNULL,
            capture_output=True,
            text=True,
        )
        if res.returncode == 0:
            return "systemd-root"

    if shutil.which("sudo") is not None:
        res = subprocess.run(
            [
                "sudo", "-n", "systemd-run", "--scope", "-q",
                f"--uid={os.getuid()}", f"--gid={os.getgid()}",
                "-p", "MemoryMax=256M", "-p", "MemorySwapMax=0", "--", "true",
            ],
            stdin=subprocess.DEVNULL,
            capture_output=True,
            text=True,
        )
        if res.returncode == 0:
            return "systemd-sudo"

    res = subprocess.run(
        ["systemd-run", "--user", "--scope", "-q", "-p", "MemoryMax=256M", "-p", "MemorySwapMax=0", "--", "true"],
        stdin=subprocess.DEVNULL,
        capture_output=True,
        text=True,
    )
    if res.returncode == 0:
        return "systemd-user"

    return "none"


def clone_fixture_dir(master_dir: Path, work_dir: Path) -> None:
    """Fast copy-on-write clone of seed-master/ -> profile-work/ and rebind DB path pointers."""
    if work_dir.exists():
        shutil.rmtree(work_dir)
    cp_bin = shutil.which("cp")
    cloned = False
    if cp_bin is not None:
        res = subprocess.run(
            [cp_bin, "-a", "--reflink=auto", str(master_dir), str(work_dir)],
            stdin=subprocess.DEVNULL,
            capture_output=True,
            text=True,
        )
        if res.returncode == 0:
            cloned = True
    if not cloned:
        shutil.copytree(master_dir, work_dir, symlinks=True)
    rebind_cloned_fixture_paths(master_dir, work_dir)


def rebind_cloned_fixture_paths(master_dir: Path, work_dir: Path) -> None:
    """Rewrite absolute seed-master paths inside cloned main DB so profiles stay 100% isolated."""
    master_abs = str(master_dir.resolve())
    work_abs = str(work_dir.resolve())
    if master_abs == work_abs:
        return
    db_path = work_dir / "data" / DATABASE_NAME
    if not db_path.is_file():
        return
    with closing(sqlite3.connect(str(db_path), timeout=30.0)) as conn:
        if sqlite3.sqlite_version_info < (3, 44, 0):
            # Older Python-bundled SQLite builds cannot parse aggregate ORDER BY
            # syntax inside unrelated projection triggers.
            conn.execute("PRAGMA writable_schema=ON")
        with conn:
            for table, cols in (
                ("libraries", ("root_path",)),
                ("metadata_sources", ("local_path", "sidecar_path")),
            ):
                rows = conn.execute(
                    f"SELECT id, {', '.join(cols)} FROM {table}"
                ).fetchall()
                for row in rows:
                    row_id = row[0]
                    updates: dict[str, str] = {}
                    for idx, col in enumerate(cols, start=1):
                        val = row[idx]
                        if isinstance(val, str) and (val == master_abs or val.startswith(master_abs + os.sep)):
                            updates[col] = work_abs + val[len(master_abs):]
                    if updates:
                        assign = ", ".join(f"{c} = ?" for c in updates)
                        conn.execute(
                            f"UPDATE {table} SET {assign} WHERE id = ?",
                            (*updates.values(), row_id),
                        )
        try:
            conn.execute("PRAGMA wal_checkpoint(TRUNCATE)")
        except sqlite3.DatabaseError:
            pass


def verify_all_three_dbs_upgraded(data_dir: Path) -> tuple[bool, dict[str, Any]]:
    """Read-only SQLite check confirming main DB, Bangumi archive+FTS, and Extmeta sidecar upgraded."""
    details: dict[str, Any] = {}
    main_path = data_dir / DATABASE_NAME
    bgm_path = data_dir / BANGUMI_DB_REL
    fts_path = data_dir / BANGUMI_FTS_REL
    sidecar_path = data_dir / EXTMETA_SIDECAR_REL

    try:
        with closing(sqlite3.connect(main_path.resolve().as_uri() + "?mode=ro", uri=True, timeout=5.0)) as conn:
            if sqlite3.sqlite_version_info < (3, 44, 0):
                conn.execute("PRAGMA writable_schema=ON")
            settings = dict(
                conn.execute(
                    """
                    SELECT key, value FROM settings
                    WHERE key IN (
                        'short_id_v1_ready',
                        'series_sort_keys_v2',
                        'book_version_v2_ready',
                        'search_fts_series_version',
                        'search_fts_books_version'
                    )
                    """
                ).fetchall()
            )
            details["main_settings"] = settings
            if (
                settings.get("short_id_v1_ready") != "1"
                or settings.get("series_sort_keys_v2") != "1"
                or settings.get("book_version_v2_ready") != "1"
                or settings.get("search_fts_series_version") != "v4"
                or settings.get("search_fts_books_version") != "v4"
            ):
                return False, details
    except sqlite3.DatabaseError as exc:
        details["main_error"] = str(exc)
        return False, details

    if bgm_path.is_file():
        try:
            with closing(sqlite3.connect(bgm_path.resolve().as_uri() + "?mode=ro", uri=True, timeout=5.0)) as conn:
                row = conn.execute("SELECT value FROM meta WHERE key = 'terms_schema_version'").fetchone()
                terms_ver = str(row[0]) if row else ""
                idx_cnt = int(
                    conn.execute(
                        "SELECT COUNT(*) FROM sqlite_master WHERE type = 'index' AND name = 'idx_bgm_subject_relations_rel'"
                    ).fetchone()[0]
                )
                details["bgm_terms_version"] = terms_ver
                details["bgm_rel_reverse_index"] = idx_cnt == 1
                if terms_ver != "6" or idx_cnt != 1:
                    return False, details
        except sqlite3.DatabaseError as exc:
            details["bgm_error"] = str(exc)
            return False, details

        if not fts_path.is_file():
            details["bgm_fts_present"] = False
            return False, details
        try:
            with closing(sqlite3.connect(fts_path.resolve().as_uri() + "?mode=ro", uri=True, timeout=5.0)) as conn:
                row = conn.execute("SELECT value FROM fts_meta WHERE key = 'fts_schema_version'").fetchone()
                fts_ver = str(row[0]) if row else ""
                details["bgm_fts_version"] = fts_ver
                if fts_ver != "4":
                    return False, details
        except sqlite3.DatabaseError as exc:
            details["bgm_fts_error"] = str(exc)
            return False, details

    if sidecar_path.is_file():
        try:
            with closing(
                sqlite3.connect(sidecar_path.resolve().as_uri() + "?mode=ro", uri=True, timeout=5.0)
            ) as conn:
                row = conn.execute("SELECT value FROM ext_meta WHERE key = 'cjk_index_version'").fetchone()
                cjk_ver = str(row[0]) if row else ""
                details["extmeta_cjk_version"] = cjk_ver
                if cjk_ver != "2":
                    return False, details
        except sqlite3.DatabaseError as exc:
            details["extmeta_error"] = str(exc)
            return False, details

    return True, details


# ---------------------------------------------------------------------------
# Process, cgroup & HTTP telemetry helpers
# ---------------------------------------------------------------------------


def _find_descendant_pid(root_pid: int, target_comm: str) -> int:
    """Walk Linux /proc children from root_pid to find the actual mangaalpha server PID."""
    queue = [root_pid]
    seen: set[int] = set()
    best_pid = root_pid
    while queue:
        pid = queue.pop(0)
        if pid in seen:
            continue
        seen.add(pid)
        try:
            comm = Path(f"/proc/{pid}/comm").read_text(encoding="utf-8", errors="replace").strip()
            if comm == target_comm or comm.startswith(target_comm[:15]):
                return pid
            best_pid = pid
        except OSError:
            continue
        task_dir = Path(f"/proc/{pid}/task")
        try:
            for tid_entry in task_dir.iterdir():
                children_file = tid_entry / "children"
                try:
                    raw = children_file.read_text(encoding="utf-8", errors="replace")
                except OSError:
                    continue
                for tok in raw.split():
                    if tok.isdigit():
                        queue.append(int(tok))
        except OSError:
            continue
    return best_pid


def sample_pid_memory_and_vmas(pid: int) -> dict[str, Any]:
    rss_kib = 0
    hwm_kib = 0
    vma_count = 0
    try:
        text = Path(f"/proc/{pid}/status").read_text(encoding="utf-8", errors="replace")
        for line in text.splitlines():
            if line.startswith("VmRSS:"):
                parts = line.split()
                if len(parts) >= 2 and parts[1].isdigit():
                    rss_kib = int(parts[1])
            elif line.startswith("VmHWM:"):
                parts = line.split()
                if len(parts) >= 2 and parts[1].isdigit():
                    hwm_kib = int(parts[1])
    except OSError:
        pass
    try:
        with Path(f"/proc/{pid}/maps").open("rb") as fh:
            vma_count = sum(1 for _ in fh)
    except OSError:
        vma_count = 0
    return {
        "rss_mib": round(rss_kib / 1024.0, 2),
        "hwm_mib": round(hwm_kib / 1024.0, 2),
        "vma_count": vma_count,
    }


def _resolve_expected_cgroup_dir(
    cg_rel: str | None,
    *,
    expected_unit_name: str = "",
    cgroup_root: Path | None = None,
) -> Path | None:
    """Resolve cgroup v2 directory for a target process, preventing parent session cgroup contamination.

    During the brief startup window before `sudo systemd-run --scope --unit=<unit>` moves
    the child into its transient `.scope` cgroup, `/proc/<pid>/cgroup` still points to the
    caller's parent SSH session cgroup (which carries prior `perfseed` page-cache peaks).
    When `expected_unit_name` is set, only the matching transient `.scope` directory is accepted.
    """
    root = cgroup_root if cgroup_root is not None else Path("/sys/fs/cgroup")
    expected_scope = ""
    if expected_unit_name:
        expected_scope = (
            expected_unit_name
            if expected_unit_name.endswith(".scope")
            else f"{expected_unit_name}.scope"
        )

    cg_dir: Path | None = None
    if cg_rel and cg_rel != "/":
        cand = root / cg_rel.lstrip("/")
        if cand.is_dir():
            cg_dir = cand

    if expected_scope:
        if cg_dir is not None and cg_dir.name == expected_scope:
            return cg_dir
        direct_candidates = [root / "system.slice" / expected_scope]
        if cg_dir is not None:
            direct_candidates.append(cg_dir.parent / expected_scope)
        for cand in direct_candidates:
            if cand.is_dir():
                return cand
        return None

    return cg_dir


def sample_pid_cgroup_v2(
    pid: int,
    *,
    expected_unit_name: str = "",
    cgroup_root: Path | None = None,
) -> dict[str, Any] | None:
    cg_rel: str | None = None
    try:
        cg_raw = Path(f"/proc/{pid}/cgroup").read_text(encoding="utf-8", errors="replace")
        cg_rel = parse_cgroup_v2_self_path(cg_raw)
    except OSError:
        cg_rel = None

    cg_dir = _resolve_expected_cgroup_dir(
        cg_rel,
        expected_unit_name=expected_unit_name,
        cgroup_root=cgroup_root,
    )
    if cg_dir is None:
        return None
    out: dict[str, Any] = {"cgroup_dir": str(cg_dir)}
    for fname, key in (("memory.current", "memory_current_mib"), ("memory.peak", "memory_peak_mib")):
        p = cg_dir / fname
        try:
            raw = p.read_text(encoding="utf-8").strip()
            if raw.isdigit():
                out[key] = round(int(raw) / (1024.0 * 1024.0), 2)
        except OSError:
            pass
    ev_path = cg_dir / "memory.events"
    try:
        events = parse_cgroup_memory_events(ev_path.read_text(encoding="utf-8", errors="replace"))
        out["memory_events"] = events
        out["oom_kill"] = int(events.get("oom_kill", 0)) + int(events.get("oom_group_kill", 0))
    except OSError:
        pass
    return out


class _NoRedirect(HTTPRedirectHandler):
    def redirect_request(self, req, fp, code, msg, headers, newurl):
        return None


class IsolatedServer:
    """Manages a MangaAlpha server wrapped in cgroup v2 + taskset isolation with continuous telemetry."""

    def __init__(
        self,
        *,
        binary: Path,
        data_dir: Path,
        log_path: Path,
        profile: ProfileSpec,
        host_cpus: int,
        cgroup_mode: str,
        has_taskset: bool,
        unit_suffix: str,
    ):
        self.binary = binary.resolve()
        self.data_dir = data_dir.resolve()
        self.log_path = log_path
        self.profile = profile
        self.host_cpus = host_cpus
        self.cgroup_mode = cgroup_mode
        self.has_taskset = has_taskset
        self.unit_name = f"ma-resmat-{profile.name.replace('_', '-')}-{os.getpid()}-{unit_suffix}"
        self.proc: subprocess.Popen[bytes] | None = None
        self.target_pid: int | None = None
        self.origin: str = ""
        self.isolation_meta: dict[str, Any] = {}
        self.command: list[str] = []
        self._log_file = None
        self._monitor_stop = threading.Event()
        self._monitor_thread: threading.Thread | None = None
        self._lock = threading.Lock()
        self.peak_rss_mib: float = 0.0
        self.latest_rss_mib: float = 0.0
        self.peak_vma_count: int = 0
        self.cgroup_memory_peak_mib: float | None = None
        self.oom_kill: int = 0
        self.unexpected_exit_code: int | None = None

    def _sample_once(self) -> None:
        if self.proc is None:
            return
        pid = _find_descendant_pid(self.proc.pid, self.binary.name)
        self.target_pid = pid
        mem = sample_pid_memory_and_vmas(pid)
        cg: dict[str, Any] | None = None
        if self.isolation_meta.get("cgroup_enforced"):
            cg = sample_pid_cgroup_v2(pid, expected_unit_name=self.unit_name)
        with self._lock:
            rss_now = mem["rss_mib"]
            hwm_now = max(rss_now, mem["hwm_mib"])
            if rss_now > 0:
                self.latest_rss_mib = rss_now
            if hwm_now > self.peak_rss_mib:
                self.peak_rss_mib = hwm_now
            if mem["vma_count"] > self.peak_vma_count:
                self.peak_vma_count = mem["vma_count"]
            if cg is not None:
                cur_peak = cg.get("memory_peak_mib") or cg.get("memory_current_mib")
                if cur_peak is not None:
                    if self.cgroup_memory_peak_mib is None or cur_peak > self.cgroup_memory_peak_mib:
                        self.cgroup_memory_peak_mib = cur_peak
                oom_now = int(cg.get("oom_kill", 0))
                if oom_now > self.oom_kill:
                    self.oom_kill = oom_now

    def _monitor_loop(self) -> None:
        while not self._monitor_stop.is_set():
            self._sample_once()
            self._monitor_stop.wait(0.25)

    def start(self, timeout: float = 60.0) -> float:
        server_cmd = [
            str(self.binary),
            "--host=127.0.0.1",
            "--port=0",
            f"--data-dir={self.data_dir}",
            "--open-browser=false",
            "--no-tray",
        ]
        cmd, env_overrides, meta = build_profile_command(
            self.profile,
            server_cmd,
            host_cpus=self.host_cpus,
            cgroup_mode=self.cgroup_mode,
            unit_name=self.unit_name,
            has_taskset=self.has_taskset,
        )
        self.command = cmd
        self.isolation_meta = meta

        self.log_path.parent.mkdir(parents=True, exist_ok=True)
        self._log_file = self.log_path.open("ab")
        reader = self.log_path.open("rb")
        reader.seek(0, os.SEEK_END)

        t0 = time.perf_counter()
        self.proc = subprocess.Popen(
            cmd,
            stdin=subprocess.DEVNULL,
            stdout=self._log_file,
            stderr=subprocess.STDOUT,
            cwd=str(self.data_dir.parent),
            env=clean_process_env(env_overrides),
        )
        self._monitor_stop.clear()
        self._monitor_thread = threading.Thread(target=self._monitor_loop, daemon=True)
        self._monitor_thread.start()

        opener = build_opener(ProxyHandler({}), _NoRedirect())
        port: int | None = None
        pending = b""
        try:
            deadline = time.monotonic() + timeout
            while time.monotonic() < deadline:
                if self.proc.poll() is not None:
                    self._sample_once()
                    self.unexpected_exit_code = self.proc.returncode
                    if self.proc.returncode in (-9, 137):
                        with self._lock:
                            self.oom_kill = max(self.oom_kill, 1)
                    tail = self.log_path.read_text(encoding="utf-8", errors="replace")[-1200:]
                    raise RuntimeError(
                        f"mangaalpha ({self.profile.name}) exited prematurely rc={self.proc.returncode}: {tail}"
                    )
                if port is None:
                    chunk = reader.read(65536)
                    if chunk:
                        pending += chunk
                        lines = pending.split(b"\n")
                        pending = lines.pop()
                        for line in lines:
                            m = _RE_LISTEN_ADDR.search(line)
                            if m:
                                port = int(m.group(1))
                                break
                if port is not None:
                    origin = f"http://127.0.0.1:{port}"
                    try:
                        with opener.open(origin + "/health", timeout=3.0) as resp:
                            if resp.status == 200:
                                self.origin = origin
                                return round((time.perf_counter() - t0) * 1000.0, 2)
                    except (URLError, OSError):
                        pass
                time.sleep(0.03)
            raise RuntimeError(f"mangaalpha ({self.profile.name}) /health readiness timeout after {timeout}s")
        finally:
            reader.close()

    def snapshot_memory(self) -> dict[str, Any]:
        self._sample_once()
        with self._lock:
            return {
                "latest_rss_mib": self.latest_rss_mib,
                "peak_rss_mib": self.peak_rss_mib,
                "cgroup_memory_peak_mib": self.cgroup_memory_peak_mib,
                "peak_vma_count": self.peak_vma_count,
                "oom_kill": self.oom_kill,
            }

    def check_alive(self) -> None:
        if self.proc is not None and self.proc.poll() is not None:
            self._sample_once()
            self.unexpected_exit_code = self.proc.returncode
            if self.proc.returncode in (-9, 137):
                with self._lock:
                    self.oom_kill = max(self.oom_kill, 1)
            tail = self.log_path.read_text(encoding="utf-8", errors="replace")[-1200:]
            raise RuntimeError(
                f"mangaalpha ({self.profile.name}) died during execution rc={self.proc.returncode}: {tail}"
            )

    def stop_graceful(self, timeout: float = 30.0) -> int | None:
        self._sample_once()
        self._monitor_stop.set()
        if self._monitor_thread is not None:
            self._monitor_thread.join(timeout=3.0)
            self._monitor_thread = None

        rc: int | None = None
        if self.proc is not None:
            if self.proc.poll() is None:
                target = _find_descendant_pid(self.proc.pid, self.binary.name)
                try:
                    os.kill(target, signal.SIGTERM)
                except OSError:
                    try:
                        self.proc.terminate()
                    except OSError:
                        pass
                try:
                    rc = self.proc.wait(timeout=timeout)
                except subprocess.TimeoutExpired:
                    try:
                        os.kill(target, signal.SIGKILL)
                    except OSError:
                        pass
                    try:
                        self.proc.kill()
                    except OSError:
                        pass
                    try:
                        rc = self.proc.wait(timeout=10.0)
                    except subprocess.TimeoutExpired:
                        rc = -9
            else:
                rc = self.proc.returncode
        if self._log_file is not None:
            try:
                self._log_file.close()
            except OSError:
                pass
            self._log_file = None
        return rc


class ApiClient:
    def __init__(self, origin: str, cookie_header: str, user_id: str, timeout: float = 20.0):
        self.origin = origin.rstrip("/")
        self.cookie_header = cookie_header
        self.user_id = user_id
        self.timeout = timeout
        self.opener = build_opener(ProxyHandler({}), _NoRedirect())

    @classmethod
    def login(cls, origin: str, username: str, password: str, timeout: float = 20.0) -> "ApiClient":
        jar = CookieJar()
        opener = build_opener(ProxyHandler({}), HTTPCookieProcessor(jar), _NoRedirect())
        body = json.dumps({"username": username, "password": password, "remember": True}).encode("utf-8")
        req = Request(
            origin.rstrip("/") + "/admin/api/auth/login",
            data=body,
            method="POST",
            headers={
                "Content-Type": "application/json",
                "Origin": origin.rstrip("/"),
                "X-FK115-UI": "1",
            },
        )
        with opener.open(req, timeout=timeout) as resp:
            if resp.status != 200:
                raise RuntimeError(f"admin login failed: HTTP {resp.status}")
            payload = json.loads(resp.read().decode("utf-8"))
        cookies = "; ".join(f"{c.name}={c.value}" for c in jar)
        user_id = str(payload.get("userId") or "")
        return cls(origin, cookies, user_id, timeout=timeout)

    def request(
        self,
        method: str,
        path: str,
        *,
        json_body: Any = None,
        timeout: float | None = None,
    ) -> tuple[int, bytes, float]:
        headers = {
            "Cookie": self.cookie_header,
            "Origin": self.origin,
            "X-FK115-UI": "1",
        }
        if self.user_id:
            headers["X-FK115-User-Id"] = self.user_id
        data = None
        if json_body is not None:
            data = json.dumps(json_body).encode("utf-8")
            headers["Content-Type"] = "application/json"
        req = Request(self.origin + path, data=data, method=method, headers=headers)
        t0 = time.perf_counter()
        try:
            with self.opener.open(req, timeout=timeout or self.timeout) as resp:
                raw = resp.read()
                return int(resp.status), raw, (time.perf_counter() - t0) * 1000.0
        except HTTPError as err:
            try:
                raw = err.read()
            except Exception:
                raw = b""
            return int(err.code), raw, (time.perf_counter() - t0) * 1000.0


def _http_get_raw(
    url: str,
    *,
    headers: dict[str, str] | None = None,
    timeout: float = 5.0,
) -> tuple[int, bytes, float]:
    opener = build_opener(ProxyHandler({}), _NoRedirect())
    req = Request(url, method="GET", headers=headers or {})
    t0 = time.perf_counter()
    try:
        with opener.open(req, timeout=timeout) as resp:
            raw = resp.read()
            return int(resp.status), raw, (time.perf_counter() - t0) * 1000.0
    except HTTPError as err:
        try:
            raw = err.read()
        except Exception:
            raw = b""
        return int(err.code), raw, (time.perf_counter() - t0) * 1000.0


def wait_for_three_db_upgrade(
    server: IsolatedServer,
    data_dir: Path,
    *,
    timeout_sec: float,
    poll_interval: float = 0.25,
) -> tuple[float, dict[str, Any]]:
    """Wait until /health upgrading==false AND all 3 DBs reach target upgraded versions."""
    t0 = time.perf_counter()
    deadline = time.monotonic() + max(1.0, float(timeout_sec))
    last_health: dict[str, Any] = {}
    last_db_details: dict[str, Any] = {}
    while True:
        server.check_alive()
        try:
            st, raw, _ = _http_get_raw(server.origin + "/health", timeout=5.0)
            if st == 200:
                payload = json.loads(raw.decode("utf-8"))
                if isinstance(payload, dict):
                    last_health = payload
                    if payload.get("failed") is True:
                        raise RuntimeError(
                            f"UpgradeMaintenanceGate failed: errorCode={payload.get('errorCode')!r}"
                        )
                    if payload.get("upgrading") is False:
                        ok, db_details = verify_all_three_dbs_upgraded(data_dir)
                        last_db_details = db_details
                        if ok:
                            return round(time.perf_counter() - t0, 3), {
                                "health": last_health,
                                "dbs": db_details,
                            }
        except (URLError, OSError, json.JSONDecodeError, UnicodeDecodeError):
            pass

        remaining = deadline - time.monotonic()
        if remaining <= 0:
            raise TimeoutError(
                f"3-DB upgrade did not converge within {timeout_sec}s "
                f"(health={last_health!r}, dbs={last_db_details!r})"
            )
        time.sleep(min(poll_interval, remaining))


# ---------------------------------------------------------------------------
# Per-profile runners
# ---------------------------------------------------------------------------


def _run_concurrent_mixed_burst(
    *,
    origin: str,
    admin_creds: dict[str, str],
    slots: dict[str, Any],
    workers: int,
    duration_sec: float,
    include_writes: bool,
    include_login_burst: bool,
) -> dict[str, Any]:
    client_template = ApiClient.login(origin, admin_creds["username"], admin_creds["password"])
    big_series = str(slots["bigSeriesId"])
    union_series = str(slots["unionSeriesId"])
    cbz_book = str(slots["syntheticCbzBookId"])
    first_book = str(slots["firstBookId"])
    fts_query = str(slots.get("ftsQuery") or "")
    deep_page = max(1, int(slots.get("deepPage") or 1))

    stop_ev = threading.Event()
    lock = threading.Lock()
    stats = {"requests": 0, "unexpected_5xx": 0, "errors": 0, "error_samples": []}
    latencies: list[float] = []

    def record(st: int, ms: float) -> None:
        with lock:
            stats["requests"] += 1
            latencies.append(ms)
            if st >= 500:
                stats["unexpected_5xx"] += 1

    def record_err(msg: str) -> None:
        with lock:
            stats["errors"] += 1
            if len(stats["error_samples"]) < 10:
                stats["error_samples"].append(msg[:200])

    def worker(wid: int) -> None:
        c = ApiClient(client_template.origin, client_template.cookie_header, client_template.user_id, timeout=15.0)
        read_paths = [
            "/api/v1/series?page=0&size=60",
            f"/admin/api/bookshelf/series?page={deep_page}&size=60",
            f"/admin/api/bookshelf/series?page=0&size=60&search={quote(fts_query)}",
            f"/api/v1/series/{quote(big_series)}/books?page=0&size=60",
            f"/api/v1/series/{quote(union_series)}/books?page=0&size=60",
            "/admin/api/status",
            "/admin/api/cache",
            "/health",
        ]
        step = wid
        while True:
            try:
                if include_login_burst and step == wid and wid < 4:
                    t0 = time.perf_counter()
                    ApiClient.login(origin, admin_creds["username"], admin_creds["password"], timeout=15.0)
                    record(200, (time.perf_counter() - t0) * 1000.0)
                if include_writes and step % 4 == 0:
                    bid = first_book if (step // 4) % 2 == 0 else cbz_book
                    st, _, ms = c.request(
                        "PATCH",
                        f"/api/v1/books/{quote(bid)}/read-progress",
                        json_body={"page": (step % 10) + 1, "completed": False},
                    )
                    record(st, ms)
                elif include_writes and step % 4 == 1:
                    st, _, ms = c.request("GET", f"/api/v1/books/{quote(cbz_book)}/pages")
                    record(st, ms)
                else:
                    path = read_paths[step % len(read_paths)]
                    st, _, ms = c.request("GET", path)
                    record(st, ms)
            except Exception as exc:
                if not stop_ev.is_set():
                    record_err(str(exc))
            step += 1
            if stop_ev.is_set() and step > wid:
                break

    threads = [threading.Thread(target=worker, args=(i,), daemon=True) for i in range(max(1, workers))]
    for th in threads:
        th.start()
    time.sleep(max(1.0, float(duration_sec)))
    stop_ev.set()
    for th in threads:
        th.join(timeout=20.0)

    return {
        "workers": max(1, workers),
        "requests": stats["requests"],
        "unexpected_5xx": stats["unexpected_5xx"],
        "errors": stats["errors"],
        "error_samples": stats["error_samples"],
        "p95_ms": round(percentile(latencies, 0.95), 2) if latencies else 0.0,
        "max_ms": round(max(latencies), 2) if latencies else 0.0,
    }


def run_profile_p1(
    *,
    binary: Path,
    work_dir: Path,
    log_path: Path,
    admin_creds: dict[str, str],
    host_cpus: int,
    cgroup_mode: str,
    has_taskset: bool,
    args: argparse.Namespace,
) -> dict[str, Any]:
    spec = PROFILE_SPECS["p1_1c_768m"]
    t0 = time.perf_counter()
    failures: list[str] = []
    data_dir = work_dir / "data"

    server = IsolatedServer(
        binary=binary,
        data_dir=data_dir,
        log_path=log_path,
        profile=spec,
        host_cpus=host_cpus,
        cgroup_mode=cgroup_mode,
        has_taskset=has_taskset,
        unit_suffix="p1",
    )

    health_ms = 0.0
    upgrade_sec = 0.0
    db_verified = False
    probe_latencies: list[float] = []
    probe_errors = 0
    probe_lock = threading.Lock()
    diag_export_ok = False
    diag_export_ms = 0.0
    mem_snap: dict[str, Any] = {"peak_rss_mib": 0.0, "cgroup_memory_peak_mib": None, "oom_kill": 0}

    probe_stop = threading.Event()
    first_wave_done = threading.Event()

    def _probe_wave(origin: str) -> None:
        nonlocal probe_errors
        targets = [
            (origin + "/health", {}, {200}),
            (origin + "/api/maintenance/status", {}, {200}),
            # During upgrade GET / returns 503 (or 200 if ready & open); once the upgrade gate
            # transitions to ready before probe_stop fires, unauthenticated GET / redirects
            # cleanly to /login (307/302) because _http_get_raw disables redirect following.
            (origin + "/", {"Accept": "text/html"}, {200, 302, 307, 503}),
        ]

        def _hit(url: str, hdrs: dict[str, str], allowed: set[int]) -> None:
            nonlocal probe_errors
            try:
                st, _, ms = _http_get_raw(url, headers=hdrs, timeout=5.0)
                with probe_lock:
                    probe_latencies.append(ms)
                    if st not in allowed:
                        probe_errors += 1
            except Exception:
                with probe_lock:
                    probe_errors += 1

        wave_threads = [threading.Thread(target=_hit, args=t, daemon=True) for t in targets]
        for th in wave_threads:
            th.start()
        for th in wave_threads:
            th.join(timeout=6.0)

    def _probe_loop(origin: str) -> None:
        while not probe_stop.is_set():
            _probe_wave(origin)
            first_wave_done.set()
            probe_stop.wait(max(0.2, float(args.probe_interval_sec)))

    probe_thread: threading.Thread | None = None
    try:
        health_ms = server.start(timeout=max(30.0, args.health_limit_ms / 1000.0 * 4.0))
        if health_ms > args.health_limit_ms:
            failures.append(f"p1_health_exceeded:{health_ms}ms>{args.health_limit_ms}ms")

        probe_thread = threading.Thread(target=_probe_loop, args=(server.origin,), daemon=True)
        probe_thread.start()

        # Also exercise read-only GET /admin/api/diagnostics/export once during/immediately after startup
        # to prove read-only maintenance auth never blocks on upgrade write locks.
        basic_tok = base64.b64encode(
            f"{admin_creds['username']}:{admin_creds['password']}".encode("utf-8")
        ).decode("ascii")
        try:
            st_diag, _, diag_ms = _http_get_raw(
                server.origin + "/admin/api/diagnostics/export",
                headers={"Authorization": f"Basic {basic_tok}"},
                timeout=15.0,
            )
            diag_export_ms = round(diag_ms, 2)
            diag_export_ok = st_diag == 200
            if not diag_export_ok:
                failures.append(f"p1_diagnostics_export_status:{st_diag}")
        except Exception as exc:
            failures.append(f"p1_diagnostics_export_error:{exc}")

        upgrade_sec, _ = wait_for_three_db_upgrade(server, data_dir, timeout_sec=args.p1_timeout_sec)
        db_verified = True
        first_wave_done.wait(timeout=5.0)
        if upgrade_sec > args.p1_timeout_sec:
            failures.append(f"p1_upgrade_timeout:{upgrade_sec}s>{args.p1_timeout_sec}s")
        mem_snap = server.snapshot_memory()
    except Exception as exc:
        failures.append(f"p1_runtime_error:{exc}")
        mem_snap = server.snapshot_memory()
    finally:
        probe_stop.set()
        if probe_thread is not None:
            probe_thread.join(timeout=8.0)
        server.stop_graceful(timeout=30.0)

    probe_summary = evaluate_p1_probe_latencies(
        probe_latencies, probe_errors, p99_limit_ms=args.p1_p99_limit_ms
    )
    failures.extend(probe_summary["failures"])
    failures.extend(
        evaluate_cgroup_memory_limits(
            oom_kill=mem_snap["oom_kill"],
            peak_rss_mib=mem_snap["peak_rss_mib"],
            cgroup_memory_peak_mib=mem_snap["cgroup_memory_peak_mib"],
            memory_limit_mib=spec.memory_max_mib,
        )
    )

    log_text = log_path.read_text(encoding="utf-8", errors="replace") if log_path.is_file() else ""
    log_audit = scan_server_log(log_text)
    failures.extend(evaluate_log_audit(log_audit, profile_name=spec.name))

    elapsed_sec = round(time.perf_counter() - t0, 3)
    return {
        "passed": len(failures) == 0,
        "elapsed_sec": elapsed_sec,
        "health_ms": health_ms,
        "upgrade_elapsed_sec": upgrade_sec,
        "db_upgrade_verified": db_verified,
        "isolation": server.isolation_meta,
        "oom_kill": mem_snap["oom_kill"],
        "peak_rss_mib": mem_snap["peak_rss_mib"],
        "cgroup_memory_peak_mib": mem_snap["cgroup_memory_peak_mib"],
        "probe_count": probe_summary["count"],
        "probe_p50_ms": probe_summary["p50_ms"],
        "probe_p95_ms": probe_summary["p95_ms"],
        "probe_p99_ms": probe_summary["p99_ms"],
        "probe_max_ms": probe_summary["max_ms"],
        "probe_errors": probe_summary["errors"],
        "diagnostics_export_ok": diag_export_ok,
        "diagnostics_export_ms": diag_export_ms,
        "log_audit": log_audit,
        "failures": failures,
    }


def run_profile_p2(
    *,
    binary: Path,
    work_dir: Path,
    log_path: Path,
    admin_creds: dict[str, str],
    slots: dict[str, Any],
    host_cpus: int,
    cgroup_mode: str,
    has_taskset: bool,
    args: argparse.Namespace,
) -> dict[str, Any]:
    spec = PROFILE_SPECS["p2_8c_1g"]
    t0 = time.perf_counter()
    failures: list[str] = []
    data_dir = work_dir / "data"

    server = IsolatedServer(
        binary=binary,
        data_dir=data_dir,
        log_path=log_path,
        profile=spec,
        host_cpus=host_cpus,
        cgroup_mode=cgroup_mode,
        has_taskset=has_taskset,
        unit_suffix="p2",
    )

    health_ms = 0.0
    upgrade_sec = 0.0
    db_verified = False
    burst: dict[str, Any] = {"workers": 8, "requests": 0, "unexpected_5xx": 0, "errors": 0}
    mem_snap: dict[str, Any] = {"peak_rss_mib": 0.0, "cgroup_memory_peak_mib": None, "oom_kill": 0}

    try:
        health_ms = server.start(timeout=max(30.0, args.health_limit_ms / 1000.0 * 4.0))
        if health_ms > args.health_limit_ms:
            failures.append(f"p2_health_exceeded:{health_ms}ms>{args.health_limit_ms}ms")

        remaining = max(5.0, args.p2_timeout_sec - (time.perf_counter() - t0))
        upgrade_sec, _ = wait_for_three_db_upgrade(server, data_dir, timeout_sec=remaining)
        db_verified = True

        burst = _run_concurrent_mixed_burst(
            origin=server.origin,
            admin_creds=admin_creds,
            slots=slots,
            workers=8,
            duration_sec=args.burst_seconds,
            include_writes=False,
            include_login_burst=True,
        )
        if burst["requests"] == 0:
            failures.append("p2_burst_zero_requests")
        if burst["unexpected_5xx"] > 0:
            failures.append(f"p2_burst_http_5xx:{burst['unexpected_5xx']}")
        if burst["errors"] > 0:
            failures.append(f"p2_burst_errors:{burst['errors']}")
        mem_snap = server.snapshot_memory()
    except Exception as exc:
        failures.append(f"p2_runtime_error:{exc}")
        mem_snap = server.snapshot_memory()
    finally:
        server.stop_graceful(timeout=30.0)

    elapsed_sec = round(time.perf_counter() - t0, 3)
    if elapsed_sec > args.p2_timeout_sec:
        failures.append(f"p2_total_timeout:{elapsed_sec}s>{args.p2_timeout_sec}s")

    failures.extend(
        evaluate_cgroup_memory_limits(
            oom_kill=mem_snap["oom_kill"],
            peak_rss_mib=mem_snap["peak_rss_mib"],
            cgroup_memory_peak_mib=mem_snap["cgroup_memory_peak_mib"],
            memory_limit_mib=spec.memory_max_mib,
        )
    )
    log_text = log_path.read_text(encoding="utf-8", errors="replace") if log_path.is_file() else ""
    log_audit = scan_server_log(log_text)
    failures.extend(evaluate_log_audit(log_audit, profile_name=spec.name))

    return {
        "passed": len(failures) == 0,
        "elapsed_sec": elapsed_sec,
        "health_ms": health_ms,
        "upgrade_elapsed_sec": upgrade_sec,
        "db_upgrade_verified": db_verified,
        "isolation": server.isolation_meta,
        "oom_kill": mem_snap["oom_kill"],
        "peak_rss_mib": mem_snap["peak_rss_mib"],
        "cgroup_memory_peak_mib": mem_snap["cgroup_memory_peak_mib"],
        "concurrent_workers": burst["workers"],
        "burst_requests": burst["requests"],
        "burst_unexpected_5xx": burst["unexpected_5xx"],
        "burst_errors": burst["errors"],
        "log_audit": log_audit,
        "failures": failures,
    }


def run_profile_p3(
    *,
    binary: Path,
    work_dir: Path,
    log_path: Path,
    admin_creds: dict[str, str],
    slots: dict[str, Any],
    host_cpus: int,
    cgroup_mode: str,
    has_taskset: bool,
    args: argparse.Namespace,
) -> dict[str, Any]:
    spec = PROFILE_SPECS["p3_2c_4g"]
    t0 = time.perf_counter()
    failures: list[str] = []
    data_dir = work_dir / "data"

    server1 = IsolatedServer(
        binary=binary,
        data_dir=data_dir,
        log_path=log_path,
        profile=spec,
        host_cpus=host_cpus,
        cgroup_mode=cgroup_mode,
        has_taskset=has_taskset,
        unit_suffix="p3a",
    )

    health_ms = 0.0
    upgrade_sec = 0.0
    db_verified = False
    mixed: dict[str, Any] = {"requests": 0, "unexpected_5xx": 0, "errors": 0}
    warm_restart_health_ms = 0.0
    warm_restart_upgrading: bool | None = None
    mem_peak_rss = 0.0
    mem_peak_cg: float | None = None
    oom_kill = 0

    try:
        health_ms = server1.start(timeout=max(30.0, args.health_limit_ms / 1000.0 * 4.0))
        if health_ms > args.health_limit_ms:
            failures.append(f"p3_health_exceeded:{health_ms}ms>{args.health_limit_ms}ms")

        remaining = max(5.0, args.p3_timeout_sec - (time.perf_counter() - t0))
        upgrade_sec, _ = wait_for_three_db_upgrade(server1, data_dir, timeout_sec=remaining)
        db_verified = True

        mixed = _run_concurrent_mixed_burst(
            origin=server1.origin,
            admin_creds=admin_creds,
            slots=slots,
            workers=4,
            duration_sec=args.burst_seconds,
            include_writes=True,
            include_login_burst=False,
        )
        if mixed["requests"] == 0:
            failures.append("p3_mixed_zero_requests")
        if mixed["unexpected_5xx"] > 0:
            failures.append(f"p3_mixed_http_5xx:{mixed['unexpected_5xx']}")
        if mixed["errors"] > 0:
            failures.append(f"p3_mixed_errors:{mixed['errors']}")

        snap1 = server1.snapshot_memory()
        mem_peak_rss = max(mem_peak_rss, snap1["peak_rss_mib"])
        if snap1["cgroup_memory_peak_mib"] is not None:
            mem_peak_cg = max(mem_peak_cg or 0.0, snap1["cgroup_memory_peak_mib"])
        oom_kill += snap1["oom_kill"]
        stop_rc = server1.stop_graceful(timeout=30.0)
        if stop_rc not in (0, None, -15, 143):
            failures.append(f"p3_sigterm_exit_code:{stop_rc}")

        # Second warm restart under identical p3_2c_4g isolation: must boot <= 3000ms with upgrading==false.
        server2 = IsolatedServer(
            binary=binary,
            data_dir=data_dir,
            log_path=log_path,
            profile=spec,
            host_cpus=host_cpus,
            cgroup_mode=cgroup_mode,
            has_taskset=has_taskset,
            unit_suffix="p3b",
        )
        try:
            warm_restart_health_ms = server2.start(timeout=max(30.0, args.health_limit_ms / 1000.0 * 4.0))
            if warm_restart_health_ms > args.health_limit_ms:
                failures.append(
                    f"p3_warm_restart_health_exceeded:{warm_restart_health_ms}ms>{args.health_limit_ms}ms"
                )
            st, raw, _ = _http_get_raw(server2.origin + "/health", timeout=5.0)
            if st != 200:
                failures.append(f"p3_warm_restart_health_status:{st}")
            else:
                h_json = json.loads(raw.decode("utf-8"))
                warm_restart_upgrading = bool(h_json.get("upgrading"))
                if warm_restart_upgrading is not False or h_json.get("failed") is True:
                    failures.append(f"p3_warm_restart_not_ready:{h_json}")
            snap2 = server2.snapshot_memory()
            mem_peak_rss = max(mem_peak_rss, snap2["peak_rss_mib"])
            if snap2["cgroup_memory_peak_mib"] is not None:
                mem_peak_cg = max(mem_peak_cg or 0.0, snap2["cgroup_memory_peak_mib"])
            oom_kill += snap2["oom_kill"]
        finally:
            server2.stop_graceful(timeout=30.0)
    except Exception as exc:
        failures.append(f"p3_runtime_error:{exc}")
        snap = server1.snapshot_memory()
        mem_peak_rss = max(mem_peak_rss, snap["peak_rss_mib"])
        oom_kill += snap["oom_kill"]
        server1.stop_graceful(timeout=30.0)

    elapsed_sec = round(time.perf_counter() - t0, 3)
    if elapsed_sec > args.p3_timeout_sec:
        failures.append(f"p3_total_timeout:{elapsed_sec}s>{args.p3_timeout_sec}s")

    failures.extend(
        evaluate_cgroup_memory_limits(
            oom_kill=oom_kill,
            peak_rss_mib=mem_peak_rss,
            cgroup_memory_peak_mib=mem_peak_cg,
            memory_limit_mib=spec.memory_max_mib,
        )
    )
    log_text = log_path.read_text(encoding="utf-8", errors="replace") if log_path.is_file() else ""
    log_audit = scan_server_log(log_text)
    failures.extend(evaluate_log_audit(log_audit, profile_name=spec.name))

    return {
        "passed": len(failures) == 0,
        "elapsed_sec": elapsed_sec,
        "health_ms": health_ms,
        "upgrade_elapsed_sec": upgrade_sec,
        "db_upgrade_verified": db_verified,
        "isolation": server1.isolation_meta,
        "oom_kill": oom_kill,
        "peak_rss_mib": mem_peak_rss,
        "cgroup_memory_peak_mib": mem_peak_cg,
        "mixed_requests": mixed["requests"],
        "mixed_unexpected_5xx": mixed["unexpected_5xx"],
        "warm_restart_health_ms": warm_restart_health_ms,
        "warm_restart_upgrading": warm_restart_upgrading,
        "log_audit": log_audit,
        "failures": failures,
    }


def run_profile_p4(
    *,
    binary: Path,
    work_dir: Path,
    log_dir: Path,
    admin_creds: dict[str, str],
    slots: dict[str, Any],
    host_cpus: int,
    host_meminfo: dict[str, float],
    has_taskset: bool,
    args: argparse.Namespace,
) -> dict[str, Any]:
    spec = PROFILE_SPECS["p4_8c_highmem_vma"]
    t0 = time.perf_counter()
    failures: list[str] = []
    data_dir = work_dir / "data"
    log_4a = log_dir / "p4a_highmem.log"
    log_4b = log_dir / "p4b_low_vma.log"

    try:
        orig_max_map = read_vm_max_map_count()
    except Exception:
        orig_max_map = DEFAULT_RESTORE_MAX_MAP_COUNT

    # ---- Step 4a: Default vm.max_map_count, unbounded RAM, adaptive cache & shrink RSS drop ----
    srv_4a = IsolatedServer(
        binary=binary,
        data_dir=data_dir,
        log_path=log_4a,
        profile=spec,
        host_cpus=host_cpus,
        cgroup_mode="none",
        has_taskset=has_taskset,
        unit_suffix="p4a",
    )
    step4a: dict[str, Any] = {
        "health_ms": 0.0,
        "upgrade_elapsed_sec": 0.0,
        "original_max_map_count": orig_max_map,
        "observed_heavy_cache_mib": None,
        "highmem_tier_expected": False,
        "rss_peak_mib": 0.0,
        "rss_after_shrink_mib": 0.0,
        "rss_drop_mib": 0.0,
        "peak_vma_count": 0,
        "query_requests": 0,
        "query_unexpected_5xx": 0,
    }
    db_verified = False

    try:
        step4a["health_ms"] = srv_4a.start(timeout=max(30.0, args.health_limit_ms / 1000.0 * 4.0))
        if step4a["health_ms"] > args.health_limit_ms:
            failures.append(f"p4a_health_exceeded:{step4a['health_ms']}ms>{args.health_limit_ms}ms")

        remaining = max(5.0, args.p4_timeout_sec - (time.perf_counter() - t0))
        up_sec, _ = wait_for_three_db_upgrade(srv_4a, data_dir, timeout_sec=remaining)
        step4a["upgrade_elapsed_sec"] = up_sec
        db_verified = True

        snap_upgrade = srv_4a.snapshot_memory()
        step4a["rss_peak_mib"] = snap_upgrade["peak_rss_mib"]
        step4a["peak_vma_count"] = snap_upgrade["peak_vma_count"]

        # Let PRAGMA shrink_memory + debug.FreeOSMemory settle, then sample steady RSS.
        time.sleep(max(0.2, float(args.p4_shrink_settle_sec)))
        snap_settled = srv_4a.snapshot_memory()
        step4a["rss_after_shrink_mib"] = snap_settled["latest_rss_mib"]
        step4a["rss_drop_mib"] = round(step4a["rss_peak_mib"] - step4a["rss_after_shrink_mib"], 2)

        q_burst = _run_concurrent_mixed_burst(
            origin=srv_4a.origin,
            admin_creds=admin_creds,
            slots=slots,
            workers=8,
            duration_sec=args.burst_seconds,
            include_writes=False,
            include_login_burst=False,
        )
        step4a["query_requests"] = q_burst["requests"]
        step4a["query_unexpected_5xx"] = q_burst["unexpected_5xx"]
        if q_burst["unexpected_5xx"] > 0:
            failures.append(f"p4a_query_http_5xx:{q_burst['unexpected_5xx']}")
        if q_burst["errors"] > 0:
            failures.append(f"p4a_query_errors:{q_burst['errors']}")
    except Exception as exc:
        failures.append(f"p4a_runtime_error:{exc}")
    finally:
        srv_4a.stop_graceful(timeout=30.0)

    log_4a_text = log_4a.read_text(encoding="utf-8", errors="replace") if log_4a.is_file() else ""
    audit_4a = scan_server_log(log_4a_text)
    failures.extend(evaluate_log_audit(audit_4a, profile_name="p4a"))
    if audit_4a["adaptive_cache_events"]:
        step4a["observed_heavy_cache_mib"] = max(ev["cache_mib"] for ev in audit_4a["adaptive_cache_events"])

    highmem_expected, cache_failures = evaluate_adaptive_cache_tier(
        host_mem_total_mib=host_meminfo["mem_total_mib"],
        host_mem_available_mib=host_meminfo["mem_available_mib"],
        original_max_map_count=orig_max_map,
        observed_cache_mib=step4a["observed_heavy_cache_mib"],
        highmem_threshold_mib=args.p4_highmem_threshold_mib,
        expected_highmem_cache_mib=args.p4_expected_highmem_cache_mib,
    )
    step4a["highmem_tier_expected"] = highmem_expected
    failures.extend(cache_failures)

    # ---- Step 4b: Temporary vm.max_map_count=16384 concurrent pool R/W stress ----
    step4b: dict[str, Any] = {
        "original_max_map_count": orig_max_map,
        "target_max_map_count": int(args.p4_low_vma_value),
        "vma_sysctl_applied": False,
        "restored_max_map_count": orig_max_map,
        "health_ms": 0.0,
        "observed_heavy_cache_mib": None,
        "pool_requests": 0,
        "pool_unexpected_5xx": 0,
    }
    srv_4b = IsolatedServer(
        binary=binary,
        data_dir=data_dir,
        log_path=log_4b,
        profile=spec,
        host_cpus=host_cpus,
        cgroup_mode="none",
        has_taskset=has_taskset,
        unit_suffix="p4b",
    )
    if getattr(args, "no_sysctl", False):
        try:
            step4b["health_ms"] = srv_4b.start(timeout=max(30.0, args.health_limit_ms / 1000.0 * 4.0))
            if step4b["health_ms"] > args.health_limit_ms:
                failures.append(f"p4b_health_exceeded:{step4b['health_ms']}ms>{args.health_limit_ms}ms")
            pool_burst = _run_concurrent_mixed_burst(
                origin=srv_4b.origin,
                admin_creds=admin_creds,
                slots=slots,
                workers=8,
                duration_sec=args.burst_seconds,
                include_writes=True,
                include_login_burst=False,
            )
            step4b["pool_requests"] = pool_burst["requests"]
            step4b["pool_unexpected_5xx"] = pool_burst["unexpected_5xx"]
            if pool_burst["requests"] == 0:
                failures.append("p4b_pool_zero_requests")
            if pool_burst["unexpected_5xx"] > 0:
                failures.append(f"p4b_pool_http_5xx:{pool_burst['unexpected_5xx']}")
            if pool_burst["errors"] > 0:
                failures.append(f"p4b_pool_errors:{pool_burst['errors']}")
        except Exception as exc:
            failures.append(f"p4b_runtime_error:{exc}")
        finally:
            srv_4b.stop_graceful(timeout=30.0)
    else:
        try:
            with temporary_vm_max_map_count(
                int(args.p4_low_vma_value),
                require_sysctl=bool(args.require_sysctl),
            ) as vma_state:
                step4b["original_max_map_count"] = vma_state["original_max_map_count"]
                step4b["vma_sysctl_applied"] = vma_state["applied"]
                try:
                    step4b["health_ms"] = srv_4b.start(timeout=max(30.0, args.health_limit_ms / 1000.0 * 4.0))
                    if step4b["health_ms"] > args.health_limit_ms:
                        failures.append(f"p4b_health_exceeded:{step4b['health_ms']}ms>{args.health_limit_ms}ms")
                    pool_burst = _run_concurrent_mixed_burst(
                        origin=srv_4b.origin,
                        admin_creds=admin_creds,
                        slots=slots,
                        workers=8,
                        duration_sec=args.burst_seconds,
                        include_writes=True,
                        include_login_burst=False,
                    )
                    step4b["pool_requests"] = pool_burst["requests"]
                    step4b["pool_unexpected_5xx"] = pool_burst["unexpected_5xx"]
                    if pool_burst["requests"] == 0:
                        failures.append("p4b_pool_zero_requests")
                    if pool_burst["unexpected_5xx"] > 0:
                        failures.append(f"p4b_pool_http_5xx:{pool_burst['unexpected_5xx']}")
                    if pool_burst["errors"] > 0:
                        failures.append(f"p4b_pool_errors:{pool_burst['errors']}")
                finally:
                    srv_4b.stop_graceful(timeout=30.0)
            step4b["restored_max_map_count"] = vma_state["restored_max_map_count"]
            if vma_state.get("restore_error"):
                failures.append(f"p4b_sysctl_restore_failed:{vma_state['restore_error']}")
        except Exception as exc:
            failures.append(f"p4b_runtime_error:{exc}")

    log_4b_text = log_4b.read_text(encoding="utf-8", errors="replace") if log_4b.is_file() else ""
    audit_4b = scan_server_log(log_4b_text)
    failures.extend(evaluate_log_audit(audit_4b, profile_name="p4b"))
    if audit_4b["adaptive_cache_events"]:
        step4b["observed_heavy_cache_mib"] = max(ev["cache_mib"] for ev in audit_4b["adaptive_cache_events"])

    elapsed_sec = round(time.perf_counter() - t0, 3)
    if elapsed_sec > args.p4_timeout_sec:
        failures.append(f"p4_total_timeout:{elapsed_sec}s>{args.p4_timeout_sec}s")

    combined_log_audit = {
        "error_count": audit_4a["error_count"] + audit_4b["error_count"],
        "sqlite_busy_count": audit_4a["sqlite_busy_count"] + audit_4b["sqlite_busy_count"],
        "sqlite_nomem_count": audit_4a["sqlite_nomem_count"] + audit_4b["sqlite_nomem_count"],
        "panic_count": audit_4a["panic_count"] + audit_4b["panic_count"],
        "adaptive_cache_events": audit_4a["adaptive_cache_events"] + audit_4b["adaptive_cache_events"],
    }

    return {
        "passed": len(failures) == 0,
        "elapsed_sec": elapsed_sec,
        "health_ms": step4a["health_ms"],
        "db_upgrade_verified": db_verified,
        "isolation": srv_4a.isolation_meta,
        "oom_kill": 0,
        "peak_rss_mib": step4a["rss_peak_mib"],
        "cgroup_memory_peak_mib": None,
        "rss_peak_mib": step4a["rss_peak_mib"],
        "rss_after_shrink_mib": step4a["rss_after_shrink_mib"],
        "rss_drop_mib": step4a["rss_drop_mib"],
        "step4a": step4a,
        "step4b": step4b,
        "log_audit": combined_log_audit,
        "failures": failures,
    }


# ---------------------------------------------------------------------------
# Report rendering & CLI orchestration
# ---------------------------------------------------------------------------


def render_markdown_report(report: dict[str, Any]) -> str:
    lines = [
        "# MangaAlpha Resource Matrix Verification Report",
        "",
        f"- **Overall Status**: `{'PASS' if report['passed'] else 'FAIL'}`",
        f"- **Scale**: `{report['scale']}` · **Seed**: `{report['seed']}`",
        f"- **Host**: `{report['host_cpus']} CPUs`, `{report['host_mem_total_mib']} MiB RAM`",
        f"- **Master Seed Elapsed**: `{report['seed_elapsed_sec']}s` · **Total Elapsed**: `{report['total_elapsed_sec']}s`",
        "",
        "| Profile | Status | Elapsed (s) | Health (ms) | Peak RSS (MiB) | Cgroup Peak (MiB) | P99 Probe (ms) | OOM Kills | Isolation |",
        "| --- | --- | ---: | ---: | ---: | ---: | ---: | ---: | --- |",
    ]
    for pname in PROFILE_ORDER:
        p = report["profiles"].get(pname)
        if not isinstance(p, dict):
            continue
        cg_pk = f"{p['cgroup_memory_peak_mib']}" if p.get("cgroup_memory_peak_mib") is not None else "-"
        p99 = f"{p['probe_p99_ms']}" if "probe_p99_ms" in p else "-"
        iso = (p.get("isolation") or {}).get("isolation_mode", "-")
        lines.append(
            f"| `{pname}` | `{'PASS' if p.get('passed') else 'FAIL'}` | "
            f"{p.get('elapsed_sec', 0)} | {p.get('health_ms', 0)} | "
            f"{p.get('peak_rss_mib', 0)} | {cg_pk} | {p99} | {p.get('oom_kill', 0)} | `{iso}` |"
        )
    if report.get("failures"):
        lines += ["", "## Failures", ""]
        for f in report["failures"]:
            lines.append(f"- `{f}`")
    return "\n".join(lines) + "\n"


def parse_selected_profiles(raw: str) -> list[str]:
    clean = (raw or "all").strip().lower()
    if clean in ("", "all"):
        return list(PROFILE_ORDER)
    selected: list[str] = []
    for tok in clean.split(","):
        name = tok.strip()
        if not name:
            continue
        if name not in PROFILE_SPECS:
            raise ValueError(
                f"unknown profile {name!r} (valid: {', '.join(PROFILE_ORDER)}, or 'all')"
            )
        if name not in selected:
            selected.append(name)
    if not selected:
        raise ValueError("at least one profile must be selected")
    return selected


def parse_args(argv: list[str] | None = None) -> argparse.Namespace:
    p = argparse.ArgumentParser(description=__doc__)
    p.add_argument("--mangaalpha-bin", type=Path, required=True, help="Path to mangaalpha binary")
    p.add_argument("--perfseed-bin", type=Path, required=True, help="Path to perfseed binary")
    p.add_argument("--scale", choices=("smoke", "medium", "c1"), default="c1")
    p.add_argument("--seed", type=int, default=20261203)
    p.add_argument("--profiles", default="all", help="Comma-separated profiles or 'all'")
    p.add_argument("--extmeta-rows", type=int, default=None, help="Optional override for perfseed --extmeta-rows")
    p.add_argument("--bgm-subjects", type=int, default=None, help="Optional override for --legacy-bgm-subjects")
    p.add_argument("--bgm-relations", type=int, default=None, help="Optional override for --legacy-bgm-relations")
    p.add_argument("--work-dir", type=Path, default=None, help="Parent working directory for seed-master & clones")
    p.add_argument("--out-dir", type=Path, required=True, help="Output directory for resource-matrix.json & logs")
    p.add_argument("--require-cgroup", action="store_true", default=False, help="Fail hard if systemd-run cgroup v2 is unavailable")
    p.add_argument("--no-cgroup", action="store_true", default=False, help="Skip systemd-run cgroup v2 probing and use taskset + GOMAXPROCS only")
    p.add_argument("--require-sysctl", action="store_true", default=False, help="Fail hard if sysctl vm.max_map_count cannot be modified")
    p.add_argument("--no-sysctl", action="store_true", default=False, help="Skip modifying vm.max_map_count in Step 4b (local non-root smoke mode)")
    p.add_argument("--probe-interval-sec", type=float, default=2.0)
    p.add_argument("--burst-seconds", type=float, default=5.0)
    p.add_argument("--p4-shrink-settle-sec", type=float, default=2.0)
    p.add_argument("--health-limit-ms", type=float, default=3000.0)
    p.add_argument("--p1-p99-limit-ms", type=float, default=500.0)
    p.add_argument("--p1-timeout-sec", type=float, default=480.0)
    p.add_argument("--p2-timeout-sec", type=float, default=300.0)
    p.add_argument("--p3-timeout-sec", type=float, default=300.0)
    p.add_argument("--p4-timeout-sec", type=float, default=300.0)
    p.add_argument("--p4-highmem-threshold-mib", type=int, default=16384)
    p.add_argument("--p4-expected-highmem-cache-mib", type=int, default=512)
    p.add_argument("--p4-low-vma-value", type=int, default=16384)
    return p.parse_args(argv)


def run_matrix(args: argparse.Namespace) -> dict[str, Any]:
    total_t0 = time.perf_counter()
    selected = parse_selected_profiles(args.profiles)

    out_dir = args.out_dir.resolve()
    log_dir = out_dir / "logs"
    log_dir.mkdir(parents=True, exist_ok=True)

    host_cpus = os.cpu_count() or 1
    host_meminfo = read_host_meminfo()
    has_taskset = shutil.which("taskset") is not None
    cgroup_mode = "none" if getattr(args, "no_cgroup", False) else detect_cgroup_mode()
    if cgroup_mode == "none" and args.require_cgroup:
        raise RuntimeError("--require-cgroup set, but systemd-run cgroup v2 scope is unavailable on this host")
    if cgroup_mode == "none":
        print(
            "[WARN] systemd-run --scope cgroup v2 unavailable; running profiles with taskset + GOMAXPROCS only.",
            file=sys.stderr,
            flush=True,
        )

    work_parent = args.work_dir.resolve() if args.work_dir is not None else Path(tempfile.gettempdir())
    work_parent.mkdir(parents=True, exist_ok=True)
    run_tmp = Path(tempfile.mkdtemp(prefix="ma-resource-matrix-", dir=str(work_parent)))
    seed_master = run_tmp / "seed-master"
    profile_work = run_tmp / "profile-work"

    profiles_report: dict[str, Any] = {}
    overall_failures: list[str] = []
    seed_elapsed_sec = 0.0

    try:
        # 1. Seed one master legacy fixture with S1-S5 sentinels + v5 Bangumi + 100001-row v1 Extmeta.
        seed_t0 = time.perf_counter()
        seed_cmd = [
            str(args.perfseed_bin.resolve()),
            "--scale",
            args.scale,
            "--seed",
            str(args.seed),
            "--out-dir",
            str(seed_master),
            "--with-legacy-aux-dbs",
            "--legacy-upgrade-pending",
        ]
        if args.extmeta_rows is not None:
            seed_cmd.extend(["--extmeta-rows", str(args.extmeta_rows)])
        if args.bgm_subjects is not None:
            seed_cmd.extend(["--legacy-bgm-subjects", str(args.bgm_subjects)])
        if args.bgm_relations is not None:
            seed_cmd.extend(["--legacy-bgm-relations", str(args.bgm_relations)])

        seed_res = subprocess.run(
            seed_cmd,
            stdin=subprocess.DEVNULL,
            capture_output=True,
            text=True,
            env=clean_process_env(),
        )
        seed_elapsed_sec = round(time.perf_counter() - seed_t0, 3)
        if seed_res.returncode != 0:
            raise RuntimeError(f"perfseed failed (rc={seed_res.returncode}): {seed_res.stderr[-1200:]}")

        manifest = json.loads((seed_master / "slots.json").read_text(encoding="utf-8"))
        slots = manifest["slots"]
        admin_creds = manifest["credentials"]["admin"]

        # 2. Execute each selected profile on a fresh copy-on-write clone, cleaning up immediately.
        for pname in selected:
            try:
                clone_fixture_dir(seed_master, profile_work)
                if pname == "p1_1c_768m":
                    res = run_profile_p1(
                        binary=args.mangaalpha_bin,
                        work_dir=profile_work,
                        log_path=log_dir / "p1_1c_768m.log",
                        admin_creds=admin_creds,
                        host_cpus=host_cpus,
                        cgroup_mode=cgroup_mode,
                        has_taskset=has_taskset,
                        args=args,
                    )
                elif pname == "p2_8c_1g":
                    res = run_profile_p2(
                        binary=args.mangaalpha_bin,
                        work_dir=profile_work,
                        log_path=log_dir / "p2_8c_1g.log",
                        admin_creds=admin_creds,
                        slots=slots,
                        host_cpus=host_cpus,
                        cgroup_mode=cgroup_mode,
                        has_taskset=has_taskset,
                        args=args,
                    )
                elif pname == "p3_2c_4g":
                    res = run_profile_p3(
                        binary=args.mangaalpha_bin,
                        work_dir=profile_work,
                        log_path=log_dir / "p3_2c_4g.log",
                        admin_creds=admin_creds,
                        slots=slots,
                        host_cpus=host_cpus,
                        cgroup_mode=cgroup_mode,
                        has_taskset=has_taskset,
                        args=args,
                    )
                elif pname == "p4_8c_highmem_vma":
                    res = run_profile_p4(
                        binary=args.mangaalpha_bin,
                        work_dir=profile_work,
                        log_dir=log_dir,
                        admin_creds=admin_creds,
                        slots=slots,
                        host_cpus=host_cpus,
                        host_meminfo=host_meminfo,
                        has_taskset=has_taskset,
                        args=args,
                    )
                else:
                    raise ValueError(f"unexpected profile: {pname}")
                profiles_report[pname] = res
                if not res.get("passed"):
                    overall_failures.extend(res.get("failures") or [f"{pname}_failed"])
            finally:
                if profile_work.exists():
                    shutil.rmtree(profile_work, ignore_errors=True)
    finally:
        if run_tmp.exists():
            shutil.rmtree(run_tmp, ignore_errors=True)

    total_elapsed_sec = round(time.perf_counter() - total_t0, 3)
    report = {
        "generated_at": datetime.now(timezone.utc).isoformat(),
        "passed": len(overall_failures) == 0 and all(
            bool(profiles_report.get(p, {}).get("passed")) for p in selected
        ),
        "scale": args.scale,
        "seed": args.seed,
        "host_mem_total_mib": host_meminfo["mem_total_mib"],
        "host_mem_available_mib": host_meminfo["mem_available_mib"],
        "host_cpus": host_cpus,
        "cgroup_mode": cgroup_mode,
        "seed_elapsed_sec": seed_elapsed_sec,
        "profiles": profiles_report,
        "total_elapsed_sec": total_elapsed_sec,
        "failures": overall_failures,
    }
    (out_dir / "resource-matrix.json").write_text(
        json.dumps(report, ensure_ascii=False, indent=2) + "\n", encoding="utf-8"
    )
    (out_dir / "resource-matrix.md").write_text(render_markdown_report(report), encoding="utf-8")
    return report


def main(argv: list[str] | None = None) -> int:
    args = parse_args(argv)
    report = run_matrix(args)
    status = "PASS" if report["passed"] else "FAIL"
    print(
        f"[{status}] resource-matrix scale={report['scale']} "
        f"profiles={','.join(report['profiles'].keys())} "
        f"total={report['total_elapsed_sec']}s failures={report['failures']}"
    )
    return 0 if report["passed"] else 1


if __name__ == "__main__":
    raise SystemExit(main())
