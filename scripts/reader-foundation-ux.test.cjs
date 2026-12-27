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
      if (sandboxOverrides.moduleMocks && Object.prototype.hasOwnProperty.call(sandboxOverrides.moduleMocks, spec)) {
        const mockVal = sandboxOverrides.moduleMocks[spec];
        return typeof mockVal === 'function' ? mockVal({ loadModule, HOST_DIR }) : mockVal;
      }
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

// ============================================================================
// Review R2 Regression Suite: P0-1(Web), P0-2, P1-3, P1-4, P2-4
// ============================================================================

test('P0-1(Web): dismissing conflict, turning page while conflicted, or preempting probe advances bookServerBaselines & prevents §3.7 CAS deadlock', async () => {
  let serverPage = 5;
  let serverUpdatedAt = '2026-12-27T08:00:00.000Z';
  const patchResults = [];

  const loader = createReaderModuleLoader({
    fetch: async (url, init = {}) => {
      const u = String(url);
      const headers = new Headers(init.headers || {});
      if (u === '/api/v2/users/me') {
        return new Response(JSON.stringify({ id: 'u_cas' }), {
          status: 200,
          headers: { 'content-type': 'application/json', 'X-FK115-User-Id': 'u_cas' },
        });
      }
      if (u === '/admin/api/me') {
        return new Response(JSON.stringify({ user: { id: 'u_cas' }, preferences: { lowBandwidthMode: false, lowBandwidthPolicy: 'off', lowBandwidthEffective: false } }), {
          status: 200,
          headers: { 'content-type': 'application/json' },
        });
      }
      if (u === '/api/v1/client-settings/user/list') {
        return new Response('{}', { status: 200, headers: { 'content-type': 'application/json', 'X-FK115-User-Id': 'u_cas' } });
      }
      if (u === '/api/v1/series/S_CAS') {
        return new Response(JSON.stringify({ id: 'S_CAS', name: 'CAS Series', booksCount: 1 }), {
          status: 200,
          headers: { 'content-type': 'application/json', 'X-FK115-User-Id': 'u_cas' },
        });
      }
      if (u === '/api/v1/books/B_CAS') {
        return new Response(JSON.stringify({
          id: 'B_CAS',
          seriesId: 'S_CAS',
          name: 'Vol 1',
          number: 1,
          media: { pagesCount: 40 },
          readProgress: { page: serverPage, completed: false, lastModified: serverUpdatedAt },
        }), {
          status: 200,
          headers: { 'content-type': 'application/json', 'X-FK115-User-Id': 'u_cas' },
        });
      }
      if (u === '/api/v1/books/B_CAS/pages') {
        return new Response(JSON.stringify(Array.from({ length: 40 }, (_, i) => ({ number: i + 1 }))), {
          status: 200,
          headers: { 'content-type': 'application/json', 'X-FK115-User-Id': 'u_cas' },
        });
      }
      if (u === '/api/v1/books/B_CAS/read-progress' && init.method === 'PATCH') {
        const baseline = headers.get('X-FK115-Progress-Baseline-Updated-At') || '';
        const body = JSON.parse(String(init.body));
        // Enforce strict server §3.7 CAS: reject if client baseline lags behind serverUpdatedAt.
        if (!baseline || Date.parse(baseline) < Date.parse(serverUpdatedAt)) {
          patchResults.push({ page: body.page, baseline, stale: true });
          return new Response(null, {
            status: 204,
            headers: { 'X-FK115-Progress-Stale': '1', Date: serverUpdatedAt },
          });
        }
        serverPage = body.page;
        serverUpdatedAt = new Date(Date.parse(serverUpdatedAt) + 5000).toISOString();
        patchResults.push({ page: body.page, baseline, stale: false, acceptedAt: serverUpdatedAt });
        return new Response(null, {
          status: 204,
          headers: { 'X-FK115-Progress-Updated-At': serverUpdatedAt },
        });
      }
      return new Response('{}', { status: 200, headers: { 'content-type': 'application/json' } });
    },
  });

  const { KomgaHostBridge } = loader.loadHost('KomgaHostBridge.ts');
  const { ProgressConflictController } = loader.loadHost('ReaderProgressConflict.ts');

  await KomgaHostBridge.prepareEntry('S_CAS', 'B_CAS', undefined, false);
  const chId = Array.from(KomgaHostBridge.chaptersById.keys())[0];
  assert.equal(KomgaHostBridge.bookServerBaselines.get('B_CAS'), '2026-12-27T08:00:00.000Z');

  const ctrl = new ProgressConflictController({
    onRemoteBaselineSync: (remoteTs, bid) => KomgaHostBridge.syncProgressClock(remoteTs, bid),
  });

  // 1. Another device advances server to page 18 at T2 -> user clicks Dismiss -> subsequent save passes CAS!
  serverPage = 18;
  serverUpdatedAt = '2026-12-27T09:00:00.000Z';
  const st1 = await ctrl.enterBook({
    bookId: 'B_CAS',
    localPage: 5,
    totalPages: 40,
    localUpdatedAt: KomgaHostBridge.getBookProgressTimestamp('B_CAS'),
    probe: (signal) => KomgaHostBridge.probeRemoteBookProgress('B_CAS', signal),
  });
  assert.equal(st1.phase, 'conflict');
  const dismissed = ctrl.dismiss();
  assert.equal(dismissed.remoteUpdatedAt, '2026-12-27T09:00:00.000Z');
  assert.equal(KomgaHostBridge.bookServerBaselines.get('B_CAS'), '2026-12-27T09:00:00.000Z');

  KomgaHostBridge.recordViewportPage(chId, 5, false); // page 6
  await KomgaHostBridge.flushAllProgressAndWait(500);
  assert.equal(patchResults.length, 1);
  assert.equal(patchResults[0].stale, false);
  assert.equal(patchResults[0].baseline, '2026-12-27T09:00:00.000Z');
  assert.equal(serverPage, 6);

  // 2. Another device advances server to page 22 at T3 -> conflict -> user turns page locally (queued BEFORE sync!)
  serverPage = 22;
  serverUpdatedAt = '2026-12-27T09:30:00.000Z';
  const ctrl2 = new ProgressConflictController({
    onRemoteBaselineSync: (remoteTs, bid) => KomgaHostBridge.syncProgressClock(remoteTs, bid),
  });
  const st2 = await ctrl2.enterBook({
    bookId: 'B_CAS',
    localPage: 6,
    totalPages: 40,
    localUpdatedAt: KomgaHostBridge.getBookProgressTimestamp('B_CAS'),
    probe: (signal) => KomgaHostBridge.probeRemoteBookProgress('B_CAS', signal),
  });
  assert.equal(st2.phase, 'conflict');
  // Mimic real React order: ReaderControls calls recordViewportPage first (350ms debounce),
  // then Banner useEffect calls onLocalPageTurn(7) which syncs clock & pending baseline.
  KomgaHostBridge.recordViewportPage(chId, 6, false); // page 7
  ctrl2.onLocalPageTurn(7);
  await KomgaHostBridge.flushAllProgressAndWait(500);
  assert.equal(patchResults.length, 2);
  assert.equal(patchResults[1].stale, false);
  assert.equal(patchResults[1].baseline, '2026-12-27T09:30:00.000Z');
  assert.equal(serverPage, 7);

  // 3. Probe preempted by local page turn -> late response still advances baseline without showing banner
  serverPage = 25;
  serverUpdatedAt = '2026-12-27T10:00:00.000Z';
  const ctrl3 = new ProgressConflictController({
    onRemoteBaselineSync: (remoteTs, bid) => KomgaHostBridge.syncProgressClock(remoteTs, bid),
  });
  let resolvePreempted;
  const p3 = ctrl3.enterBook({
    bookId: 'B_CAS',
    localPage: 7,
    totalPages: 40,
    localUpdatedAt: KomgaHostBridge.getBookProgressTimestamp('B_CAS'),
    probe: () => new Promise((resolve) => { resolvePreempted = resolve; }),
  });
  ctrl3.onLocalPageTurn(8);
  resolvePreempted({ page: 25, completed: false, updatedAt: serverUpdatedAt });
  const settled3 = await p3;
  assert.equal(settled3.phase, 'dismissed');
  assert.equal(settled3.conflict, null);
  assert.equal(KomgaHostBridge.bookServerBaselines.get('B_CAS'), '2026-12-27T10:00:00.000Z');

  KomgaHostBridge.recordViewportPage(chId, 7, false); // page 8
  await KomgaHostBridge.flushAllProgressAndWait(500);
  assert.equal(patchResults.length, 3);
  assert.equal(patchResults[2].stale, false);
  assert.equal(patchResults[2].baseline, '2026-12-27T10:00:00.000Z');
  assert.equal(serverPage, 8);
});

