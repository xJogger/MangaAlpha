"""Run against a freshly embedded Go server: python series_detail.e2e.py /path/to/server."""

import argparse
from contextlib import closing
from hashlib import sha256
from pathlib import Path
import re
import secrets
import sqlite3
import struct
import sys
import tempfile
import time
from urllib.parse import parse_qs, urlsplit
from zipfile import ZIP_STORED, ZipFile

from playwright.sync_api import expect, sync_playwright

_READER_DIR = str(Path(__file__).resolve().parent)
if _READER_DIR not in sys.path:
    sys.path.insert(0, _READER_DIR)

from e2e_harness import launch_e2e_browser, png_page, temporary_server
from virtual_chapters_e2e_checks import verify_virtual_chapters_ui


def seed(context, origin, root):
    headers = {"Origin": origin, "X-FK115-UI": "1"}

    def call(method, path, data=None):
        result = context.request.fetch(path, method=method, headers=headers, data=data)
        assert result.ok, f"{method} {path}: HTTP {result.status}"
        return result.json() if result.status != 204 else None

    call("POST", "/admin/api/auth/setup", {
        "username": "detail-fixture", "password": secrets.token_urlsafe(24),
    })
    comics = root / "comics"
    series_dir = comics / "WAN Fixture"
    series_dir.mkdir(parents=True)
    for volume in range(1, 131):
        (series_dir / f"第 {volume:03} 卷.cbz").write_bytes(b"directory-only fixture")
    library = call("POST", "/api/agent/v1/libraries", {
        "name": "WAN fixture library", "providerType": "local", "rootPath": str(comics),
    })
    call("POST", f"/api/agent/v1/libraries/{library['id']}/scan")
    deadline = time.monotonic() + 15
    while True:
        items = call("GET", "/api/agent/v1/series")["items"]
        if items:
            sid = items[0]["id"]
            books = call("GET", f"/api/v1/series/{sid}/books?unpaged=true")["content"]
            if len(books) == 130:
                break
        assert time.monotonic() < deadline, "scan did not index all 130 volumes"
        time.sleep(0.05)
    volume_82 = books[81]
    assert volume_82["name"] == "第 082 卷.cbz"
    call("PATCH", f"/api/v1/books/{volume_82['id']}/read-progress", {"page": 9, "completed": False})

    raw = png_page(1)
    ref = sha256(raw).hexdigest() + ".png"
    cover = root / "data" / "imported-covers" / ref[:2] / ref
    cover.parent.mkdir(parents=True)
    cover.write_bytes(raw)
    with closing(sqlite3.connect(root / "data" / "fake-komga-115.db")) as db:
        db.execute("PRAGMA writable_schema=ON")
        db.execute(
            """INSERT INTO series_cover_candidates(series_id,source_id,cover_kind,cover_ref,updated_at)
               VALUES(?,'manual','imported_file',?,'2026-01-01T00:00:00Z')""",
            (sid, ref),
        )
        db.commit()
    return sid, volume_82["id"]


def verify_bookshelf_filters_context_menu_and_modals(context, origin, root, page, sid):
    headers = {"Origin": origin, "X-FK115-UI": "1"}

    def call(method, path, data=None):
        result = context.request.fetch(path, method=method, headers=headers, data=data)
        assert result.ok, f"{method} {path}: HTTP {result.status} {result.text()}"
        return result.json() if result.status != 204 else None

    # 1. Modal drag-select anti-dismiss, anchored top layout, and source switcher placement
    page.goto(f"/series/{sid}")
    expect(page.locator("#series-actions")).to_be_visible()
    page.wait_for_load_state("networkidle")
    page.locator('#series-actions button.action-menu-trigger').click()
    page.locator("#btn-open-bgm").click()
    expect(page.locator("#modal-backdrop")).to_be_visible()
    assert page.locator("#modal-backdrop.modal-backdrop-anchored").count() == 1
    assert page.locator(".modal-dialog.modal-dialog-stable").count() == 1
    switcher_below_search = page.evaluate("""() => {
        const q = document.getElementById('bgm-search-q');
        const sw = document.getElementById('bgm-source-switcher-wrap');
        return Boolean(q && sw && (q.compareDocumentPosition(sw) & Node.DOCUMENT_POSITION_FOLLOWING));
    }""")
    assert switcher_below_search, "#bgm-source-switcher-wrap must appear after #bgm-search-q"

    search_input = page.locator("#bgm-search-q")
    search_input.fill("拖选测试词")
    box = search_input.bounding_box()
    assert box is not None
    # Drag from inside input out onto the backdrop corner and release -> modal must stay open
    page.mouse.move(box["x"] + box["width"] / 2, box["y"] + box["height"] / 2)
    page.mouse.down()
    page.mouse.move(8, 8, steps=6)
    page.mouse.up()
    expect(page.locator("#modal-backdrop")).to_be_visible()
    expect(search_input).to_have_value("拖选测试词")

    # Clean click directly on blank backdrop closes modal
    page.mouse.click(8, 8)
    expect(page.locator("#modal-backdrop")).to_have_count(0)
    print("PASS Modal drag-select anti-dismiss, anchored layout, and clean backdrop click verified")

    # 2. Seed physical library + union library with 22+ tags (including rare Traditional tag & NSFW series)
    call("PUT", "/admin/api/me/preferences", {"showNsfw": True})
    union_phys_dir = root / "union_phys_comics"
    for name in ("Series Alpha", "Series Beta", "Series RareTrad", "Series Mature"):
        sdir = union_phys_dir / name
        sdir.mkdir(parents=True)
        (sdir / "Vol 01.cbz").write_bytes(b"directory-only fixture")

    phys_lib = call("POST", "/api/agent/v1/libraries", {
        "name": "Union Member Phys", "providerType": "local", "rootPath": str(union_phys_dir),
    })
    call("POST", f"/api/agent/v1/libraries/{phys_lib['id']}/scan")
    deadline = time.monotonic() + 15
    by_name = {}
    while True:
        res = call("GET", f"/api/v1/series?library_id={phys_lib['id']}&unpaged=true")
        by_name = {item["name"]: item["id"] for item in res.get("content", [])}
        if len(by_name) == 4:
            break
        assert time.monotonic() < deadline, f"physical library scan did not index 4 series: {by_name}"
        time.sleep(0.05)

    hot_tags = [f"热门{i:02d}" for i in range(1, 21)]
    call("PATCH", f"/api/v1/series/{by_name['Series Alpha']}/metadata", {
        "tags": hot_tags + ["通用标签"], "genres": ["科幻"], "isNsfw": False,
    })
    call("PATCH", f"/api/v1/series/{by_name['Series Beta']}/metadata", {
        "tags": hot_tags + ["通用标签"], "genres": ["科幻"], "isNsfw": False,
    })
    call("PATCH", f"/api/v1/series/{by_name['Series RareTrad']}/metadata", {
        "tags": ["冷門繁體標籤"], "genres": ["奇幻"], "isNsfw": False,
    })
    call("PATCH", f"/api/v1/series/{by_name['Series Mature']}/metadata", {
        "tags": ["通用标签"], "genres": ["成人向"], "isNsfw": True,
    })

    union_lib = call("POST", "/admin/api/libraries", {
        "name": "联合验收主库",
        "providerType": "union",
        "enabled": True,
        "memberLibraryIds": [phys_lib["id"]],
    })
    union_id = (union_lib.get("library") or union_lib)["id"]
    assert re.fullmatch(r"[0-9A-HJKMNP-TV-Z]{13}", union_id), f"expected 13-char TSID, got {union_id}"

    # 3. Verify Top 20 hot tags (zero 2x union double-count), rare Traditional search + exclude, reload persistence & #f-nsfw
    page.goto("/libraries")
    expect(page.locator("#library-cards")).to_contain_text("Series RareTrad")
    expect(page.locator("#library-cards")).to_contain_text("Series Mature")
    if page.locator("#filter-advanced-panel").is_hidden():
        page.locator("#f-adv-toggle").click()
    with page.expect_response(lambda res: urlsplit(res.url).path == "/admin/api/bookshelf/tags" and "q=" not in res.url) as top_tags_resp:
        page.locator("#f-tag").click()
    top_tags_payload = top_tags_resp.value.json()
    assert len(top_tags_payload["items"]) == 20, top_tags_payload
    assert top_tags_payload["truncated"] is True, top_tags_payload
    assert top_tags_payload["totalUnique"] >= 22, top_tags_payload
    common_item = next((it for it in top_tags_payload["items"] if it["name"] == "通用标签"), None)
    assert common_item is not None and common_item["count"] == 3, (
        f"union member library must not double-count tags (want 3, got {common_item})"
    )
    assert all(it["name"] != "冷門繁體標籤" for it in top_tags_payload["items"])

    popover = page.locator('.tax-picker-popover[data-tax-picker="tags"]')
    expect(popover).to_be_visible()
    with page.expect_response(lambda res: urlsplit(res.url).path == "/admin/api/bookshelf/tags" and "q=" in res.url) as rare_resp:
        popover.locator(".tax-picker-search").fill("冷门繁体")
    rare_items = rare_resp.value.json()["items"]
    assert any(it["name"] == "冷門繁體標籤" for it in rare_items), rare_items
    rare_row = popover.locator('.tax-picker-item[data-tax-name="冷門繁體標籤"]')
    expect(rare_row).to_be_visible()
    rare_row.locator('button[data-tax-act="exclude"]').click()

    expect(page.locator("#f-active .filter-chip-exclude")).to_contain_text("冷門繁體標籤")
    expect(page.locator("#library-cards")).not_to_contain_text("Series RareTrad")
    expect(page.locator("#library-cards")).to_contain_text("Series Alpha")
    expect(page.locator("#library-cards")).to_contain_text("Series Mature")
    page.wait_for_load_state("networkidle")

    page.reload()
    expect(page.locator("#f-active .filter-chip-exclude")).to_contain_text("冷門繁體標籤")
    expect(page.locator("#library-cards")).not_to_contain_text("Series RareTrad")
    assert "exclude_tag=" in page.url

    if page.locator("#filter-advanced-panel").is_hidden():
        page.locator("#f-adv-toggle").click()
    expect(page.locator("#f-nsfw")).to_be_visible()
    page.locator("#f-nsfw").select_option("exclude")
    expect(page.locator("#library-cards")).not_to_contain_text("Series Mature")
    expect(page.locator("#library-cards")).to_contain_text("Series Alpha")
    expect(page.locator('#f-active .filter-chip-exclude[data-filter-clear="nsfw"]')).to_contain_text("排除 NSFW")

    auth_after = call("GET", "/admin/api/auth/status")
    assert auth_after["showNsfw"] is True, "view-level #f-nsfw must never mutate user showNsfw preference"
    page.wait_for_load_state("networkidle")
    print("PASS Union Top-20 tag dedup, Simplified->Traditional rare tag exclude, reload persistence, and view-level #f-nsfw verified")

    # 4. Desktop right-click context menu on library pills (TSID sweep 200 OK, Escape stack, All-Libraries & no-delete)
    page.goto("/libraries")
    all_pill = page.locator(".lib-strip a.lib-pill").first
    all_pill.click(button="right")
    page.wait_for_timeout(120)
    assert page.locator("#shelf-lib-context-menu").count() == 0, "All Libraries pill must not open context menu"

    union_pill = page.locator(f'.lib-strip a.lib-pill[data-shelf-lib-id="{union_id}"]')
    expect(union_pill).to_be_visible()
    union_pill.click(button="right")
    ctx_menu = page.locator("#shelf-lib-context-menu")
    expect(ctx_menu).to_be_visible()
    expect(ctx_menu).to_contain_text("一键全流程")
    expect(ctx_menu).to_contain_text("重建联合书库")
    assert "删除" not in ctx_menu.inner_text(), "1A forbids Delete in shelf context menu"

    # Trigger Sweep from shelf context menu -> stays on /libraries and sends 13-char TSID with 2xx OK
    ctx_menu.locator('button[data-shelf-ctx-act="sweep"]').click()
    expect(page.locator("#sweep-start-btn")).to_be_visible()
    with page.expect_response(lambda res: urlsplit(res.url).path == "/admin/api/libraries/sweep" and res.request.method == "POST") as sweep_resp:
        page.locator("#sweep-start-btn").click()
    assert sweep_resp.value.status in (200, 202), sweep_resp.value.status
    sweep_req_body = sweep_resp.value.request.post_data_json
    assert sweep_req_body["libraryIds"] == [union_id], sweep_req_body
    sweep_res_body = sweep_resp.value.json()
    assert sweep_res_body.get("started", 0) >= 1 or sweep_res_body.get("alreadyQueued", 0) >= 1, sweep_res_body
    expect(page.locator("#modal-backdrop")).to_have_count(0)
    assert urlsplit(page.url).path.startswith("/libraries"), f"sweep from shelf must remain on /libraries, got {page.url}"
    page.wait_for_load_state("networkidle")

    # Verify Decision 4B remote confirmation + Escape stack: confirmModal -> openModal
    # (pure-local union skips remote confirmation; 115 cloud library MUST prompt #confirm-backdrop
    # and 2 Escapes unwind strictly one layer at a time).
    remote_lib = call("POST", "/admin/api/libraries", {
        "name": "网盘验收副库",
        "providerType": "115",
        "rootCid": "123456",
        "enabled": True,
    })
    remote_id = (remote_lib.get("library") or remote_lib)["id"]
    try:
        page.goto("/libraries")
        remote_pill = page.locator(f'.lib-strip a.lib-pill[data-shelf-lib-id="{remote_id}"]')
        expect(remote_pill).to_be_visible()
        remote_pill.click(button="right")
        expect(page.locator("#shelf-lib-context-menu")).to_be_visible()
        page.locator('#shelf-lib-context-menu button[data-shelf-ctx-act="cover"]').click()
        expect(page.locator("#modal-backdrop")).to_be_visible()
        cover_all = page.locator("#cover-all")
        if not cover_all.is_checked():
            cover_all.check()
        page.locator("#cover-start").click()
        expect(page.locator("#confirm-backdrop")).to_be_visible()
        expect(page.locator("#modal-backdrop")).to_be_visible()

        page.keyboard.press("Escape")
        expect(page.locator("#confirm-backdrop")).to_have_count(0)
        expect(page.locator("#modal-backdrop")).to_be_visible()

        page.keyboard.press("Escape")
        expect(page.locator("#modal-backdrop")).to_have_count(0)
        page.wait_for_load_state("networkidle")
    finally:
        context.request.delete(f"/admin/api/libraries/{remote_id}", headers=headers)
    print("PASS Shelf pill right-click TSID sweep (200 OK), no-delete/All-Libraries guards, Decision 4B remote confirm, and confirm->modal Escape stack verified")

    # 5. Non-admin account with access to libraries must NOT get management context menu on right-click
    reader_creds = {
        "username": "reader-ctx-fixture",
        "password": secrets.token_urlsafe(24),
        "allLibraries": True,
    }
    created_reader = context.request.post("/admin/api/users", headers=headers, data=reader_creds)
    assert created_reader.ok, created_reader.status
    reader_ctx = context.browser.new_context(base_url=origin)
    try:
        login_res = reader_ctx.request.post(
            "/admin/api/auth/login",
            headers=headers,
            data={"username": reader_creds["username"], "password": reader_creds["password"]},
        )
        assert login_res.ok, login_res.status
        reader_page = reader_ctx.new_page()
        reader_page.goto("/libraries")
        reader_pill = reader_page.locator(f'.lib-strip a.lib-pill[data-shelf-lib-id="{union_id}"]')
        expect(reader_pill).to_be_visible()
        reader_pill.click(button="right")
        reader_page.wait_for_timeout(120)
        assert reader_page.locator("#shelf-lib-context-menu").count() == 0, "non-admin must never see shelf context menu"
    finally:
        reader_ctx.close()
    print("PASS Non-admin right-click on library pill does not open management context menu")


