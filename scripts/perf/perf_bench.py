"""Run isolated MangaAlpha Playwright performance benchmarks on synthetic fixtures."""

import argparse
from collections import defaultdict
from contextlib import closing, contextmanager, ExitStack
import json
import math
import os
from pathlib import Path
import re
import secrets
import shutil
import signal
import sqlite3
import statistics
import subprocess
import sys
import tempfile
import time
from urllib.error import URLError
from urllib.parse import parse_qs, quote, urlencode, urlsplit
from urllib.request import build_opener, ProxyHandler, HTTPRedirectHandler

from mock_webdav import serve_in_thread


PROFILES = {"lan": (0, -1, -1), "wan": (80, 1_250_000, 625_000)}
SCALES = ("smoke", "medium", "c1")
SERIES = {"big": "bigSeriesId", "median": "medianSeriesId",
          "oneshot": "oneshotSeriesId", "union": "unionSeriesId"}
BOOKS = {"first": "firstBookId", "mid": "midBookId",
         "last": "lastBookId", "union": "unionBookId"}
ASSETS = {
    "local": ("local", 50, ".cbz", ("syntheticCbzBookId", "localCbzBookId", "localReaderBookId", "cbzBookId")),
    "pdf": ("local", 12, ".pdf", ("syntheticPdfBookId", "localPdfBookId", "pdfReaderBookId", "pdfBookId")),
    "webdav": ("webdav", 50, ".cbz", ("syntheticWebdavCbzBookId", "webdavCbzBookId", "webdavReaderBookId", "webdavBookId")),
}
DATABASE = "fake-komga-115.db"
FIXTURE_VERSION = 3
API = ("/api/", "/admin/api/")
SHELF = ("/api/v1/series", "/admin/api/bookshelf/series")
CARDS = '#library-cards a[href^="/series/"]'
API_TIMEOUT = 120_000
LOW_HEADER = "x-fk115-low-bandwidth"
MIN_SAVINGS = 0.20


class BenchError(Exception):
    """A fixed diagnostic code that may be emitted without exposing fixture data."""


class Interrupted(Exception):
    pass


def elapsed(start):
    return (time.perf_counter() - start) * 1000


def percentile(samples, fraction):
    ordered = sorted(samples)
    index = (len(ordered) - 1) * fraction
    lower, upper = math.floor(index), math.ceil(index)
    return ordered[lower] + (ordered[upper] - ordered[lower]) * (index - lower)


def summarize(samples, unit="ms"):
    p99 = round(percentile(samples, 0.99), 2)
    out = {
        "p50": round(percentile(samples, 0.50), 2),
        "p95": round(percentile(samples, 0.95), 2),
        "p99": p99,
        "max": round(max(samples), 2),
        "mean": round(statistics.mean(samples), 2),
    }
    if unit == "ms":
        out["p99_ms"] = p99
    return out


def delta(baseline, candidate):
    change = candidate - baseline
    return change, change * 100 / baseline if baseline else None


def classify(baseline, candidate, paired, kind, structural_ok=True):
    if not structural_ok:
        return "FAIL"
    if kind not in ("api", "browser") or baseline is None or candidate is None:
        return "OK"

    def over_limit(old, new):
        ms, percent = delta(old, new)
        return ms > (10 if kind == "api" else 100) and percent is not None and percent > 20

    if over_limit(baseline, candidate) and sum(over_limit(a, b) for a, b in paired) >= 2:
        return "REGRESSION"
    ms, percent = delta(baseline, candidate)
    if ms < -50 and percent is not None and percent < -15:
        return "IMPROVED"
    return "OK"


def run_order(rounds, compare):
    for number in range(1, rounds + 1):
        versions = ("baseline", "candidate") if compare else ("candidate",)
        yield number, versions if number % 2 else versions[::-1]


def structural_gate(stats, http_5xx, browsing=False, low_headers_ok=True):
    failures = []
    if http_5xx:
        failures.append("http_5xx")
    if stats["fullGetViolations"]:
        failures.append("full_archive_get")
    if browsing and (stats["rangeCount"] or stats["fullGetCount"]):
        failures.append("archive_read_during_browse")
    if not low_headers_ok:
        failures.append("low_bandwidth_header")
    return failures


class Results:
    def __init__(self):
        self.samples = defaultdict(lambda: defaultdict(lambda: defaultdict(list)))
        self.gates = defaultdict(lambda: defaultdict(set))
        self.skips = defaultdict(set)

    def record(self, profile, scene, version, number, timings, counters=None, failures=()):
        for metric, kind, unit, values in timings:
            self.samples[profile, scene, metric, kind, unit][version][number].extend(values)
        for name, value in (counters or {}).items():
            unit = "bytes" if name.lower().endswith("bytes") else "count"
            self.samples[profile, scene, name, "counter", unit][version][number].append(value)
        self.gates[profile, scene][version].update(failures)

    def skip(self, profile, scene, version):
        self.skips[profile, scene].add(version)

    def report(self, scale, rounds, compare):
        rows = []
        both = ["baseline", "candidate"] if compare else ["candidate"]
        for (profile, scene, metric, kind, unit), versions in sorted(self.samples.items()):
            groups = {
                v: [x for samples in versions[v].values() for x in samples] for v in both
            }
            values = {v: summarize(samples, unit=unit) if samples else None for v, samples in groups.items()}
            old = groups.get("baseline")
            new = groups["candidate"]
            ms, percent = None, None
            pairs = []
            if old and new:
                a, b = percentile(old, 0.95), percentile(new, 0.95)
                pairs = [(percentile(versions["baseline"][r], 0.95),
                          percentile(versions["candidate"][r], 0.95))
                         for r in versions["baseline"].keys() & versions["candidate"].keys()]
                change, percent = delta(a, b)
                ms = round(change, 2) if unit == "ms" else None
            else:
                a, b = None, None
            safe = not any(self.gates[profile, scene].values())
            status = classify(a, b, pairs, kind, safe)
            if safe and self.skips[profile, scene]:
                status = "SKIPPED"
            threshold = {
                "browser": ">20% & >100 ms (≥2 轮)",
                "api": ">20% & >10 ms (≥2 轮)",
            }.get(kind, "—")
            rows.append({
                "profile": profile, "scenario": scene, "metric": metric, "unit": unit,
                **values, "deltaMs": ms, "deltaPct": None if percent is None else round(percent, 2),
                "threshold": threshold, "status": status,
            })
        gates = [
            {"profile": profile, "scenario": scene,
             **{v: sorted(versions[v]) for v in both},
             "status": ("FAIL" if any(versions.values()) else
                        "SKIPPED" if self.skips[profile, scene] else "OK")}
            for profile, scene in sorted(self.gates.keys() | self.skips.keys())
            for versions in [self.gates[profile, scene]]
        ]
        states = {row["status"] for row in rows + gates}
        status = next((s for s in ("FAIL", "REGRESSION", "IMPROVED") if s in states), "OK")
        return {"scale": scale, "rounds": rounds, "status": status, "metrics": rows, "gates": gates}


