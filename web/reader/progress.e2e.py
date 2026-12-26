"""Run against a freshly embedded Go server: python progress.e2e.py /path/to/server."""

import argparse
from collections import Counter
import json
import os
from pathlib import Path
import re
import subprocess
import sys
import tempfile
import time
from urllib.parse import parse_qs, urlsplit

from playwright.sync_api import Error as PlaywrightError, expect, sync_playwright

_READER_DIR = str(Path(__file__).resolve().parent)
if _READER_DIR not in sys.path:
    sys.path.insert(0, _READER_DIR)

from e2e_harness import (
    GLOBAL_SETTING,
    PAGE_COUNT,
    PAGE_NUMBER,
    ReaderFixture,
    SUPPORTED_E2E_BROWSERS,
    ViewerWatch,
    bubble_magnifier_baked_levels_invert_override_src,
    bubble_magnifier_interactions_and_modes,
    bubble_magnifier_no_wasm_simd_hidden_and_zero_fetch,
    ensure_reader_overlay_visible,
    expect_page,
    launch_e2e_browser,
    press_chapter_hotkey,
    reader_page,
    refresh,
    temporary_server,
    turn_to,
    visibility,
    wait_saved,
)


_TRANSIENT_RELOAD_ERROR_TOKENS = (
    "execution context was destroyed",
    "frame was detached",
    "navigation interrupted",
    "interrupted by another navigation",
    "ns_error_unexpected",
    "load failed",
    "cancelled",
    "canceled",
)


def reload_settled(
    page,
    *,
    wait_until="domcontentloaded",
    settle_timeout_ms=500,
    settle_pause_ms=80,
    retries=2,
):
    """Settle in-flight requests/microtasks before reloading to avoid WebKitGTK unload races."""
    if settle_timeout_ms > 0:
        try:
            page.wait_for_load_state("networkidle", timeout=settle_timeout_ms)
        except PlaywrightError:
            pass
    try:
        page.evaluate(
            "() => { delete document.hidden; delete document.visibilityState; return new Promise((resolve) => requestAnimationFrame(() => setTimeout(resolve, 0))); }"
        )
    except PlaywrightError:
        pass
    if settle_pause_ms > 0:
        page.wait_for_timeout(settle_pause_ms)

    last_exc = None
    for attempt in range(retries + 1):
        try:
            response = page.reload(wait_until=wait_until)
            try:
                page.wait_for_load_state("domcontentloaded", timeout=5000)
            except PlaywrightError:
                pass
            return response
        except PlaywrightError as exc:
            msg = str(exc).lower()
            is_transient = any(token in msg for token in _TRANSIENT_RELOAD_ERROR_TOKENS)
            if not is_transient or attempt >= retries:
                raise
            last_exc = exc
            page.wait_for_timeout(150)
    if last_exc is not None:
        raise last_exc


def parallel_startup(fixture):
    _, book, third, _ = fixture.books("Startup")
    series = f"/api/v1/series/{book['seriesId']}"
    base = f"/api/v1/books/{book['id']}"
    first_page = base + "/pages/3"
    api_paths = {
        "/api/v2/users/me", "/api/v1/client-settings/user/list", series, base,
        base + "/pages", first_page,
    }
    neighbor_paths = {base + "/previous", base + "/next"}
    with reader_page(fixture) as page:
        held, neighbors, full_list, requests = {}, {}, [], []
        chunks = set()

        def hold(route):
            url = urlsplit(route.request.url)
            if url.path in api_paths and url.path not in held:
                held[url.path] = route
            elif url.path in neighbor_paths and url.path not in neighbors:
                neighbors[url.path] = route
            elif url.path == series + "/books" and parse_qs(url.query).get("unpaged") == ["true"]:
                full_list.append(route)
            else:
                route.continue_()

        def observe(request):
            url = urlsplit(request.url)
            requests.append(url)
            if url.path.startswith("/reader/assets/"):
                chunks.add(Path(url.path).name.split("-")[0])
                if Path(url.path).name.startswith("zh-Hans-"):
                    chunks.add("zh-Hans")

        page.route("**/api/**", hold)
        page.on("request", observe)
        page.goto(fixture.entry("Startup", book) + "?page=3", wait_until="commit")
        deadline = time.monotonic() + 10
        expected_chunks = {"Reader", "useAppTitle", "zh-Hans"}
        while set(held) != api_paths or not expected_chunks <= chunks:
            assert time.monotonic() < deadline, (api_paths - set(held), expected_chunks - chunks)
            page.wait_for_timeout(20)
        assert not neighbors, f"neighbor prefetches started before /pages settled: {set(neighbors)}"
        assert parse_qs(urlsplit(held[first_page].request.url).query)["updateProgress"] == ["false"]
        for route in held.values():
            route.continue_()
        expect(page.get_by_role("img", name="Page #3", exact=True)).to_be_visible()
        expect_page(page, 3)
        while set(neighbors) != neighbor_paths:
            assert time.monotonic() < deadline, neighbor_paths - set(neighbors)
            page.wait_for_timeout(20)
        for route in neighbors.values():
            route.continue_()
        while len(full_list) < 1:
            assert time.monotonic() < deadline, "full chapter list was not requested after neighbors"
            page.wait_for_timeout(20)
        assert len(full_list) == 1, "full chapter list must be pending when the page renders"
        first_page_requests = [url.query for url in requests if url.path == first_page]
        assert len(first_page_requests) == 1, first_page_requests
        assert sum(url.path == base + "/pages" for url in requests) == 1, "eager page list was fetched twice"

        press_chapter_hotkey(
            page,
            ".",
            re.compile(rf"/reader/series/{re.escape(book['seriesId'])}/book/{re.escape(third['id'])}$"),
        )
        expect_page(page, 1)
        expect(page.get_by_role("img", name="Page #1", exact=True)).to_be_visible()
        with page.expect_response(lambda response: urlsplit(response.url).path == series + "/books"):
            full_list.pop().continue_()
        # The fourth volume was outside the seed and is now available to the mounted viewer.
        chapter_select = page.locator('[aria-labelledby="reader-nav-bar-desktop-chapter-select"]')
        ensure_reader_overlay_visible(page, chapter_select, click_xy=(550, 400))
        expect(chapter_select).to_contain_text(third["name"])
        chapter_select.click()
        expect(page.get_by_text("Volume 04.cbz", exact=True)).to_be_visible()
        expect_page(page, 1)
    print("PASS parallel reader chunks and REST boot, one speculative image GET, and reading/navigation before the full chapter list")


def paged_switch(fixture):
    book, = fixture.books("Paged")
    uid = fixture.call("GET", "/api/v2/users/me")["id"]
    image_path = re.compile(rf"/api/v1/books/{re.escape(book['id'])}/pages/(\d+)")
    with reader_page(fixture) as page:
        page_reqs, page_resps = [], []
        user_context_seen = False

        def observe_request(request):
            url = urlsplit(request.url)
            match = image_path.fullmatch(url.path)
            if match:
                page_reqs.append((int(match[1]), parse_qs(url.query, keep_blank_values=True), user_context_seen,
                                  request.headers.get("x-fk115-reader-boot")))

        def observe_response(response):
            nonlocal user_context_seen
            url = urlsplit(response.url)
            if url.path == "/api/v2/users/me" and response.ok:
                user_context_seen = True
            match = image_path.fullmatch(url.path)
            if match:
                page_resps.append((int(match[1]), parse_qs(url.query, keep_blank_values=True),
                                   response.headers.get("cache-control")))

        page.on("request", observe_request)
        page.on("response", observe_response)
        page.goto(fixture.entry("Paged", book) + "?page=1")
        expect_page(page, 1)
        wait_saved(page, fixture, book, 1, 6)
        expect(page.get_by_role("img", name="Page #6", exact=True)).to_be_visible()
        watch = ViewerWatch(page)
        for _ in range(3):
            visibility(page, True)
            refresh(page)
            expect_page(page, 6)
            fixture.assert_saved(book, 6)
        refresh(page, "pageshow")
        refresh(page, "online")

        # A changed setting should reach the mounted reader through the Apollo cache.
        fixture.settings({"webUI_shouldShowPageNumber": "false"})
        refresh(page)
        expect(page.get_by_text(PAGE_NUMBER)).to_have_count(0)
        series_setting = f"webui.reader.series.{fixture.series['Paged']}"
        fixture.settings({"webUI_shouldShowPageNumber": "true"})
        fixture.settings({"webUI_readingDirection": "1"}, series_setting)
        refresh(page)
        expect(page.get_by_text(f"{PAGE_COUNT}/6", exact=True).last).to_be_visible()
        fixture.settings({"webUI_readingDirection": None}, series_setting)
        refresh(page)
        expect_page(page, 6)
        watch.assert_stable()
        fixture.assert_saved(book, 6)
        assert user_context_seen
        # The initial speculative fetch starts before identity resolves in JS (`"u"` omitted and
        # `X-FK115-Reader-Boot: 1` set) and supplies a Blob to the viewer. Note: without `page.route`
        # holding `/api/v2/users/me`, loopback `/users/me` can respond on the wire in <1ms so Playwright's
        # `response` event (especially over Firefox Juggler IPC) may arrive before `request` for `/pages/1`
        # or before `resp.json()` settles `currentUserId` in JS; `"u" not in query` + `boot == "1"` +
        # `private, no-store` deterministically prove pre-identity boot dispatch.
        warm_reqs = [(number, query, boot) for number, query, _, boot in page_reqs if "u" not in query]
        assert warm_reqs == [(1, {"updateProgress": ["false"]}, "1")], warm_reqs
        warm_resps = [(number, cache) for number, query, cache in page_resps if "u" not in query]
        assert warm_resps == [(1, "private, no-store")], warm_resps
        assert all(has_user and query["u"] == [uid] for _, query, has_user, _ in page_reqs if "u" in query), page_reqs
        scoped_resps = [(number, query["u"], cache) for number, query, cache in page_resps if "u" in query]
        assert all(user == [uid] and cache == "private, max-age=3600" for _, user, cache in scoped_resps), scoped_resps
        assert set(range(2, 7)) <= {number for number, _, _ in scoped_resps}, scoped_resps

        # Playwright may report cache hits as requests. Count bytes transferred using Resource Timing
        # with normal browser caching enabled (Playwright routing would disable it).
        if fixture.browser_name == "chromium":
            def snapshot_resource_timing():
                entries = page.evaluate("""() => performance.getEntriesByType('resource').map(
                    ({ name, transferSize }) => [new URL(name).pathname, transferSize])""")
                net_transfers, hits = Counter(), Counter()
                for path, size in entries:
                    if match := image_path.fullmatch(path):
                        (net_transfers if size else hits)[int(match[1])] += 1
                return net_transfers, hits

            transfers, cache_hits = snapshot_resource_timing()
            assert all(transfers[number] == 1 for number in range(1, 7)), (transfers, cache_hits, page_reqs, page_resps)
            assert all(count == 1 for count in transfers.values()), (transfers, cache_hits)

            # Verify Page #6 is served purely from Chromium's HTTP cache. Under CI load, Chromium's
            # SimpleCache disk entry commit (or post-visibilitychange img re-sync) can lag by a few
            # milliseconds, causing an immediate `only-if-cached` fetch to throw `TypeError: Failed to fetch`
            # (net::ERR_CACHE_MISS/ERR_CACHE_RACE). Retry within a short bounded window while asserting
            # zero additional network transfers occurred.
            page6_img = page.get_by_role("img", name="Page #6", exact=True)
            cache_deadline = time.monotonic() + 1.5
            cache_probe = None
            cache_attempts = 0
            while True:
                cache_attempts += 1
                cache_probe = page6_img.evaluate(
                    """async img => {
                        const rawAttr = img.getAttribute('src') || '';
                        const src = rawAttr ? img.src : '';
                        const complete = Boolean(img.complete);
                        const naturalWidth = Number(img.naturalWidth || 0);
                        let sameOriginHttp = false;
                        let parsedPathname = '';
                        try {
                            const parsed = new URL(src, window.location.href);
                            parsedPathname = parsed.pathname;
                            sameOriginHttp = (parsed.protocol === 'http:' || parsed.protocol === 'https:')
                                && parsed.origin === window.location.origin;
                        } catch {
                            sameOriginHttp = false;
                        }
                        if (!complete || naturalWidth <= 0 || !rawAttr || !src || !sameOriginHttp) {
                            return { ok: false, stage: 'not-ready', complete, naturalWidth, rawAttr, src, parsedPathname };
                        }
                        try {
                            const response = await fetch(src, { cache: 'only-if-cached', mode: 'same-origin' });
                            return { ok: true, status: response.status, src, parsedPathname };
                        } catch (err) {
                            return {
                                ok: false,
                                stage: 'fetch',
                                src,
                                parsedPathname,
                                errorName: err && err.name ? String(err.name) : '',
                                errorMessage: err && err.message ? String(err.message) : String(err),
                            };
                        }
                    }"""
                )
                if cache_probe["ok"]:
                    break
                transient_miss = (
                    cache_probe["stage"] == "not-ready"
                    or (
                        cache_probe["stage"] == "fetch"
                        and (
                            cache_probe.get("errorName") == "TypeError"
                            or "Failed to fetch" in cache_probe.get("errorMessage", "")
                        )
                    )
                )
                if not transient_miss or time.monotonic() >= cache_deadline:
                    break
                page.wait_for_timeout(50)

            assert cache_probe and cache_probe["ok"], (
                f"Page #6 only-if-cached probe failed after {cache_attempts} attempt(s): "
                f"{cache_probe!r}, transfers={dict(transfers)}, cache_hits={dict(cache_hits)}"
            )
            cached_status = cache_probe["status"]
            assert cached_status == 200, (cached_status, cache_probe)
            matched_page = image_path.fullmatch(cache_probe["parsedPathname"])
            assert matched_page and int(matched_page[1]) == 6, cache_probe

            transfers, cache_hits = snapshot_resource_timing()
            assert all(transfers[number] == 1 for number in range(1, 7)), (
                f"Page #6 cache probe triggered network transfer: transfers={dict(transfers)}, "
                f"cache_hits={dict(cache_hits)}, probe={cache_probe!r}"
            )
            assert all(count == 1 for count in transfers.values()), (transfers, cache_hits, cache_probe)
            cache_summary = (
                f"{dict(sorted(transfers.items()))} transfers, "
                f"page 6 cache-only fetch returned {cached_status}"
            )
        else:
            req_counts = Counter(n for n, _, _, _ in page_reqs)
            assert all(req_counts[number] >= 1 for number in range(1, 7)), (req_counts, page_reqs, page_resps)
            print(f"SKIP (chromium-only CDP probe: only-if-cached/transferSize cache check on {fixture.browser_name})")
            cache_summary = f"SKIP (chromium-only cache probe on {fixture.browser_name})"
    print("PASS paged switch and changed global/series settings (page 6, zero index overlays or page-list reloads)")
    print(f"PASS page image cache (page 1 speculative no-store, scoped pages {sorted({n for n, _, _ in scoped_resps})}, "
          f"{dict(sorted(Counter(n for n, _, _, _ in page_reqs).items()))} requests, "
          f"{cache_summary})")


