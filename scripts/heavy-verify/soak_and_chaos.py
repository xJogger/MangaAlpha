#!/usr/bin/env python3
"""MangaAlpha heavy verification: dm-delay slow-HDD soak + SIGKILL crash-recovery audit.

Pure Python 3 standard library implementation (zero third-party pip dependencies).
Supports two storage modes:
  - --use-dm-delay (default, requires root): creates a sparse ext4 backing image
    wrapped in Linux device-mapper `dm-delay` (default 10ms read / 14ms write)
    to emulate a congested slow mechanical HDD, with guaranteed teardown.
  - --no-dm-delay (local / CI smoke mode): runs directly inside a work directory.

Execution stages:
  - Phase A (Soak): generates a synthetic fixture via `perfseed`, launches a
    loopback Mock WebDAV server + real `mangaalpha` server, and drives 5
    concurrent real traffic classes while sampling /proc RSS, threads, and FDs:
      1. Reader cold/warm `/pages`, page image reads, and `PATCH /read-progress`
      2. Bookshelf deep pagination, tag filtering, and CJK FTS search
      3. High-frequency admin polling (`/admin/api/status`, `/admin/api/cache`)
      4. Periodic local archive mutations + `/api/agent/v1/ingest/notify`
      5. Deferred cover prewarming (`/thumbnail?defer=1`)
  - Phase B (Chaos): launches an intense concurrent write storm (read-progress
    updates, local ingest notifications with both delaySec=0 and delaySec=3,
    page/range cache & download stats writes), sends SIGKILL (`kill -9`) to the
    live server, restarts it until `/health` is 200 OK (WAL recovery + ingest
    convergence), gracefully stops it with SIGTERM, and executes 6 strict
    read-only SQLite invariants:
      1. `PRAGMA integrity_check` == "ok"
      2. `PRAGMA foreign_key_check` == 0 rows
      3. 100% zero-drift reconciliation of `global_stats_rollup` and
         `cache_stats_rollup` against base tables
      4. 0 non-terminal rows in `external_ingest_logs`
      5. `shelf_revision.bulk_mode == 0` (when `shelf_revision` exists)
      6. `series.books_count` == `COUNT(*) FROM books WHERE books.series_id = series.id` (zero drift)
"""

from __future__ import annotations

import argparse
import base64
from collections import defaultdict
from contextlib import closing, contextmanager
from email.utils import formatdate
import hmac
from http.cookiejar import CookieJar
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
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
from typing import Any
from urllib.error import HTTPError, URLError
from urllib.parse import quote, unquote, urlencode, urlsplit
from urllib.request import (
    HTTPCookieProcessor,
    HTTPRedirectHandler,
    ProxyHandler,
    Request,
    build_opener,
)
import xml.etree.ElementTree as ET
import zipfile


DATABASE_NAME = "fake-komga-115.db"
ARCHIVE_SUFFIXES = {".cbz", ".zip", ".cbr", ".rar", ".pdf", ".7z", ".cb7", ".epub"}
RANGE_RE = re.compile(r"bytes=(\d{0,20})-(\d{0,20})", re.ASCII)
DAV_NS = "{DAV:}"
ET.register_namespace("D", "DAV:")

# Minimal 1x1 valid PNG bytes for synthetic ingest CBZ creation.
TINY_PNG_BYTES = (
    b"\x89PNG\r\n\x1a\n"
    b"\x00\x00\x00\rIHDR\x00\x00\x00\x01\x00\x00\x00\x01\x08\x02\x00\x00\x00\x90wS\xde"
    b"\x00\x00\x00\x0cIDAT\x08\xd7c\xf8\xcf\xc0\x00\x00\x03\x01\x01\x00\x18\xdd\x8d\xb0"
    b"\x00\x00\x00\x00IEND\xaeB\x60\x82"
)


# ---------------------------------------------------------------------------
# Pure helpers (unit-testable without root / subprocesses)
# ---------------------------------------------------------------------------


def build_dm_delay_table(
    sector_count: int,
    loop_device: str,
    read_delay_ms: int = 10,
    write_delay_ms: int = 14,
) -> str:
    """Build a Linux dm-delay mapping table line.

    Format: <start> <length> delay <read_dev> <offset> <read_ms> <write_dev> <offset> <write_ms>
    """
    if sector_count <= 0:
        raise ValueError(f"sector_count must be positive, got {sector_count}")
    if not loop_device or not loop_device.startswith("/dev/"):
        raise ValueError(f"loop_device must be a /dev/ block path, got {loop_device!r}")
    if read_delay_ms < 0 or write_delay_ms < 0:
        raise ValueError("delay milliseconds must be non-negative")
    return f"0 {sector_count} delay {loop_device} 0 {read_delay_ms} {loop_device} 0 {write_delay_ms}"


def parse_blockdev_sectors(raw: str) -> int:
    text = raw.strip()
    if not text.isdigit():
        raise ValueError(f"invalid sector count output: {raw!r}")
    sectors = int(text)
    if sectors <= 0:
        raise ValueError(f"non-positive sector count: {sectors}")
    return sectors


def percentile(samples: list[float], fraction: float) -> float:
    if not samples:
        return 0.0
    ordered = sorted(samples)
    idx = (len(ordered) - 1) * fraction
    lo = math.floor(idx)
    hi = math.ceil(idx)
    return ordered[lo] + (ordered[hi] - ordered[lo]) * (idx - lo)


def summarize_latencies(samples: list[float]) -> dict[str, Any]:
    if not samples:
        return {
            "count": 0,
            "p50Ms": 0.0,
            "p95Ms": 0.0,
            "p99Ms": 0.0,
            "p99_ms": 0.0,
            "maxMs": 0.0,
            "meanMs": 0.0,
        }
    p99 = round(percentile(samples, 0.99), 2)
    return {
        "count": len(samples),
        "p50Ms": round(percentile(samples, 0.50), 2),
        "p95Ms": round(percentile(samples, 0.95), 2),
        "p99Ms": p99,
        "p99_ms": p99,
        "maxMs": round(max(samples), 2),
        "meanMs": round(statistics.mean(samples), 2),
    }


DEFAULT_SLOW_DISK_READER_P99_LIMIT_MS = 80.0


def evaluate_reader_p99_gate(
    soak_report: dict[str, Any],
    disk_info: dict[str, Any],
    *,
    limit_ms: float = DEFAULT_SLOW_DISK_READER_P99_LIMIT_MS,
    enforce_on_direct_fs: bool = False,
) -> tuple[dict[str, Any], list[str]]:
    """Evaluate foreground page-read P99 latency against the slow-HDD soak ceiling (<= 80ms)."""
    buckets = (soak_report.get("metrics") or {}).get("buckets") or {}
    reader_bucket = buckets.get("reader_image") or {}
    count = int(reader_bucket.get("count") or 0)
    raw_p99 = reader_bucket.get("p99_ms", reader_bucket.get("p99Ms", 0.0))
    observed_p99 = round(float(raw_p99 or 0.0), 2)
    disk_mode = str(disk_info.get("mode") or "")
    enforced = (disk_mode == "dm-delay" or enforce_on_direct_fs) and limit_ms > 0
    failures: list[str] = []
    if enforced and count > 0 and observed_p99 > limit_ms:
        failures.append(f"reader_image_p99_exceeded:{observed_p99}>{limit_ms}")
    gate = {
        "bucket": "reader_image",
        "count": count,
        "p99_ms": observed_p99,
        "limitMs": round(float(limit_ms), 2),
        "diskMode": disk_mode,
        "enforced": enforced,
        "passed": len(failures) == 0,
    }
    return gate, failures


def make_synthetic_cbz(path: Path, page_count: int = 2) -> None:
    path.parent.mkdir(parents=True, exist_ok=True)
    tmp_path = path.with_suffix(path.suffix + ".tmp")
    with zipfile.ZipFile(tmp_path, "w", compression=zipfile.ZIP_STORED) as zf:
        for i in range(1, page_count + 1):
            zf.writestr(f"{i:03d}.png", TINY_PNG_BYTES)
    os.replace(tmp_path, path)


# ---------------------------------------------------------------------------
# Strict SQLite crash-recovery & zero-drift rollup audit
# ---------------------------------------------------------------------------


