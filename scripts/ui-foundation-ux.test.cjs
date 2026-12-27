'use strict';

const test = require('node:test');
const assert = require('node:assert/strict');
const vm = require('node:vm');

const { readAppJSSource } = require('./ui-bundle.cjs');
const { bootSpaHarness, DomEvent } = require('./lib/spa-test-harness.cjs');

const CJK_RE = /[\u3400-\u9fff\uf900-\ufaff]/;

function createStorageMock(initial = {}) {
  const map = new Map(Object.entries(initial));
  return {
    get length() { return map.size; },
    key: (i) => Array.from(map.keys())[i] ?? null,
    getItem: (k) => (map.has(String(k)) ? map.get(String(k)) : null),
    setItem: (k, v) => { map.set(String(k), String(v)); },
    removeItem: (k) => { map.delete(String(k)); },
  };
}

/**
 * Lightweight interactive DOM harness for black-box SPA rendering tests.
 * Hydrates element IDs from assigned innerHTML so real MA.* renderers and
 * click handlers execute end-to-end without source-regex assertions.
 */
function createInteractiveDom() {
  const byId = new Map();
  const createdAnchors = [];

  function makeEl(tagName = 'DIV') {
    const attrs = new Map();
    let htmlValue = '';
    const el = {
      tagName: String(tagName).toUpperCase(),
      id: '',
      className: '',
      textContent: '',
      value: '',
      checked: false,
      hidden: false,
      disabled: false,
      isConnected: true,
      href: '',
      download: '',
      style: {},
      dataset: {},
      children: [],
      parentElement: null,
      clientWidth: 1200,
      offsetWidth: 1200,
      clickedCount: 0,
      onclick: null,
      onchange: null,
      onsubmit: null,
      get innerHTML() { return htmlValue; },
      set innerHTML(next) {
        htmlValue = String(next == null ? '' : next);
        hydrateIdsFromHtml(htmlValue, el);
      },
      setAttribute(k, v) {
        attrs.set(k, String(v));
        if (k === 'id') { el.id = String(v); byId.set(el.id, el); }
        if (k === 'class') el.className = String(v);
      },
      getAttribute(k) {
        if (k === 'id' && el.id) return el.id;
        if (k === 'class' && el.className) return el.className;
        return attrs.has(k) ? attrs.get(k) : null;
      },
      removeAttribute(k) { attrs.delete(k); },
      hasAttribute(k) { return attrs.has(k); },
      appendChild(child) {
        if (child) {
          child.parentElement = el;
          el.children.push(child);
        }
        return child;
      },
      removeChild(child) {
        const idx = el.children.indexOf(child);
        if (idx >= 0) el.children.splice(idx, 1);
        return child;
      },
      remove() {
        el.isConnected = false;
        if (el.id && byId.get(el.id) === el) byId.delete(el.id);
      },
      click() {
        el.clickedCount += 1;
        if (typeof el.onclick === 'function') el.onclick({ preventDefault() {}, stopPropagation() {} });
      },
      focus() {},
      blur() {},
      scrollIntoView() {},
      getBoundingClientRect() { return { top: 0, bottom: 30, left: 0, right: 100, width: 100, height: 30 }; },
      contains(n) { return n === el; },
      closest() { return null; },
      addEventListener() {},
      removeEventListener() {},
      querySelector(sel) {
        if (sel && sel.startsWith('#')) return byId.get(sel.slice(1)) || null;
        return null;
      },
      querySelectorAll() { return []; },
      insertAdjacentHTML() {},
      classList: { add() {}, remove() {}, toggle() { return true; }, contains() { return false; } },
    };
    return el;
  }

  function hydrateIdsFromHtml(htmlStr, parent) {
    const tagRe = /<([a-zA-Z0-9-]+)\b([^>]*)>/g;
    let match;
    while ((match = tagRe.exec(htmlStr)) !== null) {
      const tag = match[1];
      const attrText = match[2];
      const idMatch = /\bid="([^"]+)"/.exec(attrText);
      if (!idMatch) continue;
      const id = idMatch[1];
      const node = makeEl(tag);
      node.id = id;
      node.parentElement = parent;
      const textAfter = htmlStr.slice(match.index + match[0].length);
      const closeIdx = textAfter.indexOf(`</${tag}>`);
      if (closeIdx >= 0 && !textAfter.slice(0, closeIdx).includes('<')) {
        node.textContent = textAfter.slice(0, closeIdx);
      }
      byId.set(id, node);
    }
  }

  const appEl = makeEl('div');
  appEl.id = 'app';
  byId.set('app', appEl);

  const pageContentEl = makeEl('main');
  pageContentEl.id = 'page-content';
  byId.set('page-content', pageContentEl);

  const toastRootEl = makeEl('div');
  toastRootEl.id = 'toast-root';
  byId.set('toast-root', toastRootEl);

  const modalRootEl = makeEl('div');
  modalRootEl.id = 'modal-root';
  byId.set('modal-root', modalRootEl);

  const docEl = {
    lang: 'zh-CN',
    dataset: {},
    classList: { add() {}, remove() {}, toggle() {} },
    style: { setProperty() {} },
    setAttribute(k, v) { if (k === 'lang') docEl.lang = String(v); },
    removeAttribute() {},
    clientWidth: 1280,
    clientHeight: 800,
  };
  const bodyEl = makeEl('body');

  const doc = {
    title: '',
    cookie: '',
    hidden: false,
    visibilityState: 'visible',
    activeElement: null,
    documentElement: docEl,
    body: bodyEl,
    getElementById(id) {
      return byId.get(id) || null;
    },
    querySelector(sel) {
      if (sel && sel.startsWith('#')) return byId.get(sel.slice(1)) || null;
      return null;
    },
    querySelectorAll() { return []; },
    addEventListener() {},
    removeEventListener() {},
    createElement(tag) {
      const node = makeEl(tag);
      if (String(tag).toLowerCase() === 'a') createdAnchors.push(node);
      return node;
    },
  };

  return { doc, docEl, appEl, pageContentEl, toastRootEl, byId, makeEl, createdAnchors };
}

