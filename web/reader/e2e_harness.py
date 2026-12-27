"""Shared Playwright E2E harness, fixture generators, and bubble-magnifier scenarios."""

from contextlib import closing, contextmanager
import json
import math
import os
import re
import secrets
import socket
import sqlite3
import struct
import subprocess
import time
from urllib.parse import urlsplit
from zipfile import ZIP_DEFLATED, ZIP_STORED, ZipFile
import zlib

try:
    from playwright.sync_api import Error as PlaywrightError, expect
except ImportError:  # pragma: no cover - allows stdlib helpers without Playwright installed
    PlaywrightError = Exception
    expect = None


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
# click-outside / magnifier E2E cases (and by swipe.e2e.py via e2e_harness).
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
    mode = config.get("magnifierMode")
    if isinstance(mode, str):
        return mode == "bubble"
    value = config.get("enabled")
    if isinstance(value, str):
        return value.strip().lower() in ("1", "true", "yes", "on")
    return bool(value)


def _bub_mode(settings, scope_key):
    config = _bub_bubble_value(settings, scope_key)
    if not isinstance(config, dict):
        return "off"
    mode = config.get("magnifierMode")
    if isinstance(mode, str) and mode in ("off", "bubble", "loupe"):
        return mode
    return "bubble" if _bub_enabled(settings, scope_key) else "off"


def _loupe_el(page):
    return page.locator('[data-reader-free-loupe="true"]')


def _loupe_wait_visible(page, timeout=5000):
    el = _loupe_el(page)
    el.wait_for(state="visible", timeout=timeout)
    return el


def _loupe_wait_hidden(page, timeout=4000):
    el = _loupe_el(page)
    deadline = time.monotonic() + timeout / 1000
    while time.monotonic() < deadline:
        if el.count() == 0 or not el.first.is_visible():
            return
        page.wait_for_timeout(60)
    raise AssertionError("free loupe stayed visible")


