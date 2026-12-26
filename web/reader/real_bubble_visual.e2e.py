#!/usr/bin/env python3
"""Real-manga speech-bubble visual inspection (WP3 + WP5) and 6-way gesture conflict suite.

Packs a local real-manga corpus (outside the git repository) into a temporary CBZ,
drives the embedded MangaAlpha Go server and built-in ``/reader`` SPA in a mobile
touch viewport (412x915 @ 2x DPR, Chromium or WebKit), captures dual-path
(single-tap + 560ms touch long-press) Straight-Alpha RGBA stickers with quantitative
hard gates, executes the C1-C6 gesture/menu conflict matrix, and renders paginated
high-contrast #FF00FF magenta checkerboard 2x contact sheets (<= 1800x2400 px).
"""

from __future__ import annotations

import argparse
import base64
from datetime import datetime, timezone
import io
import json
import math
import os
from pathlib import Path
import re
import secrets
import struct
import subprocess
import sys
import tempfile
import time
from typing import Any
from urllib.parse import urlsplit
from zipfile import ZIP_STORED, ZipFile
import zlib

_SCRIPTS_LIB_DIR = str(Path(__file__).resolve().parents[2] / "scripts" / "lib")
if _SCRIPTS_LIB_DIR not in sys.path:
    sys.path.insert(0, _SCRIPTS_LIB_DIR)

from real_bubble_ratchet import (  # noqa: E402
    compute_sticker_3d_edge_metrics,
)

DEFAULT_CORPUS_DIR = os.path.expanduser("~/.local/share/fake-komga-115/real-bubble-corpus")
DEFAULT_OUT_DIR = Path("/tmp/real-bubble-report")
GLOBAL_SETTING = "webui.reader.globalMeta"
BUBBLE_SETTING_KEY = "webUI_bubbleMagnifier"
SUPPORTED_BROWSERS = ("chromium", "webkit", "firefox")

VIEWPORT_WIDTH = 412
VIEWPORT_HEIGHT = 915
VIEWPORT_DPR = 2

STICKER_TIMEOUT_MS = 12000
LONG_PRESS_HOLD_MS = 560
LONG_PRESS_CM_AT_MS = 540
LONG_PRESS_REST_MS = 350
SUPPRESSION_COOLDOWN_MS = 950
CONSISTENCY_WARN_THRESHOLD = 0.18
CONSISTENCY_FAIL_THRESHOLD = 0.30
HOLLOW_CORE_MIN_OPAQUE_RATIO = 0.60
HOLLOW_CORE_ALPHA_THRESHOLD = 180

# Contact sheet hard geometry limits: strictly <= 1800 x 2400 px.
MAX_SHEET_WIDTH = 1800
MAX_SHEET_HEIGHT = 2400
SHEET_WIDTH = 1680
SHEET_HEADER_H = 72
SHEET_PAD = 16
SHEET_ROW_H = 360
SHEET_ROW_GAP = 10
ROWS_PER_SHEET = 6
CHECKER_CELL_PX = 12
MAGENTA_LIGHT = (255, 0, 255, 255)
MAGENTA_DARK = (204, 0, 204, 255)
OUTLINE_GREEN = (0, 255, 0, 255)

_ALPHA64_LUT = [255 if i >= 64 else 0 for i in range(256)]
_ALPHA128_LUT = [255 if i >= 128 else 0 for i in range(256)]

_DOM_TOUCH_HELPER_JS = """
const dispatchSyntheticTouch = (target, type, activePoints, changedPoints) => {
    const makePoint = (pt) => {
        if (typeof Touch === 'function') {
            try {
                return new Touch({
                    identifier: pt.id,
                    target,
                    clientX: pt.x,
                    clientY: pt.y,
                    pageX: pt.x,
                    pageY: pt.y,
                    screenX: pt.x,
                    screenY: pt.y,
                });
            } catch (_) {
                // Fall back to TouchLike object below on WebKit/Firefox.
            }
        }
        return {
            identifier: pt.id,
            target,
            clientX: pt.x,
            clientY: pt.y,
            pageX: pt.x,
            pageY: pt.y,
            screenX: pt.x,
            screenY: pt.y,
        };
    };
    const touches = activePoints.map(makePoint);
    const changed = changedPoints.map(makePoint);
    if (
        typeof TouchEvent === 'function' &&
        typeof Touch === 'function' &&
        (!touches.length || touches[0] instanceof Touch) &&
        (!changed.length || changed[0] instanceof Touch)
    ) {
        try {
            target.dispatchEvent(new TouchEvent(type, {
                bubbles: true,
                cancelable: true,
                composed: true,
                touches,
                targetTouches: touches,
                changedTouches: changed,
            }));
            return;
        } catch (_) {
            // Fall back to Event with TouchList-like arrays below.
        }
    }
    const ev = new Event(type, { bubbles: true, cancelable: true, composed: true });
    Object.defineProperty(ev, 'touches', { value: touches });
    Object.defineProperty(ev, 'targetTouches', { value: touches });
    Object.defineProperty(ev, 'changedTouches', { value: changed });
    target.dispatchEvent(ev);
};
"""


def resolve_default_corpus_dir() -> Path:
    env_dir = (os.environ.get("REAL_BUBBLE_CORPUS_DIR") or "").strip()
    if env_dir:
        return Path(os.path.expanduser(env_dir))
    return Path(DEFAULT_CORPUS_DIR)


def git_short_commit(repo_root: Path, explicit_sha: str | None = None) -> str:
    if explicit_sha and explicit_sha.strip():
        return explicit_sha.strip()
    env_sha = (os.environ.get("MA_GIT_COMMIT_SHA") or "").strip()
    if env_sha:
        return env_sha
    try:
        out = subprocess.check_output(
            ["git", "rev-parse", "--short", "HEAD"],
            cwd=str(repo_root),
            stderr=subprocess.DEVNULL,
            timeout=5,
        )
        return out.decode("utf-8", errors="replace").strip() or "unknown"
    except Exception:
        return "unknown"


def make_guard_png(width: int = 640, height: int = 900, rgb: tuple[int, int, int] = (232, 232, 232)) -> bytes:
    """Generate a minimal valid RGB PNG using only Python stdlib (guard pages for turn zones)."""

    def chunk(kind: bytes, content: bytes) -> bytes:
        return (
            struct.pack(">I", len(content))
            + kind
            + content
            + struct.pack(">I", zlib.crc32(kind + content) & 0xFFFFFFFF)
        )

    row = b"\x00" + bytes(rgb) * width
    raw = row * height
    return (
        b"\x89PNG\r\n\x1a\n"
        + chunk(b"IHDR", struct.pack(">IIBBBBB", width, height, 8, 2, 0, 0, 0))
        + chunk(b"IDAT", zlib.compress(raw, level=1))
        + chunk(b"IEND", b"")
    )


def infer_zone(nx: float) -> str:
    if nx < 1.0 / 3.0:
        return "left_turn"
    if nx > 2.0 / 3.0:
        return "right_turn"
    return "center"


def normalize_case_zone(case: dict[str, Any]) -> str:
    zone = str(case.get("zone") or "").strip()
    if zone in ("left_turn", "center", "right_turn"):
        return zone
    return infer_zone(float(case["nx"]))


def load_corpus_manifest(
    corpus_dir: Path,
    max_cases: int | None,
) -> tuple[list[dict[str, Any]], list[dict[str, Any]], list[dict[str, Any]]]:
    manifest_path = corpus_dir / "manifest.json"
    raw = json.loads(manifest_path.read_text(encoding="utf-8"))
    if not isinstance(raw, dict):
        raise ValueError(f"invalid manifest root in {manifest_path}")
    pos_all = [dict(item) for item in (raw.get("positiveCases") or []) if isinstance(item, dict)]
    neg_all = [dict(item) for item in (raw.get("negativeCases") or []) if isinstance(item, dict)]
    for item in pos_all:
        item["nx"] = float(item["nx"])
        item["ny"] = float(item["ny"])
        item["zone"] = normalize_case_zone(item)
        item["archetype"] = str(item.get("archetype") or "unknown")
        item["maxPageAreaRatio"] = float(item.get("maxPageAreaRatio", 0.28))
        raw_max_dev = item.get("maxTapLpDeviation")
        parsed_max_dev: float | None = None
        if raw_max_dev is not None and not isinstance(raw_max_dev, bool):
            try:
                f_dev = float(raw_max_dev)
                if math.isfinite(f_dev) and f_dev > 0:
                    parsed_max_dev = f_dev
            except (TypeError, ValueError):
                parsed_max_dev = None
        item["maxTapLpDeviation"] = parsed_max_dev
    for item in neg_all:
        item["nx"] = float(item["nx"])
        item["ny"] = float(item["ny"])
        item["zone"] = normalize_case_zone(item)
        item["kind"] = str(item.get("kind") or "blank_background")
    if max_cases is not None and max_cases > 0:
        pos_selected = pos_all[:max_cases]
    else:
        pos_selected = list(pos_all)
    return pos_selected, pos_all, neg_all


def build_temporary_corpus_cbz(
    corpus_dir: Path,
    comic_dir: Path,
    referenced_pages: list[str],
) -> tuple[Path, dict[str, int], int]:
    """Pack corpus pages into ``RealCorpus/RealCorpus Vol.01.cbz`` with head/tail guard pages.

    Every corpus page maps to ``2 .. N + 1`` so left/right turn-zone clicks in C4 always
    have valid adjacent pages and never stall at book boundaries or transition pages.
    """
    ordered_pages = sorted(set(referenced_pages))
    if not ordered_pages:
        raise ValueError("manifest references zero pages")

    pages_dir = corpus_dir / "pages"
    for page_name in ordered_pages:
        src_path = pages_dir / page_name
        if not src_path.is_file():
            raise FileNotFoundError(f"corpus page missing: {src_path}")

    series_dir = comic_dir / "RealCorpus"
    series_dir.mkdir(parents=True, exist_ok=True)
    cbz_path = series_dir / "RealCorpus Vol.01.cbz"
    guard_png = make_guard_png()

    page_map: dict[str, int] = {}
    with ZipFile(cbz_path, "w", compression=ZIP_STORED) as zf:
        zf.writestr("000_guard_head.png", guard_png)
        for idx, page_name in enumerate(ordered_pages, start=1):
            arcname = f"{idx:03d}_{page_name}"
            zf.writestr(arcname, (pages_dir / page_name).read_bytes())
            # Page 1 is 000_guard_head.png, so corpus entry idx is 1-based page idx + 1.
            page_map[page_name] = idx + 1
        zf.writestr(f"{len(ordered_pages) + 1:03d}_guard_tail.png", guard_png)

    total_pages = len(ordered_pages) + 2
    return cbz_path, page_map, total_pages


def setup_corpus_fixture(
    context: Any,
    origin: str,
    comic_dir: Path,
) -> tuple[Any, str, dict[str, Any]]:
    headers = {"Origin": origin, "X-FK115-UI": "1"}

    def call(method: str, path: str, data: Any = None) -> Any:
        resp = context.request.fetch(path, method=method, data=data, headers=headers)
        assert resp.ok, f"{method} {path} returned HTTP {resp.status}"
        return resp.json() if resp.status != 204 else None

    call(
        "POST",
        "/admin/api/auth/setup",
        {"username": "real-bubble-e2e", "password": secrets.token_urlsafe(24)},
    )
    library = call(
        "POST",
        "/api/agent/v1/libraries",
        {"name": "Real Bubble Corpus", "providerType": "local", "rootPath": str(comic_dir)},
    )
    call("POST", f"/api/agent/v1/libraries/{library['id']}/scan")

    deadline = time.monotonic() + 20.0
    series_id = None
    while time.monotonic() < deadline:
        items = call("GET", "/api/agent/v1/series")["items"]
        for item in items:
            if item.get("folderName") == "RealCorpus":
                series_id = item["id"]
                break
        if series_id is not None:
            break
        time.sleep(0.05)
    assert series_id is not None, "local library scan did not index RealCorpus"

    books = call(
        "GET",
        f"/api/v1/series/{series_id}/books?unpaged=true&sort=metadata.numberSort,asc",
    )["content"]
    assert len(books) >= 1, "RealCorpus series has no indexed books"
    book = books[0]

    # Single-page LTR, fit-screen, auto-webtoon off, border-crop off (preserve 1:1 normalized coords).
    series_setting_key = f"webui.reader.series.{series_id}"
    call(
        "PATCH",
        "/api/v1/client-settings/user",
        {
            GLOBAL_SETTING: {
                "changes": {
                    "webUI_readingMode": "0",
                    "webUI_readingDirection": "0",
                    "webUI_pageScaleMode": "2",
                    "webUI_shouldUseAutoWebtoonMode": "false",
                    "webUI_shouldCropBorders": "false",
                    "webUI_shouldShowPageNumber": "true",
                }
            },
            series_setting_key: {
                "changes": {
                    BUBBLE_SETTING_KEY: json.dumps(
                        {
                            "enabled": True,
                            "showOutlines": False,
                            "displayStyle": "natural_sticker",
                            "zoom": "auto",
                        }
                    )
                }
            },
        },
    )
    return call, series_id, book


class PageNetworkTracker:
    """Tracks /api/v1/books/{id}/pages/{n} requests plus static model/WASM fetches."""

    def __init__(self, page: Any, book_id: str) -> None:
        self.page = page
        self.page_re = re.compile(rf"/api/v1/books/{re.escape(book_id)}/pages/(\d+)$")
        self.page_requests: list[tuple[float, int, str]] = []
        self.model_requests: list[str] = []
        self.wasm_requests: list[str] = []
        self.document_loads: int = 0
        self._doc_model_fetches: int = 0
        self._doc_wasm_fetches: int = 0
        self.max_model_fetches_per_doc: int = 0
        self.max_wasm_fetches_per_doc: int = 0
        self._in_flight: set[int] = set()
        self._last_activity: float = time.monotonic()

        page.on("request", self._on_request)
        page.on("requestfinished", self._on_done)
        page.on("requestfailed", self._on_done)

    def mark_document_load(self) -> None:
        self.document_loads += 1
        self._doc_model_fetches = 0
        self._doc_wasm_fetches = 0

    def _on_request(self, request: Any) -> None:
        url = request.url
        path = urlsplit(url).path
        m = self.page_re.fullmatch(path)
        if m:
            now = time.monotonic()
            self.page_requests.append((now, int(m.group(1)), url))
            self._in_flight.add(id(request))
            self._last_activity = now
        if "bubble_micro_unet_v2.mabm" in url:
            self.model_requests.append(url)
            self._doc_model_fetches += 1
            if self._doc_model_fetches > self.max_model_fetches_per_doc:
                self.max_model_fetches_per_doc = self._doc_model_fetches
        if "bubble_core.wasm" in url:
            self.wasm_requests.append(url)
            self._doc_wasm_fetches += 1
            if self._doc_wasm_fetches > self.max_wasm_fetches_per_doc:
                self.max_wasm_fetches_per_doc = self._doc_wasm_fetches

    def _on_done(self, request: Any) -> None:
        req_id = id(request)
        if req_id in self._in_flight:
            self._in_flight.discard(req_id)
            self._last_activity = time.monotonic()

    def count(self) -> int:
        return len(self.page_requests)

    def slice_since(self, before: int) -> list[tuple[float, int, str]]:
        return self.page_requests[before:]

    def wait_quiet(self, quiet_ms: int = 350, timeout_s: float = 2.5) -> None:
        deadline = time.monotonic() + timeout_s
        while time.monotonic() < deadline:
            if not self._in_flight and (time.monotonic() - self._last_activity) * 1000.0 >= quiet_ms:
                return
            self.page.wait_for_timeout(40)


def classify_page_fetches(
    fetches: list[tuple[Any, int, Any]],
    current_page: int,
) -> dict[str, list[tuple[Any, int, Any]]]:
    """Classify /pages/{n} network requests into same-page refetch vs neighbor/non-neighbor prefetch.

    - ``same_page``: ``pn == current_page`` (hard red line: must be 0 per INVARIANTS.md §6.9)
    - ``neighbor_prefetch``: ``abs(pn - current_page) == 1`` (benign background prefetch)
    - ``non_neighbor``: ``pn != current_page and abs(pn - current_page) > 1`` (anomalous -> WARN)
    """
    same_page: list[tuple[Any, int, Any]] = []
    neighbor_prefetch: list[tuple[Any, int, Any]] = []
    non_neighbor: list[tuple[Any, int, Any]] = []
    for entry in fetches:
        pn = int(entry[1])
        if pn == current_page:
            same_page.append(entry)
        elif abs(pn - current_page) == 1:
            neighbor_prefetch.append(entry)
        else:
            non_neighbor.append(entry)
    return {
        "same_page": same_page,
        "neighbor_prefetch": neighbor_prefetch,
        "non_neighbor": non_neighbor,
    }


def evaluate_prefetch_warning(
    neighbor_prefetch_fetches: int,
    non_neighbor_page_fetches: int,
    total_pages: int,
) -> bool:
    return (non_neighbor_page_fetches > 0) or (neighbor_prefetch_fetches > total_pages)


def get_visible_page_num(page: Any) -> int | None:
    return page.evaluate(
        """() => {
            const imgs = [...document.querySelectorAll('img[data-reader-page-image="true"]')];
            const vw = window.innerWidth;
            const vh = window.innerHeight;
            let bestNum = null;
            let bestArea = 0;
            for (const img of imgs) {
                const r = img.getBoundingClientRect();
                const ix = Math.max(0, Math.min(r.right, vw) - Math.max(r.left, 0));
                const iy = Math.max(0, Math.min(r.bottom, vh) - Math.max(r.top, 0));
                const area = ix * iy;
                if (area > bestArea) {
                    const m = (img.alt || '').match(/^Page #(\\d+)$/);
                    if (m) {
                        bestArea = area;
                        bestNum = Number(m[1]);
                    } else if (img.dataset.readerPageIndex !== undefined) {
                        const idx = Number(img.dataset.readerPageIndex);
                        if (Number.isFinite(idx)) {
                            bestArea = area;
                            bestNum = idx + 1;
                        }
                    }
                }
            }
            return bestNum;
        }"""
    )


def is_overlay_visible(page: Any, book_title: str) -> bool:
    try:
        title_loc = page.get_by_text(book_title)
        if title_loc.count() > 0 and title_loc.first.is_visible():
            return True
    except Exception:
        pass
    try:
        quick_btn = page.get_by_role("button", name=re.compile(r"^(快捷设置|Quick settings|设置|Settings)$"))
        if quick_btn.count() > 0 and quick_btn.first.is_visible():
            return True
    except Exception:
        pass
    return False


def is_popup_visible(page: Any) -> bool:
    popup = page.locator('[data-reader-bubble-popup="true"]')
    return popup.count() > 0 and popup.first.is_visible()


def close_popup_if_open(page: Any, timeout_ms: int = 5000) -> None:
    popup = page.locator('[data-reader-bubble-popup="true"]')
    backdrop = page.locator('[data-reader-bubble-backdrop="true"]')
    if popup.count() == 0 and backdrop.count() == 0:
        return
    try:
        page.keyboard.press("Escape")
    except Exception:
        pass
    deadline = time.monotonic() + timeout_ms / 1000.0
    while time.monotonic() < deadline:
        if popup.count() == 0 or not popup.first.is_visible():
            if backdrop.count() == 0 or not backdrop.first.is_visible():
                return
        page.wait_for_timeout(50)
    close_btn = page.locator('[aria-label="关闭气泡放大"]')
    if close_btn.count() > 0 and close_btn.first.is_visible():
        close_btn.first.click()
        deadline2 = time.monotonic() + 3.0
        while time.monotonic() < deadline2:
            if popup.count() == 0 or not popup.first.is_visible():
                return
            page.wait_for_timeout(50)
    raise AssertionError("bubble popup did not close")


def close_overlay_if_open(page: Any, book_title: str) -> None:
    if not is_overlay_visible(page, book_title):
        return
    page.keyboard.press("m")
    page.wait_for_timeout(250)
    if is_overlay_visible(page, book_title):
        page.mouse.click(VIEWPORT_WIDTH * 0.5, VIEWPORT_HEIGHT * 0.5)
        page.wait_for_timeout(250)
    deadline = time.monotonic() + 2.5
    while time.monotonic() < deadline:
        if not is_overlay_visible(page, book_title):
            return
        page.wait_for_timeout(60)
    raise AssertionError("reader overlay stayed visible")


