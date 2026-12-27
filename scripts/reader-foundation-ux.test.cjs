'use strict';

const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

const { ROOT_DIR, loadTypeScriptAPI } = require('./ui-bundle.cjs');

const HOST_DIR = path.join(ROOT_DIR, 'web/reader/host');

/** Clones VM-realm values into host-realm plain objects/arrays for strict deepEqual. */
function plain(value) {
  return JSON.parse(JSON.stringify(value));
}

/**
 * Compiles and executes real TypeScript modules under web/reader/host/ using
 * the TypeScript compiler API with real CommonJS module resolution (no slice
 * extraction or regex matching).
 */
function createReaderModuleLoader(sandboxOverrides = {}) {
  const ts = loadTypeScriptAPI();
  assert.ok(ts, 'TypeScript compiler API must be available');

  const moduleCache = new Map();
  const storageMap = new Map();
  const sessionMap = new Map();

  const makeStorage = (map) => ({
    get length() { return map.size; },
    key: (i) => Array.from(map.keys())[i] ?? null,
    getItem: (k) => (map.has(String(k)) ? map.get(String(k)) : null),
    setItem: (k, v) => { map.set(String(k), String(v)); },
    removeItem: (k) => { map.delete(String(k)); },
  });

  const localStorage = sandboxOverrides.localStorage || makeStorage(storageMap);
  const sessionStorage = sandboxOverrides.sessionStorage || makeStorage(sessionMap);

  const win = {
    location: {
      origin: 'http://127.0.0.1:25600',
      pathname: '/reader/series/S1/book/B1',
      search: '',
      hash: '',
      href: 'http://127.0.0.1:25600/reader/series/S1/book/B1',
      assign() {},
      replace() {},
      reload() {},
    },
    history: {
      length: 1,
      state: null,
      replaceState() {},
      pushState() {},
      go() {},
    },
    navigator: { onLine: true, sendBeacon: () => true },
    localStorage,
    sessionStorage,
    addEventListener() {},
    removeEventListener() {},
    dispatchEvent() { return true; },
    ...(sandboxOverrides.window || {}),
  };

  const doc = {
    hidden: false,
    referrer: '',
    title: '阅读器 · MangaAlpha',
    documentElement: { lang: 'zh-CN', dataset: {} },
    addEventListener() {},
    removeEventListener() {},
    ...(sandboxOverrides.document || {}),
  };

  const sandbox = {
    window: win,
    self: win,
    document: doc,
    localStorage,
    sessionStorage,
    navigator: win.navigator,
    fetch: sandboxOverrides.fetch || (async () => { throw new Error('unexpected fetch'); }),
    Headers,
    Response,
    Request,
    URL,
    URLSearchParams,
    Blob,
    AbortController,
    AbortSignal,
    DOMException,
    Event,
    crypto: globalThis.crypto,
    console,
    setTimeout: (fn, ms, ...args) => {
      const h = setTimeout(fn, ms, ...args);
      if (h && typeof h.unref === 'function') h.unref();
      return h;
    },
    clearTimeout,
    Date,
    Math,
    JSON,
    Map,
    Set,
    WeakMap,
    Promise,
    Error,
    Object,
    Array,
    Number,
    String,
    Boolean,
    RegExp,
    Symbol,
    Uint8Array,
    encodeURIComponent,
    decodeURIComponent,
    ...(sandboxOverrides.globals || {}),
  };
  const ctx = vm.createContext(sandbox);

  function loadModule(absPath) {
    const resolved = path.resolve(absPath);
    if (moduleCache.has(resolved)) return moduleCache.get(resolved).exports;

    const mod = { exports: {} };
    moduleCache.set(resolved, mod);

    const src = fs.readFileSync(resolved, 'utf8');
    const transpiled = ts.transpileModule(src, {
      fileName: path.basename(resolved),
      compilerOptions: {
        module: ts.ModuleKind.CommonJS,
        target: ts.ScriptTarget.ES2020,
        jsx: ts.JsxEmit.React,
        esModuleInterop: true,
      },
    }).outputText;

    const localRequire = (spec) => {
      if (spec === '@apollo/client') {
        return {
          ApolloLink: class ApolloLink {
            constructor(fn) { this.fn = fn; }
          },
        };
      }
      if (spec === 'rxjs') {
        return { from: (p) => p };
      }
      if (spec.startsWith('./') || spec.startsWith('../')) {
        return loadModule(path.resolve(path.dirname(resolved), spec));
      }
      if (spec.startsWith('@/host/')) {
        return loadModule(path.join(HOST_DIR, spec.slice('@/host/'.length)));
      }
      throw new Error(`Unsupported import ${spec} from ${resolved}`);
    };

    const wrapper = vm.runInContext(
      `(function(exports, require, module) {\n${transpiled}\n})`,
      ctx,
      { filename: path.relative(ROOT_DIR, resolved) },
    );
    wrapper(mod.exports, localRequire, mod);
    return mod.exports;
  }

  return {
    loadHost: (rel) => loadModule(path.join(HOST_DIR, rel)),
    storageMap,
    sessionMap,
    sandbox,
    win,
  };
}