test('P0-2: localBookSnapshots stays physically isolated from bookServerBaselines across prepareEntry (zero self-pollution) and enforces MRU-256 cap', async () => {
  const remoteTime = '2026-12-27T09:00:00.000Z';
  const localTime = '2026-12-27T08:00:00.000Z';
  const loader = createReaderModuleLoader({
    fetch: async (url) => {
      const u = String(url);
      if (u === '/api/v2/users/me') {
        return new Response(JSON.stringify({ id: 'u_snap' }), {
          status: 200,
          headers: { 'content-type': 'application/json', 'X-FK115-User-Id': 'u_snap' },
        });
      }
      if (u === '/admin/api/me') {
        return new Response(JSON.stringify({ user: { id: 'u_snap' }, preferences: { lowBandwidthMode: false, lowBandwidthPolicy: 'off', lowBandwidthEffective: false } }), {
          status: 200,
          headers: { 'content-type': 'application/json' },
        });
      }
      if (u === '/api/v1/client-settings/user/list') {
        return new Response('{}', { status: 200, headers: { 'content-type': 'application/json', 'X-FK115-User-Id': 'u_snap' } });
      }
      if (u === '/api/v1/series/S_SNAP') {
        return new Response(JSON.stringify({ id: 'S_SNAP', name: 'Snap Series', booksCount: 1 }), {
          status: 200,
          headers: { 'content-type': 'application/json', 'X-FK115-User-Id': 'u_snap' },
        });
      }
      if (u === '/api/v1/books/B_SNAP' || u === '/api/v1/books/B_FRESH') {
        const id = u.endsWith('B_FRESH') ? 'B_FRESH' : 'B_SNAP';
        return new Response(JSON.stringify({
          id,
          seriesId: 'S_SNAP',
          name: 'Vol 1',
          number: 1,
          media: { pagesCount: 40 },
          readProgress: { page: 18, completed: false, lastModified: remoteTime },
        }), {
          status: 200,
          headers: { 'content-type': 'application/json', 'X-FK115-User-Id': 'u_snap' },
        });
      }
      if (u.endsWith('/pages')) {
        return new Response(JSON.stringify(Array.from({ length: 40 }, (_, i) => ({ number: i + 1 }))), {
          status: 200,
          headers: { 'content-type': 'application/json', 'X-FK115-User-Id': 'u_snap' },
        });
      }
      return new Response('{}', { status: 200, headers: { 'content-type': 'application/json' } });
    },
  });

  const { LocalBookSnapshotStore, LOCAL_BOOK_SNAPSHOT_LIMIT, ProgressConflictController } =
    loader.loadHost('ReaderProgressConflict.ts');
  const { KomgaHostBridge } = loader.loadHost('KomgaHostBridge.ts');

  // 1. LocalBookSnapshotStore enforces MRU-256 cap
  assert.equal(LOCAL_BOOK_SNAPSHOT_LIMIT, 256);
  const mem = makeMemoryAdapter();
  const snapStore = new LocalBookSnapshotStore(mem, 'u_cap');
  for (let i = 1; i <= 260; i += 1) {
    snapStore.set(`BK_${i}`, { page: i, updatedAt: '2026-12-27T08:00:00.000Z' });
  }
  const all = snapStore.readAll();
  assert.equal(Object.keys(all).length, 256);
  assert.equal(snapStore.get('BK_1'), null);
  assert.equal(snapStore.get('BK_4'), null);
  assert.equal(snapStore.get('BK_5').page, 5);
  assert.equal(snapStore.get('BK_260').page, 260);

  // 2. Pre-populate persisted local snapshot for B_SNAP (page 5 @ T1) before opening while server is page 18 @ T2
  const userSnapStore = new LocalBookSnapshotStore(
    {
      get: (k) => loader.win.localStorage.getItem(k),
      set: (k, v) => { loader.win.localStorage.setItem(k, v); return true; },
      remove: (k) => { loader.win.localStorage.removeItem(k); return true; },
    },
    'u_snap',
  );
  userSnapStore.set('B_SNAP', { page: 5, completed: false, updatedAt: localTime });

  await KomgaHostBridge.prepareEntry('S_SNAP', 'B_SNAP', 5, false);
  // Server baseline tracks remote T2, while pre-open local baseline MUST remain T1 (no T2 vs T2 self-pollution!).
  assert.equal(KomgaHostBridge.bookServerBaselines.get('B_SNAP'), remoteTime);
  assert.equal(KomgaHostBridge.getBookProgressTimestamp('B_SNAP'), localTime);

  const ctrl = new ProgressConflictController();
  const st = await ctrl.enterBook({
    bookId: 'B_SNAP',
    localPage: 5,
    totalPages: 40,
    localUpdatedAt: KomgaHostBridge.getBookProgressTimestamp('B_SNAP'),
    probe: (signal) => KomgaHostBridge.probeRemoteBookProgress('B_SNAP', signal),
  });
  assert.equal(st.phase, 'conflict');
  assert.equal(st.conflict.remotePage, 18);

  // 3. Fresh browser opening stale shelf link ?page=5 while server is page 18 @ T2 also avoids T2 self-pollution!
  await KomgaHostBridge.prepareEntry('S_SNAP', 'B_FRESH', 5, false);
  assert.equal(KomgaHostBridge.bookServerBaselines.get('B_FRESH'), remoteTime);
  assert.equal(KomgaHostBridge.getBookProgressTimestamp('B_FRESH'), null);
  const stFresh = await ctrl.enterBook({
    bookId: 'B_FRESH',
    localPage: 5,
    totalPages: 40,
    localUpdatedAt: KomgaHostBridge.getBookProgressTimestamp('B_FRESH'),
    probe: (signal) => KomgaHostBridge.probeRemoteBookProgress('B_FRESH', signal),
  });
  assert.equal(stFresh.phase, 'conflict');
  assert.equal(stFresh.conflict.remotePage, 18);
});

