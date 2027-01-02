'use strict';

const test = require('node:test');
const assert = require('node:assert/strict');
const {
  DEFAULT_AUTH,
  DomEvent,
  MockHeaders,
  MockBlob,
  createSpaHarness,
  bootSpaHarness,
  mockResponse,
  createDeferred,
} = require('./lib/spa-test-harness.cjs');
const {
  DISPLAY_PREF_KEYS,
  serializePrefValue,
  makeDisplayPrefsEnv,
  makeSeriesDetail,
  makeBookDetail,
  makeHistoryGroup,
  attachGridColumnMock,
  bootWithPrefs,
  createWithPrefs,
  dispatchPageshow,
  dispatchVisibilityChange,
} = require('./helpers/shelf-ui-test-helpers.cjs');

test('route teardown aborts the in-flight shelf request', async (t) => {
  const hangingSeries = createDeferred();
  const h = createWithPrefs(t, {
    url: '/libraries/lib1',
    onApi: (req) => {
      if (req.pathname === '/api/v1/libraries') return [{ id: 'lib1', name: '主库', providerType: '115' }];
      if (req.pathname === '/api/v1/series') return hangingSeries.promise;
      return undefined;
    },
  });

  await h.flushMicrotasks();
  const controller = h.MA.state.shelfAbort;
  assert.ok(controller, 'in-flight shelf request must bind state.shelfAbort');
  assert.equal(controller.signal.aborted, false);
  const seriesReq = h.requests.find((r) => r.pathname === '/api/v1/series');
  assert.ok(seriesReq, 'expected in-flight /api/v1/series request');
  assert.equal(seriesReq.signal, controller.signal);

  h.MA.core.teardownShelfObserver();
  assert.equal(controller.signal.aborted, true);
  assert.equal(h.MA.state.shelfAbort, null);
  assert.equal(seriesReq.aborted, true);
});

test('a stale route observer cannot clear the new route shelf observer', async (t) => {
  const h = await bootWithPrefs(t, {
    url: '/libraries/lib1',
    prefs: { shelfInfiniteScroll: true, shelfPageSize: 12 },
    onApi: (req) => {
      if (req.pathname === '/api/v1/libraries') {
        return [
          { id: 'lib1', name: '库 1', providerType: '115' },
          { id: 'lib2', name: '库 2', providerType: '115' },
        ];
      }
      if (req.pathname === '/api/v1/series') {
        return { content: [{ id: 's1', name: 'S1' }], totalElements: 3, totalPages: 3 };
      }
      return undefined;
    },
  });

  const oldObserver = h.intersectionObservers[0];
  assert.ok(oldObserver, 'initial shelf route must attach an IntersectionObserver');
  assert.equal(h.MA.state.shelfObserver, oldObserver);

  // Navigate to another library so a new observer owns state.shelfObserver.
  await h.MA.core.navigate('/libraries/lib2');
  await h.settle();
  const newObserver = h.intersectionObservers[h.intersectionObservers.length - 1];
  assert.ok(newObserver && newObserver !== oldObserver);
  assert.equal(h.MA.state.shelfObserver, newObserver);

  // Deliver a late callback from the superseded observer directly.
  oldObserver.callback([{ isIntersecting: true }], oldObserver);
  assert.equal(h.MA.state.shelfObserver, newObserver);
  assert.equal(oldObserver.disconnected, true);
});

for (const [status, body] of [[401, { error: 'UNAUTHORIZED' }], [409, { error: 'USER_CONTEXT_MISMATCH' }]]) {
  test(`api() rejects an already-aborted signal before handling ${status}`, async (t) => {
    const h = await bootWithPrefs(t, {
      url: '/libraries',
      clearBootLogs: true,
      onApi: (req) => {
        if (req.pathname === '/api/v1/probe-abort') return mockResponse(status, body);
        return undefined;
      },
    });

    const controller = new AbortController();
    controller.abort();
    await assert.rejects(
      h.MA.core.api('/api/v1/probe-abort', { signal: controller.signal }),
      (err) => err && err.name === 'AbortError',
    );
    assert.equal(h.window.location.pathname, '/libraries');
    assert.equal(h.requests.filter((r) => r.pathname === '/admin/api/auth/status').length, 0);
  });
}

test('api() does not navigate on a 401 whose body read races an abort', async (t) => {
  const controller = new AbortController();
  const h = await bootWithPrefs(t, {
    url: '/libraries',
    clearBootLogs: true,
    onApi: (req) => {
      if (req.pathname === '/api/v1/probe-401-race') {
        const resp = {
          status: 401,
          ok: false,
          headers: new MockHeaders({ 'content-type': 'application/json' }),
          clone() { return resp; },
          async json() {
            controller.abort();
            return { error: 'UNAUTHORIZED' };
          },
          async text() { return ''; },
        };
        return resp;
      }
      return undefined;
    },
  });

  await assert.rejects(
    h.MA.core.api('/api/v1/probe-401-race', { signal: controller.signal }),
    (err) => err && err.name === 'AbortError',
  );
  await h.settle();
  assert.equal(h.window.location.pathname, '/libraries');
  assert.equal(h.MA.state.auth.authenticated, true);
  h.assertNodePresent('#filter-form');
});

test('api() does not route on a 409 whose body read races an abort', async (t) => {
  const controller = new AbortController();
  const h = await bootWithPrefs(t, {
    url: '/libraries',
    clearBootLogs: true,
    onApi: (req) => {
      if (req.pathname === '/api/v1/probe-409-race') {
        const resp = {
          status: 409,
          ok: false,
          headers: new MockHeaders({ 'content-type': 'application/json' }),
          clone() { return resp; },
          async json() {
            controller.abort();
            return { error: 'USER_CONTEXT_MISMATCH' };
          },
          async text() { return ''; },
        };
        return resp;
      }
      return undefined;
    },
  });

  await assert.rejects(
    h.MA.core.api('/api/v1/probe-409-race', { signal: controller.signal }),
    (err) => err && err.name === 'AbortError',
  );
  await h.settle();
  assert.equal(h.window.location.pathname, '/libraries');
  assert.equal(h.requests.filter((r) => r.pathname === '/admin/api/auth/status').length, 0);
  h.assertNodePresent('#filter-form');
});

test('pagination and library navigation scroll to the top after painting the grid', async (t) => {
  let seriesGate = null;
  const h = await bootWithPrefs(t, {
    url: '/libraries/lib1',
    prefs: { shelfInfiniteScroll: false },
    onApi: (req) => {
      if (req.pathname === '/api/v1/libraries') {
        return [
          { id: 'lib1', name: '主库', providerType: '115' },
          { id: 'lib2', name: 'Another', providerType: '115' },
        ];
      }
      if (req.pathname === '/api/v1/series') {
        const resp = { content: [{ id: 's1', name: 'Series' }], totalElements: 5, totalPages: 3 };
        if (seriesGate) return seriesGate.promise.then(() => resp);
        return resp;
      }
      return undefined;
    },
    clearBootLogs: true,
  });

  h.window.scrollY = 400;
  seriesGate = createDeferred();
  const nextBtn = h.assertNodePresent('#pg-next');
  nextBtn.click();
  await h.flushMicrotasks();
  assert.equal(h.window.scrollY, 400, 'scroll-to-top must wait until grid finishes painting');

  seriesGate.resolve();
  seriesGate = null;
  await h.settle();
  assert.equal(h.window.scrollY, 0);

  h.window.scrollY = 300;
  const lib2Pill = h.assertNodePresent('a.lib-pill[href="/libraries/lib2"][data-nav]');
  await h.click(lib2Pill);
  assert.equal(h.window.scrollY, 0);
  assert.ok(h.scrollCalls.length >= 2);
});