function makeMemoryAdapter(initial = {}) {
  const map = new Map(Object.entries(initial));
  return {
    map,
    get: (k) => (map.has(k) ? map.get(k) : null),
    set: (k, v) => { map.set(k, String(v)); return true; },
    remove: (k) => { map.delete(k); return true; },
    keysWithPrefix: (prefix) => Array.from(map.keys()).filter((k) => k.startsWith(prefix)),
  };
}

// ============================================================================
// CH-18: Monotonic sub-second clock & non-blocking progress conflict banner
// ============================================================================

test('CH-18: MonotonicProgressClock stays strictly monotonic within same ms, across wall-clock rollback, and after remote observe()', () => {
  const { loadHost } = createReaderModuleLoader();
  const {
    MonotonicProgressClock,
    compareSubsecondTimestamps,
    parseSubsecondTimestamp,
  } = loadHost('ReaderProgressConflict.ts');

  let wallMs = Date.parse('2026-12-27T08:00:00.500Z');
  const clock = new MonotonicProgressClock(() => wallMs);

  // 1. First tick at wallMs uses exact ms precision (.500Z)
  const t1 = clock.next();
  assert.equal(t1.ms, wallMs);
  assert.equal(t1.subMsNanos, 0);
  assert.equal(t1.iso, '2026-12-27T08:00:00.500Z');

  // 2. Repeated ticks in the exact same millisecond strictly advance sub-ms nanos
  const t2 = clock.next();
  const t3 = clock.next();
  assert.equal(compareSubsecondTimestamps(t2.iso, t1.iso), 1);
  assert.equal(compareSubsecondTimestamps(t3.iso, t2.iso), 1);
  assert.equal(t2.iso, '2026-12-27T08:00:00.500001Z');
  assert.equal(t3.iso, '2026-12-27T08:00:00.500002Z');

  // 3. Wall clock rolls backward by 60 seconds -> tick MUST still strictly increase
  wallMs -= 60_000;
  const t4 = clock.next();
  assert.equal(compareSubsecondTimestamps(t4.iso, t3.iso), 1);
  assert.equal(t4.iso, '2026-12-27T08:00:00.500003Z');

  // 4. Observing a remote RFC3339Nano timestamp advances clock so next local tick exceeds it
  const remoteIso = '2026-12-27T08:05:00.123456789Z';
  clock.observe(remoteIso);
  const parsedRemote = parseSubsecondTimestamp(remoteIso);
  assert.equal(parsedRemote.subMsNanos, 456789);
  const t5 = clock.next();
  assert.equal(compareSubsecondTimestamps(t5.iso, remoteIso), 1);

  // 5. Wall clock moving past remote advances cleanly to wall ms with subMsNanos = 0
  wallMs = Date.parse('2026-12-27T08:10:00.250Z');
  const t6 = clock.next();
  assert.equal(t6.ms, wallMs);
  assert.equal(t6.subMsNanos, 0);
  assert.equal(t6.iso, '2026-12-27T08:10:00.250Z');
  assert.equal(compareSubsecondTimestamps(t6.iso, t5.iso), 1);
});

