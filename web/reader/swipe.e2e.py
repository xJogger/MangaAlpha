"""Exercise mobile touch swipe paging, bottom progress bar direction, and guards in headless Chromium."""

import argparse
import json
from pathlib import Path
import re
import secrets
import sys
import tempfile
import time
from zipfile import ZipFile

from playwright.sync_api import expect, sync_playwright

_READER_DIR = str(Path(__file__).resolve().parent)
if _READER_DIR not in sys.path:
    sys.path.insert(0, _READER_DIR)

from e2e_harness import (
    BUBBLES_BLANK_POINT,
    bubbles_png_pages,
    ensure_reader_overlay_visible,
    launch_e2e_browser,
    png_page,
    temporary_server,
)

TOTAL_PAGES = 6
GLOBAL_SETTING = "webui.reader.globalMeta"


def build_swipe_fixtures(comic_dir):
    normal_pages = [png_page(i, width=320, height=560) for i in range(1, TOTAL_PAGES + 1)]
    volumes_dir = comic_dir / "SwipeVolumes"
    volumes_dir.mkdir(parents=True)
    for volume in (1, 2):
        with ZipFile(volumes_dir / f"Volume {volume:02}.cbz", "w") as archive:
            for idx, data in enumerate(normal_pages, 1):
                archive.writestr(f"{idx:03}.png", data)

    wide_dir = comic_dir / "WidePage"
    wide_dir.mkdir(parents=True)
    with ZipFile(wide_dir / "Volume 01.cbz", "w") as archive:
        for idx in range(1, TOTAL_PAGES + 1):
            archive.writestr(f"{idx:03}.png", png_page(idx, width=1200, height=500))

    bubbles_dir = comic_dir / "SwipeBubbles"
    bubbles_dir.mkdir(parents=True)
    with ZipFile(bubbles_dir / "Volume 01.cbz", "w") as archive:
        for idx, data in enumerate(bubbles_png_pages(), 1):
            archive.writestr(f"{idx:03}.png", data)


def setup_fixture(context, origin, comic_dir):
    headers = {"Origin": origin, "X-FK115-UI": "1"}

    def call(method, path, data=None):
        resp = context.request.fetch(path, method=method, data=data, headers=headers)
        assert resp.ok, f"{method} {path} returned HTTP {resp.status}"
        return resp.json() if resp.status != 204 else None

    call("POST", "/admin/api/auth/setup", {
        "username": "swipe-test",
        "password": secrets.token_urlsafe(24),
    })
    build_swipe_fixtures(comic_dir)
    library = call("POST", "/api/agent/v1/libraries", {
        "name": "Swipe test library",
        "providerType": "local",
        "rootPath": str(comic_dir),
    })
    call("POST", f"/api/agent/v1/libraries/{library['id']}/scan")
    deadline = time.monotonic() + 15
    while True:
        items = call("GET", "/api/agent/v1/series")["items"]
        if len(items) == 3:
            break
        assert time.monotonic() < deadline, "scan did not finish in time"
        time.sleep(0.05)

    series = {item["folderName"]: item["id"] for item in items}

    def books(name):
        return call(
            "GET",
            f"/api/v1/series/{series[name]}/books?unpaged=true&sort=metadata.numberSort,asc",
        )["content"]

    return call, series, books


def mobile_context_kwargs(origin, storage_state, viewport, browser_name):
    kwargs = {
        "base_url": origin,
        "storage_state": storage_state,
        "viewport": viewport,
        "has_touch": True,
    }
    # Playwright Firefox rejects options.is_mobile=True.
    if browser_name != "firefox":
        kwargs["is_mobile"] = True
    return kwargs