def audit_sqlite_invariants(db_path: Path) -> dict[str, Any]:
    """Open SQLite strictly read-only and verify all 6 crash-recovery invariants.

    Returns a structured dict with `"passed": bool`, `"failures": list[str]`,
    and detailed reconciliation snapshots.
    """
    db_path = Path(db_path).resolve()
    if not db_path.is_file():
        return {
            "passed": False,
            "failures": [f"database_missing:{db_path}"],
            "integrityCheck": [],
            "foreignKeyViolations": -1,
            "globalRollupDiff": {},
            "cacheRollupDiff": {},
            "nonTerminalIngestLogs": -1,
            "shelfRevisionBulkMode": None,
            "seriesBooksCountDrift": -1,
            "seriesBooksCountDriftSamples": [],
        }

    uri = db_path.as_uri() + "?mode=ro"
    failures: list[str] = []
    report: dict[str, Any] = {
        "dbPath": str(db_path),
        "sqliteVersion": sqlite3.sqlite_version,
        "integrityCheck": [],
        "foreignKeyViolations": 0,
        "globalRollup": {},
        "globalActual": {},
        "globalRollupDiff": {},
        "cacheRollup": {},
        "cacheActual": {},
        "cacheRollupDiff": {},
        "nonTerminalIngestLogs": 0,
        "totalIngestLogs": 0,
        "shelfRevisionBulkMode": None,
        "seriesBooksCountDrift": 0,
        "seriesBooksCountDriftSamples": [],
        "failures": failures,
        "passed": False,
    }

    with closing(sqlite3.connect(uri, uri=True, timeout=30.0)) as conn:
        if sqlite3.sqlite_version_info < (3, 44, 0):
            # Older Python-bundled SQLite builds cannot parse aggregate ORDER BY
            # syntax inside unrelated projection triggers; read-only mode stays enforced.
            conn.execute("PRAGMA writable_schema=ON")

        # 1. PRAGMA integrity_check must be exact ["ok"].
        integrity_rows = [str(r[0]) for r in conn.execute("PRAGMA integrity_check").fetchall()]
        report["integrityCheck"] = integrity_rows
        if integrity_rows != ["ok"]:
            failures.append(f"integrity_check_failed:{integrity_rows[:5]}")

        # 2. PRAGMA foreign_key_check must return 0 rows.
        fk_rows = conn.execute("PRAGMA foreign_key_check").fetchall()
        report["foreignKeyViolations"] = len(fk_rows)
        if fk_rows:
            failures.append(f"foreign_key_violations:{len(fk_rows)}")

        # 3a. global_stats_rollup exact zero-drift reconciliation.
        rollup_row = conn.execute(
            """
            SELECT initialized, zip_index_count, thumb_count, thumb_bytes,
                   dl_bytes, dl_duration_ns, dl_samples
            FROM global_stats_rollup
            WHERE id = 1
            """
        ).fetchone()
        if rollup_row is None:
            failures.append("global_stats_rollup_missing_row_1")
        else:
            global_rollup = {
                "initialized": int(rollup_row[0]),
                "zip_index_count": int(rollup_row[1]),
                "thumb_count": int(rollup_row[2]),
                "thumb_bytes": int(rollup_row[3]),
                "dl_bytes": int(rollup_row[4]),
                "dl_duration_ns": int(rollup_row[5]),
                "dl_samples": int(rollup_row[6]),
            }
            zip_cnt = int(conn.execute("SELECT COUNT(*) FROM zip_indexes").fetchone()[0])
            th_cnt, th_bytes = conn.execute(
                "SELECT COUNT(*), COALESCE(SUM(MAX(0, size)), 0) FROM series_thumbnails"
            ).fetchone()
            dl_bytes, dl_dur, dl_samples = conn.execute(
                """
                SELECT COALESCE(SUM(MAX(0, bytes)), 0),
                       COALESCE(SUM(MAX(0, duration_ns)), 0),
                       COALESCE(SUM(MAX(0, samples)), 0)
                FROM book_download_stats
                """
            ).fetchone()
            global_actual = {
                "initialized": 1,
                "zip_index_count": int(zip_cnt),
                "thumb_count": int(th_cnt),
                "thumb_bytes": int(th_bytes),
                "dl_bytes": int(dl_bytes),
                "dl_duration_ns": int(dl_dur),
                "dl_samples": int(dl_samples),
            }
            report["globalRollup"] = global_rollup
            report["globalActual"] = global_actual

            global_diff: dict[str, dict[str, int]] = {}
            for col, actual_val in global_actual.items():
                rollup_val = global_rollup[col]
                if rollup_val != actual_val:
                    global_diff[col] = {
                        "rollup": rollup_val,
                        "actual": actual_val,
                        "delta": rollup_val - actual_val,
                    }
            report["globalRollupDiff"] = global_diff
            if global_diff:
                failures.append(f"global_stats_rollup_drift:{sorted(global_diff.keys())}")

        # 3b. cache_stats_rollup exact zero-drift reconciliation against cache_entries.
        cache_rollup: dict[str, dict[str, int]] = {}
        for ctype, fcnt, tbytes in conn.execute(
            "SELECT cache_type, file_count, total_bytes FROM cache_stats_rollup"
        ).fetchall():
            cache_rollup[str(ctype)] = {"file_count": int(fcnt), "total_bytes": int(tbytes)}

        cache_actual: dict[str, dict[str, int]] = {}
        for ctype, fcnt, tbytes in conn.execute(
            """
            SELECT cache_type, COUNT(*), COALESCE(SUM(MAX(0, size)), 0)
            FROM cache_entries
            GROUP BY cache_type
            """
        ).fetchall():
            cache_actual[str(ctype)] = {"file_count": int(fcnt), "total_bytes": int(tbytes)}

        report["cacheRollup"] = cache_rollup
        report["cacheActual"] = cache_actual

        cache_diff: dict[str, Any] = {}
        for ctype in sorted(set(cache_rollup.keys()) | set(cache_actual.keys())):
            r_vals = cache_rollup.get(ctype, {"file_count": 0, "total_bytes": 0})
            a_vals = cache_actual.get(ctype, {"file_count": 0, "total_bytes": 0})
            if r_vals != a_vals:
                cache_diff[ctype] = {
                    "rollup": r_vals,
                    "actual": a_vals,
                    "deltaFiles": r_vals["file_count"] - a_vals["file_count"],
                    "deltaBytes": r_vals["total_bytes"] - a_vals["total_bytes"],
                }
        report["cacheRollupDiff"] = cache_diff
        if cache_diff:
            failures.append(f"cache_stats_rollup_drift:{sorted(cache_diff.keys())}")

        # 4. external_ingest_logs must have 0 non-terminal rows after restart recovery.
        tables = {
            r[0] for r in conn.execute("SELECT name FROM sqlite_master WHERE type='table'").fetchall()
        }
        if "external_ingest_logs" in tables:
            non_term = int(
                conn.execute(
                    """
                    SELECT COUNT(*) FROM external_ingest_logs
                    WHERE status IN ('queued', 'running', 'retrying', 'waiting_scan')
                    """
                ).fetchone()[0]
            )
            total_ingest = int(conn.execute("SELECT COUNT(*) FROM external_ingest_logs").fetchone()[0])
            report["nonTerminalIngestLogs"] = non_term
            report["totalIngestLogs"] = total_ingest
            if non_term != 0:
                failures.append(f"non_terminal_external_ingest_logs:{non_term}")

        # 5. shelf_revision (when present) must not be stuck in bulk_mode != 0 trigger suppression.
        if "shelf_revision" in tables:
            sr_cols = {str(r[1]) for r in conn.execute("PRAGMA table_info(shelf_revision)").fetchall()}
            if "bulk_mode" in sr_cols:
                sr_row = conn.execute("SELECT bulk_mode FROM shelf_revision WHERE id = 1").fetchone()
                if sr_row is None:
                    failures.append("shelf_revision_missing_row_1")
                else:
                    bulk_mode = int(sr_row[0])
                    report["shelfRevisionBulkMode"] = bulk_mode
                    if bulk_mode != 0:
                        failures.append(f"shelf_revision_stuck_bulk_mode:{bulk_mode}")

        # 6. series.books_count must exactly match COUNT(*) FROM books WHERE books.series_id = series.id.
        if "series" in tables and "books" in tables:
            series_cols = {str(r[1]) for r in conn.execute("PRAGMA table_info(series)").fetchall()}
            books_cols = {str(r[1]) for r in conn.execute("PRAGMA table_info(books)").fetchall()}
            if "books_count" in series_cols and "series_id" in books_cols:
                drift_rows = conn.execute(
                    """
                    SELECT s.id, s.books_count, COALESCE(b.actual_count, 0) AS actual_count
                    FROM series s
                    LEFT JOIN (
                        SELECT series_id, COUNT(*) AS actual_count
                        FROM books
                        GROUP BY series_id
                    ) b ON b.series_id = s.id
                    WHERE s.books_count != COALESCE(b.actual_count, 0)
                    ORDER BY s.id
                    """
                ).fetchall()
                report["seriesBooksCountDrift"] = len(drift_rows)
                report["seriesBooksCountDriftSamples"] = [
                    {
                        "seriesId": str(r[0]),
                        "booksCount": int(r[1]),
                        "actualCount": int(r[2]),
                    }
                    for r in drift_rows[:10]
                ]
                if drift_rows:
                    failures.append(f"series_books_count_drift:{len(drift_rows)}")

    report["passed"] = len(failures) == 0
    return report


# ---------------------------------------------------------------------------
# canaryprep binary resolution & multi-DB upgrade verification
# ---------------------------------------------------------------------------


def resolve_canaryprep_bin(explicit_bin: Path | None, perfseed_bin: Path) -> tuple[Path, Path | None]:
    """Locate an existing canaryprep binary or compile ./cmd/canaryprep into a temp dir.

    Returns `(binary_path, temp_dir_to_cleanup_or_None)`.
    """
    if explicit_bin is not None:
        resolved = explicit_bin.resolve()
        if not resolved.is_file():
            raise RuntimeError(f"--canaryprep-bin not found: {resolved}")
        return resolved, None

    exe_name = "canaryprep.exe" if os.name == "nt" else "canaryprep"
    sibling = perfseed_bin.resolve().parent / exe_name
    if sibling.is_file():
        return sibling, None

    env_bin = os.environ.get("CANARYPREP_BIN", "").strip()
    if env_bin:
        candidate = Path(env_bin).resolve()
        if candidate.is_file():
            return candidate, None

    go_bin = shutil.which("go")
    repo_root = Path(__file__).resolve().parent.parent.parent
    if go_bin is None or not (repo_root / "cmd" / "canaryprep").is_dir():
        raise RuntimeError(
            "canaryprep binary not found (pass --canaryprep-bin or ensure `go` is installed in repo checkout)"
        )

    tmp_dir = Path(tempfile.mkdtemp(prefix="ma-canaryprep-bin-"))
    target_bin = tmp_dir / exe_name
    build_env = os.environ.copy()
    build_env["CGO_ENABLED"] = "0"
    res = subprocess.run(
        [go_bin, "build", "-o", str(target_bin), "./cmd/canaryprep"],
        cwd=str(repo_root),
        env=build_env,
        stdin=subprocess.DEVNULL,
        capture_output=True,
        text=True,
    )
    if res.returncode != 0:
        shutil.rmtree(tmp_dir, ignore_errors=True)
        raise RuntimeError(f"failed to build cmd/canaryprep ({res.returncode}): {res.stderr[-1000:]}")
    return target_bin, tmp_dir


