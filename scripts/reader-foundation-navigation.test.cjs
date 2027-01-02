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
    probe: (signal) => {
      probeCalls += 1;
      return new Promise((resolve, reject) => {
        if (signal.aborted) { reject(new DOMException('Aborted', 'AbortError')); return; }
        signal.addEventListener('abort', () => reject(new DOMException('Aborted', 'AbortError')), { once: true });
        resolveProbe = resolve;
      });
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

  // 7. Local page turn while probe is still in-flight MUST NOT abort same-book probe;
  // late response advances clock/baseline silently without showing banner, while switching books DOES abort.
  let abortedFlag = false;
  let resolveLate;
  const latePromise = ctrl.enterBook({
    bookId: 'B8',
    localPage: 1,
    totalPages: 20,
    localUpdatedAt: '2026-12-27T08:00:00.000Z',
    probe: (signal) => new Promise((resolve, reject) => {
      signal.addEventListener('abort', () => {
        abortedFlag = true;
        reject(new DOMException('Aborted', 'AbortError'));
      }, { once: true });
      resolveLate = resolve;
    }),
  });
  ctrl.onLocalPageTurn(2);
  assert.equal(abortedFlag, false, 'same-book local page turn must NOT abort in-flight baseline probe');
  resolveLate({ page: 19, completed: false, updatedAt: '2026-12-27T09:00:00.000Z' });
  const settledLate = await latePromise;
  assert.equal(settledLate.phase, 'dismissed');
  assert.equal(settledLate.conflict, null);

  let switchedAborted = false;
  const switchPromise = ctrl.enterBook({
    bookId: 'B9',
    localPage: 1,
    totalPages: 20,
    localUpdatedAt: '2026-12-27T08:00:00.000Z',
    probe: (signal) => new Promise((_resolve, reject) => {
      signal.addEventListener('abort', () => {
        switchedAborted = true;
        reject(new DOMException('Aborted', 'AbortError'));
      }, { once: true });
    }),
  });
  await ctrl.enterBook({
    bookId: 'B10',
    localPage: 1,
    totalPages: 20,
    localUpdatedAt: '2026-12-27T08:00:00.000Z',
    probe: async () => null,
  });
  await switchPromise;
  assert.equal(switchedAborted, true, 'switching bookId MUST abort previous book probe');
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

  // 3. Probe preempted by local page turn -> faithful fetch signal MUST NOT abort; late response advances baseline
  serverPage = 25;
  serverUpdatedAt = '2026-12-27T10:00:00.000Z';
  const ctrl3 = new ProgressConflictController({
    onRemoteBaselineSync: (remoteTs, bid) => KomgaHostBridge.syncProgressClock(remoteTs, bid),
  });
  let resolvePreempted;
  let preemptedAborted = false;
  const p3 = ctrl3.enterBook({
    bookId: 'B_CAS',
    localPage: 7,
    totalPages: 40,
    localUpdatedAt: KomgaHostBridge.getBookProgressTimestamp('B_CAS'),
    probe: (signal) => new Promise((resolve, reject) => {
      if (signal.aborted) { preemptedAborted = true; reject(new DOMException('Aborted', 'AbortError')); return; }
      signal.addEventListener('abort', () => {
        preemptedAborted = true;
        reject(new DOMException('Aborted', 'AbortError'));
      }, { once: true });
      resolvePreempted = resolve;
    }),
  });
  ctrl3.onLocalPageTurn(8);
  assert.equal(preemptedAborted, false, 'local page turn must NOT abort same-book probe');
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
      return new Promise((resolve, reject) => {
        if (signal?.aborted) {
          lastSignalAborted = true;
          reject(new DOMException('Aborted', 'AbortError'));
          return;
        }
        signal?.addEventListener('abort', () => {
          lastSignalAborted = true;
          reject(new DOMException('Aborted', 'AbortError'));
        }, { once: true });
        pendingProbeResolve = resolve;
      });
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

test('S14-F01(P0): faithful-signal probe survives same-book page turn & dismiss to advance bookServerBaselines, and same-page strictly newer remote also advances baseline', async () => {
  let serverPage = 5;
  let serverUpdatedAt = '2026-12-27T08:00:00.000Z';
  const patchResults = [];

  const loader = createReaderModuleLoader({
    fetch: async (url, init = {}) => {
      const u = String(url);
      const headers = new Headers(init.headers || {});
      if (u === '/api/v2/users/me') {
        return new Response(JSON.stringify({ id: 'u_s14f01' }), {
          status: 200,
          headers: { 'content-type': 'application/json', 'X-FK115-User-Id': 'u_s14f01' },
        });
      }
      if (u === '/admin/api/me') {
        return new Response(JSON.stringify({ user: { id: 'u_s14f01' }, preferences: { lowBandwidthMode: false, lowBandwidthPolicy: 'off', lowBandwidthEffective: false } }), {
          status: 200,
          headers: { 'content-type': 'application/json' },
        });
      }
      if (u === '/api/v1/client-settings/user/list') {
        return new Response('{}', { status: 200, headers: { 'content-type': 'application/json', 'X-FK115-User-Id': 'u_s14f01' } });
      }
      if (u === '/api/v1/series/S_F01') {
        return new Response(JSON.stringify({ id: 'S_F01', name: 'F01 Series', booksCount: 1 }), {
          status: 200,
          headers: { 'content-type': 'application/json', 'X-FK115-User-Id': 'u_s14f01' },
        });
      }
      if (u === '/api/v1/books/B_F01') {
        return new Response(JSON.stringify({
          id: 'B_F01',
          seriesId: 'S_F01',
          name: 'Vol 1',
          number: 1,
          media: { pagesCount: 40 },
          readProgress: { page: serverPage, completed: false, lastModified: serverUpdatedAt },
        }), {
          status: 200,
          headers: { 'content-type': 'application/json', 'X-FK115-User-Id': 'u_s14f01' },
        });
      }
      if (u === '/api/v1/books/B_F01/pages') {
        return new Response(JSON.stringify(Array.from({ length: 40 }, (_, i) => ({ number: i + 1 }))), {
          status: 200,
          headers: { 'content-type': 'application/json', 'X-FK115-User-Id': 'u_s14f01' },
        });
      }
      if (u === '/api/v1/books/B_F01/read-progress' && init.method === 'PATCH') {
        const baseline = headers.get('X-FK115-Progress-Baseline-Updated-At') || '';
        const body = JSON.parse(String(init.body));
        if (!baseline || Date.parse(baseline) < Date.parse(serverUpdatedAt)) {
          patchResults.push({ page: body.page, baseline, stale: true });
          return new Response(null, { status: 204, headers: { 'X-FK115-Progress-Stale': '1', Date: serverUpdatedAt } });
        }
        serverPage = body.page;
        serverUpdatedAt = new Date(Date.parse(serverUpdatedAt) + 5000).toISOString();
        patchResults.push({ page: body.page, baseline, stale: false });
        return new Response(null, { status: 204, headers: { 'X-FK115-Progress-Updated-At': serverUpdatedAt } });
      }
      return new Response('{}', { status: 200, headers: { 'content-type': 'application/json' } });
    },
  });

  const { KomgaHostBridge } = loader.loadHost('KomgaHostBridge.ts');
  const { ProgressConflictController, compareSubsecondTimestamps } = loader.loadHost('ReaderProgressConflict.ts');

  await KomgaHostBridge.prepareEntry('S_F01', 'B_F01', undefined, false);
  const chId = Array.from(KomgaHostBridge.chaptersById.keys())[0];

  const makeAbortFaithfulProbe = () => {
    let resolveFn = null;
    let aborted = false;
    const probe = (signal) => new Promise((resolve, reject) => {
      if (signal.aborted) { aborted = true; reject(new DOMException('Aborted', 'AbortError')); return; }
      signal.addEventListener('abort', () => {
        aborted = true;
        reject(new DOMException('Aborted', 'AbortError'));
      }, { once: true });
      resolveFn = resolve;
    });
    return { probe, resolve: (v) => resolveFn(v), isAborted: () => aborted };
  };

  // Path A1: local page turn while probe in-flight must NOT abort; late response advances baseline -> PATCH passes CAS
  serverPage = 20;
  serverUpdatedAt = '2026-12-27T09:00:00.000Z';
  const ctrlA1 = new ProgressConflictController({
    onRemoteBaselineSync: (ts, bid, snap) => KomgaHostBridge.syncProgressClock(ts, bid, snap),
  });
  const pA1 = makeAbortFaithfulProbe();
  const waitA1 = ctrlA1.enterBook({
    bookId: 'B_F01',
    localPage: 5,
    totalPages: 40,
    localUpdatedAt: '2026-12-27T08:00:00.000Z',
    probe: pA1.probe,
  });
  ctrlA1.onLocalPageTurn(6);
  assert.equal(pA1.isAborted(), false);
  pA1.resolve({ page: 20, completed: false, updatedAt: serverUpdatedAt });
  const settledA1 = await waitA1;
  assert.equal(settledA1.phase, 'dismissed');
  assert.equal(settledA1.conflict, null);
  assert.equal(KomgaHostBridge.bookServerBaselines.get('B_F01'), '2026-12-27T09:00:00.000Z');
  assert.equal(compareSubsecondTimestamps(ctrlA1.clock.next(1_000).iso, serverUpdatedAt), 1);

  KomgaHostBridge.recordViewportPage(chId, 5, false); // page 6
  await KomgaHostBridge.flushAllProgressAndWait(500);
  assert.equal(patchResults.length, 1);
  assert.equal(patchResults[0].stale, false);

  // Path A2: dismiss() while probe in-flight must NOT abort; late response still advances baseline
  serverPage = 24;
  serverUpdatedAt = '2026-12-27T10:00:00.000Z';
  const ctrlA2 = new ProgressConflictController({
    onRemoteBaselineSync: (ts, bid, snap) => KomgaHostBridge.syncProgressClock(ts, bid, snap),
  });
  const pA2 = makeAbortFaithfulProbe();
  const waitA2 = ctrlA2.enterBook({
    bookId: 'B_F01',
    localPage: 6,
    totalPages: 40,
    localUpdatedAt: '2026-12-27T09:00:05.000Z',
    probe: pA2.probe,
  });
  ctrlA2.dismiss();
  assert.equal(pA2.isAborted(), false);
  pA2.resolve({ page: 24, completed: false, updatedAt: serverUpdatedAt });
  await waitA2;
  assert.equal(KomgaHostBridge.bookServerBaselines.get('B_F01'), '2026-12-27T10:00:00.000Z');

  // Path A3: dispose() DOES abort in-flight probe cleanly
  const ctrlA3 = new ProgressConflictController();
  const pA3 = makeAbortFaithfulProbe();
  const waitA3 = ctrlA3.enterBook({
    bookId: 'B_F01',
    localPage: 6,
    totalPages: 40,
    localUpdatedAt: '2026-12-27T10:00:00.000Z',
    probe: pA3.probe,
  });
  ctrlA3.dispose();
  await waitA3;
  assert.equal(pA3.isAborted(), true);

  // Path B: strictly newer remote on SAME page (localPage === remotePage) returns 'clean' AND advances baseline -> CAS succeeds
  serverPage = 6;
  serverUpdatedAt = '2026-12-27T11:00:00.000Z';
  const ctrlB = new ProgressConflictController({
    onRemoteBaselineSync: (ts, bid, snap) => KomgaHostBridge.syncProgressClock(ts, bid, snap),
  });
  const settledB = await ctrlB.enterBook({
    bookId: 'B_F01',
    localPage: 6,
    totalPages: 40,
    localUpdatedAt: '2026-12-27T10:00:00.000Z',
    probe: async () => ({ page: 6, completed: false, updatedAt: serverUpdatedAt }),
  });
  assert.equal(settledB.phase, 'clean');
  assert.equal(settledB.conflict, null);
  assert.equal(KomgaHostBridge.bookServerBaselines.get('B_F01'), '2026-12-27T11:00:00.000Z');
  assert.equal(compareSubsecondTimestamps(ctrlB.clock.next(1_000).iso, serverUpdatedAt), 1);

  KomgaHostBridge.recordViewportPage(chId, 6, false); // page 7
  await KomgaHostBridge.flushAllProgressAndWait(500);
  assert.equal(patchResults.length, 2);
  assert.equal(patchResults[1].stale, false);
  assert.equal(patchResults[1].baseline, '2026-12-27T11:00:00.000Z');
});

test('S14-F05(P2): handleJump resets jump suppression on landing so subsequent manual turn fires, and syncProgressClock updates localBookSnapshots.page', async () => {
  // 1. ReaderProgressConflictBanner handleJump -> landing on remotePage -> first manual turn fires onLocalPageTurn!
  const hookStates = [];
  const hookEffects = [];
  let hookCursor = 0;
  const ReactMock = {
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

  let chapterState = { currentChapter: { id: 42, pageCount: 40 }, isCurrentChapterReady: true };
  let pagesState = { currentPageIndex: 4, totalPages: 40 }; // page 5
  const openedPages = [];
  const syncCalls = [];
  const pageTurnCalls = [];
  let pendingProbeResolve = null;

  const loader = createReaderModuleLoader({
    moduleMocks: {
      react: { default: ReactMock, ...ReactMock },
      '@mui/material/Box': { default: 'Box' },
      '@mui/material/Button': { default: 'Button' },
      '@mui/material/Paper': { default: 'Paper' },
      '@mui/material/Stack': { default: 'Stack' },
      '@mui/material/Typography': { default: 'Typography' },
      '@/features/reader/services/ReaderControls.ts': {
        ReaderControls: { openPage: (idx) => openedPages.push(idx) },
      },
      '@/features/reader/stores/ReaderStore.ts': {
        useReaderChaptersStore: (k) => chapterState[k],
        useReaderPagesStore: (k) => pagesState[k],
      },
      '@/host/KomgaHostBridge.ts': {
        KomgaHostBridge: {
          isIncognito: () => false,
          getBookIdForChapter: () => 'B_JUMP',
          getBookProgressTimestamp: () => '2026-12-27T08:00:00.000Z',
          syncProgressClock: (ts, bid, snap) => syncCalls.push({ ts, bid, snap }),
          setLivePage: () => {},
          probeRemoteBookProgress: () => new Promise((resolve) => { pendingProbeResolve = resolve; }),
        },
      },
      '@/host/useReaderHostI18n.ts': {
        useReaderHostI18n: () => ({ rt: (k, v) => (v ? k.replace('{page}', String(v.page)) : k) }),
      },
    },
  });

  const conflictMod = loader.loadHost('ReaderProgressConflict.ts');
  const origOnTurn = conflictMod.ProgressConflictController.prototype.onLocalPageTurn;
  conflictMod.ProgressConflictController.prototype.onLocalPageTurn = function (p) {
    pageTurnCalls.push(p);
    return origOnTurn.call(this, p);
  };

  const { ReaderProgressConflictBanner } = loader.loadHost('ReaderProgressConflictBanner.tsx');
  const renderBanner = () => {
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
  };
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

  renderBanner();
  pendingProbeResolve({ page: 18, completed: false, updatedAt: '2026-12-27T09:00:00.000Z' });
  await new Promise((r) => setImmediate(r));
  const tree = renderBanner();
  const jumpBtn = findNode(tree, (n) => n.props?.['data-progress-conflict-action'] === 'jump');
  assert.ok(jumpBtn);

  // Click Jump -> jumps to page 18 (index 17) and passes snapshot { page: 18, completed: false }
  jumpBtn.props.onClick({ stopPropagation() {} });
  assert.deepEqual(openedPages, [17]);
  assert.ok(syncCalls.some((c) => c.bid === 'B_JUMP' && c.snap?.page === 18));

  // Landing on page 18 (index 17) MUST consume jump suppression cleanly (no spurious onLocalPageTurn)
  pagesState = { currentPageIndex: 17, totalPages: 40 };
  renderBanner();
  assert.deepEqual(pageTurnCalls, []);

  // User's VERY FIRST manual page turn after jump (page 18 -> 19) MUST NOT be swallowed!
  pagesState = { currentPageIndex: 18, totalPages: 40 };
  renderBanner();
  assert.deepEqual(pageTurnCalls, [19], 'first manual page turn after jump must invoke onLocalPageTurn(19)');

  // 2. KomgaHostBridge.syncProgressClock updates localBookSnapshots.page both in memory and persisted LocalBookSnapshotStore
  const bridgeLoader = createReaderModuleLoader({
    fetch: async (url) => {
      const u = String(url);
      if (u === '/api/v2/users/me') {
        return new Response(JSON.stringify({ id: 'u_jump' }), {
          status: 200,
          headers: { 'content-type': 'application/json', 'X-FK115-User-Id': 'u_jump' },
        });
      }
      if (u === '/admin/api/me') {
        return new Response(JSON.stringify({ user: { id: 'u_jump' }, preferences: { lowBandwidthMode: false, lowBandwidthPolicy: 'off', lowBandwidthEffective: false } }), {
          status: 200,
          headers: { 'content-type': 'application/json' },
        });
      }
      if (u === '/api/v1/client-settings/user/list') {
        return new Response('{}', { status: 200, headers: { 'content-type': 'application/json', 'X-FK115-User-Id': 'u_jump' } });
      }
      if (u === '/api/v1/series/S_JUMP') {
        return new Response(JSON.stringify({ id: 'S_JUMP', name: 'Jump', booksCount: 1 }), {
          status: 200,
          headers: { 'content-type': 'application/json', 'X-FK115-User-Id': 'u_jump' },
        });
      }
      if (u === '/api/v1/books/B_JUMP') {
        return new Response(JSON.stringify({
          id: 'B_JUMP',
          seriesId: 'S_JUMP',
          name: 'V1',
          media: { pagesCount: 40 },
          readProgress: { page: 5, completed: false, lastModified: '2026-12-27T08:00:00.000Z' },
        }), {
          status: 200,
          headers: { 'content-type': 'application/json', 'X-FK115-User-Id': 'u_jump' },
        });
      }
      if (u === '/api/v1/books/B_JUMP/pages') {
        return new Response(JSON.stringify(Array.from({ length: 40 }, (_, i) => ({ number: i + 1 }))), {
          status: 200,
          headers: { 'content-type': 'application/json', 'X-FK115-User-Id': 'u_jump' },
        });
      }
      return new Response('{}', { status: 200, headers: { 'content-type': 'application/json' } });
    },
  });
  const { KomgaHostBridge } = bridgeLoader.loadHost('KomgaHostBridge.ts');
  await KomgaHostBridge.prepareEntry('S_JUMP', 'B_JUMP', undefined, false);
  assert.equal(KomgaHostBridge.getLocalBookSnapshot('B_JUMP').page, 5);

  KomgaHostBridge.syncProgressClock('2026-12-27T09:00:00.000Z', 'B_JUMP', { page: 18, completed: false });
  const updatedSnap = KomgaHostBridge.getLocalBookSnapshot('B_JUMP');
  assert.equal(updatedSnap.page, 18, 'syncProgressClock must update localBookSnapshots.page on jump');
  assert.equal(updatedSnap.updatedAt, '2026-12-27T09:00:00.000Z');
});
