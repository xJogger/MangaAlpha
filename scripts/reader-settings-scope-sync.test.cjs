'use strict';

const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const test = require('node:test');
const vm = require('node:vm');
const {
  repo,
  bridgeScript,
  globalSetting,
  seriesSetting,
  pendingKey,
  readerBrowser,
  readerNavHarness,
  readerWithActiveBook,
} = require('./helpers/reader-settings-test-helpers.cjs');

// ---------------------------------------------------------------------------
// 1. Metadata Scope Persistence, Tombstones & Foreground Refresh Sync
// ---------------------------------------------------------------------------

test('failed reader PATCH retains per-user edits and tombstones through a reload and reconnect', { timeout: 3000 }, async () => {
  const { openReader, server, storage } = readerBrowser();
  server.remote = {
    [globalSetting]: { keep: 'server', remove: 'old' },
    [seriesSetting]: { remove: 'old', unrelated: 'server' },
  };
  const { bridge } = openReader();
  server.rejectPatches = true;
  await bridge.executeOperation('UPDATE_GLOBAL_METADATA', {
    hasUpdates: true, updateInput: { metas: [{ key: 'local', value: 'edited' }] },
    hasPostUpdateDeletions: true, postUpdateDeleteInput: { keys: ['remove'] },
  });
  const id = bridge.getOrCreateMangaId('example');
  await bridge.executeOperation('UPDATE_MANGA_METADATA', {
    hasUpdates: true, updateInput: { metas: [{ mangaId: id, key: 'local', value: 'edited' }] },
    hasPostUpdateDeletions: true, postUpdateDeleteInput: { mangaId: id, keys: ['remove'] },
  });
  assert.deepEqual(JSON.parse(storage.get(pendingKey)), {
    [globalSetting]: { local: 'edited', remove: null },
    [seriesSetting]: { local: 'edited', remove: null },
  });
  assert.equal(server.remote[seriesSetting].remove, 'old');
  server.remote[globalSetting].keep = 'changed on another device';
  server.remote[seriesSetting].unrelated = 'changed on another device';

  const reopened = openReader();
  const settings = await reopened.bridge.executeOperation('GET_GLOBAL_METADATAS', {});
  assert.equal(settings.metas.nodes.find(({ key }) => key === 'local')?.value, 'edited');
  assert.equal(settings.metas.nodes.some(({ key }) => key === 'remove'), false);

  server.rejectPatches = false;
  await reopened.reconnect();
  assert.deepEqual(JSON.parse(storage.get(pendingKey)), {});
  assert.deepEqual(server.remote, {
    [globalSetting]: { keep: 'changed on another device', local: 'edited' },
    [seriesSetting]: { unrelated: 'changed on another device', local: 'edited' },
  });
});

test('foreground refresh clears remote deletions from an already-open reader cache', { timeout: 3000 }, async () => {
  const { openReader, server, storage } = readerBrowser();
  server.remote = {
    [globalSetting]: { remove: 'global', keep: 'global' },
    [seriesSetting]: { remove: 'series' },
  };
  const reader = openReader();
  await reader.bridge.executeOperation('GET_GLOBAL_METADATAS', {});
  const seriesCache = 'fk115_reader_series_meta_v2:u:reader:example';
  storage.set(seriesCache, JSON.stringify({ ...JSON.parse(storage.get(seriesCache)), fk115_local: '1' }));
  const otherUser = 'fk115_reader_series_meta_v2:u:another:example';
  storage.set(otherUser, '{"remove":"another user"}');
  delete server.remote[globalSetting].remove;
  delete server.remote[seriesSetting];

  await reader.foreground();
  const result = await reader.bridge.executeOperation('GET_GLOBAL_METADATA', { key: 'remove' });
  assert.equal(result.meta, null);
  assert.deepEqual(JSON.parse(storage.get(seriesCache)), { fk115_local: '1' });
  assert.deepEqual(JSON.parse(storage.get(otherUser)), { remove: 'another user' });
  assert.equal(server.requests.some(({ method }) => method === 'PATCH'), false);
});

test('foreground sync compares applied metadata independent of JSON key order and shared storage', async () => {
  const { openReader, server, storage } = readerBrowser();
  const storageKey = 'fk115_reader_global_meta_v2:u:reader';
  server.remote = { [globalSetting]: { first: 'one', second: 'two' } };
  const { bridge } = openReader();
  await bridge.executeOperation('GET_GLOBAL_METADATAS', {});

  const changed = [];
  bridge.onReaderMetadataRefreshed = (globalKeys) => changed.push(...globalKeys);
  server.remote[globalSetting] = { second: 'two', first: 'one' };
  await bridge.refreshReaderMetadata();
  assert.deepEqual(changed, []);

  server.remote[globalSetting].second = 'updated';
  storage.set(storageKey, JSON.stringify(server.remote[globalSetting]));
  await bridge.refreshReaderMetadata();
  assert.deepEqual(changed, ['second']);
});

test('reader metadata mutation results preserve unrelated fields refreshed during the edit', async () => {
  const { openReader, server } = readerBrowser();
  server.remote = {
    [globalSetting]: { other: 'original' },
    [seriesSetting]: { other: 'original' },
  };
  const { bridge } = openReader();
  await bridge.executeOperation('GET_GLOBAL_METADATAS', {});
  const mangaId = bridge.getOrCreateMangaId('example');

  server.remote[globalSetting].other = 'remote global edit';
  const global = await bridge.executeOperation('UPDATE_GLOBAL_METADATA', {
    hasUpdates: true, updateInput: { metas: [{ key: 'local', value: 'global edit' }] },
  });
  assert.equal(global.updatedMeta.metas.find(({ key }) => key === 'other')?.value, 'remote global edit');

  server.remote[seriesSetting].other = 'remote series edit';
  const series = await bridge.executeOperation('UPDATE_MANGA_METADATA', {
    hasUpdates: true, updateInput: { metas: [{ mangaId, key: 'local', value: 'series edit' }] },
  });
  assert.equal(series.updatedMeta.metas.find(({ key }) => key === 'other')?.value, 'remote series edit');
});

// ---------------------------------------------------------------------------
// 2. Progress Flush, Beacon/Keepalive, Offline Guard & Pending Progress Queue
// ---------------------------------------------------------------------------

test('reader exit waits for the in-flight progress write and records the return hint', async () => {
  let releaseProgress;
  let progressStarted;
  const started = new Promise((resolve) => { progressStarted = resolve; });
  const harness = readerWithActiveBook({
    referrer: 'https://alpha.test/series/S1',
    historyLength: 3,
    fetch: (url) => {
      if (url === '/admin/api/me') return Promise.resolve(new Response(null, { status: 503 }));
      progressStarted();
      return new Promise((resolve) => {
        releaseProgress = () => resolve(new Response(null, { status: 204 }));
      });
    },
  });
  harness.bridge.recordViewportPage(7, 2, false);
  const exiting = harness.bridge.exitToPrevious('S1');
  await started;
  assert.deepEqual(harness.historyCalls, [], 'navigation waits for progress');
  assert.equal(harness.storage.has('fk115_web_reader_return_v1'), false, 'the hint is written only after the flush');
  releaseProgress();
  await exiting;
  assert.deepEqual(harness.historyCalls, [-1]);
  const hint = JSON.parse(harness.storage.get('fk115_web_reader_return_v1'));
  assert.equal(hint.userId, 'reader');
  assert.equal(hint.seriesId, 'S1');
  assert.equal(hint.bookId, 'B1');
  assert.equal(hint.syncPending, false);
  assert.deepEqual(hint.progress, [{ bookId: 'B1', page: 3, total: 10, completed: false }]);
});

