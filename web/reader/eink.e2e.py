"""Run with a Go server binary embedding the static assets."""

import argparse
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

from e2e_harness import launch_e2e_browser, png_page, temporary_server

DEVICES = "/admin/api/me/devices"


def json_request(context, origin, method, path, data=None):
    response = context.request.fetch(path, method=method, data=data, headers={"Origin": origin, "X-FK115-UI": "1"})
    assert response.ok, f"{method} {path} returned HTTP {response.status}"
    return response.json() if response.status != 204 else None


def prepare_library(context, origin, root, password):
    def api(method, path, data=None):
        return json_request(context, origin, method, path, data)

    api("POST", "/admin/api/auth/setup", {"username": "eink-reader", "password": password})
    for number in range(78):
        folder = root / f"Fixture {number:02}"
        folder.mkdir(parents=True)
        if number == 0:
            with ZipFile(folder / "Volume 01.cbz", "w") as archive:
                archive.writestr("001.png", png_page(1))
                archive.writestr("002.png", png_page(2))
            for volume in range(2, 27):
                (folder / f"Volume {volume:02}.cbz").write_bytes(b"directory-scan fixture")
        else:
            (folder / "Volume 01.cbz").write_bytes(b"directory-scan fixture")
    library = api("POST", "/api/agent/v1/libraries", {
        "name": "E-ink fixture library", "providerType": "local", "rootPath": str(root),
    })
    api("POST", f"/api/agent/v1/libraries/{library['id']}/scan")
    deadline = time.monotonic() + 15
    while api("GET", "/api/v1/series?size=1")["totalElements"] != 78:
        assert time.monotonic() < deadline, "scan did not finish"
        time.sleep(0.05)
    series = api("GET", "/api/v1/series?search=Fixture%2000")["content"][0]["id"]
    other_series = api("GET", "/api/v1/series?search=Fixture%2001")["content"][0]["id"]
    book = api("GET", f"/api/v1/series/{series}/books")["content"][0]
    assert book["media"]["pagesCount"] == 0, "browse populated the archive index"
    api("PATCH", f"/api/v1/books/{book['id']}/read-progress", {"page": 2, "completed": False})
    collection = api("POST", "/api/v1/collections", {"name": "Fixture collection", "seriesIds": [series]})
    readlist = api("POST", "/api/v1/readlists", {"name": "Fixture readlist", "bookIds": [book["id"]]})
    return library["id"], series, other_series, book["id"], collection["id"], readlist["id"]