async function bootSpa({ fetchHandler, initialSearch = '', initialPath = '/libraries' } = {}) {
  const source = readAppJSSource();
  const storage = createStorageMock();
  const dom = createInteractiveDom();
  const createdObjectUrls = [];
  const revokedObjectUrls = [];
  let capturedMA = null;

  const URLWrapper = class extends URL {
    static createObjectURL(blob) {
      const u = `blob:mock-${createdObjectUrls.length + 1}`;
      createdObjectUrls.push({ url: u, blob });
      return u;
    }
    static revokeObjectURL(url) {
      revokedObjectUrls.push(url);
    }
  };

  const loc = {
    pathname: initialPath,
    search: initialSearch,
    hash: '',
    origin: 'http://127.0.0.1:25600',
    protocol: 'http:',
    hostname: '127.0.0.1',
    port: '25600',
    href: `http://127.0.0.1:25600${initialPath}${initialSearch}`,
  };

  const win = {
    innerWidth: 1280,
    innerHeight: 800,
    matchMedia: () => ({ matches: false, addEventListener() {}, addListener() {} }),
    addEventListener() {},
    removeEventListener() {},
    scrollTo() {},
    scrollX: 0,
    scrollY: 0,
    location: loc,
    history: {
      state: null,
      replaceState(_s, _t, nextUrl) {
        if (typeof nextUrl === 'string') {
          const parsed = new URL(nextUrl, loc.origin);
          loc.pathname = parsed.pathname;
          loc.search = parsed.search;
          loc.hash = parsed.hash;
          loc.href = parsed.href;
        }
      },
      pushState(_s, _t, nextUrl) { win.history.replaceState(_s, _t, nextUrl); },
    },
    navigator: { userAgent: 'Mozilla/5.0', language: 'zh-CN', languages: ['zh-CN'], onLine: true },
    localStorage: storage,
    sessionStorage: createStorageMock(),
    requestAnimationFrame: () => 0,
    cancelAnimationFrame() {},
    CSS: { escape: (s) => String(s) },
    URLSearchParams,
    URL: URLWrapper,
    Blob,
    Headers,
    AbortController,
    Set, Map, WeakMap, Promise, Error, Object, Array, Number, String, Boolean, Date, JSON, RegExp, Symbol, Math,
    encodeURIComponent, decodeURIComponent, parseFloat, parseInt,
    setTimeout: (fn, ms, ...args) => {
      const h = setTimeout(fn, ms, ...args);
      if (h && typeof h.unref === 'function') h.unref();
      return h;
    },
    clearTimeout,
    document: dom.doc,
  };
  win.window = win;
  win.self = win;
  win.fetch = async (url, init = {}) => {
    const u = String(url);
    if (fetchHandler) {
      const custom = await fetchHandler(u, init);
      if (custom) return custom;
    }
    const body = u.includes('/admin/api/auth/status')
      ? { claimed: true, authenticated: true, userId: 'admin', username: 'admin', isAdmin: true, role: 'admin' }
      : {};
    return {
      ok: true,
      status: 200,
      headers: new Headers({ 'content-type': 'application/json' }),
      json: async () => body,
      text: async () => JSON.stringify(body),
      blob: async () => new Blob([JSON.stringify(body)]),
    };
  };

  let internalRef = undefined;
  Object.defineProperty(win, '__MA_INTERNAL__', {
    configurable: true,
    enumerable: true,
    get() { return internalRef; },
    set(v) { internalRef = v; if (v) capturedMA = v; },
  });

  vm.runInContext(source, vm.createContext(win), { filename: 'app.js' });
  await new Promise((r) => setImmediate(r));
  return { win, dom, storage, MA: capturedMA, createdObjectUrls, revokedObjectUrls };
}

// ============================================================================
// CH-16: Bookshelf search fallback hint (exact vs fallback, XSS escape, dismiss, i18n)
// ============================================================================

test('CH-16: bookshelf hides fallback banner on exact hit, renders escaped bilingual banner on fallback hit (JSON & header), and clears on dismiss or next search', async () => {
  let seriesResponse = {
    content: [{ id: 'ser1', libraryId: 'lib1', name: 'One Piece', booksCount: 10, metadata: { title: 'One Piece' } }],
    totalElements: 1,
    totalPages: 1,
    number: 0,
    size: 36,
  };
  let seriesHeaders = { 'content-type': 'application/json' };

  const { win, dom, MA } = await bootSpa({
    initialPath: '/libraries',
    initialSearch: '?q=%E6%B5%B7%E8%B4%BC%E7%8E%8B',
    fetchHandler: async (url) => {
      if (url.includes('/admin/api/auth/status')) {
        return {
          ok: true,
          status: 200,
          headers: new Headers({ 'content-type': 'application/json' }),
          json: async () => ({ claimed: true, authenticated: true, userId: 'u1', username: 'alice', isAdmin: false }),
        };
      }
      if (url.includes('/api/v1/libraries')) {
        return {
          ok: true,
          status: 200,
          headers: new Headers({ 'content-type': 'application/json' }),
          json: async () => [{ id: 'lib1', name: 'Main Shelf', providerType: 'local', enabled: true }],
        };
      }
      if (url.includes('/api/v1/series')) {
        return {
          ok: true,
          status: 200,
          headers: new Headers(seriesHeaders),
          json: async () => ({ ...seriesResponse }),
        };
      }
      return null;
    },
  });

  MA.state.auth = { claimed: true, authenticated: true, userId: 'u1', username: 'alice', isAdmin: false };
  const pageHtml = () => (dom.doc.getElementById('page-content')?.innerHTML || '');

  // 1. Exact hit -> zero fallback banner
  await MA.shelf.renderLibraries('');
  assert.equal(pageHtml().includes('shelf-search-fallback-banner'), false);

  // 2. Fallback hit with XSS payload in fallbackQuery (zh-CN) -> banner rendered AND strictly escaped
  const xssQuery = '海贼王<img src=x onerror=alert(1)>"\'&';
  seriesResponse = {
    ...seriesResponse,
    searchFallback: {
      applied: true,
      originalQuery: '海贼王剧场版特别篇',
      fallbackQuery: xssQuery,
      strippedSteps: 2,
    },
  };
  await MA.shelf.renderLibraries('');
  const zhHtml = pageHtml();
  assert.ok(zhHtml.includes('id="shelf-search-fallback-banner"'));
  assert.ok(zhHtml.includes('未找到精确匹配，已自动放宽尾词搜索：「海贼王&lt;img src=x onerror=alert(1)&gt;&quot;&#39;&amp;」'));
  assert.equal(zhHtml.includes('<img src=x'), false, 'raw HTML injection must be escaped');

  // Dismiss button hides & removes banner
  const dismissBtn = dom.doc.getElementById('shelf-search-fallback-dismiss');
  assert.ok(dismissBtn, 'dismiss button must be present');
  dismissBtn.click();
  assert.equal(dom.doc.getElementById('shelf-search-fallback-banner'), null);

  // 3. Fallback hit in EN mode + backend `fallbackApplied: true` alias -> zero CJK leakage in template
  MA.i18n.setUiLang('en', { persist: false, rerender: false });
  seriesResponse = {
    ...seriesResponse,
    searchFallback: {
      fallbackApplied: true,
      originalQuery: 'One Piece Movie',
      fallbackQuery: 'One Piece',
      strippedSteps: 1,
    },
  };
  await MA.shelf.renderLibraries('');
  const enHtml = pageHtml();
  assert.ok(enHtml.includes('No exact match; broadened tail terms to: &quot;One Piece&quot;'));
  assert.ok(enHtml.includes('aria-label="Dismiss notice"'));

  // 4. Header-only X-MA-Search-Fallback-Applied: 1 through real MA.core.api()
  seriesResponse = {
    content: seriesResponse.content,
    totalElements: 1,
    totalPages: 1,
    number: 0,
    size: 36,
  };
  seriesHeaders = {
    'content-type': 'application/json',
    'X-MA-Search-Fallback-Applied': '1',
    'X-MA-Search-Fallback-Query': 'Naruto',
  };
  await MA.shelf.renderLibraries('');
  assert.ok(pageHtml().includes('No exact match; broadened tail terms to: &quot;Naruto&quot;'));

  // 4b. P2-2: URL/percent-encoded CJK + `+`-space header from Go url.QueryEscape decodes cleanly
  MA.i18n.setUiLang('zh-CN', { persist: false, rerender: false });
  seriesHeaders = {
    'content-type': 'application/json',
    'X-MA-Search-Fallback-Applied': '1',
    'X-MA-Search-Fallback-Query': '%E6%B5%B7%E8%B4%BC%E7%8E%8B+One+Piece',
  };
  await MA.shelf.renderLibraries('');
  assert.ok(pageHtml().includes('未找到精确匹配，已自动放宽尾词搜索：「海贼王 One Piece」'));

  // 4c. P2-2: malformed percent-encoding falls back safely without throwing and remains HTML-escaped
  seriesHeaders = {
    'content-type': 'application/json',
    'X-MA-Search-Fallback-Applied': '1',
    'X-MA-Search-Fallback-Query': '100%ZZ+<bad>',
  };
  await MA.shelf.renderLibraries('');
  assert.ok(pageHtml().includes('未找到精确匹配，已自动放宽尾词搜索：「100%ZZ+&lt;bad&gt;」'));

  // 5. Subsequent exact-hit search automatically clears fallback banner
  MA.i18n.setUiLang('en', { persist: false, rerender: false });
  seriesHeaders = { 'content-type': 'application/json' };
  win.location.search = '?q=Naruto';
  await MA.shelf.renderLibraries('');
  assert.equal(pageHtml().includes('shelf-search-fallback-banner'), false);
});

