'use strict';

const assert = require('node:assert/strict');
const { test } = require('node:test');
const vm = require('node:vm');
const { readAppJSSource } = require('./ui-bundle.cjs');

const appSource = readAppJSSource();

function extractSlice(startMarker, endMarker, source = appSource) {
  const start = source.indexOf(startMarker);
  assert.ok(start >= 0, `missing start marker: ${startMarker}`);
  const end = endMarker ? source.indexOf(endMarker, start + startMarker.length) : source.length;
  assert.ok(end > start, `missing end marker: ${endMarker}`);
  return source.slice(start, end);
}

function createAdminDOM() {
  const byId = new Map();
  const buttonsByAttr = [];

  function makeEl(id = '', attrs = {}) {
    let html = '';
    const el = {
      id,
      attrs: { ...attrs },
      isConnected: true,
      onclick: null,
      classList: {
        _set: new Set(String(attrs.class || '').split(/\s+/).filter(Boolean)),
        contains(c) { return this._set.has(c); },
      },
      getAttribute(k) { return Object.prototype.hasOwnProperty.call(this.attrs, k) ? this.attrs[k] : null; },
      get innerHTML() { return html; },
      set innerHTML(val) {
        html = String(val || '');
        if (this.id === 'admin-tab-body') {
          byId.delete('admin-tab-retry-btn');
          if (html.includes('id="admin-tab-retry-btn"')) {
            makeEl('admin-tab-retry-btn');
          }
        }
      },
      querySelector(sel) {
        if (sel === '#admin-tab-retry-btn') return byId.get('admin-tab-retry-btn') || null;
        if (sel === '.spinner') return html.includes('class="spinner"') ? { className: 'spinner' } : null;
        if (sel === '.stat-grid') return html.includes('class="stat-grid"') ? { className: 'stat-grid' } : null;
        return null;
      },
    };
    if (id) byId.set(id, el);
    return el;
  }

  return {
    byId,
    renderShell(_nav, html) {
      byId.clear();
      buttonsByAttr.length = 0;
      const body = makeEl('admin-tab-body');
      const bodyMatch = html.match(/<div id="admin-tab-body">([\s\S]*?)<\/div>\s*$/);
      body.innerHTML = bodyMatch ? bodyMatch[1] : '<div class="spinner"></div>';
      for (const m of html.matchAll(/data-admin-tab="([^"]+)"/g)) {
        buttonsByAttr.push(makeEl('', { 'data-admin-tab': m[1] }));
      }
      return body;
    },
    document: {
      title: '',
      getElementById: (id) => byId.get(id) || null,
      querySelectorAll: (sel) => (sel === 'button[data-admin-tab]' ? buttonsByAttr : []),
    },
  };
}

