"""Exercise speech-bubble magnifier WASM/U-Net cutout, baked overrideSrc, and no-WASM-SIMD admission gate."""

import argparse
import json
import os
from pathlib import Path
import subprocess
import sys
import tempfile
import time
from zipfile import ZipFile

from playwright.sync_api import expect, sync_playwright

_READER_DIR = str(Path(__file__).resolve().parent)
if _READER_DIR not in sys.path:
    sys.path.insert(0, _READER_DIR)

from e2e_harness import (
    ReaderFixture,
    SUPPORTED_E2E_BROWSERS,
    _bub_canvas_sample,
    _bub_wait_popup,
    _bub_wait_popup_closed,
    _bubble_client_point,
    bubble_magnifier_baked_levels_invert_override_src,
    bubble_magnifier_interactions_and_modes,
    bubble_magnifier_no_wasm_simd_hidden_and_zero_fetch,
    bubbles_png_pages,
    ensure_reader_overlay_visible,
    free_loupe_desktop_and_mobile_interactions,
    launch_e2e_browser,
    reader_page,
    temporary_server,
)


def bubble_reader_zero_slope_leak_probe(fixture, root):
    """50-page flip + 5 filter preset toggles + 15 bubble sticker triggers zero-slope leak probe."""
    stress_dir = root / "bubble_stress_comic"
    series_dir = stress_dir / "BubbleStress"
    series_dir.mkdir(parents=True, exist_ok=True)
    base_pages = bubbles_png_pages()
    total_pages = 12
    with ZipFile(series_dir / "Volume 01.cbz", "w") as archive:
        for idx in range(total_pages):
            archive.writestr(f"{idx + 1:03}.png", base_pages[idx % len(base_pages)])

    library = fixture.call("POST", "/api/agent/v1/libraries", {
        "name": "Bubble stress leak probe",
        "providerType": "local",
        "rootPath": str(stress_dir),
    })
    library_id = library["id"]
    series_id = None
    stress_key = None
    try:
        fixture.call("POST", f"/api/agent/v1/libraries/{library_id}/scan")
        deadline = time.monotonic() + 15
        while True:
            items = fixture.call("GET", "/api/agent/v1/series")["items"]
            match = next((it for it in items if it.get("folderName") == "BubbleStress"), None)
            if match is not None:
                series_id = match["id"]
                books = fixture.call(
                    "GET",
                    f"/api/v1/series/{series_id}/books?unpaged=true&sort=metadata.numberSort,asc",
                )["content"]
                if books:
                    book = books[0]
                    break
            assert time.monotonic() < deadline, "stress library scan did not index BubbleStress"
            time.sleep(0.05)

        stress_key = f"webui.reader.series.{series_id}"
        fixture.settings({
            "webUI_readingMode": "0",
            "webUI_readingDirection": "0",
            "webUI_pageScaleMode": "2",
            "webUI_shouldUseAutoWebtoonMode": "false",
            "webUI_imagePreLoadAmount": "2",
        })
        fixture.settings(
            {
                "webUI_bubbleMagnifier": json.dumps(
                    {
                        "enabled": True,
                        "showOutlines": False,
                        "zoom": "2",
                        "displayStyle": "natural_sticker",
                    }
                ),
                "webUI_customFilter": None,
            },
            key=stress_key,
        )
        fixture.call("PATCH", fixture.progress(book), {"page": 1, "completed": False})

        with reader_page(fixture) as page:
            def wait_page_ready(num):
                alt = f"Page #{num}"
                page.locator(f'img[data-reader-page-image="true"][alt="{alt}"]').wait_for(
                    state="visible", timeout=20000
                )
                page.wait_for_function(
                    """(alt) => {
                        const img = document.querySelector(
                            `img[data-reader-page-image="true"][alt="${alt}"]`
                        );
                        return Boolean(img && img.complete && img.naturalWidth > 0);
                    }""",
                    arg=alt,
                    timeout=20000,
                )

            def turn_to_page(target_num, direction):
                key = "ArrowRight" if direction > 0 else "ArrowLeft"
                target_alt = f"Page #{target_num}"
                target_img = page.locator(f'img[data-reader-page-image="true"][alt="{target_alt}"]')
                deadline = time.monotonic() + 20.0
                last_press = None
                while time.monotonic() < deadline:
                    if target_img.count() > 0 and target_img.first.is_visible():
                        wait_page_ready(target_num)
                        return
                    now = time.monotonic()
                    if last_press is None or now - last_press >= 0.4:
                        page.keyboard.press(key)
                        last_press = now
                    page.wait_for_timeout(40)
                wait_page_ready(target_num)

            def read_diag():
                return page.evaluate(
                    """() => new Promise((resolve) => {
                        requestAnimationFrame(() => requestAnimationFrame(() => {
                            const fn = window.__MA_READER_DIAG__;
                            resolve(typeof fn === 'function' ? fn() : null);
                        }));
                    })"""
                )

            def apply_filter_preset(preset_label, expect_blob, current_page_num):
                alt = f"Page #{current_page_num}"
                prev_src = page.evaluate(
                    """(alt) => {
                        const img = document.querySelector(
                            `img[data-reader-page-image="true"][alt="${alt}"]`
                        );
                        return img ? (img.currentSrc || img.src || '') : '';
                    }""",
                    alt,
                )
                filter_btn = page.get_by_role("button", name="调色与抗撞网", exact=True)
                ensure_reader_overlay_visible(page, filter_btn, hotkey="m", timeout=10.0)
                filter_btn.click()
                preset = page.get_by_role("button", name=preset_label, exact=True)
                expect(preset).to_be_visible(timeout=10000)
                preset.click()
                dialog = page.locator('[role="dialog"]')
                if dialog.count() > 0 and dialog.first.is_visible():
                    try:
                        dialog.first.evaluate("el => el.focus()")
                    except Exception:
                        pass
                    page.keyboard.press("Escape")
                    try:
                        dialog.first.wait_for(state="hidden", timeout=1500)
                    except Exception:
                        vp = page.viewport_size or {"width": 1100, "height": 800}
                        page.mouse.click(vp["width"] - 8, 8)
                        dialog.first.wait_for(state="hidden", timeout=5000)
                page.evaluate("""() => {
                    if (document.activeElement && document.activeElement !== document.body && typeof document.activeElement.blur === 'function') {
                        document.activeElement.blur();
                    }
                    if (document.body && typeof document.body.focus === 'function') {
                        document.body.focus();
                    }
                }""")
                overlay_title = page.get_by_text("Volume 01.cbz")
                for _ in range(3):
                    if overlay_title.count() == 0 or not overlay_title.first.is_visible():
                        break
                    page.keyboard.press("m")
                    try:
                        overlay_title.first.wait_for(state="hidden", timeout=1500)
                        break
                    except Exception:
                        pass
                assert overlay_title.count() == 0 or not overlay_title.first.is_visible(), (
                    "reader overlay remained visible after closing filter dialog"
                )
                if expect_blob:
                    page.wait_for_function(
                        """([alt, prevSrc]) => {
                            const img = document.querySelector(
                                `img[data-reader-page-image="true"][alt="${alt}"]`
                            );
                            if (!img || !img.complete || !(img.naturalWidth > 0)) return false;
                            const src = img.currentSrc || img.src || '';
                            return src.startsWith('blob:') && src !== prevSrc;
                        }""",
                        arg=[alt, prev_src],
                        timeout=20000,
                    )
                else:
                    page.wait_for_function(
                        """(alt) => {
                            const img = document.querySelector(
                                `img[data-reader-page-image="true"][alt="${alt}"]`
                            );
                            if (!img || !img.complete || !(img.naturalWidth > 0)) return false;
                            const src = img.currentSrc || img.src || '';
                            return !src.startsWith('blob:');
                        }""",
                        arg=alt,
                        timeout=20000,
                    )

            def trigger_and_close_bubble(num):
                alt = f"Page #{num}"
                kind = (num - 1) % 4
                if kind == 0:
                    rx, ry = 380.0 / 640.0, 205.0 / 900.0
                elif kind == 1:
                    rx, ry = 310.0 / 640.0, 245.0 / 900.0
                else:
                    return False
                dims = page.evaluate(
                    """(alt) => {
                        const img = document.querySelector(
                            `img[data-reader-page-image="true"][alt="${alt}"]`
                        );
                        return img ? { w: img.naturalWidth || 640, h: img.naturalHeight || 900 } : null;
                    }""",
                    alt,
                )
                assert dims is not None, f"missing page image {alt}"
                pt = _bubble_client_point(page, alt, rx * dims["w"], ry * dims["h"])
                page.mouse.click(pt["x"], pt["y"])
                _bub_wait_popup(page, timeout=15000)
                _bub_canvas_sample(page)
                page.keyboard.press("Escape")
                _bub_wait_popup_closed(page, timeout=5000)
                return True

            page.goto(
                f"/reader/series/{series_id}/book/{book['id']}",
                wait_until="domcontentloaded",
            )
            wait_page_ready(1)
            page.wait_for_function(
                "() => typeof window.__MA_READER_DIAG__ === 'function'",
                timeout=10000,
            )

            # Filter schedule: 5 anti-moire / levels filter switches across the 50-page run.
            filter_schedule = {
                0: ("纯净抗撞网", True),
                10: ("抗撞网清晰", True),
                20: ("强力去网", True),
                35: ("黑白漫提纯", True),
                48: ("原图关闭", False),
            }

            current_page = 1
            step_dir = 1
            bubble_triggers = 0
            diag_after_warmup = None
            diag_mid_active = None
            max_active_textures = 0
            max_active_framebuffers = 0
            max_pinned_blobs = 0

            apply_filter_preset(*filter_schedule[0], current_page)

            for turn in range(1, 51):
                if current_page >= total_pages:
                    step_dir = -1
                elif current_page <= 1:
                    step_dir = 1
                next_page = current_page + step_dir
                turn_to_page(next_page, step_dir)
                current_page = next_page

                if turn in filter_schedule:
                    apply_filter_preset(*filter_schedule[turn], current_page)

                should_trigger_bubble = (
                    bubble_triggers < 15
                    and ((current_page - 1) % 4 in (0, 1))
                    and (
                        bubble_triggers < 10
                        or turn >= 32
                    )
                )
                if should_trigger_bubble and trigger_and_close_bubble(current_page):
                    bubble_triggers += 1
                    if bubble_triggers == 10:
                        page.wait_for_function(
                            "() => Boolean(window.__MA_READER_DIAG__ && window.__MA_READER_DIAG__().wasmMemoryBytes > 0)",
                            timeout=10000,
                        )
                        diag_after_warmup = read_diag()

                if turn in (15, 25, 40, 47):
                    snap = read_diag()
                    assert snap is not None
                    max_active_textures = max(max_active_textures, snap["activeTextures"])
                    max_active_framebuffers = max(max_active_framebuffers, snap["activeFramebuffers"])
                    max_pinned_blobs = max(max_pinned_blobs, snap["pinnedBlobUrls"])
                    if turn == 40:
                        diag_mid_active = snap

            # Ensure all 15 bubble triggers ran even if page modulo alignment finished early.
            while bubble_triggers < 15:
                if (current_page - 1) % 4 not in (0, 1):
                    step_dir = 1 if current_page < total_pages else -1
                    current_page += step_dir
                    turn_to_page(current_page, step_dir)
                assert trigger_and_close_bubble(current_page)
                bubble_triggers += 1
                if bubble_triggers == 10 and diag_after_warmup is None:
                    page.wait_for_function(
                        "() => Boolean(window.__MA_READER_DIAG__ && window.__MA_READER_DIAG__().wasmMemoryBytes > 0)",
                        timeout=10000,
                    )
                    diag_after_warmup = read_diag()

            diag_end = read_diag()
            assert diag_after_warmup is not None, "failed to capture post-warmup __MA_READER_DIAG__"
            assert diag_end is not None, "failed to capture end __MA_READER_DIAG__"
            max_active_textures = max(max_active_textures, diag_end["activeTextures"])
            max_active_framebuffers = max(max_active_framebuffers, diag_end["activeFramebuffers"])
            max_pinned_blobs = max(max_pinned_blobs, diag_end["pinnedBlobUrls"])

            wasm_delta = diag_end["wasmMemoryBytes"] - diag_after_warmup["wasmMemoryBytes"]
            print(
                f"DIAG[{fixture.browser_name}] 50-page/5-filter/15-bubble: "
                f"after_warmup={diag_after_warmup} mid_active={diag_mid_active} "
                f"end={diag_end} peaks=(tex={max_active_textures}, fbo={max_active_framebuffers}, pinned={max_pinned_blobs}) "
                f"wasmDelta={wasm_delta}"
            )

            assert max_active_textures <= 6, (
                f"activeTextures exceeded bound (<=6): peak={max_active_textures}, end={diag_end}"
            )
            assert max_active_framebuffers <= 4, (
                f"activeFramebuffers exceeded bound (<=4): peak={max_active_framebuffers}, end={diag_end}"
            )
            assert diag_end["unclosedImageBitmaps"] == 0, (
                f"unclosedImageBitmaps must be 0 after stress run: {diag_end}"
            )
            assert max_pinned_blobs <= 6, (
                f"pinnedBlobUrls exceeded bound (<=6): peak={max_pinned_blobs}, end={diag_end}"
            )
            assert diag_after_warmup["wasmMemoryBytes"] > 0, (
                f"expected positive wasmMemoryBytes after 10 bubble warmups: {diag_after_warmup}"
            )
            assert wasm_delta == 0, (
                f"WASM linear memory grew after warmup: after_warmup={diag_after_warmup['wasmMemoryBytes']} "
                f"end={diag_end['wasmMemoryBytes']} delta={wasm_delta}"
            )
            print(
                f"PASS[{fixture.browser_name}] 50-page flip + 5 filter switches + 15 bubble triggers "
                "zero-slope leak probe verified"
            )
    finally:
        if stress_key:
            try:
                fixture.settings({"webUI_bubbleMagnifier": None, "webUI_customFilter": None}, key=stress_key)
            except Exception:
                pass
        try:
            fixture.settings({
                "webUI_readingMode": "0",
                "webUI_readingDirection": "0",
                "webUI_pageScaleMode": None,
                "webUI_shouldUseAutoWebtoonMode": "false",
                "webUI_imagePreLoadAmount": None,
            })
        except Exception:
            pass
        try:
            fixture.context.request.delete(f"/admin/api/libraries/{library_id}", headers=fixture.headers)
        except Exception:
            pass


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
    with tempfile.TemporaryDirectory(prefix="reader-bubble-e2e-") as directory, sync_playwright() as playwright:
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
                "webUI_readingMode": "0",
                "webUI_readingDirection": "0",
                "webUI_shouldUseAutoWebtoonMode": "false",
                "webUI_shouldShowPageNumber": "true",
            })
            bubble_magnifier_interactions_and_modes(fixture)
            bubble_magnifier_baked_levels_invert_override_src(fixture)
            bubble_magnifier_no_wasm_simd_hidden_and_zero_fetch(fixture)
            free_loupe_desktop_and_mobile_interactions(fixture)
            bubble_reader_zero_slope_leak_probe(fixture, root)
            context.close()
            browser.close()


if __name__ == "__main__":
    main()