test('P0-2 & P0-1(Web): ReaderProgressConflictBanner waits for isCurrentChapterReady before locking initialPage, avoids hydration abort, and syncs clock on Dismiss/page-turn', async () => {
  // Minimal deterministic React hook runtime to execute the real ReaderProgressConflictBanner.tsx component.
  const hookStates = [];
  const hookEffects = [];
  let hookCursor = 0;

  const ReactMock = {
    createElement: (type, props, ...children) => ({ type, props: props || {}, children }),
    useState: (init) => {
      const idx = hookCursor++;
      if (hookStates.length <= idx) {
        hookStates.push(typeof init === 'function' ? init() : init);
      }
      const setter = (val) => {
        hookStates[idx] = typeof val === 'function' ? val(hookStates[idx]) : val;
      };
      return [hookStates[idx], setter];
    },
    useRef: (init) => {
      const idx = hookCursor++;
      if (hookStates.length <= idx) hookStates.push({ current: init });
      return hookStates[idx];
    },
    useCallback: (fn) => fn,
    useEffect: (fn, deps) => {
      const idx = hookCursor++;
      const prev = hookEffects[idx];
      const changed = !prev || !deps || !prev.deps || deps.length !== prev.deps.length ||
        deps.some((d, i) => !Object.is(d, prev.deps[i]));
      if (changed) {
        hookEffects[idx] = { fn, deps, cleanup: prev?.cleanup, dirty: true };
      }
    },
  };

  let chapterState = {
    currentChapter: { id: 10, pageCount: 40 },
    isCurrentChapterReady: false,
  };
  let pagesState = { currentPageIndex: 0, totalPages: 40 };
  const probeCalls = [];
  const syncCalls = [];
  let pendingProbeResolve = null;
  let lastSignalAborted = false;

  const bridgeMock = {
    isIncognito: () => false,
    getBookIdForChapter: (cid) => (cid === 10 ? 'B_READY_1' : cid === 20 ? 'B_READY_2' : undefined),
    getBookProgressTimestamp: () => '2026-12-27T08:00:00.000Z',
    syncProgressClock: (ts, bid) => syncCalls.push({ ts, bid }),
    setLivePage: () => {},
    probeRemoteBookProgress: (bid, signal) => {
      probeCalls.push(bid);
      lastSignalAborted = false;
      signal?.addEventListener('abort', () => { lastSignalAborted = true; });
      return new Promise((resolve) => { pendingProbeResolve = resolve; });
    },
  };

  const passComp = (name) => name;
  const loader = createReaderModuleLoader({
    moduleMocks: {
      react: { default: ReactMock, ...ReactMock },
      '@mui/material/Box': { default: passComp('Box') },
      '@mui/material/Button': { default: passComp('Button') },
      '@mui/material/Paper': { default: passComp('Paper') },
      '@mui/material/Stack': { default: passComp('Stack') },
      '@mui/material/Typography': { default: passComp('Typography') },
      '@/features/reader/services/ReaderControls.ts': { ReaderControls: { openPage: () => {} } },
      '@/features/reader/stores/ReaderStore.ts': {
        useReaderChaptersStore: (key) => chapterState[key],
        useReaderPagesStore: (key) => pagesState[key],
      },
      '@/host/KomgaHostBridge.ts': { KomgaHostBridge: bridgeMock },
      '@/host/useReaderHostI18n.ts': {
        useReaderHostI18n: () => ({ rt: (k, v) => (v ? k.replace('{page}', String(v.page)) : k) }),
      },
    },
  });

  const { ReaderProgressConflictBanner } = loader.loadHost('ReaderProgressConflictBanner.tsx');

  function renderBanner() {
    hookCursor = 0;
    const tree = ReaderProgressConflictBanner({});
    for (const eff of hookEffects) {
      if (eff && eff.dirty) {
        eff.dirty = false;
        if (typeof eff.cleanup === 'function') eff.cleanup();
        eff.cleanup = eff.fn();
      }
    }
    return tree;
  }

  function findNode(tree, pred) {
    if (!tree || typeof tree !== 'object') return null;
    if (pred(tree)) return tree;
    for (const child of tree.children || []) {
      const hit = findNode(child, pred);
      if (hit) return hit;
    }
    return null;
  }

  // 1. Initial unready render (currentPageIndex still 0 before hydration) -> MUST NOT fire probe!
  assert.equal(renderBanner(), null);
  assert.equal(probeCalls.length, 0);

  // 2. Page hydration finishes (currentPageIndex jumps 0 -> 4, isCurrentChapterReady -> true) -> fires 1 probe, NOT aborted!
  pagesState = { currentPageIndex: 4, totalPages: 40 };
  chapterState = { currentChapter: { id: 10, pageCount: 40 }, isCurrentChapterReady: true };
  assert.equal(renderBanner(), null);
  assert.deepEqual(probeCalls, ['B_READY_1']);
  assert.equal(lastSignalAborted, false);

  // 3. Probe resolves with newer remote page 18 -> banner displays -> click Dismiss -> syncProgressClock called!
  pendingProbeResolve({ page: 18, completed: false, updatedAt: '2026-12-27T09:10:00.000Z' });
  await new Promise((r) => setImmediate(r));
  const tree = renderBanner();
  assert.ok(tree, 'banner must render on conflict');
  const dismissBtn = findNode(tree, (n) => n.props?.['data-progress-conflict-action'] === 'dismiss');
  assert.ok(dismissBtn, 'dismiss button must exist');
  dismissBtn.props.onClick({ stopPropagation() {} });
  assert.equal(renderBanner(), null);
  assert.ok(syncCalls.some((c) => c.bid === 'B_READY_1' && c.ts === '2026-12-27T09:10:00.000Z'));

  // 4. Switch to chapter 20 (unready -> ready) -> probe returns conflict -> local page turn syncs clock & dismisses
  syncCalls.length = 0;
  chapterState = { currentChapter: { id: 20, pageCount: 30 }, isCurrentChapterReady: false };
  pagesState = { currentPageIndex: 4, totalPages: 30 };
  renderBanner();
  assert.deepEqual(probeCalls, ['B_READY_1']); // still waiting for ready

  pagesState = { currentPageIndex: 2, totalPages: 30 };
  chapterState = { currentChapter: { id: 20, pageCount: 30 }, isCurrentChapterReady: true };
  renderBanner();
  assert.deepEqual(probeCalls, ['B_READY_1', 'B_READY_2']);
  pendingProbeResolve({ page: 15, completed: false, updatedAt: '2026-12-27T09:40:00.000Z' });
  await new Promise((r) => setImmediate(r));
  assert.ok(renderBanner(), 'conflict banner must render for chapter 20');

  // Real user page turn (page 3 -> page 4) dismisses AND advances server clock baseline!
  pagesState = { currentPageIndex: 3, totalPages: 30 };
  renderBanner();
  assert.equal(renderBanner(), null);
  assert.ok(syncCalls.some((c) => c.bid === 'B_READY_2' && c.ts === '2026-12-27T09:40:00.000Z'));
});