def assert_layout(page, expect_tiles=True, night=False):
    expect(page.locator("#grid")).to_have_attribute("aria-busy", "false")
    if expect_tiles:
        expect(page.locator(".tile").first).to_be_visible()
    checks = page.evaluate("""({night}) => {
      const near = (a, b, eps = 0.75) => Math.abs(a - b) <= eps;
      const rect = (box) => ({
        left: box.left, top: box.top, right: box.right, bottom: box.bottom,
        width: box.width, height: box.height,
      });
      const nodes = [...document.querySelectorAll('body, nav a, .tile, #pager button, #view-bar a, #theme-toggle')];
      const black = 'rgb(0, 0, 0)', white = 'rgb(255, 255, 255)';
      const fg = night ? white : black;
      const bg = night ? black : white;
      const grid = document.querySelector('#grid');
      const gridBox = grid.getBoundingClientRect();
      const fits = (node) => node.scrollHeight <= node.clientHeight && node.scrollWidth <= node.clientWidth;
      const bounds = (selector) => document.querySelector(selector).getBoundingClientRect();
      const short = innerHeight <= 370;
      const nav = document.querySelector('nav[aria-label="主导航"]');
      const navBounds = nav.getBoundingClientRect();
      const tabs = [...nav.querySelectorAll('a')];
      const header = bounds('#view-bar');
      const pager = document.querySelector('#pager');
      const pagerBounds = pager.getBoundingClientRect();
      const pagerStyle = getComputedStyle(pager);
      const leftHeader = document.querySelector('#home-views').hidden ? '#view-title' : '#home-views';

      let noScrollFailureDetail = null;
      const noScroll = [
        ['html', document.documentElement],
        ['body', document.body],
        ['#grid', grid],
        ['nav', nav],
        ['#view-bar', document.querySelector('#view-bar')],
        ['#pager', pager],
      ].every(([label, node]) => {
        const ok = fits(node);
        if (!ok && !noScrollFailureDetail) {
          noScrollFailureDetail = {
            node: label,
            scrollWidth: node.scrollWidth, clientWidth: node.clientWidth,
            scrollHeight: node.scrollHeight, clientHeight: node.clientHeight,
          };
        }
        return ok;
      });

      let navigationFailureDetail = null;
      const expectedNavHeight = short ? 36 : 44;
      const navChecks = {
        bottom: near(navBounds.bottom, innerHeight),
        topMatchesPager: near(navBounds.top, pagerBounds.bottom),
        height: near(navBounds.height, expectedNavHeight),
        borderTop: getComputedStyle(nav).borderTopWidth === '1px',
        tabCount: tabs.length === 5,
      };
      const navTabsOk = tabs.every((tab, index) => {
        const box = tab.getBoundingClientRect();
        const tabChecks = {
          width: near(box.width, navBounds.width / 5),
          left: near(box.left, navBounds.left + index * navBounds.width / 5),
          top: near(box.top, navBounds.top + 1),
          bottom: near(box.bottom, navBounds.bottom),
          nowrap: getComputedStyle(tab).whiteSpace === 'nowrap',
          fits: fits(tab),
        };
        const ok = Object.values(tabChecks).every(Boolean);
        if (!ok && !navigationFailureDetail) {
          navigationFailureDetail = {
            tabIndex: index,
            tabText: tab.textContent,
            failed: Object.entries(tabChecks).filter(([, pass]) => !pass).map(([k]) => k),
            box: rect(box),
            nav: rect(navBounds),
            scroll: { sw: tab.scrollWidth, cw: tab.clientWidth, sh: tab.scrollHeight, ch: tab.clientHeight },
          };
        }
        return ok;
      });
      const navigation = Object.values(navChecks).every(Boolean) && navTabsOk;
      if (!navigation && !navigationFailureDetail) {
        navigationFailureDetail = {
          failed: Object.entries(navChecks).filter(([, pass]) => !pass).map(([k]) => k),
          innerHeight,
          expectedNavHeight,
          nav: rect(navBounds),
          pager: rect(pagerBounds),
          borderTopWidth: getComputedStyle(nav).borderTopWidth,
          tabCount: tabs.length,
        };
      }

      let paginationFailureDetail = null;
      const expectedControlHeight = short ? 30 : 36;
      const pagerPaddingOk = pagerStyle.paddingTop === '1px' && pagerStyle.paddingBottom === '1px';
      const pagerControlsOk = [...pager.querySelectorAll('button, input')].every((control) => {
        const box = control.getBoundingClientRect();
        const ok = near(box.height, expectedControlHeight);
        if (!ok && !paginationFailureDetail) {
          paginationFailureDetail = {
            control: control.id || control.tagName,
            expectedHeight: expectedControlHeight,
            box: rect(box),
          };
        }
        return ok;
      });
      const pagination = pagerPaddingOk && pagerControlsOk;
      if (!pagination && !paginationFailureDetail) {
        paginationFailureDetail = {
          paddingTop: pagerStyle.paddingTop,
          paddingBottom: pagerStyle.paddingBottom,
        };
      }

      const gridMargin = near(gridBox.left, 4) && near(gridBox.right, innerWidth - 4);
      const gridMarginFailureDetail = gridMargin ? null : {
        innerWidth,
        grid: rect(gridBox),
      };

      let headerFailureDetail = null;
      const leftHeaderBox = bounds(leftHeader);
      const searchBox = bounds('#search');
      const themeBox = bounds('#theme-toggle');
      const standardBox = bounds('#standard');
      const headerHeightOk = near(header.height, 36);
      const headerChildrenOk = [
        [leftHeader, leftHeaderBox],
        ['#search', searchBox],
        ['#theme-toggle', themeBox],
        ['#standard', standardBox],
      ].every(([selector, box]) => {
        const ok = box.top >= header.top - 0.75 && box.bottom <= header.bottom + 0.75 &&
          box.left >= header.left - 0.75 && box.right <= header.right + 0.75;
        if (!ok && !headerFailureDetail) {
          headerFailureDetail = { selector, box: rect(box), header: rect(header) };
        }
        return ok;
      });
      const headerOrderOk = leftHeaderBox.right <= searchBox.left + 0.75 &&
        searchBox.right <= themeBox.left + 0.75 &&
        themeBox.right <= standardBox.left + 0.75;
      const headerOk = headerHeightOk && headerChildrenOk && headerOrderOk;
      if (!headerOk && !headerFailureDetail) {
        headerFailureDetail = {
          headerHeightOk,
          headerOrderOk,
          header: rect(header),
          leftHeader: rect(leftHeaderBox),
          search: rect(searchBox),
          theme: rect(themeBox),
          standard: rect(standardBox),
        };
      }

      let colorsFailureDetail = null;
      const colors = nodes.every((node) => {
        const style = getComputedStyle(node);
        const inverted = node.hasAttribute('aria-current');
        const ok = style.transitionDuration === '0s' && style.animationName === 'none' &&
          style.color === (inverted ? bg : fg) &&
          style.backgroundColor === (inverted ? fg : bg);
        if (!ok && !colorsFailureDetail) {
          colorsFailureDetail = {
            tag: node.tagName,
            id: node.id || null,
            className: node.className || null,
            inverted,
            transitionDuration: style.transitionDuration,
            animationName: style.animationName,
            color: style.color,
            backgroundColor: style.backgroundColor,
          };
        }
        return ok;
      });

      let cardFailureDetail = null;
      const cards = [...document.querySelectorAll('.tile')].every((tile, index) => {
        const slot = tile.querySelector('.tile-cover');
        const frame = slot.getBoundingClientRect();
        const card = tile.getBoundingClientRect();
        const meta = tile.querySelector('.tile-meta');
        const metaBox = meta.getBoundingClientRect();
        const title = meta.querySelector('strong');
        const titleBox = title.getBoundingClientRect();
        const status = meta.querySelector('.tile-status');
        const statusBox = status ? status.getBoundingClientRect() : null;
        const tileStyle = getComputedStyle(tile);
        const style = getComputedStyle(title);
        const sub = {
          tileBorderTop: tileStyle.borderTopWidth === '0px',
          tilePaddingTop: tileStyle.paddingTop === '0px',
          frameWidth: near(frame.width, card.width),
          frameHeightPositive: frame.height > 0,
          metaTop: near(metaBox.top, frame.bottom + 2),
          metaHeight: near(metaBox.height, 16),
          metaBottom: near(metaBox.bottom, card.bottom),
          titleLeft: near(titleBox.left, card.left),
          titleNowrap: style.whiteSpace === 'nowrap',
          titleEllipsis: style.textOverflow === 'ellipsis',
          titleFontSize: style.fontSize === '13px',
          titleLineHeight: style.lineHeight === '16px',
          titleStatusAlign: statusBox
            ? (near(statusBox.right, card.right) && near(statusBox.left, titleBox.right + 4))
            : near(titleBox.right, card.right),
          ariaTitle: tile.title === tile.getAttribute('aria-label') && tile.title.startsWith(title.textContent),
          withinGrid: card.left >= gridBox.left - 0.75 && card.right <= gridBox.right + 0.75 &&
            card.top >= gridBox.top - 0.75 && card.bottom <= gridBox.bottom + 0.75,
        };
        const ok = Object.values(sub).every(Boolean);
        if (!ok && !cardFailureDetail) {
          cardFailureDetail = {
            index,
            failed: Object.entries(sub).filter(([, pass]) => !pass).map(([k]) => k),
            titleText: title.textContent,
            statusText: status ? status.textContent : null,
            frame: rect(frame),
            card: rect(card),
            grid: rect(gridBox),
            meta: rect(metaBox),
            title: {
              ...rect(titleBox),
              fontSize: style.fontSize,
              lineHeight: style.lineHeight,
              whiteSpace: style.whiteSpace,
              textOverflow: style.textOverflow,
            },
            status: statusBox ? rect(statusBox) : null,
          };
        }
        return ok;
      });

      const result = {
        noScroll,
        navigation,
        pagination,
        gridMargin,
        header: headerOk,
        colors,
        cards,
      };
      if (noScrollFailureDetail) result.noScrollFailureDetail = noScrollFailureDetail;
      if (navigationFailureDetail) result.navigationFailureDetail = navigationFailureDetail;
      if (paginationFailureDetail) result.paginationFailureDetail = paginationFailureDetail;
      if (gridMarginFailureDetail) result.gridMarginFailureDetail = gridMarginFailureDetail;
      if (headerFailureDetail) result.headerFailureDetail = headerFailureDetail;
      if (colorsFailureDetail) result.colorsFailureDetail = colorsFailureDetail;
      if (cardFailureDetail) result.cardFailureDetail = cardFailureDetail;
      return result;
    }""", {"night": night})
    assert all(checks[key] for key in (
        "noScroll", "navigation", "pagination", "gridMargin", "header", "colors", "cards",
    )), f"{page.url}: {checks}"


