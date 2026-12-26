const assert = require('node:assert/strict');
const { readFileSync } = require('node:fs');
const { test } = require('node:test');
const vm = require('node:vm');
const { readAppJSSource } = require('./ui-bundle.cjs');

const appSource = readAppJSSource();
const cssSource = readFileSync('internal/httpserver/static/ui/app.css', 'utf8');

function extractSlice(startMarker, endMarker) {
  const start = appSource.indexOf(startMarker);
  const end = appSource.indexOf(endMarker, start + startMarker.length);
  assert.ok(start >= 0 && end > start, `missing slice ${startMarker} -> ${endMarker}`);
  return appSource.slice(start, end);
}

function flushMicrotasks(ticks = 6) {
  let p = Promise.resolve();
  for (let i = 0; i < ticks; i += 1) p = p.then(() => {});
  return p;
}

// ===========================================================================
// Part 1: #12 Home Grid Last-Row Alignment (H1A + H2A)
// ===========================================================================

function createHomeDOMHarness({
  displayPrefs = { homeContinueSize: 8, homeUpdatedSize: 18, homeAddedSize: 12 },
  initialWindowWidth = 1440,
  computedCols = { poster: 7, continue: 3 },
  apiHandler,
} = {}) {
  const elementsById = new Map();
  const resizeObservers = [];
  const winListeners = new Map();

  function parseGridFromHTML(slotEl, html) {
    const gridMatch = html.match(/<div\s+class="([^"]*(?:poster-grid|continue-grid)[^"]*)"([^>]*)>/i);
    if (!gridMatch) return null;
    const className = gridMatch[1];
    const attrText = gridMatch[2] || '';
    const attrs = new Map();
    for (const m of attrText.matchAll(/\b(data-[a-z0-9-]+)="([^"]*)"/gi)) {
      attrs.set(m[1], m[2]);
    }
    const isContinue = className.split(/\s+/).includes('continue-grid');
    const cardRe = isContinue ? /<div\s+class="continue-card"/gi : /class="poster-card\b/gi;
    const cardMatches = Array.from(html.matchAll(cardRe));
    const gridEl = {
      tagName: 'DIV',
      className,
      classList: { contains: (c) => className.split(/\s+/).includes(c) },
      clientWidth: 0,
      isConnected: true,
      _attrs: attrs,
      _slot: slotEl,
      getAttribute(k) { return this._attrs.has(k) ? this._attrs.get(k) : null; },
      children: cardMatches.map((_m, idx) => ({
        index: idx,
        className: isContinue ? 'continue-card' : 'poster-card',
        hidden: false,
      })),
      querySelectorAll(sel) {
        if (sel === '.continue-card' || sel === '.poster-card') return this.children;
        return [];
      },
    };
    return gridEl;
  }

  function makeSlot(id) {
    const slot = {
      id,
      className: '',
      clientWidth: 0,
      isConnected: true,
      _html: '',
      _grid: null,
      _buttons: [],
      querySelector(sel) {
        if (sel === '[data-home-grid]') {
          return this._grid && this._grid.getAttribute('data-home-grid') ? this._grid : null;
        }
        if (sel === 'button') return this._buttons[0] || null;
        return null;
      },
    };
    Object.defineProperty(slot, 'innerHTML', {
      get() { return this._html; },
      set(v) {
        if (this._grid) this._grid.isConnected = false;
        this._html = String(v);
        this._grid = parseGridFromHTML(this, this._html);
        this._buttons = /<button\b/i.test(this._html) ? [{ onclick: null }] : [];
      },
    });
    return slot;
  }

  const pageContent = {
    id: 'page-content',
    clientWidth: initialWindowWidth,
    isConnected: true,
    _html: '',
    set innerHTML(val) {
      for (const id of ['home-libs', 'home-continue', 'home-updated', 'home-added', 'home-empty']) {
        const old = elementsById.get(id);
        if (old) {
          old.isConnected = false;
          if (old._grid) old._grid.isConnected = false;
          elementsById.delete(id);
        }
      }
      this._html = String(val);
      for (const m of this._html.matchAll(/<section\s+id="(home-[a-z]+)"[^>]*>([\s\S]*?)<\/section>/gi)) {
        const slot = makeSlot(m[1]);
        slot.innerHTML = m[2];
        elementsById.set(m[1], slot);
      }
    },
    get innerHTML() { return this._html; },
  };
  elementsById.set('page-content', pageContent);

  const doc = {
    title: '',
    getElementById(id) { return elementsById.get(id) || null; },
  };

  class FakeResizeObserver {
    constructor(cb) {
      this.cb = cb;
      this.observed = new Set();
      this.disconnected = false;
      resizeObservers.push(this);
    }
    observe(target) { this.observed.add(target); }
    unobserve(target) { this.observed.delete(target); }
    disconnect() {
      this.disconnected = true;
      this.observed.clear();
    }
    trigger(targets = null) {
      if (this.disconnected) return;
      const list = (targets || Array.from(this.observed)).map((target) => ({ target }));
      this.cb(list);
    }
  }

  const win = {
    innerWidth: initialWindowWidth,
    ResizeObserver: FakeResizeObserver,
    addEventListener(type, fn) { winListeners.set(type, fn); },
    removeEventListener(type, fn) { if (winListeners.get(type) === fn) winListeners.delete(type); },
    getComputedStyle(el) {
      if (!el || !el.className) return { gridTemplateColumns: 'none' };
      const isContinue = String(el.className).split(/\s+/).includes('continue-grid');
      const isPoster = String(el.className).split(/\s+/).includes('poster-grid');
      if (isContinue && computedCols.continue != null) {
        if (typeof computedCols.continue === 'string') return { gridTemplateColumns: computedCols.continue };
        return { gridTemplateColumns: Array(computedCols.continue).fill('300px').join(' ') };
      }
      if (isPoster && computedCols.poster != null) {
        if (typeof computedCols.poster === 'string') return { gridTemplateColumns: computedCols.poster };
        return { gridTemplateColumns: Array(computedCols.poster).fill('170px').join(' ') };
      }
      return { gridTemplateColumns: 'none' };
    },
  };

  const apiCalls = [];
  const ctx = vm.createContext({
    document: doc,
    window: win,
    getComputedStyle: win.getComputedStyle,
    ResizeObserver: FakeResizeObserver,
    Map,
    Set,
    Array,
    Math,
    Number,
    String,
    Boolean,
    Promise,
    encodeURIComponent,
    setTimeout,
    routeSeq: 1,
    state: {
      libraries: [],
      routeSeq: 1,
      auth: { authenticated: true, userId: 'u1', isAdmin: true },
    },
    isAdminUser: () => true,
    mergedWorks: () => false,
    displayPref: (k) => (Object.prototype.hasOwnProperty.call(displayPrefs, k) ? displayPrefs[k] : 0),
    esc: (v) => String(v == null ? '' : v).replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;').replace(/"/g, '&quot;'),
    coverThumbURL: (type, id) => `/api/v1/${type}/${id}/thumbnail`,
    seriesCardHTML: (s) => `<a class="poster-card" data-series-id="${s.id}">${s.name || s.id}</a>`,
    renderShell: (_nav, bodyHTML) => { pageContent.innerHTML = bodyHTML; },
    api: async (url) => {
      apiCalls.push(url);
      return apiHandler ? apiHandler(url) : { content: [] };
    },
  });

  const code = [
    extractSlice('  function posterSkeletonHTML(', '  // --- Setup & Login Views ---'),
    extractSlice('  function renderHome(', '  // --- Libraries Browse View ---'),
  ].join('\n');
  vm.runInContext(code, ctx);

  return { ctx, doc, win, pageContent, apiCalls, resizeObservers, computedCols, elementsById };
}