def _loupe_canvas_sample(page):
    canvas = page.locator('canvas[data-reader-free-loupe-canvas="true"]')
    canvas.wait_for(state="visible", timeout=5000)
    return canvas.evaluate(
        """(el) => {
            const ctx = el.getContext('2d');
            if (!ctx || el.width <= 0 || el.height <= 0) {
                return { width: el.width, height: el.height, bright: 0, dark: 0, red: 0, filter: '' };
            }
            const data = ctx.getImageData(0, 0, el.width, el.height).data;
            let bright = 0;
            let dark = 0;
            let red = 0;
            for (let i = 0; i < data.length; i += 16) {
                const r = data[i], g = data[i + 1], b = data[i + 2];
                if (r > 210 && g > 210 && b > 210) bright += 1;
                if (r < 80 && g < 80 && b < 80) dark += 1;
                if (r > 130 && g < 60 && b < 60) red += 1;
            }
            return {
                width: el.width,
                height: el.height,
                bright,
                dark,
                red,
                filter: getComputedStyle(el).filter || '',
            };
        }"""
    )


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
            bubble_mode_btn = page.locator('[data-reader-magnifier-setting-mode="bubble"]')
            bubble_mode_btn.wait_for(state="visible", timeout=10000)
            bubble_mode_btn.click()
            page.locator('[data-reader-bubble-e1-hint="true"]').wait_for(
                state="visible", timeout=10000
            )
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

            # --- Global-default (auto-prunes identical series override per S15-F04/KM-8#8)
            #     + explicit follow-global reset after re-diverging, then back to series-only. ---
            follow_global_btn = page.get_by_role("button", name="恢复跟随全局", exact=True)
            page.get_by_role("button", name="设为全局默认", exact=True).click()
            wait_settings(
                lambda current: _bub_enabled(current, GLOBAL_SETTING)
                and not _bub_has_setting(current, bubbles_key),
                "global default did not receive the bubble magnifier or failed to prune identical series override",
            )
            assert follow_global_btn.is_disabled(), (
                "follow-global button should be disabled once series override equals global default"
            )
            outline_box = _bub_checkbox(page, "显示识别轮廓")
            outline_box.wait_for(state="attached", timeout=10000)
            outline_box.check()
            wait_settings(
                lambda current: _bub_has_setting(current, bubbles_key),
                "series override did not reappear after diverging from global default",
            )
            follow_global_btn.click()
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
            quick_bubble = page.locator('[data-reader-magnifier-mode="bubble"]')
            quick_off = page.locator('[data-reader-magnifier-mode="off"]')
            ensure_reader_overlay_visible(
                page,
                quick_bubble,
                hotkey="m",
                timeout=10.0,
            )
            assert quick_bubble.get_attribute("aria-pressed") == "true", (
                "overlay quick control did not reflect enabled bubble mode"
            )
            quick_off.click()
            wait_settings(
                lambda current: not _bub_enabled(current, bubbles_key),
                "overlay quick control did not disable the bubble magnifier",
            )
            quick_bubble.click()
            wait_settings(
                lambda current: _bub_enabled(current, bubbles_key),
                "overlay quick control did not re-enable the bubble magnifier",
            )
            page.wait_for_function(
                """() => {
                    const btn = document.querySelector('[data-reader-magnifier-mode="bubble"]');
                    return Boolean(btn && btn.getAttribute('aria-pressed') === 'true');
                }""",
                timeout=10000,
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
            quick_off = page.locator('[data-reader-magnifier-mode="off"]')
            quick_bubble = page.locator('[data-reader-magnifier-mode="bubble"]')
            ensure_reader_overlay_visible(page, quick_off, hotkey="m", timeout=10.0)
            quick_off.click()
            page.wait_for_function(
                """() => {
                    const img = document.querySelector('img[data-reader-page-image="true"][alt="Page #1"]');
                    const reg = window.__mangaalphaUnfilteredPageSources;
                    return Boolean(img && (!reg || !reg.get(img)));
                }""",
                timeout=10000,
            )
            quick_bubble.click()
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
    """Hardware admission gate E2E: missing WASM SIMD disables AI bubble, keeps free loupe usable, and fetches 0 .wasm/.mabm assets."""
    (book,) = fixture.books("Bubbles")
    bubbles_key = f"webui.reader.series.{fixture.series['Bubbles']}"
    setting_key = "webUI_bubbleMagnifier"

    try:
        # Even if the user previously enabled AI bubble zoom on another device, an unsupported browser must keep AI inert.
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
            page_requests = []

            def record_asset_req(request):
                if "bubble_core.wasm" in request.url:
                    wasm_requests.append(request.url)
                if "bubble_micro_unet_v2.mabm" in request.url:
                    model_requests.append(request.url)
                if f"/api/v1/books/{book['id']}/pages/" in request.url:
                    page_requests.append(request.url)

            page.on("request", record_asset_req)
            page.add_init_script("WebAssembly.validate = () => false;")
            page.goto(fixture.entry("Bubbles", book), wait_until="domcontentloaded")
            page.locator('img[data-reader-page-image="true"][alt="Page #1"]').wait_for(
                state="visible", timeout=20000
            )
            page.wait_for_timeout(350)

            # 1. Quick control MUST stay visible without WASM SIMD, with AI bubble disabled and free loupe enabled.
            settings_btn = page.get_by_role("button", name=re.compile("设置|Settings"))
            ensure_reader_overlay_visible(page, settings_btn, hotkey="m", timeout=10.0)
            quick_wrap = page.locator('[data-reader-magnifier-quick="true"]')
            quick_wrap.wait_for(state="visible", timeout=10000)
            quick_bubble = page.locator('[data-reader-magnifier-mode="bubble"]')
            quick_loupe = page.locator('[data-reader-magnifier-mode="loupe"]')
            quick_off = page.locator('[data-reader-magnifier-mode="off"]')
            assert quick_bubble.is_disabled(), "AI bubble quick button must be disabled without WASM SIMD"
            assert not quick_loupe.is_disabled(), "free loupe quick button must stay enabled without WASM SIMD"
            assert not quick_off.is_disabled(), "off quick button must stay enabled without WASM SIMD"
            quick_notice = page.locator('[data-reader-bubble-unsupported-quick="true"]')
            quick_notice.wait_for(state="visible", timeout=5000)
            assert "WASM SIMD" in (quick_notice.text_content() or ""), (
                f"expected WASM SIMD notice in quick control, got {quick_notice.text_content()!r}"
            )

            # 2. Settings tab must disable AI bubble button, keep loupe usable, and show WebAssembly SIMD notice.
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
            setting_bubble = page.locator('[data-reader-magnifier-setting-mode="bubble"]')
            setting_loupe = page.locator('[data-reader-magnifier-setting-mode="loupe"]')
            assert setting_bubble.is_disabled(), "AI bubble setting button must be disabled without WASM SIMD"
            assert setting_bubble.get_attribute("aria-pressed") == "false"
            assert not setting_loupe.is_disabled(), "free loupe setting button must remain enabled without WASM SIMD"

            # 3. Clicking a speech bubble must NOT open AI popup or render outlines, and 0 .wasm/.mabm assets are fetched.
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

            # 4. Switching to 'loupe' on the SAME no-WASM-SIMD browser works 100% with 0 .wasm/.mabm/page refetches.
            ensure_reader_overlay_visible(page, quick_loupe, hotkey="m", timeout=10.0)
            quick_loupe.click()
            _bub_wait_settings(
                fixture,
                page,
                lambda cur: _bub_mode(cur, bubbles_key) == "loupe",
                "free loupe mode was not persisted on no-WASM-SIMD browser",
            )
            _bub_close_overlay(page)
            req_before = len(page_requests)
            page.mouse.move(pt["x"], pt["y"])
            page.keyboard.down("z")
            loupe = _loupe_wait_visible(page)
            assert loupe.get_attribute("data-reader-free-loupe-trigger") == "hotkey"
            sample = _loupe_canvas_sample(page)
            assert sample["bright"] > 0 and sample["dark"] > 0, (
                f"no-WASM-SIMD free loupe canvas did not paint decoded page pixels: {sample}"
            )
            page.keyboard.up("z")
            _loupe_wait_hidden(page)

            assert len(page_requests) == req_before, (
                f"no-WASM-SIMD free loupe issued extra page fetches: {page_requests[req_before:]}"
            )
            assert len(wasm_requests) == 0, (
                f"unsupported browser must issue 0 bubble_core.wasm fetches, saw {wasm_requests}"
            )
            assert len(model_requests) == 0, (
                f"unsupported browser must issue 0 bubble_micro_unet_v2.mabm fetches, saw {model_requests}"
            )
            page.remove_listener("request", record_asset_req)
            print("PASS no-WASM-SIMD browser disables AI bubble, keeps free loupe working, and issues 0 .wasm/.mabm fetches")
    finally:
        fixture.settings({setting_key: None}, key=bubbles_key)


def free_loupe_desktop_and_mobile_interactions(fixture):
    """Exercise zero-AI free loupe across PC (Z hold, right-drag, wheel 1.5x~4x, Shift+Right, custom key, E1) and mobile touch."""
    (book,) = fixture.books("Bubbles")
    bubbles_key = f"webui.reader.series.{fixture.series['Bubbles']}"
    setting_key = "webUI_bubbleMagnifier"
    blank_point = (240, 310)

    try:
        fixture.settings({
            "webUI_readingMode": "0",
            "webUI_readingDirection": "1",
            "webUI_pageScaleMode": None,
            "webUI_shouldUseAutoWebtoonMode": "false",
            setting_key: None,
        })
        fixture.settings({setting_key: None}, key=bubbles_key)
        fixture.call("PATCH", fixture.progress(book), {"page": 1, "completed": False})

        with reader_page(fixture) as page:
            wasm_requests = []
            model_requests = []
            page_requests = []

            def record_req(request):
                if "bubble_core.wasm" in request.url:
                    wasm_requests.append(request.url)
                if "bubble_micro_unet_v2.mabm" in request.url:
                    model_requests.append(request.url)
                if f"/api/v1/books/{book['id']}/pages/" in request.url:
                    page_requests.append(request.url)

            page.on("request", record_req)
            page.goto(fixture.entry("Bubbles", book), wait_until="domcontentloaded")
            page.locator('img[data-reader-page-image="true"][alt="Page #1"]').wait_for(
                state="visible", timeout=20000
            )
            page.wait_for_timeout(300)

            pt = _bubble_client_point(page, "Page #1", 380, 205)

            # 1. Mode 'off': Z hold does NOT open loupe, right-click passes native contextmenu.
            page.evaluate(
                """() => {
                    window.__loupeCtxEvents = [];
                    window.__loupeCtxHandler = (e) => {
                        window.__loupeCtxEvents.push({
                            shiftKey: Boolean(e.shiftKey),
                            defaultPrevented: Boolean(e.defaultPrevented),
                        });
                    };
                    window.addEventListener('contextmenu', window.__loupeCtxHandler, false);
                }"""
            )
            page.mouse.move(pt["x"], pt["y"])
            page.keyboard.down("z")
            page.wait_for_timeout(150)
            assert _loupe_el(page).count() == 0, "free loupe opened while magnifier mode is off"
            page.keyboard.up("z")
            page.mouse.click(pt["x"], pt["y"], button="right")
            off_ctx = page.evaluate("() => window.__loupeCtxEvents[window.__loupeCtxEvents.length - 1]")
            assert off_ctx and off_ctx["defaultPrevented"] is False, (
                f"mode 'off' must not intercept right-click contextmenu: {off_ctx}"
            )

            # 2. Switch to 'loupe' mode via quick control; verify per-series persistence & zero WASM/MABM fetch.
            quick_loupe = page.locator('[data-reader-magnifier-mode="loupe"]')
            ensure_reader_overlay_visible(page, quick_loupe, hotkey="m", timeout=10.0)
            quick_loupe.click()
            snapshot = _bub_wait_settings(
                fixture,
                page,
                lambda cur: _bub_mode(cur, bubbles_key) == "loupe" and not _bub_enabled(cur, bubbles_key),
                "free loupe mode was not persisted per series",
            )
            assert not _bub_has_setting(snapshot, GLOBAL_SETTING), (
                "enabling per-series free loupe leaked into global settings"
            )
            _bub_close_overlay(page)

            # 3. Hold Z -> 60fps loupe opens, renders real pixels with 0 page refetches & 0 WASM/MABM, releases cleanly.
            req_before = len(page_requests)
            page.mouse.move(pt["x"], pt["y"])
            page.keyboard.down("z")
            loupe = _loupe_wait_visible(page)
            assert loupe.get_attribute("data-reader-free-loupe-trigger") == "hotkey"
            badge_text = (page.locator('[data-reader-free-loupe-badge="true"]').text_content() or "").strip()
            assert badge_text == "2.2x", f"expected default 2.2x badge, got {badge_text!r}"
            sample = _loupe_canvas_sample(page)
            assert sample["bright"] > 0 and sample["dark"] > 0 and sample["red"] > 0, (
                f"free loupe canvas did not paint decoded page pixels: {sample}"
            )
            assert "drop-shadow" not in sample["filter"].lower()
            box_before = loupe.bounding_box()
            pt2 = _bubble_client_point(page, "Page #1", 215, 415)
            page.mouse.move(pt2["x"], pt2["y"])
            page.wait_for_timeout(120)
            box_after = loupe.bounding_box()
            assert box_before and box_after and (
                abs(box_after["x"] - box_before["x"]) > 5 or abs(box_after["y"] - box_before["y"]) > 5
            ), f"free loupe did not follow mouse movement: {box_before} -> {box_after}"

            # 4. Mouse wheel live zoom (1.5x ~ 4.0x, step 0.25x) without flipping page.
            page.mouse.wheel(0, -120)
            page.wait_for_timeout(80)
            assert loupe.get_attribute("data-reader-free-loupe-zoom") == "2.45", (
                f"expected 2.45 zoom after one wheel-up, got {loupe.get_attribute('data-reader-free-loupe-zoom')!r}"
            )
            for _ in range(10):
                page.mouse.wheel(0, -120)
            page.wait_for_timeout(80)
            assert loupe.get_attribute("data-reader-free-loupe-zoom") == "4", (
                f"expected 4x max zoom clamp, got {loupe.get_attribute('data-reader-free-loupe-zoom')!r}"
            )
            for _ in range(15):
                page.mouse.wheel(0, 120)
            page.wait_for_timeout(80)
            assert loupe.get_attribute("data-reader-free-loupe-zoom") == "1.5", (
                f"expected 1.5x min zoom clamp, got {loupe.get_attribute('data-reader-free-loupe-zoom')!r}"
            )
            assert page.locator('img[data-reader-page-image="true"][alt="Page #1"]').is_visible(), (
                "wheel zoom while loupe active unexpectedly flipped page"
            )
            page.keyboard.up("z")
            _loupe_wait_hidden(page)
            _bub_wait_settings(
                fixture,
                page,
                lambda cur: (_bub_bubble_value(cur, bubbles_key) or {}).get("freeLoupeZoom") == 1.5,
                "wheel-adjusted freeLoupeZoom was not persisted",
            )

            # 5. Plain right-drag opens loupe & suppresses native contextmenu; release closes cleanly.
            page.mouse.move(pt["x"], pt["y"])
            page.mouse.down(button="right")
            loupe = _loupe_wait_visible(page)
            assert loupe.get_attribute("data-reader-free-loupe-trigger") == "right_drag"
            page.mouse.move(pt2["x"], pt2["y"])
            page.wait_for_timeout(80)
            page.mouse.up(button="right")
            _loupe_wait_hidden(page)

            # 6. Shift + Right-Click rescue hatch passes native browser contextmenu through.
            prev_ctx_count = page.evaluate("() => window.__loupeCtxEvents.length")
            page.keyboard.down("Shift")
            page.mouse.click(pt["x"], pt["y"], button="right")
            page.keyboard.up("Shift")
            page.wait_for_timeout(120)
            shift_ctx = page.evaluate(
                "(prev) => window.__loupeCtxEvents.slice(prev).pop() || null",
                prev_ctx_count,
            )
            assert shift_ctx and shift_ctx["shiftKey"] is True and shift_ctx["defaultPrevented"] is False, (
                f"Shift+Right-Click rescue hatch must pass native menu through: {shift_ctx}"
            )
            assert _loupe_el(page).count() == 0, "Shift+Right-Click must not open free loupe"

            # 7. Focused editable input must NOT have Z stolen by free loupe.
            page.evaluate(
                """() => {
                    const inp = document.createElement('input');
                    inp.id = '__e2e_loupe_input_guard';
                    inp.style.cssText = 'position:fixed;top:4px;left:4px;z-index:99999;';
                    document.body.appendChild(inp);
                    inp.focus();
                }"""
            )
            page.keyboard.down("z")
            page.wait_for_timeout(120)
            assert _loupe_el(page).count() == 0, "free loupe stole Z key while an input had focus"
            page.keyboard.up("z")
            page.evaluate("() => document.getElementById('__e2e_loupe_input_guard')?.remove()")

            # 8. Custom PC hotkey in Settings: reject forbidden ArrowLeft, accept X, and reset to Z.
            _bub_open_settings(page)
            key_btn = page.locator('[data-reader-loupe-key-button="true"]')
            key_btn.wait_for(state="visible", timeout=10000)
            key_btn.click()
            page.keyboard.press("ArrowLeft")
            page.locator('[data-reader-loupe-key-error="true"]').wait_for(state="visible", timeout=5000)
            page.keyboard.press("x")
            page.wait_for_function(
                """() => {
                    const b = document.querySelector('[data-reader-loupe-key-button="true"]');
                    return Boolean(b && (b.textContent || '').includes('当前：X'));
                }""",
                timeout=5000,
            )
            _bub_close_settings_and_overlay(page)
            page.mouse.move(pt["x"], pt["y"])
            page.keyboard.down("z")
            page.wait_for_timeout(100)
            assert _loupe_el(page).count() == 0, "old Z key still opened loupe after rebinding to X"
            page.keyboard.up("z")
            page.keyboard.down("x")
            _loupe_wait_visible(page)
            page.keyboard.up("x")
            _loupe_wait_hidden(page)

            _bub_open_settings(page)
            page.locator('[data-reader-loupe-key-reset="true"]').click()
            page.wait_for_function(
                """() => {
                    const b = document.querySelector('[data-reader-loupe-key-button="true"]');
                    return Boolean(b && (b.textContent || '').includes('当前：Z'));
                }""",
                timeout=5000,
            )
            _bub_close_settings_and_overlay(page)

            # Assert 0 WASM / 0 MABM / 0 extra page fetches across ALL free-loupe operations so far!
            assert len(page_requests) == req_before, (
                f"free loupe issued extra page fetches: {page_requests[req_before:]}"
            )
            assert len(wasm_requests) == 0, f"free loupe must never fetch bubble_core.wasm: {wasm_requests}"
            assert len(model_requests) == 0, f"free loupe must never fetch bubble_micro_unet_v2.mabm: {model_requests}"

            # 9. Decision E1: in AI 'bubble' mode, holding Z over non-bubble area temporarily opens free loupe.
            quick_bubble = page.locator('[data-reader-magnifier-mode="bubble"]')
            ensure_reader_overlay_visible(page, quick_bubble, hotkey="m", timeout=10.0)
            quick_bubble.click()
            _bub_wait_settings(
                fixture,
                page,
                lambda cur: _bub_mode(cur, bubbles_key) == "bubble",
                "switching to bubble mode failed before E1 check",
            )
            _bub_close_overlay(page)
            blank_pt = _bubble_client_point(page, "Page #1", *blank_point)
            page.mouse.move(blank_pt["x"], blank_pt["y"])
            page.keyboard.down("z")
            e1_loupe = _loupe_wait_visible(page)
            assert e1_loupe.get_attribute("data-reader-free-loupe-mode") == "bubble"
            assert e1_loupe.get_attribute("data-reader-free-loupe-trigger") == "hotkey"
            page.keyboard.up("z")
            _loupe_wait_hidden(page)

            # 10. Mobile touch (390x844): 350ms long-press opens loupe ABOVE finger, top-edge flips BELOW, two-finger cancels!
            fixture.settings(
                {setting_key: json.dumps({"magnifierMode": "loupe", "enabled": False, "freeLoupeZoom": 2.2})},
                key=bubbles_key,
            )
            page.set_viewport_size({"width": 390, "height": 844})
            page.goto(fixture.entry("Bubbles", book), wait_until="domcontentloaded")
            page.locator('img[data-reader-page-image="true"][alt="Page #1"]').wait_for(
                state="visible", timeout=20000
            )
            page.wait_for_timeout(300)

            mid_pt = _bubble_client_point(page, "Page #1", 320, 500)
            top_pt = _bubble_client_point(page, "Page #1", 320, 70)
            page.evaluate(
                """({ x, y }) => {
                    const mkTouch = (target, id, cx, cy) => {
                        if (typeof Touch === 'function') {
                            try {
                                return new Touch({ identifier: id, target, clientX: cx, clientY: cy, pageX: cx, pageY: cy, screenX: cx, screenY: cy });
                            } catch (_) {
                                // WebKit exposes Touch as a non-constructable interface; fall back to TouchLike.
                            }
                        }
                        return { identifier: id, target, clientX: cx, clientY: cy, pageX: cx, pageY: cy, screenX: cx, screenY: cy };
                    };
                    window.__dispatchLoupeTouch = (type, active, changed) => {
                        const target = document.querySelector('img[data-reader-page-image="true"][alt="Page #1"]');
                        if (!target) throw new Error('missing Page #1 image');
                        const ev = new Event(type, { bubbles: true, cancelable: true });
                        Object.defineProperty(ev, 'touches', { value: active.map((t) => mkTouch(target, t.id, t.x, t.y)) });
                        Object.defineProperty(ev, 'targetTouches', { value: active.map((t) => mkTouch(target, t.id, t.x, t.y)) });
                        Object.defineProperty(ev, 'changedTouches', { value: changed.map((t) => mkTouch(target, t.id, t.x, t.y)) });
                        target.dispatchEvent(ev);
                    };
                    window.__dispatchLoupeTouch('touchstart', [{ id: 1, x, y }], [{ id: 1, x, y }]);
                }""",
                {"x": mid_pt["x"], "y": mid_pt["y"]},
            )
            page.wait_for_timeout(440)
            touch_loupe = _loupe_wait_visible(page)
            assert touch_loupe.get_attribute("data-reader-free-loupe-trigger") == "touch"
            above_box = touch_loupe.bounding_box()
            assert above_box and above_box["y"] + above_box["height"] < mid_pt["y"], (
                f"mobile loupe should sit ABOVE finger (finger y={mid_pt['y']}), got {above_box}"
            )
            assert above_box["x"] >= 0 and above_box["x"] + above_box["width"] <= 391
            assert above_box["y"] >= 0 and above_box["y"] + above_box["height"] <= 845

            # Drag finger near top edge -> loupe flips BELOW finger cleanly inside viewport.
            page.evaluate(
                """({ x, y }) => {
                    window.__dispatchLoupeTouch('touchmove', [{ id: 1, x, y }], [{ id: 1, x, y }]);
                }""",
                {"x": top_pt["x"], "y": top_pt["y"]},
            )
            page.wait_for_timeout(120)
            below_box = touch_loupe.bounding_box()
            assert below_box and below_box["y"] > top_pt["y"], (
                f"near-top mobile loupe should flip BELOW finger (finger y={top_pt['y']}), got {below_box}"
            )
            assert below_box["x"] >= 0 and below_box["x"] + below_box["width"] <= 391
            assert below_box["y"] >= 0 and below_box["y"] + below_box["height"] <= 845

            # Two-finger touch immediately cancels active loupe to yield to pinch-zoom!
            page.evaluate(
                """({ x, y }) => {
                    window.__dispatchLoupeTouch(
                        'touchstart',
                        [{ id: 1, x, y }, { id: 2, x: x + 40, y: y + 40 }],
                        [{ id: 2, x: x + 40, y: y + 40 }]
                    );
                }""",
                {"x": top_pt["x"], "y": top_pt["y"]},
            )
            _loupe_wait_hidden(page)
            page.evaluate(
                """({ x, y }) => {
                    window.__dispatchLoupeTouch('touchend', [], [{ id: 1, x, y }, { id: 2, x: x + 40, y: y + 40 }]);
                    delete window.__dispatchLoupeTouch;
                }""",
                {"x": top_pt["x"], "y": top_pt["y"]},
            )

            page.remove_listener("request", record_req)
            print(
                "PASS free loupe PC (Z hold, right-drag, wheel 1.5x~4x, Shift+Right rescue, custom key, E1) "
                "and mobile touch (above-finger offset, top-edge flip, two-finger pinch cancel)"
            )
    finally:
        fixture.settings({
            "webUI_readingMode": "0",
            "webUI_readingDirection": "0",
            "webUI_pageScaleMode": None,
            "webUI_shouldUseAutoWebtoonMode": "false",
            setting_key: None,
        })
        fixture.settings({setting_key: None}, key=bubbles_key)