def assert_grid_size(page, cols, rows):
    expect(page.locator(".tile")).to_have_count(cols * rows)
    geometry = page.locator(".tile").evaluate_all("""(tiles, {cols, rows}) => {
      const near = (a, b, eps = 0.75) => Math.abs(a - b) <= eps;
      const grid = document.querySelector('#grid').getBoundingClientRect();
      const boxes = tiles.map((tile) => tile.getBoundingClientRect());
      const first = boxes[0];
      const lastInRow = boxes[cols - 1];
      const width = first.width, height = first.height - 18;
      const maxWidth = Math.floor((Math.floor(grid.right - grid.left) - (cols - 1) * 4) / cols);
      const maxHeight = Math.floor((Math.floor(grid.bottom - grid.top) + 4) / rows) - 22;
      const expectedWidth = Math.min(maxWidth, 2 + Math.floor((maxHeight - 2) * 7 / 10));
      const expectedHeight = Math.min(maxHeight, 2 + Math.round((expectedWidth - 2) * 10 / 7));
      return {
        width, height, expectedWidth, expectedHeight,
        centered: Math.abs(first.left - grid.left - (grid.right - lastInRow.right)) <= 1.75,
        sized: near(width, expectedWidth) && near(height, expectedHeight),
        aligned: boxes.every((box, index) => near(box.top, boxes[index - index % cols].top) &&
          near(box.left, boxes[index % cols].left) &&
          (index % cols === 0 || near(box.left - boxes[index - 1].right, 4)) &&
          (index < cols || near(box.top - boxes[index - cols].bottom, 4))),
      };
    }""", {"cols": cols, "rows": rows})
    assert geometry["centered"] and geometry["sized"] and geometry["aligned"], geometry
    return f"{geometry['width']}×{geometry['height']}"