test('P1-3: preload sliding window integrates with ImageSingleflight (overlap reuse, selective abort, terminal failure) and continuous-mode viewport-only Pin keeps cropCache LRU bounded', async () => {
  const revokedBlobs = [];
  let blobSeq = 0;
  class MockURL extends URL {
    static createObjectURL() { return `blob:crop-${++blobSeq}`; }
    static revokeObjectURL(u) { revokedBlobs.push(u); }
  }

  // Track underlying image loads through real ImageSingleflight
  const underlyingCalls = new Map();
  const underlyingDeferred = new Map();
  let singleflight;

  const requestManagerMock = {
    requestImage: (url, opts = {}) =>
      singleflight.request(url, opts, async () => {
        underlyingCalls.set(url, (underlyingCalls.get(url) ?? 0) + 1);
        let resolveReq;
        let rejectReq;
        const response = new Promise((res, rej) => { resolveReq = res; rejectReq = rej; });
        const rec = {
          resolve: resolveReq,
          reject: rejectReq,
          aborted: false,
          cleaned: false,
        };
        underlyingDeferred.set(url, rec);
        return {
          response,
          fromCache: false,
          abortRequest: (reason) => {
            rec.aborted = true;
            rejectReq(reason ?? new DOMException('Aborted', 'AbortError'));
          },
          cleanup: () => { rec.cleaned = true; },
        };
      }),
  };

  class MockImage {
    constructor() {
      this.naturalWidth = 800;
      this.naturalHeight = 1200;
      this.complete = false;
      this.onload = null;
      this.onerror = null;
      this._src = '';
    }
    set src(v) {
      this._src = v;
      if (v) {
        this.complete = true;
        queueMicrotask(() => this.onload && this.onload());
      }
    }
    get src() { return this._src; }
  }

  const loader = createReaderModuleLoader({
    globals: { URL: MockURL, Image: MockImage },
    moduleMocks: {
      react: { useEffect: () => {}, useRef: (v) => ({ current: v }), useState: (v) => [v, () => {}], useSyncExternalStore: (_, get) => get() },
      '@mantine/hooks': { usePrevious: (v) => v },
      '@/lib/requests/RequestManager.ts': { requestManager: requestManagerMock },
      '@/lib/ControlledPromise.ts': {
        ControlledPromise: class ControlledPromise {
          constructor() {
            this.promise = new Promise((resolve, reject) => {
              this.resolve = resolve;
              this.reject = reject;
            });
          }
        },
      },
      '@/lib/DefaultPromiseErrorHandler.ts': { defaultPromiseErrorHandler: () => () => {} },
      '@/host/KomgaHostBridge.ts': {
        KomgaHostBridge: { subscribeLowBandwidthInvalidation: () => () => {} },
      },
    },
  });

  const { ImageSingleflight } = loader.loadHost('ImageSingleflight.ts');
  const {
    ReaderPreloadWindowController,
    createPreloadSlotLoader,
    attachViewportPinObserver,
    readerPreloadWindow,
  } = loader.loadHost('ReaderPreloadWindow.ts');

  singleflight = new ImageSingleflight();
  const ctl = new ReaderPreloadWindowController({ maxCacheEntries: 8 });
  const slotLoader = createPreloadSlotLoader((url, opts) => requestManagerMock.requestImage(url, opts));

  // 1. Window [p0..p3] starts singleflight loads; visible consumer on p1 reuses exact same underlying stream
  const p0 = 'http://127.0.0.1:25600/api/v1/books/B1/pages/1?u=u1';
  const p1 = 'http://127.0.0.1:25600/api/v1/books/B1/pages/2?u=u1';
  const p2 = 'http://127.0.0.1:25600/api/v1/books/B1/pages/3?u=u1';
  const p3 = 'http://127.0.0.1:25600/api/v1/books/B1/pages/4?u=u1';
  const p4 = 'http://127.0.0.1:25600/api/v1/books/B1/pages/5?u=u1';

  ctl.updateWindow([p0, p1, p2, p3], slotLoader);
  await new Promise((r) => setImmediate(r));
  const visibleP1 = await requestManagerMock.requestImage(p1, { priority: 100, shouldDecode: true });
  assert.equal(underlyingCalls.get(p1), 1, 'visible page and preload window must share 1 singleflight stream');

  // Slide to [p1..p4]: p0 (background-only) aborts underlying request; overlap [p1..p3] NOT re-fetched
  const r2 = ctl.updateWindow([p1, p2, p3, p4], slotLoader);
  await new Promise((r) => setImmediate(r));
  assert.deepEqual(plain(r2.abortedKeys), [p0]);
  assert.equal(underlyingDeferred.get(p0).aborted, true);
  assert.equal(underlyingCalls.get(p1), 1);
  assert.equal(underlyingCalls.get(p2), 1);
  assert.equal(underlyingCalls.get(p3), 1);
  assert.equal(underlyingCalls.get(p4), 1);

  // Slide to [p2..p4]: p1 leaves preload window, YET visible consumer keeps p1 underlying stream alive (§6.3)!
  ctl.updateWindow([p2, p3, p4], slotLoader);
  await new Promise((r) => setImmediate(r));
  assert.equal(underlyingDeferred.get(p1).aborted, false);
  underlyingDeferred.get(p1).resolve(p1);
  assert.equal(await visibleP1.response, p1);
  visibleP1.cleanup();

  // Fail p3 -> enters narrow enum 'failed' with zero implicit retries while in window
  underlyingDeferred.get(p3).reject(new Error('502'));
  await new Promise((r) => setImmediate(r));
  assert.equal(ctl.getPageState(p3).status, 'failed');
  const rSkip = ctl.updateWindow([p2, p3, p4], slotLoader);
  assert.deepEqual(plain(rSkip.skippedFailedKeys), [p3]);
  assert.equal(underlyingCalls.get(p3), 1);

  // 2. Continuous/Webtoon mode: 10 mounted pages with persistent <img> observers; ONLY viewport pages pinned -> cropCache LRU evicts cleanly!
  readerPreloadWindow.clear();
  const observerRecords = new Map();
  class FakeIntersectionObserver {
    constructor(cb) { this.cb = cb; this.el = null; this.disconnected = false; }
    observe(el) { this.el = el; observerRecords.set(el, this); }
    disconnect() { this.disconnected = true; if (this.el) observerRecords.delete(this.el); }
    emit(isIntersecting) { if (!this.disconnected) this.cb([{ isIntersecting }]); }
  }

  // Make requestManager immediately resolve images for auto-crop host
  const cropSingleflight = new ImageSingleflight();
  singleflight = cropSingleflight;
  const origReq = requestManagerMock.requestImage;
  requestManagerMock.requestImage = async (url, opts) => {
    const req = await origReq(url, opts);
    queueMicrotask(() => underlyingDeferred.get(url)?.resolve(url));
    return req;
  };

  const cropEffects = [];
  const cropLoader = createReaderModuleLoader({
    globals: { URL: MockURL, Image: MockImage },
    moduleMocks: {
      react: {
        useEffect: (fn) => { cropEffects.push(fn); },
        useRef: (v) => ({ current: v }),
        useState: (init) => [typeof init === 'function' ? init() : init, () => {}],
        useSyncExternalStore: (_, get) => get(),
      },
      '@mantine/hooks': { usePrevious: (v) => v },
      '@/lib/requests/RequestManager.ts': { requestManager: requestManagerMock },
      '@/lib/ControlledPromise.ts': {
        ControlledPromise: class ControlledPromise {
          constructor() {
            this.promise = new Promise((resolve, reject) => { this.resolve = resolve; this.reject = reject; });
          }
        },
      },
      '@/lib/DefaultPromiseErrorHandler.ts': { defaultPromiseErrorHandler: () => () => {} },
      '@/host/KomgaHostBridge.ts': {
        KomgaHostBridge: { subscribeLowBandwidthInvalidation: () => () => {} },
      },
      '@/host/ReaderPreloadWindow.ts': {
        isReaderPagePinned: (k) => readerPreloadWindow.isPinned(k),
      },
    },
  });
  const liveCropHost = cropLoader.loadHost('patches/ReaderAutoCropPatch.ts').createReaderAutoCropHost({
    maxCacheSize: 3,
    getDetectionDimensions: () => ({ width: 100, height: 150 }),
    createDownscaledImageData: () => ({ width: 100, height: 150 }),
    detectCropBounds: () => ({ left: 5, top: 5, width: 90, height: 140 }),
    scaleBoundsToOriginal: () => ({ left: 40, top: 40, width: 720, height: 1120 }),
    generateCroppedBlob: async () => new Blob([new Uint8Array([1, 2, 3])]),
  });

  // Mount 8 continuous webtoon pages with persistent <img> observers (all display === true)
  const webtoonPages = Array.from({ length: 8 }, (_, idx) => {
    const src = `http://127.0.0.1:25600/api/v1/books/B_WT/pages/${idx + 1}?u=u1`;
    const imgEl = { id: `wt-img-${idx + 1}` };
    const unbind = attachViewportPinObserver(imgEl, [src], readerPreloadWindow, FakeIntersectionObserver);
    return { src, imgEl, unbind };
  });

  // Scroll through pages 0..7 keeping only 1 page in viewport at a time with cropCache maxCacheSize = 3
  revokedBlobs.length = 0;
  for (let i = 0; i < webtoonPages.length; i += 1) {
    if (i > 0) observerRecords.get(webtoonPages[i - 1].imgEl).emit(false);
    observerRecords.get(webtoonPages[i].imgEl).emit(true);
    assert.equal(readerPreloadWindow.isPinned(webtoonPages[i].src), true);
    if (i > 0) assert.equal(readerPreloadWindow.isPinned(webtoonPages[i - 1].src), false);
    cropEffects.length = 0;
    liveCropHost.useReaderAutoCropState(webtoonPages[i].src, true);
    for (const fn of cropEffects) fn();
    await new Promise((r) => setTimeout(r, 15));
  }
  // With maxCacheSize = 3 across 8 scrolled pages, at least 5 off-screen blob: URLs MUST be evicted & revoked!
  assert.ok(revokedBlobs.length >= 5, `expected >= 5 off-screen crop blobs evicted, got ${revokedBlobs.length}`);
  // Currently visible page (index 7) MUST still be pinned; unbinding disconnects & symmetrically unpins to 0!
  assert.equal(readerPreloadWindow.isPinned(webtoonPages[7].src), true);
  for (const p of webtoonPages) p.unbind();
  assert.equal(readerPreloadWindow.isPinned(webtoonPages[7].src), false);
  assert.equal(readerPreloadWindow.getPinCount(webtoonPages[7].src), 0);
});