test('CH-18: ProgressConflictController supports zero-wait local open, single background probe, silent failure without retry, and strict timestamp+page conflict rules', async () => {
  const { loadHost } = createReaderModuleLoader();
  const { ProgressConflictController, compareSubsecondTimestamps } = loadHost('ReaderProgressConflict.ts');

  const states = [];
  const ctrl = new ProgressConflictController({ onChange: (s) => states.push(s) });

  // 1. Zero-wait local open + single probe enforcement
  let probeCalls = 0;
  let resolveProbe;
  const probePromise = ctrl.enterBook({
    bookId: 'B1',
    localPage: 4,
    totalPages: 40,
    localUpdatedAt: '2026-12-27T08:00:00.100Z',
    probe: () => {
      probeCalls += 1;
      return new Promise((resolve) => { resolveProbe = resolve; });
    },
  });

  // Immediately available synchronously BEFORE probe settles
  assert.equal(ctrl.getState().phase, 'probing');
  assert.equal(ctrl.getState().localPage, 4);
  assert.equal(ctrl.getState().conflict, null);
  assert.equal(probeCalls, 1);

  // Calling enterBook again for same book must NOT fire a 2nd probe
  await ctrl.enterBook({
    bookId: 'B1',
    localPage: 4,
    totalPages: 40,
    localUpdatedAt: '2026-12-27T08:00:00.100Z',
    probe: () => {
      probeCalls += 1;
      return Promise.resolve(null);
    },
  });
  assert.equal(probeCalls, 1);

  // Remote is strictly newer (by 1 microsecond) AND different page -> conflict!
  resolveProbe({ page: 18, completed: false, updatedAt: '2026-12-27T08:00:00.100001Z' });
  const afterConflict = await probePromise;
  assert.equal(afterConflict.phase, 'conflict');
  assert.deepEqual(plain(afterConflict.conflict), {
    bookId: 'B1',
    localPage: 4,
    remotePage: 18,
    remoteCompleted: false,
    remoteUpdatedAt: '2026-12-27T08:00:00.100001Z',
  });

  // Clicking Jump syncs local monotonic clock past remoteUpdatedAt and hides banner
  const accepted = ctrl.acceptJump();
  assert.equal(accepted.remotePage, 18);
  assert.equal(ctrl.getState().phase, 'jumped');
  assert.equal(ctrl.getState().conflict, null);
  assert.equal(compareSubsecondTimestamps(ctrl.clock.next(1_000).iso, accepted.remoteUpdatedAt), 1);

  // 2. Equal timestamp with different page -> NO conflict
  const equalState = await ctrl.enterBook({
    bookId: 'B2',
    localPage: 5,
    totalPages: 30,
    localUpdatedAt: '2026-12-27T08:00:00.500Z',
    probe: async () => ({ page: 12, completed: false, updatedAt: '2026-12-27T08:00:00.500Z' }),
  });
  assert.equal(equalState.phase, 'clean');
  assert.equal(equalState.conflict, null);

  // 3. Older remote timestamp with different page -> NO conflict
  const olderState = await ctrl.enterBook({
    bookId: 'B3',
    localPage: 5,
    totalPages: 30,
    localUpdatedAt: '2026-12-27T08:00:00.500Z',
    probe: async () => ({ page: 19, completed: false, updatedAt: '2026-12-27T08:00:00.499999Z' }),
  });
  assert.equal(olderState.phase, 'clean');
  assert.equal(olderState.conflict, null);

  // 4. Strictly newer timestamp but SAME page -> NO conflict
  const samePageState = await ctrl.enterBook({
    bookId: 'B4',
    localPage: 7,
    totalPages: 30,
    localUpdatedAt: '2026-12-27T08:00:00.500Z',
    probe: async () => ({ page: 7, completed: false, updatedAt: '2026-12-27T09:00:00.000Z' }),
  });
  assert.equal(samePageState.phase, 'clean');
  assert.equal(samePageState.conflict, null);

  // 5. Probe failure terminates silently in 'failed' with ZERO retries
  let failCalls = 0;
  const failedState = await ctrl.enterBook({
    bookId: 'B5',
    localPage: 2,
    totalPages: 20,
    localUpdatedAt: '2026-12-27T08:00:00.000Z',
    probe: async () => {
      failCalls += 1;
      throw new Error('network timeout');
    },
  });
  assert.equal(failedState.phase, 'failed');
  assert.equal(failedState.conflict, null);
  assert.equal(failCalls, 1);

  // 6. Dismiss button and local page turn both auto-dismiss cleanly
  await ctrl.enterBook({
    bookId: 'B6',
    localPage: 2,
    totalPages: 20,
    localUpdatedAt: '2026-12-27T08:00:00.000Z',
    probe: async () => ({ page: 15, completed: false, updatedAt: '2026-12-27T08:01:00.000Z' }),
  });
  assert.equal(ctrl.getState().phase, 'conflict');
  ctrl.dismiss();
  assert.equal(ctrl.getState().phase, 'dismissed');
  assert.equal(ctrl.getState().conflict, null);

  await ctrl.enterBook({
    bookId: 'B7',
    localPage: 2,
    totalPages: 20,
    localUpdatedAt: '2026-12-27T08:00:00.000Z',
    probe: async () => ({ page: 15, completed: false, updatedAt: '2026-12-27T08:01:00.000Z' }),
  });
  assert.equal(ctrl.getState().phase, 'conflict');
  ctrl.onLocalPageTurn(3);
  assert.equal(ctrl.getState().phase, 'dismissed');
  assert.equal(ctrl.getState().localPage, 3);
  assert.equal(ctrl.getState().conflict, null);

  // 7. Local page turn while probe is still in-flight aborts probe and ignores late response
  let abortedFlag = false;
  let resolveLate;
  const latePromise = ctrl.enterBook({
    bookId: 'B8',
    localPage: 1,
    totalPages: 20,
    localUpdatedAt: '2026-12-27T08:00:00.000Z',
    probe: (signal) => {
      signal.addEventListener('abort', () => { abortedFlag = true; });
      return new Promise((resolve) => { resolveLate = resolve; });
    },
  });
  ctrl.onLocalPageTurn(2);
  assert.equal(abortedFlag, true);
  resolveLate({ page: 19, completed: false, updatedAt: '2026-12-27T09:00:00.000Z' });
  const settledLate = await latePromise;
  assert.equal(settledLate.phase, 'dismissed');
  assert.equal(settledLate.conflict, null);
});