test('progress flush waits at most the configured timeout', async () => {
  const harness = readerWithActiveBook({
    fetch: (url) => (url === '/admin/api/me'
      ? Promise.resolve(new Response(null, { status: 503 }))
      : new Promise(() => {})),
  });
  harness.bridge.recordViewportPage(7, 1, false);
  const startedAt = Date.now();
  await harness.bridge.flushAllProgressAndWait(25);
  assert.ok(Date.now() - startedAt < 1000);
});

test('reader exit waits for the newest queued write instead of only the in-flight one', async () => {
  const progressRequests = [];
  let releaseFirst;
  const harness = readerWithActiveBook({
    fetch: (url) => {
      if (url === '/admin/api/me') return Promise.resolve(new Response(null, { status: 503 }));
      progressRequests.push(url);
      if (progressRequests.length === 1) {
        return new Promise((resolve) => {
          releaseFirst = () => resolve(new Response(null, { status: 204 }));
        });
      }
      return Promise.resolve(new Response(null, { status: 204 }));
    },
  });
  harness.bridge.recordViewportPage(7, 4, false); // page 5, still debounced
  harness.bridge.flushAllProgress(false); // page 5 is now in flight
  harness.bridge.recordViewportPage(7, 9, false); // page 10 becomes the newest queued write
  const waited = harness.bridge.flushAllProgressAndWait(400);
  releaseFirst();
  const timedOut = await waited;
  assert.equal(timedOut, false);
  assert.equal(progressRequests.length, 2, 'the exit waits for page 10 as well as page 5');
});

test('reader exit marks the return hint as sync pending when the progress flush times out', async () => {
  const harness = readerWithActiveBook({
    referrer: 'https://alpha.test/series/S1',
    historyLength: 3,
    fetch: (url) => (url === '/admin/api/me'
      ? Promise.resolve(new Response(null, { status: 503 }))
      : new Promise(() => {})),
  });
  harness.bridge.recordViewportPage(7, 4, false);
  const startedAt = Date.now();
  await harness.bridge.exitToPrevious('S1');
  assert.ok(Date.now() - startedAt >= 350, 'the writer gets its bounded grace period');
  const hint = JSON.parse(harness.storage.get('fk115_web_reader_return_v1'));
  assert.equal(hint.syncPending, true);
  assert.deepEqual(harness.historyCalls, [-1]);
});

test('reader exit does not wait for the full timeout when progress writes fail immediately', async () => {
  const harness = readerWithActiveBook({
    fetch: (url) => (url === '/admin/api/me'
      ? Promise.resolve(new Response(null, { status: 503 }))
      : Promise.reject(new Error('offline'))),
  });
  harness.bridge.recordViewportPage(7, 4, false);
  harness.bridge.flushAllProgress(false);
  const startedAt = Date.now();
  const timedOut = await harness.bridge.flushAllProgressAndWait(400);
  assert.equal(timedOut, true, 'unconfirmed progress stays queued for the unload retry');
  assert.ok(Date.now() - startedAt < 250, 'a failed write resolves the waiter instead of lingering');
});

test('reader exit marks the hint when the latest PATCH fails and pagehide retries it', async () => {
  let progressCalls = 0;
  const harness = readerWithActiveBook({
    referrer: 'https://alpha.test/series/S1',
    historyLength: 3,
    fetch: (url) => {
      if (url === '/admin/api/me') return Promise.resolve(new Response(null, { status: 503 }));
      if (url.endsWith('/read-progress')) {
        progressCalls += 1;
        return Promise.resolve(new Response(null, { status: progressCalls === 1 ? 503 : 204 }));
      }
      return Promise.resolve(new Response(null, { status: 503 }));
    },
  });
  harness.bridge.recordViewportPage(7, 4, false);
  const startedAt = Date.now();
  await harness.bridge.exitToPrevious('S1');
  assert.ok(Date.now() - startedAt < 250, 'the failed PATCH does not hold the exit for the full grace period');
  const hint = JSON.parse(harness.storage.get('fk115_web_reader_return_v1'));
  assert.equal(hint.syncPending, true);
  assert.equal(progressCalls, 1);

  harness.window.dispatchEvent(new Event('pagehide'));
  await new Promise((resolve) => setImmediate(resolve));
  assert.equal(progressCalls, 2, 'pagehide retries the unconfirmed progress with keepalive');
  assert.equal(JSON.parse(harness.storage.get('fk115_web_reader_return_v1')).syncPending, true);
});

test('direct pagehide with pending progress writes syncPending before unloading', async () => {
  let progressCalls = 0;
  const harness = readerWithActiveBook({
    fetch: (url) => {
      if (url === '/admin/api/me') return Promise.resolve(new Response(null, { status: 503 }));
      if (url.endsWith('/read-progress')) {
        progressCalls += 1;
        return Promise.resolve(new Response(null, { status: 204 }));
      }
      return Promise.resolve(new Response(null, { status: 503 }));
    },
  });
  harness.bridge.recordViewportPage(7, 4, false);
  harness.window.dispatchEvent(new Event('pagehide'));
  const hint = JSON.parse(harness.storage.get('fk115_web_reader_return_v1'));
  assert.equal(hint.syncPending, true, 'browser Back without exitToPrevious still tells the shelf to recheck');
  await new Promise((resolve) => setImmediate(resolve));
  assert.equal(progressCalls, 1, 'pagehide flushes the queued progress immediately');
});

test('Pro-Test-3: pagehide prefers navigator.sendBeacon to /read-progress/beacon?u=<uid> and falls back to keepalive fetch on false', async () => {
  const beacons = [];
  let fetchCalls = 0;
  let acceptBeacon = true;
  const harness = readerWithActiveBook({
    pathname: '/subpath/reader/series/S1/book/B1',
    navigator: {
      sendBeacon: (url, blob) => {
        beacons.push({ url, blob });
        return acceptBeacon;
      },
    },
    fetch: (url) => {
      if (url === '/admin/api/me') return Promise.resolve(new Response(null, { status: 503 }));
      if (url.endsWith('/read-progress')) {
        fetchCalls += 1;
        return Promise.resolve(new Response(null, { status: 204 }));
      }
      return Promise.resolve(new Response(null, { status: 503 }));
    },
  });

  // 1. pagehide sends beacon with subpath prefix, ?u=<uid>, and monotonic writerId/sequence JSON.
  harness.bridge.recordViewportPage(7, 4, false);
  harness.window.dispatchEvent(new Event('pagehide'));
  await new Promise((resolve) => setImmediate(resolve));
  assert.equal(beacons.length, 1);
  assert.equal(fetchCalls, 0, 'successful sendBeacon must not duplicate a fetch on pagehide');
  assert.equal(beacons[0].url, '/subpath/api/v1/books/B1/read-progress/beacon?u=reader');
  assert.equal(beacons[0].blob.type, 'application/json');
  const payload = JSON.parse(await beacons[0].blob.text());
  assert.equal(payload.page, 5);
  assert.equal(payload.completed, false);
  assert.match(payload.writerId, /^[a-f0-9]{32}$/);
  assert.ok(Number.isSafeInteger(payload.sequence) && payload.sequence >= 1);
  const queuedAfterBeacon = JSON.parse(
    harness.localStorageStore.get('fk115_reader_pending_progress_v1:reader') || '{}',
  );
  assert.equal(queuedAfterBeacon.B1?.page, 5);
  assert.ok(
    Number(queuedAfterBeacon.B1?.beaconQueuedAt) > 0,
    'accepted sendBeacon stamps beaconQueuedAt instead of deleting localStorage draft immediately (Road-2 / Rev44-P1-4)',
  );

  // 2. When sendBeacon returns false, pagehide falls back cleanly to keepalive fetch PATCH.
  acceptBeacon = false;
  harness.bridge.recordViewportPage(7, 6, false);
  harness.window.dispatchEvent(new Event('pagehide'));
  await new Promise((resolve) => setImmediate(resolve));
  assert.equal(beacons.length, 2);
  assert.equal(fetchCalls, 1, 'sendBeacon returning false must fall back to keepalive fetch');
});

