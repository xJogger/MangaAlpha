"""Run against a freshly embedded Go server: python series_detail.e2e.py /path/to/server."""

import argparse
from contextlib import closing
from hashlib import sha256
from pathlib import Path
import runpy
import re
import secrets
import sqlite3
import tempfile
import time
from urllib.parse import parse_qs, urlsplit

from playwright.sync_api import expect, sync_playwright


fixtures = runpy.run_path(str(Path(__file__).with_name("progress.e2e.py")))
temporary_server = fixtures["temporary_server"]
png_page = fixtures["png_page"]
launch_e2e_browser = fixtures["launch_e2e_browser"]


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


def verify(context, origin, sid, bid, browser_name="chromium"):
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
    if cdp is not None:
        transfers = {path: network_status[rid] for rid, path in paths.items()
                     if path in ("/ui/app.js", "/ui/app.css") and rid in network_status}
        assert not transfers, transfers
    else:
        print(f"SKIP (chromium-only CDP probe: immutable asset transfer check on {browser_name})")

    page.goto(f"/series/{sid}")
    page.reload()
    expect(page.locator("#series-actions .btn-cta-read")).to_contain_text("第 082 卷")
    page.wait_for_function("document.getElementById('series-cover-img').naturalWidth > 0")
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

    taxonomies = {"/api/v1/genres", "/api/v1/tags", "/api/v1/publishers"}
    held = []
    series_route = re.compile(r"/api/v1/series\?")
    page.route(series_route, lambda route: held.append(route))
    requests.clear()
    page.goto("/libraries")
    deadline = time.monotonic() + 5
    while not held:
        assert time.monotonic() < deadline, "series list request did not start"
        page.wait_for_timeout(20)
    assert taxonomies.isdisjoint(urlsplit(url).path for url in requests)
    held.pop().continue_()
    expect(page.locator(f'#library-cards a[href="/series/{sid}"]')).to_be_visible()
    page.wait_for_timeout(150)
    assert taxonomies.isdisjoint(urlsplit(url).path for url in requests), (
        f"taxonomies must stay deferred while advanced filter panel is collapsed: {requests}"
    )
    with page.expect_response(lambda response: urlsplit(response.url).path == "/api/v1/publishers"):
        page.locator("#f-adv-toggle").click()
    assert taxonomies <= {urlsplit(url).path for url in requests}
    page.unroute(series_route)
    print("PASS Library taxonomy queries stay deferred until advanced filter panel expands")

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
            verify(context, origin, sid, bid, browser_name=browser_name)
            context.close()
            browser.close()


if __name__ == "__main__":
    main()
