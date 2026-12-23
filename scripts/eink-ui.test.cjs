const assert = require('node:assert/strict');
const { readFileSync } = require('node:fs');
const test = require('node:test');
const vm = require('node:vm');
const { readAppJSSource } = require('./ui-bundle.cjs');

const staticRoot = 'internal/httpserver/static';
const app = readAppJSSource();
const eink = readFileSync(staticRoot + '/eink/eink.js', 'utf8');
const css = readFileSync(staticRoot + '/eink/eink.css', 'utf8');
const html = readFileSync(staticRoot + '/eink/eink.html', 'utf8');

test('e-ink uses legacy syntax, XHR, and black-and-white styling', () => {
  assert.doesNotThrow(() => new vm.Script(eink));
  assert.doesNotMatch(eink, /=>|\?\.|\?\?|\*\*|\.\.\.|\x60|\b(?:const|let|class|async|await|import|export|yield)\s/);
  assert.match(eink, /new XMLHttpRequest\(\)/);
  assert.match(eink, /window\.__fk115EinkKey = function/);
  assert.doesNotMatch(eink, /\b(?:fetch|URLSearchParams)\s*\(/);
  assert.doesNotMatch(css, /\b(?:transition|animation|box-shadow|backdrop-filter|opacity|gap)\s*:|position\s*:\s*(?:fixed|sticky)/);
  const colors = [...css.matchAll(/#[0-9a-f]{6}\b/gi)].map(([color]) => color);
  assert.deepEqual([...new Set(colors)].sort(), ['#000000', '#FFFFFF']);
  assert.match(css, /html, body\s*{[^}]*overflow:\s*hidden/);
  assert.match(css, /#grid\s*{[^}]*margin: 0 4px;[^}]*overflow: hidden;[^}]*display: -webkit-flex;/);
  assert.match(css, /#view-bar\s*{[^}]*height: 36px;/);
  assert.match(css, /#pager\s*{[^}]*padding: 1px 0;/);
  assert.match(css, /\.tile\s*{[^}]*border: 0;[^}]*padding: 0;/);
  assert.match(css, /\.tile:focus\s*{[^}]*outline-offset:/);
  assert.match(css, /\.tile:focus \.tile-title\s*{[^}]*text-decoration: underline;/);
  assert.match(css, /\.tile-cover img\s*{[^}]*box-sizing: border-box;[^}]*border: 1px solid #000000;/);
  assert.match(css, /\.tile-cover\s*{[^}]*align-items: center;[^}]*justify-content: center;/);
  assert.doesNotMatch(css, /\.tile-cover\s*{[^}]*border\s*:/);
  assert.match(css, /\.tile-cover\.cover-empty\s*{[^}]*background: #FFFFFF;[^}]*border: 1px dashed #000000;/);
  assert.match(css, /\.tile-meta\s*{[^}]*justify-content: space-between;[^}]*height: 16px;[^}]*margin-top: 2px;/);
  assert.match(css, /\.tile-title, \.tile-status, \.truncate\s*{[^}]*overflow: hidden;[^}]*text-overflow: ellipsis;[^}]*white-space: nowrap;/);
  assert.match(css, /\.tile-title\s*{[^}]*min-width: 0; font-size: 13px; line-height: 16px; text-align: left;/);
  assert.match(css, /\.tile-status\s*{[^}]*margin-left: 4px; font-size: 12px; line-height: 16px;/);
  assert.doesNotMatch(css, /grayscale\(|object-fit|-webkit-line-clamp/);
});

function shell(url, {
  width = 1192,
  height = 681,
  viewportHeight = height + 119,
  bridge,
  agent = '',
  savedMerge = '0',
  savedTheme = null,
  coverVer = '1700000000000',
  readyState,
  computedStyle,
  withResizeObserver = false,
} = {}) {
  class Element {
    constructor(tagName = 'div') {
      this.tagName = tagName.toUpperCase();
      this.childNodes = [];
      this.style = {};
      this.attributes = {};
      this.options = this.childNodes;
      this.clientWidth = width;
      this.clientHeight = height;
      this.scrollWidth = 0;
    }
    set textContent(text) { this.text = text; this.childNodes.length = 0; }
    get textContent() { return this.text; }
    getBoundingClientRect() { return { left: 0, right: this.clientWidth, top: 0, bottom: this.clientHeight }; }
    appendChild(child) {
      if (child.tagName === 'FRAGMENT') this.childNodes.push(...child.childNodes);
      else this.childNodes.push(child);
    }
    insertBefore(child, before) { this.childNodes.splice(this.childNodes.indexOf(before), 0, child); }
    getAttribute(name) { return this.attributes[name]; }
    setAttribute(name, value) { this.attributes[name] = value; }
    removeAttribute(name) { delete this.attributes[name]; }
    set value(value) {
      this.inputValue = this.tagName === 'SELECT' && !this.options.some((option) => option.value === value) ? '' : value;
    }
    get value() { return this.inputValue; }
  }
  const elements = {};
  for (const [, tag, id] of html.matchAll(/<(\w+)[^<>]*?\bid="([^"]+)"/g)) elements[id] = new Element(tag);
  for (const [, value] of html.matchAll(/<option value="([^"]+)"/g)) {
    const option = new Element('option');
    option.value = value;
    elements.sort.appendChild(option);
  }
  elements.standard.href = html.match(/<a href="([^"]+)" id="standard"/)[1];
  elements.modal.hidden = true;
  const body = new Element('body');
  body.setAttribute('data-user', 'reader/1');
  const requests = [];
  const timers = new Map();
  const stored = [];
  const localMap = new Map([['fk115_merge_bangumi', savedMerge]]);
  if (savedTheme !== null && savedTheme !== undefined) {
    localMap.set('fk115_eink_theme', String(savedTheme));
  }
  if (coverVer !== null && coverVer !== undefined) {
    localMap.set('fk115_cover_ver_reader/1', String(coverVer));
  }
  const events = {};
  const history = [];
  let nextTimer = 0;
  let locationURL = new URL(url, 'http://example.test');
  const location = {
    get pathname() { return locationURL.pathname; },
    get search() { return locationURL.search; },
    get searchParams() { return locationURL.searchParams; },
    set href(value) { locationURL = new URL(value, locationURL); },
  };
  const resizeObserverState = { observed: [], callbacks: [], observeCount: 0, disconnectCount: 0 };
  const window = {
    location, MangaAlphaAndroid: bridge, innerWidth: width + 8, innerHeight: viewportHeight,
    localStorage: {
      getItem: (key) => (localMap.has(key) ? localMap.get(key) : null),
      setItem: (key, val) => {
        localMap.set(key, String(val));
        stored.push([key, val]);
      },
    },
    setTimeout(callback, delay) { timers.set(++nextTimer, { callback, delay }); return nextTimer; },
    clearTimeout(id) { timers.delete(id); },
    addEventListener(name, callback) { events[name] = callback; },
    history: { replaceState: (state, title, url) => history.push(new URL(url, locationURL)) },
  };
  if (computedStyle !== undefined) {
    window.getComputedStyle = typeof computedStyle === 'function' ? computedStyle : () => computedStyle;
  }
  if (withResizeObserver) {
    window.ResizeObserver = class {
      constructor(cb) {
        this.cb = cb;
        resizeObserverState.callbacks.push(cb);
      }
      observe(target) {
        resizeObserverState.observeCount += 1;
        resizeObserverState.observed.push(target);
      }
      disconnect() {
        resizeObserverState.disconnectCount += 1;
        resizeObserverState.observed.length = 0;
      }
    };
  }
  const documentElement = new Element('html');
  const document = {
    documentElement,
    body, getElementById: (id) => elements[id],
    createElement: (tag) => new Element(tag),
    createDocumentFragment: () => new Element('fragment'), addEventListener() {},
  };
  if (readyState !== undefined) {
    document.readyState = readyState;
  }
  vm.runInNewContext(eink, {
    window, navigator: { userAgent: agent },
    document,
    sessionStorage: { setItem: (...args) => stored.push(args) },
    XMLHttpRequest: class {
      open(method, url) { this.method = method; this.rawUrl = url; this.url = new URL(url, locationURL); this.responseHeaders = {}; }
      setRequestHeader() {}
      getResponseHeader(name) { return this.responseHeaders[String(name).toLowerCase()] ?? null; }
      send() { requests.push(this); }
      abort() { this.aborted = true; }
      respond(data, status = 200, headers = {}) {
        this.status = status;
        this.responseHeaders = Object.fromEntries(
          Object.entries(headers).map(([k, v]) => [k.toLowerCase(), String(v)]),
        );
        this.responseText = data === undefined ? '' : JSON.stringify(data);
        if (this.onload) this.onload();
      }
    },
  });
  function settleHeaders({ libraries = [{ id: 'local', name: '本地' }], seriesDetail = series, versions = { versions: [] } } = {}) {
    for (const req of requests.slice()) {
      if (req.status !== undefined) continue;
      if (req.url.pathname === '/api/v1/libraries') req.respond(libraries);
      else if (/^\/api\/v1\/series\/[^/]+$/.test(req.url.pathname)) req.respond(seriesDetail);
      else if (req.url.pathname.startsWith('/admin/api/bookshelf/versions/')) req.respond(versions);
    }
  }
  return {
    elements, requests, timers, stored, localMap, events, history, window, document, resizeObserverState, settleHeaders,
    triggerResizeObserver() {
      if (!resizeObserverState.observed.length) return;
      for (const cb of resizeObserverState.callbacks) cb();
    },
    get list() { return requests.at(-1); },
    get card() { return elements.grid.childNodes[0]; },
    tick(delay) {
      const entry = [...timers].find(([, timer]) => timer.delay === delay);
      assert.ok(entry, 'scheduled delay ' + delay);
      timers.delete(entry[0]);
      entry[1].callback();
    },
  };
}