def assert_missing_cover(page):
    frame = page.locator(".tile-cover.cover-empty").first
    expect(frame).to_be_visible()
    expect(frame).to_have_css("background-color", "rgb(255, 255, 255)")
    expect(frame).to_have_css("border-top", "1px dashed rgb(0, 0, 0)")
    expect(frame.locator("img")).to_be_hidden()


_webkit_tab_focus_skip_logged = False


def assert_focus_order(page, tile_count, browser_name="chromium"):
    global _webkit_tab_focus_skip_logged
    selectors = (
        "#recent", "#continuing", "#search-input", "#search button", "#theme-toggle", "#standard",
        *(f".tile:nth-child({i + 1})" for i in range(tile_count)),
        "#page-number", "#jump button", "#next",
        "#nav-home", "#nav-libraries", "#nav-collections", "#nav-readlists", "#nav-history",
    )

    def assert_focused(selector):
        focused = page.locator(selector)
        expect(focused).to_be_focused()
        if selector.startswith(".tile"):
            expect(focused).to_have_css("outline-offset", "-2px")
            expect(focused.locator(".tile-title")).to_have_css("text-decoration-line", "underline")

    if browser_name != "webkit":
        for selector in selectors:
            page.keyboard.press("Tab")
            assert_focused(selector)
        return

    tab_key = None
    first = selectors[0]
    for idx, candidate in enumerate(("Alt+Tab", "Tab")):
        if idx > 0:
            page.evaluate("""() => {
                const active = document.activeElement;
                if (active && active !== document.body && typeof active.blur === 'function') {
                    active.blur();
                }
                const hadTabIndex = document.body.hasAttribute('tabindex');
                const prevTabIndex = document.body.getAttribute('tabindex');
                document.body.tabIndex = -1;
                document.body.focus();
                document.body.blur();
                if (hadTabIndex) {
                    document.body.setAttribute('tabindex', prevTabIndex);
                } else {
                    document.body.removeAttribute('tabindex');
                }
            }""")
        page.keyboard.press(candidate)
        if page.evaluate("sel => document.activeElement === document.querySelector(sel)", first):
            tab_key = candidate
            break

    if tab_key is not None:
        assert_focused(first)
        for selector in selectors[1:]:
            page.keyboard.press(tab_key)
            assert_focused(selector)
        return

    if not _webkit_tab_focus_skip_logged:
        print(
            "SKIP (webkit Linux WPE disables sequential Tab focus on <a> links; "
            "verifying programmatic focus & :focus CSS ring on every control)"
        )
        _webkit_tab_focus_skip_logged = True

    for selector in selectors:
        focused = page.locator(selector)
        focused.focus()
        assert_focused(selector)