test('CH-18: ReaderHostI18n provides complete zh-CN and EN translations for conflict banner and bridge probeRemoteBookProgress works end-to-end', async () => {
  const requests = [];
  const loader = createReaderModuleLoader({
    fetch: async (url, init = {}) => {
      requests.push({ url: String(url), method: init.method || 'GET', headers: new Headers(init.headers || {}) });
      if (String(url) === '/api/v2/users/me') {
        return new Response(JSON.stringify({ id: 'reader' }), {
          status: 200,
          headers: { 'content-type': 'application/json', 'X-FK115-User-Id': 'reader' },
        });
      }
      if (String(url) === '/admin/api/me') {
        return new Response(JSON.stringify({ user: { id: 'reader' }, preferences: { lowBandwidthMode: false, lowBandwidthPolicy: 'off', lowBandwidthEffective: false } }), {
          status: 200,
          headers: { 'content-type': 'application/json' },
        });
      }
      if (String(url) === '/api/v1/books/B_CONFLICT') {
        return new Response(JSON.stringify({
          id: 'B_CONFLICT',
          seriesId: 'S1',
          readProgress: { page: 22, completed: false, lastModified: '2026-12-27T09:15:00.123456Z' },
        }), {
          status: 200,
          headers: { 'content-type': 'application/json', 'X-FK115-User-Id': 'reader' },
        });
      }
      if (String(url) === '/api/v1/books/B_CONFLICT/read-progress') {
        return new Response(null, { status: 204 });
      }
      return new Response('{}', { status: 200, headers: { 'content-type': 'application/json' } });
    },
  });

  const { rt } = loader.loadHost('ReaderHostI18n.ts');
  assert.equal(rt('其他设备已读到第 {page} 页', { page: 22 }, 'zh-CN'), '其他设备已读到第 22 页');
  assert.equal(rt('其他设备已读到第 {page} 页', { page: 22 }, 'en'), 'Other device reached page 22');
  assert.equal(rt('跳转', undefined, 'zh-CN'), '跳转');
  assert.equal(rt('跳转', undefined, 'en'), 'Jump');
  assert.equal(rt('忽略', undefined, 'zh-CN'), '忽略');
  assert.equal(rt('忽略', undefined, 'en'), 'Dismiss');

  const { KomgaHostBridge } = loader.loadHost('KomgaHostBridge.ts');
  const snap = await KomgaHostBridge.probeRemoteBookProgress('B_CONFLICT');
  assert.deepEqual(plain(snap), {
    page: 22,
    completed: false,
    updatedAt: '2026-12-27T09:15:00.123456Z',
  });
  KomgaHostBridge.syncProgressClock(snap.updatedAt, 'B_CONFLICT');
  assert.equal(KomgaHostBridge.getBookProgressTimestamp('B_CONFLICT'), '2026-12-27T09:15:00.123456Z');
});