def verify_narrow_mobile_dual_theme_layout(page, sid):
    """Verify 360x800 narrow mobile viewport in light & dark themes has zero horizontal overflow
    and keeps the fixed 5-Tab bottom navigation bar in-bounds without occluding bottom content."""
    orig_viewport = page.viewport_size or {"width": 1280, "height": 720}
    orig_theme_mode = page.evaluate("() => localStorage.getItem('fk115_theme_mode')")
    try:
        page.set_viewport_size({"width": 360, "height": 800})
        for theme in ("light", "dark"):
            page.evaluate(
                """(mode) => {
                    localStorage.setItem('fk115_theme_mode', mode);
                    document.documentElement.setAttribute('data-theme', mode);
                }""",
                theme,
            )
            for route_label, path, content_selector, bottom_item_selector in (
                ("bookshelf", "/libraries", "#library-cards a.poster-card", "#library-cards a.poster-card"),
                ("series-detail", f"/series/{sid}", "#series-books-body", "#series-books-more-bar"),
            ):
                page.goto(path)
                expect(page.locator(content_selector).first).to_be_visible()
                page.wait_for_load_state("networkidle")
                page.evaluate(
                    "() => new Promise(r => requestAnimationFrame(() => requestAnimationFrame(r)))"
                )

                active_theme = page.evaluate(
                    "() => document.documentElement.getAttribute('data-theme')"
                )
                assert active_theme == theme, (
                    f"{route_label} ({theme}): expected data-theme={theme!r}, got {active_theme!r}"
                )

                # 1. Zero horizontal overflow at 360px viewport width.
                metrics = page.evaluate(
                    """() => ({
                        innerWidth: window.innerWidth,
                        docScrollWidth: document.documentElement.scrollWidth,
                        bodyScrollWidth: document.body ? document.body.scrollWidth : 0,
                    })"""
                )
                assert metrics["docScrollWidth"] <= metrics["innerWidth"], (
                    f"{route_label} ({theme}) horizontal overflow: "
                    f"documentElement.scrollWidth={metrics['docScrollWidth']} > innerWidth={metrics['innerWidth']}"
                )
                assert metrics["bodyScrollWidth"] <= metrics["innerWidth"], (
                    f"{route_label} ({theme}) body horizontal overflow: "
                    f"body.scrollWidth={metrics['bodyScrollWidth']} > innerWidth={metrics['innerWidth']}"
                )

                # 2. Fixed 5-Tab bottom navigation bar buttons fit strictly inside [0, 360].
                tabbar = page.locator("#mobile-tabbar")
                expect(tabbar).to_be_visible()
                tabbar_box = tabbar.bounding_box()
                assert tabbar_box is not None and tabbar_box["height"] > 0, (
                    f"{route_label} ({theme}): #mobile-tabbar missing valid bounding box: {tabbar_box}"
                )
                tab_items = tabbar.locator(".mobile-tabbar-item")
                tab_count = tab_items.count()
                assert tab_count == 5, (
                    f"{route_label} ({theme}): expected 5 bottom nav buttons, got {tab_count}"
                )
                prev_right = -1.0
                for idx in range(tab_count):
                    btn = tab_items.nth(idx)
                    expect(btn).to_be_visible()
                    box = btn.bounding_box()
                    assert box is not None and box["width"] > 0 and box["height"] > 0, (
                        f"{route_label} ({theme}) tab #{idx}: invalid box {box}"
                    )
                    assert box["x"] >= 0 and (box["x"] + box["width"]) <= 360.0 + 0.5, (
                        f"{route_label} ({theme}) tab #{idx} outside [0, 360]: {box}"
                    )
                    assert box["x"] >= prev_right - 0.5, (
                        f"{route_label} ({theme}) tab #{idx} overlaps previous tab: prev_right={prev_right}, box={box}"
                    )
                    prev_right = box["x"] + box["width"]

                # 3. Scrolling to the very bottom must leave bottom core content unobstructed by #mobile-tabbar.
                page.evaluate(
                    """() => new Promise(resolve => {
                        window.scrollTo(0, document.documentElement.scrollHeight);
                        requestAnimationFrame(() => requestAnimationFrame(resolve));
                    })"""
                )
                tabbar_after_scroll = tabbar.bounding_box()
                assert tabbar_after_scroll is not None
                last_core = page.locator(bottom_item_selector).last
                expect(last_core).to_be_visible()
                last_box = last_core.bounding_box()
                assert last_box is not None and last_box["height"] > 0, (
                    f"{route_label} ({theme}): bottom core element {bottom_item_selector!r} missing box"
                )
                last_bottom = last_box["y"] + last_box["height"]
                assert last_bottom <= tabbar_after_scroll["y"] + 1.0, (
                    f"{route_label} ({theme}): bottom content occluded by #mobile-tabbar "
                    f"(content bottom={last_bottom:.1f} > tabbar top={tabbar_after_scroll['y']:.1f})"
                )
                page_shell_pad_bottom = page.evaluate(
                    """() => {
                        const el = document.querySelector('.page-shell');
                        return el ? parseFloat(getComputedStyle(el).paddingBottom || '0') : 0;
                    }"""
                )
                assert page_shell_pad_bottom >= tabbar_after_scroll["height"], (
                    f"{route_label} ({theme}): .page-shell padding-bottom {page_shell_pad_bottom:.1f}px "
                    f"< #mobile-tabbar height {tabbar_after_scroll['height']:.1f}px"
                )
    finally:
        page.set_viewport_size(orig_viewport)
        page.evaluate(
            """(mode) => {
                if (mode === null) {
                    localStorage.removeItem('fk115_theme_mode');
                } else {
                    localStorage.setItem('fk115_theme_mode', mode);
                }
                const dark = mode === 'dark' || (mode !== 'light' && window.matchMedia && window.matchMedia('(prefers-color-scheme: dark)').matches);
                document.documentElement.setAttribute('data-theme', dark ? 'dark' : 'light');
            }""",
            orig_theme_mode,
        )
    print("PASS 360x800 narrow mobile dual-theme (light/dark) zero-overflow and 5-Tab non-occlusion verified")