STATUS = {"FAIL": "🔴 FAIL", "REGRESSION": "🔴 REGRESSION", "IMPROVED": "🟢 IMPROVED",
          "OK": "✅ OK", "SKIPPED": "SKIPPED"}


def exit_code_for_report(report, timing_regression_policy="fail"):
    status = report.get("status")
    if status == "FAIL":
        return 1
    if status == "REGRESSION":
        return 0 if timing_regression_policy == "warn" else 1
    return 0


def markdown_report(report, timing_regression_policy="fail"):
    def cell(value):
        return "—" if value is None else f"{value:.2f}"

    warn_regression = (
        timing_regression_policy == "warn" and report.get("status") == "REGRESSION"
    )
    lines = []
    if warn_regression:
        regressed = [row for row in report.get("metrics", []) if row.get("status") == "REGRESSION"]
        lines += [
            "> [!WARNING]",
            "> **云端耗时波动黄牌（`--timing-regression-policy=warn`）**：全部结构性门禁（零隐式拆包、禁整包 GET、零 HTTP 5xx 等）已 **100% 通过**，仅以下耗时分位数指标超出回归阈值，已降级为黄牌提示（退出码 `0`）；请在独占算力/固定硬件环境复核：",
        ]
        for row in regressed:
            label = f'{row["profile"]} / {row["scenario"]} / {row["metric"]} ({row["unit"]})'
            a, b = ((row.get(v) or {}).get("p95") for v in ("baseline", "candidate"))
            lines.append(
                f'> - `{label}`：基线 P95 `{cell(a)}` → 当前 P95 `{cell(b)}` '
                f'（Δms `{cell(row.get("deltaMs"))}` · Δ% `{cell(row.get("deltaPct"))}%` · 阈值 {row.get("threshold", "—")}）'
            )
        lines.append("")

    header_status = "🟡 REGRESSION (WARN)" if warn_regression else STATUS[report["status"]]
    lines += [
        "# MangaAlpha 性能回归",
        "",
        f'规模 **{report["scale"]}** · {report["rounds"]} 轮 · {header_status}',
        "",
        "| 场景 / 指标 | 基线 P95 | 当前 P95 | Δms | Δ% | 阈值 | 状态 |",
        "| --- | ---: | ---: | ---: | ---: | --- | --- |",
    ]
    for row in report["metrics"]:
        label = f'{row["profile"]} / {row["scenario"]} / {row["metric"]} ({row["unit"]})'
        a, b = ((row.get(v) or {}).get("p95") for v in ("baseline", "candidate"))
        lines.append(f'| {label} | {cell(a)} | {cell(b)} | {cell(row["deltaMs"])} | '
                     f'{cell(row["deltaPct"])} | {row["threshold"]} | {STATUS[row["status"]]} |')
    lines += ["", "| 场景 / 指标 | 版本 | P50 | P95 | P99 | Max | 均值 |",
              "| --- | --- | ---: | ---: | ---: | ---: | ---: |"]
    for row in report["metrics"]:
        label = f'{row["profile"]} / {row["scenario"]} / {row["metric"]} ({row["unit"]})'
        for version in ("baseline", "candidate"):
            if row.get(version):
                values = " | ".join(cell(row[version].get(metric)) for metric in ("p50", "p95", "p99", "max", "mean"))
                lines.append(f"| {label} | {version} | {values} |")
    lines += ["", "| 场景 | 结构门禁 | 状态 |", "| --- | --- | --- |"]
    for gate in report["gates"]:
        problems = [f"{v} / {failure}" for v in ("baseline", "candidate")
                    for failure in gate.get(v, [])]
        lines.append(f'| {gate["profile"]} / {gate["scenario"]} | '
                     f'{", ".join(problems) or "—"} | {STATUS[gate["status"]]} |')
    return "\n".join(lines) + "\n"


def json_report(report):
    return json.dumps(report, ensure_ascii=False, indent=2, allow_nan=False) + "\n"


def process_env():
    system_keys = {
        "PATH", "HOME", "USERPROFILE", "SYSTEMROOT", "WINDIR", "SYSTEMDRIVE",
        "APPDATA", "LOCALAPPDATA", "TEMP", "TMP", "TMPDIR", "LANG", "LC_ALL",
        "LD_LIBRARY_PATH", "DYLD_LIBRARY_PATH", "XDG_CACHE_HOME", "XDG_RUNTIME_DIR",
        "PLAYWRIGHT_BROWSERS_PATH",
    }
    return {key: os.environ[key] for key in os.environ if key.upper() in system_keys}


@contextmanager
def driver_environment():
    # Playwright's driver copies os.environ when it launches its subprocess.
    # Pass the same system-only environment as Chromium and the Go binaries.
    previous = os.environ
    os.environ = process_env()
    try:
        yield
    finally:
        os.environ = previous


def stop_child(process):
    if process.poll() is None:
        process.terminate()
        try:
            process.wait(timeout=16)
        except subprocess.TimeoutExpired:
            process.kill()
            process.wait()


def regular_tree(directory):
    if directory.is_symlink() or not directory.is_dir():
        raise BenchError("invalid_fixture_directory")
    for root, directories, files in os.walk(directory):
        for name in directories + files:
            item = Path(root) / name
            if item.is_symlink() or not (item.is_file() or item.is_dir()):
                raise BenchError("invalid_fixture_entry")


def generate_fixture(args):
    cache = args.cache_dir.resolve()
    cache.mkdir(parents=True, exist_ok=True)
    root = cache / f"perfseed-v{FIXTURE_VERSION}-{args.scale}-{args.seed}"
    if not root.exists():
        with tempfile.TemporaryDirectory(prefix="fk115-perf-", dir=cache) as temporary:
            generated = Path(temporary) / "fixture"
            with serve_in_thread(generated / "archives") as dav:
                process = subprocess.Popen(
                    [str(args.perfseed_bin.resolve()), "--out-dir", str(generated),
                     "--scale", args.scale, "--seed", str(args.seed), "--webdav-url", dav.url],
                    stdin=subprocess.DEVNULL, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL,
                    env=process_env(), cwd=temporary,
                )
                try:
                    if process.wait():
                        raise BenchError("perfseed_failed")
                finally:
                    stop_child(process)
            if fixture_slots(generated).get("schemaVersion") != FIXTURE_VERSION:
                raise BenchError("perfseed_fixture_version_mismatch")
            try:
                generated.rename(root)
            except OSError:
                if not (root / "slots.json").is_file():
                    raise
    return root