test('P1-4 & P2-4: empty globalMeta prunes against WEBUI_SYSTEM_DEFAULT_META, issues remote DELETE on empty/MRU-evicted series, and preserves local MRU order across sync', async () => {
  const deletedPayloads = [];
  const serverRemote = {};
  const loader = createReaderModuleLoader({
    window: { innerWidth: 1280 },
    fetch: async (url, init = {}) => {
      const u = String(url);
      if (u === '/api/v2/users/me') {
        return new Response(JSON.stringify({ id: 'u_mru' }), {
          status: 200,
          headers: { 'content-type': 'application/json', 'X-FK115-User-Id': 'u_mru' },
        });
      }
      if (u === '/api/v1/client-settings/user/list') {
        const payload = Object.fromEntries(
          Object.entries(serverRemote).map(([k, v]) => [k, { value: JSON.stringify(v) }]),
        );
        return new Response(JSON.stringify(payload), {
          status: 200,
          headers: { 'content-type': 'application/json', 'X-FK115-User-Id': 'u_mru' },
        });
      }
      if (u === '/api/v1/client-settings/user' && init.method === 'PATCH') {
        const body = JSON.parse(String(init.body));
        for (const [k, spec] of Object.entries(body)) {
          const cur = { ...(serverRemote[k] || {}) };
          for (const [field, val] of Object.entries(spec.changes || {})) {
            if (val === null) delete cur[field];
            else cur[field] = val;
          }
          serverRemote[k] = cur;
        }
        return new Response(null, { status: 204 });
      }
      if (u === '/api/v1/client-settings/user' && init.method === 'DELETE') {
        const keys = JSON.parse(String(init.body));
        deletedPayloads.push(keys);
        for (const k of keys) delete serverRemote[k];
        return new Response(null, { status: 204 });
      }
      return new Response('{}', { status: 200, headers: { 'content-type': 'application/json' } });
    },
  });

  const {
    WEBUI_SYSTEM_DEFAULT_META,
    buildWebUISystemDefaultMeta,
    SERIES_OVERRIDE_MRU_PREFIX,
  } = loader.loadHost('ReaderSeriesOverrideStore.ts');
  const { KomgaHostBridge } = loader.loadHost('KomgaHostBridge.ts');

  // Verify desktop vs mobile system defaults align with HOST_DEFAULT_READER_SETTINGS_OVERRIDES
  assert.equal(WEBUI_SYSTEM_DEFAULT_META.webUI_readingDirection, '1');
  assert.equal(WEBUI_SYSTEM_DEFAULT_META.webUI_readingMode, '1'); // desktop innerWidth=1280 -> DOUBLE_PAGE
  assert.equal(WEBUI_SYSTEM_DEFAULT_META.webUI_pageScaleMode, '2'); // SCREEN
  assert.equal(buildWebUISystemDefaultMeta(390).webUI_readingMode, '0'); // mobile -> SINGLE_PAGE
  assert.equal(buildWebUISystemDefaultMeta(390).webUI_shouldCropBorders, 'true');

  // 1. P1-4: With globalMeta === {}, reverting per-series overrides back to system defaults deletes local key AND sends remote DELETE!
  const mangaId = KomgaHostBridge.getOrCreateMangaId('SER_SYS');
  const storageKey = 'fk115_reader_series_meta_v2:u:u_mru:SER_SYS';
  await KomgaHostBridge.executeOperation('UPDATE_MANGA_METADATA', {
    hasUpdates: true,
    updateInput: {
      metas: [
        { mangaId, key: 'webUI_readingDirection', value: '0' }, // LTR (non-default)
        { mangaId, key: 'webUI_pageGap', value: '12' },         // non-default
      ],
    },
  });
  assert.deepEqual(JSON.parse(loader.storageMap.get(storageKey)), {
    webUI_readingDirection: '0',
    webUI_pageGap: '12',
  });
  assert.equal(deletedPayloads.length, 0);

  // Revert pageGap -> '5' (system default) -> key pruned, readingDirection kept, no remote DELETE yet
  await KomgaHostBridge.executeOperation('UPDATE_MANGA_METADATA', {
    hasUpdates: true,
    updateInput: { metas: [{ mangaId, key: 'webUI_pageGap', value: '5' }] },
  });
  assert.deepEqual(JSON.parse(loader.storageMap.get(storageKey)), { webUI_readingDirection: '0' });
  assert.equal(deletedPayloads.length, 0);

  // Revert readingDirection -> '1' (system default RTL) -> local key physically deleted + remote DELETE fired!
  await KomgaHostBridge.executeOperation('UPDATE_MANGA_METADATA', {
    hasUpdates: true,
    updateInput: { metas: [{ mangaId, key: 'webUI_readingDirection', value: '1' }] },
  });
  assert.equal(loader.storageMap.has(storageKey), false);
  assert.deepEqual(plain(deletedPayloads), [['webui.reader.series.SER_SYS']]);
  assert.equal(Object.prototype.hasOwnProperty.call(serverRemote, 'webui.reader.series.SER_SYS'), false);

  // 2. P2-4: loadAndFlushClientSettings preserves local MRU order despite shuffled remote keys, and trims >256 with remote DELETE
  deletedPayloads.length = 0;
  const mruKey = `${SERIES_OVERRIDE_MRU_PREFIX}u_mru`;
  loader.storageMap.set('fk115_reader_series_meta_v2:u:u_mru:SER_OLD', '{"webUI_pageGap":"8"}');
  loader.storageMap.set('fk115_reader_series_meta_v2:u:u_mru:SER_MID', '{"webUI_pageGap":"9"}');
  loader.storageMap.set('fk115_reader_series_meta_v2:u:u_mru:SER_NEW', '{"webUI_pageGap":"10"}');
  loader.storageMap.set(mruKey, JSON.stringify(['SER_OLD', 'SER_MID', 'SER_NEW']));

  // Remote enumerates keys in reverse/shuffled order
  serverRemote['webui.reader.series.SER_NEW'] = { webUI_pageGap: '10' };
  serverRemote['webui.reader.series.SER_OLD'] = { webUI_pageGap: '8' };
  serverRemote['webui.reader.series.SER_MID'] = { webUI_pageGap: '9' };

  await KomgaHostBridge.refreshReaderMetadata();
  assert.deepEqual(
    JSON.parse(loader.storageMap.get(mruKey)),
    ['SER_OLD', 'SER_MID', 'SER_NEW'],
    'local MRU order must NOT be shuffled by remote key enumeration order',
  );

  // Add 257 additional remote series -> total 260 > 256 -> trims oldest 4 untracked remote keys & fires batched remote DELETE!
  for (let i = 1; i <= 257; i += 1) {
    serverRemote[`webui.reader.series.REM_${String(i).padStart(3, '0')}`] = { webUI_pageGap: '11' };
  }
  await KomgaHostBridge.refreshReaderMetadata();
  await new Promise((r) => setImmediate(r));
  const finalMru = JSON.parse(loader.storageMap.get(mruKey));
  assert.equal(finalMru.length, 256);
  assert.deepEqual(finalMru.slice(-3), ['SER_OLD', 'SER_MID', 'SER_NEW']);
  assert.equal(deletedPayloads.length, 1);
  assert.deepEqual(plain(deletedPayloads[0]), [
    'webui.reader.series.REM_001',
    'webui.reader.series.REM_002',
    'webui.reader.series.REM_003',
    'webui.reader.series.REM_004',
  ]);
});