_DOM_TOUCH_DISPATCH_HELPER_JS = """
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
    if (typeof TouchEvent === 'function' && typeof Touch === 'function' && (!touches.length || touches[0] instanceof Touch) && (!changed.length || changed[0] instanceof Touch)) {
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


def cdp_swipe(cdp, start_x, start_y, end_x, end_y, steps=6, step_delay_ms=12):
    cdp.send("Input.dispatchTouchEvent", {
        "type": "touchStart",
        "touchPoints": [{"x": start_x, "y": start_y, "id": 1}],
    })
    for step in range(1, steps + 1):
        ratio = step / steps
        x = round(start_x + (end_x - start_x) * ratio)
        y = round(start_y + (end_y - start_y) * ratio)
        cdp.send("Input.dispatchTouchEvent", {
            "type": "touchMove",
            "touchPoints": [{"x": x, "y": y, "id": 1}],
        })
        time.sleep(step_delay_ms / 1000.0)
    cdp.send("Input.dispatchTouchEvent", {
        "type": "touchEnd",
        "touchPoints": [],
    })


def dispatch_swipe(page, cdp, start_x, start_y, end_x, end_y, steps=6, step_delay_ms=12):
    if cdp is not None:
        cdp_swipe(cdp, start_x, start_y, end_x, end_y, steps=steps, step_delay_ms=step_delay_ms)
        return
    page.evaluate(
        """async ({ startX, startY, endX, endY, steps, stepDelayMs }) => {
""" + _DOM_TOUCH_DISPATCH_HELPER_JS + """
            const target = document.elementFromPoint(startX, startY) || document.body;
            dispatchSyntheticTouch(target, 'touchstart', [{ id: 1, x: startX, y: startY }], [{ id: 1, x: startX, y: startY }]);
            let lastX = startX;
            let lastY = startY;
            for (let step = 1; step <= steps; step++) {
                const ratio = step / steps;
                lastX = Math.round(startX + (endX - startX) * ratio);
                lastY = Math.round(startY + (endY - startY) * ratio);
                dispatchSyntheticTouch(target, 'touchmove', [{ id: 1, x: lastX, y: lastY }], [{ id: 1, x: lastX, y: lastY }]);
                await new Promise((r) => setTimeout(r, stepDelayMs));
            }
            dispatchSyntheticTouch(target, 'touchend', [], [{ id: 1, x: lastX, y: lastY }]);
        }""",
        {
            "startX": start_x, "startY": start_y, "endX": end_x, "endY": end_y,
            "steps": steps, "stepDelayMs": step_delay_ms,
        },
    )


def expect_indicator(page, current_label, rtl, total=TOTAL_PAGES):
    indicator = f"{total}/{current_label}" if rtl else f"{current_label}/{total}"
    expect(page.get_by_text(indicator, exact=True).last).to_be_visible()


def measure_progress_bar(page, current_num, total_num):
    return page.evaluate(
        """({ currentNum, totalNum }) => {
            const pNodes = [...document.querySelectorAll('p')];
            const currentEl = pNodes.find((el) =>
                el.childElementCount === 0 &&
                el.textContent.trim() === String(currentNum) &&
                el.parentElement &&
                [...el.parentElement.children].some((sib) =>
                    sib !== el && sib.tagName === 'P' && sib.textContent.trim() === String(totalNum)
                ),
            );
            if (!currentEl || !currentEl.parentElement) {
                return { error: `missing progress bar labels ${currentNum}/${totalNum}` };
            }
            const rootEl = currentEl.parentElement;
            const totalEl = [...rootEl.children].find(
                (sib) => sib !== currentEl && sib.tagName === 'P' && sib.textContent.trim() === String(totalNum),
            );
            const barRect = rootEl.getBoundingClientRect();
            const curRect = currentEl.getBoundingClientRect();
            const totRect = totalEl.getBoundingClientRect();
            const trackEl = currentEl.nextElementSibling;
            const trackRect = trackEl.getBoundingClientRect();
            const thumbEl = [...trackEl.querySelectorAll('div')].find((el) => {
                const cs = getComputedStyle(el);
                return cs.cursor === 'grab' || cs.cursor === 'grabbing';
            });
            const thumbRect = thumbEl ? thumbEl.getBoundingClientRect() : null;
            return {
                barRect: { x: barRect.x, y: barRect.y, width: barRect.width, height: barRect.height },
                currentX: curRect.x,
                totalX: totRect.x,
                currentY: curRect.y,
                totalY: totRect.y,
                trackRect: { x: trackRect.x, y: trackRect.y, width: trackRect.width, height: trackRect.height },
                thumbX: thumbRect ? thumbRect.x + thumbRect.width / 2 : null,
            };
        }""",
        {"currentNum": current_num, "totalNum": total_num},
    )


def assert_bottom_horizontal_bar(metrics, rtl):
    assert "error" not in metrics, metrics
    bar = metrics["barRect"]
    track = metrics["trackRect"]
    assert bar["width"] > bar["height"], f"expected horizontal bottom bar, got {bar}"
    assert bar["y"] > 500, f"expected bar near bottom of 844px viewport, got {bar}"
    assert track["width"] > track["height"], f"expected horizontal track, got {track}"
    assert abs(metrics["currentY"] - metrics["totalY"]) < 10, metrics
    if rtl:
        assert metrics["currentX"] > metrics["totalX"], f"RTL should place current page on right: {metrics}"
    else:
        assert metrics["currentX"] < metrics["totalX"], f"LTR should place current page on left: {metrics}"


def run_mobile_tests(browser, origin, storage_state, call, series, books, browser_name="chromium"):
    context = browser.new_context(
        **mobile_context_kwargs(origin, storage_state, {"width": 390, "height": 844}, browser_name)
    )
    page = context.new_page()
    errors = []
    page.on("pageerror", lambda err: errors.append(str(err)))
    cdp = context.new_cdp_session(page) if browser_name == "chromium" else None
    if cdp is None:
        print(f"SKIP (chromium-only CDP probe: Input.dispatchTouchEvent on {browser_name}; using DOM touch fallback)")

    try:
        vol1, vol2 = books("SwipeVolumes")
        entry_url = f"/reader/series/{series['SwipeVolumes']}/book/{vol1['id']}"

        # 1. Fresh defaults: single-page RTL + BOTTOM horizontal progress bar
        page.goto(entry_url)
        expect(page.get_by_role("img", name="Page #1", exact=True)).to_be_visible()
        expect_indicator(page, 1, rtl=True)

        # Open overlay by tapping center to inspect default progress bar
        ensure_reader_overlay_visible(
            page,
            page.get_by_text("Volume 01.cbz").first,
            click_xy=(195, 422),
            use_touch=True,
        )
        page.wait_for_timeout(300)
        bar_rtl_p1 = measure_progress_bar(page, 1, TOTAL_PAGES)
        assert_bottom_horizontal_bar(bar_rtl_p1, rtl=True)

        # Close overlay
        page.touchscreen.tap(195, 422)
        expect(page.get_by_text("Volume 01.cbz").first).not_to_be_visible()

        # RTL: swipe left-to-right (dx = +120) -> page advances strictly 1 -> 2 (no double flip)
        dispatch_swipe(page, cdp, 80, 422, 200, 422)
        expect(page.get_by_role("img", name="Page #2", exact=True)).to_be_visible()
        expect_indicator(page, 2, rtl=True)
        page.wait_for_timeout(150)
        expect_indicator(page, 2, rtl=True)

        # Synthetic trailing click after a short swipe must be eaten (no 2 -> 4 or 2 -> 1 bounce)
        page.evaluate("""() => {
""" + _DOM_TOUCH_DISPATCH_HELPER_JS + """
            const target = document.querySelector('img[alt="Page #2"]')?.closest('.MuiStack-root')
                || document.elementFromPoint(195, 422);
            dispatchSyntheticTouch(target, 'touchstart', [{ id: 99, x: 100, y: 422 }], [{ id: 99, x: 100, y: 422 }]);
            dispatchSyntheticTouch(target, 'touchend', [], [{ id: 99, x: 180, y: 422 }]);
            const clickTarget = document.elementFromPoint(350, 422);
            clickTarget.dispatchEvent(new MouseEvent('click', {
                bubbles: true, cancelable: true, clientX: 350, clientY: 422,
            }));
        }""")
        expect_indicator(page, 3, rtl=True)
        page.wait_for_timeout(150)
        expect_indicator(page, 3, rtl=True)

        # Verify RTL progress bar thumb moved from right toward left as page increased 1 -> 3
        ensure_reader_overlay_visible(
            page,
            page.get_by_text("Volume 01.cbz").first,
            click_xy=(195, 422),
            use_touch=True,
        )
        page.wait_for_timeout(300)
        bar_rtl_p3 = measure_progress_bar(page, 3, TOTAL_PAGES)
        assert_bottom_horizontal_bar(bar_rtl_p3, rtl=True)
        assert bar_rtl_p3["thumbX"] < bar_rtl_p1["thumbX"], (bar_rtl_p1, bar_rtl_p3)
        page.touchscreen.tap(195, 422)
        expect(page.get_by_text("Volume 01.cbz").first).not_to_be_visible()

        # RTL: swipe right-to-left (dx = -120) -> page goes back 3 -> 2 -> 1
        dispatch_swipe(page, cdp, 280, 422, 160, 422)
        expect_indicator(page, 2, rtl=True)
        dispatch_swipe(page, cdp, 280, 422, 160, 422)
        expect_indicator(page, 1, rtl=True)

        # 2. Transition page and volume switching in RTL
        for expected_page in range(2, TOTAL_PAGES + 1):
            dispatch_swipe(page, cdp, 80, 422, 200, 422)
            expect_indicator(page, expected_page, rtl=True)
        # Swipe past last page -> enters Volume 1 -> Volume 2 transition page
        dispatch_swipe(page, cdp, 80, 422, 200, 422)
        expect(page.get_by_text("Volume 02.cbz").first).to_be_visible()
        # Reverse swipe returns to last page of Volume 1
        dispatch_swipe(page, cdp, 280, 422, 160, 422)
        expect(page.get_by_role("img", name=f"Page #{TOTAL_PAGES}", exact=True)).to_be_visible()
        # Forward twice -> enters transition page, then switches to Volume 2
        dispatch_swipe(page, cdp, 80, 422, 200, 422)
        expect(page.get_by_text("Volume 02.cbz").first).to_be_visible()
        dispatch_swipe(page, cdp, 80, 422, 200, 422)
        expect(page).to_have_url(
            re.compile(rf"/reader/series/{re.escape(series['SwipeVolumes'])}/book/{re.escape(vol2['id'])}$")
        )
        expect(page.get_by_role("img", name="Page #1", exact=True)).to_be_visible()
        expect_indicator(page, 1, rtl=True)

        # 3. Switch to LTR mode via server settings and reload Volume 1 at page 1
        call("PATCH", f"/api/v1/books/{vol1['id']}/read-progress", {"page": 1, "completed": False})
        call("PATCH", "/api/v1/client-settings/user", {
            "webui.reader.globalMeta": {"changes": {"webUI_readingDirection": "0"}},
        })
        page.goto(entry_url)
        expect(page.get_by_role("img", name="Page #1", exact=True)).to_be_visible()
        expect_indicator(page, 1, rtl=False)

        ensure_reader_overlay_visible(
            page,
            page.get_by_text("Volume 01.cbz").first,
            click_xy=(195, 422),
            use_touch=True,
        )
        page.wait_for_timeout(300)
        bar_ltr_p1 = measure_progress_bar(page, 1, TOTAL_PAGES)
        assert_bottom_horizontal_bar(bar_ltr_p1, rtl=False)
        page.touchscreen.tap(195, 422)
        expect(page.get_by_text("Volume 01.cbz").first).not_to_be_visible()

        # LTR: right-to-left (dx = -120) -> 1 -> 2 -> 3
        dispatch_swipe(page, cdp, 280, 422, 160, 422)
        expect_indicator(page, 2, rtl=False)
        dispatch_swipe(page, cdp, 280, 422, 160, 422)
        expect_indicator(page, 3, rtl=False)

        # Verify LTR progress bar thumb moved from left toward right (1 -> 3)
        ensure_reader_overlay_visible(
            page,
            page.get_by_text("Volume 01.cbz").first,
            click_xy=(195, 422),
            use_touch=True,
        )
        page.wait_for_timeout(300)
        bar_ltr_p3 = measure_progress_bar(page, 3, TOTAL_PAGES)
        assert_bottom_horizontal_bar(bar_ltr_p3, rtl=False)
        assert bar_ltr_p3["thumbX"] > bar_ltr_p1["thumbX"], (bar_ltr_p1, bar_ltr_p3)
        page.touchscreen.tap(195, 422)
        expect(page.get_by_text("Volume 01.cbz").first).not_to_be_visible()

        # LTR: left-to-right (dx = +120) -> 3 -> 2 -> 1
        dispatch_swipe(page, cdp, 80, 422, 200, 422)
        expect_indicator(page, 2, rtl=False)
        dispatch_swipe(page, cdp, 80, 422, 200, 422)
        expect_indicator(page, 1, rtl=False)

        # 4. Guards: zoomed visualViewport.scale > 1.01 does not turn pages
        page.evaluate("""() => {
            Object.defineProperty(window, 'visualViewport', {
                configurable: true,
                value: { scale: 1.5, width: 390, height: 844, offsetLeft: 0, offsetTop: 0 },
            });
        }""")
        dispatch_swipe(page, cdp, 280, 422, 160, 422)
        page.wait_for_timeout(150)
        expect_indicator(page, 1, rtl=False)

        # Horizontal overflow (ORIGINAL scale mode with 1200px wide image) does not turn pages
        wide_book, = books("WidePage")
        call("PATCH", "/api/v1/client-settings/user", {
            "webui.reader.globalMeta": {"changes": {"webUI_pageScaleMode": "3"}},
        })
        page.goto(f"/reader/series/{series['WidePage']}/book/{wide_book['id']}")
        expect(page.get_by_role("img", name="Page #1", exact=True)).to_be_visible()
        expect_indicator(page, 1, rtl=False)
        overflow = page.evaluate("""() => {
            const img = document.querySelector('img[alt="Page #1"]');
            let el = img;
            while (el && getComputedStyle(el).overflow !== 'auto') el = el.parentElement;
            return el ? el.scrollWidth - el.clientWidth : 0;
        }""")
        assert overflow > 1, f"expected horizontal overflow for 1200px ORIGINAL page, got {overflow}"
        dispatch_swipe(page, cdp, 280, 422, 160, 422)
        page.wait_for_timeout(150)
        expect_indicator(page, 1, rtl=False)

        # 5. Saved explicit progressBarPosition override (RIGHT) still works on mobile portrait
        call("PATCH", "/api/v1/client-settings/user", {
            "webui.reader.globalMeta": {
                "changes": {
                    "webUI_pageScaleMode": "0",
                    "webUI_progressBarPosition": "3",
                },
            },
        })
        page.goto(entry_url)
        expect(page.get_by_role("img", name="Page #1", exact=True)).to_be_visible()
        ensure_reader_overlay_visible(
            page,
            page.get_by_text("Volume 01.cbz").first,
            click_xy=(195, 422),
            use_touch=True,
        )
        page.wait_for_timeout(300)
        right_metrics = measure_progress_bar(page, 1, TOTAL_PAGES)
        assert "error" not in right_metrics, right_metrics
        assert right_metrics["barRect"]["height"] > right_metrics["barRect"]["width"], right_metrics

        assert not errors, errors
    finally:
        context.close()


def run_double_page_and_webtoon_tests(browser, origin, storage_state, call, series, books, browser_name="chromium"):
    context = browser.new_context(
        **mobile_context_kwargs(origin, storage_state, {"width": 1024, "height": 768}, browser_name)
    )
    page = context.new_page()
    errors = []
    page.on("pageerror", lambda err: errors.append(str(err)))
    cdp = context.new_cdp_session(page) if browser_name == "chromium" else None

    try:
        vol1, _ = books("SwipeVolumes")
        call("PATCH", f"/api/v1/books/{vol1['id']}/read-progress", {"page": 1, "completed": False})
        call("PATCH", "/api/v1/client-settings/user", {
            "webui.reader.globalMeta": {
                "changes": {
                    "webUI_readingDirection": "1",
                    "webUI_readingMode": "1",
                    "webUI_pageScaleMode": "2",
                    "webUI_progressBarPosition": "1",
                },
            },
        })
        page.goto(f"/reader/series/{series['SwipeVolumes']}/book/{vol1['id']}")
        expect(page.get_by_role("img", name="Page #1", exact=True)).to_be_visible()
        expect(page.get_by_role("img", name="Page #2", exact=True)).to_be_visible()
        expect(page.get_by_text(f"{TOTAL_PAGES}/2-1", exact=True).last).to_be_visible()

        # RTL double page: swipe left-to-right (dx = +140) moves whole spread 2-1 -> 4-3 (never splits a spread)
        dispatch_swipe(page, cdp, 250, 380, 390, 380)
        expect(page.get_by_role("img", name="Page #3", exact=True)).to_be_visible()
        expect(page.get_by_role("img", name="Page #4", exact=True)).to_be_visible()
        expect(page.get_by_text(f"{TOTAL_PAGES}/4-3", exact=True).last).to_be_visible()

        # Next spread: 4-3 -> 6-5
        dispatch_swipe(page, cdp, 250, 380, 390, 380)
        expect(page.get_by_role("img", name="Page #5", exact=True)).to_be_visible()
        expect(page.get_by_role("img", name="Page #6", exact=True)).to_be_visible()
        expect(page.get_by_text(f"{TOTAL_PAGES}/6-5", exact=True).last).to_be_visible()

        # Reverse swipe returns whole spread 6-5 -> 4-3
        dispatch_swipe(page, cdp, 650, 380, 510, 380)
        expect(page.get_by_text(f"{TOTAL_PAGES}/4-3", exact=True).last).to_be_visible()

        # WEBTOON mode: horizontal swipe must NOT flip pages
        call("PATCH", f"/api/v1/books/{vol1['id']}/read-progress", {"page": 1, "completed": False})
        call("PATCH", "/api/v1/client-settings/user", {
            "webui.reader.globalMeta": {"changes": {"webUI_readingMode": "4"}},
        })
        page.goto(f"/reader/series/{series['SwipeVolumes']}/book/{vol1['id']}")
        expect(page.get_by_role("img", name="Page #1", exact=True)).to_be_visible()
        before = page.get_by_text(re.compile(rf"^{TOTAL_PAGES}/\d+$")).last.text_content()
        dispatch_swipe(page, cdp, 250, 380, 420, 380)
        page.wait_for_timeout(150)
        after = page.get_by_text(re.compile(rf"^{TOTAL_PAGES}/\d+$")).last.text_content()
        assert before == after, (before, after)

        assert not errors, errors
    finally:
        context.close()


def _bubble_client_point(page, alt, nx, ny):
    """Map normalized natural-image coordinates to client coordinates for the displayed page img."""
    point = page.evaluate(
        """({ alt, nx, ny }) => {
            const img = [...document.querySelectorAll('img')].find((el) => el.alt === alt);
            if (!img) return null;
            const rect = img.getBoundingClientRect();
            const naturalWidth = img.naturalWidth || rect.width;
            const naturalHeight = img.naturalHeight || rect.height;
            const scale = Math.min(rect.width / naturalWidth, rect.height / naturalHeight);
            const drawnWidth = naturalWidth * scale;
            const drawnHeight = naturalHeight * scale;
            const axisValue = (value, axis) => {
                const parts = String(value || '50% 50%').trim().split(/\\s+/);
                let part = parts[axis] || parts[0] || '50%';
                if (part === 'left' || part === 'top') part = '0%';
                else if (part === 'center') part = '50%';
                else if (part === 'right' || part === 'bottom') part = '100%';
                return part;
            };
            const offset = (part, free) => part.endsWith('%')
                ? (free * parseFloat(part)) / 100
                : (parseFloat(part) || 0);
            const position = getComputedStyle(img).objectPosition;
            const offsetX = offset(axisValue(position, 0), rect.width - drawnWidth);
            const offsetY = offset(axisValue(position, 1), rect.height - drawnHeight);
            return {
                x: rect.left + offsetX + drawnWidth * nx,
                y: rect.top + offsetY + drawnHeight * ny,
            };
        }""",
        {"alt": alt, "nx": nx, "ny": ny},
    )
    assert point is not None, f"missing reader page image {alt}"
    return point["x"], point["y"]


def run_bubble_gesture_tests(browser, origin, storage_state, call, series, books, browser_name="chromium"):
    context = browser.new_context(
        **mobile_context_kwargs(origin, storage_state, {"width": 390, "height": 844}, browser_name)
    )
    page = context.new_page()
    errors = []
    page.on("pageerror", lambda err: errors.append(str(err)))
    cdp = context.new_cdp_session(page) if browser_name == "chromium" else None
    popup = page.locator('[data-reader-bubble-popup="true"]')

    series_id = series["SwipeBubbles"]
    series_setting = f"webui.reader.series.{series_id}"

    def bubble_setting_toggle(value):
        call("PATCH", "/api/v1/client-settings/user", {
            series_setting: {"changes": {"webUI_bubbleMagnifier": value}},
        })

    def long_press(x, y):
        # A stationary CDP touch can be cancelled by headless Chromium's native
        # long-press gesture (context-menu/selection takeover) before the
        # magnifier's 520ms timer fires, and the touch target may land on a
        # reader overlay that never bubbles to the scroll container. Dispatch
        # the exact DOM touchstart/touchend sequence the host handler consumes
        # on the page image itself so this path is deterministic. Gesture
        # suppression is still exercised separately with real CDP swipes.
        page.evaluate(
            """({ x, y }) => {
""" + _DOM_TOUCH_DISPATCH_HELPER_JS + """
                const target = document.querySelector('img[alt="Page #1"]');
                if (!target) throw new Error('missing Page #1 image');
                dispatchSyntheticTouch(target, 'touchstart', [{ id: 1, x, y }], [{ id: 1, x, y }]);
                window.__bubbleLongPressEnd = () => {
                    dispatchSyntheticTouch(target, 'touchend', [], [{ id: 1, x, y }]);
                };
            }""",
            {"x": x, "y": y},
        )
        page.wait_for_timeout(700)
        page.evaluate(
            """() => {
                const end = window.__bubbleLongPressEnd;
                if (end) { end(); delete window.__bubbleLongPressEnd; }
            }"""
        )

    try:
        vol1, = books("SwipeBubbles")
        entry_url = f"/reader/series/{series_id}/book/{vol1['id']}"

        # Global default: RTL single-page; bubble magnifier starts disabled.
        call("PATCH", "/api/v1/client-settings/user", {
            GLOBAL_SETTING: {
                "changes": {
                    "webUI_readingDirection": "1",
                    "webUI_readingMode": "0",
                    "webUI_shouldUseAutoWebtoonMode": "false",
                    "webUI_bubbleMagnifier": None,
                },
            },
        })
        bubble_setting_toggle(None)
        call("PATCH", f"/api/v1/books/{vol1['id']}/read-progress", {"page": 1, "completed": False})

        page.goto(entry_url)
        expect(page.get_by_role("img", name="Page #1", exact=True)).to_be_visible()
        expect_indicator(page, 1, rtl=True, total=4)

        # 1. Mobile quick toggle enables the magnifier and persists it per series.
        ensure_reader_overlay_visible(
            page,
            page.get_by_text("Volume 01.cbz").first,
            click_xy=(195, 422),
            use_touch=True,
        )
        # Mobile quick toggles live inside the bottom bar's "Quick settings" dialog,
        # unlike the desktop navigation which renders them inline.
        # MUI tooltips expose their title as the child's aria-label; upstream icon
        # SVGs carry no data-testid in the production bundle.
        quick_settings = page.get_by_role(
            "button", name=re.compile(r"^(快捷设置|Quick settings)$")
        )
        expect(quick_settings).to_be_visible()
        quick_settings.click()
        bubble_toggle = page.locator('[data-reader-magnifier-mode="bubble"]')
        expect(bubble_toggle).to_be_visible()
        bubble_toggle.click()
        expect(bubble_toggle).to_have_attribute("aria-pressed", "true")
        # Close the quick-settings dialog first; Escape may also dismiss the overlay.
        page.keyboard.press("Escape")
        expect(page.get_by_role("dialog")).not_to_be_visible()
        if page.get_by_text("Volume 01.cbz").first.is_visible():
            page.touchscreen.tap(195, 422)
        expect(page.get_by_text("Volume 01.cbz").first).not_to_be_visible()

        deadline = time.monotonic() + 10
        while True:
            settings = call("GET", "/api/v1/client-settings/user/list")
            series_raw = (settings.get(series_setting) or {}).get("value") or "{}"
            series_meta = json.loads(series_raw)
            stored = series_meta.get("webUI_bubbleMagnifier")
            if isinstance(stored, str):
                stored = json.loads(stored or "null")
            if isinstance(stored, dict) and stored.get("enabled") is True:
                break
            assert time.monotonic() < deadline, f"bubble magnifier was not persisted per series: {stored}"
            page.wait_for_timeout(100)
        global_meta = json.loads((settings.get(GLOBAL_SETTING) or {}).get("value") or "{}")
        assert "webUI_bubbleMagnifier" not in global_meta, (
            f"bubble magnifier leaked into global settings: {global_meta}"
        )

        # 2. Tapping page 1 bubble #1 opens the magnifier without paging or opening the overlay.
        page.wait_for_function(
            """() => {
                const img = document.querySelector('img[alt="Page #1"]');
                return !!img && img.complete && img.naturalWidth > 0;
            }""",
            timeout=10000,
        )
        page.wait_for_timeout(200)
        bubble_x, bubble_y = _bubble_client_point(page, "Page #1", 380 / 640, 205 / 900)
        page.touchscreen.tap(bubble_x, bubble_y)
        expect(popup).to_be_visible(timeout=10000)
        expect(page.locator('[data-reader-bubble-source="true"]')).to_be_visible()
        expect_indicator(page, 1, rtl=True, total=4)
        expect(page.get_by_text("Volume 01.cbz").first).not_to_be_visible()

        # Backdrop edge tap closes the popup and must not flip the page.
        popup_box = popup.bounding_box()
        close_x, close_y = 20, 20
        if popup_box and (
            popup_box["x"] <= close_x <= popup_box["x"] + popup_box["width"]
            and popup_box["y"] <= close_y <= popup_box["y"] + popup_box["height"]
        ):
            close_x, close_y = 370, 20
        page.touchscreen.tap(close_x, close_y)
        expect(popup).not_to_be_visible()
        expect_indicator(page, 1, rtl=True, total=4)

        # 3a. 4A blank-area pass-through: long press at a blank spot must NOT open a synthetic popup.
        blank_x, blank_y = _bubble_client_point(
            page, "Page #1", BUBBLES_BLANK_POINT[0] / 640, BUBBLES_BLANK_POINT[1] / 900,
        )
        long_press(blank_x, blank_y)
        page.wait_for_timeout(350)
        expect(popup).not_to_be_visible()
        expect_indicator(page, 1, rtl=True, total=4)

        # 3b. Long press on a real bubble opens the local magnifier, survives release, and blocks swipes.
        bubble_x, bubble_y = _bubble_client_point(page, "Page #1", 380 / 640, 205 / 900)
        long_press(bubble_x, bubble_y)
        page.wait_for_timeout(200)
        expect(popup).to_be_visible(timeout=10000)
        expect(popup.get_by_text("局部", exact=False).first).to_be_visible()
        expect_indicator(page, 1, rtl=True, total=4)
        expect(page.get_by_text("Volume 01.cbz").first).not_to_be_visible()

        dispatch_swipe(page, cdp, 80, 422, 200, 422)
        page.wait_for_timeout(150)
        expect_indicator(page, 1, rtl=True, total=4)
        expect(popup).to_be_visible()

        page.locator('[aria-label="关闭气泡放大"]').click()
        expect(popup).not_to_be_visible()
        page.wait_for_timeout(1000)

        dispatch_swipe(page, cdp, 80, 422, 200, 422)
        expect_indicator(page, 2, rtl=True, total=4)
        dispatch_swipe(page, cdp, 280, 422, 160, 422)
        expect_indicator(page, 1, rtl=True, total=4)

        # 4. A normal swipe moves past the long-press threshold and must not open the popup.
        dispatch_swipe(page, cdp, 80, 422, 200, 422)
        expect_indicator(page, 2, rtl=True, total=4)
        expect(popup).not_to_be_visible()
        dispatch_swipe(page, cdp, 280, 422, 160, 422)
        expect_indicator(page, 1, rtl=True, total=4)

        # 5. Pinch-zoom (visualViewport.scale > 1) shields both tap and long-press bubble triggers.
        page.evaluate("""() => {
            Object.defineProperty(window, 'visualViewport', {
                configurable: true,
                value: { scale: 1.5, width: 390, height: 844, offsetLeft: 0, offsetTop: 0 },
            });
        }""")
        bubble_x, bubble_y = _bubble_client_point(page, "Page #1", 380 / 640, 205 / 900)
        page.touchscreen.tap(bubble_x, bubble_y)
        page.wait_for_timeout(300)
        expect(popup).not_to_be_visible()

        long_press(bubble_x, bubble_y)
        page.wait_for_timeout(300)
        expect(popup).not_to_be_visible()
        # The zoomed tap falls through to the reader's tap zones, which can open
        # the overlay (whose progress bar renders current/total as separate
        # nodes). Assert the actual page image so this check is independent of
        # overlay visibility.
        expect(page.get_by_role("img", name="Page #1", exact=True)).to_be_visible()

        # 6. Mobile free loupe mode ('loupe'): fast swipes still turn pages, long-press drags loupe, two-finger cancels.
        page.evaluate("""() => {
            Object.defineProperty(window, 'visualViewport', {
                configurable: true,
                value: { scale: 1, width: 390, height: 844, offsetLeft: 0, offsetTop: 0 },
            });
        }""")
        bubble_setting_toggle(json.dumps({"magnifierMode": "loupe", "enabled": False, "freeLoupeZoom": 2.2}))
        page.goto(entry_url)
        expect(page.get_by_role("img", name="Page #1", exact=True)).to_be_visible()
        expect_indicator(page, 1, rtl=True, total=4)
        page.wait_for_timeout(200)

        # Normal horizontal swipe turns pages cleanly without opening free loupe.
        dispatch_swipe(page, cdp, 80, 422, 200, 422)
        expect_indicator(page, 2, rtl=True, total=4)
        expect(page.locator('[data-reader-free-loupe="true"]')).to_have_count(0)
        dispatch_swipe(page, cdp, 280, 422, 160, 422)
        expect_indicator(page, 1, rtl=True, total=4)

        # Single-finger long-press (~420ms) activates loupe above finger; two-finger touch cancels immediately.
        mid_x, mid_y = _bubble_client_point(page, "Page #1", 320 / 640, 480 / 900)
        page.evaluate(
            """({ x, y }) => {
""" + _DOM_TOUCH_DISPATCH_HELPER_JS + """
                const target = document.querySelector('img[alt="Page #1"]');
                if (!target) throw new Error('missing Page #1 image');
                window.__swipeLoupeDispatch = (type, active, changed) => {
                    dispatchSyntheticTouch(target, type, active, changed);
                };
                window.__swipeLoupeDispatch('touchstart', [{ id: 1, x, y }], [{ id: 1, x, y }]);
            }""",
            {"x": mid_x, "y": mid_y},
        )
        page.wait_for_timeout(440)
        loupe = page.locator('[data-reader-free-loupe="true"]')
        expect(loupe).to_be_visible(timeout=5000)
        loupe_box = loupe.bounding_box()
        assert loupe_box and loupe_box["y"] + loupe_box["height"] < mid_y, (
            f"mobile swipe loupe must sit above finger y={mid_y}, got {loupe_box}"
        )
        # Drag while active must NOT flip page.
        page.evaluate(
            """({ x, y }) => {
                window.__swipeLoupeDispatch('touchmove', [{ id: 1, x: x + 90, y }], [{ id: 1, x: x + 90, y }]);
            }""",
            {"x": mid_x, "y": mid_y},
        )
        page.wait_for_timeout(100)
        expect_indicator(page, 1, rtl=True, total=4)
        # Second finger immediately cancels loupe.
        page.evaluate(
            """({ x, y }) => {
                window.__swipeLoupeDispatch(
                    'touchstart',
                    [{ id: 1, x: x + 90, y }, { id: 2, x: x + 30, y: y + 40 }],
                    [{ id: 2, x: x + 30, y: y + 40 }]
                );
            }""",
            {"x": mid_x, "y": mid_y},
        )
        expect(loupe).to_have_count(0, timeout=4000)
        page.evaluate(
            """({ x, y }) => {
                window.__swipeLoupeDispatch('touchend', [], [{ id: 1, x: x + 90, y }, { id: 2, x: x + 30, y: y + 40 }]);
                delete window.__swipeLoupeDispatch;
            }""",
            {"x": mid_x, "y": mid_y},
        )

        assert not errors, errors
    finally:
        try:
            bubble_setting_toggle(None)
            call("PATCH", "/api/v1/client-settings/user", {
                GLOBAL_SETTING: {"changes": {"webUI_bubbleMagnifier": None}},
            })
        finally:
            context.close()


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("server", type=Path, help="Go server binary embedding the freshly built reader")
    args = parser.parse_args()
    with tempfile.TemporaryDirectory(prefix="reader-swipe-e2e-") as directory, sync_playwright() as playwright:
        root = Path(directory)
        with temporary_server(args.server.resolve(), root) as origin:
            browser_name, browser = launch_e2e_browser(playwright)
            setup_ctx = browser.new_context(base_url=origin, viewport={"width": 390, "height": 844})
            call, series, books = setup_fixture(setup_ctx, origin, root / "comic")
            storage_state = setup_ctx.storage_state()

            run_mobile_tests(browser, origin, storage_state, call, series, books, browser_name=browser_name)
            print("PASS mobile default bottom bar, RTL/LTR swipe, click guard, volume transition, zoom/overflow guards, and override")
            run_double_page_and_webtoon_tests(browser, origin, storage_state, call, series, books, browser_name=browser_name)
            print("PASS double-page spread swipe and webtoon no-op guard")
            run_bubble_gesture_tests(browser, origin, storage_state, call, series, books, browser_name=browser_name)
            print("PASS mobile bubble toggle, tap/long-press magnifier, gesture suppression, and pinch shield")
            setup_ctx.close()
            browser.close()


if __name__ == "__main__":
    main()