test('#12 calcHomePosterVisibleCount aligns to full rows across cols 2,3,5,7,8 and N 8,12,18,24 in all three library size regimes', () => {
  const { ctx } = createHomeDOMHarness();

  // Pre-fetch caps (Math.min(60, Math.max(n + 10, 12)))
  assert.equal(ctx.homePosterFetchSize(0), 0);
  assert.equal(ctx.homePosterFetchSize(1), 12);
  assert.equal(ctx.homePosterFetchSize(12), 22);
  assert.equal(ctx.homePosterFetchSize(18), 28);
  assert.equal(ctx.homePosterFetchSize(36), 46);
  assert.equal(ctx.homePosterFetchSize(55), 60);
  assert.equal(ctx.homeContinueFetchSize(0), 0);
  assert.equal(ctx.homeContinueFetchSize(8), 12);
  assert.equal(ctx.homeContinueFetchSize(30), 32);

  // Zero items or single column
  assert.equal(ctx.calcHomePosterVisibleCount(0, 18, 7), 0);
  assert.equal(ctx.calcHomePosterVisibleCount(20, 0, 7), 0);
  assert.equal(ctx.calcHomePosterVisibleCount(20, 12, 1), 12);
  assert.equal(ctx.calcHomePosterVisibleCount(5, 12, 1), 5);

  const colsList = [2, 3, 5, 7, 8];
  const targets = [8, 12, 18, 24];

  // Explicit spot-checks from spec
  assert.equal(ctx.calcHomePosterVisibleCount(26, 18, 7), 21); // 3x7
  assert.equal(ctx.calcHomePosterVisibleCount(20, 12, 7), 14); // 2x7
  assert.equal(ctx.calcHomePosterVisibleCount(26, 18, 8), 16); // 2x8
  assert.equal(ctx.calcHomePosterVisibleCount(20, 12, 8), 16); // 2x8
  assert.equal(ctx.calcHomePosterVisibleCount(15, 12, 8), 8);  // <16 falls back to 1x8
  assert.equal(ctx.calcHomePosterVisibleCount(3, 18, 7), 3);   // <1 row shows all 3

  for (const cols of colsList) {
    for (const N of targets) {
      const fetchCap = ctx.homePosterFetchSize(N);

      // Regime 1: Abundant library (available === fetchSize)
      const abundant = ctx.calcHomePosterVisibleCount(fetchCap, N, cols);
      const nearestIdeal = Math.max(1, Math.round(N / cols)) * cols;
      const expectedAbundant = fetchCap >= nearestIdeal
        ? nearestIdeal
        : Math.max(cols, Math.floor(fetchCap / cols) * cols);
      assert.equal(abundant, expectedAbundant, `abundant mismatch cols=${cols} N=${N}`);
      assert.equal(abundant % cols, 0, `abundant must fill last row completely: cols=${cols} N=${N} got=${abundant}`);

      // Regime 2: Total items strictly between 1 and 2 rows (cols + 1 and 2*cols - 1)
      for (const between of [cols + 1, 2 * cols - 1]) {
        const vis = ctx.calcHomePosterVisibleCount(between, N, cols);
        assert.equal(vis, cols, `between 1..2 rows must trim to 1 full row: cols=${cols} N=${N} avail=${between}`);
        assert.equal(vis % cols, 0);
      }

      // Also check arbitrary >1 row partial count (e.g. 2*cols + 1 when N >= 2*cols)
      const partial2 = 2 * cols + 1;
      const vis2 = ctx.calcHomePosterVisibleCount(partial2, N, cols);
      assert.ok(vis2 >= cols && vis2 <= partial2);
      assert.equal(vis2 % cols, 0, `>1 row must always be a multiple of cols: cols=${cols} N=${N} avail=${partial2} got=${vis2}`);

      // Regime 3: Total items <= 1 row (1, floor(cols/2), cols) -> show all, never trim to 0
      for (const under of [1, Math.max(1, Math.floor(cols / 2)), cols]) {
        const vis = ctx.calcHomePosterVisibleCount(under, N, cols);
        assert.equal(vis, under, `<=1 row must show all available items: cols=${cols} N=${N} avail=${under}`);
      }
    }
  }
});

test('#12 calcHomeContinueVisibleCount (H1A) never hides books when totalInProgress <= N and aligns when truncated', () => {
  const { ctx } = createHomeDOMHarness();

  // Not truncated (totalInProgress <= N): always show every in-progress book regardless of cols
  assert.equal(ctx.calcHomeContinueVisibleCount(4, 4, 8, 3), 4);
  assert.equal(ctx.calcHomeContinueVisibleCount(5, 5, 8, 3), 5);
  assert.equal(ctx.calcHomeContinueVisibleCount(7, 7, 8, 4), 7);
  assert.equal(ctx.calcHomeContinueVisibleCount(8, 8, 8, 3), 8);
  assert.equal(ctx.calcHomeContinueVisibleCount(4, 0, 8, 3), 4); // missing totalElements

  // Truncated (totalInProgress > N) with cols > 1: align to full rows
  assert.equal(ctx.calcHomeContinueVisibleCount(12, 15, 8, 3), 9);  // 3x3
  assert.equal(ctx.calcHomeContinueVisibleCount(12, 15, 8, 4), 8);  // 2x4
  assert.equal(ctx.calcHomeContinueVisibleCount(12, 15, 8, 2), 8);  // 4x2
  assert.equal(ctx.calcHomeContinueVisibleCount(10, 10, 8, 3), 9);  // 10 fetched (>8), 3x3
  assert.equal(ctx.calcHomeContinueVisibleCount(10, 10, 8, 4), 8);  // 10 fetched (>8), 2x4
  assert.equal(ctx.calcHomeContinueVisibleCount(9, 12, 12, 4), 9);  // totalInProgress (12) <= N (12): not truncated, keep all 9
  assert.equal(ctx.calcHomeContinueVisibleCount(9, 15, 12, 4), 8);  // truncated (15 > 12) & avail < ideal (12) -> floor(9/4)*4 = 8
  assert.equal(ctx.calcHomeContinueVisibleCount(2, 12, 8, 3), 2);   // avail < cols -> keep all 2

  // Truncated with cols === 1 (mobile): respect user cap N
  assert.equal(ctx.calcHomeContinueVisibleCount(12, 15, 8, 1), 8);
});

