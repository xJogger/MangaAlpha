const assert = require('node:assert/strict');
const { readFileSync } = require('node:fs');
const { test } = require('node:test');
const vm = require('node:vm');
const { readAppJSSource, extractAppJSSlice, createHtmlHelpers } = require('./ui-bundle.cjs');

const source = readAppJSSource();

function extractSlice(startMarker, endMarker) {
  return extractAppJSSlice(startMarker, endMarker, source);
}

const helpersSource = [
  extractSlice('  function posterSkeletonHTML(', '  // --- Setup & Login Views ---'),
  extractSlice('  function renderHome(', '  // --- Series Detail View (/series/:id) ---'),
].join('\n');

const apiSource = extractSlice('  async function api(url, opts = {}) {', '  let modalScroll = null;');

function extractTagInnerHTML(html, openEndIndex, tagName) {
  const openTag = new RegExp(`<${tagName}\\b[^>]*>`, 'gi');
  const closeTag = new RegExp(`</${tagName}>`, 'gi');
  let depth = 1;
  let idx = openEndIndex;
  while (depth > 0 && idx < html.length) {
    openTag.lastIndex = idx;
    closeTag.lastIndex = idx;
    const nextOpen = openTag.exec(html);
    const nextClose = closeTag.exec(html);
    if (!nextClose) return html.slice(openEndIndex);
    if (nextOpen && nextOpen.index < nextClose.index) {
      depth += 1;
      idx = nextOpen.index + nextOpen[0].length;
    } else {
      depth -= 1;
      if (depth === 0) return html.slice(openEndIndex, nextClose.index);
      idx = nextClose.index + nextClose[0].length;
    }
  }
  return '';
}

function createFakeElement(id = '', ownerDoc = null) {
  const el = {
    id,
    className: '',
    disabled: false,
    checked: false,
    value: '',
    isConnected: true,
    _ownerDoc: ownerDoc,
    _attrs: new Map(),
    _ownedIds: new Set(),
    _buttons: [],
    _rectTop: 1200,
    _html: '',
    setAttribute(k, v) { this._attrs.set(k, String(v)); },
    getAttribute(k) { return this._attrs.has(k) ? this._attrs.get(k) : null; },
    remove() {
      this.isConnected = false;
      if (this._ownerDoc) {
        this._ownerDoc._elements.delete(this.id);
        for (const cid of this._ownedIds) this._ownerDoc._elements.delete(cid);
      }
      this._ownedIds.clear();
    },
    insertAdjacentHTML(_pos, html) {
      this._html += html;
    },
    getBoundingClientRect() {
      return { top: this._rectTop, bottom: this._rectTop + 150 };
    },
    querySelector(sel) {
      if (sel === 'button') return this._buttons[0] || null;
      return null;
    },
    querySelectorAll(sel) {
      if (sel !== '[data-series-id]') return [];
      if (this._cardsHTML !== this.innerHTML) {
        this._cardsHTML = this.innerHTML;
        this._cards = Array.from(this.innerHTML.matchAll(/data-series-id="([^"]+)"/g), (m, index) => ({
          getAttribute: () => m[1],
          getBoundingClientRect: () => {
            const top = 100 + index * 180 - (this._ownerDoc._window?.scrollY || 0);
            return { top, bottom: top + 150 };
          },
        }));
      }
      return this._cards;
    },
  };
  Object.defineProperty(el, 'innerHTML', {
    get() { return this._html; },
    set(val) {
      const next = String(val);
      if (this._ownerDoc) {
        for (const cid of this._ownedIds) {
          const oldChild = this._ownerDoc._elements.get(cid);
          if (oldChild) oldChild.isConnected = false;
          this._ownerDoc._elements.delete(cid);
        }
      }
      this._ownedIds.clear();
      this._html = next;
      this._buttons = [];

      const btnRe = /<button\b([^>]*)>([\s\S]*?)<\/button>/gi;
      for (const m of next.matchAll(btnRe)) {
        const attrs = m[1] || '';
        const idMatch = attrs.match(/(?:^|\s)id="([^"]+)"/i);
        const btn = createFakeElement(idMatch ? idMatch[1] : '', this._ownerDoc);
        btn.textContent = m[2];
        this._buttons.push(btn);
        if (btn.id && this._ownerDoc) {
          this._ownerDoc._elements.set(btn.id, btn);
          this._ownedIds.add(btn.id);
        }
      }

      if (this._ownerDoc) {
        const tagWithIdRe = /<([a-z0-9-]+)\b([^>]*?\sid="([^"]+)"[^>]*)>/gi;
        for (const m of next.matchAll(tagWithIdRe)) {
          const tagName = m[1];
          const cid = m[3];
          if (tagName.toLowerCase() === 'button') continue;
          const child = createFakeElement(cid, this._ownerDoc);
          const value = m[2].match(/\bvalue="([^"]*)"/i);
          if (value) child.value = value[1];
          const clsMatch = m[2].match(/\bclass="([^"]*)"/i);
          if (clsMatch) child.className = clsMatch[1];
          for (const am of m[2].matchAll(/\b(data-[a-z0-9-]+)="([^"]*)"/gi)) {
            child._attrs.set(am[1], am[2]);
          }
          child._html = extractTagInnerHTML(next, m.index + m[0].length, tagName);
          this._ownerDoc._elements.set(cid, child);
          this._ownedIds.add(cid);
        }
      }
    },
  });
  return el;
}

function createShelfHarness({
  search = '',
  infinite = true,
  pageSize = 2,
  displayPrefs = {},
  withObserver = true,
  userId = 'u1',
  apiHandler,
}) {
  const elements = new Map();
  const doc = {
    title: '',
    _elements: elements,
    documentElement: { clientHeight: 900 },
    getElementById(id) { return elements.get(id) || null; },
  };
  const rootEl = createFakeElement('app-root', doc);
  elements.set('page-content', createFakeElement('page-content', doc));

  const observers = [];
  const replacedURLs = [];
  const navigated = [];

  class FakeIntersectionObserver {
    constructor(cb, opts) {
      this.cb = cb;
      this.opts = opts;
      this.observed = [];
      this.disconnected = false;
      observers.push(this);
    }
    observe(target) { this.observed.push(target); }
    unobserve(target) {
      this.observed = this.observed.filter((t) => t !== target);
      this.unobserved = (this.unobserved || []).concat([target]);
    }
    disconnect() { this.disconnected = true; }
    trigger(isIntersecting = true) {
      if (!this.disconnected) this.cb([{ isIntersecting }]);
    }
  }

  const localStore = new Map();
  const win = {
    innerHeight: 900,
    scrollX: 0,
    scrollY: 0,
    scrollToCalls: [],
    events: new Map(),
    addEventListener(type, listener) { this.events.set(type, listener); },
    removeEventListener(type, listener) { if (this.events.get(type) === listener) this.events.delete(type); },
    scrollTo(opts, y) {
      this.scrollToCalls.push(opts);
      if (typeof opts === 'number') this.scrollX = opts;
      this.scrollY = typeof opts === 'object' ? opts.top : y;
    },
    requestAnimationFrame(fn) { return setTimeout(fn, 0); },
    matchMedia() { return { matches: false }; },
  };
  doc._window = win;
  if (withObserver) win.IntersectionObserver = FakeIntersectionObserver;

  const ctx = vm.createContext({
    URLSearchParams,
    Set,
    Promise,
    Number,
    String,
    Boolean,
    Math,
    setTimeout,
    clearTimeout,
    document: doc,
    window: win,
    location: { pathname: '/libraries/lib1', search },
    history: {
      state: null,
      replaceState(nextState, _title, url) {
        this.state = nextState;
        if (url === undefined) return;
        replacedURLs.push(url);
        const qIdx = url.indexOf('?');
        ctx.location.search = qIdx >= 0 ? url.slice(qIdx) : '';
      },
    },
    localStorage: {
      getItem: (k) => (localStore.has(k) ? localStore.get(k) : null),
      setItem: (k, v) => localStore.set(k, String(v)),
    },
    AbortController,
    isAbortError(err) {
      return Boolean(err && (err.name === 'AbortError' || err.code === 20));
    },
    state: {
      libraries: [],
      coverVer: 1,
      auth: { authenticated: true, userId },
      shelfObserver: null,
      shelfAbort: null,
    },
    routeSeq: 1,
    teardownShelfObserver() {
      ctx.state.shelfResizeCleanup?.();
      ctx.state.shelfResizeCleanup = null;
      if (ctx.state.shelfObserver) {
        ctx.state.shelfObserver.disconnect();
        ctx.state.shelfObserver = null;
      }
      if (ctx.state.shelfAbort) {
        ctx.state.shelfAbort.abort();
        ctx.state.shelfAbort = null;
      }
    },
    displayPref(name) {
      if (Object.prototype.hasOwnProperty.call(displayPrefs, name)) return displayPrefs[name];
      if (name === 'shelfInfiniteScroll') return infinite;
      if (name === 'shelfPageSize') return pageSize;
      return 8;
    },
    mergedWorks: () => false,
    isAdminUser: () => true,
    providerLabel: (p) => (p === 'local' ? '本地 / SMB' : '115 网盘'),
    librarySourceText: (id) => {
      const lib = ctx.state.libraries.find((l) => l.id === id);
      return lib ? `${lib.name} · 115 网盘` : '';
    },
    seriesCardHTML(s, libraryID) {
      const src = !libraryID ? ctx.librarySourceText(s.libraryId) : '';
      return `<a class="poster-card" data-id="${s.id}" data-series-id="${s.id}">${s.name}${src ? `<div class="poster-source">${src}</div>` : ''}</a>`;
    },
    renderShell(_nav, html) {
      const clientWidth = doc.getElementById('page-content')?.clientWidth;
      rootEl.innerHTML = `<main id="page-content">${html}</main>`;
      const pc = doc.getElementById('page-content');
      assert.ok(pc);
      pc.clientWidth = clientWidth;
      for (const id of ['f-q', 'f-sort', 'f-read', 'f-scrape', 'f-oneshot', 'f-status', 'f-genre', 'f-tag', 'f-pub', 'f-author', 'f-merge-bgm', 'f-reset', 'filter-form']) {
        if (!elements.has(id)) elements.set(id, createFakeElement(id, doc));
      }
    },
    navigate(url) { navigated.push(url); },
    esc: (v) => (v == null ? '' : String(v)),
    api: apiHandler,
  });
  if (withObserver) ctx.IntersectionObserver = FakeIntersectionObserver;

  vm.runInContext(helpersSource, ctx);
  return { ctx, doc, win, observers, replacedURLs, navigated };
}

function createApiHarness({ status, body, onJson }) {
  const navigated = [];
  const routed = [];
  const ctx = vm.createContext({
    state: { auth: { authenticated: true, userId: 'u1' } },
    location: { pathname: '/libraries', search: '' },
    navigate: (url) => navigated.push(url),
    route: () => routed.push(true),
    fetch: async () => ({
      status,
      ok: status >= 200 && status < 300,
      headers: { get: () => 'application/json' },
      clone() { return this; },
      async json() {
        if (onJson) onJson();
        return body;
      },
      async text() { return ''; },
    }),
  });
  vm.runInContext(apiSource, ctx);
  return { ctx, navigated, routed };
}

test('initial library load error removes skeleton and reveals retry UI', async () => {
  let attempt = 0;
  const h = createShelfHarness({
    apiHandler: async (path) => {
      if (path === '/api/v1/libraries') return [{ id: 'lib1', name: '主库', providerType: '115' }];
      if (path.startsWith('/api/v1/series')) {
        attempt += 1;
        if (attempt === 1) throw new Error('network down');
        return { content: [{ id: 's1', libraryId: 'lib1', name: 'Work 1' }], totalElements: 1, totalPages: 1 };
      }
      return [];
    },
  });

  await h.ctx.renderLibraries('');
  assert.equal(h.doc.getElementById('library-skeleton'), null);
  const status = h.doc.getElementById('library-list-status');
  assert.ok(status);
  assert.ok(!status.className.includes('visually-hidden'));
  assert.match(status.innerHTML, /列表加载失败：network down/);
  const retryBtn = status.querySelector('button');
  assert.ok(retryBtn);

  await retryBtn.onclick();
  assert.match(h.doc.getElementById('library-cards').innerHTML, /Work 1/);
});

test('infinite scroll resets stale ?page=N to page 0 and strips URL param', async () => {
  const requestedPages = [];
  const h = createShelfHarness({
    search: '?page=3&sort=createdDate,desc',
    infinite: true,
    pageSize: 2,
    apiHandler: async (path) => {
      if (path === '/api/v1/libraries') return [{ id: 'lib1', name: '主库', providerType: '115' }];
      if (path.startsWith('/api/v1/series')) {
        const u = new URL(path, 'http://test.invalid');
        const p = Number(u.searchParams.get('page'));
        requestedPages.push(p);
        return {
          content: [{ id: `s_${p}_1`, libraryId: 'lib1', name: `Work ${p}-1` }],
          totalElements: 2,
          totalPages: 2,
        };
      }
      return [];
    },
  });

  await h.ctx.renderLibraries('');
  assert.equal(requestedPages[0], 0);
  assert.deepEqual(h.replacedURLs, ['/libraries?sort=createdDate%2Cdesc']);
});

test('infinite scroll continues when sentinel remains near viewport and stops on error', async () => {
  let failPage2 = true;
  const requestedPages = [];
  const h = createShelfHarness({
    infinite: true,
    pageSize: 2,
    apiHandler: async (path) => {
      if (path === '/api/v1/libraries') return [];
      if (path.startsWith('/api/v1/series')) {
        const u = new URL(path, 'http://test.invalid');
        const p = Number(u.searchParams.get('page'));
        requestedPages.push(p);
        if (p === 0) return { content: [{ id: 's1', name: 'S1' }, { id: 's2', name: 'S2' }], totalElements: 5, totalPages: 3 };
        if (p === 1) return { content: [{ id: 's2', name: 'S2' }, { id: 's3', name: 'S3' }], totalElements: 5, totalPages: 3 };
        if (p === 2 && failPage2) throw new Error('timeout');
        return { content: [{ id: 's4', name: 'S4' }, { id: 's5', name: 'S5' }], totalElements: 5, totalPages: 3 };
      }
      return [];
    },
  });

  await h.ctx.renderLibraries('lib1');
  const sentinel = h.doc.getElementById('shelf-sentinel');
  sentinel._rectTop = 400; // still inside viewport + 800px even after page 1 appends
  assert.equal(h.observers.length, 1);
  h.observers[0].trigger(true);

  await new Promise((r) => setTimeout(r, 40));
  assert.deepEqual(requestedPages, [0, 1, 2]);
  // Deduplicated s2 -> cards in grid are s1, s2, s3
  const cardsHTML = h.doc.getElementById('library-cards').innerHTML;
  assert.equal(cardsHTML.match(/class="poster-card"/g).length, 3);
  const status = h.doc.getElementById('shelf-load-status');
  assert.match(status.innerHTML, /加载失败：timeout/);

  // While the error banner is up the sentinel must stay paused: a stray
  // intersection must not silently re-fire the failing request.
  assert.deepEqual(h.observers[0].unobserved, [sentinel]);
  h.observers[0].trigger(true);
  await new Promise((r) => setTimeout(r, 20));
  assert.deepEqual(requestedPages, [0, 1, 2]);

  // Retry succeeds and reaches completion
  failPage2 = false;
  status.querySelector('button').onclick();
  await new Promise((r) => setTimeout(r, 20));
  assert.deepEqual(requestedPages, [0, 1, 2, 2]);
  assert.match(status.innerHTML, /已加载全部 <strong>5<\/strong> 部作品/);
  assert.equal(h.observers[0].disconnected, true);
});

test('fallback load-more button stays interactive across multiple pages without IntersectionObserver', async () => {
  const h = createShelfHarness({
    infinite: true,
    pageSize: 1,
    withObserver: false,
    apiHandler: async (path) => {
      if (path === '/api/v1/libraries') return [];
      if (path.startsWith('/api/v1/series')) {
        const p = Number(new URL(path, 'http://test.invalid').searchParams.get('page'));
        return { content: [{ id: `s${p}`, name: `S${p}` }], totalElements: 3, totalPages: 3 };
      }
      return [];
    },
  });

  await h.ctx.renderLibraries('lib1');
  assert.equal(h.observers.length, 0);
  const btn1 = h.doc.getElementById('shelf-load-more');
  assert.ok(btn1);
  await btn1.onclick();

  // Button must still be present for page 2
  const btn2 = h.doc.getElementById('shelf-load-more');
  assert.ok(btn2);
  await btn2.onclick();

  assert.equal(h.doc.getElementById('shelf-load-more'), null);
  assert.match(h.doc.getElementById('shelf-load-status').innerHTML, /已加载全部 <strong>3<\/strong> 部作品/);
});

test('renderHome waits for libraries before rendering card sources', async () => {
  let resolveLibs;
  const h = createShelfHarness({
    apiHandler: (path) => {
      if (path === '/api/v1/libraries') {
        return new Promise((r) => { resolveLibs = r; });
      }
      if (path.startsWith('/api/v1/series')) {
        return Promise.resolve({ content: [{ id: 's1', libraryId: 'lib1', name: 'Series A' }] });
      }
      return Promise.resolve({ content: [] });
    },
  });

  h.ctx.renderHome();
  await new Promise((r) => setTimeout(r, 15));
  // home-updated has not overwritten skeleton yet because libraries are still resolving
  assert.match(h.doc.getElementById('home-updated').innerHTML, /poster-card-skeleton/);

  resolveLibs([{ id: 'lib1', name: '主库', providerType: '115' }]);
  await new Promise((r) => setTimeout(r, 15));
  assert.equal(h.doc.getElementById('home-libs').innerHTML, '');
  assert.doesNotMatch(h.doc.getElementById('page-content').innerHTML, /browse-head|继续上次的阅读进度|正在读取书库|lib-strip|全部书库/);
  assert.match(h.doc.getElementById('home-updated').innerHTML, /主库 · 115 网盘/);
  assert.match(h.doc.getElementById('home-added').innerHTML, /主库 · 115 网盘/);
});

test('renderHome skips skeletons and API calls for sections set to 0 and renders fallback card when all three are 0', async () => {
  const calls1 = [];
  const hPartial = createShelfHarness({
    displayPrefs: { homeContinueSize: 0, homeUpdatedSize: 0, homeAddedSize: 12 },
    apiHandler: async (path) => {
      calls1.push(path);
      if (path === '/api/v1/libraries') return [{ id: 'lib1', name: '主库', providerType: '115' }];
      if (path.startsWith('/api/v1/series')) return { content: [{ id: 's1', libraryId: 'lib1', name: 'Added Only' }] };
      return { content: [] };
    },
  });

  hPartial.ctx.renderHome();
  assert.equal(hPartial.doc.getElementById('home-updated').innerHTML, '');
  assert.doesNotMatch(hPartial.doc.getElementById('page-content').innerHTML, /poster-card-skeleton|正在读取书库|browse-head/);
  await new Promise((r) => setTimeout(r, 15));
  assert.ok(!calls1.some((u) => u.includes('/admin/api/bookshelf/continue-reading')));
  assert.ok(!calls1.some((u) => u.includes('sort=lastModifiedDate,desc')));
  assert.deepEqual(
    calls1.filter((u) => u.startsWith('/api/v1/series')),
    ['/api/v1/series?sort=createdDate,desc&size=22'],
  );
  assert.equal(hPartial.doc.getElementById('home-libs').innerHTML, '');
  assert.match(hPartial.doc.getElementById('home-added').innerHTML, /Added Only/);
  assert.equal(hPartial.doc.getElementById('home-empty').innerHTML, '');

  const callsAllZero = [];
  const hAllZero = createShelfHarness({
    displayPrefs: { homeContinueSize: 0, homeUpdatedSize: 0, homeAddedSize: 0 },
    apiHandler: async (path) => {
      callsAllZero.push(path);
      if (path === '/api/v1/libraries') return [{ id: 'lib1', name: '主库', providerType: '115' }];
      return { content: [] };
    },
  });

  hAllZero.ctx.renderHome();
  assert.equal(hAllZero.doc.getElementById('home-updated').innerHTML, '');
  await new Promise((r) => setTimeout(r, 15));
  assert.deepEqual(callsAllZero, ['/api/v1/libraries']);
  assert.equal(hAllZero.doc.getElementById('home-libs').innerHTML, '');
  const emptyHTML = hAllZero.doc.getElementById('home-empty').innerHTML;
  assert.match(emptyHTML, /首页展示板块已全部关闭/);
  assert.match(emptyHTML, /href="\/libraries"[^>]*>浏览书库<\/a>/);
  assert.match(emptyHTML, /href="\/account"[^>]*>账号设置<\/a>/);

  // Zero-library state keeps recovery card instead of "all sections disabled" card
  const hNoLibs = createShelfHarness({
    displayPrefs: { homeContinueSize: 0, homeUpdatedSize: 0, homeAddedSize: 0 },
    apiHandler: async (path) => {
      if (path === '/api/v1/libraries') return [];
      return { content: [] };
    },
  });
  hNoLibs.ctx.renderHome();
  await new Promise((r) => setTimeout(r, 15));
  assert.match(hNoLibs.doc.getElementById('home-libs').innerHTML, /欢迎来到 MangaAlpha 书架/);
  assert.equal(hNoLibs.doc.getElementById('home-empty').innerHTML, '');
});