def slot_value(slots, keys):
    for key in keys:
        value = slots.get(key)
        if isinstance(value, str) and value.strip():
            return value
    return None


def fixture_slots(root):
    for directory in ("data", "archives"):
        regular_tree(root / directory)
    manifest = root / "slots.json"
    if manifest.is_symlink() or not manifest.is_file() or not (root / "data" / DATABASE).is_file():
        raise BenchError("missing_fixture_files")
    raw = json.loads(manifest.read_text(encoding="utf-8"))
    slots = {**raw, **raw.get("slots", {})}
    if not all(slot_value(slots, (key,)) for key in (*SERIES.values(), *BOOKS.values())):
        raise BenchError("missing_catalog_slots")
    return slots


def tables_in(db):
    return {row[0] for row in db.execute("SELECT name FROM sqlite_master WHERE type='table'")}


def relocate_root(path, fixture):
    fixture = fixture.resolve()
    archives = (fixture / "archives").resolve()
    original = Path(path)
    parts = original.parts
    if not original.is_absolute():
        if parts and parts[0] in {"archives", "catalog"}:
            target = fixture.joinpath(*parts).resolve()
        else:
            target = archives.joinpath(*parts).resolve()
    else:
        matched = [i for i, p in enumerate(parts) if p in {"archives", "catalog"}]
        if not matched:
            raise BenchError("local_root_outside_fixture")
        target = fixture.joinpath(*parts[matched[-1]:]).resolve()
    if not target.is_relative_to(fixture):
        raise BenchError("local_root_outside_fixture")
    return str(target)


def cold_copy(fixture, run, dav_url, *, keep_seeded_caches=False):
    data = run / "data"
    shutil.copytree(fixture / "data", data, ignore=shutil.ignore_patterns("cache", "*-shm"))
    data.chmod(0o700)
    with closing(sqlite3.connect(data / DATABASE)) as db, db:
        # Older bundled Python SQLite versions cannot parse the aggregate
        # ORDER BY syntax used by Go's more recent SQLite builds.
        db.execute("PRAGMA writable_schema=ON")
        tables = tables_in(db)
        if "webdav_accounts" in tables:
            columns = {row[1] for row in db.execute("PRAGMA table_info(webdav_accounts)")}
            for column in columns & {"base_url", "url"}:
                db.execute(f"UPDATE webdav_accounts SET {column} = ?", (dav_url,))
        clear = {"downurl_cache"}
        if not keep_seeded_caches:
            clear.update(("zip_indexes", "cache_entries"))
        for name in tables & clear:
            db.execute(f"DELETE FROM {name}")
        for library, path in db.execute("SELECT id, root_path FROM libraries WHERE provider_type='local'").fetchall():
            db.execute("UPDATE libraries SET root_path=? WHERE id=?", (relocate_root(path, fixture), library))
        db.execute("""INSERT INTO settings(key,value,updated_at) VALUES('update_check_enabled','false','')
                      ON CONFLICT(key) DO UPDATE SET value=excluded.value""")
    return data


@contextmanager
def fixture_catalog(fixture):
    source = fixture / "data" / DATABASE
    wal = source.with_name(DATABASE + "-wal")
    if wal.is_file() and wal.stat().st_size:
        # Reading a WAL database can create a shared-memory sidecar. Open a
        # private DB/WAL copy so the cached fixture stays byte-for-byte intact.
        with tempfile.TemporaryDirectory(prefix="fk115-perf-") as temporary:
            target = Path(temporary) / DATABASE
            shutil.copyfile(source, target)
            shutil.copyfile(wal, target.with_name(wal.name))
            with closing(sqlite3.connect(target)) as db:
                yield db
    else:
        with closing(sqlite3.connect(source.as_uri() + "?mode=ro&immutable=1", uri=True)) as db:
            yield db


def asset_slots(fixture, slots):
    with fixture_catalog(fixture) as db:
        db.execute("PRAGMA writable_schema=ON")
        selected = {}
        query = """SELECT b.id,b.series_id,l.provider_type,b.name
                   FROM books b JOIN libraries l ON b.library_id=l.id"""
        for label, (provider, pages, suffix, keys) in ASSETS.items():
            book = slot_value(slots, keys)
            if book:
                row = db.execute(query + " WHERE b.id=?", (book,)).fetchone()
            else:
                pattern = "%synthetic%50p%.cbz" if suffix == ".cbz" else "%synthetic%.pdf"
                row = db.execute(query + """
                    WHERE l.provider_type=? AND lower(b.name) LIKE ?
                    ORDER BY b.id LIMIT 1""", (provider, pattern)).fetchone()
            if row and row[2] == provider and row[3].lower().endswith(suffix):
                selected[label] = (row[0], row[1], pages)
            elif book or label != "webdav":
                raise BenchError(f"missing_{label}_reader_slot")

        tags = [slot_value(slots, options) for options in (
            ("commonTag", "commonTagName", "hotTag"), ("rareTag", "rareTagName", "coldTag"),
        )]
        if not all(tags):
            tags_ranked = db.execute("""
                SELECT tag FROM series_tags GROUP BY tag ORDER BY count(*) DESC, tag
            """).fetchall()
            if len(tags_ranked) < 2:
                raise BenchError("missing_tag_slots")
            tags[0] = tags[0] or tags_ranked[0][0]
            tags[1] = tags[1] or tags_ranked[-1][0]
        search = slot_value(slots, ("ftsQuery", "searchQuery", "ftsTerm", "searchTerm"))
        if not search:
            row = db.execute("SELECT name FROM series WHERE id=?", (slots["bigSeriesId"],)).fetchone()
            search = row[0] if row else None
        if not search:
            raise BenchError("missing_search_slot")
    return selected, tags, search


class NoRedirect(HTTPRedirectHandler):
    def redirect_request(self, req, fp, code, msg, headers, newurl):
        return None