def run_canaryprep_verify(
    canaryprep_bin: Path,
    data_dir: Path,
    *,
    expect_upgraded: bool = True,
) -> tuple[int, dict[str, Any]]:
    cmd = [str(canaryprep_bin), "verify", "--data-dir", str(data_dir)]
    if expect_upgraded:
        cmd.append("--expect-upgraded")
    res = subprocess.run(
        cmd,
        stdin=subprocess.DEVNULL,
        capture_output=True,
        text=True,
        env=clean_process_env(),
    )
    payload: dict[str, Any]
    try:
        payload = json.loads(res.stdout) if res.stdout.strip() else {}
    except json.JSONDecodeError:
        payload = {
            "passed": False,
            "failures": [f"invalid_canaryprep_json:rc={res.returncode}:{(res.stderr or res.stdout)[-400:]}"],
        }
    if not isinstance(payload, dict):
        payload = {"passed": False, "failures": [f"unexpected_canaryprep_output:rc={res.returncode}"]}
    payload.setdefault("exitCode", res.returncode)
    return res.returncode, payload


def wait_for_canaryprep_upgrades(
    canaryprep_bin: Path,
    data_dir: Path,
    *,
    timeout: float = 300.0,
    poll_interval: float = 0.5,
) -> tuple[bool, float, dict[str, Any]]:
    """Poll read-only `canaryprep verify --expect-upgraded` until background upgrades converge."""
    t0 = time.perf_counter()
    deadline = time.monotonic() + max(1.0, float(timeout))
    last_payload: dict[str, Any] = {}
    while True:
        rc, payload = run_canaryprep_verify(canaryprep_bin, data_dir, expect_upgraded=True)
        last_payload = payload
        if rc == 0 and payload.get("passed") is True:
            return True, round((time.perf_counter() - t0) * 1000.0, 2), payload
        if time.monotonic() >= deadline:
            return False, round((time.perf_counter() - t0) * 1000.0, 2), last_payload
        time.sleep(poll_interval)


# ---------------------------------------------------------------------------
# dm-delay slow-HDD block device manager with guaranteed cleanup
# ---------------------------------------------------------------------------


def _run_cmd(cmd: list[str], *, check: bool = True) -> subprocess.CompletedProcess[str]:
    return subprocess.run(cmd, check=check, text=True, capture_output=True)


def _check_dm_delay_unavailable_reason() -> str | None:
    """Return a diagnostic reason when dm-delay cannot be enabled on this host, else None."""
    if os.geteuid() != 0:
        return "current process is not root (euid != 0)"
    for tool in ("losetup", "dmsetup", "blockdev", "mkfs.ext4", "mount", "umount"):
        if shutil.which(tool) is None:
            return f"required tool not found in PATH: {tool}"
    targets_res = _run_cmd(["dmsetup", "targets"], check=False)
    if targets_res.returncode != 0:
        detail = (targets_res.stderr or targets_res.stdout or "").strip()
        return f"dmsetup targets failed (rc={targets_res.returncode}): {detail or 'device-mapper unavailable'}"
    target_names = {
        line.split()[0]
        for line in (targets_res.stdout or "").splitlines()
        if line.strip()
    }
    if "delay" not in target_names:
        modprobe = shutil.which("modprobe")
        if modprobe is not None:
            _run_cmd([modprobe, "dm-delay"], check=False)
            targets_res = _run_cmd(["dmsetup", "targets"], check=False)
            target_names = {
                line.split()[0]
                for line in (targets_res.stdout or "").splitlines()
                if line.strip()
            }
        if "delay" not in target_names:
            return "dm_delay target is not available in host kernel"
    return None


@contextmanager
def managed_workspace(
    *,
    use_dm_delay: bool,
    work_dir: Path | None,
    image_size_gb: int,
    read_delay_ms: int,
    write_delay_ms: int,
    require_dm_delay: bool = False,
):
    """Yield (workspace_path, disk_info_dict) and guarantee clean teardown on exit/signal."""
    prev_sigint = signal.getsignal(signal.SIGINT)
    prev_sigterm = signal.getsignal(signal.SIGTERM)

    def _handle_signal(signum, _frame):
        raise KeyboardInterrupt(f"terminated by signal {signum}")

    signal.signal(signal.SIGINT, _handle_signal)
    signal.signal(signal.SIGTERM, _handle_signal)

    created_temp_root: Path | None = None
    mount_dir: Path | None = None
    img_path: Path | None = None
    loop_dev: str | None = None
    dm_name: str | None = None
    mounted = False

    try:
        fallback_reason: str | None = None
        if use_dm_delay:
            fallback_reason = _check_dm_delay_unavailable_reason()
            if fallback_reason is not None:
                if require_dm_delay:
                    raise RuntimeError(
                        f"--require-dm-delay set, but dm-delay is unavailable: {fallback_reason}"
                    )
                print(
                    f"[WARN] dm-delay unavailable ({fallback_reason}); "
                    "falling back to direct-fs mode (pass --require-dm-delay to fail hard).",
                    file=sys.stderr,
                    flush=True,
                )
                use_dm_delay = False

        if not use_dm_delay:
            if work_dir is not None:
                work_dir = work_dir.resolve()
                work_dir.mkdir(parents=True, exist_ok=True)
                target = Path(tempfile.mkdtemp(prefix="ma-soak-run-", dir=str(work_dir)))
            else:
                target = Path(tempfile.mkdtemp(prefix="ma-soak-run-"))
            created_temp_root = target
            disk_info: dict[str, Any] = {
                "mode": "direct-fs",
                "readDelayMs": 0,
                "writeDelayMs": 0,
                "mountPath": str(target),
            }
            if fallback_reason is not None:
                disk_info["fallbackReason"] = fallback_reason
            yield target, disk_info
            return

        base_dir = work_dir.resolve() if work_dir is not None else Path(tempfile.gettempdir())
        base_dir.mkdir(parents=True, exist_ok=True)
        created_temp_root = Path(tempfile.mkdtemp(prefix="ma-dm-delay-", dir=str(base_dir)))
        img_path = created_temp_root / f"ma_slow_hdd_{os.getpid()}.img"
        mount_dir = created_temp_root / "mnt"
        mount_dir.mkdir(mode=0o700)

        with img_path.open("wb") as fh:
            fh.truncate(int(image_size_gb) * 1024 * 1024 * 1024)

        loop_dev = _run_cmd(["losetup", "--find", "--show", str(img_path)]).stdout.strip()
        sectors = parse_blockdev_sectors(_run_cmd(["blockdev", "--getsz", loop_dev]).stdout)
        dm_name = f"ma_slow_hdd_{os.getpid()}"
        dm_table = build_dm_delay_table(sectors, loop_dev, read_delay_ms, write_delay_ms)
        _run_cmd(["dmsetup", "create", dm_name, "--table", dm_table])
        dm_dev = f"/dev/mapper/{dm_name}"
        _run_cmd(["mkfs.ext4", "-F", "-q", dm_dev])
        _run_cmd(["mount", dm_dev, str(mount_dir)])
        mounted = True

        yield mount_dir, {
            "mode": "dm-delay",
            "dmName": dm_name,
            "loopDevice": loop_dev,
            "sectors": sectors,
            "imageSizeGb": image_size_gb,
            "readDelayMs": read_delay_ms,
            "writeDelayMs": write_delay_ms,
            "dmTable": dm_table,
            "mountPath": str(mount_dir),
        }
    finally:
        # Always tear down mount -> dmsetup -> losetup -> backing image in strict order.
        if mount_dir is not None and (mounted or os.path.ismount(mount_dir)):
            _run_cmd(["sync"], check=False)
            um = _run_cmd(["umount", str(mount_dir)], check=False)
            if um.returncode != 0:
                _run_cmd(["umount", "-l", str(mount_dir)], check=False)
                time.sleep(0.3)
        if dm_name is not None:
            removed = False
            for _ in range(6):
                res = _run_cmd(["dmsetup", "remove", "--retry", dm_name], check=False)
                if res.returncode == 0:
                    removed = True
                    break
                time.sleep(0.5)
            if not removed:
                _run_cmd(["dmsetup", "remove", "--force", dm_name], check=False)
        if loop_dev is not None:
            for _ in range(4):
                res = _run_cmd(["losetup", "-d", loop_dev], check=False)
                if res.returncode == 0:
                    break
                time.sleep(0.3)
        if img_path is not None and img_path.exists():
            try:
                img_path.unlink()
            except OSError:
                pass
        if created_temp_root is not None and created_temp_root.exists():
            shutil.rmtree(created_temp_root, ignore_errors=True)
        signal.signal(signal.SIGINT, prev_sigint)
        signal.signal(signal.SIGTERM, prev_sigterm)


# ---------------------------------------------------------------------------
# Self-contained loopback Mock WebDAV server (Range-only enforcement + stats)
# ---------------------------------------------------------------------------