const series = { id: 's/1', name: '首卷作品', booksCount: 3 };
const book = { id: 'b1', name: '第一卷', seriesTitle: series.name, media: { pagesCount: 0 } };

test('primary navigation follows the pager and preserves the five destinations', () => {
  assert.match(html, /<header id="header">[\s\S]*id="recent"[\s\S]*id="continuing"[\s\S]*id="search"[\s\S]*id="standard"[\s\S]*<\/header>\s*<main id="grid"[\s\S]*<footer id="pager"[\s\S]*<\/footer>\s*<nav aria-label="主导航">/);
  const nav = html.match(/<nav aria-label="主导航">([\s\S]*?)<\/nav>/)[1];
  const links = [...nav.matchAll(/<a href="([^"]+)" id="([^"]+)">([^<]+)<\/a>/g)];
  assert.deepEqual(links.map((link) => link.slice(1)), [
    ['/eink', 'nav-home', '首页'],
    ['/eink/libraries', 'nav-libraries', '书库'],
    ['/eink/collections', 'nav-collections', '收藏'],
    ['/eink/readlists', 'nav-readlists', '列表'],
    ['/eink/history', 'nav-history', '历史'],
  ]);
  for (const [, path, id] of links) {
    assert.equal(shell(path).elements[id].getAttribute('aria-current'), 'page');
  }
  assert.equal(shell('/eink').elements.recent.getAttribute('aria-current'), 'true');
  assert.equal(shell('/eink?view=continue').elements.continuing.getAttribute('aria-current'), 'true');
});