@contextmanager
def run_server(binary, data, timeout):
    start = time.perf_counter()
    readiness = build_opener(ProxyHandler({}), NoRedirect())
    log = data.parent / "server.log"
    with log.open("wb") as output, log.open("rb") as reader:
        process = subprocess.Popen(
            [str(binary.resolve()), "--host=127.0.0.1", "--port=0", f"--data-dir={data}",
             "--open-browser=false", "--no-tray"],
            stdin=subprocess.DEVNULL, stdout=output, stderr=subprocess.STDOUT,
            cwd=data.parent, env=process_env(),
        )
        try:
            port = None
            health_ready = False
            pending = b""
            while elapsed(start) < timeout * 1000:
                if process.poll() is not None:
                    raise BenchError("server_exited")
                if port is None:
                    pending += reader.read(65536)
                    lines = pending.split(b"\n")
                    pending = lines.pop()
                    for line in lines:
                        match = re.search(rb'msg="server listening" address=127\.0\.0\.1:(\d+)', line)
                        if match:
                            port = int(match[1])
                            break
                if port:
                    origin = f"http://127.0.0.1:{port}"
                    if not health_ready:
                        try:
                            with readiness.open(origin + "/health", timeout=2) as response:
                                if response.status == 200:
                                    payload = json.load(response)
                                    if isinstance(payload, dict) and not payload.get("upgrading"):
                                        health_ready = True
                        except URLError as error:
                            if getattr(error, "code", 0) >= 500:
                                raise BenchError("http_5xx") from None
                        except TimeoutError:
                            pass
                    if health_ready:
                        try:
                            with readiness.open(origin + "/admin/api/auth/status", timeout=2) as response:
                                if response.status == 200 and "claimed" in json.load(response):
                                    break
                        except URLError as error:
                            if getattr(error, "code", 0) >= 500:
                                raise BenchError("http_5xx") from None
                        except TimeoutError:
                            pass
                time.sleep(0.05)
            else:
                raise BenchError("server_readiness_timeout")
            yield origin, elapsed(start)
        finally:
            stop_child(process)


class Network:
    """CDP measurements. Request URLs and headers never leave this object."""

    def __init__(self, context, page, origin, profile):
        self.address = urlsplit(origin).netloc
        self.requests = {}
        self.entries = []
        self.active = set()
        self.total_5xx = 0
        cdp = context.new_cdp_session(page)
        cdp.on("Network.requestWillBeSent", self.started)
        cdp.on("Network.responseReceived", self.response)
        cdp.on("Network.loadingFinished", self.finished)
        cdp.on("Network.loadingFailed", self.failed)
        cdp.send("Network.enable")
        latency, down, up = PROFILES[profile]
        cdp.send("Network.emulateNetworkConditions", {
            "offline": False, "latency": latency,
            "downloadThroughput": down, "uploadThroughput": up,
        })

    def started(self, event):
        request_id = event["requestId"]
        url = urlsplit(event["request"]["url"])
        if url.netloc != self.address:
            return
        previous = self.requests.get(request_id)
        redirect = event.get("redirectResponse")
        if previous is not None and redirect is not None:
            previous["status"] = redirect["status"]
            previous["bytes"] = int(redirect.get("encodedDataLength", 0))
        record = {
            "path": url.path, "start": event["timestamp"],
            "status": 0, "bytes": 0, "low": False, "ms": None,
        }
        self.requests[request_id] = record
        self.entries.append(record)
        # Chromium can omit loadingFinished for keepalive progress writes
        # after the source document is gone. They still count as requests.
        background = (
            (url.path.endswith("/read-progress") or url.path.endswith("/read-progress/beacon"))
            and event["request"]["method"] != "GET"
        )
        if not background and event.get("type") not in ("EventSource", "WebSocket") and not url.path.endswith("/sse"):
            self.active.add(request_id)

    def response(self, event):
        record = self.requests.get(event["requestId"])
        if record is not None:
            response = event["response"]
            record["status"] = response["status"]
            self.total_5xx += int(record["status"] >= 500)
            record["low"] = any(k.lower() == LOW_HEADER and str(v) == "1"
                                for k, v in response["headers"].items())

    def failed(self, event):
        request_id = event["requestId"]
        self.active.discard(request_id)
        self.requests.pop(request_id, None)

    def finished(self, event):
        request_id = event["requestId"]
        self.active.discard(request_id)
        record = self.requests.pop(request_id, None)
        if record is not None:
            record["bytes"] = int(event["encodedDataLength"])
            record["ms"] = max(0, (event["timestamp"] - record["start"]) * 1000)

    def idle(self, page, timeout):
        # Ignore open SSE streams and let deferred DOM-triggered requests start.
        deadline = time.monotonic() + timeout
        last_count = -1
        while time.monotonic() < deadline:
            count = len(self.entries)
            if count == last_count and not self.active:
                return True
            last_count = count
            page.wait_for_timeout(35)
        return False

    def clear(self):
        self.entries.clear()
        self.active.clear()

    def counters(self):
        entries = self.entries
        api = [r for r in entries if r["path"].startswith(API)]
        return {"requestCount": len(entries), "responseBytes": sum(r["bytes"] for r in entries),
                "apiRequestCount": len(api), "apiResponseBytes": sum(r["bytes"] for r in api),
                "http5xxCount": sum(r["status"] >= 500 for r in entries)}

    def for_path(self, *paths):
        return [r for r in self.entries if r["path"] in paths]


class Session:
    def __init__(self, browser, origin, profile, timeout):
        self.context = browser.new_context(
            base_url=origin, viewport={"width": 1100, "height": 800},
            service_workers="block", reduced_motion="reduce",
        )
        self.context.set_default_timeout(timeout * 1000)
        try:
            self.page = self.context.new_page()
            self.network = Network(self.context, self.page, origin, profile)
        except BaseException:
            self.context.close()
            raise
        self.headers = {"Origin": origin, "X-FK115-UI": "1"}
        self.timeout = timeout

    def goto(self, path):
        self.page.goto(path, wait_until="commit")

    def call(self, path, method="GET", data=None):
        response = self.context.request.fetch(
            path, method=method, data=data, headers=self.headers, timeout=API_TIMEOUT,
            max_redirects=0,
        )
        try:
            if response.status >= 500:
                raise BenchError("http_5xx")
            if not response.ok:
                raise BenchError("fixture_api_rejected")
            return response.json() if response.status != 204 else None
        finally:
            response.dispose()

    def login(self, slots):
        if self.call("/admin/api/auth/status")["claimed"]:
            auth = slots.get("auth") or slots.get("credentials", {}).get("admin") or {}
            username = auth.get("username") or slots.get("adminUsername")
            password = auth.get("password") or slots.get("adminPassword")
            if not username or not password:
                raise BenchError("missing_synthetic_login")
            self.call("/admin/api/auth/login", "POST", {"username": username, "password": password})
        else:
            self.call("/admin/api/auth/setup", "POST", {
                "username": "perf-fixture", "password": secrets.token_urlsafe(24),
            })
        status = self.call("/admin/api/auth/status")
        if not status["authenticated"]:
            raise BenchError("synthetic_login_failed")
        self.headers["X-FK115-User-Id"] = status["userId"]

    def settings(self, settings):
        self.call("/api/v1/client-settings/user", "PATCH", settings)