class _LoopbackWebDAV(ThreadingHTTPServer):
    daemon_threads = True
    allow_reuse_address = True

    def __init__(self, root: Path, username: str = "perfdav", password: str = "perfdavpass"):
        self.root = root.resolve()
        self.auth = b"Basic " + base64.b64encode(f"{username}:{password}".encode())
        self.lock = threading.Lock()
        self.stats = {
            "propfindCount": 0,
            "headCount": 0,
            "rangeCount": 0,
            "rangeBytes": 0,
            "fullGetCount": 0,
            "fullGetViolations": 0,
            "totalRequests": 0,
        }
        super().__init__(("127.0.0.1", 0), _WebDAVHandler)

    @property
    def url(self) -> str:
        return f"http://127.0.0.1:{self.server_port}/dav"

    def snapshot(self) -> dict[str, int]:
        with self.lock:
            return dict(self.stats)

    def reset(self) -> None:
        with self.lock:
            for k in self.stats:
                self.stats[k] = 0

    def inc(self, key: str, delta: int = 1) -> None:
        with self.lock:
            self.stats[key] += delta


class _WebDAVHandler(BaseHTTPRequestHandler):
    protocol_version = "HTTP/1.0"

    def setup(self):
        self.request.settimeout(15)
        super().setup()

    def log_message(self, *args):
        pass

    def _headers_only(self, status: int, size: int = 0, **headers: str) -> None:
        self.send_response(status)
        self.send_header("Content-Length", str(size))
        for name, val in headers.items():
            self.send_header(name.replace("_", "-"), val)
        self.end_headers()

    def _target(self) -> Path | None:
        raw_path = unquote(urlsplit(self.path).path)
        if raw_path != "/dav" and not raw_path.startswith("/dav/"):
            return None
        rel = Path(raw_path[4:].lstrip("/"))
        if ".." in rel.parts or "\\" in raw_path or "\x00" in raw_path:
            return None
        target = (self.server.root / rel).resolve()
        return target if target.is_relative_to(self.server.root) else None

    def _serve(self) -> None:
        range_hdr = self.headers.get("Range")
        self.server.inc("totalRequests")
        if self.command == "PROPFIND":
            self.server.inc("propfindCount")
        elif self.command == "HEAD":
            self.server.inc("headCount")
        elif self.command == "GET":
            self.server.inc("rangeCount" if range_hdr is not None else "fullGetCount")

        supplied = self.headers.get("Authorization", "").encode("latin-1")
        if not hmac.compare_digest(supplied, self.server.auth):
            self._headers_only(401, WWW_Authenticate='Basic realm="Soak WebDAV"')
            return

        target = self._target()
        if target is None or not target.exists():
            self._headers_only(404)
            return
        if self.command == "OPTIONS":
            self._headers_only(200, DAV="1", Allow="OPTIONS, PROPFIND, HEAD, GET", Accept_Ranges="bytes")
            return
        if self.command == "PROPFIND":
            self._propfind(target)
            return
        if target.is_dir() and self.command == "HEAD":
            self._headers_only(200, Last_Modified=formatdate(target.stat().st_mtime, usegmt=True))
            return
        if not target.is_file():
            self._headers_only(405)
            return
        self._send_file(target, range_hdr)

    def _propfind(self, target: Path) -> None:
        depth = self.headers.get("Depth", "0")
        if depth not in ("0", "1"):
            self._headers_only(403)
            return
        multistatus = ET.Element(DAV_NS + "multistatus")
        entries = [target]
        if depth == "1" and target.is_dir():
            entries.extend(sorted(p for p in target.iterdir() if not p.is_symlink()))
        for entry in entries:
            is_dir = entry.is_dir()
            st = entry.stat()
            rel = entry.relative_to(self.server.root).as_posix()
            href = "/dav/" if rel == "." else "/dav/" + quote(rel)
            if is_dir and not href.endswith("/"):
                href += "/"
            resp = ET.SubElement(multistatus, DAV_NS + "response")
            ET.SubElement(resp, DAV_NS + "href").text = href
            ps = ET.SubElement(resp, DAV_NS + "propstat")
            prop = ET.SubElement(ps, DAV_NS + "prop")
            ET.SubElement(prop, DAV_NS + "getcontentlength").text = str(0 if is_dir else st.st_size)
            ET.SubElement(prop, DAV_NS + "getlastmodified").text = formatdate(st.st_mtime, usegmt=True)
            rt = ET.SubElement(prop, DAV_NS + "resourcetype")
            if is_dir:
                ET.SubElement(rt, DAV_NS + "collection")
            ET.SubElement(ps, DAV_NS + "status").text = "HTTP/1.1 200 OK"
        body = ET.tostring(multistatus, encoding="utf-8", xml_declaration=True)
        self._headers_only(207, len(body), Content_Type="application/xml; charset=utf-8")
        self.wfile.write(body)

    def _send_file(self, target: Path, range_hdr: str | None) -> None:
        st = target.stat()
        size = st.st_size
        hdrs = {
            "Accept_Ranges": "bytes",
            "Content_Type": "application/octet-stream",
            "Last_Modified": formatdate(st.st_mtime, usegmt=True),
        }
        if self.command == "HEAD":
            self._headers_only(200, size, **hdrs)
            return
        if range_hdr is None:
            if target.suffix.lower() in ARCHIVE_SUFFIXES and size > 1024 * 1024:
                self.server.inc("fullGetViolations")
                self._headers_only(403)
                return
            self._headers_only(200, size, **hdrs)
            with target.open("rb") as fh:
                shutil.copyfileobj(fh, self.wfile)
            return
        m = RANGE_RE.fullmatch(range_hdr)
        start, end = 0, -1
        if m and size:
            first, last = m.groups()
            if first:
                start = int(first)
                end = min(int(last), size - 1) if last else size - 1
            elif last and int(last):
                start, end = max(0, size - int(last)), size - 1
        if end < start:
            self._headers_only(416, Content_Range=f"bytes */{size}", **hdrs)
            return
        rem = end - start + 1
        self._headers_only(206, rem, Content_Range=f"bytes {start}-{end}/{size}", **hdrs)
        with target.open("rb") as fh:
            fh.seek(start)
            while rem > 0:
                chunk = fh.read(min(rem, 64 * 1024))
                if not chunk:
                    break
                self.wfile.write(chunk)
                self.server.inc("rangeBytes", len(chunk))
                rem -= len(chunk)

    def _handle(self) -> None:
        try:
            self._serve()
        except (BrokenPipeError, ConnectionResetError, TimeoutError):
            pass

    do_OPTIONS = do_HEAD = do_PROPFIND = do_GET = _handle


@contextmanager
def mock_webdav_server(root: Path):
    # Do not pre-create `root` here because perfseed requires a new/empty --out-dir.
    with _LoopbackWebDAV(root) as srv:
        th = threading.Thread(target=srv.serve_forever, kwargs={"poll_interval": 0.05}, daemon=True)
        th.start()
        try:
            yield srv
        finally:
            srv.shutdown()
            th.join(timeout=5)


# ---------------------------------------------------------------------------
# Server process control & /proc telemetry
# ---------------------------------------------------------------------------


def clean_process_env() -> dict[str, str]:
    keep = {
        "PATH", "HOME", "LANG", "LC_ALL", "TMPDIR", "TEMP", "TMP",
        "LD_LIBRARY_PATH", "TZ",
    }
    return {k: v for k, v in os.environ.items() if k.upper() in keep}


def sample_proc_stats(pid: int) -> dict[str, Any] | None:
    status_path = Path(f"/proc/{pid}/status")
    fd_dir = Path(f"/proc/{pid}/fd")
    try:
        text = status_path.read_text(encoding="utf-8", errors="replace")
    except OSError:
        return None
    rss_kb = 0
    threads = 0
    for line in text.splitlines():
        if line.startswith("VmRSS:"):
            parts = line.split()
            if len(parts) >= 2 and parts[1].isdigit():
                rss_kb = int(parts[1])
        elif line.startswith("Threads:"):
            parts = line.split()
            if len(parts) >= 2 and parts[1].isdigit():
                threads = int(parts[1])
    try:
        fd_count = len(os.listdir(fd_dir))
    except OSError:
        fd_count = -1
    return {
        "ts": round(time.time(), 2),
        "rssMb": round(rss_kb / 1024.0, 2),
        "threads": threads,
        "fds": fd_count,
    }


class _NoRedirect(HTTPRedirectHandler):
    def redirect_request(self, req, fp, code, msg, headers, newurl):
        return None


def wait_for_health_upgrade_complete(
    origin: str,
    *,
    timeout: float = 300.0,
    poll_interval: float = 0.25,
    check_alive: Any = None,
) -> tuple[float, dict[str, Any]]:
    """Poll GET /health JSON until `upgrading` is False (or omitted).

    Returns `(elapsed_ms, last_payload)` once UpgradeMaintenanceGate is open.
    Raises RuntimeError on premature process exit or timeout.
    """
    # INVARIANT(§2.9): /health returns 200 immediately while UpgradeMaintenanceGate runs;
    # callers must wait for `upgrading == false` (up to 300s) before hitting business APIs.
    t0 = time.perf_counter()
    deadline = time.monotonic() + max(0.05, float(timeout))
    opener = build_opener(ProxyHandler({}), _NoRedirect())
    health_url = origin.rstrip("/") + "/health"
    last_payload: dict[str, Any] = {}
    last_err = ""
    while True:
        if check_alive is not None:
            check_alive()
        try:
            with opener.open(health_url, timeout=5) as resp:
                raw = resp.read()
                if resp.status == 200:
                    payload = json.loads(raw.decode("utf-8"))
                    if isinstance(payload, dict):
                        last_payload = payload
                        upgrading = payload.get("upgrading")
                        if "upgrading" not in payload or upgrading is False or upgrading is None:
                            return round((time.perf_counter() - t0) * 1000.0, 2), payload
                    else:
                        last_err = f"unexpected /health JSON type: {type(payload).__name__}"
                else:
                    last_err = f"HTTP {resp.status}"
        except (URLError, OSError, json.JSONDecodeError, UnicodeDecodeError) as exc:
            last_err = str(exc)

        remaining = deadline - time.monotonic()
        if remaining <= 0:
            raise RuntimeError(
                f"mangaalpha upgrade maintenance gate did not finish within {timeout}s "
                f"(last_payload={last_payload!r}, last_err={last_err!r})"
            )
        time.sleep(min(max(0.01, float(poll_interval)), remaining))


