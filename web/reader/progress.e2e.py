"""Run against a freshly embedded Go server: python progress.e2e.py /path/to/server."""

import argparse
from collections import Counter
from contextlib import closing, contextmanager
import json
import math
import os
from pathlib import Path
import re
import secrets
import socket
import sqlite3
import struct
import subprocess
import tempfile
import time
from urllib.parse import parse_qs, urlsplit
import zlib
from zipfile import ZIP_DEFLATED, ZIP_STORED, ZipFile

from playwright.sync_api import Error as PlaywrightError, expect, sync_playwright


PAGE_COUNT = 30
GLOBAL_SETTING = "webui.reader.globalMeta"
PAGE_NUMBER = re.compile(rf"^\d+/{PAGE_COUNT}$")
SUPPORTED_E2E_BROWSERS = ("chromium", "webkit", "firefox")


def resolve_e2e_browser_name():
    name = (os.environ.get("FK115_E2E_BROWSER") or "chromium").strip().lower()
    if name not in SUPPORTED_E2E_BROWSERS:
        raise ValueError(
            f"Unsupported FK115_E2E_BROWSER={name!r}; expected one of {', '.join(SUPPORTED_E2E_BROWSERS)}"
        )
    return name


def launch_e2e_browser(playwright, browser_name=None):
    name = browser_name or resolve_e2e_browser_name()
    launcher = getattr(playwright, name)
    if name == "chromium":
        return name, launcher.launch(args=["--no-proxy-server"])
    if name == "firefox":
        return name, launcher.launch(firefox_user_prefs={"network.proxy.type": 0})
    return name, launcher.launch()