class Phase:
    def __init__(self):
        self.timings = []
        self.counters = {}
        self.failures = []
        self.api_paths = ()
        self.api_metric = "api_response"

    def timing(self, metric, *samples, kind="browser"):
        self.timings.append((metric, kind, "ms", samples))

    def image_response(self, records, low):
        successful = [r for r in records if 200 <= r["status"] < 300 and r["ms"] is not None]
        if not successful:
            self.failures.append("missing_page_image_response")
            return 0
        if low and not successful[-1]["low"]:
            self.failures.append("low_bandwidth_header")
        return sum(r["bytes"] for r in successful)


@contextmanager
def measure(session, dav, results, key, error_type, browsing=False):
    network, page = session.network, session.page
    network.clear()
    dav.reset()
    phase = Phase()
    try:
        yield phase
    except BenchError as error:
        phase.failures.append(str(error))
    except error_type:
        phase.failures.append("browser_endpoint_failed")
    finally:
        if not page.is_closed():
            try:
                if not network.idle(page, session.timeout):
                    phase.failures.append("network_drain_timeout")
            except error_type:
                phase.failures.append("browser_endpoint_failed")
        counts = network.counters()
        stats = dav.snapshot()
        phase.failures.extend(structural_gate(stats, counts["http5xxCount"], browsing))
        api_times = [r["ms"] for r in network.for_path(*phase.api_paths)
                     if r["ms"] is not None and 200 <= r["status"] < 300]
        if api_times:
            phase.timing(phase.api_metric, *api_times, kind="api")
        if phase.api_paths and not api_times:
            phase.failures.append("missing_api_response")
        phase.counters = {**counts, **stats}
        results.record(*key, phase.timings, phase.counters, phase.failures)


def encoded(value):
    return quote(value, safe="")


def css_attr_value(value):
    return (
        str(value)
        .replace("\\", "\\\\")
        .replace('"', '\\"')
        .replace("\n", "\\a ")
        .replace("\r", "\\d ")
    )


def query(path, **params):
    return path + "?" + urlencode(params)


def wait_cover(page):
    cover = page.locator("#series-cover-img")
    cover.wait_for()
    if not cover.evaluate("async img => { await img.decode(); return img.naturalWidth > 0; }"):
        raise BenchError("invalid_series_cover")


def configure_shelf(session, slots):
    settings = {
        f"webui.{key}": {"value": value} for key, value in {
            "shelf.infiniteScroll": "0", "shelf.pageSize": "36",
            "home.continueSize": "8", "home.updatedSize": "18", "home.addedSize": "12",
        }.items()
    }
    session.settings(settings)
    session.call(f'/api/v1/books/{encoded(slots["firstBookId"])}/read-progress',
                 "PATCH", {"page": 1, "completed": False})


def warm_catalog(session, search):
    # Synchronous requests on the same account exercise FTS and common shelf
    # query shapes before measuring the browser. The browser cache is still cold.
    start = time.perf_counter()
    for path in ("/api/v1/libraries", "/api/v1/tags", "/api/v1/genres", "/api/v1/publishers"):
        session.call(path)
    for opt_path in ("/admin/api/bookshelf/tags", "/admin/api/bookshelf/genres"):
        try:
            session.call(opt_path)
        except Exception:
            pass
    shelf = None
    for path in SHELF:
        for sort, size in (("lastModifiedDate,desc", 36), ("lastModifiedDate,desc", 18),
                           ("createdDate,desc", 12), ("lastModifiedDate,desc", 26),
                           ("createdDate,desc", 20), ("lastModifiedDate,desc", 28),
                           ("createdDate,desc", 22)):
            params = {"size": size, "sort": sort, "page": 0}
            if path == SHELF[1]:
                params["merge_bangumi"] = 1
            shelf_data = session.call(query(path, **params))
            if path == SHELF[0] and size == 36:
                shelf = shelf_data
    session.call(query(SHELF[0], search=search, size=1))
    for size in (8, 12, 16):
        session.call(f"/admin/api/bookshelf/continue-reading?size={size}&merge_bangumi=1")
    return elapsed(start), int(shelf["totalPages"])


def home_scene(session, phase):
    page = session.page
    page.add_init_script("""(() => {
        if (location.pathname !== '/') return;
        const selectors = ['#home-continue a[href^="/series/"]',
            '#home-updated a[href^="/series/"]', '#home-added a[href^="/series/"]'];
        window.__perfHome = {};
        const observe = () => {
            const elements = selectors.map(s => document.querySelector(s));
            if (!window.__perfHome.card && elements.some(a => a && a.getClientRects().length
                && !a.closest('[inert]') && getComputedStyle(a).pointerEvents !== 'none')) {
                window.__perfHome.card = performance.now();
            }
            if (elements.every(Boolean) && !window.__perfHome.ready) {
                window.__perfHome.ready = performance.now();
                observer.disconnect();
            }
        };
        const observer = new MutationObserver(observe);
        observer.observe(document, { childList: true, subtree: true });
    })();""")
    session.goto("/")
    page.wait_for_function("""() => window.__perfHome?.ready
        && performance.getEntriesByName('first-contentful-paint').length""")
    home = page.evaluate("""() => ({...window.__perfHome,
        fcp: performance.getEntriesByName('first-contentful-paint')[0].startTime})""")
    phase.timing("first_contentful_paint", home["fcp"])
    phase.timing("first_clickable_card", home["card"])
    phase.timing("all_sections_ready", home["ready"])
    phase.api_paths = SHELF


def shelf_scene(session, phase, path="/libraries", action=None, **expected):
    phase.api_paths = SHELF
    page = session.page
    start = time.perf_counter()
    def matches(response):
        url = urlsplit(response.url)
        params = parse_qs(url.query)
        return url.path in SHELF and all(params.get(key) == [str(value)]
                                         for key, value in expected.items())

    with page.expect_response(matches):
        if action is None:
            session.goto(path)
        else:
            action()
    page.locator(CARDS).first.wait_for()
    phase.timing("first_batch_visible", elapsed(start))