test('Pro-Test-3 offline guard: navigator.onLine === false still sends beacon for LAN/loopback but retains localStorage pending progress', async () => {
  const beacons = [];
  let fetchCalls = 0;
  const nav = {
    onLine: false,
    sendBeacon: (url, blob) => {
      beacons.push({ url, blob });
      return true;
    },
  };
  const harness = readerWithActiveBook({
    navigator: nav,
    fetch: (url) => {
      if (url === '/admin/api/me') return Promise.resolve(new Response(null, { status: 503 }));
      if (url.endsWith('/read-progress')) {
        fetchCalls += 1;
        return Promise.resolve(new Response(null, { status: 204 }));
      }
      return Promise.resolve(new Response(null, { status: 503 }));
    },
  });

  // 1. Offline (airplane mode or loopback-only): sendBeacon still fires, but localStorage retains pending record.
  harness.bridge.recordViewportPage(7, 4, false);
  harness.window.dispatchEvent(new Event('pagehide'));
  await new Promise((resolve) => setImmediate(resolve));
  assert.equal(beacons.length, 1, 'sendBeacon must still fire when navigator.onLine === false for LAN/loopback');
  assert.equal(fetchCalls, 0);
  const retainedRaw = harness.localStorageStore.get('fk115_reader_pending_progress_v1:reader');
  assert.ok(retainedRaw, 'offline sendBeacon must NOT prematurely wipe localStorage pending progress');
  const retained = JSON.parse(retainedRaw);
  assert.equal(retained.B1.page, 5);

  // 2. Online (navigator.onLine === true): sendBeacon retains draft with updated page & beaconQueuedAt grace marker.
  nav.onLine = true;
  harness.bridge.recordViewportPage(7, 6, false);
  harness.window.dispatchEvent(new Event('pagehide'));
  await new Promise((resolve) => setImmediate(resolve));
  assert.equal(beacons.length, 2);
  const onlineQueued = JSON.parse(
    harness.localStorageStore.get('fk115_reader_pending_progress_v1:reader') || '{}',
  );
  assert.equal(onlineQueued.B1?.page, 7);
  assert.ok(
    Number(onlineQueued.B1?.beaconQueuedAt) > 0,
    'online sendBeacon stamps beaconQueuedAt so failed 502/409 beacon never drops the last page',
  );
});

test('Pro-Test-3 superseded inFlight: pagehide beacon clears & aborts older inFlight PATCH and prevents old page resurrection', async () => {
  const beacons = [];
  const patchRequests = [];
  let rejectOldPatch;
  const nav = {
    onLine: false,
    sendBeacon: (url, blob) => {
      beacons.push({ url, blob });
      return true;
    },
  };
  const harness = readerWithActiveBook({
    navigator: nav,
    fetch: (url, init) => {
      if (url === '/admin/api/me') return Promise.resolve(new Response(null, { status: 503 }));
      if (url.endsWith('/read-progress')) {
        patchRequests.push({ url, init, body: init?.body ? JSON.parse(init.body) : null });
        if (patchRequests.length === 1) {
          return new Promise((_resolve, reject) => {
            rejectOldPatch = reject;
          });
        }
        return Promise.resolve(new Response(null, { status: 204 }));
      }
      return Promise.resolve(new Response(null, { status: 503 }));
    },
  });

  // 1. Start an older PATCH for page 2 (inFlight), then queue a newer pending page 5.
  harness.bridge.recordViewportPage(7, 1, false);
  harness.bridge.flushAllProgress(false);
  assert.equal(patchRequests.length, 1);
  assert.equal(patchRequests[0].body.page, 2);
  const firstSignal = patchRequests[0].init.signal;
  assert.ok(firstSignal && !firstSignal.aborted, 'first PATCH must start with active AbortSignal');

  harness.bridge.recordViewportPage(7, 4, false);

  // Register a drain waiter via flushAllProgressAndWait-like check before pagehide.
  let drained = false;
  const writeEntry = harness.bridge.progressWrites.get('B1');
  assert.ok(writeEntry);
  writeEntry.drainWaiters = new Set([() => { drained = true; }]);

  // 2. pagehide sends beacon for page 5, clears & aborts older page 2 inFlight, and notifies drain waiters.
  harness.window.dispatchEvent(new Event('pagehide'));
  assert.equal(beacons.length, 1);
  const beaconBody = JSON.parse(await beacons[0].blob.text());
  assert.equal(beaconBody.page, 5);
  assert.equal(firstSignal.aborted, true, 'older superseded inFlight PATCH must be aborted');
  assert.equal(drained, true, 'drainWaiters must be notified after beacon takes over');
  assert.equal(harness.bridge.progressWrites.has('B1'), false, 'book write state must be cleared from progressWrites');

  // 3. Old page 2 PATCH now rejects -> MUST NOT resurrect page 2 into write.pending or localStorage!
  rejectOldPatch(new Error('Aborted older PATCH'));
  await new Promise((resolve) => setImmediate(resolve));
  assert.equal(harness.bridge.progressWrites.has('B1'), false, 'failed old PATCH must not resurrect write state');
  const stored = JSON.parse(harness.localStorageStore.get('fk115_reader_pending_progress_v1:reader'));
  assert.equal(stored.B1.page, 5, 'localStorage must still hold page 5, never resurrected page 2');

  // Subsequent flush must not issue a stale page 2 PATCH.
  harness.bridge.flushAllProgress(false);
  await new Promise((resolve) => setImmediate(resolve));
  assert.equal(patchRequests.length, 1, 'no stale page 2 PATCH may be re-emitted after failure');

  // 4. Same-sequence inFlight (no newer write.pending): pagehide beacon clears inFlight without aborting same-sequence controller.
  let resolveSameSeq;
  const hSame = readerWithActiveBook({
    navigator: {
      onLine: true,
      sendBeacon: (url, blob) => {
        beacons.push({ url, blob });
        return true;
      },
    },
    fetch: (url, init) => {
      if (url === '/admin/api/me') return Promise.resolve(new Response(null, { status: 503 }));
      if (url.endsWith('/read-progress')) {
        patchRequests.push({ url, init, body: init?.body ? JSON.parse(init.body) : null });
        return new Promise((resolve) => { resolveSameSeq = resolve; });
      }
      return Promise.resolve(new Response(null, { status: 503 }));
    },
  });
  hSame.bridge.recordViewportPage(7, 3, false);
  hSame.bridge.flushAllProgress(false);
  const sameSignal = patchRequests[patchRequests.length - 1].init.signal;
  assert.ok(sameSignal && !sameSignal.aborted);
  hSame.window.dispatchEvent(new Event('pagehide'));
  assert.equal(sameSignal.aborted, false, 'same-sequence inFlight PATCH must not be aborted');
  assert.equal(hSame.bridge.progressWrites.has('B1'), false);
  resolveSameSeq(new Response(null, { status: 204 }));
  await new Promise((resolve) => setImmediate(resolve));
});

test('incognito readers never persist a return hint', async () => {
  const harness = readerWithActiveBook({
    search: '?incognito=1',
    referrer: 'https://alpha.test/series/S1',
    historyLength: 3,
  });
  harness.storage.set('fk115_web_reader_return_v1', JSON.stringify({ userId: 'reader', seriesId: 'S1' }));
  await harness.bridge.exitToPrevious('S1');
  assert.equal(harness.storage.has('fk115_web_reader_return_v1'), false);
  assert.deepEqual(harness.historyCalls, [-1]);
});