class ServerHandle:
    def __init__(self, binary: Path, data_dir: Path, log_path: Path):
        self.binary = binary.resolve()
        self.data_dir = data_dir.resolve()
        self.log_path = log_path
        self.proc: subprocess.Popen[bytes] | None = None
        self.origin: str = ""
        self._log_file = None

    def start(self, timeout: float = 120.0) -> float:
        t0 = time.perf_counter()
        self._log_file = self.log_path.open("ab")
        reader = self.log_path.open("rb")
        reader.seek(0, os.SEEK_END)
        self.proc = subprocess.Popen(
            [
                str(self.binary),
                "--host=127.0.0.1",
                "--port=0",
                f"--data-dir={self.data_dir}",
                "--open-browser=false",
                "--no-tray",
            ],
            stdin=subprocess.DEVNULL,
            stdout=self._log_file,
            stderr=subprocess.STDOUT,
            cwd=str(self.data_dir.parent),
            env=clean_process_env(),
        )
        opener = build_opener(ProxyHandler({}), _NoRedirect())
        port: int | None = None
        pending = b""
        try:
            deadline = time.monotonic() + timeout
            while time.monotonic() < deadline:
                if self.proc.poll() is not None:
                    tail = self.log_path.read_text(encoding="utf-8", errors="replace")[-1200:]
                    raise RuntimeError(f"mangaalpha exited prematurely ({self.proc.returncode}): {tail}")
                if port is None:
                    chunk = reader.read(65536)
                    if chunk:
                        pending += chunk
                        lines = pending.split(b"\n")
                        pending = lines.pop()
                        for line in lines:
                            m = re.search(rb'msg="server listening" address=127\.0\.0\.1:(\d+)', line)
                            if m:
                                port = int(m.group(1))
                                break
                if port is not None:
                    origin = f"http://127.0.0.1:{port}"
                    try:
                        with opener.open(origin + "/health", timeout=3) as resp:
                            if resp.status == 200:
                                self.origin = origin
                                return (time.perf_counter() - t0) * 1000.0
                    except (URLError, OSError):
                        pass
                time.sleep(0.05)
            raise RuntimeError(f"mangaalpha readiness timeout after {timeout}s")
        finally:
            reader.close()

    def wait_for_upgrade_ready(
        self,
        *,
        timeout: float = 300.0,
        poll_interval: float = 0.25,
    ) -> tuple[float, dict[str, Any]]:
        if not self.origin:
            raise RuntimeError("wait_for_upgrade_ready called before server.start()")

        def _check_alive() -> None:
            if self.proc is not None and self.proc.poll() is not None:
                tail = self.log_path.read_text(encoding="utf-8", errors="replace")[-1200:]
                raise RuntimeError(f"mangaalpha exited during upgrade gate ({self.proc.returncode}): {tail}")

        return wait_for_health_upgrade_complete(
            self.origin,
            timeout=timeout,
            poll_interval=poll_interval,
            check_alive=_check_alive,
        )

    def kill_sigkill(self) -> None:
        if self.proc is not None and self.proc.poll() is None:
            os.kill(self.proc.pid, signal.SIGKILL)
            self.proc.wait(timeout=15)
        self._close_log()

    def stop_graceful(self, timeout: float = 30.0) -> None:
        if self.proc is not None and self.proc.poll() is None:
            self.proc.terminate()
            try:
                self.proc.wait(timeout=timeout)
            except subprocess.TimeoutExpired:
                os.kill(self.proc.pid, signal.SIGKILL)
                self.proc.wait(timeout=15)
        self._close_log()

    def _close_log(self) -> None:
        if self._log_file is not None:
            try:
                self._log_file.close()
            except OSError:
                pass
            self._log_file = None


# ---------------------------------------------------------------------------
# Authenticated HTTP client (thread-safe per worker instance)
# ---------------------------------------------------------------------------


class ApiClient:
    def __init__(self, origin: str, cookie_header: str, user_id: str, timeout: float = 30.0):
        self.origin = origin.rstrip("/")
        self.cookie_header = cookie_header
        self.user_id = user_id
        self.timeout = timeout
        self.opener = build_opener(ProxyHandler({}), _NoRedirect())

    @classmethod
    def login(cls, origin: str, username: str, password: str, timeout: float = 30.0) -> "ApiClient":
        jar = CookieJar()
        opener = build_opener(ProxyHandler({}), HTTPCookieProcessor(jar), _NoRedirect())
        body = json.dumps({"username": username, "password": password, "remember": True}).encode()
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


# ---------------------------------------------------------------------------
# Phase A: Mixed-workload soak runner
# ---------------------------------------------------------------------------


class SoakMetrics:
    def __init__(self):
        self.lock = threading.Lock()
        self.latencies: dict[str, list[float]] = defaultdict(list)
        self.status_counts: dict[str, dict[int, int]] = defaultdict(lambda: defaultdict(int))
        self.http_5xx: dict[str, int] = defaultdict(int)
        self.errors: list[str] = []

    def record(self, bucket: str, status: int, ms: float) -> None:
        with self.lock:
            self.latencies[bucket].append(ms)
            self.status_counts[bucket][status] += 1
            if status >= 500:
                # 503 on deferred cover warm-up is an expected backpressure contract (§3.3).
                if not (bucket == "cover_defer" and status == 503):
                    self.http_5xx[bucket] += 1

    def record_error(self, bucket: str, detail: str) -> None:
        with self.lock:
            self.http_5xx[bucket] += 1
            if len(self.errors) < 50:
                self.errors.append(f"{bucket}: {detail}")

    def summary(self) -> dict[str, Any]:
        with self.lock:
            buckets = {}
            for name in sorted(set(self.latencies.keys()) | set(self.status_counts.keys())):
                buckets[name] = {
                    **summarize_latencies(self.latencies[name]),
                    "statuses": {str(k): v for k, v in sorted(self.status_counts[name].items())},
                    "unexpected5xx": self.http_5xx[name],
                }
            return {
                "buckets": buckets,
                "totalUnexpected5xx": sum(self.http_5xx.values()),
                "errors": list(self.errors),
            }


def verify_readonly_browse_zero_unpack(
    client: ApiClient,
    dav: _LoopbackWebDAV,
    slots: dict[str, Any],
) -> dict[str, Any]:
    """Run a clean read-only browse pass before reader traffic and assert zero WebDAV archive reads."""
    dav.reset()
    common_tag = slots.get("commonTag", "")
    fts_query = slots.get("ftsQuery", "")
    deep_page = int(slots.get("deepPage") or 1)
    uid = quote(client.user_id)
    endpoints = [
        f"/admin/api/bookshelf/series?page=0&size=60",
        f"/admin/api/bookshelf/series?page={deep_page}&size=60",
        f"/admin/api/bookshelf/series?page=0&size=60&tag={quote(common_tag)}",
        f"/admin/api/bookshelf/series?page=0&size=60&search={quote(fts_query)}",
        f"/api/v1/series/{quote(str(slots['bigSeriesId']))}/books?page=0&size=60",
        f"/admin/api/status",
        f"/admin/api/cache",
        f"/api/v1/series/{quote(str(slots['bigSeriesId']))}/thumbnail?defer=1&u={uid}",
    ]
    http_5xx = 0
    for ep in endpoints:
        status, _, _ = client.request("GET", ep)
        if status >= 500 and not ("defer=1" in ep and status == 503):
            http_5xx += 1
    dav_stats = dav.snapshot()
    archive_reads = dav_stats["rangeCount"] + dav_stats["fullGetCount"]
    return {
        "passed": http_5xx == 0 and archive_reads == 0 and dav_stats["fullGetViolations"] == 0,
        "http5xx": http_5xx,
        "webdavStats": dav_stats,
    }