def book_ready(page):
    page.locator(".detail-hero h1").wait_for()
    link = page.locator('.detail-cta a[href^="/reader/"]').first
    link.wait_for()
    return link


def admin_suite(session, dav, results, profile, version, number, error_type):
    page = session.page
    # These render targets cover v3.7.0, v3.8.0 and v4.x candidates.
    for name, route, api_path, ready in (
        ("overview", "/admin", "/admin/api/status", ".stat-grid .stat-box .v"),
        ("settings", "/admin?tab=settings", "/admin/api/cache",
         '.stat-box:has([data-clear-cache="range"]) .v'),
        ("libraries", "/admin?tab=libraries", "/admin/api/libraries", "input[data-lib-select]"),
        ("jobs", "/admin?tab=jobs", "/admin/api/scans", ":is(#job-sec-scans, #jobs-scan-card)"),
    ):
        key = (profile, f"admin.{name}", version, number)
        with measure(session, dav, results, key, error_type, browsing=True) as phase:
            phase.api_paths = (api_path,)
            start = time.perf_counter()
            with page.expect_response(lambda res: urlsplit(res.url).path == api_path) as captured:
                session.goto(route)
            if not captured.value.ok:
                raise BenchError("admin_api_rejected")
            rendered = page.locator(f"#admin-tab-body {ready}")
            rendered.first.wait_for()
            phase.timing(f"{name}_visible", elapsed(start))
            if name == "overview":
                stats = rendered.all_inner_texts()
                if not stats or not all(text.strip() for text in stats):
                    raise BenchError("empty_admin_overview_stats")


def browse_suite(session, dav, results, profile, version, number, slots, tags, search, error_type):
    page = session.page

    def stage(scene):
        return measure(session, dav, results, (profile, scene, version, number), error_type, browsing=True)

    with stage("startup.warmup") as warmup:
        configure_shelf(session, slots)
        warm_ms, last_page = warm_catalog(session, search)
        warmup.timing("warmup", warm_ms, kind="startup")
    if warmup.failures:
        return
    with stage("home") as phase:
        home_scene(session, phase)
    with stage("libraries.open") as phase:
        shelf_scene(session, phase)
    for label, tag in zip(("common_tag", "rare_tag"), tags):
        # Reset to an unfiltered /libraries view before each tag benchmark so
        # multi-select tag_all filters never stack across rounds.
        current_params = parse_qs(urlsplit(page.url).query)
        if not page.locator("#f-tag").count() or "tag_all" in current_params or "tag" in current_params:
            session.goto("/libraries")
            page.locator(CARDS).first.wait_for()
        if page.locator("#filter-advanced-panel").is_hidden():
            page.locator("#f-adv-toggle").click()
        tag_el = page.locator("#f-tag")
        tag_name = tag_el.evaluate("el => el.tagName")
        if tag_name == "SELECT":
            page.wait_for_function("document.getElementById('f-tag')?.disabled === false")
            options = tag_el.evaluate("el => Array.from(el.options, option => option.value)")

            def select_tag():
                # Both versions apply select changes without a separate submit.
                page.locator("#f-tag").select_option(tag)

            with stage(f"libraries.{label}") as phase:
                if tag in options and tag_el.input_value() != tag:
                    shelf_scene(session, phase, action=select_tag, tag=tag)
                else:
                    shelf_scene(session, phase, query("/libraries", tag=tag), tag=tag)
        else:
            tag_el.click()
            popover = page.locator('.tax-picker-popover[data-tax-picker="tags"]')
            popover.wait_for()
            popover.locator(".tax-picker-item, .tax-picker-error").first.wait_for()
            exact_selector = f'.tax-picker-item[data-tax-name="{css_attr_value(tag)}"]'
            row = popover.locator(exact_selector)
            if not row.count():
                search_input = popover.locator(".tax-picker-search")
                with page.expect_response(
                    lambda res: urlsplit(res.url).path == "/admin/api/bookshelf/tags" and "q=" in res.url
                ) as captured:
                    search_input.fill(tag)
                search_payload = captured.value.json() if captured.value.ok else None
                if not captured.value.ok or (isinstance(search_payload, dict) and search_payload.get("items")):
                    popover.locator(".tax-picker-item, .tax-picker-error").first.wait_for()
                row = popover.locator(exact_selector)
            with stage(f"libraries.{label}") as phase:
                if row.count():
                    shelf_scene(
                        session,
                        phase,
                        action=lambda: row.first.locator('button.tax-picker-inc[data-tax-act="include"]').click(),
                        tag_all=tag,
                    )
                else:
                    shelf_scene(session, phase, query("/libraries", tag_all=tag), tag_all=tag)
    with stage("libraries.before_fts"):
        session.goto("/libraries")
        page.locator(CARDS).first.wait_for()
        page.locator("#f-q").fill(search)
    with stage("libraries.fts") as phase:
        shelf_scene(session, phase, action=lambda: page.locator("#f-apply").click(), search=search)
    with stage("libraries.before_paging"):
        session.goto("/libraries")
        page.locator(CARDS).first.wait_for()
    with stage("libraries.deep_page") as phase:
        index = min(slots.get("deepPage", 999), last_page - 1)
        if index < 1:
            results.skip(profile, "libraries.deep_page", version)
        elif page.locator("#pg-input-top").count():
            page.locator("#pg-input-top").fill(str(index + 1))
            shelf_scene(session, phase, action=lambda: page.locator("#pg-input-top").press("Enter"), page=index)
        else:
            shelf_scene(session, phase, query("/libraries", page=index), page=index)
    for label, slot in SERIES.items():
        series_id = encoded(slots[slot])
        with stage(f"series.{label}") as phase:
            phase.api_paths = (f"/admin/api/series/{series_id}/detail",)
            start = time.perf_counter()
            session.goto(f"/series/{series_id}")
            page.locator("#page-content .spinner").first.wait_for(state="hidden")
            end = '#series-actions a[href^="/reader/"]' if label == "oneshot" else (
                '#series-books-body a[href^="/book/"], #series-books-body a[href^="/reader/"]')
            page.locator(end).first.wait_for()
            phase.timing("details_visible", elapsed(start))
            wait_cover(page)
            phase.timing("cover_decoded", elapsed(start))
    for label, slot in BOOKS.items():
        book_id = encoded(slots[slot])
        with stage(f"book.{label}") as phase:
            detail = f"/admin/api/books/{book_id}/detail"
            phase.api_paths = (detail,)
            start = time.perf_counter()
            with page.expect_response(lambda res: urlsplit(res.url).path == detail) as captured:
                session.goto(f"/book/{book_id}")
            book_ready(page)
            payload = captured.value.json()
            for field in ("previousBookId", "nextBookId"):
                if payload.get(field):
                    href = f'/book/{encoded(payload[field])}'
                    page.locator(f'.detail-cta a[href="{href}"]').wait_for()
                elif (label, field) in (("first", "nextBookId"), ("mid", "previousBookId"),
                                       ("mid", "nextBookId"), ("last", "previousBookId")):
                    raise BenchError("missing_adjacent_volume")
            phase.timing("details_visible", elapsed(start))