test('pagehide does not rewrite the return hint after a scripted exit', async () => {
  const harness = readerWithActiveBook({ referrer: 'https://alpha.test/series/S1', historyLength: 3 });
  await harness.bridge.exitToPrevious('S1');
  const hintWrites = () => harness.storageSets.filter((key) => key === 'fk115_web_reader_return_v1').length;
  assert.equal(hintWrites(), 1);
  harness.window.dispatchEvent(new Event('pagehide'));
  assert.equal(hintWrites(), 1, 'pagehide must not overwrite the hint written by exit');
});

test('reader pre-writes per-user localStorage pending progress before PATCH starts and removes only matching 2xx', async () => {
  let resolvePatch;
  let patchStarted = false;
  let preWriteSnapshot = null;
  let hRef;
  hRef = readerWithActiveBook({
    fetch: async (url) => {
      if (url === '/api/v1/books/B1/read-progress') {
        patchStarted = true;
        preWriteSnapshot = hRef.localStorageStore.get('fk115_reader_pending_progress_v1:reader') || null;
        return new Promise((resolve) => { resolvePatch = resolve; });
      }
      return new Response(null, { status: 503 });
    },
  });

  hRef.bridge.recordViewportPage(7, 3, false);
  hRef.bridge.flushAllProgress(true);
  assert.equal(patchStarted, true);
  assert.ok(preWriteSnapshot, 'localStorage pending record must exist BEFORE PATCH resolves');
  const parsedBefore = JSON.parse(preWriteSnapshot);
  assert.equal(parsedBefore.B1.bookId, 'B1');
  assert.equal(parsedBefore.B1.seriesId, 'S1');
  assert.equal(parsedBefore.B1.page, 4);
  assert.equal(parsedBefore.B1.totalPages, 10);
  assert.equal(parsedBefore.B1.completed, false);
  const firstReq = hRef.fetchRequests.find((r) => r.url === '/api/v1/books/B1/read-progress');
  assert.equal(firstReq.init.method, 'PATCH');
  assert.equal(firstReq.init.keepalive, true);
  assert.equal(
    firstReq.init.headers.get('X-FK115-Progress-Order'),
    `${parsedBefore.B1.writerId}:${parsedBefore.B1.sequence}`,
  );

  // Supersede with a higher sequence in localStorage before the old 2xx settles:
  // resolving the older PATCH must NOT clobber the newer sequence.
  const superseded = {
    B1: {
      ...parsedBefore.B1,
      page: 8,
      sequence: parsedBefore.B1.sequence + 10,
    },
  };
  hRef.localStorageStore.set('fk115_reader_pending_progress_v1:reader', JSON.stringify(superseded));
  resolvePatch(new Response(null, { status: 204 }));
  await new Promise((r) => setTimeout(r, 20));
  const afterStaleAck = JSON.parse(hRef.localStorageStore.get('fk115_reader_pending_progress_v1:reader'));
  assert.equal(afterStaleAck.B1.page, 8, 'older 2xx must preserve newer local pending record');

  // Matching sequence resolves 2xx -> record removed cleanly.
  let resolveSecond;
  const hClean = readerWithActiveBook({
    fetch: async (url) => {
      if (url === '/api/v1/books/B1/read-progress') {
        return new Promise((resolve) => { resolveSecond = resolve; });
      }
      return new Response(null, { status: 503 });
    },
  });
  hClean.bridge.recordViewportPage(7, 4, false);
  hClean.bridge.flushAllProgress(true);
  assert.equal(hClean.localStorageStore.has('fk115_reader_pending_progress_v1:reader'), true);
  resolveSecond(new Response(null, { status: 204 }));
  await new Promise((r) => setTimeout(r, 20));
  assert.equal(hClean.localStorageStore.has('fk115_reader_pending_progress_v1:reader'), false);
});

test('reader retains per-user localStorage pending progress on 503/network error and caps at 50 entries', async () => {
  const h = readerNavHarness({
    fetch: async () => new Response(null, { status: 503 }),
  });
  h.bridge.currentUserId = 'reader';
  h.bridge.activeSeriesId = 'S1';

  for (let i = 1; i <= 55; i += 1) {
    const chId = 100 + i;
    const bookId = `B${String(i).padStart(2, '0')}`;
    h.bridge.chaptersById.set(chId, {
      chapterId: chId,
      mangaId: 1,
      seriesId: 'S1',
      bookId,
      sourceOrder: i,
      chapterNumber: i,
      name: `Vol ${i}`,
      uploadDate: '0',
      pageCount: 10,
      sizeBytes: 1024,
      isRead: false,
      lastPageRead: 0,
      isBookmarked: false,
    });
    h.bridge.recordViewportPage(chId, 2, false);
  }
  h.bridge.flushAllProgress(true);
  await new Promise((r) => setTimeout(r, 40));

  const saved = JSON.parse(h.localStorageStore.get('fk115_reader_pending_progress_v1:reader') || '{}');
  const keys = Object.keys(saved);
  assert.equal(keys.length, 50, 'pending progress map must cap at 50 newest entries');
  assert.equal(saved.B01, undefined, 'oldest entries must be evicted');
  assert.equal(saved.B05, undefined);
  assert.equal(saved.B55.page, 3, 'newest entry retained after 503');
});

test('incognito readers never write pending progress or hints to localStorage or sessionStorage', async () => {
  const h = readerWithActiveBook({
    search: '?incognito=1',
    referrer: 'https://alpha.test/series/S1',
    historyLength: 3,
    fetch: async () => new Response(null, { status: 503 }),
  });
  h.bridge.recordViewportPage(7, 4, true);
  h.bridge.flushAllProgress(true);
  await h.bridge.exitToPrevious('S1');
  await new Promise((r) => setTimeout(r, 20));

  assert.equal(h.localStorageStore.size, 0, 'incognito must not touch localStorage');
  for (const key of h.storage.keys()) {
    assert.equal(key.startsWith('fk115_reader_pending_progress_v1'), false);
    assert.equal(key.startsWith('fk115_reader_progress_writer_v1'), false);
    assert.notEqual(key, 'fk115_web_reader_return_v1');
  }
});

test('prepareEntry defers previous and next neighbor requests until after /pages settles (Q2A)', async () => {
  let resolvePages;
  const pagesGate = new Promise((resolve) => { resolvePages = resolve; });
  const hHeaders = { 'X-FK115-User-Id': 'reader' };
  const h = readerNavHarness({
    referrer: 'https://alpha.test/series/S1',
    historyLength: 2,
    fetch: async (url) => {
      if (url === '/api/v2/users/me') {
        return Response.json({ id: 'reader', username: 'reader' }, { headers: hHeaders });
      }
      if (url === '/api/v1/client-settings/user/list') {
        return Response.json({}, { headers: hHeaders });
      }
      if (url === '/api/v1/series/S1') {
        return Response.json({ id: 'S1', name: 'Series', booksCount: 3, metadata: { title: 'Series' } }, { headers: hHeaders });
      }
      if (url === '/api/v1/books/B2') {
        return Response.json({
          id: 'B2',
          seriesId: 'S1',
          name: 'Vol 2',
          readerSourceOrder: 2,
          media: { pagesCount: 10 },
          metadata: { title: 'Vol 2' },
        }, { headers: hHeaders });
      }
      if (url === '/api/v1/books/B2/pages') {
        return pagesGate;
      }
      if (url === '/api/v1/books/B2/previous' || url === '/api/v1/books/B2/next') {
        return new Response(null, { status: 404, headers: hHeaders });
      }
      if (url.startsWith('/api/v1/series/S1/books?')) {
        return Response.json({ content: [{ id: 'B2', seriesId: 'S1', name: 'Vol 2', media: { pagesCount: 10 }, metadata: {} }], totalElements: 1 }, { headers: hHeaders });
      }
      return Response.json({}, { headers: hHeaders });
    },
  });

  const entry = await h.bridge.prepareEntry('S1', 'B2', 1, false);
  assert.ok(entry.mangaId > 0);
  await new Promise((r) => setTimeout(r, 15));
  assert.equal(h.fetchUrls.includes('/api/v1/books/B2/pages'), true, '/pages must start immediately');
  assert.equal(h.fetchUrls.includes('/api/v1/books/B2/previous'), false, '/previous must wait for /pages');
  assert.equal(h.fetchUrls.includes('/api/v1/books/B2/next'), false, '/next must wait for /pages');

  resolvePages(Response.json([{ number: 1 }, { number: 2 }], { headers: hHeaders }));
  await new Promise((r) => setTimeout(r, 30));
  assert.equal(h.fetchUrls.includes('/api/v1/books/B2/previous'), true, '/previous starts once /pages settles');
  assert.equal(h.fetchUrls.includes('/api/v1/books/B2/next'), true, '/next starts once /pages settles');
});