def _assert_english_layout_and_no_word_breaks(page, label):
    """Verify zero horizontal overflow, forbid word-break:break-all / overflow-wrap:anywhere,
    and assert via Range.getClientRects() that no single English word breaks mid-word."""
    page.evaluate("() => new Promise(r => requestAnimationFrame(() => requestAnimationFrame(r)))")
    report = page.evaluate(
        """() => {
            const innerWidth = window.innerWidth;
            const docScrollWidth = document.documentElement.scrollWidth;
            const bodyScrollWidth = document.body ? document.body.scrollWidth : 0;
            const selector = 'button, a, .tab, .badge, .pill, nav a, nav button, [role="tab"], [role="button"]';
            const elements = Array.from(document.querySelectorAll(selector));
            const violations = [];
            let checkedControls = 0;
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

            const isWordBreakForbidden = (cs, allowAnywhereWrap) => (
                cs.wordBreak === 'break-all' || (!allowAnywhereWrap && cs.overflowWrap === 'anywhere')
            );

            for (const el of elements) {
                if (!isVisibleEl(el)) continue;
                const fullText = (el.textContent || '').trim();
                if (!/[A-Za-z]{2,}/.test(fullText)) continue;
                checkedControls += 1;

                // User-imported media titles (poster cards / library breadcrumb) and connection-table badges
                // still undergo strict Range.getClientRects() and word-break:break-all checks, while only
                // exempting their container's overflow-wrap:anywhere for arbitrary long user names.
                const isUserTitleContainer = (
                    el.classList.contains('poster-card') ||
                    el.classList.contains('book-card') ||
                    (el.tagName === 'A' && !el.className && Boolean(el.closest('div[style*="overflow-wrap"]'))) ||
                    Boolean(el.closest('.account-connection-badges'))
                );

                const elStyle = getComputedStyle(el);
                if (isWordBreakForbidden(elStyle, isUserTitleContainer)) {
                    violations.push({
                        kind: 'forbidden-css-wrap',
                        tag: el.tagName.toLowerCase(),
                        cls: String(el.className || '').slice(0, 60),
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
                    // Skip raw URLs inside anchor text if any.
                    if (/https?:\\/\\//i.test(raw)) continue;

                    const parentStyle = getComputedStyle(parent);
                    const allowChildAnywhere = (
                        isUserTitleContainer ||
                        parent.classList.contains('poster-title') ||
                        parent.classList.contains('poster-sub')
                    );
                    if (isWordBreakForbidden(parentStyle, allowChildAnywhere)) {
                        violations.push({
                            kind: 'forbidden-css-wrap-child',
                            tag: parent.tagName.toLowerCase(),
                            cls: String(parent.className || '').slice(0, 60),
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
                        // Only check standalone or hyphen-free alphabetic words.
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
                                    cls: String(el.className || '').slice(0, 60),
                                    topSpread: Number(spread.toFixed(1)),
                                    rectCount: rects.length,
                                    text: fullText.slice(0, 80),
                                });
                            }
                        }
                    }
                }
            }

            return { innerWidth, docScrollWidth, bodyScrollWidth, checkedControls, checkedWords, violations };
        }"""
    )
    assert report["docScrollWidth"] <= report["innerWidth"] + 1, (
        f"{label}: horizontal overflow docScrollWidth={report['docScrollWidth']} > innerWidth={report['innerWidth']}"
    )
    assert report["bodyScrollWidth"] <= report["innerWidth"] + 1, (
        f"{label}: body overflow bodyScrollWidth={report['bodyScrollWidth']} > innerWidth={report['innerWidth']}"
    )
    assert report["checkedWords"] >= 3, f"{label}: expected >= 3 English interactive words checked, got {report}"
    assert not report["violations"], f"{label}: English typography / mid-word break violations: {report['violations']}"


def verify_bilingual_layout_and_no_word_break(page, origin, sid):
    """Verify deterministic zh-CN default, [data-lang-btn] toggle + persistence, desktop + 360x800
    dual-theme zero overflow & Range.getClientRects() zero English mid-word breaks, and zh-CN restore."""
    orig_viewport = page.viewport_size or {"width": 1280, "height": 720}
    orig_theme_mode = page.evaluate("() => localStorage.getItem('fk115_theme_mode')")
    try:
        page.set_viewport_size({"width": 1280, "height": 720})
        page.goto(f"{origin}/libraries")
        expect(page.locator("#library-cards a.poster-card").first).to_be_visible()
        page.wait_for_load_state("networkidle")

        # 1. Deterministic default zh-CN regardless of browser locale.
        init_lang = page.evaluate("() => document.documentElement.lang")
        assert init_lang == "zh-CN", f"expected default <html lang='zh-CN'>, got {init_lang!r}"

        # 2. Click [data-lang-btn] to switch to English and verify persistence across reload.
        lang_btn = page.locator('[data-lang-btn="1"]').first
        expect(lang_btn).to_be_visible()
        lang_btn.click()
        page.wait_for_function("() => document.documentElement.lang === 'en'", timeout=5000)
        assert page.evaluate("() => localStorage.getItem('fk115_ui_lang')") == "en"
        expect(page.locator('.topnav a[href="/"]')).to_have_text("Home")
        expect(page.locator('.topnav a[href="/libraries"]')).to_have_text("Libraries")
        expect(page.locator('.topnav a[href="/admin"]')).to_have_text("Admin")

        page.reload()
        expect(page.locator("#library-cards a.poster-card").first).to_be_visible()
        page.wait_for_load_state("networkidle")
        assert page.evaluate("() => document.documentElement.lang") == "en"
        assert page.evaluate("() => localStorage.getItem('fk115_ui_lang')") == "en"

        # 3. Desktop + 360x800 light/dark zero overflow & zero English mid-word break checks.
        viewports = (("desktop", 1280, 720), ("mobile-360", 360, 800))
        routes = (
            ("bookshelf", "/libraries", "#library-cards a.poster-card"),
            ("series-detail", f"/series/{sid}", "#series-books-body"),
            ("account", "/account", "#acc-ui-lang-select"),
        )
        for vp_label, vw, vh in viewports:
            page.set_viewport_size({"width": vw, "height": vh})
            for theme in ("light", "dark"):
                page.evaluate(
                    """(mode) => {
                        localStorage.setItem('fk115_theme_mode', mode);
                        document.documentElement.setAttribute('data-theme', mode);
                    }""",
                    theme,
                )
                for route_label, path, wait_sel in routes:
                    page.goto(f"{origin}{path}")
                    expect(page.locator(wait_sel).first).to_be_visible()
                    page.wait_for_load_state("networkidle")
                    assert page.evaluate("() => document.documentElement.lang") == "en"
                    if route_label == "account":
                        assert page.locator("#acc-ui-lang-select").input_value() == "en"
                    if vp_label == "mobile-360":
                        tab_texts = [
                            page.locator("#mobile-tabbar .mobile-tabbar-item").nth(i).inner_text().strip()
                            for i in range(5)
                        ]
                        assert tab_texts == ["Home", "Libraries", "Lists", "History", "Admin"], (
                            f"unexpected 360px EN 5-Tab labels on {route_label}/{theme}: {tab_texts}"
                        )
                    _assert_english_layout_and_no_word_breaks(page, f"SPA {vp_label}/{theme}/{route_label}")

        # 4. Switch back to zh-CN via [data-lang-btn] and verify restore.
        page.set_viewport_size({"width": 1280, "height": 720})
        page.goto(f"{origin}/libraries")
        expect(page.locator('[data-lang-btn="1"]').first).to_be_visible()
        page.locator('[data-lang-btn="1"]').first.click()
        page.wait_for_function("() => document.documentElement.lang === 'zh-CN'", timeout=5000)
        assert page.evaluate("() => localStorage.getItem('fk115_ui_lang')") == "zh-CN"
        expect(page.locator('.topnav a[href="/"]')).to_have_text("书架")
    finally:
        page.set_viewport_size(orig_viewport)
        page.evaluate(
            """(mode) => {
                localStorage.removeItem('fk115_ui_lang');
                document.documentElement.lang = 'zh-CN';
                if (mode === null) {
                    localStorage.removeItem('fk115_theme_mode');
                } else {
                    localStorage.setItem('fk115_theme_mode', mode);
                }
                const dark = mode === 'dark' || (mode !== 'light' && window.matchMedia && window.matchMedia('(prefers-color-scheme: dark)').matches);
                document.documentElement.setAttribute('data-theme', dark ? 'dark' : 'light');
            }""",
            orig_theme_mode,
        )
    print("PASS Bilingual SPA toggle, persistence, desktop+360x800 dual-theme zero-overflow, and Range.getClientRects() zero mid-word English breaks verified")