def queued_page_priority(fixture):
    book = fixture.books("Startup")[0]
    fixture.settings({"webUI_imagePreLoadAmount": "12", "webUI_shouldCropBorders": "false"})
    path = re.compile(rf"/api/v1/books/{re.escape(book['id'])}/pages/(\d+)(?:\?|$)")
    with reader_page(fixture) as page:
        held, started, failed = {}, [], []
        hold_images = True

        def hold(route):
            number = int(path.search(route.request.url)[1])
            if not hold_images or number == 1 or number in held:
                route.continue_()
            else:
                started.append(number)
                held[number] = route

        page.route(path, hold)
        page.on("requestfailed", lambda request: failed.append(request.url) if path.search(request.url) else None)
        page.goto(fixture.entry("Startup", book))
        expect(page.get_by_role("img", name="Page #1", exact=True)).to_be_visible()
        deadline = time.monotonic() + 5
        while len(started) < 5:
            assert time.monotonic() < deadline, started
            page.wait_for_timeout(20)
        assert set(started) == set(range(2, 7)), started

        # Pages 7 and 8 are already queued behind the five in-flight images.
        expect(page.locator('img[alt="Page #7"]')).to_have_count(1)
        expect(page.locator('img[alt="Page #8"]')).to_have_count(1)
        turn_to(page, 1, 8)
        assert len(started) == 5 and not failed, (started, failed)

        # Only free one slot. Page 8 should start ahead of page 7, which
        # originally had higher priority, while the other requests stay in flight.
        held[6].continue_()
        deadline = time.monotonic() + 5
        while len(started) == 5:
            assert time.monotonic() < deadline, started
            page.wait_for_timeout(20)
        assert started[5:] == [8] and not failed, (started, failed)
        held[8].continue_()
        expect(page.get_by_role("img", name="Page #8", exact=True)).to_be_visible()
        hold_images = False
        for number, route in held.items():
            if number not in (6, 8):
                route.continue_()
    fixture.settings({"webUI_imagePreLoadAmount": None, "webUI_shouldCropBorders": None})
    print("PASS queued image priority (turn to page 8, then page 8 starts before page 7 as one slot opens)")


def next_volume(fixture):
    first, second = fixture.books("Volumes")
    fixture.call("PATCH", fixture.progress(second), {"page": 6, "completed": False})
    with reader_page(fixture) as page:
        page.goto(fixture.entry("Volumes", first))
        expect_page(page, 1)
        second_url = re.compile(rf"/reader/series/{re.escape(second['seriesId'])}/book/{re.escape(second['id'])}$")
        press_chapter_hotkey(page, ".", second_url)
        expect_page(page, 1)
        # ReaderResumeMode.LAST_READ is 2 in the pinned upstream.
        page.wait_for_function("history.state?.usr?.resumeMode === 2")
        wait_saved(page, fixture, second, 1, 12)
        watch = ViewerWatch(page)
        visibility(page, True)
        refresh(page)
        expect_page(page, 12)
        watch.assert_stable()
        fixture.assert_saved(second, 12)
        # F5 reload on switched chapter stays on canonical /reader/series/.../book/... and retains page 12.
        reload_settled(page)
        expect(page).to_have_url(second_url)
        expect_page(page, 12)
        leaked_map_keys = page.evaluate(
            "() => Object.keys(localStorage).filter((k) => k.startsWith('fk115_reader_series_map_v2'))"
        )
        assert leaked_map_keys == [], leaked_map_keys
    print("PASS next volume (START consumed, page 12, F5 reload preserved, zero index overlays or series map keys)")


def direct_url(fixture):
    book, = fixture.books("Direct")
    fixture.call("PATCH", fixture.progress(book), {"page": 4, "completed": False})
    canonical_re = re.compile(rf"/reader/series/{re.escape(book['seriesId'])}/book/{re.escape(book['id'])}$")
    with reader_page(fixture) as entry:
        entry.goto(fixture.entry("Direct", book))
        expect_page(entry, 4)
        expect(entry).to_have_url(canonical_re)
        direct = entry.url
    with reader_page(fixture) as page:
        # Clear localStorage and plant a stale legacy series map key before cold-opening direct URL.
        page.goto("/")
        page.evaluate("""() => {
            localStorage.clear();
            localStorage.setItem('fk115_reader_series_map_v2', JSON.stringify({ stale: 1 }));
        }""")
        page.add_init_script("window.initialReaderState = history.state?.usr ?? null")
        page.goto(direct)
        expect_page(page, 4)
        expect(page).to_have_url(canonical_re)
        assert page.evaluate("window.initialReaderState === null")
        leaked_map_keys = page.evaluate(
            "() => Object.keys(localStorage).filter((k) => k.startsWith('fk115_reader_series_map_v2'))"
        )
        assert leaked_map_keys == [], leaked_map_keys
        wait_saved(page, fixture, book, 4, 11)
        watch = ViewerWatch(page)
        visibility(page, True)
        refresh(page)
        expect_page(page, 11)
        watch.assert_stable()
        fixture.assert_saved(book, 11)
        # F5 reload after clearing localStorage still opens the exact book & page.
        page.evaluate("() => localStorage.clear()")
        reload_settled(page)
        expect(page).to_have_url(canonical_re)
        expect_page(page, 11)
    # Cold-opening a legacy numeric /reader/manga/.../chapter/... bookmark shows the Chinese guidance card.
    with reader_page(fixture) as legacy_page:
        legacy_page.goto("/reader/manga/999/chapter/1")
        legacy_card = legacy_page.locator('[data-legacy-reader-route-card="true"]')
        expect(legacy_card).to_be_visible(timeout=10000)
        expect(legacy_card.get_by_role("button", name="返回书架")).to_be_visible()
    print("PASS direct canonical URL (clean localStorage boot, F5 reload, zero series map, legacy route card)")


def rapid_webtoon_scroll(fixture):
    book, = fixture.books("Webtoon")
    fixture.settings({"webUI_readingMode": "4"})
    with reader_page(fixture) as page:
        held = []
        writes = []
        responses_seen = []
        progress_path = fixture.progress(book)

        def monitor_response(response):
            request = response.request
            if urlsplit(response.url).path == progress_path and request.method == "PATCH":
                responses_seen.append(request.post_data_json["page"])

        def intercept(route):
            request = route.request
            if request.method != "PATCH":
                route.continue_()
                return
            writes.append(request.post_data_json)
            if len(writes) == 1:
                held.append(route)
            else:
                assert responses_seen == [writes[0]["page"]], responses_seen
                route.continue_()

        page.route(f"**{progress_path}", intercept)
        page.on("response", monitor_response)
        page.goto(fixture.entry("Webtoon", book))
        expect_page(page, 1)
        watch = ViewerWatch(page)
        page.wait_for_function("readerWatch.viewer.scrollHeight > readerWatch.viewer.clientHeight * 15")
        page.evaluate("readerWatch.viewer.scrollTop = readerWatch.viewer.clientHeight * 2")
        for _ in range(100):
            if held:
                break
            page.wait_for_timeout(20)
        assert len(held) == 1 and not fixture.call("GET", progress_path)
        assert writes[0]["page"] < 10, writes

        elapsed = page.evaluate("""() => {
            const start = performance.now();
            const viewer = readerWatch.viewer;
            for (const fraction of [0.15, 0.3, 0.55]) {
                viewer.scrollTop = viewer.scrollHeight * fraction;
                viewer.dispatchEvent(new Event('scroll'));
            }
            Object.defineProperty(document, 'hidden', { configurable: true, value: true });
            document.dispatchEvent(new Event('visibilitychange'));
            return performance.now() - start;
        }""")
        assert elapsed < 500, elapsed
        indicator = page.get_by_text(PAGE_NUMBER).last
        scrolled = int(indicator.inner_text().split("/")[0])
        assert 10 < scrolled < PAGE_COUNT, scrolled
        refresh(page)
        assert len(writes) == 1, writes
        assert fixture.call("GET", progress_path) is None

        with page.expect_response(lambda response: (
            urlsplit(response.url).path == progress_path and response.request.method == "PATCH"
            and response.request.post_data_json["page"] == scrolled
        )) as saved:
            held.pop().continue_()
        assert saved.value.ok
        assert writes == [
            {"page": writes[0]["page"], "completed": False}, {"page": scrolled, "completed": False},
        ], writes
        expect_page(page, scrolled)
        watch.assert_stable()
        fixture.assert_saved(book, scrolled)
    print(f"PASS webtoon scroll ({elapsed:.1f} ms before hide, PATCH pages {writes[0]['page']} then {scrolled})")