def configure_reader(session, low, version):
    prefs = session.call("/admin/api/me").get("preferences", {})
    if "lowBandwidthEffective" not in prefs:
        if version == "baseline":
            return not low
        raise BenchError("low_bandwidth_header")
    preferences = session.call("/admin/api/me/preferences", "PUT", {"lowBandwidthMode": low})
    if preferences["preferences"]["lowBandwidthEffective"] != low:
        raise BenchError("low_bandwidth_preference")
    return True


def prepare_reader(session, book, series):
    # The upstream reader uses single-page LTR to make the same key press
    # advance exactly one page on both revisions.
    session.settings({f"webui.reader.series.{series}": {"changes": {
        "webUI_readingMode": "0", "webUI_readingDirection": "0",
        "webUI_shouldUseAutoWebtoonMode": "false", "webUI_progressBarPosition": "1",
        "webUI_progressBarPositionAutoVertical": "false",
    }}})
    session.call(f"/api/v1/books/{encoded(book)}/read-progress", "DELETE")
    session.goto(f"/book/{encoded(book)}")
    return book_ready(session.page)


def reader_image(page, number):
    image = page.wait_for_function("""number => {
        return [...document.images].find(image => {
            const r = image.getBoundingClientRect();
            return image.alt === 'Page #' + number && image.naturalWidth > 0
                && r.width && r.height && r.right > 0 && r.left < innerWidth
                && r.bottom > 0 && r.top < innerHeight && image.checkVisibility();
        }) || null;
    }""", arg=number)
    try:
        decoded = image.evaluate("""async (img, number) => {
            await img.decode();
            return img.isConnected && img.alt === 'Page #' + number && img.naturalWidth > 0;
        }""", number)
        if not decoded:
            raise BenchError("reader_image_replaced")
    finally:
        image.dispose()


def jump_position(page, number, total):
    # With the desktop progress bar expanded, the total-page label is the
    # sibling of the slot track. Click the middle of the desired slot.
    page.mouse.move(550, 790)
    track = page.get_by_text(str(total), exact=True).last.locator(
        "xpath=preceding-sibling::*[1]/*[1]")
    track.wait_for()
    return track.evaluate("""(el, [number, total]) => {
        const r = el.getBoundingClientRect();
        const css = getComputedStyle(el);
        const left = parseFloat(css.paddingLeft);
        const width = r.width - left - parseFloat(css.paddingRight);
        return [r.left + left + width * (number - 0.5) / total, r.top + r.height / 2];
    }""", [number, total])


def reader_suite(session, dav, results, profile, version, number, assets, low, original, error_type):
    if not configure_reader(session, low, version):
        for label in ("local", "webdav"):
            if label in assets:
                for name in ("cold", "turns"):
                    results.skip(profile, f"reader.{label}.low.{name}", version)
        return
    page, network = session.page, session.network
    for label, (book, series, total) in assets.items():
        if low and label == "pdf":
            continue
        mode = "low" if low else "original"
        prefix = f"reader.{label}.{mode}"

        def stage(name, browsing=False):
            return measure(session, dav, results, (profile, prefix + "." + name, version, number),
                           error_type, browsing)

        book_path = f"/api/v1/books/{encoded(book)}/pages"
        with stage("entry", browsing=True) as entry:
            link = prepare_reader(session, book, series)
        if entry.failures:
            continue
        with stage("cold") as cold:
            cold.api_paths = (book_path,)
            cold.api_metric = "page_index_api"
            start = time.perf_counter()
            with page.expect_response(lambda res: urlsplit(res.url).path == book_path) as pages:
                link.click()
            reader_image(page, 1)
            cold.timing("first_image_decoded", elapsed(start))
            if len(pages.value.json()) != total:
                raise BenchError("unexpected_reader_page_count")
        if cold.failures:
            continue
        cold_bytes = cold.image_response(network.for_path(f"{book_path}/1"), low)
        unseen = not network.for_path(f"{book_path}/35")
        prefetched = {n: network.for_path(f"{book_path}/{n}") for n in range(2, 12)}
        if label == "webdav" and not cold.counters["rangeBytes"]:
            cold.failures.append("missing_cold_webdav_range")
        check_image_bytes(results, profile, prefix + ".cold", version, number, low, label,
                          original, cold, cold_bytes)
        if label == "pdf":
            continue

        with stage("turns") as turns:
            times = []
            for target in range(2, 12):
                start = time.perf_counter()
                page.keyboard.press("ArrowRight")
                reader_image(page, target)
                times.append(elapsed(start))
            turns.timing("page_visible", *times)
        if turns.failures:
            continue
        # Some of pages 2–11 are prefetched before their keypress, including
        # during the preceding cold window. Keep headers and bytes for those.
        turn_bytes = 0
        for target in range(2, 12):
            records = prefetched[target] + network.for_path(f"{book_path}/{target}")
            turn_bytes += turns.image_response(records, low)
        check_image_bytes(results, profile, prefix + ".turns", version, number, low, label,
                          original, turns, turn_bytes, window="turns")
        unseen = unseen and not network.for_path(f"{book_path}/35")
        if not low:
            with stage("jump") as jump:
                if not unseen:
                    raise BenchError("jump_page_already_requested")
                position = jump_position(page, 35, total)
                start = time.perf_counter()
                with page.expect_request(lambda req: urlsplit(req.url).path == f"{book_path}/35"):
                    page.mouse.click(*position)
                reader_image(page, 35)
                jump.timing("jump_image_decoded", elapsed(start))