// ============================================================================
// CH-20 & CH-13: Admin diagnostics on-demand pprof export + /api/v1/server/info
// ============================================================================

test('CH-20 & CH-13: admin diagnostics panel honors /api/v1/server/info features, downloads heap/goroutine pprof with anti-double-click guard, and shows error toast on failure', async () => {
  let serverInfoBody = { service: 'mangaalpha', version: 'v0.0.0-test', features: ['admin_on_demand_pprof'] };
  let serverInfoStatus = 200;
  const pprofRequests = [];
  let resolveHeapFetch = null;
  let goroutineShouldFail = false;

  const { win, dom, MA, createdObjectUrls } = await bootSpa({
    initialPath: '/admin',
    initialSearch: '?tab=settings',
    fetchHandler: async (url, init = {}) => {
      if (url.includes('/admin/api/auth/status')) {
        return {
          ok: true,
          status: 200,
          headers: new Headers({ 'content-type': 'application/json' }),
          json: async () => ({ claimed: true, authenticated: true, userId: 'admin', username: 'admin', isAdmin: true, role: 'admin' }),
        };
      }
      if (url === '/admin/api/cache') {
        return { ok: true, status: 200, headers: new Headers({ 'content-type': 'application/json' }), json: async () => ({ entries: [], archiveIndexes: 5 }) };
      }
      if (url === '/admin/api/settings') {
        return { ok: true, status: 200, headers: new Headers({ 'content-type': 'application/json' }), json: async () => ({ low_bandwidth_policy: 'off', listenPort: 25600, portEditable: true }) };
      }
      if (url.startsWith('/admin/api/diagnostics?')) {
        return { ok: true, status: 200, headers: new Headers({ 'content-type': 'application/json' }), json: async () => ({ status: { verbose: false, eventsCount: 2, totalBytes: 512 }, events: [] }) };
      }
      if (url === '/admin/api/update/status') {
        return { ok: true, status: 200, headers: new Headers({ 'content-type': 'application/json' }), json: async () => ({ currentVersion: 'v0.0.0-test', hasUpdate: false }) };
      }
      if (url === '/admin/api/archive-passwords') {
        return { ok: true, status: 200, headers: new Headers({ 'content-type': 'application/json' }), json: async () => ({ groups: [], totalPasswords: 0, totalBindings: 0 }) };
      }
      if (url === '/admin/api/feedback/status') {
        return { ok: true, status: 200, headers: new Headers({ 'content-type': 'application/json' }), json: async () => ({ bound: false }) };
      }
      if (url === '/api/v1/server/info') {
        return {
          ok: serverInfoStatus >= 200 && serverInfoStatus < 300,
          status: serverInfoStatus,
          headers: new Headers({ 'content-type': 'application/json' }),
          json: async () => serverInfoBody,
        };
      }
      if (url.startsWith('/admin/api/diagnostics/pprof?')) {
        const reqInfo = { url, headers: init.headers || {}, credentials: init.credentials };
        pprofRequests.push(reqInfo);
        if (url.includes('profile=heap')) {
          return new Promise((resolve) => {
            resolveHeapFetch = () => resolve({
              ok: true,
              status: 200,
              headers: new Headers({
                'content-type': 'application/octet-stream',
                'content-disposition': 'attachment; filename="mangaalpha-heap-test.pprof"',
              }),
              blob: async () => new Blob([new Uint8Array([0x1f, 0x8b, 0x08])]),
            });
          });
        }
        if (goroutineShouldFail) {
          return {
            ok: false,
            status: 503,
            headers: new Headers({ 'content-type': 'application/json' }),
            json: async () => ({ code: 'SERVICE_UNAVAILABLE', message: 'pprof profiler busy' }),
          };
        }
        return {
          ok: true,
          status: 200,
          headers: new Headers({
            'content-type': 'application/octet-stream',
            'content-disposition': 'attachment; filename="mangaalpha-goroutine-test.pprof"',
          }),
          blob: async () => new Blob([new Uint8Array([0x1f, 0x8b, 0x08])]),
        };
      }
      return null;
    },
  });

  MA.state.auth = { claimed: true, authenticated: true, userId: 'admin', username: 'admin', isAdmin: true, role: 'admin' };
  const adminBody = dom.makeEl('div');

  // 1. With feature advertised -> both heap and goroutine pprof buttons render in zh-CN
  await MA.admin.renderAdminSettings(adminBody);
  assert.ok(adminBody.innerHTML.includes('id="diag-pprof-heap-btn"'));
  assert.ok(adminBody.innerHTML.includes('id="diag-pprof-goroutine-btn"'));
  assert.ok(adminBody.innerHTML.includes('导出堆内存快照 (Heap pprof)'));
  assert.ok(adminBody.innerHTML.includes('导出协程快照 (Goroutine pprof)'));

  // 2. Click heap export twice while first request is pending -> anti-double-click blocks 2nd fetch
  const heapBtn = dom.doc.getElementById('diag-pprof-heap-btn');
  assert.ok(heapBtn);
  heapBtn.click();
  await new Promise((r) => setImmediate(r));
  assert.equal(heapBtn.disabled, true);
  assert.equal(heapBtn.getAttribute('aria-busy'), 'true');
  assert.equal(heapBtn.textContent, '正在采集快照…');
  assert.equal(pprofRequests.length, 1);
  assert.equal(pprofRequests[0].url, '/admin/api/diagnostics/pprof?profile=heap');
  assert.equal(pprofRequests[0].credentials, 'same-origin');
  assert.equal(pprofRequests[0].headers['X-FK115-UI'], '1');
  assert.equal(pprofRequests[0].headers['X-FK115-User-Id'], 'admin');

  // Second rapid click while in-flight must NOT fire another request
  heapBtn.click();
  assert.equal(pprofRequests.length, 1);

  // Resolve heap download -> triggers blob anchor download, restores button, emits ok toast
  resolveHeapFetch();
  await new Promise((r) => setImmediate(r));
  await new Promise((r) => setImmediate(r));
  assert.equal(heapBtn.disabled, false);
  assert.equal(heapBtn.getAttribute('aria-busy'), null);
  assert.equal(heapBtn.textContent, '导出堆内存快照 (Heap pprof)');
  assert.equal(createdObjectUrls.length, 1);
  assert.equal(dom.createdAnchors[dom.createdAnchors.length - 1].download, 'mangaalpha-heap-test.pprof');
  assert.equal(dom.createdAnchors[dom.createdAnchors.length - 1].clickedCount, 1);
  const lastOkToast = dom.toastRootEl.children[dom.toastRootEl.children.length - 1];
  assert.match(lastOkToast.textContent, /mangaalpha-heap-test\.pprof/);

  // 3. Goroutine export error -> error toast shown and button re-enabled cleanly
  goroutineShouldFail = true;
  const goroutineBtn = dom.doc.getElementById('diag-pprof-goroutine-btn');
  assert.ok(goroutineBtn);
  goroutineBtn.click();
  await new Promise((r) => setImmediate(r));
  await new Promise((r) => setImmediate(r));
  assert.equal(goroutineBtn.disabled, false);
  const errToast = dom.toastRootEl.children[dom.toastRootEl.children.length - 1];
  assert.match(errToast.className, /toast-error/);

  // 4. EN mode renders zero CJK in pprof buttons
  MA.i18n.setUiLang('en', { persist: false, rerender: false });
  await MA.admin.renderAdminSettings(adminBody);
  assert.ok(adminBody.innerHTML.includes('Export Heap Snapshot (Heap pprof)'));
  assert.ok(adminBody.innerHTML.includes('Export Goroutine Snapshot (Goroutine pprof)'));

  // 5. Server explicitly omits 'admin_on_demand_pprof' in /api/v1/server/info features -> buttons hidden
  serverInfoBody = { service: 'mangaalpha', version: 'v0.0.0-test', features: ['sse_replay'] };
  await MA.admin.renderAdminSettings(adminBody);
  assert.equal(adminBody.innerHTML.includes('diag-pprof-heap-btn'), false);
  assert.equal(adminBody.innerHTML.includes('diag-pprof-goroutine-btn'), false);

  // 6. P2-3: Strict Fail-Closed — legacy server 404 or null/missing features hides pprof buttons
  assert.equal(MA.admin.serverSupportsFeature(null, 'admin_on_demand_pprof'), false);
  assert.equal(MA.admin.serverSupportsFeature({}, 'admin_on_demand_pprof'), false);
  assert.equal(MA.admin.serverSupportsFeature({ features: ['sse_replay'] }, 'admin_on_demand_pprof'), false);
  assert.equal(MA.admin.serverSupportsFeature({ features: ['admin_on_demand_pprof'] }, 'admin_on_demand_pprof'), true);
  serverInfoStatus = 404;
  serverInfoBody = { code: 'NOT_FOUND', message: 'not found' };
  await MA.admin.renderAdminSettings(adminBody);
  assert.equal(adminBody.innerHTML.includes('diag-pprof-heap-btn'), false);
  assert.equal(adminBody.innerHTML.includes('diag-pprof-goroutine-btn'), false);

  // 7. P2-3: Android standard WebView UA hides pprof buttons even when server advertises feature
  serverInfoStatus = 200;
  serverInfoBody = { service: 'mangaalpha', version: 'v0.0.0-test', features: ['admin_on_demand_pprof'] };
  win.navigator.userAgent = 'Mozilla/5.0 (Linux; Android 14) FK115Android/1.0.0';
  await MA.admin.renderAdminSettings(adminBody);
  assert.equal(adminBody.innerHTML.includes('diag-pprof-heap-btn'), false);
  assert.equal(adminBody.innerHTML.includes('diag-pprof-goroutine-btn'), false);
  assert.ok(adminBody.innerHTML.includes('/__android/settings'));
});