function thumbnail(view, item, resource, deferred, expectedVer = '1700000000000') {
  view.list.respond({ totalElements: 90, content: [item] });
  const frame = view.card.childNodes[0];
  assert.equal(frame.className, 'tile-cover cover-empty');
  const image = frame.childNodes[0];
  assert.equal(image.tagName, 'IMG');
  assert.equal(image.alt, '');
  assert.equal(image.hidden, true);
  const base = '/api/v1/' + resource + '/' + encodeURIComponent(item.id) + '/thumbnail';
  const scope = 'placeholder=0&u=reader%2F1&v=' + expectedVer;
  assert.equal(image.src, base + (deferred ? '?defer=1&' + scope : '?' + scope));
  return { image, base, frame, scope };
}

test('only the official app gets the native settings link with default navigation', () => {
  for (const options of [{ bridge: { isApp: () => true } }, { agent: 'Mozilla/5.0 FK115Android/3.7' }]) {
    const view = shell('/eink', options);
    assert.equal(view.elements.standard.href, '/__android/settings');
    assert.equal(view.elements.standard.textContent, '模式设置');
    assert.equal(view.elements.standard.onclick, undefined);
    assert.deepEqual(view.stored, []);
  }
  const view = shell('/eink', { bridge: { isApp: () => false } });
  assert.equal(view.elements.standard.href, '/?standard=1');
  view.elements.standard.onclick({ preventDefault: () => assert.fail('expected native navigation') });
  assert.deepEqual(view.stored, [['fk115_standard:reader/1', '1']]);
});

test('all listing surfaces render thumbnails with the matching resource and cache scope', () => {
  for (const [path, item, resource, deferred] of [
    ['/eink', series, 'series', true],
    ['/eink?view=continue', book, 'books', true],
    ['/eink/libraries', series, 'series', true],
    ['/eink/libraries/local', series, 'series', true],
    ['/eink/collections', { id: 'c1' }, 'collections', false],
    ['/eink/collections/c1', series, 'series', true],
    ['/eink/readlists', { id: 'r1' }, 'readlists', false],
    ['/eink/readlists/r1', book, 'books', true],
    ['/eink/history', book, 'books', true],
    ['/eink/series/s1', book, 'books', true],
  ]) {
    const view = shell(path);
    view.settleHeaders();
    const { image, frame } = thumbnail(view, item, resource, deferred);
    image.naturalWidth = 120;
    image.naturalHeight = 200;
    image.onload();
    assert.equal(image.hidden, false);
    assert.equal(frame.className, 'tile-cover');
    assert.equal(view.timers.size, 0);
  }
});

test('e-ink initializes and persists fk115_cover_ver_<uid> when missing and reuses saved version', () => {
  const cold = shell('/eink', { coverVer: null });
  cold.list.respond({ totalElements: 1, content: [series] });
  const savedVer = cold.localMap.get('fk115_cover_ver_reader/1');
  assert.match(String(savedVer || ''), /^\d+$/);
  const coldImg = cold.card.childNodes[0].childNodes[0];
  assert.equal(coldImg.src, '/api/v1/series/s%2F1/thumbnail?defer=1&placeholder=0&u=reader%2F1&v=' + savedVer);
  assert.deepEqual(cold.stored, [['fk115_cover_ver_reader/1', savedVer]]);
});

test('cold covers probe clean deferred URL via XHR through six 503 retries without _r= and fall back once', () => {
  const view = shell('/eink');
  const { image, base, frame, scope } = thumbnail(view, series, 'series', true);
  const cleanDeferred = base + '?defer=1&' + scope;
  const delays = [1500, 2500, 3500, 4500, 5000, 5000];
  image.onerror();
  for (const delay of delays) {
    assert.equal(image.hidden, true);
    const beforeReqs = view.requests.length;
    view.tick(delay);
    assert.equal(view.requests.length, beforeReqs + 1);
    const probe = view.requests.at(-1);
    assert.equal(probe.rawUrl, cleanDeferred);
    assert.equal(probe.rawUrl.includes('_r='), false);
    assert.equal(image.src, cleanDeferred);
    probe.respond(undefined, 503);
  }
  assert.equal(image.src, base + '?' + scope);
  image.onerror();
  assert.equal(image.onerror, null);
  assert.equal(image.hidden, true);
  assert.equal(frame.className, 'tile-cover cover-empty');
  assert.equal(view.timers.size, 0);
});

test('cold cover XHR probe enforces 4-way concurrency, honors Retry-After, warms cleanly on 200, and aborts on navigation', () => {
  const view = shell('/eink');
  const items = Array.from({ length: 6 }, (_, i) => ({ id: 's-' + i, name: '作品 ' + i, booksCount: 1 }));
  view.list.respond({ totalElements: 6, content: items });
  const imgs = view.elements.grid.childNodes.map((card) => card.childNodes[0].childNodes[0]);
  for (const img of imgs) img.onerror();
  assert.equal(view.timers.size, 6);

  const reqsBefore = view.requests.length;
  for (let i = 0; i < 6; i++) view.tick(1500);
  const probes = view.requests.slice(reqsBefore);
  assert.equal(probes.length, 4, 'e-ink cover warmer must cap concurrent XHR probes at 4');
  for (const probe of probes) {
    assert.equal(probe.rawUrl.includes('_r='), false);
  }

  // First probe gets 503 with Retry-After: 6 -> frees slot for 5th cover and schedules 6000ms backoff
  probes[0].respond(undefined, 503, { 'Retry-After': '6' });
  assert.equal(view.requests.length, reqsBefore + 5, '5th queued cover must start once a slot frees');
  assert.ok([...view.timers.values()].some((t) => t.delay === 6000), 'Retry-After: 6 must schedule 6000ms delay');

  // Second probe gets 200 -> reassigns exact clean deferredURL to image.src and frees slot for 6th cover
  const secondClean = imgs[1].src;
  probes[1].respond(undefined, 200);
  assert.equal(imgs[1].src, secondClean);
  assert.equal(imgs[1].src.includes('_r='), false);
  assert.equal(view.requests.length, reqsBefore + 6, '6th queued cover must start once second slot frees');

  // Leaving via pagehide aborts all remaining in-flight cover XHR probes and clears timers
  view.events.pagehide();
  assert.equal(view.timers.size, 0);
  assert.equal(probes[2].aborted, true);
  assert.equal(probes[3].aborted, true);
  assert.equal(view.requests[reqsBefore + 4].aborted, true);
  assert.equal(view.requests[reqsBefore + 5].aborted, true);
});

