"""Temporary MangaAlpha Go server build/lifecycle management and fixture seeding."""

from __future__ import annotations

import http.cookiejar
import json
import os
from pathlib import Path
import shutil
import socket
import stat
import subprocess
import tempfile
import time
from typing import Callable
from urllib.error import HTTPError
import urllib.request
from zipfile import ZIP_STORED, ZipFile

from .adb import run_cmd
from .png_io import make_comic_page_png


def find_free_port() -> int:
    with socket.socket(socket.AF_INET, socket.SOCK_STREAM) as s:
        s.bind(("0.0.0.0", 0))
        return s.getsockname()[1]


def choose_temp_base() -> str:
    tmpdir = (os.environ.get("TMPDIR") or "").strip()
    if tmpdir:
        return tmpdir
    if os.path.isdir("/dev/shm") and os.access("/dev/shm", os.W_OK):
        return "/dev/shm"
    return "/tmp"


def dir_allows_exec(directory: Path) -> bool:
    probe_path: Path | None = None
    try:
        fd, name = tempfile.mkstemp(prefix=".exec-probe.", dir=str(directory))
        probe_path = Path(name)
        with os.fdopen(fd, "w", encoding="utf-8") as fh:
            fh.write("#!/bin/sh\nexit 0\n")
        os.chmod(probe_path, stat.S_IRWXU)
        if not os.access(probe_path, os.X_OK):
            return False
        res = subprocess.run([str(probe_path)], stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL, check=False)
        return res.returncode == 0
    except OSError:
        return False
    finally:
        if probe_path is not None:
            try:
                probe_path.unlink(missing_ok=True)
            except OSError:
                pass


def ensure_server_binary(
    server_bin_arg: str,
    repo_root: Path,
    exec_dir: Path,
    *,
    log_fn: Callable[[str], None] | None = None,
) -> Path:
    if (server_bin_arg or "").strip():
        p = Path(server_bin_arg).expanduser().resolve()
        if not p.is_file():
            raise RuntimeError(f"--server-bin file not found: {p}")
        if not os.access(p, os.X_OK):
            raise RuntimeError(
                f"--server-bin is not executable (check chmod +x and ensure it is not on a noexec mount such as /dev/shm): {p}"
            )
        return p
    if not shutil.which("go"):
        raise RuntimeError("--server-bin not provided and 'go' not found in PATH.")
    built = exec_dir / "mangaalpha"
    if log_fn is not None:
        log_fn(f"Building temporary mangaalpha server into {built} ...")
    env = dict(os.environ, CGO_ENABLED="0")
    run_cmd(
        ["go", "build", "-o", str(built), "./cmd/server"],
        cwd=str(repo_root),
        env=env,
        timeout=180,
        check=True,
    )
    return built


def resolve_git_short_commit(repo_root: Path, explicit_sha: str | None = None) -> str:
    if explicit_sha and explicit_sha.strip():
        return explicit_sha.strip()
    env_sha = (os.environ.get("MA_GIT_COMMIT_SHA") or "").strip()
    if env_sha:
        return env_sha
    try:
        out = subprocess.check_output(
            ["git", "-C", str(repo_root), "rev-parse", "--short", "HEAD"],
            stderr=subprocess.DEVNULL,
            timeout=5,
        )
        return out.decode("utf-8", errors="replace").strip() or "unknown"
    except Exception:
        return "unknown"


def http_json(
    opener,
    base_url: str,
    method: str,
    path: str,
    body=None,
    user_id: str = "",
    timeout: float = 20.0,
):
    data = json.dumps(body).encode("utf-8") if body is not None else None
    headers = {
        "Origin": base_url,
        "X-FK115-UI": "1",
    }
    if user_id:
        headers["X-FK115-User-Id"] = user_id
    if data is not None:
        headers["Content-Type"] = "application/json"
    req = urllib.request.Request(base_url + path, data=data, headers=headers, method=method)
    try:
        with opener.open(req, timeout=timeout) as resp:
            raw = resp.read().decode("utf-8", errors="replace")
            if resp.status == 204 or not raw.strip():
                return None
            return json.loads(raw)
    except HTTPError as err:
        detail = err.read().decode("utf-8", errors="replace")
        raise RuntimeError(f"HTTP {err.code} on {method} {path}: {detail}") from err


def wait_server_health(base_url: str, server_proc, timeout_sec: float = 25.0) -> None:
    deadline = time.monotonic() + timeout_sec
    last_err = ""
    while time.monotonic() < deadline:
        if server_proc.poll() is not None:
            raise RuntimeError(f"Temporary mangaalpha server exited prematurely with code {server_proc.returncode}")
        try:
            with urllib.request.urlopen(base_url + "/health", timeout=2.0) as resp:
                if resp.status == 200:
                    return
        except Exception as err:
            last_err = str(err)
        time.sleep(0.25)
    raise RuntimeError(f"Server did not become healthy at {base_url}/health: {last_err}")