def verify(context, origin, root, sid, bid, browser_name="chromium"):
    page = context.new_page()
    requests, errors = [], []
    page.on("request", lambda request: requests.append(request.url))
    page.on("pageerror", lambda error: errors.append(str(error)))
    paths, network_status = {}, {}
    cdp = None
    if browser_name == "chromium":
        cdp = context.new_cdp_session(page)
        cdp.send("Network.enable")

        def record_request(event):
            paths[event["requestId"]] = urlsplit(event["request"]["url"]).path

        cdp.on("Network.requestWillBeSent", record_request)
        cdp.on("Network.responseReceivedExtraInfo",
               lambda event: network_status.update({event["requestId"]: event["statusCode"]}))

    page.goto(origin)
    card = page.locator(f'#home-updated a[href="/series/{sid}"]').first
    card.scroll_into_view_if_needed()
    thumb = card.locator("img")
    page.wait_for_function("(src) => [...document.images].some(i => i.src === src && i.naturalWidth > 0)",
                           arg=thumb.evaluate("(img) => img.src"))
    cover_url = thumb.evaluate("(img) => img.src")
    assert "u=" in urlsplit(cover_url).query
    requests.clear()
    network_status.clear()
    paths.clear()
    detail_path = f"/admin/api/series/{sid}/detail"
    with page.expect_response(lambda res: detail_path + "?booksLimit=60" in res.url) as first:
        card.click()
    result = first.value.json()
    assert len(result["books"]) == 60 and result["booksTotal"] == 130
    expect(page.locator("#series-actions .btn-cta-read")).to_have_attribute(
        "href", f"/reader/series/{sid}/book/{bid}?page=9"
    )
    expect(page.locator("#series-actions .btn-cta-read")).to_contain_text("继续阅读")
    expect(page.locator("#series-actions .btn-cta-read")).to_contain_text("第 082 卷")
    expect(page.locator("#series-books-more-bar")).to_contain_text("60 / 130")
    expect(page.locator("#series-cover-img")).to_have_js_property("src", cover_url)
    page.wait_for_function("document.getElementById('series-cover-img').naturalWidth > 0")
    if cdp is not None:
        cache_hits = [network_status[rid] for rid, path in paths.items()
                      if path.endswith("/thumbnail") and rid in network_status]
        assert cache_hits == [], f"warm navigation transferred the cover again: {cache_hits}"
    else:
        print(f"SKIP (chromium-only CDP probe: warm thumbnail network transfer check on {browser_name})")
    assert not any(url.endswith("/admin/api/auth/status") for url in requests)
    assert not any("maintOnly=1" in url for url in requests)
    print("Warm shelf navigation issued zero auth/status requests and zero thumbnail network transfers")

    with page.expect_response(lambda res: "booksOnly=1" in res.url) as second:
        page.get_by_role("button", name="加载更多 60 卷").click()
    assert len(second.value.json()["books"]) == 60
    expect(page.locator("#series-books-more-bar")).to_contain_text("120 / 130")
    with page.expect_response(lambda res: "booksOnly=1" in res.url) as last:
        page.get_by_role("button", name="显示全部").click()
    assert len(last.value.json()["books"]) == 10
    expect(page.locator("#series-books-more-bar")).to_contain_text("130 卷")
    with page.expect_response(lambda res: "maintOnly=1" in res.url) as maint:
        page.locator("#series-maint-panel summary").click()
    assert maint.value.ok
    expect(page.locator("#series-maint-stats")).to_contain_text("归档索引统计")
    print("130-volume detail transferred 60 + 60 + 10 volumes, resumed volume 82 page 9, and deferred stats")

    assets = page.evaluate("""() => [
        document.querySelector('script[src^="/ui/app.js"]').src,
        document.querySelector('link[href^="/ui/app.css"]').href,
    ]""")
    for url in assets:
        query = parse_qs(urlsplit(url).query)
        assert re.fullmatch(r"[a-f0-9]{12}", query["v"][0]), url
        asset = context.request.get(url)
        assert asset.ok and asset.headers["cache-control"] == "public, max-age=31536000, immutable"
        assert sha256(asset.body()).hexdigest()[:12] == query["v"][0]
    paths.clear()
    network_status.clear()
    page.goto(origin)
    expect(card).to_be_visible()
    page.wait_for_load_state("networkidle")
    if cdp is not None:
        transfers = {path: network_status[rid] for rid, path in paths.items()
                     if path in ("/ui/app.js", "/ui/app.css") and rid in network_status}
        assert not transfers, transfers
    else:
        print(f"SKIP (chromium-only CDP probe: immutable asset transfer check on {browser_name})")

    page.goto(f"/series/{sid}")
    expect(page.locator("#series-actions .btn-cta-read")).to_contain_text("第 082 卷")
    page.wait_for_function("document.getElementById('series-cover-img').naturalWidth > 0")
    page.wait_for_load_state("networkidle")
    page.reload()
    expect(page.locator("#series-actions .btn-cta-read")).to_contain_text("第 082 卷")
    page.wait_for_function("document.getElementById('series-cover-img').naturalWidth > 0")
    page.wait_for_load_state("networkidle")
    previous_cover = page.locator("#series-cover-img").evaluate("(img) => img.src")
    assert previous_cover == cover_url, (previous_cover, cover_url)
    cover_query = parse_qs(urlsplit(previous_cover).query)
    assert page.evaluate("(key) => localStorage.getItem(key)", f"fk115_cover_ver_{cover_query['u'][0]}") == cover_query["v"][0]
    reader_url = f"/reader/series/{sid}/book/{bid}"
    entry = context.request.get(reader_url)
    assert entry.ok and entry.headers["cache-control"] == "private, no-cache", entry.headers
    cached_entry = context.request.get(reader_url, headers={"If-None-Match": entry.headers["etag"]})
    assert cached_entry.status == 304 and not cached_entry.body()
    assert not errors, errors
    print("PASS Verified hashed immutable shelf assets, zero repeat-navigation transfers, persisted cover URL, and reader HTML HTTP 304")

    deferred_taxonomies = {
        "/api/v1/genres",
        "/api/v1/tags",
        "/api/v1/publishers",
        "/admin/api/bookshelf/genres",
        "/admin/api/bookshelf/tags",
    }
    held = []
    series_route = re.compile(r"/api/v1/series\?")
    page.route(series_route, lambda route: held.append(route))
    requests.clear()
    page.goto("/libraries")
    deadline = time.monotonic() + 5
    while not held:
        assert time.monotonic() < deadline, "series list request did not start"
        page.wait_for_timeout(20)
    assert deferred_taxonomies.isdisjoint(urlsplit(url).path for url in requests)
    held.pop().continue_()
    expect(page.locator(f'#library-cards a[href="/series/{sid}"]')).to_be_visible()
    page.wait_for_timeout(150)
    assert deferred_taxonomies.isdisjoint(urlsplit(url).path for url in requests), (
        f"taxonomies must stay deferred while advanced filter panel is collapsed: {requests}"
    )
    with page.expect_response(lambda response: urlsplit(response.url).path == "/api/v1/publishers"):
        page.locator("#f-adv-toggle").click()
    assert "/api/v1/publishers" in {urlsplit(url).path for url in requests}
    with page.expect_response(lambda response: urlsplit(response.url).path == "/admin/api/bookshelf/tags"):
        page.locator("#f-tag").click()
    expect(page.locator('.tax-picker-popover[data-tax-picker="tags"]')).to_be_visible()
    page.keyboard.press("Escape")
    expect(page.locator('.tax-picker-popover[data-tax-picker="tags"]')).to_have_count(0)
    with page.expect_response(lambda response: urlsplit(response.url).path == "/admin/api/bookshelf/genres"):
        page.locator("#f-genre").click()
    expect(page.locator('.tax-picker-popover[data-tax-picker="genres"]')).to_be_visible()
    page.keyboard.press("Escape")
    expect(page.locator('.tax-picker-popover[data-tax-picker="genres"]')).to_have_count(0)
    page.unroute(series_route)
    page.wait_for_load_state("networkidle")
    print("PASS Library taxonomy queries stay deferred until advanced filter panel/pickers expand")

    verify_bookshelf_filters_context_menu_and_modals(context, origin, root, page, sid)
    verify_narrow_mobile_dual_theme_layout(page, sid)
    verify_bilingual_layout_and_no_word_break(page, origin, sid)
    verify_spa_route_event_listener_zero_slope(context, origin, sid, browser_name=browser_name)
    verify_v412_dual_layer_covers_and_export(context, origin, root, page)
    verify_v413_legacy_cover_preset_and_bilingual_headliners(context, origin, root, page)
    verify_virtual_chapters_ui(context, origin, root)
    assert not errors, errors

    headers = {"Origin": origin, "X-FK115-UI": "1"}
    credentials = {"username": "unassigned-fixture", "password": secrets.token_urlsafe(24)}
    created = context.request.post("/admin/api/users", headers=headers, data=credentials)
    assert created.ok, created.status

    # Out-of-band session switch verified in a new tab of the same BrowserContext (shared HTTP disk
    # cache) and via fetch() in the original tab: Vary: Cookie must prevent reusing the first
    # account's cached cover and return HTTP 404.
    logged_out = context.request.post("/admin/api/auth/logout", headers=headers)
    assert logged_out.ok, logged_out.status
    logged_in = context.request.post("/admin/api/auth/login", headers=headers, data=credentials)
    assert logged_in.ok, logged_in.status

    second_tab = context.new_page()
    try:
        second_tab.goto(origin)
        expect(second_tab.locator(".user-pill")).to_have_text(credentials["username"])
        with second_tab.expect_response(lambda res: res.url == previous_cover) as denied_tab:
            loaded_tab = second_tab.evaluate(
                """(url) => new Promise(resolve => {
                    const img = new Image();
                    img.onload = () => resolve(true);
                    img.onerror = () => resolve(false);
                    img.src = url;
                })""", previous_cover,
            )
        assert not loaded_tab and denied_tab.value.status == 404, (loaded_tab, denied_tab.value.status)
    finally:
        second_tab.close()

    page.goto(origin)
    expect(page.locator(".user-pill")).to_have_text(credentials["username"])
    with page.expect_response(lambda res: res.url == previous_cover) as denied_fetch:
        fetch_status = page.evaluate("""async (url) => (await fetch(url)).status""", previous_cover)
    assert fetch_status == 404 and denied_fetch.value.status == 404, (fetch_status, denied_fetch.value.status)
    print("PASS A second account in the same browser could not reuse the first account's fresh cover")

    verify_retired_eink_guide(context, origin)


