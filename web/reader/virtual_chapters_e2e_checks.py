"""Real-backend Playwright E2E checks for #25 single-archive multi-subfolder virtual chapters."""

from __future__ import annotations

from contextlib import closing
from pathlib import Path
import sqlite3
import time
from urllib.parse import urlsplit
from zipfile import ZIP_STORED, ZipFile

from playwright.sync_api import expect

from e2e_harness import png_page


def _write_flat_cbz(path: Path, page_count: int = 2) -> None:
    path.parent.mkdir(parents=True, exist_ok=True)
    with ZipFile(path, "w", compression=ZIP_STORED) as zf:
        for i in range(1, page_count + 1):
            zf.writestr(f"{i:03d}.png", png_page(i))


def _write_pack_cbz(path: Path, chapter_prefix: str, chapter_count: int, pages_per_ch: int = 2) -> None:
    path.parent.mkdir(parents=True, exist_ok=True)
    raw_pages = [png_page(i) for i in range(1, pages_per_ch + 1)]
    with ZipFile(path, "w", compression=ZIP_STORED) as zf:
        for ch in range(1, chapter_count + 1):
            folder = f"{chapter_prefix}{ch:03d}"
            for p_idx, raw in enumerate(raw_pages, start=1):
                zf.writestr(f"{folder}/{p_idx:03d}.png", raw)


def _wait_for_books(api, lib_id: str, expected_names: set[str], timeout_sec: float = 20.0) -> list[dict]:
    deadline = time.monotonic() + timeout_sec
    last_names: set[str] = set()
    while time.monotonic() < deadline:
        resp = api("GET", f"/api/v1/books?library_id={lib_id}&size=50&collapseVirtualPacks=true")
        items = resp.get("content") or []
        last_names = {item.get("name", "") for item in items}
        if last_names == expected_names:
            return items
        time.sleep(0.1)
    raise AssertionError(f"timed out waiting for books {expected_names}, got {last_names}")


def _assert_no_mobile_overflow(page, label: str) -> None:
    for theme in ("light", "dark"):
        page.evaluate("(t) => document.documentElement.dataset.theme = t", theme)
        for width in (360, 390):
            page.set_viewport_size({"width": width, "height": 790})
            ok = page.evaluate("document.documentElement.scrollWidth <= innerWidth")
            assert ok, f"{label}: horizontal overflow at {width}px ({theme})"
    page.set_viewport_size({"width": 1280, "height": 800})