def unload_while_patch_in_flight(fixture):
    book, = fixture.books("Direct")
    path = fixture.progress(book)
    fixture.settings({"webUI_readingMode": "0"})
    for drop_keepalive in (False, True):
        fixture.call("PATCH", path, {"page": 1, "completed": False})
        with reader_page(fixture) as page:
            held = []

            def intercept(route):
                request = route.request
                if request.method == "PATCH" and request.post_data_json["page"] == 2:
                    held.append(route)
                else:
                    route.continue_()

            page.goto(fixture.entry("Direct", book))
            expect_page(page, 1)
            page.route(f"**{path}", intercept, times=1)
            with page.expect_request(lambda request: (
                urlsplit(request.url).path == path and request.method == "PATCH"
                and request.post_data_json["page"] == 2
            )):
                turn_to(page, 1, 2)
            deadline = time.monotonic() + 5
            while not held:
                assert time.monotonic() < deadline, "first PATCH did not reach interception"
                page.wait_for_timeout(20)
            assert len(held) == 1
            fixture.assert_saved(book, 1)

            # Observe the actual unload request (both keepalive PATCH on beforeunload
            # and navigator.sendBeacon POST on pagehide). In the second run, simulate
            # losing both during teardown to exercise localStorage replay on reload.
            page.evaluate("""({ path, drop }) => {
                const fetch = window.fetch.bind(window);
                window.fetch = (url, options) => {
                    if (url === path && options?.method === 'PATCH' && JSON.parse(options.body).page === 4) {
                        sessionStorage.setItem('test-unload-keepalive', String(options.keepalive));
                        if (drop) return Promise.reject(new TypeError('Simulated teardown'));
                    }
                    return fetch(url, options);
                };
                if (typeof navigator.sendBeacon === 'function') {
                    const sendBeacon = navigator.sendBeacon.bind(navigator);
                    navigator.sendBeacon = (url, data) => {
                        if (typeof url === 'string' && url.includes(`${path}/beacon?u=`)) {
                            sessionStorage.setItem('test-unload-beacon', 'true');
                            if (drop) return false;
                        }
                        return sendBeacon(url, data);
                    };
                }
            }""", {"path": path, "drop": drop_keepalive})
            turn_to(page, 2, 4)

            if drop_keepalive:
                reload_settled(page, settle_timeout_ms=150)
                expect_page(page, 4)
            else:
                page.evaluate("() => window.location.assign('/health')")
                page.wait_for_url("**/health")
                deadline = time.monotonic() + 5
                while fixture.call("GET", path)["page"] != 4:
                    assert time.monotonic() < deadline, (
                        f"pagehide sendBeacon/keepalive did not persist page 4 on {fixture.browser_name}"
                    )
                    page.wait_for_timeout(20)

            unload_keepalive = page.evaluate("sessionStorage.getItem('test-unload-keepalive')")
            unload_beacon = page.evaluate("sessionStorage.getItem('test-unload-beacon')")
            assert unload_keepalive == "true" or unload_beacon == "true", (
                f"expected keepalive or sendBeacon during unload, got keepalive={unload_keepalive!r} beacon={unload_beacon!r}"
            )
            if drop_keepalive:
                assert unload_beacon == "true", "simulated teardown must exercise pagehide sendBeacon fallback"
            # Release the old intercepted request after the new write was saved.
            # The browser may already have canceled the intercepted request during navigation.
            try:
                held.pop().continue_()
            except PlaywrightError:
                pass
            page.unroute(f"**{path}")
            # Firefox occasionally raises NS_ERROR_UNEXPECTED if goto() races with
            # unwinding an aborted route from the previous document; retry once cleanly.
            try:
                page.goto(fixture.entry("Direct", book))
            except PlaywrightError as exc:
                if "NS_ERROR_UNEXPECTED" not in str(exc):
                    raise
                page.wait_for_timeout(100)
                page.goto(fixture.entry("Direct", book))
            expect_page(page, 4)
            fixture.assert_saved(book, 4)
            rows = fixture.progress_rows(book)
            assert len(rows) == 1 and rows[0][3:5] == (0, 4), rows
            page.wait_for_function("""() => !Object.keys(localStorage)
                .some(key => key.startsWith('fk115_reader_pending_progress_v1:')) &&
                !Object.keys(sessionStorage)
                .some(key => key.startsWith('fk115_reader_pending_progress_v1:'))""")
    print("PASS real navigation with an older PATCH held (pagehide sendBeacon and reload replay both saved page 4)")


def unload_and_incognito(fixture):
    first, second = fixture.books("Volumes")
    fixture.settings({"webUI_readingMode": "0"})
    with reader_page(fixture) as page:
        page.goto(fixture.entry("Volumes", first))
        expect_page(page, 1)
        for number, event in [(2, "beforeunload"), (3, "pagehide")]:
            expected_path = (
                f"{fixture.progress(first)}/beacon" if event == "pagehide" else fixture.progress(first)
            )
            expected_method = "POST" if event == "pagehide" else "PATCH"
            with page.expect_response(lambda response, p=expected_path, m=expected_method: (
                urlsplit(response.url).path == p and response.request.method == m
            )) as saved:
                turn_to(page, number - 1, number)
                page.evaluate("name => window.dispatchEvent(new Event(name))", event)
            assert saved.value.ok
            if event == "pagehide":
                assert parse_qs(urlsplit(saved.value.url).query).get("u"), saved.value.url
            fixture.assert_saved(first, number)

    baseline = fixture.snapshot_progress(first, second)
    with reader_page(fixture) as page:
        image_queries = {book["id"]: [] for book in (first, second)}

        def observe_image(request):
            url = urlsplit(request.url)
            match = re.fullmatch(r"/api/v1/books/([^/]+)/pages/\d+", url.path)
            if match and match[1] in image_queries:
                image_queries[match[1]].append(parse_qs(url.query))

        def assert_incognito_progress():
            actual = fixture.snapshot_progress(first, second)
            assert actual == baseline, (baseline, actual, image_queries)

        page.on("request", observe_image)
        page.goto(fixture.entry("Volumes", first) + "?incognito=1")
        expect_page(page, 3)
        turn_to(page, 3, 5)
        assert_incognito_progress()
        press_chapter_hotkey(
            page,
            ".",
            re.compile(rf"/reader/series/{re.escape(second['seriesId'])}/book/{re.escape(second['id'])}\?incognito=1$"),
        )
        expect_page(page, 1)
        turn_to(page, 1, 3)
        assert_incognito_progress()
        reload_settled(page)
        expect_page(page, 12)
        turn_to(page, 12, PAGE_COUNT)
        visibility(page, True)
        page.evaluate("window.dispatchEvent(new Event('pagehide'))")
        refresh(page)
        assert_incognito_progress()
        for queries in image_queries.values():
            assert queries and all(
                query.get("updateProgress") == ["false"] and query.get("sourceId") == ["komga-local"]
                for query in queries
            ), image_queries

    with reader_page(fixture) as page:
        page.goto(fixture.entry("Volumes", second))
        expect_page(page, 12)
        with page.expect_response(lambda response: (
            urlsplit(response.url).path == fixture.progress(second) and response.request.method == "PATCH"
            and response.request.post_data_json["completed"]
        )) as saved:
            turn_to(page, 12, PAGE_COUNT)
        assert saved.value.ok
        progress = fixture.call("GET", fixture.progress(second))
        assert progress["page"] == PAGE_COUNT and progress["completed"], progress
    print("PASS unload events, incognito across chapter navigation and reload, and final-page completion")


def automatic_reading_direction(fixture):
    def set_direction(series, direction):
        fixture.call("PATCH", f"/api/v1/series/{fixture.series[series]}/metadata", {
            "readingDirection": direction,
        })

    def expect_direction_page(page, number, rtl):
        indicator = f"{PAGE_COUNT}/{number}" if rtl else f"{number}/{PAGE_COUNT}"
        expect(page.get_by_text(indicator, exact=True).last).to_be_visible()

    set_direction("Paged", "LEFT_TO_RIGHT")
    set_direction("Direct", "RIGHT_TO_LEFT")
    set_direction("Volumes", "")
    fixture.settings({"webUI_progressBarPosition": "1"})
    for global_direction, series, rtl in [
        ("1", "Paged", False),
        ("0", "Direct", True),
        ("0", "Volumes", False),
        ("1", "Volumes", True),
    ]:
        fixture.settings({"webUI_readingMode": "0", "webUI_readingDirection": global_direction})
        book = fixture.books(series)[0]
        fixture.call("PATCH", fixture.progress(book), {"page": 3, "completed": False})
        with reader_page(fixture) as page:
            page.goto(fixture.entry(series, book))
            expect_direction_page(page, 3, rtl)
            page.keyboard.press("ArrowLeft" if rtl else "ArrowRight")
            expect_direction_page(page, 4, rtl)
            page.mouse.click(60 if rtl else 1040, 400)
            expect_direction_page(page, 5, rtl)
            page.mouse.move(550, 790)
            current = page.get_by_text("5", exact=True)
            total = page.get_by_text(str(PAGE_COUNT), exact=True)
            expect(current).to_be_visible()
            expect(total).to_be_visible()
            assert (current.bounding_box()["x"] > total.bounding_box()["x"]) == rtl
    print("PASS server LTR/RTL and unset global defaults, including keyboard, tap zones, and progress slider")

    fixture.settings({"webUI_readingMode": "1"})
    for series, rtl in [("Paged", False), ("Direct", True)]:
        book, = fixture.books(series)
        fixture.call("PATCH", fixture.progress(book), {"page": 3, "completed": False})
        with reader_page(fixture) as page:
            page.goto(fixture.entry(series, book))
            first = page.get_by_role("img", name="Page #3", exact=True)
            second = page.get_by_role("img", name="Page #4", exact=True)
            expect(first).to_be_visible()
            expect(second).to_be_visible()
            assert (first.bounding_box()["x"] > second.bounding_box()["x"]) == rtl
    print("PASS LTR/RTL double-page spread ordering")

    series = "Direct"
    book, = fixture.books(series)
    fixture.settings({"webUI_readingMode": "0", "webUI_readingDirection": "1"})
    fixture.call("PATCH", fixture.progress(book), {"page": 3, "completed": False})
    with reader_page(fixture) as page:
        page.goto(fixture.entry(series, book))
        expect_direction_page(page, 3, True)
        series_setting = f"webui.reader.series.{fixture.series[series]}"
        with page.expect_response(lambda response: (
            urlsplit(response.url).path == "/api/v1/client-settings/user"
            and response.request.method == "PATCH"
            and response.request.post_data_json.get(series_setting, {}).get("changes", {}).get("webUI_readingDirection") == "0"
        )) as saved:
            page.keyboard.press("t")  # Toggle reading direction using the reader's default shortcut.
            expect_direction_page(page, 3, False)
        assert saved.value.ok
        reload_settled(page)
        expect_direction_page(page, 3, False)
        page.keyboard.press("ArrowRight")
        expect_direction_page(page, 4, False)
    print("PASS in-reader per-series override takes effect immediately and persists across reload")


