"""Exercise the Kobo device manager, list opt-in, and EPUB delivery in Chromium."""

import argparse
from pathlib import Path
import re
import secrets
import sys
import tempfile
from urllib.parse import urlsplit
from zipfile import ZipFile

from playwright.sync_api import expect, sync_playwright

_READER_DIR = str(Path(__file__).resolve().parent)
if _READER_DIR not in sys.path:
    sys.path.insert(0, _READER_DIR)

from e2e_harness import launch_e2e_browser, png_page, temporary_server
from page_favorites_e2e_checks import verify_page_favorites

DEVICE_API = "/admin/api/me/kobo/devices"


def fixture_epub(path):
    with ZipFile(path, "w") as epub:
        epub.writestr("mimetype", "application/epub+zip")
        epub.writestr("META-INF/container.xml", '<container><rootfiles><rootfile full-path="book.opf"/></rootfiles></container>')
        epub.writestr("book.opf", """<package xmlns:dc="http://purl.org/dc/elements/1.1/">
          <metadata><dc:title>Fixture Novel</dc:title><dc:creator>Fixture Author</dc:creator></metadata>
          <manifest><item id="text" href="chapter.xhtml" media-type="application/xhtml+xml"/>
          <item id="cover" href="cover.png" media-type="image/png" properties="cover-image"/></manifest>
          <spine><itemref idref="text"/></spine></package>""")
        epub.writestr("chapter.xhtml", '<html xmlns="http://www.w3.org/1999/xhtml"><head><title>Fixture</title></head><body><p>Fixture chapter.</p></body></html>')
        epub.writestr("cover.png", png_page(1))


def verify(context, origin, root):
    headers = {"Origin": origin, "X-FK115-UI": "1"}

    def api(method, path, data=None):
        res = context.request.fetch(path, method=method, data=data, headers=headers)
        assert res.ok, f"{method} returned HTTP {res.status}"
        return res.json() if res.status != 204 else None

    api("POST", "/admin/api/auth/setup", {"username": "kobo-fixture", "password": secrets.token_urlsafe(24)})
    page = context.new_page()
    page.goto("/account")
    panel = page.locator("#kobo")
    panel.locator("summary", has_text="新增 Kobo 设备").click()
    create = panel.locator("[data-kobo-device-form]").last
    expect(create.locator("[name=modelId]")).to_have_value("")
    create.get_by_label("设备名称").fill("Fixture Kobo")
    create.get_by_role("button", name="新增 Kobo 设备").click()
    snippet = panel.locator("#kobo-sync-snippet")
    expect(snippet).to_have_value(re.compile(r"^api_endpoint=.+/kobo/"))
    path = urlsplit(snippet.input_value().split("=", 1)[1]).path
    hint = context.request.get(path + "/v1/initialization", headers={"x-kobo-devicemodel": "Kobo Libra Colour"})
    assert hint.ok, hint.status
    for _ in range(50):
        device = api("GET", DEVICE_API)["devices"][0]
        if device["detectedModel"]:
            break
        page.wait_for_timeout(50)
    assert device["detectedModel"] == "Kobo Libra Colour" and device["modelId"] == ""
    page.reload()
    expect(panel.get_by_text("检测到型号：Kobo Libra Colour")).to_be_visible()
    panel.get_by_role("button", name="一键采用").click()
    expect(panel.get_by_role("button", name="一键采用")).to_have_count(0)
    assert api("GET", DEVICE_API)["devices"][0]["modelId"] == "kobo_libra_colour"

    page.locator("#devices").get_by_role("link", name="发送到 Kobo").click()
    send = page.locator("#kobo-send-panel")
    expect(send.get_by_text(re.compile(r"/ 5 GiB · 单本上限 200 MiB"))).to_be_visible()
    expect(send.get_by_role("checkbox", name=re.compile("自动转为 KePub"))).to_be_checked()
    fixture = root / "fixture.epub"
    fixture_epub(fixture)
    send.locator("input[type=file]").set_input_files(fixture)
    send.get_by_role("button", name="上传到 Kobo").click()
    book = send.locator(".kobo-book")
    expect(book.get_by_text("Fixture Novel")).to_be_visible()
    expect(book.get_by_text("Fixture Author")).to_be_visible()
    expect(book.get_by_text(re.compile(r"\d+(\.\d+)? (B|KB)"))).to_be_visible()
    expect(book.get_by_role("img", name="封面")).to_be_visible()
    expect(book.get_by_role("img", name="封面")).to_have_js_property("complete", True)
    assert book.get_by_role("img", name="封面").evaluate("(img) => img.naturalWidth") > 0
    for theme in ("light", "dark"):
        page.evaluate("(theme) => document.documentElement.dataset.theme = theme", theme)
        for width in (360, 390):
            page.set_viewport_size({"width": width, "height": 790})
            assert page.evaluate("document.documentElement.scrollWidth <= innerWidth"), f"overflow at {width}px in {theme}"
    book.get_by_role("button", name=re.compile("删除")).click()
    page.get_by_role("button", name="确认删除", exact=True).click()
    expect(send.get_by_text("暂无已上传书籍。")).to_be_visible()

    entries = (
        ("collections", api("POST", "/api/v1/collections", {"name": "Kobo collection"})),
        ("readlists", api("POST", "/api/v1/readlists", {"name": "Kobo readlist"})),
    )
    for kind, entry in entries:
        entry_page = f"/{kind}/{entry['id']}"
        page.goto(entry_page)
        toggle = page.get_by_role("checkbox", name="同步到 Kobo")
        expect(toggle).not_to_be_checked()
        toggle.check()
        expect(page.get_by_role("button", name="预先转换")).to_be_visible()
        assert api("GET", "/api/v1" + entry_page)["koboSync"] is True
        page.reload()
        expect(toggle).to_be_checked()
        toggle.uncheck()
        expect(page.get_by_role("button", name="预先转换")).to_be_hidden()
        assert api("GET", "/api/v1" + entry_page)["koboSync"] is False
    print("Kobo device creation, hint adoption, EPUB upload and deletion, mobile layout, collection and readlist opt-in passed")
    verify_page_favorites(context, origin, root)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("server", type=Path)
    args = parser.parse_args()
    with tempfile.TemporaryDirectory(prefix="kobo-e2e-") as directory, sync_playwright() as playwright:
        root = Path(directory)
        with temporary_server(args.server.resolve(), root) as origin:
            _browser_name, browser = launch_e2e_browser(playwright)
            context = browser.new_context(base_url=origin, viewport={"width": 390, "height": 790})
            verify(context, origin, root)
            context.close()
            browser.close()


if __name__ == "__main__":
    main()