def verify_spa_route_event_listener_zero_slope(context, origin, sid, browser_name="chromium"):
    """15-round SPA route round-trip CDP JSEventListeners zero-slope leak probe (Chromium only)."""
    if browser_name != "chromium":
        print(
            f"SKIP (chromium-only CDP probe: 15-round SPA JSEventListeners zero-slope check on {browser_name})"
        )
        return

    spa_page = context.new_page()
    spa_errors = []
    spa_page.on("pageerror", lambda err: spa_errors.append(str(err)))
    cdp = context.new_cdp_session(spa_page)
    cdp.send("Performance.enable")
    has_heap_gc = False
    try:
        cdp.send("HeapProfiler.enable")
        has_heap_gc = True
    except Exception:
        has_heap_gc = False

    def settle_and_measure_listeners():
        spa_page.wait_for_load_state("networkidle")
        spa_page.evaluate(
            "() => new Promise(r => requestAnimationFrame(() => requestAnimationFrame(r)))"
        )
        if has_heap_gc:
            try:
                cdp.send("HeapProfiler.collectGarbage")
            except Exception:
                pass
            spa_page.evaluate("() => new Promise(r => requestAnimationFrame(r))")
            try:
                cdp.send("HeapProfiler.collectGarbage")
            except Exception:
                pass
        metrics = cdp.send("Performance.getMetrics").get("metrics", [])
        by_name = {item["name"]: item["value"] for item in metrics}
        assert "JSEventListeners" in by_name, f"missing JSEventListeners in CDP metrics: {by_name}"
        return int(by_name["JSEventListeners"])

    try:
        spa_page.goto(origin)
        expect(spa_page.locator("#home-updated")).to_be_visible()
        spa_page.wait_for_load_state("networkidle")

        counts = {}
        for round_idx in range(1, 16):
            # 1. / -> /libraries
            spa_page.locator('.topnav a[href="/libraries"][data-nav]').click()
            expect(spa_page.locator(f'#library-cards a[href="/series/{sid}"]')).to_be_visible()
            spa_page.wait_for_load_state("networkidle")

            # 2. /libraries -> /series/:id
            spa_page.locator(f'#library-cards a[href="/series/{sid}"]').first.click()
            expect(spa_page.locator("#series-actions")).to_be_visible()
            expect(spa_page.locator('#series-books-body a[href^="/book/"]').first).to_be_visible()
            spa_page.wait_for_load_state("networkidle")

            # 3. /series/:id -> single-book detail -> open & close Modal
            spa_page.locator('#series-books-body a[href^="/book/"]').first.click()
            expect(spa_page.locator("#bk-manage-cover")).to_be_visible()
            spa_page.wait_for_load_state("networkidle")
            spa_page.locator("#bk-manage-cover").click()
            expect(spa_page.locator("#modal-backdrop")).to_be_visible()
            spa_page.keyboard.press("Escape")
            expect(spa_page.locator("#modal-backdrop")).to_have_count(0)

            # 4. /book/:id -> /admin + switch Tab
            spa_page.locator('.topnav a[href="/admin"][data-nav]').click()
            expect(spa_page.locator(".admin-tabs")).to_be_visible()
            spa_page.wait_for_load_state("networkidle")
            tab_btn = spa_page.locator(
                'button[data-admin-tab="libraries"]'
                if round_idx % 2 == 1
                else 'button[data-admin-tab="users"]'
            )
            tab_btn.click()
            expect(spa_page.locator("#admin-tab-body")).to_be_visible()
            spa_page.wait_for_load_state("networkidle")

            # 5. /admin -> /account
            spa_page.locator('.topbar-actions a.user-pill[href="/account"]').click()
            expect(spa_page.locator("#page-content")).to_be_visible()
            spa_page.wait_for_load_state("networkidle")

            # 6. /account -> /
            spa_page.locator('.topnav a[href="/"][data-nav]').click()
            expect(spa_page.locator("#home-updated")).to_be_visible()
            counts[round_idx] = settle_and_measure_listeners()

        summary_points = {r: counts[r] for r in (3, 6, 9, 12, 15)}
        delta = counts[15] - counts[3]
        print(
            f"CDP SPA JSEventListeners curve (rounds 1..15): "
            f"r3={summary_points[3]} r6={summary_points[6]} r9={summary_points[9]} "
            f"r12={summary_points[12]} r15={summary_points[15]} delta(r15-r3)={delta} "
            f"all={[counts[i] for i in range(1, 16)]}"
        )
        assert not spa_errors, f"unexpected SPA pageerrors during 15-round probe: {spa_errors}"
        assert delta <= 0, (
            f"SPA JSEventListeners leaked across 12 post-warmup rounds: "
            f"round_3={counts[3]}, round_15={counts[15]}, delta={delta}, curve={counts}"
        )
        print(
            f"PASS 15-round SPA route round-trip CDP JSEventListeners zero-slope verified "
            f"(r3={counts[3]}, r15={counts[15]}, delta={delta})"
        )
    finally:
        try:
            cdp.detach()
        except Exception:
            pass
        spa_page.close()


def verify_retired_eink_guide(context, origin):
    """Verify retired /eink static guidance page (200, 0 JS, 0 errors/CSP violations,
    retired legacy assets return 404, and return link navigates cleanly back to standard SPA /)."""
    for retired_asset in ("/eink/assets/eink.js", "/ui/eink-login.js"):
        asset_resp = context.request.get(retired_asset)
        assert asset_resp.status == 404, (
            f"expected retired asset {retired_asset} to return 404, got HTTP {asset_resp.status}"
        )

    guide_page = context.new_page()
    page_errors = []
    console_errors = []
    guide_page.on("pageerror", lambda err: page_errors.append(str(err)))
    guide_page.on(
        "console",
        lambda msg: console_errors.append(msg.text) if msg.type == "error" else None,
    )
    guide_page.add_init_script(
        """() => {
            if (window.__maEinkGuideCspHooked) return;
            window.__maEinkGuideCspHooked = true;
            window.__maEinkGuideCspViolations = [];
            const record = (ev) => {
                window.__maEinkGuideCspViolations.push({
                    blockedURI: ev.blockedURI || '',
                    violatedDirective: ev.violatedDirective || ev.effectiveDirective || '',
                    sourceFile: ev.sourceFile || '',
                });
            };
            if (typeof document !== 'undefined' && document && document.addEventListener) {
                document.addEventListener('securitypolicyviolation', record, true);
            } else {
                window.addEventListener('securitypolicyviolation', record, true);
            }
        }"""
    )
    try:
        resp = guide_page.goto(f"{origin}/eink", wait_until="load")
        assert resp is not None and resp.status == 200, (
            f"expected GET /eink to return 200, got {None if resp is None else resp.status}"
        )
        script_count = guide_page.locator("script").count()
        assert script_count == 0, f"retired /eink guide must contain 0 <script> tags, got {script_count}"

        return_link = guide_page.locator('a[href="/?standard=1"], a[href="/"]').first
        expect(return_link).to_be_visible()

        csp_eink = guide_page.evaluate("() => window.__maEinkGuideCspViolations || []")
        assert not csp_eink, f"unexpected CSP violations on /eink: {csp_eink}"
        assert not page_errors, f"unexpected pageerror on /eink: {page_errors}"
        assert not console_errors, f"unexpected console.error on /eink: {console_errors}"

        return_link.click()
        expect(guide_page).to_have_url(re.compile(rf"^{re.escape(origin)}/(?:\?.*)?$"))
        expect(guide_page.locator("#app .topbar, #login-form, #setup-form").first).to_be_visible()
        guide_page.wait_for_load_state("networkidle")
        assert urlsplit(guide_page.url).path == "/", (
            f"expected return link from /eink to land on '/', got {guide_page.url}"
        )

        csp_home = guide_page.evaluate("() => window.__maEinkGuideCspViolations || []")
        assert not csp_home, f"unexpected CSP violations after returning to '/': {csp_home}"
        assert not page_errors, f"unexpected pageerror after returning to '/': {page_errors}"
        # WebKit logs an error-level notice for the standard SPA's mobile
        # `interactive-widget=resizes-visual` viewport meta key; `/eink` above stays 0 unfiltered.
        unexpected_home_console = [
            msg for msg in console_errors
            if 'Viewport argument key "interactive-widget" not recognized and ignored' not in msg
        ]
        assert not unexpected_home_console, (
            f"unexpected console.error after returning to '/': {unexpected_home_console}"
        )
    finally:
        guide_page.close()
    print("PASS Retired /eink static guidance page verified (200, 0 JS, 0 errors, /eink/assets/* 404, return link -> /)")


def _image_format_and_size(data):
    """Inspect PNG or JPEG dimensions using stdlib only (no Pillow dependency)."""
    if data.startswith(b"\x89PNG\r\n\x1a\n") and len(data) >= 24:
        w, h = struct.unpack(">II", data[16:24])
        return "png", w, h
    if not data.startswith(b"\xff\xd8"):
        raise AssertionError(f"unsupported image header: {data[:16]!r}")
    pos = 2
    n = len(data)
    sof_markers = {0xC0, 0xC1, 0xC2, 0xC3, 0xC5, 0xC6, 0xC7, 0xC9, 0xCA, 0xCB, 0xCD, 0xCE, 0xCF}
    while pos < n:
        while pos < n and data[pos] == 0xFF:
            pos += 1
        if pos >= n:
            break
        marker = data[pos]
        pos += 1
        if marker in (0xD8, 0xD9, 0x01) or 0xD0 <= marker <= 0xD7:
            continue
        if pos + 2 > n:
            break
        seg_len = struct.unpack(">H", data[pos:pos + 2])[0]
        if marker in sof_markers and pos + 7 <= n:
            h, w = struct.unpack(">HH", data[pos + 3:pos + 7])
            return "jpeg", w, h
        pos += seg_len
    raise AssertionError("JPEG SOF marker not found")


def _write_cbz(path, pages):
    path.parent.mkdir(parents=True, exist_ok=True)
    with ZipFile(path, "w", compression=ZIP_STORED) as zf:
        for name, raw in pages:
            zf.writestr(name, raw)


def _wait_cover_job_success(call, library_id, expected_mode=None, prev_id=None, timeout=20.0):
    deadline = time.monotonic() + timeout
    while time.monotonic() < deadline:
        runs = call("GET", "/admin/api/cover-jobs?limit=20")
        items = runs if isinstance(runs, list) else runs.get("runs") or runs.get("items") or []
        for run in items:
            if run.get("libraryId") != library_id:
                continue
            if prev_id and run.get("id") == prev_id:
                continue
            if expected_mode and run.get("mode") != expected_mode:
                continue
            status = run.get("status")
            if status == "success":
                return run
            if status in ("failed", "canceled"):
                raise AssertionError(f"cover job ended with {status}: {run}")
        time.sleep(0.05)
    raise AssertionError(f"timed out waiting for cover job on library {library_id}")


def _wait_path_absent(path, timeout=8.0):
    deadline = time.monotonic() + timeout
    while time.monotonic() < deadline:
        if not path.exists():
            return
        time.sleep(0.05)
    raise AssertionError(f"expected stale path {path} to be removed asynchronously")


def _open_main_db(root):
    db = sqlite3.connect(root / "data" / "fake-komga-115.db", timeout=10.0)
    db.execute("PRAGMA writable_schema=ON")
    return db


def _read_db_catalog_rev(root):
    with closing(_open_main_db(root)) as db:
        row = db.execute("SELECT catalog FROM shelf_revision WHERE id=1").fetchone()
        assert row is not None
        return int(row[0])


def _read_series_thumb_row(root, public_series_id):
    with closing(_open_main_db(root)) as db:
        row = db.execute(
            """SELECT s.id, st.path, st.media_type, st.width, st.height
               FROM series s JOIN series_thumbnails st ON st.series_id = s.id
               WHERE s.id = ? OR s.short_id = ?""",
            (public_series_id, public_series_id),
        ).fetchone()
        assert row is not None, f"missing series_thumbnails row for {public_series_id}"
        return {
            "internal_id": row[0],
            "path": row[1],
            "media_type": row[2],
            "width": int(row[3]),
            "height": int(row[4]),
        }