def metadata_reading_modes(fixture):
    series = "Webtoon"
    series_path = f"/api/v1/series/{fixture.series[series]}"
    book, = fixture.books(series)
    fixture.settings({
        "webUI_readingMode": "0", "webUI_readingDirection": "0", "webUI_pageGap": "12",
    })
    for direction, page_gap, auto_webtoon in [
        ("RIGHT_TO_LEFT", None, "true"),
        ("VERTICAL", "12px", "true"),
        ("WEBTOON", "0px", "false"),
        ("", "0px", "true"),
    ]:
        fixture.settings({"webUI_shouldUseAutoWebtoonMode": auto_webtoon})
        fixture.call("PATCH", f"{series_path}/metadata", {
            "readingDirection": direction, "readingDirectionLock": False, "tags": ["long strip"],
        })
        fixture.call("PATCH", fixture.progress(book), {"page": 1, "completed": False})
        with reader_page(fixture) as page:
            page.goto(fixture.entry(series, book))
            first = page.get_by_role("img", name="Page #1", exact=True)
            second = page.get_by_role("img", name="Page #2", exact=True)
            expect(first).to_be_visible()
            if page_gap is None:
                expect(second).not_to_be_visible()
                page.keyboard.press("ArrowLeft")
                expect(second).to_be_visible()
                expect(first).not_to_be_visible()
            else:
                expect(second).to_be_visible()
                expect(second).to_have_css("margin-top", page_gap)
    print("PASS unlocked RTL stays paged with long-strip tags and VERTICAL retains spacing while WEBTOON removes it")



def temporary_low_bandwidth(fixture):
    fixture.settings({
        "webUI_readingMode": "0", "webUI_readingDirection": "0",
        "webUI_shouldUseAutoWebtoonMode": "false",
    })
    book, = fixture.books("Bandwidth")
    fixture.call("PATCH", fixture.progress(book), {"page": 1, "completed": False})
    path = f"/api/v1/books/{book['id']}/pages/1"
    original = fixture.api.get(path + "/raw?updateProgress=false")
    assert original.ok and len(original.body()) >= 1572864
    assert "x-fk115-low-bandwidth" not in original.headers

    def is_reduced(response, expected_path):
        url = urlsplit(response.url)
        return url.path == expected_path and parse_qs(url.query).get("low_bw") == ["1"]

    with reader_page(fixture) as page:
        held = []

        def hold_lossless_request(route):
            if parse_qs(urlsplit(route.request.url).query).get("low_bw") == ["1"]:
                route.continue_()
            else:
                held.append(route)

        page2 = path.removesuffix("/1") + "/2"
        next_page_responses = []
        page.on("response", lambda response: next_page_responses.append(response) if is_reduced(response, page2) else None)
        page.route(f"**{path}*", hold_lossless_request)
        page.goto(fixture.entry("Bandwidth", book))
        enable = page.get_by_role("button", name="页面较大，本次临时开启省流模式")
        expect(enable).to_be_visible(timeout=10000)
        expect(page.get_by_role("button", name="忽略", exact=True)).to_be_visible()
        with page.expect_response(lambda response: is_reduced(response, path)) as retried:
            enable.click()
        for route in held:
            try:
                route.abort()
            except PlaywrightError:
                pass  # The reader may already have canceled the old request.
        reduced = retried.value
        assert reduced.ok and reduced.headers["x-fk115-low-bandwidth"] == "1"
        assert len(reduced.body()) < len(original.body())
        expect(page.get_by_role("img", name="Page #1", exact=True)).to_be_visible()
        expect(enable).not_to_be_visible()

        page.keyboard.press("ArrowRight")
        expect(page.get_by_role("img", name="Page #2", exact=True)).to_be_visible()
        assert next_page_responses and next_page_responses[-1].ok

    preference = fixture.call("GET", "/admin/api/me")["preferences"]
    assert preference["lowBandwidthMode"] is None and preference["lowBandwidthEffective"] is False
    print("PASS slow page offers temporary low-bandwidth mode, retries with low_bw=1, and leaves the account preference unset")


def low_bandwidth_reader_settings(fixture):
    settings_path = "/admin/api/settings"
    prefs_path = "/admin/api/me/preferences"
    fixture.call("PUT", settings_path, {"low_bandwidth_policy": "default_on"})
    try:
        with reader_page(fixture) as page:
            page.goto("/reader/settings/reader")
            toggle = page.get_by_role("checkbox", name=re.compile("^省流模式"))
            expect(toggle).to_be_checked()
            expect(toggle).to_be_enabled()
            with page.expect_response(lambda response: (
                urlsplit(response.url).path == prefs_path and response.request.method == "PUT"
            )) as saved:
                toggle.click()
            assert saved.value.ok
            assert saved.value.json()["preferences"]["lowBandwidthMode"] is False
            expect(toggle).not_to_be_checked()

            fixture.call("PUT", settings_path, {"low_bandwidth_policy": "force_on"})
            refresh(page)
            expect(toggle).to_be_checked()
            expect(toggle).to_be_disabled()
            expect(page.get_by_text("管理员已全服强制开启省流模式", exact=True)).to_be_visible()
    finally:
        fixture.call("PUT", settings_path, {"low_bandwidth_policy": "off"})
        fixture.call("PUT", prefs_path, {"clearLowBandwidthMode": True})
    print("PASS reader settings save a personal override and refresh the forced policy on visibility")


def epub_rtl_comic_direction(fixture):
    vol1, vol2 = fixture.books("EpubComic")
    # Global default is LTR ("0") so the cold RTL EPUB must prove it overrides via X-FK115-Reading-Direction.
    fixture.settings({
        "webUI_readingMode": "0",
        "webUI_readingDirection": "0",
        "webUI_progressBarPosition": "1",
    })
    series_key = f"webui.reader.series.{fixture.series['EpubComic']}"
    with reader_page(fixture) as page:
        page.goto(fixture.entry("EpubComic", vol1))
        expect(page.get_by_role("img", name="Page #1", exact=True)).to_be_visible()
        # RTL displays total/current (5/1) and advances forward on ArrowLeft.
        expect(page.get_by_text("5/1", exact=True).last).to_be_visible()
        page.keyboard.press("ArrowLeft")
        expect(page.get_by_text("5/2", exact=True).last).to_be_visible()
        expect(page.get_by_role("img", name="Page #2", exact=True)).to_be_visible()

        # In RTL mode, ',' advances to the next chapter; Vol 2 (LTR EPUB) flips back to LTR (1/5).
        press_chapter_hotkey(
            page,
            ",",
            re.compile(rf"/reader/series/{re.escape(vol2['seriesId'])}/book/{re.escape(vol2['id'])}$"),
        )
        expect(page.get_by_role("img", name="Page #1", exact=True)).to_be_visible()
        expect(page.get_by_text("1/5", exact=True).last).to_be_visible()
        page.keyboard.press("ArrowRight")
        expect(page.get_by_text("2/5", exact=True).last).to_be_visible()

    saved_settings = fixture.call("GET", "/api/v1/client-settings/user/list")
    series_meta = json.loads(saved_settings.get(series_key, {}).get("value", "{}"))
    assert "webUI_readingDirection" not in series_meta, (
        f"EPUB hint must not persist per-series manual override: {series_meta}"
    )
    print("PASS cold RTL comic EPUB applies RTL direction immediately, switches to LTR on Vol 2, and leaves series override unset")


def epub_reflow_card_and_skip_next(fixture):
    vol1, vol2, vol3 = fixture.books("EpubMixed")
    series_id = fixture.series["EpubMixed"]
    fixture.settings({
        "webUI_readingMode": "0",
        "webUI_readingDirection": "0",
        "webUI_progressBarPosition": "1",
    })
    with reader_page(fixture) as page:
        # 1. Start on comic Vol 1, advance into interleaved reflow light novel Vol 2, then skip to Vol 3.
        page.goto(fixture.entry("EpubMixed", vol1))
        expect(page.get_by_text("1/4", exact=True).last).to_be_visible()
        press_chapter_hotkey(
            page,
            ".",
            re.compile(rf"/reader/series/{re.escape(vol2['seriesId'])}/book/{re.escape(vol2['id'])}$"),
        )

        card = page.locator('[data-epub-error-card="EPUB_REFLOW_UNSUPPORTED"]')
        expect(card).to_be_visible(timeout=10000)
        expect(card.get_by_text("该文件为文字排版型 EPUB，不支持漫画按页阅读")).to_be_visible()
        dl_link = card.get_by_role("link", name="下载原 EPUB")
        expect(dl_link).to_be_visible()
        assert dl_link.get_attribute("href") == f"/api/v1/books/{vol2['id']}/file"
        assert dl_link.get_attribute("download") is not None
        skip_btn = card.get_by_role("button", name="跳过此卷，阅读下一卷")
        expect(skip_btn).to_be_visible()
        expect(card.get_by_role("button", name="返回详情页")).to_be_visible()

        skip_btn.click()
        expect(page).to_have_url(
            re.compile(rf"/reader/series/{re.escape(vol3['seriesId'])}/book/{re.escape(vol3['id'])}$")
        )
        expect(page.get_by_role("img", name="Page #1", exact=True)).to_be_visible()
        expect(page.get_by_text("1/4", exact=True).last).to_be_visible()

    with reader_page(fixture) as page:
        # 2. Direct open of reflow Vol 2 from series detail page -> click "返回详情页" -> detail shows EPUB · 文本 + 下载 EPUB.
        page.goto(f"/series/{series_id}")
        vol2_row = page.locator(f'[data-book-row="{vol2["id"]}"]')
        expect(vol2_row).to_be_visible(timeout=10000)
        expect(vol2_row.get_by_text("EPUB · 文本")).to_be_visible()
        expect(vol2_row.get_by_role("link", name="下载 EPUB")).to_be_visible()

        page.goto(fixture.entry("EpubMixed", vol2))
        card = page.locator('[data-epub-error-card="EPUB_REFLOW_UNSUPPORTED"]')
        expect(card).to_be_visible(timeout=10000)
        card.get_by_role("button", name="返回详情页").click()
        expect(page).to_have_url(re.compile(rf"/series/{re.escape(series_id)}$"))
        expect(page.locator(f'[data-book-row="{vol2["id"]}"]').get_by_text("EPUB · 文本")).to_be_visible()
    print("PASS reflow EPUB shows Chinese friendly card with download/skip/exit, skips cleanly to Vol 3, and returns to refreshed detail")


