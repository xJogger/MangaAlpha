const assert = require('node:assert/strict');
const fs = require('node:fs');
const os = require('node:os');
const path = require('node:path');
const { test } = require('node:test');
const vm = require('node:vm');
const {
  UI_SRC_DIR,
  LEGACY_APP_JS,
  MAX_MODULE_LINES,
  listAppJSModules,
  readAppJSSource,
  checkAppJSBundle,
} = require('./ui-bundle.cjs');

const appSource = readAppJSSource();
const cssSource = fs.readFileSync(path.join(__dirname, '../internal/httpserver/static/ui/app.css'), 'utf8');

function extractSlice(startMarker, endMarker, source = appSource) {
  const start = source.indexOf(startMarker);
  assert.ok(start >= 0, `missing start marker: ${startMarker}`);
  const end = endMarker ? source.indexOf(endMarker, start + startMarker.length) : source.length;
  assert.ok(end > start, `missing end marker: ${endMarker}`);
  return source.slice(start, end);
}

test('2A: static/ui/src modules satisfy count, line limits, syntax validity, legacy removal, and fallback', () => {
  const modules = listAppJSModules();
  assert.ok(modules.length >= 6 && modules.length <= 8, `expected 6~8 modules, got ${modules.length}`);
  assert.deepEqual(modules, [...modules].sort((a, b) => (a < b ? -1 : a > b ? 1 : 0)));
  assert.equal(fs.existsSync(LEGACY_APP_JS), false, 'legacy monolithic app.js must be deleted');

  const report = checkAppJSBundle();
  assert.equal(report.modules.length, modules.length);
  for (const mod of report.modules) {
    assert.ok(mod.lines >= 1200 && mod.lines <= 3000, `module ${mod.name} has ${mod.lines} lines (target 1200~3000)`);
    assert.ok(mod.lines <= MAX_MODULE_LINES);
  }
  assert.doesNotThrow(() => new vm.Script(appSource, { filename: 'app.js' }));

  // Verify readAppJSSource falls back to legacyPath when srcDir is missing/empty
  const tmpDir = fs.mkdtempSync(path.join(os.tmpdir(), 'ui-bundle-test-'));
  try {
    const legacyFixture = path.join(tmpDir, 'app.js');
    fs.writeFileSync(legacyFixture, '(() => { /* legacy fallback */ })();\n', 'utf8');
    const fallbackSrc = readAppJSSource({ srcDir: path.join(tmpDir, 'nonexistent-src'), legacyPath: legacyFixture });
    assert.match(fallbackSrc, /legacy fallback/);
  } finally {
    fs.rmSync(tmpDir, { recursive: true, force: true });
  }
});

test('3A + P1-B6: 4-way bounded fetch cover warmer caps concurrency at 4, never appends _r=, honors Retry-After, and aborts on route change', async () => {
  const origin = 'https://fixture.example';
  const listeners = new Map();
  const timers = [];
  const inFlight = [];
  const abortedUrls = [];
  const seenUrls = [];
  let maxObservedConcurrency = 0;

  const MockURL = class extends URL {};
  MockURL.createObjectURL = () => `blob:${origin}/cover`;
  MockURL.revokeObjectURL = () => {};

  const ctx = vm.createContext({
    URL: MockURL,
    AbortController,
    location: { origin },
    state: { coverVer: 42 },
    currentUserId: () => 'u-warm',
    document: {
      addEventListener(type, listener) { listeners.set(type, listener); },
    },
    fetch: (url, opts = {}) => new Promise((resolve, reject) => {
      seenUrls.push(url);
      const entry = { url, opts, resolve, reject };
      inFlight.push(entry);
      maxObservedConcurrency = Math.max(maxObservedConcurrency, inFlight.length);
      if (opts.signal) {
        opts.signal.addEventListener('abort', () => {
          abortedUrls.push(url);
          const idx = inFlight.indexOf(entry);
          if (idx >= 0) inFlight.splice(idx, 1);
          const err = new Error('Aborted');
          err.name = 'AbortError';
          reject(err);
        }, { once: true });
      }
    }),
    setTimeout(run, delay) {
      const t = { run, delay, cleared: false };
      timers.push(t);
      return t;
    },
    clearTimeout(t) {
      if (t) t.cleared = true;
    },
  });

  vm.runInContext([
    extractSlice('  function coverThumbURL(', '  function isSeriesPath('),
    extractSlice('  const coverRetryDelays', '  // --- Reader Return Silent Refresh ---'),
    'globalThis.abortCoverWarmers = abortCoverWarmers;',
  ].join('\n'), ctx);

  const makeImg = (id) => {
    const classes = new Set();
    const frameClasses = new Set();
    const frame = {
      classes: frameClasses,
      classList: { add: (n) => frameClasses.add(n), remove: (n) => frameClasses.delete(n) },
    };
    return {
      tagName: 'IMG',
      src: origin + ctx.coverThumbURL('series', id),
      isConnected: true,
      classes,
      frame,
      parentElement: frame,
      closest: () => frame,
      classList: { add: (n) => classes.add(n), remove: (n) => classes.delete(n) },
    };
  };

  // Trigger 10 cold cover errors simultaneously
  const imgs = Array.from({ length: 10 }, (_, i) => makeImg(`s-${i}`));
  for (const img of imgs) {
    listeners.get('error')({ type: 'error', target: img });
    assert.equal(img.classes.has('cover-warming'), true);
    assert.equal(img.frame.classes.has('cover-warming-frame'), true);
  }
  assert.equal(timers.length, 10);
  // Fire all initial 1200ms timers
  for (const t of timers.splice(0)) {
    assert.equal(t.delay, 1200);
    t.run();
  }

  // Strictly capped at 4 concurrent in-flight fetch probes
  assert.equal(inFlight.length, 4);
  assert.equal(maxObservedConcurrency, 4);

  // First in-flight returns 503 with Retry-After: 6 -> releases slot immediately and schedules 6000ms backoff
  const first = inFlight.shift();
  first.resolve({ status: 503, headers: { get: (k) => (k === 'Retry-After' ? '6' : null) } });
  await new Promise((r) => setImmediate(r));

  assert.equal(inFlight.length, 4, 'queued 5th cover must take the freed slot');
  assert.equal(maxObservedConcurrency, 4, 'concurrency must never exceed 4');
  assert.equal(timers.length, 1);
  assert.equal(timers[0].delay, 6000, 'Retry-After: 6 must override shorter default backoff');

  // Every fetch URL must remain completely clean without &_r=
  for (const u of seenUrls) {
    assert.equal(u.includes('_r='), false, `unexpected _r= in ${u}`);
    assert.match(u, /\?u=u-warm&v=42&defer=1&placeholder=1$/);
  }

  // Route transition aborts all 4 active fetches, clears queued covers & timers, and removes warming classes
  ctx.abortCoverWarmers();
  await new Promise((r) => setImmediate(r));
  assert.equal(abortedUrls.length, 4, 'all 4 in-flight fetch controllers must be aborted');
  assert.equal(inFlight.length, 0);
  assert.equal(timers[0].cleared, true);
  for (const img of imgs) {
    assert.equal(img.classes.has('cover-warming'), false);
    assert.equal(img.frame.classes.has('cover-warming-frame'), false);
  }
});

test('3A + P1-2: collections and readlists cold covers warm via bounded 503 -> 200 retry without _r=', async () => {
  const origin = 'https://fixture.example';
  const listeners = new Map();
  const timers = [];
  const inFlight = [];
  const seenUrls = [];
  const createdBlobs = [];
  const revokedBlobs = [];

  const MockURL = class extends URL {};
  MockURL.createObjectURL = (blob) => {
    const u = `blob:${origin}/warmed-${createdBlobs.length + 1}`;
    createdBlobs.push({ u, blob });
    return u;
  };
  MockURL.revokeObjectURL = (u) => { revokedBlobs.push(u); };

  const ctx = vm.createContext({
    URL: MockURL,
    AbortController,
    location: { origin },
    state: { coverVer: 77 },
    currentUserId: () => 'u-org',
    document: {
      addEventListener(type, listener) { listeners.set(type, listener); },
    },
    fetch: (url, opts = {}) => new Promise((resolve, reject) => {
      seenUrls.push(url);
      inFlight.push({ url, opts, resolve, reject });
    }),
    setTimeout(run, delay) {
      const t = { run, delay, cleared: false };
      timers.push(t);
      return t;
    },
    clearTimeout(t) {
      if (t) t.cleared = true;
    },
  });

  vm.runInContext([
    extractSlice('  function coverThumbURL(', '  function isSeriesPath('),
    extractSlice('  const coverRetryDelays', '  // --- Reader Return Silent Refresh ---'),
  ].join('\n'), ctx);

  const makeImg = (type, id) => {
    const classes = new Set();
    const frameClasses = new Set();
    const frame = {
      classes: frameClasses,
      classList: { add: (n) => frameClasses.add(n), remove: (n) => frameClasses.delete(n) },
    };
    return {
      tagName: 'IMG',
      src: origin + ctx.coverThumbURL(type, id),
      isConnected: true,
      classes,
      frame,
      parentElement: frame,
      closest: () => frame,
      classList: { add: (n) => classes.add(n), remove: (n) => classes.delete(n) },
    };
  };

  const colImg = makeImg('collections', 'col-1');
  const rlImg = makeImg('readlists', 'rl-1');

  listeners.get('error')({ type: 'error', target: colImg });
  listeners.get('error')({ type: 'error', target: rlImg });
  assert.equal(colImg.classes.has('cover-warming'), true);
  assert.equal(rlImg.classes.has('cover-warming'), true);
  assert.equal(timers.length, 2, 'both collections and readlists cold covers must schedule warming probes');

  // Fire initial 1200ms retry timers -> both enter fetch warmer
  for (const t of timers.splice(0)) {
    assert.equal(t.delay, 1200);
    t.run();
  }
  assert.equal(inFlight.length, 2);

  // First probe returns 503 for both -> schedules second backoff (2000ms)
  for (const req of inFlight.splice(0)) {
    assert.equal(req.url.includes('_r='), false);
    assert.match(req.url, /^https:\/\/fixture\.example\/api\/v1\/(collections|readlists)\/[^/]+\/thumbnail\?u=u-org&v=77&defer=1&placeholder=1$/);
    req.resolve({ status: 503, headers: { get: () => null } });
  }
  await new Promise((r) => setImmediate(r));
  assert.equal(timers.length, 2);

  // Second probe returns 200 with blob payload
  for (const t of timers.splice(0)) {
    assert.equal(t.delay, 2000);
    t.run();
  }
  assert.equal(inFlight.length, 2);
  for (const req of inFlight.splice(0)) {
    req.resolve({
      status: 200,
      headers: { get: () => null },
      blob: async () => ({ type: 'image/jpeg', size: 128 }),
    });
  }
  await new Promise((r) => setImmediate(r));
  await new Promise((r) => setImmediate(r));

  assert.match(colImg.src, /^blob:https:\/\/fixture\.example\/warmed-/);
  assert.match(rlImg.src, /^blob:https:\/\/fixture\.example\/warmed-/);
  for (const u of seenUrls) {
    assert.equal(u.includes('_r='), false, `unexpected _r= in ${u}`);
  }

  // Simulating image load clears warming classes and revokes temporary object URLs
  listeners.get('load')({ type: 'load', target: colImg });
  listeners.get('load')({ type: 'load', target: rlImg });
  assert.equal(colImg.classes.has('cover-warming'), false);
  assert.equal(rlImg.classes.has('cover-warming'), false);
  assert.equal(revokedBlobs.length, 2);
});