def wait_page_image_ready(page: Any, page_num: int, timeout_ms: int = 20000) -> None:
    alt = f"Page #{page_num}"
    page.locator(f'img[data-reader-page-image="true"][alt="{alt}"]').first.wait_for(
        state="visible", timeout=timeout_ms
    )
    page.wait_for_function(
        """(alt) => {
            const img = document.querySelector(`img[data-reader-page-image="true"][alt="${alt}"]`);
            return Boolean(img && img.complete && img.naturalWidth > 0 && img.naturalHeight > 0);
        }""",
        arg=alt,
        timeout=timeout_ms,
    )


def blur_active_element(page: Any) -> None:
    page.evaluate(
        """() => {
            if (document.activeElement && document.activeElement !== document.body && typeof document.activeElement.blur === 'function') {
                document.activeElement.blur();
            }
            if (document.body && typeof document.body.focus === 'function') {
                document.body.focus();
            }
        }"""
    )


def navigate_to_page(
    page: Any,
    entry_url: str,
    target_page: int,
    book_title: str,
    tracker: PageNetworkTracker,
    has_loaded_reader: bool,
) -> bool:
    """Navigate cleanly to 1-based ``target_page`` (reusing mounted reader via arrow keys when possible)."""
    close_popup_if_open(page)
    close_overlay_if_open(page, book_title)

    if has_loaded_reader:
        current = get_visible_page_num(page)
        if current == target_page:
            wait_page_image_ready(page, target_page)
            tracker.wait_quiet()
            return True
        if current is not None and abs(target_page - current) <= 18:
            blur_active_element(page)
            step_key = "ArrowRight" if target_page > current else "ArrowLeft"
            steps = abs(target_page - current)
            ok = True
            for step_i in range(steps):
                expected = current + (step_i + 1 if target_page > current else -(step_i + 1))
                page.keyboard.press(step_key)
                try:
                    wait_page_image_ready(page, expected, timeout_ms=5000)
                except Exception:
                    ok = False
                    break
            if ok and get_visible_page_num(page) == target_page:
                close_overlay_if_open(page, book_title)
                tracker.wait_quiet()
                return True

    tracker.mark_document_load()
    page.goto(f"{entry_url}?page={target_page}", wait_until="domcontentloaded")
    wait_page_image_ready(page, target_page, timeout_ms=25000)
    close_overlay_if_open(page, book_title)
    tracker.wait_quiet()
    return True


def compute_page_point(page: Any, page_num: int, nx: float, ny: float) -> dict[str, float]:
    """Map normalized page coordinates ``(nx, ny)`` to client viewport coordinates matching BubbleGeometry.ts."""
    alt = f"Page #{page_num}"
    res = page.evaluate(
        """({ alt, nx, ny }) => {
            const img = document.querySelector(`img[data-reader-page-image="true"][alt="${alt}"]`);
            if (!img) return null;
            const rect = img.getBoundingClientRect();
            const naturalWidth = img.naturalWidth || 0;
            const naturalHeight = img.naturalHeight || 0;
            if (!(rect.width > 0) || !(rect.height > 0) || !(naturalWidth > 0) || !(naturalHeight > 0)) {
                return null;
            }
            const scale = Math.min(rect.width / naturalWidth, rect.height / naturalHeight);
            const drawnWidth = naturalWidth * scale;
            const drawnHeight = naturalHeight * scale;
            const parsePart = (raw) => {
                const token = String(raw || '50%').trim().toLowerCase();
                if (token === 'left' || token === 'top') return { px: 0, ratio: 0 };
                if (token === 'center') return { px: 0, ratio: 0.5 };
                if (token === 'right' || token === 'bottom') return { px: 0, ratio: 1 };
                if (token.endsWith('%')) return { px: 0, ratio: (parseFloat(token) || 50) / 100 };
                if (token.endsWith('px')) return { px: parseFloat(token) || 0, ratio: 0 };
                return { px: 0, ratio: 0.5 };
            };
            const parts = String(getComputedStyle(img).objectPosition || '50% 50%').trim().split(/\\s+/);
            let pxSpec = parsePart(parts[0]);
            let pySpec = parsePart(parts[1] || parts[0]);
            if (parts.length === 1 && (parts[0] === 'top' || parts[0] === 'bottom')) {
                pxSpec = { px: 0, ratio: 0.5 };
                pySpec = parsePart(parts[0]);
            }
            const contentX = rect.left + pxSpec.px + (rect.width - drawnWidth) * pxSpec.ratio;
            const contentY = rect.top + pySpec.px + (rect.height - drawnHeight) * pySpec.ratio;
            return {
                x: contentX + drawnWidth * nx,
                y: contentY + drawnHeight * ny,
                contentX,
                contentY,
                contentW: drawnWidth,
                contentH: drawnHeight,
                naturalWidth,
                naturalHeight,
                scale,
            };
        }""",
        {"alt": alt, "nx": nx, "ny": ny},
    )
    if res is None:
        raise RuntimeError(f"failed to resolve client coordinates for {alt} at ({nx}, {ny})")
    return res


def wait_suppression_cooldown(page: Any, ref_monotonic: float, min_ms: int = SUPPRESSION_COOLDOWN_MS) -> None:
    elapsed_ms = (time.monotonic() - ref_monotonic) * 1000.0
    remaining = min_ms - elapsed_ms
    if remaining > 0:
        page.wait_for_timeout(int(math.ceil(remaining)))


def dispatch_touch_long_press(
    page: Any,
    page_num: int,
    cx: float,
    cy: float,
    hold_ms: int = LONG_PRESS_HOLD_MS,
    cm_at_ms: int = LONG_PRESS_CM_AT_MS,
    rest_ms: int = LONG_PRESS_REST_MS,
) -> dict[str, Any]:
    """Perform a 560ms touch long-press with a cancelable contextmenu probe inside [520..560ms].

    Compatible with both Chromium and WebKit (uses DOM TouchEvent/MouseEvent fallback
    so headless Chromium native selection takeover never aborts the 520ms timer).
    """
    alt = f"Page #{page_num}"
    page.evaluate(
        """({ alt, x, y }) => {
"""
        + _DOM_TOUCH_HELPER_JS
        + """
            const img = document.querySelector(`img[data-reader-page-image="true"][alt="${alt}"]`);
            if (!img) throw new Error(`missing page image ${alt}`);
            window.__rbLongPressTarget = img;
            dispatchSyntheticTouch(img, 'touchstart', [{ id: 1, x, y }], [{ id: 1, x, y }]);
        }""",
        {"alt": alt, "x": cx, "y": cy},
    )
    page.wait_for_timeout(cm_at_ms)

    cm_result = page.evaluate(
        """({ x, y }) => {
            const target = window.__rbLongPressTarget || document.elementFromPoint(x, y) || document.body;
            const ev = new MouseEvent('contextmenu', {
                bubbles: true,
                cancelable: true,
                composed: true,
                button: 2,
                buttons: 2,
                clientX: x,
                clientY: y,
            });
            const notCancelled = target.dispatchEvent(ev);
            return {
                defaultPrevented: Boolean(ev.defaultPrevented || !notCancelled),
            };
        }""",
        {"x": cx, "y": cy},
    )

    rem_hold = max(0, hold_ms - cm_at_ms)
    if rem_hold > 0:
        page.wait_for_timeout(rem_hold)

    page.evaluate(
        """({ x, y }) => {
"""
        + _DOM_TOUCH_HELPER_JS
        + """
            const target = window.__rbLongPressTarget || document.elementFromPoint(x, y) || document.body;
            dispatchSyntheticTouch(target, 'touchend', [], [{ id: 1, x, y }]);
            delete window.__rbLongPressTarget;
        }""",
        {"x": cx, "y": cy},
    )
    touch_end_mono = time.monotonic()

    if rest_ms > 0:
        page.wait_for_timeout(rest_ms)

    return {
        "contextMenuDefaultPrevented": bool(cm_result["defaultPrevented"]),
        "touchEndMono": touch_end_mono,
    }


def dispatch_desktop_right_click(
    page: Any,
    page_num: int,
    cx: float,
    cy: float,
) -> dict[str, Any]:
    """Trigger desktop right-click and capture contextmenu.defaultPrevented (Chromium + WebKit safe)."""
    alt = f"Page #{page_num}"
    page.evaluate(
        """() => {
            window.__rbCtxEvent = null;
            if (window.__rbCtxListener) {
                window.removeEventListener('contextmenu', window.__rbCtxListener, true);
            }
            window.__rbCtxListener = (ev) => {
                window.__rbCtxEvent = ev;
            };
            window.addEventListener('contextmenu', window.__rbCtxListener, true);
        }"""
    )
    page.mouse.click(cx, cy, button="right")
    page.wait_for_timeout(80)

    probe = page.evaluate(
        """({ alt, x, y }) => {
            const captured = window.__rbCtxEvent;
            let res = captured
                ? { fired: true, defaultPrevented: Boolean(captured.defaultPrevented) }
                : { fired: false, defaultPrevented: false };
            if (!res.fired) {
                const img = document.querySelector(`img[data-reader-page-image="true"][alt="${alt}"]`);
                const target = img || document.elementFromPoint(x, y) || document.body;
                const ev = new MouseEvent('contextmenu', {
                    bubbles: true,
                    cancelable: true,
                    composed: true,
                    button: 2,
                    buttons: 2,
                    clientX: x,
                    clientY: y,
                });
                const notCancelled = target.dispatchEvent(ev);
                res = {
                    fired: true,
                    defaultPrevented: Boolean(ev.defaultPrevented || !notCancelled),
                    fallbackSynthetic: true,
                };
            }
            if (window.__rbCtxListener) {
                window.removeEventListener('contextmenu', window.__rbCtxListener, true);
                delete window.__rbCtxListener;
            }
            delete window.__rbCtxEvent;
            return res;
        }""",
        {"alt": alt, "x": cx, "y": cy},
    )
    return {
        "contextMenuDefaultPrevented": bool(probe.get("defaultPrevented")),
        "fallbackSynthetic": bool(probe.get("fallbackSynthetic", False)),
        "endMono": time.monotonic(),
    }


def wait_and_capture_sticker(
    page: Any,
    page_num: int,
    capture_viewport_screenshot: bool = False,
    timeout_ms: int = STICKER_TIMEOUT_MS,
) -> dict[str, Any]:
    """Wait for the natural_sticker popup + canvas to commit and return RGBA PNG + DOM geometry."""
    alt = f"Page #{page_num}"
    try:
        page.wait_for_function(
            """() => {
                const backdrop = document.querySelector('[data-reader-bubble-backdrop="true"]');
                const popup = document.querySelector('[data-reader-bubble-popup="true"]');
                const canvas = document.querySelector('canvas[data-reader-bubble-sticker-canvas="true"]');
                const source = document.querySelector('[data-reader-bubble-source="true"]');
                if (!backdrop || !popup || !canvas || !source) return false;
                if (backdrop.getAttribute('data-reader-bubble-committed') !== 'true') return false;
                if (canvas.dataset.readerBubbleStickerReady !== 'true') return false;
                if (!(canvas.width > 0 && canvas.height > 0)) return false;
                const pr = popup.getBoundingClientRect();
                const sr = source.getBoundingClientRect();
                return pr.width > 1 && pr.height > 1 && sr.width > 0 && sr.height > 0;
            }""",
            timeout=timeout_ms,
        )
    except Exception as exc:
        return {"opened": False, "error": f"sticker timeout/not rendered: {exc}"}

    # Allow the 180ms grow animation to finish before snapshotting viewport/geometry.
    page.wait_for_timeout(240)

    dom_data = page.evaluate(
        """(alt) => {
            const popup = document.querySelector('[data-reader-bubble-popup="true"]');
            const canvas = document.querySelector('canvas[data-reader-bubble-sticker-canvas="true"]');
            const source = document.querySelector('[data-reader-bubble-source="true"]');
            const img = document.querySelector(`img[data-reader-page-image="true"][alt="${alt}"]`);
            if (!popup || !canvas || !source || !img) return null;
            const pr = popup.getBoundingClientRect();
            const cr = canvas.getBoundingClientRect();
            const sr = source.getBoundingClientRect();
            const ir = img.getBoundingClientRect();
            const nw = img.naturalWidth || 0;
            const nh = img.naturalHeight || 0;
            const scale = (nw > 0 && nh > 0) ? Math.min(ir.width / nw, ir.height / nh) : 1;
            const contentW = nw * scale;
            const contentH = nh * scale;
            const parsePart = (raw) => {
                const token = String(raw || '50%').trim().toLowerCase();
                if (token === 'left' || token === 'top') return { px: 0, ratio: 0 };
                if (token === 'center') return { px: 0, ratio: 0.5 };
                if (token === 'right' || token === 'bottom') return { px: 0, ratio: 1 };
                if (token.endsWith('%')) return { px: 0, ratio: (parseFloat(token) || 50) / 100 };
                if (token.endsWith('px')) return { px: parseFloat(token) || 0, ratio: 0 };
                return { px: 0, ratio: 0.5 };
            };
            const posParts = String(getComputedStyle(img).objectPosition || '50% 50%').trim().split(/\\s+/);
            let pxSpec = parsePart(posParts[0]);
            let pySpec = parsePart(posParts[1] || posParts[0]);
            if (posParts.length === 1 && (posParts[0] === 'top' || posParts[0] === 'bottom')) {
                pxSpec = { px: 0, ratio: 0.5 };
                pySpec = parsePart(posParts[0]);
            }
            const contentX = ir.left + pxSpec.px + (ir.width - contentW) * pxSpec.ratio;
            const contentY = ir.top + pySpec.px + (ir.height - contentH) * pySpec.ratio;
            const parseFourFloats = (raw) => {
                if (!raw || typeof raw !== 'string') return null;
                const parts = raw.split(',').map((s) => Number(s.trim()));
                if (parts.length !== 4 || !parts.every((v) => Number.isFinite(v))) return null;
                return parts;
            };
            const tightParts = parseFourFloats(canvas.dataset.readerBubbleTightRect);
            const padParts = parseFourFloats(canvas.dataset.readerBubblePads);
            return {
                style: popup.getAttribute('data-reader-bubble-style') || '',
                neural: canvas.dataset.readerBubbleNeural || '',
                cssFilter: getComputedStyle(canvas).filter || '',
                canvasWidth: canvas.width,
                canvasHeight: canvas.height,
                dpr: window.devicePixelRatio || 1,
                popupRect: { x: pr.left, y: pr.top, w: pr.width, h: pr.height },
                canvasRect: { x: cr.left, y: cr.top, w: cr.width, h: cr.height },
                sourceRect: { x: sr.left, y: sr.top, w: sr.width, h: sr.height },
                tightNaturalRect: tightParts
                    ? { x: tightParts[0], y: tightParts[1], w: tightParts[2], h: tightParts[3] }
                    : null,
                pads: padParts
                    ? { left: padParts[0], top: padParts[1], right: padParts[2], bottom: padParts[3] }
                    : null,
                imgContentX: contentX,
                imgContentY: contentY,
                imgContentW: contentW,
                imgContentH: contentH,
                naturalWidth: nw,
                naturalHeight: nh,
                dataUrl: canvas.toDataURL('image/png'),
            };
        }""",
        alt,
    )
    if not dom_data or not dom_data.get("dataUrl"):
        return {"opened": False, "error": "sticker disappeared before canvas readback"}

    prefix = "data:image/png;base64,"
    data_url = dom_data["dataUrl"]
    if not data_url.startswith(prefix):
        return {"opened": False, "error": "unexpected canvas dataUrl format"}
    png_bytes = base64.b64decode(data_url[len(prefix):])

    viewport_png: bytes | None = None
    if capture_viewport_screenshot:
        viewport_png = page.screenshot(type="png")

    return {
        "opened": True,
        "pngBytes": png_bytes,
        "viewportPng": viewport_png,
        "style": dom_data["style"],
        "neural": dom_data["neural"],
        "cssFilter": dom_data["cssFilter"],
        "canvasWidth": int(dom_data["canvasWidth"]),
        "canvasHeight": int(dom_data["canvasHeight"]),
        "dpr": float(dom_data["dpr"]),
        "popupRect": dom_data["popupRect"],
        "canvasRect": dom_data["canvasRect"],
        "sourceRect": dom_data["sourceRect"],
        "tightNaturalRect": dom_data.get("tightNaturalRect"),
        "pads": dom_data.get("pads"),
        "imgContentX": float(dom_data["imgContentX"]),
        "imgContentY": float(dom_data["imgContentY"]),
        "imgContentW": float(dom_data["imgContentW"]),
        "imgContentH": float(dom_data["imgContentH"]),
        "naturalWidth": int(dom_data["naturalWidth"]),
        "naturalHeight": int(dom_data["naturalHeight"]),
    }