test('infinite append does not scroll and back restores at most five pages per history entry', async (t) => {
  const pages = [];
  const h = await bootWithPrefs(t, {
    url: '/libraries/lib1',
    prefs: { shelfInfiniteScroll: true, shelfPageSize: 12 },
    onApi: (req) => {
      if (req.pathname === '/api/v1/libraries') return [{ id: 'lib1', name: '主库', providerType: '115' }];
      if (req.pathname === '/api/v1/series') {
        const page = Number(req.searchParams.get('page'));
        pages.push(page);
        return { content: [{ id: `s${page}`, name: `Series ${page}` }], totalElements: 10, totalPages: 10 };
      }
      return undefined;
    },
    clearBootLogs: true,
  });

  h.assertNodeAbsent('#pg-jump');
  h.assertNodeAbsent('#pg-jump-top');
  const sentinel = h.assertNodePresent('#shelf-sentinel');
  sentinel.setBoundingRect({ top: 3000, left: 0, width: 320, height: 20 });

  for (let i = 0; i < 6; i += 1) {
    h.intersectionObservers[0].trigger(true);
    await h.settle();
  }
  const cards = h.document.querySelectorAll('#library-cards [data-series-id]');
  assert.equal(cards.length, 7);
  assert.equal(h.scrollCalls.length, 0);

  cards.forEach((card, index) => {
    card._rect = () => {
      const top = 100 + index * 180 - h.window.scrollY;
      return { top, bottom: top + 150, left: 0, right: 160, width: 160, height: 150 };
    };
  });
  h.window.scrollY = 1130;
  h.MA.shelf.recordShelfAnchor(cards[6]);
  const anchor = h.window.history.state.shelfAnchor;
  assert.ok(anchor, 'recordShelfAnchor must persist shelfAnchor in history.state');
  assert.equal(anchor.seriesId, 's6');
  assert.equal(anchor.loadedPages, 7);
  assert.equal(anchor.offset, 50);

  // Restore: bounded to 5 pages (0..4), uses anchor offset math, and pauses auto-append until user scrolls.
  h.window.scrollY = 820;
  pages.length = 0;
  await h.MA.shelf.renderLibraries('lib1', { shelfAnchor: anchor });
  assert.deepEqual(pages, [0, 1, 2, 3, 4]);
  assert.equal(h.window.scrollY, 770, 'closest loaded card restores using original viewport offset');

  const restoredObserver = h.intersectionObservers[h.intersectionObservers.length - 1];
  const restoredSentinel = h.assertNodePresent('#shelf-sentinel');
  restoredSentinel.setBoundingRect({ top: 400, left: 0, width: 320, height: 20 });
  restoredObserver.trigger(true);
  await h.settle();
  assert.deepEqual(pages, [0, 1, 2, 3, 4], 'restoration must not immediately trigger an extra page before scroll');

  // Once the user scrolls, automatic append resumes cleanly.
  restoredSentinel.setBoundingRect({ top: 400, left: 0, width: 320, height: 20 });
  h.window.scrollY += 25;
  h.window.dispatchEvent(new DomEvent('scroll', { bubbles: false }));
  await h.flushMicrotasks();
  assert.deepEqual(pages, [0, 1, 2, 3, 4, 5]);

  // Anchor belonging to a different user is rejected cleanly (loads page 0 only).
  const otherUserAnchor = { ...anchor, userId: 'different-user' };
  pages.length = 0;
  await h.MA.shelf.renderLibraries('lib1', { shelfAnchor: otherUserAnchor });
  assert.deepEqual(pages, [0]);
});

test('shelf cold start lets route read the stored history anchor', async (t) => {
  const pages = [];
  const h = await bootWithPrefs(t, {
    url: '/libraries/lib1',
    prefs: { shelfInfiniteScroll: true, shelfPageSize: 12 },
    onApi: (req) => {
      if (req.pathname === '/api/v1/libraries') return [{ id: 'lib1', name: '主库', providerType: '115' }];
      if (req.pathname === '/api/v1/series') {
        const page = Number(req.searchParams.get('page'));
        pages.push(page);
        return { content: [{ id: `s${page}`, name: `Series ${page}` }], totalElements: 6, totalPages: 6 };
      }
      return undefined;
    },
  });

  h.assertNodePresent('#shelf-sentinel').setBoundingRect({ top: 3000, left: 0, width: 320, height: 20 });
  h.intersectionObservers[0].trigger(true);
  await h.settle();
  const cards = h.document.querySelectorAll('#library-cards [data-series-id]');
  assert.equal(cards.length, 2);
  h.MA.shelf.recordShelfAnchor(cards[1]);
  assert.equal(h.window.history.state.shelfAnchor.loadedPages, 2);

  // Calling route() without an explicit shelfAnchor reads history.state.shelfAnchor automatically.
  pages.length = 0;
  await h.MA.core.route({ reuseAuth: true });
  await h.settle();
  assert.deepEqual(pages, [0, 1]);
  assert.equal(h.document.querySelectorAll('#library-cards [data-series-id]').length, 2);
});

test('silent infinite shelf refresh restores the scroll position at DOM replacement', async (t) => {
  let refreshing = false;
  const page1Gate = createDeferred();
  const page1Started = createDeferred();
  const h = await bootWithPrefs(t, {
    url: '/libraries/lib1',
    prefs: { shelfInfiniteScroll: true, shelfPageSize: 12 },
    onApi: (req) => {
      if (req.pathname === '/api/v1/libraries') return [{ id: 'lib1', name: '主库', providerType: '115' }];
      if (req.pathname === '/api/v1/series') {
        const page = Number(req.searchParams.get('page'));
        const response = { content: [{ id: `s${page}`, name: `Series ${page}` }], totalElements: 2, totalPages: 2 };
        if (refreshing && page === 1) {
          page1Started.resolve();
          return page1Gate.promise.then(() => response);
        }
        return response;
      }
      return undefined;
    },
    clearBootLogs: true,
  });

  h.assertNodePresent('#shelf-sentinel').setBoundingRect({ top: 3000, left: 0, width: 320, height: 20 });
  h.intersectionObservers[0].trigger(true);
  await h.settle();
  assert.equal(h.MA.state.shelfView.loadedPages, 2);

  refreshing = true;
  h.window.scrollX = 0;
  h.window.scrollY = 100;
  const refresh = h.MA.shelf.renderLibraries('lib1', { silent: true });
  await page1Started.promise;

  // User scrolls while the silent multi-page refresh is still fetching page 1.
  h.window.scrollX = 12;
  h.window.scrollY = 460;
  page1Gate.resolve();
  await refresh;

  assert.equal(h.MA.state.shelfView.loadedPages, 2);
  assert.deepEqual(h.scrollCalls.at(-1), { left: 12, top: 460 });
  assert.equal(h.window.scrollX, 12);
  assert.equal(h.window.scrollY, 460);
});