test('KM-8#8 regression: overriding an RTL series to LTR is preserved even when global default is LTR', async () => {
  const serverRemote = {
    'webui.reader.global': { webUI_readingDirection: '0', webUI_readingMode: '0' },
  };
  const deletedPayloads = [];
  const loader = createReaderModuleLoader({
    window: { innerWidth: 1280 },
    fetch: async (url, init = {}) => {
      const u = String(url);
      if (u === '/api/v2/users/me') {
        return new Response(JSON.stringify({ id: 'u_rtl' }), {
          status: 200,
          headers: { 'content-type': 'application/json', 'X-FK115-User-Id': 'u_rtl' },
        });
      }
      if (u === '/api/v1/client-settings/user/list') {
        const payload = Object.fromEntries(
          Object.entries(serverRemote).map(([k, v]) => [k, { value: JSON.stringify(v) }]),
        );
        return new Response(JSON.stringify(payload), {
          status: 200,
          headers: { 'content-type': 'application/json', 'X-FK115-User-Id': 'u_rtl' },
        });
      }
      if (u === '/api/v1/client-settings/user' && init.method === 'PATCH') {
        const body = JSON.parse(String(init.body));
        for (const [k, spec] of Object.entries(body)) {
          const cur = { ...(serverRemote[k] || {}) };
          for (const [field, val] of Object.entries(spec.changes || {})) {
            if (val === null) delete cur[field];
            else cur[field] = val;
          }
          serverRemote[k] = cur;
        }
        return new Response(null, { status: 204 });
      }
      if (u === '/api/v1/client-settings/user' && init.method === 'DELETE') {
        const keys = JSON.parse(String(init.body));
        deletedPayloads.push(keys);
        for (const k of keys) delete serverRemote[k];
        return new Response(null, { status: 204 });
      }
      if (u === '/api/v1/series/SER_RTL') {
        return new Response(
          JSON.stringify({ id: 'SER_RTL', name: 'RTL Manga', metadata: { readingDirection: 'RIGHT_TO_LEFT' } }),
          { status: 200, headers: { 'content-type': 'application/json', 'X-FK115-User-Id': 'u_rtl' } },
        );
      }
      if (u === '/api/v1/books/B_RTL') {
        return new Response(
          JSON.stringify({ id: 'B_RTL', seriesId: 'SER_RTL', name: 'Vol 1', media: { pagesCount: 10 }, readerSourceOrder: 1 }),
          { status: 200, headers: { 'content-type': 'application/json', 'X-FK115-User-Id': 'u_rtl' } },
        );
      }
      if (u === '/api/v1/books/B_RTL/pages') {
        return new Response(JSON.stringify([{ number: 1, mediaType: 'image/png' }]), {
          status: 200,
          headers: { 'content-type': 'application/json', 'X-FK115-User-Id': 'u_rtl' },
        });
      }
      return new Response('{}', { status: 200, headers: { 'content-type': 'application/json' } });
    },
  });

  const { KomgaHostBridge } = loader.loadHost('KomgaHostBridge.ts');
  const entry = await KomgaHostBridge.prepareEntry('SER_RTL', 'B_RTL');
  const storageKey = 'fk115_reader_series_meta_v2:u:u_rtl:SER_RTL';

  // Global is LTR ('0'), but SER_RTL server metadata forces RTL ('1').
  // Explicitly overriding SER_RTL to LTR ('0') MUST be preserved (NOT pruned against global '0')!
  await KomgaHostBridge.executeOperation('UPDATE_MANGA_METADATA', {
    hasUpdates: true,
    updateInput: { metas: [{ mangaId: entry.mangaId, key: 'webUI_readingDirection', value: '0' }] },
  });
  assert.deepEqual(JSON.parse(loader.storageMap.get(storageKey)), { webUI_readingDirection: '0' });
  assert.equal(deletedPayloads.length, 0);

  // Reverting SER_RTL back to RTL ('1', matching its server-metadata effective default) MUST prune & delete!
  await KomgaHostBridge.executeOperation('UPDATE_MANGA_METADATA', {
    hasUpdates: true,
    updateInput: { metas: [{ mangaId: entry.mangaId, key: 'webUI_readingDirection', value: '1' }] },
  });
  assert.equal(loader.storageMap.has(storageKey), false);
  assert.deepEqual(plain(deletedPayloads), [['webui.reader.series.SER_RTL']]);
});