def analyze_sticker_png(
    capture: dict[str, Any],
    max_page_area_ratio: float,
    pil_image_mod: Any,
) -> tuple[dict[str, Any], Any]:
    """Decode Straight-Alpha RGBA sticker PNG and compute hard-gate metrics.

    Page-area formula (zoom-invariant & DPR-invariant):
      ``[data-reader-bubble-source="true"]`` renders ``naturalRectToClient(img, tightNaturalRect)``
      directly at 1x page display scale, so:
        ``tightBoxPageRatio = (sourceRect.w * sourceRect.h) / (imgContentW * imgContentH)``
        ``                  == (tightNaturalRect.w * tightNaturalRect.h) / (naturalW * naturalH)``
      Multiplying by the opaque pixel (``alpha >= 64``) fill ratio inside the sticker's
      opaque bounding box:
        ``opaqueFillRatio = opaquePixels / (opaqueBboxW * opaqueBboxH)``
      gives ``pageAreaRatio = tightBoxPageRatio * opaqueFillRatio``, which cancels
      ``auto`` zoom and ``devicePixelRatio`` completely so small bubbles land around
      0.01..0.06, normal bubbles 0.03..0.15, and large bubbles 0.15..0.28.
    """
    if not capture.get("opened"):
        return (
            {
                "opened": False,
                "passed": False,
                "error": capture.get("error", "sticker failed to open"),
                "failures": [capture.get("error", "sticker failed to open")],
            },
            None,
        )

    sticker_img = pil_image_mod.open(io.BytesIO(capture["pngBytes"])).convert("RGBA")
    w, h = sticker_img.size
    alpha_band = sticker_img.getchannel("A")
    alpha_bytes = alpha_band.tobytes()

    corners = [
        alpha_bytes[0],
        alpha_bytes[w - 1],
        alpha_bytes[(h - 1) * w],
        alpha_bytes[h * w - 1],
    ]

    # Center 25% box: [37.5%..62.5%] x [37.5%..62.5%]
    cx0 = int(w * 0.375)
    cx1 = max(cx0 + 1, min(w, int(math.ceil(w * 0.625))))
    cy0 = int(h * 0.375)
    cy1 = max(cy0 + 1, min(h, int(math.ceil(h * 0.625))))
    center_max_alpha = 0
    for yy in range(cy0, cy1):
        row_off = yy * w
        row_max = max(alpha_bytes[row_off + cx0 : row_off + cx1])
        if row_max > center_max_alpha:
            center_max_alpha = row_max

    mask_img = alpha_band.point(_ALPHA64_LUT)
    opaque_bbox = mask_img.getbbox()
    opaque_pixels = int(mask_img.histogram()[255])

    if opaque_bbox is None or opaque_pixels <= 0:
        return (
            {
                "opened": True,
                "passed": False,
                "canvasWidth": w,
                "canvasHeight": h,
                "corners": corners,
                "centerMaxAlpha": center_max_alpha,
                "coreOpaqueRatio": 0.0,
                "opaquePixels": 0,
                "pageAreaRatio": 0.0,
                "tightBoxPageAreaRatio": 0.0,
                "roiBorderClipPixels": 0,
                "rimDarkBleedRatio": 0.0,
                "contourJaggednessTv": 0.0,
                "failures": ["sticker has 0 opaque pixels (alpha >= 64)"],
            },
            sticker_img,
        )

    bx0, by0, bx1, by1 = opaque_bbox
    bbox_w = max(1, bx1 - bx0)
    bbox_h = max(1, by1 - by0)
    bbox_area = bbox_w * bbox_h
    opaque_fill_ratio = opaque_pixels / float(bbox_area)
    aspect_ratio = bbox_w / float(bbox_h)

    # Center 30% x 30% core window of tight opaque bbox: [bx0 + 35%..65%] x [by0 + 35%..65%], >= 1x1 px.
    core_x0 = min(bx1 - 1, max(bx0, bx0 + int(bbox_w * 0.35)))
    core_x1 = max(core_x0 + 1, min(bx1, bx0 + int(math.ceil(bbox_w * 0.65))))
    core_y0 = min(by1 - 1, max(by0, by0 + int(bbox_h * 0.35)))
    core_y1 = max(core_y0 + 1, min(by1, by0 + int(math.ceil(bbox_h * 0.65))))
    core_total = max(1, (core_x1 - core_x0) * (core_y1 - core_y0))
    core_hist = alpha_band.crop((core_x0, core_y0, core_x1, core_y1)).histogram()
    core_opaque = int(sum(core_hist[HOLLOW_CORE_ALPHA_THRESHOLD:]))
    core_opaque_ratio = core_opaque / float(core_total)

    sr = capture["sourceRect"]
    content_area = max(1.0, float(capture["imgContentW"]) * float(capture["imgContentH"]))
    tight_box_page_ratio = (max(0.0, float(sr["w"])) * max(0.0, float(sr["h"]))) / content_area
    page_area_ratio = tight_box_page_ratio * opaque_fill_ratio

    touch_left = False
    touch_right = False
    touch_top = False
    touch_bottom = False
    nat_w = _finite_float(capture.get("naturalWidth"))
    nat_h = _finite_float(capture.get("naturalHeight"))
    if nat_w is not None and nat_h is not None and nat_w > 0.0 and nat_h > 0.0:
        tr = capture.get("tightNaturalRect")
        tx = _finite_float(tr.get("x")) if isinstance(tr, dict) else None
        ty = _finite_float(tr.get("y")) if isinstance(tr, dict) else None
        tw = _finite_float(tr.get("w")) if isinstance(tr, dict) else None
        th = _finite_float(tr.get("h")) if isinstance(tr, dict) else None
        if tx is None or ty is None or tw is None or th is None or tw <= 0.0 or th <= 0.0:
            xform = compute_sticker_natural_transform(
                w,
                h,
                tight_natural_rect=tr,
                pads=capture.get("pads"),
                source_rect=sr,
                img_content_x=capture.get("imgContentX"),
                img_content_y=capture.get("imgContentY"),
                img_content_w=capture.get("imgContentW"),
                img_content_h=capture.get("imgContentH"),
                natural_w=int(nat_w),
                natural_h=int(nat_h),
            )
            if xform is not None:
                tx = float(xform["tight_x"])
                ty = float(xform["tight_y"])
                tw = float(xform["tight_w"])
                th = float(xform["tight_h"])
        if tx is not None and ty is not None and tw is not None and th is not None and tw > 0.0 and th > 0.0:
            touch_left = tx <= 1.5
            touch_top = ty <= 1.5
            touch_right = (tx + tw) >= (nat_w - 1.5)
            touch_bottom = (ty + th) >= (nat_h - 1.5)

    edge_3d = compute_sticker_3d_edge_metrics(
        sticker_img.tobytes(),
        w,
        h,
        touch_left=touch_left,
        touch_right=touch_right,
        touch_top=touch_top,
        touch_bottom=touch_bottom,
    )
    roi_border_clip_pixels = int(edge_3d["roiBorderClipPixels"])
    rim_dark_bleed_ratio = float(edge_3d["rimDarkBleedRatio"])
    contour_jaggedness_tv = float(edge_3d["contourJaggednessTv"])

    failures: list[str] = []
    if capture.get("style") != "natural_sticker":
        failures.append(f"unexpected popup style {capture.get('style')!r}")
    if page_area_ratio > max_page_area_ratio:
        failures.append(
            f"pageAreaRatio {page_area_ratio:.4f} > limit {max_page_area_ratio:.4f}"
        )
    if center_max_alpha <= 200:
        failures.append(f"centerMaxAlpha {center_max_alpha} <= 200")
    if core_opaque_ratio < HOLLOW_CORE_MIN_OPAQUE_RATIO:
        failures.append(
            f"hollowCoreRatio {core_opaque_ratio:.3f} < {HOLLOW_CORE_MIN_OPAQUE_RATIO:.2f}"
        )
    if corners != [0, 0, 0, 0]:
        failures.append(f"4-corner alpha not strictly 0: {corners}")
    if roi_border_clip_pixels > 0:
        failures.append(f"roiBorderClipPixels {roi_border_clip_pixels} > 0")
    # BESTBEFORE: v4.11 — rimDarkBleedRatio and contourJaggednessTv remain strict hard gates
    # on synthetic clean-bubble tests (host_bubble_detector_test.cpp, bubble-detector.test.cjs,
    # test_real_bubble_ratchet.py), and are recorded as non-blocking diagnostic telemetry on
    # real hand-drawn manga until partial open-ink-frame exemption, spiky-burst shape awareness,
    # and perimeter-normalized TV are calibrated for real-manga ratcheting (Maintainer 1A).
    css_filter = str(capture.get("cssFilter") or "")
    if "drop-shadow" in css_filter.lower():
        failures.append(f"forbidden CSS drop-shadow on sticker canvas: {css_filter!r}")

    metrics = {
        "opened": True,
        "passed": len(failures) == 0,
        "style": capture.get("style"),
        "neural": capture.get("neural"),
        "canvasWidth": w,
        "canvasHeight": h,
        "opaqueBbox": [bx0, by0, bx1, by1],
        "opaqueBboxWidth": bbox_w,
        "opaqueBboxHeight": bbox_h,
        "opaqueBboxArea": bbox_area,
        "opaquePixels": opaque_pixels,
        "opaqueFillRatio": round(opaque_fill_ratio, 5),
        "aspectRatio": round(aspect_ratio, 4),
        "tightBoxPageAreaRatio": round(tight_box_page_ratio, 5),
        "pageAreaRatio": round(page_area_ratio, 5),
        "maxPageAreaRatio": round(max_page_area_ratio, 4),
        "corners": corners,
        "centerMaxAlpha": center_max_alpha,
        "coreOpaqueRatio": round(core_opaque_ratio, 4),
        "roiBorderClipPixels": roi_border_clip_pixels,
        "rimDarkBleedRatio": round(rim_dark_bleed_ratio, 5),
        "contourJaggednessTv": round(contour_jaggedness_tv, 4),
        "sourceRect": {k: round(float(v), 2) for k, v in sr.items()},
        "popupRect": {k: round(float(v), 2) for k, v in capture["popupRect"].items()},
        "failures": failures,
    }
    return metrics, sticker_img


def compute_tap_vs_longpress_consistency(
    tap_metrics: dict[str, Any],
    lp_metrics: dict[str, Any],
    fail_threshold: float = CONSISTENCY_FAIL_THRESHOLD,
) -> tuple[float | None, float | None, float | None, bool, bool]:
    tap_opened = bool(tap_metrics.get("opened", bool(tap_metrics.get("opaqueBboxArea"))))
    lp_opened = bool(lp_metrics.get("opened", bool(lp_metrics.get("opaqueBboxArea"))))
    has_tap_area = bool(tap_metrics.get("opaqueBboxArea"))
    has_lp_area = bool(lp_metrics.get("opaqueBboxArea"))
    if not (tap_opened and lp_opened and has_tap_area and has_lp_area):
        one_sided = (tap_opened != lp_opened) or (has_tap_area != has_lp_area)
        return None, None, None, False, one_sided

    area_a = float(tap_metrics.get("pageAreaRatio") or 0.0)
    area_b = float(lp_metrics.get("pageAreaRatio") or 0.0)
    area_dev = abs(area_a - area_b) / max(area_a, area_b, 1e-9)

    ar_a = float(tap_metrics.get("aspectRatio") or 1.0)
    ar_b = float(lp_metrics.get("aspectRatio") or 1.0)
    aspect_dev = abs(ar_a - ar_b) / max(ar_a, ar_b, 1e-9)

    raw_a = float(tap_metrics["opaqueBboxArea"])
    raw_b = float(lp_metrics["opaqueBboxArea"])
    raw_canvas_area_dev = abs(raw_a - raw_b) / max(raw_a, raw_b, 1e-9)

    max_dev = max(area_dev, aspect_dev)
    cons_fail = max_dev > fail_threshold
    cons_warn = (not cons_fail) and (max_dev > CONSISTENCY_WARN_THRESHOLD)
    return (
        round(area_dev, 4),
        round(aspect_dev, 4),
        round(raw_canvas_area_dev, 4),
        cons_warn,
        cons_fail,
    )


def point_outside_rect(x: float, y: float, rect: dict[str, float] | None, pad: float = 8.0) -> bool:
    if not rect:
        return True
    return not (
        rect["x"] - pad <= x <= rect["x"] + rect["w"] + pad
        and rect["y"] - pad <= y <= rect["y"] + rect["h"] + pad
    )


def pick_best_case_for_zone(
    cases: list[dict[str, Any]],
    zone: str,
    preferred_ids: set[str] | None = None,
) -> dict[str, Any] | None:
    matching = [c for c in cases if c.get("zone") == zone]
    if not matching:
        return None
    if preferred_ids:
        preferred = [c for c in matching if c.get("id") in preferred_ids]
        if preferred:
            matching = preferred
    if zone == "center":
        return min(matching, key=lambda c: abs(c["nx"] - 0.5) + abs(c["ny"] - 0.5))
    if zone == "left_turn":
        return min(matching, key=lambda c: abs(c["nx"] - 0.16) + abs(c["ny"] - 0.5) * 0.5)
    return min(matching, key=lambda c: abs(c["nx"] - 0.84) + abs(c["ny"] - 0.5) * 0.5)


def pick_farthest_pair_same_page(cases: list[dict[str, Any]]) -> tuple[dict[str, Any], dict[str, Any]] | None:
    by_page: dict[str, list[dict[str, Any]]] = {}
    for c in cases:
        by_page.setdefault(c["page"], []).append(c)
    best_pair: tuple[dict[str, Any], dict[str, Any]] | None = None
    best_dist = -1.0
    for group in by_page.values():
        if len(group) < 2:
            continue
        for i in range(len(group)):
            for j in range(i + 1, len(group)):
                a, b = group[i], group[j]
                # Weight vertical separation heavier because portrait viewport is tall (915px vs 412px).
                d = math.hypot((a["nx"] - b["nx"]) * 1.0, (a["ny"] - b["ny"]) * 2.0)
                if d > best_dist:
                    best_dist = d
                    # Prefer smaller area-limit bubble as anchor so its popup is less likely to cover sibling.
                    best_pair = (a, b) if a["maxPageAreaRatio"] <= b["maxPageAreaRatio"] else (b, a)
    return best_pair