test('bfcache pageshow silently refreshes the same account and consumes the reader return hint', async (t) => {
  let detailCalls = 0;
  const h = await bootWithPrefs(t, {
    url: '/series/s1',
    auth: { userId: 'u1', showNsfw: false },
    onApi: (req) => {
      if (req.pathname === '/admin/api/series/s1/detail') {
        detailCalls += 1;
        return makeSeriesDetail('s1', { name: '作品 S1', readProgress: { page: detailCalls > 1 ? 9 : 1, completed: false } });
      }
      return undefined;
    },
    clearBootLogs: true,
  });

  const beforeCheckedAt = h.MA.state.authCheckedAt;
  h.sessionStorage.setItem('fk115_web_reader_return_v1', JSON.stringify({
    userId: 'u1',
    seriesId: 's1',
    bookId: 's1_b1',
    ts: h.nowMs,
    progress: [{ bookId: 's1_b1', page: 9, total: 24 }],
  }));
  await h.advanceTime(100);

  dispatchPageshow(h, true);
  await h.settle();

  assert.equal(h.requests.filter((r) => r.pathname === '/admin/api/auth/status').length, 1);
  assert.equal(detailCalls, 2, 'bfcache return must silently refresh the active series detail');
  assert.equal(h.sessionStorage.getItem('fk115_web_reader_return_v1'), null);
  assert.ok(h.MA.state.authCheckedAt > beforeCheckedAt);
  assert.equal(h.assertNodePresent('#app').style.visibility, '');
});

test('bfcache return hints from another account are discarded before any refresh', async (t) => {
  const h = await bootWithPrefs(t, {
    url: '/',
    auth: { userId: 'u1', showNsfw: false },
    onApi: (req) => {
      if (req.pathname === '/api/v1/libraries') return [{ id: 'lib1', name: '主库', providerType: '115' }];
      if (req.pathname === '/api/v1/series') {
        return { content: [{ id: 'secret', libraryId: 'lib1', name: 'Secret' }], totalElements: 1, totalPages: 1 };
      }
      if (req.pathname === '/admin/api/bookshelf/continue-reading') return { content: [] };
      return undefined;
    },
    clearBootLogs: true,
  });

  h.sessionStorage.setItem('fk115_web_reader_return_v1', JSON.stringify({
    userId: 'u2',
    seriesId: 'secret',
    ts: h.nowMs,
  }));

  dispatchPageshow(h, true);
  await h.settle();

  assert.equal(h.sessionStorage.getItem('fk115_web_reader_return_v1'), null);
  assert.equal(
    h.requests.filter((r) => r.pathname === '/api/v1/series/secret').length,
    0,
    'hint scoped to u2 must be discarded before refreshing any series card',
  );
});

test('bfcache pageshow fails closed on account, auth or NSFW changes', async (t) => {
  const scenarios = [
    { name: 'user-switch', status: { claimed: true, authenticated: true, userId: 'u2', showNsfw: false }, expectedPath: '/series/s1' },
    { name: 'logged-out', status: { claimed: true, authenticated: false, userId: '', showNsfw: false }, expectedPath: '/login' },
    { name: 'nsfw-toggle', status: { claimed: true, authenticated: true, userId: 'u1', showNsfw: true }, expectedPath: '/series/s1' },
    { name: 'unclaimed', status: { claimed: false, authenticated: false, userId: '', showNsfw: false }, expectedPath: '/setup' },
  ];

  for (const sc of scenarios) {
    let nextAuth = null;
    let routeDetailGate = null;
    const h = await bootWithPrefs(t, {
      url: '/series/s1',
      auth: { claimed: true, authenticated: true, userId: 'u1', showNsfw: false },
      onApi: (req) => {
        if (req.pathname === '/admin/api/auth/status' && nextAuth) return nextAuth;
        if (req.pathname === '/admin/api/series/s1/detail') {
          if (routeDetailGate) return routeDetailGate.promise;
          return makeSeriesDetail('s1', { name: '敏感旧作品' });
        }
        return undefined;
      },
      clearBootLogs: true,
    });

    assert.match(h.document.title, /敏感旧作品/, sc.name);
    h.sessionStorage.setItem('fk115_web_reader_return_v1', JSON.stringify({ userId: 'u1', seriesId: 's1', ts: h.nowMs }));
    nextAuth = sc.status;
    if (sc.status.authenticated) routeDetailGate = createDeferred();

    dispatchPageshow(h, true);
    await h.flushMicrotasks();

    const appEl = h.assertNodePresent('#app');
    assert.equal(appEl.style.visibility, '', sc.name);
    assert.equal(appEl.hasAttribute('inert'), false, sc.name);
    assert.equal(appEl.innerHTML.includes('敏感旧作品'), false, `${sc.name}: old account DOM must not survive`);
    assert.equal(h.document.title.includes('敏感旧作品'), false, `${sc.name}: revoked title must not survive`);
    assert.equal(h.window.location.pathname, sc.expectedPath, sc.name);

    if (routeDetailGate) {
      routeDetailGate.resolve(makeSeriesDetail('s1', { name: '新视图作品' }));
      await h.settle();
    }
  }
});

test('bfcache pageshow hides the protected DOM before auth is re-verified', async (t) => {
  let authGate = null;
  let visibilityDuringAuth = null;
  let inertDuringAuth = null;
  const h = await bootWithPrefs(t, {
    url: '/series/s1',
    auth: { userId: 'u1', showNsfw: false },
    onApi: (req) => {
      if (req.pathname === '/admin/api/auth/status' && authGate) {
        const app = h.document.getElementById('app');
        visibilityDuringAuth = app.style.visibility;
        inertDuringAuth = app.hasAttribute('inert');
        return authGate.promise;
      }
      if (req.pathname === '/admin/api/series/s1/detail') return makeSeriesDetail('s1', { name: '作品 S1' });
      return undefined;
    },
    clearBootLogs: true,
  });

  const appEl = h.assertNodePresent('#app');
  authGate = createDeferred();
  dispatchPageshow(h, true);
  // Masking must be synchronous before awaiting any microtask.
  assert.equal(appEl.style.visibility, 'hidden');
  assert.equal(appEl.hasAttribute('inert'), true);

  await h.flushMicrotasks();
  assert.equal(visibilityDuringAuth, 'hidden');
  assert.equal(inertDuringAuth, true);

  authGate.resolve({ ...DEFAULT_AUTH, userId: 'u1', showNsfw: false });
  await h.settle();
  assert.equal(appEl.style.visibility, '');
  assert.equal(appEl.hasAttribute('inert'), false);
});

test('bfcache pageshow stays visible when a 401 recovery reroutes during the silent refresh', async (t) => {
  let failDetail401 = false;
  let authResponse = { ...DEFAULT_AUTH, userId: 'u1', showNsfw: false };
  const h = await bootWithPrefs(t, {
    url: '/series/s1',
    auth: { userId: 'u1', showNsfw: false },
    onApi: (req) => {
      if (req.pathname === '/admin/api/auth/status') return authResponse;
      if (req.pathname === '/admin/api/series/s1/detail') {
        if (failDetail401) {
          authResponse = { claimed: true, authenticated: false, userId: '' };
          return mockResponse(401, { error: 'UNAUTHORIZED' });
        }
        return makeSeriesDetail('s1', { name: '作品 S1' });
      }
      return undefined;
    },
    clearBootLogs: true,
  });

  failDetail401 = true;
  dispatchPageshow(h, true);
  await h.settle();

  const appEl = h.assertNodePresent('#app');
  assert.equal(h.window.location.pathname, '/login');
  h.assertNodePresent('#login-form');
  assert.equal(appEl.style.visibility, '', 'a route takeover must never inherit the bfcache mask');
  assert.equal(appEl.hasAttribute('inert'), false, 'the login form must stay interactive');
});

