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
  const routeCalls = [];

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
    currentUserId: () => ctx.state.auth?.userId || '',
    isAdminUser: () => true,
    isAndroidClient: () => false,
    navigate() {},
    route: async (opts) => {
      routeCalls.push(opts || {});
      ctx.routeSeq += 1;
      ctx.state.routeSeq = ctx.routeSeq;
      return ctx.renderAdmin();
    },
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
  assert.equal(
    /#[0-9a-fA-F]{3,8}\b|\brgba?\s*\(/.test(body.innerHTML),
    false,
    'renderAdmin error card HTML must rely solely on dual-theme CSS variables (zero hardcoded #hex/rgb/rgba)'
  );
  assert.equal(toasts.length, 1);
  assert.equal(toasts[0].kind, 'error');
  assert.match(toasts[0].msg, /request timed out/);
  const retryBtn = dom.byId.get('admin-tab-retry-btn');
  assert.ok(retryBtn && typeof retryBtn.onclick === 'function', '#admin-tab-retry-btn must be rendered with onclick handler');

  // 2. Clicking #admin-tab-retry-btn calls route({ reuseAuth: true }), increments routeSeq, and renders overview.
  apiMode = 'ok';
  retryBtn.onclick();
  await new Promise((r) => setTimeout(r, 10));
  assert.equal(routeCalls.length, 1, '#admin-tab-retry-btn must invoke route({ reuseAuth: true })');
  assert.equal(routeCalls[0].reuseAuth, true, '#admin-tab-retry-btn must pass { reuseAuth: true } to route');
  assert.equal(ctx.routeSeq, 2, 'retry route() call must increment routeSeq');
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

  // 4. Stale tab switch during in-flight 504 must be silently discarded.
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

  // 5. Stale routeSeq increment during in-flight 504 must be silently discarded.
  ctx.state.adminTab = 'overview';
  const pendingSeq = ctx.renderAdmin();
  await new Promise((r) => setTimeout(r, 0));
  ctx.routeSeq += 1;
  ctx.state.routeSeq = ctx.routeSeq;
  rejectInFlight(err504);
  await pendingSeq;
  assert.equal(toasts.length, 0, 'stale routeSeq 504 must be silently discarded');
  assert.equal(dom.byId.get('admin-tab-retry-btn'), undefined, 'stale routeSeq 504 must not mount retry card');

  // 6. Detached #admin-tab-body (!body.isConnected) during in-flight 504 must be silently discarded.
  const pendingDetached = ctx.renderAdmin();
  await new Promise((r) => setTimeout(r, 0));
  dom.byId.get('admin-tab-body').isConnected = false;
  rejectInFlight(err504);
  await pendingDetached;
  assert.equal(toasts.length, 0, 'detached body 504 must be silently discarded');
  assert.equal(dom.byId.get('admin-tab-retry-btn'), undefined, 'detached body 504 must not mount retry card');

  // 7. Non-overview tab (jobs) throwing inside switch(tab) also hits boundary, mounts #admin-tab-retry-btn, and clicking retry recovers.
  let jobsAttempts = 0;
  ctx.location.search = '?tab=jobs';
  ctx.renderAdminJobs = async (target) => {
    jobsAttempts += 1;
    if (jobsAttempts === 1) throw new Error('jobs tab 500 failure');
    target.innerHTML = '<div class="stat-grid">jobs recovered</div>';
  };
  await ctx.renderAdmin();
  assert.equal(toasts.length, 1);
  assert.match(toasts[0].msg, /jobs tab 500 failure/);
  const jobsRetry = dom.byId.get('admin-tab-retry-btn');
  assert.ok(jobsRetry && typeof jobsRetry.onclick === 'function', 'jobs tab failure must mount #admin-tab-retry-btn');
  jobsRetry.onclick();
  await new Promise((r) => setTimeout(r, 10));
  assert.equal(jobsAttempts, 2, 'clicking #admin-tab-retry-btn must re-run jobs tab');
  assert.match(dom.byId.get('admin-tab-body').innerHTML, /jobs recovered/);
});

