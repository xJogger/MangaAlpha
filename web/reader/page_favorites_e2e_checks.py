"""Real-backend Playwright E2E checks for single-page favorites (Web Reader star + 3rd Tab gallery + offline survival)."""

from __future__ import annotations

from pathlib import Path
import time
from zipfile import ZipFile

from playwright.sync_api import expect

from e2e_harness import ensure_reader_overlay_visible, png_page


def _write_cbz(path: Path, page_numbers: tuple[int, ...]) -> None:
    path.parent.mkdir(parents=True, exist_ok=True)
    with ZipFile(path, "w") as zf:
        for num in page_numbers:
            zf.writestr(f"{num:03d}.png", png_page(num))


def _wait_for_books(api, lib_id: str, expected_names: set[str], timeout_sec: float = 15.0) -> list[dict]:
    deadline = time.monotonic() + timeout_sec
    last_names: set[str] = set()
    while time.monotonic() < deadline:
        resp = api("GET", f"/api/v1/books?library_id={lib_id}&size=50")
        items = resp.get("content") or []
        last_names = {item.get("name", "") for item in items}
        if last_names == expected_names:
            return items
        time.sleep(0.1)
    raise AssertionError(f"timed out waiting for books {expected_names}, got {last_names}")


def verify_page_favorites(context, origin: str, root: Path) -> None:
    """Exercises Web Reader star toggle, /page-favorites 3rd tab gallery, lightbox, offline survival, and deletion."""
    headers = {"Origin": origin, "X-FK115-UI": "1"}

    def api(method: str, path: str, data=None):
        res = context.request.fetch(path, method=method, data=data, headers=headers)
        assert res.ok, f"{method} {path} returned HTTP {res.status}: {res.text()}"
        return res.json() if res.status != 204 else None

    lib_dir = root / "page-fav-lib"
    target_cbz = lib_dir / "星标测试作品" / "Vol01.cbz"
    keep_cbz = lib_dir / "保底作品" / "Keep01.cbz"
    _write_cbz(target_cbz, (1, 2, 3))
    _write_cbz(keep_cbz, (1,))

    lib = api("POST", "/admin/api/libraries", {
        "name": "PageFav E2E Lib",
        "providerType": "local",
        "rootPath": str(lib_dir),
    })
    lib_id = lib["id"]
    api("POST", "/admin/api/scans", {"libraryId": lib_id})
    books = _wait_for_books(api, lib_id, {"Vol01.cbz", "Keep01.cbz"})
    target_book = next(b for b in books if b["name"] == "Vol01.cbz")
    book_id = target_book["id"]
    series_id = target_book["seriesId"]

    page = context.new_page()
    try:
        # 1. Open Web Reader on desktop viewport -> toggle toolbar star on page 1 -> verify persistence across reload.
        page.set_viewport_size({"width": 1280, "height": 800})
        page.goto(f"/reader/series/{series_id}/book/{book_id}")
        expect(page.locator("img").first).to_be_visible(timeout=20000)
        star_btn = page.locator('[data-reader-page-favorite="true"][data-reader-page-favorite-variant="desktop"]').first
        ensure_reader_overlay_visible(page, star_btn, click_xy=(640, 400))
        expect(star_btn).to_be_enabled(timeout=15000)
        expect(star_btn).to_have_attribute("data-reader-page-favorite-active", "false")
        star_btn.click()
        if star_btn.get_attribute("aria-haspopup") == "menu":
            pick = page.locator("[data-reader-page-favorite-side]").filter(has_text="第 1 页").first
            expect(pick).to_be_visible(timeout=5000)
            pick.click()
        expect(star_btn).to_have_attribute("data-reader-page-favorite-active", "true", timeout=15000)

        page.reload()
        expect(page.locator("img").first).to_be_visible(timeout=20000)
        star_btn = page.locator('[data-reader-page-favorite="true"][data-reader-page-favorite-variant="desktop"]').first
        ensure_reader_overlay_visible(page, star_btn, click_xy=(640, 400))
        expect(star_btn).to_be_enabled(timeout=15000)
        expect(star_btn).to_have_attribute("data-reader-page-favorite-active", "true", timeout=15000)

        # 2. Navigate to /collections -> switch to 3rd Tab (/page-favorites) -> hard reload (SPA route 200 OK).
        page.goto("/collections")
        pf_tab = page.locator('[data-booklist-tab="page-favorites"]')
        expect(pf_tab).to_be_visible(timeout=10000)
        pf_tab.click()
        expect(page.locator("#page-favorites-section")).to_be_visible(timeout=10000)
        assert page.url.endswith("/page-favorites"), f"unexpected URL: {page.url}"

        page.reload()
        expect(page.locator("#page-favorites-section")).to_be_visible(timeout=10000)
        card = page.locator("[data-pf-card]").first
        expect(card).to_be_visible(timeout=10000)
        thumb = card.locator("img")
        expect(thumb).to_have_js_property("complete", True, timeout=10000)
        assert thumb.evaluate("(img) => img.naturalWidth") > 0

        # Mobile responsive + light/dark zero horizontal overflow check.
        for theme in ("light", "dark"):
            page.evaluate("(t) => document.documentElement.dataset.theme = t", theme)
            for width in (360, 390):
                page.set_viewport_size({"width": width, "height": 790})
                assert page.evaluate("document.documentElement.scrollWidth <= innerWidth"), (
                    f"/page-favorites horizontal overflow at {width}px in {theme}"
                )

        # 3. Lightbox shows high-res image, enabled jump link, and UTF-8 download URL.
        page.set_viewport_size({"width": 1280, "height": 800})
        card.click()
        expect(page.locator("#pf-lightbox")).to_be_visible(timeout=10000)
        lb_img = page.locator("#pf-lightbox-img")
        expect(lb_img).to_have_js_property("complete", True, timeout=10000)
        assert lb_img.evaluate("(img) => img.naturalWidth") > 0
        jump_btn = page.locator("#pf-lightbox-jump-btn")
        expect(jump_btn).to_be_visible()
        jump_href = jump_btn.get_attribute("href") or ""
        assert f"/reader/series/{series_id}/book/{book_id}?page=1" in jump_href, jump_href

        dl_href = page.locator("#pf-lightbox-download-btn").get_attribute("href") or ""
        assert "download=1" in dl_href, dl_href
        dl_res = context.request.get(dl_href)
        assert dl_res.ok, f"download returned HTTP {dl_res.status}"
        cd = dl_res.headers.get("content-disposition", "")
        assert "attachment;" in cd and "filename*=UTF-8''" in cd, f"bad Content-Disposition: {cd!r}"
        page.keyboard.press("Escape")
        expect(page.locator("#pf-lightbox")).to_have_count(0)

        # 4. Offline survival (UD-01 & UD-03): delete CBZ + rescan -> card & lightbox images still load!
        target_cbz.unlink()
        api("POST", "/admin/api/scans", {"libraryId": lib_id})
        _wait_for_books(api, lib_id, {"Keep01.cbz"})

        page.reload()
        card = page.locator("[data-pf-card]").first
        expect(card).to_be_visible(timeout=10000)
        expect(card.locator(".pf-offline-badge")).to_be_visible()
        thumb = card.locator("img")
        expect(thumb).to_have_js_property("complete", True, timeout=10000)
        assert thumb.evaluate("(img) => img.naturalWidth") > 0

        card.click()
        expect(page.locator("#pf-lightbox-offline-note")).to_be_visible(timeout=10000)
        expect(page.locator("#pf-lightbox-jump-btn")).to_be_disabled()
        lb_img = page.locator("#pf-lightbox-img")
        expect(lb_img).to_have_js_property("complete", True, timeout=10000)
        assert lb_img.evaluate("(img) => img.naturalWidth") > 0

        # 5. Unfavorite from lightbox -> gallery empties cleanly.
        page.locator("#pf-lightbox-delete-btn").click()
        expect(page.locator("#pf-empty-box")).to_be_visible(timeout=10000)
        print("Single-page favorites E2E (reader star, 3rd-tab gallery, lightbox, offline survival, delete) passed")
    finally:
        page.close()