// ============================================================================
// CH-19: Preload sliding window overlap reuse, visible page pinning & failure enum
// ============================================================================

test('CH-19: visible page independent pin/unpin refcounts protect single & double-page visible entries from LRU and memory-pressure eviction', async () => {
  const { loadHost } = createReaderModuleLoader();
  const { ReaderPreloadWindowController } = loadHost('ReaderPreloadWindow.ts');

  const revoked = [];
  const ctl = new ReaderPreloadWindowController({ maxCacheEntries: 3 });
  const instantLoader = async (key) => ({
    url: `blob:${key}`,
    cleanup: () => revoked.push(key),
  });

  // Pin two visible pages (double-page spread: p1 & p2), with p1 pinned twice
  assert.equal(ctl.pinPage('p1'), 1);
  assert.equal(ctl.pinPage('p1'), 2);
  assert.equal(ctl.pinPage('p2'), 1);
  assert.equal(ctl.isPinned('p1'), true);
  assert.equal(ctl.isPinned('p2'), true);

  // Load 5 pages exceeding maxCacheEntries (3)
  ctl.updateWindow(['p1', 'p2', 'p3', 'p4', 'p5'], instantLoader);
  await new Promise((r) => setImmediate(r));

  // Pinned visible pages p1 & p2 MUST NEVER be evicted; unpinned oldest p3/p4 evicted first
  assert.equal(ctl.getPageState('p1').status, 'ready');
  assert.equal(ctl.getPageState('p2').status, 'ready');
  assert.equal(revoked.includes('p1'), false);
  assert.equal(revoked.includes('p2'), false);

  // Memory-pressure trim evicts all unpinned entries while keeping p1 & p2 alive
  const pressureEvicted = ctl.evictUnderMemoryPressure();
  assert.ok(pressureEvicted.includes('p5'));
  assert.equal(ctl.getPageState('p1').status, 'ready');
  assert.equal(ctl.getPageState('p2').status, 'ready');
  assert.equal(revoked.includes('p1'), false);
  assert.equal(revoked.includes('p2'), false);

  // Symmetric unpin: first unpin on p1 drops refcount 2 -> 1 (still protected)
  assert.equal(ctl.unpinPage('p1'), 1);
  ctl.evictUnderMemoryPressure();
  assert.equal(ctl.getPageState('p1').status, 'ready');
  assert.equal(revoked.includes('p1'), false);

  // Clear defers cleanup of pinned entries until final unpin releases refcount to 0
  ctl.clear();
  assert.equal(revoked.includes('p1'), false);
  assert.equal(revoked.includes('p2'), false);
  assert.equal(ctl.unpinPage('p1'), 0);
  assert.equal(ctl.unpinPage('p2'), 0);
  assert.equal(revoked.includes('p1'), true);
  assert.equal(revoked.includes('p2'), true);
});