test('#12 measureGridColumns prefers computed pixel tracks and falls back to responsive widths', () => {
  const { ctx, win } = createHomeDOMHarness();

  // Computed tracks take priority
  assert.equal(ctx.measureGridColumns({ className: 'poster-grid', clientWidth: 400 }), 7);
  assert.equal(ctx.measureGridColumns({ className: 'continue-grid', clientWidth: 400 }), 3);

  // Unparsed repeat() or none falls back to width formulas
  win.getComputedStyle = () => ({ gridTemplateColumns: 'repeat(auto-fill, minmax(164px, 1fr))' });
  ctx.getComputedStyle = win.getComputedStyle;

  // Desktop widths (> 780px)
  win.innerWidth = 1440;
  assert.equal(ctx.measureGridColumns({ className: 'poster-grid', clientWidth: 1404 }), Math.floor((1404 + 16) / 180)); // 7
  assert.equal(ctx.measureGridColumns({ className: 'continue-grid', clientWidth: 1260 }), Math.floor((1260 + 14) / 304)); // 4

  // Tablet / narrow breakpoint aligned with @media (max-width: 780px)
  win.innerWidth = 780;
  assert.equal(ctx.measureGridColumns({ className: 'continue-grid', clientWidth: 756 }), 1);
  assert.equal(ctx.measureGridColumns({ className: 'poster-grid', clientWidth: 756 }), Math.floor((756 + 12) / 144)); // 5
  win.innerWidth = 700;
  assert.equal(ctx.measureGridColumns({ className: 'continue-grid', clientWidth: 676 }), 1);
  assert.equal(ctx.measureGridColumns({ className: 'poster-grid', clientWidth: 676 }), Math.floor((676 + 12) / 144)); // 4
  win.innerWidth = 781;
  assert.equal(ctx.measureGridColumns({ className: 'continue-grid', clientWidth: 745 }), Math.floor((745 + 14) / 304)); // 2

  // Mobile widths (<= 780px)
  win.innerWidth = 390;
  assert.equal(ctx.measureGridColumns({ className: 'continue-grid', clientWidth: 366 }), 1);
  assert.equal(ctx.measureGridColumns({ className: 'poster-grid', clientWidth: 366 }), Math.floor((366 + 12) / 144)); // 2
  assert.equal(ctx.measureGridColumns({ className: 'poster-grid', clientWidth: 460 }), Math.floor((460 + 12) / 144)); // 3

  // Zero-width fallback uses window.innerWidth
  win.innerWidth = 1080;
  assert.equal(ctx.measureGridColumns({ className: 'poster-grid', clientWidth: 0 }), Math.floor((1080 + 16) / 180)); // 6
});

test('#12 homeSkeletonCount respects .page-shell max-width/padding on cold start and avoids orphan rows', () => {
  // Cold start (#page-content absent) at 1440px and 1920px: net width = 1440 - 36 = 1404 -> 7 cols
  const hCold = createHomeDOMHarness({ initialWindowWidth: 1440 });
  hCold.elementsById.delete('page-content');
  assert.equal(hCold.ctx.homeSkeletonCount(18), 7);
  hCold.win.innerWidth = 1920;
  assert.equal(hCold.ctx.homeSkeletonCount(18), 7);

  // Mounted #page-content with clientWidth=1440 also subtracts 36px horizontal padding -> 7 cols (not 8)
  const hMounted = createHomeDOMHarness({ initialWindowWidth: 1440 });
  assert.equal(hMounted.ctx.homeSkeletonCount(18), 7);
  hMounted.pageContent.clientWidth = 1920;
  hMounted.win.innerWidth = 1920;
  assert.equal(hMounted.ctx.homeSkeletonCount(18), 7);

  // When round(target/cols)*cols > n and n >= cols, falls back to floor(n/cols)*cols (no orphan skeleton cards)
  // 960px - 36px = 924px -> floor((924+16)/180) = 5 cols; target=8 -> round(8/5)=2 -> 10 > 8 -> fallback to 5
  const hFive = createHomeDOMHarness({ initialWindowWidth: 960 });
  assert.equal(hFive.ctx.homeSkeletonCount(8), 5);
  assert.equal(hFive.ctx.homeSkeletonCount(3), 3); // n < cols keeps n

  // Narrow viewport (<= 780px) subtracts 24px padding: 390 - 24 = 366 -> 2 cols -> 8 cards (4 full rows)
  const hMobile = createHomeDOMHarness({ initialWindowWidth: 390 });
  hMobile.elementsById.delete('page-content');
  assert.equal(hMobile.ctx.homeSkeletonCount(12), 8);
  assert.equal(hMobile.ctx.homeSkeletonCount(5), 4); // 2 cols, target=5 -> round(5/2)=3 -> 6 > 5 -> floor(5/2)*2 = 4
});