def mobile_autocrop_singleflight_and_low_bw_cache_isolation(fixture):
    book, = fixture.books("Bordered")
    prefs_path = "/admin/api/me/preferences"
    image_path = re.compile(rf"/api/v1/books/{re.escape(book['id'])}/pages/(\d+)")
    fixture.settings({
        "webUI_readingMode": "0",
        "webUI_readingDirection": "0",
        "webUI_shouldUseAutoWebtoonMode": "false",
        "webUI_shouldCropBorders": None,
        "webUI_imagePreLoadAmount": "2",
    })
    try:
        # 1. Account low-bandwidth ON + mobile (<900px) default auto-crop ON:
        #    every page must transfer ONCE with low_bw=1 (zero 2x duplicate, zero lossless bypass).
        fixture.call("PUT", prefs_path, {"lowBandwidthMode": True})
        fixture.call("PATCH", fixture.progress(book), {"page": 1, "completed": False})
        with reader_page(fixture) as page:
            page.set_viewport_size({"width": 390, "height": 844})
            reqs, resps = [], []

            def on_req(request):
                url = urlsplit(request.url)
                if match := image_path.fullmatch(url.path):
                    reqs.append((int(match[1]), parse_qs(url.query, keep_blank_values=True)))

            def on_resp(response):
                url = urlsplit(response.url)
                if match := image_path.fullmatch(url.path):
                    resps.append((
                        int(match[1]),
                        parse_qs(url.query, keep_blank_values=True),
                        response.headers.get("x-fk115-low-bandwidth"),
                        response.headers.get("content-type"),
                        response.headers.get("cache-control"),
                    ))

            page.on("request", on_req)
            page.on("response", on_resp)
            page.goto(fixture.entry("Bordered", book))
            expect(page.get_by_role("img", name="Page #1", exact=True)).to_be_visible()
            page.wait_for_function(
                """() => {
                    const img = document.querySelector('img[alt="Page #1"]');
                    return Boolean(img && img.src.startsWith('blob:') && img.naturalWidth > 0);
                }""",
                timeout=10000,
            )
            page.keyboard.press("ArrowRight")
            expect(page.get_by_role("img", name="Page #2", exact=True)).to_be_visible()
            page.wait_for_function(
                """() => {
                    const img = document.querySelector('img[alt="Page #2"]');
                    return Boolean(img && img.src.startsWith('blob:') && img.naturalWidth > 0);
                }""",
                timeout=10000,
            )
            assert reqs and all(q.get("low_bw") == ["1"] for _, q in reqs), (
                f"mobile auto-crop bypassed low_bw=1: {reqs}"
            )
            assert all(hdr == "1" and cc == "private, max-age=3600" for _, _, hdr, _, cc in resps), resps
            timing = page.evaluate("""() => performance.getEntriesByType('resource').map(
                ({ name, transferSize }) => [new URL(name).pathname, transferSize])""")
            transfers = Counter()
            for path_str, size in timing:
                if (match := image_path.fullmatch(path_str)) and size > 0:
                    transfers[int(match[1])] += 1
            if fixture.browser_name == "chromium":
                assert transfers[1] == 1 and transfers[2] == 1, (
                    f"mobile auto-crop caused duplicate transfers: {transfers}, reqs={reqs}"
                )
            else:
                req_counts = Counter(n for n, _ in reqs)
                assert req_counts[1] == 1 and req_counts[2] == 1, (
                    f"mobile auto-crop caused duplicate requests on {fixture.browser_name}: {req_counts}, reqs={reqs}"
                )
                assert transfers[1] <= 1 and transfers[2] <= 1, (
                    f"mobile auto-crop caused duplicate transfers on {fixture.browser_name}: {transfers}, reqs={reqs}"
                )

        # 2. Toggle account low-bandwidth OFF and immediately reopen in the SAME BrowserContext:
        #    must NOT hit the 1-hour low_bw=1 cached images; must fetch lossless PNGs without low_bw.
        fixture.call("PUT", prefs_path, {"lowBandwidthMode": False})
        fixture.call("PATCH", fixture.progress(book), {"page": 1, "completed": False})
        with reader_page(fixture) as page:
            page.set_viewport_size({"width": 390, "height": 844})
            lossless_resps = []

            def on_resp(response):
                url = urlsplit(response.url)
                if match := image_path.fullmatch(url.path):
                    lossless_resps.append((
                        int(match[1]),
                        parse_qs(url.query, keep_blank_values=True),
                        response.headers.get("x-fk115-low-bandwidth"),
                        response.headers.get("content-type"),
                    ))

            page.on("response", on_resp)
            page.goto(fixture.entry("Bordered", book))
            expect(page.get_by_role("img", name="Page #1", exact=True)).to_be_visible()
            page.wait_for_function(
                """() => {
                    const img = document.querySelector('img[alt="Page #1"]');
                    return Boolean(img && img.src.startsWith('blob:') && img.naturalWidth > 0);
                }""",
                timeout=10000,
            )
            p1_resps = [r for r in lossless_resps if r[0] == 1]
            assert p1_resps, lossless_resps
            assert all("low_bw" not in q and hdr is None and ct == "image/png" for _, q, hdr, ct in p1_resps), p1_resps
    finally:
        fixture.call("PUT", prefs_path, {"clearLowBandwidthMode": True})
        fixture.settings({"webUI_imagePreLoadAmount": None, "webUI_shouldCropBorders": None})
    print("PASS mobile auto-crop singleflight (1 transfer/page, zero low_bw bypass, zero 1h stale quality collision)")


def mobile_temp_low_bw_and_settings_clear(fixture):
    book, = fixture.books("Bandwidth")
    prefs_path = "/admin/api/me/preferences"
    fixture.settings({
        "webUI_readingMode": "0",
        "webUI_readingDirection": "0",
        "webUI_shouldUseAutoWebtoonMode": "false",
        "webUI_shouldCropBorders": None,
    })
    fixture.call("PATCH", fixture.progress(book), {"page": 1, "completed": False})
    p1_path = f"/api/v1/books/{book['id']}/pages/1"
    p2_path = f"/api/v1/books/{book['id']}/pages/2"
    p1_or_p2 = re.compile(rf"/api/v1/books/{re.escape(book['id'])}/pages/[12](?:\?|$)")
    try:
        with reader_page(fixture) as page:
            page.set_viewport_size({"width": 390, "height": 844})
            held = []
            p2_reqs = []

            def hold_lossless(route):
                url = urlsplit(route.request.url)
                if parse_qs(url.query).get("low_bw") == ["1"]:
                    route.continue_()
                else:
                    held.append(route)

            page.route(p1_or_p2, hold_lossless)
            page.on("request", lambda req: (
                p2_reqs.append(parse_qs(urlsplit(req.url).query))
                if urlsplit(req.url).path == p2_path else None
            ))
            page.goto(fixture.entry("Bandwidth", book))
            enable = page.get_by_role("button", name="页面较大，本次临时开启省流模式")
            expect(enable).to_be_visible(timeout=10000)
            p2_reqs.clear()
            with page.expect_response(lambda resp: (
                urlsplit(resp.url).path == p1_path and parse_qs(urlsplit(resp.url).query).get("low_bw") == ["1"]
            )):
                enable.click()
            for route in held:
                try:
                    route.abort()
                except PlaywrightError:
                    pass
            held.clear()
            page.unroute(p1_or_p2, hold_lossless)
            expect(page.get_by_role("img", name="Page #1", exact=True)).to_be_visible()

            page.keyboard.press("ArrowRight")
            expect(page.get_by_role("img", name="Page #2", exact=True)).to_be_visible()
            assert p2_reqs and all(q.get("low_bw") == ["1"] for q in p2_reqs), (
                f"mobile auto-crop bypassed temporary low_bw=1 on page 2: {p2_reqs}"
            )
            p2_before = page.locator('img[alt="Page #2"]').get_attribute("src") or ""
            assert "low_bw=1" in p2_before, p2_before

            # Open reader settings and explicitly turn off low-bandwidth:
            # must clear lowBandwidthSession and reload page 2 without low_bw=1.
            settings_btn = page.get_by_role("button", name=re.compile("设置|Settings"))
            ensure_reader_overlay_visible(page, settings_btn, click_xy=(195, 422))
            settings_btn.click()
            behaviour_tab = page.get_by_role("tab", name=re.compile("行为|Behaviour"))
            expect(behaviour_tab).to_be_visible(timeout=5000)
            behaviour_tab.click()
            toggle = page.get_by_role("checkbox", name=re.compile("^省流模式"))
            expect(toggle).to_be_checked(timeout=5000)
            with page.expect_response(lambda resp: (
                urlsplit(resp.url).path == prefs_path and resp.request.method == "PUT"
            )) as pref_saved:
                toggle.click()
            assert pref_saved.value.ok
            expect(toggle).not_to_be_checked()
            page.wait_for_function(
                """() => {
                    const img = document.querySelector('img[alt="Page #2"]');
                    return Boolean(img && img.src.includes('/pages/2') && !img.src.includes('low_bw=1'));
                }""",
                timeout=10000,
            )
    finally:
        fixture.call("PUT", prefs_path, {"clearLowBandwidthMode": True})
        fixture.settings({"webUI_shouldCropBorders": None})
    print("PASS mobile temporary low_bw blocks auto-crop bypass and saving OFF in settings clears lowBandwidthSession")