def png_page(number, width=320, height=600, compression=-1):

    def chunk(kind, content):
        return (struct.pack(">I", len(content)) + kind + content
                + struct.pack(">I", zlib.crc32(kind + content)))

    # Alternating stripes give each page visible content without external fixtures.
    pixels = b"".join(
        b"\0" + bytes((number * 7, 25 + y // 20, 130)) * width for y in range(height)
    )
    return (b"\x89PNG\r\n\x1a\n"
            + chunk(b"IHDR", struct.pack(">IIBBBBB", width, height, 8, 2, 0, 0, 0))
            + chunk(b"IDAT", zlib.compress(pixels, compression)) + chunk(b"IEND", b""))


def bordered_png_page(number, width=1400, height=500, margin=80):

    def chunk(kind, content):
        return (struct.pack(">I", len(content)) + kind + content
                + struct.pack(">I", zlib.crc32(kind + content)))

    white_row = b"\0" + b"\xff\xff\xff" * width
    side = b"\xff\xff\xff" * margin
    inner_w = width - margin * 2
    rows = [white_row] * margin
    for y in range(margin, height - margin):
        color = bytes(((number * 47) % 200 + 20, (40 + y // 8) % 210, 150))
        rows.append(b"\0" + side + color * inner_w + side)
    rows.extend([white_row] * margin)
    pixels = b"".join(rows)
    return (b"\x89PNG\r\n\x1a\n"
            + chunk(b"IHDR", struct.pack(">IIBBBBB", width, height, 8, 2, 0, 0, 0))
            + chunk(b"IDAT", zlib.compress(pixels, 0)) + chunk(b"IEND", b""))


def screentone_png_page(width=480, height=640):
    def chunk(kind, content):
        return (struct.pack(">I", len(content)) + kind + content
                + struct.pack(">I", zlib.crc32(kind + content)))

    # Top half: high-frequency colorful + grayscale halftone pattern (moire + color test).
    # Bottom half: distinct deep-blue band so vertical orientation checks detect flips immediately.
    rows = []
    half = height // 2
    for y in range(height):
        row = bytearray(1 + width * 3)
        if y < half:
            for x in range(width):
                tone = 235 if ((x + y) % 2 == 0) else 25
                r = tone
                g = min(255, tone // 2) if (x % 4 < 2) else tone
                b = min(255, tone // 3)
                off = 1 + x * 3
                row[off] = r
                row[off + 1] = g
                row[off + 2] = b
        else:
            for x in range(width):
                off = 1 + x * 3
                row[off] = 20
                row[off + 1] = 40
                row[off + 2] = 210
        rows.append(bytes(row))
    pixels = b"".join(rows)
    return (b"\x89PNG\r\n\x1a\n"
            + chunk(b"IHDR", struct.pack(">IIBBBBB", width, height, 8, 2, 0, 0, 0))
            + chunk(b"IDAT", zlib.compress(pixels, 0)) + chunk(b"IEND", b""))


BUBBLES_PAGE_WIDTH = 640
BUBBLES_PAGE_HEIGHT = 900
BUBBLES_STRIP_WIDTH = 480
BUBBLES_STRIP_HEIGHT = 1800
# Clean gray spot inside Page 1's panel, away from both bubbles. Reused by the
# click-outside / magnifier E2E cases (and by swipe.e2e.py via runpy).
BUBBLES_BLANK_POINT = (240, 310)


def _png_chunk(kind, content):
    return (struct.pack(">I", len(content)) + kind + content
            + struct.pack(">I", zlib.crc32(kind + content)))


def _bubbles_canvas(width, height, color):
    return bytearray(bytes(color) * (width * height))


def _bubbles_fill(canvas, width, height, x, y, w, h, color):
    x0 = max(0, x)
    x1 = min(width, x + w)
    y0 = max(0, y)
    y1 = min(height, y + h)
    if x1 <= x0 or y1 <= y0:
        return
    span = bytes(color) * (x1 - x0)
    for yy in range(y0, y1):
        offset = (yy * width + x0) * 3
        canvas[offset:offset + len(span)] = span


def _bubbles_outline(canvas, width, height, x, y, w, h, thickness, color):
    _bubbles_fill(canvas, width, height, x, y, w, thickness, color)
    _bubbles_fill(canvas, width, height, x, y + h - thickness, w, thickness, color)
    _bubbles_fill(canvas, width, height, x, y, thickness, h, color)
    _bubbles_fill(canvas, width, height, x + w - thickness, y, thickness, h, color)


def _bubbles_white_bubble(canvas, width, height, x, y, w, h, thickness, fill=(252, 252, 252)):
    _bubbles_fill(canvas, width, height, x, y, w, h, fill)
    _bubbles_outline(canvas, width, height, x, y, w, h, thickness, (0, 0, 0))


def _bubbles_rounded_rect(canvas, width, height, x, y, w, h, radius, color):
    radius = max(0, min(radius, w // 2, h // 2))
    for row in range(h):
        inset = 0
        if row < radius:
            inset = radius - math.isqrt(row * (2 * radius - row))
        elif row >= h - radius:
            mirror = h - 1 - row
            inset = radius - math.isqrt(mirror * (2 * radius - mirror))
        _bubbles_fill(canvas, width, height, x + inset, y + row, w - 2 * inset, 1, color)


def _bubbles_text_block(canvas, width, height, box, color=(20, 20, 20), rows=5,
                        segments=2, thickness=8, first_row_color=None):
    """Draw short dark (or bright) strokes that read as speech-bubble text.

    Every segment stays <= 36px wide and >= 8px tall so ``classifyInk`` treats
    it as a stroke (aspect <= 6) instead of a barrier; flatter or wider bars
    would be excluded from text evidence and the bubble would never score.
    """
    x, y, w, h = box
    pad_y = max(8, h * 18 // 100)
    usable_h = max(0, h - 2 * pad_y)
    gap = 12
    seg_w = max(18, min(36, (w - 24 - gap * (segments - 1)) // segments))
    total_w = seg_w * segments + gap * (segments - 1)
    start_x = x + (w - total_w) // 2
    step = usable_h // (rows - 1) if rows > 1 else 0
    for row in range(rows):
        row_y = y + pad_y + row * step
        ink = first_row_color if (row == 0 and first_row_color) else color
        for segment in range(segments):
            seg_x = start_x + segment * (seg_w + gap)
            _bubbles_fill(canvas, width, height, seg_x, row_y, seg_w, thickness, ink)


def _bubbles_canvases():
    """Return deterministic ``(width, height, rgb)`` canvases for 4 bubble pages."""
    pages = []

    # Page 1: gray manga paper, one panel border holding two outlined bubbles.
    # The panel interior becomes a parent candidate around both children, which
    # the detector must reject as a panel (Panel Parent Rejection).
    width, height = BUBBLES_PAGE_WIDTH, BUBBLES_PAGE_HEIGHT
    canvas = _bubbles_canvas(width, height, (185, 185, 185))
    _bubbles_outline(canvas, width, height, 110, 100, 390, 430, 5, (0, 0, 0))
    _bubbles_white_bubble(canvas, width, height, 300, 140, 160, 130, 4)
    # First stroke is deep red so canvas-orientation checks can recognize it.
    _bubbles_text_block(canvas, width, height, (304, 144, 152, 122),
                        first_row_color=(150, 16, 16))
    _bubbles_white_bubble(canvas, width, height, 130, 350, 170, 130, 4)
    _bubbles_text_block(canvas, width, height, (134, 354, 162, 122))
    pages.append((width, height, canvas))

    # Page 2: a deliberately different free-floating layout for sibling clicks.
    width, height = BUBBLES_PAGE_WIDTH, BUBBLES_PAGE_HEIGHT
    canvas = _bubbles_canvas(width, height, (230, 230, 230))
    _bubbles_white_bubble(canvas, width, height, 210, 170, 200, 150, 4)
    _bubbles_text_block(canvas, width, height, (214, 174, 192, 142))
    _bubbles_white_bubble(canvas, width, height, 370, 520, 170, 140, 4)
    _bubbles_text_block(canvas, width, height, (374, 524, 162, 132), rows=4)
    pages.append((width, height, canvas))

    # Page 3: tall webtoon strip (H > 2.2W) with one bubble near the top and one
    # in the lower third to exercise band splitting.
    width, height = BUBBLES_STRIP_WIDTH, BUBBLES_STRIP_HEIGHT
    canvas = _bubbles_canvas(width, height, (235, 235, 235))
    _bubbles_white_bubble(canvas, width, height, 120, 220, 160, 140, 4)
    _bubbles_text_block(canvas, width, height, (124, 224, 152, 132))
    _bubbles_white_bubble(canvas, width, height, 250, 1260, 160, 140, 4)
    _bubbles_text_block(canvas, width, height, (254, 1264, 152, 132))
    pages.append((width, height, canvas))

    # Page 4: light paper with a rounded dark bubble and bright inverted text.
    # A capsule (radius = half height) keeps the dark component inside a bright
    # surround so the detector's radial sampling sees paper around it.
    width, height = BUBBLES_PAGE_WIDTH, BUBBLES_PAGE_HEIGHT
    canvas = _bubbles_canvas(width, height, (225, 225, 225))
    _bubbles_rounded_rect(canvas, width, height, 200, 250, 220, 180, 90, (245, 245, 245))
    _bubbles_rounded_rect(canvas, width, height, 206, 256, 208, 168, 84, (18, 18, 18))
    _bubbles_text_block(canvas, width, height, (230, 290, 160, 100),
                        color=(245, 245, 245), rows=4, thickness=8)
    pages.append((width, height, canvas))
    return pages


def bubbles_rgba_pages():
    """Return ``(width, height, rgba bytes)`` for the 4 deterministic bubble pages."""
    result = []
    for width, height, canvas in _bubbles_canvases():
        rgba = bytearray(width * height * 4)
        for pixel in range(width * height):
            rgba[pixel * 4:pixel * 4 + 3] = canvas[pixel * 3:pixel * 3 + 3]
            rgba[pixel * 4 + 3] = 255
        result.append((width, height, bytes(rgba)))
    return result


def bubbles_png_pages():
    """Encode the 4 bubble pages as filter-0 RGB PNGs."""
    result = []
    for width, height, canvas in _bubbles_canvases():
        stride = width * 3
        pixels = b"".join(b"\0" + bytes(canvas[y * stride:(y + 1) * stride])
                          for y in range(height))
        result.append(b"\x89PNG\r\n\x1a\n"
                      + _png_chunk(b"IHDR", struct.pack(">IIBBBBB", width, height, 8, 2, 0, 0, 0))
                      + _png_chunk(b"IDAT", zlib.compress(pixels)) + _png_chunk(b"IEND", b""))
    return result


def write_comic_epub(path, pages, direction="rtl", title="Comic EPUB"):
    container = (
        '<?xml version="1.0" encoding="UTF-8"?>'
        '<container version="1.0" xmlns="urn:oasis:names:tc:opendocument:xmlns:container">'
        '<rootfiles><rootfile full-path="OEBPS/content.opf" media-type="application/oebps-package+xml"/></rootfiles>'
        '</container>'
    )
    manifest = []
    spine = []
    for idx in range(1, len(pages) + 1):
        manifest.append(f'<item id="p{idx}" href="text/p{idx:03}.xhtml" media-type="application/xhtml+xml"/>')
        manifest.append(f'<item id="img{idx}" href="images/{idx:03}.png" media-type="image/png"/>')
        spine.append(f'<itemref idref="p{idx}"/>')
    opf = (
        '<?xml version="1.0" encoding="UTF-8"?>'
        '<package xmlns="http://www.idpf.org/2007/opf" version="3.0">'
        f'<metadata xmlns:dc="http://purl.org/dc/elements/1.1/"><dc:title>{title}</dc:title>'
        '<meta property="rendition:layout">pre-paginated</meta></metadata>'
        f'<manifest>{"".join(manifest)}</manifest>'
        f'<spine page-progression-direction="{direction}">{"".join(spine)}</spine>'
        '</package>'
    )
    with ZipFile(path, "w") as zf:
        zf.writestr("mimetype", "application/epub+zip", compress_type=ZIP_STORED)
        zf.writestr("META-INF/container.xml", container, compress_type=ZIP_DEFLATED)
        zf.writestr("OEBPS/content.opf", opf, compress_type=ZIP_DEFLATED)
        for idx, png in enumerate(pages, 1):
            xhtml = f'<html><body><img src="../images/{idx:03}.png"/></body></html>'
            zf.writestr(f"OEBPS/text/p{idx:03}.xhtml", xhtml, compress_type=ZIP_DEFLATED)
            zf.writestr(f"OEBPS/images/{idx:03}.png", png, compress_type=ZIP_STORED)


def write_reflow_epub(path, title="特典小说"):
    container = (
        '<?xml version="1.0" encoding="UTF-8"?>'
        '<container version="1.0" xmlns="urn:oasis:names:tc:opendocument:xmlns:container">'
        '<rootfiles><rootfile full-path="OEBPS/content.opf" media-type="application/oebps-package+xml"/></rootfiles>'
        '</container>'
    )
    manifest = []
    spine = []
    body_text = "这是一段用于测试文字重排型轻小说电子书的正文内容，验证阅读器中文提示与跳过下一卷功能。" * 40
    for idx in range(1, 9):
        manifest.append(f'<item id="c{idx}" href="text/ch{idx}.xhtml" media-type="application/xhtml+xml"/>')
        spine.append(f'<itemref idref="c{idx}"/>')
    opf = (
        '<?xml version="1.0" encoding="UTF-8"?>'
        '<package xmlns="http://www.idpf.org/2007/opf" version="3.0">'
        f'<metadata xmlns:dc="http://purl.org/dc/elements/1.1/"><dc:title>{title}</dc:title>'
        '<dc:language>zh</dc:language></metadata>'
        f'<manifest>{"".join(manifest)}</manifest>'
        f'<spine page-progression-direction="ltr">{"".join(spine)}</spine>'
        '</package>'
    )
    with ZipFile(path, "w") as zf:
        zf.writestr("mimetype", "application/epub+zip", compress_type=ZIP_STORED)
        zf.writestr("META-INF/container.xml", container, compress_type=ZIP_DEFLATED)
        zf.writestr("OEBPS/content.opf", opf, compress_type=ZIP_DEFLATED)
        for idx in range(1, 9):
            xhtml = f'<html><body><h1>第{idx}章</h1><p>{body_text}</p></body></html>'
            zf.writestr(f"OEBPS/text/ch{idx}.xhtml", xhtml, compress_type=ZIP_DEFLATED)


@contextmanager
def temporary_server(binary, root):
    with socket.socket() as listener:
        listener.bind(("127.0.0.1", 0))
        port = listener.getsockname()[1]
    with (root / "server.log").open("w") as log:
        server = subprocess.Popen([
            "env", "-u", "FK115_ADMIN_USERNAME", "-u", "FK115_ADMIN_PASSWORD",
            str(binary), "--host=127.0.0.1", f"--port={port}", f"--data-dir={root / 'data'}",
            "--open-browser=false", "--no-tray",
        ], stdout=log, stderr=subprocess.STDOUT)
        try:
            for _ in range(100):
                if server.poll() is not None:
                    raise RuntimeError(f"temporary server exited with status {server.returncode}")
                try:
                    with socket.create_connection(("127.0.0.1", port), timeout=0.2):
                        break
                except OSError:
                    time.sleep(0.05)
            else:
                raise RuntimeError("temporary server did not start")
            yield f"http://127.0.0.1:{port}"
        finally:
            server.terminate()
            try:
                server.wait(timeout=10)
            except subprocess.TimeoutExpired:
                server.kill()
                server.wait()


class ReaderFixture:
    def __init__(self, context, origin, comic_dir, database, browser_name="chromium"):
        self.context = context
        self.origin = origin
        self.api = context.request
        self.database = database
        self.browser_name = browser_name
        self.headers = {"Origin": origin, "X-FK115-UI": "1"}
        self.call("POST", "/admin/api/auth/setup", {
            "username": "reader-test", "password": secrets.token_urlsafe(24),
        })

        pages = [png_page(number) for number in range(1, PAGE_COUNT + 1)]
        for series, volumes in {"Paged": 1, "Volumes": 2, "Direct": 1, "Webtoon": 1, "Startup": 4}.items():
            folder = comic_dir / series
            folder.mkdir(parents=True)
            for volume in range(1, volumes + 1):
                with ZipFile(folder / f"Volume {volume:02}.cbz", "w") as archive:
                    for number, png in enumerate(pages, 1):
                        archive.writestr(f"{number:03}.png", png)
        bandwidth = comic_dir / "Bandwidth"
        bandwidth.mkdir()
        with ZipFile(bandwidth / "Volume 01.cbz", "w") as archive:
            for number, png in enumerate(pages, 1):
                if number <= 2:
                    png = png_page(number, width=1600, height=400, compression=0)
                archive.writestr(f"{number:03}.png", png)
        bordered = comic_dir / "Bordered"
        bordered.mkdir()
        with ZipFile(bordered / "Volume 01.cbz", "w") as archive:
            for number in range(1, 7):
                archive.writestr(f"{number:03}.png", bordered_png_page(number))
        filters = comic_dir / "Filters"
        filters.mkdir()
        filter_pages = [screentone_png_page()] + pages[:3]
        with ZipFile(filters / "Volume 01.cbz", "w") as archive:
            for number, png in enumerate(filter_pages, 1):
                archive.writestr(f"{number:03}.png", png)
        bubbles = comic_dir / "Bubbles"
        bubbles.mkdir()
        with ZipFile(bubbles / "Volume 01.cbz", "w") as archive:
            for number, png in enumerate(bubbles_png_pages(), 1):
                archive.writestr(f"{number:03}.png", png)
        epub_comic = comic_dir / "EpubComic"
        epub_comic.mkdir()
        write_comic_epub(epub_comic / "Volume 01.epub", pages[:5], direction="rtl", title="RTL Comic EPUB")
        write_comic_epub(epub_comic / "Volume 02.epub", pages[:5], direction="ltr", title="LTR Comic EPUB")
        epub_mixed = comic_dir / "EpubMixed"
        epub_mixed.mkdir()
        for volume_name in ("Volume 01.cbz", "Volume 03.cbz"):
            with ZipFile(epub_mixed / volume_name, "w") as archive:
                for number, png in enumerate(pages[:4], 1):
                    archive.writestr(f"{number:03}.png", png)
        write_reflow_epub(epub_mixed / "Volume 02 特典小説.epub", title="特典小説")
        library = self.call("POST", "/api/agent/v1/libraries", {
            "name": "Reader regression fixtures", "providerType": "local", "rootPath": str(comic_dir),
        })
        self.call("POST", f"/api/agent/v1/libraries/{library['id']}/scan")
        deadline = time.monotonic() + 10
        while True:
            series = self.call("GET", "/api/agent/v1/series")["items"]
            if len(series) == 11:
                break
            assert time.monotonic() < deadline, "scan did not index fixture series"
            time.sleep(0.05)
        self.series = {item["folderName"]: item["id"] for item in series}

    def call(self, method, path, data=None):
        response = self.api.fetch(path, method=method, data=data, headers=self.headers)
        assert response.ok, f"{method} {path} returned HTTP {response.status}"
        return response.json() if response.status != 204 else None

    def settings(self, changes, key=GLOBAL_SETTING):
        self.call("PATCH", "/api/v1/client-settings/user", {key: {"changes": changes}})

    def books(self, name):
        return self.call("GET", f"/api/v1/series/{self.series[name]}/books?unpaged=true&sort=metadata.numberSort,asc")[
            "content"
        ]

    def entry(self, name, book):
        return f"/reader/series/{self.series[name]}/book/{book['id']}"

    def progress(self, book):
        return f"/api/v1/books/{book['id']}/read-progress"

    def assert_saved(self, book, number):
        actual = self.call("GET", self.progress(book))
        assert actual and actual["page"] == number and not actual["completed"], actual

    def progress_rows(self, book, inferred=False):
        table = "book_page_progress" if inferred else "book_read_progress"
        with closing(sqlite3.connect(self.database.as_uri() + "?mode=ro", uri=True)) as db:
            # Older Python SQLite builds cannot parse the metadata trigger's
            # aggregate ORDER BY. The connection remains read-only.
            db.execute("PRAGMA writable_schema=ON")
            return db.execute(f"SELECT * FROM {table} WHERE book_id = ? ORDER BY user_id", (book["id"],)).fetchall()

    def snapshot_progress(self, *books):
        return [
            (self.call("GET", self.progress(book)), self.progress_rows(book, inferred=True))
            for book in books
        ]


@contextmanager
def reader_page(fixture):
    page = fixture.context.new_page()
    errors = []
    page.on("pageerror", lambda error: errors.append(str(error)))
    try:
        yield page
        assert not errors, errors
    finally:
        page.close()


def expect_page(page, number):
    expect(page.get_by_text(f"{number}/{PAGE_COUNT}", exact=True).last).to_be_visible()


def turn_to(page, start, end):
    for number in range(start + 1, end + 1):
        page.keyboard.press("ArrowRight")
        expect_page(page, number)


def press_chapter_hotkey(page, key, expected_url_re, timeout=6.0):
    page.evaluate("""() => {
        if (document.activeElement && document.activeElement !== document.body && typeof document.activeElement.blur === 'function') {
            document.activeElement.blur();
        }
        if (document.body && typeof document.body.focus === 'function') {
            document.body.focus();
        }
    }""")
    deadline = time.monotonic() + timeout
    last_press = None
    while True:
        if expected_url_re.search(page.url):
            break
        now = time.monotonic()
        if now >= deadline:
            break
        if last_press is None or now - last_press >= 0.25:
            page.keyboard.press(key)
            last_press = now
        page.wait_for_timeout(50)
    expect(page).to_have_url(expected_url_re)


def ensure_reader_overlay_visible(
    page,
    target_locator,
    click_xy=(550, 400),
    timeout=6.0,
    retry_interval=1.2,
    use_touch=False,
    hotkey=None,
):
    if target_locator.is_visible():
        expect(target_locator).to_be_visible()
        return
    page.evaluate("""() => {
        if (document.activeElement && document.activeElement !== document.body && typeof document.activeElement.blur === 'function') {
            document.activeElement.blur();
        }
        if (document.body && typeof document.body.focus === 'function') {
            document.body.focus();
        }
    }""")
    deadline = time.monotonic() + timeout
    last_attempt = None
    while True:
        if target_locator.is_visible():
            break
        now = time.monotonic()
        if now >= deadline:
            break
        if last_attempt is None or now - last_attempt >= retry_interval:
            if hotkey is not None:
                page.keyboard.press(hotkey)
            elif use_touch:
                page.touchscreen.tap(click_xy[0], click_xy[1])
            else:
                page.mouse.click(click_xy[0], click_xy[1])
            last_attempt = now
        page.wait_for_timeout(80)
    expect(target_locator).to_be_visible()


def wait_saved(page, fixture, book, start, end):
    path = fixture.progress(book)
    with page.expect_response(lambda response: (
        urlsplit(response.url).path == path and response.request.method == "PATCH"
        and response.request.post_data_json["page"] == end
    )) as saved:
        turn_to(page, start, end)
    assert saved.value.ok
    fixture.assert_saved(book, end)


def visibility(page, hidden):
    page.evaluate("""hidden => {
        Object.defineProperty(document, 'hidden', { configurable: true, value: hidden });
        Object.defineProperty(document, 'visibilityState', {
            configurable: true, value: hidden ? 'hidden' : 'visible'
        });
        document.dispatchEvent(new Event('visibilitychange'));
    }""", hidden)


def refresh(page, event="visibilitychange"):
    with page.expect_response(lambda response: response.url.endswith("/api/v1/client-settings/user/list")) as settings:
        if event == "visibilitychange":
            visibility(page, False)
        else:
            page.evaluate("""name => window.dispatchEvent(name === 'pageshow'
                ? new PageTransitionEvent(name, { persisted: true }) : new Event(name))""", event)
    assert settings.value.ok


class ViewerWatch:
    def __init__(self, page):
        self.page = page
        self.requests = []
        page.on("request", lambda request: self.requests.append(urlsplit(request.url).path))
        page.wait_for_function("""() => {
            const image = [...document.images].find(img => img.src.includes('/pages/') && img.offsetWidth);
            let viewer = image;
            while (viewer?.isConnected && !['auto', 'scroll'].includes(getComputedStyle(viewer).overflowY)) {
                viewer = viewer.parentElement;
            }
            const root = document.querySelector('#root');
            if (!viewer?.isConnected || !root) return false;
            window.readerWatch = { viewer, indexOverlay: false };
            const observer = new MutationObserver(records => {
                for (const record of records) {
                    for (const node of record.addedNodes) {
                        if (node.textContent?.includes('正在打开漫画章节')) window.readerWatch.indexOverlay = true;
                    }
                }
            });
            observer.observe(root, { subtree: true, childList: true });
            return true;
        }""")

    def assert_stable(self):
        assert self.page.evaluate("window.readerWatch.viewer.isConnected"), "viewer unmounted"
        assert not self.page.evaluate("window.readerWatch.indexOverlay"), "chapter loading overlay appeared"
        assert not [path for path in self.requests if path.endswith("/pages")], self.requests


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

        press_chapter_hotkey(page, ".", re.compile(r"/chapter/3$"))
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
        press_chapter_hotkey(page, ".", re.compile(r"/chapter/2$"))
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
    print("PASS next volume (START consumed, page 12, zero index overlays or page-list reloads)")


def direct_url(fixture):
    book, = fixture.books("Direct")
    fixture.call("PATCH", fixture.progress(book), {"page": 4, "completed": False})
    with reader_page(fixture) as entry:
        entry.goto(fixture.entry("Direct", book))
        expect_page(entry, 4)
        direct = entry.url
    with reader_page(fixture) as page:
        page.add_init_script("window.initialReaderState = history.state?.usr ?? null")
        page.goto(direct)
        expect_page(page, 4)
        assert page.evaluate("window.initialReaderState === null")
        wait_saved(page, fixture, book, 4, 11)
        watch = ViewerWatch(page)
        visibility(page, True)
        refresh(page)
        expect_page(page, 11)
        watch.assert_stable()
        fixture.assert_saved(book, 11)
    print("PASS direct chapter URL (resumed page 4, retained page 11, zero index overlays or page-list reloads)")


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
                page.reload()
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
        press_chapter_hotkey(page, ".", re.compile(r"/chapter/2\?incognito=1$"))
        expect_page(page, 1)
        turn_to(page, 1, 3)
        assert_incognito_progress()
        page.reload()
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
        page.reload()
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
        press_chapter_hotkey(page, ",", re.compile(r"/chapter/2$"))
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
        press_chapter_hotkey(page, ".", re.compile(r"/chapter/2$"))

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
        expect(page).to_have_url(re.compile(r"/chapter/3$"))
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


_BUB_SCROLL_TO_JS = r"""
([alt, ny]) => {
    const img = document.querySelector('img[data-reader-page-image="true"][alt="' + alt + '"]');
    if (!img) return false;
    const findScroller = (node) => {
        let current = node.parentElement;
        while (current && current !== document.documentElement) {
            const style = getComputedStyle(current);
            if (/(auto|scroll)/.test(style.overflowY) && current.scrollHeight > current.clientHeight + 4) {
                return current;
            }
            current = current.parentElement;
        }
        return null;
    };
    const rect = img.getBoundingClientRect();
    const scale = rect.height / (img.naturalHeight || 1);
    const target = rect.top + ny * scale;
    const delta = target - window.innerHeight / 2;
    const scroller = findScroller(img);
    if (scroller) {
        scroller.scrollTop += delta;
    } else {
        window.scrollBy(0, delta);
    }
    return true;
}
"""

_BUB_SCROLL_BY_JS = r"""
([alt, delta]) => {
    const img = document.querySelector('img[data-reader-page-image="true"][alt="' + alt + '"]');
    const findScroller = (node) => {
        let current = node.parentElement;
        while (current && current !== document.documentElement) {
            const style = getComputedStyle(current);
            if (/(auto|scroll)/.test(style.overflowY) && current.scrollHeight > current.clientHeight + 4) {
                return current;
            }
            current = current.parentElement;
        }
        return null;
    };
    const scroller = img ? findScroller(img) : null;
    const before = scroller ? scroller.scrollTop : window.scrollY;
    if (scroller) {
        scroller.scrollTop += delta;
    } else {
        window.scrollBy(0, delta);
    }
    let after = scroller ? scroller.scrollTop : window.scrollY;
    if (Math.abs(after - before) < 48) {
        if (scroller) {
            scroller.scrollTop = Math.max(0, scroller.scrollTop - (delta > 0 ? 200 : -200));
        } else {
            window.scrollBy(0, delta > 0 ? -200 : 200);
        }
    }
    if (scroller) {
        scroller.dispatchEvent(new Event('scroll', { bubbles: true }));
    }
    window.dispatchEvent(new Event('scroll'));
    const final = scroller ? scroller.scrollTop : window.scrollY;
    return final - before;
}
"""


def _bubble_client_point(page, alt, nx, ny):
    return page.evaluate(
        r"""
        ([alt, nx, ny]) => {
            const img = document.querySelector('img[data-reader-page-image="true"][alt="' + alt + '"]');
            if (!img) throw new Error('missing page image: ' + alt);
            const rect = img.getBoundingClientRect();
            const style = getComputedStyle(img);
            const nw = img.naturalWidth || rect.width || 1;
            const nh = img.naturalHeight || rect.height || 1;
            let sw;
            let sh;
            if (style.objectFit === 'cover') {
                const scale = Math.max(rect.width / nw, rect.height / nh);
                sw = nw * scale;
                sh = nh * scale;
            } else if (style.objectFit === 'fill') {
                sw = rect.width;
                sh = rect.height;
            } else {
                const scale = Math.min(rect.width / nw, rect.height / nh);
                sw = nw * scale;
                sh = nh * scale;
            }
            const scaleX = sw / nw;
            const scaleY = sh / nh;
            const parsePosition = (value, axis) => {
                const keyword = { left: 0, top: 0, center: 0.5, right: 1, bottom: 1 };
                const parts = String(value || '50% 50%').trim().toLowerCase().split(/\s+/);
                const part = parts.length === 1 ? parts[0] : (axis === 'x' ? parts[0] : parts[1]);
                if (keyword[part] !== undefined) return keyword[part];
                if (part.endsWith('%')) return parseFloat(part) / 100;
                const px = parseFloat(part);
                return Number.isNaN(px) ? 0.5 : px;
            };
            const freeX = rect.width - sw;
            const freeY = rect.height - sh;
            const offsetX = freeX * parsePosition(style.objectPosition, 'x');
            const offsetY = freeY * parsePosition(style.objectPosition, 'y');
            return {
                x: rect.left + offsetX + nx * scaleX,
                y: rect.top + offsetY + ny * scaleY,
            };
        }
        """,
        [alt, nx, ny],
    )


def _bub_canvas_sample(page):
    # React commit 后 useEffect / Worker 才绘第一帧；慢 CI 上先轮询尺寸与非透明像素，避免读空画布。
    for _ in range(120):  # ~6s at 50ms intervals (covers cold JIT Worker U-Net inference)
        sample = page.locator('canvas[aria-label="放大的气泡"]').evaluate(
            """
        (canvas) => {
            if (canvas.dataset.readerBubbleStickerReady === 'false') return null;
            if (!canvas.width || !canvas.height) return null;
            const ctx = canvas.getContext('2d');
            if (!ctx) return null;
            const data = ctx.getImageData(0, 0, canvas.width, canvas.height).data;
            let bright = 0;
            let dark = 0;
            let red = 0;
            let darkBackdrop = 0;
            let brightText = 0;
            let painted = 0;
            for (let i = 0; i < data.length; i += 4) {
                const r = data[i];
                const g = data[i + 1];
                const b = data[i + 2];
                const a = data[i + 3];
                if (a < 16) continue;
                painted += 1;
                if (r > 235 && g > 235 && b > 235) bright += 1;
                if (r < 90 && g < 90 && b < 90) dark += 1;
                if (r > 110 && r > b + 50) red += 1;
                if (r < 45 && g < 45 && b < 45) darkBackdrop += 1;
                if (r > 210 && g > 210 && b > 210) brightText += 1;
            }
            if (!painted) return null;
            const w = canvas.width;
            const h = canvas.height;
            const alphaAt = (x, y) => data[(y * w + x) * 4 + 3];
            const corners = [
                alphaAt(0, 0),
                alphaAt(w - 1, 0),
                alphaAt(0, h - 1),
                alphaAt(w - 1, h - 1),
            ];
            let centerMaxAlpha = 0;
            const cx = Math.floor(w / 2);
            const cy = Math.floor(h / 2);
            const cr = Math.max(2, Math.floor(Math.min(w, h) * 0.12));
            for (let y = Math.max(0, cy - cr); y <= Math.min(h - 1, cy + cr); y += 1) {
                for (let x = Math.max(0, cx - cr); x <= Math.min(w - 1, cx + cr); x += 1) {
                    const a = alphaAt(x, y);
                    if (a > centerMaxAlpha) centerMaxAlpha = a;
                }
            }
            return {
                width: w,
                height: h,
                bright,
                dark,
                red,
                darkBackdrop,
                brightText,
                corners,
                centerMaxAlpha,
                filter: getComputedStyle(canvas).filter || '',
                neural: canvas.dataset.readerBubbleNeural || '',
            };
        }
        """
        )
        if sample is not None:
            return sample
        page.wait_for_timeout(50)
    raise AssertionError("bubble magnifier canvas did not paint any pixels")


def _bub_settings_map(fixture):
    payload = fixture.call("GET", "/api/v1/client-settings/user/list")
    if hasattr(payload, "json") and not isinstance(payload, (dict, list)):
        try:
            payload = payload.json()
        except Exception:
            payload = {}
    if isinstance(payload, dict):
        for wrapper in ("items", "settings", "list", "data"):
            value = payload.get(wrapper)
            if isinstance(value, list):
                payload = value
                break
    if isinstance(payload, dict):
        return dict(payload)
    result = {}
    if isinstance(payload, list):
        for item in payload:
            if not isinstance(item, dict):
                continue
            key = item.get("key") or item.get("settingKey") or item.get("name")
            if key is None:
                continue
            result[str(key)] = item.get("value") if "value" in item else item.get(key)
    return result


def _bub_parse_value(raw):
    if isinstance(raw, str):
        stripped = raw.strip()
        if stripped[:1] in ("{", "["):
            try:
                return json.loads(stripped)
            except Exception:
                return raw
    return raw


def _bub_unwrap_entry(entry):
    """Unwrap ``{"allowUnauthenticated": bool, "value": "<json>"}`` scope entries."""
    if isinstance(entry, dict) and "value" in entry:
        return entry.get("value")
    return entry


def _bub_scope_value(settings, scope_key):
    if scope_key not in settings:
        return None
    entry = _bub_unwrap_entry(settings.get(scope_key))
    if entry is None:
        return None
    if isinstance(entry, str) and not entry.strip():
        return None
    return _bub_parse_value(entry)


def _bub_bubble_value(settings, scope_key, setting_key="webUI_bubbleMagnifier"):
    """Resolve the bubble magnifier config for a scope.

    The settings API may expose either one JSON blob per scope
    (``GLOBAL_SETTING`` / ``webui.reader.series.<id>``) or a flat map of
    individual setting names.  Both shapes are supported.
    """
    scope = _bub_scope_value(settings, scope_key)
    if isinstance(scope, dict):
        if setting_key in scope:
            return _bub_parse_value(scope.get(setting_key))
        if "enabled" in scope:
            # The scope blob itself is the bubble config (series-only scopes).
            return scope
        return None
    if scope_key == GLOBAL_SETTING and setting_key in settings:
        return _bub_parse_value(_bub_unwrap_entry(settings.get(setting_key)))
    return None


def _bub_enabled(settings, scope_key):
    config = _bub_bubble_value(settings, scope_key)
    if not isinstance(config, dict):
        return False
    value = config.get("enabled")
    if isinstance(value, str):
        return value.strip().lower() in ("1", "true", "yes", "on")
    return bool(value)


def _bub_has_setting(settings, scope_key, setting_key="webUI_bubbleMagnifier"):
    if scope_key not in settings:
        if scope_key == GLOBAL_SETTING and setting_key in settings:
            raw = _bub_unwrap_entry(settings.get(setting_key))
            if isinstance(raw, str) and not raw.strip():
                return False
            return raw not in (None, "", "null")
        return False
    scope = _bub_scope_value(settings, scope_key)
    if not isinstance(scope, dict):
        return scope not in (None, "", "null")
    if setting_key not in scope:
        return False
    return scope.get(setting_key) not in (None, "", "null")


def _bub_wait_settings(fixture, page, predicate, message, timeout=8):
    deadline = time.monotonic() + timeout
    snapshot = {}
    while time.monotonic() < deadline:
        snapshot = _bub_settings_map(fixture)
        if predicate(snapshot):
            return snapshot
        page.wait_for_timeout(120)
    raise AssertionError(f"{message}: {snapshot}")


def _bub_popup(page):
    return page.locator('[data-reader-bubble-popup="true"]')


def _bub_wait_popup(page, timeout=10000):
    popup = _bub_popup(page)
    popup.wait_for(state="visible", timeout=timeout)
    return popup


def _bub_wait_popup_closed(page, timeout=5000):
    popup = _bub_popup(page)
    deadline = time.monotonic() + timeout / 1000
    while time.monotonic() < deadline:
        if popup.count() == 0 or not popup.first.is_visible():
            return
        page.wait_for_timeout(80)
    raise AssertionError("bubble popup stayed visible")


def _bub_wait_counter(page, text, timeout=10):
    expected = text.replace(" ", "")
    deadline = time.monotonic() + timeout
    content = ""
    while time.monotonic() < deadline:
        popup = _bub_popup(page)
        if popup.count() and popup.first.is_visible():
            content = popup.first.evaluate(
                r"el => (el.textContent || '').replace(/\s+/g, ' ').trim()"
            )
            if expected in content.replace(" ", ""):
                return
        page.wait_for_timeout(80)
    raise AssertionError(f"bubble counter {text!r} did not appear (popup text: {content!r})")


def _bub_assert_overlay_closed(page, timeout=2500):
    locator = page.get_by_text("Volume 01.cbz")
    deadline = time.monotonic() + timeout / 1000
    while time.monotonic() < deadline:
        if locator.count() == 0 or not locator.first.is_visible():
            return
        page.wait_for_timeout(80)
    raise AssertionError("reader overlay is still visible")


def _bub_open_settings(page):
    button = page.get_by_role("button", name=re.compile("设置|Settings"))
    ensure_reader_overlay_visible(page, button, hotkey="m", timeout=10.0)
    button.click()
    tab = page.get_by_role("tab", name=re.compile("气泡|Bubble"))
    tab.wait_for(state="visible", timeout=10000)
    tab.click()


def _bub_close_settings_and_overlay(page):
    dialog = page.locator('[role="dialog"]')
    if dialog.count() > 0 and dialog.first.is_visible():
        # Toggling a default-backed control can disable the clicked button and
        # drop focus back to <body>, so Escape no longer reaches the MUI Dialog.
        # Move focus inside the dialog first, then fall back to an outside click.
        try:
            dialog.first.focus(timeout=2000)
        except Exception:
            try:
                dialog.first.evaluate("el => el.focus()")
            except Exception:
                pass
        page.keyboard.press("Escape")
        try:
            dialog.first.wait_for(state="hidden", timeout=500)
        except Exception:
            viewport = page.viewport_size or {"width": 1280, "height": 800}
            page.mouse.click(viewport["width"] - 8, 8)
        try:
            dialog.first.wait_for(state="hidden", timeout=3000)
        except Exception:
            raise AssertionError("settings dialog is still visible")
    _bub_close_overlay(page)


def _bub_close_overlay(page):
    locator = page.get_by_text("Volume 01.cbz")
    if locator.count() > 0 and locator.first.is_visible():
        page.keyboard.press("m")
        page.wait_for_timeout(400)
        if locator.first.is_visible():
            viewport = page.viewport_size or {"width": 1280, "height": 800}
            page.mouse.click(viewport["width"] * 0.5, viewport["height"] * 0.5)
    _bub_assert_overlay_closed(page)


def _bub_checkbox(page, label):
    return page.locator(f'input[aria-label="{label}"]')


def bubble_magnifier_interactions_and_modes(fixture):
    book, = fixture.books("Bubbles")
    bubbles_key = f"webui.reader.series.{fixture.series['Bubbles']}"
    paged_key = f"webui.reader.series.{fixture.series['Paged']}"
    setting_key = "webUI_bubbleMagnifier"
    blank_point = (240, 310)

    with reader_page(fixture) as page:

        def click_point(alt, nx, ny, button="left"):
            point = _bubble_client_point(page, alt, nx, ny)
            page.mouse.click(point["x"], point["y"], button=button)
            return point

        def wait_settings(predicate, message, timeout=8):
            return _bub_wait_settings(fixture, page, predicate, message, timeout=timeout)

        def goto_page(alt, timeout=20000):
            page.goto(fixture.entry("Bubbles", book), wait_until="domcontentloaded")
            page.locator(
                f'img[data-reader-page-image="true"][alt="{alt}"]'
            ).wait_for(state="visible", timeout=timeout)
            page.wait_for_timeout(300)

        try:
            # --- Scope cleanup: bubble magnifier must default to off. ---
            fixture.settings({setting_key: None})
            fixture.settings({setting_key: None}, key=bubbles_key)
            fixture.settings({setting_key: None}, key=paged_key)
            fixture.settings({
                "webUI_readingMode": "0",
                "webUI_readingDirection": "1",
                "webUI_pageScaleMode": None,
                "webUI_shouldUseAutoWebtoonMode": "false",
            })
            fixture.call("PATCH", fixture.progress(book), {"page": 1, "completed": False})

            goto_page("Page #1")
            click_point("Page #1", 380, 205)
            page.wait_for_timeout(500)
            assert _bub_popup(page).count() == 0, (
                "bubble magnifier opened although it was not enabled"
            )

            # --- Series-scoped enablement through the Bubble settings tab. ---
            _bub_open_settings(page)
            enable_box = _bub_checkbox(page, "启用气泡放大")
            enable_box.wait_for(state="attached", timeout=10000)
            if not enable_box.is_checked():
                enable_box.check()
            snapshot = wait_settings(
                lambda current: _bub_enabled(current, bubbles_key),
                "series bubble magnifier setting was not persisted",
            )
            assert not _bub_has_setting(snapshot, GLOBAL_SETTING), (
                "enabling the series bubble magnifier leaked into global settings"
            )
            assert not _bub_has_setting(snapshot, paged_key), (
                "enabling the Bubbles series leaked into the Paged series"
            )

            # --- Outline overlay can be toggled on and off. ---
            outline_box = _bub_checkbox(page, "显示识别轮廓")
            outline_box.wait_for(state="attached", timeout=10000)
            if not outline_box.is_checked():
                outline_box.check()
            page.wait_for_timeout(400)
            _bub_close_settings_and_overlay(page)
            deadline = time.monotonic() + 10
            while _bub_popup(page).count() == 0 and page.locator(
                "[data-reader-bubble-outline]"
            ).count() < 2 and time.monotonic() < deadline:
                page.wait_for_timeout(120)
            outline_count = page.locator("[data-reader-bubble-outline]").count()
            assert outline_count >= 2, (
                f"expected at least two bubble outlines, saw {outline_count}"
            )

            _bub_open_settings(page)
            outline_box = _bub_checkbox(page, "显示识别轮廓")
            outline_box.wait_for(state="attached", timeout=10000)
            if outline_box.is_checked():
                outline_box.uncheck()

            # --- Global-default + follow-global actions, then back to series-only. ---
            page.get_by_role("button", name="设为全局默认", exact=True).click()
            wait_settings(
                lambda current: _bub_enabled(current, GLOBAL_SETTING),
                "global default did not receive the bubble magnifier",
            )
            page.get_by_role("button", name="恢复跟随全局", exact=True).click()
            wait_settings(
                lambda current: not _bub_has_setting(current, bubbles_key),
                "series override was not cleared after following global",
            )

            snapshot = _bub_settings_map(fixture)
            global_config = _bub_bubble_value(snapshot, GLOBAL_SETTING)
            if not isinstance(global_config, dict):
                global_config = {"enabled": True}
            fixture.settings({setting_key: None})
            fixture.settings(
                {setting_key: json.dumps(global_config)}, key=bubbles_key
            )
            wait_settings(
                lambda current: _bub_enabled(current, bubbles_key)
                and not _bub_has_setting(current, GLOBAL_SETTING),
                "series-only bubble scope was not restored",
            )
            _bub_close_settings_and_overlay(page)
            goto_page("Page #1")

            # --- Overlay quick toggle stays in sync with the series setting. ---
            ensure_reader_overlay_visible(
                page,
                page.get_by_role("button", name="气泡放大已开启", exact=True),
                hotkey="m",
                timeout=10.0,
            )
            page.get_by_role("button", name="气泡放大已开启", exact=True).click()
            wait_settings(
                lambda current: not _bub_enabled(current, bubbles_key),
                "overlay quick control did not disable the bubble magnifier",
            )
            page.get_by_role("button", name="开启气泡放大", exact=True).click()
            wait_settings(
                lambda current: _bub_enabled(current, bubbles_key),
                "overlay quick control did not re-enable the bubble magnifier",
            )
            page.get_by_role("button", name="气泡放大已开启", exact=True).wait_for(
                state="visible", timeout=10000
            )
            _bub_close_overlay(page)

            # --- Single page: natural sticker cutout, zero extra page fetch, <=1 model/wasm fetch, canvas + keys. ---
            page_requests = []
            model_requests = []
            wasm_requests = []

            def record_page_request(request):
                if f"/api/v1/books/{book['id']}/pages/" in request.url:
                    page_requests.append(request.url)
                if "bubble_micro_unet_v2.mabm" in request.url:
                    model_requests.append(request.url)
                if "bubble_core.wasm" in request.url:
                    wasm_requests.append(request.url)

            page.on("request", record_page_request)
            fixture.call("PATCH", fixture.progress(book), {"page": 1, "completed": False})
            goto_page("Page #1")
            requests_before = len(page_requests)

            click_point("Page #1", 380, 205)
            popup_el = _bub_wait_popup(page)
            assert popup_el.get_attribute("data-reader-bubble-style") == "natural_sticker", (
                f"expected default natural_sticker style, got {popup_el.get_attribute('data-reader-bubble-style')!r}"
            )
            page.locator('[data-reader-bubble-source="true"]').wait_for(
                state="visible", timeout=10000
            )
            assert page.locator(
                'img[data-reader-page-image="true"][alt="Page #1"]'
            ).is_visible(), "bubble click unexpectedly flipped the reader page"
            page.wait_for_timeout(250)
            assert len(page_requests) == requests_before, (
                "bubble magnifier issued extra page requests: "
                f"{page_requests[requests_before:]}"
            )
            assert len(model_requests) <= 1, (
                f"expected at most 1 cached static model fetch, saw {len(model_requests)}: {model_requests}"
            )
            assert len(wasm_requests) <= 1, (
                f"expected at most 1 cached static wasm fetch, saw {len(wasm_requests)}: {wasm_requests}"
            )

            sample = _bub_canvas_sample(page)
            assert sample["bright"] > 0, "magnified canvas has no bright bubble pixels"
            assert sample["dark"] > 0, "magnified canvas has no dark ink pixels"
            assert sample["red"] > 0, "magnified canvas lost the deep-red caption strip"
            assert sample["corners"] == [0, 0, 0, 0], (
                f"natural sticker corners must be strictly transparent (alpha===0): {sample['corners']}"
            )
            assert sample["centerMaxAlpha"] > 200, (
                f"natural sticker center must be opaque (alpha>200): {sample['centerMaxAlpha']}"
            )
            assert "drop-shadow" not in sample["filter"].lower(), (
                f"natural sticker canvas must not use CSS drop-shadow: {sample['filter']!r}"
            )

            popup_box = _bub_popup(page).bounding_box()
            viewport = page.viewport_size
            assert popup_box and popup_box["width"] >= 176, (
                f"bubble popup is too narrow: {popup_box}"
            )
            assert popup_box["x"] >= -1 and popup_box["y"] >= -1, (
                f"bubble popup starts outside the viewport: {popup_box}"
            )
            assert popup_box["x"] + popup_box["width"] <= viewport["width"] + 1
            assert popup_box["y"] + popup_box["height"] <= viewport["height"] + 1

            page.locator('[aria-label="下一个气泡"]').click()
            _bub_wait_counter(page, "2 / 2")
            page.keyboard.press("ArrowRight")
            _bub_wait_counter(page, "1 / 2")
            page.keyboard.press("ArrowLeft")
            _bub_wait_counter(page, "2 / 2")
            assert page.locator(
                'img[data-reader-page-image="true"][alt="Page #1"]'
            ).is_visible(), "keyboard bubble navigation flipped the reader page"
            page.keyboard.press("Escape")
            _bub_wait_popup_closed(page)
            _bub_assert_overlay_closed(page)

            # --- Classic card fallback mode verification ---
            fixture.settings(
                {
                    setting_key: json.dumps(
                        {
                            "enabled": True,
                            "showOutlines": False,
                            "zoom": "2",
                            "displayStyle": "classic_card",
                        }
                    )
                },
                key=bubbles_key,
            )
            goto_page("Page #1")
            classic_req_before = len(page_requests)
            click_point("Page #1", 380, 205)
            classic_popup = _bub_wait_popup(page)
            assert classic_popup.get_attribute("data-reader-bubble-style") == "classic_card", (
                f"expected classic_card fallback style, got {classic_popup.get_attribute('data-reader-bubble-style')!r}"
            )
            classic_sample = _bub_canvas_sample(page)
            assert classic_sample["bright"] > 0 and classic_sample["red"] > 0, classic_sample
            assert len(page_requests) == classic_req_before, "classic card issued extra page requests"
            page.keyboard.press("Escape")
            _bub_wait_popup_closed(page)

            # --- 1A deterministic single-click close: backdrop (even over sibling bubble) & sticker click both close 100%. ---
            fixture.settings(
                {
                    setting_key: json.dumps(
                        {
                            "enabled": True,
                            "showOutlines": False,
                            "zoom": "1.5",
                            "displayStyle": "natural_sticker",
                        }
                    )
                },
                key=bubbles_key,
            )
            goto_page("Page #1")
            click_point("Page #1", 215, 415)
            _bub_wait_popup(page)
            _bub_canvas_sample(page)
            # Clicking backdrop over sibling bubble (380, 205) must close deterministically (1A), never switch silently.
            sibling_client = _bubble_client_point(page, "Page #1", 380, 205)
            popup_box = _bub_popup(page).bounding_box()
            viewport = page.viewport_size
            backdrop_candidates = [
                (sibling_client["x"], sibling_client["y"]),
                (16, 16),
                (viewport["width"] - 16, 16),
            ]
            close_x, close_y = backdrop_candidates[-1]
            if popup_box:
                for x, y in backdrop_candidates:
                    if not (
                        popup_box["x"] <= x <= popup_box["x"] + popup_box["width"]
                        and popup_box["y"] <= y <= popup_box["y"] + popup_box["height"]
                    ):
                        close_x, close_y = x, y
                        break
            page.mouse.click(close_x, close_y)
            _bub_wait_popup_closed(page)
            assert page.locator(
                'img[data-reader-page-image="true"][alt="Page #1"]'
            ).is_visible(), "closing the popup via backdrop flipped the reader page"

            # Re-open sticker and click directly on the sticker canvas -> must close 100% after 220ms click window.
            click_point("Page #1", 380, 205)
            _bub_wait_popup(page)
            _bub_canvas_sample(page)
            page.locator('canvas[data-reader-bubble-sticker-canvas="true"]').click()
            _bub_wait_popup_closed(page)
            assert page.locator(
                'img[data-reader-page-image="true"][alt="Page #1"]'
            ).is_visible(), "closing the popup via sticker click flipped the reader page"

            # Re-open sticker and click blank backdrop -> must close 100%.
            click_point("Page #1", 380, 205)
            _bub_wait_popup(page)
            _bub_canvas_sample(page)
            blank_client = _bubble_client_point(page, "Page #1", *blank_point)
            popup_box = _bub_popup(page).bounding_box()
            blank_candidates = [
                (blank_client["x"], blank_client["y"]),
                (16, 16),
                (viewport["width"] - 16, 16),
            ]
            close_x, close_y = blank_candidates[-1]
            if popup_box:
                for x, y in blank_candidates:
                    if not (
                        popup_box["x"] - 24 <= x <= popup_box["x"] + popup_box["width"] + 24
                        and popup_box["y"] - 24 <= y <= popup_box["y"] + popup_box["height"] + 24
                    ):
                        close_x, close_y = x, y
                        break
            page.mouse.click(close_x, close_y)
            _bub_wait_popup_closed(page)
            assert page.locator(
                'img[data-reader-page-image="true"][alt="Page #1"]'
            ).is_visible(), "closing the popup flipped the reader page"

            # --- Right click local magnifier (4A: blank passes native menu; real bubble opens local popup). ---
            page.evaluate(
                """() => {
                    window.__ctxMenuProbeEvents = [];
                    window.__ctxMenuProbeHandler = (event) => {
                        window.__ctxMenuProbeEvents.push(event);
                    };
                    window.addEventListener('contextmenu', window.__ctxMenuProbeHandler, true);
                }"""
            )
            try:
                click_point("Page #1", *blank_point, button="right")
                blank_ctx = page.evaluate(
                    """() => {
                        const events = window.__ctxMenuProbeEvents || [];
                        const last = events[events.length - 1];
                        return {
                            count: events.length,
                            defaultPrevented: last ? Boolean(last.defaultPrevented) : null,
                        };
                    }"""
                )
                assert blank_ctx["count"] == 1 and blank_ctx["defaultPrevented"] is False, (
                    f"right-click on blank area must pass through native contextmenu (4A), got {blank_ctx}"
                )
                page.wait_for_timeout(350)
                assert _bub_popup(page).count() == 0, (
                    "right-click on blank area must not open a synthetic bubble popup (4A)"
                )

                click_point("Page #1", 380, 205, button="right")
                bubble_ctx = page.evaluate(
                    """() => {
                        const events = window.__ctxMenuProbeEvents || [];
                        const last = events[events.length - 1];
                        return {
                            count: events.length,
                            defaultPrevented: last ? Boolean(last.defaultPrevented) : null,
                        };
                    }"""
                )
                assert bubble_ctx["count"] == 2 and bubble_ctx["defaultPrevented"] is True, (
                    f"right-click on real bubble must intercept native contextmenu (4A), got {bubble_ctx}"
                )
                popup = _bub_wait_popup(page)
                popup.get_by_text("局部", exact=False).first.wait_for(
                    state="visible", timeout=10000
                )
                page.keyboard.press("q")
                _bub_wait_popup_closed(page)
                _bub_assert_overlay_closed(page)
            finally:
                page.evaluate(
                    """() => {
                        if (window.__ctxMenuProbeHandler) {
                            window.removeEventListener('contextmenu', window.__ctxMenuProbeHandler, true);
                            delete window.__ctxMenuProbeHandler;
                        }
                        delete window.__ctxMenuProbeEvents;
                    }"""
                )
            page.remove_listener("request", record_page_request)

            # Restore the series bubble zoom to `auto` before the double-page
            # pass so the popup keeps its default sizing behaviour.
            fixture.settings(
                {
                    setting_key: json.dumps(
                        {"enabled": True, "showOutlines": False, "zoom": "auto"}
                    )
                },
                key=bubbles_key,
            )

            # --- Double page: switching bubble source across both pages. ---
            fixture.settings({
                "webUI_readingMode": "1",
                "webUI_readingDirection": "1",
                "webUI_pageScaleMode": "2",
                "webUI_shouldUseAutoWebtoonMode": "false",
            })
            fixture.call("PATCH", fixture.progress(book), {"page": 1, "completed": False})
            page.goto(fixture.entry("Bubbles", book), wait_until="domcontentloaded")
            for alt in ("Page #1", "Page #2"):
                page.locator(
                    f'img[data-reader-page-image="true"][alt="{alt}"]'
                ).wait_for(state="visible", timeout=20000)
            page.wait_for_function(
                """() => {
                    const alts = ["Page #1", "Page #2"];
                    return alts.every((alt) => {
                        const img = document.querySelector(
                            `img[data-reader-page-image="true"][alt="${alt}"]`
                        );
                        return !!img && img.complete && img.naturalWidth > 0;
                    });
                }""",
                timeout=20000,
            )
            page.wait_for_timeout(300)

            click_point("Page #1", 380, 205)
            _bub_wait_popup(page)
            # Under 1A deterministic close, clicking Page #2 while Page #1 popup is open closes first;
            # second click opens Page #2's bubble cleanly.
            click_point("Page #2", 310, 245)
            _bub_wait_popup_closed(page)
            click_point("Page #2", 310, 245)
            _bub_wait_popup(page)
            page2_box = page.locator(
                'img[data-reader-page-image="true"][alt="Page #2"]'
            ).bounding_box()
            deadline = time.monotonic() + 8
            source_on_page_two = False
            while time.monotonic() < deadline:
                source_box = page.locator(
                    '[data-reader-bubble-source="true"]'
                ).bounding_box()
                if source_box and page2_box:
                    inside = (
                        source_box["x"] >= page2_box["x"] - 2
                        and source_box["y"] >= page2_box["y"] - 2
                        and source_box["x"] + source_box["width"]
                        <= page2_box["x"] + page2_box["width"] + 2
                        and source_box["y"] + source_box["height"]
                        <= page2_box["y"] + page2_box["height"] + 2
                    )
                    if inside:
                        source_on_page_two = True
                        break
                page.wait_for_timeout(120)
            assert source_on_page_two, (
                "bubble popup did not switch its source highlight to page 2"
            )
            page.keyboard.press("Escape")
            _bub_wait_popup_closed(page)

            # --- Webtoon: tall page band detection and scroll auto-close. ---
            fixture.settings({
                "webUI_readingMode": "4",
                "webUI_readingDirection": "1",
                "webUI_pageScaleMode": None,
                "webUI_shouldUseAutoWebtoonMode": "false",
            })
            fixture.call("PATCH", fixture.progress(book), {"page": 1, "completed": False})
            page.goto(fixture.entry("Bubbles", book), wait_until="domcontentloaded")
            page.locator('img[data-reader-page-image="true"]').first.wait_for(
                state="visible", timeout=20000
            )
            deadline = time.monotonic() + 15
            page3 = page.locator('img[data-reader-page-image="true"][alt="Page #3"]')
            while page3.count() == 0 and time.monotonic() < deadline:
                page.mouse.move(550, 400)
                page.mouse.wheel(0, 900)
                page.wait_for_timeout(150)
            assert page3.count() > 0, "page 3 did not render in webtoon mode"
            page.wait_for_function(
                """() => {
                    const img = document.querySelector('img[data-reader-page-image="true"][alt="Page #3"]');
                    return !!img && img.complete && img.naturalWidth > 0;
                }""",
                timeout=20000,
            )

            assert page.evaluate(_BUB_SCROLL_TO_JS, ["Page #3", 1330]), (
                "could not center page 3 lower band"
            )
            page.wait_for_timeout(250)
            click_point("Page #3", 330, 1330)
            _bub_wait_popup(page)

            moved = page.evaluate(_BUB_SCROLL_BY_JS, ["Page #3", 150])
            assert abs(moved) > 48, (
                f"webtoon scroll displacement too small to close the popup: {moved}"
            )
            _bub_wait_popup_closed(page, timeout=4000)

            # --- Dark inverted bubble on a narrow viewport with reduced motion. ---
            fixture.settings({
                "webUI_readingMode": "0",
                "webUI_readingDirection": "1",
                "webUI_pageScaleMode": None,
                "webUI_shouldUseAutoWebtoonMode": "false",
            })
            # The webtoon segment leaves page 3 dirty; its pagehide keepalive
            # progress PATCH can land after the explicit page 4 write below and
            # win the resume race. Leave the reader first, wait for that flush to
            # settle on the server, then write page 4 deterministically.
            page.goto("about:blank")
            deadline = time.monotonic() + 5
            settled_page = None
            stable = 0
            while time.monotonic() < deadline:
                current_page = fixture.call("GET", fixture.progress(book))["page"]
                stable = stable + 1 if current_page == settled_page else 0
                settled_page = current_page
                if stable >= 2:
                    break
                page.wait_for_timeout(100)
            fixture.call("PATCH", fixture.progress(book), {"page": 4, "completed": False})
            page.set_viewport_size({"width": 360, "height": 640})
            page.emulate_media(reduced_motion="reduce")
            page.goto(fixture.entry("Bubbles", book), wait_until="domcontentloaded")
            page.locator(
                'img[data-reader-page-image="true"][alt="Page #4"]'
            ).wait_for(state="visible", timeout=20000)
            page.wait_for_function(
                """() => {
                    const img = document.querySelector('img[data-reader-page-image="true"][alt="Page #4"]');
                    return !!img && img.complete && img.naturalWidth > 0;
                }""",
                timeout=20000,
            )
            page.wait_for_timeout(350)

            click_point("Page #4", 310, 340)
            popup = _bub_wait_popup(page)
            dark_sample = _bub_canvas_sample(page)
            assert dark_sample["darkBackdrop"] > 0, (
                "magnified dark capsule background was not rendered"
            )
            assert dark_sample["brightText"] > 0, (
                "magnified inverted caption text was not rendered"
            )

            narrow_box = popup.bounding_box()
            assert narrow_box and narrow_box["x"] >= -1 and narrow_box["y"] >= -1, (
                f"bubble popup starts outside the narrow viewport: {narrow_box}"
            )
            assert narrow_box["x"] + narrow_box["width"] <= 361
            assert narrow_box["y"] + narrow_box["height"] <= 641
            no_horizontal_overflow = page.evaluate(
                "Math.max(document.documentElement.scrollWidth, "
                "document.body ? document.body.scrollWidth : 0) <= window.innerWidth"
            )
            assert no_horizontal_overflow, "narrow viewport gained horizontal overflow"
            box_shadow = popup.evaluate("el => getComputedStyle(el).boxShadow")
            assert box_shadow == "none", (
                f"reduced-motion popup still renders a shadow: {box_shadow!r}"
            )

            print(
                "PASS bubble magnifier defaults off, persists per-series, reuses decoded pixels "
                "without extra page fetches, supports keyboard/backdrop/right-click, and adapts "
                "to double-page, webtoon, dark, narrow, and reduced-motion readers"
            )
        finally:
            try:
                page.keyboard.press("Escape")
            except PlaywrightError:
                pass
            try:
                page.set_viewport_size({"width": 1100, "height": 800})
                page.emulate_media(reduced_motion="no-preference")
            except PlaywrightError:
                pass
            fixture.settings({
                "webUI_readingMode": "0",
                "webUI_readingDirection": "0",
                "webUI_pageScaleMode": None,
                "webUI_shouldUseAutoWebtoonMode": "false",
                setting_key: None,
            })
            fixture.settings({setting_key: None}, key=bubbles_key)
            fixture.settings({setting_key: None}, key=paged_key)


def bubble_magnifier_baked_levels_invert_override_src(fixture):
    """Rev44-P1-2 E2E: baked Levels+Invert (`overrideSrc`) decouples bubble cutout from baked pixels with zero white halo."""
    (book,) = fixture.books("Bubbles")
    bubbles_key = f"webui.reader.series.{fixture.series['Bubbles']}"
    bubble_setting_key = "webUI_bubbleMagnifier"
    filter_setting_key = "webUI_customFilter"

    try:
        fixture.settings({
            "webUI_readingMode": "0",
            "webUI_readingDirection": "1",
            "webUI_pageScaleMode": None,
            "webUI_shouldUseAutoWebtoonMode": "false",
        })
        fixture.settings(
            {
                bubble_setting_key: json.dumps(
                    {
                        "enabled": True,
                        "showOutlines": False,
                        "zoom": "2",
                        "displayStyle": "natural_sticker",
                    }
                ),
                filter_setting_key: json.dumps(
                    {
                        "brightness": {"value": 100, "enabled": False},
                        "contrast": {"value": 100, "enabled": False},
                        "saturate": {"value": 100, "enabled": False},
                        "hue": {"value": 0, "enabled": False},
                        "rgba": {
                            "value": {
                                "red": 0,
                                "green": 0,
                                "blue": 0,
                                "alpha": 0,
                                "blendMode": "normal",
                            },
                            "enabled": False,
                        },
                        "sepia": False,
                        "grayscale": False,
                        "invert": True,
                        "mangaFilter": {
                            "level": {
                                "enabled": True,
                                "black": 6,
                                "white": 94,
                                "center": 50,
                                "minimum": 0,
                                "maximum": 100,
                            },
                        },
                    }
                ),
            },
            key=bubbles_key,
        )
        fixture.call("PATCH", fixture.progress(book), {"page": 1, "completed": False})

        with reader_page(fixture) as page:
            page_requests = []
            model_requests = []

            def record_req(request):
                if f"/api/v1/books/{book['id']}/pages/" in request.url:
                    page_requests.append(request.url)
                if "bubble_micro_unet_v2.mabm" in request.url:
                    model_requests.append(request.url)

            page.on("request", record_req)
            page.goto(fixture.entry("Bubbles", book), wait_until="domcontentloaded")
            page.locator('img[data-reader-page-image="true"][alt="Page #1"]').wait_for(
                state="visible", timeout=20000
            )
            # Wait until baked overrideSrc AND unfiltered WeakMap registry entry (bitmap or blob) are both active.
            page.wait_for_function(
                """() => {
                    const img = document.querySelector('img[data-reader-page-image="true"][alt="Page #1"]');
                    if (!img || !img.complete || !(img.naturalWidth > 0)) return false;
                    if (img.dataset.readerHasInvert !== 'true') return false;
                    if (!(img.src || '').startsWith('blob:')) return false;
                    const reg = window.__mangaalphaUnfilteredPageSources;
                    const meta = reg && typeof reg.get === 'function' ? reg.get(img) : null;
                    return Boolean(
                        meta &&
                        meta.hasBakedOverride &&
                        (
                            (meta.unfilteredBitmap && meta.unfilteredBitmap.width > 0) ||
                            (meta.unfilteredSrc && meta.unfilteredSrc.startsWith('blob:'))
                        )
                    );
                }""",
                timeout=20000,
            )
            page.wait_for_timeout(300)
            req_before = len(page_requests)

            # Instrument the unfiltered WeakMap registry before click so we verify real runtime hits (3B-P2-5).
            page.evaluate(
                """() => {
                    const img = document.querySelector('img[data-reader-page-image="true"][alt="Page #1"]');
                    const reg = window.__mangaalphaUnfilteredPageSources;
                    window.__e2eUnfilteredSpy = { hits: 0, usedBitmap: false, usedBlob: false, srcDiffers: false };
                    if (reg && typeof reg.get === 'function' && img) {
                        const origGet = reg.get.bind(reg);
                        reg.get = (target) => {
                            const meta = origGet(target);
                            if (target === img && meta && meta.hasBakedOverride) {
                                window.__e2eUnfilteredSpy.hits += 1;
                                if (meta.unfilteredBitmap && meta.unfilteredBitmap.width > 0) {
                                    window.__e2eUnfilteredSpy.usedBitmap = true;
                                }
                                if (meta.unfilteredSrc && meta.unfilteredSrc.startsWith('blob:')) {
                                    window.__e2eUnfilteredSpy.usedBlob = true;
                                }
                                if (meta.unfilteredSrc && meta.unfilteredSrc !== img.src) {
                                    window.__e2eUnfilteredSpy.srcDiffers = true;
                                }
                            }
                            return meta;
                        };
                        window.__e2eRestoreUnfilteredSpy = () => { reg.get = origGet; };
                    }
                }"""
            )

            pt = _bubble_client_point(page, "Page #1", 380, 205)
            page.mouse.click(pt["x"], pt["y"])
            popup_el = _bub_wait_popup(page)
            assert popup_el.get_attribute("data-reader-bubble-style") == "natural_sticker"
            sample = _bub_canvas_sample(page)

            unfiltered_spy = page.evaluate(
                """() => {
                    const res = window.__e2eUnfilteredSpy || null;
                    if (typeof window.__e2eRestoreUnfilteredSpy === 'function') {
                        window.__e2eRestoreUnfilteredSpy();
                    }
                    return res;
                }"""
            )
            assert unfiltered_spy and unfiltered_spy["hits"] > 0, (
                f"bubble cutout did not read unfiltered WeakMap registry: {unfiltered_spy!r}"
            )
            assert unfiltered_spy["usedBitmap"] or unfiltered_spy["usedBlob"], (
                f"unfiltered registry hit had neither bitmap nor blob source: {unfiltered_spy!r}"
            )
            assert unfiltered_spy["srcDiffers"], (
                f"unfilteredSrc must differ from baked overrideSrc img.src: {unfiltered_spy!r}"
            )

            assert len(page_requests) == req_before, (
                f"baked filter bubble cutout issued extra page fetches: {page_requests[req_before:]}"
            )
            assert sample["corners"] == [0, 0, 0, 0], f"corners must stay transparent: {sample['corners']}"
            assert sample["centerMaxAlpha"] > 200, f"center must stay opaque: {sample['centerMaxAlpha']}"
            assert sample["darkBackdrop"] > 50, (
                f"inverted white bubble paper must render dark: {sample}"
            )
            assert sample["brightText"] > 20, (
                f"inverted dark bubble ink must render bright: {sample}"
            )
            assert sample["filter"] in ("", "none"), (
                f"natural sticker canvas must not carry CSS filter under invert (would create white halo): {sample['filter']!r}"
            )

            # Verify single-pass Levels+Invert on unfiltered original (deep-red first stroke -> cyan, NOT red)
            # AND non-tautological contour-adjacent exterior neighborhood zero shadow/white halo (3B-P2-5).
            contour_probe = page.locator('canvas[data-reader-bubble-sticker-canvas="true"]').evaluate(
                """(canvas) => {
                    const ctx = canvas.getContext('2d');
                    const w = canvas.width;
                    const h = canvas.height;
                    const data = ctx.getImageData(0, 0, w, h).data;
                    const n = w * h;
                    const dist = new Int16Array(n);
                    dist.fill(-1);
                    const queue = new Int32Array(n);
                    let head = 0;
                    let tail = 0;
                    let fgPixels = 0;
                    let cyanInvertedRedStrip = 0;
                    let uninvertedRedPixels = 0;
                    for (let i = 0; i < n; i += 1) {
                        const r = data[i * 4];
                        const g = data[i * 4 + 1];
                        const b = data[i * 4 + 2];
                        const a = data[i * 4 + 3];
                        if (a >= 128) {
                            dist[i] = 0;
                            queue[tail++] = i;
                            fgPixels += 1;
                            if (g > 200 && b > 200 && g - r > 60) cyanInvertedRedStrip += 1;
                            if (r > 120 && g < 60 && b < 60) uninvertedRedPixels += 1;
                        }
                    }
                    while (head < tail) {
                        const idx = queue[head++];
                        const nextD = dist[idx] + 1;
                        if (nextD > 10) continue;
                        const x = idx % w;
                        const y = (idx - x) / w;
                        if (x > 0 && dist[idx - 1] < 0) { dist[idx - 1] = nextD; queue[tail++] = idx - 1; }
                        if (x + 1 < w && dist[idx + 1] < 0) { dist[idx + 1] = nextD; queue[tail++] = idx + 1; }
                        if (y > 0 && dist[idx - w] < 0) { dist[idx - w] = nextD; queue[tail++] = idx - w; }
                        if (y + 1 < h && dist[idx + w] < 0) { dist[idx + w] = nextD; queue[tail++] = idx + w; }
                    }
                    let bandCount = 0;
                    let haloAlphaPixels = 0;
                    let pureShadowPixels = 0;
                    for (let i = 0; i < n; i += 1) {
                        const d = dist[i];
                        const r = data[i * 4];
                        const g = data[i * 4 + 1];
                        const b = data[i * 4 + 2];
                        const a = data[i * 4 + 3];
                        if (d >= 2 && d <= 10 && a > 0 && r === 0 && g === 0 && b === 0) {
                            pureShadowPixels += 1;
                        }
                        if (d >= 4 && d <= 10) {
                            bandCount += 1;
                            if (a > 0) haloAlphaPixels += 1;
                        }
                    }
                    return {
                        fgPixels,
                        bandCount,
                        haloAlphaPixels,
                        pureShadowPixels,
                        cyanInvertedRedStrip,
                        uninvertedRedPixels,
                    };
                }"""
            )
            assert contour_probe["fgPixels"] > 200 and contour_probe["bandCount"] > 100, (
                f"contour halo probe did not cover foreground & exterior band: {contour_probe!r}"
            )
            assert contour_probe["cyanInvertedRedStrip"] > 20 and contour_probe["uninvertedRedPixels"] == 0, (
                f"expected single-pass Levels+Invert on unfiltered original (red strip -> cyan), got {contour_probe!r}"
            )
            assert contour_probe["pureShadowPixels"] == 0, (
                f"expected zero contour-adjacent shadow pixels under invert, got {contour_probe!r}"
            )
            assert contour_probe["haloAlphaPixels"] / contour_probe["bandCount"] < 0.05, (
                f"expected near-zero exterior halo pixels in contour band d=[4..10], got {contour_probe!r}"
            )

            page.keyboard.press("Escape")
            _bub_wait_popup_closed(page)
            page.wait_for_timeout(150)

            # Verify 3B-P1-1 live in browser: disabling bubble magnifier immediately clears unfiltered ImageBitmap/registry,
            # and re-enabling restores the in-memory blob source cleanly with zero extra page fetches.
            quick_on = page.get_by_role("button", name="气泡放大已开启", exact=True)
            ensure_reader_overlay_visible(page, quick_on, hotkey="m", timeout=10.0)
            quick_on.click()
            page.wait_for_function(
                """() => {
                    const img = document.querySelector('img[data-reader-page-image="true"][alt="Page #1"]');
                    const reg = window.__mangaalphaUnfilteredPageSources;
                    return Boolean(img && (!reg || !reg.get(img)));
                }""",
                timeout=10000,
            )
            page.get_by_role("button", name="开启气泡放大", exact=True).click()
            page.wait_for_function(
                """() => {
                    const img = document.querySelector('img[data-reader-page-image="true"][alt="Page #1"]');
                    const reg = window.__mangaalphaUnfilteredPageSources;
                    const meta = img && reg ? reg.get(img) : null;
                    return Boolean(meta && meta.hasBakedOverride && meta.unfilteredSrc && meta.unfilteredSrc !== img.src);
                }""",
                timeout=10000,
            )
            _bub_close_overlay(page)
            assert len(page_requests) == req_before, (
                f"toggling bubble magnifier issued extra page fetches: {page_requests[req_before:]}"
            )
            page.remove_listener("request", record_req)
            print("PASS baked Levels+Invert overrideSrc decouples unfiltered HD bubble cutout with zero white halo")
    finally:
        fixture.settings(
            {bubble_setting_key: None, filter_setting_key: None},
            key=bubbles_key,
        )


def bubble_magnifier_no_wasm_simd_hidden_and_zero_fetch(fixture):
    """Wave 2B hardware admission gate E2E: missing WASM SIMD hides quick button, disables settings, and fetches 0 .wasm/.mabm assets."""
    (book,) = fixture.books("Bubbles")
    bubbles_key = f"webui.reader.series.{fixture.series['Bubbles']}"
    setting_key = "webUI_bubbleMagnifier"

    try:
        # Even if the user previously enabled bubble zoom on another device, an unsupported browser must keep it inert.
        fixture.settings({
            "webUI_readingMode": "0",
            "webUI_readingDirection": "1",
            "webUI_pageScaleMode": None,
            "webUI_shouldUseAutoWebtoonMode": "false",
        })
        fixture.settings(
            {
                setting_key: json.dumps(
                    {
                        "enabled": True,
                        "showOutlines": True,
                        "zoom": "auto",
                        "displayStyle": "natural_sticker",
                    }
                )
            },
            key=bubbles_key,
        )
        fixture.call("PATCH", fixture.progress(book), {"page": 1, "completed": False})

        with reader_page(fixture) as page:
            wasm_requests = []
            model_requests = []

            def record_asset_req(request):
                if "bubble_core.wasm" in request.url:
                    wasm_requests.append(request.url)
                if "bubble_micro_unet_v2.mabm" in request.url:
                    model_requests.append(request.url)

            page.on("request", record_asset_req)
            page.add_init_script("WebAssembly.validate = () => false;")
            page.goto(fixture.entry("Bubbles", book), wait_until="domcontentloaded")
            page.locator('img[data-reader-page-image="true"][alt="Page #1"]').wait_for(
                state="visible", timeout=20000
            )
            page.wait_for_timeout(350)

            # 1. Quick toggle button must be completely hidden when WASM SIMD is unavailable.
            settings_btn = page.get_by_role("button", name=re.compile("设置|Settings"))
            ensure_reader_overlay_visible(page, settings_btn, hotkey="m", timeout=10.0)
            assert page.get_by_role("button", name="开启气泡放大", exact=True).count() == 0, (
                "bubble quick button (off) must be hidden without WASM SIMD"
            )
            assert page.get_by_role("button", name="气泡放大已开启", exact=True).count() == 0, (
                "bubble quick button (on) must be hidden without WASM SIMD"
            )

            # 2. Settings tab must disable toggle and show clear Chinese hardware-unsupported notice.
            settings_btn.click()
            tab = page.get_by_role("tab", name=re.compile("气泡|Bubble"))
            tab.wait_for(state="visible", timeout=10000)
            tab.click()
            notice = page.locator('[data-reader-bubble-unsupported="true"]')
            notice.wait_for(state="visible", timeout=10000)
            notice_text = (notice.text_content() or "").strip()
            assert "WebAssembly SIMD" in notice_text, (
                f"expected WebAssembly SIMD notice in bubble settings, got {notice_text!r}"
            )
            enable_box = _bub_checkbox(page, "启用气泡放大")
            enable_box.wait_for(state="attached", timeout=10000)
            assert enable_box.is_disabled(), "bubble enable toggle must be disabled without WASM SIMD"
            assert not enable_box.is_checked(), "bubble enable toggle must render unchecked without WASM SIMD"

            # 3. Clicking a speech bubble must NOT open popup or render outlines, and 0 .wasm/.mabm assets are fetched.
            _bub_close_settings_and_overlay(page)
            pt = _bubble_client_point(page, "Page #1", 380, 205)
            page.mouse.click(pt["x"], pt["y"])
            page.wait_for_timeout(450)
            assert _bub_popup(page).count() == 0, (
                "bubble popup must never open when WASM SIMD is unsupported"
            )
            assert page.locator("[data-reader-bubble-outline]").count() == 0, (
                "bubble outlines must never render when WASM SIMD is unsupported"
            )
            assert len(wasm_requests) == 0, (
                f"unsupported browser must issue 0 bubble_core.wasm fetches, saw {wasm_requests}"
            )
            assert len(model_requests) == 0, (
                f"unsupported browser must issue 0 bubble_micro_unet_v2.mabm fetches, saw {model_requests}"
            )
            page.remove_listener("request", record_asset_req)
            print("PASS no-WASM-SIMD browser hides quick toggle, disables bubble settings, and issues 0 .wasm/.mabm fetches")
    finally:
        fixture.settings({setting_key: None}, key=bubbles_key)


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
            context.close()
            browser.close()


if __name__ == "__main__":
    main()