test('bfcache pageshow renders a fail-closed retry UI when auth status cannot be verified', async (t) => {
  let failAuth = false;
  const h = await bootWithPrefs(t, {
    url: '/series/s1',
    auth: { userId: 'u1', showNsfw: false },
    onApi: (req) => {
      if (req.pathname === '/admin/api/auth/status' && failAuth) return Promise.reject(new Error('offline'));
      if (req.pathname === '/admin/api/series/s1/detail') return makeSeriesDetail('s1', { name: '作品 S1' });
      return undefined;
    },
    clearBootLogs: true,
  });

  failAuth = true;
  dispatchPageshow(h, true);
  await h.settle();

  const appEl = h.assertNodePresent('#app');
  assert.equal(h.window.location.pathname, '/series/s1', 'retry screen keeps original URL without bouncing to /setup');
  h.assertNodePresent('.auth-screen');
  assert.match(appEl.innerHTML, /暂时无法验证登录状态，请检查网络或稍后重试。/);
  h.assertNodePresent('#btn-bfcache-retry');
  h.assertNodePresent('a[href="/login"][data-nav]');
  assert.equal(appEl.style.visibility, '');
  assert.equal(appEl.hasAttribute('inert'), false);
  assert.equal(h.document.title, 'MangaAlpha');
  assert.equal(h.MA.state.auth.authenticated, false);
  assert.equal(h.MA.state.auth.claimed, true);

  failAuth = false;
  await h.click('#btn-bfcache-retry');
  assert.equal(h.MA.state.auth.authenticated, true);
  assert.ok(h.MA.state.authCheckedAt > 0);
  assert.match(h.document.title, /作品 S1/);
});

test('bfcache auth status check aborts and offers a retry after a bounded timeout', async (t) => {
  let authGate = null;
  const h = await bootWithPrefs(t, {
    url: '/series/s1',
    auth: { userId: 'u1', showNsfw: false },
    onApi: (req) => {
      if (req.pathname === '/admin/api/auth/status' && authGate) return authGate.promise;
      if (req.pathname === '/admin/api/series/s1/detail') return makeSeriesDetail('s1', { name: '作品 S1' });
      return undefined;
    },
    clearBootLogs: true,
  });

  authGate = createDeferred();
  dispatchPageshow(h, true);
  await h.flushMicrotasks();
  const authReq = h.requests.find((r) => r.pathname === '/admin/api/auth/status');
  assert.ok(authReq, 'expected /admin/api/auth/status request on pageshow');
  assert.equal(h.assertNodePresent('#app').style.visibility, 'hidden');

  await h.advanceTime(8000);
  await h.settle();

  assert.equal(authReq.aborted, true, 'auth status timeout must abort the underlying signal');
  const appEl = h.assertNodePresent('#app');
  assert.match(appEl.innerHTML, /登录状态复核超时，请稍后重试。/);
  h.assertNodePresent('#btn-bfcache-retry');
  assert.equal(h.document.title, 'MangaAlpha');
  assert.equal(appEl.style.visibility, '');
  assert.equal(appEl.hasAttribute('inert'), false);
  assert.equal(h.MA.state.auth.claimed, true);

  authGate = null;
  await h.click('#btn-bfcache-retry');
  assert.match(h.document.title, /作品 S1/);
});

test('bfcache pageshow never hides a newer route or skips auth for a logged-out page', async (t) => {
  // 1. Stale bfcache auth resolution after a newer navigation never overwrites or re-hides the new route.
  let staleBfcacheAuthGate = null;
  const stale = await bootWithPrefs(t, {
    url: '/series/s1',
    auth: { userId: 'u1', showNsfw: false },
    onApi: (req) => {
      if (req.pathname === '/admin/api/auth/status' && staleBfcacheAuthGate) {
        const pending = staleBfcacheAuthGate;
        staleBfcacheAuthGate = null;
        return pending.promise;
      }
      if (req.pathname === '/admin/api/series/s1/detail') return makeSeriesDetail('s1', { name: '旧作品' });
      if (req.pathname === '/api/v1/libraries') return [{ id: 'lib1', name: '主库', providerType: '115' }];
      if (req.pathname === '/api/v1/series') return { content: [{ id: 's2', name: '新书架作品' }], totalElements: 1, totalPages: 1 };
      return undefined;
    },
    clearBootLogs: true,
  });

  const bfcacheAuthDeferred = createDeferred();
  staleBfcacheAuthGate = bfcacheAuthDeferred;
  dispatchPageshow(stale, true);
  await stale.flushMicrotasks();
  // Newer navigation supersedes the in-flight bfcache recheck.
  await stale.MA.core.navigate('/libraries');
  await stale.settle();
  bfcacheAuthDeferred.resolve({ ...DEFAULT_AUTH, userId: 'u1', showNsfw: false });
  await stale.settle();

  assert.equal(stale.window.location.pathname, '/libraries');
  assert.match(stale.assertNodePresent('#library-cards').innerHTML, /新书架作品/);
  assert.equal(stale.assertNodePresent('#app').style.visibility, '');
  assert.equal(stale.assertNodePresent('#app').hasAttribute('inert'), false);

  // 2. Logged-out page clears stale DOM and re-runs route() on pageshow.
  const loggedOut = await bootWithPrefs(t, {
    url: '/login',
    auth: null,
    clearBootLogs: true,
  });
  dispatchPageshow(loggedOut, true);
  await loggedOut.settle();
  assert.equal(loggedOut.requests.filter((r) => r.pathname === '/admin/api/auth/status').length, 1);
  loggedOut.assertNodePresent('#login-form');
});