test('3A + P1-B6: CSS warming skeleton uses theme variables only, detached new Image() removed, and collections/readlists use coverThumbURL', () => {
  const warmingIdx = cssSource.indexOf('.cover-warming-frame,');
  assert.ok(warmingIdx >= 0, 'expected .cover-warming-frame skeleton rule in app.css');
  const warmingSlice = cssSource.slice(warmingIdx);
  assert.equal(/#[0-9a-fA-F]{3,8}\b|rgba?\(/.test(warmingSlice), false, 'warming skeleton CSS must not hardcode colors');
  assert.match(warmingSlice, /var\(--bg-hover\)/);
  assert.match(warmingSlice, /var\(--bg-card\)/);
  assert.match(warmingSlice, /prefers-reduced-motion:\s*reduce/);

  // No detached new Image() preloads in series/book detail
  assert.equal(appSource.includes("new Image().src = coverThumbURL("), false);

  // All collection & readlist thumbnails go through coverThumbURL(...)
  const orgSlice = extractSlice('  async function renderCollections()', '  // --- Reading History Timeline (/history) ---');
  assert.equal(/\/api\/v1\/(collections|readlists)\/[^'"]+\/thumbnail/.test(orgSlice), false, 'raw thumbnail URL strings must be replaced with coverThumbURL');
  assert.ok(orgSlice.includes("coverThumbURL('collections', c.id)"));
  assert.ok(orgSlice.includes("coverThumbURL('collections', col.id)"));
  assert.ok(orgSlice.includes("coverThumbURL('readlists', rl.id)"));
});

test('3A: series detail in cover mode does not destroy or re-render cover <img> nodes when async maintOnly=1 resolves', async () => {
  const maintDeferred = Promise.withResolvers();
  const detailSlice = extractSlice('  // --- Series Detail View (/series/:id) ---', '  // --- Bangumi Match Modal ---');
  const actionMenuSlice = extractSlice('  // --- Action Menus ---', '  // --- Navigation ---');

  let booksBodyInnerHTMLWrites = 0;
  let coverObserverBinds = 0;
  const elements = new Map();
  const makeNode = (id = '') => {
    let html = '';
    const node = {
      id,
      open: false,
      isConnected: true,
      textContent: '',
      className: '',
      classList: { add() {}, remove() {}, toggle() {}, contains: () => false },
      get innerHTML() { return html; },
      set innerHTML(val) {
        if (id === 'series-books-body') booksBodyInnerHTMLWrites += 1;
        html = String(val || '');
        for (const m of html.matchAll(/\bid="([^"]+)"/g)) {
          if (!elements.has(m[1])) makeNode(m[1]);
        }
      },
      getAttribute: () => null,
      setAttribute() {},
      querySelector: () => null,
      querySelectorAll: () => [],
    };
    if (id) elements.set(id, node);
    return node;
  };
  const pageContent = makeNode('page-content');
  const booksBody = makeNode('series-books-body');
  const maintPanel = makeNode('series-maint-panel');
  const maintStats = makeNode('series-maint-stats');
  const maintJobs = makeNode('series-maint-jobs');
  makeNode('series-actions');
  makeNode('series-versions');

  const ctx = vm.createContext({
    URLSearchParams,
    CSS: { escape: (v) => String(v) },
    document: {
      title: '',
      getElementById: (id) => elements.get(id) || null,
      addEventListener() {},
    },
    window: {
      scrollX: 0,
      scrollY: 0,
      scrollTo() {},
      addEventListener() {},
      IntersectionObserver: class {
        constructor() { coverObserverBinds += 1; }
        observe() {}
        unobserve() {}
        disconnect() {}
      },
    },
    location: { pathname: '/series/ser-cover', search: '', origin: 'http://localhost' },
    localStorage: { getItem: () => null, setItem() {} },
    routeSeq: 1,
    state: {
      auth: { authenticated: true, userId: 'u-admin', isAdmin: true, role: 'admin' },
      coverVer: 5,
      seriesBooksViewOverride: { seriesId: 'ser-cover', mode: 'cover' },
      seriesBooks: null,
      libraries: [],
    },
    isAdminUser: () => true,
    displayPref: () => 'cover',
    saveDisplayPref: async () => {},
    pageGridColumns: () => 5,
    alignedGridPageSize: () => 60,
    esc: (v) => String(v ?? ''),
    fmtBytes: (n) => `${n} B`,
    fmtTime: (t) => String(t || ''),
    providerLabel: () => 'local',
    librarySourceText: () => '',
    renderSeriesTrackerBadge: () => '',
    renderShell: (_nav, html) => { pageContent.innerHTML = html; },
    navigate() {},
    toast() {},
    confirmModal: async () => true,
    openModal() {},
    closeModal() {},
    schedulePoll() {},
    stopPolling() {},
    loadSeriesCollectionsBar() {},
    api: async (url) => {
      if (url.includes('maintOnly=1')) return maintDeferred.promise;
      if (url.includes('/maintenance-jobs')) return [];
      return {
        series: { id: 'ser-cover', name: 'Cover Mode Test', booksCount: 2, booksReadCount: 0, metadata: { title: 'Cover Mode Test' } },
        books: [
          { id: 'b1', name: 'Vol 1', number: 1, size: '10 MB', media: { pagesCount: 20 } },
          { id: 'b2', name: 'Vol 2', number: 2, size: '12 MB', media: { pagesCount: 22 } },
        ],
        booksTotal: 2,
        hasMoreBooks: false,
        bookExtras: {},
        library: { id: 'l1', name: '主库', providerType: 'local' },
      };
    },
  });

  vm.runInContext(actionMenuSlice + '\n' + detailSlice, ctx);
  await ctx.renderSeriesDetail('ser-cover', { throwOnError: true });
  assert.equal(booksBodyInnerHTMLWrites, 1, 'initial render writes booksBody once');

  // Open maintenance panel and resolve async maintOnly=1 with bookMaint payload
  maintPanel.open = true;
  const statsPending = maintPanel.ontoggle();
  maintDeferred.resolve({
    indexSummary: '已有 2 卷索引',
    coverSummary: '已缓存',
    downloadStat: '尚无统计',
    bookMaint: {
      b1: { indexStatus: '索引：20 页', downloadStat: '5 MB/s' },
    },
  });
  await statsPending;

  assert.equal(booksBodyInnerHTMLWrites, 1, 'cover mode must NOT rewrite booksBody.innerHTML on maintOnly=1 resolve');
  assert.match(maintStats.innerHTML, /已有 2 卷索引/);
});

test('P1-C1: centralized schedulePoll/stopPolling prevents visibilitychange double-fire and rejects stale routeSeq', async () => {
  const timers = [];
  const docListeners = new Map();
  const doc = {
    hidden: false,
    visibilityState: 'visible',
    addEventListener(type, fn) { docListeners.set(type, fn); },
  };
  const pollSlice = extractSlice('  let pollRunSeq = 0;', '  async function api(');
  const state = {
    routeSeq: 1,
    pollTimer: null,
    pollFn: null,
    pollRun: null,
    pollSeq: null,
    pollToken: 0,
    pollInFlight: false,
    pollInFlightToken: 0,
    authCheckedAt: 123,
  };
  const ctx = vm.createContext({
    document: doc,
    state,
    routeSeq: 1,
    setTimeout(fn, ms) {
      const t = { fn, ms, cleared: false };
      timers.push(t);
      return t;
    },
    clearTimeout(t) { if (t) t.cleared = true; },
  });
  vm.runInContext(pollSlice, ctx);

  // 1. In-flight poll must NOT be double-fired by visibilitychange
  let inFlightCalls = 0;
  const gate = Promise.withResolvers();
  ctx.schedulePoll(async () => {
    inFlightCalls += 1;
    await gate.promise;
  }, 1000, 1);
  assert.equal(timers.length, 1);
  timers.shift().fn();
  assert.equal(inFlightCalls, 1);
  assert.equal(state.pollInFlight, true);

  // Simulate tab switch back while poll is still in flight
  docListeners.get('visibilitychange')();
  assert.equal(inFlightCalls, 1, 'visibilitychange must NOT re-enter while pollInFlight is true');

  gate.resolve();
  await new Promise((r) => setImmediate(r));
  assert.equal(state.pollInFlight, false);

  // 2. After route advances to seq=2, stale seq=1 calls to schedulePoll/stopPolling are ignored
  ctx.routeSeq = 2;
  state.routeSeq = 2;
  let newRoutePollRan = 0;
  ctx.schedulePoll(() => { newRoutePollRan += 1; }, 2000, 2);
  assert.equal(timers.length, 1);

  // Stale route seq=1 tries to stopPolling and schedulePoll
  ctx.stopPolling(1);
  assert.equal(timers[0].cleared, false, 'stale stopPolling(1) must NOT cancel seq=2 timer');
  assert.notEqual(state.pollFn, null);

  let zombieRan = 0;
  ctx.schedulePoll(() => { zombieRan += 1; }, 500, 1);
  assert.equal(timers.length, 1, 'stale schedulePoll(..., 1) must NOT schedule zombie timer');

  timers.shift().fn();
  assert.equal(newRoutePollRan, 1);
  assert.equal(zombieRan, 0);
});

test('P1-C1: admin tabs, update banner, agent-auth, and self-update poller discard stale routeSeq responses without zombie polls or surprise reloads', async () => {
  const adminLibSlice = extractSlice('  function paintAdminUpdateBanner(st) {', '  async function renderAdminSources(body) {');
  const jobsSlice = extractSlice('  // --- Admin Jobs Tab (Adaptive Polling ONLY when active!) ---', '  // --- Admin Cache & Settings Tab ---');
  const settingsSlice = extractSlice('  // --- Admin Cache & Settings Tab ---', '  // --- Admin Security & API Keys Tab ---');
  const usersSlice = extractSlice('  // --- Admin Multi-User Management Tab ---', '  function openUserFormModal(');
  const agentSlice = extractSlice('  // --- AI Agent One-Click Authorization Page (/agent-auth/:requestID) ---', "  window.addEventListener('message'");

  const overviewGate = Promise.withResolvers();
  const jobsGate = Promise.withResolvers();
  const usersGate = Promise.withResolvers();
  const bannerGate = Promise.withResolvers();
  const agentGate = Promise.withResolvers();
  const updateGate = Promise.withResolvers();

  let pollScheduled = 0;
  let pollStopped = 0;
  let reloadCalls = 0;
  const body = { innerHTML: 'initial', isConnected: true, querySelector: () => null, querySelectorAll: () => [] };
  const bannerSlot = { innerHTML: '', isConnected: true };
  const pageContent = { innerHTML: 'initial-agent', isConnected: true };

  const ctx = vm.createContext({
    URLSearchParams,
    Date,
    navigator: { userAgent: 'Mozilla/5.0' },
    location: { pathname: '/admin', search: '?tab=jobs', origin: 'http://localhost', reload: () => { reloadCalls += 1; } },
    history: { replaceState() {} },
    localStorage: { getItem: () => '0', setItem() {} },
    document: {
      title: '',
      getElementById: (id) => {
        if (id === 'admin-update-banner') return bannerSlot;
        if (id === 'page-content') return pageContent;
        return null;
      },
    },
    routeSeq: 10,
    state: {
      routeSeq: 10,
      adminTab: 'jobs',
      auth: { authenticated: true, userId: 'u-admin', isAdmin: true, role: 'admin' },
      updateStatus: null,
      selfUpdateTracker: null,
    },
    currentUserId: () => 'u-admin',
    isAdminUser: () => true,
    isAndroidClient: () => false,
    esc: (v) => String(v ?? ''),
    fmtBytes: (n) => `${n}`,
    fmtTime: (t) => String(t || ''),
    providerLabel: (p) => String(p || ''),
    pipelineStageLabel: (s) => String(s || ''),
    renderMaintJobRows: () => '',
    bindMaintCancelButtons() {},
    bumpCoverVersion() {},
    renderShell: () => {},
    toast() {},
    navigate() {},
    schedulePoll: (_fn, _ms, expectedSeq) => {
      if (expectedSeq !== undefined && expectedSeq !== ctx.routeSeq) return;
      pollScheduled += 1;
    },
    stopPolling: (expectedSeq) => {
      if (expectedSeq !== undefined && expectedSeq !== ctx.routeSeq) return;
      pollStopped += 1;
    },
    setTimeout: (fn) => { fn(); return 1; },
    api: async (url) => {
      if (url === '/admin/api/status') return overviewGate.promise;
      if (url.startsWith('/admin/api/scans')) return jobsGate.promise;
      if (url === '/admin/api/users') return usersGate.promise;
      if (url === '/admin/api/update/status') return ctx.state.selfUpdateTracker ? updateGate.promise : bannerGate.promise;
      if (url.startsWith('/admin/api/agent/auth-requests/')) return agentGate.promise;
      return [];
    },
  });

  vm.runInContext([adminLibSlice, jobsSlice, usersSlice, agentSlice, settingsSlice].join('\n'), ctx);

  // Kick off async renders at routeSeq = 10
  const pBanner = ctx.refreshAdminUpdateBanner();
  const pOverview = ctx.renderAdminOverview(body);
  const pJobs = ctx.renderAdminJobs(body);
  const pUsers = ctx.renderAdminUsers(body);
  const pAgent = ctx.renderAgentAuthPage('req-1');

  // Start self-update tracking on settings at seq=10, then start a poll tick
  ctx.state.adminTab = 'settings';
  ctx.startSelfUpdateTracking('v4.0.0', { selfUpdateState: 'downloading' });
  pollScheduled = 0;
  const pSelfUpd = ctx.pollSelfUpdateProgress();

  // User navigates away -> routeSeq increments to 11
  ctx.routeSeq = 11;
  ctx.state.routeSeq = 11;
  ctx.location.pathname = '/libraries';

  // Now all stale seq=10 responses resolve late
  bannerGate.resolve({ hasUpdate: true, latestVersion: 'v9.9.9' });
  overviewGate.resolve({ libraries: 99 });
  jobsGate.resolve([{ id: 's1', status: 'running', libraryId: 'l1' }]);
  usersGate.resolve([{ id: 'u1', username: 'alice', role: 'user', enabled: true }]);
  agentGate.resolve({ status: 'pending', verificationCode: '1234', clientName: 'Codex' });
  updateGate.resolve({ selfUpdateState: 'idle', currentVersion: 'v4.0.0' });

  await Promise.all([pBanner, pOverview, pJobs, pUsers, pAgent, pSelfUpd]);

  assert.equal(body.innerHTML, 'initial', 'stale admin tab responses must not overwrite DOM');
  assert.equal(bannerSlot.innerHTML, '', 'stale update banner must not paint after navigation');
  assert.equal(pageContent.innerHTML, 'initial-agent', 'stale agent auth response must not overwrite DOM');
  assert.equal(pollScheduled, 0, 'stale jobs/self-update responses must not schedule zombie polls');
  assert.equal(pollStopped, 0, 'stale responses must not stop the new route poller');
  assert.equal(reloadCalls, 0, 'stale self-update completion must not reload unrelated page');
});

test('P1-C4: libraries browse lazily loads & caches state.taxonomies/state.libraries and resize preserves #filter-form without blurring input', async () => {
  const apiCalls = [];
  const chipsSlice = extractSlice('  function posterSkeletonHTML(', '  // --- Setup & Login Views ---');
  const shelfSlice = extractSlice('  function renderHome(', '  // --- Series Detail View (/series/:id) ---');

  const elements = new Map();
  let filterFormCreateCount = 0;
  function makeEl(id = '', tag = 'div') {
    let html = '';
    const attrs = new Map();
    const el = {
      id,
      tagName: tag.toUpperCase(),
      value: '',
      hidden: false,
      disabled: false,
      checked: false,
      textContent: '',
      className: '',
      clientWidth: 1286,
      isConnected: true,
      getAttribute: (k) => (attrs.has(k) ? attrs.get(k) : null),
      setAttribute: (k, v) => attrs.set(k, String(v)),
      querySelectorAll: () => [],
      querySelector: () => null,
      get innerHTML() { return html; },
      set innerHTML(val) {
        html = String(val || '');
        const tagRe = /<([a-z0-9-]+)\b([^>]*?\sid="([^"]+)"[^>]*)>/gi;
        for (const m of html.matchAll(tagRe)) {
          const cid = m[3];
          if (cid === 'filter-form') filterFormCreateCount += 1;
          const child = makeEl(cid, m[1]);
          if (/\bhidden\b/i.test(m[2])) child.hidden = true;
          if (/\bdisabled\b/i.test(m[2])) child.disabled = true;
          const valMatch = m[2].match(/\bvalue="([^"]*)"/i);
          if (valMatch) child.value = valMatch[1];
          elements.set(cid, child);
        }
      },
    };
    if (id) elements.set(id, el);
    return el;
  }
  const pageContent = makeEl('page-content', 'main');
  const winEvents = new Map();
  const win = {
    innerWidth: 1350,
    innerHeight: 900,
    scrollX: 0,
    scrollY: 0,
    scrollTo() {},
    addEventListener: (t, fn) => winEvents.set(t, fn),
    removeEventListener: (t, fn) => { if (winEvents.get(t) === fn) winEvents.delete(t); },
  };
  const ctx = vm.createContext({
    URLSearchParams,
    AbortController,
    setTimeout,
    clearTimeout,
    window: win,
    document: {
      title: '',
      getElementById: (id) => elements.get(id) || null,
    },
    location: { pathname: '/libraries', search: '' },
    history: { state: null, replaceState() {} },
    localStorage: { getItem: () => '0', setItem() {} },
    routeSeq: 1,
    state: {
      auth: { authenticated: true, userId: 'u1', showNsfw: false, authorizedLibrariesCount: 1, hasHiddenLibraries: false },
      libraries: [],
      librariesScopeKey: '',
      taxonomies: { loaded: false, key: '', genres: [], tags: [], publishers: [] },
      coverVer: 100,
      shelfObserver: null,
      shelfAbort: null,
    },
    isAbortError: (e) => Boolean(e && e.name === 'AbortError'),
    teardownShelfObserver() {
      ctx.state.shelfResizeCleanup?.();
      ctx.state.shelfResizeCleanup = null;
    },
    displayPref: (name) => (name === 'shelfInfiniteScroll' ? false : 36),
    mergedWorks: () => false,
    providerLabel: () => 'local',
    seriesCardHTML: (s) => `<a class="poster-card" data-series-id="${s.id}">${s.name}</a>`,
    renderShell: (_nav, html) => { pageContent.innerHTML = html; },
    navigate() {},
    esc: (v) => String(v ?? ''),
    api: async (url) => {
      apiCalls.push(url);
      if (url === '/api/v1/libraries') return [{ id: 'lib1', name: '主库', providerType: 'local' }];
      if (url === '/api/v1/genres') return ['科幻', '冒险'];
      if (url === '/api/v1/tags') return ['经典'];
      if (url === '/api/v1/publishers') return ['讲谈社'];
      if (url.startsWith('/api/v1/series?')) {
        return { content: [{ id: 's1', name: '作品 1' }], totalElements: 50, totalPages: 2 };
      }
      return [];
    },
  });
  vm.runInContext(chipsSlice + '\n' + shelfSlice, ctx);

  // 1. First render with collapsed advanced panel & no URL taxonomy params -> ZERO taxonomy fetches!
  await ctx.renderLibraries('');
  assert.equal(apiCalls.filter((u) => u === '/api/v1/libraries').length, 1);
  assert.equal(apiCalls.filter((u) => /^\/api\/v1\/(genres|tags|publishers)$/.test(u)).length, 0, 'taxonomies must be deferred while advanced panel is collapsed');

  // 2. Expanding #f-adv-toggle fetches taxonomies ONCE and stores in state.taxonomies
  elements.get('f-adv-toggle').onclick();
  await new Promise((r) => setImmediate(r));
  assert.equal(apiCalls.filter((u) => /^\/api\/v1\/(genres|tags|publishers)$/.test(u)).length, 3);
  assert.equal(ctx.state.taxonomies.loaded, true);
  assert.deepEqual(ctx.state.taxonomies.genres, ['科幻', '冒险']);

  // 3. Turning to page 1 reuses BOTH state.libraries AND state.taxonomies (0 redundant requests!)
  ctx.location.search = '?page=1';
  await ctx.renderLibraries('');
  assert.equal(apiCalls.filter((u) => u === '/api/v1/libraries').length, 1, 'libraries must be reused from cache');
  assert.equal(apiCalls.filter((u) => /^\/api\/v1\/(genres|tags|publishers)$/.test(u)).length, 3, 'taxonomies must be reused from state.taxonomies');
  assert.match(elements.get('f-genre').innerHTML, /科幻/);

  // 4. Resize silent refresh updates #shelf-results-region WITHOUT recreating #filter-form or clearing #f-q draft text
  const formBeforeResize = elements.get('filter-form');
  const formCreatesBeforeResize = filterFormCreateCount;
  elements.get('f-q').value = '正在输入的关键词';
  pageContent.clientWidth = 1140;
  elements.get('library-cards').clientWidth = 1140;
  winEvents.get('resize')();
  await new Promise((r) => setTimeout(r, 230));
  assert.equal(filterFormCreateCount, formCreatesBeforeResize, 'resize must not overwrite #filter-form');
  assert.equal(elements.get('filter-form'), formBeforeResize);
  assert.equal(elements.get('f-q').value, '正在输入的关键词', 'unsaved search input must survive resize');

  // 5. Bumping coverVer invalidates cache on next navigation + expand
  ctx.state.coverVer = 101;
  ctx.location.search = '?genre=%E7%A7%91%E5%B9%BB';
  await ctx.renderLibraries('');
  assert.equal(apiCalls.filter((u) => u === '/api/v1/libraries').length, 2, 'coverVer change invalidates libraries cache');
  assert.equal(apiCalls.filter((u) => /^\/api\/v1\/(genres|tags|publishers)$/.test(u)).length, 6, 'coverVer change invalidates taxonomies cache');
});