test('#12 renderHome pre-fetches candidates, toggles hidden via ResizeObserver without refetching, and disconnects on route leave', async () => {
  const mkSeries = (count, prefix) => Array.from({ length: count }, (_, i) => ({
    id: `${prefix}-${i + 1}`,
    libraryId: 'lib1',
    name: `${prefix} ${i + 1}`,
  }));
  const mkContinue = (count) => Array.from({ length: count }, (_, i) => ({
    primary: {
      id: `b-${i + 1}`,
      seriesId: `s-${i + 1}`,
      seriesTitle: `Series ${i + 1}`,
      name: `Vol ${i + 1}`,
      media: { pagesCount: 40 },
      readProgress: { page: 5, completed: false },
    },
  }));

  const h = createHomeDOMHarness({
    displayPrefs: { homeContinueSize: 8, homeUpdatedSize: 18, homeAddedSize: 12 },
    initialWindowWidth: 1440, // 1440 - 36px .page-shell padding = 1404px -> 7 poster cols
    computedCols: { poster: 7, continue: 3 },
    apiHandler: async (url) => {
      if (url === '/api/v1/libraries') return [{ id: 'lib1', name: '主库', providerType: 'local' }];
      if (url.startsWith('/admin/api/bookshelf/continue-reading')) {
        return { content: mkContinue(12), totalElements: 15 };
      }
      if (url.includes('sort=lastModifiedDate,desc')) {
        return { content: mkSeries(28, 'upd') };
      }
      if (url.includes('sort=createdDate,desc')) {
        return { content: mkSeries(22, 'add') };
      }
      return { content: [] };
    },
  });

  h.ctx.renderHome();

  // Skeleton aligns to full rows (cols=7 -> 7 skeleton cards)
  const skelCount = (h.doc.getElementById('home-updated').innerHTML.match(/poster-card-skeleton/g) || []).length;
  assert.equal(skelCount, 7);

  await flushMicrotasks();

  // Pre-fetch sizes verified (H2A + #21 card-size headroom)
  assert.ok(h.apiCalls.includes('/admin/api/bookshelf/continue-reading?size=12&merge_bangumi=0'));
  assert.ok(h.apiCalls.includes('/api/v1/series?sort=lastModifiedDate,desc&size=28'));
  assert.ok(h.apiCalls.includes('/api/v1/series?sort=createdDate,desc&size=22'));
  const initialCallCount = h.apiCalls.length;

  const visibleOf = (slotId) => h.doc.getElementById(slotId)._grid.children.filter((c) => !c.hidden).length;
  const hiddenOf = (slotId) => h.doc.getElementById(slotId)._grid.children.filter((c) => c.hidden).length;

  // Initial alignment: poster cols=7 -> updated=21/28, added=14/22; continue cols=3 (truncated 15>8) -> 9/12
  assert.equal(visibleOf('home-updated'), 21);
  assert.equal(hiddenOf('home-updated'), 7);
  assert.equal(visibleOf('home-added'), 14);
  assert.equal(hiddenOf('home-added'), 8);
  assert.equal(visibleOf('home-continue'), 9);
  assert.equal(hiddenOf('home-continue'), 3);

  assert.equal(h.resizeObservers.length, 1);
  const ro = h.resizeObservers[0];
  assert.equal(ro.disconnected, false);
  assert.equal(ro.observed.size, 3);

  // Resize window: poster cols 7 -> 8, continue cols 3 -> 4
  h.computedCols.poster = 8;
  h.computedCols.continue = 4;
  ro.trigger();

  assert.equal(visibleOf('home-updated'), 16); // 2x8
  assert.equal(visibleOf('home-added'), 16);   // 2x8
  assert.equal(visibleOf('home-continue'), 8); // 2x4
  assert.equal(h.apiCalls.length, initialCallCount, 'resize must not re-fetch APIs');

  // Resize window narrower: poster cols 8 -> 5, continue cols 4 -> 1
  h.computedCols.poster = 5;
  h.computedCols.continue = 1;
  ro.trigger();

  assert.equal(visibleOf('home-updated'), 20); // 4x5
  assert.equal(visibleOf('home-added'), 10);   // 2x5
  assert.equal(visibleOf('home-continue'), 8); // cols=1 caps at user target N=8
  assert.equal(h.apiCalls.length, initialCallCount, 'narrow resize must not re-fetch APIs');

  // Clearing a previously observed slot unobserves the stale grid node immediately
  const contSlot = h.doc.getElementById('home-continue');
  const prevContGrid = contSlot._grid;
  assert.equal(ro.observed.has(prevContGrid), true);
  contSlot.innerHTML = '';
  h.ctx.syncHomeSlotGrid(contSlot, h.ctx.routeSeq);
  assert.equal(ro.observed.has(prevContGrid), false, 'empty slot must unobserve previous grid');
  assert.equal(ro.observed.size, 2);

  // A slot with an empty grid element (0 cards) also unobserves its previous node
  const addedSlot = h.doc.getElementById('home-added');
  const prevAddedGrid = addedSlot._grid;
  assert.equal(ro.observed.has(prevAddedGrid), true);
  addedSlot.innerHTML = '<div class="poster-grid" data-home-grid="poster" data-home-target="12"></div>';
  h.ctx.syncHomeSlotGrid(addedSlot, h.ctx.routeSeq);
  assert.equal(ro.observed.has(prevAddedGrid), false, 'zero-card slot must unobserve previous grid');
  assert.equal(ro.observed.size, 1);

  // Route leave via routeSeq increment disconnects observer on next callback
  h.ctx.routeSeq += 1;
  h.ctx.state.routeSeq = h.ctx.routeSeq;
  ro.trigger();
  assert.equal(ro.disconnected, true);

  // Also test detaching #home-updated disconnects observer
  const h2 = createHomeDOMHarness({
    displayPrefs: { homeContinueSize: 8, homeUpdatedSize: 18, homeAddedSize: 0 },
    computedCols: { poster: 7, continue: 3 },
    apiHandler: async (url) => {
      if (url === '/api/v1/libraries') return [{ id: 'lib1', name: '主库', providerType: 'local' }];
      if (url.startsWith('/admin/api/bookshelf/continue-reading')) {
        // Only 4 books in progress (<= N=8): must NOT hide any book
        return { content: mkContinue(4), totalElements: 4 };
      }
      if (url.includes('sort=lastModifiedDate,desc')) return { content: mkSeries(26, 'u') };
      return { content: [] };
    },
  });
  h2.ctx.renderHome();
  await flushMicrotasks();

  assert.equal(h2.doc.getElementById('home-continue')._grid.children.filter((c) => !c.hidden).length, 4);
  const ro2 = h2.resizeObservers[0];
  assert.equal(ro2.disconnected, false);
  h2.doc.getElementById('home-updated').isConnected = false;
  ro2.trigger();
  assert.equal(ro2.disconnected, true);

  // CSS guarantees hidden cards override display:flex
  assert.match(cssSource, /\.poster-card\[hidden\],\s*\.continue-card\[hidden\]\s*\{[^}]*display:\s*none\s*!important;/);
});

// ===========================================================================
// Part 2: #6 Chunked Streaming Upload Frontend (C1A)
// ===========================================================================

const MiB = 1024 * 1024;

function makeMockFile(name, size) {
  return {
    name,
    size,
    slice(start, end) {
      return {
        __slice: true,
        name,
        start,
        end,
        size: Math.max(0, end - start),
      };
    },
  };
}

class FakeFormData {
  constructor() { this._entries = []; }
  append(k, v) { this._entries.push([k, v]); }
  set(k, v) {
    this._entries = this._entries.filter(([ek]) => ek !== k);
    this._entries.push([k, v]);
  }
  get(k) {
    const found = this._entries.find(([ek]) => ek === k);
    return found ? found[1] : null;
  }
  entries() { return this._entries.slice(); }
}