test('cold-start route consumes a residual reader hint and rechecks pending progress once', async (t) => {
  let detailCallsPending = 0;
  const hPending = await bootWithPrefs(t, {
    url: '/series/s1',
    auth: { userId: 'u1', showNsfw: false },
    sessionStorage: {
      fk115_web_reader_return_v1: JSON.stringify({
        userId: 'u1',
        seriesId: 's1',
        syncPending: true,
        ts: Date.parse('2026-12-27T04:00:00.000Z'),
      }),
    },
    onApi: (req) => {
      if (req.pathname === '/admin/api/series/s1/detail') {
        detailCallsPending += 1;
        return makeSeriesDetail('s1', { name: '作品 S1' });
      }
      return undefined;
    },
  });

  assert.equal(hPending.sessionStorage.getItem('fk115_web_reader_return_v1'), null);
  assert.equal(detailCallsPending, 1);

  await hPending.advanceTime(449);
  assert.equal(detailCallsPending, 1);
  await hPending.advanceTime(1);
  assert.equal(detailCallsPending, 2, 'residual syncPending hint must trigger one 450ms recheck');

  // One-shot only: advancing further must not poll.
  await hPending.advanceTime(5000);
  assert.equal(detailCallsPending, 2);

  // Settled hint (syncPending: false) needs no recheck.
  let detailCallsSettled = 0;
  const hSettled = await bootWithPrefs(t, {
    url: '/series/s1',
    auth: { userId: 'u1', showNsfw: false },
    sessionStorage: {
      fk115_web_reader_return_v1: JSON.stringify({
        userId: 'u1',
        seriesId: 's1',
        syncPending: false,
        ts: Date.parse('2026-12-27T04:00:00.000Z'),
      }),
    },
    onApi: (req) => {
      if (req.pathname === '/admin/api/series/s1/detail') {
        detailCallsSettled += 1;
        return makeSeriesDetail('s1', { name: '作品 S1' });
      }
      return undefined;
    },
  });

  assert.equal(hSettled.sessionStorage.getItem('fk115_web_reader_return_v1'), null);
  assert.equal(detailCallsSettled, 1);
  await hSettled.advanceTime(2000);
  assert.equal(detailCallsSettled, 1);
});

test('shelf navigate records the source path so explicit back links can use history.back', async (t) => {
  const h = await bootWithPrefs(t, {
    url: '/libraries/lib1',
    onApi: (req) => {
      if (req.pathname === '/api/v1/libraries') return [{ id: 'lib1', name: '主库', providerType: '115' }];
      if (req.pathname === '/api/v1/series') return { content: [{ id: 's1', name: 'S1' }], totalElements: 1, totalPages: 1 };
      if (req.pathname === '/admin/api/series/s1/detail') return makeSeriesDetail('s1');
      return undefined;
    },
  });

  await h.MA.core.navigate('/series/s1');
  await h.settle();
  const pushed = h.window.history.pushCalls.at(-1);
  assert.ok(pushed, 'expected history.pushState call');
  assert.equal(pushed.url, '/series/s1');
  assert.equal(pushed.state.fromPath, '/libraries/lib1');
  assert.equal(h.window.location.pathname, '/series/s1');
});

test('explicit data-nav-back links reuse history when fromPath matches and navigate otherwise', async (t) => {
  const h = await bootWithPrefs(t, {
    url: '/series/S1',
    onApi: (req) => {
      if (req.pathname === '/admin/api/series/S1/detail') return makeSeriesDetail('S1');
      if (req.pathname === '/admin/api/series/S2/detail') return makeSeriesDetail('S2');
      if (req.pathname === '/admin/api/books/B1/detail') return makeBookDetail('B1', 'S1');
      return undefined;
    },
  });

  // Navigate S1 -> B1 so history.length === 2 and state.fromPath === '/series/S1'.
  await h.MA.core.navigate('/book/B1');
  await h.settle();
  assert.equal(h.window.history.length, 2);
  assert.equal(h.window.history.state.fromPath, '/series/S1');

  let backCalls = 0;
  const origBack = h.window.history.back.bind(h.window.history);
  h.window.history.back = () => {
    backCalls += 1;
    origBack();
  };

  // Matching fromPath uses history.back() instead of pushing a new entry.
  const backLink = h.document.createElement('a');
  backLink.setAttribute('href', '/series/S1');
  backLink.setAttribute('data-nav', '');
  backLink.setAttribute('data-nav-back', '');
  h.assertNodePresent('#page-content').appendChild(backLink);
  const pushCountBefore = h.window.history.pushCalls.length;
  await h.click(backLink);
  assert.equal(backCalls, 1);
  assert.equal(h.window.history.pushCalls.length, pushCountBefore);
  assert.equal(h.window.location.pathname, '/series/S1');
  assert.equal(h.window.history.length, 1);

  // Mismatched href navigates normally via pushState instead of history.back().
  await h.MA.core.navigate('/book/B1');
  await h.settle();
  const mismatchLink = h.document.createElement('a');
  mismatchLink.setAttribute('href', '/series/S2');
  mismatchLink.setAttribute('data-nav', '');
  mismatchLink.setAttribute('data-nav-back', '');
  h.assertNodePresent('#page-content').appendChild(mismatchLink);
  const pushBeforeMismatch = h.window.history.pushCalls.length;
  await h.click(mismatchLink);
  assert.equal(backCalls, 1, 'mismatched back target must not call history.back()');
  assert.equal(h.window.history.pushCalls.length, pushBeforeMismatch + 1);
  assert.equal(h.window.location.pathname, '/series/S2');

  // Direct cold entry (history.length === 1) navigates instead of calling history.back().
  const cold = await bootWithPrefs(t, {
    url: '/book/B1',
    onApi: (req) => {
      if (req.pathname === '/admin/api/books/B1/detail') return makeBookDetail('B1', 'S1');
      if (req.pathname === '/admin/api/series/S1/detail') return makeSeriesDetail('S1');
      return undefined;
    },
  });
  cold.window.history.replaceState({ fromPath: '/series/S1' }, '', '/book/B1');
  assert.equal(cold.window.history.length, 1);
  let coldBackCalls = 0;
  cold.window.history.back = () => { coldBackCalls += 1; };
  const coldLink = cold.document.createElement('a');
  coldLink.setAttribute('href', '/series/S1');
  coldLink.setAttribute('data-nav', '');
  coldLink.setAttribute('data-nav-back', '');
  cold.assertNodePresent('#page-content').appendChild(coldLink);
  await cold.click(coldLink);
  assert.equal(coldBackCalls, 0);
  assert.equal(cold.window.location.pathname, '/series/S1');
});