test('P1-C4: history "load more" incrementally appends new entries while keeping expanded items open', async () => {
  const historySlice = extractSlice('  // --- Reading History Timeline (/history) ---', '  // --- Personal Account Settings Page (/account) ---');

  // Minimal DOM supporting querySelector, querySelectorAll, insertAdjacentHTML, hidden, attributes
  const attrsToMap = (raw) => {
    const map = new Map();
    for (const m of String(raw || '').matchAll(/([a-zA-Z0-9_-]+)(?:="([^"]*)")?/g)) {
      map.set(m[1], m[2] !== undefined ? m[2] : '');
    }
    return map;
  };
  function createHistoryDOM() {
    const byId = new Map();
    const toggles = new Map();
    const childrenLists = new Map();
    const dayLists = new Map();
    let timelineHTML = '';

    const registerSnippet = (html) => {
      for (const m of html.matchAll(/<button\b([^>]*data-hist-toggle="([^"]+)"[^>]*)>([\s\S]*?)<\/button>/g)) {
        const key = m[2];
        const a = attrsToMap(m[1]);
        const btn = {
          textContent: m[3].trim(),
          getAttribute: (k) => (a.has(k) ? a.get(k) : null),
          setAttribute: (k, v) => a.set(k, String(v)),
        };
        toggles.set(key, btn);
      }
      for (const m of html.matchAll(/<div\b([^>]*data-hist-children="([^"]+)"[^>]*)>/g)) {
        const key = m[2];
        const a = attrsToMap(m[1]);
        const list = {
          hasAttribute: (k) => a.has(k),
          setAttribute: (k, v) => a.set(k, String(v)),
          removeAttribute: (k) => a.delete(k),
        };
        childrenLists.set(key, list);
      }
      for (const m of html.matchAll(/<section\b[^>]*data-hist-day="([^"]+)"[^>]*>/g)) {
        const dayKey = m[1];
        if (!dayLists.has(dayKey)) {
          let listHTML = '';
          const dayList = {
            appends: 0,
            insertAdjacentHTML(_pos, chunk) {
              this.appends += 1;
              listHTML += chunk;
              registerSnippet(chunk);
            },
            get html() { return listHTML; },
          };
          dayLists.set(dayKey, {
            list: dayList,
            querySelector: (sel) => (sel === '.history-list' ? dayList : null),
          });
        }
      }
    };

    const timeline = {
      appends: 0,
      insertAdjacentHTML(_pos, chunk) {
        this.appends += 1;
        timelineHTML += chunk;
        registerSnippet(chunk);
      },
      querySelector(sel) {
        const m = sel.match(/^\[data-hist-day="(.+)"\]$/);
        if (m) return dayLists.get(m[1]) || null;
        return null;
      },
      querySelectorAll(sel) {
        if (sel === 'button[data-hist-toggle]' || sel === '[data-hist-toggle]') return Array.from(toggles.values());
        return [];
      },
    };

    let contentInnerWrites = 0;
    const moreBtn = { disabled: false, textContent: '加载更多历史', hidden: false };
    const moreWrap = { removed: false, remove() { this.removed = true; } };
    const heading = { textContent: '' };
    const content = {
      get writes() { return contentInnerWrites; },
      set innerHTML(val) {
        contentInnerWrites += 1;
        timelineHTML = String(val || '');
        toggles.clear();
        childrenLists.clear();
        dayLists.clear();
        registerSnippet(timelineHTML);
      },
      get innerHTML() { return timelineHTML; },
      querySelector(sel) {
        if (sel === '.history-timeline') return timeline;
        const cm = sel.match(/^\[data-hist-children="(.+)"\]$/);
        if (cm) return childrenLists.get(cm[1]) || null;
        const bm = sel.match(/^button\[data-hist-toggle="(.+)"\]$/);
        if (bm) return toggles.get(bm[1]) || null;
        return null;
      },
      querySelectorAll(sel) {
        if (sel === 'button[data-hist-toggle]' || sel === '[data-hist-toggle]') return Array.from(toggles.values());
        return [];
      },
    };
    byId.set('page-content', content);
    byId.set('history-filter-form', {});
    byId.set('history-search-input', { value: '' });
    byId.set('btn-history-refresh', {});
    byId.set('history-merge-bgm', {});
    byId.set('btn-history-more', moreBtn);
    byId.set('history-more-wrap', moreWrap);
    byId.set('history-heading', heading);

    return { byId, content, timeline, toggles, childrenLists, dayLists, moreBtn, moreWrap };
  }

  const dom = createHistoryDOM();
  const ctx = vm.createContext({
    URLSearchParams,
    Date,
    CSS: { escape: (v) => String(v) },
    document: {
      title: '',
      getElementById: (id) => dom.byId.get(id) || null,
      querySelectorAll: () => [],
    },
    window: { scrollX: 0, scrollY: 0, scrollTo() {} },
    location: { pathname: '/history', search: '' },
    localStorage: { getItem: () => '0', setItem() {} },
    routeSeq: 1,
    state: { coverVer: 1, auth: { authenticated: true, userId: 'u1' } },
    currentUserId: () => 'u1',
    coverThumbURL: (t, id) => `/api/v1/${t}/${id}/thumbnail?u=u1&v=1&defer=1`,
    seriesVersionURL: (id) => `/series/${id}?versions=1`,
    librarySourceText: () => '主库 · local',
    ensureLibrariesLoaded: async () => [],
    mergedWorks: () => false,
    renderShell() {},
    navigate() {},
    toast() {},
    esc: (v) => String(v ?? ''),
    api: async (url) => {
      if (url.includes('page=0')) {
        return {
          totalElements: 2,
          totalBooks: 5,
          totalPages: 2,
          content: [{
            dayKey: '2026-12-06',
            groupKey: 'ser-1',
            seriesTitle: '系列一',
            primary: { id: 'b1', seriesId: 'ser-1', name: '第1卷', readProgress: { page: 5, readDate: '2026-12-06T10:00:00Z' } },
            others: [{ id: 'b2', seriesId: 'ser-1', name: '第2卷', readProgress: { page: 3, readDate: '2026-12-06T09:00:00Z' } }],
          }],
        };
      }
      return {
        totalElements: 2,
        totalBooks: 5,
        totalPages: 2,
        content: [
          {
            dayKey: '2026-12-06',
            groupKey: 'ser-2',
            seriesTitle: '系列二',
            primary: { id: 'b3', seriesId: 'ser-2', name: '第1卷', readProgress: { page: 2, readDate: '2026-12-06T08:00:00Z' } },
            others: [],
          },
          {
            dayKey: '2026-12-05',
            groupKey: 'ser-3',
            seriesTitle: '系列三',
            primary: { id: 'b4', seriesId: 'ser-3', name: '第1卷', readProgress: { page: 8, readDate: '2026-12-05T12:00:00Z' } },
            others: [{ id: 'b5', seriesId: 'ser-3', name: '第2卷', readProgress: { page: 1, readDate: '2026-12-05T11:00:00Z' } }],
          },
        ],
      };
    },
  });

  vm.runInContext(historySlice, ctx);
  await ctx.renderHistory();
  assert.equal(dom.content.writes, 1);

  // User expands ser-1 on page 0
  const toggle1 = dom.toggles.get('2026-12-06::ser-1');
  const list1 = dom.childrenLists.get('2026-12-06::ser-1');
  assert.ok(toggle1 && list1);
  toggle1.onclick();
  assert.equal(toggle1.getAttribute('aria-expanded'), 'true');
  assert.equal(list1.hasAttribute('hidden'), false);

  // User clicks "加载更多历史" -> incrementally appends without rewriting #page-content or collapsing toggle1!
  await dom.moreBtn.onclick();
  assert.equal(dom.content.writes, 1, 'load more must incrementally append without wiping #page-content');
  assert.equal(dom.dayLists.get('2026-12-06').list.appends, 1, 'same-day entry appended into existing day list');
  assert.equal(dom.timeline.appends, 1, 'new day section appended into timeline');
  assert.equal(toggle1.getAttribute('aria-expanded'), 'true', 'previously expanded toggle must stay expanded');
  assert.equal(list1.hasAttribute('hidden'), false, 'previously expanded list must stay visible');
  assert.equal(dom.moreWrap.removed, true, 'pagination wrapper removed when no more pages');

  // Newly appended toggle on day 2026-12-05 is also interactive
  const toggle3 = dom.toggles.get('2026-12-05::ser-3');
  const list3 = dom.childrenLists.get('2026-12-05::ser-3');
  assert.ok(toggle3 && list3);
  toggle3.onclick();
  assert.equal(toggle3.getAttribute('aria-expanded'), 'true');
  assert.equal(list3.hasAttribute('hidden'), false);
});