def _open_library_cover_modal(page, lib_id):
    page.goto("/admin?tab=libraries")
    more_menu = page.locator(f'.action-menu:has(button[data-lib-cover="{lib_id}"])')
    expect(more_menu).to_be_visible()
    page.wait_for_load_state("networkidle")
    more_menu.locator("button.action-menu-trigger").click()
    cover_btn = page.locator(f'button[data-lib-cover="{lib_id}"]')
    expect(cover_btn).to_be_visible()
    cover_btn.click()
    expect(page.locator("#modal-backdrop")).to_be_visible()
    expect(page.locator("#cover-job-force")).to_be_visible()


def _switch_cover_preset_via_admin(page, call, root, uid, preset):
    page.goto("/admin?tab=settings")
    preset_sel = page.locator("#set-cover-size-preset")
    expect(preset_sel).to_be_visible()
    page.wait_for_load_state("networkidle")
    rev_db_before = _read_db_catalog_rev(root)
    rev_api_before = int(call("GET", "/admin/api/auth/status")["catalogRevision"])
    ver_before = int(page.evaluate("(k) => Number(localStorage.getItem(k) || '0')", f"fk115_cover_ver_{uid}"))
    preset_sel.select_option(preset)
    with page.expect_response(
        lambda res: urlsplit(res.url).path == "/admin/api/settings" and res.request.method == "PUT"
    ) as save_resp:
        page.locator('#sys-settings-form button[type="submit"]').click()
    assert save_resp.value.status == 200, save_resp.value.status
    assert save_resp.value.json()["cover_size_preset"] == preset
    expect(page.locator("#set-cover-size-preset")).to_have_value(preset)
    page.wait_for_load_state("networkidle")
    rev_db_after = _read_db_catalog_rev(root)
    rev_api_after = int(call("GET", "/admin/api/auth/status")["catalogRevision"])
    ver_after = int(page.evaluate("(k) => Number(localStorage.getItem(k) || '0')", f"fk115_cover_ver_{uid}"))
    assert rev_db_after > rev_db_before, (rev_db_before, rev_db_after)
    assert rev_api_after == rev_db_after and rev_api_after > rev_api_before, (rev_api_before, rev_api_after, rev_db_after)
    assert ver_after > ver_before, (ver_before, ver_after)


def _fetch_image_checked(context, path, want_fmt=None, want_size=None):
    resp = context.request.get(path)
    assert resp.status == 200, f"GET {path}: HTTP {resp.status}"
    body = resp.body()
    fmt, w, h = _image_format_and_size(body)
    if want_fmt is not None:
        assert fmt == want_fmt, f"GET {path}: got format {fmt!r}, want {want_fmt!r}"
    if want_size is not None:
        assert (w, h) == want_size, f"GET {path}: got {w}x{h}, want {want_size[0]}x{want_size[1]}"
    return body, fmt, w, h


def _wait_scan_series(call, lib_id, want_counts, timeout=15.0):
    deadline = time.monotonic() + timeout
    while time.monotonic() < deadline:
        res = call("GET", f"/api/v1/series?library_id={lib_id}&unpaged=true")
        by_name = {it["name"]: it["id"] for it in res.get("content", [])}
        if set(want_counts).issubset(by_name):
            books_by_name = {}
            ready = True
            for name, count in want_counts.items():
                books = call("GET", f"/api/v1/series/{by_name[name]}/books?unpaged=true")["content"]
                if len(books) != count:
                    ready = False
                    break
                books_by_name[name] = books
            if ready:
                return by_name, books_by_name
        time.sleep(0.05)
    raise AssertionError(f"scan for library {lib_id} did not index {want_counts}")


def _seed_v412_cover_libraries(context, origin, root, call):
    auth = call("GET", "/admin/api/auth/status")
    uid = auth["userId"]

    # Library A: 1000x1500 (exact 2:3 <= 1600px) PNG master -> 400x600 / 533x800 / 280x420 derived + 426x640 page favorite.
    lib_a_root = root / "v412_preset_comics"
    s1_cbz = lib_a_root / "V412 HiRes Series" / "Vol 01.cbz"
    p1_1000 = png_page(11, width=1000, height=1500)
    p2_1000 = png_page(12, width=1000, height=1500)
    _write_cbz(s1_cbz, [("001.png", p1_1000), ("002.png", p2_1000)])
    lib_a = call("POST", "/api/agent/v1/libraries", {
        "name": "V412 Preset Fixture", "providerType": "local", "rootPath": str(lib_a_root),
    })
    call("POST", f"/api/agent/v1/libraries/{lib_a['id']}/scan")
    a_series, a_books = _wait_scan_series(call, lib_a["id"], {"V412 HiRes Series": 1})
    s1_id = a_series["V412 HiRes Series"]
    s1_b1_id = a_books["V412 HiRes Series"][0]["id"]
    call("PATCH", f"/api/v1/series/{s1_id}/metadata", {
        "title": "V412 HiRes Export", "summary": "v4.12 dual-layer export fixture", "tags": ["V412双层封面"],
    })
    fav = call("POST", f"/api/v1/books/{s1_b1_id}/page-favorites", {"pageNumber": 2})

    # Library B: 1200x1800 (> 1600px downscale -> 1066x1600 JPEG master) + protected custom book-covers/ & metadata binding.
    lib_b_root = root / "v412_force_comics"
    _write_cbz(
        lib_b_root / "V412 Legacy Series" / "Vol 01.cbz",
        [("001.png", png_page(13, width=1200, height=1800))],
    )
    _write_cbz(
        lib_b_root / "V412 Legacy Series" / "Vol 02.cbz",
        [("001.png", png_page(14, width=480, height=720))],
    )
    _write_cbz(
        lib_b_root / "V412 Custom Vol1" / "Vol 01.cbz",
        [("001.png", png_page(15, width=900, height=1350))],
    )
    lib_b = call("POST", "/api/agent/v1/libraries", {
        "name": "V412 Force Fixture", "providerType": "local", "rootPath": str(lib_b_root),
    })
    call("POST", f"/api/agent/v1/libraries/{lib_b['id']}/scan")
    b_series, b_books = _wait_scan_series(
        call, lib_b["id"], {"V412 Legacy Series": 2, "V412 Custom Vol1": 1},
    )
    s2_id = b_series["V412 Legacy Series"]
    s2_b2_id = b_books["V412 Legacy Series"][1]["id"]
    s3_id = b_series["V412 Custom Vol1"]
    s3_b1_id = b_books["V412 Custom Vol1"][0]["id"]
    call("PATCH", f"/api/v1/series/{s2_id}/metadata", {
        "title": "V412 Bound Title", "summary": "Protected manual binding", "tags": ["V412元数据保护"],
    })
    call("PATCH", f"/admin/api/series/{s3_id}/oneshot", {"oneShotOverride": True})
    custom_png = png_page(17, width=360, height=540)
    for target_book_id in (s2_b2_id, s3_b1_id):
        up = context.request.post(
            f"/admin/api/books/{target_book_id}/cover",
            headers={"Origin": origin, "X-FK115-UI": "1"},
            multipart={"file": {"name": "custom.png", "mimeType": "image/png", "buffer": custom_png}},
        )
        assert up.ok, f"upload custom cover for {target_book_id}: HTTP {up.status} {up.text()}"
    book_covers_dir = root / "data" / "book-covers"
    custom_files = sorted(p for p in book_covers_dir.iterdir() if p.is_file())
    assert len(custom_files) >= 2, custom_files
    return {
        "uid": uid,
        "lib_a_id": lib_a["id"],
        "s1_id": s1_id,
        "s1_cbz": s1_cbz,
        "fav_id": fav["id"],
        "fav_orig_sha": sha256(p2_1000).hexdigest(),
        "lib_b_id": lib_b["id"],
        "s2_id": s2_id,
        "s2_b2_id": s2_b2_id,
        "s3_id": s3_id,
        "s3_b1_id": s3_b1_id,
        "custom_hashes": {p: sha256(p.read_bytes()).hexdigest() for p in custom_files},
    }


def _verify_v412_preset_switching(context, page, call, root, fx):
    uid = fx["uid"]
    s1_id = fx["s1_id"]
    fav_id = fx["fav_id"]
    _open_library_cover_modal(page, fx["lib_a_id"])
    with page.expect_response(
        lambda res: urlsplit(res.url).path == "/admin/api/cover-jobs" and res.request.method == "POST"
    ) as start_resp:
        page.locator("#cover-start").click()
    assert start_resp.value.status == 202, start_resp.value.status
    expect(page.locator("#modal-backdrop")).to_have_count(0)
    page.wait_for_load_state("networkidle")
    _wait_cover_job_success(call, fx["lib_a_id"])

    row = _read_series_thumb_row(root, s1_id)
    master_path = root / "data" / "thumbnails" / "originals" / "series" / row["path"]
    assert master_path.is_file(), f"missing series master on disk: {master_path}"
    master_bytes = master_path.read_bytes()
    m_fmt, m_w, m_h = _image_format_and_size(master_bytes)
    assert m_fmt == "png" and max(m_w, m_h) > 600 and (m_w, m_h) == (1000, 1500), (m_fmt, m_w, m_h)
    master_sha = sha256(master_bytes).hexdigest()

    _fetch_image_checked(context, f"/api/v1/series/{s1_id}/thumbnail?u={uid}&v=e1hd", "jpeg", (400, 600))
    derived_e1 = root / "data" / "thumbnails" / "derived" / "e1"
    assert derived_e1.is_dir(), f"expected derived generation dir {derived_e1}"
    fav_thumb_before, _, _, _ = _fetch_image_checked(
        context, f"/api/v1/page-favorites/{fav_id}/thumbnail", "jpeg", (426, 640),
    )

    # Delete original archive to prove every preset switch derives purely from disk master (zero unpack).
    fx["s1_cbz"].unlink()
    assert not fx["s1_cbz"].exists()

    # 1) hd (600) -> uhd (800)
    _switch_cover_preset_via_admin(page, call, root, uid, "uhd")
    _wait_path_absent(derived_e1)
    _fetch_image_checked(context, f"/api/v1/series/{s1_id}/thumbnail?u={uid}&v=e2uhd", "jpeg", (533, 800))
    assert sha256(master_path.read_bytes()).hexdigest() == master_sha
    page.goto(f"/series/{s1_id}")
    page.wait_for_function(
        """() => {
            const img = document.getElementById('series-cover-img');
            return Boolean(img && img.complete && img.naturalWidth === 533 && img.naturalHeight === 800);
        }""",
        timeout=10000,
    )

    # 2) uhd (800) -> compact (420), while page-favorites thumbnail stays independently at 640px.
    derived_e2 = root / "data" / "thumbnails" / "derived" / "e2"
    _switch_cover_preset_via_admin(page, call, root, uid, "compact")
    _wait_path_absent(derived_e2)
    _fetch_image_checked(context, f"/api/v1/series/{s1_id}/thumbnail?u={uid}&v=e3compact", "jpeg", (280, 420))
    fav_thumb_compact, _, fav_w, fav_h = _fetch_image_checked(
        context, f"/api/v1/page-favorites/{fav_id}/thumbnail", "jpeg", (426, 640),
    )
    assert max(fav_w, fav_h) == 640 and fav_thumb_compact == fav_thumb_before

    # 3) compact (420) -> hd (600) restore default
    derived_e3 = root / "data" / "thumbnails" / "derived" / "e3"
    _switch_cover_preset_via_admin(page, call, root, uid, "hd")
    _wait_path_absent(derived_e3)
    _fetch_image_checked(context, f"/api/v1/series/{s1_id}/thumbnail?u={uid}&v=e4hd", "jpeg", (400, 600))
    assert sha256(master_path.read_bytes()).hexdigest() == master_sha
    print("PASS v4.12 dual-layer master & cover_size_preset 600->800->420->600 zero-unpack switching verified")
    return {"s1_master_path": master_path, "s1_master_sha": master_sha, "fav_thumb_sha": sha256(fav_thumb_before).hexdigest()}