def pagination(page):
    def on_page(number):
        expect(page.locator("#grid")).to_have_attribute("aria-busy", "false")
        expect(page.get_by_role("spinbutton", name="页码")).to_have_value(str(number))
        assert_layout(page)

    page.goto("/eink")
    on_page(1)
    first_page = page.locator(".tile").all_text_contents()
    assert len(first_page) > 1
    page.get_by_role("button", name="下一页").click()
    on_page(2)
    assert set(first_page).isdisjoint(page.locator(".tile").all_text_contents())
    page.get_by_role("button", name="上一页").click()
    on_page(1)
    page.keyboard.press("PageDown")
    on_page(2)
    page.keyboard.press("PageUp")
    on_page(1)
    page.evaluate("window.__fk115EinkKey('next')")
    on_page(2)
    page.evaluate("window.__fk115EinkKey('prev')")
    on_page(1)
    page.get_by_role("spinbutton", name="页码").fill("2")
    page.get_by_role("button", name="跳转").click()
    on_page(2)
    page.goto("/eink")
    on_page(1)
    return len(first_page)


def book_launch(page, series, book):
    page.goto(f"/eink/series/{series}")
    expect(page.locator("#series-meta")).to_contain_text("26 卷")
    link = page.get_by_role("link", name=re.compile("Volume 01.*第 2 页"))
    link.click()
    modal = page.get_by_role("dialog")
    expect(modal).to_contain_text("网页阅读器未做电纸书适配，推荐安装官方 Android 客户端")
    open_reader = modal.get_by_role("link", name="继续打开网页阅读器")
    expect(open_reader).to_have_attribute("href", f"/reader/series/{series}/book/{book}?page=2")
    modal.get_by_role("button", name="取消").click()
    expect(modal).to_be_hidden()
    page.evaluate("window.MangaAlphaAndroid = {}")
    reader_url = re.compile(rf"/reader/series/{re.escape(series)}/book/{re.escape(book)}\?page=2$")
    page.route(reader_url, lambda route: route.fulfill(body="Reader launch intercepted"))
    with page.expect_request(reader_url):
        link.click()
    expect(page).to_have_url(reader_url)
    expect(modal).to_have_count(0)
    page.unroute(reader_url)


def account_devices(page, context, origin):
    page.goto("/account")
    expect(page.get_by_role("heading", name="已连接设备与客户端")).to_be_visible()
    page.get_by_role("button", name="将本设备设为电纸书模式").click()
    expect(page.get_by_role("button", name="将本设备设为标准版")).to_be_visible()
    current = json_request(context, origin, "GET", "/admin/api/me")["currentDevice"]

    json_request(context, origin, "POST", DEVICES + "/register", {"label": "Remote tablet"})
    context.add_cookies([{"name": "fk115_device_id", "value": current["deviceId"], "url": origin}])
    page.reload()
    row = page.locator("#acc-devices tr[data-account-connection]", has_text="Remote tablet")
    expect(row).to_be_visible()
    toggle = row.get_by_role("checkbox", name="电纸书模式")
    toggle.check()
    expect(toggle).to_be_checked()
    expect(row).to_contain_text("已开启")
    row.get_by_role("button", name="改名").click()
    row.get_by_role("textbox", name="设备或客户端名称").fill("Renamed tablet")
    row.get_by_role("button", name="保存").click()
    renamed = page.locator("#acc-devices tr[data-account-connection]", has_text="Renamed tablet")
    expect(renamed).to_be_visible()
    devices = json_request(context, origin, "GET", DEVICES)
    assert any(device["label"] == "Renamed tablet" and device["isEink"] and not device["current"] for device in devices)
    renamed.get_by_role("button", name="删除").click()
    page.get_by_role("dialog").get_by_role("button", name="删除").click()
    expect(renamed).to_have_count(0)
    page.goto("/")
    expect(page).to_have_url(re.compile(r"/eink$"))
    page.get_by_role("link", name="标准版").click()
    expect(page).to_have_url(re.compile(r"/\?standard=1$"))
    page.goto("/")
    expect(page).to_have_url(re.compile(r"/\?standard=1$"))
    page.evaluate("sessionStorage.clear()")
    page.goto("/?standard=1")
    expect(page.locator("#app")).to_be_visible()
    page.goto("/")
    expect(page).to_have_url(re.compile(r"/eink$"))