test('admin error boundary: 504 on /admin/api/status clears spinner, shows #admin-tab-retry-btn, and clicking retry renders overview', async () => {
  const adminSlice = extractSlice('  async function renderAdmin()', '  function paintAdminUpdateBanner(');
  const overviewSlice = extractSlice('  async function renderAdminOverview(body)', '  let sourcesRenderSeq = 0;');

  const dom = createAdminDOM();
  const toasts = [];
  let statusCalls = 0;
  let apiMode = 'timeout504';

  const ctx = vm.createContext({
    Object,
    Array,
    Number,
    String,
    Boolean,
    URLSearchParams,
    Promise,
    Error,
    routeSeq: 1,
    location: { pathname: '/admin', search: '?tab=overview', origin: 'http://127.0.0.1:25600' },
    requestAnimationFrame: (fn) => fn(),
    document: dom.document,
    state: {
      auth: { userId: 'u-admin', isAdmin: true },
      adminTab: 'overview',
      routeSeq: 1,
    },
    isAdminUser: () => true,
    isAndroidClient: () => false,
    navigate() {},
    refreshAdminUpdateBanner() {},
    renderShell: (nav, html) => dom.renderShell(nav, html),
    esc: (v) => String(v ?? '').replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;').replace(/"/g, '&quot;'),
    fmtBytes: (n) => `${n || 0} B`,
    toast: (msg, kind = 'ok') => toasts.push({ msg, kind }),
    api: async (url) => {
      assert.equal(url, '/admin/api/status');
      statusCalls += 1;
      if (apiMode === 'timeout504') {
        const err = new Error('request timed out');
        err.status = 504;
        err.code = 'REQUEST_TIMEOUT';
        throw err;
      }
      if (apiMode === 'abort') {
        const err = new Error('aborted');
        err.name = 'AbortError';
        throw err;
      }
      return {
        libraries: 3,
        hiddenLibraries: 0,
        series: 240,
        books: 2400,
        comicBytes: 1048576,
        bgmMatched: 180,
        configured115: false,
        webdavAccounts: 1,
        version: 'v4.3.0',
        dataDir: '/data',
        performance: { indexCount: 120, downloadBytes: 4096, downloadSamples: 4 },
      };
    },
  });

  vm.runInContext(adminSlice + '\n' + overviewSlice, ctx);

  // 1. First load hits HTTP 504 -> spinner removed, error toast emitted, #admin-tab-retry-btn mounted.
  await ctx.renderAdmin();
  const body = dom.byId.get('admin-tab-body');
  assert.ok(body, '#admin-tab-body must exist');
  assert.equal(body.querySelector('.spinner'), null, '504 failure must clear .spinner (never spin forever)');
  assert.equal(body.innerHTML.includes('spinner'), false, '#admin-tab-body HTML must not retain spinner');
  assert.equal(toasts.length, 1);
  assert.equal(toasts[0].kind, 'error');
  assert.match(toasts[0].msg, /request timed out/);
  const retryBtn = dom.byId.get('admin-tab-retry-btn');
  assert.ok(retryBtn && typeof retryBtn.onclick === 'function', '#admin-tab-retry-btn must be rendered with onclick handler');

  // 2. Clicking #admin-tab-retry-btn when /admin/api/status recovers renders the normal overview.
  apiMode = 'ok';
  retryBtn.onclick();
  await new Promise((r) => setTimeout(r, 10));
  const recoveredBody = dom.byId.get('admin-tab-body');
  assert.ok(recoveredBody.querySelector('.stat-grid'), 'retry click must render overview .stat-grid');
  assert.equal(dom.byId.get('admin-tab-retry-btn'), undefined, 'successful retry must replace error card');
  assert.equal(statusCalls, 2);

  // 3. AbortError must be silently ignored (no toast, no error card).
  toasts.length = 0;
  apiMode = 'abort';
  await ctx.renderAdmin();
  assert.equal(toasts.length, 0, 'AbortError must not toast');
  assert.equal(dom.byId.get('admin-tab-retry-btn'), undefined, 'AbortError must not mount retry error card');

  // 4. Stale routeSeq / switched tab during in-flight 504 must be silently discarded.
  let rejectInFlight;
  ctx.api = () => new Promise((_, rej) => { rejectInFlight = rej; });
  const pending = ctx.renderAdmin();
  await new Promise((r) => setTimeout(r, 0));
  ctx.state.adminTab = 'jobs';
  const err504 = new Error('request timed out');
  err504.status = 504;
  rejectInFlight(err504);
  await pending;
  assert.equal(toasts.length, 0, 'stale tab 504 must be silently discarded');
  assert.equal(dom.byId.get('admin-tab-retry-btn'), undefined, 'stale tab 504 must not overwrite active tab');
});

test('top-level route() catches unexpected page renderer rejections without unhandled rejection', async () => {
  const routeSlice = extractSlice('  let routeSeq = 0;', '  route();\n})();');
  const toasts = [];
  const appEl = { innerHTML: '', style: {}, hasAttribute: () => false, removeAttribute() {} };
  const retryButtons = new Map();

  const ctx = vm.createContext({
    Object,
    Array,
    Number,
    String,
    Boolean,
    Date,
    URLSearchParams,
    Promise,
    Error,
    location: { pathname: '/admin', search: '', origin: 'http://127.0.0.1:25600' },
    history: { state: null, replaceState() {} },
    localStorage: { getItem: () => null, setItem() {} },
    document: {
      title: '',
      visibilityState: 'visible',
      getElementById: (id) => (id === 'app' ? appEl : (retryButtons.get(id) || null)),
    },
    window: { scrollTo() {} },
    state: {
      auth: { claimed: true, authenticated: true, userId: 'u-admin', isAdmin: true, showNsfw: false },
      authCheckedAt: Date.now(),
      routeSeq: 0,
    },
    closeActionMenu() {},
    stopPolling() {},
    teardownShelfObserver() {},
    closeConfirmModal() {},
    loadCoverVersion() {},
    bumpCoverVersion() {},
    resetDisplayPrefs() {},
    updateFooterVersion() {},
    ensureDisplayPrefs: async () => {},
    esc: (v) => String(v ?? ''),
    toast: (msg, kind = 'ok') => toasts.push({ msg, kind }),
    renderShell(_nav, html) {
      appEl.innerHTML = html;
      if (html.includes('id="route-retry-btn"')) {
        retryButtons.set('route-retry-btn', { id: 'route-retry-btn', onclick: null });
      }
    },
    api: async (url) => {
      assert.equal(url, '/admin/api/auth/status');
      return { claimed: true, authenticated: true, userId: 'u-admin', isAdmin: true, showNsfw: false };
    },
    renderAdmin: async () => {
      throw new Error('unexpected render boom');
    },
  });

  vm.runInContext(routeSlice, ctx);
  // Must resolve cleanly (caught inside route()) rather than throwing an unhandled rejection.
  await ctx.route();
  assert.equal(toasts.length, 1);
  assert.equal(toasts[0].kind, 'error');
  assert.match(toasts[0].msg, /unexpected render boom/);
  assert.ok(retryButtons.has('route-retry-btn'), 'route() catch fallback must render #route-retry-btn');
});