test('CH-19: sliding window aborts ONLY out-of-window requests, reuses overlap in-flight Promises, and never implicitly retries terminal failed pages', async () => {
  const { loadHost } = createReaderModuleLoader();
  const {
    ReaderPreloadWindowController,
    computePreloadWindowIndices,
  } = loadHost('ReaderPreloadWindow.ts');

  assert.deepEqual(plain(computePreloadWindowIndices(2, 10, { behind: 1, ahead: 3 })), [1, 2, 3, 4, 5]);
  assert.deepEqual(plain(computePreloadWindowIndices(0, 10, { behind: 1, ahead: 2, secondaryIndex: 1 })), [0, 1, 2]);

  const ctl = new ReaderPreloadWindowController({ maxCacheEntries: 12 });
  const calls = new Map();
  const deferred = new Map();

  const controlledLoader = (key, signal) => {
    calls.set(key, (calls.get(key) ?? 0) + 1);
    return new Promise((resolve, reject) => {
      const entry = { resolve, reject, signal, aborted: false };
      signal.addEventListener('abort', () => {
        entry.aborted = true;
        reject(new DOMException('Aborted', 'AbortError'));
      });
      deferred.set(key, entry);
    });
  };

  // Window 1: [p0, p1, p2, p3, p4]
  const r1 = ctl.updateWindow(['p0', 'p1', 'p2', 'p3', 'p4'], controlledLoader);
  assert.deepEqual(plain(r1.startedKeys), ['p0', 'p1', 'p2', 'p3', 'p4']);
  const p2PromiseBefore = ctl.getInFlightPromise('p2');
  const p3PromiseBefore = ctl.getInFlightPromise('p3');
  assert.ok(p2PromiseBefore && p3PromiseBefore);

  // Slide window forward to [p1, p2, p3, p4, p5]:
  // p0 is aborted; overlap [p1..p4] reused with 0 new requests and identical Promises; p5 starts
  const r2 = ctl.updateWindow(['p1', 'p2', 'p3', 'p4', 'p5'], controlledLoader);
  assert.deepEqual(plain(r2.abortedKeys), ['p0']);
  assert.equal(deferred.get('p0').aborted, true);
  assert.deepEqual(plain(r2.reusedKeys), ['p1', 'p2', 'p3', 'p4']);
  assert.deepEqual(plain(r2.startedKeys), ['p5']);
  assert.equal(ctl.getInFlightPromise('p2'), p2PromiseBefore);
  assert.equal(ctl.getInFlightPromise('p3'), p3PromiseBefore);
  assert.equal(calls.get('p1'), 1);
  assert.equal(calls.get('p2'), 1);
  assert.equal(calls.get('p3'), 1);
  assert.equal(calls.get('p4'), 1);
  assert.equal(calls.get('p5'), 1);

  // Fail p3 -> transitions to narrow enum 'failed'
  deferred.get('p3').reject(new Error('502 Bad Gateway'));
  await new Promise((r) => setImmediate(r));
  assert.equal(ctl.getPageState('p3').status, 'failed');

  // Re-evaluating windows while p3 stays inside window MUST NOT implicitly retry p3
  const r3 = ctl.updateWindow(['p2', 'p3', 'p4', 'p5', 'p6'], controlledLoader);
  assert.deepEqual(plain(r3.skippedFailedKeys), ['p3']);
  assert.equal(calls.get('p3'), 1);
  const r4 = ctl.updateWindow(['p2', 'p3', 'p4', 'p5', 'p6'], controlledLoader);
  assert.deepEqual(plain(r4.skippedFailedKeys), ['p3']);
  assert.equal(calls.get('p3'), 1);

  // Explicit user retry reloads p3 -> transitions 'failed' -> 'loading' -> 'ready'
  const retryP = ctl.retryPage('p3', async (key) => ({ url: `blob:${key}:retried` }));
  assert.equal(await retryP, 'blob:p3:retried');
  assert.equal(ctl.getPageState('p3').status, 'ready');

  // Fail p4, slide p4 OUT of window, then slide back IN -> allowed to reload cleanly
  deferred.get('p4').reject(new Error('504 Timeout'));
  await new Promise((r) => setImmediate(r));
  assert.equal(ctl.getPageState('p4').status, 'failed');

  const rOut = ctl.updateWindow(['p5', 'p6'], controlledLoader);
  assert.deepEqual(plain(rOut.clearedFailedKeys), ['p4']);
  assert.equal(ctl.getPageState('p4').status, 'idle');

  const rBack = ctl.updateWindow(['p4', 'p5', 'p6'], controlledLoader);
  assert.deepEqual(plain(rBack.startedKeys), ['p4']);
  assert.equal(calls.get('p4'), 2);
});