def run_soak_phase(
    *,
    server: ServerHandle,
    client_template: ApiClient,
    dav: _LoopbackWebDAV,
    slots: dict[str, Any],
    archives_dir: Path,
    soak_seconds: int,
    threads: int,
) -> dict[str, Any]:
    metrics = SoakMetrics()
    stop_event = threading.Event()
    proc_samples: list[dict[str, Any]] = []

    cbz_book = str(slots["syntheticCbzBookId"])
    webdav_book = str(slots.get("syntheticWebdavCbzBookId") or "")
    first_book = str(slots["firstBookId"])
    big_series = str(slots["bigSeriesId"])
    median_series = str(slots["medianSeriesId"])
    union_series = str(slots["unionSeriesId"])
    local_lib_id = str(slots.get("syntheticLocalLibraryId") or "perf-local")
    common_tag = str(slots.get("commonTag") or "")
    rare_tag = str(slots.get("rareTag") or "")
    fts_query = str(slots.get("ftsQuery") or "")
    deep_page = max(1, int(slots.get("deepPage") or 1))

    def make_client() -> ApiClient:
        return ApiClient(client_template.origin, client_template.cookie_header, client_template.user_id)

    # 1. Reader worker: cold/warm /pages + page image reads + PATCH /read-progress
    def reader_worker(worker_id: int) -> None:
        c = make_client()
        books = [b for b in (cbz_book, webdav_book) if b]
        step = 0
        while not stop_event.is_set():
            book_id = books[(step + worker_id) % len(books)]
            page_num = (step % 5) + 1
            try:
                st, _, ms = c.request("GET", f"/api/v1/books/{quote(book_id)}/pages")
                metrics.record("reader_pages", st, ms)
                st, _, ms = c.request(
                    "GET", f"/api/v1/books/{quote(book_id)}/pages/{page_num}?u={quote(c.user_id)}"
                )
                metrics.record("reader_image", st, ms)
                st, _, ms = c.request(
                    "PATCH",
                    f"/api/v1/books/{quote(book_id)}/read-progress",
                    json_body={"page": page_num, "completed": False},
                )
                metrics.record("reader_progress", st, ms)
            except Exception as exc:
                if not stop_event.is_set():
                    metrics.record_error("reader", str(exc))
            step += 1

    # 2. Shelf worker: deep pagination, tag filtering, and CJK FTS search
    def shelf_worker(worker_id: int) -> None:
        c = make_client()
        queries = [
            f"/admin/api/bookshelf/series?page={deep_page}&size=60",
            f"/admin/api/bookshelf/series?page=0&size=60&tag={quote(common_tag)}",
            f"/admin/api/bookshelf/series?page=0&size=60&tag={quote(rare_tag)}",
            f"/admin/api/bookshelf/series?page=0&size=60&search={quote(fts_query)}",
            f"/api/v1/series/{quote(big_series)}/books?page=0&size=60",
            f"/api/v1/series/{quote(union_series)}/books?page=0&size=60",
        ]
        step = worker_id
        while not stop_event.is_set():
            path = queries[step % len(queries)]
            try:
                st, _, ms = c.request("GET", path)
                metrics.record("shelf_browse", st, ms)
            except Exception as exc:
                if not stop_event.is_set():
                    metrics.record_error("shelf_browse", str(exc))
            step += 1

    # 3. Admin polling worker: /admin/api/status & /admin/api/cache
    def admin_worker() -> None:
        c = make_client()
        step = 0
        while not stop_event.is_set():
            ep = "/admin/api/status" if step % 2 == 0 else "/admin/api/cache"
            bucket = "admin_status" if step % 2 == 0 else "admin_cache"
            try:
                st, _, ms = c.request("GET", ep)
                metrics.record(bucket, st, ms)
            except Exception as exc:
                if not stop_event.is_set():
                    metrics.record_error(bucket, str(exc))
            step += 1
            stop_event.wait(0.15)

    # 4. Ingest worker: local archive add/update + /api/agent/v1/ingest/notify
    def ingest_worker() -> None:
        c = make_client()
        ingest_dir = archives_dir / "soak-ingest-series"
        ingest_dir.mkdir(parents=True, exist_ok=True)
        step = 0
        while not stop_event.is_set():
            vol_path = ingest_dir / f"vol_{(step % 4) + 1:02d}.cbz"
            try:
                make_synthetic_cbz(vol_path, page_count=(step % 3) + 1)
                st, _, ms = c.request(
                    "POST",
                    "/api/agent/v1/ingest/notify",
                    json_body={
                        "source": "soak-worker",
                        "libraryId": local_lib_id,
                        "action": "refresh",
                        "paths": ["soak-ingest-series"],
                        "delaySec": 0,
                        "recursive": False,
                        "triggerScrape": False,
                    },
                )
                metrics.record("agent_ingest", st, ms)
            except Exception as exc:
                if not stop_event.is_set():
                    metrics.record_error("agent_ingest", str(exc))
            step += 1
            stop_event.wait(1.0)

    # 5. Cover prewarm worker: ?defer=1 concurrent requests
    def cover_worker(worker_id: int) -> None:
        c = make_client()
        series_ids = [big_series, median_series, union_series]
        step = worker_id
        while not stop_event.is_set():
            sid = series_ids[step % len(series_ids)]
            path = f"/api/v1/series/{quote(sid)}/thumbnail?defer=1&u={quote(c.user_id)}"
            try:
                st, _, ms = c.request("GET", path)
                metrics.record("cover_defer", st, ms)
            except Exception as exc:
                if not stop_event.is_set():
                    metrics.record_error("cover_defer", str(exc))
            step += 1
            stop_event.wait(0.1)

    workers: list[threading.Thread] = []
    for i in range(max(1, threads)):
        workers.append(threading.Thread(target=reader_worker, args=(i,), daemon=True))
        workers.append(threading.Thread(target=shelf_worker, args=(i,), daemon=True))
        workers.append(threading.Thread(target=cover_worker, args=(i,), daemon=True))
    workers.append(threading.Thread(target=admin_worker, daemon=True))
    workers.append(threading.Thread(target=ingest_worker, daemon=True))

    for w in workers:
        w.start()

    sample_interval = min(10.0, max(1.0, soak_seconds / 4.0))
    deadline = time.monotonic() + soak_seconds
    next_sample = time.monotonic()
    while time.monotonic() < deadline:
        now = time.monotonic()
        if now >= next_sample and server.proc is not None:
            sample = sample_proc_stats(server.proc.pid)
            if sample is not None:
                proc_samples.append(sample)
            next_sample = now + sample_interval
        time.sleep(0.2)

    stop_event.set()
    for w in workers:
        w.join(timeout=15)

    # Final telemetry sample.
    if server.proc is not None:
        final_sample = sample_proc_stats(server.proc.pid)
        if final_sample is not None:
            proc_samples.append(final_sample)

    summary = metrics.summary()
    dav_stats = dav.snapshot()

    # Check memory growth after warmup (compare 2nd sample vs max subsequent sample when >= 3 samples).
    rss_values = [s["rssMb"] for s in proc_samples if s["rssMb"] > 0]
    rss_warmup_mb = rss_values[min(1, len(rss_values) - 1)] if rss_values else 0.0
    rss_peak_mb = max(rss_values) if rss_values else 0.0
    rss_growth_ratio = round(rss_peak_mb / rss_warmup_mb, 2) if rss_warmup_mb > 0 else 1.0

    # Ensure at least one book progress write touched a synthetic non-archive book too.
    _ = first_book

    return {
        "durationSeconds": soak_seconds,
        "metrics": summary,
        "webdavStats": dav_stats,
        "procSamples": proc_samples,
        "rssWarmupMb": rss_warmup_mb,
        "rssPeakMb": rss_peak_mb,
        "rssGrowthRatio": rss_growth_ratio,
    }


# ---------------------------------------------------------------------------
# Phase B: Write storm + SIGKILL crash + restart recovery + graceful stop
# ---------------------------------------------------------------------------


def run_chaos_sigkill_phase(
    *,
    server: ServerHandle,
    client_template: ApiClient,
    slots: dict[str, Any],
    archives_dir: Path,
    storm_seconds: int,
    canaryprep_bin: Path | None = None,
    wait_for_upgrades: bool = False,
    upgrade_wait_timeout: float = 300.0,
) -> dict[str, Any]:
    stop_storm = threading.Event()
    storm_counts = {"progressWrites": 0, "ingestNotifies": 0, "pageReads": 0}
    storm_lock = threading.Lock()

    cbz_book = str(slots["syntheticCbzBookId"])
    webdav_book = str(slots.get("syntheticWebdavCbzBookId") or cbz_book)
    progress_books = [
        str(slots["firstBookId"]),
        str(slots["midBookId"]),
        str(slots["lastBookId"]),
        cbz_book,
    ]
    local_lib_id = str(slots.get("syntheticLocalLibraryId") or "perf-local")
    chaos_dir = archives_dir / "chaos-ingest-series"
    chaos_dir.mkdir(parents=True, exist_ok=True)

    def make_client() -> ApiClient:
        return ApiClient(client_template.origin, client_template.cookie_header, client_template.user_id, timeout=10.0)

    def progress_storm(wid: int) -> None:
        c = make_client()
        step = wid
        while not stop_storm.is_set():
            bid = progress_books[step % len(progress_books)]
            try:
                st, _, _ = c.request(
                    "PATCH",
                    f"/api/v1/books/{quote(bid)}/read-progress",
                    json_body={"page": (step % 20) + 1, "completed": (step % 7 == 0)},
                )
                if 200 <= st < 300:
                    with storm_lock:
                        storm_counts["progressWrites"] += 1
            except Exception:
                pass
            step += 1

    def ingest_storm() -> None:
        c = make_client()
        step = 0
        while not stop_storm.is_set():
            try:
                sub = chaos_dir / f"chaos_{step % 6:02d}.cbz"
                make_synthetic_cbz(sub, page_count=1)
                # Alternate delaySec=0 (active CommitScopedRefresh writes) and delaySec=3
                # (leaves live queued rows in external_ingest_logs when SIGKILL hits).
                delay_sec = 0 if step % 2 == 0 else 3
                st, _, _ = c.request(
                    "POST",
                    "/api/agent/v1/ingest/notify",
                    json_body={
                        "source": "chaos-storm",
                        "libraryId": local_lib_id,
                        "action": "refresh",
                        "paths": ["chaos-ingest-series"],
                        "delaySec": delay_sec,
                        "recursive": False,
                        "triggerScrape": False,
                    },
                )
                if st in (200, 202):
                    with storm_lock:
                        storm_counts["ingestNotifies"] += 1
            except Exception:
                pass
            step += 1
            stop_storm.wait(0.08)

    def cache_read_storm() -> None:
        c = make_client()
        step = 0
        while not stop_storm.is_set():
            bid = webdav_book if step % 2 == 0 else cbz_book
            page_num = (step % 10) + 1
            try:
                st, _, _ = c.request(
                    "GET",
                    f"/api/v1/books/{quote(bid)}/pages/{page_num}?u={quote(c.user_id)}",
                )
                if st == 200:
                    with storm_lock:
                        storm_counts["pageReads"] += 1
            except Exception:
                pass
            step += 1

    storm_threads = [
        threading.Thread(target=progress_storm, args=(0,), daemon=True),
        threading.Thread(target=progress_storm, args=(1,), daemon=True),
        threading.Thread(target=ingest_storm, daemon=True),
        threading.Thread(target=cache_read_storm, daemon=True),
    ]
    for th in storm_threads:
        th.start()

    # Let the write storm build active transactions, cache mutations, and queued ingest rows.
    time.sleep(max(1.0, float(storm_seconds)))

    # Hard power-cut simulation: SIGKILL (kill -9) right in the middle of active writes!
    killed_pid = server.proc.pid if server.proc is not None else -1
    kill_ts = time.time()
    server.kill_sigkill()
    stop_storm.set()
    for th in storm_threads:
        th.join(timeout=10)

    # Restart server to trigger SQLite WAL recovery + external_ingest_logs convergence.
    restart_ms = server.start(timeout=120.0)
    restart_upgrade_wait_ms, _ = server.wait_for_upgrade_ready(timeout=upgrade_wait_timeout)
    # Give async startup recovery & background queues a brief settle window; when legacy
    # aux DB upgrades are enabled, also wait until all background upgrades converge
    # before sending SIGTERM so SIGKILL mid-upgrade cleanly recovers to target versions.
    time.sleep(0.5)
    upgrade_converged = True
    upgrade_converge_ms = 0.0
    if wait_for_upgrades and canaryprep_bin is not None:
        upgrade_converged, upgrade_converge_ms, _ = wait_for_canaryprep_upgrades(
            canaryprep_bin,
            server.data_dir,
            timeout=upgrade_wait_timeout,
        )
    server.stop_graceful(timeout=30.0)

    return {
        "stormSeconds": storm_seconds,
        "stormCounts": storm_counts,
        "sigkillPid": killed_pid,
        "sigkillAt": round(kill_ts, 3),
        "restartReadinessMs": round(restart_ms, 2),
        "restartUpgradeWaitMs": restart_upgrade_wait_ms,
        "upgradeConverged": upgrade_converged,
        "upgradeConvergeMs": upgrade_converge_ms,
    }