test('top-level route() catches unexpected page renderer rejections without unhandled rejection and #route-retry-btn recovers', async () => {
  const routeSlice = extractSlice('  let routeSeq = 0;', '  route();\n})();');
  const toasts = [];
  const appEl = { innerHTML: '', style: {}, hasAttribute: () => false, removeAttribute() {} };
  const retryButtons = new Map();
  let renderAttempts = 0;
  let adminRecovered = false;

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
      retryButtons.clear();
      if (html.includes('id="route-retry-btn"')) {
        retryButtons.set('route-retry-btn', { id: 'route-retry-btn', onclick: null });
      }
    },
    api: async (url) => {
      assert.equal(url, '/admin/api/auth/status');
      return { claimed: true, authenticated: true, userId: 'u-admin', isAdmin: true, showNsfw: false };
    },
    renderAdmin: async () => {
      renderAttempts += 1;
      if (renderAttempts === 1) throw new Error('unexpected render boom');
      adminRecovered = true;
    },
  });

  vm.runInContext(routeSlice, ctx);
  // Must resolve cleanly (caught inside route()) rather than throwing an unhandled rejection.
  await ctx.route();
  assert.equal(toasts.length, 1);
  assert.equal(toasts[0].kind, 'error');
  assert.match(toasts[0].msg, /unexpected render boom/);
  const routeRetryBtn = retryButtons.get('route-retry-btn');
  assert.ok(routeRetryBtn && typeof routeRetryBtn.onclick === 'function', 'route() catch fallback must render interactive #route-retry-btn');

  // Clicking #route-retry-btn re-invokes route() and recovers cleanly.
  routeRetryBtn.onclick();
  await new Promise((r) => setTimeout(r, 10));
  assert.equal(renderAttempts, 2);
  assert.equal(adminRecovered, true);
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

test('runAdminSubRender catches sub-page refresh errors into toast and respects stale guards', async () => {
  const adminSlice = extractSlice('  async function renderAdmin()', '  function paintAdminUpdateBanner(');
  const toasts = [];
  const body = { isConnected: true };
  const ctx = vm.createContext({
    Object,
    Array,
    Number,
    String,
    Boolean,
    Promise,
    Error,
    routeSeq: 1,
    state: {
      auth: { authenticated: true, userId: 'u-admin', isAdmin: true },
      adminTab: 'settings',
      routeSeq: 1,
    },
    currentUserId: () => (ctx.state.auth.authenticated ? ctx.state.auth.userId : ''),
    toast: (msg, kind = 'ok') => toasts.push({ msg, kind }),
  });
  vm.runInContext(adminSlice, ctx);

  // 1. Rejection turns into error toast without propagating an unhandled rejection.
  await ctx.runAdminSubRender('settings', body, async () => {
    throw new Error('backend 504 timeout');
  });
  assert.equal(toasts.length, 1);
  assert.equal(toasts[0].kind, 'error');
  assert.match(toasts[0].msg, /backend 504 timeout/);

  // 2. AbortError is silently discarded.
  toasts.length = 0;
  await ctx.runAdminSubRender('settings', body, async () => {
    const err = new Error('aborted');
    err.name = 'AbortError';
    throw err;
  });
  assert.equal(toasts.length, 0);

  // 3. Cross-account switch during in-flight refresh silently discards late error.
  let rejLate;
  const p = ctx.runAdminSubRender('settings', body, () => new Promise((_, rej) => { rejLate = rej; }));
  ctx.state.auth.userId = 'u-other';
  rejLate(new Error('late error'));
  await p;
  assert.equal(toasts.length, 0, 'cross-account stale sub-render error must be silenced');

  // 4. Tab switch during in-flight refresh silently discards late error.
  ctx.state.auth.userId = 'u-admin';
  const p2 = ctx.runAdminSubRender('settings', body, () => new Promise((_, rej) => { rejLate = rej; }));
  ctx.state.adminTab = 'jobs';
  rejLate(new Error('switched tab error'));
  await p2;
  assert.equal(toasts.length, 0, 'switched-tab stale sub-render error must be silenced');
});