def _verify_v412_force_reextract_and_protection(context, page, call, root, fx):
    uid = fx["uid"]
    lib_b_id = fx["lib_b_id"]
    s2_id = fx["s2_id"]

    # Seed an initial valid series_thumbnails row, then swap disk + DB to a pre-v4.12 flat 200x300 legacy cache.
    init_run = call("POST", "/admin/api/cover-jobs", {
        "libraryId": lib_b_id, "missingUnbound": False, "includeMatched": True, "all": True, "limit": 0,
    })
    _wait_cover_job_success(call, lib_b_id)
    row_before = _read_series_thumb_row(root, s2_id)
    old_master = root / "data" / "thumbnails" / "originals" / "series" / row_before["path"]
    if old_master.exists():
        old_master.unlink()
    legacy_png = png_page(19, width=200, height=300)
    legacy_flat = root / "data" / "thumbnails" / "series" / "legacy_v412_300.png"
    legacy_flat.parent.mkdir(parents=True, exist_ok=True)
    legacy_flat.write_bytes(legacy_png)
    with closing(_open_main_db(root)) as db:
        db.execute(
            """UPDATE series_thumbnails
               SET path='legacy_v412_300.png', media_type='image/png', width=200, height=300, size=?
               WHERE series_id=?""",
            (len(legacy_png), row_before["internal_id"]),
        )
        db.commit()
    _fetch_image_checked(context, f"/api/v1/series/{s2_id}/thumbnail?u={uid}&v=legacy300", "png", (200, 300))

    # Open modal via real browser on /admin?tab=libraries and test #cover-job-force linkage.
    _open_library_cover_modal(page, lib_b_id)
    force_cb = page.locator("#cover-job-force")
    unbound_cb = page.locator("#cover-unbound")
    all_cb = page.locator("#cover-all")
    limit_input = page.locator("#cover-limit")
    expect(force_cb).not_to_be_checked()
    expect(unbound_cb).to_be_checked()
    expect(unbound_cb).to_be_enabled()
    force_cb.check()
    expect(unbound_cb).not_to_be_checked()
    expect(unbound_cb).to_be_disabled()
    expect(all_cb).to_be_checked()
    expect(all_cb).to_be_disabled()
    expect(limit_input).to_be_disabled()

    with page.expect_response(
        lambda res: urlsplit(res.url).path == "/admin/api/cover-jobs" and res.request.method == "POST"
    ) as force_resp:
        page.locator("#cover-start").click()
    assert force_resp.value.status == 202, force_resp.value.status
    sent = force_resp.value.request.post_data_json
    assert sent["force"] is True and sent["missingUnbound"] is False and sent["all"] is True, sent
    assert force_resp.value.json()["mode"] == "force_all"
    expect(page.locator("#modal-backdrop")).to_have_count(0)
    page.wait_for_load_state("networkidle")
    _wait_cover_job_success(call, lib_b_id, expected_mode="force_all", prev_id=init_run["id"])

    assert not legacy_flat.exists(), "legacy 300px flat cache file must be removed by force re-extract"
    row_after = _read_series_thumb_row(root, s2_id)
    s2_master = root / "data" / "thumbnails" / "originals" / "series" / row_after["path"]
    assert s2_master.is_file(), f"missing upgraded master: {s2_master}"
    m_fmt, m_w, m_h = _image_format_and_size(s2_master.read_bytes())
    assert m_fmt == "jpeg" and (m_w, m_h) == (1066, 1600), (m_fmt, m_w, m_h)
    _fetch_image_checked(context, f"/api/v1/series/{s2_id}/thumbnail?u={uid}&v=reextracted", "jpeg", (399, 600))

    # Custom book-covers/ and series metadata binding must remain 100% intact.
    for path, want_sha in fx["custom_hashes"].items():
        assert path.is_file() and sha256(path.read_bytes()).hexdigest() == want_sha, f"custom cover altered: {path}"
    _fetch_image_checked(context, f"/api/v1/books/{fx['s2_b2_id']}/thumbnail?u={uid}&v=custom2", "jpeg", (360, 540))
    _fetch_image_checked(context, f"/api/v1/books/{fx['s3_b1_id']}/thumbnail?u={uid}&v=custom3b", "jpeg", (360, 540))
    _fetch_image_checked(context, f"/api/v1/series/{fx['s3_id']}/thumbnail?u={uid}&v=custom3", "jpeg", (360, 540))
    s2_detail = call("GET", f"/api/v1/series/{s2_id}")
    meta = s2_detail.get("metadata", {})
    assert meta.get("title") == "V412 Bound Title", meta
    assert meta.get("summary") == "Protected manual binding", meta
    assert "V412元数据保护" in (meta.get("tags") or []), meta
    print("PASS v4.12 #cover-job-force UI linkage, 300px legacy upgrade, and custom-cover/metadata protection verified")
    return {"s2_master_path": s2_master, "s2_master_sha": sha256(s2_master.read_bytes()).hexdigest()}


def _verify_v412_cache_stats_and_derived_clear(context, page, call, root, fx, masters):
    uid = fx["uid"]
    fav_id = fx["fav_id"]
    derived_root = root / "data" / "thumbnails" / "derived"
    derived_before_files = list(derived_root.rglob("*.jpg"))
    assert len(derived_before_files) >= 1, f"expected derived jpg files before clear under {derived_root}"
    # Flush the 15s adminCacheUsageTTL snapshot cached right after Scenario 1's preset save
    # (range cache is empty for local libraries and leaves thumbnails/masters untouched).
    call("DELETE", "/admin/api/cache/range")

    page.goto("/admin?tab=settings")
    derived_btn = page.locator('button[data-clear-cache="thumbnail_derived"]')
    expect(derived_btn).to_be_visible()
    page.wait_for_load_state("networkidle")

    cache_card = page.locator(".card", has=derived_btn)
    for label in ("派生缩略图缓存", "本地归档封面母本", "Bangumi 封面缓存"):
        expect(cache_card).to_contain_text(label)
    derived_box = page.locator(".stat-box", has_text="派生缩略图缓存")
    expect(derived_box).not_to_contain_text("· 0 张")
    stats_before = call("GET", "/admin/api/cache")
    assert stats_before["derivedThumbnails"]["files"] >= 1, stats_before
    assert stats_before["seriesThumbnails"]["files"] >= 2, stats_before

    with page.expect_response(
        lambda res: urlsplit(res.url).path == "/admin/api/cache/thumbnail_derived"
        and res.request.method == "DELETE"
    ) as clear_resp:
        derived_btn.click()
    assert clear_resp.value.status == 204, clear_resp.value.status
    expect(derived_box).to_contain_text("0 张")
    page.wait_for_load_state("networkidle")

    stats_after = call("GET", "/admin/api/cache")
    assert stats_after["derivedThumbnails"]["files"] == 0 and stats_after["derivedThumbnails"]["bytes"] == 0, stats_after
    assert stats_after["seriesThumbnails"]["files"] >= 2, stats_after
    assert list(derived_root.rglob("*.jpg")) == [], f"derived files remained after clear: {list(derived_root.rglob('*.jpg'))}"

    # Masters, custom book-covers/, and page-favorites (original + thumbnail + SPA page) stay 100% intact.
    assert sha256(masters["s1_master_path"].read_bytes()).hexdigest() == masters["s1_master_sha"]
    assert sha256(masters["s2_master_path"].read_bytes()).hexdigest() == masters["s2_master_sha"]
    for path, want_sha in fx["custom_hashes"].items():
        assert path.is_file() and sha256(path.read_bytes()).hexdigest() == want_sha
    fav_orig, _, _, _ = _fetch_image_checked(context, f"/api/v1/page-favorites/{fav_id}/image", "png", (1000, 1500))
    assert sha256(fav_orig).hexdigest() == fx["fav_orig_sha"]
    fav_thumb, _, _, _ = _fetch_image_checked(context, f"/api/v1/page-favorites/{fav_id}/thumbnail", "jpeg", (426, 640))
    assert sha256(fav_thumb).hexdigest() == masters["fav_thumb_sha"]

    page.goto("/page-favorites")
    expect(page.locator("#page-favorites-section")).to_be_visible()
    page.wait_for_function(
        "() => [...document.querySelectorAll('#page-favorites-section img')].some(i => i.complete && i.naturalWidth > 0)",
        timeout=10000,
    )
    # Re-requesting Series 1 cover re-derives cleanly from preserved master with deleted CBZ.
    _fetch_image_checked(context, f"/api/v1/series/{fx['s1_id']}/thumbnail?u={uid}&v=postclear", "jpeg", (400, 600))
    print("PASS v4.12 split cache stats card and thumbnail_derived clear asset protection verified")


def _inspect_exported_sqlite(out_path, label, want_quality, want_fmt, want_size):
    raw = out_path.read_bytes()
    assert raw.startswith(b"SQLite format 3\x00"), f"{label}: invalid SQLite header len={len(raw)}"
    with closing(sqlite3.connect(out_path)) as db:
        q_row = db.execute("SELECT value FROM meta WHERE key='cover_quality'").fetchone()
        assert q_row is not None and q_row[0] == want_quality, (label, q_row)
        e_row = db.execute("SELECT cover_blob FROM entries WHERE title='V412 HiRes Export'").fetchone()
        assert e_row is not None and e_row[0], f"{label}: missing cover_blob for V412 HiRes Export"
        fmt, w, h = _image_format_and_size(bytes(e_row[0]))
        assert fmt == want_fmt and (w, h) == want_size, (label, fmt, w, h, want_fmt, want_size)
        return w, h