def start_temp_server(
    server_bin: Path | str,
    bind_host: str,
    bind_port: int,
    data_dir: Path,
    log_path: Path,
):
    data_dir.mkdir(parents=True, exist_ok=True)
    server_log = log_path.open("w", encoding="utf-8")
    server_proc = subprocess.Popen(
        [
            str(server_bin),
            "-host",
            bind_host,
            "-port",
            str(bind_port),
            "-data-dir",
            str(data_dir),
            "-no-tray",
            "-open-browser=false",
        ],
        stdout=server_log,
        stderr=subprocess.STDOUT,
    )
    return server_proc, server_log


def stop_temp_server(server_proc, server_log) -> None:
    if server_proc is not None:
        if server_proc.poll() is None:
            server_proc.terminate()
            try:
                server_proc.wait(timeout=5.0)
            except subprocess.TimeoutExpired:
                server_proc.kill()
                server_proc.wait(timeout=5.0)
    if server_log is not None:
        try:
            server_log.close()
        except Exception:
            pass


def create_smoke_fixture_library(
    lib_dir: Path,
    *,
    series_title: str = "Smoke Manga",
    book_title: str = "Vol 01",
    page_count: int = 3,
) -> Path:
    series_dir = lib_dir / series_title
    series_dir.mkdir(parents=True, exist_ok=True)
    cbz_path = series_dir / f"{book_title}.cbz"
    with ZipFile(cbz_path, "w", compression=ZIP_STORED) as zf:
        for page_idx in range(1, page_count + 1):
            zf.writestr(f"{page_idx:03d}.png", make_comic_page_png(page_idx))
    return cbz_path


def seed_smoke_server(
    base_url: str,
    lib_dir: Path,
    password: str,
    *,
    username: str = "smokeadmin",
    series_title: str = "Smoke Manga",
    book_title: str = "Vol 01",
    log_fn: Callable[[str], None] | None = None,
) -> dict:
    def _log(msg: str) -> None:
        if log_fn is not None:
            log_fn(msg)

    jar = http.cookiejar.CookieJar()
    opener = urllib.request.build_opener(urllib.request.HTTPCookieProcessor(jar))

    _log("Completing initial /admin/api/auth/setup ...")
    http_json(opener, base_url, "POST", "/admin/api/auth/setup", {
        "username": username,
        "password": password,
    })

    _log("Creating local fixture library and triggering scan ...")
    lib = http_json(opener, base_url, "POST", "/api/agent/v1/libraries", {
        "name": "Smoke Library",
        "providerType": "local",
        "rootPath": str(lib_dir),
    })
    lib_id = lib["id"]
    http_json(opener, base_url, "POST", f"/api/agent/v1/libraries/{lib_id}/scan", {})

    deadline = time.monotonic() + 25.0
    series = None
    while time.monotonic() < deadline:
        page = http_json(opener, base_url, "GET", "/api/v1/series?size=10")
        if page and page.get("totalElements", 0) >= 1 and page.get("content"):
            series = page["content"][0]
            break
        time.sleep(0.2)
    if not series:
        raise RuntimeError("Fixture library scan did not populate series within timeout")

    series_id = series["id"]
    books_page = http_json(opener, base_url, "GET", f"/api/v1/series/{series_id}/books")
    if not books_page or not books_page.get("content"):
        raise RuntimeError(f"No books returned for series {series_id}")
    book = books_page["content"][0]
    pages_count_before_read = (book.get("media") or {}).get("pagesCount", 0)
    if pages_count_before_read != 0:
        raise RuntimeError(
            f"Invariant violation: scan/browse implicitly indexed archive pages (pagesCount={pages_count_before_read})"
        )

    return {
        "libraryId": lib_id,
        "seriesId": series_id,
        "seriesTitle": series.get("name") or series_title,
        "bookId": book["id"],
        "bookTitle": book.get("name") or book_title,
        "pages": 3,
    }