test('P1A bfcache handles 401/403 redirect, non-2xx fail-closed (409/429/500/502/TypeError), downgrade, uncovered routes, and non-mismatch 409', async (t) => {
  // 1. 401 / 403 on auth status clears DOM and redirects to /login?redirect=...
  for (const statusCode of [401, 403]) {
    let deny = false;
    const h = await bootWithPrefs(t, {
      url: '/series/s1?v=2',
      auth: { userId: 'u1', isAdmin: false, allowNsfw: false, showNsfw: false },
      onApi: (req) => {
        if (req.pathname === '/admin/api/auth/status' && deny) {
          return mockResponse(statusCode, { error: 'DENIED', message: 'denied' });
        }
        if (req.pathname === '/admin/api/series/s1/detail') return makeSeriesDetail('s1', { name: '敏感作品' });
        return undefined;
      },
      clearBootLogs: true,
    });
    deny = true;
    dispatchPageshow(h, true);
    await h.settle();
    assert.equal(h.MA.state.auth.authenticated, false);
    assert.equal(h.window.location.pathname + h.window.location.search, '/login?redirect=%2Fseries%2Fs1%3Fv%3D2');
    assert.equal(h.assertNodePresent('#app').textContent.includes('敏感作品'), false);
  }

  // 2. Non-2xx (409/429/500/502) and network TypeError fail closed: keep URL, unmask & render retry UI.
  for (const spec of [
    mockResponse(409, { message: 'conflict' }),
    mockResponse(429, { message: 'rate limit' }),
    mockResponse(500, { message: 'server error' }),
    mockResponse(502, { message: 'bad gateway' }),
    'type-error',
  ]) {
    let fail = false;
    const h = await bootWithPrefs(t, {
      url: '/series/s1',
      auth: { userId: 'u1', isAdmin: false, allowNsfw: false, showNsfw: false },
      onApi: (req) => {
        if (req.pathname === '/admin/api/auth/status' && fail) {
          return spec === 'type-error' ? Promise.reject(new TypeError('Failed to fetch')) : spec;
        }
        if (req.pathname === '/admin/api/series/s1/detail') return makeSeriesDetail('s1', { name: '敏感作品' });
        return undefined;
      },
      clearBootLogs: true,
    });
    fail = true;
    dispatchPageshow(h, true);
    await h.settle();

    const appEl = h.assertNodePresent('#app');
    assert.equal(h.window.location.pathname, '/series/s1', 'transient errors must preserve original URL');
    assert.equal(appEl.style.visibility, '');
    assert.equal(appEl.hasAttribute('inert'), false);
    assert.equal(h.document.title, 'MangaAlpha');
    assert.equal(appEl.textContent.includes('敏感作品'), false);
    h.assertNodePresent('#btn-bfcache-retry');
    h.assertNodePresent('a[href="/"][data-nav]');
  }

  // 3. Permission downgrade (isAdmin true->false, allowNsfw true->false) bumps coverVer and reruns full route().
  for (const downgrade of [
    { from: { isAdmin: true, allowNsfw: true, showNsfw: true }, to: { isAdmin: false, role: 'user', allowNsfw: true, showNsfw: true } },
    { from: { isAdmin: false, role: 'user', allowNsfw: true, showNsfw: true }, to: { isAdmin: false, role: 'user', allowNsfw: false, showNsfw: true } },
  ]) {
    let nextAuth = null;
    const h = await bootWithPrefs(t, {
      url: '/series/s1',
      auth: { userId: 'u1', ...downgrade.from },
      onApi: (req) => {
        if (req.pathname === '/admin/api/auth/status' && nextAuth) return nextAuth;
        if (req.pathname === '/admin/api/series/s1/detail') return makeSeriesDetail('s1', { name: '作品 S1' });
        return undefined;
      },
      clearBootLogs: true,
    });
    const prevCoverVer = h.MA.state.coverVer;
    const prevRouteSeq = h.MA.state.routeSeq;
    nextAuth = { ...DEFAULT_AUTH, userId: 'u1', ...downgrade.to };
    dispatchPageshow(h, true);
    await h.settle();
    assert.ok(h.MA.state.routeSeq > prevRouteSeq, 'permission downgrade must rerun full route()');
    assert.ok(h.MA.state.coverVer > prevCoverVer, 'permission downgrade must bump cover version');
  }

  // 4. Uncovered routes (/admin, /account, /collections, /readlists, /kobo-send) rerun full route() on bfcache.
  for (const uncovered of ['/admin', '/account', '/collections', '/readlists', '/kobo-send']) {
    const h = await bootWithPrefs(t, {
      url: uncovered,
      auth: { userId: 'u1', isAdmin: true, allowNsfw: false, showNsfw: false },
      onApi: (req) => {
        if (req.pathname === '/admin/api/account/profile') return { userId: 'u1', username: 'admin', role: 'admin', isAdmin: true };
        if (req.pathname === '/admin/api/account/api-keys') return [];
        if (req.pathname === '/admin/api/kobo/devices') return [];
        return undefined;
      },
      clearBootLogs: true,
    });
    const prevRouteSeq = h.MA.state.routeSeq;
    dispatchPageshow(h, true);
    await h.settle();
    assert.ok(h.MA.state.routeSeq > prevRouteSeq, `${uncovered}: uncovered route must rerun full route()`);
  }

  // 5. Non-USER_CONTEXT_MISMATCH 409 in detail refresh must NOT bypass fail-closed retry UI.
  let conflictDetail = false;
  const h409 = await bootWithPrefs(t, {
    url: '/series/s1',
    auth: { userId: 'u1', isAdmin: false, allowNsfw: false, showNsfw: false },
    onApi: (req) => {
      if (req.pathname === '/admin/api/series/s1/detail') {
        if (conflictDetail) return mockResponse(409, { code: 'CONFLICT', message: 'stale version' });
        return makeSeriesDetail('s1', { name: '敏感详情' });
      }
      return undefined;
    },
    clearBootLogs: true,
  });
  conflictDetail = true;
  dispatchPageshow(h409, true);
  await h409.settle();
  assert.match(h409.assertNodePresent('#app').innerHTML, /暂时无法验证当前页面的最新内容与访问权限/);
  h409.assertNodePresent('#btn-bfcache-retry');
  assert.equal(h409.document.title, 'MangaAlpha');
});

test('P1A smooth visibilitychange preserves DOM/modal on transient failures and clears on 401 or downgrade', async (t) => {
  // 1. 502 / TypeError / timeout keep active DOM & open modal untouched.
  for (const mode of ['502', 'net', 'timeout']) {
    let fail = false;
    const h = await bootWithPrefs(t, {
      url: '/series/s1',
      auth: { userId: 'u1', isAdmin: true, allowNsfw: true, showNsfw: true },
      onApi: (req) => {
        if (req.pathname === '/admin/api/auth/status' && fail) {
          if (mode === '502') return mockResponse(502, { message: 'bad gateway' });
          if (mode === 'net') return Promise.reject(new TypeError('Failed to fetch'));
          return createDeferred().promise;
        }
        if (req.pathname === '/admin/api/series/s1/detail') return makeSeriesDetail('s1', { name: '在读作品' });
        return undefined;
      },
      clearBootLogs: true,
    });
    h.MA.core.openModal({ title: '编辑弹窗', bodyHTML: '<p id="keep-modal">keep</p>' });
    await h.advanceTime(6000);
    fail = true;
    dispatchVisibilityChange(h, 'visible');
    if (mode === 'timeout') await h.advanceTime(8000);
    await h.settle();

    assert.match(h.assertNodePresent('#page-content').textContent, /在读作品/, mode);
    h.assertNodePresent('#keep-modal');
    assert.equal(h.MA.state.auth.authenticated, true, mode);
  }

  // 2. Throttle avoids duplicate checks within 5000ms.
  const throttled = await bootWithPrefs(t, {
    url: '/series/s1',
    auth: { userId: 'u1', isAdmin: false, role: 'user', allowNsfw: false, showNsfw: false },
    onApi: (req) => (req.pathname === '/admin/api/series/s1/detail' ? makeSeriesDetail('s1') : undefined),
    clearBootLogs: true,
  });
  await throttled.MA.core.handleVisibilityAuthCheck({ minIntervalMs: 5000 });
  await throttled.MA.core.handleVisibilityAuthCheck({ minIntervalMs: 5000 });
  assert.equal(throttled.requests.filter((r) => r.pathname === '/admin/api/auth/status').length, 1);

  // 3. Explicit 401 clears DOM and redirects to /login?redirect=/admin.
  let fail401 = false;
  const unauth = await bootWithPrefs(t, {
    url: '/admin',
    auth: { userId: 'u1', isAdmin: true },
    onApi: (req) => {
      if (req.pathname === '/admin/api/auth/status' && fail401) {
        return mockResponse(401, { error: 'UNAUTHORIZED', message: 'unauthorized' });
      }
      return undefined;
    },
    clearBootLogs: true,
  });
  await unauth.advanceTime(6000);
  fail401 = true;
  await unauth.MA.core.handleVisibilityAuthCheck({ minIntervalMs: 0 });
  await unauth.settle();
  assert.equal(unauth.window.location.pathname, '/login');
  assert.equal(unauth.MA.state.auth.authenticated, false);

  // 4. isAdmin downgrade clears DOM, bumps cover version, and reroutes.
  let downgradedAuth = null;
  const adminDropped = await bootWithPrefs(t, {
    url: '/admin',
    auth: { userId: 'u1', isAdmin: true },
    onApi: (req) => {
      if (req.pathname === '/admin/api/auth/status' && downgradedAuth) return downgradedAuth;
      return undefined;
    },
    clearBootLogs: true,
  });
  const prevVer = adminDropped.MA.state.coverVer;
  const prevSeq = adminDropped.MA.state.routeSeq;
  downgradedAuth = { ...DEFAULT_AUTH, userId: 'u1', isAdmin: false, role: 'user', allowNsfw: false, showNsfw: false };
  await adminDropped.MA.core.handleVisibilityAuthCheck({ minIntervalMs: 0 });
  await adminDropped.settle();
  assert.ok(adminDropped.MA.state.coverVer > prevVer, 'permission downgrade must bump cover version');
  assert.ok(adminDropped.MA.state.routeSeq > prevSeq);

  // 5. Account switch on bfcache bumps cover version and reroutes.
  let switchedAuth = null;
  const userSwitched = await bootWithPrefs(t, {
    url: '/series/s1',
    auth: { userId: 'u1', showNsfw: true },
    localStorage: { fk115_cover_ver_u2: '100' },
    onApi: (req) => {
      if (req.pathname === '/admin/api/auth/status' && switchedAuth) return switchedAuth;
      if (req.pathname === '/admin/api/series/s1/detail') return makeSeriesDetail('s1');
      return undefined;
    },
    clearBootLogs: true,
  });
  const prevUserVer = userSwitched.MA.state.coverVer;
  await userSwitched.advanceTime(10);
  switchedAuth = { ...DEFAULT_AUTH, userId: 'u2', isAdmin: false, role: 'user', allowNsfw: false, showNsfw: false };
  dispatchPageshow(userSwitched, true);
  await userSwitched.settle();
  assert.ok(userSwitched.MA.state.coverVer > prevUserVer, 'bfcache account switch must bump cover version');
  assert.ok(Number(userSwitched.localStorage.getItem('fk115_cover_ver_u2')) > 100, 'u2 stored cover version must be bumped');
  assert.equal(userSwitched.MA.state.auth.userId, 'u2');
});