// ---------------------------------------------------------------------------
// Wave 2B Closure Tests (#9, #10, #11, #16, #20, #21, #23)
// ---------------------------------------------------------------------------

function makePrefsSandbox({ storageInit = {}, pathname = '/account', apiHandler } = {}) {
  const storeMap = new Map(Object.entries(storageInit));
  const localStorage = {
    getItem: (k) => (storeMap.has(k) ? String(storeMap.get(k)) : null),
    setItem: (k, v) => storeMap.set(String(k), String(v)),
    removeItem: (k) => storeMap.delete(String(k)),
  };
  const dataset = {};
  const controls = new Map();
  const toasts = [];
  const routeCalls = [];
  const apiCalls = [];

  function parseControlsFromHTML(html) {
    controls.clear();
    for (const m of html.matchAll(/<select\b([^>]*?\sid="([^"]+)"[^>]*)>([\s\S]*?)<\/select>/gi)) {
      const attrs = m[1];
      const id = m[2];
      const body = m[3];
      const prefMatch = attrs.match(/data-display-pref="([^"]+)"/);
      const isCardSize = /data-card-size-select/.test(attrs);
      const selMatch = body.match(/<option\b[^>]*value="([^"]*)"[^>]*selected/i);
      controls.set(id, {
        id,
        type: 'select-one',
        value: selMatch ? selMatch[1] : '',
        disabled: false,
        innerHTML: body,
        isCardSize,
        prefName: prefMatch ? prefMatch[1] : null,
        getAttribute: (k) => (k === 'data-display-pref' ? (prefMatch ? prefMatch[1] : null) : null),
        onchange: null,
      });
    }
    for (const m of html.matchAll(/<input\b([^>]*?\sid="([^"]+)"[^>]*)>/gi)) {
      const attrs = m[1];
      const id = m[2];
      const prefMatch = attrs.match(/data-display-pref="([^"]+)"/);
      controls.set(id, {
        id,
        type: /type="checkbox"/i.test(attrs) ? 'checkbox' : 'text',
        checked: /\bchecked\b/i.test(attrs),
        value: '',
        disabled: false,
        prefName: prefMatch ? prefMatch[1] : null,
        getAttribute: (k) => (k === 'data-display-pref' ? (prefMatch ? prefMatch[1] : null) : null),
        onchange: null,
      });
    }
  }

  const root = {
    querySelectorAll(sel) {
      if (sel === '[data-display-pref]') return Array.from(controls.values()).filter((c) => c.prefName);
      if (sel === '[data-card-size-select]') return Array.from(controls.values()).filter((c) => c.isCardSize);
      return [];
    },
  };

  const doc = {
    documentElement: { dataset },
    querySelectorAll: (sel) => root.querySelectorAll(sel),
    getElementById: (id) => controls.get(id) || null,
  };

  const ctx = vm.createContext({
    Object,
    Array,
    Map,
    Set,
    Number,
    String,
    Boolean,
    Math,
    Promise,
    THEME_MODE_KEY: 'fk115_theme_mode',
    localStorage,
    document: doc,
    location: { pathname },
    esc: (v) => String(v ?? '').replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;').replace(/"/g, '&quot;'),
    toast: (msg, kind = 'ok') => toasts.push({ msg, kind }),
    route: async (opts) => { routeCalls.push(opts); },
    api: async (url, opts = {}) => {
      apiCalls.push({ url, method: (opts.method || 'GET').toUpperCase(), body: opts.body });
      if (apiHandler) return apiHandler(url, opts);
      return {};
    },
  });

  const prefsSlice = extractSlice('  const DISPLAY_PREFS = {', '  async function copyTextSafeGlobal(');
  vm.runInContext(prefsSlice + '\nthis.state = state; this.DISPLAY_PREFS = DISPLAY_PREFS;', ctx);
  ctx.state.auth.authenticated = true;
  ctx.state.auth.userId = 'u-w2b';

  return { ctx, storeMap, dataset, controls, toasts, routeCalls, apiCalls, root, parseControlsFromHTML };
}