def manga_filters_moire_levels_and_per_series_scope(fixture):
    fixture.settings({
        "webUI_readingMode": "0",
        "webUI_readingDirection": "0",
        "webUI_shouldUseAutoWebtoonMode": "false",
    })
    book, = fixture.books("Filters")
    series_key = f"webui.reader.series.{fixture.series['Filters']}"
    page1_path = f"/api/v1/books/{book['id']}/pages/1"

    sample_metrics = """async () => {
        const img = document.querySelector('img[alt="Page #1"]');
        if (!img || !img.complete || !img.naturalWidth) return null;
        await img.decode().catch(() => {});
        const w = img.naturalWidth;
        const h = img.naturalHeight;
        // img.decode() 让出事件循环期间，antiMoire 烘焙可能把 img.src 切到新的 blob:，尺寸会短暂归零
        if (!img.complete || !w || !h) return null;
        const canvas = document.createElement('canvas');
        canvas.width = w;
        canvas.height = h;
        const ctx = canvas.getContext('2d', { willReadFrequently: true });
        ctx.drawImage(img, 0, 0, w, h);
        const data = ctx.getImageData(0, 0, w, h).data;
        let colorful = 0;
        let topR = 0;
        let topB = 0;
        let botR = 0;
        let botB = 0;
        let hfEnergy = 0;
        let hfSamples = 0;
        const halfY = Math.floor(h / 2);
        const topStart = Math.max(0, Math.floor(halfY / 2) - 24);
        const topEnd = Math.min(halfY, topStart + 48);
        const botStart = Math.min(h - 1, halfY + Math.floor((h - halfY) / 2) - 24);
        const botEnd = Math.min(h, botStart + 48);
        const x0 = Math.max(0, Math.floor(w / 2) - 48);
        const x1 = Math.min(w, x0 + 96);
        let topCount = 0;
        let botCount = 0;
        let total = 0;
        for (let y = topStart; y < topEnd; y += 1) {
            for (let x = x0; x < x1; x += 1) {
                const i = (y * w + x) * 4;
                const r = data[i];
                const g = data[i + 1];
                const b = data[i + 2];
                total += 1;
                if (Math.abs(r - g) + Math.abs(g - b) > 18) colorful += 1;
                topR += r;
                topB += b;
                topCount += 1;
                if (x + 1 < x1) {
                    const j = (y * w + x + 1) * 4;
                    hfEnergy += Math.abs(r - data[j]);
                    hfSamples += 1;
                }
            }
        }
        for (let y = botStart; y < botEnd; y += 1) {
            for (let x = x0; x < x1; x += 1) {
                const i = (y * w + x) * 4;
                const r = data[i];
                const g = data[i + 1];
                const b = data[i + 2];
                total += 1;
                if (Math.abs(r - g) + Math.abs(g - b) > 18) colorful += 1;
                botR += r;
                botB += b;
                botCount += 1;
            }
        }
        return {
            src: img.currentSrc || img.src,
            width: w,
            height: h,
            colorful,
            total,
            topR: topR / Math.max(1, topCount),
            topB: topB / Math.max(1, topCount),
            botR: botR / Math.max(1, botCount),
            botB: botB / Math.max(1, botCount),
            hf: hfEnergy / Math.max(1, hfSamples),
        };
    }"""

    try:
        with reader_page(fixture) as page:
            page.goto(fixture.entry("Filters", book))
            expect(page.get_by_role("img", name="Page #1", exact=True)).to_be_visible()
            page.wait_for_function(
                """() => {
                    const img = document.querySelector('img[alt="Page #1"]');
                    return Boolean(img && img.complete && img.naturalWidth > 0);
                }"""
            )
            original = page.evaluate(sample_metrics)
            assert original and original["colorful"] > original["total"] // 2, original
            assert original["topR"] > original["botR"] + 60, original
            assert original["botB"] > original["topB"] + 60, original

            quick = page.get_by_role("button", name="一键抗撞网清晰", exact=True)
            ensure_reader_overlay_visible(page, quick, click_xy=(550, 400))
            quick.click()
            expect(page.get_by_role("button", name="抗撞网已开启", exact=True)).to_be_visible()

            deadline = time.monotonic() + 20
            antimoire = None
            while time.monotonic() < deadline:
                antimoire = page.evaluate(sample_metrics)
                if antimoire and antimoire["src"].startswith("blob:") and antimoire["hf"] < original["hf"]:
                    break
                page.wait_for_timeout(100)
            assert antimoire and antimoire["src"].startswith("blob:"), antimoire
            assert antimoire["hf"] < original["hf"], f"expected moire attenuation: before={original} after={antimoire}"
            assert antimoire["topR"] > antimoire["botR"] + 60, f"image inverted vertically: {antimoire}"
            assert antimoire["botB"] > antimoire["topB"] + 60, f"image inverted vertically: {antimoire}"

            page.get_by_role("button", name="调色与抗撞网", exact=True).click()
            preset = page.get_by_role("button", name="黑白漫提纯", exact=True)
            expect(preset).to_be_visible(timeout=5000)
            preset.click()

            deadline = time.monotonic() + 20
            filtered = None
            while time.monotonic() < deadline:
                filtered = page.evaluate(sample_metrics)
                if filtered and filtered["src"].startswith("blob:") and filtered["colorful"] <= 2:
                    break
                page.wait_for_timeout(100)
            assert filtered and filtered["colorful"] <= 2, filtered
            assert filtered["topR"] > filtered["botR"] + 40, f"monochrome inverted vertically: {filtered}"
            timing = page.evaluate("""() => performance.getEntriesByType('resource').map(
                ({ name, transferSize }) => [new URL(name).pathname, transferSize])""")
            transfers = sum(1 for p, size in timing if p == page1_path and size > 0)
            assert transfers <= 1, f"duplicate network transfer during filter bake: transfers={transfers}, timing={timing}"

            deadline = time.monotonic() + 10
            custom = None
            while time.monotonic() < deadline:
                settings = fixture.call("GET", "/api/v1/client-settings/user/list")
                entry = settings.get(series_key)
                meta = json.loads(entry["value"]) if entry else {}
                custom = json.loads(meta.get("webUI_customFilter", "null") or "null")
                if custom:
                    break
                page.wait_for_timeout(100)
            assert custom, "per-series customFilter was not persisted"
            manga_filter = custom["mangaFilter"]
            assert manga_filter["antiMoire"]["enabled"] is True, manga_filter
            assert manga_filter["level"]["enabled"] is True, manga_filter
            assert manga_filter["monochrome"]["enabled"] is True, manga_filter
            global_meta = json.loads(settings.get(GLOBAL_SETTING, {}).get("value", "{}"))
            assert "webUI_customFilter" not in global_meta, global_meta

        paged, = fixture.books("Paged")
        fixture.call("PATCH", fixture.progress(paged), {"page": 1, "completed": False})
        with reader_page(fixture) as page:
            page.goto(fixture.entry("Paged", paged))
            expect(page.get_by_role("img", name="Page #1", exact=True)).to_be_visible()
            page.wait_for_function(
                """() => {
                    const img = document.querySelector('img[alt="Page #1"]');
                    return Boolean(img && img.complete && img.naturalWidth > 0);
                }"""
            )
            other = page.evaluate(sample_metrics)
            assert other and other["colorful"] > other["total"] // 2, other

        settings = fixture.call("GET", "/api/v1/client-settings/user/list")
        paged_entry = settings.get(f"webui.reader.series.{fixture.series['Paged']}")
        paged_meta = json.loads(paged_entry["value"]) if paged_entry else {}
        assert "webUI_customFilter" not in paged_meta, paged_meta
    finally:
        fixture.settings({"webUI_customFilter": None}, key=series_key)
    print("PASS manga filters bake anti-moire/levels/monochrome per series without leaking to global or other series")


def load_status_polling_pause_and_concurrency_cap(fixture):
    book, = fixture.books("Paged")
    fixture.settings({
        "webUI_readingMode": "4",
        "webUI_readingDirection": "0",
        "webUI_shouldUseAutoWebtoonMode": "false",
    })
    fixture.call("PATCH", fixture.progress(book), {"page": 1, "completed": False})
    page_img_re = re.compile(rf"/api/v1/books/{re.escape(book['id'])}/pages/\d+")
    load_status_path = f"/api/v1/books/{book['id']}/load-status"
    try:
        with reader_page(fixture) as page:
            held_imgs = []
            held_polls = []
            polled_pages = []
            in_flight = 0
            max_in_flight = 0

            def hold_img(route):
                if page_img_re.fullmatch(urlsplit(route.request.url).path):
                    held_imgs.append(route)
                else:
                    route.continue_()

            def intercept_poll(route):
                nonlocal in_flight, max_in_flight
                url = urlsplit(route.request.url)
                if url.path != load_status_path:
                    route.continue_()
                    return
                q = parse_qs(url.query)
                if "page" in q:
                    polled_pages.append(int(q["page"][0]))
                in_flight += 1
                max_in_flight = max(max_in_flight, in_flight)
                held_polls.append(route)

            page.route(page_img_re, hold_img)
            page.route(f"**{load_status_path}*", intercept_poll)
            page.goto(fixture.entry("Paged", book))

            # Release 3 sequential poll cycles while multiple webtoon pages are loading simultaneously.
            deadline = time.monotonic() + 8
            completed = 0
            while completed < 3:
                assert time.monotonic() < deadline, (completed, polled_pages, len(held_imgs))
                if held_polls:
                    page.wait_for_timeout(80)
                    assert max_in_flight <= 1, f"concurrent /load-status pollers exceeded 1: {max_in_flight}"
                    route = held_polls.pop(0)
                    in_flight -= 1
                    try:
                        route.fulfill(status=200, content_type="application/json", body=json.dumps({
                            "active": True, "bookId": book["id"], "stage": "downloading",
                            "pageNumber": 1, "bytesLoaded": 100, "bytesTotal": 1000,
                        }))
                    except PlaywrightError:
                        pass
                    completed += 1
                else:
                    page.wait_for_timeout(30)

            assert len(held_imgs) >= 2, f"expected multiple webtoon images loading concurrently, got {len(held_imgs)}"
            assert max_in_flight == 1, f"expected max 1 concurrent /load-status poll, got {max_in_flight}"
            assert polled_pages and all(p == 1 for p in polled_pages), (
                f"expected primary viewport page 1 prioritized for /load-status polling, got {polled_pages}"
            )

            # Hide document -> polling must pause immediately (0 new polls over 900ms).
            visibility(page, True)
            for route in held_polls:
                in_flight -= 1
                try:
                    route.abort()
                except PlaywrightError:
                    pass
            held_polls.clear()
            count_before_hide = len(polled_pages)
            page.wait_for_timeout(900)
            assert len(polled_pages) == count_before_hide and not held_polls, (
                f"/load-status continued polling while document.hidden=true: before={count_before_hide}, after={len(polled_pages)}"
            )

            # Restore visibility -> polling must resume.
            visibility(page, False)
            resume_deadline = time.monotonic() + 5
            while len(polled_pages) == count_before_hide:
                assert time.monotonic() < resume_deadline, "/load-status did not resume after document became visible"
                page.wait_for_timeout(30)

            for route in held_polls + held_imgs:
                try:
                    route.abort()
                except PlaywrightError:
                    pass
    finally:
        fixture.settings({"webUI_readingMode": "0"})
    print("PASS /load-status polling caps concurrency at 1 (primary viewport page), pauses on hidden, and resumes on visible")


def legacy_chromium115_compat(fixture):
    book, = fixture.books("Paged")
    fixture.settings({
        "webUI_readingMode": "0",
        "webUI_readingDirection": "0",
        "webUI_shouldUseAutoWebtoonMode": "false",
        "webUI_shouldShowPageNumber": "true",
    })
    fixture.call("PATCH", fixture.progress(book), {"page": 1, "completed": False})
    with reader_page(fixture) as page:
        page.add_init_script("""(() => {
            delete Object.groupBy;
            delete Object.hasOwn;
            delete AbortSignal.any;
            delete Array.prototype.toSorted;
            delete Array.prototype.toSpliced;
            delete Array.prototype.toReversed;
            delete Array.prototype.findLast;
            window.__legacyChromium115Deleted = {
                groupBy: typeof Object.groupBy,
                hasOwn: typeof Object.hasOwn,
                abortAny: typeof AbortSignal.any,
                toSorted: typeof Array.prototype.toSorted,
                toSpliced: typeof Array.prototype.toSpliced,
                toReversed: typeof Array.prototype.toReversed,
                findLast: typeof Array.prototype.findLast,
            };
        })();""")
        page.goto(fixture.entry("Paged", book) + "?page=1")
        expect_page(page, 1)
        expect(page.get_by_role("img", name="Page #1", exact=True)).to_be_visible()
        turn_to(page, 1, 3)
        expect(page.get_by_role("img", name="Page #3", exact=True)).to_be_visible()

        diag = page.evaluate("""() => {
            const emptyArrKeys = [];
            for (const k in []) emptyArrKeys.push(k);
            const nonEmptyArrKeys = [];
            for (const k in [10, 20]) nonEmptyArrKeys.push(k);
            const strKeys = [];
            for (const k in 'ab') strKeys.push(k);
            const grouped = Object.groupBy([1, 2, 3], (n) => (n % 2 ? 'odd' : 'even'));
            const c = new AbortController();
            c.abort('done');
            const preAborted = AbortSignal.any([c.signal]);
            return {
                deletedBeforePolyfill: window.__legacyChromium115Deleted,
                restored: {
                    groupBy: typeof Object.groupBy,
                    hasOwn: typeof Object.hasOwn,
                    abortAny: typeof AbortSignal.any,
                    toSorted: typeof Array.prototype.toSorted,
                    toSpliced: typeof Array.prototype.toSpliced,
                    toReversed: typeof Array.prototype.toReversed,
                    findLast: typeof Array.prototype.findLast,
                },
                groupByNullProto: Object.getPrototypeOf(grouped) === null,
                preAbortedOk: preAborted.aborted && preAborted.reason === 'done',
                emptyArrKeys,
                nonEmptyArrKeys,
                strKeys,
                nonEnumerableOk: ['toSorted', 'toSpliced', 'toReversed', 'findLast'].every((k) => {
                    const desc = Object.getOwnPropertyDescriptor(Array.prototype, k);
                    return Boolean(desc && desc.enumerable === false && desc.writable && desc.configurable);
                }),
            };
        }""")
        assert all(v == "undefined" for v in diag["deletedBeforePolyfill"].values()), diag
        assert all(v == "function" for v in diag["restored"].values()), diag
        assert diag["groupByNullProto"] is True, diag
        assert diag["preAbortedOk"] is True, diag
        assert diag["emptyArrKeys"] == [], diag
        assert diag["nonEmptyArrKeys"] == ["0", "1"], diag
        assert diag["strKeys"] == ["0", "1"], diag
        assert diag["nonEnumerableOk"] is True, diag
    print("PASS legacy Chromium 115 compat (deleted ES2023/ES2024 APIs polyfilled before module load, paged with zero pageerror and zero for..in pollution)")