test('P2A AbortController timeout & anti-double-click retry cover bfcache detail, cold route, recovery, and login', async (t) => {
  // 1. bfcache auth 200 -> detail request hangs past timeout -> aborts, shows retry UI, anti-double-click locks retry.
  let detailMode = 'ok';
  let retryDetailGate = null;
  const h = await bootWithPrefs(t, {
    url: '/series/s1',
    auth: { userId: 'u1', showNsfw: false },
    onApi: (req) => {
      if (req.pathname === '/admin/api/series/s1/detail') {
        if (detailMode === 'hang') return createDeferred().promise;
        if (detailMode === 'retry-gate') return retryDetailGate.promise;
        return makeSeriesDetail('s1', { name: '作品 S1' });
      }
      return undefined;
    },
    clearBootLogs: true,
  });

  detailMode = 'hang';
  dispatchPageshow(h, true);
  await h.flushMicrotasks();
  const hungDetailReq = h.requests.find((r) => r.pathname === '/admin/api/series/s1/detail');
  assert.ok(hungDetailReq, 'expected detail refresh request after auth status 200');

  await h.advanceTime(8000);
  await h.settle();

  assert.equal(hungDetailReq.aborted, true, 'detail timeout must abort underlying AbortController');
  const appEl = h.assertNodePresent('#app');
  assert.equal(appEl.style.visibility, '');
  assert.equal(appEl.hasAttribute('inert'), false);
  assert.equal(h.document.title, 'MangaAlpha');
  assert.match(appEl.innerHTML, /连接超时/);

  // Anti-double-click lock during retry.
  detailMode = 'retry-gate';
  retryDetailGate = createDeferred();
  h.clearLogs();
  const retryBtn = h.assertNodePresent('#btn-bfcache-retry');
  retryBtn.click();
  retryBtn.click();
  await h.flushMicrotasks();
  assert.equal(
    h.requests.filter((r) => r.pathname === '/admin/api/auth/status').length,
    1,
    'double clicking retry while in flight must only invoke route once',
  );
  retryDetailGate.resolve(makeSeriesDetail('s1', { name: '重试成功作品' }));
  await h.settle();
  assert.match(h.document.title, /重试成功作品/);

  // 2. Cold-start route hanging on /series/s1 shows retry card without bouncing to /setup or /login.
  const coldHang = createWithPrefs(t, {
    url: '/series/s1',
    onApi: (req) => {
      if (req.pathname === '/admin/api/auth/status') return createDeferred().promise;
      return undefined;
    },
  });
  await coldHang.flushMicrotasks();
  await coldHang.advanceTime(8000);
  await coldHang.settle();
  assert.equal(coldHang.window.location.pathname, '/series/s1');
  coldHang.assertNodeAbsent('#login-form');
  coldHang.assertNodePresent('#btn-bfcache-retry');
  assert.match(coldHang.assertNodePresent('#app').innerHTML, /超时/);

  // 3. recoverUnauthorized -> /login with claimed:true & hanging auth/status falls through to login box.
  let hangAuthAfter401 = false;
  const recovered = await bootWithPrefs(t, {
    url: '/series/s1',
    onApi: (req) => {
      if (req.pathname === '/admin/api/auth/status' && hangAuthAfter401) return createDeferred().promise;
      if (req.pathname === '/admin/api/series/s1/detail') return makeSeriesDetail('s1');
      if (req.pathname === '/api/v1/trigger-401') return mockResponse(401, { error: 'UNAUTHORIZED' });
      return undefined;
    },
  });
  hangAuthAfter401 = true;
  await assert.rejects(recovered.MA.core.api('/api/v1/trigger-401'));
  await recovered.advanceTime(8000);
  await recovered.settle();
  assert.equal(recovered.window.location.pathname, '/login');
  recovered.assertNodePresent('#login-form');

  // 4. Login form submission aborts on timeout, shows error toast, and re-enables submit button.
  const hLogin = await bootWithPrefs(t, {
    url: '/login',
    auth: null,
    onApi: (req) => {
      if (req.pathname === '/admin/api/auth/login') return createDeferred().promise;
      return undefined;
    },
    clearBootLogs: true,
  });
  await hLogin.input('#login-user', 'alice');
  await hLogin.input('#login-pass', 'password123');
  const loginForm = hLogin.assertNodePresent('#login-form');
  loginForm.requestSubmit();
  await hLogin.flushMicrotasks();
  assert.equal(hLogin.assertNodePresent('#login-submit').disabled, true);
  const loginReq = hLogin.requests.find((r) => r.pathname === '/admin/api/auth/login');
  assert.ok(loginReq, 'expected POST /admin/api/auth/login');

  await hLogin.advanceTime(8000);
  await hLogin.settle();
  assert.equal(loginReq.aborted, true);
  assert.equal(hLogin.assertNodePresent('#login-submit').disabled, false);
  assert.ok(hLogin.toastHistory.some((item) => item.kind === 'error' && /超时/.test(item.text)));
  assert.equal(hLogin.window.location.pathname, '/login');
});