def seed_real_bubble_server(
    base_url: str,
    lib_dir: Path,
    password: str,
    *,
    username: str = "bubbleadmin",
    series_title: str = "RealBubbleCorpus",
    book_title: str = "RealBubbleTest",
    log_fn: Callable[[str], None] | None = None,
) -> tuple[dict, object]:
    def _log(msg: str) -> None:
        if log_fn is not None:
            log_fn(msg)

    jar = http.cookiejar.CookieJar()
    opener = urllib.request.build_opener(urllib.request.HTTPCookieProcessor(jar))

    _log("Completing initial /admin/api/auth/setup ...")
    http_json(opener, base_url, "POST", "/admin/api/auth/setup", {
        "username": username,
        "password": password,
    })
    me = http_json(opener, base_url, "GET", "/api/v1/users/me") or {}
    user_id = str(me.get("id") or "")

    _log("Creating local corpus library and triggering scan ...")
    lib = http_json(
        opener,
        base_url,
        "POST",
        "/api/agent/v1/libraries",
        {
            "name": "Real Bubble Test Library",
            "providerType": "local",
            "rootPath": str(lib_dir),
        },
        user_id=user_id,
    )
    lib_id = lib["id"]
    http_json(opener, base_url, "POST", f"/api/agent/v1/libraries/{lib_id}/scan", {}, user_id=user_id)

    deadline = time.monotonic() + 25.0
    series = None
    while time.monotonic() < deadline:
        page = http_json(opener, base_url, "GET", "/api/v1/series?size=10", user_id=user_id)
        if page and page.get("totalElements", 0) >= 1 and page.get("content"):
            series = page["content"][0]
            break
        time.sleep(0.2)
    if not series:
        raise RuntimeError("Corpus library scan did not populate series within timeout")

    series_id = series["id"]
    books_page = http_json(opener, base_url, "GET", f"/api/v1/series/{series_id}/books", user_id=user_id)
    if not books_page or not books_page.get("content"):
        raise RuntimeError(f"No books returned for series {series_id}")
    book = books_page["content"][0]
    pages_count_before_read = (book.get("media") or {}).get("pagesCount", 0)
    if pages_count_before_read != 0:
        raise RuntimeError(
            f"Invariant violation: scan/browse implicitly indexed archive pages (pagesCount={pages_count_before_read})"
        )

    # Lock deterministic Fit-Screen geometry (cropBordersPager=false so raw image (nx, ny) maps 1:1).
    # Deliberately leave bubbleConfig untouched so all bubble mode switches run through real Android UI.
    http_json(
        opener,
        base_url,
        "PATCH",
        "/api/v1/client-settings/user",
        {
            "android.reader.global": {
                "allowUnauthenticated": False,
                "changes": {
                    "cropBordersPager": False,
                    "pageTransitions": False,
                    "showPageNumber": True,
                    "fullscreen": True,
                    "mode": "RIGHT_TO_LEFT",
                    "spreadCombine": "NONE",
                    "scaleType": "FIT_SCREEN",
                },
            }
        },
        user_id=user_id,
    )

    info = {
        "userId": user_id,
        "libraryId": lib_id,
        "seriesId": series_id,
        "seriesTitle": series.get("name") or series_title,
        "bookId": book["id"],
        "bookTitle": book.get("name") or book_title,
    }
    return info, opener


def fetch_effective_bubble_config(opener, base_url: str, series_id: str, user_id: str) -> dict:
    """Read synced Android bubbleConfig from the temporary server to cross-check UI mutations."""
    raw = http_json(opener, base_url, "GET", "/api/v1/client-settings/user/list", user_id=user_id) or {}

    def unpack(key: str) -> dict:
        entry = raw.get(key)
        if not isinstance(entry, dict):
            return {}
        val = entry.get("value")
        if isinstance(val, dict):
            return val
        if isinstance(val, str):
            try:
                parsed = json.loads(val)
                return parsed if isinstance(parsed, dict) else {}
            except Exception:
                return {}
        return {}

    series_cfg = unpack(f"android.reader.series.{series_id}").get("bubbleConfig")
    global_cfg = unpack("android.reader.global").get("bubbleConfig")
    eff = series_cfg if isinstance(series_cfg, dict) else (global_cfg if isinstance(global_cfg, dict) else {})
    return {
        "enabled": bool(eff.get("enabled", False)),
        "triggerMode": str(eff.get("triggerMode", "TAP_WHEN_ENABLED")),
        "displayStyle": str(eff.get("displayStyle", "NATURAL_STICKER")),
    }


def wait_bubble_config(
    opener,
    base_url: str,
    series_id: str,
    user_id: str,
    *,
    enabled: bool | None = None,
    trigger_mode: str | None = None,
    display_style: str | None = None,
    timeout_sec: float = 8.0,
) -> dict:
    deadline = time.monotonic() + timeout_sec
    last = {}
    while time.monotonic() < deadline:
        last = fetch_effective_bubble_config(opener, base_url, series_id, user_id)
        ok = True
        if enabled is not None and last["enabled"] != enabled:
            ok = False
        if trigger_mode is not None and last["triggerMode"] != trigger_mode:
            ok = False
        if display_style is not None and last["displayStyle"] != display_style:
            ok = False
        if ok:
            return last
        time.sleep(0.35)
    raise RuntimeError(
        f"Bubble config did not sync expected state "
        f"(want enabled={enabled}, triggerMode={trigger_mode}, displayStyle={display_style}; got={last})"
    )