test('non-unloading flush persists newer pending page to localStorage while older PATCH is in flight', async () => {
  let resolveFirst;
  let patchCount = 0;
  const h = readerWithActiveBook({
    fetch: async (url) => {
      if (url === '/api/v1/books/B1/read-progress') {
        patchCount += 1;
        if (patchCount === 1) {
          return new Promise((resolve) => { resolveFirst = resolve; });
        }
        return new Response(null, { status: 204 });
      }
      return new Response(null, { status: 503 });
    },
  });

  h.bridge.recordViewportPage(7, 1, false);
  h.bridge.flushAllProgress(false);
  assert.equal(patchCount, 1);

  h.bridge.recordViewportPage(7, 5, false);
  h.bridge.flushAllProgress(false);
  const persisted = JSON.parse(h.localStorageStore.get('fk115_reader_pending_progress_v1:reader') || '{}');
  assert.equal(persisted.B1.page, 6, 'newer queued page must be persisted even while older PATCH is in flight');

  resolveFirst(new Response(null, { status: 204 }));
  await new Promise((r) => setTimeout(r, 30));
  assert.equal(patchCount, 2);
  assert.equal(h.localStorageStore.has('fk115_reader_pending_progress_v1:reader'), false);
});

// ---------------------------------------------------------------------------
// 3. Server Baseline CAS, NAS Clock Skew, Legacy Flush & RawLocalStorage Facade
// ---------------------------------------------------------------------------

test('KomgaHostBridge P1-1: records serverBaselineUpdatedAt and serverClockOffsetMs, survives +60s NAS skew, and sends baseline header on replay', async () => {
  const browserNow = Date.now();
  const nasNow = browserNow + 60_000;
  const initialBaseline = new Date(nasNow - 5_000).toISOString();
  const afterOnlineWrite = new Date(nasNow).toISOString();
  const nasDateHeader = new Date(nasNow).toUTCString();
  let failPatches = false;
  const hHeaders = { 'X-FK115-User-Id': 'reader', Date: nasDateHeader };

  const h = readerNavHarness({
    fetch: async (url, init) => {
      if (url === '/api/v2/users/me') return Response.json({ id: 'reader' }, { headers: hHeaders });
      if (url === '/api/v1/client-settings/user/list') return Response.json({}, { headers: hHeaders });
      if (url === '/api/v1/series/S1') return Response.json({ id: 'S1', name: 'Skew Series', booksCount: 1 }, { headers: hHeaders });
      if (url === '/api/v1/books/B1') {
        return Response.json({
          id: 'B1',
          seriesId: 'S1',
          name: 'Vol 1.cbz',
          readerSourceOrder: 1,
          media: { pagesCount: 30 },
          readProgress: { page: 5, completed: false, lastModified: initialBaseline },
        }, { headers: hHeaders });
      }
      if (url === '/api/v1/books/B1/pages') {
        return Response.json(Array.from({ length: 30 }, (_, i) => ({ number: i + 1 })), { headers: hHeaders });
      }
      if (url === '/api/v1/books/B1/read-progress' && init?.method === 'PATCH') {
        if (failPatches) return new Response(null, { status: 503 });
        return new Response(null, {
          status: 204,
          headers: { ...hHeaders, 'X-FK115-Progress-Updated-At': afterOnlineWrite },
        });
      }
      return new Response(null, { status: 404, headers: hHeaders });
    },
  });

  await h.bridge.prepareEntry('S1', 'B1', 5, false);
  const chId = Array.from(h.bridge.chaptersById.keys())[0];

  // 1. Online page 10 write succeeds -> updates bookServerBaselines to afterOnlineWrite!
  h.bridge.recordViewportPage(chId, 9, false);
  h.bridge.flushAllProgress(false);
  await new Promise((r) => setTimeout(r, 30));

  // 2. Network drops; user turns to page 11 -> localStorage draft captures serverBaselineUpdatedAt=afterOnlineWrite and serverClockOffsetMs (~+60s).
  failPatches = true;
  h.bridge.recordViewportPage(chId, 10, false);
  h.bridge.flushAllProgress(false);
  await new Promise((r) => setTimeout(r, 30));

  const storageKey = 'fk115_reader_pending_progress_v1:reader';
  const savedDraft = JSON.parse(h.localStorageStore.get(storageKey)).B1;
  assert.equal(savedDraft.page, 11);
  assert.equal(savedDraft.serverBaselineUpdatedAt, afterOnlineWrite);
  assert.ok(savedDraft.serverClockOffsetMs > 50_000 && savedDraft.serverClockOffsetMs < 70_000,
    `expected ~+60s serverClockOffsetMs, got ${savedDraft.serverClockOffsetMs}`);

  // 3. Reconciling against server still at page 10 / afterOnlineWrite MUST preserve draft despite +60s skew!
  const kept = h.bridge.reconcileLocalPendingProgressWithBook({
    id: 'B1',
    seriesId: 'S1',
    name: 'Vol 1.cbz',
    number: 1,
    readProgress: { page: 10, completed: false, lastModified: afterOnlineWrite },
  });
  assert.ok(kept && kept.page === 11, 'local draft at page 11 must survive +60s NAS clock skew');

  // 4. Replay sends X-FK115-Progress-Baseline-Updated-At header!
  failPatches = false;
  h.fetchRequests.length = 0;
  const replayBridge = readerNavHarness({
    fetch: async (url, init) => {
      if (url === '/api/v1/books/B1/read-progress' && init?.method === 'PATCH') {
        return new Response(null, { status: 204, headers: hHeaders });
      }
      return new Response(null, { status: 200, headers: hHeaders });
    },
  });
  replayBridge.localStorageStore.set(storageKey, h.localStorageStore.get(storageKey));
  replayBridge.bridge.currentUserId = 'reader';
  await replayBridge.bridge.replayStoredProgress();
  const replayReq = replayBridge.fetchRequests.find((r) => r.url === '/api/v1/books/B1/read-progress');
  assert.ok(replayReq, 'expected replay PATCH request');
  assert.equal(replayReq.init.headers.get('X-FK115-Progress-Baseline-Updated-At'), afterOnlineWrite);
  assert.equal(
    replayReq.init.headers.get('X-FK115-Progress-Client-Updated-At'),
    new Date(savedDraft.updatedAt + Math.round(savedDraft.serverClockOffsetMs)).toISOString(),
    'replay PATCH must apply serverClockOffsetMs calibration to X-FK115-Progress-Client-Updated-At',
  );

  // 5. Another device advances to page 22 at afterOnlineWrite + 5s -> reconcile discards stale draft!
  const discarded = h.bridge.reconcileLocalPendingProgressWithBook({
    id: 'B1',
    seriesId: 'S1',
    name: 'Vol 1.cbz',
    number: 1,
    readProgress: { page: 22, completed: false, lastModified: new Date(nasNow + 5_000).toISOString() },
  });
  assert.equal(discarded, null, 'stale draft must yield when another device advances > baseline + 1s');
});