def _export_sqlite_via_ui(page, quality_sel, dl_btn, export_dir, quality):
    quality_sel.select_option(quality)
    with page.expect_download() as dl_info, page.expect_response(
        lambda res: urlsplit(res.url).path == "/admin/api/metadata/export-library-source"
        and res.request.method == "POST"
    ) as resp_info:
        dl_btn.click()
    assert resp_info.value.status == 200, resp_info.value.status
    assert resp_info.value.request.post_data_json["coverQuality"] == quality
    out_path = export_dir / f"export-{quality}.sqlite"
    dl_info.value.save_as(out_path)
    return out_path


def _verify_v412_sqlite_export_cover_quality(page, root, fx):
    page.goto("/admin?tab=bangumi")
    card = page.locator("#extmeta-lib-export-card")
    expect(card).to_be_visible()
    page.wait_for_load_state("networkidle")

    lib_cb = card.locator(f'input[data-extmeta-libexp-lib="{fx["lib_a_id"]}"]')
    expect(lib_cb).to_be_visible()
    lib_cb.check()

    mode_sel = page.locator("#extmeta-libexp-cover-mode")
    quality_sel = page.locator("#ext-lib-export-cover-quality")
    mode_sel.select_option("none")
    expect(quality_sel).to_be_disabled()
    mode_sel.select_option("all_covers")
    expect(quality_sel).to_be_enabled()

    dl_btn = page.locator("#extmeta-libexp-download-btn")
    export_dir = root / "v412_exports"
    export_dir.mkdir(exist_ok=True)

    der_path = _export_sqlite_via_ui(page, quality_sel, dl_btn, export_dir, "derived")
    der_w, der_h = _inspect_exported_sqlite(der_path, "derived", "derived", "jpeg", (400, 600))

    orig_path = _export_sqlite_via_ui(page, quality_sel, dl_btn, export_dir, "original")
    orig_w, orig_h = _inspect_exported_sqlite(orig_path, "original", "original", "png", (1000, 1500))
    assert orig_w > der_w and orig_h > der_h, ((orig_w, orig_h), (der_w, der_h))
    page.wait_for_load_state("networkidle")
    print("PASS v4.12 offline .sqlite export coverQuality UI gating and derived/original BLOB dimensions verified")


def verify_v412_dual_layer_covers_and_export(context, origin, root, page):
    """Verify v4.12 dual-layer cover presets, force re-extract, split cache clear, and SQLite export quality."""
    headers = {"Origin": origin, "X-FK115-UI": "1"}

    def call(method, path, data=None):
        result = context.request.fetch(path, method=method, headers=headers, data=data)
        assert result.ok, f"{method} {path}: HTTP {result.status} {result.text()}"
        return result.json() if result.status != 204 else None

    fx = _seed_v412_cover_libraries(context, origin, root, call)
    masters = _verify_v412_preset_switching(context, page, call, root, fx)
    masters.update(_verify_v412_force_reextract_and_protection(context, page, call, root, fx))
    _verify_v412_cache_stats_and_derived_clear(context, page, call, root, fx, masters)
    _verify_v412_sqlite_export_cover_quality(page, root, fx)


def verify_v413_legacy_cover_preset_and_bilingual_headliners(context, origin, root, page):
    """Verify #35 one-time legacy_400 cover transition UI and #30+1A bilingual headliner ordering."""
    # 1. #35: Simulate legacy upgraded DB (books exist, cover_size_preset & cover_preset_epoch absent -> epoch 0).
    with closing(_open_main_db(root)) as db:
        db.execute("DELETE FROM settings WHERE key IN ('cover_size_preset', 'cover_preset_epoch')")
        db.commit()

    page.goto(f"{origin}/admin?tab=settings")
    preset_sel = page.locator("#set-cover-size-preset")
    expect(preset_sel).to_be_visible()
    page.wait_for_load_state("networkidle")
    expect(preset_sel.locator('option[value="legacy_400"]')).to_have_count(1)
    expect(preset_sel).to_have_value("legacy_400")

    # Save an unrelated setting while staying on legacy_400: cover_size_preset must be omitted and legacy_400 preserved.
    prefetch_input = page.locator('input[name="page_prefetch_count"]')
    prefetch_input.fill("3")
    page.evaluate("() => { document.getElementById('sys-settings-form').dataset.e2eStale = '1'; }")
    with page.expect_response(
        lambda res: urlsplit(res.url).path == "/admin/api/settings" and res.request.method == "PUT"
    ) as unrelated_resp:
        page.locator('#sys-settings-form button[type="submit"]').click()
    assert unrelated_resp.value.status == 200, unrelated_resp.value.status
    unrelated_sent = unrelated_resp.value.request.post_data_json
    assert "cover_size_preset" not in unrelated_sent, unrelated_sent
    page.wait_for_function(
        "() => { const f = document.getElementById('sys-settings-form'); return Boolean(f && !f.dataset.e2eStale); }",
        timeout=10000,
    )
    page.wait_for_load_state("networkidle")
    expect(page.locator('input[name="page_prefetch_count"]')).to_have_value("3")
    expect(page.locator("#set-cover-size-preset")).to_have_value("legacy_400")
    expect(page.locator('#set-cover-size-preset option[value="legacy_400"]')).to_have_count(1)

    # Explicitly select hd (600px) and save: legacy_400 must vanish permanently and persist across reload.
    page.locator("#set-cover-size-preset").select_option("hd")
    expect(page.locator("#set-cover-size-preset")).to_have_value("hd")
    page.evaluate("() => { document.getElementById('sys-settings-form').dataset.e2eStale = '1'; }")
    with page.expect_response(
        lambda res: urlsplit(res.url).path == "/admin/api/settings" and res.request.method == "PUT"
    ) as hd_resp:
        page.locator('#sys-settings-form button[type="submit"]').click()
    assert hd_resp.value.status == 200, hd_resp.value.status
    assert hd_resp.value.request.post_data_json.get("cover_size_preset") == "hd", hd_resp.value.request.post_data_json
    hd_body = hd_resp.value.json()
    assert hd_body.get("cover_size_preset") == "hd" and hd_body.get("cover_size_preset_legacy") == "false", hd_body
    page.wait_for_function(
        "() => { const f = document.getElementById('sys-settings-form'); return Boolean(f && !f.dataset.e2eStale); }",
        timeout=10000,
    )
    page.wait_for_load_state("networkidle")
    expect(page.locator('#set-cover-size-preset option[value="legacy_400"]')).to_have_count(0)
    expect(page.locator("#set-cover-size-preset")).to_have_value("hd")

    page.reload()
    expect(page.locator("#set-cover-size-preset")).to_be_visible()
    page.wait_for_load_state("networkidle")
    expect(page.locator('#set-cover-size-preset option[value="legacy_400"]')).to_have_count(0)
    expect(page.locator("#set-cover-size-preset")).to_have_value("hd")
    print("PASS v4.13 #35 legacy_400 one-time cover transition verified (keep on unrelated save, disappear after hd save)")

    # 2. #30 + 1A: Language-adaptive offline metadata headliner ordering (EN -> MangaBaka first, zh-CN -> Bangumi first).
    try:
        lang_btn = page.locator('[data-lang-btn="1"]').first
        expect(lang_btn).to_be_visible()
        lang_btn.click()
        page.wait_for_function("() => document.documentElement.lang === 'en'", timeout=5000)

        page.goto(f"{origin}/admin?tab=bangumi")
        mb_primary = page.locator('#extmeta-mangabaka-card[data-extmeta-primary-headliner="mangabaka"]')
        bgm_secondary = page.locator('details.card-collapse[data-extmeta-secondary-headliner="bangumi"]')
        expect(mb_primary).to_be_visible()
        expect(bgm_secondary).to_be_visible()
        page.wait_for_load_state("networkidle")
        expect(mb_primary).to_contain_text("MangaBaka Global Offline Database")
        assert bgm_secondary.evaluate("el => el.open") is False, "Bangumi details must start collapsed in EN"
        en_order_ok = page.evaluate(
            """() => {
                const mb = document.querySelector('#extmeta-mangabaka-card[data-extmeta-primary-headliner="mangabaka"]');
                const bgm = document.querySelector('details.card-collapse[data-extmeta-secondary-headliner="bangumi"]');
                return Boolean(mb && bgm && (mb.compareDocumentPosition(bgm) & Node.DOCUMENT_POSITION_FOLLOWING));
            }"""
        )
        assert en_order_ok, "EN locale must place MangaBaka primary card before collapsed Bangumi details"

        # Toggle back to zh-CN and verify Bangumi returns to top while MangaBaka folds below.
        page.locator('[data-lang-btn="1"]').first.click()
        page.wait_for_function("() => document.documentElement.lang === 'zh-CN'", timeout=5000)
        mb_secondary = page.locator('details.card-collapse[data-extmeta-secondary-headliner="mangabaka"]')
        expect(mb_secondary).to_be_visible()
        page.wait_for_load_state("networkidle")
        assert mb_secondary.evaluate("el => el.open") is False, "MangaBaka details must start collapsed in zh-CN"
        zh_order_ok = page.evaluate(
            """() => {
                const bgmH3 = Array.from(document.querySelectorAll('#admin-tab-body h3')).find(el => el.textContent.trim() === 'Bangumi 离线索引库');
                const mb = document.querySelector('details.card-collapse[data-extmeta-secondary-headliner="mangabaka"]');
                return Boolean(bgmH3 && mb && (bgmH3.compareDocumentPosition(mb) & Node.DOCUMENT_POSITION_FOLLOWING));
            }"""
        )
        assert zh_order_ok, "zh-CN locale must place Bangumi card before collapsed MangaBaka details"
        print("PASS v4.13 #30+1A bilingual headliner ordering verified (EN MangaBaka first / zh-CN Bangumi first)")
    finally:
        if page.evaluate("() => document.documentElement.lang") != "zh-CN":
            page.evaluate("() => window.__MA_SET_LANG__ && window.__MA_SET_LANG__('zh-CN')")
            page.wait_for_function("() => document.documentElement.lang === 'zh-CN'", timeout=5000)


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("server", type=Path)
    args = parser.parse_args()
    with tempfile.TemporaryDirectory(prefix="mangaalpha-detail-e2e-") as directory:
        root = Path(directory)
        with temporary_server(args.server.resolve(), root) as origin, sync_playwright() as playwright:
            browser_name, browser = launch_e2e_browser(playwright)
            context = browser.new_context(base_url=origin)
            sid, bid = seed(context, origin, root)
            verify(context, origin, root, sid, bid, browser_name=browser_name)
            context.close()
            browser.close()


if __name__ == "__main__":
    main()