// ============================================================================
// KM-8#8: Per-series override physical key deletion + MRU capacity cap
// ============================================================================

test('KM-8#8: SeriesOverrideStore physically deletes keys reverted to global default, removes empty series records, and evicts oldest entries past MRU cap', () => {
  const { loadHost } = createReaderModuleLoader();
  const {
    SERIES_OVERRIDE_MRU_LIMIT,
    SeriesOverrideStore,
    areOverrideValuesEqual,
  } = loadHost('ReaderSeriesOverrideStore.ts');

  assert.equal(SERIES_OVERRIDE_MRU_LIMIT, 256);
  assert.equal(areOverrideValuesEqual('{"a":1,"b":{"c":2,"d":3}}', '{"b":{"d":3,"c":2},"a":1}'), true);

  const storage = makeMemoryAdapter();
  const evictedLog = [];
  const store = new SeriesOverrideStore({
    storage,
    userId: 'u1',
    maxEntries: 4,
    onEvict: (sid) => evictedLog.push(sid),
  });

  const globalMeta = {
    webUI_readingDirection: '"RTL"',
    webUI_pageScaleMode: '"SCREEN"',
    webUI_customFilter: '{"invert":false,"sepia":false}',
  };

  // 1. Write two non-default overrides for S1
  const w1 = store.write('S1', {
    webUI_readingDirection: '"LTR"',
    webUI_customFilter: '{"sepia":true,"invert":false}',
  }, globalMeta);
  assert.equal(w1.stored, true);
  assert.equal(w1.removedSeries, false);
  assert.deepEqual(plain(w1.prunedKeys), []);
  assert.ok(storage.get(store.seriesStorageKey('S1')));

  // 2. Revert customFilter back to global default (even with different JSON key order) -> key deleted
  const w2 = store.write('S1', {
    webUI_readingDirection: '"LTR"',
    webUI_customFilter: '{"sepia":false,"invert":false}',
  }, globalMeta);
  assert.equal(w2.stored, true);
  assert.deepEqual(plain(w2.prunedKeys), ['webUI_customFilter']);
  assert.deepEqual(JSON.parse(storage.get(store.seriesStorageKey('S1'))), {
    webUI_readingDirection: '"LTR"',
  });

  // 3. Revert last remaining override (readingDirection) -> entire series record physically deleted!
  const w3 = store.write('S1', {
    webUI_readingDirection: '"RTL"',
  }, globalMeta);
  assert.equal(w3.stored, false);
  assert.equal(w3.removedSeries, true);
  assert.deepEqual(plain(w3.prunedKeys), ['webUI_readingDirection']);
  assert.equal(storage.get(store.seriesStorageKey('S1')), null);
  assert.deepEqual(plain(store.getMruOrder()), []);

  // 4. MRU eviction with maxEntries = 4: touch S1 via read(), then insert S5 -> evicts S2 (LRU)
  store.write('S1', { webUI_readingDirection: '"LTR"' }, globalMeta);
  store.write('S2', { webUI_readingDirection: '"LTR"' }, globalMeta);
  store.write('S3', { webUI_readingDirection: '"LTR"' }, globalMeta);
  store.write('S4', { webUI_readingDirection: '"LTR"' }, globalMeta);
  assert.deepEqual(plain(store.getMruOrder()), ['S1', 'S2', 'S3', 'S4']);

  // Reading S1 promotes S1 to most-recent, making S2 the least-recently-used
  assert.deepEqual(plain(store.read('S1')), { webUI_readingDirection: '"LTR"' });
  assert.deepEqual(plain(store.getMruOrder()), ['S2', 'S3', 'S4', 'S1']);

  const w5 = store.write('S5', { webUI_readingDirection: '"LTR"' }, globalMeta);
  assert.deepEqual(plain(w5.evictedSeriesIds), ['S2']);
  assert.deepEqual(evictedLog, ['S2']);
  assert.equal(storage.get(store.seriesStorageKey('S2')), null);
  assert.ok(storage.get(store.seriesStorageKey('S1')));
  assert.deepEqual(plain(store.getMruOrder()), ['S3', 'S4', 'S1', 'S5']);

  // 5. Default 256 cap enforces <= 256 series keys in storage
  const bigStorage = makeMemoryAdapter();
  const bigStore = new SeriesOverrideStore({ storage: bigStorage, userId: 'u2' });
  for (let i = 1; i <= 260; i += 1) {
    bigStore.write(`SER_${i}`, { webUI_readingDirection: '"LTR"' }, globalMeta);
  }
  assert.equal(bigStore.getMruOrder().length, 256);
  assert.equal(bigStorage.get(bigStore.seriesStorageKey('SER_1')), null);
  assert.equal(bigStorage.get(bigStore.seriesStorageKey('SER_4')), null);
  assert.ok(bigStorage.get(bigStore.seriesStorageKey('SER_5')));
  assert.ok(bigStorage.get(bigStore.seriesStorageKey('SER_260')));
});