test('Rev441-P1-2: regular/retry PATCH and sendBeacon attach baselineUpdatedAt & clock-calibrated clientUpdatedAt, and unread books initialize baseline from Date', async () => {
  const browserNow = Date.now();
  const nasOffsetMs = 60_000;
  const nasNow = browserNow + nasOffsetMs;
  const nasDateHeader = new Date(nasNow).toUTCString();
  const expectedDateIso = new Date(Date.parse(nasDateHeader)).toISOString();
  const afterOnlineWrite = new Date(nasNow + 2_000).toISOString();
  const hHeaders = { 'X-FK115-User-Id': 'reader', Date: nasDateHeader };

  let failPatches = false;
  const beacons = [];
  const h = readerNavHarness({
    navigator: {
      onLine: true,
      sendBeacon: (url, blob) => {
        beacons.push({ url, blob });
        return true;
      },
    },
    fetch: async (url, init) => {
      if (url === '/api/v2/users/me') return Response.json({ id: 'reader' }, { headers: hHeaders });
      if (url === '/api/v1/client-settings/user/list') return Response.json({}, { headers: hHeaders });
      if (url === '/api/v1/series/S_UNREAD') return Response.json({ id: 'S_UNREAD', name: 'Unread Series', booksCount: 1 }, { headers: hHeaders });
      if (url === '/api/v1/books/B_UNREAD') {
        return Response.json({
          id: 'B_UNREAD',
          seriesId: 'S_UNREAD',
          name: 'Vol 1.cbz',
          readerSourceOrder: 1,
          media: { pagesCount: 20 },
          readProgress: null,
        }, { headers: hHeaders });
      }
      if (url === '/api/v1/books/B_UNREAD/pages') {
        return Response.json(Array.from({ length: 20 }, (_, i) => ({ number: i + 1 })), { headers: hHeaders });
      }
      if (url === '/api/v1/books/B_UNREAD/read-progress' && init?.method === 'PATCH') {
        if (failPatches) return new Response(null, { status: 503, headers: hHeaders });
        return new Response(null, {
          status: 204,
          headers: { ...hHeaders, 'X-FK115-Progress-Updated-At': afterOnlineWrite },
        });
      }
      return new Response(null, { status: 404, headers: hHeaders });
    },
  });

  // 1. Loading an unread book (readProgress === null) initializes bookServerBaselines from HTTP Date header!
  await h.bridge.prepareEntry('S_UNREAD', 'B_UNREAD', 1, false);
  assert.equal(
    h.bridge.bookServerBaselines.get('B_UNREAD'),
    expectedDateIso,
    'unread book must initialize serverBaselineUpdatedAt from server Date header',
  );

  // 2. Regular (non-replay) online PATCH attaches BOTH X-FK115-Progress-Baseline-Updated-At and calibrated Client-Updated-At!
  const chId = Array.from(h.bridge.chaptersById.keys())[0];
  h.fetchRequests.length = 0;
  h.bridge.recordViewportPage(chId, 2, false); // page 3
  h.bridge.flushAllProgress(false);
  await new Promise((r) => setTimeout(r, 30));

  const firstPatch = h.fetchRequests.find((r) => r.url === '/api/v1/books/B_UNREAD/read-progress' && r.init?.method === 'PATCH');
  assert.ok(firstPatch, 'expected regular PATCH request');
  assert.equal(firstPatch.init.headers.get('X-FK115-Progress-Baseline-Updated-At'), expectedDateIso);
  const firstClientTs = Date.parse(firstPatch.init.headers.get('X-FK115-Progress-Client-Updated-At'));
  assert.ok(
    firstClientTs - Date.now() > 45_000 && firstClientTs - Date.now() < 75_000,
    `regular PATCH Client-Updated-At must be calibrated by +60s serverClockOffsetMs, delta=${firstClientTs - Date.now()}ms`,
  );

  // 3. In-session failed write -> write.pending retry (non-replay) STILL carries updated baseline & calibrated Client-Updated-At!
  failPatches = true;
  h.fetchRequests.length = 0;
  h.bridge.recordViewportPage(chId, 3, false); // page 4
  h.bridge.flushAllProgress(false);
  await new Promise((r) => setTimeout(r, 30));
  failPatches = false;
  h.fetchRequests.length = 0;
  h.bridge.flushAllProgress(false);
  await new Promise((r) => setTimeout(r, 30));

  const retryPatch = h.fetchRequests.find((r) => r.url === '/api/v1/books/B_UNREAD/read-progress' && r.init?.method === 'PATCH');
  assert.ok(retryPatch, 'expected in-session retry PATCH request');
  assert.equal(retryPatch.init.headers.get('X-FK115-Progress-Baseline-Updated-At'), afterOnlineWrite);
  const retryClientTs = Date.parse(retryPatch.init.headers.get('X-FK115-Progress-Client-Updated-At'));
  assert.ok(
    retryClientTs - Date.now() > 45_000 && retryClientTs - Date.now() < 75_000,
    `in-session retry Client-Updated-At must be calibrated by +60s serverClockOffsetMs, delta=${retryClientTs - Date.now()}ms`,
  );

  // 4. Unloading sendBeacon JSON payload includes baselineUpdatedAt and calibrated clientUpdatedAt!
  beacons.length = 0;
  h.bridge.recordViewportPage(chId, 4, false); // page 5
  h.bridge.flushAllProgress(true, true);
  assert.equal(beacons.length, 1, 'expected one sendBeacon call on unload');
  const beaconBody = JSON.parse(await beacons[0].blob.text());
  assert.equal(beaconBody.page, 5);
  assert.equal(beaconBody.baselineUpdatedAt, afterOnlineWrite);
  const beaconClientTs = Date.parse(beaconBody.clientUpdatedAt);
  assert.ok(
    beaconClientTs - Date.now() > 45_000 && beaconClientTs - Date.now() < 75_000,
    `beacon clientUpdatedAt must be calibrated by +60s serverClockOffsetMs, delta=${beaconClientTs - Date.now()}ms`,
  );
});