// ============================================================================
// Live MA.i18n runtime verification for all new CH-16 & CH-20 dictionary keys
// ============================================================================

test('i18n runtime: all new CH-16 and CH-20 keys resolve cleanly in both zh-CN and en with zero CJK leaks in EN', async () => {
  const { MA } = await bootSpa();

  const keys = [
    ['未找到精确匹配，已自动放宽尾词搜索：「{query}」', { query: 'Test' }],
    ['未找到精确匹配，已自动放宽尾词搜索', undefined],
    ['关闭提示', undefined],
    ['导出堆内存快照 (Heap pprof)', undefined],
    ['导出协程快照 (Goroutine pprof)', undefined],
    ['正在采集快照…', undefined],
    ['已开始下载 {name}', { name: 'heap.pprof' }],
    ['导出性能快照失败', undefined],
  ];

  MA.i18n.setUiLang('en', { persist: false, rerender: false });
  for (const [key, vars] of keys) {
    const translated = MA.i18n.t(key, vars);
    assert.ok(translated && translated.trim().length > 0, `empty EN translation for ${key}`);
    assert.equal(CJK_RE.test(translated), false, `EN translation leaked CJK for ${key}: ${translated}`);
    assert.notEqual(translated, key, `missing EN translation for ${key}`);
  }

  MA.i18n.setUiLang('zh-CN', { persist: false, rerender: false });
  assert.equal(
    MA.i18n.t('未找到精确匹配，已自动放宽尾词搜索：「{query}」', { query: '海贼王' }),
    '未找到精确匹配，已自动放宽尾词搜索：「海贼王」',
  );
  assert.equal(MA.i18n.t('导出堆内存快照 (Heap pprof)'), '导出堆内存快照 (Heap pprof)');
});