test('random roaming falls back to pagination so no work is silently dropped', async () => {
  const requestedPages = [];
  const h = createShelfHarness({
    search: '?sort=random&page=2',
    infinite: true,
    pageSize: 2,
    apiHandler: async (path) => {
      if (path === '/api/v1/libraries') return [];
      if (path.startsWith('/api/v1/series')) {
        const p = Number(new URL(path, 'http://test.invalid').searchParams.get('page'));
        requestedPages.push(p);
        return { content: [{ id: `s${p}`, name: `S${p}` }], totalElements: 10, totalPages: 5 };
      }
      return [];
    },
  });

  await h.ctx.renderLibraries('lib1');
  assert.deepEqual(requestedPages, [2]);
  // No sentinel, no appended pages: plain pagination and no URL rewriting.
  assert.equal(h.doc.getElementById('shelf-sentinel'), null);
  assert.equal(h.doc.getElementById('shelf-load-status'), null);
  assert.equal(h.doc.getElementById('library-cards').getAttribute('data-user-id'), 'u1');
  assert.ok(h.doc.getElementById('pg-prev'));
  assert.ok(h.doc.getElementById('pg-next'));
  assert.deepEqual(h.replacedURLs, []);
  h.doc.getElementById('pg-next').onclick();
  assert.equal(h.navigated.length, 1);
  assert.match(h.navigated[0], /sort=random/);
  assert.match(h.navigated[0], /page=3/);
});

test('cards rendered for another account are never reused after a cross-tab switch', async () => {
  const h = createShelfHarness({
    apiHandler: async (path) => {
      if (path === '/api/v1/libraries') return [{ id: 'lib1', name: '主库', providerType: '115' }];
      if (path.startsWith('/api/v1/series')) {
        return { content: [{ id: 's1', libraryId: 'lib1', name: 'Work 1' }], totalElements: 1, totalPages: 1 };
      }
      return [];
    },
  });
  await h.ctx.renderLibraries('lib1');
  const cards = h.doc.getElementById('library-cards');
  assert.equal(cards.getAttribute('data-user-id'), 'u1');
  assert.match(cards.innerHTML, /Work 1/);

  // A sibling tab switched to another account: refresh must not clone u1 cards.
  h.ctx.state.auth.userId = 'u2';
  let resolveApi;
  h.ctx.api = () => new Promise((r) => { resolveApi = r; });
  h.ctx.renderLibraries('lib1');
  await new Promise((r) => setTimeout(r, 10));
  assert.equal(h.doc.getElementById('library-updating'), null);
  assert.ok(h.doc.getElementById('library-skeleton'));
  resolveApi([]);
});

test('same-account refresh keeps the previous cards as a stale preview', async () => {
  const h = createShelfHarness({
    apiHandler: async (path) => {
      if (path === '/api/v1/libraries') return [{ id: 'lib1', name: '主库', providerType: '115' }];
      if (path.startsWith('/api/v1/series')) {
        return { content: [{ id: 's1', libraryId: 'lib1', name: 'Work 1' }], totalElements: 1, totalPages: 1 };
      }
      return [];
    },
  });
  await h.ctx.renderLibraries('lib1');
  let resolveApi;
  h.ctx.api = () => new Promise((r) => { resolveApi = r; });
  h.ctx.renderLibraries('lib1');
  await new Promise((r) => setTimeout(r, 10));
  const stale = h.doc.getElementById('library-updating');
  assert.ok(stale);
  assert.equal(stale.getAttribute('data-user-id'), 'u1');
  assert.match(stale.innerHTML, /Work 1/);
  assert.equal(h.doc.getElementById('library-skeleton'), null);
  resolveApi([]);
});

test('route teardown aborts the in-flight shelf request', async () => {
  const h = createShelfHarness({ apiHandler: () => new Promise(() => {}) });
  h.ctx.renderLibraries('lib1');
  await new Promise((r) => setTimeout(r, 5));
  const controller = h.ctx.state.shelfAbort;
  assert.ok(controller);
  assert.equal(controller.signal.aborted, false);
  h.ctx.teardownShelfObserver();
  assert.equal(controller.signal.aborted, true);
  assert.equal(h.ctx.state.shelfAbort, null);
});

test('out-of-range page renders the empty state without dangling pagination bindings', async () => {
  const h = createShelfHarness({
    search: '?page=9',
    infinite: false,
    apiHandler: async (path) => {
      if (path === '/api/v1/libraries') return [];
      if (path.startsWith('/api/v1/series')) return { content: [], totalElements: 5, totalPages: 2 };
      return [];
    },
  });
  await h.ctx.renderLibraries('lib1');
  assert.equal(h.doc.getElementById('pg-prev'), null);
  assert.equal(h.doc.getElementById('pg-next'), null);
  const reset = h.doc.getElementById('empty-reset');
  assert.ok(reset);
  reset.onclick();
  assert.deepEqual(h.navigated, ['/libraries/lib1']);
});

test('applied filter chips use the multi-source match wording', () => {
  const h = createShelfHarness({ apiHandler: async () => [] });
  const html = h.ctx.filterChipsHTML(new URLSearchParams('scrape_status=unmatched'));
  assert.match(html, /匹配<strong>未匹配<\/strong>/);
  assert.doesNotMatch(html, /自动未命中/);
});

test('shelf merge toggle keeps the mainline hint and tooltip', () => {
  assert.match(source, /title="仅网页书架生效，第三方客户端仍独立展示，不改卷列表与阅读进度"/);
  assert.match(source, /合并相同 Bangumi ID/);
  assert.match(source, /<option value="unmatched"[^>]*>未匹配<\/option>/);
});

test('mobile filter search input stays at 16px so iOS does not zoom on focus', () => {
  const css = readFileSync('internal/httpserver/static/ui/app.css', 'utf8');
  const blocks = [...css.matchAll(/\.filter-search-box \.filter-search-input \{[^}]*\}/g)].map((m) => m[0]);
  assert.ok(
    blocks.some((block) => /font-size:\s*16px/.test(block) && /padding-left:\s*34px/.test(block)),
    'expected the 780px media block to pin the search input at 16px',
  );
});