test('Wave-1BF P2-1: stale 204 (X-FK115-Progress-Stale: 1) with newer Date must NOT advance serverBaselineUpdatedAt so subsequent page turns stay blocked', async () => {
  const now = Date.now();
  const initialBaseline = new Date(now - 600_000).toISOString();
  const newerServerDate = new Date(now + 5_000).toUTCString();
  const hHeaders = { 'X-FK115-User-Id': 'reader', Date: new Date(now - 600_000).toUTCString() };

  const beacons = [];
  const h = readerNavHarness({
    navigator: {
      onLine: true,
      sendBeacon: (url, blob) => {
        beacons.push({ url, blob });
        return true;
      },
    },
    fetch: async (url, init) => {
      if (url === '/api/v2/users/me') return Response.json({ id: 'reader' }, { headers: hHeaders });
      if (url === '/api/v1/client-settings/user/list') return Response.json({}, { headers: hHeaders });
      if (url === '/api/v1/series/S_STALE') return Response.json({ id: 'S_STALE', name: 'Stale Series', booksCount: 1 }, { headers: hHeaders });
      if (url === '/api/v1/books/B_STALE') {
        return Response.json({
          id: 'B_STALE',
          seriesId: 'S_STALE',
          name: 'Vol 1.cbz',
          readerSourceOrder: 1,
          media: { pagesCount: 30 },
          readProgress: { page: 5, completed: false, lastModified: initialBaseline },
        }, { headers: hHeaders });
      }
      if (url === '/api/v1/books/B_STALE/pages') {
        return Response.json(Array.from({ length: 30 }, (_, i) => ({ number: i + 1 })), { headers: hHeaders });
      }
      if (url === '/api/v1/books/B_STALE/read-progress' && (init?.method === 'PATCH' || init?.method === 'DELETE')) {
        // Simulate server rejecting stale tab write with 204 + X-FK115-Progress-Stale: 1 and current Date header.
        return new Response(null, {
          status: 204,
          headers: {
            'X-FK115-User-Id': 'reader',
            Date: newerServerDate,
            'X-FK115-Progress-Stale': '1',
          },
        });
      }
      return new Response(null, { status: 404, headers: hHeaders });
    },
  });

  await h.bridge.prepareEntry('S_STALE', 'B_STALE', 5, false);
  assert.equal(h.bridge.bookServerBaselines.get('B_STALE'), initialBaseline);
  const chId = Array.from(h.bridge.chaptersById.keys())[0];

  // 1. First page turn on stale tab receives 204 + X-FK115-Progress-Stale: 1 + newer Date.
  h.fetchRequests.length = 0;
  h.bridge.recordViewportPage(chId, 5, false); // page 6
  h.bridge.flushAllProgress(false);
  await new Promise((r) => setTimeout(r, 30));

  const patch1 = h.fetchRequests.find((r) => r.url === '/api/v1/books/B_STALE/read-progress' && r.init?.method === 'PATCH');
  assert.ok(patch1, 'expected first PATCH request');
  assert.equal(patch1.init.headers.get('X-FK115-Progress-Baseline-Updated-At'), initialBaseline);
  assert.equal(
    h.bridge.bookServerBaselines.get('B_STALE'),
    initialBaseline,
    'stale 204 with X-FK115-Progress-Stale: 1 must NOT advance serverBaselineUpdatedAt from Date header',
  );

  // 2. Second page turn immediately afterward MUST still carry initialBaseline (staying blocked by server CAS)!
  h.fetchRequests.length = 0;
  h.bridge.recordViewportPage(chId, 6, false); // page 7
  h.bridge.flushAllProgress(false);
  await new Promise((r) => setTimeout(r, 30));

  const patch2 = h.fetchRequests.find((r) => r.url === '/api/v1/books/B_STALE/read-progress' && r.init?.method === 'PATCH');
  assert.ok(patch2, 'expected second PATCH request');
  assert.equal(
    patch2.init.headers.get('X-FK115-Progress-Baseline-Updated-At'),
    initialBaseline,
    'second page turn must still carry old baseline after stale 204',
  );
  assert.equal(h.bridge.bookServerBaselines.get('B_STALE'), initialBaseline);

  // 3. Unloading beacon after stale 204 also preserves old baselineUpdatedAt.
  beacons.length = 0;
  h.bridge.recordViewportPage(chId, 7, false); // page 8
  h.bridge.flushAllProgress(true, true);
  assert.equal(beacons.length, 1);
  const beaconBody = JSON.parse(await beacons[0].blob.text());
  assert.equal(beaconBody.baselineUpdatedAt, initialBaseline);
});

test('Wave-1BF Nit-2: out-of-range calibratedMs (> 8.64e15 or <= 0) skips Client-Updated-At without throwing RangeError in replay and sendBeacon', async () => {
  const storageKey = 'fk115_reader_pending_progress_v1:reader';
  const writerId = 'a'.repeat(32);
  const validUpdatedAt = Date.now() - 5_000;
  const beacons = [];

  const h = readerNavHarness({
    navigator: {
      onLine: true,
      sendBeacon: (url, blob) => {
        beacons.push({ url, blob });
        return true;
      },
    },
    fetch: async (url, init) => {
      if (url.endsWith('/read-progress') && init?.method === 'PATCH') {
        return new Response(null, { status: 204, headers: { 'X-FK115-User-Id': 'reader' } });
      }
      return new Response(null, { status: 200, headers: { 'X-FK115-User-Id': 'reader' } });
    },
  });

  h.localStorageStore.set(storageKey, JSON.stringify({
    B_OVERFLOW: {
      bookId: 'B_OVERFLOW',
      seriesId: 'S1',
      page: 3,
      totalPages: 20,
      completed: false,
      writerId,
      sequence: 1,
      updatedAt: 9e15,
      serverClockOffsetMs: 0,
    },
    B_UNDERFLOW: {
      bookId: 'B_UNDERFLOW',
      seriesId: 'S1',
      page: 4,
      totalPages: 20,
      completed: false,
      writerId,
      sequence: 2,
      updatedAt: 1_000,
      serverClockOffsetMs: -5_000,
    },
    B_OK: {
      bookId: 'B_OK',
      seriesId: 'S1',
      page: 9,
      totalPages: 20,
      completed: false,
      writerId,
      sequence: 3,
      updatedAt: validUpdatedAt,
      serverClockOffsetMs: 1_000,
    },
  }));
  h.bridge.currentUserId = 'reader';

  // Must NOT throw RangeError and must replay all 3 queued books.
  await h.bridge.replayStoredProgress();
  const reqOverflow = h.fetchRequests.find((r) => r.url === '/api/v1/books/B_OVERFLOW/read-progress');
  const reqUnderflow = h.fetchRequests.find((r) => r.url === '/api/v1/books/B_UNDERFLOW/read-progress');
  const reqOk = h.fetchRequests.find((r) => r.url === '/api/v1/books/B_OK/read-progress');
  assert.ok(reqOverflow, 'overflow record must still replay without crashing queue');
  assert.equal(reqOverflow.init.headers.get('X-FK115-Progress-Client-Updated-At'), null);
  assert.ok(reqUnderflow, 'underflow record must still replay without crashing queue');
  assert.equal(reqUnderflow.init.headers.get('X-FK115-Progress-Client-Updated-At'), null);
  assert.ok(reqOk, 'valid record following dirty records must still replay');
  assert.equal(
    reqOk.init.headers.get('X-FK115-Progress-Client-Updated-At'),
    new Date(validUpdatedAt + 1_000).toISOString(),
  );

  // Direct trySendProgressBeacon with out-of-range updatedAt must not throw and must omit clientUpdatedAt.
  const sent = h.bridge.trySendProgressBeacon('B_OVERFLOW', {
    sequence: 10,
    writerId,
    updatedAt: 8.64e15 + 1,
    payload: { page: 7, completed: false },
  });
  assert.equal(sent, true);
  assert.equal(beacons.length, 1);
  const beaconBody = JSON.parse(await beacons[0].blob.text());
  assert.equal(beaconBody.page, 7);
  assert.equal('clientUpdatedAt' in beaconBody, false);
});