// ============================================================================
// S16-F03(P1): fetchAuthenticatedBlob & downloadAdminPprofSnapshot 401/409/switch guards
// ============================================================================

test('S16-F03(P1): downloadAdminPprofSnapshot triggers 401/409 auth-recovery DOM clear and aborts download if account switches during slow resp.blob()', async () => {
  let mode = '401';
  let resolveSlowBlob = null;

  const { win, dom, MA, createdObjectUrls } = await bootSpa({
    initialPath: '/admin',
    initialSearch: '?tab=settings',
    fetchHandler: async (url) => {
      if (url.includes('/admin/api/auth/status')) {
        return {
          ok: true,
          status: 200,
          headers: new Headers({ 'content-type': 'application/json' }),
          json: async () => ({ claimed: true, authenticated: true, userId: 'admin', username: 'admin', isAdmin: true, role: 'admin' }),
        };
      }
      if (url.startsWith('/admin/api/diagnostics/pprof?')) {
        if (mode === '401') {
          return {
            ok: false,
            status: 401,
            headers: new Headers({ 'content-type': 'application/json' }),
            json: async () => ({ error: 'UNAUTHORIZED', message: '登录已过期' }),
          };
        }
        if (mode === '409') {
          return {
            ok: false,
            status: 409,
            headers: new Headers({ 'content-type': 'application/json' }),
            json: async () => ({ error: 'USER_CONTEXT_MISMATCH', message: '账号已切换' }),
          };
        }
        if (mode === 'slow_switch') {
          return {
            ok: true,
            status: 200,
            headers: new Headers({
              'content-type': 'application/octet-stream',
              'content-disposition': 'attachment; filename="mangaalpha-heap-secret.pprof"',
            }),
            blob: () => new Promise((resolve) => {
              resolveSlowBlob = () => resolve(new Blob([new Uint8Array([0x1f, 0x8b, 0x08])]));
            }),
          };
        }
      }
      return null;
    },
  });

  // 1. 401 Unauthorized -> MUST invoke recoverUnauthorized (clear protected #app DOM, unauthenticate, redirect to /login)
  MA.state.auth = { claimed: true, authenticated: true, userId: 'admin', username: 'admin', isAdmin: true, role: 'admin' };
  dom.appEl.innerHTML = '<div id="sensitive-admin-dom">secret</div>';
  win.location.pathname = '/admin';
  win.location.search = '?tab=settings';
  const btn401 = dom.makeEl('button');
  btn401.textContent = '导出堆内存快照 (Heap pprof)';

  mode = '401';
  const ok401 = await MA.admin.downloadAdminPprofSnapshot('heap', btn401);
  assert.equal(ok401, false);
  assert.equal(MA.state.auth.authenticated, false, '401 must clear authenticated state via recoverUnauthorized');
  assert.equal(dom.appEl.innerHTML.includes('sensitive-admin-dom'), false, '401 must clear protected #app DOM');
  assert.equal(win.location.pathname, '/login', '401 must navigate to /login');
  assert.equal(createdObjectUrls.length, 0);
  assert.equal(btn401.disabled, false);

  // 2. 409 USER_CONTEXT_MISMATCH -> MUST invoke recoverUserContext (clear protected #app DOM & trigger recovery)
  MA.state.auth = { claimed: true, authenticated: true, userId: 'admin', username: 'admin', isAdmin: true, role: 'admin' };
  dom.appEl.innerHTML = '<div id="sensitive-admin-dom-2">secret2</div>';
  win.location.pathname = '/admin';
  win.location.search = '?tab=settings';
  const btn409 = dom.makeEl('button');
  btn409.textContent = '导出协程快照 (Goroutine pprof)';

  mode = '409';
  const ok409 = await MA.admin.downloadAdminPprofSnapshot('goroutine', btn409);
  assert.equal(ok409, false);
  assert.equal(dom.appEl.innerHTML.includes('sensitive-admin-dom-2'), false, '409 USER_CONTEXT_MISMATCH must clear protected #app DOM');
  assert.equal(createdObjectUrls.length, 0);
  assert.equal(dom.createdAnchors.length, 0);
  assert.equal(btn409.disabled, false);

  // 3. Slow resp.blob() during account switch / logout -> Fail-Closed: ZERO objectURL, ZERO anchor click, ZERO success toast!
  MA.state.auth = { claimed: true, authenticated: true, userId: 'admin', username: 'admin', isAdmin: true, role: 'admin' };
  const btnSlow = dom.makeEl('button');
  btnSlow.textContent = '导出堆内存快照 (Heap pprof)';
  const toastsBefore = dom.toastRootEl.children.length;

  mode = 'slow_switch';
  const slowPromise = MA.admin.downloadAdminPprofSnapshot('heap', btnSlow);
  await new Promise((r) => setImmediate(r));
  await new Promise((r) => setImmediate(r));
  assert.equal(typeof resolveSlowBlob, 'function', 'resp.blob() should be awaiting');

  // Switch account mid-stream before blob resolves
  MA.state.auth = { claimed: true, authenticated: true, userId: 'user_bob', username: 'bob', isAdmin: false, role: 'user' };
  resolveSlowBlob();
  const okSlow = await slowPromise;

  assert.equal(okSlow, false, 'account switch during resp.blob() must abort fail-closed');
  assert.equal(createdObjectUrls.length, 0, 'must NOT create objectURL after account switch');
  assert.equal(dom.createdAnchors.length, 0, 'must NOT trigger <a download> after account switch');
  assert.equal(dom.toastRootEl.children.length, toastsBefore, 'must NOT emit download toast after silent abort');
  assert.equal(btnSlow.disabled, false);
});