def beacon_502_replay_and_cross_device_yield(fixture):
    """Road-2 / Rev44-P1-4 E2E: Beacon 502 keeps draft & replays on return; newer cross-device progress yields silently."""
    (book,) = fixture.books("Direct")
    progress_path = fixture.progress(book)
    fixture.settings({"webUI_readingMode": "0", "webUI_readingDirection": "0"})
    fixture.call("PATCH", progress_path, {"page": 1, "completed": False})

    with reader_page(fixture) as page:
        # Part A: Beacon 502 preserves localStorage draft (beaconQueuedAt stamped) and replays cleanly on return.
        beacon_502_hits = []
        progress_re = re.compile(re.escape(progress_path))

        def fail_progress_502(route):
            req = route.request
            if req.method == "POST" and "/beacon" in req.url:
                beacon_502_hits.append(req.url)
                route.fulfill(status=502, content_type="text/plain", body="Bad Gateway")
                return
            if req.method == "PATCH":
                route.fulfill(status=502, content_type="text/plain", body="Bad Gateway")
                return
            route.continue_()

        try:
            page.goto(fixture.entry("Direct", book))
            expect_page(page, 1)
            fixture.context.route(progress_re, fail_progress_502)

            turn_to(page, 1, 5)
            with page.expect_response(
                lambda resp: (
                    urlsplit(resp.url).path == f"{progress_path}/beacon"
                    and resp.request.method == "POST"
                    and resp.status == 502
                )
            ) as beacon_resp:
                page.evaluate("() => window.dispatchEvent(new Event('pagehide'))")
            assert beacon_resp.value.status == 502
            assert len(beacon_502_hits) >= 1, "expected pagehide sendBeacon POST to hit 502 route"
            page.evaluate("() => window.location.assign('/health')")
            page.wait_for_url("**/health")
            page.wait_for_timeout(150)

            fixture.assert_saved(book, 1)
            draft_after_502 = page.evaluate(
                """(bookId) => {
                    for (const key of Object.keys(localStorage)) {
                        if (!key.startsWith('fk115_reader_pending_progress_v1:')) continue;
                        try {
                            const parsed = JSON.parse(localStorage.getItem(key) || '{}');
                            if (parsed && parsed[bookId]) return parsed[bookId];
                        } catch {}
                    }
                    return null;
                }""",
                book["id"],
            )
            assert draft_after_502 is not None and draft_after_502.get("page") == 5, (
                f"Beacon 502 must preserve localStorage draft for page 5, got {draft_after_502!r}"
            )
            assert (draft_after_502.get("beaconQueuedAt") or 0) > 0, (
                f"Beacon 502 draft must stamp beaconQueuedAt, got {draft_after_502!r}"
            )

            # Unroute 502 and return to reader -> pending draft replays and persists page 5!
            fixture.context.unroute(progress_re, fail_progress_502)
            page.goto(fixture.entry("Direct", book))
            expect_page(page, 5)
            deadline = time.monotonic() + 8
            while fixture.call("GET", progress_path)["page"] != 5:
                assert time.monotonic() < deadline, "preserved Beacon 502 draft did not replay page 5 to server"
                page.wait_for_timeout(80)
            fixture.assert_saved(book, 5)
            page.wait_for_function(
                """(bookId) => {
                    for (const key of Object.keys(localStorage)) {
                        if (!key.startsWith('fk115_reader_pending_progress_v1:')) continue;
                        try {
                            const parsed = JSON.parse(localStorage.getItem(key) || '{}');
                            if (parsed && parsed[bookId]) return false;
                        } catch {}
                    }
                    return true;
                }""",
                arg=book["id"],
                timeout=5000,
            )

            # Part B: Cross-device newer progress (page 10) causes older local draft (page 6) to yield silently with zero rollback.
            fixture.context.route(progress_re, fail_progress_502)
            turn_to(page, 5, 6)
            with page.expect_response(
                lambda resp: (
                    urlsplit(resp.url).path == f"{progress_path}/beacon"
                    and resp.request.method == "POST"
                    and resp.status == 502
                )
            ):
                page.evaluate("() => window.dispatchEvent(new Event('pagehide'))")
            page.evaluate("() => window.location.assign('/health')")
            page.wait_for_url("**/health")
            page.wait_for_timeout(150)
            fixture.context.unroute(progress_re, fail_progress_502)

            fixture.assert_saved(book, 5)
            # Wait > 2s so the second device's server timestamp clearly exceeds PENDING_SERVER_NEWER_TOLERANCE_MS (2000ms).
            page.wait_for_timeout(2400)
            fixture.call("PATCH", progress_path, {"page": 10, "completed": False})
            fixture.assert_saved(book, 10)

            # Re-open on Device 1: stale page-6 draft must yield silently to server page 10 with zero rollback.
            page.goto(fixture.entry("Direct", book))
            expect_page(page, 10)
            page.wait_for_timeout(600)
            fixture.assert_saved(book, 10)
            page.wait_for_function(
                """(bookId) => {
                    for (const key of Object.keys(localStorage)) {
                        if (!key.startsWith('fk115_reader_pending_progress_v1:')) continue;
                        try {
                            const parsed = JSON.parse(localStorage.getItem(key) || '{}');
                            if (parsed && parsed[bookId]) return false;
                        } catch {}
                    }
                    return true;
                }""",
                arg=book["id"],
                timeout=5000,
            )
        finally:
            try:
                fixture.context.unroute(progress_re, fail_progress_502)
            except PlaywrightError:
                pass
    print("PASS Beacon 502 retains & replays draft, and cross-device newer server progress causes stale draft to yield silently")


def _assert_reader_english_typography_and_layout(page, label, scope_selector=None):
    """Verify zero horizontal overflow, zero word-break:break-all / overflow-wrap:anywhere,
    and zero mid-word English line breaks via Range.getClientRects() inside the Web Reader."""
    page.evaluate("() => new Promise(r => requestAnimationFrame(() => requestAnimationFrame(r)))")
    report = page.evaluate(
        """(scopeSel) => {
            const innerWidth = window.innerWidth;
            const docScrollWidth = document.documentElement.scrollWidth;
            const scopeRoot = scopeSel ? document.querySelector(scopeSel) : document;
            const selector = 'button, a, .tab, .badge, .pill, nav a, nav button, [role="tab"], [role="button"], .MuiChip-root, .MuiTab-root';
            const elements = scopeRoot ? Array.from(scopeRoot.querySelectorAll(selector)) : [];
            const violations = [];
            const bareHashes = [];
            let checkedWords = 0;

            const isVisibleEl = (el) => {
                if (!el || !el.isConnected) return false;
                let cur = el;
                while (cur && cur.nodeType === 1) {
                    if (cur.hasAttribute('hidden')) return false;
                    const cs = getComputedStyle(cur);
                    if (cs.display === 'none' || cs.visibility === 'hidden' || cs.visibility === 'collapse') return false;
                    if (parseFloat(cs.opacity || '1') <= 0) return false;
                    cur = cur.parentElement;
                }
                const rect = el.getBoundingClientRect();
                return rect.width >= 2 && rect.height >= 2;
            };

            const isWordBreakForbidden = (cs) => (
                cs.wordBreak === 'break-all' || cs.overflowWrap === 'anywhere'
            );

            for (const el of elements) {
                if (!isVisibleEl(el)) continue;
                const fullText = (el.textContent || '').trim();
                // Detect 6-char bare Lingui compile hashes (contains mix of upper+lower/digit/symbol without spaces).
                if (
                    /^[A-Za-z0-9+/]{6}$/.test(fullText) &&
                    /[A-Z]/.test(fullText) &&
                    /[a-z]/.test(fullText) &&
                    /[0-9+/]/.test(fullText)
                ) {
                    bareHashes.push(fullText);
                }
                if (!/[A-Za-z]{2,}/.test(fullText)) continue;

                const elStyle = getComputedStyle(el);
                if (isWordBreakForbidden(elStyle)) {
                    violations.push({
                        kind: 'forbidden-css-wrap',
                        tag: el.tagName.toLowerCase(),
                        wordBreak: elStyle.wordBreak,
                        overflowWrap: elStyle.overflowWrap,
                        text: fullText.slice(0, 80),
                    });
                }

                const walker = document.createTreeWalker(el, NodeFilter.SHOW_TEXT);
                let textNode;
                while ((textNode = walker.nextNode())) {
                    const parent = textNode.parentElement;
                    if (!parent || !isVisibleEl(parent)) continue;
                    const tagName = parent.tagName ? parent.tagName.toUpperCase() : '';
                    if (tagName === 'SCRIPT' || tagName === 'STYLE' || tagName === 'SVG') continue;
                    const raw = textNode.nodeValue || '';
                    if (!/[A-Za-z]{2,}/.test(raw)) continue;

                    const parentStyle = getComputedStyle(parent);
                    if (isWordBreakForbidden(parentStyle)) {
                        violations.push({
                            kind: 'forbidden-css-wrap-child',
                            tag: parent.tagName.toLowerCase(),
                            wordBreak: parentStyle.wordBreak,
                            overflowWrap: parentStyle.overflowWrap,
                            text: raw.trim().slice(0, 80),
                        });
                    }

                    const wordRe = /[A-Za-z]{2,}/g;
                    let match;
                    while ((match = wordRe.exec(raw)) !== null) {
                        const start = match.index;
                        const end = start + match[0].length;
                        const prevCh = start > 0 ? raw[start - 1] : '';
                        const nextCh = end < raw.length ? raw[end] : '';
                        if (prevCh === '-' || nextCh === '-') continue;
                        checkedWords += 1;
                        const range = document.createRange();
                        range.setStart(textNode, start);
                        range.setEnd(textNode, end);
                        const rects = Array.from(range.getClientRects()).filter(
                            (r) => r.width >= 0.5 && r.height >= 0.5
                        );
                        if (rects.length > 1) {
                            const tops = rects.map((r) => r.top);
                            const spread = Math.max(...tops) - Math.min(...tops);
                            if (spread > 4) {
                                violations.push({
                                    kind: 'mid-word-break',
                                    word: match[0],
                                    tag: el.tagName.toLowerCase(),
                                    topSpread: Number(spread.toFixed(1)),
                                    rectCount: rects.length,
                                    text: fullText.slice(0, 80),
                                });
                            }
                        }
                    }
                }
            }

            const scopeOverflow =
                scopeRoot && scopeRoot !== document && scopeRoot.scrollWidth > scopeRoot.clientWidth + 2
                    ? { scrollWidth: scopeRoot.scrollWidth, clientWidth: scopeRoot.clientWidth }
                    : null;

            return { innerWidth, docScrollWidth, checkedWords, violations, bareHashes, scopeOverflow };
        }""",
        scope_selector,
    )
    assert report["docScrollWidth"] <= report["innerWidth"] + 1, (
        f"{label}: horizontal overflow docScrollWidth={report['docScrollWidth']} > innerWidth={report['innerWidth']}"
    )
    assert report["scopeOverflow"] is None, f"{label}: dialog/scope horizontal overflow: {report['scopeOverflow']}"
    assert not report["bareHashes"], f"{label}: bare 6-char Lingui hash(es) detected: {report['bareHashes']}"
    assert report["checkedWords"] >= 3, f"{label}: expected >= 3 English words checked, got {report}"
    assert not report["violations"], f"{label}: English mid-word break / CSS violations: {report['violations']}"