function createUploadHarness({ apiImpl, xhrImpl, userId = 'u-admin', instantRetry = true } = {}) {
  const apiCalls = [];
  const xhrCalls = [];
  const retryDelaysSeen = [];
  const toasts = [];
  let modalClosed = 0;

  class FakeXHR {
    constructor() {
      this.headers = {};
      this.withCredentials = false;
      this.status = 0;
      this.responseText = '';
      this.upload = {};
      this.aborted = false;
    }
    open(method, url) {
      this.method = method;
      this.url = url;
    }
    setRequestHeader(k, v) {
      this.headers[k] = v;
    }
    abort() {
      this.aborted = true;
      if (typeof this.onabort === 'function') this.onabort();
    }
    send(body) {
      this.body = body;
      xhrCalls.push(this);
      if (typeof xhrImpl === 'function') {
        xhrImpl(this);
      }
    }
  }

  const elements = new Map();
  const doc = {
    title: '',
    getElementById(id) { return elements.get(id) || null; },
  };

  const ctx = vm.createContext({
    document: doc,
    window: { XMLHttpRequest: FakeXHR },
    XMLHttpRequest: FakeXHR,
    FormData: FakeFormData,
    Promise,
    Error,
    Math,
    Number,
    String,
    Boolean,
    Array,
    Object,
    JSON,
    encodeURIComponent,
    setTimeout: (fn, ms) => {
      retryDelaysSeen.push(ms);
      return setTimeout(fn, instantRetry ? 0 : ms);
    },
    routeSeq: 1,
    koboSendAPI: '/admin/api/kobo-send',
    state: { routeSeq: 1, auth: { authenticated: true, userId } },
    currentUserId: () => ctx.state.auth.userId,
    recoverUnauthorized: (data) => Object.assign(new Error(data?.message || '请先登录'), { status: 401, recovered: true }),
    recoverUserContext: () => Object.assign(new Error('账号已切换'), { status: 409, code: 'USER_CONTEXT_MISMATCH', recovered: true }),
    esc: (v) => String(v == null ? '' : v),
    fmtBytes: (n) => `${(Number(n || 0) / MiB).toFixed(1)} MB`,
    fmtMiB: (n) => `${(Number(n || 0) / MiB).toFixed(1)} MiB`,
    toast: (msg, kind = 'ok') => toasts.push({ msg, kind }),
    closeModal: () => { modalClosed += 1; },
    confirmModal: async () => true,
    renderShell: () => {},
    koboProgressBadge: () => '',
    api: async (url, opts = {}) => {
      apiCalls.push({ url, method: (opts.method || 'GET').toUpperCase(), body: opts.body, opts });
      if (typeof apiImpl === 'function') return apiImpl(url, opts);
      return {};
    },
  });

  const code = [
    extractSlice('  function xhrUploadFormData(', '  // --- Action Menus ---'),
    extractSlice('  function extSchemaFormatMeta(', '  function extTagDisplayModeLabel('),
    extractSlice('  async function renderKoboSend(', '  function koboDeviceFormHTML('),
  ].join('\n');
  vm.runInContext(code, ctx);

  return {
    ctx,
    doc,
    elements,
    apiCalls,
    xhrCalls,
    retryDelaysSeen,
    toasts,
    getModalClosed: () => modalClosed,
  };
}

function mountExtUploadElements(elements, prefix = 'ems') {
  const fileInput = { id: `${prefix}-upload-file`, files: [], onchange: null };
  const fileMeta = { id: `${prefix}-upload-file-meta`, textContent: '' };
  const progWrap = { id: `${prefix}-upload-progress-wrap`, style: { display: 'none' } };
  const progBar = { id: `${prefix}-upload-bar`, style: { width: '0%' } };
  const progStatus = { id: `${prefix}-upload-status`, textContent: '' };
  const uploadBtn = { id: `${prefix}-upload-btn`, disabled: false, isConnected: true, onclick: null };
  for (const el of [fileInput, fileMeta, progWrap, progBar, progStatus, uploadBtn]) {
    elements.set(el.id, el);
  }
  return { fileInput, fileMeta, progWrap, progBar, progStatus, uploadBtn };
}

test('#6 metadata upload: files <= 20 MiB keep single multipart POST; files > 20 MiB run init -> parts -> complete with 502 retry', async () => {
  // 1. Small file (exact 20 MiB boundary) keeps single multipart POST
  const hSmall = createUploadHarness({
    xhrImpl: (xhr) => {
      if (xhr.upload.onprogress) {
        xhr.upload.onprogress({ loaded: 10 * MiB, total: 20 * MiB, lengthComputable: true });
      }
      xhr.status = 200;
      xhr.responseText = JSON.stringify({ id: 'src-1', schemaFormat: 'komga_sqlite_v1' });
      xhr.onload();
    },
  });
  const uiSmall = mountExtUploadElements(hSmall.elements, 'emas');
  let smallResult = null;
  hSmall.ctx.bindExtUploadPane({
    prefix: 'emas',
    uploadBtnId: 'emas-upload-btn',
    getOrderedFields: () => [
      ['name', 'Small DB'],
      ['kind', 'offline_sqlite'],
      ['enabled', 'true'],
      ['importCovers', null],
    ],
    onSuccess: (res) => { smallResult = res; },
  });
  uiSmall.fileInput.files = [makeMockFile('small.sqlite', 20 * MiB)];
  await uiSmall.uploadBtn.onclick();

  assert.equal(hSmall.apiCalls.length, 0, 'small file must not call chunk init/complete');
  assert.equal(hSmall.xhrCalls.length, 1);
  assert.equal(hSmall.xhrCalls[0].method, 'POST');
  assert.equal(hSmall.xhrCalls[0].url, '/admin/api/metadata/sources/upload');
  assert.equal(smallResult.id, 'src-1');
  assert.equal(hSmall.getModalClosed(), 1);

  // 2. Large file (45 MiB -> 3 chunks: 20M, 20M, 5M) with transient 502 on part 1 recovering on retry
  const progressLog = [];
  let part1Attempts = 0;
  let statusAtComplete = '';
  const hLarge = createUploadHarness({
    apiImpl: async (url, opts) => {
      if (url === '/admin/api/metadata/sources/upload/init') {
        return { uploadId: 'up/meta 01', chunkBytes: 20 * MiB };
      }
      if (url === '/admin/api/metadata/sources/upload/up%2Fmeta%2001/complete') {
        statusAtComplete = uiLarge.progStatus.textContent;
        return { id: 'src-komga', schemaFormat: 'komga_sqlite_v1' };
      }
      throw new Error(`unexpected api call ${opts.method} ${url}`);
    },
    xhrImpl: (xhr) => {
      const partIdx = Number(xhr.url.split('/').pop());
      if (partIdx === 1) {
        part1Attempts += 1;
        if (part1Attempts === 1) {
          if (xhr.upload.onprogress) {
            xhr.upload.onprogress({ loaded: 5 * MiB, total: xhr.body.size, lengthComputable: true });
          }
          xhr.status = 502;
          xhr.responseText = JSON.stringify({ message: 'Bad Gateway' });
          xhr.onload();
          return;
        }
      }
      if (xhr.upload.onprogress) {
        xhr.upload.onprogress({ loaded: Math.floor(xhr.body.size / 2), total: xhr.body.size, lengthComputable: true });
        progressLog.push(uiLarge.progStatus.textContent);
        xhr.upload.onprogress({ loaded: xhr.body.size, total: xhr.body.size, lengthComputable: true });
      }
      xhr.status = 200;
      xhr.responseText = JSON.stringify({ ok: true });
      xhr.onload();
    },
  });
  const uiLarge = mountExtUploadElements(hLarge.elements, 'ems');
  let largeResult = null;
  hLarge.ctx.bindExtUploadPane({
    prefix: 'ems',
    uploadBtnId: 'ems-upload-btn',
    getOrderedFields: () => [
      ['sourceId', 'src-komga'],
      ['kind', 'offline_sqlite'],
      ['enabled', 'true'],
      ['tagDictSourceId', ''],
      ['titleMode', undefined],
      ['tagDisplayMode', 'bilingual'],
      ['autoUpdate', 'weekly'],
      ['importCovers', 'false'],
    ],
    onSuccess: (res) => { largeResult = res; },
  });
  uiLarge.fileInput.files = [makeMockFile('huge-komga.sqlite', 45 * MiB)];
  await uiLarge.uploadBtn.onclick();

  // Verify init -> part 0 -> part 1 (502) -> part 1 (retry ok) -> part 2 -> complete
  assert.equal(hLarge.apiCalls.length, 2);
  assert.equal(hLarge.apiCalls[0].url, '/admin/api/metadata/sources/upload/init');
  assert.deepEqual(JSON.parse(JSON.stringify(hLarge.apiCalls[0].body)), {
    filename: 'huge-komga.sqlite',
    totalBytes: 45 * MiB,
    chunkBytes: 20 * MiB,
  });

  assert.equal(hLarge.xhrCalls.length, 4);
  assert.deepEqual(hLarge.xhrCalls.map((x) => `${x.method} ${x.url}`), [
    'PUT /admin/api/metadata/sources/upload/up%2Fmeta%2001/parts/0',
    'PUT /admin/api/metadata/sources/upload/up%2Fmeta%2001/parts/1',
    'PUT /admin/api/metadata/sources/upload/up%2Fmeta%2001/parts/1',
    'PUT /admin/api/metadata/sources/upload/up%2Fmeta%2001/parts/2',
  ]);
  assert.deepEqual(hLarge.xhrCalls.map((x) => [x.body.start, x.body.end]), [
    [0, 20 * MiB],
    [20 * MiB, 40 * MiB],
    [20 * MiB, 40 * MiB],
    [40 * MiB, 45 * MiB],
  ]);
  for (const x of hLarge.xhrCalls) {
    assert.equal(x.withCredentials, true);
    assert.equal(x.headers['Content-Type'], 'application/octet-stream');
    assert.equal(x.headers['X-FK115-UI'], '1');
    assert.equal(x.headers['X-FK115-User-Id'], 'u-admin');
  }
  assert.deepEqual(hLarge.retryDelaysSeen, [600]);
  assert.equal(progressLog.length, 3);
  assert.match(progressLog[0], /22%.*分片 1\/3/);
  assert.match(progressLog[1], /67%.*分片 2\/3/);
  assert.match(progressLog[2], /94%.*分片 3\/3/);

  assert.equal(statusAtComplete, '已上传 100%，服务端正在合并校验并建立索引…');
  assert.equal(hLarge.apiCalls[1].url, '/admin/api/metadata/sources/upload/up%2Fmeta%2001/complete');
  assert.deepEqual(JSON.parse(JSON.stringify(hLarge.apiCalls[1].body)), {
    sourceId: 'src-komga',
    kind: 'offline_sqlite',
    enabled: true,
    tagDictSourceId: '',
    tagDisplayMode: 'bilingual',
    autoUpdate: 'weekly',
    importCovers: false,
  });
  assert.equal(largeResult.id, 'src-komga');
  assert.equal(hLarge.getModalClosed(), 1);
});