def check_image_bytes(results, profile, scene, version, number, low, label,
                      originals, phase, size, window="cold"):
    key = (label, window)
    if low and key in originals:
        if size > originals[key] * (1 - MIN_SAVINGS):
            phase.failures.append("insufficient_low_bandwidth_savings")
    if not low:
        originals[key] = size
    results.record(profile, scene, version, number, [], {"pageImageBytes": size}, phase.failures)


def run_version(browser, args, fixtures, dav, results, profile, version, number, error_type):
    fixture, slots, assets, tags, search = fixtures
    binary = args.candidate_binary if version == "candidate" else args.baseline_binary
    original = {}
    dav.configure(PROFILES[profile][0])
    if "webdav" not in assets:
        results.skip(profile, "reader.webdav", version)
    for low in (False, True):
        startup_scene = "startup.low" if low else "startup"
        try:
            with tempfile.TemporaryDirectory(prefix="fk115-perf-") as directory:
                dav.reset()
                run = Path(directory)
                # The v2 seed includes indexes and cache statistics only for
                # catalog volumes. Reader assets start with no index or pages.
                data = cold_copy(fixture, run, dav.url,
                                 keep_seeded_caches=slots.get("schemaVersion", 0) >= FIXTURE_VERSION)
                executable = run / ("server.exe" if os.name == "nt" else "server")
                shutil.copy2(binary, executable)
                with run_server(executable, data, args.startup_timeout) as (origin, startup_ms):
                    results.record(profile, startup_scene, version, number,
                                   [("readiness", "startup", "ms", [startup_ms])])
                    session = Session(browser, origin, profile, args.timeout)
                    try:
                        session.login(slots)
                        if not low:
                            admin_suite(session, dav, results, profile, version, number, error_type)
                            browse_suite(session, dav, results, profile, version, number,
                                         slots, tags, search, error_type)
                        reader_suite(session, dav, results, profile, version, number,
                                     assets, low, original, error_type)
                    finally:
                        if session.network.total_5xx:
                            results.record(profile, "http", version, number, [], failures=["http_5xx"])
                        session.context.close()
        except BenchError as error:
            results.record(profile, startup_scene, version, number, [], failures=[str(error)])
        except error_type:
            results.record(profile, startup_scene, version, number, [], failures=["browser_setup_failed"])
        except (OSError, ValueError, sqlite3.Error, KeyError, TypeError):
            results.record(profile, startup_scene, version, number, [], failures=["fixture_or_server_setup_failed"])


def positive(value):
    value = int(value)
    if value <= 0:
        raise argparse.ArgumentTypeError("must be positive")
    return value


def profiles(value):
    names = value.split(",")
    if not names or len(names) != len(set(names)) or any(name not in PROFILES for name in names):
        raise argparse.ArgumentTypeError("use lan, wan, or lan,wan")
    return names


def arguments(argv=None):
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--candidate-binary", type=Path, required=True)
    parser.add_argument("--baseline-binary", type=Path)
    source = parser.add_mutually_exclusive_group(required=True)
    source.add_argument("--fixture-dir", type=Path)
    source.add_argument("--scale", choices=SCALES)
    parser.add_argument("--seed", type=int, default=20261203)
    parser.add_argument("--cache-dir", type=Path)
    parser.add_argument("--perfseed-bin", type=Path)
    parser.add_argument("--profiles", type=profiles, default=["lan", "wan"])
    parser.add_argument("--rounds", type=positive, default=3)
    parser.add_argument("--timeout", type=positive, default=60, help="browser step timeout, seconds")
    parser.add_argument("--startup-timeout", type=positive, default=180, help="server readiness timeout, seconds")
    parser.add_argument("--out-json", type=Path)
    parser.add_argument("--out-md", type=Path)
    parser.add_argument(
        "--timing-regression-policy",
        choices=("fail", "warn"),
        default="fail",
        help="how to handle timing-only REGRESSION when all structural gates pass (default: fail)",
    )
    args = parser.parse_args(argv)
    if args.scale and (not args.perfseed_bin or not args.cache_dir):
        parser.error("--scale requires --cache-dir and --perfseed-bin")
    return args


def benchmark(args):
    try:
        from playwright.sync_api import Error as BrowserError, sync_playwright
    except ImportError:
        raise BenchError("playwright_unavailable_use_playwright_python") from None

    for binary in (args.candidate_binary, args.baseline_binary, args.perfseed_bin):
        if binary and (not binary.is_file() or (os.name == "posix" and not os.access(binary, os.X_OK))):
            raise BenchError("invalid_executable")
    root = args.fixture_dir.resolve() if args.fixture_dir else generate_fixture(args)
    slots = fixture_slots(root)
    fixture = (root, slots, *asset_slots(root, slots))
    scale = slots.get("scale", args.scale)
    if not isinstance(scale, str) or scale not in SCALES:
        scale = "fixture"
    results = Results()
    compare = args.baseline_binary is not None
    with ExitStack() as stack:
        dav = stack.enter_context(serve_in_thread(root / "archives"))
        with driver_environment():
            playwright = stack.enter_context(sync_playwright())
        browser = playwright.chromium.launch(
            args=["--no-proxy-server", "--disable-background-networking"], env=process_env(),
        )
        stack.callback(browser.close)
        for number, versions in run_order(args.rounds, compare):
            for profile in args.profiles:
                for version in versions:
                    run_version(browser, args, fixture, dav, results, profile, version, number, BrowserError)
    return results.report(scale, args.rounds, compare)


def main(argv=None):
    def stop(signum, _frame):
        # Let the active ExitStack and process finally blocks complete.
        signal.signal(signal.SIGINT, signal.SIG_IGN)
        signal.signal(signal.SIGTERM, signal.SIG_IGN)
        raise Interrupted(signum)

    args = arguments(argv)
    for signum in (signal.SIGINT, signal.SIGTERM):
        signal.signal(signum, stop)
    try:
        report = benchmark(args)
        rendered = markdown_report(report, timing_regression_policy=args.timing_regression_policy)
        if args.out_json:
            args.out_json.write_text(json_report(report), encoding="utf-8")
        if args.out_md:
            args.out_md.write_text(rendered, encoding="utf-8")
        else:
            print(rendered, end="")
        return exit_code_for_report(report, args.timing_regression_policy)
    except Interrupted as stopped:
        return 128 + stopped.args[0]
    except BenchError as error:
        print(f"FAIL ({error})", file=sys.stderr)
        return 1
    except Exception:
        # Playwright, OS and SQLite errors can include paths, URLs or headers.
        print("FAIL (benchmark_setup_or_report_error)", file=sys.stderr)
        return 1


if __name__ == "__main__":
    raise SystemExit(main())