def library_controls(page, library):
    page.goto("/eink/libraries?page=2&sort=lastModifiedDate,desc&merge=0")
    assert_layout(page)
    expect(page.locator(".tile").first).to_have_attribute("href", re.compile(r"^/eink/series/"))
    page.get_by_role("combobox", name="作品排序").select_option("bgmRank,asc")
    expect(page).to_have_url(re.compile(r"/eink/libraries\?sort=bgmRank%2Casc&merge=0$"))
    page.get_by_role("checkbox", name="合并同名").check()
    expect(page).to_have_url(re.compile(r"/eink/libraries\?sort=bgmRank%2Casc&merge=1$"))
    expect(page.get_by_role("checkbox", name="合并同名")).to_be_checked()
    page.get_by_role("link", name="E-ink fixture library").click()
    expect(page).to_have_url(re.compile(rf"/eink/libraries/{re.escape(library)}\?sort=bgmRank%2Casc&merge=1$"))
    page.get_by_role("searchbox", name="快速搜索").fill("Fixture 00")
    page.get_by_role("button", name="搜索").click()
    expect(page).to_have_url(re.compile(r"search=Fixture\+00&sort=bgmRank%2Casc&merge=1$"))
    expect(page.locator(".tile")).to_have_count(1)
    assert_missing_cover(page)
    assert_layout(page)


def android_settings(context):
    page = context.new_page()
    try:
        page.add_init_script("window.MangaAlphaAndroid = { isApp: function () { return true; } };")
        page.set_viewport_size({"width": 360, "height": 800})
        page.route("**/__android/settings", lambda route: route.fulfill(body="Native settings intercepted"))
        page.goto("/eink")
        assert_layout(page)
        settings = page.get_by_role("link", name="模式设置")
        expect(settings).to_have_attribute("href", "/__android/settings")
        settings.click()
        expect(page).to_have_url(re.compile(r"/__android/settings$"))
    finally:
        page.close()


def cover_geometry(page):
    covers = re.compile(r"/api/v1/series/[^/]+/thumbnail\?")
    sizes = [(116, 400), (496, 200), (120, 120), (18, 27)]
    pngs = [png_page(index, width, height) for index, (width, height) in enumerate(sizes, 1)]
    index = 0

    def cover(route):
        nonlocal index
        png = pngs[index % len(pngs)]
        index += 1
        route.fulfill(content_type="image/png", body=png)

    page.route(covers, cover)
    try:
        page.set_viewport_size({"width": 580, "height": 270})
        page.goto("/eink/libraries")
        expect(page.get_by_role("combobox", name="书库切换")).to_be_visible()
        assert_layout(page)
        assert_grid_size(page, 6, 1)
        page.wait_for_function("""() => {
          const imgs = [...document.querySelectorAll('.tile-cover img')];
          return imgs.length >= 2 && imgs.every((img) => !img.hidden);
        }""")
        geometry = page.locator(".tile-cover img").evaluate_all("""(imgs) => imgs.map((img) => {
          const near = (a, b, eps = 0.75) => Math.abs(a - b) <= eps;
          const frame = img.parentElement.getBoundingClientRect();
          const bounds = img.getBoundingClientRect();
          const style = getComputedStyle(img);
          const borders = ['Top', 'Right', 'Bottom', 'Left'].map((side) => parseFloat(style['border' + side + 'Width']));
          const contentWidth = bounds.width - borders[1] - borders[3];
          const contentHeight = bounds.height - borders[0] - borders[2];
          const aspect = img.naturalWidth / img.naturalHeight;
          const slot = getComputedStyle(img.parentElement);
          return {
            intrinsic: [img.naturalWidth, img.naturalHeight],
            rendered: [contentWidth, contentHeight],
            thinBorder: borders.every((width) => near(width, 1, 0.05)) && style.borderTopColor === 'rgb(0, 0, 0)' &&
              style.borderTopStyle === 'solid' && style.boxSizing === 'border-box' &&
              slot.borderTopWidth === '0px' && !img.parentElement.classList.contains('cover-empty'),
            contained: contentWidth > 0 && contentHeight > 0 &&
              bounds.width <= frame.width + 0.75 && bounds.height <= frame.height + 0.75 &&
              (near(bounds.width, frame.width) || near(bounds.height, frame.height)),
            proportional: Math.abs(contentWidth - contentHeight * aspect) <= 0.75 * Math.max(1, aspect),
            centered: near(bounds.x + bounds.width / 2, frame.x + frame.width / 2) &&
              near(bounds.y + bounds.height / 2, frame.y + frame.height / 2),
          };
        })""")
        assert {tuple(item["intrinsic"]) for item in geometry} == set(sizes), geometry
        assert all(item["thinBorder"] and item["contained"] and item["proportional"] and item["centered"]
                   for item in geometry), geometry
        rendered = [item["rendered"] for item in geometry if item["intrinsic"] == [18, 27]][0]
        assert rendered[0] > 18 and rendered[1] > 27, geometry
        print(f"PASS centered, uncropped portrait, landscape and square covers, thin borders, 18×27 upscaled to "
              f"{rendered[0]:.1f}×{rendered[1]:.1f}px")
    finally:
        page.unroute(covers)