test('#6 metadata chunked upload retries at most 2 times and sends best-effort DELETE cleanup on permanent failure', async () => {
  const h = createUploadHarness({
    apiImpl: async (url, opts) => {
      if (url === '/admin/api/metadata/sources/upload/init') {
        return { uploadId: 'up-fail-1', chunkBytes: 20 * MiB };
      }
      if (url === '/admin/api/metadata/sources/upload/up-fail-1' && opts.method === 'DELETE') {
        throw new Error('cleanup network error ignored');
      }
      throw new Error(`unexpected ${opts.method} ${url}`);
    },
    xhrImpl: (xhr) => {
      const partIdx = Number(xhr.url.split('/').pop());
      if (partIdx === 0) {
        xhr.status = 200;
        xhr.onload();
        return;
      }
      // Part 1 fails every time with 502 (initial + 2 retries = 3 total attempts)
      xhr.status = 502;
      xhr.responseText = JSON.stringify({ message: 'upstream 502' });
      xhr.onload();
    },
  });
  const ui = mountExtUploadElements(h.elements, 'ems');
  h.ctx.bindExtUploadPane({
    prefix: 'ems',
    uploadBtnId: 'ems-upload-btn',
    getOrderedFields: () => [['kind', 'offline_sqlite']],
  });
  ui.fileInput.files = [makeMockFile('broken.sqlite', 45 * MiB)];
  await ui.uploadBtn.onclick();

  // Part 0 (1 try) + Part 1 (1 initial + 2 retries = 3 tries) = 4 XHR calls
  assert.equal(h.xhrCalls.length, 4);
  assert.deepEqual(h.retryDelaysSeen, [600, 1500]);
  // Cleanup DELETE was issued despite cleanup throwing
  assert.deepEqual(h.apiCalls.map((c) => `${c.method} ${c.url}`), [
    'POST /admin/api/metadata/sources/upload/init',
    'DELETE /admin/api/metadata/sources/upload/up-fail-1',
  ]);
  assert.equal(ui.uploadBtn.disabled, false);
  assert.match(ui.progStatus.textContent, /上传失败：upstream 502/);
  assert.equal(h.toasts.at(-1).kind, 'error');
  assert.equal(h.toasts.at(-1).msg, 'upstream 502');

  // Non-retryable 400 fails immediately without retrying and still sends DELETE
  const h400 = createUploadHarness({
    apiImpl: async (url) => {
      if (url.endsWith('/init')) return { uploadId: 'up-400', chunkBytes: 20 * MiB };
      return null;
    },
    xhrImpl: (xhr) => {
      xhr.status = 400;
      xhr.responseText = JSON.stringify({ message: 'bad chunk' });
      xhr.onload();
    },
  });
  await assert.rejects(
    h400.ctx.uploadFileInChunks({
      baseURL: '/admin/api/metadata/sources/upload',
      file: makeMockFile('bad.sqlite', 25 * MiB),
    }),
    { message: 'bad chunk', status: 400 },
  );
  assert.equal(h400.xhrCalls.length, 1);
  assert.equal(h400.retryDelaysSeen.length, 0);
  assert.equal(h400.apiCalls.at(-1).method, 'DELETE');
  assert.equal(h400.apiCalls.at(-1).url, '/admin/api/metadata/sources/upload/up-400');

  // Also verify status===0 network error, timeout, 429 are retried, and server-returned chunkBytes is honored
  let part0Tries = 0;
  let part1Tries = 0;
  const hNet = createUploadHarness({
    apiImpl: async (url) => {
      if (url.endsWith('/init')) return { uploadId: 'up-net', chunkBytes: 15 * MiB };
      if (url.endsWith('/complete')) return { id: 'ok' };
      return null;
    },
    xhrImpl: (xhr) => {
      const partIdx = Number(xhr.url.split('/').pop());
      if (partIdx === 0) {
        part0Tries += 1;
        if (part0Tries === 1) { xhr.onerror(); return; }
        if (part0Tries === 2) { xhr.ontimeout(); return; }
      }
      if (partIdx === 1) {
        part1Tries += 1;
        if (part1Tries === 1) {
          xhr.status = 429;
          xhr.responseText = '{}';
          xhr.onload();
          return;
        }
      }
      xhr.status = 200;
      xhr.onload();
    },
  });
  const resNet = await hNet.ctx.uploadFileInChunks({
    baseURL: '/admin/api/metadata/sources/upload',
    file: makeMockFile('retry.sqlite', 35 * MiB),
  });
  assert.equal(resNet.id, 'ok');
  // 35 MiB / 15 MiB server chunkBytes = 3 parts: part0 (3 tries) + part1 (2 tries) + part2 (1 try) = 6 XHR calls
  assert.equal(hNet.xhrCalls.length, 6);
  assert.deepEqual(hNet.xhrCalls.at(-1).body, { __slice: true, name: 'retry.sqlite', start: 30 * MiB, end: 35 * MiB, size: 5 * MiB });
  assert.deepEqual(hNet.retryDelaysSeen, [600, 1500, 600]);

  // Complete failure triggers best-effort DELETE cleanup and propagates original error
  const hCompFail = createUploadHarness({
    apiImpl: async (url, opts) => {
      if (url.endsWith('/init')) return { uploadId: 'up-comp-err', chunkBytes: 25 * MiB };
      if (url.endsWith('/complete')) throw Object.assign(new Error('invalid sqlite header'), { status: 422 });
      if (opts.method === 'DELETE') return null;
      return null;
    },
    xhrImpl: (xhr) => {
      xhr.status = 200;
      xhr.onload();
    },
  });
  await assert.rejects(
    hCompFail.ctx.uploadFileInChunks({
      baseURL: '/admin/api/metadata/sources/upload',
      file: makeMockFile('corrupt.sqlite', 25 * MiB),
    }),
    { message: 'invalid sqlite header', status: 422 },
  );
  assert.equal(hCompFail.apiCalls.at(-1).method, 'DELETE');
  assert.equal(hCompFail.apiCalls.at(-1).url, '/admin/api/metadata/sources/upload/up-comp-err');

  // Closing the metadata upload modal mid-upload aborts active XHR, sends DELETE cleanup, and shows no error toast
  let abortedXhr = null;
  const hModalAbort = createUploadHarness({
    apiImpl: async (url, opts) => {
      if (url === '/admin/api/metadata/sources/upload/init') {
        return { uploadId: 'up-modal-close', chunkBytes: 20 * MiB };
      }
      if (url === '/admin/api/metadata/sources/upload/up-modal-close' && opts.method === 'DELETE') {
        return null;
      }
      throw new Error(`unexpected ${opts.method} ${url}`);
    },
    xhrImpl: (xhr) => {
      abortedXhr = xhr;
      // Simulate modal closing while part 0 is uploading and progress fires
      uiModalAbort.uploadBtn.isConnected = false;
      if (xhr.upload.onprogress) {
        xhr.upload.onprogress({ loaded: 2 * MiB, total: xhr.body.size, lengthComputable: true });
      }
    },
  });
  const uiModalAbort = mountExtUploadElements(hModalAbort.elements, 'emabort');
  hModalAbort.ctx.bindExtUploadPane({
    prefix: 'emabort',
    uploadBtnId: 'emabort-upload-btn',
    getOrderedFields: () => [['kind', 'offline_sqlite']],
  });
  uiModalAbort.fileInput.files = [makeMockFile('cancel.sqlite', 45 * MiB)];
  await uiModalAbort.uploadBtn.onclick();

  assert.equal(abortedXhr.aborted, true, 'closing modal must abort active chunk XHR');
  assert.equal(hModalAbort.xhrCalls.length, 1);
  assert.deepEqual(hModalAbort.apiCalls.map((c) => `${c.method} ${c.url}`), [
    'POST /admin/api/metadata/sources/upload/init',
    'DELETE /admin/api/metadata/sources/upload/up-modal-close',
  ]);
  assert.equal(hModalAbort.toasts.length, 0, 'aborting metadata upload on modal close must not show error toast');
});