test('renderAdminSources discards stale responses after cross-account switch (uid === currentUserId())', async () => {
  const sourcesSlice = extractSlice('  let sourcesRenderSeq = 0;', '  function openWebDAVModal(');
  let resolveAccount;
  let resolveWebdav;
  const body = {
    isConnected: true,
    innerHTML: 'initial',
    querySelectorAll: () => [],
  };
  const ctx = vm.createContext({
    Object,
    Array,
    Number,
    String,
    Boolean,
    Promise,
    Error,
    routeSeq: 5,
    state: {
      auth: { authenticated: true, userId: 'u-admin-a', isAdmin: true },
      routeSeq: 5,
    },
    currentUserId: () => (ctx.state.auth.authenticated ? ctx.state.auth.userId : ''),
    document: { getElementById: () => ({ onclick: null }) },
    esc: (v) => String(v ?? ''),
    fmtTime: (v) => String(v || '-'),
    toast() {},
    api: (url) => {
      if (url === '/admin/api/account') return new Promise((res) => { resolveAccount = res; });
      if (url === '/admin/api/webdav-accounts') return new Promise((res) => { resolveWebdav = res; });
      return Promise.resolve({});
    },
  });
  vm.runInContext(sourcesSlice, ctx);

  const pending = ctx.renderAdminSources(body);
  // Switch active user before API responses arrive.
  ctx.state.auth.userId = 'u-admin-b';
  resolveAccount({ hasRefreshToken: true, hasAccessToken: true, updatedAt: '2026-01-01T00:00:00Z' });
  resolveWebdav([{ id: 'wd-1', name: 'Private NAS', baseUrl: 'http://example.invalid/dav' }]);
  await pending;

  assert.equal(body.innerHTML, 'initial', 'renderAdminSources must discard cross-account stale response');
});

test('renderAdminUsers wraps post-write refreshes in runAdminSubRender into toast without unhandled rejections', async () => {
  const adminSlice = extractSlice('  async function renderAdmin()', '  function paintAdminUpdateBanner(');
  const usersSlice = extractSlice('  async function renderAdminUsers(body) {', '  function openUserFormModal(');

  const toasts = [];
  const modalCallbacks = [];
  const unhandled = [];
  const onUnhandled = (reason) => unhandled.push(reason);
  process.on('unhandledRejection', onUnhandled);

  try {
    let failRefresh = false;
    const buttons = {
      create: { id: 'btn-create-user', isConnected: true, onclick: null },
      edit: { isConnected: true, onclick: null, getAttribute: (k) => (k === 'data-usr-edit' ? 'u-2' : null) },
      reset: { isConnected: true, onclick: null, getAttribute: (k) => (k === 'data-usr-reset' ? 'u-2' : null) },
      toggle: { isConnected: true, onclick: null, getAttribute: (k) => (k === 'data-usr-toggle' ? 'u-2' : null) },
      kick: { isConnected: true, onclick: null, getAttribute: (k) => (k === 'data-usr-kick' ? 'u-2' : null) },
      del: { isConnected: true, onclick: null, getAttribute: (k) => (k === 'data-usr-del' ? 'u-2' : null) },
    };
    const resetForm = { onsubmit: null };
    const body = {
      isConnected: true,
      innerHTML: '',
      querySelector: (sel) => (sel === '#btn-create-user' ? buttons.create : null),
      querySelectorAll: (sel) => {
        if (sel === 'button[data-usr-edit]') return [buttons.edit];
        if (sel === 'button[data-usr-reset]') return [buttons.reset];
        if (sel === 'button[data-usr-toggle]') return [buttons.toggle];
        if (sel === 'button[data-usr-kick]') return [buttons.kick];
        if (sel === 'button[data-usr-del]') return [buttons.del];
        return [];
      },
    };
    const ctx = vm.createContext({
      Object,
      Array,
      Map,
      Number,
      String,
      Boolean,
      Promise,
      Error,
      encodeURIComponent,
      routeSeq: 1,
      state: {
        auth: { authenticated: true, userId: 'u-admin', isAdmin: true },
        adminTab: 'users',
        routeSeq: 1,
      },
      currentUserId: () => (ctx.state.auth.authenticated ? ctx.state.auth.userId : ''),
      document: {
        getElementById: (id) => {
          if (id === 'usr-reset-form') return resetForm;
          if (id === 'usr-reset-pw' || id === 'usr-reset-pw2') return { value: 'NewSecret!123' };
          return null;
        },
      },
      esc: (v) => String(v ?? ''),
      fmtTime: (v) => String(v || '-'),
      toast: (msg, kind = 'ok') => toasts.push({ msg, kind }),
      confirmModal: async () => true,
      closeModal() {},
      openModal: ({ onMount }) => { if (onMount) onMount(); },
      openUserFormModal: (_existing, _libs, onSaved) => { modalCallbacks.push(onSaved); },
      api: async (url, opts) => {
        if (url === '/admin/api/users' && !opts) {
          if (failRefresh) throw new Error('users refresh 504 timeout');
          return [
            { id: 'u-admin', username: 'owner', role: 'admin', enabled: true, allLibraries: true },
            { id: 'u-2', username: 'reader', role: 'user', enabled: true, allLibraries: true },
          ];
        }
        if (url === '/admin/api/libraries') return [];
        if (url.endsWith('/kick')) return { kickedSessions: 1 };
        return {};
      },
    });
    vm.runInContext(adminSlice + '\n' + usersSlice, ctx);

    await ctx.renderAdminUsers(body);
    failRefresh = true;

    // Exercise all 6 post-write refresh paths when renderAdminUsers fails with 504.
    buttons.create.onclick();
    buttons.edit.onclick();
    assert.equal(modalCallbacks.length, 2, 'create and edit modal triggers must pass refreshUsers callback');
    for (const cb of modalCallbacks) {
      await cb();
    }

    buttons.reset.onclick();
    assert.equal(typeof resetForm.onsubmit, 'function');
    await resetForm.onsubmit({ preventDefault() {} });
    await buttons.toggle.onclick();
    await buttons.kick.onclick();
    await buttons.del.onclick();
    await new Promise((r) => setTimeout(r, 20));

    const errToasts = toasts.filter((t) => t.kind === 'error');
    assert.equal(errToasts.length, 6, `expected all 6 users refresh failures toasted, got ${JSON.stringify(errToasts)}`);
    for (const t of errToasts) {
      assert.match(t.msg, /users refresh 504 timeout/);
    }
    assert.equal(unhandled.length, 0, `expected zero unhandled rejections, got ${unhandled}`);
  } finally {
    process.removeListener('unhandledRejection', onUnhandled);
  }
});