def run_conflict_matrix(
    page: Any,
    entry_url: str,
    book_title: str,
    page_map: dict[str, int],
    positive_cases: list[dict[str, Any]],
    negative_cases: list[dict[str, Any]],
    tracker: PageNetworkTracker,
    max_cases: int | None,
    preferred_positive_ids: set[str] | None = None,
) -> tuple[dict[str, Any], dict[str, int]]:
    """Execute the full 6-way gesture & menu conflict matrix (C1-C6)."""
    fetch_counts: dict[str, int] = {
        "same_page": 0,
        "neighbor_prefetch": 0,
        "non_neighbor": 0,
        "extra": 0,
    }
    checks: dict[str, dict[str, Any]] = {}

    def record_fetches(before_count: int, current_page: int) -> dict[str, int]:
        cls = classify_page_fetches(tracker.slice_since(before_count), current_page)
        same = len(cls["same_page"])
        neighbor = len(cls["neighbor_prefetch"])
        non_neighbor = len(cls["non_neighbor"])
        total = same + neighbor + non_neighbor
        fetch_counts["same_page"] += same
        fetch_counts["neighbor_prefetch"] += neighbor
        fetch_counts["non_neighbor"] += non_neighbor
        fetch_counts["extra"] += total
        return {
            "same": same,
            "neighbor": neighbor,
            "non_neighbor": non_neighbor,
            "extra": total,
        }

    # --- C1: Left & right turn-zone true bubble single click ---
    c1_details: list[dict[str, Any]] = []
    c1_pass = True
    c1_targets = [
        pick_best_case_for_zone(positive_cases, "left_turn", preferred_positive_ids),
        pick_best_case_for_zone(positive_cases, "right_turn", preferred_positive_ids),
    ]
    c1_targets = [c for c in c1_targets if c is not None]
    if not c1_targets:
        c1_pass = False
        c1_details.append({"passed": False, "error": "no left_turn or right_turn positive case in corpus"})
    for case in c1_targets:
        pnum = page_map[case["page"]]
        navigate_to_page(page, entry_url, pnum, book_title, tracker, has_loaded_reader=True)
        pt = compute_page_point(page, pnum, case["nx"], case["ny"])
        req_before = tracker.count()
        page.mouse.click(pt["x"], pt["y"])
        cap = wait_and_capture_sticker(page, pnum, capture_viewport_screenshot=False)
        fetches = record_fetches(req_before, pnum)
        cur_page = get_visible_page_num(page)
        overlay_open = is_overlay_visible(page, book_title)
        ok = bool(cap.get("opened")) and cur_page == pnum and not overlay_open and fetches["same"] == 0
        if not ok:
            c1_pass = False
        c1_details.append(
            {
                "caseId": case["id"],
                "zone": case["zone"],
                "pageNum": pnum,
                "opened": bool(cap.get("opened")),
                "pageUnchanged": cur_page == pnum,
                "overlayClosed": not overlay_open,
                "samePageRefetches": fetches["same"],
                "neighborPrefetchFetches": fetches["neighbor"],
                "nonNeighborPageFetches": fetches["non_neighbor"],
                "extraFetches": fetches["extra"],
                "passed": ok,
            }
        )
        close_popup_if_open(page)
    checks["C1"] = {"passed": c1_pass, "details": c1_details}

    # --- C2: Center menu-zone true bubble single click ---
    c2_details: list[dict[str, Any]] = []
    c2_case = pick_best_case_for_zone(positive_cases, "center", preferred_positive_ids)
    c2_pass = True
    if c2_case is None:
        c2_pass = False
        c2_details.append({"passed": False, "error": "no center positive case in corpus"})
    else:
        pnum = page_map[c2_case["page"]]
        navigate_to_page(page, entry_url, pnum, book_title, tracker, has_loaded_reader=True)
        pt = compute_page_point(page, pnum, c2_case["nx"], c2_case["ny"])
        req_before = tracker.count()
        page.mouse.click(pt["x"], pt["y"])
        cap = wait_and_capture_sticker(page, pnum, capture_viewport_screenshot=False)
        fetches = record_fetches(req_before, pnum)
        cur_page = get_visible_page_num(page)
        overlay_open = is_overlay_visible(page, book_title)
        ok = bool(cap.get("opened")) and cur_page == pnum and not overlay_open and fetches["same"] == 0
        c2_pass = ok
        c2_details.append(
            {
                "caseId": c2_case["id"],
                "zone": "center",
                "pageNum": pnum,
                "opened": bool(cap.get("opened")),
                "pageUnchanged": cur_page == pnum,
                "overlayClosed": not overlay_open,
                "samePageRefetches": fetches["same"],
                "neighborPrefetchFetches": fetches["neighbor"],
                "nonNeighborPageFetches": fetches["non_neighbor"],
                "extraFetches": fetches["extra"],
                "passed": ok,
            }
        )
        close_popup_if_open(page)
    checks["C2"] = {"passed": c2_pass, "details": c2_details}

    # --- C3: 1A deterministic close (left/right/center blank, sibling bubble, sticker canvas) ---
    c3_details: list[dict[str, Any]] = []
    c3_pass = True
    pair = pick_farthest_pair_same_page(positive_cases)
    anchor_case = pair[0] if pair else (positive_cases[0] if positive_cases else None)
    sibling_case = pair[1] if pair else None
    if anchor_case is None:
        c3_pass = False
        c3_details.append({"passed": False, "error": "no positive case available for C3"})
    else:
        pnum = page_map[anchor_case["page"]]
        navigate_to_page(page, entry_url, pnum, book_title, tracker, has_loaded_reader=True)
        anchor_pt = compute_page_point(page, pnum, anchor_case["nx"], anchor_case["ny"])
        sibling_pt = (
            compute_page_point(page, pnum, sibling_case["nx"], sibling_case["ny"])
            if sibling_case is not None
            else None
        )

        def run_c3_target(target_name: str, choose_xy: Any) -> None:
            nonlocal c3_pass
            close_popup_if_open(page)
            close_overlay_if_open(page, book_title)
            page.wait_for_timeout(120)
            req_before = tracker.count()
            page.mouse.click(anchor_pt["x"], anchor_pt["y"])
            cap = wait_and_capture_sticker(page, pnum, capture_viewport_screenshot=False)
            if not cap.get("opened"):
                c3_pass = False
                c3_details.append({"target": target_name, "passed": False, "error": "anchor bubble failed to open"})
                return
            # Wait >280ms so clicking the sticker canvas itself never registers as detail>=2 double-click.
            page.wait_for_timeout(300)
            xy = choose_xy(cap)
            if xy is None:
                close_popup_if_open(page)
                c3_pass = False
                c3_details.append({"target": target_name, "passed": False, "error": "no unobstructed click point"})
                return
            page.mouse.click(xy[0], xy[1])
            closed = False
            deadline = time.monotonic() + 3.0
            while time.monotonic() < deadline:
                if not is_popup_visible(page):
                    closed = True
                    break
                page.wait_for_timeout(50)
            page.wait_for_timeout(250)
            stayed_closed = not is_popup_visible(page)
            cur_page = get_visible_page_num(page)
            overlay_open = is_overlay_visible(page, book_title)
            fetches = record_fetches(req_before, pnum)
            ok = closed and stayed_closed and cur_page == pnum and not overlay_open and fetches["same"] == 0
            if not ok:
                c3_pass = False
                close_popup_if_open(page)
                close_overlay_if_open(page, book_title)
            c3_details.append(
                {
                    "target": target_name,
                    "clickXY": [round(xy[0], 1), round(xy[1], 1)],
                    "closed": closed and stayed_closed,
                    "pageUnchanged": cur_page == pnum,
                    "overlayClosed": not overlay_open,
                    "samePageRefetches": fetches["same"],
                    "neighborPrefetchFetches": fetches["neighbor"],
                    "nonNeighborPageFetches": fetches["non_neighbor"],
                    "extraFetches": fetches["extra"],
                    "passed": ok,
                }
            )

        def pick_outside(candidates: list[tuple[float, float]], cap: dict[str, Any]) -> tuple[float, float] | None:
            pr = cap.get("popupRect")
            for x, y in candidates:
                if point_outside_rect(x, y, pr, pad=8.0):
                    return (x, y)
            return None

        run_c3_target(
            "left_blank",
            lambda cap: pick_outside(
                [(20.0, 450.0), (20.0, 80.0), (20.0, 840.0), (70.0, 60.0), (70.0, 860.0)], cap
            ),
        )
        run_c3_target(
            "right_blank",
            lambda cap: pick_outside(
                [(392.0, 450.0), (392.0, 80.0), (392.0, 840.0), (342.0, 60.0), (342.0, 860.0)], cap
            ),
        )
        run_c3_target(
            "center_blank",
            lambda cap: pick_outside(
                [(206.0, 60.0), (206.0, 860.0), (206.0, 140.0), (206.0, 780.0), (206.0, 450.0)], cap
            ),
        )
        if sibling_pt is not None:
            def run_c3_sibling() -> None:
                nonlocal c3_pass
                # Try (anchor -> click sibling); if anchor's sticker covers sibling, swap roles.
                attempts = [(anchor_pt, sibling_pt), (sibling_pt, anchor_pt)]
                for open_pt, click_pt in attempts:
                    close_popup_if_open(page)
                    close_overlay_if_open(page, book_title)
                    page.wait_for_timeout(120)
                    req_before = tracker.count()
                    page.mouse.click(open_pt["x"], open_pt["y"])
                    cap = wait_and_capture_sticker(page, pnum, capture_viewport_screenshot=False)
                    if not cap.get("opened"):
                        continue
                    if not point_outside_rect(click_pt["x"], click_pt["y"], cap.get("popupRect"), pad=2.0):
                        close_popup_if_open(page)
                        continue
                    page.wait_for_timeout(300)
                    page.mouse.click(click_pt["x"], click_pt["y"])
                    closed = False
                    deadline = time.monotonic() + 3.0
                    while time.monotonic() < deadline:
                        if not is_popup_visible(page):
                            closed = True
                            break
                        page.wait_for_timeout(50)
                    page.wait_for_timeout(250)
                    stayed_closed = not is_popup_visible(page)
                    cur_page = get_visible_page_num(page)
                    overlay_open = is_overlay_visible(page, book_title)
                    fetches = record_fetches(req_before, pnum)
                    ok = closed and stayed_closed and cur_page == pnum and not overlay_open and fetches["same"] == 0
                    if not ok:
                        c3_pass = False
                        close_popup_if_open(page)
                        close_overlay_if_open(page, book_title)
                    c3_details.append(
                        {
                            "target": "sibling_bubble",
                            "clickXY": [round(click_pt["x"], 1), round(click_pt["y"], 1)],
                            "closed": closed and stayed_closed,
                            "pageUnchanged": cur_page == pnum,
                            "overlayClosed": not overlay_open,
                            "samePageRefetches": fetches["same"],
                            "neighborPrefetchFetches": fetches["neighbor"],
                            "nonNeighborPageFetches": fetches["non_neighbor"],
                            "extraFetches": fetches["extra"],
                            "passed": ok,
                        }
                    )
                    return
                c3_pass = False
                c3_details.append(
                    {"target": "sibling_bubble", "passed": False, "error": "could not find unobstructed sibling pair"}
                )

            run_c3_sibling()
        else:
            c3_details.append({"target": "sibling_bubble", "skipped": True, "passed": True})
        run_c3_target(
            "sticker_canvas",
            lambda cap: (
                cap["canvasRect"]["x"] + cap["canvasRect"]["w"] * 0.5,
                cap["canvasRect"]["y"] + cap["canvasRect"]["h"] * 0.5,
            ),
        )
    checks["C3"] = {"passed": c3_pass, "details": c3_details}

    # --- C4: Blank negative samples with bubble magnifier enabled (no sticker open) ---
    c4_details: list[dict[str, Any]] = []
    c4_pass = True
    for zone in ("left_turn", "right_turn", "center"):
        neg_case = pick_best_case_for_zone(negative_cases, zone)
        if neg_case is None:
            c4_pass = False
            c4_details.append({"zone": zone, "passed": False, "error": f"no negative case for zone {zone}"})
            continue
        pnum = page_map[neg_case["page"]]
        navigate_to_page(page, entry_url, pnum, book_title, tracker, has_loaded_reader=True)
        pt = compute_page_point(page, pnum, neg_case["nx"], neg_case["ny"])
        if zone == "center":
            req_before = tracker.count()
            page.mouse.click(pt["x"], pt["y"])
            overlay_opened = False
            deadline = time.monotonic() + 3.0
            while time.monotonic() < deadline:
                if is_overlay_visible(page, book_title):
                    overlay_opened = True
                    break
                page.wait_for_timeout(60)
            popup_opened = is_popup_visible(page)
            page_after_open = get_visible_page_num(page)
            fetches = record_fetches(req_before, pnum)
            # Tap center again to close overlay and restore clean state.
            overlay_closed_again = False
            if overlay_opened:
                page.wait_for_timeout(280)
                page.mouse.click(pt["x"], pt["y"])
                deadline2 = time.monotonic() + 3.0
                while time.monotonic() < deadline2:
                    if not is_overlay_visible(page, book_title):
                        overlay_closed_again = True
                        break
                    page.wait_for_timeout(60)
            if not overlay_closed_again:
                close_overlay_if_open(page, book_title)
            ok = (
                overlay_opened
                and overlay_closed_again
                and not popup_opened
                and page_after_open == pnum
                and fetches["same"] == 0
            )
            if not ok:
                c4_pass = False
            c4_details.append(
                {
                    "caseId": neg_case["id"],
                    "zone": zone,
                    "pageNum": pnum,
                    "overlayOpened": overlay_opened,
                    "overlayClosedAgain": overlay_closed_again,
                    "popupOpened": popup_opened,
                    "pageUnchanged": page_after_open == pnum,
                    "samePageRefetches": fetches["same"],
                    "neighborPrefetchFetches": fetches["neighbor"],
                    "nonNeighborPageFetches": fetches["non_neighbor"],
                    "extraFetches": fetches["extra"],
                    "passed": ok,
                }
            )
        else:
            page.mouse.click(pt["x"], pt["y"])
            flipped = False
            page_after = pnum
            deadline = time.monotonic() + 3.5
            while time.monotonic() < deadline:
                page_after = get_visible_page_num(page)
                if page_after is not None and page_after != pnum:
                    flipped = True
                    break
                page.wait_for_timeout(60)
            popup_opened = is_popup_visible(page)
            overlay_open = is_overlay_visible(page, book_title)
            ok = flipped and not popup_opened and not overlay_open
            if not ok:
                c4_pass = False
                close_popup_if_open(page)
                close_overlay_if_open(page, book_title)
            tracker.wait_quiet()
            c4_details.append(
                {
                    "caseId": neg_case["id"],
                    "zone": zone,
                    "pageBefore": pnum,
                    "pageAfter": page_after,
                    "flipped": flipped,
                    "popupOpened": popup_opened,
                    "overlayClosed": not overlay_open,
                    "passed": ok,
                }
            )
    checks["C4"] = {"passed": c4_pass, "details": c4_details}

    # --- C5: True bubble 560ms touch long-press (+350ms rest) & desktop right-click ---
    c5_details: list[dict[str, Any]] = []
    c5_pass = True
    c5_targets = [
        pick_best_case_for_zone(positive_cases, z, preferred_positive_ids)
        for z in ("left_turn", "center", "right_turn")
    ]
    c5_targets = [c for c in c5_targets if c is not None]
    if not c5_targets:
        c5_pass = False
        c5_details.append({"passed": False, "error": "no positive case available for C5"})
    for case in c5_targets:
        pnum = page_map[case["page"]]
        navigate_to_page(page, entry_url, pnum, book_title, tracker, has_loaded_reader=True)
        pt = compute_page_point(page, pnum, case["nx"], case["ny"])

        # C5a: 560ms touch long-press + 350ms rest
        req_before = tracker.count()
        lp_info = dispatch_touch_long_press(page, pnum, pt["x"], pt["y"])
        cap_lp = wait_and_capture_sticker(page, pnum, capture_viewport_screenshot=False)
        fetches_lp = record_fetches(req_before, pnum)
        cur_page_lp = get_visible_page_num(page)
        overlay_lp = is_overlay_visible(page, book_title)
        ok_lp = (
            lp_info["contextMenuDefaultPrevented"] is True
            and bool(cap_lp.get("opened"))
            and cur_page_lp == pnum
            and not overlay_lp
            and fetches_lp["same"] == 0
        )
        if not ok_lp:
            c5_pass = False
        close_popup_if_open(page)
        wait_suppression_cooldown(page, lp_info["touchEndMono"])

        # C5b: Desktop right-click
        req_before = tracker.count()
        rc_info = dispatch_desktop_right_click(page, pnum, pt["x"], pt["y"])
        cap_rc = wait_and_capture_sticker(page, pnum, capture_viewport_screenshot=False)
        fetches_rc = record_fetches(req_before, pnum)
        cur_page_rc = get_visible_page_num(page)
        overlay_rc = is_overlay_visible(page, book_title)
        ok_rc = (
            rc_info["contextMenuDefaultPrevented"] is True
            and bool(cap_rc.get("opened"))
            and cur_page_rc == pnum
            and not overlay_rc
            and fetches_rc["same"] == 0
        )
        if not ok_rc:
            c5_pass = False
        close_popup_if_open(page)
        wait_suppression_cooldown(page, rc_info["endMono"])

        c5_details.append(
            {
                "caseId": case["id"],
                "zone": case["zone"],
                "pageNum": pnum,
                "longPress": {
                    "contextMenuDefaultPrevented": lp_info["contextMenuDefaultPrevented"],
                    "opened": bool(cap_lp.get("opened")),
                    "pageUnchanged": cur_page_lp == pnum,
                    "overlayClosed": not overlay_lp,
                    "samePageRefetches": fetches_lp["same"],
                    "neighborPrefetchFetches": fetches_lp["neighbor"],
                    "nonNeighborPageFetches": fetches_lp["non_neighbor"],
                    "extraFetches": fetches_lp["extra"],
                    "passed": ok_lp,
                },
                "rightClick": {
                    "contextMenuDefaultPrevented": rc_info["contextMenuDefaultPrevented"],
                    "opened": bool(cap_rc.get("opened")),
                    "pageUnchanged": cur_page_rc == pnum,
                    "overlayClosed": not overlay_rc,
                    "samePageRefetches": fetches_rc["same"],
                    "neighborPrefetchFetches": fetches_rc["neighbor"],
                    "nonNeighborPageFetches": fetches_rc["non_neighbor"],
                    "extraFetches": fetches_rc["extra"],
                    "passed": ok_rc,
                },
                "passed": ok_lp and ok_rc,
            }
        )
    checks["C5"] = {"passed": c5_pass, "details": c5_details}

    # --- C6: Negative samples (blank/foliage/hair/night sky) 560ms long-press & desktop right-click (4A contract) ---
    c6_details: list[dict[str, Any]] = []
    c6_pass = True
    c6_targets = list(negative_cases)
    if max_cases is not None and max_cases > 0:
        c6_targets = c6_targets[: max(3, max_cases)]
    if not c6_targets:
        c6_pass = False
        c6_details.append({"passed": False, "error": "no negative cases in corpus for C6"})
    # Group C6 by CBZ page order for fast sequential stepping.
    c6_sorted = sorted(c6_targets, key=lambda c: (page_map[c["page"]], c["id"]))
    for neg_case in c6_sorted:
        pnum = page_map[neg_case["page"]]
        navigate_to_page(page, entry_url, pnum, book_title, tracker, has_loaded_reader=True)
        pt = compute_page_point(page, pnum, neg_case["nx"], neg_case["ny"])

        # C6a: 560ms touch long-press + release + 350ms rest
        req_before = tracker.count()
        lp_info = dispatch_touch_long_press(page, pnum, pt["x"], pt["y"])
        fetches_lp = record_fetches(req_before, pnum)
        fake_popup_lp = is_popup_visible(page) or page.locator('[data-reader-bubble-backdrop="true"]').count() > 0
        cur_page_lp = get_visible_page_num(page)
        overlay_lp = is_overlay_visible(page, book_title)
        ok_lp = (
            not fake_popup_lp
            and lp_info["contextMenuDefaultPrevented"] is False
            and cur_page_lp == pnum
            and not overlay_lp
            and fetches_lp["same"] == 0
        )
        if not ok_lp:
            c6_pass = False
            close_popup_if_open(page)
            close_overlay_if_open(page, book_title)
        wait_suppression_cooldown(page, lp_info["touchEndMono"], min_ms=250)

        # C6b: Desktop right-click
        req_before = tracker.count()
        rc_info = dispatch_desktop_right_click(page, pnum, pt["x"], pt["y"])
        page.wait_for_timeout(300)
        fetches_rc = record_fetches(req_before, pnum)
        fake_popup_rc = is_popup_visible(page) or page.locator('[data-reader-bubble-backdrop="true"]').count() > 0
        cur_page_rc = get_visible_page_num(page)
        overlay_rc = is_overlay_visible(page, book_title)
        ok_rc = (
            not fake_popup_rc
            and rc_info["contextMenuDefaultPrevented"] is False
            and cur_page_rc == pnum
            and not overlay_rc
            and fetches_rc["same"] == 0
        )
        if not ok_rc:
            c6_pass = False
            close_popup_if_open(page)
            close_overlay_if_open(page, book_title)

        c6_details.append(
            {
                "caseId": neg_case["id"],
                "zone": neg_case["zone"],
                "kind": neg_case["kind"],
                "pageNum": pnum,
                "longPress": {
                    "fakePopupOpened": fake_popup_lp,
                    "contextMenuDefaultPrevented": lp_info["contextMenuDefaultPrevented"],
                    "pageUnchanged": cur_page_lp == pnum,
                    "overlayClosed": not overlay_lp,
                    "samePageRefetches": fetches_lp["same"],
                    "neighborPrefetchFetches": fetches_lp["neighbor"],
                    "nonNeighborPageFetches": fetches_lp["non_neighbor"],
                    "extraFetches": fetches_lp["extra"],
                    "passed": ok_lp,
                },
                "rightClick": {
                    "fakePopupOpened": fake_popup_rc,
                    "contextMenuDefaultPrevented": rc_info["contextMenuDefaultPrevented"],
                    "pageUnchanged": cur_page_rc == pnum,
                    "overlayClosed": not overlay_rc,
                    "samePageRefetches": fetches_rc["same"],
                    "neighborPrefetchFetches": fetches_rc["neighbor"],
                    "nonNeighborPageFetches": fetches_rc["non_neighbor"],
                    "extraFetches": fetches_rc["extra"],
                    "passed": ok_rc,
                },
                "passed": ok_lp and ok_rc,
            }
        )
    checks["C6"] = {"passed": c6_pass, "details": c6_details}

    all_passed = all(bool(item["passed"]) for item in checks.values())
    return {"skipped": False, "passed": all_passed, "checks": checks}, fetch_counts


def load_pil_fonts(pil_font_mod: Any) -> dict[str, Any]:
    candidates = (
        "/usr/share/fonts/truetype/dejavu/DejaVuSansMono-Bold.ttf",
        "/usr/share/fonts/truetype/dejavu/DejaVuSans-Bold.ttf",
        "/usr/share/fonts/truetype/liberation/LiberationMono-Bold.ttf",
        "/usr/share/fonts/truetype/dejavu/DejaVuSans.ttf",
    )
    font_path = next((p for p in candidates if Path(p).is_file()), None)

    def make(size: int) -> Any:
        if font_path:
            try:
                return pil_font_mod.truetype(font_path, size)
            except Exception:
                pass
        try:
            return pil_font_mod.load_default(size=size)
        except TypeError:
            return pil_font_mod.load_default()

    return {
        "title": make(20),
        "head": make(13),
        "body": make(12),
        "small": make(11),
    }


def make_magenta_checkerboard(pil_image_mod: Any, pil_draw_mod: Any, width: int, height: int) -> Any:
    """Create a bright #FF00FF / #CC00CC 12px checkerboard RGBA image."""
    c = CHECKER_CELL_PX
    tile = pil_image_mod.new("RGBA", (c * 2, c * 2), MAGENTA_LIGHT)
    td = pil_draw_mod.Draw(tile)
    td.rectangle([c, 0, c * 2 - 1, c - 1], fill=MAGENTA_DARK)
    td.rectangle([0, c, c - 1, c * 2 - 1], fill=MAGENTA_DARK)
    board = pil_image_mod.new("RGBA", (width, height), MAGENTA_LIGHT)
    for y in range(0, height, c * 2):
        for x in range(0, width, c * 2):
            board.paste(tile, (x, y))
    return board


def _finite_float(val: Any) -> float | None:
    if val is None or isinstance(val, bool):
        return None
    try:
        f = float(val)
    except (TypeError, ValueError):
        return None
    return f if math.isfinite(f) else None


def compute_sticker_natural_transform(
    sticker_w: int,
    sticker_h: int,
    tight_natural_rect: dict[str, Any] | None = None,
    pads: dict[str, Any] | None = None,
    source_rect: dict[str, Any] | None = None,
    img_content_x: float | None = None,
    img_content_y: float | None = None,
    img_content_w: float | None = None,
    img_content_h: float | None = None,
    natural_w: int | None = None,
    natural_h: int | None = None,
) -> dict[str, Any] | None:
    """Compute exact sticker-pixel -> original-page natural-pixel affine scale & origin.

    Prefers DOM dataset ``tightNaturalRect`` + ``pads`` exposed by ReaderBubbleMagnifier;
    falls back to inverting ``sourceRect`` against ``(imgContentX/Y/W/H, naturalW/H)``
    with zero pads (e.g. classic_card or legacy captures).
    """
    if sticker_w <= 0 or sticker_h <= 0:
        return None

    if isinstance(tight_natural_rect, dict) and isinstance(pads, dict):
        tr_x = _finite_float(tight_natural_rect.get("x"))
        tr_y = _finite_float(tight_natural_rect.get("y"))
        tr_w = _finite_float(tight_natural_rect.get("w"))
        tr_h = _finite_float(tight_natural_rect.get("h"))
        pad_l = _finite_float(pads.get("left"))
        pad_t = _finite_float(pads.get("top"))
        pad_r = _finite_float(pads.get("right"))
        pad_b = _finite_float(pads.get("bottom"))
        if (
            tr_x is not None
            and tr_y is not None
            and tr_w is not None
            and tr_h is not None
            and tr_w > 0.0
            and tr_h > 0.0
            and pad_l is not None
            and pad_t is not None
            and pad_r is not None
            and pad_b is not None
            and pad_l >= 0.0
            and pad_t >= 0.0
            and pad_r >= 0.0
            and pad_b >= 0.0
        ):
            tight_w = float(sticker_w) - pad_l - pad_r
            tight_h = float(sticker_h) - pad_t - pad_b
            if tight_w > 0.0 and tight_h > 0.0:
                nat_per_sx = tr_w / tight_w
                nat_per_sy = tr_h / tight_h
                return {
                    "nat_x0": tr_x - pad_l * nat_per_sx,
                    "nat_y0": tr_y - pad_t * nat_per_sy,
                    "nat_per_sx": nat_per_sx,
                    "nat_per_sy": nat_per_sy,
                    "tight_x": tr_x,
                    "tight_y": tr_y,
                    "tight_w": tr_w,
                    "tight_h": tr_h,
                    "pad_l": pad_l,
                    "pad_t": pad_t,
                    "pad_r": pad_r,
                    "pad_b": pad_b,
                    "mode": "dataset",
                }

    if isinstance(source_rect, dict):
        sr_x = _finite_float(source_rect.get("x"))
        sr_y = _finite_float(source_rect.get("y"))
        sr_w = _finite_float(source_rect.get("w"))
        sr_h = _finite_float(source_rect.get("h"))
        cx = _finite_float(img_content_x)
        cy = _finite_float(img_content_y)
        cw = _finite_float(img_content_w)
        ch = _finite_float(img_content_h)
        nw = _finite_float(natural_w)
        nh = _finite_float(natural_h)
        if (
            sr_x is not None
            and sr_y is not None
            and sr_w is not None
            and sr_h is not None
            and sr_w > 0.0
            and sr_h > 0.0
            and cx is not None
            and cy is not None
            and cw is not None
            and ch is not None
            and cw > 0.0
            and ch > 0.0
            and nw is not None
            and nh is not None
            and nw > 0.0
            and nh > 0.0
        ):
            scale_x = nw / cw
            scale_y = nh / ch
            tr_x = (sr_x - cx) * scale_x
            tr_y = (sr_y - cy) * scale_y
            tr_w = sr_w * scale_x
            tr_h = sr_h * scale_y
            nat_per_sx = tr_w / float(sticker_w)
            nat_per_sy = tr_h / float(sticker_h)
            return {
                "nat_x0": tr_x,
                "nat_y0": tr_y,
                "nat_per_sx": nat_per_sx,
                "nat_per_sy": nat_per_sy,
                "tight_x": tr_x,
                "tight_y": tr_y,
                "tight_w": tr_w,
                "tight_h": tr_h,
                "pad_l": 0.0,
                "pad_t": 0.0,
                "pad_r": 0.0,
                "pad_b": 0.0,
                "mode": "sourceRect_fallback",
            }

    return None