test('W2B #9: bookshelf sort dropdown exposes 标题 Z-A (metadata.titleSort,desc) right after 标题 A-Z', async () => {
  const chipsSlice = extractSlice('  function posterSkeletonHTML(', '  // --- Setup & Login Views ---');
  const shelfSlice = extractSlice('  function renderHome(', '  // --- Series Detail View (/series/:id) ---');
  const elements = new Map();
  const navigated = [];
  const apiCalls = [];

  function makeEl(id = '', tag = 'div') {
    let html = '';
    const attrs = new Map();
    const el = {
      id,
      tagName: tag.toUpperCase(),
      value: '',
      hidden: false,
      disabled: false,
      checked: false,
      textContent: '',
      className: '',
      clientWidth: 1200,
      isConnected: true,
      getAttribute: (k) => (attrs.has(k) ? attrs.get(k) : null),
      setAttribute: (k, v) => attrs.set(k, String(v)),
      querySelectorAll: () => [],
      querySelector: () => null,
      get innerHTML() { return html; },
      set innerHTML(val) {
        html = String(val || '');
        const tagRe = /<([a-z0-9-]+)\b([^>]*?\sid="([^"]+)"[^>]*)>/gi;
        for (const m of html.matchAll(tagRe)) {
          const cid = m[3];
          const child = makeEl(cid, m[1]);
          if (/\bhidden\b/i.test(m[2])) child.hidden = true;
          const valMatch = m[2].match(/\bvalue="([^"]*)"/i);
          if (valMatch) child.value = valMatch[1];
          elements.set(cid, child);
        }
        const sortSel = html.match(/<select\b[^>]*id="f-sort"[^>]*>([\s\S]*?)<\/select>/i);
        if (sortSel && elements.has('f-sort')) {
          elements.get('f-sort').innerHTML = sortSel[1];
          const selOpt = sortSel[1].match(/<option\b[^>]*value="([^"]*)"[^>]*selected/i);
          if (selOpt) elements.get('f-sort').value = selOpt[1];
        }
      },
    };
    if (id) elements.set(id, el);
    return el;
  }
  const pageContent = makeEl('page-content', 'main');
  const ctx = vm.createContext({
    URLSearchParams,
    AbortController,
    setTimeout,
    clearTimeout,
    window: { innerWidth: 1280, innerHeight: 800, scrollX: 0, scrollY: 0, scrollTo() {}, addEventListener() {}, removeEventListener() {} },
    document: { title: '', documentElement: { dataset: {} }, getElementById: (id) => elements.get(id) || null },
    location: { pathname: '/libraries', search: '?sort=metadata.titleSort,desc' },
    history: { state: null, replaceState() {} },
    localStorage: { getItem: () => null, setItem() {} },
    routeSeq: 1,
    state: {
      auth: { authenticated: true, userId: 'u1', showNsfw: false, authorizedLibrariesCount: 1, hasHiddenLibraries: false },
      libraries: [],
      librariesScopeKey: '',
      taxonomies: { loaded: false, key: '', genres: [], tags: [], publishers: [] },
      coverVer: 1,
    },
    isAbortError: (e) => Boolean(e && e.name === 'AbortError'),
    teardownShelfObserver() {},
    displayPref: (name) => (name === 'shelfPageSize' ? 36 : false),
    mergedWorks: () => false,
    providerLabel: () => 'local',
    seriesCardHTML: (s) => `<a class="poster-card" data-series-id="${s.id}">${s.name}</a>`,
    renderShell: (_nav, html) => { pageContent.innerHTML = html; },
    navigate: (url) => navigated.push(url),
    esc: (v) => String(v ?? ''),
    api: async (url) => {
      apiCalls.push(url);
      if (url === '/api/v1/libraries') return [{ id: 'lib1', name: '主库', providerType: 'local' }];
      if (url.startsWith('/api/v1/series?')) return { content: [{ id: 's1', name: 'Z作品' }], totalElements: 1, totalPages: 1 };
      return [];
    },
  });
  vm.runInContext(chipsSlice + '\n' + shelfSlice, ctx);
  await ctx.renderLibraries('');

  const sortHTML = elements.get('f-sort').innerHTML;
  const idxAsc = sortHTML.indexOf('value="metadata.titleSort,asc"');
  const idxDesc = sortHTML.indexOf('value="metadata.titleSort,desc"');
  assert.ok(idxAsc >= 0 && idxDesc > idxAsc, '标题 Z-A must follow 标题 A-Z in #f-sort');
  assert.match(sortHTML, /<option value="metadata\.titleSort,desc"\s+selected>标题 Z-A<\/option>/);
  assert.ok(apiCalls.some((u) => u.includes('sort=metadata.titleSort%2Cdesc')), 'API request must pass metadata.titleSort,desc');

  elements.get('f-sort').value = 'metadata.titleSort,desc';
  elements.get('f-sort').onchange();
  assert.ok(navigated.at(-1).includes('sort=metadata.titleSort%2Cdesc'));
});

