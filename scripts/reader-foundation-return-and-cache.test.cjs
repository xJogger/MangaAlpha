'use strict';

const test = require('node:test');
const assert = require('node:assert/strict');

const { plain, createReaderModuleLoader } = require('./lib/reader-ts-harness.cjs');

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

test('S14-F02(P1): per-series pruning honors LTR series, EPUB chapter hint, auto-webtoon/WEBTOON/long-strip tags, and initial viewport width across resize', async () => {
  const makeFixture = (initialWidth, seriesMap, bookMap) => {
    const serverRemote = {};
    const deletedPayloads = [];
    const loader = createReaderModuleLoader({
      window: { innerWidth: initialWidth },
      fetch: async (url, init = {}) => {
        const u = String(url);
        if (u === '/api/v2/users/me') {
          return new Response(JSON.stringify({ id: 'u_f02' }), {
            status: 200,
            headers: { 'content-type': 'application/json', 'X-FK115-User-Id': 'u_f02' },
          });
        }
        if (u === '/api/v1/client-settings/user/list') {
          const payload = Object.fromEntries(
            Object.entries(serverRemote).map(([k, v]) => [k, { value: JSON.stringify(v) }]),
          );
          return new Response(JSON.stringify(payload), {
            status: 200,
            headers: { 'content-type': 'application/json', 'X-FK115-User-Id': 'u_f02' },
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
        for (const [sid, sDto] of Object.entries(seriesMap)) {
          if (u === `/api/v1/series/${sid}`) {
            return new Response(JSON.stringify(sDto), {
              status: 200,
              headers: { 'content-type': 'application/json', 'X-FK115-User-Id': 'u_f02' },
            });
          }
        }
        for (const [bid, bDto] of Object.entries(bookMap)) {
          if (u === `/api/v1/books/${bid}`) {
            return new Response(JSON.stringify(bDto.dto), {
              status: 200,
              headers: {
                'content-type': 'application/json',
                'X-FK115-User-Id': 'u_f02',
                ...(bDto.dirHeader ? { 'X-FK115-Reading-Direction': bDto.dirHeader } : {}),
              },
            });
          }
          if (u === `/api/v1/books/${bid}/pages`) {
            return new Response(JSON.stringify([{ number: 1 }]), {
              status: 200,
              headers: {
                'content-type': 'application/json',
                'X-FK115-User-Id': 'u_f02',
                ...(bDto.dirHeader ? { 'X-FK115-Reading-Direction': bDto.dirHeader } : {}),
              },
            });
          }
        }
        return new Response('{}', { status: 200, headers: { 'content-type': 'application/json' } });
      },
    });
    const { KomgaHostBridge } = loader.loadHost('KomgaHostBridge.ts');
    return { loader, KomgaHostBridge, serverRemote, deletedPayloads };
  };

  // Scenario 1 & 2 & 4 (Desktop initialWidth = 1280): LTR series, EPUB LTR hint, long-strip tag, and viewport resize across 900px
  const desk = makeFixture(
    1280,
    {
      SER_LTR: { id: 'SER_LTR', name: 'LTR Comic', booksCount: 1, metadata: { readingDirection: 'LEFT_TO_RIGHT' } },
      SER_EPUB: { id: 'SER_EPUB', name: 'EPUB Vol', booksCount: 1, metadata: {} },
      SER_TAG: { id: 'SER_TAG', name: 'Tagged Strip', booksCount: 1, metadata: { tags: ['条漫'] } },
      SER_RESIZE: { id: 'SER_RESIZE', name: 'Normal Manga', booksCount: 1, metadata: {} },
    },
    {
      B_LTR: { dto: { id: 'B_LTR', seriesId: 'SER_LTR', name: 'V1', media: { pagesCount: 10 }, readerSourceOrder: 1 } },
      B_EPUB: { dto: { id: 'B_EPUB', seriesId: 'SER_EPUB', name: 'V1.epub', media: { pagesCount: 10 }, readerSourceOrder: 1 }, dirHeader: 'ltr' },
      B_TAG: { dto: { id: 'B_TAG', seriesId: 'SER_TAG', name: 'V1', media: { pagesCount: 10 }, readerSourceOrder: 1 } },
      B_RESIZE: { dto: { id: 'B_RESIZE', seriesId: 'SER_RESIZE', name: 'V1', media: { pagesCount: 10 }, readerSourceOrder: 1 } },
    },
  );

  // 1. LTR series with globalMeta === {} (system default is RTL '1'): overriding to RTL '1' MUST be preserved!
  const ltrEntry = await desk.KomgaHostBridge.prepareEntry('SER_LTR', 'B_LTR');
  const ltrKey = 'fk115_reader_series_meta_v2:u:u_f02:SER_LTR';
  await desk.KomgaHostBridge.executeOperation('UPDATE_MANGA_METADATA', {
    hasUpdates: true,
    updateInput: { metas: [{ mangaId: ltrEntry.mangaId, key: 'webUI_readingDirection', value: '1' }] },
  });
  assert.deepEqual(JSON.parse(desk.loader.storageMap.get(ltrKey)), { webUI_readingDirection: '1' });
  // Reverting LTR series to LTR '0' physically deletes the key!
  await desk.KomgaHostBridge.executeOperation('UPDATE_MANGA_METADATA', {
    hasUpdates: true,
    updateInput: { metas: [{ mangaId: ltrEntry.mangaId, key: 'webUI_readingDirection', value: '0' }] },
  });
  assert.equal(desk.loader.storageMap.has(ltrKey), false);

  // 2. EPUB chapter with LTR hint: overriding to RTL '1' MUST be preserved; reverting to '0' deletes!
  const epubEntry = await desk.KomgaHostBridge.prepareEntry('SER_EPUB', 'B_EPUB');
  const epubKey = 'fk115_reader_series_meta_v2:u:u_f02:SER_EPUB';
  await desk.KomgaHostBridge.executeOperation('UPDATE_MANGA_METADATA', {
    hasUpdates: true,
    updateInput: { metas: [{ mangaId: epubEntry.mangaId, key: 'webUI_readingDirection', value: '1' }] },
  });
  assert.deepEqual(JSON.parse(desk.loader.storageMap.get(epubKey)), { webUI_readingDirection: '1' });
  await desk.KomgaHostBridge.executeOperation('UPDATE_MANGA_METADATA', {
    hasUpdates: true,
    updateInput: { metas: [{ mangaId: epubEntry.mangaId, key: 'webUI_readingDirection', value: '0' }] },
  });
  assert.equal(desk.loader.storageMap.has(epubKey), false);

  // 2b. Tagged long-strip series ('条漫'): automaticMode is WEBTOON ('4') and implicit scale is WIDTH ('0').
  // Overriding readingMode to '1' (desktop DOUBLE_PAGE) MUST be preserved, NOT pruned against desktop '1'!
  const tagEntry = await desk.KomgaHostBridge.prepareEntry('SER_TAG', 'B_TAG');
  const tagKey = 'fk115_reader_series_meta_v2:u:u_f02:SER_TAG';
  await desk.KomgaHostBridge.executeOperation('UPDATE_MANGA_METADATA', {
    hasUpdates: true,
    updateInput: { metas: [{ mangaId: tagEntry.mangaId, key: 'webUI_readingMode', value: '1' }] },
  });
  assert.deepEqual(JSON.parse(desk.loader.storageMap.get(tagKey)), { webUI_readingMode: '1' });
  await desk.KomgaHostBridge.executeOperation('UPDATE_MANGA_METADATA', {
    hasUpdates: true,
    updateInput: { metas: [{ mangaId: tagEntry.mangaId, key: 'webUI_readingMode', value: '4' }] },
  });
  assert.equal(desk.loader.storageMap.has(tagKey), false);

  // 4. Viewport resize across 900px (1280 -> 700): pruning MUST stay locked to module-load 1280px baseline ('1' DOUBLE_PAGE)!
  const resizeEntry = await desk.KomgaHostBridge.prepareEntry('SER_RESIZE', 'B_RESIZE');
  const resizeKey = 'fk115_reader_series_meta_v2:u:u_f02:SER_RESIZE';
  desk.loader.win.innerWidth = 700;
  await desk.KomgaHostBridge.executeOperation('UPDATE_MANGA_METADATA', {
    hasUpdates: true,
    updateInput: { metas: [{ mangaId: resizeEntry.mangaId, key: 'webUI_readingMode', value: '0' }] },
  });
  assert.deepEqual(
    JSON.parse(desk.loader.storageMap.get(resizeKey)),
    { webUI_readingMode: '0' },
    'resizing window < 900px must NOT prune SINGLE_PAGE override when module-load baseline is DOUBLE_PAGE',
  );
  await desk.KomgaHostBridge.executeOperation('UPDATE_MANGA_METADATA', {
    hasUpdates: true,
    updateInput: { metas: [{ mangaId: resizeEntry.mangaId, key: 'webUI_readingMode', value: '1' }] },
  });
  assert.equal(desk.loader.storageMap.has(resizeKey), false);

  // Scenario 3 (Mobile initialWidth = 390): auto-webtoon detected & WEBTOON series overridden to single page '0' MUST be preserved!
  const mob = makeFixture(
    390,
    {
      SER_WT: { id: 'SER_WT', name: 'Webtoon Meta', booksCount: 1, metadata: { readingDirection: 'WEBTOON' } },
      SER_AUTO: { id: 'SER_AUTO', name: 'Auto Webtoon', booksCount: 1, metadata: {} },
    },
    {
      B_WT: { dto: { id: 'B_WT', seriesId: 'SER_WT', name: 'V1', media: { pagesCount: 10 }, readerSourceOrder: 1 } },
      B_AUTO: { dto: { id: 'B_AUTO', seriesId: 'SER_AUTO', name: 'V1', media: { pagesCount: 10 }, readerSourceOrder: 1 } },
    },
  );
  const wtEntry = await mob.KomgaHostBridge.prepareEntry('SER_WT', 'B_WT');
  const wtKey = 'fk115_reader_series_meta_v2:u:u_f02:SER_WT';
  await mob.KomgaHostBridge.executeOperation('UPDATE_MANGA_METADATA', {
    hasUpdates: true,
    updateInput: { metas: [{ mangaId: wtEntry.mangaId, key: 'webUI_readingMode', value: '0' }] },
  });
  assert.deepEqual(JSON.parse(mob.loader.storageMap.get(wtKey)), { webUI_readingMode: '0' });
  await mob.KomgaHostBridge.executeOperation('UPDATE_MANGA_METADATA', {
    hasUpdates: true,
    updateInput: { metas: [{ mangaId: wtEntry.mangaId, key: 'webUI_readingMode', value: '4' }] },
  });
  assert.equal(mob.loader.storageMap.has(wtKey), false);

  const autoEntry = await mob.KomgaHostBridge.prepareEntry('SER_AUTO', 'B_AUTO');
  mob.KomgaHostBridge.markAutoWebtoonDetected(autoEntry.mangaId);
  const autoKey = 'fk115_reader_series_meta_v2:u:u_f02:SER_AUTO';
  await mob.KomgaHostBridge.executeOperation('UPDATE_MANGA_METADATA', {
    hasUpdates: true,
    updateInput: { metas: [{ mangaId: autoEntry.mangaId, key: 'webUI_readingMode', value: '0' }] },
  });
  assert.equal(JSON.parse(mob.loader.storageMap.get(autoKey)).webUI_readingMode, '0');
  await mob.KomgaHostBridge.executeOperation('UPDATE_MANGA_METADATA', {
    hasUpdates: true,
    updateInput: { metas: [{ mangaId: autoEntry.mangaId, key: 'webUI_readingMode', value: '4' }] },
  });
  assert.equal(JSON.parse(mob.loader.storageMap.get(autoKey)).webUI_readingMode, undefined);
});

test('S14-F03(P1): ReaderPreloadWindow.markReady releases replaced cleanup leases (deferring if pinned), protects owned leases from unowned calls, and SpinnerImage unmount leaves zero dead blob URLs', async () => {
  // 1. Direct ReaderPreloadWindowController lease-replacement & ownership checks
  const { loadHost } = createReaderModuleLoader();
  const { ReaderPreloadWindowController } = loadHost('ReaderPreloadWindow.ts');

  const cleaned = [];
  const ctl = new ReaderPreloadWindowController({ maxCacheEntries: 8 });
  const k1 = 'http://127.0.0.1:25600/api/v1/books/B1/pages/1?u=u1';
  const k2 = 'http://127.0.0.1:25600/api/v1/books/B1/pages/2?u=u1';

  // Replacing an unpinned owned entry MUST immediately invoke existing.cleanup()
  ctl.markReady(k1, 'blob:old-1', () => cleaned.push('old-1'));
  ctl.markReady(k1, 'blob:new-1', () => cleaned.push('new-1'));
  assert.deepEqual(cleaned, ['old-1'], 'replaced unpinned entry must run existing.cleanup()');
  assert.equal(ctl.getPageState(k1).url, 'blob:new-1');

  // Unowned transient markReady (no cleanup) MUST NOT overwrite or destroy owned entry!
  ctl.markReady(k1, 'blob:spinner-transient');
  assert.equal(ctl.getPageState(k1).url, 'blob:new-1');
  assert.deepEqual(cleaned, ['old-1']);

  // Replacing a PINNED owned entry defers existing.cleanup() until final unpinPage()
  ctl.pinPage(k2);
  ctl.markReady(k2, 'blob:pinned-old', () => cleaned.push('pinned-old'));
  ctl.markReady(k2, 'blob:pinned-new', () => cleaned.push('pinned-new'));
  assert.equal(cleaned.includes('pinned-old'), false, 'pinned old blob must not be revoked while pinned');
  assert.equal(ctl.getPageState(k2).url, 'blob:pinned-new');
  ctl.unpinPage(k2);
  assert.equal(cleaned.includes('pinned-old'), true, 'deferred old cleanup must run on final unpin');

  // 2. End-to-end SpinnerImage mount -> blob load -> unmount MUST NOT leave revoked dead blob: URL in readerPreloadWindow
  const hookStates = [];
  const hookEffects = [];
  let hookCursor = 0;
  const ReactMock = {
    Fragment: 'Fragment',
    createElement: (type, props, ...children) => ({ type, props: props || {}, children }),
    useState: (init) => {
      const idx = hookCursor++;
      if (hookStates.length <= idx) hookStates.push(typeof init === 'function' ? init() : init);
      return [hookStates[idx], (v) => { hookStates[idx] = typeof v === 'function' ? v(hookStates[idx]) : v; }];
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
      if (changed) hookEffects[idx] = { fn, deps, cleanup: prev?.cleanup, dirty: true };
    },
  };

  const revokedSpinnerBlobs = new Set();
  const pageUrl = 'http://127.0.0.1:25600/api/v1/books/B_SPIN/pages/1?u=u1';
  let spinnerBlobIdx = 0;
  const spinnerLoader = createReaderModuleLoader({
    globals: { React: ReactMock },
    moduleMocks: {
      react: { default: ReactMock, ...ReactMock },
      '@/base/Base.constants.ts': { STABLE_EMPTY_OBJECT: {} },
      '@mui/material/Box': { default: 'Box' },
      '@mui/material/Stack': { default: 'Stack' },
      '@mui/material/Button': { default: 'Button' },
      '@mui/icons-material/BrokenImage': { default: 'BrokenImage' },
      '@mui/icons-material/Refresh': { default: 'Refresh' },
      '@mui/icons-material/Image': { default: 'Image' },
      '@lingui/react/macro': { useLingui: () => ({ t: (s) => String(s) }) },
      '@mantine/hooks': { usePrevious: (v) => v },
      '@/lib/requests/RequestManager.ts': {
        requestManager: {
          requestImage: async () => {
            const url = `blob:spinner-temp-${++spinnerBlobIdx}`;
            return {
              response: Promise.resolve(url),
              fromCache: false,
              abortRequest: () => {},
              cleanup: () => { revokedSpinnerBlobs.add(url); },
            };
          },
        },
      },
      '@/base/utils/ApplyStyles.ts': { applyStyles: () => ({}) },
      '@/base/hooks/useIntersectionObserver.tsx': { useIntersectionObserver: () => {} },
      '@/lib/HelperFunctions.ts': { noOp: () => {} },
      '@/lib/mui/MUI.util.ts': { MUIUtil: { mergeSx: (...args) => args } },
      '@/host/StreamingLoadStatus.tsx': {
        PageLoadProgress: 'PageLoadProgress',
        useReaderPageURL: (u) => u,
      },
      '@/host/patches/SpinnerImageHostHook.ts': {
        useSpinnerImageHost: () => ({ setImgNode: () => {}, handleImgLoad: () => {} }),
      },
    },
  });

  const { readerPreloadWindow } = spinnerLoader.loadHost('ReaderPreloadWindow.ts');
  const { SpinnerImage } = spinnerLoader.loadHost('patches/SpinnerImage.tsx');

  // Seed a window-owned entry first
  let windowOwnedCleaned = false;
  readerPreloadWindow.markReady(pageUrl, 'blob:window-owned-live', () => { windowOwnedCleaned = true; });

  hookCursor = 0;
  SpinnerImage({ src: pageUrl, alt: 'p1', shouldLoad: true });
  for (const eff of hookEffects) {
    if (eff && eff.dirty) { eff.dirty = false; eff.cleanup = eff.fn(); }
  }
  await new Promise((r) => setImmediate(r));
  await new Promise((r) => setImmediate(r));
  // Unmount SpinnerImage -> triggers imageRequest.cleanup() -> revokes spinner's blob: URL
  for (const eff of hookEffects) {
    if (eff && typeof eff.cleanup === 'function') eff.cleanup();
  }
  assert.equal(revokedSpinnerBlobs.has('blob:spinner-temp-1'), true);
  assert.equal(windowOwnedCleaned, false);
  const afterUnmount = readerPreloadWindow.getPageState(pageUrl);
  assert.equal(afterUnmount.url, 'blob:window-owned-live', 'window-owned live URL must remain intact');
  assert.equal(revokedSpinnerBlobs.has(afterUnmount.url), false, 'preload window must never hold a revoked dead URL');
});

test('S15-F01(P1): cropCache LRU eviction notifies evicted off-screen page to fall back to original src with zero off-screen re-crop storm, and re-crops on viewport re-entry', async () => {
  const revokedBlobs = [];
  let blobSeq = 0;
  let cropCountBySrc = new Map();
  class MockURL extends URL {
    static createObjectURL() { return `blob:crop-evict-${++blobSeq}`; }
    static revokeObjectURL(u) { revokedBlobs.push(u); }
  }
  class MockImage {
    constructor() { this.naturalWidth = 800; this.naturalHeight = 1200; this.complete = false; this.onload = null; this._src = ''; }
    set src(v) { this._src = v; if (v) { this.complete = true; queueMicrotask(() => this.onload && this.onload()); } }
    get src() { return this._src; }
  }

  // Multi-component React hook runtime supporting targeted re-renders when setState fires
  let activeInstance = null;
  const instances = new Map();
  const makeInstance = (id) => {
    const inst = { id, states: [], effects: [], prevMap: new Map(), cursor: 0, dirty: false };
    instances.set(id, inst);
    return inst;
  };
  const ReactMock = {
    useState: (init) => {
      const inst = activeInstance;
      const idx = inst.cursor++;
      if (inst.states.length <= idx) inst.states.push(typeof init === 'function' ? init() : init);
      const setter = (val) => {
        const next = typeof val === 'function' ? val(inst.states[idx]) : val;
        if (!Object.is(next, inst.states[idx])) {
          inst.states[idx] = next;
          inst.dirty = true;
        }
      };
      return [inst.states[idx], setter];
    },
    useRef: (init) => {
      const inst = activeInstance;
      const idx = inst.cursor++;
      if (inst.states.length <= idx) inst.states.push({ current: init });
      return inst.states[idx];
    },
    useEffect: (fn, deps) => {
      const inst = activeInstance;
      const idx = inst.cursor++;
      const prev = inst.effects[idx];
      const changed = !prev || !deps || !prev.deps || deps.length !== prev.deps.length ||
        deps.some((d, i) => !Object.is(d, prev.deps[i]));
      if (changed) inst.effects[idx] = { fn, deps, cleanup: prev?.cleanup, dirty: true };
    },
    useSyncExternalStore: (_sub, getSnap) => getSnap(),
  };

  const pinned = new Set();
  const loader = createReaderModuleLoader({
    globals: { URL: MockURL, Image: MockImage },
    moduleMocks: {
      react: { default: ReactMock, ...ReactMock },
      '@mantine/hooks': { usePrevious: (v) => v },
      '@/lib/requests/RequestManager.ts': {
        requestManager: {
          requestImage: async (url) => ({
            response: Promise.resolve(url),
            fromCache: false,
            abortRequest: () => {},
            cleanup: () => {},
          }),
        },
      },
      '@/lib/ControlledPromise.ts': {
        ControlledPromise: class ControlledPromise {
          constructor() {
            this.promise = new Promise((resolve, reject) => { this.resolve = resolve; this.reject = reject; });
          }
        },
      },
      '@/lib/DefaultPromiseErrorHandler.ts': { defaultPromiseErrorHandler: () => () => {} },
      '@/host/KomgaHostBridge.ts': { KomgaHostBridge: { subscribeLowBandwidthInvalidation: () => () => {} } },
      '@/host/ReaderPreloadWindow.ts': { isReaderPagePinned: (k) => pinned.has(k) },
    },
  });

  const { createReaderAutoCropHost } = loader.loadHost('patches/ReaderAutoCropPatch.ts');
  const host = createReaderAutoCropHost({
    maxCacheSize: 2,
    getDetectionDimensions: () => ({ width: 100, height: 150 }),
    createDownscaledImageData: () => ({ width: 100, height: 150 }),
    detectCropBounds: () => ({ left: 5, top: 5, width: 90, height: 140 }),
    scaleBoundsToOriginal: () => ({ left: 40, top: 40, width: 720, height: 1120 }),
    generateCroppedBlob: async (_img) => {
      cropCountBySrc.set(_img.src, (cropCountBySrc.get(_img.src) ?? 0) + 1);
      return new Blob([new Uint8Array([1, 2, 3])]);
    },
  });

  const p1 = 'http://127.0.0.1:25600/api/v1/books/B_CROP/pages/1?u=u1';
  const p2 = 'http://127.0.0.1:25600/api/v1/books/B_CROP/pages/2?u=u1';
  const p3 = 'http://127.0.0.1:25600/api/v1/books/B_CROP/pages/3?u=u1';
  const inst1 = makeInstance('p1');
  const inst2 = makeInstance('p2');
  const inst3 = makeInstance('p3');

  const renderPage = (inst, src, inViewport) => {
    activeInstance = inst;
    inst.cursor = 0;
    inst.dirty = false;
    const out = host.useReaderAutoCropState(src, true, undefined, inViewport);
    for (const eff of inst.effects) {
      if (eff && eff.dirty) {
        eff.dirty = false;
        if (typeof eff.cleanup === 'function') eff.cleanup();
        eff.cleanup = eff.fn();
      }
    }
    activeInstance = null;
    return out;
  };

  // 1. Page 1 enters viewport, pins & crops to blob:crop-evict-1
  pinned.add(p1);
  renderPage(inst1, p1, true);
  await new Promise((r) => setTimeout(r, 15));
  const p1Ready = renderPage(inst1, p1, true);
  assert.equal(p1Ready.src, 'blob:crop-evict-1');
  assert.equal(cropCountBySrc.get(p1), 1);

  // 2. Scroll down: Page 1 leaves viewport (unpinned); Page 2 & Page 3 enter & crop -> evicts Page 1 (maxCacheSize = 2)
  pinned.delete(p1);
  renderPage(inst1, p1, false);
  pinned.add(p2);
  renderPage(inst2, p2, true);
  await new Promise((r) => setTimeout(r, 15));
  pinned.delete(p2);
  pinned.add(p3);
  renderPage(inst3, p3, true);
  await new Promise((r) => setTimeout(r, 15));

  assert.ok(revokedBlobs.includes('blob:crop-evict-1'), 'page 1 blob must be evicted & revoked');
  assert.equal(inst1.dirty, true, 'evicted page 1 must receive targeted eviction notification');

  // 3. Re-render still-mounted off-screen Page 1 -> MUST fall back to original p1 with ZERO off-screen re-crop!
  const p1AfterEvict = renderPage(inst1, p1, false);
  assert.equal(p1AfterEvict.src, p1, 'evicted page must never hold dead revoked blob: URL');
  assert.equal(p1AfterEvict.pending, false);
  await new Promise((r) => setTimeout(r, 20));
  assert.equal(cropCountBySrc.get(p1), 1, 'off-screen evicted page must NOT trigger re-crop thrashing loop');

  // 4. Scroll back up: Page 1 re-enters viewport (inViewport = true) -> re-crops cleanly to a fresh live blob: URL!
  pinned.add(p1);
  renderPage(inst1, p1, true);
  await new Promise((r) => setTimeout(r, 20));
  const p1ReEntered = renderPage(inst1, p1, true);
  assert.equal(cropCountBySrc.get(p1), 2, 're-entering viewport must re-crop on demand');
  assert.ok(p1ReEntered.src.startsWith('blob:crop-evict-') && p1ReEntered.src !== 'blob:crop-evict-1');
});

test('S15-F02(P1): SpinnerImage invokes onError() once when adopting preload window terminal failed state so desktop Retry button unlocks', async () => {
  const hookStates = [];
  const hookEffects = [];
  let hookCursor = 0;
  const prevValues = [];
  let prevCursor = 0;
  const ReactMock = {
    Fragment: 'Fragment',
    createElement: (type, props, ...children) => ({ type, props: props || {}, children }),
    useState: (init) => {
      const idx = hookCursor++;
      if (hookStates.length <= idx) hookStates.push(typeof init === 'function' ? init() : init);
      return [hookStates[idx], (v) => { hookStates[idx] = typeof v === 'function' ? v(hookStates[idx]) : v; }];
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
      if (changed) hookEffects[idx] = { fn, deps, cleanup: prev?.cleanup, dirty: true };
    },
  };

  let requestCount = 0;
  const pageUrl = 'http://127.0.0.1:25600/api/v1/books/B_ERR/pages/3?u=u1';
  const loader = createReaderModuleLoader({
    globals: { React: ReactMock },
    moduleMocks: {
      react: { default: ReactMock, ...ReactMock },
      '@/base/Base.constants.ts': { STABLE_EMPTY_OBJECT: {} },
      '@mui/material/Box': { default: 'Box' },
      '@mui/material/Stack': { default: 'Stack' },
      '@mui/material/Button': { default: 'Button' },
      '@mui/icons-material/BrokenImage': { default: 'BrokenImage' },
      '@mui/icons-material/Refresh': { default: 'Refresh' },
      '@mui/icons-material/Image': { default: 'Image' },
      '@lingui/react/macro': { useLingui: () => ({ t: (s) => String(s) }) },
      '@mantine/hooks': {
        usePrevious: (v) => {
          const idx = prevCursor++;
          const prev = prevValues[idx];
          prevValues[idx] = v;
          return prev;
        },
      },
      '@/lib/requests/RequestManager.ts': {
        requestManager: {
          requestImage: async (url) => {
            requestCount += 1;
            return { response: Promise.resolve(url), fromCache: false, abortRequest: () => {}, cleanup: () => {} };
          },
        },
      },
      '@/base/utils/ApplyStyles.ts': { applyStyles: () => ({}) },
      '@/base/hooks/useIntersectionObserver.tsx': { useIntersectionObserver: () => {} },
      '@/lib/HelperFunctions.ts': { noOp: () => {} },
      '@/lib/mui/MUI.util.ts': { MUIUtil: { mergeSx: (...args) => args } },
      '@/host/StreamingLoadStatus.tsx': { PageLoadProgress: 'PageLoadProgress', useReaderPageURL: (u) => u },
      '@/host/patches/SpinnerImageHostHook.ts': {
        useSpinnerImageHost: () => ({ setImgNode: () => {}, handleImgLoad: () => {} }),
      },
    },
  });

  const { readerPreloadWindow } = loader.loadHost('ReaderPreloadWindow.ts');
  const { SpinnerImage } = loader.loadHost('patches/SpinnerImage.tsx');
  readerPreloadWindow.markFailed(pageUrl, new Error('502'));

  let errorCount = 0;
  let loadCount = 0;
  const renderSpin = (retryKeyPrefix = '0') => {
    hookCursor = 0;
    prevCursor = 0;
    SpinnerImage({
      src: pageUrl,
      alt: 'p3',
      shouldLoad: true,
      retryKeyPrefix,
      onError: () => { errorCount += 1; },
      onLoad: () => { loadCount += 1; },
    });
    for (const eff of hookEffects) {
      if (eff && eff.dirty) {
        eff.dirty = false;
        if (typeof eff.cleanup === 'function') eff.cleanup();
        eff.cleanup = eff.fn();
      }
    }
  };

  // Mount adopts preload 'failed' terminal state WITHOUT firing implicit network retry, and MUST notify onError() once!
  renderSpin('0');
  assert.equal(requestCount, 0);
  assert.equal(errorCount, 1, 'adopting preload failed state must call onError() once');

  // Re-rendering with unchanged props MUST NOT call onError() again (no loop)
  renderSpin('0');
  assert.equal(errorCount, 1);

  // Explicit global retry (retryKeyPrefix changes) clears terminal failure and reloads cleanly
  renderSpin('1');
  await new Promise((r) => setImmediate(r));
  await new Promise((r) => setImmediate(r));
  assert.equal(requestCount, 1);
  assert.equal(loadCount, 1);
});

test('S15-F03(P2): auto-crop blob: URLs never occupy readerPreloadWindow 24-page slots or pinCounts', async () => {
  let activeHooks = { states: [], effects: [], cursor: 0 };
  const pageHostHooks = { states: [], effects: [], cursor: 0 };
  const spinnerHooks = { states: [], effects: [], cursor: 0 };
  const ReactMock = {
    Fragment: 'Fragment',
    createElement: (type, props, ...children) => ({ type, props: props || {}, children }),
    useState: (init) => {
      const hooks = activeHooks;
      const idx = hooks.cursor++;
      if (hooks.states.length <= idx) hooks.states.push(typeof init === 'function' ? init() : init);
      return [hooks.states[idx], (v) => { hooks.states[idx] = typeof v === 'function' ? v(hooks.states[idx]) : v; }];
    },
    useRef: (init) => {
      const hooks = activeHooks;
      const idx = hooks.cursor++;
      if (hooks.states.length <= idx) hooks.states.push({ current: init });
      return hooks.states[idx];
    },
    useCallback: (fn) => fn,
    useMemo: (fn) => fn(),
    useEffect: (fn, deps) => {
      const hooks = activeHooks;
      const idx = hooks.cursor++;
      const prev = hooks.effects[idx];
      const changed = !prev || !deps || !prev.deps || deps.length !== prev.deps.length ||
        deps.some((d, i) => !Object.is(d, prev.deps[i]));
      if (changed) hooks.effects[idx] = { fn, deps, cleanup: prev?.cleanup, dirty: true };
    },
  };

  const loader = createReaderModuleLoader({
    globals: { React: ReactMock },
    moduleMocks: {
      react: { default: ReactMock, ...ReactMock },
      '@/base/Base.constants.ts': { STABLE_EMPTY_OBJECT: {} },
      '@mui/material/Box': { default: 'Box' },
      '@mui/material/Stack': { default: 'Stack' },
      '@mui/material/Button': { default: 'Button' },
      '@mui/icons-material/BrokenImage': { default: 'BrokenImage' },
      '@mui/icons-material/Refresh': { default: 'Refresh' },
      '@mui/icons-material/Image': { default: 'Image' },
      '@lingui/react/macro': { useLingui: () => ({ t: (s) => String(s) }) },
      '@mantine/hooks': { usePrevious: (v) => v },
      '@/lib/requests/RequestManager.ts': {
        requestManager: {
          requestImage: async (url) => ({
            response: Promise.resolve(url),
            fromCache: false,
            abortRequest: () => {},
            cleanup: () => {},
          }),
        },
      },
      '@/base/utils/ApplyStyles.ts': { applyStyles: () => ({}) },
      '@/base/hooks/useIntersectionObserver.tsx': { useIntersectionObserver: () => {} },
      '@/lib/HelperFunctions.ts': { noOp: () => {} },
      '@/lib/mui/MUI.util.ts': { MUIUtil: { mergeSx: (...args) => args } },
      '@/host/StreamingLoadStatus.tsx': { PageLoadProgress: 'PageLoadProgress', useReaderPageURL: (u) => u },
      '@/host/patches/SpinnerImageHostHook.ts': {
        useSpinnerImageHost: () => ({ setImgNode: () => {}, handleImgLoad: () => {} }),
      },
      '@/features/reader/Reader.types.ts': { ReadingMode: { SINGLE_PAGE: 0, DOUBLE_PAGE: 1, CONTINUOUS_VERTICAL: 2, CONTINUOUS_HORIZONTAL: 3, WEBTOON: 4 } },
      '@/features/reader/services/ReaderAutoCropService.ts': {
        useReaderAutoCropState: (src) => ({ src: `blob:http://127.0.0.1:25600/crop-${src.split('/').pop()}`, pending: false }),
      },
      '@/features/reader/stores/ReaderStore.ts': {
        useReaderSettingsStore: (sel) => sel({ shouldCropBorders: { value: true }, bubbleMagnifier: { value: { enabled: false } } }),
      },
      '@/host/ReaderImageFilterService.ts': {
        computeTargetFilterSize: () => undefined,
        measureSafeAreaInsets: () => ({ horizontal: 0, vertical: 0 }),
        useReaderFilterViewport: () => ({ width: 1280, height: 800, devicePixelRatio: 1, pinchZoomed: false }),
        useReaderImageFilter: () => ({ advancedActive: false, bakedSrc: undefined }),
      },
    },
  });

  const { readerPreloadWindow, DEFAULT_PRELOAD_CACHE_LIMIT } = loader.loadHost('ReaderPreloadWindow.ts');
  const { SpinnerImage } = loader.loadHost('patches/SpinnerImage.tsx');
  const { useReaderPageHost } = loader.loadHost('patches/ReaderPageHostHook.ts');

  // Fill all 24 real network page slots
  for (let i = 1; i <= DEFAULT_PRELOAD_CACHE_LIMIT; i += 1) {
    const netUrl = `http://127.0.0.1:25600/api/v1/books/B_CAP/pages/${i}?u=u1`;
    readerPreloadWindow.markReady(netUrl, netUrl);
  }
  assert.equal(readerPreloadWindow.getCachedKeys().length, DEFAULT_PRELOAD_CACHE_LIMIT);

  // Mount ReaderPageHost + SpinnerImage for page 1 with auto-crop blob: URL
  const page1Net = 'http://127.0.0.1:25600/api/v1/books/B_CAP/pages/1?u=u1';
  activeHooks = pageHostHooks;
  activeHooks.cursor = 0;
  const pageHost = useReaderPageHost({
    src: page1Net,
    display: true,
    shouldLoad: true,
    isLoaded: true,
    isPrimaryPage: true,
    doublePage: false,
    customFilter: { brightness: { value: 100, enabled: false }, contrast: { value: 100, enabled: false }, saturate: { value: 100, enabled: false }, hue: { value: 0, enabled: false }, rgba: { value: { red: 0, green: 0, blue: 0, alpha: 0, blendMode: 'normal' }, enabled: false }, sepia: false, grayscale: false, invert: false, mangaFilter: {} },
    pageScaleMode: 0,
    readingMode: 0,
    readerWidth: { value: 50, enabled: false },
    shouldStretchPage: false,
    safeAreaInset: { top: false, right: false, bottom: false, left: false },
    readerNavBarWidth: 0,
    scrollbar: null,
    updateRef: () => {},
  });
  for (const eff of pageHostHooks.effects) {
    if (eff && eff.dirty) { eff.dirty = false; eff.cleanup = eff.fn(); }
  }
  assert.ok(pageHost.baseSrc.startsWith('blob:'), 'auto-crop should supply blob: baseSrc');
  activeHooks = spinnerHooks;
  activeHooks.cursor = 0;
  SpinnerImage({ src: pageHost.baseSrc, alt: 'p1', shouldLoad: true });
  for (const eff of spinnerHooks.effects) {
    if (eff && eff.dirty) { eff.dirty = false; eff.cleanup = eff.fn(); }
  }
  await new Promise((r) => setImmediate(r));
  await new Promise((r) => setImmediate(r));

  // Verify blob: URL NEVER polluted preload window slots or pinCounts, and all 24 network pages remain cached!
  assert.equal(readerPreloadWindow.isPinned(page1Net), true, 'network page URL must remain pinned');
  assert.equal(readerPreloadWindow.isPinned(pageHost.baseSrc), false, 'auto-crop blob: URL must NOT be pinned');
  assert.equal(readerPreloadWindow.getPageState(pageHost.baseSrc).status, 'idle', 'auto-crop blob: URL must NOT enter preload window');
  assert.equal(readerPreloadWindow.getCachedKeys().length, DEFAULT_PRELOAD_CACHE_LIMIT);
  assert.equal(readerPreloadWindow.getCachedKeys().some((k) => k.startsWith('blob:')), false);
  // All 24 network pages (including page 1 and page 24) survived without capacity halving!
  assert.equal(readerPreloadWindow.getPageState('http://127.0.0.1:25600/api/v1/books/B_CAP/pages/24?u=u1').status, 'ready');
});

test('S15-F04(P2): ReaderFilterSettings and ReaderBubbleSettings delete per-series override key via onDefault when setting as global default', () => {
  const ReactMock = {
    Fragment: 'Fragment',
    createElement: (type, props, ...children) => ({ type, props: props || {}, children }),
    useState: (init) => [typeof init === 'function' ? init() : init, () => {}],
    useMemo: (fn) => fn(),
    useEffect: () => {},
  };

  let capturedMangaFilterProps = null;
  const filterLoader = createReaderModuleLoader({
    globals: { React: ReactMock },
    moduleMocks: {
      react: { default: ReactMock, ...ReactMock },
      '@mui/material/Divider': { default: 'Divider' },
      '@mui/material/Stack': { default: 'Stack' },
      '@/features/reader/filters/settings/components/ReaderSettingBrightness.tsx': { ReaderSettingBrightness: 'Brightness' },
      '@/features/reader/filters/settings/components/ReaderSettingContrast.tsx': { ReaderSettingContrast: 'Contrast' },
      '@/features/reader/filters/settings/components/ReaderSettingSaturate.tsx': { ReaderSettingSaturate: 'Saturate' },
      '@/features/reader/filters/settings/components/ReaderSettingHue.tsx': { ReaderSettingHue: 'Hue' },
      '@/features/reader/filters/settings/components/ReaderSettingRGBA.tsx': { ReaderSettingRGBA: 'RGBA' },
      '@/features/reader/filters/settings/components/ReaderSettingSepia.tsx': { ReaderSettingSepia: 'Sepia' },
      '@/features/reader/filters/settings/components/ReaderSettingGrayscale.tsx': { ReaderSettingGrayscale: 'Grayscale' },
      '@/features/reader/filters/settings/components/ReaderSettingInvert.tsx': { ReaderSettingInvert: 'Invert' },
      '@/features/reader/settings/ReaderSettings.constants.tsx': { DEFAULT_READER_SETTINGS: { customFilter: { sepia: false } } },
      '@/base/components/buttons/ResetButton.tsx': { ResetButton: 'ResetButton' },
      '@/host/MangaFilterSettings.tsx': {
        MangaFilterSettings: (props) => {
          capturedMangaFilterProps = props;
          return { type: 'MangaFilterSettings', props, children: [] };
        },
      },
    },
  });

  const { ReaderFilterSettings } = filterLoader.loadHost('patches/ReaderFilterSettings.tsx');
  const findNode = (tree, pred) => {
    if (!tree || typeof tree !== 'object') return null;
    if (Array.isArray(tree)) {
      for (const item of tree) {
        const hit = findNode(item, pred);
        if (hit) return hit;
      }
      return null;
    }
    if (pred(tree)) return tree;
    for (const child of tree.children || []) {
      const hit = findNode(child, pred);
      if (hit) return hit;
    }
    return null;
  };

  const sampleFilter = {
    brightness: { value: 100, enabled: false },
    contrast: { value: 100, enabled: false },
    saturate: { value: 100, enabled: false },
    hue: { value: 0, enabled: false },
    rgba: { value: { red: 0, green: 0, blue: 0, alpha: 0, blendMode: 'normal' }, enabled: false },
    sepia: true,
    grayscale: false,
    invert: false,
  };

  // 1a. ReaderFilterSettings with active per-series override (isDefaultable=true, isDefault=false):
  //     onMakeGlobal MUST write global default AND call onDefault('customFilter') to physically delete series override.
  const filterUpdates = [];
  const filterDefaults = [];
  const filterTree1 = ReaderFilterSettings({
    settings: { customFilter: { value: sampleFilter, isDefault: false } },
    updateSetting: (...args) => filterUpdates.push(args),
    onDefault: (k) => filterDefaults.push(k),
    isDefaultable: true,
  });
  const mfNode1 = findNode(filterTree1, (n) => typeof n.type === 'function');
  assert.ok(mfNode1, 'ReaderFilterSettings must render MangaFilterSettings');
  mfNode1.type(mfNode1.props);
  assert.ok(capturedMangaFilterProps && typeof capturedMangaFilterProps.onMakeGlobal === 'function');
  capturedMangaFilterProps.onMakeGlobal();
  assert.equal(filterUpdates.length, 1);
  assert.deepEqual(plain(filterUpdates[0]), ['customFilter', sampleFilter, true, true]);
  assert.deepEqual(filterDefaults, ['customFilter']);

  // 1b. ReaderFilterSettings already following global (isDefaultable=true, isDefault=true):
  //     onMakeGlobal MUST write global default and MUST NOT trigger redundant onDefault().
  filterUpdates.length = 0;
  filterDefaults.length = 0;
  capturedMangaFilterProps = null;
  const filterTree2 = ReaderFilterSettings({
    settings: { customFilter: { value: sampleFilter, isDefault: true } },
    updateSetting: (...args) => filterUpdates.push(args),
    onDefault: (k) => filterDefaults.push(k),
    isDefaultable: true,
  });
  const mfNode2 = findNode(filterTree2, (n) => typeof n.type === 'function');
  mfNode2.type(mfNode2.props);
  capturedMangaFilterProps.onMakeGlobal();
  assert.equal(filterUpdates.length, 1);
  assert.deepEqual(plain(filterUpdates[0]), ['customFilter', sampleFilter, true, true]);
  assert.deepEqual(filterDefaults, [], 'must not invoke redundant onDefault when customFilter already follows global');

  // 2. ReaderBubbleSettings real TSX execution via createReaderModuleLoader
  const bubbleLoader = createReaderModuleLoader({
    window: {
      matchMedia: () => ({ matches: true }),
    },
    globals: {
      React: ReactMock,
      WebAssembly: globalThis.WebAssembly,
      Worker: function MockWorker() {},
      OffscreenCanvas: function MockOffscreenCanvas() {},
    },
    moduleMocks: {
      react: { __esModule: true, default: ReactMock, ...ReactMock },
      '@mui/material/Box': { __esModule: true, default: 'Box' },
      '@mui/material/Button': { __esModule: true, default: 'Button' },
      '@mui/material/Divider': { __esModule: true, default: 'Divider' },
      '@mui/material/FormControlLabel': { __esModule: true, default: 'FormControlLabel' },
      '@mui/material/MenuItem': { __esModule: true, default: 'MenuItem' },
      '@mui/material/Select': { __esModule: true, default: 'Select' },
      '@mui/material/Slider': { __esModule: true, default: 'Slider' },
      '@mui/material/Stack': { __esModule: true, default: 'Stack' },
      '@mui/material/Switch': { __esModule: true, default: 'Switch' },
      '@mui/material/Typography': { __esModule: true, default: 'Typography' },
      '@/host/useReaderHostI18n.ts': {
        useReaderHostI18n: () => ({ rt: (k) => k }),
      },
    },
  });

  const { ReaderBubbleSettings } = bubbleLoader.loadHost('ReaderBubbleSettings.tsx');
  const { DEFAULT_BUBBLE_SETTINGS } = bubbleLoader.loadHost('BubbleDetectorTypes.ts');
  const customBubble = { ...DEFAULT_BUBBLE_SETTINGS, enabled: true, magnifierMode: 'bubble', zoom: '2' };

  // 2a. Active per-series bubble override (isDefaultable=true, isDefault=false) -> calls updateSetting(..., true, true) + onDefault('bubbleMagnifier')
  const bubbleUpdates = [];
  const bubbleDefaults = [];
  const bubbleTree1 = ReaderBubbleSettings({
    settings: { bubbleMagnifier: { value: customBubble, isDefault: false }, hotkeys: {} },
    updateSetting: (...args) => bubbleUpdates.push(args),
    onDefault: (k) => bubbleDefaults.push(k),
    isDefaultable: true,
  });
  const makeGlobalBtn1 = findNode(
    bubbleTree1,
    (n) => n.type === 'Button' && Array.isArray(n.children) && n.children.includes('设为全局默认'),
  );
  assert.ok(makeGlobalBtn1 && typeof makeGlobalBtn1.props.onClick === 'function', 'Make global default button must exist');
  makeGlobalBtn1.props.onClick();
  assert.equal(bubbleUpdates.length, 1);
  assert.equal(bubbleUpdates[0][0], 'bubbleMagnifier');
  assert.equal(bubbleUpdates[0][1].magnifierMode, 'bubble');
  assert.equal(bubbleUpdates[0][1].zoom, '2');
  assert.equal(bubbleUpdates[0][2], true);
  assert.equal(bubbleUpdates[0][3], true);
  assert.deepEqual(bubbleDefaults, ['bubbleMagnifier']);

  // 2b. Already following global (isDefaultable=true, isDefault=true) -> writes global default, ZERO redundant onDefault() calls
  bubbleUpdates.length = 0;
  bubbleDefaults.length = 0;
  const bubbleTree2 = ReaderBubbleSettings({
    settings: { bubbleMagnifier: { value: customBubble, isDefault: true }, hotkeys: {} },
    updateSetting: (...args) => bubbleUpdates.push(args),
    onDefault: (k) => bubbleDefaults.push(k),
    isDefaultable: true,
  });
  const makeGlobalBtn2 = findNode(
    bubbleTree2,
    (n) => n.type === 'Button' && Array.isArray(n.children) && n.children.includes('设为全局默认'),
  );
  assert.ok(makeGlobalBtn2 && typeof makeGlobalBtn2.props.onClick === 'function');
  makeGlobalBtn2.props.onClick();
  assert.equal(bubbleUpdates.length, 1);
  assert.equal(bubbleUpdates[0][0], 'bubbleMagnifier');
  assert.equal(bubbleUpdates[0][2], true);
  assert.equal(bubbleUpdates[0][3], true);
  assert.deepEqual(bubbleDefaults, [], 'must not invoke redundant onDefault when bubbleMagnifier already follows global');
});