// ============================================================================
// S16-F02(P1): Single-source PROVIDER_CAPABILITIES & gdrive / local+gdrive cover modals
// ============================================================================

test('S16-F02(P1): PROVIDER_CAPABILITIES single truth table enforces cloud archive traffic prompts for gdrive and local+gdrive unions', async (t) => {
  const libLocal = { id: 'lib-local', name: 'Local Shelf', providerType: 'local', enabled: true };
  const libGdrive = { id: 'lib-gdrive', name: 'GDrive Shelf', providerType: 'gdrive', enabled: true };
  const libUnion = {
    id: 'lib-union',
    name: 'Local+GDrive Union',
    providerType: 'union',
    enabled: true,
    unionLayers: [
      { memberLibraryId: 'lib-local', memberLibraryName: 'Local Shelf', providerType: 'local' },
      { memberLibraryId: 'lib-gdrive', memberLibraryName: 'GDrive Shelf', providerType: 'gdrive' },
    ],
  };
  const allLibs = [libLocal, libGdrive, libUnion];

  const h = await bootSpaHarness({
    url: '/admin?tab=libraries',
    auth: { claimed: true, authenticated: true, userId: 'admin', username: 'admin', role: 'admin', isAdmin: true },
    onApi: (req) => {
      if (req.pathname === '/admin/api/libraries') return allLibs;
      if (req.pathname === '/admin/api/cover-jobs' && req.method === 'POST') return { id: 'cj-1', status: 'running' };
      if (req.pathname === '/admin/api/maintenance-jobs' && req.method === 'POST') return { id: 'mj-1', status: 'running' };
      if (req.pathname === '/admin/api/update/status') return { supported: false, hasUpdate: false };
      if (req.pathname === '/admin/api/webdav-accounts') return [];
      if (req.pathname === '/admin/api/gdrive-accounts') return [];
      if (req.pathname === '/admin/api/remote-accounts') return [];
      if (req.pathname === '/admin/api/schedules') return { timezone: 'UTC', schedules: {} };
      if (req.pathname === '/admin/api/sweep-prefs') return { prefs: {} };
      if (req.pathname === '/admin/api/metadata/overview') return { sources: [], libraryChains: {} };
      return undefined;
    },
  });
  t.after(() => h.dispose());

  // 1. Truth table & helpers
  assert.equal(Object.isFrozen(h.MA.core.PROVIDER_CAPABILITIES), true);
  assert.equal(h.MA.core.isCloudArchiveTrafficProvider('115'), true);
  assert.equal(h.MA.core.isCloudArchiveTrafficProvider('webdav'), true);
  assert.equal(h.MA.core.isCloudArchiveTrafficProvider('gdrive'), true);
  assert.equal(h.MA.core.isCloudArchiveTrafficProvider('GDRIVE'), true);
  assert.equal(h.MA.core.isCloudArchiveTrafficProvider('local'), false);
  assert.equal(h.MA.core.isCloudArchiveTrafficProvider('remote_ma'), false);
  assert.equal(h.MA.core.isCloudArchiveTrafficProvider('suwayomi'), false);
  assert.equal(h.MA.core.isCloudArchiveTrafficProvider('union'), false);
  assert.equal(h.MA.core.isCloudArchiveTrafficProvider(''), false);

  assert.equal(h.MA.core.isPhysicalArchiveProvider(''), true);
  assert.equal(h.MA.core.isPhysicalArchiveProvider('gdrive'), true);
  assert.equal(h.MA.core.isPhysicalArchiveProvider('remote_ma'), false);
  assert.equal(h.MA.core.isRemoteMountProvider('remote_ma'), true);
  assert.equal(h.MA.core.isRemoteMountProvider('suwayomi'), true);
  assert.equal(h.MA.core.isRemoteMountProvider('gdrive'), false);

  const libMap = new Map(allLibs.map((l) => [l.id, l]));
  assert.equal(h.MA.core.hasCloudArchiveCoverSource(libGdrive), true);
  assert.equal(h.MA.core.hasCloudArchiveCoverSource(libLocal), false);
  assert.equal(h.MA.core.hasCloudArchiveCoverSource(libUnion), true);
  assert.equal(
    h.MA.core.hasCloudArchiveCoverSource(
      { id: 'u2', providerType: 'union', unionLayers: [{ memberLibraryId: 'lib-local' }, { memberLibraryId: 'lib-gdrive' }] },
      { libByID: libMap },
    ),
    true,
  );
  assert.equal(
    h.MA.core.hasCloudArchiveCoverSource(
      { id: 'u3', providerType: 'union', unionLayers: [] },
      { unionSources: [{ providerType: 'gdrive' }] },
    ),
    true,
  );
  assert.equal(
    h.MA.core.hasCloudArchiveCoverSource({ id: 'u4', providerType: 'union', unionLayers: [] }),
    true,
    'empty union layers must fail conservative (true)',
  );
  assert.equal(
    h.MA.core.hasCloudArchiveCoverSource({ id: 'u5', providerType: 'union', unionLayers: [{ providerType: 'local' }] }),
    false,
  );
  assert.equal(
    h.MA.core.hasCloudArchiveCoverSource(libLocal, { providerOverride: 'gdrive' }),
    true,
  );

  const attachValidity = () => {
    for (const el of h.document.querySelectorAll('input')) {
      el.checkValidity = () => true;
      el.reportValidity = () => true;
    }
  };
  const coverJobPosts = () => h.requests.filter((r) => r.method === 'POST' && r.pathname === '/admin/api/cover-jobs');
  const maintJobPosts = () => h.requests.filter((r) => r.method === 'POST' && r.pathname === '/admin/api/maintenance-jobs');

  const ctrl = h.MA.admin.createLibraryActionController({
    allLibs,
    navigateOnTaskStart: false,
  });

  // 2. Admin cover modal for pure gdrive & local+gdrive union: #cover-all unchecked, limit=5 enabled, confirm required
  for (const targetLib of [libGdrive, libUnion]) {
    const before = coverJobPosts().length;
    ctrl.openCoverModal(targetLib.id);
    attachValidity();
    const allCb = h.assertNodePresent('#cover-all');
    const limitInput = h.assertNodePresent('#cover-limit');
    assert.equal(allCb.checked, false, `${targetLib.id}: #cover-all must default unchecked`);
    assert.equal(limitInput.value, '5', `${targetLib.id}: #cover-limit must default to 5`);
    assert.equal(limitInput.disabled, false, `${targetLib.id}: #cover-limit must be enabled`);

    // Cancel confirmation -> 0 POST /admin/api/cover-jobs
    await h.click('#cover-start');
    await h.flushMicrotasks();
    h.assertNodePresent('#confirm-ok-btn', `${targetLib.id}: cloud traffic confirmation modal must open`);
    await h.click('#confirm-cancel-btn');
    await h.settle();
    assert.equal(coverJobPosts().length, before, `${targetLib.id}: canceling confirm must not post cover-jobs`);

    // Accept confirmation -> POST /admin/api/cover-jobs with all:false, limit:5
    await h.click('#cover-start');
    await h.flushMicrotasks();
    h.assertNodePresent('#confirm-ok-btn');
    await h.click('#confirm-ok-btn');
    await h.settle();
    const posts = coverJobPosts();
    assert.equal(posts.length, before + 1, `${targetLib.id}: confirming must post cover-jobs`);
    assert.equal(posts[posts.length - 1].body.libraryId, targetLib.id);
    assert.equal(posts[posts.length - 1].body.all, false);
    assert.equal(posts[posts.length - 1].body.limit, 5);
  }

  // 3. Admin cover modal for pure local: #cover-all checked, #cover-limit disabled, zero confirm modal
  {
    const before = coverJobPosts().length;
    ctrl.openCoverModal(libLocal.id);
    attachValidity();
    assert.equal(h.assertNodePresent('#cover-all').checked, true, 'local: #cover-all must default checked');
    assert.equal(h.assertNodePresent('#cover-limit').disabled, true, 'local: #cover-limit must be disabled');
    await h.click('#cover-start');
    await h.settle();
    h.assertNodeAbsent('#confirm-ok-btn', 'local: must NOT open cloud traffic confirmation modal');
    const posts = coverJobPosts();
    assert.equal(posts.length, before + 1);
    assert.equal(posts[posts.length - 1].body.all, true);
    assert.equal(posts[posts.length - 1].body.limit, 0);
  }

  // 4. Series detail batch cover modal (20-detail-series.js): gdrive & local+gdrive require confirmation; local skips it
  for (const targetLib of [libGdrive, libUnion]) {
    const before = maintJobPosts().length;
    h.MA.shelf.openBatchMaintModal({
      operation: 'batch_book_covers',
      targetType: 'series',
      targetId: `ser-${targetLib.id}`,
      targetName: `Series ${targetLib.name}`,
      library: targetLib,
      libByID: libMap,
    });
    await h.click('#bm-job-start');
    await h.flushMicrotasks();
    h.assertNodePresent('#confirm-ok-btn', `batch_book_covers ${targetLib.id}: must require cloud confirm`);
    await h.click('#confirm-cancel-btn');
    await h.settle();
    assert.equal(maintJobPosts().length, before, `batch_book_covers ${targetLib.id}: cancel must block POST`);

    await h.click('#bm-job-start');
    await h.flushMicrotasks();
    await h.click('#confirm-ok-btn');
    await h.settle();
    assert.equal(maintJobPosts().length, before + 1, `batch_book_covers ${targetLib.id}: confirm must POST`);
  }

  {
    const before = maintJobPosts().length;
    h.MA.shelf.openBatchMaintModal({
      operation: 'batch_book_covers',
      targetType: 'series',
      targetId: 'ser-local',
      targetName: 'Local Series',
      library: libLocal,
      libByID: libMap,
    });
    await h.click('#bm-job-start');
    await h.settle();
    h.assertNodeAbsent('#confirm-ok-btn', 'batch_book_covers local: must skip cloud confirmation');
    assert.equal(maintJobPosts().length, before + 1);
  }
});