def bilingual_reader_english_layout_and_no_word_break(fixture):
    """Verify Web Reader English catalog loading, RawLocalStorage persistence, full English host
    settings (Behaviour/General/Filter/Bubble + Global Settings), zero CJK leakage, zero overflow,
    Range.getClientRects() zero English mid-word breaks, and clean restoration to zh-CN."""
    book, = fixture.books("Paged")
    with reader_page(fixture) as page:
        orig_viewport = page.viewport_size or {"width": 1100, "height": 800}
        try:
            # 1. Start on bookshelf, confirm zh-CN default, then switch to 'en'.
            page.goto(fixture.origin)
            expect(page.locator('[data-lang-btn="1"]').first).to_be_visible()
            assert page.evaluate("() => document.documentElement.lang") == "zh-CN"
            page.locator('[data-lang-btn="1"]').first.click()
            page.wait_for_function("() => document.documentElement.lang === 'en'", timeout=5000)
            assert page.evaluate("() => localStorage.getItem('fk115_ui_lang')") == "en"

            # 2. Enter Web Reader and verify en-*.js Lingui catalog loads (NOT zh-Hans-*.js) and
            # RawLocalStorage preserves fk115_ui_lang === 'en' without deletion.
            en_catalog_seen = []
            zh_catalog_seen = []

            def observe_catalog(response):
                url = urlsplit(response.url)
                if not url.path.startswith("/reader/assets/"):
                    return
                name = Path(url.path).name
                cl = int(response.headers.get("content-length") or 0)
                if re.match(r"^en-[^.]+\.js$", name) and (cl == 0 or cl >= 10000):
                    en_catalog_seen.append((name, cl))
                elif re.match(r"^zh-Hans-[^.]+\.js$", name):
                    zh_catalog_seen.append((name, cl))

            page.on("response", observe_catalog)
            page.goto(fixture.entry("Paged", book) + "?page=1")
            expect(page.get_by_role("img", name="Page #1", exact=True)).to_be_visible()
            assert page.evaluate("() => document.documentElement.lang") == "en"
            assert page.evaluate("() => localStorage.getItem('fk115_ui_lang')") == "en"
            assert en_catalog_seen, f"expected en-*.js Lingui catalog chunk to load, saw none"
            assert not zh_catalog_seen, f"zh-Hans catalog must not load in English mode: {zh_catalog_seen}"

            # 3. Open Reader Settings dialog and audit Behaviour, General, Filter, and Bubble tabs.
            settings_btn = page.get_by_role("button", name="Settings")
            ensure_reader_overlay_visible(page, settings_btn, hotkey="m", timeout=10.0)
            settings_btn.click()
            dialog = page.locator('[role="dialog"]').first
            expect(dialog).to_be_visible(timeout=5000)
            expect(dialog).to_contain_text("Global Reader Settings")

            for tab_name, expected_phrases in (
                (
                    "Behaviour",
                    (
                        "Low-Bandwidth Mode",
                        "Show a preview when switching reading modes",
                        "Show a preview when switching tap zone layouts",
                        "Works only over HTTPS or when accessing locally.",
                    ),
                ),
                ("General", ("Read in fullscreen", "Show page number")),
                ("Custom filter", ("Manga Filters & Anti-Moire", "Anti-Moire / Descreen", "Presets", "Pure Anti-Moire")),
                ("Bubble", ("Magnifier", "Magnifier Mode", "Smart Bubble", "Loupe Magnifier")),
            ):
                tab = dialog.get_by_role("tab", name=tab_name, exact=True)
                expect(tab).to_be_visible(timeout=5000)
                tab.click()
                for phrase in expected_phrases:
                    expect(dialog).to_contain_text(phrase, timeout=5000)
                if tab_name == "Bubble":
                    # Also inspect Loupe mode controls and reset back to Off.
                    dialog.locator('[data-reader-magnifier-setting-mode="loupe"]').click()
                    expect(dialog).to_contain_text("Default Zoom", timeout=5000)
                    expect(dialog).to_contain_text("Loupe Size", timeout=5000)
                    expect(dialog).to_contain_text("Desktop Hold Hotkey", timeout=5000)
                    dialog.get_by_role("button", name="Reset", exact=True).click()
                dialog_text = dialog.inner_text()
                assert not re.search(r"[\u4e00-\u9fff]", dialog_text), (
                    f"Residual CJK in English reader {tab_name} tab: {dialog_text!r}"
                )
                _assert_reader_english_typography_and_layout(
                    page, f"Reader desktop {tab_name}", scope_selector='[role="dialog"]'
                )

            # 4. Narrow 360x800 mobile viewport check on Custom filter & Bubble tabs inside the dialog.
            page.set_viewport_size({"width": 360, "height": 800})
            for tab_name in ("Custom filter", "Bubble"):
                tab = dialog.get_by_role("tab", name=tab_name, exact=True)
                tab.click()
                _assert_reader_english_typography_and_layout(
                    page, f"Reader mobile-360 {tab_name}", scope_selector='[role="dialog"]'
                )

            # 5. Standalone Global Reader Settings page in English on desktop & 360x800.
            for vp_label, vw, vh in (("desktop", 1100, 800), ("mobile-360", 360, 800)):
                page.set_viewport_size({"width": vw, "height": vh})
                page.goto(f"{fixture.origin}/reader/settings/reader")
                expect(page.get_by_role("heading", name="Global Reader Settings")).to_be_visible(timeout=5000)
                expect(page.get_by_role("link", name="Back to Bookshelf")).to_be_visible(timeout=5000)
                main_text = page.locator("main").inner_text()
                assert not re.search(r"[\u4e00-\u9fff]", main_text), (
                    f"Residual CJK in English Global Reader Settings ({vp_label}): {main_text!r}"
                )
                _assert_reader_english_typography_and_layout(page, f"GlobalReaderSettings {vp_label}")

            # 6. Restore zh-CN and verify reader reloads with <html lang="zh-CN"> and zh-Hans catalog.
            zh_after_restore = []

            def observe_zh(request):
                url = urlsplit(request.url)
                if url.path.startswith("/reader/assets/") and re.match(r"^zh-Hans-[^.]+\.js$", Path(url.path).name):
                    zh_after_restore.append(Path(url.path).name)

            page.on("request", observe_zh)
            page.set_viewport_size(orig_viewport)
            page.evaluate("() => localStorage.setItem('fk115_ui_lang', 'zh-CN')")
            page.goto(fixture.entry("Paged", book) + "?page=1")
            expect(page.get_by_role("img", name="Page #1", exact=True)).to_be_visible()
            assert page.evaluate("() => document.documentElement.lang") == "zh-CN"
            assert zh_after_restore, "expected zh-Hans-*.js Lingui catalog after restoring zh-CN"
        finally:
            page.set_viewport_size(orig_viewport)
            try:
                page.evaluate("() => localStorage.removeItem('fk115_ui_lang')")
            except PlaywrightError:
                pass
    print("PASS Web Reader English catalog, host settings (Behaviour/General/Filter/Bubble/Global), zero CJK leakage, zero overflow, Range.getClientRects() zero mid-word breaks, and zh-CN restore verified")


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument(
        "server",
        type=Path,
        nargs="?",
        default=None,
        help="Go server binary embedding the freshly built reader (auto-built if omitted)",
    )
    parser.add_argument(
        "--browser",
        choices=SUPPORTED_E2E_BROWSERS,
        default=None,
        help="Browser engine to launch (overrides FK115_E2E_BROWSER)",
    )
    args = parser.parse_args()
    with tempfile.TemporaryDirectory(prefix="reader-e2e-") as directory, sync_playwright() as playwright:
        root = Path(directory)
        if args.server is not None:
            server_bin = args.server.resolve()
        else:
            repo_root = Path(__file__).resolve().parents[2]
            server_bin = root / "mangaalpha"
            env = dict(os.environ, CGO_ENABLED="0")
            subprocess.run(
                ["go", "build", "-o", str(server_bin), "./cmd/server"],
                cwd=str(repo_root),
                env=env,
                check=True,
            )
        with temporary_server(server_bin, root) as origin:
            browser_name, browser = launch_e2e_browser(playwright, args.browser)
            context = browser.new_context(base_url=origin, viewport={"width": 1100, "height": 800})
            fixture = ReaderFixture(
                context, origin, root / "comic", root / "data" / "fake-komga-115.db",
                browser_name=browser_name,
            )
            fixture.settings({
                "webUI_readingMode": "0", "webUI_readingDirection": "0",
                "webUI_shouldUseAutoWebtoonMode": "false", "webUI_shouldShowPageNumber": "true",
            })
            parallel_startup(fixture)
            paged_switch(fixture)
            queued_page_priority(fixture)
            next_volume(fixture)
            direct_url(fixture)
            rapid_webtoon_scroll(fixture)
            unload_while_patch_in_flight(fixture)
            unload_and_incognito(fixture)
            automatic_reading_direction(fixture)
            metadata_reading_modes(fixture)
            temporary_low_bandwidth(fixture)
            low_bandwidth_reader_settings(fixture)
            epub_rtl_comic_direction(fixture)
            epub_reflow_card_and_skip_next(fixture)
            mobile_autocrop_singleflight_and_low_bw_cache_isolation(fixture)
            mobile_temp_low_bw_and_settings_clear(fixture)
            manga_filters_moire_levels_and_per_series_scope(fixture)
            load_status_polling_pause_and_concurrency_cap(fixture)
            legacy_chromium115_compat(fixture)
            bubble_magnifier_interactions_and_modes(fixture)
            bubble_magnifier_baked_levels_invert_override_src(fixture)
            bubble_magnifier_no_wasm_simd_hidden_and_zero_fetch(fixture)
            beacon_502_replay_and_cross_device_yield(fixture)
            bilingual_reader_english_layout_and_no_word_break(fixture)
            context.close()
            browser.close()


if __name__ == "__main__":
    main()