test('resize at the same capacity cancels the retry and settles the cover in place', () => {
  const view = shell('/eink');
  const { image, base, scope } = thumbnail(view, series, 'series', true);
  image.onerror();
  const originalCard = view.card;
  view.elements.grid.clientWidth -= 8;
  view.events.resize();
  view.tick(80);
  assert.equal(view.timers.size, 0);
  assert.equal(view.card, originalCard);
  assert.equal(image.src, base + '?' + scope);
});

test('changing pages, resizing to a new capacity, and leaving cancel scheduled covers', () => {
  for (const move of [
    (view) => view.elements.next.onclick(),
    (view) => {
      view.elements.grid.clientHeight = 320;
      view.events.resize();
      view.tick(80);
    },
    (view) => view.events.pagehide(),
  ]) {
    const view = shell('/eink');
    const { image } = thumbnail(view, series, 'series', true);
    image.onerror();
    assert.equal(view.timers.size, 1);
    move(view);
    assert.equal(view.timers.size, 0);
    assert.equal(image.onerror, null);
  }
});

test('library controls drive the series API and wait for library switcher before first grid load', () => {
  const view = shell('/eink/libraries?page=3&sort=bgmRank,asc&merge=0&search=Fixture', { savedMerge: '1' });
  const { elements, window } = view;
  assert.equal(view.requests.length, 1, 'libraries page must not fire premature list load before header switcher resolves');
  assert.equal(view.requests[0].url.pathname, '/api/v1/libraries');
  view.requests[0].respond([{ id: 'local', name: '本地' }]);
  assert.equal(view.requests.length, 2, 'single list load fires once library switcher is mounted');
  assert.equal(view.list.url.pathname, '/admin/api/bookshelf/series');
  assert.deepEqual(Object.fromEntries(view.list.url.searchParams), { sort: 'bgmRank,asc', page: '2', size: '24', search: 'Fixture' });
  assert.equal(elements['search-sort'].value, 'bgmRank,asc');
  assert.equal(elements['search-merge'].value, '0');
  assert.equal(elements.search.action, '/eink/libraries');
  assert.equal(elements['search-input'].value, 'Fixture');
  assert.equal(elements.merge.checked, false);
  assert.equal(elements['library-links'].hidden, false);
  assert.equal(elements['library-select'].hidden, true);
  const [all, local] = elements['library-links'].childNodes;
  assert.equal(all.textContent, '全部书库');
  assert.equal(all.getAttribute('aria-current'), 'page');
  assert.equal(local.href, '/eink/libraries/local?sort=bgmRank%2Casc&merge=0&search=Fixture');
  thumbnail(view, series, 'series', true);
  elements.next.onclick();
  assert.deepEqual(Object.fromEntries(view.history[0].searchParams), { search: 'Fixture', sort: 'bgmRank,asc', merge: '0', page: '4' });
  elements.sort.value = 'metadata.titleSort,asc';
  elements.sort.onchange();
  assert.deepEqual(Object.fromEntries(window.location.searchParams), { sort: 'metadata.titleSort,asc', merge: '0', search: 'Fixture' });
  elements.merge.checked = true;
  elements.merge.onchange();
  assert.deepEqual(view.stored, [['fk115_merge_bangumi', '1']]);
  assert.deepEqual(Object.fromEntries(window.location.searchParams), { sort: 'bgmRank,asc', merge: '1', search: 'Fixture' });

  const scoped = shell('/eink/libraries/local?page=2', { width: 352, height: 647, viewportHeight: 800, savedMerge: '1' });
  assert.equal(scoped.requests.length, 1);
  scoped.requests[0].respond([{ id: 'local', name: '本地' }]);
  assert.deepEqual(Object.fromEntries(scoped.list.url.searchParams), { sort: 'lastModifiedDate,desc', library_id: 'local', merge_bangumi: '1', page: '1', size: '12' });
  assert.equal(scoped.elements['view-title'].textContent, '本地');
  assert.equal(scoped.elements['library-links'].hidden, true);
  assert.equal(scoped.elements['library-select'].hidden, false);
  scoped.elements['library-select'].value = scoped.elements['library-select'].options[0].value;
  scoped.elements['library-select'].onchange();
  assert.equal(scoped.window.location.pathname, '/eink/libraries');
  assert.equal(scoped.window.location.searchParams.has('page'), false);

  const many = shell('/eink/libraries');
  many.requests[0].respond(Array.from({ length: 7 }, (_, id) => ({ id, name: '书库 ' + id })));
  assert.equal(many.elements['library-links'].hidden, true);
  assert.equal(many.elements['library-select'].options.length, 8);
});