test('Bangumi OAuth postMessage callback wraps renderAdminBangumi in runAdminSubRender into toast without unhandled rejections', async () => {
  const adminSlice = extractSlice('  async function renderAdmin()', '  function paintAdminUpdateBanner(');
  const oauthMsgSlice = extractSlice("  window.addEventListener('message', (event) => {", '  // --- Admin Multi-User Management Tab ---');

  const toasts = [];
  const unhandled = [];
  const onUnhandled = (reason) => unhandled.push(reason);
  process.on('unhandledRejection', onUnhandled);

  try {
    let messageHandler = null;
    const target = { id: 'admin-tab-body', isConnected: true };
    const ctx = vm.createContext({
      Object,
      Array,
      Number,
      String,
      Boolean,
      Promise,
      Error,
      routeSeq: 1,
      location: { origin: 'http://127.0.0.1:25600', pathname: '/admin' },
      state: {
        auth: { authenticated: true, userId: 'u-admin', isAdmin: true },
        adminTab: 'bangumi',
        bgmOAuthRefreshTarget: target,
        routeSeq: 1,
      },
      currentUserId: () => (ctx.state.auth.authenticated ? ctx.state.auth.userId : ''),
      document: { getElementById: (id) => (id === 'admin-tab-body' ? target : null) },
      window: { addEventListener: (ev, fn) => { if (ev === 'message') messageHandler = fn; } },
      toast: (msg, kind = 'ok') => toasts.push({ msg, kind }),
      renderAccountPage() {},
      renderAdminBangumi: async () => {
        throw new Error('bangumi oauth refresh 504 timeout');
      },
    });
    vm.runInContext(adminSlice + '\n' + oauthMsgSlice, ctx);
    assert.equal(typeof messageHandler, 'function', 'message listener must register');

    messageHandler({
      origin: 'http://127.0.0.1:25600',
      data: { type: 'MANGAALPHA_BGM_OAUTH_DONE', ok: true, message: '授权成功' },
    });
    await new Promise((r) => setTimeout(r, 20));

    const errToasts = toasts.filter((t) => t.kind === 'error');
    assert.equal(errToasts.length, 1, `expected OAuth refresh error toasted, got ${JSON.stringify(toasts)}`);
    assert.match(errToasts[0].msg, /bangumi oauth refresh 504 timeout/);
    assert.equal(unhandled.length, 0, `expected zero unhandled rejections, got ${unhandled}`);
  } finally {
    process.removeListener('unhandledRejection', onUnhandled);
  }
});