test('shelf init detects non-TSID legacy pending progress keys and flushes immediately via flushPendingProgress', async () => {
  const initSrc = fs.readFileSync(
    path.join(repo, 'internal/httpserver/static/ui/src/90-cover-loader-and-init.js'),
    'utf8',
  );
  const startIdx = initSrc.indexOf('  const PENDING_PROGRESS_PREFIX =');
  const endIdx = initSrc.indexOf('  function patchSeriesCardProgress(');
  assert.ok(startIdx >= 0 && endIdx > startIdx);
  const slice = initSrc.slice(startIdx, endIdx);

  const localMap = new Map();
  const apiCalls = [];
  const storageKey = 'fk115_reader_pending_progress_v1:u1';
  const writerId = 'b'.repeat(32);
  const now = Date.now();
  const ctx = vm.createContext({
    Date, Number, String, Boolean, Array, Object, Map, Set, JSON, Math,
    encodeURIComponent, decodeURIComponent,
    state: { auth: { authenticated: true, userId: 'u1' } },
    currentUserId: () => 'u1',
    navigator: { onLine: true },
    document: { querySelectorAll: () => [] },
    localStorage: {
      getItem: (k) => (localMap.has(k) ? localMap.get(k) : null),
      setItem: (k, v) => { localMap.set(k, String(v)); },
      removeItem: (k) => { localMap.delete(k); },
    },
    api: async (url, opts) => {
      apiCalls.push({ url, opts });
      return {};
    },
    setTimeout: () => 1,
    clearTimeout: () => {},
  });
  vm.runInContext(slice, ctx);

  // 13-char canonical Crockford Base32 TSID -> NOT flagged as legacy.
  localMap.set(storageKey, JSON.stringify({
    '0ABC123DEF456': {
      bookId: '0ABC123DEF456',
      seriesId: '0XYZ789HJKMNP',
      page: 5,
      totalPages: 20,
      completed: false,
      writerId,
      sequence: 1,
      updatedAt: now,
    },
  }));
  assert.equal(ctx.hasLegacyPendingProgressKeys('u1'), false);

  // Legacy long ID -> flagged and immediately flushed ignoring the 500ms grace period.
  localMap.set(storageKey, JSON.stringify({
    b_legacy_long_id: {
      bookId: 'b_legacy_long_id',
      seriesId: 's_legacy_long_id',
      page: 9,
      totalPages: 20,
      completed: false,
      writerId,
      sequence: 2,
      updatedAt: now,
    },
  }));
  assert.equal(ctx.hasLegacyPendingProgressKeys('u1'), true);
  const synced = await ctx.flushPendingProgress({ skipReturnRefresh: true });
  assert.equal(synced, 1);
  assert.equal(apiCalls.length, 1);
  assert.equal(apiCalls[0].url, '/api/v1/books/b_legacy_long_id/read-progress');
  assert.equal(apiCalls[0].opts.method, 'PATCH');
  assert.equal(localMap.has(storageKey), false);
  assert.equal(ctx.hasLegacyPendingProgressKeys('u1'), false);
});

test('RawLocalStorage safe facade preserves non-JSON unprefixed keys (anti-delete) and handles storage failures', async () => {
  const store = new Map([
    ['fk115_theme_mode', 'dark'],
    ['fk115_ui_lang', 'zh-CN'],
    ['fk115_reader_pending_progress_v1:u1', '{"B1":{"page":4}}'],
    ['fk115_reader_pending_progress_v1:corrupt', 'not-valid-json{'],
  ]);
  const removedKeys = [];
  const fakeStorage = {
    get length() { return store.size; },
    key: (i) => Array.from(store.keys())[i] ?? null,
    getItem: (k) => (store.has(k) ? store.get(k) : null),
    setItem: (k, v) => { store.set(k, String(v)); },
    removeItem: (k) => { removedKeys.push(k); store.delete(k); },
  };
  const win = Object.assign(new EventTarget(), {
    localStorage: fakeStorage,
    location: { origin: 'https://alpha.test', pathname: '/reader/series/S1/book/B1', search: '', hash: '' },
    history: { length: 1, state: null, back() {}, go() {}, replaceState() {} },
  });
  const ctx = {
    window: win,
    localStorage: fakeStorage,
    document: Object.assign(new EventTarget(), { visibilityState: 'visible', referrer: '' }),
    navigator: { sendBeacon: () => true },
    URL,
    URLSearchParams,
    Headers,
    Response,
    AbortController,
    Event,
    CustomEvent,
    fetch: async (url) => {
      if (url === '/api/v2/users/me') return Response.json({ id: 'u1' }, { headers: { 'X-FK115-User-Id': 'u1' } });
      if (url === '/admin/api/me' || url === '/admin/api/me/preferences') {
        return Response.json({
          user: { id: 'u1' },
          preferences: { lowBandwidthMode: false, lowBandwidthEffective: false, lowBandwidthPolicy: 'user' },
        });
      }
      return new Response(null, { status: 404 });
    },
    setTimeout,
    clearTimeout,
    crypto,
    console,
  };
  bridgeScript.runInNewContext(ctx);
  // §6.6 startup may only clear the retired legacy fk115_reader_series_map_v2 key, never active unprefixed keys.
  assert.deepEqual(removedKeys, ['fk115_reader_series_map_v2']);
  removedKeys.length = 0;

  const { RawLocalStorage, bridge } = ctx;
  assert.ok(RawLocalStorage && typeof RawLocalStorage.get === 'function' && typeof RawLocalStorage.getItem === 'function');
  assert.equal(RawLocalStorage.get('fk115_theme_mode'), 'dark');
  assert.equal(RawLocalStorage.getItem('fk115_ui_lang'), 'zh-CN');
  assert.deepEqual(structuredClone(RawLocalStorage.readJSON('fk115_reader_pending_progress_v1:u1', null)), { B1: { page: 4 } });

  // Reading malformed JSON or plain text via readJSON MUST NOT delete the underlying key (anti-delete contract).
  assert.equal(RawLocalStorage.readJSON('fk115_theme_mode', null), null);
  assert.equal(RawLocalStorage.readJSON('fk115_ui_lang', null), null);
  assert.equal(RawLocalStorage.readJSON('fk115_reader_pending_progress_v1:corrupt', null), null);
  assert.equal(store.get('fk115_theme_mode'), 'dark');
  assert.equal(store.get('fk115_ui_lang'), 'zh-CN');
  assert.equal(store.get('fk115_reader_pending_progress_v1:corrupt'), 'not-valid-json{');
  assert.deepEqual(removedKeys, []);

  assert.deepEqual(
    Array.from(RawLocalStorage.keysWithPrefix('fk115_reader_pending_progress_v1:')).sort(),
    ['fk115_reader_pending_progress_v1:corrupt', 'fk115_reader_pending_progress_v1:u1'],
  );

  // Thin-facade compatibility: KomgaHostBridge delegates page URL generation & low-bandwidth options cleanly.
  await bridge.saveLowBandwidth(false);
  const baseUrl = bridge.readerPageURL('/api/v1/books/B1/pages/1', 'B1');
  assert.equal(baseUrl, 'https://alpha.test/api/v1/books/B1/pages/1?u=u1');
  assert.equal(bridge.allowLowBandwidthPrompt('B1'), true);
  bridge.setLowBandwidthSession('B1', true);
  const lowBwEinkUrl = bridge.readerPageURL('/api/v1/books/B1/pages/1', 'B1', { eink: true });
  assert.match(lowBwEinkUrl, /\bu=u1\b/);
  assert.match(lowBwEinkUrl, /\blow_bw=1\b/);
  assert.match(lowBwEinkUrl, /\beink=1\b/);
  assert.equal(bridge.isActiveBookTemporaryLowBandwidth(), false);

  // Storage throwing SecurityError/QuotaExceededError degrades gracefully without throwing.
  win.localStorage = {
    get length() { throw new Error('blocked'); },
    key() { throw new Error('blocked'); },
    getItem() { throw new Error('blocked'); },
    setItem() { throw new Error('blocked'); },
    removeItem() { throw new Error('blocked'); },
  };
  assert.equal(RawLocalStorage.getItem('fk115_theme_mode'), null);
  assert.equal(RawLocalStorage.setItem('fk115_theme_mode', 'light'), false);
  assert.equal(RawLocalStorage.removeItem('fk115_theme_mode'), false);
  assert.deepEqual(Array.from(RawLocalStorage.keysWithPrefix('fk115_')), []);
});