test('series page settles detail and versions in parallel before executing a single grid load without flash reloads', () => {
  const view = shell('/eink/series/s1?sort=bgmRank,asc&merge=1', { height: 650, viewportHeight: 800 });
  assert.deepEqual(
    view.requests.map((req) => req.url.pathname),
    ['/api/v1/series/s1', '/admin/api/bookshelf/versions/s1'],
    'series detail and versions must fire in parallel before any books list load',
  );
  // Simulate header expanding as #series-meta unhides -> grid shrinks, still no premature load
  view.elements.grid.clientHeight = 620;
  view.requests[0].respond({ id: 's1', name: '作品 A', booksCount: 3, booksReadCount: 1 });
  assert.equal(view.elements['series-meta'].hidden, false);
  assert.equal(view.requests.length, 2, 'must wait for versions before loading grid');

  // Simulate #versions unhiding -> grid shrinks again; only now should a single books load fire
  view.elements.grid.clientHeight = 580;
  view.requests[1].respond({ versions: [
    { id: 's1', library: '本地', booksCount: 3 },
    { id: 's2', library: 'WebDAV', booksCount: 2 },
  ] });
  assert.equal(view.elements.versions.hidden, false);
  assert.equal(view.requests.length, 3, 'exactly one books load fires after header height settles');
  assert.equal(view.list.url.pathname, '/api/v1/series/s1/books');
  assert.equal(view.requests.filter((r) => r.aborted).length, 0, 'zero aborted flash reloads');
  const [current, other] = view.elements['version-links'].childNodes;
  assert.equal(current.getAttribute('aria-current'), 'page');
  assert.equal(other.href, '/eink/series/s2?sort=bgmRank%2Casc&merge=1');
  assert.equal(view.elements['search-merge'].value, '1');
});

test('integer cover slots fit each measured grid with exact gaps and centered rows', () => {
  for (const [viewportWidth, viewportHeight, cols, rows] of [
    [360, 800, 3, 4], [390, 844, 3, 4], [412, 915, 3, 4], [600, 800, 4, 3],
    [768, 1024, 5, 4], [1200, 800, 8, 3], [580, 270, 6, 1],
  ]) {
    const chrome = viewportHeight <= 370 ? 105 : 119;
    const width = viewportWidth - 8;
    for (const [path, extra] of [['/eink', 0], ['/eink/libraries', 34], ['/eink/series/s1', 52]]) {
      const height = viewportHeight - chrome - extra;
      const view = shell(path, { width, height, viewportHeight });
      view.settleHeaders();
      const size = cols * rows;
      assert.equal(Number(view.list.url.searchParams.get('size')), size, `${path} ${width}x${height}`);
      view.list.respond({ totalElements: size, content: Array(size).fill(path.startsWith('/eink/series') ? book : series) });
      const maxHeight = Math.floor((height + 4) / rows) - 22;
      const frameWidth = Math.min(Math.floor((width - (cols - 1) * 4) / cols), Math.floor(2 + 0.70 * (maxHeight - 2)));
      const frameHeight = Math.min(maxHeight, Math.round(2 + (frameWidth - 2) / 0.70));
      const unused = width - frameWidth * cols - (cols - 1) * 4;
      const left = Math.floor(unused / 2);
      assert.ok(0 <= unused);
      assert.ok(rows * (frameHeight + 18) + (rows - 1) * 4 <= height);
      for (const [i, card] of view.elements.grid.childNodes.entries()) {
        const [frame] = card.childNodes;
        assert.equal(frame.style.width, `${frameWidth}px`);
        assert.equal(frame.style.height, `${frameHeight}px`);
        assert.equal(card.style.width, frame.style.width);
        assert.equal(card.style.height, `${frameHeight + 18}px`);
        assert.equal(card.style.marginLeft, `${i % cols ? 4 : left}px`);
        assert.equal(card.style.marginRight, `${i % cols === cols - 1 ? unused - left : 0}px`);
        assert.equal(card.style.marginTop, `${i >= cols ? 4 : 0}px`);
      }
    }
  }
});

test('loaded covers fit the slot, including small images after resizing', () => {
  for (const [width, height] of [[500, 160], [120, 120], [18, 27]]) {
    const view = shell('/eink');
    const { frame, image } = thumbnail(view, series, 'series', true);
    image.naturalWidth = width;
    image.naturalHeight = height;
    const assertImageSize = () => {
      const available = [parseFloat(frame.style.width) - 2, parseFloat(frame.style.height) - 2];
      const actual = [parseFloat(image.style.width) - 2, parseFloat(image.style.height) - 2];
      assert.ok(actual.every((value, index) => value <= available[index] + 0.001));
      assert.ok(actual.some((value, index) => Math.abs(value - available[index]) < 0.001));
      assert.ok(Math.abs(actual[0] / actual[1] - width / height) < 0.001);
      if (width === 18) assert.ok(actual[0] > width && actual[1] > height);
    };
    image.onload();
    assertImageSize();
    const before = image.style.width;
    view.elements.grid.clientWidth -= 32;
    view.events.resize();
    view.tick(80);
    assert.notEqual(image.style.width, before);
    assertImageSize();
  }
});