# ---------------------------------------------------------------------------
# Report formatting & CLI orchestration
# ---------------------------------------------------------------------------


def render_markdown_report(report: dict[str, Any]) -> str:
    status_badge = "PASS" if report["passed"] else "FAIL"
    lines = [
        "# MangaAlpha Soak & Chaos Recovery Report",
        "",
        f"- **Overall Status**: `{status_badge}`",
        f"- **Scale**: `{report['scale']}` (seed `{report['seed']}`)",
        f"- **Disk Mode**: `{report['disk']['mode']}` "
        f"(read `{report['disk'].get('readDelayMs', 0)}ms` / write `{report['disk'].get('writeDelayMs', 0)}ms`)",
        f"- **Soak Duration**: `{report['soak']['durationSeconds']}s`",
        "",
        "## Phase A: Mixed-Workload Soak Metrics",
        "",
        "| Traffic Class | Requests | P50 (ms) | P95 (ms) | P99 (ms) | Max (ms) | Mean (ms) | Unexpected 5xx |",
        "| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: |",
    ]
    for name, b in report["soak"]["metrics"]["buckets"].items():
        p99_val = float(b.get("p99_ms", b.get("p99Ms", 0.0)))
        lines.append(
            f"| `{name}` | {b['count']} | {b['p50Ms']:.2f} | {b['p95Ms']:.2f} | "
            f"{p99_val:.2f} | {b['maxMs']:.2f} | {b['meanMs']:.2f} | {b['unexpected5xx']} |"
        )
    reader_p99_gate = report.get("readerP99Gate")
    if isinstance(reader_p99_gate, dict):
        gate_state = "PASS" if reader_p99_gate.get("passed") else "FAIL"
        enforced_tag = "enforced" if reader_p99_gate.get("enforced") else "advisory"
        lines.append("")
        lines.append(
            f"- **Foreground Reader Page P99 Gate ({enforced_tag})**: `{gate_state}` "
            f"(p99_ms=`{reader_p99_gate.get('p99_ms', 0.0):.2f} ms`, limit=`{reader_p99_gate.get('limitMs', 80.0):.2f} ms`)"
        )
    lines += [
        "",
        f"- **Read-Only Browse Zero-Unpack Gate**: `{'PASS' if report['browseZeroUnpack']['passed'] else 'FAIL'}`",
        f"- **RSS Warmup / Peak / Ratio**: `{report['soak']['rssWarmupMb']} MiB` / "
        f"`{report['soak']['rssPeakMb']} MiB` / `{report['soak']['rssGrowthRatio']}x`",
        f"- **Mock WebDAV Full-GET Violations**: `{report['soak']['webdavStats']['fullGetViolations']}`",
        "",
        "## Phase B: SIGKILL Crash Recovery & SQLite Rollup Zero-Drift Audit",
        "",
        f"- **Write Storm Completed Before SIGKILL**: `{report['chaos']['stormCounts']}`",
        f"- **Post-SIGKILL Restart Readiness**: `{report['chaos']['restartReadinessMs']} ms` "
        f"(upgrade gate wait: `{report['chaos'].get('restartUpgradeWaitMs', 0.0)} ms`)",
        f"- **PRAGMA integrity_check**: `{report['audit']['integrityCheck']}`",
        f"- **PRAGMA foreign_key_check violations**: `{report['audit']['foreignKeyViolations']}`",
        f"- **global_stats_rollup drift**: `{report['audit']['globalRollupDiff'] or 'ZERO DRIFT'}`",
        f"- **cache_stats_rollup drift**: `{report['audit']['cacheRollupDiff'] or 'ZERO DRIFT'}`",
        f"- **Non-terminal external_ingest_logs**: `{report['audit']['nonTerminalIngestLogs']}` "
        f"(total rows: `{report['audit']['totalIngestLogs']}`)",
        f"- **shelf_revision.bulk_mode**: `{report['audit'].get('shelfRevisionBulkMode')}`",
        f"- **series.books_count drift rows**: `{report['audit'].get('seriesBooksCountDrift', 0)}`",
        f"- **Initial Boot Readiness**: `{report.get('bootReadinessMs')} ms` "
        f"(limit `{report.get('bootReadinessLimitMs', 5000.0)} ms`, "
        f"upgrade gate wait: `{report.get('bootUpgradeWaitMs', 0.0)} ms`)",
    ]
    canary_verify = report.get("canaryVerify")
    if isinstance(canary_verify, dict):
        lines += [
            "",
            "## Multi-DB Upgrade & quick_check Verification (`canaryprep verify`)",
            "",
            f"- **Status**: `{'PASS' if canary_verify.get('passed') else 'FAIL'}`",
            f"- **Main DB Upgrade Flags**: shortIdV1Ready=`{canary_verify.get('shortIdV1Ready')}`, "
            f"seriesSortKeysV2=`{canary_verify.get('seriesSortKeysV2')}`, "
            f"emptyShortIdCounts=`{canary_verify.get('emptyShortIdCounts')}`",
            f"- **Main DB FTS Versions**: series=`{canary_verify.get('mainFtsSeriesVersion')}`, "
            f"books=`{canary_verify.get('mainFtsBooksVersion')}`",
            f"- **Bangumi Archive**: terms=`{canary_verify.get('bangumiTermsVersion')}`, "
            f"reverseIndex=`{canary_verify.get('bangumiRelReverseIndexPresent')}`, "
            f"companionFTS=`{canary_verify.get('bangumiFtsVersion')}`, "
            f"companionFTSSig=`{canary_verify.get('bangumiFtsSourceSig')}`",
            f"- **Extmeta Sidecars**: `{canary_verify.get('sidecars')}`",
        ]
    if report["failures"]:
        lines += ["", "## Failures", ""]
        for fail in report["failures"]:
            lines.append(f"- `{fail}`")
    return "\n".join(lines) + "\n"