def theme_toggle(page):
    """Verify pure B&W day/night theme toggle, persistence across reload, and image filter decoupling."""
    page.goto("/eink")
    assert_layout(page, night=False)
    toggle = page.locator("#theme-toggle")
    expect(toggle).to_have_text("夜间")
    expect(toggle).to_have_attribute("aria-pressed", "false")

    toggle.click()
    expect(toggle).to_have_text("日间")
    expect(toggle).to_have_attribute("aria-pressed", "true")
    expect(page.locator("html")).to_have_attribute("data-eink-theme", "night")
    assert page.evaluate("document.documentElement.classList.contains('eink-night')")
    assert page.evaluate("localStorage.getItem('fk115_eink_theme')") == "night"
    assert_layout(page, night=True)

    # Reload must apply night theme immediately from localStorage with zero animation/flash.
    page.reload()
    expect(page.locator("html")).to_have_attribute("data-eink-theme", "night")
    expect(page.locator("#theme-toggle")).to_have_text("日间")
    assert_layout(page, night=True)
    assert page.evaluate("""() => {
      const imgs = [...document.querySelectorAll('.tile-cover img')];
      return imgs.every((img) => getComputedStyle(img).filter === 'none');
    }"""), "e-ink UI night mode must not invert comic cover images"

    # Toggle back to day mode and confirm persistence.
    page.locator("#theme-toggle").click()
    expect(page.locator("#theme-toggle")).to_have_text("夜间")
    expect(page.locator("#theme-toggle")).to_have_attribute("aria-pressed", "false")
    assert page.evaluate("localStorage.getItem('fk115_eink_theme')") == "day"
    assert_layout(page, night=False)
    page.reload()
    assert_layout(page, night=False)
    print("PASS e-ink pure B&W day/night toggle, localStorage persistence, and cover image decoupling")


def delayed_stylesheet_layout(browser, origin, storage_state):
    """WP1.1 regression: delay eink.css by 250ms and verify zero white-screen layout deadlock."""
    delayed_context = browser.new_context(
        base_url=origin,
        storage_state=storage_state,
        viewport={"width": 768, "height": 1024},
    )
    page = delayed_context.new_page()
    errors = []
    page.on("pageerror", lambda error: errors.append(str(error)))
    css_pattern = "**/eink.css*"
    delayed_hits = 0

    def delay_stylesheet(route):
        nonlocal delayed_hits
        delayed_hits += 1
        time.sleep(0.25)
        route.continue_()

    page.route(css_pattern, delay_stylesheet)
    try:
        page.goto("/eink")
        expect(page.locator("#grid")).to_have_attribute("aria-busy", "false")
        expect(page.locator(".tile").first).to_be_visible()
        assert_grid_size(page, 5, 4)
        assert_layout(page)
        assert delayed_hits >= 1, "expected delayed eink.css route to intercept stylesheet"
        assert not errors, errors
        print("PASS delayed eink.css (250ms) settles with aria-busy=false and visible tiles")
    finally:
        page.unroute(css_pattern, delay_stylesheet)
        delayed_context.close()