test('KM-8#8: KomgaHostBridge UPDATE_MANGA_METADATA physically deletes series localStorage key and emits null tombstone when webUI_* override reverts to global default', async () => {
  const patches = [];
  const serverRemote = {};
  const loader = createReaderModuleLoader({
    fetch: async (url, init = {}) => {
      if (String(url) === '/api/v2/users/me') {
        return new Response(JSON.stringify({ id: 'u1' }), {
          status: 200,
          headers: { 'content-type': 'application/json', 'X-FK115-User-Id': 'u1' },
        });
      }
      if (String(url) === '/api/v1/client-settings/user/list') {
        const payload = Object.fromEntries(
          Object.entries(serverRemote).map(([k, v]) => [k, { value: JSON.stringify(v) }]),
        );
        return new Response(JSON.stringify(payload), {
          status: 200,
          headers: { 'content-type': 'application/json', 'X-FK115-User-Id': 'u1' },
        });
      }
      if (String(url) === '/api/v1/client-settings/user' && init.method === 'PATCH') {
        const body = JSON.parse(String(init.body));
        patches.push(body);
        for (const [k, spec] of Object.entries(body)) {
          const cur = { ...(serverRemote[k] || {}) };
          for (const [field, val] of Object.entries(spec.changes || {})) {
            if (val === null) delete cur[field];
            else cur[field] = val;
          }
          if (Object.keys(cur).length === 0) delete serverRemote[k];
          else serverRemote[k] = cur;
        }
        return new Response(null, { status: 204 });
      }
      return new Response('{}', { status: 200, headers: { 'content-type': 'application/json' } });
    },
  });

  const { KomgaHostBridge } = loader.loadHost('KomgaHostBridge.ts');
  const mangaId = KomgaHostBridge.getOrCreateMangaId('SER_ABC');
  const seriesStorageKey = 'fk115_reader_series_meta_v2:u:u1:SER_ABC';

  await KomgaHostBridge.executeOperation('UPDATE_GLOBAL_METADATA', {
    hasUpdates: true,
    updateInput: { metas: [{ key: 'webUI_readingDirection', value: '"RTL"' }] },
  });

  await KomgaHostBridge.executeOperation('UPDATE_MANGA_METADATA', {
    hasUpdates: true,
    updateInput: { metas: [{ mangaId, key: 'webUI_readingDirection', value: '"LTR"' }] },
  });
  assert.deepEqual(JSON.parse(loader.storageMap.get(seriesStorageKey)), {
    webUI_readingDirection: '"LTR"',
  });
  assert.deepEqual(serverRemote['webui.reader.series.SER_ABC'], {
    webUI_readingDirection: '"LTR"',
  });

  // Revert series override to match global default '"RTL"' -> physically deleted locally + null tombstone patched
  patches.length = 0;
  await KomgaHostBridge.executeOperation('UPDATE_MANGA_METADATA', {
    hasUpdates: true,
    updateInput: { metas: [{ mangaId, key: 'webUI_readingDirection', value: '"RTL"' }] },
  });
  assert.equal(loader.storageMap.has(seriesStorageKey), false, 'reverted series record must be physically deleted');
  assert.equal(Object.prototype.hasOwnProperty.call(serverRemote, 'webui.reader.series.SER_ABC'), false);
  assert.deepEqual(patches[0], {
    'webui.reader.series.SER_ABC': { changes: { webUI_readingDirection: null } },
  });
});