test('shared shelf styling still fits a 360px viewport', () => {
  const css = readFileSync('internal/httpserver/static/ui/app.css', 'utf8');
  const mobileStart = css.indexOf('@media (max-width: 780px)');
  assert.ok(mobileStart >= 0, 'missing mobile breakpoint');
  const mobile = css.slice(mobileStart);
  assert.match(mobile, /\.poster-grid \{\s*grid-template-columns: repeat\(auto-fill, minmax\(132px, 1fr\)\)/);
  assert.match(mobile, /\.filter-grid \{\s*grid-template-columns: repeat\(2, minmax\(0, 1fr\)\)/);
  // Shared components touched by the redesign keep their wrapping behaviour.
  assert.match(css, /\.section-head \{\s*display: flex;[\s\S]*?flex-wrap: wrap;/);
  assert.match(css, /\.pagination \{[\s\S]*?flex-wrap: wrap;/);
  assert.match(css, /\.chip \{[\s\S]*?max-width: 100%;/);
});

test('every shelf read carries X-FK115-User-Id, including load-more pages', async () => {
  const calls = [];
  const h = createShelfHarness({
    userId: 'u1',
    infinite: true,
    pageSize: 1,
    apiHandler: async (path, opts) => {
      calls.push({ path, opts });
      if (path === '/api/v1/libraries') return [];
      if (path.startsWith('/api/v1/series')) {
        const p = Number(new URL(path, 'http://test.invalid').searchParams.get('page'));
        return { content: [{ id: `s${p}`, name: `S${p}` }], totalElements: 2, totalPages: 2 };
      }
      return [];
    },
  });

  await h.ctx.renderLibraries('lib1');
  h.observers[0].trigger(true);
  await new Promise((r) => setTimeout(r, 40));

  const seriesCalls = calls.filter((c) => c.path.startsWith('/api/v1/series'));
  assert.equal(seriesCalls.length, 2, 'expected both the initial page and the appended page');
  assert.deepEqual(seriesCalls.map((c) => Number(new URL(c.path, 'http://test.invalid').searchParams.get('page'))), [0, 1]);
  assert.ok(calls.some((c) => c.path === '/api/v1/libraries'));
  for (const call of calls) {
    assert.equal(
      call.opts && call.opts.headers && call.opts.headers['X-FK115-User-Id'],
      'u1',
      `${call.path} must identify the active account`,
    );
  }
});

for (const search of ['?sort=Random', '?sort=random,desc', '?sort=%20random%20']) {
  test(`sort variant ${search} uses plain pagination and selects random`, async () => {
    const requestedPages = [];
    const h = createShelfHarness({
      search,
      infinite: true,
      pageSize: 2,
      apiHandler: async (path) => {
        if (path === '/api/v1/libraries') return [];
        if (path.startsWith('/api/v1/series')) {
          const p = Number(new URL(path, 'http://test.invalid').searchParams.get('page'));
          requestedPages.push(p);
          return { content: [{ id: `s${p}`, name: `S${p}` }], totalElements: 10, totalPages: 5 };
        }
        return [];
      },
    });

    await h.ctx.renderLibraries('lib1');
    // One request only — no infinite-scroll append can silently drop sampled works.
    assert.deepEqual(requestedPages, [0]);
    assert.equal(h.doc.getElementById('shelf-sentinel'), null);
    assert.equal(h.doc.getElementById('shelf-load-status'), null);
    const sortSelect = h.doc.getElementById('f-sort');
    assert.ok(sortSelect);
    assert.match(sortSelect.innerHTML, /<option value="random" selected>/);
    assert.match(h.doc.getElementById('page-content').innerHTML, /随机漫游 · 分页浏览/);
  });
}

test('empty userId never reuses a stale data-user-id="" card grid', async () => {
  const h = createShelfHarness({
    userId: '',
    apiHandler: async (path) => {
      if (path === '/api/v1/libraries') return [];
      if (path.startsWith('/api/v1/series')) {
        return { content: [{ id: 's1', name: 'Work 1' }], totalElements: 1, totalPages: 1 };
      }
      return [];
    },
  });

  await h.ctx.renderLibraries('lib1');
  const cards = h.doc.getElementById('library-cards');
  assert.ok(cards);
  assert.equal(cards.getAttribute('data-user-id'), '');

  const resolvers = [];
  h.ctx.api = () => new Promise((r) => { resolvers.push(r); });
  const pending = h.ctx.renderLibraries('lib1');
  await new Promise((r) => setTimeout(r, 10));
  assert.equal(h.doc.getElementById('library-updating'), null);
  assert.ok(h.doc.getElementById('library-skeleton'));
  resolvers.forEach((resolve) => resolve([]));
  await pending;
});

test('a stale route observer cannot clear the new route shelf observer', async () => {
  const h = createShelfHarness({
    infinite: true,
    pageSize: 1,
    apiHandler: async (path) => {
      if (path === '/api/v1/libraries') return [];
      if (path.startsWith('/api/v1/series')) {
        return { content: [{ id: 's1', name: 'S1' }], totalElements: 3, totalPages: 3 };
      }
      return [];
    },
  });

  await h.ctx.renderLibraries('lib1');
  const oldObserver = h.observers[0];
  assert.ok(oldObserver);
  assert.equal(h.ctx.state.shelfObserver, oldObserver);

  // A newer route has already installed its own observer before the old
  // IntersectionObserver callback is delivered.
  const newObserver = { disconnect() {} };
  h.ctx.state.shelfObserver = newObserver;
  h.ctx.routeSeq = 2;
  h.ctx.state.routeSeq = 2;
  oldObserver.cb([{ isIntersecting: true }]);

  assert.equal(h.ctx.state.shelfObserver, newObserver);
  assert.equal(oldObserver.disconnected, true);
});

for (const [status, body] of [[401, { error: 'UNAUTHORIZED' }], [409, { error: 'USER_CONTEXT_MISMATCH' }]]) {
  test(`api() rejects an already-aborted signal before handling ${status}`, async () => {
    const controller = new AbortController();
    controller.abort();
    const h = createApiHarness({ status, body });
    await assert.rejects(h.ctx.api('/x', { signal: controller.signal }), (err) => err.name === 'AbortError');
    assert.deepEqual(h.navigated, []);
    assert.deepEqual(h.routed, []);
  });
}

test('api() does not navigate on a 401 whose body read races an abort', async () => {
  const controller = new AbortController();
  const h = createApiHarness({
    status: 401,
    body: { error: 'UNAUTHORIZED' },
    onJson: () => controller.abort(),
  });
  await assert.rejects(h.ctx.api('/x', { signal: controller.signal }), (err) => err.name === 'AbortError');
  assert.deepEqual(h.navigated, []);
  assert.deepEqual(h.routed, []);
});

test('api() does not route on a 409 whose body read races an abort', async () => {
  const controller = new AbortController();
  const h = createApiHarness({
    status: 409,
    body: { error: 'USER_CONTEXT_MISMATCH' },
    onJson: () => controller.abort(),
  });
  await assert.rejects(h.ctx.api('/x', { signal: controller.signal }), (err) => err.name === 'AbortError');
  assert.deepEqual(h.navigated, []);
  assert.deepEqual(h.routed, []);
});

test('filter chips never render inherited prototype values as function source', () => {
  const h = createShelfHarness({ apiHandler: async () => [] });
  const html = h.ctx.filterChipsHTML(new URLSearchParams('scrape_status=constructor'));
  assert.match(html, /匹配<strong>constructor<\/strong>/);
  assert.doesNotMatch(html, /\[native code\]/);
});

test('inline merge toggle keeps a transparent hover background and compact label', () => {
  // Strip comments so the `(0,2,0)` notes cannot be mistaken for selector commas.
  const css = readFileSync('internal/httpserver/static/ui/app.css', 'utf8').replace(/\/\*[\s\S]*?\*\//g, '');
  let hoverBlock = null;
  for (const m of css.matchAll(/([^{}]+)\{([^{}]*)\}/g)) {
    const selectors = m[1].split(',').map((s) => s.trim());
    if (selectors.includes('.filter-panel .pref-toggle-inline:hover')) {
      hoverBlock = m[2];
      break;
    }
  }
  assert.ok(hoverBlock, 'missing .filter-panel .pref-toggle-inline:hover override');
  assert.match(hoverBlock, /background:\s*transparent/);
  assert.match(hoverBlock, /border-color:\s*transparent/);

  // Three classes (0,3,0) beat `.pref-toggle:hover` (0,2,0) regardless of order.
  const genericHover = css.match(/(^|\n)\s*\.pref-toggle:hover\s*\{([^}]*)\}/);
  assert.ok(genericHover);
  assert.match(genericHover[2], /background:\s*var\(--bg-elevated\)/);

  const posterSource = css.match(/\.poster-source\s*\{([^}]*)\}/);
  assert.ok(posterSource);
  assert.doesNotMatch(posterSource[1], /margin-top/, '.poster-body gap already spaces the source line');
});

test('top and bottom shelf pagers share submit logic and stay outside the filter form', async () => {
  const h = createShelfHarness({
    infinite: false,
    apiHandler: async (path) => path.startsWith('/api/v1/series?')
      ? { content: [{ id: 's1', name: 'Series' }], totalElements: 18, totalPages: 9 }
      : [],
  });
  await h.ctx.renderLibraries('lib1');
  const html = h.doc.getElementById('page-content').innerHTML;
  const toolbar = html.indexOf('class="shelf-toolbar"');
  assert.ok(html.indexOf('</form>', html.indexOf('id="filter-form"')) < toolbar);
  assert.ok(toolbar < html.indexOf('id="library-cards"'));
  assert.equal((html.match(/id="shelf-count"/g) || []).length, 1);
  assert.match(html, /class="shelf-pager-top"/);
  assert.match(html, /class="pagination"/);
  assert.match(html, /\/ 共 9 页/);
  assert.match(html, /class="pagination-info shelf-pager-position"[^>]*>1 \/ 9<\/span>/);
  assert.equal((html.match(/\bshelf-pager-position\b/g) || []).length, 1);
  assert.match(html, /<label class="pagination-info" for="pg-input">第<\/label>[\s\S]*?\/ 9 页/);
  assert.match(html, /id="pg-prev-top" aria-label="上一页"[^>]*>← <span class="shelf-pager-label">上一页<\/span>/);
  assert.match(html, /id="pg-next-top" aria-label="下一页"[^>]*><span class="shelf-pager-label">下一页<\/span> →/);

  const submit = (suffix, value) => {
    const input = h.doc.getElementById('pg-input' + suffix);
    input.value = value;
    input.setCustomValidity = (message) => { input.error = message; };
    input.reportValidity = () => {};
    input.oninput();
    let prevented = false;
    h.doc.getElementById('pg-jump' + suffix).onsubmit({ preventDefault() { prevented = true; } });
    assert.equal(prevented, true);
    return input.error;
  };
  for (const value of ['', '0', '-2', '1.5', '1e2', 'words']) {
    assert.match(submit('-top', value), /正整数/);
  }
  assert.deepEqual(h.navigated, []);
  assert.equal(submit('', ' 003 '), '');
  assert.equal(submit('-top', '99999999999999999999'), '');
  h.doc.getElementById('pg-next-top').onclick();
  assert.deepEqual(h.navigated, ['/libraries/lib1?page=2', '/libraries/lib1?page=8', '/libraries/lib1?page=1']);
});

test('mobile shelf pagination fits two equal buttons above a centered jump form', () => {
  const css = readFileSync('internal/httpserver/static/ui/app.css', 'utf8');
  const mobile = css.slice(css.indexOf('@media (max-width: 640px)'), css.indexOf('@media (max-width: 520px)'));
  assert.match(css, /\.shelf-page-jump input \{[^}]*height: 36px;[^}]*var\(--border-strong\)[^}]*var\(--radius-sm\)[^}]*font-size: 13.5px;[^}]*tabular-nums/);
  assert.match(css, /\.shelf-pager-top \.shelf-page-jump input \{\s*height: 30px;/);
  assert.match(mobile, /\.pagination \{\s*display: grid;\s*grid-template-columns: repeat\(2, minmax\(0, 1fr\)\);\s*grid-template-areas:\s*"prev next"\s*"jump jump";\s*gap: 10px;/);
  assert.match(mobile, /\.pagination #pg-prev \{\s*grid-area: prev;/);
  assert.match(mobile, /\.pagination #pg-next \{\s*grid-area: next;/);
  assert.match(mobile, /\.pagination \.shelf-page-jump \{\s*grid-area: jump;\s*justify-content: center;/);
  assert.match(mobile, /\.pagination \.shelf-page-jump input,\s*\.pagination \.shelf-page-jump \.btn \{\s*height: 32px;/);
  assert.doesNotMatch(mobile, /flex:\s*1 1 120px/);
  assert.match(mobile, /\.shelf-toolbar \{\s*flex-wrap: nowrap;/);
  assert.match(mobile, /#shelf-count \{\s*display: block;\s*min-width: 0;\s*overflow: hidden;\s*text-overflow: ellipsis;/);
  assert.match(mobile, /\.shelf-pager-top \.shelf-page-jump,\s*\.shelf-pager-top \.shelf-pager-label \{\s*display: none;/);
  assert.match(mobile, /\.shelf-pager-top \.shelf-pager-position \{\s*display: inline;/);
});

function createCoverRetryHarness({ fetchHandler } = {}) {
  const origin = 'https://fixture.example';
  const listeners = new Map();
  const timers = new Set();
  const fetchCalls = [];
  const revokedUrls = [];
  let objSeq = 0;
  let userId = 'reader';
  const MockURL = class extends URL {};
  MockURL.createObjectURL = () => `blob:${origin}/${++objSeq}`;
  MockURL.revokeObjectURL = (u) => { revokedUrls.push(u); };
  const context = vm.createContext({
    URL: MockURL,
    AbortController,
    location: { origin },
    state: { coverVer: 17 },
    currentUserId: () => userId,
    document: { addEventListener(type, listener, capture) {
      assert.equal(capture, true);
      listeners.set(type, listener);
    } },
    fetch: async (url, opts) => {
      fetchCalls.push({ url, opts });
      if (fetchHandler) return fetchHandler(url, opts);
      return { status: 503, headers: { get: () => null } };
    },
    setTimeout(run, delay) {
      const timer = { run, delay };
      timers.add(timer);
      return timer;
    },
    clearTimeout(timer) { timers.delete(timer); },
  });
  vm.runInContext([
    extractSlice('  function coverThumbURL(', '  function isSeriesPath('),
    extractSlice('  const coverRetryDelays', '  // --- Reader Return Silent Refresh ---'),
    'globalThis.retries = coverRetries;',
    'globalThis.abortCoverWarmers = abortCoverWarmers;',
  ].join('\n'), context);
  return {
    timers,
    fetchCalls,
    revokedUrls,
    retries: context.retries,
    abortAll: () => context.abortCoverWarmers(),
    setUser(id) { userId = id; },
    image(type = 'series', id = 'volume') {
      const classes = new Set();
      const frameClasses = new Set();
      const frame = {
        classes: frameClasses,
        classList: { add: (name) => frameClasses.add(name), remove: (name) => frameClasses.delete(name) },
      };
      return {
        tagName: 'IMG',
        src: origin + context.coverThumbURL(type, id),
        isConnected: true,
        classes,
        frame,
        parentElement: frame,
        closest: () => frame,
        removeAttribute() {},
        classList: { add: (name) => classes.add(name), remove: (name) => classes.delete(name) },
      };
    },
    dispatch(type, target) { listeners.get(type)({ type, target }); },
    async fireTimer(delay) {
      assert.equal(timers.size, 1);
      const [timer] = timers;
      assert.equal(timer.delay, delay);
      timers.delete(timer);
      timer.run();
      await new Promise((resolve) => setImmediate(resolve));
    },
  };
}

test('SPA cover errors retry via clean fetch URLs without _r and fall back once', async () => {
  const h = createCoverRetryHarness({
    fetchHandler: async () => ({ status: 503, headers: { get: () => '2' } }),
  });
  const img = h.image();
  const cleanUrl = `${'https://fixture.example'}/api/v1/series/volume/thumbnail?u=reader&v=17&defer=1&placeholder=1`;
  assert.equal(img.src, cleanUrl);
  h.dispatch('error', img);
  h.dispatch('error', img);
  assert.equal(img.classes.has('cover-warming'), true);
  assert.equal(img.frame.classes.has('cover-warming-frame'), true);

  for (const delay of [1200, 2000, 3000, 4000, 5000, 5000]) {
    await h.fireTimer(delay);
  }
  assert.equal(h.fetchCalls.length, 6);
  for (const call of h.fetchCalls) {
    assert.equal(call.url, cleanUrl, 'fetch must always probe the clean URL without _r=');
    assert.equal(call.opts.credentials, 'same-origin');
    assert.equal(call.url.includes('_r='), false);
  }
  assert.equal(img.src, cleanUrl);
  assert.equal(img.classes.has('cover-empty'), true);
  assert.equal(img.classes.has('cover-warming'), false);
  assert.equal(img.frame.classes.has('cover-warming-frame'), false);
  assert.equal(h.timers.size, 0);
  h.dispatch('error', img);
  assert.equal(h.timers.size, 0);
  assert.equal(h.retries.has(img), false);
});

test('SPA cover retry renders 200 blob via ObjectURL and clears on load, disconnect or source replacement', async () => {
  const h = createCoverRetryHarness({
    fetchHandler: async () => ({
      status: 200,
      headers: { get: () => null },
      blob: async () => ({ size: 128 }),
    }),
  });
  const img = h.image('books');
  h.dispatch('error', img);
  await h.fireTimer(1200);
  assert.match(img.src, /^blob:https:\/\/fixture\.example\/1$/);
  h.dispatch('load', img);
  assert.equal(h.retries.has(img), false);
  assert.equal(img.classes.has('cover-warming'), false);
  assert.equal(img.frame.classes.has('cover-warming-frame'), false);
  assert.deepEqual(h.revokedUrls, ['blob:https://fixture.example/1']);

  for (const change of [
    (image) => { image.isConnected = false; },
    (image) => { image.src = 'https://fixture.example/different.png'; },
  ]) {
    const image = h.image('books');
    h.dispatch('error', image);
    change(image);
    const src = image.src;
    await h.fireTimer(1200);
    assert.equal(image.src, src);
    assert.equal(h.retries.has(image), false);
    assert.equal(image.classes.has('cover-warming'), false);
  }

  for (const src of [
    'https://other.example/api/v1/books/volume/thumbnail?defer=1',
    'https://fixture.example/api/v1/libraries/lib1/thumbnail?defer=1',
    'https://fixture.example/api/v1/books/volume/thumbnail',
  ]) {
    img.src = src;
    h.dispatch('error', img);
    assert.equal(h.timers.size, 0);
  }
});

test('SPA cover retry ignores malformed URLs and cancels requests scoped to the previous account', async () => {
  const malformed = createCoverRetryHarness();
  const invalid = malformed.image();
  invalid.src = 'http://[';
  assert.doesNotThrow(() => malformed.dispatch('error', invalid));
  assert.equal(malformed.timers.size, 0);
  assert.equal(malformed.retries.has(invalid), false);

  for (const onAccountChange of [
    async (h, img) => h.dispatch('error', img),
    async (h) => h.fireTimer(1200),
  ]) {
    const h = createCoverRetryHarness();
    const img = h.image();
    const src = img.src;
    h.dispatch('error', img);
    assert.equal(h.timers.size, 1);
    h.setUser('another-reader');
    await onAccountChange(h, img);
    assert.equal(img.src, src);
    assert.equal(h.timers.size, 0);
    assert.equal(h.fetchCalls.length, 0);
    assert.equal(h.retries.has(img), false);
    assert.equal(img.classes.has('cover-warming'), false);
    h.dispatch('error', img);
    assert.equal(h.timers.size, 0);
  }
});

test('pagination and library navigation scroll to the top after painting the grid', async () => {
  const h = createShelfHarness({
    infinite: false,
    apiHandler: async (path) => path.startsWith('/api/v1/series?')
      ? { content: [{ id: 's1', name: 'Series' }], totalElements: 5, totalPages: 3 }
      : [{ id: 'lib2', name: 'Another' }],
  });
  const { ctx, win, doc } = h;
  ctx.stopPolling = ctx.closeConfirmModal = ctx.closeModal = () => {};
  ctx.history.pushState = (entry, title, target) => {
    const [pathname, qs] = target.split('?');
    ctx.location.pathname = pathname;
    ctx.history.replaceState(entry, title, target);
    assert.equal(ctx.location.search, qs ? '?' + qs : '');
  };
  let rendering;
  ctx.route = (opts) => {
    assert.equal(opts.scrollTop, true);
    rendering = ctx.renderLibraries(ctx.location.pathname.split('/')[2], opts);
    return rendering;
  };
  vm.runInContext(extractSlice('  function navigate(', "  document.addEventListener('click', (e) =>"), ctx);
  await ctx.renderLibraries('lib1');
  win.scrollY = 400;
  doc.getElementById('pg-next').onclick();
  assert.equal(win.scrollY, 400, 'the navigation waits for rendering');
  await rendering;
  assert.equal(win.scrollY, 0);
  win.scrollY = 300;
  assert.match(doc.getElementById('page-content').innerHTML, /href="\/libraries\/lib2" data-nav class="lib-pill/);
  await ctx.navigate('/libraries/lib2');
  assert.equal(win.scrollY, 0);
  assert.equal(win.scrollToCalls.length, 2);
});

test('infinite append does not scroll and back restores at most five pages per history entry', async () => {
  const pages = [];
  const h = createShelfHarness({
    pageSize: 1,
    apiHandler: async (path) => {
      if (!path.startsWith('/api/v1/series?')) return [];
      const page = Number(new URLSearchParams(path.split('?')[1]).get('page'));
      pages.push(page);
      return { content: [{ id: 's' + page, name: 'Series ' + page }], totalElements: 10, totalPages: 10 };
    },
  });
  await h.ctx.renderLibraries('lib1');
  for (const suffix of ['', '-top']) {
    assert.equal(h.doc.getElementById('pg-jump' + suffix), null);
  }
  h.doc.getElementById('shelf-sentinel')._rectTop = 3000;
  for (let i = 0; i < 6; i += 1) {
    h.observers[0].trigger();
    await new Promise((resolve) => setImmediate(resolve));
  }
  const grid = h.doc.getElementById('library-cards');
  const cards = grid.querySelectorAll('[data-series-id]');
  assert.equal(cards.length, 7);
  assert.equal(h.win.scrollToCalls.length, 0);
  h.win.scrollY = 1130;
  h.ctx.recordShelfAnchor(cards[6]);
  const anchor = h.ctx.history.state.shelfAnchor;
  assert.equal(anchor.seriesId, 's6');
  assert.equal(anchor.loadedPages, 7);
  assert.equal(anchor.offset, 50);

  h.win.scrollY = 0;
  pages.length = 0;
  await h.ctx.renderLibraries('lib1', { shelfAnchor: anchor });
  assert.deepEqual(pages, [0, 1, 2, 3, 4]);
  assert.equal(h.win.scrollY, 770, 'the closest loaded card uses the original viewport offset');
  h.observers.at(-1).trigger();
  await new Promise((resolve) => setImmediate(resolve));
  assert.deepEqual(pages, [0, 1, 2, 3, 4], 'restoration does not immediately trigger an extra page');
  h.win.scrollY += 25;
  h.win.events.get('scroll')();
  await new Promise((resolve) => setImmediate(resolve));
  assert.deepEqual(pages, [0, 1, 2, 3, 4, 5]);

  const other = { ...anchor, userId: 'different-user' };
  pages.length = 0;
  await h.ctx.renderLibraries('lib1', { shelfAnchor: other });
  assert.deepEqual(pages, [0]);
});

test('silent infinite shelf refresh restores the scroll position at DOM replacement', async () => {
  let refreshing = false;
  let finishPage;
  let startPage;
  const pageStarted = new Promise((resolve) => { startPage = resolve; });
  const h = createShelfHarness({
    pageSize: 1,
    apiHandler: async (path) => {
      if (path === '/api/v1/libraries') return [{ id: 'lib1', name: '主库' }];
      if (!path.startsWith('/api/v1/series?')) return [];
      const page = Number(new URLSearchParams(path.split('?')[1]).get('page'));
      const response = { content: [{ id: 's' + page, name: 'Series ' + page }], totalElements: 2, totalPages: 2 };
      if (refreshing && page === 1) {
        return new Promise((resolve) => {
          finishPage = () => resolve(response);
          startPage();
        });
      }
      return response;
    },
  });
  await h.ctx.renderLibraries('lib1');
  h.observers[0].trigger();
  await new Promise((resolve) => setImmediate(resolve));
  assert.equal(h.ctx.state.shelfView.loadedPages, 2);

  refreshing = true;
  h.win.scrollX = 0;
  h.win.scrollY = 100;
  const refresh = h.ctx.renderLibraries('lib1', { silent: true });
  await pageStarted;
  h.win.scrollX = 12;
  h.win.scrollY = 460;
  finishPage();
  await refresh;

  assert.equal(h.ctx.state.shelfView.loadedPages, 2);
  assert.deepEqual(h.win.scrollToCalls, [12]);
  assert.equal(h.win.scrollY, 460);
});

test('single-library merged cards and legacy detail bookmarks request all visible editions', async () => {
  const requests = [];
  const box = { isConnected: true, innerHTML: '', querySelectorAll: () => [] };
  const ctx = vm.createContext({
    localStorage: { getItem: (key) => key === 'fk115_merge_bangumi' ? '1' : null },
    coverThumbURL: () => '/fixture-cover',
    librarySourceText: () => '',
    esc: String,
    providerLabel: String,
    URLSearchParams,
    location: { search: '?versions=1&library_id=legacy-lib' },
    routeSeq: 1,
    ...createHtmlHelpers(),
    document: { getElementById: () => box },
    api: async (path) => {
      requests.push(path);
      return { versions: [
        { id: 'group/a', name: 'Edition A', library: 'Library A', booksCount: 2 },
        { id: 'group/b', name: 'Edition B', library: 'Library B', booksCount: 1 },
      ] };
    },
  });
  vm.runInContext([
    extractSlice('  const mergedWorks =', '  function posterSkeletonHTML('),
    extractSlice('  function loadSeriesVersions(', '  async function pollSeriesMaint('),
  ].join('\n'), ctx);
  const card = ctx.seriesCardHTML({ id: 'group/a', name: 'Edition A', bgmSubjectId: 42 }, 'legacy-lib');
  assert.match(card, /href="\/series\/group%2Fa\?versions=1"/);
  assert.doesNotMatch(card, /library_id/);
  ctx.loadSeriesVersions('group/a', 42);
  await new Promise((resolve) => setImmediate(resolve));
  assert.deepEqual(requests, ['/admin/api/bookshelf/versions/group%2Fa']);
  assert.match(box.innerHTML, /href="\/series\/group%2Fb\?versions=1"/);
  assert.doesNotMatch(box.innerHTML, /library_id/);
});

test('MiB settings use defaults for empty values and preserve explicit zero', () => {
  const ctx = vm.createContext({});
  vm.runInContext(extractSlice('  function bytesToMiBInput(', '  function mibInputToBytes('), ctx);
  for (const value of [null, undefined, '', '  ', -1, 'invalid']) {
    assert.equal(ctx.bytesToMiBInput(value, 10240), '10240');
  }
  for (const value of [0, '0', ' 0 ']) {
    assert.equal(ctx.bytesToMiBInput(value, 10240), '0');
  }
  assert.equal(ctx.bytesToMiBInput(1572864, 1), '1.5');
});

const bfcacheSource = [
  extractSlice('  function consumeWebReaderReturnHint(', '  async function handleBfcacheReturn('),
  extractSlice('  async function handleBfcacheReturn(', "  if (typeof window !== 'undefined') {"),
].join('\n');

function bfcacheHarness(options = {}) {
  const storage = new Map();
  if (options.hint !== undefined) {
    storage.set('fk115_web_reader_return_v1', JSON.stringify(options.hint));
  }
  const auth = { claimed: true, authenticated: true, userId: 'u1', showNsfw: false, ...(options.auth || {}) };
  const calls = { route: 0, api: [], returns: [], cleared: 0 };
  const inertAttrs = new Set();
  const retryBtn = { id: 'btn-bfcache-retry', disabled: false, textContent: '重试', onclick: null };
  const appEl = {
    innerHTML: 'protected shelf content',
    style: { visibility: '' },
    setAttribute: (name) => inertAttrs.add(name),
    removeAttribute: (name) => inertAttrs.delete(name),
    hasAttribute: (name) => inertAttrs.has(name),
  };
  const document = {
    title: '旧作品 · MangaAlpha',
    getElementById: (id) => {
      if (id === 'app') return appEl;
      if (id === 'btn-bfcache-retry') return retryBtn;
      return null;
    },
  };
  let apiImpl = options.apiHandler || (async () => {
    if (options.apiError) throw new Error('offline');
    return options.status;
  });
  const ctx = vm.createContext({
    document,
    sessionStorage: {
      getItem: (key) => (storage.has(key) ? storage.get(key) : null),
      setItem: (key, value) => storage.set(key, String(value)),
      removeItem: (key) => storage.delete(key),
    },
    Date,
    Number,
    String,
    Boolean,
    JSON,
    routeSeq: 1,
    state: { auth, authCheckedAt: 99 },
    currentUserId: () => (auth.authenticated ? auth.userId || '' : ''),
    route: async () => { calls.route += 1; },
    api: async (url, opts) => {
      calls.api.push({ url, opts });
      if (options.onApi) options.onApi(ctx, appEl);
      return apiImpl(url, opts);
    },
    handleReaderReturn: async (detail) => {
      calls.returns.push(detail);
      if (options.onReturn) await options.onReturn(ctx, appEl);
    },
    closeModal: () => {},
    closeConfirmModal: () => {},
    stopPolling: () => {},
    teardownShelfObserver: () => {},
    clearProtectedDom: () => { calls.cleared += 1; },
    AbortController,
    setTimeout,
    clearTimeout,
  });
  vm.runInContext(bfcacheSource, ctx);
  const origClear = ctx.clearProtectedDom;
  ctx.clearProtectedDom = () => {
    calls.cleared += 1;
    origClear();
  };
  return {
    ctx,
    calls,
    storage,
    auth,
    appEl,
    inertAttrs,
    document,
    retryBtn,
    setApiHandler: (handler) => { apiImpl = handler; },
  };
}

test('bfcache pageshow silently refreshes the same account and consumes the reader return hint', async () => {
  const hint = { userId: 'u1', seriesId: 's1', bookId: 'b1', ts: Date.now(), progress: [{ bookId: 'b1', page: 9, total: 20 }] };
  const h = bfcacheHarness({
    hint,
    status: { claimed: true, authenticated: true, userId: 'u1', showNsfw: false },
  });
  await h.ctx.handleBfcacheReturn();
  assert.equal(h.calls.route, 0);
  assert.equal(h.calls.api.length, 1);
  assert.equal(h.calls.api[0].url, '/admin/api/auth/status');
  assert.equal(h.calls.api[0].opts.allow401, true);
  assert.equal(h.calls.returns.length, 1);
  assert.equal(h.calls.returns[0].seriesId, 's1');
  assert.equal(h.storage.has('fk115_web_reader_return_v1'), false);
  assert.ok(h.ctx.state.authCheckedAt > 99);
});

test('bfcache return hints from another account are discarded before any refresh', async () => {
  const h = bfcacheHarness({
    hint: { userId: 'u2', seriesId: 'secret', ts: Date.now() },
    status: { claimed: true, authenticated: true, userId: 'u1', showNsfw: false },
  });
  await h.ctx.handleBfcacheReturn();
  assert.equal(h.calls.route, 0);
  assert.equal(h.calls.returns.length, 1);
  assert.equal(Object.keys(h.calls.returns[0]).length, 0);
  assert.equal(h.storage.has('fk115_web_reader_return_v1'), false);
});

test('bfcache pageshow fails closed on account, auth or NSFW changes', async () => {
  const cases = [
    { status: { claimed: true, authenticated: true, userId: 'u2', showNsfw: false } },
    { status: { claimed: true, authenticated: false, userId: 'u1', showNsfw: false } },
    { status: { claimed: true, authenticated: true, userId: 'u1', showNsfw: true } },
    { status: { claimed: false, authenticated: false, userId: 'u1', showNsfw: false } },
  ];
  for (const scenario of cases) {
    const h = bfcacheHarness({
      hint: { userId: 'u1', seriesId: 's1', ts: Date.now() },
      status: scenario.status,
    });
    await h.ctx.handleBfcacheReturn();
    assert.equal(h.calls.route, 1, JSON.stringify(scenario.status));
    assert.equal(h.calls.returns.length, 0, JSON.stringify(scenario.status));
    assert.equal(h.appEl.innerHTML, '', 'the old account DOM must not survive');
    assert.equal(h.appEl.style.visibility, '', 'the fresh route controls visibility itself');
    assert.equal(h.inertAttrs.has('inert'), false);
    assert.equal(h.document.title, 'MangaAlpha', 'the revoked account title must not survive');
  }
});

test('bfcache pageshow hides the protected DOM before auth is re-verified', async () => {
  let visibilityDuringApi = null;
  let inertDuringApi = null;
  const h = bfcacheHarness({
    status: { claimed: true, authenticated: true, userId: 'u1', showNsfw: false },
    onApi: (_ctx, appEl) => {
      visibilityDuringApi = appEl.style.visibility;
      inertDuringApi = appEl.hasAttribute('inert');
    },
  });
  const pending = h.ctx.handleBfcacheReturn();
  assert.equal(h.appEl.style.visibility, 'hidden', 'masking is synchronous');
  assert.equal(h.appEl.hasAttribute('inert'), true, 'masking is synchronous');
  await pending;
  assert.equal(visibilityDuringApi, 'hidden');
  assert.equal(inertDuringApi, true);
  assert.equal(h.appEl.style.visibility, '');
  assert.equal(h.appEl.hasAttribute('inert'), false);
  assert.equal(h.calls.route, 0);
  assert.equal(h.calls.returns.length, 1);
});

test('bfcache pageshow stays visible when a 401 recovery reroutes during the silent refresh', async () => {
  const h = bfcacheHarness({
    status: { claimed: true, authenticated: true, userId: 'u1', showNsfw: false },
    onReturn: (ctx, appEl) => {
      // Simulate api() -> recoverUnauthorized() -> navigate('/login') -> route():
      // the new route repaints #app while the bfcache mask is still active.
      ctx.routeSeq += 1;
      appEl.innerHTML = '<form id="login-form">login</form>';
    },
  });
  await h.ctx.handleBfcacheReturn();
  assert.equal(h.calls.returns.length, 1);
  assert.equal(h.calls.route, 0, 'the login takeover owns routing');
  assert.equal(h.appEl.style.visibility, '', 'a route takeover must never inherit the bfcache mask');
  assert.equal(h.inertAttrs.has('inert'), false, 'the login form must stay interactive');
  assert.equal(h.appEl.innerHTML, '<form id="login-form">login</form>');
});

test('bfcache pageshow renders a fail-closed retry UI when auth status cannot be verified', async () => {
  const h = bfcacheHarness({ apiError: true });
  await h.ctx.handleBfcacheReturn();
  assert.equal(h.calls.route, 0, 'the retry screen replaces the stale page without bouncing to /setup');
  assert.equal(h.calls.returns.length, 0);
  assert.match(h.appEl.innerHTML, /auth-screen/);
  assert.match(h.appEl.innerHTML, /暂时无法验证登录状态，请检查网络或稍后重试。/);
  assert.match(h.appEl.innerHTML, /id="btn-bfcache-retry"/);
  assert.match(h.appEl.innerHTML, /href="\/login" data-nav/);
  assert.equal(h.appEl.style.visibility, '');
  assert.equal(h.inertAttrs.has('inert'), false);
  assert.equal(h.document.title, 'MangaAlpha');
  assert.equal(h.ctx.state.auth.authenticated, false);
  assert.equal(h.ctx.state.auth.claimed, true, 'a transient 503 must not bounce to /setup');

  h.setApiHandler(async () => ({ claimed: true, authenticated: true, userId: 'u1', showNsfw: false }));
  await h.retryBtn.onclick();
  assert.equal(h.calls.route, 1, 'a successful retry re-renders the current URL');
  assert.equal(h.ctx.state.auth.authenticated, true);
  assert.ok(h.ctx.state.authCheckedAt > 0);
});

test('bfcache auth status check aborts and offers a retry after a bounded timeout', async () => {
  const h = bfcacheHarness({ apiHandler: () => new Promise(() => {}) });
  const startedAt = Date.now();
  await h.ctx.handleBfcacheReturn({ authTimeoutMs: 25 });
  assert.ok(Date.now() - startedAt < 1000, 'the bfcache mask must not hang indefinitely');
  assert.match(h.appEl.innerHTML, /登录状态复核超时，请稍后重试。/);
  assert.match(h.appEl.innerHTML, /id="btn-bfcache-retry"/);
  assert.equal(h.document.title, 'MangaAlpha');
  assert.equal(h.appEl.style.visibility, '');
  assert.equal(h.inertAttrs.has('inert'), false);
  assert.equal(h.ctx.state.auth.claimed, true);

  h.setApiHandler(async () => ({ claimed: true, authenticated: true, userId: 'u1', showNsfw: false }));
  await h.retryBtn.onclick();
  assert.equal(h.calls.route, 1);
});

test('bfcache pageshow never hides a newer route or skips auth for a logged-out page', async () => {
  const stale = bfcacheHarness({
    status: { claimed: true, authenticated: true, userId: 'u1', showNsfw: false },
    onApi: (ctx) => { ctx.routeSeq += 1; },
  });
  await stale.ctx.handleBfcacheReturn();
  assert.equal(stale.calls.route, 0);
  assert.equal(stale.calls.returns.length, 0);
  assert.equal(stale.appEl.innerHTML, 'protected shelf content', 'a newer route owns the DOM');
  assert.equal(stale.appEl.style.visibility, '', 'the newer route must not stay hidden');
  assert.equal(stale.inertAttrs.has('inert'), false);

  const loggedOut = bfcacheHarness({ auth: { authenticated: false, userId: '' } });
  await loggedOut.ctx.handleBfcacheReturn();
  assert.equal(loggedOut.calls.route, 1);
  assert.equal(loggedOut.calls.api.length, 0);
  assert.equal(loggedOut.calls.returns.length, 0);
  assert.equal(loggedOut.appEl.innerHTML, '');
});

test('cold-start route consumes a residual reader hint and rechecks pending progress once', async () => {
  const consumed = [];
  const timers = [];
  const returns = [];
  const makeContext = (hint) => vm.createContext({
    routeSeq: 0,
    state: { auth: { claimed: true, authenticated: true, userId: 'u1', showNsfw: false }, authCheckedAt: 0 },
    location: { pathname: '/login', search: '' },
    history: { state: null, replaceState: () => {} },
    document: { getElementById: () => null, title: '' },
    localStorage: { getItem: () => null, setItem: () => {} },
    URLSearchParams,
    Date,
    Number,
    String,
    Boolean,
    JSON,
    Math,
    Array,
    Object,
    Promise,
    api: async () => ({ claimed: true, authenticated: true, userId: 'u1', showNsfw: false }),
    closeActionMenu: () => {},
    stopPolling: () => {},
    teardownShelfObserver: () => {},
    closeConfirmModal: () => {},
    bumpCoverVersion: () => {},
    loadCoverVersion: () => {},
    resetDisplayPrefs: () => {},
    updateFooterVersion: () => {},
    renderShell: () => {},
    navigate: () => {},
    safeRedirectTarget: (value) => value,
    renderLogin: () => {},
    consumeWebReaderReturnHint: (uid) => {
      consumed.push(uid);
      return hint;
    },
    handleReaderReturn: async (detail) => { returns.push(detail); },
    setTimeout: (fn, ms) => { timers.push({ fn, ms }); return timers.length; },
    console,
  });
  const routeSlice = extractSlice('  async function route(', '  route();\n})();');

  const ctx = makeContext({ userId: 'u1', seriesId: 's1', syncPending: true });
  vm.runInContext(`var routeSeq = 0;\n${routeSlice}`, ctx);
  await ctx.route();
  assert.deepEqual(consumed, ['u1'], 'the residual hint is consumed on a cold start');
  assert.equal(returns.length, 0);
  assert.equal(timers.length, 1);
  assert.equal(timers[0].ms, 450);
  timers[0].fn();
  assert.deepEqual(JSON.parse(JSON.stringify(returns)), [{ userId: 'u1', seriesId: 's1', syncPending: false }]);

  const settled = makeContext({ userId: 'u1', seriesId: 's1', syncPending: false });
  vm.runInContext(`var routeSeq = 0;\n${routeSlice}`, settled);
  await settled.route();
  assert.deepEqual(consumed, ['u1', 'u1']);
  assert.equal(timers.length, 1, 'a settled hint needs no recheck');
  assert.equal(returns.length, 1);
});

test('shelf cold start lets route read the stored history anchor', () => {
  assert.match(source, /shelfAnchor = undefined/);
  assert.match(source, /shelfAnchor === undefined[\s\S]{0,200}history\.state[\s\S]{0,120}history\.state\.shelfAnchor/);
});

test('shelf navigate records the source path so explicit back links can use history.back', async () => {
  const pushed = [];
  const ctx = vm.createContext({
    location: { pathname: '/libraries/lib1', search: '' },
    history: {
      state: null,
      pushState: (state, title, url) => pushed.push({ state, title, url }),
      replaceState: () => {},
    },
    recordShelfAnchor: () => {},
    stopPolling: () => {},
    closeConfirmModal: () => {},
    closeModal: () => {},
    route: async () => {},
  });
  vm.runInContext(extractSlice('  function navigate(', "  document.addEventListener('click', (e) =>"), ctx);
  await ctx.navigate('/series/s1');
  assert.equal(pushed.length, 1);
  assert.equal(pushed[0].url, '/series/s1');
  assert.equal(pushed[0].state.fromPath, '/libraries/lib1');
});

test('explicit data-nav-back links reuse history when fromPath matches and navigate otherwise', () => {
  const navCalls = [];
  const backCalls = [];
  let clickHandler = null;
  const history = {
    state: { fromPath: '/series/S1' },
    length: 2,
    back: () => backCalls.push(true),
    pushState: () => {},
    replaceState: () => {},
  };
  const ctx = vm.createContext({
    location: { pathname: '/book/B1', search: '', origin: 'http://alpha.test' },
    history,
    URL,
    URLSearchParams,
    document: { addEventListener: (type, fn) => { if (type === 'click') clickHandler = fn; } },
    recordShelfAnchor: () => {},
    stopPolling: () => {},
    closeConfirmModal: () => {},
    closeModal: () => {},
    route: async () => {},
  });
  vm.runInContext([
    extractSlice('  function navigate(', "  document.addEventListener('click', (e) =>"),
    extractSlice("  document.addEventListener('click', (e) => {", "  window.addEventListener('popstate'"),
  ].join('\n'), ctx);
  ctx.navigate = (url) => navCalls.push(url);

  function click(href, state, length) {
    history.state = state;
    history.length = length;
    let prevented = false;
    const link = {
      getAttribute: (name) => (name === 'href' ? href : null),
      hasAttribute: (name) => name === 'data-nav-back',
      closest: (selector) => (selector === 'a[data-nav]' ? link : null),
    };
    clickHandler({
      target: { closest: (selector) => (selector === 'a[data-nav]' ? link : null) },
      metaKey: false,
      ctrlKey: false,
      shiftKey: false,
      altKey: false,
      button: 0,
      preventDefault: () => { prevented = true; },
    });
    return prevented;
  }

  assert.equal(click('/series/S1', { fromPath: '/series/S1' }, 2), true);
  assert.deepEqual(backCalls, [true]);
  assert.deepEqual(navCalls, []);

  assert.equal(click('/series/S2', { fromPath: '/series/S1' }, 2), true);
  assert.deepEqual(navCalls, ['/series/S2']);

  assert.equal(click('/series/S1', { fromPath: '/series/S1' }, 1), true);
  assert.deepEqual(navCalls, ['/series/S2', '/series/S1']);
});

test('reader return silently refreshes readlist and history views without resetting scroll', async () => {
  const calls = { readlist: [], history: [] };
  const ctx = vm.createContext({
    document: { querySelectorAll: () => [], querySelector: () => null, getElementById: () => null },
    URLSearchParams,
    CSS: { escape: (value) => String(value) },
    localStorage: { getItem: () => null, setItem: () => {}, key: () => null, length: 0 },
    location: { pathname: '/readlists/rl1', search: '', origin: 'http://alpha.test' },
    window: { scrollX: 0, scrollY: 0, scrollTo: () => {}, addEventListener: () => {} },
    routeSeq: 1,
    state: { auth: { authenticated: true, userId: 'u1' }, coverVer: 1, libraries: [] },
    currentUserId: () => 'u1',
    esc: (value) => String(value ?? ''),
    api: async () => ({}),
    renderReadListDetail: async (id, opts) => { calls.readlist.push([id, opts]); },
    renderHistory: async (opts) => { calls.history.push(opts); },
  });
  vm.runInContext(extractSlice('  // --- Reader Return Silent Refresh ---', '  // --- Router ---'), ctx);
  await ctx.handleReaderReturn({ seriesId: 's1' });
  assert.deepEqual(JSON.parse(JSON.stringify(calls.readlist)), [['rl1', { silent: true, throwOnAccessError: true }]]);
  assert.deepEqual(calls.history, []);

  ctx.location.pathname = '/history';
  await ctx.handleReaderReturn({ seriesId: 's1' });
  assert.deepEqual(JSON.parse(JSON.stringify(calls.history)), [{ silent: true, throwOnAccessError: true }]);
});

function createAppStub() {
  return {
    innerHTML: '',
    style: { visibility: '' },
    _attrs: new Set(),
    setAttribute(name) { this._attrs.add(name); },
    removeAttribute(name) { this._attrs.delete(name); },
    hasAttribute(name) { return this._attrs.has(name); },
  };
}

function readerReturnHarness({
  pathname = '/',
  search = '',
  uid = 'u1',
  apiHandler,
  renderers = {},
  querySelectorAll,
  getElementById,
  visibilityState = 'visible',
} = {}) {
  const calls = {
    home: 0,
    series: [],
    books: [],
    libraries: [],
    collections: [],
    readlists: [],
    history: [],
    api: [],
    routed: 0,
    scrolls: [],
    timers: [],
  };
  const appEl = createAppStub();
  const contentEl = { innerHTML: '' };
  const retryBtn = { id: 'btn-bfcache-retry', disabled: false, textContent: '重试', onclick: null };
  const document = {
    visibilityState,
    title: '旧作品 · MangaAlpha',
    querySelectorAll: querySelectorAll || (() => []),
    querySelector: () => null,
    getElementById: getElementById || ((id) => {
      if (id === 'app') return appEl;
      if (id === 'page-content') return contentEl;
      if (id === 'btn-bfcache-retry') return retryBtn;
      return null;
    }),
    addEventListener: () => {},
  };
  const ctx = vm.createContext({
    document,
    window: { scrollX: 3, scrollY: 40, scrollTo: (x, y) => calls.scrolls.push([x, y]), addEventListener: () => {} },
    location: { pathname, search, origin: 'http://alpha.test' },
    URLSearchParams,
    state: {
      auth: { authenticated: true, userId: uid },
      libraries: [],
      coverVer: 1,
      seriesDetailReqSeq: 0,
    },
    routeSeq: 1,
    currentUserId: () => uid,
    esc: (value) => String(value ?? ''),
    displayPref: () => 0,
    mergedWorks: () => false,
    api: async (url, opts) => {
      calls.api.push({ url, opts });
      return apiHandler ? apiHandler(url, opts) : {};
    },
    renderHome: async () => { calls.home += 1; },
    renderSeriesDetail: renderers.renderSeriesDetail
      || (async (id, opts) => { calls.series.push([id, opts]); return true; }),
    renderBookDetail: renderers.renderBookDetail
      || (async (id, opts) => { calls.books.push([id, opts]); }),
    renderLibraries: renderers.renderLibraries
      || (async (id, opts) => { calls.libraries.push([id, opts]); }),
    renderReadListDetail: renderers.renderReadListDetail
      || (async (id, opts) => { calls.readlists.push([id, opts]); return true; }),
    renderCollectionDetail: renderers.renderCollectionDetail
      || (async (id, opts) => { calls.collections.push([id, opts]); }),
    renderHistory: renderers.renderHistory
      || (async (opts) => { calls.history.push(opts); }),
    route: async () => { calls.routed += 1; },
    renderShell: renderers.renderShell,
    setTimeout: (fn, ms) => {
      calls.timers.push({ fn, ms });
      return calls.timers.length;
    },
    clearTimeout: () => {},
    Date,
    Number,
    String,
    Boolean,
    JSON,
    Math,
    Array,
    Object,
    Map,
    Set,
    Promise,
    console,
  });
  vm.runInContext(extractSlice('  // --- Reader Return Silent Refresh ---', '  // --- Router ---'), ctx);
  return { ctx, calls, appEl, contentEl, document, retryBtn };
}

function revokedError(status = 403) {
  return Object.assign(new Error(status === 404 ? 'not found' : 'forbidden'), { status });
}

test('reader return asks every access-checked surface to surface revoked access', async () => {
  const explicit = { failOnAccessError: true };

  const series = readerReturnHarness({ pathname: '/series/s1' });
  await series.ctx.handleReaderReturn({ seriesId: 's1' }, explicit);
  assert.deepEqual(JSON.parse(JSON.stringify(series.calls.series)), [['s1', { silent: true, throwOnAccessError: true, throwOnError: true }]]);

  const book = readerReturnHarness({ pathname: '/books/b1' });
  await book.ctx.handleReaderReturn({ seriesId: 's1' }, explicit);
  assert.deepEqual(JSON.parse(JSON.stringify(book.calls.books)), [['b1', { silent: true, throwOnAccessError: true, throwOnError: true }]]);

  const readlist = readerReturnHarness({ pathname: '/readlists/rl1' });
  await readlist.ctx.handleReaderReturn({ seriesId: 's1' }, explicit);
  assert.deepEqual(JSON.parse(JSON.stringify(readlist.calls.readlists)), [['rl1', { silent: true, throwOnAccessError: true, throwOnError: true }]]);

  const history = readerReturnHarness({ pathname: '/history' });
  await history.ctx.handleReaderReturn({ seriesId: 's1' }, explicit);
  assert.deepEqual(JSON.parse(JSON.stringify(history.calls.history)), [{ silent: true, throwOnAccessError: true, throwOnError: true }]);

  const libraries = readerReturnHarness({
    pathname: '/libraries/lib1',
    apiHandler: (url) => (url === '/api/v1/libraries' ? [{ id: 'lib1' }] : {}),
  });
  libraries.ctx.state.libraries = [{ id: 'old' }];
  await libraries.ctx.handleReaderReturn({ seriesId: 's1' }, explicit);
  assert.deepEqual(JSON.parse(JSON.stringify(libraries.calls.libraries)), [['lib1', { silent: true, throwOnAccessError: true, throwOnError: true }]]);

  const collection = readerReturnHarness({ pathname: '/collections/c1' });
  await collection.ctx.handleReaderReturn({ seriesId: 's1' }, explicit);
  assert.deepEqual(collection.calls.api.map((entry) => entry.url), ['/api/v1/collections/c1/series?unpaged=true']);

  const home = readerReturnHarness({
    pathname: '/',
    apiHandler: (url) => (url === '/api/v1/libraries' ? [{ id: 'lib2' }] : {}),
  });
  home.ctx.state.libraries = [{ id: 'lib1' }];
  await home.ctx.handleReaderReturn({ seriesId: 's1' }, explicit);
  assert.equal(home.calls.home, 1, 'home rerenders when the visible library set changed');
});

test('normal reader return keeps transient refresh failures non-disruptive', async () => {
  for (const pathname of ['/series/s1', '/books/b1', '/readlists/rl1', '/history']) {
    const h = readerReturnHarness({ pathname });
    await h.ctx.handleReaderReturn({ seriesId: 's1' });
    const calls = pathname.startsWith('/series') ? h.calls.series
      : pathname.startsWith('/books') ? h.calls.books
        : pathname.startsWith('/readlists') ? h.calls.readlists : h.calls.history;
    const opts = calls[0][1] || calls[0];
    assert.deepEqual(JSON.parse(JSON.stringify(opts)), { silent: true, throwOnAccessError: true }, pathname);
    assert.equal(h.calls.routed, 0, pathname);
  }
});

test('reader return clears protected DOM and reroutes when any surface reports revoked access', async () => {
  const cases = [
    ['/series/s1', { renderSeriesDetail: async () => { throw revokedError(403); } }],
    ['/books/b1', { renderBookDetail: async () => { throw revokedError(404); } }],
    ['/readlists/rl1', { renderReadListDetail: async () => { throw revokedError(403); } }],
    ['/history', { renderHistory: async () => { throw revokedError(403); } }],
  ];
  for (const [pathname, renderers] of cases) {
    const h = readerReturnHarness({ pathname, renderers });
    h.appEl.innerHTML = 'stale protected content';
    await h.ctx.handleReaderReturn({ seriesId: 's1' }, { failOnAccessError: true });
    assert.equal(h.calls.routed, 1, pathname);
    assert.equal(h.appEl.innerHTML, '', pathname);
  }

  const libraries = readerReturnHarness({
    pathname: '/libraries',
    apiHandler: () => { throw revokedError(403); },
  });
  libraries.appEl.innerHTML = 'stale protected content';
  await libraries.ctx.handleReaderReturn({ seriesId: 's1' }, { failOnAccessError: true });
  assert.equal(libraries.calls.routed, 1);
  assert.equal(libraries.appEl.innerHTML, '');

  const collection = readerReturnHarness({
    pathname: '/collections/c1',
    apiHandler: () => { throw revokedError(404); },
  });
  collection.appEl.innerHTML = 'stale protected content';
  await collection.ctx.handleReaderReturn({ seriesId: 's1' }, { failOnAccessError: true });
  assert.equal(collection.calls.routed, 1);
  assert.equal(collection.appEl.innerHTML, '');

  const home = readerReturnHarness({
    pathname: '/',
    apiHandler: () => { throw revokedError(403); },
  });
  home.appEl.innerHTML = 'stale protected content';
  await home.ctx.handleReaderReturn({ seriesId: 's1' }, { failOnAccessError: true });
  assert.equal(home.calls.routed, 1);
  assert.equal(home.appEl.innerHTML, '');
});

test('bfcache visibility recheck fails closed on 5xx or network errors across protected surfaces', async () => {
  const transient = (status) => Object.assign(new Error(status ? 'service unavailable' : 'network down'), status ? { status } : {});
  const cases = [
    ['/series/s1', { renderers: { renderSeriesDetail: async () => { throw transient(503); } } }],
    ['/books/b1', { renderers: { renderBookDetail: async () => { throw transient(503); } } }],
    ['/readlists/rl1', { renderers: { renderReadListDetail: async () => { throw transient(503); } } }],
    ['/history', { renderers: { renderHistory: async () => { throw transient(0); } } }],
    ['/libraries/lib1', { apiHandler: () => { throw transient(503); } }],
    ['/collections/c1', { apiHandler: () => { throw transient(0); } }],
    ['/', { apiHandler: () => { throw transient(503); } }],
  ];
  for (const [pathname, setup] of cases) {
    const h = readerReturnHarness({ pathname, ...setup });
    h.appEl.innerHTML = 'stale protected content';
    h.document.title = '已撤权的漫画 · MangaAlpha';
    await h.ctx.handleReaderReturn({ seriesId: 's1', syncPending: true }, { failOnAccessError: true });
    assert.equal(h.calls.routed, 0, `${pathname} must not route away from the retry screen`);
    assert.equal(h.appEl.innerHTML.includes('stale protected content'), false, pathname);
    assert.match(h.appEl.innerHTML, /暂时无法验证当前页面的最新内容与访问权限/, pathname);
    assert.match(h.appEl.innerHTML, /id="btn-bfcache-retry"/, pathname);
    assert.match(h.appEl.innerHTML, /href="\/" data-nav/, pathname);
    assert.equal(h.document.title, 'MangaAlpha', `${pathname} must scrub the revoked title`);
    assert.equal(h.appEl.style.visibility, '', pathname);
    assert.equal(h.appEl.hasAttribute('inert'), false, pathname);
    assert.equal(h.calls.timers.length, 0, 'no progress recheck may run over the fail-closed error screen');
    await h.retryBtn.onclick();
    assert.equal(h.calls.routed, 1, `${pathname} retry re-renders the current URL`);
  }
});

test('revoked access resets the document title as well as the protected DOM', async () => {
  const h = readerReturnHarness({
    pathname: '/series/s1',
    renderers: { renderSeriesDetail: async () => { throw revokedError(403); } },
  });
  h.document.title = '已撤权的漫画 · MangaAlpha';
  await h.ctx.handleReaderReturn({ seriesId: 's1' }, { failOnAccessError: true });
  assert.equal(h.calls.routed, 1);
  assert.equal(h.appEl.innerHTML, '');
  assert.equal(h.document.title, 'MangaAlpha');
  assert.equal(h.appEl.style.visibility, '');
  assert.equal(h.appEl.hasAttribute('inert'), false);
});

test('reader return reroutes when the current library disappeared from the account', async () => {
  const h = readerReturnHarness({
    pathname: '/libraries/lib1',
    apiHandler: (url) => (url === '/api/v1/libraries' ? [{ id: 'lib2' }] : {}),
  });
  h.appEl.innerHTML = 'stale library shelf';
  await h.ctx.handleReaderReturn({ seriesId: 's1' }, { failOnAccessError: true });
  assert.equal(h.calls.routed, 1);
  assert.equal(h.appEl.innerHTML, '');
  assert.equal(h.calls.libraries.length, 0, 'the vanished library is never rendered');
});

test('reader return performs one bounded recheck when progress was still syncing', async () => {
  const h = readerReturnHarness({ pathname: '/history' });
  await h.ctx.handleReaderReturn({ seriesId: 's1', syncPending: true }, { failOnAccessError: true });
  assert.equal(h.calls.history.length, 1);
  assert.equal(h.calls.timers.length, 1);
  assert.equal(h.calls.timers[0].ms, 450);
  h.calls.timers[0].fn();
  await new Promise((resolve) => setImmediate(resolve));
  assert.equal(h.calls.history.length, 2, 'the recheck refreshes once the progress write lands');
  assert.equal(h.calls.timers.length, 1, 'the recheck is one-shot, never a polling loop');
});

test('reader return cancels the sync recheck when the route, user or visibility moved on', async () => {
  const moved = readerReturnHarness({ pathname: '/history' });
  await moved.ctx.handleReaderReturn({ seriesId: 's1', syncPending: true }, { failOnAccessError: true });
  moved.ctx.location.pathname = '/series/s1';
  moved.calls.timers[0].fn();
  await new Promise((resolve) => setImmediate(resolve));
  assert.equal(moved.calls.history.length, 1);

  const hidden = readerReturnHarness({ pathname: '/history', visibilityState: 'hidden' });
  await hidden.ctx.handleReaderReturn({ seriesId: 's1', syncPending: true }, { failOnAccessError: true });
  hidden.calls.timers[0].fn();
  await new Promise((resolve) => setImmediate(resolve));
  assert.equal(hidden.calls.history.length, 1, 'background tabs do not recheck');
});

test('silent history refresh keeps loaded pages, expanded groups and scroll', async () => {
  const apiPages = [];
  const toggleBtn = {
    _attrs: new Map(),
    textContent: '',
    getAttribute(name) { return name === 'data-hist-count' ? '2' : 'g1'; },
    setAttribute(name, value) { this._attrs.set(name, value); },
  };
  const childrenList = {
    hidden: true,
    removeAttribute(name) { if (name === 'hidden') this.hidden = false; },
    hasAttribute(name) { return name === 'hidden' && this.hidden; },
    setAttribute(name) { if (name === 'hidden') this.hidden = true; },
  };
  const content = {
    innerHTML: '',
    querySelector(sel) {
      if (sel === 'button[data-hist-toggle="g1"]') return toggleBtn;
      if (sel === '[data-hist-children="g1"]') return childrenList;
      return null;
    },
    querySelectorAll() { return []; },
  };
  const scrolls = [];
  const ctx = vm.createContext({
    routeSeq: 1,
    location: { pathname: '/history', search: '' },
    state: { historyView: { key: '|0', pages: 3 } },
    window: { scrollX: 0, scrollY: 240, scrollTo: (x, y) => scrolls.push([x, y]) },
    document: {
      title: '',
      querySelectorAll: (sel) => (sel === '[data-hist-toggle][aria-expanded="true"]'
        ? [{ getAttribute: () => 'g1' }] : []),
      getElementById: (id) => {
        if (id === 'page-content') return content;
        if (id === 'history-filter-form' || id === 'btn-history-refresh' || id === 'history-merge-bgm') return {};
        return null;
      },
    },
    URLSearchParams,
    api: async (url) => {
      apiPages.push(url);
      return { content: [], totalElements: 0, totalPages: 3 };
    },
    ensureLibrariesLoaded: async () => {},
    mergedWorks: () => false,
    groupHistoryDays: () => [{ label: '今天', entries: [{}] }],
    renderHistoryEntryHTML: () => '<div></div>',
    historyDayKey: () => '',
    historyTimestampMs: () => 0,
    esc: (value) => String(value ?? ''),
    renderShell: () => {},
    navigate: () => {},
    toast: () => {},
    CSS: { escape: (value) => String(value) },
    localStorage: { getItem: () => null, setItem: () => {} },
    Date,
    Number,
    String,
    Boolean,
    JSON,
    Math,
    Array,
    Object,
    Promise,
    console,
  });
  vm.runInContext([
    'var historyRenderSeq = 0;',
    extractSlice('  async function renderHistory(', '  // --- Personal Account Settings Page (/account) ---'),
  ].join('\n'), ctx);

  await ctx.renderHistory({ silent: true });
  assert.equal(apiPages.length, 3, 'every previously loaded page is refreshed');
  assert.match(apiPages[2], /page=2/);
  assert.equal(ctx.state.historyView.pages, 3);
  assert.equal(toggleBtn._attrs.get('aria-expanded'), 'true');
  assert.match(toggleBtn.textContent, /▾ 收起当天其余 2 卷/);
  assert.equal(childrenList.hidden, false);
  assert.deepEqual(scrolls, [[0, 240]]);
});

test('silent history refresh never truncates more than ten loaded pages', async () => {
  const apiPages = [];
  const content = { innerHTML: '', querySelector: () => null, querySelectorAll: () => [] };
  const ctx = vm.createContext({
    routeSeq: 1,
    location: { pathname: '/history', search: '' },
    state: { historyView: { key: '|0', pages: 12 } },
    window: { scrollX: 0, scrollY: 0, scrollTo: () => {} },
    document: {
      title: '',
      querySelectorAll: () => [],
      getElementById: (id) => {
        if (id === 'page-content') return content;
        if (id === 'history-filter-form' || id === 'btn-history-refresh' || id === 'history-merge-bgm') return {};
        return null;
      },
    },
    URLSearchParams,
    api: async (url) => {
      apiPages.push(url);
      return { content: [], totalElements: 0, totalPages: 12 };
    },
    ensureLibrariesLoaded: async () => {},
    mergedWorks: () => false,
    groupHistoryDays: () => [],
    renderHistoryEntryHTML: () => '',
    historyDayKey: () => '',
    historyTimestampMs: () => 0,
    esc: (value) => String(value ?? ''),
    renderShell: () => {},
    navigate: () => {},
    toast: () => {},
    CSS: { escape: (value) => String(value) },
    localStorage: { getItem: () => null, setItem: () => {} },
    Date,
    Number,
    String,
    Boolean,
    JSON,
    Math,
    Array,
    Object,
    Promise,
    console,
  });
  vm.runInContext([
    'var historyRenderSeq = 0;',
    extractSlice('  async function renderHistory(', '  // --- Personal Account Settings Page (/account) ---'),
  ].join('\n'), ctx);

  await ctx.renderHistory({ silent: true });
  assert.equal(apiPages.length, 12, 'all twelve loaded pages are refreshed');
  assert.match(apiPages[11], /page=11/);
  assert.equal(ctx.state.historyView.pages, 12);
});

test('a stale readlist render cannot overwrite a newer navigation', async () => {
  let resolveStale;
  const staleGate = new Promise((resolve) => { resolveStale = resolve; });
  const apiCalls = [];
  const ctx = vm.createContext({
    routeSeq: 1,
    location: { pathname: '/readlists/rl1' },
    window: { scrollX: 0, scrollY: 0, scrollTo: () => {} },
    document: { title: '', getElementById: () => null },
    state: { coverVer: 1 },
    esc: (value) => String(value ?? ''),
    ensureLibrariesLoaded: async () => {},
    api: async (url) => {
      apiCalls.push(url);
      if (url.includes('/rl1')) return staleGate;
      throw new Error('gone');
    },
    Date,
    Number,
    String,
    Boolean,
    JSON,
    Math,
    Array,
    Object,
    Promise,
    console,
  });
  vm.runInContext([
    'var readListRenderSeq = 0;',
    extractSlice('  async function renderReadListDetail(', '  // --- Reading History Timeline (/history) ---'),
  ].join('\n'), ctx);
  const stale = ctx.renderReadListDetail('rl1', { silent: true });
  const fresh = ctx.renderReadListDetail('rl2', { silent: true });
  resolveStale({ name: 'rl1' });
  assert.equal(await stale, false, 'the superseded render is discarded');
  assert.equal(await fresh, false);
  assert.equal(ctx.readListRenderSeq, 2);
  assert.equal(apiCalls.filter((url) => url.includes('/rl1')).length, 2);
});

test('home bfcache return clears DOM and reroutes when target series access is revoked', async () => {
  const card = { getAttribute: (name) => (name === 'data-series-id' ? 's1' : null) };
  const h = readerReturnHarness({
    pathname: '/',
    querySelectorAll: (selector) => (selector === '[data-series-id]' ? [card] : []),
    apiHandler: (url) => {
      if (url === '/api/v1/series/s1') throw revokedError(403);
      return url === '/api/v1/libraries' ? [] : {};
    },
  });
  h.appEl.innerHTML = 'stale home with series s1';
  await h.ctx.handleReaderReturn({ seriesId: 's1' }, { failOnAccessError: true });
  assert.equal(h.calls.routed, 1);
  assert.equal(h.appEl.innerHTML, '');
});

test('collection bfcache return rerenders when partial library revocation hides rendered cards', async () => {
  const cards = ['s1', 's2'].map((sid) => ({
    getAttribute: (name) => (name === 'data-series-id' ? sid : null),
  }));
  const h = readerReturnHarness({
    pathname: '/collections/c1',
    querySelectorAll: (selector) => (selector === '[data-series-id]' ? cards : []),
    apiHandler: (url) => {
      if (url === '/api/v1/collections/c1/series?unpaged=true') {
        return { content: [{ id: 's1' }] };
      }
      return {};
    },
  });
  await h.ctx.handleReaderReturn({ seriesId: 's1' }, { failOnAccessError: true });
  assert.deepEqual(
    JSON.parse(JSON.stringify(h.calls.collections)),
    [['c1', { throwOnAccessError: true, throwOnError: true }]],
  );
  assert.deepEqual(h.calls.scrolls, [[3, 40]]);
});

function fullBfcacheHarness({
  pathname = '/series/s1',
  search = '',
  auth = {},
  status,
  apiHandler,
  onNavigate,
  handleReaderReturn: customReaderReturn,
} = {}) {
  const authState = {
    claimed: true,
    authenticated: true,
    userId: 'u1',
    isAdmin: false,
    allowNsfw: false,
    showNsfw: false,
    ...auth,
  };
  const calls = { route: [], navigate: [], api: [], returns: [], cleared: 0, recoverUnauthorized: 0, coverBumps: 0 };
  const location = { pathname, search, origin: 'http://alpha.test' };
  const appEl = createAppStub();
  appEl.innerHTML = 'protected sensitive content';
  const retryBtn = { id: 'btn-bfcache-retry', disabled: false, textContent: '重试', isConnected: true, onclick: null };
  const document = {
    visibilityState: 'visible',
    title: '敏感作品 · MangaAlpha',
    getElementById: (id) => {
      if (id === 'app') return appEl;
      if (id === 'btn-bfcache-retry') return retryBtn;
      return null;
    },
    querySelectorAll: () => [],
  };
  let apiImpl = apiHandler || (async () => status);
  const ctx = vm.createContext({
    document,
    location,
    URLSearchParams,
    sessionStorage: { getItem: () => null, setItem: () => {}, removeItem: () => {} },
    localStorage: { getItem: () => null, setItem: () => {}, removeItem: () => {} },
    Date,
    Number,
    String,
    Boolean,
    JSON,
    Math,
    Array,
    Object,
    Map,
    Set,
    Promise,
    AbortController,
    setTimeout,
    clearTimeout,
    console,
    routeSeq: 1,
    state: { auth: authState, authCheckedAt: 99 },
    esc: (v) => String(v ?? ''),
    currentUserId: () => (ctx.state.auth.authenticated ? ctx.state.auth.userId || '' : ''),
    route: async (opts) => { calls.route.push(opts || {}); },
    navigate: (url, replace) => {
      calls.navigate.push({ url, replace });
      if (onNavigate) onNavigate(url, replace, location);
      else location.pathname = String(url).split('?')[0];
    },
    api: async (url, opts) => {
      calls.api.push({ url, opts });
      return apiImpl(url, opts);
    },
    handleReaderReturn: customReaderReturn || (async (detail, opts) => { calls.returns.push({ detail, opts }); }),
    closeModal: () => {},
    closeConfirmModal: () => {},
    stopPolling: () => {},
    teardownShelfObserver: () => {},
    clearProtectedDom: () => {
      calls.cleared += 1;
      appEl.innerHTML = '';
      appEl.style.visibility = '';
      appEl.removeAttribute('inert');
      document.title = 'MangaAlpha';
    },
    recoverUnauthorized: () => { calls.recoverUnauthorized += 1; },
    bumpCoverVersion: () => { calls.coverBumps += 1; },
  });
  vm.runInContext(bfcacheSource, ctx);
  const origClear = ctx.clearProtectedDom;
  ctx.clearProtectedDom = () => {
    calls.cleared += 1;
    origClear();
  };
  return {
    ctx,
    calls,
    location,
    appEl,
    document,
    retryBtn,
    setApiHandler: (handler) => { apiImpl = handler; },
  };
}

test('P1A bfcache handles 401/403 redirect, non-2xx fail-closed (409/500/502), downgrade and uncovered routes', async () => {
  // 1. 401 / 403 on session endpoint clears auth/DOM and redirects to /login?redirect=...
  for (const statusCode of [401, 403]) {
    const h = fullBfcacheHarness({
      pathname: '/series/s1',
      search: '?v=2',
      apiHandler: async () => { throw Object.assign(new Error('denied'), { status: statusCode }); },
    });
    await h.ctx.handleBfcacheReturn();
    assert.equal(h.calls.cleared, 1);
    assert.equal(h.ctx.state.auth.authenticated, false);
    assert.equal(h.calls.navigate.length, 1);
    assert.equal(h.calls.navigate[0].url, '/login?redirect=%2Fseries%2Fs1%3Fv%3D2');
    assert.equal(h.appEl.innerHTML, '');
  }

  // 2. Non-2xx (409/429/500/502) and network TypeError fail closed: clear DOM, keep URL, unmask & render retry UI
  for (const err of [
    Object.assign(new Error('conflict'), { status: 409 }),
    Object.assign(new Error('rate limit'), { status: 429 }),
    Object.assign(new Error('server error'), { status: 500 }),
    Object.assign(new Error('bad gateway'), { status: 502 }),
    new TypeError('Failed to fetch'),
  ]) {
    const h = fullBfcacheHarness({
      pathname: '/series/s1',
      apiHandler: async () => { throw err; },
    });
    await h.ctx.handleBfcacheReturn();
    assert.equal(h.calls.cleared, 1);
    assert.equal(h.calls.navigate.length, 0, 'transient errors must preserve original URL');
    assert.equal(h.location.pathname, '/series/s1');
    assert.equal(h.appEl.style.visibility, '');
    assert.equal(h.appEl.hasAttribute('inert'), false);
    assert.equal(h.document.title, 'MangaAlpha');
    assert.match(h.appEl.innerHTML, /id="btn-bfcache-retry"/);
    assert.match(h.appEl.innerHTML, /href="\/" data-nav/);
  }

  // 3. Permission downgrade (isAdmin true->false, allowNsfw true->false) and uncovered routes rerun full route()
  const downgraded = fullBfcacheHarness({
    pathname: '/series/s1',
    auth: { isAdmin: true, allowNsfw: true, showNsfw: true },
    status: { claimed: true, authenticated: true, userId: 'u1', isAdmin: false, allowNsfw: true, showNsfw: true },
  });
  await downgraded.ctx.handleBfcacheReturn();
  assert.equal(downgraded.calls.cleared, 1);
  assert.equal(downgraded.calls.route.length, 1);
  assert.equal(downgraded.calls.returns.length, 0);

  const nsfwRevoked = fullBfcacheHarness({
    pathname: '/series/s1',
    auth: { isAdmin: false, allowNsfw: true, showNsfw: true },
    status: { claimed: true, authenticated: true, userId: 'u1', isAdmin: false, allowNsfw: false, showNsfw: true },
  });
  await nsfwRevoked.ctx.handleBfcacheReturn();
  assert.equal(nsfwRevoked.calls.cleared, 1);
  assert.equal(nsfwRevoked.calls.route.length, 1);
  assert.equal(nsfwRevoked.calls.returns.length, 0);

  for (const uncovered of ['/admin', '/account', '/collections', '/readlists', '/kobo-send']) {
    const u = fullBfcacheHarness({
      pathname: uncovered,
      auth: { isAdmin: true },
      status: { claimed: true, authenticated: true, userId: 'u1', isAdmin: true, allowNsfw: false, showNsfw: false },
    });
    await u.ctx.handleBfcacheReturn();
    assert.equal(u.calls.cleared, 1, uncovered);
    assert.equal(u.calls.route.length, 1, uncovered);
    assert.equal(u.calls.returns.length, 0, uncovered);
  }

  // 4. Non-USER_CONTEXT_MISMATCH 409 in handleReaderReturn must NOT bypass fail-closed retry UI
  const rr409 = readerReturnHarness({
    pathname: '/series/s1',
    renderers: {
      renderSeriesDetail: async () => { throw Object.assign(new Error('stale version'), { status: 409, code: 'CONFLICT' }); },
    },
  });
  rr409.appEl.innerHTML = 'stale sensitive detail';
  await rr409.ctx.handleReaderReturn({ seriesId: 's1' }, { failOnAccessError: true });
  assert.equal(rr409.calls.routed, 0);
  assert.match(rr409.appEl.innerHTML, /暂时无法验证当前页面的最新内容与访问权限/);
  assert.match(rr409.appEl.innerHTML, /id="btn-bfcache-retry"/);
  assert.equal(rr409.document.title, 'MangaAlpha');
});

test('P1A smooth visibilitychange preserves DOM/modal on transient failures and clears on 401 or downgrade', async () => {
  // 1. 502 / TypeError / timeout silently keep existing DOM untouched
  for (const err of [
    Object.assign(new Error('bad gateway'), { status: 502 }),
    new TypeError('Failed to fetch'),
  ]) {
    const h = fullBfcacheHarness({
      pathname: '/series/s1',
      auth: { isAdmin: true, allowNsfw: true, showNsfw: true },
      apiHandler: async () => { throw err; },
    });
    h.appEl.innerHTML = 'active reading series + open edit modal';
    await h.ctx.handleVisibilityAuthCheck({ minIntervalMs: 0 });
    assert.equal(h.calls.cleared, 0);
    assert.equal(h.calls.route.length, 0);
    assert.equal(h.calls.recoverUnauthorized, 0);
    assert.equal(h.appEl.innerHTML, 'active reading series + open edit modal');
    assert.equal(h.ctx.state.auth.authenticated, true);
  }

  // Timeout on visibility check is also silently ignored
  const hang = fullBfcacheHarness({
    pathname: '/series/s1',
    apiHandler: () => new Promise(() => {}),
  });
  hang.appEl.innerHTML = 'active page kept';
  await hang.ctx.handleVisibilityAuthCheck({ authTimeoutMs: 25, minIntervalMs: 0 });
  assert.equal(hang.calls.cleared, 0);
  assert.equal(hang.appEl.innerHTML, 'active page kept');

  // 2. Throttle avoids duplicate checks within minIntervalMs
  const throttled = fullBfcacheHarness({
    status: { claimed: true, authenticated: true, userId: 'u1', isAdmin: false, allowNsfw: false, showNsfw: false },
  });
  await throttled.ctx.handleVisibilityAuthCheck({ minIntervalMs: 5000 });
  await throttled.ctx.handleVisibilityAuthCheck({ minIntervalMs: 5000 });
  assert.equal(throttled.calls.api.length, 1);

  // 3. Explicit 401 and isAdmin downgrade clear DOM and trigger recovery/routing
  const unauth = fullBfcacheHarness({
    pathname: '/admin',
    auth: { isAdmin: true },
    apiHandler: async () => { throw Object.assign(new Error('unauthorized'), { status: 401 }); },
  });
  await unauth.ctx.handleVisibilityAuthCheck({ minIntervalMs: 0 });
  assert.equal(unauth.calls.cleared, 1);
  assert.equal(unauth.calls.recoverUnauthorized, 1);

  const adminDropped = fullBfcacheHarness({
    pathname: '/admin',
    auth: { isAdmin: true },
    status: { claimed: true, authenticated: true, userId: 'u1', isAdmin: false, allowNsfw: false, showNsfw: false },
  });
  await adminDropped.ctx.handleVisibilityAuthCheck({ minIntervalMs: 0 });
  assert.equal(adminDropped.calls.cleared, 1);
  assert.equal(adminDropped.calls.route.length, 1);
  assert.equal(adminDropped.calls.coverBumps, 1, 'permission downgrade must bump cover version');

  const userSwitched = fullBfcacheHarness({
    pathname: '/series/s1',
    auth: { userId: 'u1', showNsfw: true },
    status: { claimed: true, authenticated: true, userId: 'u2', isAdmin: false, allowNsfw: false, showNsfw: false },
  });
  await userSwitched.ctx.handleBfcacheReturn();
  assert.equal(userSwitched.calls.cleared, 1);
  assert.equal(userSwitched.calls.route.length, 1);
  assert.equal(userSwitched.calls.coverBumps, 1, 'bfcache account switch must bump cover version');
});

test('P2A AbortController timeout & anti-double-click retry cover bfcache detail, cold route, recovery, and login', async () => {
  // 1. handleBfcacheReturn succeeds auth 200, then handleReaderReturn detail request hangs past timeoutMs
  const appEl = createAppStub();
  appEl.innerHTML = 'stale protected detail';
  const retryBtn = { id: 'btn-bfcache-retry', disabled: false, textContent: '重试', isConnected: true, onclick: null };
  let abortedSignals = 0;
  let routeResolve;
  let routeCalls = 0;
  const rrCtx = vm.createContext({
    document: {
      visibilityState: 'visible',
      title: '作品 · MangaAlpha',
      querySelectorAll: () => [],
      querySelector: () => null,
      getElementById: (id) => (id === 'app' ? appEl : id === 'btn-bfcache-retry' ? retryBtn : null),
      addEventListener: () => {},
    },
    window: { scrollX: 0, scrollY: 0, scrollTo: () => {}, addEventListener: () => {} },
    location: { pathname: '/series/s1', search: '', origin: 'http://alpha.test' },
    URLSearchParams,
    state: {
      auth: { claimed: true, authenticated: true, userId: 'u1', showNsfw: false },
      authCheckedAt: 0,
      libraries: [],
      seriesDetailReqSeq: 0,
    },
    routeSeq: 1,
    currentUserId: () => 'u1',
    esc: (v) => String(v ?? ''),
    displayPref: () => 0,
    mergedWorks: () => false,
    api: async (url, opts) => {
      if (url === '/admin/api/auth/status') {
        return { claimed: true, authenticated: true, userId: 'u1', showNsfw: false };
      }
      if (opts && opts.signal) {
        opts.signal.addEventListener('abort', () => { abortedSignals += 1; });
      }
      return new Promise(() => {});
    },
    renderSeriesDetail: async (_id, opts) => {
      if (opts && opts.signal) {
        return new Promise((_resolve, reject) => {
          opts.signal.addEventListener('abort', () => {
            abortedSignals += 1;
            reject(Object.assign(new Error('Aborted'), { name: 'AbortError' }));
          });
        });
      }
      return new Promise(() => {});
    },
    route: async () => {
      routeCalls += 1;
      return new Promise((r) => { routeResolve = r; });
    },
    AbortController,
    setTimeout,
    clearTimeout,
    Date,
    Number,
    String,
    Boolean,
    JSON,
    Math,
    Array,
    Object,
    Map,
    Set,
    Promise,
    console,
  });
  vm.runInContext(extractSlice('  // --- Reader Return Silent Refresh ---', '  // --- Router ---'), rrCtx);

  await rrCtx.handleBfcacheReturn({ authTimeoutMs: 25 });
  assert.ok(abortedSignals >= 1, 'detail timeout must abort underlying AbortController');
  assert.equal(appEl.style.visibility, '', 'app must unmask on detail timeout');
  assert.equal(appEl.hasAttribute('inert'), false);
  assert.equal(rrCtx.document.title, 'MangaAlpha');
  assert.match(appEl.innerHTML, /连接超时/);
  assert.match(appEl.innerHTML, /id="btn-bfcache-retry"/);

  // Anti-double-click lock during retry
  const firstClick = retryBtn.onclick();
  const secondClick = retryBtn.onclick();
  assert.equal(routeCalls, 1, 'double clicking retry while in flight must only invoke route once');
  routeResolve();
  await Promise.all([firstClick, secondClick]);

  // 2. Cold-start route() and recoverUnauthorized() timeout paths
  const makeRouteHarness = ({ pathname = '/series/s1', auth = {}, apiHandler }) => {
    const rApp = createAppStub();
    rApp.innerHTML = 'old stale';
    const rBtn = { id: 'btn-bfcache-retry', disabled: false, textContent: '重试', isConnected: true, onclick: null };
    const counts = { loginRenders: 0, navigates: 0 };
    const rCtx = vm.createContext({
      routeSeq: 0,
      state: {
        auth: { claimed: true, authenticated: false, userId: '', ...auth },
        authCheckedAt: 0,
        authTimeoutMs: 25,
      },
      location: { pathname, search: '' },
      history: { state: null, replaceState: (_s, _t, u) => { rCtx.location.pathname = String(u).split('?')[0]; } },
      document: {
        title: 'Old',
        getElementById: (id) => (id === 'app' ? rApp : id === 'btn-bfcache-retry' ? rBtn : null),
      },
      localStorage: { getItem: () => null, setItem: () => {} },
      URLSearchParams,
      AbortController,
      setTimeout,
      clearTimeout,
      Date,
      Number,
      String,
      Boolean,
      JSON,
      Math,
      Array,
      Object,
      Promise,
      api: apiHandler,
      closeActionMenu: () => {},
      stopPolling: () => {},
      teardownShelfObserver: () => {},
      closeConfirmModal: () => {},
      bumpCoverVersion: () => {},
      loadCoverVersion: () => {},
      resetDisplayPrefs: () => {},
      updateFooterVersion: () => {},
      renderShell: () => {},
      navigate: () => { counts.navigates += 1; },
      safeRedirectTarget: (v) => v,
      renderLogin: () => { counts.loginRenders += 1; },
      renderSetup: () => {},
      renderHome: async () => {},
      console,
    });
    const routeSlice = extractSlice('  async function route(', '  route();\n})();');
    vm.runInContext(`var routeSeq = 0;\n${routeSlice}`, rCtx);
    return { rCtx, rApp, rBtn, counts };
  };

  // Cold-start route hanging on /series/s1 shows retry card without bouncing to /setup or /login
  const coldHang = makeRouteHarness({ pathname: '/series/s1', apiHandler: () => new Promise(() => {}) });
  await coldHang.rCtx.route();
  assert.equal(coldHang.rCtx.location.pathname, '/series/s1');
  assert.equal(coldHang.counts.loginRenders, 0);
  assert.equal(coldHang.rApp.style.visibility, '');
  assert.match(coldHang.rApp.innerHTML, /id="btn-bfcache-retry"/);
  assert.match(coldHang.rApp.innerHTML, /连接超时/);

  // recoverUnauthorized -> /login with claimed:true & hanging auth/status falls through to login box
  const recoveredTimeout = makeRouteHarness({
    pathname: '/login',
    auth: { claimed: true, authenticated: false, recoveredUnauthorized: true },
    apiHandler: () => new Promise(() => {}),
  });
  await recoveredTimeout.rCtx.route();
  assert.equal(recoveredTimeout.counts.loginRenders, 1, 'recoverUnauthorized->/login never traps user behind blank screen on timeout');

  // 3. Login form submission aborts on timeout, shows error toast and re-enables submit button
  const loginFormSlice = extractSlice('  function renderLogin(', '  // --- Home View (/) ---');
  const loginToasts = [];
  const loginBtn = { disabled: false };
  const loginForm = { onsubmit: null };
  const loginNav = [];
  const lCtx = vm.createContext({
    state: { theme: 'light', themeMode: 'light', auth: { claimed: true, authenticated: false }, authTimeoutMs: 25 },
    document: {
      title: '',
      getElementById: (id) => {
        if (id === 'app') return createAppStub();
        if (id === 'login-theme-btn') return {};
        if (id === 'login-user') return { value: 'alice' };
        if (id === 'login-pass') return { value: 'password123' };
        if (id === 'login-submit') return loginBtn;
        if (id === 'login-form') return loginForm;
        return null;
      },
    },
    location: { search: '' },
    URLSearchParams,
    AbortController,
    setTimeout,
    clearTimeout,
    esc: (v) => String(v ?? ''),
    brandIconURL: () => '',
    themeButtonTitle: () => '',
    themeButtonLabel: () => '',
    isAndroidClient: () => false,
    androidSettingsLink: () => '',
    focusIfDesktop: () => {},
    bumpCoverVersion: () => {},
    resetDisplayPrefs: () => {},
    safeRedirectTarget: (v) => v,
    navigate: (u) => loginNav.push(u),
    toast: (msg, type) => loginToasts.push({ msg, type }),
    api: () => new Promise(() => {}),
    Date,
    Number,
    String,
    Boolean,
    Object,
    Array,
    Promise,
    console,
  });
  vm.runInContext(`
    ${extractSlice('  function resolveAuthTimeoutMs(', '  function isAdminAuth(')}
    ${loginFormSlice}
  `, lCtx);
  lCtx.renderLogin();
  await loginForm.onsubmit({ preventDefault: () => {} });
  assert.equal(loginBtn.disabled, false);
  assert.ok(loginToasts.some((t) => t.type === 'error' && /超时/.test(t.msg)));
  assert.equal(loginNav.length, 0);
});

test('P3A main site merges per-user localStorage pending progress, replays idempotently after grace period, and clears on reset', async () => {
  const localMap = new Map();
  const sessionMap = new Map();
  const timers = [];
  const apiCalls = [];
  let apiResponder = async () => ({});
  const pendingBookBadge = {
    attrs: { 'data-pending-sync-book': 'b1' },
    removed: false,
    getAttribute(n) { return this.attrs[n] || null; },
    remove() { this.removed = true; },
  };
  const pendingSeriesBadge = {
    attrs: { 'data-pending-sync-series': 's1' },
    removed: false,
    getAttribute(n) { return this.attrs[n] || null; },
    remove() { this.removed = true; },
  };
  const writerId = '0123456789abcdef0123456789abcdef';

  const ctx = vm.createContext({
    document: {
      visibilityState: 'visible',
      title: 'MangaAlpha',
      querySelectorAll: (sel) => {
        if (sel === '[data-pending-sync-book]') return pendingBookBadge.removed ? [] : [pendingBookBadge];
        if (sel === '[data-pending-sync-series]') return pendingSeriesBadge.removed ? [] : [pendingSeriesBadge];
        return [];
      },
      querySelector: () => null,
      getElementById: () => null,
      addEventListener: () => {},
    },
    window: { scrollX: 0, scrollY: 0, scrollTo: () => {}, addEventListener: () => {} },
    navigator: { onLine: true },
    location: { pathname: '/', search: '', origin: 'http://alpha.test' },
    URLSearchParams,
    state: {
      auth: { claimed: true, authenticated: true, userId: 'u1', showNsfw: false },
      libraries: [{ id: 'lib1', name: 'Lib 1' }],
      coverVer: 1,
      seriesDetailReqSeq: 0,
    },
    routeSeq: 1,
    currentUserId: () => (ctx.state.auth.authenticated ? ctx.state.auth.userId : ''),
    esc: (v) => String(v ?? ''),
    ...createHtmlHelpers((v) => String(v ?? '')),
    mergedWorks: () => false,
    seriesVersionURL: (id) => `/series/${id}`,
    coverThumbURL: (t, id) => `/${t}/${id}`,
    librarySourceText: () => 'Lib 1',
    displayPref: () => 8,
    isAdminUser: () => false,
    localStorage: {
      getItem: (k) => (localMap.has(k) ? localMap.get(k) : null),
      setItem: (k, v) => localMap.set(k, String(v)),
      removeItem: (k) => localMap.delete(k),
    },
    sessionStorage: {
      getItem: (k) => (sessionMap.has(k) ? sessionMap.get(k) : null),
      setItem: (k, v) => sessionMap.set(k, String(v)),
      removeItem: (k) => sessionMap.delete(k),
      get length() { return sessionMap.size; },
      key: (i) => Array.from(sessionMap.keys())[i] ?? null,
    },
    api: async (url, opts) => {
      apiCalls.push({ url, opts });
      return apiResponder(url, opts);
    },
    setTimeout: (fn, ms) => {
      timers.push({ fn, ms });
      return timers.length;
    },
    clearTimeout: () => {},
    Date,
    Number,
    String,
    Boolean,
    JSON,
    Math,
    Array,
    Object,
    Map,
    Set,
    Promise,
    console,
  });

  vm.runInContext([
    extractSlice('  function seriesCardHTML(', '  function posterSkeletonHTML('),
    extractSlice('  function renderHomeContinueHTML(', '  // --- Libraries Browse View ---'),
    extractSlice('  function historyTimestampMs(', '  function groupHistoryDays('),
    extractSlice('  function renderHistoryEntryHTML(', '  let historyRenderSeq = 0;'),
    extractSlice('  // --- Reader Return Silent Refresh ---', '  // --- Router ---'),
  ].join('\n'), ctx);

  // Legacy sessionStorage item migrates into localStorage and preserves JSON writerId format
  sessionMap.set('fk115_reader_progress_writer_v1:u1', JSON.stringify({ id: writerId, sequence: 3 }));
  sessionMap.set('fk115_reader_pending_progress_v1:u1:b_legacy', JSON.stringify({
    sequence: 3,
    updatedAt: Date.now() - 2000,
    payload: { page: 5, completed: false },
  }));
  const migratedMap = ctx.readPendingProgressMap('u1');
  assert.equal(migratedMap.b_legacy.page, 5);
  assert.equal(migratedMap.b_legacy.writerId, writerId);
  assert.equal(sessionMap.has('fk115_reader_pending_progress_v1:u1:b_legacy'), false);
  ctx.clearPendingProgressForBook('u1', 'b_legacy');
  pendingBookBadge.removed = false;
  pendingSeriesBadge.removed = false;

  // Seed user u1 and user u2 records (isolated!)
  const now = Date.now();
  localMap.set('fk115_reader_pending_progress_v1:u1', JSON.stringify({
    b1: {
      bookId: 'b1',
      seriesId: 's1',
      page: 14,
      totalPages: 30,
      completed: false,
      writerId,
      sequence: 7,
      updatedAt: now,
    },
  }));
  localMap.set('fk115_reader_pending_progress_v1:u2', JSON.stringify({
    b_other: {
      bookId: 'b_other',
      seriesId: 's_other',
      page: 22,
      totalPages: 25,
      completed: false,
      writerId,
      sequence: 9,
      updatedAt: now,
    },
  }));

  // Merging ignores u2 completely
  const otherBook = ctx.mergePendingBookProgress({ id: 'b_other', seriesId: 's_other', readProgress: { page: 1, completed: false } });
  assert.equal(otherBook.readProgress.page, 1);
  assert.equal(Boolean(otherBook._pendingSync), false);

  // Merging overlays u1 book progress + renders 待同步 on continue-reading, shelf card & history
  const contHtml = ctx.renderHomeContinueHTML({
    content: [{ id: 'b1', seriesId: 's1', name: 'Vol 1', seriesTitle: 'S1', media: { pagesCount: 30 }, readProgress: { page: 2, completed: false } }],
  });
  assert.match(contHtml, /第 14 \/ 30 页/);
  assert.match(contHtml, /data-pending-sync-book="b1">待同步/);

  const cardHtml = ctx.seriesCardHTML({ id: 's1', name: 'S1', booksCount: 1, booksUnreadCount: 1, booksReadCount: 0, oneshot: true });
  assert.match(cardHtml, /data-pending-sync-series="s1">待同步/);

  const histHtml = ctx.renderHistoryEntryHTML({
    primary: { id: 'b1', seriesId: 's1', name: 'Vol 1', seriesTitle: 'S1', media: { pagesCount: 30 }, readProgress: { page: 2, completed: false, readDate: '2026-01-01T00:00:00Z' } },
    others: [],
  });
  assert.match(histHtml, /第 14 \/ 30 页/);
  assert.match(histHtml, /data-pending-sync-book="b1">待同步/);

  // Multi-book detail startTarget picks updated pending page & readBooksCount
  const mergedDetail = ctx.mergePendingSeriesDetailTarget(
    's1',
    [ctx.mergePendingBookProgress({ id: 'b1', name: 'Vol 1', media: { pagesCount: 30 }, readProgress: { page: 2, completed: false } })],
    [{ id: 'b1', name: 'Vol 1', media: { pagesCount: 30 }, readProgress: { page: 2, completed: false } }],
    { bookId: 'b1', bookName: 'Vol 1', page: 2, completed: false, inProgress: true },
    0,
    1,
    false,
  );
  assert.equal(mergedDetail.startTarget.page, 14);

  // Grace period defers immediate PATCH when updatedAt is fresh
  await ctx.replayPendingProgressQueue();
  assert.equal(apiCalls.length, 0, 'must wait 500ms grace period before replaying fresh pending write');
  assert.equal(timers.length, 1);
  assert.ok(timers[0].ms > 0 && timers[0].ms <= 500);

  // On 503 during replay: retain record and badges
  apiResponder = async () => { throw Object.assign(new Error('503'), { status: 503 }); };
  await ctx.replayPendingProgressQueue({ immediate: true });
  assert.equal(apiCalls.length, 1);
  assert.equal(apiCalls[0].opts.method, 'PATCH');
  assert.equal(apiCalls[0].opts.headers['X-FK115-User-Id'], 'u1');
  assert.equal(apiCalls[0].opts.headers['X-FK115-Progress-Order'], `${writerId}:7`);
  assert.equal(localMap.has('fk115_reader_pending_progress_v1:u1'), true);
  assert.equal(pendingBookBadge.removed, false);
  assert.equal(pendingSeriesBadge.removed, false);

  // On 204 during next replay: clear u1 record, remove 待同步 badges, keep u2 untouched
  apiResponder = async () => ({});
  await ctx.replayPendingProgressQueue({ immediate: true });
  assert.equal(localMap.has('fk115_reader_pending_progress_v1:u1'), false);
  assert.equal(localMap.has('fk115_reader_pending_progress_v1:u2'), true);
  assert.equal(pendingBookBadge.removed, true);
  assert.equal(pendingSeriesBadge.removed, true);

  // 404 cleanup & manual clearPendingProgressForSeries
  localMap.set('fk115_reader_pending_progress_v1:u1', JSON.stringify({
    b404: { bookId: 'b404', seriesId: 's404', page: 3, totalPages: 10, completed: false, writerId, sequence: 1, updatedAt: now - 2000 },
  }));
  apiResponder = async () => { throw Object.assign(new Error('gone'), { status: 404 }); };
  await ctx.replayPendingProgressQueue({ immediate: true });
  assert.equal(localMap.has('fk115_reader_pending_progress_v1:u1'), false, '404 book must clear stale pending record');

  localMap.set('fk115_reader_pending_progress_v1:u1', JSON.stringify({
    b_reset: { bookId: 'b_reset', seriesId: 's_reset', page: 9, totalPages: 20, completed: false, writerId, sequence: 2, updatedAt: now },
  }));
  ctx.clearPendingProgressForSeries('u1', 's_reset', ['b_reset']);
  assert.equal(localMap.has('fk115_reader_pending_progress_v1:u1'), false, 'manual reset clears series pending records');
});

test('shelf and cover volume batch sizes fill rows with a headless fallback', () => {
  const h = createShelfHarness({ apiHandler: async () => [] });
  for (const [cols, expected] of [[7, 35], [6, 36], [5, 35], [4, 36], [3, 36], [2, 36], [1, 36], [0, 36], [NaN, 36]]) {
    assert.equal(h.ctx.alignedGridPageSize(36, cols), expected);
  }
  assert.equal(h.ctx.alignedGridPageSize(2, 7), 7);
  assert.equal(h.ctx.pageGridColumns({ clientWidth: 0 }), 1);
  vm.runInContext('const SERIES_BOOKS_BATCH_SIZE = 60;\n' + extractSlice(
    '  function seriesBooksBatchSize(', '  async function renderSeriesDetail(',
  ), h.ctx);
  assert.equal(h.ctx.seriesBooksBatchSize('cover', { clientWidth: 1250 }), 56);
  assert.equal(h.ctx.seriesBooksBatchSize('cover', { clientWidth: 1100 }), 60);
  assert.equal(h.ctx.seriesBooksBatchSize('cover', { clientWidth: 0 }), 60);
  assert.equal(h.ctx.seriesBooksBatchSize('list', { clientWidth: 1250 }), 60);
});

test('paged shelf refreshes at the same offset on a debounced resize and keeps pager requests contiguous', async () => {
  const pages = [];
  const h = createShelfHarness({
    search: '?page=3', pageSize: 36, infinite: false,
    apiHandler: async (url) => {
      if (!url.startsWith('/admin/api/bookshelf/series?')) return [];
      const params = new URLSearchParams(url.split('?')[1]);
      const page = Number(params.get('page'));
      const size = Number(params.get('size'));
      pages.push([page, size]);
      const content = Array.from({ length: size }, (_, i) => ({ id: `s${page * size + i}`, name: '作品' }));
      return { content, totalElements: 260, totalPages: Math.ceil(260 / size) };
    },
  });
  h.ctx.mergedWorks = () => true;
  h.doc.getElementById('page-content').clientWidth = 1286;
  h.win.innerWidth = 1350;
  await h.ctx.renderLibraries('lib1');
  assert.deepEqual(pages, [[3, 35]]);

  h.doc.getElementById('page-content').clientWidth = 1140;
  const resize = h.win.events.get('resize');
  resize();
  resize();
  await new Promise((resolve) => setTimeout(resolve, 225));
  assert.deepEqual(pages, [[3, 35], [2, 36]]);
  assert.equal(h.replacedURLs.at(-1), '/libraries/lib1?page=2');
  assert.equal(h.doc.getElementById('library-cards').querySelectorAll('[data-series-id]')[0].getAttribute('data-series-id'), 's72');

  h.doc.getElementById('page-content').clientWidth = 1286;
  h.win.events.get('resize')();
  await new Promise((resolve) => setTimeout(resolve, 225));
  assert.deepEqual(pages, [[3, 35], [2, 36], [3, 35]]);
  assert.equal(h.replacedURLs.at(-1), '/libraries/lib1?page=3');
  assert.equal(h.doc.getElementById('library-cards').querySelectorAll('[data-series-id]')[0].getAttribute('data-series-id'), 's105');

  h.doc.getElementById('pg-next-top').onclick();
  assert.equal(h.navigated.at(-1), '/libraries/lib1?page=4');
  h.ctx.location.search = '?page=4';
  await h.ctx.renderLibraries('lib1');
  assert.deepEqual(pages.at(-1), [4, 35]);
  assert.equal(h.doc.getElementById('library-cards').querySelectorAll('[data-series-id]')[0].getAttribute('data-series-id'), 's140');
  h.ctx.teardownShelfObserver();
  assert.equal(h.win.events.has('resize'), false);
});

test('infinite shelf backfills and appends contiguous pages after a change in column count', async () => {
  const pages = [];
  const h = createShelfHarness({
    pageSize: 36, withObserver: false,
    apiHandler: async (url) => {
      if (!url.startsWith('/api/v1/series?')) return [];
      const params = new URLSearchParams(url.split('?')[1]);
      const page = Number(params.get('page'));
      const size = Number(params.get('size'));
      pages.push([page, size]);
      return {
        content: Array.from({ length: size }, (_, i) => ({ id: `s${page * size + i}`, name: '作品' })),
        totalElements: 260, totalPages: Math.ceil(260 / size),
      };
    },
  });
  h.doc.getElementById('page-content').clientWidth = 1286;
  h.win.innerWidth = 1350;
  await h.ctx.renderLibraries('lib1');
  await h.doc.getElementById('shelf-load-more').onclick();
  assert.deepEqual(pages, [[0, 35], [1, 35]]);
  const gridCards = () => h.doc.getElementById('library-cards').querySelectorAll('[data-series-id]');
  h.ctx.recordShelfAnchor(gridCards()[51]);
  const anchor = h.ctx.history.state.shelfAnchor;

  h.doc.getElementById('page-content').clientWidth = 1140;
  await h.ctx.renderLibraries('lib1', { shelfAnchor: anchor });
  assert.deepEqual(pages.slice(-2), [[0, 36], [1, 36]]);
  await h.doc.getElementById('shelf-load-more').onclick();
  assert.deepEqual(pages.at(-1), [2, 36]);
  assert.deepEqual(gridCards().map((card) => card.getAttribute('data-series-id')), Array.from({ length: 108 }, (_, i) => `s${i}`));

  h.doc.getElementById('page-content').clientWidth = 1286;
  h.win.events.get('resize')();
  await new Promise((resolve) => setTimeout(resolve, 225));
  assert.deepEqual(pages.slice(-4), [[0, 35], [1, 35], [2, 35], [3, 35]]);
  assert.deepEqual(gridCards().map((card) => card.getAttribute('data-series-id')), Array.from({ length: 140 }, (_, i) => `s${i}`));
});

test('bookshelf #f-nsfw permission gating, comma-safe multi-value URL serialization, and exclude filter chips', async () => {
  // 1. Unauthorized or showNsfw=false account must NOT render #f-nsfw
  for (const auth of [
    { authenticated: true, userId: 'u-no-perm', allowNsfw: false, showNsfw: false },
    { authenticated: true, userId: 'u-hidden', allowNsfw: true, showNsfw: false },
  ]) {
    const h = createShelfHarness({
      infinite: false,
      userId: auth.userId,
      apiHandler: async (url) => (url.startsWith('/api/v1/series?')
        ? { content: [], totalElements: 0, totalPages: 0 }
        : [{ id: 'LIB0000000001', name: '主库', providerType: 'local' }]),
    });
    h.ctx.state.auth = auth;
    await h.ctx.renderLibraries('');
    assert.equal(h.doc.getElementById('f-nsfw'), null, `must hide #f-nsfw for ${auth.userId}`);
  }

  // 2. Authorized account with allowNsfw && showNsfw renders #f-nsfw, changes URL only without mutating state.auth.showNsfw
  const seriesRequests = [];
  const h = createShelfHarness({
    infinite: false,
    search: '?tag_all=Sci-Fi%2C%20Action&exclude_tag=%E6%81%8B%E7%88%B1&exclude_genre=%E6%81%90%E6%80%96&nsfw=exclude',
    apiHandler: async (url) => {
      if (url.startsWith('/api/v1/series?')) {
        seriesRequests.push(url);
        return { content: [{ id: 'SER0000000001', name: '作品 1' }], totalElements: 1, totalPages: 1 };
      }
      return [{ id: 'LIB0000000001', name: '主库', providerType: 'local' }];
    },
  });
  h.ctx.state.auth = { authenticated: true, userId: 'u-nsfw', allowNsfw: true, showNsfw: true };
  await h.ctx.renderLibraries('');

  const nsfwEl = h.doc.getElementById('f-nsfw');
  assert.ok(nsfwEl, '#f-nsfw must render when allowNsfw && showNsfw');
  const lastQuery = new URLSearchParams(seriesRequests.at(-1).split('?')[1]);
  assert.deepEqual(lastQuery.getAll('tag_all'), ['Sci-Fi, Action'], 'comma inside tag must remain intact');
  assert.deepEqual(lastQuery.getAll('exclude_tag'), ['恋爱']);
  assert.deepEqual(lastQuery.getAll('exclude_genre'), ['恐怖']);
  assert.equal(lastQuery.get('nsfw'), 'exclude');

  const chipsHtml = h.doc.getElementById('f-active').innerHTML;
  assert.match(chipsHtml, /filter-chip-exclude[^>]*data-filter-clear="nsfw"[^>]*>分级<strong>排除 NSFW<\/strong>/);
  assert.match(chipsHtml, /data-filter-clear="tag_all" data-filter-value="Sci-Fi, Action"/);
  assert.match(chipsHtml, /filter-chip-exclude[^>]*data-filter-clear="exclude_tag" data-filter-value="恋爱"/);
  assert.match(chipsHtml, /filter-chip-exclude[^>]*data-filter-clear="exclude_genre" data-filter-value="恐怖"/);

  nsfwEl.value = 'only';
  nsfwEl.onchange();
  assert.equal(h.ctx.state.auth.showNsfw, true, '#f-nsfw change must never mutate account showNsfw preference');
  assert.match(h.navigated.at(-1), /[?&]nsfw=only\b/);
  assert.match(h.navigated.at(-1), /tag_all=Sci-Fi%2C\+Action/);
});

test('createTaxonomyFilterPicker supports Top 20, 180ms debounced search, IME composition guard, and include/exclude mutual exclusion', async () => {
  const modalAndShelfSlice = extractSlice('  let activeShelfPopoverCleanup = null;', '  // --- Series Detail View (/series/:id) ---');

  function makeMiniNode(tagName = 'DIV') {
    const attrs = new Map();
    const listeners = new Map();
    const classSet = new Set();
    const children = [];
    const node = {
      tagName: tagName.toUpperCase(),
      id: '',
      value: '',
      textContent: '',
      isConnected: true,
      style: {},
      children,
      _html: '',
      classList: {
        add(c) { classSet.add(c); },
        remove(c) { classSet.delete(c); },
        contains(c) { return classSet.has(c); },
        toggle(c, force) { if (force === undefined) { if (classSet.has(c)) classSet.delete(c); else classSet.add(c); } else if (force) classSet.add(c); else classSet.delete(c); },
      },
      get className() { return Array.from(classSet).join(' '); },
      set className(v) { classSet.clear(); String(v || '').split(/\s+/).filter(Boolean).forEach((c) => classSet.add(c)); },
      setAttribute(k, v) { attrs.set(k, String(v)); },
      getAttribute(k) { return attrs.has(k) ? attrs.get(k) : null; },
      addEventListener(ev, fn) {
        if (!listeners.has(ev)) listeners.set(ev, []);
        listeners.get(ev).push(fn);
      },
      removeEventListener(ev, fn) {
        if (!listeners.has(ev)) return;
        listeners.set(ev, listeners.get(ev).filter((f) => f !== fn));
      },
      dispatch(ev, payload = {}) {
        for (const fn of (listeners.get(ev) || []).slice()) fn(payload);
      },
      appendChild(child) {
        children.push(child);
        return child;
      },
      remove() { this.isConnected = false; },
      contains(target) { return target === this || children.includes(target); },
      getBoundingClientRect() { return { left: 20, top: 80, right: 160, bottom: 116 }; },
      focus() {},
      querySelector(sel) {
        if (sel === '.tax-picker-search') return this._search || null;
        if (sel === '.tax-picker-list') return this._list || null;
        if (sel === '.tax-picker-meta') return this._meta || null;
        if (sel === '.tax-picker-clear-btn') return this._clear || null;
        return null;
      },
      querySelectorAll(sel) {
        if (sel === 'button[data-tax-act]') return this._actButtons || [];
        if (sel === '.tax-picker-item') return this._items || [];
        return [];
      },
    };
    Object.defineProperty(node, 'innerHTML', {
      get() { return this._html; },
      set(val) {
        this._html = String(val || '');
        if (this._html.includes('tax-picker-search')) {
          this._search = makeMiniNode('INPUT');
          this._list = makeMiniNode('DIV');
          this._meta = makeMiniNode('SPAN');
          this._clear = this._html.includes('tax-picker-clear-btn') ? makeMiniNode('BUTTON') : null;
        }
        this._actButtons = [];
        for (const m of this._html.matchAll(/<button[^>]*class="([^"]*)"[^>]*data-tax-act="(include|exclude)"[^>]*data-tax-val="([^"]*)"/g)) {
          const btn = makeMiniNode('BUTTON');
          btn.className = m[1];
          btn.setAttribute('data-tax-act', m[2]);
          btn.setAttribute('data-tax-val', m[3]);
          this._actButtons.push(btn);
        }
      },
    });
    return node;
  }

  const body = makeMiniNode('BODY');
  const docListeners = new Map();
  const doc = {
    body,
    documentElement: { clientWidth: 1280, clientHeight: 800 },
    createElement: (tag) => makeMiniNode(tag),
    getElementById: () => null,
    addEventListener(ev, fn) {
      if (!docListeners.has(ev)) docListeners.set(ev, []);
      docListeners.get(ev).push(fn);
    },
    removeEventListener(ev, fn) {
      if (!docListeners.has(ev)) return;
      docListeners.set(ev, docListeners.get(ev).filter((f) => f !== fn));
    },
  };

  const ctx = vm.createContext({
    document: doc,
    window: { innerWidth: 1280, innerHeight: 800, addEventListener() {}, removeEventListener() {} },
    Set, Map, Array, Number, String, Boolean, Math, setTimeout, clearTimeout,
    state: {},
    esc: (v) => String(v == null ? '' : v),
  });
  vm.runInContext(modalAndShelfSlice, ctx);

  // 1. Pure mutual-exclusion toggle helper
  const plain = (v) => JSON.parse(JSON.stringify(v));
  let sel = ctx.toggleTaxonomySelection([], [], '科幻, 机甲', 'include');
  assert.deepEqual(plain(sel), { include: ['科幻, 机甲'], exclude: [] });
  sel = ctx.toggleTaxonomySelection(sel.include, sel.exclude, '科幻, 机甲', 'exclude');
  assert.deepEqual(plain(sel), { include: [], exclude: ['科幻, 机甲'] }, 'switching to exclude must remove from include');
  sel = ctx.toggleTaxonomySelection(sel.include, sel.exclude, '科幻, 机甲', 'exclude');
  assert.deepEqual(plain(sel), { include: [], exclude: [] }, 'clicking active exclude toggles it back off');

  // 2. Live picker with Top 20, IME composition guard, 180ms debounce, and exclude click
  const fetchLog = [];
  const changes = [];
  const trigger = makeMiniNode('BUTTON');
  ctx.createTaxonomyFilterPicker({
    kind: 'tags',
    label: '标签',
    trigger,
    include: ['热门'],
    exclude: [],
    isStillCurrent: () => true,
    fetchStats: async (q) => {
      fetchLog.push(q);
      if (!q) {
        return {
          items: [{ name: '热门', count: 42 }, { name: '恋爱', count: 18 }],
          totalUnique: 65,
          truncated: true,
        };
      }
      return {
        items: [{ name: '冷門繁體', count: 2 }],
        totalUnique: 65,
        truncated: false,
      };
    },
    onChange: (next) => changes.push(next),
  });

  trigger.onclick({ preventDefault() {} });
  await new Promise((r) => setImmediate(r));
  assert.deepEqual(fetchLog, ['']);
  const panel = body.children[0];
  assert.ok(panel);
  assert.match(panel._meta.textContent, /热门前 2.*共 65 个标签/);

  // IME composing input MUST NOT trigger debounced fetch
  panel._search.value = 'lengmen';
  panel._search.dispatch('compositionstart');
  panel._search.dispatch('input', { isComposing: true });
  await new Promise((r) => setTimeout(r, 220));
  assert.deepEqual(fetchLog, [''], 'input during IME composition must not fire search');

  // compositionend triggers 180ms debounced search
  panel._search.value = '冷门繁体';
  panel._search.dispatch('compositionend');
  await new Promise((r) => setTimeout(r, 220));
  assert.deepEqual(fetchLog, ['', '冷门繁体']);

  // Click exclude button on the searched rare tag
  const excBtn = panel._list._actButtons.find((b) => b.getAttribute('data-tax-act') === 'exclude' && b.getAttribute('data-tax-val') === '冷門繁體');
  assert.ok(excBtn, 'rare tag row must render exclude button');
  excBtn.onclick({ stopPropagation() {} });
  assert.deepEqual(plain(changes.at(-1)), { include: ['热门'], exclude: ['冷門繁體'] });
  assert.equal(panel.isConnected, false, 'selecting tag closes popover cleanly');
});

test('bindShelfLibraryContextMenu enforces admin-only desktop right-click/Shift+F10, 1A no-delete, touch ignore, and hide redirect', async () => {
  const ctxSlice = extractSlice('  let activeShelfPopoverCleanup = null;', '  // --- Series Detail View (/series/:id) ---');
  const cryptSectionSlice = extractSlice('  function renderLibraryCryptSectionHTML(', '  function openWebDAVModal(');
  const controllerSlice = extractSlice('  function createLibraryActionController(', '  async function browse115Drawer(');

  function makeNode(tagName = 'DIV') {
    const attrs = new Map();
    const listeners = new Map();
    const children = [];
    const node = {
      tagName,
      id: '',
      style: {},
      offsetWidth: 180,
      offsetHeight: 220,
      isConnected: true,
      children,
      _html: '',
      setAttribute(k, v) { attrs.set(k, String(v)); },
      getAttribute(k) { return attrs.has(k) ? attrs.get(k) : null; },
      addEventListener(ev, fn) {
        if (!listeners.has(ev)) listeners.set(ev, []);
        listeners.get(ev).push(fn);
      },
      removeEventListener(ev, fn) {
        if (!listeners.has(ev)) return;
        listeners.set(ev, listeners.get(ev).filter((f) => f !== fn));
      },
      dispatch(ev, payload = {}) {
        for (const fn of (listeners.get(ev) || []).slice()) fn(payload);
      },
      appendChild(c) { children.push(c); return c; },
      remove() {
        this.isConnected = false;
        const idx = body.children.indexOf(this);
        if (idx >= 0) body.children.splice(idx, 1);
      },
      contains(t) { return t === this; },
      getBoundingClientRect() { return { left: 40, bottom: 90 }; },
      focus() {},
      closest(sel) {
        if (sel === 'a.lib-pill[data-shelf-lib-id]' && this.getAttribute('data-shelf-lib-id')) return this;
        return null;
      },
      querySelector(sel) {
        if (sel === '.action-menu-item') return (this._menuBtns || [])[0] || null;
        return null;
      },
      querySelectorAll(sel) {
        if (sel === 'button[data-shelf-ctx-act]') return this._menuBtns || [];
        return [];
      },
    };
    Object.defineProperty(node, 'innerHTML', {
      get() { return this._html; },
      set(val) {
        this._html = String(val || '');
        this._menuBtns = [];
        for (const m of this._html.matchAll(/<button[^>]*data-shelf-ctx-act="([^"]+)"[^>]*>([^<]*)<\/button>/g)) {
          const btn = makeNode('BUTTON');
          btn.setAttribute('data-shelf-ctx-act', m[1]);
          btn.textContent = m[2];
          this._menuBtns.push(btn);
        }
      },
    });
    return node;
  }

  const body = makeNode('BODY');
  const doc = {
    body,
    documentElement: { clientWidth: 1280, clientHeight: 800 },
    createElement: (tag) => makeNode(tag),
    getElementById: () => null,
    addEventListener() {},
    removeEventListener() {},
  };

  const apiCalls = [];
  const navigated = [];
  const mutated = [];
  const toasts = [];
  const ctx = vm.createContext({
    document: doc,
    window: { innerWidth: 1280, innerHeight: 800, matchMedia: () => ({ matches: false }), addEventListener() {}, removeEventListener() {} },
    Set, Map, Array, Number, String, Boolean, Math, Object, JSON, Promise, encodeURIComponent,
    state: { auth: { authenticated: true, userId: 'admin-1', isAdmin: true }, libraries: [], taxonomies: { loaded: true } },
    esc: (v) => String(v == null ? '' : v),
    providerLabel: (p) => p,
    toast: (msg, kind) => toasts.push({ msg, kind }),
    navigate: (url) => navigated.push(url),
    closeModal: () => {},
    openModal: () => {},
    confirmModal: async () => true,
    api: async (url, opts = {}) => {
      apiCalls.push({ url, method: opts.method || 'GET', body: opts.body });
      return { ok: true };
    },
  });
  vm.runInContext(ctxSlice + '\n' + cryptSectionSlice + '\n' + controllerSlice, ctx);

  const strip = makeNode('DIV');
  const allPill = makeNode('A'); // no data-shelf-lib-id
  const unionPill = makeNode('A');
  unionPill.setAttribute('data-shelf-lib-id', 'LIB000000000U');
  const localPill = makeNode('A');
  localPill.setAttribute('data-shelf-lib-id', 'LIB000000000L');

  ctx.bindShelfLibraryContextMenu({
    stripEl: strip,
    activeLibraryID: 'LIB000000000L',
    libraries: [
      { id: 'LIB000000000U', name: '联合主库', providerType: 'union', enabled: true },
      { id: 'LIB000000000L', name: '本地书库', providerType: 'local', enabled: true },
    ],
    isStillCurrent: () => true,
    onMutated: (info) => {
      mutated.push(info);
      if (info && info.hiddenLibraryId === 'LIB000000000L') navigated.push('/libraries');
    },
  });

  // 1. Right-click on "全部书库" pill MUST NOT open menu
  strip.dispatch('contextmenu', { target: allPill, clientX: 50, clientY: 50, preventDefault() {} });
  assert.equal(body.children.length, 0, 'All Libraries pill must not open context menu');

  // 2. Touch long-press MUST NOT open menu
  strip.dispatch('pointerdown', { pointerType: 'touch' });
  strip.dispatch('contextmenu', { target: localPill, pointerType: 'touch', clientX: 50, clientY: 50, preventDefault() {} });
  assert.equal(body.children.length, 0, 'touch long-press must be ignored');

  // 3. Desktop right-click on union pill opens menu with 6 items, union rebuild label, and ZERO delete item (1A)
  strip.dispatch('pointerdown', { pointerType: 'mouse' });
  strip.dispatch('contextmenu', { target: unionPill, pointerType: 'mouse', clientX: 120, clientY: 120, preventDefault() {} });
  assert.equal(body.children.length, 1);
  const unionMenu = body.children[0];
  assert.deepEqual(
    unionMenu._menuBtns.map((b) => b.getAttribute('data-shelf-ctx-act')),
    ['sweep', 'scan', 'scrape', 'cover', 'edit', 'hide'],
  );
  assert.equal(unionMenu._menuBtns.find((b) => b.getAttribute('data-shelf-ctx-act') === 'scan').textContent, '重建联合书库');
  assert.equal(/删除/.test(unionMenu.innerHTML), false, '1A forbids destructive Delete option in shelf context menu');

  // Click scan on union pill -> POST union-refresh, stays on shelf (no /admin redirect!)
  unionMenu._menuBtns.find((b) => b.getAttribute('data-shelf-ctx-act') === 'scan').onclick();
  await new Promise((r) => setImmediate(r));
  assert.equal(apiCalls.at(-1).url, '/admin/api/libraries/LIB000000000U/union-refresh');
  assert.equal(navigated.length, 0, 'must stay on bookshelf without navigating to /admin');

  // 4. Shift+F10 on active local pill opens menu, hiding active library redirects to /libraries
  strip.dispatch('keydown', { key: 'F10', shiftKey: true, target: localPill, preventDefault() {} });
  assert.equal(body.children.length, 1);
  const localMenu = body.children[0];
  assert.equal(localMenu._menuBtns.find((b) => b.getAttribute('data-shelf-ctx-act') === 'scan').textContent, '扫描书库');
  localMenu._menuBtns.find((b) => b.getAttribute('data-shelf-ctx-act') === 'hide').onclick();
  await new Promise((r) => setImmediate(r));
  assert.equal(apiCalls.at(-1).url, '/admin/api/libraries/LIB000000000L');
  assert.deepEqual(JSON.parse(JSON.stringify(apiCalls.at(-1).body)), { enabled: false });
  assert.deepEqual(navigated, ['/libraries'], 'hiding active library must navigate back to All Libraries');
});

test('bindBackdropDismiss prevents drag-out accidental close and Escape stack unwinds confirmModal -> popover -> openModal', async () => {
  const modalSlice = extractSlice('  let modalScroll = null;', '  function confirmModal(');
  const confirmSlice = extractSlice('  function confirmModal(', '  function xhrUploadFormData(');

  function makeBackdropEl(id) {
    const listeners = new Map();
    return {
      id,
      innerHTML: '',
      firstElementChild: null,
      addEventListener(ev, fn) {
        if (!listeners.has(ev)) listeners.set(ev, []);
        listeners.get(ev).push(fn);
      },
      dispatch(ev, payload) {
        for (const fn of (listeners.get(ev) || []).slice()) fn(payload);
      },
      contains() { return false; },
    };
  }

  const docCapture = [];
  const docBubble = [];
  const elements = new Map();
  const bodyClasses = new Set();
  const makeRoot = (id) => {
    const el = makeBackdropEl(id);
    Object.defineProperty(el, 'innerHTML', {
      get() { return this._html || ''; },
      set(val) {
        this._html = String(val || '');
        this.firstElementChild = this._html ? { id: id === 'modal-root' ? 'modal-backdrop' : 'confirm-backdrop' } : null;
        if (this._html) {
          if (id === 'modal-root') {
            elements.set('modal-backdrop', makeBackdropEl('modal-backdrop'));
            elements.set('modal-close-btn', makeBackdropEl('modal-close-btn'));
            elements.set('modal-body', makeBackdropEl('modal-body'));
          } else {
            elements.set('confirm-backdrop', makeBackdropEl('confirm-backdrop'));
            elements.set('confirm-close-btn', makeBackdropEl('confirm-close-btn'));
            elements.set('confirm-cancel-btn', makeBackdropEl('confirm-cancel-btn'));
            elements.set('confirm-ok-btn', makeBackdropEl('confirm-ok-btn'));
          }
        } else if (id === 'modal-root') {
          elements.delete('modal-backdrop');
        } else {
          elements.delete('confirm-backdrop');
        }
      },
    });
    elements.set(id, el);
    return el;
  };
  makeRoot('modal-root');
  makeRoot('confirm-root');

  const doc = {
    activeElement: null,
    body: {
      classList: { add: (c) => bodyClasses.add(c), remove: (c) => bodyClasses.delete(c) },
      appendChild() {},
    },
    getElementById: (id) => elements.get(id) || null,
    addEventListener(ev, fn, capture) {
      if (ev !== 'keydown') return;
      (capture ? docCapture : docBubble).push(fn);
    },
    removeEventListener(ev, fn, capture) {
      if (ev !== 'keydown') return;
      const arr = capture ? docCapture : docBubble;
      const idx = arr.indexOf(fn);
      if (idx >= 0) arr.splice(idx, 1);
    },
    dispatchEscape() {
      let immediateStopped = false;
      let stopped = false;
      const ev = {
        key: 'Escape',
        preventDefault() {},
        stopImmediatePropagation() { immediateStopped = true; stopped = true; },
        stopPropagation() { stopped = true; },
      };
      for (const fn of docCapture.slice()) {
        if (immediateStopped) break;
        fn(ev);
      }
      if (!stopped) {
        for (const fn of docBubble.slice()) {
          if (immediateStopped) break;
          fn(ev);
        }
      }
    },
  };

  const ctx = vm.createContext({
    document: doc,
    window: { scrollX: 0, scrollY: 0, scrollTo() {} },
    Promise, Boolean, String,
    routeSeq: 1,
    activeActionMenu: null,
    state: { auth: { userId: 'u1' }, routeSeq: 1 },
    esc: (v) => String(v == null ? '' : v),
    ...createHtmlHelpers((v) => String(v == null ? '' : v)),
    focusIfDesktop: () => {},
  });
  vm.runInContext(modalSlice + '\n' + confirmSlice, ctx);

  // 1. bindBackdropDismiss unit behavior
  const bd = makeBackdropEl('test-backdrop');
  const innerInput = { id: 'inner-input' };
  let dismissCount = 0;
  ctx.bindBackdropDismiss(bd, () => { dismissCount += 1; });

  // Drag from inside input onto backdrop -> MUST NOT dismiss
  bd.dispatch('pointerdown', { button: 0, target: innerInput });
  bd.dispatch('mousedown', { button: 0, target: innerInput });
  bd.dispatch('pointerup', { target: bd });
  bd.dispatch('mouseup', { target: bd });
  bd.dispatch('click', { target: bd });
  assert.equal(dismissCount, 0, 'drag-select from inside dialog releasing on backdrop must NOT close');

  // Press on backdrop, release inside dialog -> MUST NOT dismiss
  bd.dispatch('pointerdown', { button: 0, target: bd });
  bd.dispatch('pointerup', { target: innerInput });
  bd.dispatch('click', { target: bd });
  assert.equal(dismissCount, 0, 'press backdrop + release inside dialog must NOT close');

  // Right-click on backdrop -> MUST NOT dismiss
  bd.dispatch('pointerdown', { button: 2, target: bd });
  bd.dispatch('pointerup', { target: bd });
  bd.dispatch('click', { target: bd });
  assert.equal(dismissCount, 0, 'right-click on backdrop must NOT close');

  // Clean primary click on backdrop -> DOES dismiss
  bd.dispatch('pointerdown', { button: 0, target: bd });
  bd.dispatch('mousedown', { button: 0, target: bd });
  bd.dispatch('pointerup', { target: bd });
  bd.dispatch('mouseup', { target: bd });
  bd.dispatch('click', { target: bd });
  assert.equal(dismissCount, 1, 'clean primary click on backdrop must dismiss');

  // 2. Escape stack: openModal + simulated mid-tier popover + confirmModal -> 3 Escapes unwind strictly top-down
  ctx.openModal({ title: '底层弹窗', bodyHTML: '<input id="x">', anchored: true, stable: true });
  assert.ok(elements.get('modal-backdrop'));

  let popoverOpen = true;
  const popoverKey = (ev) => {
    if (ev.key !== 'Escape' || !popoverOpen) return;
    if (doc.getElementById('confirm-backdrop')) return;
    ev.preventDefault();
    ev.stopImmediatePropagation();
    popoverOpen = false;
  };
  doc.addEventListener('keydown', popoverKey, true);

  const confirmPromise = ctx.confirmModal('确认操作？');
  assert.ok(elements.get('confirm-backdrop'));

  // 1st Escape closes ONLY confirmModal
  doc.dispatchEscape();
  assert.equal(await confirmPromise, false);
  assert.equal(elements.get('confirm-backdrop'), undefined, '1st Escape closes confirmModal');
  assert.equal(popoverOpen, true, '1st Escape must NOT close mid-tier popover');
  assert.ok(elements.get('modal-backdrop'), '1st Escape must NOT close underlying openModal');

  // 2nd Escape closes ONLY mid-tier popover
  doc.dispatchEscape();
  assert.equal(popoverOpen, false, '2nd Escape closes mid-tier popover');
  assert.ok(elements.get('modal-backdrop'), '2nd Escape must NOT close underlying openModal');

  // 3rd Escape closes underlying openModal
  doc.dispatchEscape();
  assert.equal(elements.get('modal-backdrop'), undefined, '3rd Escape closes underlying openModal');
});

test('partialResizeUpdate keeps #f-tag picker, publishers, and library pill context menu alive with fresh AbortSignal, while non-resize silent refresh closes open popovers', async () => {
  const cryptSectionSlice = extractSlice('  function renderLibraryCryptSectionHTML(', '  function openWebDAVModal(');
  const controllerSlice = extractSlice('  function createLibraryActionController(', '  async function browse115Drawer(');
  const apiLog = [];
  let closeActionMenuCalls = 0;
  let editModalOpened = 0;
  const h = createShelfHarness({
    search: '?page=3',
    pageSize: 36,
    infinite: false,
    apiHandler: async (url, opts = {}) => {
      apiLog.push({ url, aborted: Boolean(opts.signal && opts.signal.aborted), signal: opts.signal || null });
      if (opts.signal && opts.signal.aborted) {
        const err = new Error('aborted');
        err.name = 'AbortError';
        throw err;
      }
      if (url === '/api/v1/libraries' || url === '/admin/api/libraries') {
        return [{ id: 'lib1', name: '本地书库', providerType: 'local', enabled: true }];
      }
      if (url === '/admin/api/schedules') return { timezone: 'UTC', schedules: {} };
      if (url === '/admin/api/metadata/overview') return {};
      if (url === '/admin/api/sweep-prefs') return { prefs: {} };
      if (url === '/api/v1/publishers') return ['讲谈社'];
      if (url.startsWith('/admin/api/bookshelf/tags')) {
        return { items: [{ name: '科幻', count: 12 }], totalUnique: 1, truncated: false };
      }
      if (url.startsWith('/api/v1/series?')) {
        const params = new URLSearchParams(url.split('?')[1]);
        const size = Number(params.get('size')) || 36;
        const page = Number(params.get('page')) || 0;
        const content = Array.from({ length: size }, (_, i) => ({ id: `s${page * size + i}`, name: '作品' }));
        return { content, totalElements: 260, totalPages: Math.ceil(260 / size) };
      }
      return { ok: true };
    },
  });

  function makeMiniNode(tagName = 'DIV') {
    const attrs = new Map();
    const listeners = new Map();
    const classSet = new Set();
    const children = [];
    const node = {
      tagName: tagName.toUpperCase(),
      id: '',
      value: '',
      textContent: '',
      isConnected: true,
      style: {},
      offsetWidth: 180,
      offsetHeight: 220,
      children,
      _html: '',
      classList: {
        add(c) { classSet.add(c); },
        remove(c) { classSet.delete(c); },
        contains(c) { return classSet.has(c); },
        toggle(c, force) { if (force === undefined) { if (classSet.has(c)) classSet.delete(c); else classSet.add(c); } else if (force) classSet.add(c); else classSet.delete(c); },
      },
      get className() { return Array.from(classSet).join(' '); },
      set className(v) { classSet.clear(); String(v || '').split(/\s+/).filter(Boolean).forEach((c) => classSet.add(c)); },
      setAttribute(k, v) { attrs.set(k, String(v)); },
      getAttribute(k) { return attrs.has(k) ? attrs.get(k) : null; },
      addEventListener(ev, fn) {
        if (!listeners.has(ev)) listeners.set(ev, []);
        listeners.get(ev).push(fn);
      },
      removeEventListener(ev, fn) {
        if (!listeners.has(ev)) return;
        listeners.set(ev, listeners.get(ev).filter((f) => f !== fn));
      },
      dispatch(ev, payload = {}) {
        for (const fn of (listeners.get(ev) || []).slice()) fn(payload);
      },
      appendChild(child) { children.push(child); return child; },
      remove() {
        this.isConnected = false;
        const idx = body.children.indexOf(this);
        if (idx >= 0) body.children.splice(idx, 1);
      },
      contains(target) { return target === this || children.includes(target); },
      getBoundingClientRect() { return { left: 20, top: 80, right: 160, bottom: 116 }; },
      focus() {},
      closest(sel) {
        if (sel === 'a.lib-pill[data-shelf-lib-id]' && this.getAttribute('data-shelf-lib-id')) return this;
        return null;
      },
      querySelector(sel) {
        if (sel === '.tax-picker-search') return this._search || null;
        if (sel === '.tax-picker-list') return this._list || null;
        if (sel === '.tax-picker-meta') return this._meta || null;
        if (sel === '.tax-picker-clear-btn') return this._clear || null;
        if (sel === '.action-menu-item') return (this._menuBtns || [])[0] || null;
        return null;
      },
      querySelectorAll(sel) {
        if (sel === 'button[data-tax-act]') return this._actButtons || [];
        if (sel === '.tax-picker-item') return this._items || [];
        if (sel === 'button[data-shelf-ctx-act]') return this._menuBtns || [];
        return [];
      },
    };
    Object.defineProperty(node, 'innerHTML', {
      get() { return this._html; },
      set(val) {
        this._html = String(val || '');
        if (this._html.includes('tax-picker-search')) {
          this._search = makeMiniNode('INPUT');
          this._list = makeMiniNode('DIV');
          this._meta = makeMiniNode('SPAN');
          this._clear = this._html.includes('tax-picker-clear-btn') ? makeMiniNode('BUTTON') : null;
        }
        this._actButtons = [];
        for (const m of this._html.matchAll(/<button[^>]*class="([^"]*)"[^>]*data-tax-act="(include|exclude)"[^>]*data-tax-val="([^"]*)"/g)) {
          const btn = makeMiniNode('BUTTON');
          btn.className = m[1];
          btn.setAttribute('data-tax-act', m[2]);
          btn.setAttribute('data-tax-val', m[3]);
          this._actButtons.push(btn);
        }
        this._menuBtns = [];
        for (const m of this._html.matchAll(/<button[^>]*data-shelf-ctx-act="([^"]+)"[^>]*>([^<]*)<\/button>/g)) {
          const btn = makeMiniNode('BUTTON');
          btn.setAttribute('data-shelf-ctx-act', m[1]);
          btn.textContent = m[2];
          this._menuBtns.push(btn);
        }
      },
    });
    return node;
  }

  const body = makeMiniNode('BODY');
  const libStrip = makeMiniNode('DIV');
  const libPill = makeMiniNode('A');
  libPill.setAttribute('data-shelf-lib-id', 'lib1');
  h.doc.body = body;
  h.doc.createElement = (tag) => makeMiniNode(tag);
  h.doc.addEventListener = () => {};
  h.doc.removeEventListener = () => {};
  h.ctx.closeActionMenu = () => { closeActionMenuCalls += 1; };
  h.ctx.toast = () => {};
  h.ctx.openModal = () => { editModalOpened += 1; };
  h.ctx.closeModal = () => {};
  h.ctx.confirmModal = async () => true;
  vm.runInContext(cryptSectionSlice + '\n' + controllerSlice, h.ctx);

  // Patch page-content.querySelector to return our libStrip on full shelf render.
  const origRenderShell = h.ctx.renderShell;
  h.ctx.renderShell = (...args) => {
    origRenderShell(...args);
    const pc = h.doc.getElementById('page-content');
    const origQS = pc.querySelector.bind(pc);
    pc.querySelector = (sel) => (sel === '.lib-strip' ? libStrip : origQS(sel));
  };

  h.doc.getElementById('page-content').clientWidth = 1286;
  h.win.innerWidth = 1350;
  await h.ctx.renderLibraries('lib1');
  const firstAbort = h.ctx.state.shelfAbort;
  const firstView = h.ctx.state.shelfView;
  assert.ok(firstAbort && !firstAbort.signal.aborted);

  // Trigger partialResizeUpdate (changes column count -> page=3 replaced to page=2, replaces shelfAbort & shelfView)
  h.doc.getElementById('page-content').clientWidth = 1140;
  await h.ctx.renderLibraries('lib1', { silent: true, resize: true });
  assert.equal(firstAbort.signal.aborted, true, 'resize refresh must abort previous shelfAbort');
  assert.notEqual(h.ctx.state.shelfView, firstView, 'resize refresh must create new shelfView');
  assert.equal(h.ctx.state.shelfAbort.signal.aborted, false, 'current shelfAbort must stay live');

  // 1. #f-tag picker still works after partialResizeUpdate + ?page replaceState, using fresh non-aborted AbortSignal
  const tagTrigger = h.doc.getElementById('f-tag');
  tagTrigger.onclick({ preventDefault() {} });
  await new Promise((r) => setImmediate(r));
  const tagFetch = apiLog.filter((entry) => entry.url.startsWith('/admin/api/bookshelf/tags')).at(-1);
  assert.ok(tagFetch, '#f-tag must fetch taxonomy stats after partialResizeUpdate');
  assert.equal(tagFetch.aborted, false, '#f-tag must use live state.shelfAbort.signal rather than aborted first-render signal');
  assert.equal(tagFetch.signal, h.ctx.state.shelfAbort.signal);
  assert.equal(body.children.length, 1, 'tag popover must mount on document.body');
  assert.match(body.children[0]._list.innerHTML, /data-tax-name="科幻"/, 'tag popover must render items instead of stalling on stale renderedView');

  // 2. Expanding advanced filters after partialResizeUpdate loads publishers with live signal
  const advPanel = h.doc.getElementById('filter-advanced-panel');
  advPanel.hidden = true;
  h.doc.getElementById('f-adv-toggle').onclick();
  await new Promise((r) => setImmediate(r));
  const pubFetch = apiLog.filter((entry) => entry.url === '/api/v1/publishers').at(-1);
  assert.ok(pubFetch && pubFetch.aborted === false, 'loadPublishers must use fresh AbortSignal after partialResizeUpdate');
  assert.match(h.doc.getElementById('f-pub').innerHTML, /讲谈社/, '#f-pub must populate after partialResizeUpdate');

  // 3. Admin right-click context menu on library pill still executes async edit flow after partialResizeUpdate
  libStrip.dispatch('contextmenu', { target: libPill, pointerType: 'mouse', clientX: 80, clientY: 90, preventDefault() {} });
  const ctxMenu = body.children.find((el) => el.id === 'shelf-lib-context-menu');
  assert.ok(ctxMenu, 'right-click on library pill must open context menu after partialResizeUpdate');
  ctxMenu._menuBtns.find((b) => b.getAttribute('data-shelf-ctx-act') === 'edit').onclick();
  await new Promise((r) => setImmediate(r));
  assert.equal(editModalOpened, 1, 'async edit action must pass isToolbarCurrent and open edit modal after partialResizeUpdate');

  // 4. Non-resize silent:true full refresh automatically closes any open shelf popover & action menu before replacing content.innerHTML
  tagTrigger.onclick({ preventDefault() {} });
  await new Promise((r) => setImmediate(r));
  const openPopover = body.children.find((el) => el.getAttribute('data-tax-picker') === 'tags');
  assert.ok(openPopover && openPopover.isConnected, 'popover must be open before silent full refresh');
  const prevCloseActionMenuCalls = closeActionMenuCalls;
  await h.ctx.renderLibraries('lib1', { silent: true });
  assert.equal(openPopover.isConnected, false, 'non-resize silent refresh must close and remove open popover');
  assert.equal(body.children.length, 0, 'no orphan popover may remain on document.body after silent full refresh');
  assert.ok(closeActionMenuCalls > prevCloseActionMenuCalls, 'non-resize silent refresh must also call closeActionMenu(false)');
});

test('createTaxonomyFilterPicker increments fetchSeq during 180ms debounce and compositionstart to drop late stale responses', async () => {
  const modalAndShelfSlice = extractSlice('  let activeShelfPopoverCleanup = null;', '  // --- Series Detail View (/series/:id) ---');

  function makeMiniNode(tagName = 'DIV') {
    const attrs = new Map();
    const listeners = new Map();
    const classSet = new Set();
    const children = [];
    const node = {
      tagName: tagName.toUpperCase(),
      id: '',
      value: '',
      textContent: '',
      isConnected: true,
      style: {},
      children,
      _html: '',
      classList: {
        add(c) { classSet.add(c); },
        remove(c) { classSet.delete(c); },
        contains(c) { return classSet.has(c); },
        toggle(c, force) { if (force === undefined) { if (classSet.has(c)) classSet.delete(c); else classSet.add(c); } else if (force) classSet.add(c); else classSet.delete(c); },
      },
      get className() { return Array.from(classSet).join(' '); },
      set className(v) { classSet.clear(); String(v || '').split(/\s+/).filter(Boolean).forEach((c) => classSet.add(c)); },
      setAttribute(k, v) { attrs.set(k, String(v)); },
      getAttribute(k) { return attrs.has(k) ? attrs.get(k) : null; },
      addEventListener(ev, fn) {
        if (!listeners.has(ev)) listeners.set(ev, []);
        listeners.get(ev).push(fn);
      },
      removeEventListener(ev, fn) {
        if (!listeners.has(ev)) return;
        listeners.set(ev, listeners.get(ev).filter((f) => f !== fn));
      },
      dispatch(ev, payload = {}) {
        for (const fn of (listeners.get(ev) || []).slice()) fn(payload);
      },
      appendChild(child) { children.push(child); return child; },
      remove() { this.isConnected = false; },
      contains(target) { return target === this || children.includes(target); },
      getBoundingClientRect() { return { left: 20, top: 80, right: 160, bottom: 116 }; },
      focus() {},
      querySelector(sel) {
        if (sel === '.tax-picker-search') return this._search || null;
        if (sel === '.tax-picker-list') return this._list || null;
        if (sel === '.tax-picker-meta') return this._meta || null;
        if (sel === '.tax-picker-clear-btn') return this._clear || null;
        return null;
      },
      querySelectorAll() { return []; },
    };
    Object.defineProperty(node, 'innerHTML', {
      get() { return this._html; },
      set(val) {
        this._html = String(val || '');
        if (this._html.includes('tax-picker-search')) {
          this._search = makeMiniNode('INPUT');
          this._list = makeMiniNode('DIV');
          this._meta = makeMiniNode('SPAN');
          this._clear = null;
        }
      },
    });
    return node;
  }

  const body = makeMiniNode('BODY');
  const doc = {
    body,
    documentElement: { clientWidth: 1280, clientHeight: 800 },
    createElement: (tag) => makeMiniNode(tag),
    getElementById: () => null,
    addEventListener() {},
    removeEventListener() {},
  };

  const ctx = vm.createContext({
    document: doc,
    window: { innerWidth: 1280, innerHeight: 800, addEventListener() {}, removeEventListener() {} },
    Set, Map, Array, Number, String, Boolean, Math, setTimeout, clearTimeout,
    state: {},
    esc: (v) => String(v == null ? '' : v),
  });
  vm.runInContext(modalAndShelfSlice, ctx);

  const pendingFetches = [];
  const trigger = makeMiniNode('BUTTON');
  ctx.createTaxonomyFilterPicker({
    kind: 'tags',
    label: '标签',
    trigger,
    include: [],
    exclude: [],
    isStillCurrent: () => true,
    fetchStats: (q) => new Promise((resolve) => {
      pendingFetches.push({ q, resolve });
    }),
    onChange: () => {},
  });

  // 1. Open starts initial Top-20 fetch (seq=1), still in flight
  trigger.onclick({ preventDefault() {} });
  assert.equal(pendingFetches.length, 1);
  assert.equal(pendingFetches[0].q, '');
  const panel = body.children[0];

  // 2. User starts typing 'abc' -> scheduleSearch increments fetchSeq immediately (seq=2) during 180ms debounce window
  panel._search.value = 'abc';
  panel._search.dispatch('input', { isComposing: false });

  // Stale initial Top-20 response lands inside the 180ms debounce window -> MUST be dropped
  pendingFetches[0].resolve({ items: [{ name: '旧热门标签', count: 99 }], totalUnique: 99, truncated: true });
  await new Promise((r) => setImmediate(r));
  assert.doesNotMatch(panel._list.innerHTML, /旧热门标签/, 'stale response arriving inside 180ms debounce window must be dropped');

  // 3. Let 180ms debounce fire fetch for 'abc' (seq=3), then start IME composition -> fetchSeq increments (seq=4)
  await new Promise((r) => setTimeout(r, 220));
  assert.equal(pendingFetches.length, 2);
  assert.equal(pendingFetches[1].q, 'abc');
  panel._search.dispatch('compositionstart');

  // Stale 'abc' response arrives during IME composition -> MUST be dropped
  pendingFetches[1].resolve({ items: [{ name: '中间态标签', count: 10 }], totalUnique: 99, truncated: false });
  await new Promise((r) => setImmediate(r));
  assert.doesNotMatch(panel._list.innerHTML, /中间态标签/, 'in-flight response arriving after compositionstart must be dropped');

  // 4. IME composition finishes with '最终标签' -> renders cleanly
  panel._search.value = '最终标签';
  panel._search.dispatch('compositionend');
  await new Promise((r) => setTimeout(r, 220));
  assert.equal(pendingFetches.length, 3);
  assert.equal(pendingFetches[2].q, '最终标签');
  pendingFetches[2].resolve({ items: [{ name: '最终标签', count: 5 }], totalUnique: 99, truncated: false });
  await new Promise((r) => setImmediate(r));
  assert.match(panel._list.innerHTML, /data-tax-name="最终标签"/);
});