test('single-line metadata retains full accessible progress and dates across resizing', () => {
  const label = (view) => view.card.childNodes[1];
  for (const [path, item, resource, note] of [
    ['/eink', series, 'series', '3卷'],
    ['/eink?view=continue', book, 'books', '未读'],
    ['/eink/series/s1', { ...book, readProgress: { page: 3 } }, 'books', '3页'],
    ['/eink/readlists/r1', { ...book, readProgress: { completed: true } }, 'books', '已读'],
    ['/eink/collections', { id: 'c1', name: '收藏夹' }, 'collections', undefined],
    ['/eink/readlists', { id: 'r1', name: '阅读列表' }, 'readlists', undefined],
  ]) {
    const view = shell(path);
    view.settleHeaders();
    thumbnail(view, item, resource, Boolean(note));
    const meta = label(view);
    assert.equal(meta.className, 'tile-meta');
    assert.equal(meta.childNodes[0].tagName, 'STRONG');
    assert.equal(meta.childNodes[0].className, 'tile-title');
    assert.equal(meta.childNodes[1]?.textContent, note);
    assert.equal(view.card.getAttribute('aria-label'), view.card.title);
    assert.ok(view.card.title.includes(item.name));
  }
  for (const [completed, lastModified, wide, narrow] of [
    [false, '2026-12-02T12:00:00Z', '3/20 · 12-02', '3/20'],
    [true, '2026-12-02T12:00:00Z', '已读 · 12-02', '12-02'],
    [true, undefined, '已读', '已读'],
  ]) {
    const view = shell('/eink/history', { width: 550, height: 681 });
    thumbnail(view, { ...book, media: { pagesCount: 20 }, readProgress: { page: 3, completed, lastModified } }, 'books', true);
    const status = label(view).childNodes[1];
    const fullTitle = view.card.title;
    assert.equal(status.textContent, wide);
    if (lastModified) assert.match(fullTitle, /2026-12-02/);
    view.elements.grid.clientWidth = 528;
    view.events.resize();
    view.tick(80);
    assert.equal(label(view).childNodes[1], status);
    assert.equal(status.textContent, narrow);
    assert.equal(view.card.title, fullTitle);
    assert.equal(view.card.getAttribute('aria-label'), fullTitle);
  }
});

test('bfcache return dismisses the book dialog, clears the reader link and reloads the grid', () => {
  const view = shell('/eink?view=continue');
  thumbnail(view, book, 'books', true);
  const link = view.card;
  link.setAttribute('href', link.href);
  link.onclick({ preventDefault() {} });
  assert.equal(view.elements.modal.hidden, false);
  const readerLink = view.elements['reader-link'];
  assert.equal(readerLink.getAttribute('href'), link.href);
  const requestsBefore = view.requests.length;

  view.events.pagehide();
  assert.equal(view.elements.modal.hidden, true, 'pagehide hides the dialog before bfcache freezes it');
  assert.equal(readerLink.getAttribute('href'), undefined, 'no stale reader target survives in the frozen DOM');
  assert.equal(view.requests.length, requestsBefore);

  view.events.pageshow({ persisted: true });
  assert.equal(view.elements.modal.hidden, true, 'the restored page never shows a confirmed dialog');
  assert.equal(readerLink.getAttribute('href'), undefined);
  assert.equal(view.requests.length, requestsBefore + 1, 'the restored grid refreshes');
});

test('bfcache pageshow(persisted=true) coordinates with ResizeObserver without double load or interrupting cold cover retry queue', () => {
  // Case 1: Viewport capacity changes while in bfcache (1192x681 size=24 -> 760x905 size=20).
  const resizedView = shell('/eink', { width: 1192, height: 681, viewportHeight: 800, withResizeObserver: true });
  assert.equal(resizedView.requests.length, 1);
  assert.equal(Number(resizedView.list.url.searchParams.get('size')), 24);
  resizedView.list.respond({ totalElements: 90, content: [series] });

  resizedView.events.pagehide();
  assert.equal(resizedView.resizeObserverState.disconnectCount, 1);
  // Viewport rotates while frozen in bfcache.
  resizedView.elements.grid.clientWidth = 760;
  resizedView.elements.grid.clientHeight = 905;
  resizedView.window.innerWidth = 768;
  resizedView.window.innerHeight = 1024;
  const reqsBeforeResizeRestore = resizedView.requests.length;

  resizedView.events.pageshow({ persisted: true });
  assert.equal(resizedView.requests.length, reqsBeforeResizeRestore + 1, 'pageshow must fire exactly one load with updated capacity');
  assert.equal(Number(resizedView.list.url.searchParams.get('size')), 20, 'pageshow load must already use the new 5x4=20 pageSize');
  // Next-frame ResizeObserver delivery after re-observing #grid must be a no-op (no 80ms layout(true) or second load).
  resizedView.triggerResizeObserver();
  assert.equal(resizedView.timers.size, 0, 'ResizeObserver must not schedule redundant 80ms layout after pageshow');
  assert.equal(resizedView.requests.length, reqsBeforeResizeRestore + 1, 'no double load after ResizeObserver fires');

  // Case 2: Viewport capacity unchanged (including minor width tweak keeping size=24) must reload once and keep cold 503 warming queue intact.
  const sameCapView = shell('/eink', { width: 1192, height: 681, viewportHeight: 800, withResizeObserver: true });
  sameCapView.list.respond({ totalElements: 90, content: [series] });
  sameCapView.events.pagehide();
  sameCapView.elements.grid.clientWidth = 1184; // minor width change, still 24 slots
  const reqsBeforeSameRestore = sameCapView.requests.length;

  sameCapView.events.pageshow({ persisted: true });
  assert.equal(sameCapView.requests.length, reqsBeforeSameRestore + 1, 'unchanged-capacity pageshow reloads once');
  const { image, base, scope } = thumbnail(sameCapView, series, 'series', true);
  image.onerror();
  assert.equal(sameCapView.timers.size, 1, 'cold cover entered 503 retry backoff timer');
  const expectedDeferredUrl = base + '?defer=1&' + scope;
  assert.equal(image.src, expectedDeferredUrl);

  // Next-frame ResizeObserver fires after observe(grid): must NOT schedule layout(true) or call cover.finish()!
  sameCapView.triggerResizeObserver();
  assert.equal([...sameCapView.timers.values()].some((t) => t.delay === 80), false, 'ResizeObserver must not schedule layout(true) timer');
  assert.equal(sameCapView.timers.size, 1, 'cold cover backoff timer must stay active');
  assert.equal(image.src, expectedDeferredUrl, 'cold cover must not be prematurely finalized by layout(true)');
  assert.equal(sameCapView.requests.length, reqsBeforeSameRestore + 1, 'no duplicate grid load');
});