test('W2B #16: detail cover uses contain with var(--bg-input) and webui.ui.coverFit controls data-cover-fit', async () => {
  // CSS checks: detail cover contain, zero #141821 in cover frames, contain preference selectors
  assert.match(cssSource, /\.detail-cover-frame\s*\{[^}]*background:\s*var\(--bg-input\)/);
  assert.match(cssSource, /\.detail-cover-frame img\s*\{[^}]*object-fit:\s*contain;/);
  assert.doesNotMatch(cssSource, /#141821\b/, 'legacy #141821 cover frame backgrounds must be replaced with var(--bg-input)');
  for (const sel of [
    'html[data-cover-fit="contain"] .poster-thumb img',
    'html[data-cover-fit="contain"] .bgm-candidate img',
    'html[data-cover-fit="contain"] .book-bangumi-candidate img',
    'html[data-cover-fit="contain"] .continue-card img',
    'html[data-cover-fit="contain"] .org-header-cover img',
    'html[data-cover-fit="contain"] .history-cover img',
  ]) {
    assert.ok(cssSource.includes(sel), `app.css must contain selector ${sel}`);
  }

  // JS displayPref & /account integration
  const h = makePrefsSandbox({
    pathname: '/account',
    apiHandler: async (url) => {
      if (url === '/api/v1/client-settings/user/list') {
        return { 'webui.ui.coverFit': { value: 'contain' } };
      }
      return null;
    },
  });

  assert.equal(h.ctx.DISPLAY_PREFS.coverFit.key, 'webui.ui.coverFit');
  assert.equal(h.ctx.displayPref('coverFit'), 'cover');
  assert.equal(h.dataset.coverFit, undefined);

  const html = h.ctx.displayPrefCardHTML();
  h.parseControlsFromHTML(html);
  h.ctx.bindDisplayPrefControls(h.root);
  const coverSelect = h.controls.get('disp-pref-coverFit');
  assert.ok(coverSelect, '#disp-pref-coverFit must render in displayPrefCardHTML');

  // Remote sync applies contain immediately and updates /account select
  await h.ctx.ensureDisplayPrefs();
  assert.equal(h.ctx.displayPref('coverFit'), 'contain');
  assert.equal(h.dataset.coverFit, 'contain');
  assert.equal(coverSelect.value, 'contain');

  // Changing back to cover persists PATCH, removes data-cover-fit, and emits label toast
  coverSelect.value = 'cover';
  await coverSelect.onchange();
  const patch = h.apiCalls.filter((c) => c.method === 'PATCH').at(-1);
  assert.deepEqual(JSON.parse(JSON.stringify(patch.body)), { 'webui.ui.coverFit': { value: 'cover' } });
  assert.equal(h.dataset.coverFit, undefined);
  assert.equal(h.toasts.at(-1).msg, '已保存显示偏好：裁剪铺满');

  // Saving contain sets dataset.coverFit and emits label toast
  coverSelect.value = 'contain';
  await coverSelect.onchange();
  assert.equal(h.dataset.coverFit, 'contain');
  assert.equal(h.toasts.at(-1).msg, '已保存显示偏好：完整显示不裁切');

  // resetDisplayPrefs clears dataset.coverFit
  h.ctx.resetDisplayPrefs();
  assert.equal(h.dataset.coverFit, undefined);
});

test('W2B #20: shelfExpandAdvanced uses per-pref toast and expands only on wide screens (>780px) with strict === true', async () => {
  // 1. Account toggles emit dedicated toast messages (no infinite-scroll toast leak!)
  const hPrefs = makePrefsSandbox({
    pathname: '/libraries',
    apiHandler: async (url) => {
      if (url === '/api/v1/client-settings/user/list') {
        return { 'webui.shelf.expandAdvanced': { value: '1' } };
      }
      return null;
    },
  });
  const html = hPrefs.ctx.displayPrefCardHTML();
  hPrefs.parseControlsFromHTML(html);
  hPrefs.ctx.bindDisplayPrefControls(hPrefs.root);

  const advToggle = hPrefs.controls.get('disp-pref-shelfExpandAdvanced');
  const infToggle = hPrefs.controls.get('disp-pref-shelfInfiniteScroll');
  assert.ok(advToggle && infToggle);

  advToggle.checked = true;
  await advToggle.onchange();
  assert.match(hPrefs.toasts.at(-1).msg, /高级筛选/);
  assert.doesNotMatch(hPrefs.toasts.at(-1).msg, /无限滚动|分页浏览/);

  advToggle.checked = false;
  await advToggle.onchange();
  assert.match(hPrefs.toasts.at(-1).msg, /高级筛选/);
  assert.doesNotMatch(hPrefs.toasts.at(-1).msg, /无限滚动|分页浏览/);

  infToggle.checked = true;
  await infToggle.onchange();
  assert.equal(hPrefs.toasts.at(-1).msg, '已开启无限滚动浏览');

  // Remote sync on /libraries changing shelfExpandAdvanced triggers route({ reuseAuth: true })
  hPrefs.ctx.resetDisplayPrefs();
  await hPrefs.ctx.ensureDisplayPrefs();
  assert.equal(hPrefs.ctx.displayPref('shelfExpandAdvanced'), true);
  assert.equal(hPrefs.routeCalls.length, 1);
  assert.deepEqual(JSON.parse(JSON.stringify(hPrefs.routeCalls[0])), { reuseAuth: true });

  // 2. renderLibraries behavior across wide/narrow/default/non-boolean truthy mock
  const chipsSlice = extractSlice('  function posterSkeletonHTML(', '  // --- Setup & Login Views ---');
  const shelfSlice = extractSlice('  function renderHome(', '  // --- Series Detail View (/series/:id) ---');

  async function runShelfCase({ prefVal, innerWidth }) {
    const elements = new Map();
    const apiCalls = [];
    function makeEl(id = '', tag = 'div') {
      let inner = '';
      const attrs = new Map();
      const el = {
        id,
        tagName: tag.toUpperCase(),
        value: '',
        hidden: false,
        disabled: false,
        textContent: '',
        className: '',
        clientWidth: Math.max(320, innerWidth - 40),
        isConnected: true,
        getAttribute: (k) => (attrs.has(k) ? attrs.get(k) : null),
        setAttribute: (k, v) => attrs.set(k, String(v)),
        querySelectorAll: () => [],
        querySelector: () => null,
        get innerHTML() { return inner; },
        set innerHTML(val) {
          inner = String(val || '');
          for (const m of inner.matchAll(/<([a-z0-9-]+)\b([^>]*?\sid="([^"]+)"[^>]*)>/gi)) {
            const child = makeEl(m[3], m[1]);
            if (/\bhidden\b/i.test(m[2])) child.hidden = true;
            const ariaExp = m[2].match(/aria-expanded="([^"]+)"/i);
            if (ariaExp) child.setAttribute('aria-expanded', ariaExp[1]);
            elements.set(m[3], child);
          }
        },
      };
      if (id) elements.set(id, el);
      return el;
    }
    const pageContent = makeEl('page-content', 'main');
    const ctx = vm.createContext({
      URLSearchParams,
      AbortController,
      setTimeout,
      clearTimeout,
      window: { innerWidth, innerHeight: 800, scrollX: 0, scrollY: 0, scrollTo() {}, addEventListener() {}, removeEventListener() {} },
      document: { title: '', documentElement: { dataset: {} }, getElementById: (id) => elements.get(id) || null },
      location: { pathname: '/libraries', search: '' },
      history: { state: null, replaceState() {} },
      localStorage: { getItem: () => null, setItem() {} },
      routeSeq: 1,
      state: {
        auth: { authenticated: true, userId: 'u1', showNsfw: false, authorizedLibrariesCount: 1, hasHiddenLibraries: false },
        libraries: [],
        librariesScopeKey: '',
        taxonomies: { loaded: false, key: '', genres: [], tags: [], publishers: [] },
        coverVer: 1,
      },
      isAbortError: (e) => Boolean(e && e.name === 'AbortError'),
      teardownShelfObserver() {},
      displayPref: (name) => (name === 'shelfExpandAdvanced' ? prefVal : (name === 'shelfPageSize' ? 36 : false)),
      mergedWorks: () => false,
      providerLabel: () => 'local',
      seriesCardHTML: (s) => `<a class="poster-card" data-series-id="${s.id}">${s.name}</a>`,
      renderShell: (_nav, bodyHTML) => { pageContent.innerHTML = bodyHTML; },
      navigate() {},
      esc: (v) => String(v ?? ''),
      api: async (url) => {
        apiCalls.push(url);
        if (url === '/api/v1/libraries') return [{ id: 'lib1', name: '主库', providerType: 'local' }];
        if (url === '/api/v1/genres') return ['科幻'];
        if (url === '/api/v1/tags') return ['经典'];
        if (url === '/api/v1/publishers') return ['讲谈社'];
        if (url.startsWith('/api/v1/series?')) return { content: [{ id: 's1', name: '作品1' }], totalElements: 1, totalPages: 1 };
        return [];
      },
    });
    vm.runInContext(chipsSlice + '\n' + shelfSlice, ctx);
    await ctx.renderLibraries('');
    await new Promise((r) => setImmediate(r));
    return {
      panelHidden: elements.get('filter-advanced-panel').hidden,
      ariaExpanded: elements.get('f-adv-toggle').getAttribute('aria-expanded'),
      taxCalls: apiCalls.filter((u) => /^\/api\/v1\/(genres|tags|publishers)$/.test(u)).length,
    };
  }

  // Default false on desktop -> collapsed & 0 taxonomy calls
  const defDesktop = await runShelfCase({ prefVal: false, innerWidth: 1280 });
  assert.equal(defDesktop.panelHidden, true);
  assert.equal(defDesktop.ariaExpanded, 'false');
  assert.equal(defDesktop.taxCalls, 0);

  // Enabled true on wide screen (>780px) -> auto-expanded & 3 taxonomy calls
  const onDesktop = await runShelfCase({ prefVal: true, innerWidth: 1280 });
  assert.equal(onDesktop.panelHidden, false);
  assert.equal(onDesktop.ariaExpanded, 'true');
  assert.equal(onDesktop.taxCalls, 3);

  // Enabled true on narrow screen (<=780px) -> collapsed & 0 taxonomy calls
  for (const narrowWidth of [780, 390]) {
    const onNarrow = await runShelfCase({ prefVal: true, innerWidth: narrowWidth });
    assert.equal(onNarrow.panelHidden, true, `width ${narrowWidth} must stay collapsed`);
    assert.equal(onNarrow.ariaExpanded, 'false');
    assert.equal(onNarrow.taxCalls, 0);
  }

  // Non-boolean truthy mock (36) -> strict === true rejects it -> collapsed & 0 taxonomy calls
  const nonBool = await runShelfCase({ prefVal: 36, innerWidth: 1280 });
  assert.equal(nonBool.panelHidden, true);
  assert.equal(nonBool.taxCalls, 0);
});

