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
import runpy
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
CONSISTENCY_WARN_THRESHOLD = 0.35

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

_ALPHA64_LUT = [255 if i >= 64 else 0 for i in range(256)]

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


def git_short_commit(repo_root: Path) -> str:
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
        self._in_flight: set[int] = set()
        self._last_activity: float = time.monotonic()

        page.on("request", self._on_request)
        page.on("requestfinished", self._on_done)
        page.on("requestfailed", self._on_done)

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
        if "bubble_core.wasm" in url:
            self.wasm_requests.append(url)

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
                "opaquePixels": 0,
                "pageAreaRatio": 0.0,
                "tightBoxPageAreaRatio": 0.0,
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

    sr = capture["sourceRect"]
    content_area = max(1.0, float(capture["imgContentW"]) * float(capture["imgContentH"]))
    tight_box_page_ratio = (max(0.0, float(sr["w"])) * max(0.0, float(sr["h"]))) / content_area
    page_area_ratio = tight_box_page_ratio * opaque_fill_ratio

    failures: list[str] = []
    if capture.get("style") != "natural_sticker":
        failures.append(f"unexpected popup style {capture.get('style')!r}")
    if page_area_ratio > max_page_area_ratio:
        failures.append(
            f"pageAreaRatio {page_area_ratio:.4f} > limit {max_page_area_ratio:.4f}"
        )
    if center_max_alpha <= 200:
        failures.append(f"centerMaxAlpha {center_max_alpha} <= 200")
    if corners != [0, 0, 0, 0]:
        failures.append(f"4-corner alpha not strictly 0: {corners}")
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
        "sourceRect": {k: round(float(v), 2) for k, v in sr.items()},
        "popupRect": {k: round(float(v), 2) for k, v in capture["popupRect"].items()},
        "failures": failures,
    }
    return metrics, sticker_img