test('delayed CSS unstyled #grid (height >= 22px, overflow != hidden) defers layout without firing premature load or clobbering ?page=3', () => {
  const style = { overflow: 'visible' };
  const view = shell('/eink?page=3', {
    width: 1192,
    height: 24,
    viewportHeight: 800,
    readyState: 'interactive',
    computedStyle: style,
  });
  assert.equal(view.requests.length, 0, 'must not fire premature load while stylesheet is still unloaded');
  assert.equal(view.elements.grid.getAttribute('aria-busy'), 'true', 'grid must stay aria-busy=true until CSS settles');
  assert.equal(view.history.length, 0, 'must not clobber ?page=3 in URL history before CSS loads');

  // Stylesheet arrives: #grid gains overflow: hidden and full flex height, then window load fires.
  style.overflow = 'hidden';
  view.elements.grid.clientHeight = 681;
  view.document.readyState = 'complete';
  view.events.load();

  assert.equal(view.requests.length, 1, 'single grid load fires once CSS and window.load settle');
  assert.equal(view.list.url.pathname, '/admin/api/bookshelf/series');
  assert.equal(view.list.url.searchParams.get('page'), '2', 'must preserve ?page=3 (0-indexed page=2)');
  assert.equal(view.list.url.searchParams.get('size'), '24');
  assert.equal(view.history.length, 0, 'history replaceState must not rewrite ?page=3 on initial settled load');
});

test('account re-registers the browser without overwriting its saved profile', async () => {
  const start = app.indexOf('  function friendlyUALabel(');
  const end = app.indexOf('  async function renderAccountPage()', start);
  assert.ok(start >= 0 && end > start);
  const calls = [];
  const controls = { '#acc-eink-open': {}, '#acc-eink-toggle': {} };
  const panel = {
    querySelector: (selector) => controls[selector],
    querySelectorAll: () => [],
  };
  const state = { auth: { userId: 'alice' } };
  const current = { deviceId: 'browser-id', label: '<Tablet>', isEink: true, current: true, lastSeenAt: 10 };
  const remote = { ...current, deviceId: 'remote-id', label: 'Remote', current: false };
  const context = {
    panel, current, state, navigator: { userAgent: 'Android Chrome/66' }, window: {},
    document: { cookie: 'other=x; fk115_device_id=browser-id', getElementById: () => panel },
    sessionStorage: { removeItem() {} },
    esc: (text) => String(text).replace(/</g, '&lt;'),
    fmtTime: (value) => String(value),
    api: async (url, { method = 'GET', body } = {}) => {
      calls.push({ url, method, body: body && JSON.parse(JSON.stringify(body)) });
      if (url === '/admin/api/me/devices') return [current, remote];
      if (url === '/admin/api/auth/sessions') return [];
      if (url === '/admin/api/me/client-connections') throw new Error('unsupported');

      if (method === 'PATCH') return { ...current, ...body };
    },
  };
  vm.createContext(context);
  await vm.runInContext(app.slice(start, end) + 'renderAccountDevices(panel, current, () => true)', context);
  assert.deepEqual(calls[0], {
    url: '/admin/api/me/devices/register', method: 'POST', body: { deviceId: 'browser-id', label: '' },
  });
  assert.equal(calls[1].url, '/admin/api/me/devices');
  assert.equal(state.auth.einkDevice, true);
  assert.match(panel.innerHTML, /&lt;Tablet/);
  assert.match(panel.innerHTML, /Remote/);
  assert.equal(controls['#acc-eink-toggle'].textContent, '将本设备设为标准版');
  await controls['#acc-eink-toggle'].onclick();
  assert.deepEqual(calls.at(-1), {
    url: '/admin/api/me/devices/browser-id', method: 'PATCH', body: { isEink: false },
  });
  assert.equal(state.auth.einkDevice, false);
});

test('e-ink labels reflow and DRM EPUBs for direct download while keeping comic and unknown EPUBs in the reader', () => {
  const view = shell('/eink/series/s1');
  view.settleHeaders();
  view.list.respond({
    totalElements: 4,
    content: [
      { id: 'b-reflow', name: '特典小说.epub', epubLayout: 'reflow', fileDownloadUrl: '/api/v1/books/b-reflow/file', media: { pagesCount: 0 } },
      { id: 'b-drm', name: '受保护.epub', epubLayout: 'drm', fileDownloadUrl: '/api/v1/books/b-drm/file', media: { pagesCount: 0 } },
      { id: 'b-comic', name: '漫画.epub', epubLayout: 'comic', fileDownloadUrl: '/api/v1/books/b-comic/file', media: { pagesCount: 24 } },
      { id: 'b-cold', name: '未探明.epub', epubLayout: 'unknown', fileDownloadUrl: '/api/v1/books/b-cold/file', media: { pagesCount: 0 } },
    ],
  });
  const [reflowCard, drmCard, comicCard, coldCard] = view.elements.grid.childNodes;
  assert.equal(reflowCard.href, '/api/v1/books/b-reflow/file');
  assert.equal(reflowCard.getAttribute('download'), '');
  assert.equal(reflowCard.onclick, undefined);
  assert.equal(reflowCard.childNodes[1].childNodes[1].textContent, 'EPUB · 文本');
  assert.equal(reflowCard.childNodes[1].childNodes[1].className, 'tile-status tile-status-epub');
  assert.match(reflowCard.title, /EPUB · 文本 · 下载 EPUB/);

  assert.equal(drmCard.href, '/api/v1/books/b-drm/file');
  assert.equal(drmCard.getAttribute('download'), '');
  assert.equal(drmCard.onclick, undefined);
  assert.equal(drmCard.childNodes[1].childNodes[1].textContent, 'EPUB · DRM');
  assert.match(drmCard.title, /EPUB · DRM · 下载 EPUB/);

  assert.equal(comicCard.href, '/reader/book/b-comic?page=1');
  assert.equal(typeof comicCard.onclick, 'function');
  assert.equal(comicCard.getAttribute('download'), undefined);

  assert.equal(coldCard.href, '/reader/book/b-cold?page=1');
  assert.equal(typeof coldCard.onclick, 'function');
});