test('W2B #21: 3-tier card size persists in localStorage, drives measureGridColumns/homePosterFetchSize, and updates shelf inline', async () => {
  // CSS checks: default rule preserved + compact/large overrides + compact mobile button stack
  assert.match(cssSource, /html\[data-card-size="compact"\] \.poster-grid\s*\{\s*grid-template-columns:\s*repeat\(auto-fill,\s*minmax\(132px,\s*1fr\)\);/);
  assert.match(cssSource, /html\[data-card-size="large"\] \.poster-grid\s*\{\s*grid-template-columns:\s*repeat\(auto-fill,\s*minmax\(212px,\s*1fr\)\);/);
  assert.match(cssSource, /html\[data-card-size="compact"\] \.poster-grid\s*\{\s*grid-template-columns:\s*repeat\(auto-fill,\s*minmax\(104px,\s*1fr\)\);/);
  assert.match(cssSource, /html\[data-card-size="large"\] \.poster-grid\s*\{\s*grid-template-columns:\s*repeat\(auto-fill,\s*minmax\(164px,\s*1fr\)\);/);
  assert.match(cssSource, /html\[data-card-size="compact"\] \.book-poster-actions\s*\{[^}]*flex-direction:\s*column;/);

  // 1. Account card size control saves only to localStorage (zero client-settings PATCH)
  const h = makePrefsSandbox({ storageInit: { fk115_card_size: 'invalid-val' } });
  assert.equal(h.ctx.getCardSize(), 'standard');
  const html = h.ctx.displayPrefCardHTML();
  h.parseControlsFromHTML(html);
  h.ctx.bindDisplayPrefControls(h.root);
  const accCardSelect = h.controls.get('disp-pref-cardSize');
  assert.ok(accCardSelect, '#disp-pref-cardSize must render on /account');
  assert.equal(accCardSelect.value, 'standard');

  accCardSelect.value = 'compact';
  accCardSelect.onchange();
  assert.equal(h.storeMap.get('fk115_card_size'), 'compact');
  assert.equal(h.dataset.cardSize, 'compact');
  assert.equal(h.apiCalls.length, 0, 'card size must remain local-only without server PATCH');

  accCardSelect.value = 'large';
  accCardSelect.onchange();
  assert.equal(h.storeMap.get('fk115_card_size'), 'large');
  assert.equal(h.dataset.cardSize, 'large');

  accCardSelect.value = 'standard';
  accCardSelect.onchange();
  assert.equal(h.storeMap.get('fk115_card_size'), 'standard');
  assert.equal(h.dataset.cardSize, undefined, 'standard size must remove data-card-size to use default CSS rule');

  // 2. measureGridColumns & homePosterFetchSize + bookshelf inline #f-card-size switch
  const prefsSlice = extractSlice('  const DISPLAY_PREFS = {', '  async function copyTextSafeGlobal(');
  const chipsSlice = extractSlice('  function posterSkeletonHTML(', '  // --- Setup & Login Views ---');
  const shelfSlice = extractSlice('  function renderHome(', '  // --- Series Detail View (/series/:id) ---');

  const elements = new Map();
  let formCreates = 0;
  function makeEl(id = '', tag = 'div') {
    let inner = '';
    const attrs = new Map();
    const el = {
      id,
      tagName: tag.toUpperCase(),
      value: '',
      hidden: false,
      disabled: false,
      textContent: '',
      className: '',
      clientWidth: 1404,
      isConnected: true,
      getAttribute: (k) => (attrs.has(k) ? attrs.get(k) : null),
      setAttribute: (k, v) => attrs.set(k, String(v)),
      querySelectorAll: () => [],
      querySelector: () => null,
      get innerHTML() { return inner; },
      set innerHTML(val) {
        inner = String(val || '');
        for (const m of inner.matchAll(/<([a-z0-9-]+)\b([^>]*?\sid="([^"]+)"[^>]*)>/gi)) {
          if (m[3] === 'filter-form') formCreates += 1;
          const child = makeEl(m[3], m[1]);
          if (/\bhidden\b/i.test(m[2])) child.hidden = true;
          elements.set(m[3], child);
        }
      },
    };
    if (id) elements.set(id, el);
    return el;
  }
  const pageContent = makeEl('page-content', 'main');
  const storeMap = new Map();
  const dataset = {};
  const requestedSizes = [];
  const win = { innerWidth: 1440, innerHeight: 900, scrollX: 0, scrollY: 0, scrollTo() {}, addEventListener() {}, removeEventListener() {} };
  const ctx = vm.createContext({
    Object,
    Array,
    Map,
    Set,
    Number,
    String,
    Boolean,
    Math,
    Promise,
    URLSearchParams,
    AbortController,
    setTimeout,
    clearTimeout,
    THEME_MODE_KEY: 'fk115_theme_mode',
    window: win,
    document: {
      title: '',
      documentElement: { dataset },
      getElementById: (id) => elements.get(id) || null,
      querySelectorAll: () => [],
    },
    location: { pathname: '/libraries', search: '' },
    history: { state: null, replaceState() {} },
    localStorage: {
      getItem: (k) => (storeMap.has(k) ? storeMap.get(k) : null),
      setItem: (k, v) => storeMap.set(k, String(v)),
      removeItem: (k) => storeMap.delete(k),
    },
    routeSeq: 1,
    mergedWorks: () => false,
    providerLabel: () => 'local',
    seriesCardHTML: (s) => `<a class="poster-card" data-series-id="${s.id}">${s.name}</a>`,
    renderShell: (_nav, bodyHTML) => { pageContent.innerHTML = bodyHTML; },
    navigate() {},
    toast() {},
    esc: (v) => String(v ?? ''),
    api: async (url) => {
      if (url === '/api/v1/libraries') return [{ id: 'lib1', name: '主库', providerType: 'local' }];
      if (url.startsWith('/api/v1/series?')) {
        const u = new URL(url, 'http://test.invalid');
        requestedSizes.push(Number(u.searchParams.get('size')));
        return { content: [{ id: 's1', name: '作品1' }], totalElements: 100, totalPages: 3 };
      }
      return [];
    },
  });
  vm.runInContext(prefsSlice + '\n' + chipsSlice + '\n' + shelfSlice + '\nthis.state = state;', ctx);
  ctx.state.auth.authenticated = true;
  ctx.state.auth.userId = 'u1';

  // Verify homePosterFetchSize formula
  assert.equal(ctx.homePosterFetchSize(0), 0);
  assert.equal(ctx.homePosterFetchSize(1), 12);
  assert.equal(ctx.homePosterFetchSize(12), 22);
  assert.equal(ctx.homePosterFetchSize(18), 28);
  assert.equal(ctx.homePosterFetchSize(36), 46);
  assert.equal(ctx.homePosterFetchSize(60), 60);

  // Verify measureGridColumns for all 3 sizes across desktop (1404px) & mobile (336px = 360px viewport)
  ctx.setCardSize('compact', { silent: true });
  win.innerWidth = 1440;
  assert.equal(ctx.measureGridColumns({ className: 'poster-grid', clientWidth: 1404 }, 'poster'), Math.floor((1404 + 16) / (132 + 16))); // 9
  win.innerWidth = 360;
  assert.equal(ctx.measureGridColumns({ className: 'poster-grid', clientWidth: 336 }, 'poster'), 3); // 3 cols on 360px!

  ctx.setCardSize('standard', { silent: true });
  win.innerWidth = 1440;
  assert.equal(ctx.measureGridColumns({ className: 'poster-grid', clientWidth: 1404 }, 'poster'), 7);
  win.innerWidth = 360;
  assert.equal(ctx.measureGridColumns({ className: 'poster-grid', clientWidth: 336 }, 'poster'), 2);

  ctx.setCardSize('large', { silent: true });
  win.innerWidth = 1440;
  assert.equal(ctx.measureGridColumns({ className: 'poster-grid', clientWidth: 1404 }, 'poster'), 6);
  win.innerWidth = 390;
  assert.equal(ctx.measureGridColumns({ className: 'poster-grid', clientWidth: 366 }, 'poster'), 2);

  // Render shelf at standard (7 cols -> 35/page), switch inline to compact (9 cols -> 36/page) then large (6 cols -> 36, then test 1260px -> 5 cols -> 35/page)
  ctx.setCardSize('standard', { silent: true });
  win.innerWidth = 1440;
  await ctx.renderLibraries('');
  assert.equal(formCreates, 1);
  assert.equal(requestedSizes.at(-1), 35); // round(36/7)*7 = 35

  const shelfSizeSelect = elements.get('f-card-size');
  assert.ok(shelfSizeSelect, '#f-card-size must render in bookshelf filter bar');
  shelfSizeSelect.onchange({ target: { value: 'compact' } });
  await new Promise((r) => setImmediate(r));
  assert.equal(dataset.cardSize, 'compact');
  assert.equal(storeMap.get('fk115_card_size'), 'compact');
  assert.equal(requestedSizes.at(-1), 36); // round(36/9)*9 = 36
  assert.equal(formCreates, 1, 'inline card size switch must partially update grid without recreating #filter-form');

  // Switch a second time to large on 1200px container (5 cols -> round(36/5)*5 = 35)
  elements.get('library-cards').clientWidth = 1200;
  shelfSizeSelect.onchange({ target: { value: 'large' } });
  await new Promise((r) => setImmediate(r));
  assert.equal(dataset.cardSize, 'large');
  assert.equal(requestedSizes.at(-1), 35);
  assert.equal(formCreates, 1, 'second consecutive inline switch must still preserve #filter-form');
});

test('W2B #11 & #23: admin settings handles port locking, hot-swap direct redirect vs proxy notice, and Kobo offline compat + compat host', async () => {
  const settingsSlice = extractSlice('  // --- Admin Cache & Settings Tab ---', '  // --- Admin Security & API Keys Tab ---');

  function makeSettingsHarness({ settingsResp = {}, loc = { protocol: 'http:', hostname: '127.0.0.1', port: '25600', href: 'http://127.0.0.1:25600/admin?tab=settings' }, portPostHandler, fetchHandler } = {}) {
    const byId = new Map();
    const apiCalls = [];
    const toasts = [];
    const timers = [];
    const fetchCalls = [];
    const locationObj = { ...loc };

    function parseFormControls(formHTML) {
      const formElements = {};
      const bySel = new Map();
      for (const m of formHTML.matchAll(/<input\b([^>]*)>/gi)) {
        const attrs = m[1];
        const idMatch = attrs.match(/\bid="([^"]+)"/i);
        const nameMatch = attrs.match(/\bname="([^"]+)"/i);
        const valMatch = attrs.match(/\bvalue="([^"]*)"/i);
        const typeMatch = attrs.match(/\btype="([^"]+)"/i);
        const ctrl = {
          id: idMatch ? idMatch[1] : '',
          name: nameMatch ? nameMatch[1] : '',
          type: typeMatch ? typeMatch[1] : 'text',
          value: valMatch ? valMatch[1] : '',
          checked: /\bchecked\b/i.test(attrs),
          disabled: /\bdisabled\b/i.test(attrs),
        };
        if (ctrl.name) formElements[ctrl.name] = ctrl;
        if (ctrl.id) {
          byId.set(ctrl.id, ctrl);
          bySel.set(`#${ctrl.id}`, ctrl);
        }
      }
      for (const m of formHTML.matchAll(/<button\b([^>]*)>/gi)) {
        const attrs = m[1];
        const idMatch = attrs.match(/\bid="([^"]+)"/i);
        const btn = {
          id: idMatch ? idMatch[1] : '',
          disabled: /\bdisabled\b/i.test(attrs),
          type: /type="submit"/i.test(attrs) ? 'submit' : 'button',
        };
        if (btn.id) {
          byId.set(btn.id, btn);
          bySel.set(`#${btn.id}`, btn);
        }
        if (btn.type === 'submit' && !bySel.has('button[type="submit"]')) {
          bySel.set('button[type="submit"]', btn);
        }
      }
      return { formElements, bySel };
    }

    const body = {
      isConnected: true,
      _html: '',
      _forms: new Map(),
      get innerHTML() { return this._html; },
      set innerHTML(val) {
        this._html = String(val || '');
        this._forms.clear();
        byId.clear();
        for (const m of this._html.matchAll(/<form\b[^>]*\bid="([^"]+)"[^>]*>([\s\S]*?)<\/form>/gi)) {
          const fid = m[1];
          const { formElements, bySel } = parseFormControls(m[2]);
          const form = {
            id: fid,
            isConnected: true,
            elements: formElements,
            querySelector: (s) => bySel.get(s) || null,
            onsubmit: null,
          };
          this._forms.set(`#${fid}`, form);
          byId.set(fid, form);
        }
        for (const m of this._html.matchAll(/<div\b([^>]*?\sid="([^"]+)"[^>]*)>/gi)) {
          const el = { id: m[2], hidden: /\bhidden\b/i.test(m[1]), textContent: '' };
          byId.set(m[2], el);
        }
      },
      querySelector(sel) {
        if (this._forms.has(sel)) return this._forms.get(sel);
        if (sel.startsWith('#')) return byId.get(sel.slice(1)) || null;
        return null;
      },
      querySelectorAll: () => [],
    };

    class FakeFormData {
      constructor(form) {
        this._pairs = Object.entries(form.elements || {})
          .filter(([, el]) => el.type !== 'checkbox' || el.checked)
          .map(([k, el]) => [k, el.type === 'checkbox' ? 'on' : el.value]);
      }
      [Symbol.iterator]() { return this._pairs[Symbol.iterator](); }
      get(k) { const f = this._pairs.find(([n]) => n === k); return f ? f[1] : null; }
    }

    const pollCalls = [];
    const stopPollCalls = [];
    let activePollTimer = null;
    const ctx = vm.createContext({
      Object,
      Array,
      Map,
      Set,
      Number,
      String,
      Boolean,
      Math,
      Promise,
      URLSearchParams,
      FormData: FakeFormData,
      navigator: { userAgent: 'Mozilla/5.0' },
      location: locationObj,
      document: {
        getElementById: (id) => byId.get(id) || null,
      },
      setTimeout: (fn, ms) => {
        const entry = { fn, ms, cleared: false };
        timers.push(entry);
        return entry;
      },
      clearTimeout: (entry) => { if (entry) entry.cleared = true; },
      schedulePoll: (fn, ms, expectedSeq = null) => {
        pollCalls.push({ fn, ms, expectedSeq });
        if (expectedSeq !== null && expectedSeq !== ctx.routeSeq) return;
        if (activePollTimer) activePollTimer.cleared = true;
        const entry = {
          fn: () => {
            if (entry.cleared) return;
            if (expectedSeq !== null && expectedSeq !== ctx.routeSeq) return;
            return fn();
          },
          ms,
          cleared: false,
          expectedSeq,
        };
        activePollTimer = entry;
        timers.push(entry);
      },
      stopPolling: (expectedSeq = null) => {
        stopPollCalls.push(expectedSeq);
        if (expectedSeq !== null && expectedSeq !== ctx.routeSeq) return;
        if (activePollTimer) {
          activePollTimer.cleared = true;
          activePollTimer = null;
        }
      },
      fetch: async (url, opts) => {
        fetchCalls.push({ url, opts });
        return fetchHandler ? fetchHandler(url, opts) : { ok: true };
      },
      routeSeq: 1,
      state: { auth: { userId: 'u-admin', isAdmin: true }, taxonomies: { loaded: true } },
      paintAdminUpdateBanner() {},
      selfUpdateLayoutLabel: (v) => v,
      selfUpdateProgressHTML: () => '',
      isSelfUpdateBusyState: () => false,
      bytesToMiBInput: (v, d) => String(v ? Number(v) / 1048576 : d),
      mibInputToBytes: (v) => String(Math.round(Number(v) * 1048576)),
      fmtMiB: () => '0 MiB',
      fmtBytes: () => '0 B',
      fmtTime: () => '-',
      jumpToSection() {},
      toast: (msg, kind = 'ok') => toasts.push({ msg, kind }),
      esc: (v) => String(v ?? '').replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;').replace(/"/g, '&quot;'),
      api: async (url, opts = {}) => {
        apiCalls.push({ url, method: (opts.method || 'GET').toUpperCase(), body: opts.body });
        if (url === '/admin/api/cache') return { entries: {}, seriesThumbnails: {}, bangumiCovers: {} };
        if (url === '/admin/api/settings' && !opts.method) return { ...settingsResp };
        if (url === '/admin/api/diagnostics?limit=80') return { status: {}, events: [] };
        if (url === '/admin/api/update/status') return { currentVersion: 'v4.1.0' };
        if (url === '/admin/api/archive-passwords') return { groups: [], totalBindings: 0 };
        if (url === '/admin/api/system/port' && opts.method === 'POST') {
          if (portPostHandler) return portPostHandler(opts.body);
          return { port: opts.body.port, previousPort: Number(settingsResp.listenPort || 25600), restarted: false };
        }
        return {};
      },
    });
    vm.runInContext(settingsSlice, ctx);
    return { ctx, body, byId, apiCalls, toasts, timers, pollCalls, stopPollCalls, fetchCalls, locationObj };
  }

  // 1. Managed modes (cli / env / docker / android) lock input & submit with tailored hints
  for (const [managedBy, expectPattern] of [
    ['cli', /--port/],
    ['env', /FK115_PORT/],
    ['docker', /Docker/],
    ['android', /手机端设置/],
  ]) {
    const h = makeSettingsHarness({
      settingsResp: { listenPort: '25600', portManagedBy: managedBy, portEditable: 'false' },
    });
    await h.ctx.renderAdminSettings(h.body);
    assert.equal(h.byId.get('admin-listen-port-input').disabled, true, `${managedBy} input must be disabled`);
    assert.equal(h.byId.get('admin-listen-port-submit').disabled, true, `${managedBy} submit must be disabled`);
    assert.match(h.body.innerHTML, expectPattern);
  }

  // 2. Editable mode: 409 PORT_IN_USE surfaces backend message and does NOT redirect
  const hConflict = makeSettingsHarness({
    settingsResp: { listenPort: '25600', portManagedBy: '', portEditable: 'true' },
    portPostHandler: async () => { throw new Error('端口 25601 已被占用，请更换其他端口。'); },
  });
  await hConflict.ctx.renderAdminSettings(hConflict.body);
  hConflict.byId.get('admin-listen-port-input').value = '25601';
  await hConflict.body.querySelector('#admin-listen-port-form').onsubmit({ preventDefault() {} });
  assert.equal(hConflict.toasts.at(-1).kind, 'error');
  assert.match(hConflict.toasts.at(-1).msg, /已被占用/);
  assert.equal(hConflict.locationObj.href, 'http://127.0.0.1:25600/admin?tab=settings');
  assert.equal(hConflict.byId.get('admin-listen-port-input').disabled, false);

  // 3. Editable direct mode: probes /health (no-cors) and redirects to new port /admin?tab=settings
  const hDirect = makeSettingsHarness({
    settingsResp: { listenPort: '25600', portManagedBy: '', portEditable: 'true' },
    loc: { protocol: 'http:', hostname: '127.0.0.1', port: '25600', href: 'http://127.0.0.1:25600/admin?tab=settings' },
  });
  await hDirect.ctx.renderAdminSettings(hDirect.body);
  hDirect.byId.get('admin-listen-port-input').value = '25688';
  await hDirect.body.querySelector('#admin-listen-port-form').onsubmit({ preventDefault() {} });
  const postCall = hDirect.apiCalls.find((c) => c.url === '/admin/api/system/port');
  assert.deepEqual(JSON.parse(JSON.stringify(postCall.body)), { port: 25688 });
  assert.equal(hDirect.byId.get('admin-listen-port-status').hidden, false);
  assert.match(hDirect.byId.get('admin-listen-port-status').textContent, /25688.*自动跳转/);
  const probeTimer = hDirect.timers.find((t) => t.ms === 600);
  assert.ok(probeTimer, 'expected 600ms delay before health probe');
  assert.equal(hDirect.pollCalls.length, 1, 'port probe must be scheduled via schedulePoll');
  assert.equal(hDirect.pollCalls[0].ms, 600);
  assert.equal(hDirect.pollCalls[0].expectedSeq, 1, 'port probe must bind current routeSeq');
  await probeTimer.fn();
  await new Promise((r) => setImmediate(r));
  assert.equal(hDirect.fetchCalls.length, 1);
  assert.equal(hDirect.fetchCalls[0].url, 'http://127.0.0.1:25688/health');
  assert.equal(hDirect.fetchCalls[0].opts.mode, 'no-cors');
  assert.equal(hDirect.locationObj.href, 'http://127.0.0.1:25688/admin?tab=settings');
  assert.ok(hDirect.stopPollCalls.includes(1), 'redirect must stop polling for bound routeSeq');

  // 3b. Navigating away (routeSeq change / stopPolling) cancels pending & in-flight port probes without hijacking location
  let resolveSlowFetch;
  const hNavAway = makeSettingsHarness({
    settingsResp: { listenPort: '25600', portManagedBy: '', portEditable: 'true' },
    loc: { protocol: 'http:', hostname: '127.0.0.1', port: '25600', href: 'http://127.0.0.1:25600/admin?tab=settings' },
    fetchHandler: () => new Promise((resolve) => { resolveSlowFetch = resolve; }),
  });
  await hNavAway.ctx.renderAdminSettings(hNavAway.body);
  hNavAway.byId.get('admin-listen-port-input').value = '25689';
  await hNavAway.body.querySelector('#admin-listen-port-form').onsubmit({ preventDefault() {} });
  assert.equal(hNavAway.pollCalls.length, 1);
  assert.equal(hNavAway.pollCalls[0].expectedSeq, 1);
  // Start in-flight health fetch, then simulate route navigation before fetch settles.
  const inflightPromise = hNavAway.timers[0].fn();
  hNavAway.ctx.routeSeq = 2;
  hNavAway.ctx.stopPolling();
  resolveSlowFetch({ ok: true });
  await inflightPromise;
  assert.equal(hNavAway.locationObj.href, 'http://127.0.0.1:25600/admin?tab=settings',
    'stale in-flight port probe must NOT redirect after routeSeq changes');
  assert.equal(hNavAway.pollCalls.length, 1, 'stale probe must NOT reschedule');

  // 3c. Fetch retry schedules 400ms via schedulePoll bound to routeSeq and stops cleanly if routeSeq advances
  const hRetry = makeSettingsHarness({
    settingsResp: { listenPort: '25600', portManagedBy: '', portEditable: 'true' },
    loc: { protocol: 'http:', hostname: '127.0.0.1', port: '25600', href: 'http://127.0.0.1:25600/admin?tab=settings' },
    fetchHandler: async () => { throw new Error('ECONNREFUSED'); },
  });
  await hRetry.ctx.renderAdminSettings(hRetry.body);
  hRetry.byId.get('admin-listen-port-input').value = '25690';
  await hRetry.body.querySelector('#admin-listen-port-form').onsubmit({ preventDefault() {} });
  await hRetry.timers[0].fn();
  assert.equal(hRetry.pollCalls.length, 2, 'failed health probe must reschedule via schedulePoll');
  assert.equal(hRetry.pollCalls[1].ms, 400);
  assert.equal(hRetry.pollCalls[1].expectedSeq, 1);
  // Simulate route change cancelling the scheduled 400ms retry.
  hRetry.ctx.stopPolling();
  hRetry.ctx.routeSeq = 2;
  await hRetry.timers[1].fn();
  assert.equal(hRetry.fetchCalls.length, 1, 'cancelled retry timer must NOT fire another fetch');
  assert.equal(hRetry.locationObj.href, 'http://127.0.0.1:25600/admin?tab=settings');

  // 4. Editable reverse-proxy mode (https default port 443 != 25600): shows proxy guidance, no redirect
  const hProxy = makeSettingsHarness({
    settingsResp: { listenPort: '25600', portManagedBy: '', portEditable: 'true' },
    loc: { protocol: 'https:', hostname: 'manga.example.com', port: '', href: 'https://manga.example.com/admin?tab=settings' },
  });
  await hProxy.ctx.renderAdminSettings(hProxy.body);
  hProxy.byId.get('admin-listen-port-input').value = '25688';
  await hProxy.body.querySelector('#admin-listen-port-form').onsubmit({ preventDefault() {} });
  assert.equal(hProxy.locationObj.href, 'https://manga.example.com/admin?tab=settings');
  assert.match(hProxy.byId.get('admin-listen-port-status').textContent, /25688.*反向代理/);
  assert.equal(hProxy.byId.get('admin-listen-port-input').disabled, false);

  // 5. #23 Kobo settings: offline compat defaults checked unless 'false', removes (实验), saves kobo_compat_host
  const hKoboDefault = makeSettingsHarness({
    settingsResp: { kobo_convert_qps: '1', kobo_cache_max_gib: '5', kobo_upload_max_book_mib: '200', kobo_upload_user_quota_gib: '5' },
  });
  await hKoboDefault.ctx.renderAdminSettings(hKoboDefault.body);
  const koboFormDef = hKoboDefault.body.querySelector('#kobo-settings');
  assert.equal(koboFormDef.elements.kobo_offline_compat_enabled.checked, true, 'offline compat must default checked when unset');
  assert.match(hKoboDefault.body.innerHTML, /启用 Kobo 离线兼容模式（默认开启，推荐）/);
  assert.doesNotMatch(hKoboDefault.body.innerHTML, /启用 Kobo 离线兼容（实验）/);
  assert.ok(koboFormDef.elements.kobo_compat_host, 'kobo_compat_host input must exist');

  koboFormDef.elements.kobo_compat_host.value = ' https://kb.malpha.cc ';
  koboFormDef.elements.kobo_offline_compat_enabled.checked = true;
  await koboFormDef.onsubmit({ preventDefault() {}, currentTarget: koboFormDef });
  const koboPut = hKoboDefault.apiCalls.find((c) => c.url === '/admin/api/settings' && c.method === 'PUT');
  assert.equal(koboPut.body.kobo_offline_compat_enabled, true);
  assert.equal(koboPut.body.kobo_compat_host, 'https://kb.malpha.cc');

  const hKoboFalse = makeSettingsHarness({
    settingsResp: { kobo_offline_compat_enabled: 'false', kobo_compat_host: 'https://kb.malpha.cc' },
  });
  await hKoboFalse.ctx.renderAdminSettings(hKoboFalse.body);
  const koboFormFalse = hKoboFalse.body.querySelector('#kobo-settings');
  assert.equal(koboFormFalse.elements.kobo_offline_compat_enabled.checked, false, 'explicit false must remain unchecked');
  assert.equal(koboFormFalse.elements.kobo_compat_host.value, 'https://kb.malpha.cc');
});

test('W2B #10: README.md and UI client lists include Koharia (Android), Mihon (Android), and KMReader (iOS / macOS)', () => {
  const readme = fs.readFileSync(path.join(__dirname, '../README.md'), 'utf8');
  assert.match(readme, /Koharia（Android）/);
  assert.match(readme, /Mihon（Android/);
  assert.match(readme, /KMReader（iOS \/ macOS）/);
  assert.match(appSource, /Koharia（Android）[\s\S]*Mihon（Android）[\s\S]*KMReader（iOS \/ macOS）/);
});