function setupKoboSendPanel(h, { maxBookBytes = 300 * MiB, quotaBytes = 1024 * MiB, usedBytes = 0 } = {}) {
  const fileInput = { files: [], value: '', onchange: null };
  const convertInput = { checked: true };
  const deviceSelect = { value: 'dev-1' };
  const submitBtn = { disabled: false };
  const statusEl = { textContent: '' };
  const fileLabel = { textContent: '' };
  const zone = {
    classList: { add() {}, remove() {} },
    querySelector: (sel) => (sel === '[data-kobo-file]' ? fileLabel : null),
  };
  const form = {
    elements: {
      file: fileInput,
      convertToKepub: convertInput,
      targetDeviceId: deviceSelect,
    },
    querySelector: (sel) => {
      if (sel === 'button') return submitBtn;
      if (sel === '[role="status"]') return statusEl;
      return null;
    },
    onsubmit: null,
  };
  const panel = {
    _html: '',
    set innerHTML(v) { this._html = String(v); },
    get innerHTML() { return this._html; },
    querySelector(sel) {
      if (sel === 'form') return form;
      if (sel === '.kobo-drop-zone') return zone;
      return null;
    },
    querySelectorAll() { return []; },
  };
  h.elements.set('kobo-send-panel', panel);
  const listPayload = {
    uploads: [],
    usedBytes,
    quotaBytes,
    maxBookBytes,
    devices: [{ id: 'dev-1', name: 'Clara' }],
  };
  return { panel, form, fileInput, convertInput, deviceSelect, submitBtn, statusEl, listPayload };
}