def run(browser, origin, root, browser_name="chromium"):
    password = secrets.token_urlsafe(24)
    context = browser.new_context(base_url=origin, viewport={"width": 1200, "height": 800})
    library, series, other_series, book, collection, readlist = prepare_library(context, origin, root / "comics", password)
    page = context.new_page()
    errors = []
    page.on("pageerror", lambda error: errors.append(str(error)))

    desktop_capacity = pagination(page)
    assert_grid_size(page, 8, 3)
    page.set_viewport_size({"width": 768, "height": 1024})
    assert_grid_size(page, 5, 4)
    assert_layout(page)
    portrait_capacity = pagination(page)
    assert desktop_capacity != portrait_capacity
    versions = re.compile(rf"/admin/api/bookshelf/versions/{re.escape(series)}$")
    page.route(versions, lambda route: route.fulfill(json={"versions": [
        {"id": series, "library": "Fixture edition A", "booksCount": 26},
        {"id": other_series, "library": "Fixture edition B", "booksCount": 1},
    ]}))
    viewports = ((360, 800, 3, 4), (390, 844, 3, 4), (412, 915, 3, 4), (600, 800, 4, 3),
                 (768, 1024, 5, 4), (1200, 800, 8, 3), (580, 270, 6, 1))
    try:
        for width, height, cols, rows in viewports:
            page.set_viewport_size({"width": width, "height": height})
            page.goto("/eink")
            assert_layout(page)
            home_slot = assert_grid_size(page, cols, rows)
            expect(page.locator('nav a[aria-current="page"]')).to_have_text("首页")
            expect(page.locator(".tile-status").first).to_have_text(re.compile(r"^\d+卷$"))
            assert_focus_order(page, cols * rows, browser_name=browser_name)
            assert_layout(page)

            page.goto("/eink/libraries")
            assert_layout(page)
            library_slot = assert_grid_size(page, cols, rows)
            page.goto(f"/eink/series/{series}")
            expect(page.locator("#versions")).to_be_visible()
            expect(page.locator("#series-meta")).to_be_visible()
            assert_layout(page)
            series_slot = assert_grid_size(page, cols, rows)
            print(f"PASS {width}×{height} {cols}×{rows}, cover slots (home/library/series) "
                  f"{home_slot}/{library_slot}/{series_slot}px")
    finally:
        page.unroute(versions)
    page.set_viewport_size({"width": 768, "height": 1024})
    for route in (
        "/eink?view=continue", "/eink/libraries", f"/eink/libraries/{library}?search=Fixture%2000",
        "/eink/collections", f"/eink/collections/{collection}", "/eink/readlists",
        f"/eink/readlists/{readlist}", "/eink/history", f"/eink/series/{series}",
    ):
        with page.expect_response(lambda response: "/thumbnail?" in response.url and response.status == 404) as missing:
            page.goto(route)
        assert "placeholder=0" in missing.value.url
        assert missing.value.header_value("x-fk115-cover-status") == "missing"
        assert_layout(page)
        assert_missing_cover(page)
    library_controls(page, library)
    assert json_request(context, origin, "GET", f"/api/v1/books/{book}")["media"]["pagesCount"] == 0
    cover_geometry(page)
    theme_toggle(page)
    book_launch(page, series, book)

    page.set_viewport_size({"width": 360, "height": 800})
    account_devices(page, context, origin)
    assert_layout(page)
    page.goto("/eink/libraries")
    expect(page.get_by_role("combobox", name="书库切换")).to_be_visible()
    assert_layout(page)
    android_settings(context)
    delayed_stylesheet_layout(browser, origin, context.storage_state())
    assert not errors, errors
    print(f"PASS e-ink desktop ({desktop_capacity} items), portrait ({portrait_capacity} items), resize, navigation, pager, and both book launch paths")
    print("PASS 4px horizontal/vertical gaps, 36px top bar, 44px/36px bottom bar, zero scrolling and keyboard focus order")
    print("PASS library controls, 1px white dashed placeholders, and cold archive pagesCount remains zero")
    print("PASS device registration, label editing, remote toggle, deletion, standard-mode override, and native settings link")
    context.close()

    with browser.new_context(base_url=origin) as guest:
        page = guest.new_page()
        page.goto("/eink/history")
        expect(page).to_have_url(re.compile(r"/login\?redirect="))
        page.get_by_label("用户名").fill("eink-reader")
        page.get_by_label("密码").fill(password)
        page.get_by_role("button", name="登录").click()
        expect(page).to_have_url(re.compile(r"/eink/history$"))
        assert_layout(page)
    print("PASS unauthenticated e-ink redirect and legacy login")


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("server", type=Path)
    args = parser.parse_args()
    with tempfile.TemporaryDirectory(prefix="eink-e2e-") as directory, sync_playwright() as playwright:
        root = Path(directory)
        with temporary_server(args.server.resolve(), root) as origin:
            browser_name, browser = launch_e2e_browser(playwright)
            try:
                run(browser, origin, root, browser_name=browser_name)
            finally:
                browser.close()


if __name__ == "__main__":
    main()