def _extract_sticker_geo(capture: dict[str, Any]) -> dict[str, Any] | None:
    if not capture.get("opened"):
        return None
    return {
        "tightNaturalRect": capture.get("tightNaturalRect"),
        "pads": capture.get("pads"),
        "sourceRect": capture.get("sourceRect"),
        "imgContentX": capture.get("imgContentX"),
        "imgContentY": capture.get("imgContentY"),
        "imgContentW": capture.get("imgContentW"),
        "imgContentH": capture.get("imgContentH"),
        "naturalWidth": capture.get("naturalWidth"),
        "naturalHeight": capture.get("naturalHeight"),
    }


def render_sticker_on_magenta(
    pil_image_mod: Any,
    pil_draw_mod: Any,
    sticker_img: Any | None,
    panel_w: int,
    panel_h: int,
    header_text: str,
    fonts: dict[str, Any],
    error_label: str | None = None,
    page_img: Any | None = None,
    sticker_geo: dict[str, Any] | None = None,
    pil_chops_mod: Any | None = None,
) -> Any:
    panel = pil_image_mod.new("RGBA", (panel_w, panel_h), (22, 27, 34, 255))
    draw = pil_draw_mod.Draw(panel)
    bar_h = 26
    draw.rectangle([0, 0, panel_w - 1, bar_h - 1], fill=(22, 27, 34, 255))
    draw.text((8, 6), header_text, fill=(230, 237, 243, 255), font=fonts["small"])

    body_h = panel_h - bar_h
    checker = make_magenta_checkerboard(pil_image_mod, pil_draw_mod, panel_w, body_h)

    resampling = getattr(pil_image_mod, "Resampling", pil_image_mod)
    resample_nearest = getattr(resampling, "NEAREST")
    resample_bilinear = getattr(resampling, "BILINEAR")
    resample_lanczos = getattr(resampling, "LANCZOS")

    if sticker_img is not None and sticker_img.width > 0 and sticker_img.height > 0:
        max_w = max(1, panel_w - 12)
        max_h = max(1, body_h - 12)
        target_scale = min(2.0, max_w / float(sticker_img.width), max_h / float(sticker_img.height))
        rw = max(1, int(round(sticker_img.width * target_scale)))
        rh = max(1, int(round(sticker_img.height * target_scale)))
        resample = resample_nearest if target_scale >= 1.0 else resample_lanczos
        scaled = sticker_img.resize((rw, rh), resample)
        ox = (panel_w - rw) // 2
        oy = (body_h - rh) // 2

        # Co-axial 75% magenta checkerboard + 25% grayscale original-page ghost backdrop.
        if page_img is not None and sticker_geo is not None:
            xform = compute_sticker_natural_transform(
                sticker_w=sticker_img.width,
                sticker_h=sticker_img.height,
                tight_natural_rect=sticker_geo.get("tightNaturalRect"),
                pads=sticker_geo.get("pads"),
                source_rect=sticker_geo.get("sourceRect"),
                img_content_x=sticker_geo.get("imgContentX"),
                img_content_y=sticker_geo.get("imgContentY"),
                img_content_w=sticker_geo.get("imgContentW"),
                img_content_h=sticker_geo.get("imgContentH"),
                natural_w=sticker_geo.get("naturalWidth") or page_img.width,
                natural_h=sticker_geo.get("naturalHeight") or page_img.height,
            )
            if xform is not None:
                eff_scale_x = rw / float(sticker_img.width)
                eff_scale_y = rh / float(sticker_img.height)
                a = xform["nat_per_sx"] / eff_scale_x
                c = xform["nat_x0"] - ox * a
                e = xform["nat_per_sy"] / eff_scale_y
                f = xform["nat_y0"] - oy * e
                page_gray_rgba = page_img.convert("L").convert("RGBA")
                transform_cls = getattr(pil_image_mod, "Transform", pil_image_mod)
                transform_affine = getattr(transform_cls, "AFFINE")
                ghost_rgba = page_gray_rgba.transform(
                    (panel_w, body_h),
                    transform_affine,
                    (a, 0.0, c, 0.0, e, f),
                    resample=resample_bilinear,
                    fillcolor=(0, 0, 0, 0),
                )
                valid_mask = ghost_rgba.getchannel("A")
                blended_rgb = pil_image_mod.blend(
                    checker.convert("RGB"),
                    ghost_rgba.convert("RGB"),
                    0.25,
                ).convert("RGBA")
                checker = pil_image_mod.composite(blended_rgb, checker, valid_mask)

        # Straight-Alpha foreground composite unchanged: interior holes still reveal 75% magenta.
        checker.alpha_composite(scaled, (ox, oy))

        # Closed 1px #00FF00 4-neighbor exterior contour around mask = (alpha >= 128).
        chops = pil_chops_mod
        if chops is None:
            from PIL import ImageChops as chops  # type: ignore[no-redef]
        full_alpha = pil_image_mod.new("L", (panel_w, body_h), 0)
        full_alpha.paste(scaled.getchannel("A"), (ox, oy))
        mask = full_alpha.point(_ALPHA128_LUT)

        def _shift_mask(src: Any, dx: int, dy: int) -> Any:
            dst = pil_image_mod.new("L", (panel_w, body_h), 0)
            x0 = max(0, -dx)
            y0 = max(0, -dy)
            x1 = min(panel_w, panel_w - dx)
            y1 = min(body_h, body_h - dy)
            if x1 > x0 and y1 > y0:
                dst.paste(src.crop((x0, y0, x1, y1)), (max(0, dx), max(0, dy)))
            return dst

        dilated = chops.lighter(
            chops.lighter(_shift_mask(mask, -1, 0), _shift_mask(mask, 1, 0)),
            chops.lighter(_shift_mask(mask, 0, -1), _shift_mask(mask, 0, 1)),
        )
        outline_mask = chops.subtract(dilated, mask)
        green_layer = pil_image_mod.new("RGBA", (panel_w, body_h), OUTLINE_GREEN)
        checker = pil_image_mod.composite(green_layer, checker, outline_mask)

        scale_badge = f"{target_scale:.2f}x ({sticker_img.width}x{sticker_img.height})"
        bd = pil_draw_mod.Draw(checker)
        bd.rectangle([4, body_h - 20, min(panel_w - 4, 4 + len(scale_badge) * 7 + 10), body_h - 3], fill=(0, 0, 0, 180))
        bd.text((8, body_h - 18), scale_badge, fill=(255, 255, 255, 255), font=fonts["small"])
    else:
        bd = pil_draw_mod.Draw(checker)
        bd.rectangle([16, body_h // 2 - 22, panel_w - 16, body_h // 2 + 22], fill=(140, 18, 28, 235))
        bd.text((24, body_h // 2 - 8), error_label or "NO STICKER RENDERED", fill=(255, 255, 255, 255), font=fonts["body"])

    panel.paste(checker, (0, bar_h))
    draw.rectangle([0, 0, panel_w - 1, panel_h - 1], outline=(48, 54, 61, 255), width=1)
    return panel


def render_source_context_crop(
    pil_image_mod: Any,
    pil_draw_mod: Any,
    page_img: Any,
    case: dict[str, Any],
    panel_w: int,
    panel_h: int,
    fonts: dict[str, Any],
) -> Any:
    """Render 2x magnified crop around (nx, ny) with crisp thin red crosshair and case labels."""
    panel = pil_image_mod.new("RGBA", (panel_w, panel_h), (22, 27, 34, 255))
    draw = pil_draw_mod.Draw(panel)
    bar_h = 40
    draw.rectangle([0, 0, panel_w - 1, bar_h - 1], fill=(22, 27, 34, 255))
    line1 = f"{case['id']} | {case['archetype']}"
    line2 = f"zone={case['zone']}  pt=({case['nx']:.3f}, {case['ny']:.3f})  lim={case['maxPageAreaRatio']*100:.0f}%"
    draw.text((8, 4), line1[:56], fill=(255, 255, 255, 255), font=fonts["body"])
    draw.text((8, 21), line2[:62], fill=(139, 148, 158, 255), font=fonts["small"])

    view_w = panel_w
    view_h = panel_h - bar_h
    iw, ih = page_img.size
    px = case["nx"] * iw
    py = case["ny"] * ih

    # 2x magnification window in source coordinates.
    crop_w = min(iw, max(32, int(round(view_w / 2.0))))
    crop_h = min(ih, max(32, int(round(view_h / 2.0))))
    x0 = int(round(px - crop_w / 2.0))
    y0 = int(round(py - crop_h / 2.0))
    x0 = max(0, min(iw - crop_w, x0))
    y0 = max(0, min(ih - crop_h, y0))
    x1 = min(iw, x0 + crop_w)
    y1 = min(ih, y0 + crop_h)

    resampling = getattr(pil_image_mod, "Resampling", pil_image_mod)
    resample_lanczos = getattr(resampling, "LANCZOS")
    cropped = page_img.crop((x0, y0, x1, y1)).convert("RGBA")
    scale = min(view_w / float(cropped.width), view_h / float(cropped.height))
    rw = max(1, int(round(cropped.width * scale)))
    rh = max(1, int(round(cropped.height * scale)))
    resized = cropped.resize((rw, rh), resample_lanczos)

    canvas = pil_image_mod.new("RGBA", (view_w, view_h), (13, 17, 23, 255))
    ox = (view_w - rw) // 2
    oy = (view_h - rh) // 2
    canvas.paste(resized, (ox, oy))

    # Draw thin red crosshair at exact mapped (nx, ny) point.
    mx = ox + (px - x0) * scale
    my = oy + (py - y0) * scale
    cd = pil_draw_mod.Draw(canvas)
    arm = 16
    cd.line([(mx - arm, my), (mx + arm, my)], fill=(255, 32, 32, 255), width=2)
    cd.line([(mx, my - arm), (mx, my + arm)], fill=(255, 32, 32, 255), width=2)
    cd.ellipse([mx - 6, my - 6, mx + 6, my + 6], outline=(255, 32, 32, 255), width=2)

    panel.paste(canvas, (0, bar_h))
    draw.rectangle([0, 0, panel_w - 1, panel_h - 1], outline=(48, 54, 61, 255), width=1)
    return panel


def draw_badge(
    draw: Any,
    x: int,
    y: int,
    w: int,
    h: int,
    text: str,
    bg: tuple[int, int, int, int],
    font: Any,
    fg: tuple[int, int, int, int] = (255, 255, 255, 255),
) -> None:
    draw.rounded_rectangle([x, y, x + w, y + h], radius=5, fill=bg)
    draw.text((x + 8, y + max(2, (h - 14) // 2)), text, fill=fg, font=font)


def render_viewport_and_badges_panel(
    pil_image_mod: Any,
    pil_draw_mod: Any,
    result: dict[str, Any],
    viewport_png: bytes | None,
    conflicts: dict[str, Any],
    panel_w: int,
    panel_h: int,
    fonts: dict[str, Any],
) -> Any:
    panel = pil_image_mod.new("RGBA", (panel_w, panel_h), (22, 27, 34, 255))
    draw = pil_draw_mod.Draw(panel)

    # Left sub-area: scaled mobile viewport screenshot (412x915 -> ~156x346).
    vp_slot_w = 162
    vp_slot_h = panel_h - 12
    vp_x, vp_y = 6, 6
    draw.rectangle([vp_x, vp_y, vp_x + vp_slot_w, vp_y + vp_slot_h], fill=(10, 12, 16, 255), outline=(48, 54, 61, 255))
    resampling = getattr(pil_image_mod, "Resampling", pil_image_mod)
    resample_lanczos = getattr(resampling, "LANCZOS")
    if viewport_png:
        vp_img = pil_image_mod.open(io.BytesIO(viewport_png)).convert("RGBA")
        sc = min((vp_slot_w - 4) / float(vp_img.width), (vp_slot_h - 4) / float(vp_img.height))
        vw = max(1, int(round(vp_img.width * sc)))
        vh = max(1, int(round(vp_img.height * sc)))
        vp_resized = vp_img.resize((vw, vh), resample_lanczos)
        panel.paste(vp_resized, (vp_x + (vp_slot_w - vw) // 2, vp_y + (vp_slot_h - vh) // 2))
    else:
        draw.text((vp_x + 18, vp_y + vp_slot_h // 2 - 8), "NO PREVIEW", fill=(248, 81, 73, 255), font=fonts["small"])

    # Right sub-area: structured green/red/yellow diagnostic badges (strictly within SHEET_ROW_H=360).
    bx = vp_x + vp_slot_w + 10
    bw = panel_w - bx - 8
    by = 8

    GREEN = (31, 136, 61, 255)
    RED = (207, 34, 46, 255)
    YELLOW = (176, 136, 0, 255)
    SLATE = (48, 54, 61, 255)

    passed = bool(result.get("passed"))
    warn = bool(result.get("consistencyWarn"))
    cons_fail = bool(result.get("consistencyFail"))
    tap = result.get("tap") or {}
    lp = result.get("longPress") or {}
    both_opened = bool(tap.get("opened")) and bool(lp.get("opened"))
    if not passed:
        verdict_text = "VERDICT: FAIL (TAP!=LP)" if (cons_fail and both_opened) else "VERDICT: FAIL"
        draw_badge(draw, bx, by, bw, 26, verdict_text, RED, fonts["head"])
    elif warn:
        draw_badge(draw, bx, by, bw, 26, "VERDICT: PASS (WARN)", YELLOW, fonts["head"])
    else:
        draw_badge(draw, bx, by, bw, 26, "VERDICT: PASS", GREEN, fonts["head"])
    by += 31

    lim = float(result.get("maxPageAreaRatio") or 0.28)

    tap_area = tap.get("pageAreaRatio")
    if tap_area is not None:
        area_ok = float(tap_area) <= lim
        draw_badge(
            draw,
            bx,
            by,
            bw,
            22,
            f"Tap Area: {tap_area*100:.2f}% / {lim*100:.0f}%",
            GREEN if area_ok else RED,
            fonts["small"],
        )
    else:
        draw_badge(draw, bx, by, bw, 22, "Tap Area: N/A (FAIL)", RED, fonts["small"])
    by += 26

    lp_area = lp.get("pageAreaRatio")
    if lp_area is not None:
        lp_ok = float(lp_area) <= lim and bool(lp.get("passed"))
        draw_badge(
            draw,
            bx,
            by,
            bw,
            22,
            f"LP  Area: {lp_area*100:.2f}% / {lim*100:.0f}%",
            GREEN if lp_ok else RED,
            fonts["small"],
        )
    else:
        draw_badge(draw, bx, by, bw, 22, "LP  Area: N/A (FAIL)", RED, fonts["small"])
    by += 26

    corners = tap.get("corners")
    corners_ok = corners == [0, 0, 0, 0]
    draw_badge(
        draw,
        bx,
        by,
        bw,
        22,
        f"4-Corner=0: {'OK' if corners_ok else str(corners)}",
        GREEN if corners_ok else RED,
        fonts["small"],
    )
    by += 26

    cmax = tap.get("centerMaxAlpha")
    cmax_ok = cmax is not None and int(cmax) > 200
    draw_badge(
        draw,
        bx,
        by,
        bw,
        22,
        f"CenterMaxA: {cmax if cmax is not None else 'N/A'} (>200)",
        GREEN if cmax_ok else RED,
        fonts["small"],
    )
    by += 26

    tap_core = tap.get("coreOpaqueRatio")
    lp_core = lp.get("coreOpaqueRatio")
    if tap_core is not None and lp_core is not None:
        core_ok = (
            float(tap_core) >= HOLLOW_CORE_MIN_OPAQUE_RATIO
            and float(lp_core) >= HOLLOW_CORE_MIN_OPAQUE_RATIO
        )
        core_text = f"CoreA>=180: T{float(tap_core)*100:.0f}% L{float(lp_core)*100:.0f}% (>=60%)"
    elif tap_core is not None:
        core_ok = float(tap_core) >= HOLLOW_CORE_MIN_OPAQUE_RATIO
        core_text = f"CoreA>=180: {float(tap_core)*100:.0f}% (>=60%)"
    elif lp_core is not None:
        core_ok = False
        core_text = f"CoreA>=180: T-N/A L{float(lp_core)*100:.0f}% (>=60%)"
    else:
        core_ok = False
        core_text = "CoreA>=180: N/A (>=60%)"
    draw_badge(
        draw,
        bx,
        by,
        bw,
        22,
        core_text,
        GREEN if core_ok else RED,
        fonts["small"],
    )
    by += 26

    adev = result.get("tapVsLongPressAreaDev")
    ardev = result.get("tapVsLongPressAspectDev")
    if adev is not None and ardev is not None:
        cons_text = f"Tap~LP dA={adev*100:.1f}% dAR={ardev*100:.1f}%"
        cons_bg = RED if cons_fail else (YELLOW if warn else GREEN)
    else:
        cons_text = "Tap~LP: MISMATCH"
        cons_bg = RED
    draw_badge(draw, bx, by, bw, 22, cons_text, cons_bg, fonts["small"])
    by += 26

    # Compact C1..C6 matrix strip
    if conflicts.get("skipped"):
        draw_badge(draw, bx, by, bw, 22, "C1..C6: SKIPPED", SLATE, fonts["small"])
        by += 26
    else:
        checks = conflicts.get("checks") or {}
        parts = [f"{k}:{'OK' if checks.get(k, {}).get('passed') else 'NO'}" for k in ("C1", "C2", "C3", "C4", "C5", "C6")]
        all_c_ok = bool(conflicts.get("passed"))
        draw_badge(draw, bx, by, bw, 22, " ".join(parts[:3]), GREEN if all_c_ok else RED, fonts["small"])
        by += 25
        draw_badge(draw, bx, by, bw, 22, " ".join(parts[3:]), GREEN if all_c_ok else RED, fonts["small"])
        by += 26

    # Extra metadata / failure notes (clamped strictly inside panel_h)
    cm_prev = result.get("longPressContextMenuDefaultPrevented")
    meta_line = f"neural={tap.get('neural', '?')} cmPrev={cm_prev}"
    if by + 13 <= panel_h - 4:
        draw.text((bx + 2, by), meta_line[:36], fill=(139, 148, 158, 255), font=fonts["small"])
        by += 15
    for fail in (result.get("failures") or [])[:4]:
        if by + 13 > panel_h - 4:
            break
        draw.text((bx + 2, by), f"! {str(fail)[:34]}", fill=(255, 123, 114, 255), font=fonts["small"])
        by += 14

    border_col = GREEN if (passed and not warn) else (YELLOW if passed else RED)
    draw.rectangle([0, 0, panel_w - 1, panel_h - 1], outline=border_col, width=2)
    return panel


def generate_contact_sheets(
    out_dir: Path,
    corpus_dir: Path,
    positive_results: list[dict[str, Any]],
    artifacts_by_id: dict[str, dict[str, Any]],
    conflicts: dict[str, Any],
    browser_name: str,
    commit_sha: str,
    same_page_refetches: int,
    neighbor_prefetch_fetches: int,
    non_neighbor_page_fetches: int,
    prefetch_warning: bool,
    pil_image_mod: Any,
    pil_draw_mod: Any,
    pil_font_mod: Any,
) -> list[dict[str, Any]]:
    """Render paginated #FF00FF+Ghost+1px#00FF00 2x visual inspection sheets (strictly <= 1800x2400 px)."""
    fonts = load_pil_fonts(pil_font_mod)
    pages_dir = corpus_dir / "pages"
    loaded_pages: dict[str, Any] = {}

    def get_page_image(page_name: str) -> Any:
        if page_name not in loaded_pages:
            loaded_pages[page_name] = pil_image_mod.open(pages_dir / page_name).convert("RGB")
        return loaded_pages[page_name]

    col1_w = 460
    col2_w = 720
    col3_w = SHEET_WIDTH - SHEET_PAD * 2 - col1_w - col2_w - 24  # 444px
    sub_gap = 12
    sub_w = (col2_w - sub_gap) // 2  # 354px

    total_sheets = max(1, math.ceil(len(positive_results) / float(ROWS_PER_SHEET)))
    sheet_records: list[dict[str, Any]] = []

    pass_count = sum(1 for r in positive_results if r.get("passed"))
    fail_count = len(positive_results) - pass_count
    warn_count = sum(1 for r in positive_results if r.get("consistencyWarn"))
    bg_prefetch_total = neighbor_prefetch_fetches + non_neighbor_page_fetches
    bg_prefetch_label = f"{bg_prefetch_total} (WARN)" if prefetch_warning else str(bg_prefetch_total)

    for sheet_idx in range(total_sheets):
        chunk = positive_results[sheet_idx * ROWS_PER_SHEET : (sheet_idx + 1) * ROWS_PER_SHEET]
        n_rows = max(1, len(chunk))
        sheet_h = SHEET_HEADER_H + SHEET_PAD + n_rows * SHEET_ROW_H + max(0, n_rows - 1) * SHEET_ROW_GAP + SHEET_PAD
        assert SHEET_WIDTH <= MAX_SHEET_WIDTH and sheet_h <= MAX_SHEET_HEIGHT, (
            f"contact sheet exceeds 1800x2400 cap: {SHEET_WIDTH}x{sheet_h}"
        )

        sheet = pil_image_mod.new("RGBA", (SHEET_WIDTH, sheet_h), (13, 17, 23, 255))
        draw = pil_draw_mod.Draw(sheet)

        # Header banner
        draw.rectangle([0, 0, SHEET_WIDTH - 1, SHEET_HEADER_H - 1], fill=(22, 27, 34, 255))
        draw.line([(0, SHEET_HEADER_H - 1), (SHEET_WIDTH, SHEET_HEADER_H - 1)], fill=(48, 54, 61, 255), width=2)
        title = (
            f"Real-Manga Bubble Visual Sheet {sheet_idx + 1}/{total_sheets}  |  "
            f"browser={browser_name}  commit={commit_sha}  viewport={VIEWPORT_WIDTH}x{VIEWPORT_HEIGHT}@{VIEWPORT_DPR}x"
        )
        c_summary = "C1-C6:SKIP" if conflicts.get("skipped") else ("C1-C6:PASS" if conflicts.get("passed") else "C1-C6:FAIL")
        subtitle = (
            f"Positive: {pass_count}/{len(positive_results)} PASS, {fail_count} FAIL, {warn_count} WARN  |  "
            f"samePageRefetches={same_page_refetches} | bgPrefetch={bg_prefetch_label}  |  {c_summary}  |  "
            f"75% #FF00FF + 25% Ghost + 1px #00FF00"
        )
        draw.text((16, 12), title, fill=(240, 246, 252, 255), font=fonts["title"])
        draw.text((16, 42), subtitle, fill=(139, 148, 158, 255), font=fonts["body"])

        for row_i, res in enumerate(chunk):
            ry = SHEET_HEADER_H + SHEET_PAD + row_i * (SHEET_ROW_H + SHEET_ROW_GAP)
            art = artifacts_by_id.get(res["id"], {})
            page_img = get_page_image(res["page"])

            # Col 1: Source context crop + red crosshair
            col1 = render_source_context_crop(pil_image_mod, pil_draw_mod, page_img, res, col1_w, SHEET_ROW_H, fonts)
            sheet.paste(col1, (SHEET_PAD, ry))

            # Col 2: 75% #FF00FF + 25% Ghost + 1px #00FF00 with Tap (2x) and Long-Press (2x) side-by-side
            c2_x = SHEET_PAD + col1_w + 12
            tap_panel = render_sticker_on_magenta(
                pil_image_mod,
                pil_draw_mod,
                art.get("tapImage"),
                sub_w,
                SHEET_ROW_H,
                "TAP | 75% #FF00FF + 25% Ghost + 1px #00FF00",
                fonts,
                error_label="TAP FAILED",
                page_img=page_img,
                sticker_geo=art.get("tapGeo"),
            )
            lp_panel = render_sticker_on_magenta(
                pil_image_mod,
                pil_draw_mod,
                art.get("lpImage"),
                sub_w,
                SHEET_ROW_H,
                "LP 560ms | 75% #FF00FF + 25% Ghost + 1px #00FF00",
                fonts,
                error_label="LONG-PRESS FAILED",
                page_img=page_img,
                sticker_geo=art.get("lpGeo"),
            )
            sheet.paste(tap_panel, (c2_x, ry))
            sheet.paste(lp_panel, (c2_x + sub_w + sub_gap, ry))

            # Col 3: Mobile viewport preview + diagnostic badges
            c3_x = c2_x + col2_w + 12
            col3 = render_viewport_and_badges_panel(
                pil_image_mod,
                pil_draw_mod,
                res,
                art.get("viewportPng"),
                conflicts,
                col3_w,
                SHEET_ROW_H,
                fonts,
            )
            sheet.paste(col3, (c3_x, ry))

        filename = f"contact_sheet_part{sheet_idx + 1}.png"
        out_path = out_dir / filename
        sheet.convert("RGB").save(out_path, format="PNG", optimize=True)
        sheet_records.append(
            {
                "file": filename,
                "width": SHEET_WIDTH,
                "height": sheet_h,
                "cases": [r["id"] for r in chunk],
            }
        )

    return sheet_records


def write_markdown_summary(out_dir: Path, report: dict[str, Any]) -> Path:
    summary = report["summary"]
    conflicts = report["conflicts"]
    ratchet = report.get("ratchet") if isinstance(report.get("ratchet"), dict) else None
    verdict = str(report.get("verdict") or ("PASS" if report["passed"] else "FAIL"))
    same_page = int(report.get("samePageRefetches", 0))
    neighbor_prefetch = int(report.get("neighborPrefetchFetches", 0))
    non_neighbor = int(report.get("nonNeighborPageFetches", 0))
    bg_prefetch = neighbor_prefetch + non_neighbor
    prefetch_warn = bool(report.get("prefetchWarning", False))
    bg_prefetch_label = f"{bg_prefetch} (WARN)" if prefetch_warn else str(bg_prefetch)
    cons_fail_count = int(summary.get("consistencyFailCount", 0))
    lines: list[str] = [
        f"# Real-Manga Bubble Visual & Conflict Verification ({verdict})",
        "",
    ]
    if ratchet and ratchet.get("tightenNotices"):
        for notice in ratchet["tightenNotices"]:
            lines.append(f"> **{notice}**")
        lines.append("")
    lines.extend(
        [
            "## Run Metadata",
            "",
            f"- **Verdict**: `{verdict}`",
            f"- **Browser**: `{report['browser']}`",
            f"- **Commit**: `{report['commit']}`",
            f"- **Timestamp (UTC)**: `{report['timestamp']}`",
            f"- **Viewport**: `{report['viewport']['width']}x{report['viewport']['height']}@{report['viewport']['deviceScaleFactor']}x` (mobile touch)",
            f"- **Positive Cases**: `{summary['positivePass']}/{summary['positivePass'] + summary['positiveFail']}` PASS (`{cons_fail_count}` Tap~LP splits, `{summary['consistencyWarnCount']}` Tap~LP warnings)",
            f"- **Page Fetches**: `samePageRefetches={same_page}` (must be `0`) | `bgPrefetch={bg_prefetch_label}` (`neighbor={neighbor_prefetch}`, `nonNeighbor={non_neighbor}`, `extraTotal={report['extraPageFetches']}`)",
            f"- **Static Asset Fetches**: `bubble_core.wasm={report['wasmFetches']}`, `bubble_micro_unet_v2.mabm={report['modelFetches']}`",
            f"- **Page Errors**: `{len(report['pageErrors'])}`",
        ]
    )
    if ratchet:
        lines.append(
            f"- **Ratchet Baseline**: `{ratchet.get('baselinePath', '')}` "
            f"(zeroTolerance={len(ratchet.get('zeroToleranceViolations') or [])}, "
            f"unlisted={len(ratchet.get('unlistedRegressions') or [])}, "
            f"ceilingBreaches={len(ratchet.get('ceilingBreaches') or [])}, "
            f"ratchetedKnown={len(ratchet.get('ratchetedKnown') or [])})"
        )
    lines.append("")

    failed_pos = [r for r in report["positiveResults"] if not r["passed"]]
    warn_pos = [r for r in report["positiveResults"] if r["passed"] and r["consistencyWarn"]]
    if failed_pos or warn_pos or prefetch_warn or (not conflicts["skipped"] and not conflicts["passed"]):
        lines.append("## Attention Items (Failures & Warnings)")
        lines.append("")
        if prefetch_warn:
            lines.append(
                f"- **WARN** Background prefetch anomaly: `neighborPrefetchFetches={neighbor_prefetch}` "
                f"(cbzTotalPages={report.get('cbzTotalPages')}), `nonNeighborPageFetches={non_neighbor}`"
            )
        for r in failed_pos:
            lines.append(f"- **FAIL** `{r['id']}` (`{r['archetype']}`, `{r['zone']}`): {'; '.join(r['failures'])}")
        for r in warn_pos:
            lines.append(
                f"- **WARN** `{r['id']}` (`{r['archetype']}`): Tap vs Long-Press deviation "
                f"`dA={r['tapVsLongPressAreaDev']*100:.1f}%`, `dAR={r['tapVsLongPressAspectDev']*100:.1f}%`"
            )
        if not conflicts["skipped"]:
            for cname, cdata in (conflicts.get("checks") or {}).items():
                if not cdata.get("passed"):
                    lines.append(f"- **FAIL** `{cname}`: `{json.dumps(cdata.get('details'), ensure_ascii=False)[:240]}`")
        lines.append("")

    lines.extend(
        [
            "## Contact Sheets (<= 1800x2400 px, 75% #FF00FF + 25% Ghost + 1px #00FF00)",
            "",
            "| Sheet | Size | Cases |",
            "| --- | --- | --- |",
        ]
    )
    for rec in report["contactSheets"]:
        lines.append(f"| `{rec['file']}` | `{rec['width']}x{rec['height']}` | {', '.join(rec['cases'])} |")
    lines.append("")

    lines.append("## 6-Way Gesture & Menu Conflict Matrix (C1-C6)")
    lines.append("")
    if conflicts["skipped"]:
        lines.append("- Skipped via `--skip-conflicts`.")
    else:
        lines.append("| Check | Status | Sub-checks |")
        lines.append("| --- | --- | --- |")
        for cname in ("C1", "C2", "C3", "C4", "C5", "C6"):
            cdata = (conflicts.get("checks") or {}).get(cname, {})
            st = "PASS" if cdata.get("passed") else "FAIL"
            details = cdata.get("details") or []
            sub_pass = sum(1 for d in details if d.get("passed"))
            lines.append(f"| `{cname}` | `{st}` | `{sub_pass}/{len(details)}` |")
    lines.append("")

    lines.extend(
        [
            "## Positive Cases Quantitative Table",
            "",
            "| ID | Archetype | Zone | Tap Area% / Limit% | LP Area% | 4-Corner | CenterA | CoreOpaque (T / LP) | Tap~LP dA / dAR | Status |",
            "| --- | --- | --- | --- | --- | --- | --- | --- | --- | --- |",
        ]
    )
    for r in report["positiveResults"]:
        tap = r.get("tap") or {}
        lp = r.get("longPress") or {}
        tap_area = f"{tap['pageAreaRatio']*100:.2f}%" if tap.get("pageAreaRatio") is not None else "N/A"
        lp_area = f"{lp['pageAreaRatio']*100:.2f}%" if lp.get("pageAreaRatio") is not None else "N/A"
        lim = f"{r['maxPageAreaRatio']*100:.0f}%"
        corners = "0,0,0,0" if tap.get("corners") == [0, 0, 0, 0] else str(tap.get("corners"))
        cmax = str(tap.get("centerMaxAlpha", "N/A"))
        tap_core = f"{tap['coreOpaqueRatio']*100:.0f}%" if tap.get("coreOpaqueRatio") is not None else "N/A"
        lp_core = f"{lp['coreOpaqueRatio']*100:.0f}%" if lp.get("coreOpaqueRatio") is not None else "N/A"
        adev = f"{r['tapVsLongPressAreaDev']*100:.1f}%" if r.get("tapVsLongPressAreaDev") is not None else "N/A"
        ardev = f"{r['tapVsLongPressAspectDev']*100:.1f}%" if r.get("tapVsLongPressAspectDev") is not None else "N/A"
        st = "FAIL" if not r["passed"] else ("WARN" if r["consistencyWarn"] else "PASS")
        lines.append(
            f"| `{r['id']}` | `{r['archetype']}` | `{r['zone']}` | `{tap_area} / {lim}` | `{lp_area}` | "
            f"`{corners}` | `{cmax}` | `{tap_core} / {lp_core}` | `{adev} / {ardev}` | `{st}` |"
        )
    lines.append("")

    md_path = out_dir / "REAL_BUBBLE_SUMMARY.md"
    md_path.write_text("\n".join(lines), encoding="utf-8")
    return md_path


def parse_args(argv: list[str] | None = None) -> argparse.Namespace:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument(
        "server_bin_pos",
        type=Path,
        nargs="?",
        default=None,
        help="Optional positional path to embedded Go server binary",
    )
    parser.add_argument(
        "--server-bin",
        type=Path,
        default=None,
        help="Path to embedded Go server binary (auto-built with CGO_ENABLED=0 if omitted)",
    )
    parser.add_argument(
        "--corpus-dir",
        type=Path,
        default=resolve_default_corpus_dir(),
        help="Real-manga corpus directory containing manifest.json and pages/",
    )
    parser.add_argument(
        "--require-corpus",
        action="store_true",
        help="Fail with exit code 1 if corpus manifest.json is missing (default: print [SKIP] and exit 0)",
    )
    parser.add_argument(
        "--out-dir",
        type=Path,
        default=DEFAULT_OUT_DIR,
        help=f"Output directory for contact_sheet_part*.png, results.json, REAL_BUBBLE_SUMMARY.md (default: {DEFAULT_OUT_DIR})",
    )
    parser.add_argument(
        "--max-cases",
        type=int,
        default=None,
        help="Optional cap on number of positive cases to run (for fast smoke checks)",
    )
    parser.add_argument(
        "--skip-conflicts",
        action="store_true",
        help="Skip the C1-C6 gesture/menu conflict matrix",
    )
    parser.add_argument(
        "--browser",
        choices=SUPPORTED_BROWSERS,
        default=None,
        help="Playwright browser engine (overrides FK115_E2E_BROWSER; default: chromium)",
    )
    parser.add_argument(
        "--commit-sha",
        type=str,
        default=None,
        help="Git short commit SHA to display in contact sheets and reports (overrides MA_GIT_COMMIT_SHA and git)",
    )
    parser.add_argument(
        "--ratchet-baseline",
        nargs="?",
        const="__AUTO__",
        default=None,
        help="Path to known_limitations.json ratchet baseline (defaults to <corpus-dir>/known_limitations.json when present)",
    )
    parser.add_argument(
        "--no-ratchet",
        action="store_true",
        help="Disable ratchet baseline evaluation even if <corpus-dir>/known_limitations.json exists",
    )
    parser.add_argument(
        "--tighten-ratchet",
        action="store_true",
        help="One-way delete newly-PASS entries from known_limitations.json",
    )
    parser.add_argument(
        "--init-ratchet-baseline",
        action="store_true",
        help="Initialize known_limitations.json from current run (refuses if any zero-tolerance violation exists)",
    )
    parser.add_argument(
        "--self-test",
        action="store_true",
        help="Run offline pure-function unittest suite covering FP1-FP4 without browser/server/corpus",
    )
    return parser.parse_args(argv)


def run_self_tests() -> int:
    import unittest

    try:
        from PIL import Image, ImageChops, ImageDraw, ImageFont
    except ImportError as exc:
        print(f"[ERROR] Pillow (PIL) is required for --self-test: {exc}", file=sys.stderr)
        return 1

    def encode_rgba_png(img: Any) -> bytes:
        buf = io.BytesIO()
        img.save(buf, format="PNG")
        return buf.getvalue()

    def make_capture(
        img: Any,
        *,
        source_rect: dict[str, float] | None = None,
        tight_natural_rect: dict[str, float] | None = None,
        pads: dict[str, float] | None = None,
    ) -> dict[str, Any]:
        return {
            "opened": True,
            "pngBytes": encode_rgba_png(img),
            "style": "natural_sticker",
            "neural": "1",
            "cssFilter": "none",
            "canvasWidth": img.width,
            "canvasHeight": img.height,
            "dpr": 2.0,
            "popupRect": {"x": 20.0, "y": 20.0, "w": 120.0, "h": 120.0},
            "canvasRect": {"x": 20.0, "y": 20.0, "w": 120.0, "h": 120.0},
            "sourceRect": source_rect or {"x": 50.0, "y": 50.0, "w": 80.0, "h": 80.0},
            "tightNaturalRect": tight_natural_rect,
            "pads": pads,
            "imgContentX": 10.0,
            "imgContentY": 20.0,
            "imgContentW": 400.0,
            "imgContentH": 600.0,
            "naturalWidth": 800,
            "naturalHeight": 1200,
        }

    class RealBubbleVisualSelfTests(unittest.TestCase):
        def test_fp1_dataset_mapping_ghost_backdrop_outline_and_hole(self) -> None:
            # 200x200 white manga page with a thick black vertical bar at nx in [14..22] (outside sticker, inside panel)
            page = Image.new("RGB", (200, 200), (255, 255, 255))
            pd = ImageDraw.Draw(page)
            pd.rectangle([14, 0, 22, 199], fill=(0, 0, 0))

            # 60x60 sticker mapped to tightNaturalRect=(40,40,40,40), pads=(10,10,10,10) -> nat_x0=30, nat_y0=30, scale=1.0
            sticker = Image.new("RGBA", (60, 60), (0, 0, 0, 0))
            sd = ImageDraw.Draw(sticker)
            sd.ellipse([12, 12, 47, 47], fill=(255, 255, 255, 255))
            # Punch a transparent center hole (radius 4) to verify 75% bright magenta shows through.
            sd.ellipse([26, 26, 33, 33], fill=(0, 0, 0, 0))

            geo = {
                "tightNaturalRect": {"x": 40.0, "y": 40.0, "w": 40.0, "h": 40.0},
                "pads": {"left": 10.0, "top": 10.0, "right": 10.0, "bottom": 10.0},
                "naturalWidth": 200,
                "naturalHeight": 200,
            }
            xform = compute_sticker_natural_transform(
                60, 60, tight_natural_rect=geo["tightNaturalRect"], pads=geo["pads"]
            )
            self.assertIsNotNone(xform)
            assert xform is not None
            self.assertEqual(xform["mode"], "dataset")
            self.assertAlmostEqual(xform["nat_x0"], 30.0, places=6)
            self.assertAlmostEqual(xform["nat_y0"], 30.0, places=6)
            self.assertAlmostEqual(xform["nat_per_sx"], 1.0, places=6)

            fonts = load_pil_fonts(ImageFont)
            panel = render_sticker_on_magenta(
                Image,
                ImageDraw,
                sticker,
                354,
                360,
                "TAP | 75% #FF00FF + 25% Ghost + 1px #00FF00",
                fonts,
                page_img=page,
                sticker_geo=geo,
                pil_chops_mod=ImageChops,
            )
            bar_h = 26
            body_h = 360 - bar_h
            # sticker 60x60 scaled 2x -> 120x120 centered at ox=(354-120)//2=117, oy=(334-120)//2=107
            ox = (354 - 120) // 2
            oy = (body_h - 120) // 2

            # 1) Verify closed 1px #00FF00 exterior outline exists right outside the bubble & hole.
            body = panel.crop((0, bar_h, 354, 360))
            green_pixels = [
                (x, y)
                for y in range(body_h)
                for x in range(354)
                if body.getpixel((x, y))[:3] == (0, 255, 0)
            ]
            self.assertGreater(len(green_pixels), 100, "expected continuous 1px #00FF00 exterior outline")

            # 2) Verify opaque white bubble foreground stays pure white (no magenta cast).
            fg_px = body.getpixel((ox + 36, oy + 60))[:3]  # sx=18, sy=30 inside white ring
            self.assertEqual(fg_px, (255, 255, 255))

            # 3) Verify center transparent hole reveals bright 75% magenta + 25% white ghost (R>=200, B>=200, G~64).
            hole_px = body.getpixel((ox + 60, oy + 60))[:3]  # sx=30, sy=30 dead center of hole
            self.assertGreaterEqual(hole_px[0], 200)
            self.assertGreaterEqual(hole_px[2], 200)
            self.assertLessEqual(hole_px[1], 80)
            self.assertGreaterEqual(hole_px[1], 50)  # 25% white ghost lifts G from 0 -> ~64

            # 4) Verify ghost background reacts to the black vertical bar at nx in [14..22]:
            #    nx = 30 + (px - ox) * 0.5 => nx=18 maps to px = ox - 24; nx=6 maps to px = ox - 48 (white page).
            #    Pick identical checker phase (24px period: ox - 24 and ox - 48 have exact same checker phase!).
            dark_line_px = body.getpixel((ox - 24, oy + 60))[:3]
            white_bg_px = body.getpixel((ox - 48, oy + 60))[:3]
            self.assertGreater(white_bg_px[1] - dark_line_px[1], 50, "white ghost vs black line must differ by ~64")
            self.assertLessEqual(dark_line_px[1], 4, "black line over magenta must keep G near 0")

            # 5) Verify pixels outside original page bounds (nx < 0 -> px < ox - 60) stay 100% pure magenta.
            oob_px = body.getpixel((10, 10))[:3]
            self.assertEqual(oob_px[1], 0)
            self.assertIn(oob_px[0], (204, 255))
            self.assertEqual(oob_px[0], oob_px[2])

        def test_fp1_source_rect_fallback_transform(self) -> None:
            page = Image.new("RGB", (800, 1200), (240, 240, 240))
            pd = ImageDraw.Draw(page)
            pd.rectangle([0, 0, 799, 120], fill=(10, 10, 10))

            sticker = Image.new("RGBA", (100, 100), (0, 0, 0, 0))
            sd = ImageDraw.Draw(sticker)
            sd.ellipse([10, 10, 89, 89], fill=(250, 250, 250, 255))

            # imgContent (10, 20, 400, 600) maps 1:2 to natural (800, 1200)
            # sourceRect (110, 120, 50, 50) -> tightNaturalRect (200, 200, 100, 100)
            geo = {
                "tightNaturalRect": None,
                "pads": None,
                "sourceRect": {"x": 110.0, "y": 120.0, "w": 50.0, "h": 50.0},
                "imgContentX": 10.0,
                "imgContentY": 20.0,
                "imgContentW": 400.0,
                "imgContentH": 600.0,
                "naturalWidth": 800,
                "naturalHeight": 1200,
            }
            xform = compute_sticker_natural_transform(
                100,
                100,
                tight_natural_rect=None,
                pads=None,
                source_rect=geo["sourceRect"],
                img_content_x=geo["imgContentX"],
                img_content_y=geo["imgContentY"],
                img_content_w=geo["imgContentW"],
                img_content_h=geo["imgContentH"],
                natural_w=geo["naturalWidth"],
                natural_h=geo["naturalHeight"],
            )
            self.assertIsNotNone(xform)
            assert xform is not None
            self.assertEqual(xform["mode"], "sourceRect_fallback")
            self.assertAlmostEqual(xform["nat_x0"], 200.0, places=6)
            self.assertAlmostEqual(xform["nat_y0"], 200.0, places=6)
            self.assertAlmostEqual(xform["nat_per_sx"], 1.0, places=6)

            fonts = load_pil_fonts(ImageFont)
            panel = render_sticker_on_magenta(
                Image,
                ImageDraw,
                sticker,
                354,
                360,
                "FALLBACK | 75% #FF00FF + 25% Ghost + 1px #00FF00",
                fonts,
                page_img=page,
                sticker_geo=geo,
                pil_chops_mod=ImageChops,
            )
            body = panel.crop((0, 26, 354, 360))
            has_green = any(
                body.getpixel((x, y))[:3] == (0, 255, 0)
                for y in range(body.height)
                for x in range(body.width)
            )
            self.assertTrue(has_green)

        def test_fp2_git_short_commit_priority(self) -> None:
            repo_root = Path(__file__).resolve().parents[2]
            prev_env = os.environ.get("MA_GIT_COMMIT_SHA")
            try:
                os.environ["MA_GIT_COMMIT_SHA"] = "env1234"
                # 1) explicit CLI arg takes top precedence
                self.assertEqual(git_short_commit(repo_root, "cli9999"), "cli9999")
                self.assertEqual(git_short_commit(repo_root, "  cli8888  "), "cli8888")
                # 2) env var beats git rev-parse
                self.assertEqual(git_short_commit(repo_root, None), "env1234")
                self.assertEqual(git_short_commit(repo_root, "   "), "env1234")
                # 3) git rev-parse works when env is empty
                os.environ.pop("MA_GIT_COMMIT_SHA", None)
                git_sha = git_short_commit(repo_root, None)
                self.assertNotEqual(git_sha, "unknown")
                self.assertGreaterEqual(len(git_sha), 6)
                # 4) fallback to "unknown" outside any git repo
                with tempfile.TemporaryDirectory(prefix="ma-nogit-test-") as td:
                    self.assertEqual(git_short_commit(Path(td), None), "unknown")
            finally:
                if prev_env is None:
                    os.environ.pop("MA_GIT_COMMIT_SHA", None)
                else:
                    os.environ["MA_GIT_COMMIT_SHA"] = prev_env

        def test_fp3_hollow_core_gate_blocks_donut_and_passes_solid(self) -> None:
            # Solid opaque ellipse: must PASS with coreOpaqueRatio near 1.0
            solid = Image.new("RGBA", (120, 120), (0, 0, 0, 0))
            sd = ImageDraw.Draw(solid)
            sd.ellipse([10, 10, 109, 109], fill=(255, 255, 255, 255))
            solid_metrics, _ = analyze_sticker_png(make_capture(solid), 0.28, Image)
            self.assertTrue(solid_metrics["passed"], f"solid ellipse failed: {solid_metrics.get('failures')}")
            self.assertGreaterEqual(solid_metrics["coreOpaqueRatio"], 0.95)

            # Hollow ring/horseshoe with a tiny 2x2 opaque speck in the middle:
            # legacy centerMaxAlpha > 200 would pass, but hollow core (< 0.60) MUST fail!
            hollow = Image.new("RGBA", (120, 120), (0, 0, 0, 0))
            hd = ImageDraw.Draw(hollow)
            hd.ellipse([10, 10, 109, 109], fill=(255, 255, 255, 255))
            hd.ellipse([30, 30, 89, 89], fill=(0, 0, 0, 0))
            hd.rectangle([59, 59, 60, 60], fill=(255, 255, 255, 255))
            hollow_metrics, _ = analyze_sticker_png(make_capture(hollow), 0.28, Image)
            self.assertGreater(hollow_metrics["centerMaxAlpha"], 200)
            self.assertLess(hollow_metrics["coreOpaqueRatio"], HOLLOW_CORE_MIN_OPAQUE_RATIO)
            self.assertFalse(hollow_metrics["passed"])
            self.assertTrue(
                any("hollowCoreRatio" in msg for msg in hollow_metrics["failures"]),
                f"expected hollowCoreRatio failure, got {hollow_metrics['failures']}",
            )

        def test_fp3_tap_vs_lp_consistency_tiers_and_manifest_override(self) -> None:
            def mk(area: float, ar: float = 1.0, bbox_area: int = 5000) -> dict[str, Any]:
                return {
                    "opened": True,
                    "opaqueBboxArea": bbox_area,
                    "pageAreaRatio": area,
                    "aspectRatio": ar,
                }

            # 10% dev -> PASS (no warn, no fail)
            d_a, d_ar, _, warn, fail = compute_tap_vs_longpress_consistency(mk(0.10), mk(0.09))
            self.assertAlmostEqual(d_a or 0.0, 0.10, places=3)
            self.assertAlmostEqual(d_ar or 0.0, 0.0, places=3)
            self.assertFalse(warn)
            self.assertFalse(fail)

            # 25% dev -> YELLOW WARN (warn=True, fail=False)
            d_a, _, _, warn, fail = compute_tap_vs_longpress_consistency(mk(0.10), mk(0.075))
            self.assertAlmostEqual(d_a or 0.0, 0.25, places=3)
            self.assertTrue(warn)
            self.assertFalse(fail)

            # 35% dev -> RED FAIL (warn=False, fail=True)
            d_a, _, _, warn, fail = compute_tap_vs_longpress_consistency(mk(0.10), mk(0.065))
            self.assertAlmostEqual(d_a or 0.0, 0.35, places=3)
            self.assertFalse(warn)
            self.assertTrue(fail)

            # Aspect ratio 35% split also triggers FAIL
            _, d_ar, _, warn, fail = compute_tap_vs_longpress_consistency(mk(0.10, 1.0), mk(0.10, 0.65))
            self.assertAlmostEqual(d_ar or 0.0, 0.35, places=3)
            self.assertFalse(warn)
            self.assertTrue(fail)

            # Explicit maxTapLpDeviation override (0.40) converts 35% from FAIL to WARN
            _, _, _, warn, fail = compute_tap_vs_longpress_consistency(
                mk(0.10), mk(0.065), fail_threshold=0.40
            )
            self.assertTrue(warn)
            self.assertFalse(fail)

            # One-sided open -> None devs, warn=False, fail=True
            d_a, d_ar, d_raw, warn, fail = compute_tap_vs_longpress_consistency(
                mk(0.10), {"opened": False}
            )
            self.assertIsNone(d_a)
            self.assertIsNone(d_ar)
            self.assertIsNone(d_raw)
            self.assertFalse(warn)
            self.assertTrue(fail)

            # Verify load_corpus_manifest parses maxTapLpDeviation properly
            with tempfile.TemporaryDirectory(prefix="ma-manifest-test-") as td:
                mdir = Path(td)
                (mdir / "manifest.json").write_text(
                    json.dumps(
                        {
                            "positiveCases": [
                                {"id": "c1", "page": "p1.png", "nx": 0.5, "ny": 0.5, "maxTapLpDeviation": 0.42},
                                {"id": "c2", "page": "p1.png", "nx": 0.5, "ny": 0.5},
                                {"id": "c3", "page": "p1.png", "nx": 0.5, "ny": 0.5, "maxTapLpDeviation": -0.1},
                            ],
                            "negativeCases": [],
                        }
                    ),
                    encoding="utf-8",
                )
                pos, _, _ = load_corpus_manifest(mdir, None)
                self.assertAlmostEqual(pos[0]["maxTapLpDeviation"], 0.42, places=6)
                self.assertIsNone(pos[1]["maxTapLpDeviation"])
                self.assertIsNone(pos[2]["maxTapLpDeviation"])

        def test_fp4_classify_page_fetches_and_prefetch_warning(self) -> None:
            fetches = [
                (1.0, 5, "http://127.0.0.1/api/v1/books/b/pages/5"),
                (1.1, 6, "http://127.0.0.1/api/v1/books/b/pages/6"),
                (1.2, 4, "http://127.0.0.1/api/v1/books/b/pages/4"),
                (1.3, 8, "http://127.0.0.1/api/v1/books/b/pages/8"),
                (1.4, 2, "http://127.0.0.1/api/v1/books/b/pages/2"),
            ]
            cls = classify_page_fetches(fetches, current_page=5)
            self.assertEqual([pn for _, pn, _ in cls["same_page"]], [5])
            self.assertEqual([pn for _, pn, _ in cls["neighbor_prefetch"]], [6, 4])
            self.assertEqual([pn for _, pn, _ in cls["non_neighbor"]], [8, 2])

            # Benign neighbor prefetch only -> no warning
            self.assertFalse(evaluate_prefetch_warning(neighbor_prefetch_fetches=4, non_neighbor_page_fetches=0, total_pages=10))
            self.assertFalse(evaluate_prefetch_warning(neighbor_prefetch_fetches=10, non_neighbor_page_fetches=0, total_pages=10))
            # Prefetch storm (> total_pages) -> WARN
            self.assertTrue(evaluate_prefetch_warning(neighbor_prefetch_fetches=11, non_neighbor_page_fetches=0, total_pages=10))
            # Any non-neighbor fetch -> WARN
            self.assertTrue(evaluate_prefetch_warning(neighbor_prefetch_fetches=0, non_neighbor_page_fetches=1, total_pages=10))

        def test_fp1_to_fp4_contact_sheet_and_markdown_summary(self) -> None:
            with tempfile.TemporaryDirectory(prefix="ma-sheet-md-test-") as td:
                root = Path(td)
                corpus_dir = root / "corpus"
                pages_dir = corpus_dir / "pages"
                pages_dir.mkdir(parents=True)
                out_dir = root / "out"
                out_dir.mkdir(parents=True)

                page = Image.new("RGB", (400, 600), (245, 245, 245))
                ImageDraw.Draw(page).rectangle([40, 40, 360, 560], outline=(20, 20, 20), width=4)
                page.save(pages_dir / "p1.png", format="PNG")

                sticker = Image.new("RGBA", (80, 80), (0, 0, 0, 0))
                ImageDraw.Draw(sticker).ellipse([10, 10, 69, 69], fill=(255, 255, 255, 255))
                geo = {
                    "tightNaturalRect": {"x": 120.0, "y": 160.0, "w": 60.0, "h": 60.0},
                    "pads": {"left": 10.0, "top": 10.0, "right": 10.0, "bottom": 10.0},
                    "naturalWidth": 400,
                    "naturalHeight": 600,
                }
                result_entry = {
                    "id": "case_split_demo",
                    "page": "p1.png",
                    "pageNum": 2,
                    "nx": 0.4,
                    "ny": 0.35,
                    "archetype": "broken_small",
                    "zone": "center",
                    "maxPageAreaRatio": 0.28,
                    "maxTapLpDeviation": 0.30,
                    "passed": False,
                    "consistencyWarn": False,
                    "consistencyFail": True,
                    "tapVsLongPressAreaDev": 0.36,
                    "tapVsLongPressAspectDev": 0.12,
                    "tapVsLongPressRawCanvasAreaDev": 0.36,
                    "longPressContextMenuDefaultPrevented": True,
                    "tap": {
                        "opened": True,
                        "passed": True,
                        "neural": "1",
                        "pageAreaRatio": 0.08,
                        "corners": [0, 0, 0, 0],
                        "centerMaxAlpha": 255,
                        "coreOpaqueRatio": 0.94,
                    },
                    "longPress": {
                        "opened": True,
                        "passed": True,
                        "neural": "1",
                        "pageAreaRatio": 0.0512,
                        "corners": [0, 0, 0, 0],
                        "centerMaxAlpha": 255,
                        "coreOpaqueRatio": 0.91,
                    },
                    "failures": ["tap vs lp split: dA=36.0%, dAR=12.0% > 30%"],
                }
                conflicts = {"skipped": True, "passed": True, "checks": {}}
                sheets = generate_contact_sheets(
                    out_dir=out_dir,
                    corpus_dir=corpus_dir,
                    positive_results=[result_entry],
                    artifacts_by_id={
                        "case_split_demo": {
                            "tapImage": sticker,
                            "lpImage": sticker,
                            "tapGeo": geo,
                            "lpGeo": geo,
                            "viewportPng": None,
                        }
                    },
                    conflicts=conflicts,
                    browser_name="chromium",
                    commit_sha="deadbee",
                    same_page_refetches=0,
                    neighbor_prefetch_fetches=2,
                    non_neighbor_page_fetches=1,
                    prefetch_warning=True,
                    pil_image_mod=Image,
                    pil_draw_mod=ImageDraw,
                    pil_font_mod=ImageFont,
                )
                self.assertEqual(len(sheets), 1)
                self.assertLessEqual(sheets[0]["width"], MAX_SHEET_WIDTH)
                self.assertLessEqual(sheets[0]["height"], MAX_SHEET_HEIGHT)
                self.assertTrue((out_dir / sheets[0]["file"]).is_file())

                report = {
                    "schemaVersion": 1,
                    "browser": "chromium",
                    "commit": "deadbee",
                    "timestamp": "2026-01-01T00:00:00Z",
                    "viewport": {"width": 412, "height": 915, "deviceScaleFactor": 2},
                    "cbzTotalPages": 4,
                    "samePageRefetches": 0,
                    "neighborPrefetchFetches": 2,
                    "nonNeighborPageFetches": 1,
                    "prefetchWarning": True,
                    "extraPageFetches": 3,
                    "modelFetches": 1,
                    "wasmFetches": 1,
                    "pageErrors": [],
                    "passed": False,
                    "summary": {
                        "positivePass": 0,
                        "positiveFail": 1,
                        "consistencyFailCount": 1,
                        "consistencyWarnCount": 0,
                        "conflictsPass": 0,
                        "conflictsFail": 0,
                        "conflictsSkipped": True,
                    },
                    "contactSheets": sheets,
                    "positiveResults": [result_entry],
                    "conflicts": conflicts,
                }
                md_path = write_markdown_summary(out_dir, report)
                md_text = md_path.read_text(encoding="utf-8")
                self.assertIn("`deadbee`", md_text)
                self.assertIn("samePageRefetches=0", md_text)
                self.assertIn("bgPrefetch=3 (WARN)", md_text)
                self.assertIn("CoreOpaque (T / LP)", md_text)
                self.assertIn("`94% / 91%`", md_text)
                self.assertIn("75% #FF00FF + 25% Ghost + 1px #00FF00", md_text)

    suite = unittest.defaultTestLoader.loadTestsFromTestCase(RealBubbleVisualSelfTests)
    result = unittest.TextTestRunner(verbosity=2).run(suite)
    return 0 if result.wasSuccessful() else 1


def main(argv: list[str] | None = None) -> int:
    args = parse_args(argv)
    if args.self_test:
        return run_self_tests()

    corpus_dir = args.corpus_dir.expanduser().resolve()
    manifest_path = corpus_dir / "manifest.json"

    if not manifest_path.is_file():
        if args.require_corpus:
            print(f"[ERROR] real-bubble-corpus not found at {manifest_path}", file=sys.stderr)
            return 1
        print(f"[SKIP] real-bubble-corpus not found at {manifest_path}")
        return 0

    try:
        from PIL import Image, ImageDraw, ImageFont
    except ImportError as exc:
        print(f"[ERROR] Pillow (PIL) is required for visual contact sheets: {exc}", file=sys.stderr)
        return 1

    try:
        from playwright.sync_api import sync_playwright
    except ImportError as exc:
        print(f"[ERROR] playwright is required to execute real_bubble_visual.e2e.py: {exc}", file=sys.stderr)
        return 1

    _reader_dir = str(Path(__file__).resolve().parent)
    if _reader_dir not in sys.path:
        sys.path.insert(0, _reader_dir)
    from e2e_harness import launch_e2e_browser, temporary_server

    repo_root = Path(__file__).resolve().parents[2]
    commit_sha = git_short_commit(repo_root, args.commit_sha)
    positive_cases, all_positive_cases, negative_cases = load_corpus_manifest(corpus_dir, args.max_cases)
    if not positive_cases:
        print(f"[ERROR] manifest has 0 positiveCases: {manifest_path}", file=sys.stderr)
        return 1

    referenced_pages = [c["page"] for c in positive_cases]
    if not args.skip_conflicts:
        referenced_pages.extend(c["page"] for c in all_positive_cases)
        referenced_pages.extend(c["page"] for c in negative_cases)

    out_dir = args.out_dir.expanduser().resolve()
    out_dir.mkdir(parents=True, exist_ok=True)
    stickers_dir = out_dir / "stickers"
    stickers_dir.mkdir(parents=True, exist_ok=True)

    server_arg = args.server_bin or args.server_bin_pos
    with tempfile.TemporaryDirectory(prefix="reader-real-bubble-e2e-") as tmp_dir, sync_playwright() as playwright:
        root = Path(tmp_dir)
        if server_arg is not None:
            server_bin = server_arg.expanduser().resolve()
            if not server_bin.is_file():
                print(f"[ERROR] server binary not found: {server_bin}", file=sys.stderr)
                return 1
        else:
            server_bin = root / "mangaalpha"
            env = dict(os.environ, CGO_ENABLED="0")
            subprocess.run(
                ["go", "build", "-o", str(server_bin), "./cmd/server"],
                cwd=str(repo_root),
                env=env,
                check=True,
            )

        comic_dir = root / "comic"
        _, page_map, total_pages = build_temporary_corpus_cbz(corpus_dir, comic_dir, referenced_pages)

        with temporary_server(server_bin, root) as origin:
            browser_name, browser = launch_e2e_browser(playwright, args.browser)
            setup_ctx = browser.new_context(
                base_url=origin,
                viewport={"width": VIEWPORT_WIDTH, "height": VIEWPORT_HEIGHT},
            )
            _, series_id, book = setup_corpus_fixture(setup_ctx, origin, comic_dir)
            storage_state = setup_ctx.storage_state()
            setup_ctx.close()

            ctx_kwargs: dict[str, Any] = {
                "base_url": origin,
                "storage_state": storage_state,
                "viewport": {"width": VIEWPORT_WIDTH, "height": VIEWPORT_HEIGHT},
                "device_scale_factor": VIEWPORT_DPR,
                "has_touch": True,
            }
            if browser_name != "firefox":
                ctx_kwargs["is_mobile"] = True

            context = browser.new_context(**ctx_kwargs)
            page = context.new_page()
            page_errors: list[str] = []
            page_crashes = 0
            worker_spawn_count = 0
            worker_errors: list[str] = []
            circuit_breaker_tripped = False
            session_closing = False
            _cb_signal_re = re.compile(
                r"(?:circuit[\s_-]*breaker|WasmOomError|wasm[\s_-]*(?:oom|load-failed|instantiate-failed)|"
                r"consecutive-sticker-timeout|bubble[\s_-]*worker.*(?:crash|error|oom|terminated|timeout))",
                re.IGNORECASE,
            )

            def _on_pageerror(err: Any) -> None:
                nonlocal circuit_breaker_tripped
                msg = str(err)
                page_errors.append(msg)
                if _cb_signal_re.search(msg):
                    circuit_breaker_tripped = True

            def _on_crash(*_args: Any) -> None:
                nonlocal page_crashes
                page_crashes += 1

            def _on_console(msg: Any) -> None:
                nonlocal circuit_breaker_tripped
                try:
                    mtype = str(msg.type).lower()
                    mtext = str(msg.text)
                except Exception:
                    return
                if _cb_signal_re.search(mtext):
                    circuit_breaker_tripped = True
                    worker_errors.append(f"console.{mtype}: {mtext[:200]}")
                elif mtype == "error" and "bubble" in mtext.lower() and "worker" in mtext.lower():
                    worker_errors.append(f"console.error: {mtext[:200]}")

            def _on_worker(_worker: Any) -> None:
                nonlocal worker_spawn_count
                # BubbleDetectionService intentionally calls worker.terminate() on page
                # turn/cancel as cooperative cancellation, so worker spawns/closes are
                # tracked for telemetry while real runtime crashes/errors are captured via
                # pageerror, crash, console.error, and circuit-breaker signals.
                worker_spawn_count += 1

            page.on("pageerror", _on_pageerror)
            page.on("crash", _on_crash)
            page.on("console", _on_console)
            page.on("worker", _on_worker)

            tracker = PageNetworkTracker(page, book["id"])
            entry_url = f"/reader/series/{series_id}/book/{book['id']}"
            book_title = str(book.get("name") or "RealCorpus Vol.01.cbz")

            # Visit positive cases grouped in ascending CBZ page order for minimal navigation,
            # then restore original manifest order for reporting & contact sheets.
            indexed_cases = list(enumerate(positive_cases))
            visit_order = sorted(indexed_cases, key=lambda pair: (page_map[pair[1]["page"]], pair[0]))

            results_by_idx: dict[int, dict[str, Any]] = {}
            artifacts_by_id: dict[str, dict[str, Any]] = {}
            extra_page_fetches = 0
            same_page_refetches = 0
            neighbor_prefetch_fetches = 0
            non_neighbor_page_fetches = 0
            has_loaded_reader = False

            for orig_idx, case in visit_order:
                pnum = page_map[case["page"]]
                has_loaded_reader = navigate_to_page(
                    page, entry_url, pnum, book_title, tracker, has_loaded_reader=has_loaded_reader
                )
                pt = compute_page_point(page, pnum, case["nx"], case["ny"])

                # --- Path A: Real single tap/click ---
                req_before_tap = tracker.count()
                page.mouse.click(pt["x"], pt["y"])
                tap_capture = wait_and_capture_sticker(page, pnum, capture_viewport_screenshot=True)
                cur_after_tap = get_visible_page_num(page)
                tap_fell_through_flip = (not tap_capture.get("opened")) and (cur_after_tap != pnum)
                tap_raw_fetches = [] if tap_fell_through_flip else tracker.slice_since(req_before_tap)
                tap_cls = classify_page_fetches(tap_raw_fetches, pnum)
                tap_same = len(tap_cls["same_page"])
                tap_neighbor = len(tap_cls["neighbor_prefetch"])
                tap_non_neighbor = len(tap_cls["non_neighbor"])
                same_page_refetches += tap_same
                neighbor_prefetch_fetches += tap_neighbor
                non_neighbor_page_fetches += tap_non_neighbor
                extra_page_fetches += tap_same + tap_neighbor + tap_non_neighbor
                tap_metrics, tap_img = analyze_sticker_png(tap_capture, case["maxPageAreaRatio"], Image)
                if tap_img is not None:
                    (stickers_dir / f"{case['id']}_tap.png").write_bytes(tap_capture["pngBytes"])
                if tap_capture.get("opened") and cur_after_tap != pnum:
                    tap_metrics.setdefault("failures", []).append(f"tap flipped page {pnum} -> {cur_after_tap}")
                    tap_metrics["passed"] = False
                close_popup_if_open(page)
                close_overlay_if_open(page, book_title)
                if get_visible_page_num(page) != pnum:
                    # Recover page if a missed tap fell through to turn zones.
                    has_loaded_reader = navigate_to_page(
                        page, entry_url, pnum, book_title, tracker, has_loaded_reader=has_loaded_reader
                    )
                    pt = compute_page_point(page, pnum, case["nx"], case["ny"])
                page.wait_for_timeout(120)

                # --- Path B: Real 560ms touch long-press + 350ms rest ---
                req_before_lp = tracker.count()
                lp_dispatch = dispatch_touch_long_press(page, pnum, pt["x"], pt["y"])
                lp_capture = wait_and_capture_sticker(page, pnum, capture_viewport_screenshot=False)
                lp_raw_fetches = tracker.slice_since(req_before_lp)
                lp_cls = classify_page_fetches(lp_raw_fetches, pnum)
                lp_same = len(lp_cls["same_page"])
                lp_neighbor = len(lp_cls["neighbor_prefetch"])
                lp_non_neighbor = len(lp_cls["non_neighbor"])
                same_page_refetches += lp_same
                neighbor_prefetch_fetches += lp_neighbor
                non_neighbor_page_fetches += lp_non_neighbor
                extra_page_fetches += lp_same + lp_neighbor + lp_non_neighbor
                lp_metrics, lp_img = analyze_sticker_png(lp_capture, case["maxPageAreaRatio"], Image)
                if lp_img is not None:
                    (stickers_dir / f"{case['id']}_lp.png").write_bytes(lp_capture["pngBytes"])
                close_popup_if_open(page)
                close_overlay_if_open(page, book_title)
                wait_suppression_cooldown(page, lp_dispatch["touchEndMono"])

                eff_fail_th = (
                    case["maxTapLpDeviation"]
                    if case.get("maxTapLpDeviation") is not None
                    else CONSISTENCY_FAIL_THRESHOLD
                )
                area_dev, aspect_dev, raw_canvas_dev, cons_warn, cons_fail = compute_tap_vs_longpress_consistency(
                    tap_metrics, lp_metrics, fail_threshold=eff_fail_th
                )
                combined_failures: list[str] = []
                for f in tap_metrics.get("failures") or []:
                    combined_failures.append(f"tap: {f}")
                for f in lp_metrics.get("failures") or []:
                    combined_failures.append(f"lp: {f}")
                if tap_metrics.get("opened") and lp_metrics.get("opened") and cons_fail:
                    if area_dev is not None and aspect_dev is not None:
                        combined_failures.append(
                            f"tap vs lp split: dA={area_dev*100:.1f}%, dAR={aspect_dev*100:.1f}% > {eff_fail_th*100:.0f}%"
                        )
                    else:
                        combined_failures.append("tap vs lp split: opaque area missing on one path")
                if tap_same > 0:
                    combined_failures.append(f"tap same-page /pages/{pnum} refetches: {tap_same}")
                if lp_same > 0:
                    combined_failures.append(f"lp same-page /pages/{pnum} refetches: {lp_same}")

                case_passed = len(combined_failures) == 0
                result_entry = {
                    "id": case["id"],
                    "page": case["page"],
                    "pageNum": pnum,
                    "nx": case["nx"],
                    "ny": case["ny"],
                    "archetype": case["archetype"],
                    "zone": case["zone"],
                    "maxPageAreaRatio": case["maxPageAreaRatio"],
                    "maxTapLpDeviation": eff_fail_th,
                    "passed": case_passed,
                    "consistencyWarn": cons_warn,
                    "consistencyFail": cons_fail,
                    "tapVsLongPressAreaDev": area_dev,
                    "tapVsLongPressAspectDev": aspect_dev,
                    "tapVsLongPressRawCanvasAreaDev": raw_canvas_dev,
                    "longPressContextMenuDefaultPrevented": lp_dispatch["contextMenuDefaultPrevented"],
                    "tap": tap_metrics,
                    "longPress": lp_metrics,
                    "failures": combined_failures,
                }
                results_by_idx[orig_idx] = result_entry
                artifacts_by_id[case["id"]] = {
                    "tapImage": tap_img,
                    "lpImage": lp_img,
                    "tapGeo": _extract_sticker_geo(tap_capture),
                    "lpGeo": _extract_sticker_geo(lp_capture),
                    "viewportPng": tap_capture.get("viewportPng"),
                }
                status_tag = "FAIL" if not case_passed else ("WARN" if cons_warn else "PASS")
                tap_pct = f"{tap_metrics['pageAreaRatio']*100:.2f}%" if tap_metrics.get("pageAreaRatio") is not None else "N/A"
                lp_pct = f"{lp_metrics['pageAreaRatio']*100:.2f}%" if lp_metrics.get("pageAreaRatio") is not None else "N/A"
                print(
                    f"[{status_tag}] {case['id']} ({case['archetype']}, {case['zone']}) "
                    f"tap={tap_pct} lp={lp_pct} lim={case['maxPageAreaRatio']*100:.0f}% "
                    f"cmPrev={lp_dispatch['contextMenuDefaultPrevented']}"
                )

            ordered_results = [results_by_idx[i] for i in range(len(positive_cases))]

            if args.skip_conflicts:
                conflicts_report: dict[str, Any] = {"skipped": True, "passed": True, "checks": {}}
            else:
                preferred_conflict_ids = {
                    str(r.get("id") or "")
                    for r in ordered_results
                    if bool(r.get("passed"))
                    and bool((r.get("tap") or {}).get("opened"))
                    and bool((r.get("longPress") or {}).get("opened"))
                }
                conflicts_report, c_fetches = run_conflict_matrix(
                    page,
                    entry_url,
                    book_title,
                    page_map,
                    all_positive_cases,
                    negative_cases,
                    tracker,
                    args.max_cases,
                    preferred_positive_ids=preferred_conflict_ids,
                )
                same_page_refetches += c_fetches["same_page"]
                neighbor_prefetch_fetches += c_fetches["neighbor_prefetch"]
                non_neighbor_page_fetches += c_fetches["non_neighbor"]
                extra_page_fetches += c_fetches["extra"]
                for cname in ("C1", "C2", "C3", "C4", "C5", "C6"):
                    c_ok = bool(conflicts_report["checks"].get(cname, {}).get("passed"))
                    print(f"[{'PASS' if c_ok else 'FAIL'}] Conflict {cname}")

            session_closing = True
            context.close()
            browser.close()

    prefetch_warning = evaluate_prefetch_warning(
        neighbor_prefetch_fetches,
        non_neighbor_page_fetches,
        total_pages,
    )
    if prefetch_warning:
        print(
            f"[WARN] anomalous background page prefetch detected: "
            f"neighborPrefetchFetches={neighbor_prefetch_fetches} (total_pages={total_pages}), "
            f"nonNeighborPageFetches={non_neighbor_page_fetches}",
            file=sys.stderr,
        )

    contact_sheets = generate_contact_sheets(
        out_dir=out_dir,
        corpus_dir=corpus_dir,
        positive_results=ordered_results,
        artifacts_by_id=artifacts_by_id,
        conflicts=conflicts_report,
        browser_name=browser_name,
        commit_sha=commit_sha,
        same_page_refetches=same_page_refetches,
        neighbor_prefetch_fetches=neighbor_prefetch_fetches,
        non_neighbor_page_fetches=non_neighbor_page_fetches,
        prefetch_warning=prefetch_warning,
        pil_image_mod=Image,
        pil_draw_mod=ImageDraw,
        pil_font_mod=ImageFont,
    )

    pos_pass = sum(1 for r in ordered_results if r["passed"])
    pos_fail = len(ordered_results) - pos_pass
    warn_count = sum(1 for r in ordered_results if r["consistencyWarn"])
    cons_fail_count = sum(1 for r in ordered_results if r.get("consistencyFail"))
    checks_map = conflicts_report.get("checks") or {}
    c_pass_count = sum(1 for v in checks_map.values() if v.get("passed"))
    c_fail_count = len(checks_map) - c_pass_count

    wasm_fetches = len(tracker.wasm_requests)
    model_fetches = len(tracker.model_requests)
    document_loads = max(1, tracker.document_loads)
    max_wasm_per_doc = tracker.max_wasm_fetches_per_doc
    max_model_per_doc = tracker.max_model_fetches_per_doc
    overall_passed = (
        pos_fail == 0
        and bool(conflicts_report.get("passed"))
        and same_page_refetches == 0
        and max_wasm_per_doc <= 1
        and max_model_per_doc <= 1
        and wasm_fetches <= document_loads
        and model_fetches <= document_loads
        and len(page_errors) == 0
        and page_crashes == 0
        and len(worker_errors) == 0
        and not circuit_breaker_tripped
    )

    report = {
        "schemaVersion": 1,
        "browser": browser_name,
        "commit": commit_sha,
        "timestamp": datetime.now(timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ"),
        "viewport": {
            "width": VIEWPORT_WIDTH,
            "height": VIEWPORT_HEIGHT,
            "deviceScaleFactor": VIEWPORT_DPR,
        },
        "cbzTotalPages": total_pages,
        "corpusSummary": {
            "positiveEvaluated": len(ordered_results),
            "negativeTotal": len(negative_cases),
        },
        "samePageRefetches": same_page_refetches,
        "neighborPrefetchFetches": neighbor_prefetch_fetches,
        "nonNeighborPageFetches": non_neighbor_page_fetches,
        "prefetchWarning": prefetch_warning,
        "extraPageFetches": extra_page_fetches,
        "documentLoads": document_loads,
        "modelFetches": model_fetches,
        "wasmFetches": wasm_fetches,
        "maxModelFetchesPerDoc": max_model_per_doc,
        "maxWasmFetchesPerDoc": max_wasm_per_doc,
        "pageErrors": page_errors,
        "pageCrashes": page_crashes,
        "workerSpawnCount": worker_spawn_count,
        "workerErrors": worker_errors,
        "circuitBreakerTripped": circuit_breaker_tripped,
        "passed": overall_passed,
        "summary": {
            "positivePass": pos_pass,
            "positiveFail": pos_fail,
            "consistencyFailCount": cons_fail_count,
            "consistencyWarnCount": warn_count,
            "conflictsPass": c_pass_count,
            "conflictsFail": c_fail_count,
            "conflictsSkipped": bool(conflicts_report.get("skipped")),
        },
        "contactSheets": contact_sheets,
        "positiveResults": ordered_results,
        "conflicts": conflicts_report,
    }

    results_json_path = out_dir / "results.json"

    ratchet_baseline_path: Path | None = None
    if not args.no_ratchet:
        if args.ratchet_baseline == "__AUTO__":
            ratchet_baseline_path = corpus_dir / "known_limitations.json"
        elif args.ratchet_baseline:
            ratchet_baseline_path = Path(args.ratchet_baseline).expanduser().resolve()
        elif args.tighten_ratchet or args.init_ratchet_baseline or (corpus_dir / "known_limitations.json").is_file():
            ratchet_baseline_path = corpus_dir / "known_limitations.json"

    final_rc = 0 if overall_passed else 1
    if ratchet_baseline_path is not None:
        lib_dir = str(repo_root / "scripts" / "lib")
        if lib_dir not in sys.path:
            sys.path.insert(0, lib_dir)
        from real_bubble_ratchet import (
            RatchetConfigError,
            apply_ratchet_workflow,
            extract_web_observations,
            format_ratchet_summary_text,
        )

        obs, scopes = extract_web_observations(report)
        try:
            ev = apply_ratchet_workflow(
                obs,
                scopes,
                ratchet_baseline_path,
                tighten=args.tighten_ratchet,
                init_baseline=args.init_ratchet_baseline,
                commit=commit_sha,
            )
            report["rawPassed"] = overall_passed
            report["passed"] = ev.passed
            report["verdict"] = ev.verdict
            report["ratchet"] = ev.to_dict()
            final_rc = ev.exit_code
            ratchet_msg = format_ratchet_summary_text(ev)
        except RatchetConfigError as exc:
            report["rawPassed"] = overall_passed
            report["passed"] = False
            report["verdict"] = "VERDICT: FAIL (CONFIG_ERROR)"
            report["ratchet"] = {
                "verdict": "VERDICT: FAIL (CONFIG_ERROR)",
                "passed": False,
                "exitCode": 1,
                "baselinePath": str(ratchet_baseline_path),
                "error": str(exc),
            }
            final_rc = 1
            ratchet_msg = f"[RATCHET CONFIG ERROR] {exc}"

        results_json_path.write_text(json.dumps(report, ensure_ascii=False, indent=2) + "\n", encoding="utf-8")
        summary_md_path = write_markdown_summary(out_dir, report)
        print(f"Report written: {results_json_path}")
        print(f"Summary written: {summary_md_path}")
        for rec in contact_sheets:
            print(f"Contact sheet: {out_dir / rec['file']} ({rec['width']}x{rec['height']})")
        print(ratchet_msg, file=sys.stdout if final_rc == 0 else sys.stderr)
        return final_rc

    results_json_path.write_text(json.dumps(report, ensure_ascii=False, indent=2) + "\n", encoding="utf-8")
    summary_md_path = write_markdown_summary(out_dir, report)

    print(f"Report written: {results_json_path}")
    print(f"Summary written: {summary_md_path}")
    for rec in contact_sheets:
        print(f"Contact sheet: {out_dir / rec['file']} ({rec['width']}x{rec['height']})")

    bg_prefetch_total = neighbor_prefetch_fetches + non_neighbor_page_fetches
    if not overall_passed:
        print(
            f"[FAIL] real-bubble-visual failed: pos_fail={pos_fail}, conflicts_fail={c_fail_count}, "
            f"same_page_refetches={same_page_refetches}, bg_prefetch={bg_prefetch_total}, "
            f"wasm_fetches={wasm_fetches}, model_fetches={model_fetches}, "
            f"page_errors={len(page_errors)}, page_crashes={page_crashes}, "
            f"worker_spawns={worker_spawn_count}, worker_errors={len(worker_errors)}, "
            f"circuit_breaker={circuit_breaker_tripped}",
            file=sys.stderr,
        )
        return 1

    print(
        f"[PASS] real-bubble-visual passed ({pos_pass}/{len(ordered_results)} positive, "
        f"{warn_count} warnings, same_page_refetches=0, bg_prefetch={bg_prefetch_total})"
    )
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