// ============================================================================
// S16-F01(P1): Multi-tenant library revocation clears protected DOM on visibility / bfcache
// ============================================================================

test('S16-F01(P1): library revocation on visibilitychange and bfcache pageshow clears protected shelf DOM and refetches', async (t) => {
  // 1. Sub-account authorizedLibrariesCount 2 -> 1 on visibilitychange
  let authStatusA = {
    claimed: true,
    authenticated: true,
    userId: 'u-sub-a',
    username: 'sub_a',
    role: 'user',
    isAdmin: false,
    allowNsfw: false,
    showNsfw: false,
    allLibraries: false,
    authorizedLibrariesCount: 2,
    hasHiddenLibraries: false,
  };
  let seriesTitleA = 'Revoked Library Title';
  let seriesCallsA = 0;

  const hA = await bootSpaHarness({
    url: '/libraries',
    auth: authStatusA,
    onApi: (req) => {
      if (req.pathname === '/admin/api/auth/status') return { ...authStatusA };
      if (req.pathname === '/api/v1/libraries') {
        return authStatusA.authorizedLibrariesCount >= 2
          ? [{ id: 'lib-1', name: 'Shelf 1', providerType: 'local', enabled: true }, { id: 'lib-2', name: 'Shelf 2', providerType: 'local', enabled: true }]
          : [{ id: 'lib-1', name: 'Shelf 1', providerType: 'local', enabled: true }];
      }
      if (req.pathname === '/api/v1/series') {
        seriesCallsA += 1;
        return {
          content: [{ id: `ser-${seriesCallsA}`, libraryId: 'lib-1', name: seriesTitleA, booksCount: 1, metadata: { title: seriesTitleA } }],
          totalElements: 1,
          totalPages: 1,
          number: 0,
          size: 36,
        };
      }
      return undefined;
    },
  });
  t.after(() => hA.dispose());

  // Unit contract checks for hasAuthScopeChanged (minimal stubs must not false-trigger)
  assert.equal(hA.MA.core.hasAuthScopeChanged({ userId: 'u1', isAdmin: false }, { userId: 'u1', isAdmin: false }), false);
  assert.equal(
    hA.MA.core.hasAuthScopeChanged({ authorizedLibrariesCount: 2 }, { authorizedLibrariesCount: 1 }),
    true,
  );
  assert.equal(
    hA.MA.core.hasAuthScopeChanged({ allLibraries: true }, { allLibraries: false }),
    true,
  );
  assert.equal(
    hA.MA.core.hasAuthScopeChanged({ hasHiddenLibraries: false }, { hasHiddenLibraries: true }),
    true,
  );
  assert.equal(
    hA.MA.core.hasAuthScopeChanged({ canMount: true }, { canMount: false }),
    true,
  );

  assert.ok(hA.assertNodePresent('#page-content').textContent.includes('Revoked Library Title'));
  const prevCoverVerA = hA.MA.state.coverVer;
  const callsBeforeVis = seriesCallsA;

  // Admin revokes one library -> count drops 2 -> 1
  authStatusA = { ...authStatusA, authorizedLibrariesCount: 1 };
  seriesTitleA = 'Authorized Remaining Title';
  await hA.advanceTime(6000);
  hA.document.hidden = false;
  hA.document.visibilityState = 'visible';
  hA.document.dispatchEvent(new DomEvent('visibilitychange', { bubbles: false }));
  await hA.settle();

  assert.ok(hA.MA.state.coverVer > prevCoverVerA, 'visibilitychange revocation must bump coverVer');
  assert.ok(seriesCallsA > callsBeforeVis, 'visibilitychange revocation must re-fetch /api/v1/series');
  const htmlAfterVis = hA.assertNodePresent('#page-content').textContent;
  assert.equal(htmlAfterVis.includes('Revoked Library Title'), false, 'old revoked shelf DOM must be cleared');
  assert.ok(htmlAfterVis.includes('Authorized Remaining Title'), 'new scoped shelf must be rendered');

  // 2. Sub-account allLibraries true -> false on bfcache pageshow (persisted: true)
  let authStatusB = {
    claimed: true,
    authenticated: true,
    userId: 'u-sub-b',
    username: 'sub_b',
    role: 'user',
    isAdmin: false,
    allowNsfw: false,
    showNsfw: false,
    allLibraries: true,
    authorizedLibrariesCount: 2,
    hasHiddenLibraries: false,
  };
  let seriesTitleB = 'Unrestricted All-Lib Title';
  let seriesCallsB = 0;

  const hB = await bootSpaHarness({
    url: '/libraries',
    auth: authStatusB,
    onApi: (req) => {
      if (req.pathname === '/admin/api/auth/status') return { ...authStatusB };
      if (req.pathname === '/api/v1/libraries') {
        return [{ id: 'lib-1', name: 'Shelf 1', providerType: 'local', enabled: true }];
      }
      if (req.pathname === '/api/v1/series') {
        seriesCallsB += 1;
        return {
          content: [{ id: `ser-b-${seriesCallsB}`, libraryId: 'lib-1', name: seriesTitleB, booksCount: 1, metadata: { title: seriesTitleB } }],
          totalElements: 1,
          totalPages: 1,
          number: 0,
          size: 36,
        };
      }
      return undefined;
    },
  });
  t.after(() => hB.dispose());

  assert.ok(hB.assertNodePresent('#page-content').textContent.includes('Unrestricted All-Lib Title'));
  const prevCoverVerB = hB.MA.state.coverVer;
  const callsBeforeBfc = seriesCallsB;

  authStatusB = { ...authStatusB, allLibraries: false };
  seriesTitleB = 'Restricted Scoped Title';
  hB.window.dispatchEvent(new DomEvent('pageshow', { bubbles: false, persisted: true }));
  await hB.settle();

  assert.ok(hB.MA.state.coverVer > prevCoverVerB, 'bfcache allLibraries revocation must bump coverVer');
  assert.ok(seriesCallsB > callsBeforeBfc, 'bfcache allLibraries revocation must re-fetch /api/v1/series');
  const htmlAfterBfc = hB.assertNodePresent('#page-content').textContent;
  assert.equal(htmlAfterBfc.includes('Unrestricted All-Lib Title'), false, 'old all-lib shelf DOM must be cleared');
  assert.ok(htmlAfterBfc.includes('Restricted Scoped Title'), 'new restricted shelf must be rendered');

  // 3. Foreground route() navigation to /account after library swap (allLibraries true -> false, count 1 -> 1)
  // must immediately invalidate cached state.libraries and bump coverVer so returning to /libraries re-fetches!
  let authStatusC = {
    claimed: true,
    authenticated: true,
    userId: 'u-sub-c',
    username: 'sub_c',
    role: 'user',
    isAdmin: false,
    allowNsfw: false,
    showNsfw: false,
    allLibraries: true,
    authorizedLibrariesCount: 1,
    hasHiddenLibraries: false,
  };
  let libsCallsC = 0;

  const hC = await bootSpaHarness({
    url: '/libraries',
    auth: authStatusC,
    onApi: (req) => {
      if (req.pathname === '/admin/api/auth/status') return { ...authStatusC };
      if (req.pathname === '/api/v1/libraries') {
        libsCallsC += 1;
        return authStatusC.allLibraries
          ? [{ id: 'lib-old', name: 'Revoked Old Lib', providerType: 'local', enabled: true }]
          : [{ id: 'lib-new', name: 'Scoped New Lib', providerType: 'local', enabled: true }];
      }
      if (req.pathname === '/api/v1/series') {
        return { content: [], totalElements: 0, totalPages: 0, number: 0, size: 36 };
      }
      return undefined;
    },
  });
  t.after(() => hC.dispose());

  assert.equal(hC.MA.state.libraries[0].id, 'lib-old');
  const prevCoverVerC = hC.MA.state.coverVer;
  const libsBeforeNav = libsCallsC;

  // Admin flips allLibraries: true -> false (count remains 1); user navigates in foreground to /account then back to /libraries.
  authStatusC = { ...authStatusC, allLibraries: false };
  await hC.navigateTo('/account');
  assert.ok(hC.MA.state.coverVer > prevCoverVerC, 'foreground route(/account) revocation must bump coverVer');
  assert.equal(hC.MA.state.libraries.length, 0, 'foreground route(/account) revocation must flush stale state.libraries');

  await hC.navigateTo('/libraries');
  assert.ok(libsCallsC > libsBeforeNav, 'returning to /libraries after scope change must re-fetch /api/v1/libraries');
  assert.equal(hC.MA.state.libraries[0].id, 'lib-new', 're-fetched libraries must reflect revoked/swapped scope');
});