def verify_virtual_chapters_ui(context, origin: str, root: Path) -> None:
    """Verifies zero implicit unpack, Case 1 flat pack + >50 pills + reader progress, Case 2 drawer, and admin batch parse."""
    headers = {"Origin": origin, "X-FK115-UI": "1"}

    def api(method: str, path: str, data=None):
        res = context.request.fetch(path, method=method, data=data, headers=headers)
        assert res.ok, f"{method} {path} returned HTTP {res.status}: {res.text()}"
        return res.json() if res.status != 204 else None

    lib_dir = root / "vc-e2e-lib"
    _write_pack_cbz(lib_dir / "VC Single Pack" / "Full55.cbz", "Ch", 55, 4)
    _write_flat_cbz(lib_dir / "VC Mixed Series" / "Vol01.cbz", 2)
    _write_pack_cbz(lib_dir / "VC Mixed Series" / "Vol02-04.cbz", "Ch", 3, 2)
    _write_flat_cbz(lib_dir / "VC Mixed Series" / "Vol05.cbz", 2)
    _write_pack_cbz(lib_dir / "VC Batch Series" / "BatchPack.cbz", "Ep", 3, 2)

    lib = api("POST", "/admin/api/libraries", {
        "name": "VC E2E Lib",
        "providerType": "local",
        "rootPath": str(lib_dir),
    })
    lib_id = lib["id"]
    api("POST", "/admin/api/scans", {"libraryId": lib_id})
    books = _wait_for_books(api, lib_id, {"Full55.cbz", "Vol01.cbz", "Vol02-04.cbz", "Vol05.cbz", "BatchPack.cbz"})
    by_name = {b["name"]: b for b in books}
    single_pack = by_name["Full55.cbz"]
    mixed_pack = by_name["Vol02-04.cbz"]
    batch_pack = by_name["BatchPack.cbz"]
    single_sid = single_pack["seriesId"]
    mixed_sid = mixed_pack["seriesId"]

    page = context.new_page()
    parse_posts: list[str] = []
    page.on("request", lambda req: parse_posts.append(urlsplit(req.url).path) if req.method == "POST" and "/virtual-chapters/parse" in req.url else None)

    try:
        page.set_viewport_size({"width": 1280, "height": 800})

        # 1. Opening unparsed series triggers ZERO implicit unpack (0 POST /parse, 0 DB virtual chapters).
        page.goto(f"/series/{single_sid}")
        parse_btn = page.locator(f'button[data-book-parse-vc="{single_pack["id"]}"]')
        expect(parse_btn).to_be_visible(timeout=10000)
        page.wait_for_load_state("networkidle")
        assert parse_posts == [], f"opening unparsed series must not POST /parse: {parse_posts}"
        with closing(sqlite3.connect(root / "data" / "fake-komga-115.db")) as db:
            db.execute("PRAGMA writable_schema=ON")
            vc_rows = db.execute("SELECT COUNT(*) FROM book_virtual_chapters").fetchone()[0]
        assert vc_rows == 0, f"expected 0 virtual chapters before explicit parse, got {vc_rows}"

        # 2. Explicit parse -> Case 1 single-pack flattening + >50 segment jump pills + reader progress.
        parse_btn.click()
        banner = page.locator(f'[data-vc-single-pack="{single_pack["id"]}"]')
        expect(banner).to_be_visible(timeout=15000)
        expect(banner).to_contain_text("单包多话合集 · 共 55 话")
        expect(page.locator("[data-vc-chapter-row]")).to_have_count(50)
        page.locator('button[data-vc-seg="1"]').click()
        expect(page.locator("[data-vc-chapter-row]")).to_have_count(5)
        page.locator('button[data-vc-seg="0"]').click()
        expect(page.locator("[data-vc-chapter-row]")).to_have_count(50)
        _assert_no_mobile_overflow(page, "Case 1 single virtual pack")

        first_ch_row = page.locator("[data-vc-chapter-row]").first
        first_vc_id = first_ch_row.get_attribute("data-vc-chapter-row")
        assert first_vc_id, "missing data-vc-chapter-row id"
        first_ch_row.locator("a").first.click()
        page.wait_for_url(f"**/reader/series/{single_sid}/book/{first_vc_id}*", timeout=15000)
        expect(page.locator('img[data-reader-page-image="true"]').first).to_be_visible(timeout=20000)
        page.wait_for_function(
            "() => [...document.querySelectorAll('img[data-reader-page-image=\"true\"]')].some(i => i.naturalWidth > 0)",
            timeout=15000,
        )
        # Advance forward in the reader (default RTL uses ArrowLeft) and verify virtual chapter progress persists.
        page.keyboard.press("ArrowLeft")
        deadline = time.monotonic() + 12.0
        persisted_page = 0
        while time.monotonic() < deadline:
            chs = api("GET", f"/api/v1/books/{single_pack['id']}/virtual-chapters")
            rp = (chs[0].get("readProgress") or {}) if chs else {}
            persisted_page = int(rp.get("page") or 0)
            if persisted_page >= 2 or rp.get("completed"):
                break
            page.keyboard.press("ArrowLeft")
            time.sleep(0.3)
        else:
            raise AssertionError(f"reader did not persist virtual chapter progress (last page={persisted_page})")
        page.goto(f"/series/{single_sid}")
        ch1_row = page.locator(f'[data-vc-chapter-row="{first_vc_id}"]')
        expect(ch1_row).to_be_visible(timeout=10000)
        badge_text = ch1_row.locator(".volume-meta .badge").first.inner_text().strip()
        assert badge_text != "未读", f"expected persisted progress badge on chapter 1, got {badge_text!r}"

        # 3. Case 2 mixed series: explicit parse -> stacked pack row + drawer + pinned resume CTA enters reader.
        page.goto(f"/series/{mixed_sid}")
        mix_parse_btn = page.locator(f'button[data-book-parse-vc="{mixed_pack["id"]}"]')
        expect(mix_parse_btn).to_be_visible(timeout=10000)
        mix_parse_btn.click()
        pack_row = page.locator(f'.vc-pack-row[data-vc-pack="{mixed_pack["id"]}"]')
        expect(pack_row).to_be_visible(timeout=15000)
        expect(pack_row).to_contain_text("合集包 · 3 话 · 已读 0/3")
        _assert_no_mobile_overflow(page, "Case 2 mixed series")

        page.locator(f'button[data-vc-open-pack="{mixed_pack["id"]}"]').first.click()
        resume_cta = page.locator("#vc-drawer-resume-btn")
        expect(resume_cta).to_be_visible(timeout=10000)
        expect(page.locator("[data-vc-drawer-chapter]")).to_have_count(3)
        expect(page.locator("#vc-drawer-download")).to_have_attribute("href", f"/api/v1/books/{mixed_pack['id']}/file")
        _assert_no_mobile_overflow(page, "Case 2 pack drawer")

        resume_cta.click()
        page.wait_for_url(f"**/reader/series/{mixed_sid}/book/*", timeout=15000)
        expect(page.locator('img[data-reader-page-image="true"]').first).to_be_visible(timeout=20000)
        page.wait_for_function(
            "() => [...document.querySelectorAll('img[data-reader-page-image=\"true\"]')].some(i => i.naturalWidth > 0)",
            timeout=15000,
        )

        # 4. Admin /admin?tab=libraries "更多 ▾ -> 批量解析合集包章节" completes batch parse for BatchPack.cbz.
        page.goto("/admin?tab=libraries")
        vc_menu_btn = page.locator(f'button[data-lib-parse-vc="{lib_id}"]')
        more_trigger = page.locator(f'.action-menu:has(button[data-lib-parse-vc="{lib_id}"]) button.action-menu-trigger')
        expect(more_trigger).to_be_visible(timeout=10000)
        more_trigger.click()
        expect(vc_menu_btn).to_be_visible(timeout=5000)
        vc_menu_btn.click()

        start_btn = page.locator("#vc-batch-start")
        expect(start_btn).to_be_visible(timeout=10000)
        start_btn.click()
        expect(page.locator('[data-vc-batch-state="done"]')).to_be_visible(timeout=20000)
        batch_chs = api("GET", f"/api/v1/books/{batch_pack['id']}/virtual-chapters")
        assert len(batch_chs) == 3, f"expected 3 parsed virtual chapters for BatchPack.cbz, got {len(batch_chs)}"
        page.locator("#vc-batch-close").click()
        expect(page.locator("#vc-batch-start")).to_have_count(0)
        print("PASS #25 virtual chapters E2E (zero unpack, Case 1 >50 pills + reader, Case 2 drawer, admin batch parse) verified")
    finally:
        page.close()