test('#6 Kobo send: small EPUB <= 20 MiB uses single POST with progress; large EPUB > 20 MiB uses chunked upload with retry & leave-page DELETE abort', async () => {
  // 1. Small EPUB (8 MiB) -> single POST /admin/api/kobo-send/upload
  let smallStatusMid = '';
  const hSmall = createUploadHarness({
    userId: 'u-kobo',
    apiImpl: async (url) => {
      if (url === '/admin/api/kobo-send') return kSmall.listPayload;
      throw new Error(`unexpected api ${url}`);
    },
    xhrImpl: (xhr) => {
      if (xhr.upload.onprogress) {
        xhr.upload.onprogress({ loaded: 4 * MiB, total: 8 * MiB, lengthComputable: true });
        smallStatusMid = kSmall.statusEl.textContent;
      }
      xhr.status = 201;
      xhr.responseText = JSON.stringify({ id: 'up-small' });
      xhr.onload();
    },
  });
  const kSmall = setupKoboSendPanel(hSmall);
  await hSmall.ctx.renderKoboSend();
  kSmall.fileInput.files = [makeMockFile('short.epub', 8 * MiB)];
  await kSmall.form.onsubmit({ preventDefault() {} });

  assert.equal(hSmall.xhrCalls.length, 1);
  assert.equal(hSmall.xhrCalls[0].method, 'POST');
  assert.equal(hSmall.xhrCalls[0].url, '/admin/api/kobo-send/upload');
  assert.equal(hSmall.xhrCalls[0].body.get('convertToKepub'), 'true');
  assert.equal(hSmall.xhrCalls[0].body.get('targetDeviceId'), 'dev-1');
  assert.match(smallStatusMid, /50%/);
  assert.equal(hSmall.toasts.at(-1).msg, '上传成功');

  // 2. Large EPUB (45 MiB) -> init -> PUT parts 0/1(retry)/2 -> complete
  const statusHistory = [];
  let part1Tries = 0;
  let completingStatus = '';
  const hLarge = createUploadHarness({
    userId: 'u-kobo',
    apiImpl: async (url, opts) => {
      if (url === '/admin/api/kobo-send') return kLarge.listPayload;
      if (url === '/admin/api/kobo-send/upload/init') {
        return { uploadId: 'kobo-up-9', chunkBytes: 20 * MiB };
      }
      if (url === '/admin/api/kobo-send/upload/kobo-up-9/complete') {
        completingStatus = kLarge.statusEl.textContent;
        return { id: 'book-9' };
      }
      throw new Error(`unexpected ${opts.method} ${url}`);
    },
    xhrImpl: (xhr) => {
      const partIdx = Number(xhr.url.split('/').pop());
      if (partIdx === 1 && ++part1Tries === 1) {
        xhr.status = 502;
        xhr.responseText = '{}';
        xhr.onload();
        return;
      }
      if (xhr.upload.onprogress) {
        xhr.upload.onprogress({ loaded: xhr.body.size, total: xhr.body.size, lengthComputable: true });
        statusHistory.push(kLarge.statusEl.textContent);
      }
      xhr.status = 200;
      xhr.onload();
    },
  });
  const kLarge = setupKoboSendPanel(hLarge);
  await hLarge.ctx.renderKoboSend();
  kLarge.convertInput.checked = false;
  kLarge.deviceSelect.value = 'dev-1';
  kLarge.fileInput.files = [makeMockFile('manga-vol1.epub', 45 * MiB)];
  await kLarge.form.onsubmit({ preventDefault() {} });

  const koboWrites = hLarge.apiCalls.filter((c) => c.url !== '/admin/api/kobo-send');
  assert.deepEqual(koboWrites.map((c) => `${c.method} ${c.url}`), [
    'POST /admin/api/kobo-send/upload/init',
    'POST /admin/api/kobo-send/upload/kobo-up-9/complete',
  ]);
  assert.deepEqual(JSON.parse(JSON.stringify(koboWrites[0].body)), {
    filename: 'manga-vol1.epub',
    totalBytes: 45 * MiB,
    chunkBytes: 20 * MiB,
    convertToKepub: false,
    targetDeviceId: 'dev-1',
  });
  assert.deepEqual(JSON.parse(JSON.stringify(koboWrites[1].body)), {
    convertToKepub: false,
    targetDeviceId: 'dev-1',
  });
  assert.deepEqual(hLarge.xhrCalls.map((x) => `${x.method} ${x.url}`), [
    'PUT /admin/api/kobo-send/upload/kobo-up-9/parts/0',
    'PUT /admin/api/kobo-send/upload/kobo-up-9/parts/1',
    'PUT /admin/api/kobo-send/upload/kobo-up-9/parts/1',
    'PUT /admin/api/kobo-send/upload/kobo-up-9/parts/2',
  ]);
  assert.match(statusHistory[0], /^正在分片上传：44%（/);
  assert.match(statusHistory[1], /^正在分片上传：89%（/);
  assert.equal(completingStatus, '已上传 100%，正在解析转换 EPUB…');
  assert.equal(hLarge.toasts.at(-1).msg, '上传成功');

  // 3. Leaving /kobo-send mid-upload (!isCurrent()) aborts and triggers best-effort DELETE
  const hLeave = createUploadHarness({
    userId: 'u-kobo',
    apiImpl: async (url) => {
      if (url === '/admin/api/kobo-send') return kLeave.listPayload;
      if (url === '/admin/api/kobo-send/upload/init') {
        return { uploadId: 'kobo-abort-1', chunkBytes: 20 * MiB };
      }
      if (url === '/admin/api/kobo-send/upload/kobo-abort-1') {
        return null;
      }
      throw new Error(`unexpected ${url}`);
    },
    xhrImpl: (xhr) => {
      const partIdx = Number(xhr.url.split('/').pop());
      if (partIdx === 0) {
        xhr.status = 200;
        xhr.onload();
        // Simulate user navigating away from /kobo-send right after part 0 completes
        hLeave.ctx.routeSeq += 1;
        hLeave.ctx.state.routeSeq = hLeave.ctx.routeSeq;
        return;
      }
      throw new Error('part 1 should not start after navigating away');
    },
  });
  const kLeave = setupKoboSendPanel(hLeave);
  await hLeave.ctx.renderKoboSend();
  kLeave.fileInput.files = [makeMockFile('leave.epub', 45 * MiB)];
  await kLeave.form.onsubmit({ preventDefault() {} });

  assert.equal(hLeave.xhrCalls.length, 1);
  assert.deepEqual(
    hLeave.apiCalls.filter((c) => c.url !== '/admin/api/kobo-send').map((c) => `${c.method} ${c.url}`),
    [
      'POST /admin/api/kobo-send/upload/init',
      'DELETE /admin/api/kobo-send/upload/kobo-abort-1',
    ],
  );
  assert.equal(hLeave.toasts.length, 0);

  // 4. Permanent failure on Kobo chunk upload triggers DELETE and shows error
  const hFail = createUploadHarness({
    userId: 'u-kobo',
    apiImpl: async (url, opts) => {
      if (url === '/admin/api/kobo-send') return kFail.listPayload;
      if (url === '/admin/api/kobo-send/upload/init') return { uploadId: 'kobo-err-2', chunkBytes: 20 * MiB };
      if (url === '/admin/api/kobo-send/upload/kobo-err-2' && opts.method === 'DELETE') return null;
      throw new Error(`unexpected ${opts.method} ${url}`);
    },
    xhrImpl: (xhr) => {
      xhr.status = 413;
      xhr.responseText = JSON.stringify({ message: 'Kobo quota exceeded' });
      xhr.onload();
    },
  });
  const kFail = setupKoboSendPanel(hFail);
  await hFail.ctx.renderKoboSend();
  kFail.fileInput.files = [makeMockFile('quota.epub', 45 * MiB)];
  await kFail.form.onsubmit({ preventDefault() {} });

  assert.equal(kFail.statusEl.textContent, 'Kobo quota exceeded');
  assert.equal(kFail.submitBtn.disabled, false);
  assert.equal(hFail.apiCalls.at(-1).method, 'DELETE');
  assert.equal(hFail.apiCalls.at(-1).url, '/admin/api/kobo-send/upload/kobo-err-2');
});