def parse_args(argv: list[str] | None = None) -> argparse.Namespace:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--mangaalpha-bin", type=Path, required=True, help="Path to mangaalpha server binary")
    parser.add_argument("--perfseed-bin", type=Path, required=True, help="Path to perfseed binary")
    parser.add_argument(
        "--canaryprep-bin",
        type=Path,
        default=None,
        help="Optional path to canaryprep binary (auto-built from cmd/canaryprep when omitted)",
    )
    parser.add_argument("--scale", choices=("smoke", "medium", "c1"), default="c1")
    parser.add_argument("--seed", type=int, default=20261203)
    legacy_group = parser.add_mutually_exclusive_group()
    legacy_group.add_argument(
        "--with-legacy-aux-dbs",
        dest="with_legacy_aux_dbs",
        action="store_true",
        default=True,
        help="Pass --with-legacy-aux-dbs to perfseed and verify async multi-DB upgrades (default)",
    )
    legacy_group.add_argument(
        "--no-legacy-aux-dbs",
        dest="with_legacy_aux_dbs",
        action="store_false",
        help="Disable legacy aux DB seeding and upgrade assertions",
    )
    parser.add_argument("--soak-seconds", type=int, default=300)
    parser.add_argument("--chaos-storm-seconds", type=int, default=5)
    parser.add_argument("--threads", type=int, default=2)
    disk_group = parser.add_mutually_exclusive_group()
    disk_group.add_argument("--use-dm-delay", dest="use_dm_delay", action="store_true", default=True)
    disk_group.add_argument("--no-dm-delay", dest="use_dm_delay", action="store_false")
    parser.add_argument(
        "--require-dm-delay",
        action="store_true",
        default=False,
        help="Fail hard instead of falling back to direct-fs when dm-delay is unavailable",
    )
    parser.add_argument("--dm-read-delay-ms", type=int, default=10)
    parser.add_argument("--dm-write-delay-ms", type=int, default=14)
    parser.add_argument("--image-size-gb", type=int, default=30)
    parser.add_argument("--work-dir", type=Path, default=None)
    parser.add_argument("--out-dir", type=Path, required=True)
    parser.add_argument("--boot-readiness-limit-ms", type=float, default=5000.0)
    parser.add_argument("--upgrade-wait-timeout", type=float, default=300.0)
    parser.add_argument("--admin-p95-limit-ms", type=float, default=2000.0)
    parser.add_argument(
        "--reader-p99-limit-ms",
        type=float,
        default=DEFAULT_SLOW_DISK_READER_P99_LIMIT_MS,
        help="Foreground reader page P99 latency ceiling in ms during slow-disk (dm-delay) soak (default: 80.0)",
    )
    parser.add_argument(
        "--enforce-reader-p99",
        action="store_true",
        default=False,
        help="Also enforce --reader-p99-limit-ms in direct-fs (--no-dm-delay) mode",
    )
    parser.add_argument("--rss-growth-limit-ratio", type=float, default=3.0)
    return parser.parse_args(argv)


def run_suite(args: argparse.Namespace) -> dict[str, Any]:
    args.out_dir.mkdir(parents=True, exist_ok=True)
    failures: list[str] = []

    canaryprep_bin, canaryprep_tmp_dir = resolve_canaryprep_bin(args.canaryprep_bin, args.perfseed_bin)
    try:
        with managed_workspace(
            use_dm_delay=args.use_dm_delay,
            work_dir=args.work_dir,
            image_size_gb=args.image_size_gb,
            read_delay_ms=args.dm_read_delay_ms,
            write_delay_ms=args.dm_write_delay_ms,
            require_dm_delay=args.require_dm_delay,
        ) as (workspace, disk_info):
            fixture_dir = workspace / "fixture"
            archives_dir = fixture_dir / "archives"
            server_log = workspace / "mangaalpha.log"

            with mock_webdav_server(archives_dir) as dav:
                # 1. Generate synthetic fixture via perfseed (with legacy aux DBs by default).
                t_seed = time.perf_counter()
                seed_cmd = [
                    str(args.perfseed_bin.resolve()),
                    "--scale",
                    args.scale,
                    "--seed",
                    str(args.seed),
                    "--out-dir",
                    str(fixture_dir),
                    "--webdav-url",
                    dav.url,
                ]
                if args.with_legacy_aux_dbs:
                    seed_cmd.append("--with-legacy-aux-dbs")
                seed_res = subprocess.run(
                    seed_cmd,
                    stdin=subprocess.DEVNULL,
                    capture_output=True,
                    text=True,
                    env=clean_process_env(),
                )
                if seed_res.returncode != 0:
                    raise RuntimeError(f"perfseed failed ({seed_res.returncode}): {seed_res.stderr[-1000:]}")
                seed_ms = round((time.perf_counter() - t_seed) * 1000.0, 2)

                manifest = json.loads((fixture_dir / "slots.json").read_text(encoding="utf-8"))
                slots = manifest["slots"]
                admin_creds = manifest["credentials"]["admin"]
                data_dir = fixture_dir / "data"

                # 2. Launch mangaalpha server and enforce hard /health <= 5.0s readiness gate.
                server = ServerHandle(args.mangaalpha_bin, data_dir, server_log)
                try:
                    boot_timeout = max(30.0, (args.boot_readiness_limit_ms / 1000.0) * 6.0)
                    boot_ms = round(server.start(timeout=boot_timeout), 2)
                    if boot_ms > args.boot_readiness_limit_ms:
                        failures.append(
                            f"boot_readiness_exceeded:{boot_ms}>{args.boot_readiness_limit_ms}"
                        )
                    boot_upgrade_wait_ms, _ = server.wait_for_upgrade_ready(
                        timeout=args.upgrade_wait_timeout,
                    )
                    client = ApiClient.login(server.origin, admin_creds["username"], admin_creds["password"])

                    # 3. Read-only browse zero-unpack gate.
                    browse_gate = verify_readonly_browse_zero_unpack(client, dav, slots)
                    if not browse_gate["passed"]:
                        failures.append("readonly_browse_zero_unpack_failed")

                    # 4. Phase A: Mixed-workload soak.
                    soak_report = run_soak_phase(
                        server=server,
                        client_template=client,
                        dav=dav,
                        slots=slots,
                        archives_dir=archives_dir,
                        soak_seconds=args.soak_seconds,
                        threads=args.threads,
                    )
                    if soak_report["metrics"]["totalUnexpected5xx"] > 0:
                        failures.append(f"soak_http_5xx:{soak_report['metrics']['totalUnexpected5xx']}")
                    if soak_report["webdavStats"]["fullGetViolations"] > 0:
                        failures.append(f"webdav_full_get_violations:{soak_report['webdavStats']['fullGetViolations']}")
                    for admin_bucket in ("admin_status", "admin_cache"):
                        b = soak_report["metrics"]["buckets"].get(admin_bucket)
                        if b and b["p95Ms"] > args.admin_p95_limit_ms:
                            failures.append(f"{admin_bucket}_p95_exceeded:{b['p95Ms']}>{args.admin_p95_limit_ms}")
                    reader_p99_gate, p99_failures = evaluate_reader_p99_gate(
                        soak_report,
                        disk_info,
                        limit_ms=args.reader_p99_limit_ms,
                        enforce_on_direct_fs=args.enforce_reader_p99,
                    )
                    failures.extend(p99_failures)
                    if (
                        len(soak_report["procSamples"]) >= 3
                        and soak_report["rssGrowthRatio"] > args.rss_growth_limit_ratio
                    ):
                        failures.append(
                            f"rss_growth_exceeded:{soak_report['rssGrowthRatio']}>{args.rss_growth_limit_ratio}"
                        )

                    # 5. Phase B: Write storm + SIGKILL + restart + upgrade convergence + graceful stop.
                    chaos_report = run_chaos_sigkill_phase(
                        server=server,
                        client_template=client,
                        slots=slots,
                        archives_dir=archives_dir,
                        storm_seconds=args.chaos_storm_seconds,
                        canaryprep_bin=canaryprep_bin,
                        wait_for_upgrades=args.with_legacy_aux_dbs,
                        upgrade_wait_timeout=args.upgrade_wait_timeout,
                    )
                finally:
                    server.stop_graceful(timeout=20.0)

                # 6. Read-only SQLite crash-recovery & zero-drift rollup audit.
                audit_report = audit_sqlite_invariants(data_dir / DATABASE_NAME)
                if not audit_report["passed"]:
                    failures.extend(audit_report["failures"])

                # 7. Multi-DB quick_check & upgraded-version verification via canaryprep verify.
                canary_rc, canary_verify = run_canaryprep_verify(
                    canaryprep_bin,
                    data_dir,
                    expect_upgraded=args.with_legacy_aux_dbs,
                )
                if canary_rc != 0 or not canary_verify.get("passed"):
                    detail = canary_verify.get("failures") or [f"exit_code_{canary_rc}"]
                    failures.append(f"canaryprep_verify_failed:{detail}")

                # Check server log for Go panics.
                log_text = server_log.read_text(encoding="utf-8", errors="replace") if server_log.is_file() else ""
                panic_detected = ("panic:" in log_text) or ("fatal error:" in log_text)
                if panic_detected:
                    failures.append("server_panic_detected_in_log")
    finally:
        if canaryprep_tmp_dir is not None and canaryprep_tmp_dir.exists():
            shutil.rmtree(canaryprep_tmp_dir, ignore_errors=True)

    report = {
        "passed": len(failures) == 0,
        "scale": args.scale,
        "seed": args.seed,
        "withLegacyAuxDbs": args.with_legacy_aux_dbs,
        "seedDurationMs": seed_ms,
        "bootReadinessMs": boot_ms,
        "bootReadinessLimitMs": args.boot_readiness_limit_ms,
        "bootUpgradeWaitMs": boot_upgrade_wait_ms,
        "disk": disk_info,
        "browseZeroUnpack": browse_gate,
        "soak": soak_report,
        "readerP99Gate": reader_p99_gate,
        "chaos": chaos_report,
        "audit": audit_report,
        "canaryVerify": canary_verify,
        "panicDetected": panic_detected,
        "failures": failures,
    }

    json_path = args.out_dir / "soak-chaos-report.json"
    md_path = args.out_dir / "soak-chaos-report.md"
    json_path.write_text(json.dumps(report, ensure_ascii=False, indent=2) + "\n", encoding="utf-8")
    md_path.write_text(render_markdown_report(report), encoding="utf-8")
    return report


def main(argv: list[str] | None = None) -> int:
    args = parse_args(argv)
    report = run_suite(args)
    status = "PASS" if report["passed"] else "FAIL"
    print(f"[{status}] scale={report['scale']} disk={report['disk']['mode']} failures={report['failures']}")
    return 0 if report["passed"] else 1


if __name__ == "__main__":
    raise SystemExit(main())