test('e-ink emits direct /reader/series/:sid/book/:bid links when seriesId is present and falls back to /reader/book/:bid when absent', () => {
  const view = shell('/eink/series/0TSIDSERIES01');
  view.settleHeaders();
  view.list.respond({
    totalElements: 2,
    content: [
      {
        id: '0TSIDBOOK0001',
        seriesId: '0TSIDSERIES01',
        name: 'Vol 01',
        media: { pagesCount: 20 },
        readProgress: { page: 5, completed: false },
      },
      {
        id: 'legacy-book-only',
        name: 'Legacy Vol',
        media: { pagesCount: 10 },
        readProgress: { page: 3, completed: false },
      },
    ],
  });
  const [directCard, fallbackCard] = view.elements.grid.childNodes;
  assert.equal(directCard.href, '/reader/series/0TSIDSERIES01/book/0TSIDBOOK0001?page=5');
  assert.equal(typeof directCard.onclick, 'function');
  assert.equal(fallbackCard.href, '/reader/book/legacy-book-only?page=3');
  assert.equal(typeof fallbackCard.onclick, 'function');
});

test('e-ink day/night toggle uses pure B&W classes, persists to localStorage, and injects early head bootstrap', () => {
  // Early anti-flash inline script in eink.html head before stylesheet
  assert.match(html, /fk115_eink_theme/);
  assert.match(html, /id="theme-toggle"/);
  assert.match(css, /html\.eink-night,\s*html\.eink-night body\s*\{[^}]*background:\s*#000000;[^}]*color:\s*#FFFFFF;/);
  assert.doesNotMatch(css, /filter\s*:/);

  // Default day mode writes nothing to localStorage on boot
  const dayView = shell('/eink');
  assert.equal(dayView.document.documentElement.getAttribute('data-eink-theme'), 'day');
  assert.equal(dayView.document.documentElement.className || '', '');
  assert.equal(dayView.elements['theme-toggle'].textContent, '夜间');
  assert.equal(dayView.elements['theme-toggle'].getAttribute('aria-pressed'), 'false');
  assert.deepEqual(dayView.stored, []);

  // Toggle to night mode
  dayView.elements['theme-toggle'].onclick();
  assert.equal(dayView.document.documentElement.getAttribute('data-eink-theme'), 'night');
  assert.equal(dayView.document.documentElement.className, 'eink-night');
  assert.equal(dayView.elements['theme-toggle'].textContent, '日间');
  assert.equal(dayView.elements['theme-toggle'].getAttribute('aria-pressed'), 'true');
  assert.equal(dayView.localMap.get('fk115_eink_theme'), 'night');

  // Toggle back to day mode
  dayView.elements['theme-toggle'].onclick();
  assert.equal(dayView.document.documentElement.getAttribute('data-eink-theme'), 'day');
  assert.equal(dayView.document.documentElement.className, '');
  assert.equal(dayView.elements['theme-toggle'].textContent, '夜间');
  assert.equal(dayView.elements['theme-toggle'].getAttribute('aria-pressed'), 'false');
  assert.equal(dayView.localMap.get('fk115_eink_theme'), 'day');

  // Cold boot with saved night preference applies night mode immediately
  const nightView = shell('/eink', { savedTheme: 'night' });
  assert.equal(nightView.document.documentElement.getAttribute('data-eink-theme'), 'night');
  assert.equal(nightView.document.documentElement.className, 'eink-night');
  assert.equal(nightView.elements['theme-toggle'].textContent, '日间');
  assert.equal(nightView.elements['theme-toggle'].getAttribute('aria-pressed'), 'true');
});

test('e-ink bumps fk115_cover_ver_<uid> when X-FK115-Catalog-Revision increments across responses', () => {
  const view = shell('/eink', { coverVer: '1700000000000' });
  // Initial baseline revision 10 records rev without unnecessary bump
  view.list.respond({ totalElements: 1, content: [series] }, 200, { 'X-FK115-Catalog-Revision': '10' });
  assert.equal(view.localMap.get('fk115_catalog_rev_reader/1'), '10');
  assert.equal(view.localMap.get('fk115_cover_ver_reader/1'), '1700000000000');

  // Next request with incremented revision 11 bumps cover version
  view.elements.next.onclick();
  // Trigger a fresh load with revision 11 by changing page via jump
  view.elements['page-number'].value = '1';
  // Simulate a response with catalogRevision 11 on a fresh shell that already recorded baseline 10
  const second = shell('/eink', { coverVer: '1700000000000' });
  second.localMap.set('fk115_catalog_rev_reader/1', '10');
  second.list.respond({ totalElements: 1, content: [series], catalogRevision: 11 }, 200);
  const bumped = Number(second.localMap.get('fk115_cover_ver_reader/1'));
  assert.ok(bumped > 1700000000000, 'incremented catalogRevision must bump e-ink cover version');
  assert.equal(second.localMap.get('fk115_catalog_rev_reader/1'), '11');
});