test('route or filter change aborts in-flight infinite scroll page and blocks stale 401 takeover or DOM pollution', async (t) => {
  const page1Gate = createDeferred();
  const h = await bootWithPrefs(t, {
    url: '/libraries/lib1',
    prefs: { shelfInfiniteScroll: true, shelfPageSize: 12 },
    onApi: (req) => {
      if (req.pathname === '/api/v1/libraries') return [{ id: 'lib1', name: '主库', providerType: '115' }];
      if (req.pathname === '/api/v1/series') {
        const p = Number(req.searchParams.get('page'));
        if (p === 1 && !req.searchParams.get('search')) return page1Gate.promise;
        if (req.searchParams.get('search') === 'filtered') {
          return { content: [{ id: 's_filtered', name: 'Filtered Work' }], totalElements: 1, totalPages: 1 };
        }
        return { content: [{ id: 's0', name: 'Initial Work' }], totalElements: 3, totalPages: 3 };
      }
      return undefined;
    },
    clearBootLogs: true,
  });

  h.assertNodePresent('#shelf-sentinel').setBoundingRect({ top: 3000, left: 0, width: 320, height: 20 });
  const oldAbort = h.MA.state.shelfAbort;
  h.intersectionObservers[0].trigger(true);
  await h.flushMicrotasks();
  const inFlightPage1 = h.requests.find((r) => r.pathname === '/api/v1/series' && r.searchParams.get('page') === '1');
  assert.ok(inFlightPage1, 'expected page 1 load-more request to be in flight');

  // User submits a filter while page 1 is in flight -> old AbortController aborts immediately.
  await h.input('#f-q', 'filtered');
  await h.submit('#filter-form');
  assert.equal(oldAbort.signal.aborted, true);
  assert.equal(inFlightPage1.aborted, true);

  // Even if the stale page 1 returns a 401 afterwards, it must neither redirect to /login nor pollute the filtered grid.
  page1Gate.resolve(mockResponse(401, { error: 'UNAUTHORIZED' }));
  await h.settle();
  assert.equal(h.window.location.pathname, '/libraries/lib1');
  assert.equal(h.MA.state.auth.authenticated, true);
  const cards = h.document.querySelectorAll('#library-cards [data-series-id]').map((c) => c.getAttribute('data-series-id'));
  assert.deepEqual(cards, ['s_filtered']);
});

test('live 401 and 409 USER_CONTEXT_MISMATCH trigger session recovery and re-route cleanly', async (t) => {
  // 1. Live 409 USER_CONTEXT_MISMATCH scrubs DOM and re-fetches /admin/api/auth/status.
  let switchedTo = null;
  const h409 = await bootWithPrefs(t, {
    url: '/libraries/lib1',
    auth: { userId: 'u1' },
    onApi: (req) => {
      if (req.pathname === '/admin/api/auth/status' && switchedTo) return switchedTo;
      if (req.pathname === '/api/v1/libraries') return [{ id: 'lib1', name: '主库', providerType: '115' }];
      if (req.pathname === '/api/v1/series') {
        return { content: [{ id: 's1', name: switchedTo ? 'U2 Work' : 'U1 Work' }], totalElements: 1, totalPages: 1 };
      }
      if (req.pathname === '/api/v1/stale-write') {
        return mockResponse(409, { error: 'USER_CONTEXT_MISMATCH' });
      }
      return undefined;
    },
    clearBootLogs: true,
  });

  switchedTo = { ...DEFAULT_AUTH, userId: 'u2', username: 'reader2', isAdmin: false, role: 'user' };
  await assert.rejects(
    h409.MA.core.api('/api/v1/stale-write'),
    (err) => err && err.status === 409 && err.code === 'USER_CONTEXT_MISMATCH' && err.recovered === true,
  );
  await h409.settle();
  assert.equal(h409.MA.state.auth.userId, 'u2');
  assert.match(h409.assertNodePresent('#library-cards').textContent, /U2 Work/);
  assert.equal(h409.assertNodePresent('#library-cards').getAttribute('data-user-id'), 'u2');

  // 2. Live 401 clears DOM and redirects to /login?redirect=...
  const h401 = await bootWithPrefs(t, {
    url: '/libraries/lib1?q=test',
    auth: { userId: 'u1' },
    onApi: (req) => {
      if (req.pathname === '/admin/api/auth/status') return { claimed: true, authenticated: false, userId: '' };
      if (req.pathname === '/api/v1/expired-call') return mockResponse(401, { error: 'UNAUTHORIZED' });
      return undefined;
    },
    clearBootLogs: true,
  });
  h401.MA.state.auth = { ...DEFAULT_AUTH, userId: 'u1' };
  await assert.rejects(
    h401.MA.core.api('/api/v1/expired-call'),
    (err) => err && err.status === 401 && err.recovered === true,
  );
  await h401.settle();
  assert.equal(h401.window.location.pathname, '/login');
  assert.match(h401.window.location.search, /redirect=%2Flibraries%2Flib1%3Fq%3Dtest/);
  h401.assertNodePresent('#login-form');
});

test('clicking a shelf card into series detail and calling history.back() restores shelf anchor pages', async (t) => {
  const requestedPages = [];
  const h = await bootWithPrefs(t, {
    url: '/libraries/lib1',
    prefs: { shelfInfiniteScroll: true, shelfPageSize: 12 },
    onApi: (req) => {
      if (req.pathname === '/api/v1/libraries') return [{ id: 'lib1', name: '主库', providerType: '115' }];
      if (req.pathname === '/api/v1/series') {
        const p = Number(req.searchParams.get('page'));
        requestedPages.push(p);
        return { content: [{ id: `s${p}`, libraryId: 'lib1', name: `Series ${p}` }], totalElements: 5, totalPages: 5 };
      }
      if (req.pathname === '/admin/api/series/s1/detail') return makeSeriesDetail('s1', { name: 'Series 1' });
      return undefined;
    },
  });

  h.assertNodePresent('#shelf-sentinel').setBoundingRect({ top: 3000, left: 0, width: 320, height: 20 });
  h.intersectionObservers[0].trigger(true);
  await h.settle();
  assert.equal(h.document.querySelectorAll('#library-cards [data-series-id]').length, 2);

  // Clicking the 2nd card records shelfAnchor into history.state and navigates to /series/s1.
  const card1 = h.assertNodePresent('#library-cards a.poster-card[data-series-id="s1"]');
  await h.click(card1);
  assert.equal(h.window.location.pathname, '/series/s1');
  assert.match(h.document.title, /Series 1/);

  // Browser back dispatches popstate with saved shelfAnchor and restores both pages [0, 1].
  requestedPages.length = 0;
  h.window.history.back();
  await h.settle();
  assert.equal(h.window.location.pathname, '/libraries/lib1');
  assert.deepEqual(requestedPages, [0, 1]);
  assert.equal(h.document.querySelectorAll('#library-cards [data-series-id]').length, 2);
});