test('renderAdminSettings parses /admin/api/cache entries array and stays compatible with legacy object stub', async () => {
  const fmtMiBSlice = extractSlice('  function fmtMiB(n) {', '  function bytesToMiBInput(');
  const settingsSlice = extractSlice('  async function renderAdminSettings(body) {', '  // --- Admin Security & API Keys Tab ---');

  async function renderWithCachePayload(cachePayload) {
    const body = {
      innerHTML: '',
      isConnected: true,
      querySelector: () => null,
      querySelectorAll: () => [],
    };
    const stubForm = { onsubmit: null };
    const ctx = vm.createContext({
      Object,
      Array,
      Map,
      Number,
      String,
      Boolean,
      URLSearchParams,
      Promise,
      Error,
      navigator: { userAgent: 'Mozilla/5.0' },
      location: {
        protocol: 'http:',
        hostname: '127.0.0.1',
        port: '25600',
        pathname: '/admin',
        search: '?tab=settings',
        hash: '',
        origin: 'http://127.0.0.1:25600',
      },
      history: { replaceState() {} },
      requestAnimationFrame: (fn) => fn(),
      document: {
        getElementById: (id) => (id === 'sys-settings-form' ? stubForm : null),
      },
      routeSeq: 1,
      state: {
        auth: { userId: 'u-admin', isAdmin: true },
        routeSeq: 1,
        taxonomies: { loaded: true },
      },
      paintAdminUpdateBanner() {},
      selfUpdateLayoutLabel: (v) => String(v || ''),
      selfUpdateProgressHTML: () => '',
      isSelfUpdateBusyState: () => false,
      bytesToMiBInput: (v, d) => String(v ? Number(v) / 1048576 : d),
      mibInputToBytes: (v) => String(Math.round(Number(v) * 1048576)),
      fmtBytes: (n) => `${n || 0} B`,
      fmtTime: (t) => String(t || '-'),
      esc: (v) => String(v ?? '').replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;').replace(/"/g, '&quot;'),
      toast() {},
      api: async (url) => {
        if (url === '/admin/api/cache') return cachePayload;
        if (url === '/admin/api/settings') return { listenPort: '25600', portEditable: 'false', portManagedBy: 'docker' };
        if (url === '/admin/api/diagnostics?limit=80') return { status: { eventsCount: 0, totalBytes: 0 }, events: [] };
        if (url === '/admin/api/update/status') return { currentVersion: 'v4.3.0' };
        if (url === '/admin/api/archive-passwords') return { groups: [], totalPasswords: 0, totalBindings: 0 };
        return {};
      },
    });
    vm.runInContext(fmtMiBSlice + '\n' + settingsSlice, ctx);
    await ctx.renderAdminSettings(body);
    return body.innerHTML;
  }

  // 1. Production /admin/api/cache array shape: entries: [{ type, files, bytes }, ...]
  const arrayHTML = await renderWithCachePayload({
    entries: [
      { type: 'range', files: 3, bytes: 2097152 },
      { type: 'page', files: 5, bytes: 3145728 },
    ],
    archiveIndexes: 12,
    seriesThumbnails: { files: 4, bytes: 1048576 },
    bangumiCovers: { files: 2, bytes: 524288 },
  });
  assert.match(arrayHTML, /2\.0 MiB · 3 块/, 'Range cache card must render 2.0 MiB · 3 块 from entries array');
  assert.match(arrayHTML, /3\.0 MiB · 5 页/, 'Page cache card must render 3.0 MiB · 5 页 from entries array');
  assert.equal(arrayHTML.includes('0.0 MiB · 0 块'), false, 'Range cache must not fall back to 0.0 MiB');
  assert.equal(arrayHTML.includes('0.0 MiB · 0 页'), false, 'Page cache must not fall back to 0.0 MiB');

  // 2. Legacy object stub compatibility: { entries: {} } and keyed object entries
  const emptyObjHTML = await renderWithCachePayload({
    entries: {},
    archiveIndexes: 0,
    seriesThumbnails: {},
    bangumiCovers: {},
  });
  assert.match(emptyObjHTML, /0\.0 MiB · 0 块/, 'empty object stub should render 0.0 MiB · 0 块 cleanly');
  assert.match(emptyObjHTML, /0\.0 MiB · 0 页/, 'empty object stub should render 0.0 MiB · 0 页 cleanly');

  const keyedObjHTML = await renderWithCachePayload({
    entries: {
      range: { files: 2, bytes: 1048576 },
      page: { files: 4, bytes: 4194304 },
    },
    archiveIndexes: 1,
    seriesThumbnails: {},
    bangumiCovers: {},
  });
  assert.match(keyedObjHTML, /1\.0 MiB · 2 块/, 'keyed object stub must remain supported for range');
  assert.match(keyedObjHTML, /4\.0 MiB · 4 页/, 'keyed object stub must remain supported for page');
});