def compute_tap_vs_longpress_consistency(
    tap_metrics: dict[str, Any],
    lp_metrics: dict[str, Any],
) -> tuple[float | None, float | None, float | None, bool]:
    if not (tap_metrics.get("opaqueBboxArea") and lp_metrics.get("opaqueBboxArea")):
        return None, None, None, True

    area_a = float(tap_metrics.get("pageAreaRatio") or 0.0)
    area_b = float(lp_metrics.get("pageAreaRatio") or 0.0)
    area_dev = abs(area_a - area_b) / max(area_a, area_b, 1e-9)

    ar_a = float(tap_metrics.get("aspectRatio") or 1.0)
    ar_b = float(lp_metrics.get("aspectRatio") or 1.0)
    aspect_dev = abs(ar_a - ar_b) / max(ar_a, ar_b, 1e-9)

    raw_a = float(tap_metrics["opaqueBboxArea"])
    raw_b = float(lp_metrics["opaqueBboxArea"])
    raw_canvas_area_dev = abs(raw_a - raw_b) / max(raw_a, raw_b, 1e-9)

    warn = (area_dev > CONSISTENCY_WARN_THRESHOLD) or (aspect_dev > CONSISTENCY_WARN_THRESHOLD)
    return (
        round(area_dev, 4),
        round(aspect_dev, 4),
        round(raw_canvas_area_dev, 4),
        warn,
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
) -> dict[str, Any] | None:
    matching = [c for c in cases if c.get("zone") == zone]
    if not matching:
        return None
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
) -> tuple[dict[str, Any], int]:
    """Execute the full 6-way gesture & menu conflict matrix (C1-C6)."""
    extra_fetches = 0
    checks: dict[str, dict[str, Any]] = {}

    def record_extra(before_count: int) -> int:
        nonlocal extra_fetches
        delta = len(tracker.slice_since(before_count))
        extra_fetches += delta
        return delta

    # --- C1: Left & right turn-zone true bubble single click ---
    c1_details: list[dict[str, Any]] = []
    c1_pass = True
    c1_targets = [
        pick_best_case_for_zone(positive_cases, "left_turn"),
        pick_best_case_for_zone(positive_cases, "right_turn"),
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
        delta_req = record_extra(req_before)
        cur_page = get_visible_page_num(page)
        overlay_open = is_overlay_visible(page, book_title)
        ok = bool(cap.get("opened")) and cur_page == pnum and not overlay_open and delta_req == 0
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
                "extraFetches": delta_req,
                "passed": ok,
            }
        )
        close_popup_if_open(page)
    checks["C1"] = {"passed": c1_pass, "details": c1_details}

    # --- C2: Center menu-zone true bubble single click ---
    c2_details: list[dict[str, Any]] = []
    c2_case = pick_best_case_for_zone(positive_cases, "center")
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
        delta_req = record_extra(req_before)
        cur_page = get_visible_page_num(page)
        overlay_open = is_overlay_visible(page, book_title)
        ok = bool(cap.get("opened")) and cur_page == pnum and not overlay_open and delta_req == 0
        c2_pass = ok
        c2_details.append(
            {
                "caseId": c2_case["id"],
                "zone": "center",
                "pageNum": pnum,
                "opened": bool(cap.get("opened")),
                "pageUnchanged": cur_page == pnum,
                "overlayClosed": not overlay_open,
                "extraFetches": delta_req,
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
            delta_req = record_extra(req_before)
            ok = closed and stayed_closed and cur_page == pnum and not overlay_open and delta_req == 0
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
                    "extraFetches": delta_req,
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
                    delta_req = record_extra(req_before)
                    ok = closed and stayed_closed and cur_page == pnum and not overlay_open and delta_req == 0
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
                            "extraFetches": delta_req,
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
            delta_req = record_extra(req_before)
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
                and delta_req == 0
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
                    "extraFetches": delta_req,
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
        pick_best_case_for_zone(positive_cases, z) for z in ("left_turn", "center", "right_turn")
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
        delta_lp = record_extra(req_before)
        cur_page_lp = get_visible_page_num(page)
        overlay_lp = is_overlay_visible(page, book_title)
        ok_lp = (
            lp_info["contextMenuDefaultPrevented"] is True
            and bool(cap_lp.get("opened"))
            and cur_page_lp == pnum
            and not overlay_lp
            and delta_lp == 0
        )
        if not ok_lp:
            c5_pass = False
        close_popup_if_open(page)
        wait_suppression_cooldown(page, lp_info["touchEndMono"])

        # C5b: Desktop right-click
        req_before = tracker.count()
        rc_info = dispatch_desktop_right_click(page, pnum, pt["x"], pt["y"])
        cap_rc = wait_and_capture_sticker(page, pnum, capture_viewport_screenshot=False)
        delta_rc = record_extra(req_before)
        cur_page_rc = get_visible_page_num(page)
        overlay_rc = is_overlay_visible(page, book_title)
        ok_rc = (
            rc_info["contextMenuDefaultPrevented"] is True
            and bool(cap_rc.get("opened"))
            and cur_page_rc == pnum
            and not overlay_rc
            and delta_rc == 0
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
                    "extraFetches": delta_lp,
                    "passed": ok_lp,
                },
                "rightClick": {
                    "contextMenuDefaultPrevented": rc_info["contextMenuDefaultPrevented"],
                    "opened": bool(cap_rc.get("opened")),
                    "pageUnchanged": cur_page_rc == pnum,
                    "overlayClosed": not overlay_rc,
                    "extraFetches": delta_rc,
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
        delta_lp = record_extra(req_before)
        fake_popup_lp = is_popup_visible(page) or page.locator('[data-reader-bubble-backdrop="true"]').count() > 0
        cur_page_lp = get_visible_page_num(page)
        overlay_lp = is_overlay_visible(page, book_title)
        ok_lp = (
            not fake_popup_lp
            and lp_info["contextMenuDefaultPrevented"] is False
            and cur_page_lp == pnum
            and not overlay_lp
            and delta_lp == 0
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
        delta_rc = record_extra(req_before)
        fake_popup_rc = is_popup_visible(page) or page.locator('[data-reader-bubble-backdrop="true"]').count() > 0
        cur_page_rc = get_visible_page_num(page)
        overlay_rc = is_overlay_visible(page, book_title)
        ok_rc = (
            not fake_popup_rc
            and rc_info["contextMenuDefaultPrevented"] is False
            and cur_page_rc == pnum
            and not overlay_rc
            and delta_rc == 0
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
                    "extraFetches": delta_lp,
                    "passed": ok_lp,
                },
                "rightClick": {
                    "fakePopupOpened": fake_popup_rc,
                    "contextMenuDefaultPrevented": rc_info["contextMenuDefaultPrevented"],
                    "pageUnchanged": cur_page_rc == pnum,
                    "overlayClosed": not overlay_rc,
                    "extraFetches": delta_rc,
                    "passed": ok_rc,
                },
                "passed": ok_lp and ok_rc,
            }
        )
    checks["C6"] = {"passed": c6_pass, "details": c6_details}

    all_passed = all(bool(item["passed"]) for item in checks.values())
    return {"skipped": False, "passed": all_passed, "checks": checks}, extra_fetches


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


def render_sticker_on_magenta(
    pil_image_mod: Any,
    pil_draw_mod: Any,
    sticker_img: Any | None,
    panel_w: int,
    panel_h: int,
    header_text: str,
    fonts: dict[str, Any],
    error_label: str | None = None,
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
        checker.alpha_composite(scaled, (ox, oy))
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

    # Right sub-area: structured green/red/yellow diagnostic badges.
    bx = vp_x + vp_slot_w + 10
    bw = panel_w - bx - 8
    by = 10

    GREEN = (31, 136, 61, 255)
    RED = (207, 34, 46, 255)
    YELLOW = (176, 136, 0, 255)
    SLATE = (48, 54, 61, 255)

    passed = bool(result.get("passed"))
    warn = bool(result.get("consistencyWarn"))
    if not passed:
        draw_badge(draw, bx, by, bw, 28, "VERDICT: FAIL", RED, fonts["head"])
    elif warn:
        draw_badge(draw, bx, by, bw, 28, "VERDICT: PASS (WARN)", YELLOW, fonts["head"])
    else:
        draw_badge(draw, bx, by, bw, 28, "VERDICT: PASS", GREEN, fonts["head"])
    by += 36

    tap = result.get("tap") or {}
    lp = result.get("longPress") or {}
    lim = float(result.get("maxPageAreaRatio") or 0.28)

    tap_area = tap.get("pageAreaRatio")
    if tap_area is not None:
        area_ok = float(tap_area) <= lim
        draw_badge(
            draw,
            bx,
            by,
            bw,
            24,
            f"Tap Area: {tap_area*100:.2f}% / {lim*100:.0f}%",
            GREEN if area_ok else RED,
            fonts["small"],
        )
    else:
        draw_badge(draw, bx, by, bw, 24, "Tap Area: N/A (FAIL)", RED, fonts["small"])
    by += 30

    lp_area = lp.get("pageAreaRatio")
    if lp_area is not None:
        lp_ok = float(lp_area) <= lim and bool(lp.get("passed"))
        draw_badge(
            draw,
            bx,
            by,
            bw,
            24,
            f"LP  Area: {lp_area*100:.2f}% / {lim*100:.0f}%",
            GREEN if lp_ok else RED,
            fonts["small"],
        )
    else:
        draw_badge(draw, bx, by, bw, 24, "LP  Area: N/A (FAIL)", RED, fonts["small"])
    by += 30

    corners = tap.get("corners")
    corners_ok = corners == [0, 0, 0, 0]
    draw_badge(
        draw,
        bx,
        by,
        bw,
        24,
        f"4-Corner=0: {'OK' if corners_ok else str(corners)}",
        GREEN if corners_ok else RED,
        fonts["small"],
    )
    by += 30

    cmax = tap.get("centerMaxAlpha")
    cmax_ok = cmax is not None and int(cmax) > 200
    draw_badge(
        draw,
        bx,
        by,
        bw,
        24,
        f"CenterMaxA: {cmax if cmax is not None else 'N/A'} (>200)",
        GREEN if cmax_ok else RED,
        fonts["small"],
    )
    by += 30

    adev = result.get("tapVsLongPressAreaDev")
    ardev = result.get("tapVsLongPressAspectDev")
    if adev is not None and ardev is not None:
        cons_text = f"Tap~LP dA={adev*100:.1f}% dAR={ardev*100:.1f}%"
        cons_bg = YELLOW if warn else GREEN
    else:
        cons_text = "Tap~LP: MISMATCH"
        cons_bg = RED
    draw_badge(draw, bx, by, bw, 24, cons_text, cons_bg, fonts["small"])
    by += 30

    # Compact C1..C6 matrix strip
    if conflicts.get("skipped"):
        draw_badge(draw, bx, by, bw, 24, "C1..C6: SKIPPED", SLATE, fonts["small"])
    else:
        checks = conflicts.get("checks") or {}
        parts = [f"{k}:{'OK' if checks.get(k, {}).get('passed') else 'NO'}" for k in ("C1", "C2", "C3", "C4", "C5", "C6")]
        all_c_ok = bool(conflicts.get("passed"))
        draw_badge(draw, bx, by, bw, 24, " ".join(parts[:3]), GREEN if all_c_ok else RED, fonts["small"])
        by += 28
        draw_badge(draw, bx, by, bw, 24, " ".join(parts[3:]), GREEN if all_c_ok else RED, fonts["small"])
    by += 32

    # Extra metadata / failure notes
    cm_prev = result.get("longPressContextMenuDefaultPrevented")
    meta_line = f"neural={tap.get('neural', '?')} cmPrev={cm_prev}"
    draw.text((bx + 2, by), meta_line[:36], fill=(139, 148, 158, 255), font=fonts["small"])
    by += 18
    for fail in (result.get("failures") or [])[:3]:
        draw.text((bx + 2, by), f"! {str(fail)[:34]}", fill=(255, 123, 114, 255), font=fonts["small"])
        by += 15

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
    extra_page_fetches: int,
    pil_image_mod: Any,
    pil_draw_mod: Any,
    pil_font_mod: Any,
) -> list[dict[str, Any]]:
    """Render paginated #FF00FF 2x visual inspection sheets (strictly <= 1800x2400 px)."""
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
            f"extraPageFetches={extra_page_fetches}  |  {c_summary}  |  "
            f"Checkerboard=#FF00FF/#CC00CC 12px (2x Straight-Alpha)"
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

            # Col 2: #FF00FF checkerboard with Tap (2x) and Long-Press (2x) side-by-side
            c2_x = SHEET_PAD + col1_w + 12
            tap_panel = render_sticker_on_magenta(
                pil_image_mod,
                pil_draw_mod,
                art.get("tapImage"),
                sub_w,
                SHEET_ROW_H,
                "TAP (2x on #FF00FF)",
                fonts,
                error_label="TAP FAILED",
            )
            lp_panel = render_sticker_on_magenta(
                pil_image_mod,
                pil_draw_mod,
                art.get("lpImage"),
                sub_w,
                SHEET_ROW_H,
                "LONG-PRESS 560ms (2x on #FF00FF)",
                fonts,
                error_label="LONG-PRESS FAILED",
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
    verdict = "PASS" if report["passed"] else "FAIL"
    lines: list[str] = [
        f"# Real-Manga Bubble Visual & Conflict Verification ({verdict})",
        "",
        "## Run Metadata",
        "",
        f"- **Verdict**: `{verdict}`",
        f"- **Browser**: `{report['browser']}`",
        f"- **Commit**: `{report['commit']}`",
        f"- **Timestamp (UTC)**: `{report['timestamp']}`",
        f"- **Viewport**: `{report['viewport']['width']}x{report['viewport']['height']}@{report['viewport']['deviceScaleFactor']}x` (mobile touch)",
        f"- **Positive Cases**: `{summary['positivePass']}/{summary['positivePass'] + summary['positiveFail']}` PASS (`{summary['consistencyWarnCount']}` Tap~LongPress warnings)",
        f"- **Extra `/pages/` Fetches**: `{report['extraPageFetches']}` (must be `0`)",
        f"- **Static Asset Fetches**: `bubble_core.wasm={report['wasmFetches']}`, `bubble_micro_unet_v2.mabm={report['modelFetches']}`",
        f"- **Page Errors**: `{len(report['pageErrors'])}`",
        "",
    ]

    failed_pos = [r for r in report["positiveResults"] if not r["passed"]]
    warn_pos = [r for r in report["positiveResults"] if r["passed"] and r["consistencyWarn"]]
    if failed_pos or warn_pos or (not conflicts["skipped"] and not conflicts["passed"]):
        lines.append("## Attention Items (Failures & Consistency Warnings)")
        lines.append("")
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
            "## Contact Sheets (<= 1800x2400 px, #FF00FF 2x Straight-Alpha)",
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
            "| ID | Archetype | Zone | Tap Area% / Limit% | LP Area% | 4-Corner | CenterA | Tap~LP dA / dAR | Status |",
            "| --- | --- | --- | --- | --- | --- | --- | --- | --- |",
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
        adev = f"{r['tapVsLongPressAreaDev']*100:.1f}%" if r.get("tapVsLongPressAreaDev") is not None else "N/A"
        ardev = f"{r['tapVsLongPressAspectDev']*100:.1f}%" if r.get("tapVsLongPressAspectDev") is not None else "N/A"
        st = "FAIL" if not r["passed"] else ("WARN" if r["consistencyWarn"] else "PASS")
        lines.append(
            f"| `{r['id']}` | `{r['archetype']}` | `{r['zone']}` | `{tap_area} / {lim}` | `{lp_area}` | "
            f"`{corners}` | `{cmax}` | `{adev} / {ardev}` | `{st}` |"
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
    return parser.parse_args(argv)


def main(argv: list[str] | None = None) -> int:
    args = parse_args(argv)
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

    helpers = runpy.run_path(str(Path(__file__).with_name("progress.e2e.py")))
    temporary_server = helpers["temporary_server"]
    launch_e2e_browser = helpers["launch_e2e_browser"]

    repo_root = Path(__file__).resolve().parents[2]
    commit_sha = git_short_commit(repo_root)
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
            page.on("pageerror", lambda err: page_errors.append(str(err)))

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
                tap_extra = [] if tap_fell_through_flip else tracker.slice_since(req_before_tap)
                extra_page_fetches += len(tap_extra)
                same_page_refetches += sum(1 for _, pn, _ in tap_extra if pn == pnum)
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
                lp_extra = tracker.slice_since(req_before_lp)
                extra_page_fetches += len(lp_extra)
                same_page_refetches += sum(1 for _, pn, _ in lp_extra if pn == pnum)
                lp_metrics, lp_img = analyze_sticker_png(lp_capture, case["maxPageAreaRatio"], Image)
                if lp_img is not None:
                    (stickers_dir / f"{case['id']}_lp.png").write_bytes(lp_capture["pngBytes"])
                close_popup_if_open(page)
                close_overlay_if_open(page, book_title)
                wait_suppression_cooldown(page, lp_dispatch["touchEndMono"])

                area_dev, aspect_dev, raw_canvas_dev, cons_warn = compute_tap_vs_longpress_consistency(
                    tap_metrics, lp_metrics
                )
                combined_failures: list[str] = []
                for f in tap_metrics.get("failures") or []:
                    combined_failures.append(f"tap: {f}")
                for f in lp_metrics.get("failures") or []:
                    combined_failures.append(f"lp: {f}")
                if len(tap_extra) > 0:
                    combined_failures.append(f"tap extra /pages/ fetches: {len(tap_extra)}")
                if len(lp_extra) > 0:
                    combined_failures.append(f"lp extra /pages/ fetches: {len(lp_extra)}")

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
                    "passed": case_passed,
                    "consistencyWarn": cons_warn,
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
                conflicts_report, c_extra = run_conflict_matrix(
                    page,
                    entry_url,
                    book_title,
                    page_map,
                    all_positive_cases,
                    negative_cases,
                    tracker,
                    args.max_cases,
                )
                extra_page_fetches += c_extra
                for cname in ("C1", "C2", "C3", "C4", "C5", "C6"):
                    c_ok = bool(conflicts_report["checks"].get(cname, {}).get("passed"))
                    print(f"[{'PASS' if c_ok else 'FAIL'}] Conflict {cname}")

            context.close()
            browser.close()

    contact_sheets = generate_contact_sheets(
        out_dir=out_dir,
        corpus_dir=corpus_dir,
        positive_results=ordered_results,
        artifacts_by_id=artifacts_by_id,
        conflicts=conflicts_report,
        browser_name=browser_name,
        commit_sha=commit_sha,
        extra_page_fetches=extra_page_fetches,
        pil_image_mod=Image,
        pil_draw_mod=ImageDraw,
        pil_font_mod=ImageFont,
    )

    pos_pass = sum(1 for r in ordered_results if r["passed"])
    pos_fail = len(ordered_results) - pos_pass
    warn_count = sum(1 for r in ordered_results if r["consistencyWarn"])
    checks_map = conflicts_report.get("checks") or {}
    c_pass_count = sum(1 for v in checks_map.values() if v.get("passed"))
    c_fail_count = len(checks_map) - c_pass_count

    overall_passed = (
        pos_fail == 0
        and bool(conflicts_report.get("passed"))
        and extra_page_fetches == 0
        and len(page_errors) == 0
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
        "extraPageFetches": extra_page_fetches,
        "samePageRefetches": same_page_refetches,
        "modelFetches": len(tracker.model_requests),
        "wasmFetches": len(tracker.wasm_requests),
        "pageErrors": page_errors,
        "passed": overall_passed,
        "summary": {
            "positivePass": pos_pass,
            "positiveFail": pos_fail,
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
    results_json_path.write_text(json.dumps(report, ensure_ascii=False, indent=2) + "\n", encoding="utf-8")
    summary_md_path = write_markdown_summary(out_dir, report)

    print(f"Report written: {results_json_path}")
    print(f"Summary written: {summary_md_path}")
    for rec in contact_sheets:
        print(f"Contact sheet: {out_dir / rec['file']} ({rec['width']}x{rec['height']})")

    if not overall_passed:
        print(
            f"[FAIL] real-bubble-visual failed: pos_fail={pos_fail}, conflicts_fail={c_fail_count}, "
            f"extra_page_fetches={extra_page_fetches}, page_errors={len(page_errors)}",
            file=sys.stderr,
        )
        return 1

    print(
        f"[PASS] real-bubble-visual passed ({pos_pass}/{len(ordered_results)} positive, "
        f"{warn_count} warnings, extra_page_fetches=0)"
    )
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
