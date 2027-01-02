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

const DISPLAY_PREF_KEYS = {
  shelfPageSize: 'webui.shelf.pageSize',
  shelfInfiniteScroll: 'webui.shelf.infiniteScroll',
  shelfExpandAdvanced: 'webui.shelf.expandAdvanced',
  homeContinueSize: 'webui.home.continueSize',
  homeUpdatedSize: 'webui.home.updatedSize',
  homeAddedSize: 'webui.home.addedSize',
  seriesBooksView: 'webui.series.booksView',
  coverFit: 'webui.ui.coverFit',
};

function serializePrefValue(val) {
  if (typeof val === 'boolean') return val ? '1' : '0';
  return String(val);
}

function makeDisplayPrefsEnv(userId, prefs = {}) {
  const localStorage = {};
  const clientSettings = {};
  for (const [name, rawVal] of Object.entries(prefs)) {
    const remoteKey = DISPLAY_PREF_KEYS[name];
    if (!remoteKey) continue;
    const serialized = serializePrefValue(rawVal);
    if (userId) {
      localStorage[`fk115_display.${userId}.${name}`] = serialized;
    }
    clientSettings[remoteKey] = { value: serialized };
  }
  return { localStorage, clientSettings };
}

function makeSeriesDetail(seriesId, overrides = {}) {
  const name = overrides.name || `作品 ${seriesId}`;
  const libraryId = overrides.libraryId || 'lib1';
  const books = overrides.books || [{
    id: `${seriesId}_b1`,
    seriesId,
    libraryId,
    name: 'Vol 1',
    size: '12 MB',
    media: { pagesCount: 24, mediaType: 'application/zip' },
    readProgress: overrides.readProgress ?? null,
    metadata: { title: 'Vol 1' },
  }];
  return {
    series: {
      id: seriesId,
      libraryId,
      name,
      booksCount: books.length,
      booksReadCount: books.filter((b) => Boolean(b.readProgress && b.readProgress.completed)).length,
      booksUnreadCount: books.filter((b) => !(b.readProgress && b.readProgress.completed)).length,
      oneshot: Boolean(overrides.oneshot),
      bgmSubjectId: overrides.bgmSubjectId || 0,
      metadata: { title: overrides.title || name },
      booksMetadata: {},
      ...(overrides.series || {}),
    },
    originalName: name,
    rawMeta: { bgmSubjectId: overrides.bgmSubjectId || 0, ...(overrides.rawMeta || {}) },
    books,
    bookExtras: overrides.bookExtras || {},
    booksTotal: overrides.booksTotal ?? books.length,
    hasMoreBooks: Boolean(overrides.hasMoreBooks),
    readBooksCount: overrides.readBooksCount ?? books.filter((b) => Boolean(b.readProgress && b.readProgress.completed)).length,
    startTarget: overrides.startTarget || {
      bookId: books[0].id,
      bookName: books[0].name,
      page: (books[0].readProgress && books[0].readProgress.page) || 1,
      completed: Boolean(books[0].readProgress && books[0].readProgress.completed),
      inProgress: Boolean(books[0].readProgress && !books[0].readProgress.completed && books[0].readProgress.page > 0),
    },
    library: overrides.library || { id: libraryId, name: '主库', providerType: '115' },
  };
}

function makeBookDetail(bookId, seriesId = 's1', overrides = {}) {
  const name = overrides.name || `Vol ${bookId}`;
  const libraryId = overrides.libraryId || 'lib1';
  return {
    book: {
      id: bookId,
      seriesId,
      libraryId,
      name,
      seriesTitle: overrides.seriesTitle || `作品 ${seriesId}`,
      size: '14 MB',
      media: { pagesCount: 30, mediaType: 'application/zip' },
      readProgress: overrides.readProgress ?? { page: 5, completed: false },
      metadata: { title: name },
      ...(overrides.book || {}),
    },
    series: { id: seriesId, name: overrides.seriesTitle || `作品 ${seriesId}`, libraryId },
    library: { id: libraryId, name: '主库', providerType: '115' },
    rawBookMeta: overrides.rawBookMeta || {},
  };
}

function makeHistoryGroup(seriesId, bookId, overrides = {}) {
  const readDate = overrides.readDate || '2026-12-27T03:00:00.000Z';
  const dayKey = overrides.dayKey || '2026-12-27';
  return {
    dayKey,
    groupKey: overrides.groupKey || seriesId,
    seriesTitle: overrides.seriesTitle || `系列 ${seriesId}`,
    mergedByBangumi: Boolean(overrides.mergedByBangumi),
    bgmSubjectId: overrides.bgmSubjectId || 0,
    primary: {
      id: bookId,
      seriesId,
      libraryId: overrides.libraryId || 'lib1',
      name: overrides.bookName || 'Vol 1',
      seriesTitle: overrides.seriesTitle || `系列 ${seriesId}`,
      media: { pagesCount: overrides.pagesCount || 30 },
      readProgress: overrides.readProgress || { page: 10, completed: false, readDate },
    },
    others: overrides.others || [],
  };
}

function attachGridColumnMock(h, getCols) {
  const origGetCS = h.window.getComputedStyle.bind(h.window);
  h.window.getComputedStyle = (el) => {
    if (el && (
      el.classList?.contains('poster-grid') ||
      el.id === 'library-cards' ||
      el.id === 'library-skeleton' ||
      el.id === 'library-updating' ||
      el.id === 'series-books-body' ||
      el.id === 'series-books-measure'
    )) {
      const cols = Number(getCols(el) || 0);
      if (cols > 0) {
        return {
          gridTemplateColumns: Array.from({ length: cols }, () => '170px').join(' '),
          getPropertyValue: (p) => (p === 'grid-template-columns' ? Array.from({ length: cols }, () => '170px').join(' ') : ''),
        };
      }
      return { gridTemplateColumns: 'none', getPropertyValue: () => '' };
    }
    return origGetCS(el);
  };
}

async function bootWithPrefs(t, opts = {}) {
  const auth = opts.auth === null ? null : { ...DEFAULT_AUTH, userId: 'u1', ...(opts.auth || {}) };
  const uid = auth && auth.authenticated ? auth.userId : '';
  const { localStorage: prefLocal, clientSettings } = makeDisplayPrefsEnv(uid, opts.prefs || {});
  const userOnApi = opts.onApi;
  const h = await bootSpaHarness({
    ...opts,
    auth,
    localStorage: { ...prefLocal, ...(opts.localStorage || {}) },
    onApi: async (req) => {
      if (userOnApi) {
        const res = await userOnApi(req);
        if (res !== undefined) return res;
      }
      if (req.pathname === '/api/v1/client-settings/user/list') return clientSettings;
      return undefined;
    },
  });
  t.after(() => h.dispose());
  return h;
}

function createWithPrefs(t, opts = {}) {
  const auth = opts.auth === null ? null : { ...DEFAULT_AUTH, userId: 'u1', ...(opts.auth || {}) };
  const uid = auth && auth.authenticated ? auth.userId : '';
  const { localStorage: prefLocal, clientSettings } = makeDisplayPrefsEnv(uid, opts.prefs || {});
  const userOnApi = opts.onApi;
  const h = createSpaHarness({
    ...opts,
    auth,
    localStorage: { ...prefLocal, ...(opts.localStorage || {}) },
    onApi: async (req) => {
      if (userOnApi) {
        const res = await userOnApi(req);
        if (res !== undefined) return res;
      }
      if (req.pathname === '/api/v1/client-settings/user/list') return clientSettings;
      return undefined;
    },
  });
  t.after(() => h.dispose());
  return h;
}

function dispatchPageshow(h, persisted = true) {
  h.window.dispatchEvent(new DomEvent('pageshow', { bubbles: false, persisted }));
}

function dispatchVisibilityChange(h, state = 'visible') {
  h.document.visibilityState = state;
  h.document.hidden = state !== 'visible';
  h.document.dispatchEvent(new DomEvent('visibilitychange', { bubbles: false }));
}

// ---------------------------------------------------------------------------
// 1. Bookshelf Initial Load, Infinite Scroll, Pagination & Random Roaming
// ---------------------------------------------------------------------------

test('initial library load error removes skeleton and reveals retry UI', async (t) => {
  let attempt = 0;
  const h = await bootWithPrefs(t, {
    url: '/libraries',
    prefs: { shelfInfiniteScroll: true, shelfPageSize: 12 },
    onApi: (req) => {
      if (req.pathname === '/api/v1/libraries') return [{ id: 'lib1', name: '主库', providerType: '115' }];
      if (req.pathname === '/api/v1/series') {
        attempt += 1;
        if (attempt === 1) return Promise.reject(new Error('network down'));
        return { content: [{ id: 's1', libraryId: 'lib1', name: 'Work 1' }], totalElements: 1, totalPages: 1 };
      }
      return undefined;
    },
  });

  h.assertNodeAbsent('#library-skeleton');
  const status = h.assertNodePresent('#library-list-status');
  assert.equal(status.classList.contains('visually-hidden'), false);
  assert.match(status.innerHTML, /列表加载失败：network down/);
  h.assertNodePresent('#library-list-status button');

  await h.click('#library-list-status button');
  const cards = h.assertNodePresent('#library-cards');
  assert.match(cards.innerHTML, /Work 1/);
  assert.equal(attempt, 2);
});

test('infinite scroll resets stale ?page=N to page 0 and strips URL param', async (t) => {
  const requestedPages = [];
  const h = await bootWithPrefs(t, {
    url: '/libraries?page=3&sort=createdDate,desc',
    prefs: { shelfInfiniteScroll: true, shelfPageSize: 12 },
    onApi: (req) => {
      if (req.pathname === '/api/v1/libraries') return [{ id: 'lib1', name: '主库', providerType: '115' }];
      if (req.pathname === '/api/v1/series') {
        const p = Number(req.searchParams.get('page'));
        requestedPages.push(p);
        return {
          content: [{ id: `s_${p}_1`, libraryId: 'lib1', name: `Work ${p}-1` }],
          totalElements: 2,
          totalPages: 2,
        };
      }
      return undefined;
    },
  });

  assert.equal(requestedPages[0], 0);
  assert.equal(h.window.location.pathname + h.window.location.search, '/libraries?sort=createdDate%2Cdesc');
  assert.ok(
    h.window.history.replaceCalls.some((c) => c.url === '/libraries?sort=createdDate%2Cdesc'),
    'expected history.replaceState to strip stale page param',
  );
});

test('infinite scroll continues when sentinel remains near viewport and stops on error', async (t) => {
  let failPage2 = true;
  const requestedPages = [];
  const h = await bootWithPrefs(t, {
    url: '/libraries/lib1',
    prefs: { shelfInfiniteScroll: true, shelfPageSize: 12 },
    onApi: (req) => {
      if (req.pathname === '/api/v1/libraries') return [{ id: 'lib1', name: '主库', providerType: '115' }];
      if (req.pathname === '/api/v1/series') {
        const p = Number(req.searchParams.get('page'));
        requestedPages.push(p);
        if (p === 0) return { content: [{ id: 's1', name: 'S1' }, { id: 's2', name: 'S2' }], totalElements: 5, totalPages: 3 };
        if (p === 1) return { content: [{ id: 's2', name: 'S2' }, { id: 's3', name: 'S3' }], totalElements: 5, totalPages: 3 };
        if (p === 2 && failPage2) return Promise.reject(new Error('timeout'));
        return { content: [{ id: 's4', name: 'S4' }, { id: 's5', name: 'S5' }], totalElements: 5, totalPages: 3 };
      }
      return undefined;
    },
  });

  const sentinel = h.assertNodePresent('#shelf-sentinel');
  sentinel.setBoundingRect({ top: 400, left: 0, width: 320, height: 20 });
  assert.equal(h.intersectionObservers.length, 1);
  const io = h.intersectionObservers[0];

  // Trigger page 1; deterministic RAF control lets us observe page 1 before RAF fires page 2.
  io.trigger(true);
  await h.flushMicrotasks();
  assert.deepEqual(requestedPages, [0, 1]);
  assert.equal(h.pendingRafCount, 1, 'next near-viewport check must be scheduled via RAF, not setTimeout(0)');

  // Step RAF -> sentinel is still near viewport (400 <= 800 + 800), so page 2 starts and fails.
  await h.stepRaf();
  assert.deepEqual(requestedPages, [0, 1, 2]);

  // Deduplicated s2 -> cards in grid are s1, s2, s3.
  const cards = h.document.querySelectorAll('#library-cards .poster-card');
  assert.deepEqual(cards.map((c) => c.getAttribute('data-series-id')), ['s1', 's2', 's3']);
  const status = h.assertNodePresent('#shelf-load-status');
  assert.match(status.innerHTML, /加载失败：timeout/);

  // While the error banner is up, the sentinel stays unobserved; a stray intersection cannot re-fire.
  assert.deepEqual(io.unobserved, [sentinel]);
  io.trigger(true);
  await h.settle();
  assert.deepEqual(requestedPages, [0, 1, 2]);

  // Retry succeeds and reaches completion.
  failPage2 = false;
  await h.click('#shelf-load-status button');
  assert.deepEqual(requestedPages, [0, 1, 2, 2]);
  assert.match(status.innerHTML, /已加载全部 <strong>5<\/strong> 部作品/);
  assert.equal(io.disconnected, true);
  assert.deepEqual(
    h.document.querySelectorAll('#library-cards .poster-card').map((c) => c.getAttribute('data-series-id')),
    ['s1', 's2', 's3', 's4', 's5'],
  );
});

test('fallback load-more button stays interactive across multiple pages without IntersectionObserver', async (t) => {
  const h = await bootWithPrefs(t, {
    url: '/libraries/lib1',
    disableIntersectionObserver: true,
    prefs: { shelfInfiniteScroll: true, shelfPageSize: 12 },
    onApi: (req) => {
      if (req.pathname === '/api/v1/libraries') return [{ id: 'lib1', name: '主库', providerType: '115' }];
      if (req.pathname === '/api/v1/series') {
        const p = Number(req.searchParams.get('page'));
        return { content: [{ id: `s${p}`, name: `S${p}` }], totalElements: 3, totalPages: 3 };
      }
      return undefined;
    },
  });

  assert.equal(h.intersectionObservers.length, 0);
  h.assertNodePresent('#shelf-load-more');
  await h.click('#shelf-load-more');

  // Button must still be present for page 2.
  h.assertNodePresent('#shelf-load-more');
  await h.click('#shelf-load-more');

  h.assertNodeAbsent('#shelf-load-more');
  const status = h.assertNodePresent('#shelf-load-status');
  assert.match(status.innerHTML, /已加载全部 <strong>3<\/strong> 部作品/);
});

test('renderHome waits for libraries before rendering card sources', async (t) => {
  const libsDeferred = createDeferred();
  const h = createWithPrefs(t, {
    url: '/',
    onApi: (req) => {
      if (req.pathname === '/api/v1/libraries') return libsDeferred.promise;
      if (req.pathname === '/api/v1/series') {
        return { content: [{ id: 's1', libraryId: 'lib1', name: 'Series A' }] };
      }
      if (req.pathname === '/admin/api/bookshelf/continue-reading') return { content: [] };
      return undefined;
    },
  });

  await h.settle();
  // #home-updated has not overwritten skeleton yet because /api/v1/libraries is still pending.
  assert.match(h.assertNodePresent('#home-updated').innerHTML, /poster-card-skeleton/);

  libsDeferred.resolve([{ id: 'lib1', name: '主库', providerType: '115' }]);
  await h.settle();
  assert.equal(h.assertNodePresent('#home-libs').innerHTML, '');
  assert.doesNotMatch(h.assertNodePresent('#page-content').innerHTML, /browse-head|继续上次的阅读进度|正在读取书库|lib-strip|全部书库/);
  assert.match(h.assertNodePresent('#home-updated').innerHTML, /主库 · 115 网盘/);
  assert.match(h.assertNodePresent('#home-added').innerHTML, /主库 · 115 网盘/);
});

test('renderHome skips skeletons and API calls for sections set to 0 and renders fallback card when all three are 0', async (t) => {
  const hPartial = createWithPrefs(t, {
    url: '/',
    prefs: { homeContinueSize: 0, homeUpdatedSize: 0, homeAddedSize: 12 },
    onApi: (req) => {
      if (req.pathname === '/api/v1/libraries') return [{ id: 'lib1', name: '主库', providerType: '115' }];
      if (req.pathname === '/api/v1/series') return { content: [{ id: 's1', libraryId: 'lib1', name: 'Added Only' }] };
      return undefined;
    },
  });
  await hPartial.settle();
  assert.equal(hPartial.assertNodePresent('#home-updated').innerHTML, '');
  assert.doesNotMatch(hPartial.assertNodePresent('#page-content').innerHTML, /poster-card-skeleton|正在读取书库|browse-head/);
  const partialUrls = hPartial.requests.map((r) => r.url);
  assert.equal(partialUrls.some((u) => u.includes('/admin/api/bookshelf/continue-reading')), false);
  assert.equal(partialUrls.some((u) => u.includes('sort=lastModifiedDate,desc')), false);
  assert.deepEqual(
    partialUrls.filter((u) => u.startsWith('/api/v1/series')),
    ['/api/v1/series?sort=createdDate,desc&size=22'],
  );
  assert.equal(hPartial.assertNodePresent('#home-libs').innerHTML, '');
  assert.match(hPartial.assertNodePresent('#home-added').innerHTML, /Added Only/);
  assert.equal(hPartial.assertNodePresent('#home-empty').innerHTML, '');

  const hAllZero = await bootWithPrefs(t, {
    url: '/',
    prefs: { homeContinueSize: 0, homeUpdatedSize: 0, homeAddedSize: 0 },
    onApi: (req) => {
      if (req.pathname === '/api/v1/libraries') return [{ id: 'lib1', name: '主库', providerType: '115' }];
      return undefined;
    },
  });
  assert.equal(hAllZero.assertNodePresent('#home-updated').innerHTML, '');
  assert.deepEqual(
    hAllZero.requests.filter((r) => r.pathname.startsWith('/api/v1/series') || r.pathname.includes('continue-reading')),
    [],
  );
  assert.equal(hAllZero.assertNodePresent('#home-libs').innerHTML, '');
  const emptyHTML = hAllZero.assertNodePresent('#home-empty').innerHTML;
  assert.match(emptyHTML, /首页展示板块已全部关闭/);
  assert.match(emptyHTML, /href="\/libraries"[^>]*>浏览书库<\/a>/);
  assert.match(emptyHTML, /href="\/account"[^>]*>账号设置<\/a>/);

  // Zero-library state keeps recovery card instead of "all sections disabled" card.
  const hNoLibs = await bootWithPrefs(t, {
    url: '/',
    prefs: { homeContinueSize: 0, homeUpdatedSize: 0, homeAddedSize: 0 },
    onApi: (req) => {
      if (req.pathname === '/api/v1/libraries') return [];
      return undefined;
    },
  });
  assert.match(hNoLibs.assertNodePresent('#home-libs').innerHTML, /欢迎来到 MangaAlpha 书架/);
  assert.equal(hNoLibs.assertNodePresent('#home-empty').innerHTML, '');
});

test('random roaming falls back to pagination so no work is silently dropped', async (t) => {
  const requestedPages = [];
  const h = await bootWithPrefs(t, {
    url: '/libraries/lib1?sort=random&page=2',
    prefs: { shelfInfiniteScroll: true, shelfPageSize: 12 },
    onApi: (req) => {
      if (req.pathname === '/api/v1/libraries') return [{ id: 'lib1', name: '主库', providerType: '115' }];
      if (req.pathname === '/api/v1/series') {
        const p = Number(req.searchParams.get('page'));
        requestedPages.push(p);
        return { content: [{ id: `s${p}`, name: `S${p}` }], totalElements: 10, totalPages: 5 };
      }
      return undefined;
    },
  });

  assert.deepEqual(requestedPages, [2]);
  h.assertNodeAbsent('#shelf-sentinel');
  h.assertNodeAbsent('#shelf-load-status');
  assert.equal(h.assertNodePresent('#library-cards').getAttribute('data-user-id'), 'u1');
  h.assertNodePresent('#pg-prev');
  h.assertNodePresent('#pg-next');
  assert.deepEqual(h.window.history.replaceCalls, []);

  await h.click('#pg-next');
  assert.equal(h.window.location.pathname, '/libraries/lib1');
  assert.match(h.window.location.search, /sort=random/);
  assert.match(h.window.location.search, /page=3/);
  assert.deepEqual(requestedPages, [2, 3]);
});

test('cards rendered for another account are never reused after a cross-tab switch', async (t) => {
  let pendingSeries = null;
  const h = await bootWithPrefs(t, {
    url: '/libraries/lib1',
    onApi: (req) => {
      if (req.pathname === '/api/v1/libraries') return [{ id: 'lib1', name: '主库', providerType: '115' }];
      if (req.pathname === '/api/v1/series') {
        if (pendingSeries) return pendingSeries.promise;
        return { content: [{ id: 's1', libraryId: 'lib1', name: 'Work 1' }], totalElements: 1, totalPages: 1 };
      }
      return undefined;
    },
  });

  const cards = h.assertNodePresent('#library-cards');
  assert.equal(cards.getAttribute('data-user-id'), 'u1');
  assert.match(cards.innerHTML, /Work 1/);

  // A sibling tab switched to another account: refresh must not clone u1 cards.
  h.MA.state.auth.userId = 'u2';
  pendingSeries = createDeferred();
  const refreshPromise = h.MA.shelf.renderLibraries('lib1');
  await h.flushMicrotasks();
  h.assertNodeAbsent('#library-updating');
  h.assertNodePresent('#library-skeleton');

  pendingSeries.resolve({ content: [], totalElements: 0, totalPages: 0 });
  await refreshPromise;
});

test('same-account refresh keeps the previous cards as a stale preview', async (t) => {
  let pendingSeries = null;
  const h = await bootWithPrefs(t, {
    url: '/libraries/lib1',
    onApi: (req) => {
      if (req.pathname === '/api/v1/libraries') return [{ id: 'lib1', name: '主库', providerType: '115' }];
      if (req.pathname === '/api/v1/series') {
        if (pendingSeries) return pendingSeries.promise;
        return { content: [{ id: 's1', libraryId: 'lib1', name: 'Work 1' }], totalElements: 1, totalPages: 1 };
      }
      return undefined;
    },
  });

  pendingSeries = createDeferred();
  const refreshPromise = h.MA.shelf.renderLibraries('lib1');
  await h.flushMicrotasks();
  const stale = h.assertNodePresent('#library-updating');
  assert.equal(stale.getAttribute('data-user-id'), 'u1');
  assert.match(stale.innerHTML, /Work 1/);
  h.assertNodeAbsent('#library-skeleton');

  pendingSeries.resolve({ content: [{ id: 's2', libraryId: 'lib1', name: 'Work 2' }], totalElements: 1, totalPages: 1 });
  await refreshPromise;
  assert.match(h.assertNodePresent('#library-cards').innerHTML, /Work 2/);
});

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

test('out-of-range page renders the empty state without dangling pagination bindings', async (t) => {
  const h = await bootWithPrefs(t, {
    url: '/libraries/lib1?page=9',
    prefs: { shelfInfiniteScroll: false },
    onApi: (req) => {
      if (req.pathname === '/api/v1/libraries') return [{ id: 'lib1', name: '主库', providerType: '115' }];
      if (req.pathname === '/api/v1/series') {
        const p = Number(req.searchParams.get('page'));
        if (p === 0) return { content: [{ id: 's1', name: 'S1' }], totalElements: 5, totalPages: 2 };
        return { content: [], totalElements: 5, totalPages: 2 };
      }
      return undefined;
    },
  });

  h.assertNodeAbsent('#pg-prev');
  h.assertNodeAbsent('#pg-next');
  h.assertNodePresent('#empty-reset');
  await h.click('#empty-reset');
  assert.equal(h.window.location.pathname + h.window.location.search, '/libraries/lib1');
  assert.match(h.assertNodePresent('#library-cards').innerHTML, /S1/);
});

test('applied filter chips use the multi-source match wording', async (t) => {
  const h = await bootWithPrefs(t, {
    url: '/libraries?scrape_status=unmatched',
    onApi: (req) => {
      if (req.pathname === '/api/v1/libraries') return [{ id: 'lib1', name: '主库', providerType: '115' }];
      return undefined;
    },
  });

  const activeChips = h.assertNodePresent('#f-active').innerHTML;
  assert.match(activeChips, /匹配<strong>未匹配<\/strong>/);
  assert.doesNotMatch(activeChips, /自动未命中/);
  const helperHtml = h.MA.core.filterChipsHTML(new URLSearchParams('scrape_status=unmatched'));
  assert.match(helperHtml, /匹配<strong>未匹配<\/strong>/);
  assert.doesNotMatch(helperHtml, /自动未命中/);
});

test('shelf merge toggle keeps the mainline hint, tooltip, and unmatched option in live DOM', async (t) => {
  const h = await bootWithPrefs(t, {
    url: '/libraries',
    clearBootLogs: true,
    onApi: (req) => {
      if (req.pathname === '/api/v1/libraries') return [{ id: 'lib1', name: '主库', providerType: '115' }];
      if (req.pathname === '/admin/api/bookshelf/series') {
        return { content: [{ id: 's1', libraryId: 'lib1', name: 'Merged 1', bgmSubjectId: 99 }], totalElements: 1, totalPages: 1 };
      }
      return undefined;
    },
  });

  const mergeLabel = h.assertNodePresent('label[for="f-merge-bgm"]');
  assert.equal(
    mergeLabel.getAttribute('title'),
    '仅网页书架生效，第三方客户端仍独立展示，不改卷列表与阅读进度',
  );
  assert.match(mergeLabel.textContent, /合并相同 Bangumi ID/);

  const unmatchedOpt = h.assertNodePresent('#f-scrape option[value="unmatched"]');
  assert.equal(unmatchedOpt.textContent, '未匹配');

  // Toggling #f-merge-bgm persists fk115_merge_bangumi and switches to merged series endpoint.
  await h.change('#f-merge-bgm', true);
  assert.equal(h.localStorage.getItem('fk115_merge_bangumi'), '1');
  const mergedReq = h.requests.find((r) => r.pathname === '/admin/api/bookshelf/series');
  assert.ok(mergedReq, 'enabling merge toggle must request /admin/api/bookshelf/series');
  assert.equal(mergedReq.searchParams.get('merge_bangumi'), '1');
});

test('every shelf read carries X-FK115-User-Id, including load-more pages', async (t) => {
  const h = await bootWithPrefs(t, {
    url: '/libraries/lib1',
    prefs: { shelfInfiniteScroll: true, shelfPageSize: 12 },
    onApi: (req) => {
      if (req.pathname === '/api/v1/libraries') return [{ id: 'lib1', name: '主库', providerType: '115' }];
      if (req.pathname === '/api/v1/series') {
        const p = Number(req.searchParams.get('page'));
        return { content: [{ id: `s${p}`, name: `S${p}` }], totalElements: 2, totalPages: 2 };
      }
      return undefined;
    },
  });

  const sentinel = h.assertNodePresent('#shelf-sentinel');
  sentinel.setBoundingRect({ top: 3000, left: 0, width: 320, height: 20 });
  h.intersectionObservers[0].trigger(true);
  await h.settle();

  const shelfCalls = h.requests.filter((r) => r.pathname === '/api/v1/libraries' || r.pathname === '/api/v1/series');
  const seriesCalls = shelfCalls.filter((r) => r.pathname === '/api/v1/series');
  assert.equal(seriesCalls.length, 2, 'expected both the initial page and the appended page');
  assert.deepEqual(seriesCalls.map((c) => Number(c.searchParams.get('page'))), [0, 1]);
  assert.ok(shelfCalls.some((c) => c.pathname === '/api/v1/libraries'));
  for (const call of shelfCalls) {
    assert.equal(
      call.getHeader('X-FK115-User-Id'),
      'u1',
      `${call.url} must identify the active account`,
    );
  }
});

for (const search of ['?sort=Random', '?sort=random,desc', '?sort=%20random%20']) {
  test(`sort variant ${search} uses plain pagination and selects random`, async (t) => {
    const requestedPages = [];
    const h = await bootWithPrefs(t, {
      url: `/libraries/lib1${search}`,
      prefs: { shelfInfiniteScroll: true, shelfPageSize: 12 },
      onApi: (req) => {
        if (req.pathname === '/api/v1/libraries') return [{ id: 'lib1', name: '主库', providerType: '115' }];
        if (req.pathname === '/api/v1/series') {
          const p = Number(req.searchParams.get('page'));
          requestedPages.push(p);
          return { content: [{ id: `s${p}`, name: `S${p}` }], totalElements: 10, totalPages: 5 };
        }
        return undefined;
      },
    });

    assert.deepEqual(requestedPages, [0]);
    h.assertNodeAbsent('#shelf-sentinel');
    h.assertNodeAbsent('#shelf-load-status');
    const sortSelect = h.assertNodePresent('#f-sort');
    assert.equal(sortSelect.value, 'random');
    const randomOpt = h.assertNodePresent('#f-sort option[value="random"]');
    assert.equal(randomOpt.selected, true);
    assert.match(h.assertNodePresent('#page-content').textContent, /随机漫游 · 分页浏览/);
  });
}

test('empty userId never reuses a stale data-user-id="" card grid', async (t) => {
  let pendingSeries = null;
  const h = await bootWithPrefs(t, {
    url: '/libraries/lib1',
    auth: { userId: '' },
    onApi: (req) => {
      if (req.pathname === '/api/v1/libraries') return [{ id: 'lib1', name: '主库', providerType: '115' }];
      if (req.pathname === '/api/v1/series') {
        if (pendingSeries) return pendingSeries.promise;
        return { content: [{ id: 's1', name: 'Work 1' }], totalElements: 1, totalPages: 1 };
      }
      return undefined;
    },
  });

  const cards = h.assertNodePresent('#library-cards');
  assert.equal(cards.getAttribute('data-user-id'), '');

  pendingSeries = createDeferred();
  const pending = h.MA.shelf.renderLibraries('lib1');
  await h.flushMicrotasks();
  h.assertNodeAbsent('#library-updating');
  h.assertNodePresent('#library-skeleton');

  pendingSeries.resolve({ content: [], totalElements: 0, totalPages: 0 });
  await pending;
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

test('filter chips never render inherited prototype values as function source', async (t) => {
  const h = await bootWithPrefs(t, {
    url: '/libraries?scrape_status=constructor',
  });

  const html = h.assertNodePresent('#f-active').innerHTML;
  assert.match(html, /匹配<strong>constructor<\/strong>/);
  assert.doesNotMatch(html, /\[native code\]/);
});

test('top and bottom shelf pagers share submit logic and stay outside the filter form', async (t) => {
  const h = await bootWithPrefs(t, {
    url: '/libraries/lib1',
    prefs: { shelfInfiniteScroll: false },
    onApi: (req) => {
      if (req.pathname === '/api/v1/libraries') return [{ id: 'lib1', name: '主库', providerType: '115' }];
      if (req.pathname === '/api/v1/series') {
        const p = Number(req.searchParams.get('page'));
        return { content: [{ id: `s_${p}`, name: `Series ${p}` }], totalElements: 18, totalPages: 9 };
      }
      return undefined;
    },
  });

  const filterForm = h.assertNodePresent('#filter-form');
  const toolbar = h.assertNodePresent('.shelf-toolbar');
  assert.equal(filterForm.contains(toolbar), false, 'shelf toolbar must stay outside #filter-form');
  const html = h.assertNodePresent('#page-content').innerHTML;
  assert.ok(html.indexOf('</form>', html.indexOf('id="filter-form"')) < html.indexOf('class="shelf-toolbar"'));
  assert.ok(html.indexOf('class="shelf-toolbar"') < html.indexOf('id="library-cards"'));
  assert.equal(h.document.querySelectorAll('#shelf-count').length, 1);
  h.assertNodePresent('.shelf-pager-top');
  h.assertNodePresent('.pagination');
  assert.match(html, /\/ 共 9 页/);
  const posEls = h.document.querySelectorAll('.shelf-pager-position');
  assert.equal(posEls.length, 1);
  assert.equal(posEls[0].textContent, '1 / 9');
  assert.match(html, /<label class="pagination-info" for="pg-input">第<\/label>[\s\S]*?\/ 9 页/);
  assert.equal(h.assertNodePresent('#pg-prev-top').getAttribute('aria-label'), '上一页');
  assert.equal(h.assertNodePresent('#pg-next-top').getAttribute('aria-label'), '下一页');

  const submitJump = async (suffix, value) => {
    const inputEl = h.assertNodePresent(`#pg-input${suffix}`);
    let validationMsg = '';
    let reported = 0;
    inputEl.setCustomValidity = (message) => { validationMsg = String(message || ''); };
    inputEl.reportValidity = () => { reported += 1; return validationMsg === ''; };
    await h.input(inputEl, value);
    await h.submit(`#pg-jump${suffix}`);
    return { validationMsg, reported };
  };

  for (const value of ['', '0', '-2', '1.5', '1e2', 'words']) {
    const res = await submitJump('-top', value);
    assert.match(res.validationMsg, /正整数/, `expected invalid page rejection for ${JSON.stringify(value)}`);
    assert.equal(res.reported, 1);
  }
  assert.equal(h.window.location.pathname + h.window.location.search, '/libraries/lib1');

  // Next button on page 0 navigates to page=1.
  await h.click('#pg-next-top');
  assert.equal(h.window.location.pathname + h.window.location.search, '/libraries/lib1?page=1');

  // Bottom pager jump ' 003 ' navigates to 0-indexed page=2.
  const jump3 = await submitJump('', ' 003 ');
  assert.equal(jump3.validationMsg, '');
  assert.equal(h.window.location.pathname + h.window.location.search, '/libraries/lib1?page=2');

  // Oversized integer clamps to last page (totalPages - 1 = 8).
  const jumpMax = await submitJump('-top', '99999999999999999999');
  assert.equal(jumpMax.validationMsg, '');
  assert.equal(h.window.location.pathname + h.window.location.search, '/libraries/lib1?page=8');
});

// ---------------------------------------------------------------------------
// 2. SPA Cover Warm Retry & Account/URL Boundary
// ---------------------------------------------------------------------------

test('SPA cover errors retry via clean fetch URLs without _r and fall back once', async (t) => {
  const h = await bootWithPrefs(t, {
    url: '/libraries/lib1',
    origin: 'https://fixture.example',
    auth: { userId: 'reader', showNsfw: true },
    localStorage: {
      fk115_cover_ver_reader: '17',
      fk115_cover_user_id: 'reader',
      fk115_cover_nsfw_reader: 'true',
    },
    onApi: (req) => {
      if (req.pathname === '/api/v1/libraries') return [{ id: 'lib1', name: '主库', providerType: '115' }];
      if (req.pathname === '/api/v1/series') {
        return { content: [{ id: 'volume', libraryId: 'lib1', name: 'Volume 1' }], totalElements: 1, totalPages: 1 };
      }
      if (req.pathname === '/api/v1/series/volume/thumbnail') {
        return mockResponse(503, null, { 'Retry-After': '1' });
      }
      return undefined;
    },
    clearBootLogs: true,
  });

  const img = h.assertNodePresent('#library-cards .poster-thumb img');
  const frame = img.parentElement;
  const cleanUrl = 'https://fixture.example/api/v1/series/volume/thumbnail?u=reader&v=17&defer=1&placeholder=1';
  assert.equal(img.src, cleanUrl);

  img.dispatchEvent(new DomEvent('error', { bubbles: false }));
  img.dispatchEvent(new DomEvent('error', { bubbles: false }));
  assert.equal(img.classList.contains('cover-warming'), true);
  assert.equal(frame.classList.contains('cover-warming-frame'), true);

  let expectedCount = 0;
  for (const delay of [600, 1000, 1600, 2500, 3500, 5000]) {
    await h.advanceTime(delay - 1);
    assert.equal(
      h.requests.filter((r) => r.pathname === '/api/v1/series/volume/thumbnail').length,
      expectedCount,
      `cover probe must not fire early before ${delay}ms`,
    );
    await h.advanceTime(1);
    expectedCount += 1;
    assert.equal(
      h.requests.filter((r) => r.pathname === '/api/v1/series/volume/thumbnail').length,
      expectedCount,
    );
  }

  const probeCalls = h.requests.filter((r) => r.pathname === '/api/v1/series/volume/thumbnail');
  assert.equal(probeCalls.length, 6);
  for (const call of probeCalls) {
    assert.equal(call.url, cleanUrl, 'fetch must always probe the clean URL without _r=');
    assert.equal(call.credentials, 'same-origin');
    assert.equal(call.url.includes('_r='), false);
  }
  assert.equal(img.src, cleanUrl);
  assert.equal(img.classList.contains('cover-empty'), true);
  assert.equal(img.classList.contains('cover-warming'), false);
  assert.equal(frame.classList.contains('cover-warming-frame'), false);

  // Subsequent error on already-fallback cover must not schedule another retry.
  img.dispatchEvent(new DomEvent('error', { bubbles: false }));
  await h.advanceTime(10000);
  assert.equal(h.requests.filter((r) => r.pathname === '/api/v1/series/volume/thumbnail').length, 6);
});

test('SPA cover retry renders 200 blob via ObjectURL and clears on load, disconnect or source replacement', async (t) => {
  const h = await bootWithPrefs(t, {
    url: '/libraries/lib1',
    origin: 'https://fixture.example',
    auth: { userId: 'reader' },
    onApi: (req) => {
      if (req.pathname === '/api/v1/books/volume/thumbnail') {
        return mockResponse(200, new MockBlob(['fake-image-bytes'], { type: 'image/png' }));
      }
      return undefined;
    },
    clearBootLogs: true,
  });

  const host = h.assertNodePresent('#page-content');
  const mountBookImg = () => {
    const frame = h.document.createElement('div');
    frame.className = 'poster-thumb';
    const img = h.document.createElement('img');
    img.src = h.MA.shelf.coverThumbURL('books', 'volume');
    frame.appendChild(img);
    host.appendChild(frame);
    return { frame, img };
  };

  // 1. 200 blob turns into ObjectURL and is revoked on load.
  const first = mountBookImg();
  first.img.dispatchEvent(new DomEvent('error', { bubbles: false }));
  await h.advanceTime(600);
  assert.match(first.img.src, /^blob:https:\/\/fixture\.example\//);
  const blobUrl = first.img.src;
  first.img.dispatchEvent(new DomEvent('load', { bubbles: false }));
  assert.equal(first.img.classList.contains('cover-warming'), false);
  assert.equal(first.frame.classList.contains('cover-warming-frame'), false);
  assert.ok(h.revokedObjectUrls.includes(blobUrl));

  // 2. Disconnecting or replacing src before timer fires cancels retry without overwriting src.
  for (const mutate of [
    (img) => { img.remove(); },
    (img) => { img.src = 'https://fixture.example/different.png'; },
  ]) {
    const beforeCount = h.requests.filter((r) => r.pathname === '/api/v1/books/volume/thumbnail').length;
    const sample = mountBookImg();
    sample.img.dispatchEvent(new DomEvent('error', { bubbles: false }));
    mutate(sample.img);
    const expectedSrc = sample.img.src;
    await h.advanceTime(600);
    assert.equal(sample.img.src, expectedSrc);
    assert.equal(sample.img.classList.contains('cover-warming'), false);
    assert.equal(
      h.requests.filter((r) => r.pathname === '/api/v1/books/volume/thumbnail').length,
      beforeCount,
      'disconnected or replaced image must not issue thumbnail probe',
    );
  }

  // 3. Cross-origin, non-eligible path, or missing defer=1 are ignored.
  const beforeIgnored = h.requests.length;
  for (const src of [
    'https://other.example/api/v1/books/volume/thumbnail?defer=1',
    'https://fixture.example/api/v1/libraries/lib1/thumbnail?defer=1',
    'https://fixture.example/api/v1/books/volume/thumbnail',
  ]) {
    const ignored = mountBookImg();
    ignored.img.src = src;
    ignored.img.dispatchEvent(new DomEvent('error', { bubbles: false }));
    assert.equal(ignored.img.classList.contains('cover-warming'), false);
  }
  await h.advanceTime(10000);
  assert.equal(h.requests.length, beforeIgnored);
});

test('SPA cover retry ignores malformed URLs and cancels requests scoped to the previous account', async (t) => {
  const h = await bootWithPrefs(t, {
    url: '/libraries/lib1',
    origin: 'https://fixture.example',
    auth: { userId: 'reader' },
    clearBootLogs: true,
  });

  const host = h.assertNodePresent('#page-content');
  const makeImg = (src) => {
    const frame = h.document.createElement('div');
    frame.className = 'poster-thumb';
    const img = h.document.createElement('img');
    img.setAttribute('src', src);
    frame.appendChild(img);
    host.appendChild(frame);
    return img;
  };

  // Malformed URL never throws or schedules retries.
  const invalid = makeImg('http://[');
  assert.doesNotThrow(() => invalid.dispatchEvent(new DomEvent('error', { bubbles: false })));
  await h.advanceTime(5000);
  assert.equal(h.requests.length, 0);

  // Account switch before second error or before timer fires cancels retry cleanly.
  for (const mode of ['second-error', 'timer']) {
    h.MA.state.auth.userId = 'reader';
    const img = makeImg(h.MA.shelf.coverThumbURL('series', 'volume'));
    const origSrc = img.src;
    img.dispatchEvent(new DomEvent('error', { bubbles: false }));
    assert.equal(img.classList.contains('cover-warming'), true);

    h.MA.state.auth.userId = 'another-reader';
    if (mode === 'second-error') {
      img.dispatchEvent(new DomEvent('error', { bubbles: false }));
    } else {
      await h.advanceTime(600);
    }
    assert.equal(img.src, origSrc);
    assert.equal(img.classList.contains('cover-warming'), false);
    assert.equal(h.requests.length, 0);

    // Further error after account switch remains ignored.
    img.dispatchEvent(new DomEvent('error', { bubbles: false }));
    await h.advanceTime(5000);
    assert.equal(h.requests.length, 0);
  }
});

// ---------------------------------------------------------------------------
// 3. Scroll Top, Shelf Anchor Restoration, Silent Refresh, Merged Editions & MiB
// ---------------------------------------------------------------------------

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

test('single-library merged cards and legacy detail bookmarks request all visible editions', async (t) => {
  const versionRequests = [];
  const h = await bootWithPrefs(t, {
    url: '/libraries/legacy-lib',
    localStorage: { fk115_merge_bangumi: '1' },
    onApi: (req) => {
      if (req.pathname === '/api/v1/libraries') return [{ id: 'legacy-lib', name: 'Library A', providerType: '115' }];
      if (req.pathname === '/admin/api/bookshelf/series') {
        return {
          content: [{ id: 'group/a', libraryId: 'legacy-lib', name: 'Edition A', bgmSubjectId: 42, booksCount: 2 }],
          totalElements: 1,
          totalPages: 1,
        };
      }
      if (req.pathname === '/admin/api/series/group%2Fa/detail') {
        return makeSeriesDetail('group/a', { name: 'Edition A', bgmSubjectId: 42, libraryId: 'legacy-lib' });
      }
      if (req.pathname.startsWith('/admin/api/bookshelf/versions/')) {
        versionRequests.push(req.url);
        return {
          versions: [
            { id: 'group/a', name: 'Edition A', library: 'Library A', provider: '115', booksCount: 2 },
            { id: 'group/b', name: 'Edition B', library: 'Library B', provider: 'local', booksCount: 1 },
          ],
        };
      }
      return undefined;
    },
  });

  const card = h.assertNodePresent('#library-cards a.poster-card[data-series-id="group/a"]');
  assert.equal(card.getAttribute('href'), '/series/group%2Fa?versions=1');
  assert.equal(card.getAttribute('href').includes('library_id'), false);

  // Legacy bookmark URL with ?versions=1&library_id=legacy-lib must query all visible editions without library_id.
  await h.navigateTo('/series/group%2Fa?versions=1&library_id=legacy-lib');
  assert.deepEqual(versionRequests, ['/admin/api/bookshelf/versions/group%2Fa']);
  const versionsBox = h.assertNodePresent('#series-versions');
  assert.match(versionsBox.innerHTML, /href="\/series\/group%2Fb\?versions=1"/);
  assert.doesNotMatch(versionsBox.innerHTML, /library_id/);
});

test('MiB settings use defaults for empty values and preserve explicit zero', async (t) => {
  const h = await bootWithPrefs(t, { url: '/libraries' });
  for (const value of [null, undefined, '', '  ', -1, 'invalid']) {
    assert.equal(h.MA.core.bytesToMiBInput(value, 10240), '10240');
  }
  for (const value of [0, '0', ' 0 ']) {
    assert.equal(h.MA.core.bytesToMiBInput(value, 10240), '0');
  }
  assert.equal(h.MA.core.bytesToMiBInput(1572864, 1), '1.5');
});

// ---------------------------------------------------------------------------
// 4. BFCache (pageshow), Visibility Auth Check & Reader Return Contracts
// ---------------------------------------------------------------------------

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

test('reader return silently refreshes readlist and history views without resetting scroll', async (t) => {
  const h = await bootWithPrefs(t, {
    url: '/readlists/rl1',
    onApi: (req) => {
      if (req.pathname === '/api/v1/readlists/rl1') return { id: 'rl1', name: '我的阅读列表', ordered: false };
      if (req.pathname === '/api/v1/readlists/rl1/books') {
        return { content: [{ id: 'b1', seriesId: 's1', libraryId: 'lib1', name: 'Vol 1', media: { pagesCount: 20 }, readProgress: { page: 8, completed: false } }] };
      }
      if (req.pathname === '/admin/api/bookshelf/history') {
        return { content: [makeHistoryGroup('s1', 'b1')], totalBooks: 1, totalElements: 1, totalPages: 1 };
      }
      return undefined;
    },
    clearBootLogs: true,
  });

  h.window.scrollX = 4;
  h.window.scrollY = 180;
  await h.window.__mangaalphaOnReaderReturn({ seriesId: 's1' });
  await h.settle();
  assert.ok(h.requests.some((r) => r.pathname === '/api/v1/readlists/rl1'));
  assert.ok(h.requests.some((r) => r.pathname === '/api/v1/readlists/rl1/books'));
  assert.equal(h.window.scrollY, 180);
  assert.equal(h.window.scrollX, 4);

  await h.navigateTo('/history');
  h.clearLogs();
  h.window.scrollX = 0;
  h.window.scrollY = 240;
  await h.window.__mangaalphaOnReaderReturn({ seriesId: 's1' });
  await h.settle();
  assert.ok(h.requests.some((r) => r.pathname === '/admin/api/bookshelf/history'));
  assert.equal(h.window.scrollY, 240);
});

test('normal reader return keeps transient refresh failures non-disruptive', async (t) => {
  const cases = [
    { url: '/series/s1', failPath: '/admin/api/series/s1/detail', marker: '作品 S1' },
    { url: '/books/b1', failPath: '/admin/api/books/b1/detail', marker: 'Vol b1' },
    { url: '/readlists/rl1', failPath: '/api/v1/readlists/rl1', marker: '列表 RL1' },
    { url: '/history', failPath: '/admin/api/bookshelf/history', marker: '系列 s1' },
  ];

  for (const sc of cases) {
    let failNow = false;
    const h = await bootWithPrefs(t, {
      url: sc.url,
      onApi: (req) => {
        if (failNow && req.pathname === sc.failPath) return mockResponse(503, { message: 'service unavailable' });
        if (req.pathname === '/admin/api/series/s1/detail') return makeSeriesDetail('s1', { name: '作品 S1' });
        if (req.pathname === '/admin/api/books/b1/detail') return makeBookDetail('b1', 's1', { name: 'Vol b1' });
        if (req.pathname === '/api/v1/readlists/rl1') return { id: 'rl1', name: '列表 RL1', ordered: false };
        if (req.pathname === '/api/v1/readlists/rl1/books') return { content: [] };
        if (req.pathname === '/admin/api/bookshelf/history') {
          return { content: [makeHistoryGroup('s1', 'b1', { seriesTitle: '系列 s1' })], totalBooks: 1, totalElements: 1, totalPages: 1 };
        }
        return undefined;
      },
      clearBootLogs: true,
    });

    assert.match(h.assertNodePresent('#page-content').textContent, new RegExp(sc.marker), sc.url);
    failNow = true;
    await h.window.__mangaalphaOnReaderReturn({ seriesId: 's1' });
    await h.settle();

    assert.match(h.assertNodePresent('#page-content').textContent, new RegExp(sc.marker), `${sc.url}: existing content must remain intact`);
    h.assertNodeAbsent('#btn-bfcache-retry');
    assert.equal(h.toastHistory.length, 0, `${sc.url}: transient reader return must not show error toasts`);
  }
});

test('bfcache reader return surfaces revoked access across all 7 protected surfaces, scrubs DOM & title, and handles library changes', async (t) => {
  const revokedCases = [
    { url: '/series/s1', revokePath: '/admin/api/series/s1/detail', status: 403, secret: '机密系列S1' },
    { url: '/books/b1', revokePath: '/admin/api/books/b1/detail', status: 404, secret: '机密单卷B1' },
    { url: '/readlists/rl1', revokePath: '/api/v1/readlists/rl1', status: 403, secret: '机密列表RL1' },
    { url: '/history', revokePath: '/admin/api/bookshelf/history', status: 403, secret: '机密历史S1' },
    { url: '/libraries/lib1', revokePath: '/api/v1/libraries', status: 403, secret: '机密书库作品' },
    { url: '/collections/c1', revokePath: '/api/v1/collections/c1/series', status: 404, secret: '机密收藏夹C1' },
    { url: '/', revokePath: '/api/v1/libraries', status: 403, secret: '机密首页作品' },
  ];

  for (const sc of revokedCases) {
    let revoked = false;
    const h = await bootWithPrefs(t, {
      url: sc.url,
      onApi: (req) => {
        if (revoked && req.pathname === sc.revokePath) {
          return mockResponse(sc.status, { error: sc.status === 404 ? 'NOT_FOUND' : 'FORBIDDEN', message: 'access revoked' });
        }
        if (req.pathname === '/api/v1/libraries') return [{ id: 'lib1', name: '主库', providerType: '115' }];
        if (req.pathname === '/api/v1/series') {
          if (revoked) return mockResponse(sc.status, { error: sc.status === 404 ? 'NOT_FOUND' : 'FORBIDDEN', message: 'access revoked' });
          return { content: [{ id: 's1', libraryId: 'lib1', name: sc.secret }], totalElements: 1, totalPages: 1 };
        }
        if (req.pathname === '/admin/api/bookshelf/continue-reading') return { content: [] };
        if (req.pathname === '/admin/api/series/s1/detail') return makeSeriesDetail('s1', { name: sc.secret });
        if (req.pathname === '/admin/api/books/b1/detail') return makeBookDetail('b1', 's1', { name: sc.secret });
        if (req.pathname === '/api/v1/collections/c1') return { id: 'c1', name: sc.secret, ordered: false };
        if (req.pathname === '/api/v1/collections/c1/series') {
          return { content: [{ id: 's1', libraryId: 'lib1', name: sc.secret }] };
        }
        if (req.pathname === '/api/v1/readlists/rl1') return { id: 'rl1', name: sc.secret, ordered: false };
        if (req.pathname === '/api/v1/readlists/rl1/books') return { content: [] };
        if (req.pathname === '/admin/api/bookshelf/history') {
          return { content: [makeHistoryGroup('s1', 'b1', { seriesTitle: sc.secret })], totalBooks: 1, totalElements: 1, totalPages: 1 };
        }
        return undefined;
      },
      clearBootLogs: true,
    });

    assert.match(h.assertNodePresent('#page-content').textContent, new RegExp(sc.secret), sc.url);
    revoked = true;
    dispatchPageshow(h, true);
    await h.settle();

    const appEl = h.assertNodePresent('#app');
    assert.equal(appEl.textContent.includes(sc.secret), false, `${sc.url}: revoked secret must be scrubbed from DOM`);
    assert.equal(h.document.title.includes(sc.secret), false, `${sc.url}: revoked secret must be scrubbed from title`);
    assert.equal(appEl.style.visibility, '', sc.url);
    assert.equal(appEl.hasAttribute('inert'), false, sc.url);
  }

  // Home bfcache return re-renders when visible library set changes.
  let homeLibs = [{ id: 'lib1', name: '主库 1', providerType: '115' }];
  const hHome = await bootWithPrefs(t, {
    url: '/',
    onApi: (req) => {
      if (req.pathname === '/api/v1/libraries') return homeLibs;
      if (req.pathname === '/api/v1/series') {
        const lib = homeLibs[0];
        return { content: [{ id: 's1', libraryId: lib.id, name: `作品-${lib.id}` }], totalElements: 1, totalPages: 1 };
      }
      if (req.pathname === '/admin/api/bookshelf/continue-reading') return { content: [] };
      return undefined;
    },
    clearBootLogs: true,
  });
  assert.match(hHome.assertNodePresent('#home-updated').textContent, /主库 1/);
  homeLibs = [{ id: 'lib2', name: '新书库 2', providerType: '115' }];
  dispatchPageshow(hHome, true);
  await hHome.settle();
  assert.match(hHome.assertNodePresent('#home-updated').textContent, /新书库 2/);

  // Vanished library on /libraries/lib1 clears stale shelf and reroutes without rendering lib1.
  let libList = [{ id: 'lib1', name: '主库 1', providerType: '115' }];
  const hLib = await bootWithPrefs(t, {
    url: '/libraries/lib1',
    onApi: (req) => {
      if (req.pathname === '/api/v1/libraries') return libList;
      if (req.pathname === '/api/v1/series') {
        if (libList.every((l) => l.id !== 'lib1')) return { content: [], totalElements: 0, totalPages: 0 };
        return { content: [{ id: 's1', libraryId: 'lib1', name: '已撤权书库作品' }], totalElements: 1, totalPages: 1 };
      }
      return undefined;
    },
    clearBootLogs: true,
  });
  assert.match(hLib.assertNodePresent('#library-cards').textContent, /已撤权书库作品/);
  libList = [{ id: 'lib2', name: '仅剩书库 2', providerType: '115' }];
  dispatchPageshow(hLib, true);
  await hLib.settle();
  assert.equal(hLib.assertNodePresent('#app').textContent.includes('已撤权书库作品'), false);
});

test('bfcache visibility recheck fails closed on 5xx or network errors across protected surfaces', async (t) => {
  const cases = [
    { url: '/series/s1', failPath: '/admin/api/series/s1/detail', mode: 503, secret: '机密系列' },
    { url: '/books/b1', failPath: '/admin/api/books/b1/detail', mode: 503, secret: '机密单卷' },
    { url: '/readlists/rl1', failPath: '/api/v1/readlists/rl1', mode: 503, secret: '机密列表' },
    { url: '/history', failPath: '/admin/api/bookshelf/history', mode: 'net', secret: '机密历史' },
    { url: '/libraries/lib1', failPath: '/api/v1/libraries', mode: 503, secret: '机密书库' },
    { url: '/collections/c1', failPath: '/api/v1/collections/c1/series', mode: 'net', secret: '机密收藏' },
    { url: '/', failPath: '/api/v1/libraries', mode: 503, secret: '机密首页' },
  ];

  for (const sc of cases) {
    let failing = false;
    let callsAfterFail = 0;
    const h = await bootWithPrefs(t, {
      url: sc.url,
      onApi: (req) => {
        if (failing && req.pathname === sc.failPath) {
          callsAfterFail += 1;
          return sc.mode === 'net'
            ? Promise.reject(new TypeError('network down'))
            : mockResponse(503, { message: 'service unavailable' });
        }
        if (req.pathname === '/api/v1/libraries') return [{ id: 'lib1', name: '主库', providerType: '115' }];
        if (req.pathname === '/api/v1/series') {
          return { content: [{ id: 's1', libraryId: 'lib1', name: sc.secret }], totalElements: 1, totalPages: 1 };
        }
        if (req.pathname === '/admin/api/bookshelf/continue-reading') return { content: [] };
        if (req.pathname === '/admin/api/series/s1/detail') return makeSeriesDetail('s1', { name: sc.secret });
        if (req.pathname === '/admin/api/books/b1/detail') return makeBookDetail('b1', 's1', { name: sc.secret });
        if (req.pathname === '/api/v1/collections/c1') return { id: 'c1', name: sc.secret, ordered: false };
        if (req.pathname === '/api/v1/collections/c1/series') return { content: [{ id: 's1', libraryId: 'lib1', name: sc.secret }] };
        if (req.pathname === '/api/v1/readlists/rl1') return { id: 'rl1', name: sc.secret, ordered: false };
        if (req.pathname === '/api/v1/readlists/rl1/books') return { content: [] };
        if (req.pathname === '/admin/api/bookshelf/history') {
          return { content: [makeHistoryGroup('s1', 'b1', { seriesTitle: sc.secret })], totalBooks: 1, totalElements: 1, totalPages: 1 };
        }
        return undefined;
      },
      clearBootLogs: true,
    });

    h.sessionStorage.setItem('fk115_web_reader_return_v1', JSON.stringify({
      userId: 'u1', seriesId: 's1', syncPending: true, ts: h.nowMs,
    }));
    failing = true;
    dispatchPageshow(h, true);
    await h.settle();

    const appEl = h.assertNodePresent('#app');
    assert.equal(appEl.textContent.includes(sc.secret), false, sc.url);
    assert.match(appEl.innerHTML, /暂时无法验证当前页面的最新内容与访问权限/, sc.url);
    h.assertNodePresent('#btn-bfcache-retry');
    h.assertNodePresent('a[href="/"][data-nav]');
    assert.equal(h.document.title, 'MangaAlpha', `${sc.url}: must scrub revoked title`);
    assert.equal(appEl.style.visibility, '', sc.url);
    assert.equal(appEl.hasAttribute('inert'), false, sc.url);

    // No sync recheck timer may fire over the fail-closed error screen.
    const failCountSnapshot = callsAfterFail;
    await h.advanceTime(1000);
    assert.equal(callsAfterFail, failCountSnapshot, `${sc.url}: no progress recheck may run over fail-closed screen`);

    // Clicking retry re-renders the current URL cleanly once backend recovers.
    failing = false;
    await h.click('#btn-bfcache-retry');
    assert.match(h.assertNodePresent('#page-content').textContent, new RegExp(sc.secret), `${sc.url}: retry recovers page`);
  }
});

test('reader return performs one bounded recheck when progress was still syncing and cancels when route, user or visibility moved on', async (t) => {
  // 1. Performs exactly one recheck at 450ms.
  const h = await bootWithPrefs(t, {
    url: '/history',
    onApi: (req) => {
      if (req.pathname === '/admin/api/bookshelf/history') {
        return { content: [makeHistoryGroup('s1', 'b1')], totalBooks: 1, totalElements: 1, totalPages: 1 };
      }
      return undefined;
    },
    clearBootLogs: true,
  });

  await h.window.__mangaalphaOnReaderReturn({ seriesId: 's1', syncPending: true });
  await h.settle();
  assert.equal(h.requests.filter((r) => r.pathname === '/admin/api/bookshelf/history').length, 1);

  await h.advanceTime(449);
  assert.equal(h.requests.filter((r) => r.pathname === '/admin/api/bookshelf/history').length, 1);
  await h.advanceTime(1);
  assert.equal(h.requests.filter((r) => r.pathname === '/admin/api/bookshelf/history').length, 2);
  await h.advanceTime(3000);
  assert.equal(h.requests.filter((r) => r.pathname === '/admin/api/bookshelf/history').length, 2, 'one-shot only, never a polling loop');

  // 2. Cancels when route moved on before 450ms.
  h.clearLogs();
  await h.window.__mangaalphaOnReaderReturn({ seriesId: 's1', syncPending: true });
  await h.settle();
  assert.equal(h.requests.filter((r) => r.pathname === '/admin/api/bookshelf/history').length, 1);
  await h.navigateTo('/libraries');
  await h.advanceTime(1000);
  assert.equal(h.requests.filter((r) => r.pathname === '/admin/api/bookshelf/history').length, 1);

  // 3. Cancels when tab is hidden before 450ms.
  await h.navigateTo('/history');
  h.clearLogs();
  h.document.visibilityState = 'hidden';
  h.document.hidden = true;
  await h.window.__mangaalphaOnReaderReturn({ seriesId: 's1', syncPending: true });
  await h.settle();
  assert.equal(h.requests.filter((r) => r.pathname === '/admin/api/bookshelf/history').length, 1);
  await h.advanceTime(1000);
  assert.equal(h.requests.filter((r) => r.pathname === '/admin/api/bookshelf/history').length, 1, 'background tabs do not recheck');

  // 4. Cancels when user switches before 450ms.
  h.document.visibilityState = 'visible';
  h.document.hidden = false;
  h.clearLogs();
  await h.window.__mangaalphaOnReaderReturn({ seriesId: 's1', syncPending: true });
  await h.settle();
  assert.equal(h.requests.filter((r) => r.pathname === '/admin/api/bookshelf/history').length, 1);
  h.MA.state.auth.userId = 'u2';
  await h.advanceTime(1000);
  assert.equal(h.requests.filter((r) => r.pathname === '/admin/api/bookshelf/history').length, 1);
});

test('silent history refresh keeps loaded pages, expanded groups and scroll', async (t) => {
  const h = await bootWithPrefs(t, {
    url: '/history',
    onApi: (req) => {
      if (req.pathname === '/admin/api/bookshelf/history') {
        const p = Number(req.searchParams.get('page'));
        const content = p === 0
          ? [makeHistoryGroup('s0', 'b0', {
              groupKey: 'g1',
              dayKey: '2026-12-27',
              others: [
                { id: 'b0_2', seriesId: 's0', libraryId: 'lib1', name: 'Vol 2', media: { pagesCount: 20 }, readProgress: { page: 5, completed: false, readDate: '2026-12-27T02:00:00Z' } },
                { id: 'b0_3', seriesId: 's0', libraryId: 'lib1', name: 'Vol 3', media: { pagesCount: 20 }, readProgress: { page: 20, completed: true, readDate: '2026-12-27T01:00:00Z' } },
              ],
            })]
          : [makeHistoryGroup(`s${p}`, `b${p}`, { dayKey: `2026-12-2${7 - p}` })];
        return { content, totalBooks: 5, totalElements: 5, totalPages: 3 };
      }
      return undefined;
    },
  });

  // Load pages 1 and 2 via real "加载更多历史" button clicks -> 3 pages loaded.
  await h.click('#btn-history-more');
  await h.click('#btn-history-more');
  assert.equal(h.MA.state.historyView.pages, 3);

  // Expand group g1.
  const toggleBefore = h.assertNodePresent('button[data-hist-toggle="2026-12-27::g1"]');
  await h.click(toggleBefore);
  assert.equal(toggleBefore.getAttribute('aria-expanded'), 'true');
  assert.equal(h.assertNodePresent('[data-hist-children="2026-12-27::g1"]').hidden, false);

  h.clearLogs();
  h.window.scrollX = 0;
  h.window.scrollY = 240;
  await h.MA.shelf.renderHistory({ silent: true });
  await h.settle();

  const histReqs = h.requests.filter((r) => r.pathname === '/admin/api/bookshelf/history');
  assert.deepEqual(histReqs.map((r) => Number(r.searchParams.get('page'))), [0, 1, 2]);
  assert.equal(h.MA.state.historyView.pages, 3);
  const toggleAfter = h.assertNodePresent('button[data-hist-toggle="2026-12-27::g1"]');
  assert.equal(toggleAfter.getAttribute('aria-expanded'), 'true');
  assert.match(toggleAfter.textContent, /▾ 收起当天其余 2 卷/);
  assert.equal(h.assertNodePresent('[data-hist-children="2026-12-27::g1"]').hidden, false);
  assert.equal(h.window.scrollY, 240);
  assert.deepEqual(h.scrollCalls.at(-1), { left: 0, top: 240 });
});

test('silent history refresh never truncates more than ten loaded pages', async (t) => {
  const h = await bootWithPrefs(t, {
    url: '/history',
    onApi: (req) => {
      if (req.pathname === '/admin/api/bookshelf/history') {
        const p = Number(req.searchParams.get('page'));
        return {
          content: [makeHistoryGroup(`s${p}`, `b${p}`, { dayKey: `2026-12-${String(27 - p).padStart(2, '0')}` })],
          totalBooks: 12,
          totalElements: 12,
          totalPages: 12,
        };
      }
      return undefined;
    },
  });

  for (let i = 1; i < 12; i += 1) {
    await h.click('#btn-history-more');
  }
  assert.equal(h.MA.state.historyView.pages, 12);

  h.clearLogs();
  await h.MA.shelf.renderHistory({ silent: true });
  await h.settle();

  const pages = h.requests
    .filter((r) => r.pathname === '/admin/api/bookshelf/history')
    .map((r) => Number(r.searchParams.get('page')));
  assert.equal(pages.length, 12, 'all twelve loaded pages must be refreshed');
  assert.equal(pages[11], 11);
  assert.equal(h.MA.state.historyView.pages, 12);
});

test('a stale readlist render cannot overwrite a newer navigation', async (t) => {
  const staleGate = createDeferred();
  const h = createWithPrefs(t, {
    url: '/readlists/rl1',
    onApi: (req) => {
      if (req.pathname === '/api/v1/readlists/rl1') return staleGate.promise;
      if (req.pathname === '/api/v1/readlists/rl1/books') return { content: [] };
      if (req.pathname === '/api/v1/readlists/rl2') return { id: 'rl2', name: 'New List RL2', ordered: false };
      if (req.pathname === '/api/v1/readlists/rl2/books') return { content: [] };
      return undefined;
    },
  });

  await h.flushMicrotasks();
  await h.MA.core.navigate('/readlists/rl2');
  await h.settle();
  assert.match(h.assertNodePresent('#page-content').textContent, /New List RL2/);

  staleGate.resolve({ id: 'rl1', name: 'Stale List RL1', ordered: false });
  await h.settle();
  assert.match(h.assertNodePresent('#page-content').textContent, /New List RL2/);
  assert.equal(h.assertNodePresent('#page-content').textContent.includes('Stale List RL1'), false);
});

test('home bfcache return clears DOM and reroutes when target series access is revoked', async (t) => {
  let s1Revoked = false;
  const h = await bootWithPrefs(t, {
    url: '/',
    onApi: (req) => {
      if (req.pathname === '/api/v1/libraries') return [{ id: 'lib1', name: '主库', providerType: '115' }];
      if (req.pathname === '/api/v1/series') {
        return s1Revoked
          ? { content: [], totalElements: 0, totalPages: 0 }
          : { content: [{ id: 's1', libraryId: 'lib1', name: 'Revoked Home Series' }], totalElements: 1, totalPages: 1 };
      }
      if (req.pathname === '/admin/api/bookshelf/continue-reading') return { content: [] };
      if (req.pathname === '/api/v1/series/s1') {
        return mockResponse(403, { error: 'FORBIDDEN', message: 'revoked' });
      }
      return undefined;
    },
    clearBootLogs: true,
  });

  assert.match(h.assertNodePresent('#home-updated').textContent, /Revoked Home Series/);
  h.sessionStorage.setItem('fk115_web_reader_return_v1', JSON.stringify({
    userId: 'u1', seriesId: 's1', ts: h.nowMs,
  }));
  s1Revoked = true;
  dispatchPageshow(h, true);
  await h.settle();

  assert.equal(h.assertNodePresent('#app').textContent.includes('Revoked Home Series'), false);
});

test('collection bfcache return rerenders when partial library revocation hides rendered cards', async (t) => {
  let visibleSeries = [
    { id: 's1', libraryId: 'lib1', name: 'Still Visible' },
    { id: 's2', libraryId: 'lib2', name: 'Revoked Card' },
  ];
  const h = await bootWithPrefs(t, {
    url: '/collections/c1',
    onApi: (req) => {
      if (req.pathname === '/api/v1/libraries') return [{ id: 'lib1', name: '主库', providerType: '115' }];
      if (req.pathname === '/api/v1/collections/c1') return { id: 'c1', name: '收藏夹 1', ordered: false };
      if (req.pathname === '/api/v1/collections/c1/series') return { content: visibleSeries };
      return undefined;
    },
    clearBootLogs: true,
  });

  assert.equal(h.document.querySelectorAll('[data-series-id]').length, 2);
  h.window.scrollX = 3;
  h.window.scrollY = 40;

  visibleSeries = [{ id: 's1', libraryId: 'lib1', name: 'Still Visible' }];
  dispatchPageshow(h, true);
  await h.settle();

  assert.deepEqual(
    h.document.querySelectorAll('[data-series-id]').map((el) => el.getAttribute('data-series-id')),
    ['s1'],
  );
  assert.equal(h.window.scrollX, 3);
  assert.equal(h.window.scrollY, 40);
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

test('P3A main site merges per-user localStorage pending progress, replays idempotently after grace period, and clears on reset', async (t) => {
  const writerId = '0123456789abcdef0123456789abcdef';
  let progressStatus = 503;

  const h = await bootWithPrefs(t, {
    url: '/',
    auth: { userId: 'u1', showNsfw: false },
    onApi: (req) => {
      if (req.pathname === '/api/v1/libraries') return [{ id: 'lib1', name: 'Lib 1', providerType: '115' }];
      if (req.pathname === '/admin/api/bookshelf/continue-reading') {
        return {
          content: [{
            id: 'b1',
            seriesId: 's1',
            libraryId: 'lib1',
            name: 'Vol 1',
            seriesTitle: 'S1',
            media: { pagesCount: 30 },
            readProgress: { page: 2, completed: false },
          }],
          totalElements: 1,
        };
      }
      if (req.pathname === '/api/v1/series') {
        return {
          content: [{ id: 's1', libraryId: 'lib1', name: 'S1', booksCount: 1, booksUnreadCount: 1, booksReadCount: 0, oneshot: true }],
          totalElements: 1,
          totalPages: 1,
        };
      }
      if (req.pathname === '/admin/api/bookshelf/history') {
        return {
          content: [makeHistoryGroup('s1', 'b1', {
            seriesTitle: 'S1',
            bookName: 'Vol 1',
            pagesCount: 30,
            readProgress: { page: 2, completed: false, readDate: '2026-01-01T00:00:00Z' },
          })],
          totalBooks: 1,
          totalElements: 1,
          totalPages: 1,
        };
      }
      if (req.pathname.endsWith('/read-progress') && req.method === 'PATCH') {
        if (progressStatus === 503) return mockResponse(503, { message: 'busy' });
        if (progressStatus === 404) return mockResponse(404, { message: 'gone' });
        return mockResponse(204, null);
      }
      return undefined;
    },
    clearBootLogs: true,
  });

  // 1. Legacy sessionStorage item migrates into localStorage and preserves JSON writerId format.
  h.sessionStorage.setItem('fk115_reader_progress_writer_v1:u1', JSON.stringify({ id: writerId, sequence: 3 }));
  h.sessionStorage.setItem('fk115_reader_pending_progress_v1:u1:b_legacy', JSON.stringify({
    sequence: 3,
    updatedAt: h.nowMs - 2000,
    payload: { page: 5, completed: false },
  }));
  const mergedLegacy = h.MA.shelf.mergePendingBookProgress({ id: 'b_legacy', seriesId: '', readProgress: { page: 1, completed: false } }, 'u1');
  assert.equal(mergedLegacy.readProgress.page, 5);
  assert.equal(h.sessionStorage.getItem('fk115_reader_pending_progress_v1:u1:b_legacy'), null);
  const migratedJson = JSON.parse(h.localStorage.getItem('fk115_reader_pending_progress_v1:u1'));
  assert.equal(migratedJson.b_legacy.writerId, writerId);
  h.MA.shelf.clearPendingProgressForBook('u1', 'b_legacy');

  // 2. Seed isolated u1 and u2 pending progress records in localStorage.
  h.localStorage.setItem('fk115_reader_pending_progress_v1:u1', JSON.stringify({
    b1: {
      bookId: 'b1',
      seriesId: 's1',
      page: 14,
      totalPages: 30,
      completed: false,
      writerId,
      sequence: 7,
      updatedAt: h.nowMs,
    },
  }));
  h.localStorage.setItem('fk115_reader_pending_progress_v1:u2', JSON.stringify({
    b_other: {
      bookId: 'b_other',
      seriesId: 's_other',
      page: 22,
      totalPages: 25,
      completed: false,
      writerId,
      sequence: 9,
      updatedAt: h.nowMs,
    },
  }));

  // Merging ignores u2 completely.
  const otherBook = h.MA.shelf.mergePendingBookProgress({ id: 'b_other', seriesId: 's_other', readProgress: { page: 1, completed: false } });
  assert.equal(otherBook.readProgress.page, 1);
  assert.equal(Boolean(otherBook._pendingSync), false);

  // Overlays u1 pending progress and renders 待同步 on continue-reading, shelf card & history.
  await h.MA.shelf.renderHome();
  await h.settle();
  const contHtml = h.assertNodePresent('#home-continue').innerHTML;
  assert.match(contHtml, /第 14 \/ 30 页/);
  h.assertNodePresent('[data-pending-sync-book="b1"]');
  h.assertNodePresent('[data-pending-sync-series="s1"]');

  const cardHtml = h.MA.core.seriesCardHTML({ id: 's1', name: 'S1', booksCount: 1, booksUnreadCount: 1, booksReadCount: 0, oneshot: true });
  assert.match(cardHtml, /data-pending-sync-series="s1">待同步/);

  // Multi-book detail startTarget picks updated pending page.
  const mergedDetail = h.MA.shelf.mergePendingSeriesDetailTarget(
    's1',
    [h.MA.shelf.mergePendingBookProgress({ id: 'b1', name: 'Vol 1', media: { pagesCount: 30 }, readProgress: { page: 2, completed: false } })],
    [{ id: 'b1', name: 'Vol 1', media: { pagesCount: 30 }, readProgress: { page: 2, completed: false } }],
    { bookId: 'b1', bookName: 'Vol 1', page: 2, completed: false, inProgress: true },
    0,
    1,
    false,
  );
  assert.equal(mergedDetail.startTarget.page, 14);

  // Grace period defers immediate PATCH when updatedAt is fresh.
  h.clearLogs();
  await h.MA.shelf.replayPendingProgressQueue();
  assert.equal(h.requests.filter((r) => r.method === 'PATCH').length, 0, 'must wait 500ms grace period before replaying fresh pending write');

  // On 503 during replay (triggered after 500ms grace period): retain record & badges.
  progressStatus = 503;
  await h.advanceTime(500);
  const patchReqs = h.requests.filter((r) => r.method === 'PATCH' && r.pathname === '/api/v1/books/b1/read-progress');
  assert.equal(patchReqs.length, 1);
  assert.equal(patchReqs[0].getHeader('X-FK115-User-Id'), 'u1');
  assert.equal(patchReqs[0].getHeader('X-FK115-Progress-Order'), `${writerId}:7`);
  assert.deepEqual(patchReqs[0].body, { page: 14, completed: false });
  assert.ok(h.localStorage.getItem('fk115_reader_pending_progress_v1:u1'));
  h.assertNodePresent('[data-pending-sync-book="b1"]');
  h.assertNodePresent('[data-pending-sync-series="s1"]');

  // Verify history view also merges pending progress before sync completes.
  await h.navigateTo('/history');
  const histHtml = h.assertNodePresent('#page-content').innerHTML;
  assert.match(histHtml, /第 14 \/ 30 页/);
  h.assertNodePresent('[data-pending-sync-book="b1"]');

  // Go back home so both book and series badges exist in DOM, then replay with 204.
  await h.navigateTo('/');
  h.assertNodePresent('[data-pending-sync-book="b1"]');
  h.assertNodePresent('[data-pending-sync-series="s1"]');

  progressStatus = 204;
  await h.MA.shelf.replayPendingProgressQueue({ immediate: true, skipReturnRefresh: true });
  await h.settle();
  assert.equal(h.localStorage.getItem('fk115_reader_pending_progress_v1:u1'), null);
  assert.ok(h.localStorage.getItem('fk115_reader_pending_progress_v1:u2'), 'u2 pending progress must stay untouched');
  h.assertNodeAbsent('[data-pending-sync-book="b1"]');
  h.assertNodeAbsent('[data-pending-sync-series="s1"]');

  // 404 cleanup removes stale pending record.
  h.localStorage.setItem('fk115_reader_pending_progress_v1:u1', JSON.stringify({
    b404: { bookId: 'b404', seriesId: 's404', page: 3, totalPages: 10, completed: false, writerId, sequence: 1, updatedAt: h.nowMs - 2000 },
  }));
  progressStatus = 404;
  await h.MA.shelf.replayPendingProgressQueue({ immediate: true, skipReturnRefresh: true });
  assert.equal(h.localStorage.getItem('fk115_reader_pending_progress_v1:u1'), null, '404 book must clear stale pending record');

  // Manual reset clears series pending records.
  h.localStorage.setItem('fk115_reader_pending_progress_v1:u1', JSON.stringify({
    b_reset: { bookId: 'b_reset', seriesId: 's_reset', page: 9, totalPages: 20, completed: false, writerId, sequence: 2, updatedAt: h.nowMs },
  }));
  h.MA.shelf.clearPendingProgressForSeries('u1', 's_reset', ['b_reset']);
  assert.equal(h.localStorage.getItem('fk115_reader_pending_progress_v1:u1'), null);
});

// ---------------------------------------------------------------------------
// 5. Grid Column Sizing, Resize Reflow, NSFW Gating, Taxonomy Picker & Context Menu
// ---------------------------------------------------------------------------

test('shelf and cover volume batch sizes fill rows with a headless fallback', async (t) => {
  let simCols = 7;
  const h = createWithPrefs(t, {
    url: '/series/s1',
    prefs: { seriesBooksView: 'cover' },
    onApi: (req) => {
      if (req.pathname === '/admin/api/series/s1/detail') return makeSeriesDetail('s1');
      return undefined;
    },
  });
  attachGridColumnMock(h, () => simCols);
  await h.settle();

  for (const [cols, expected] of [[7, 35], [6, 36], [5, 35], [4, 36], [3, 36], [2, 36], [1, 36], [0, 36], [NaN, 36]]) {
    assert.equal(h.MA.shelf.alignedGridPageSize(36, cols), expected);
  }
  assert.equal(h.MA.shelf.alignedGridPageSize(2, 7), 7);
  assert.equal(h.MA.shelf.pageGridColumns({ clientWidth: 0 }, { clientWidth: 0 }), 1);

  // Verify cover volume batch sizing via live /series/:id detail booksLimit requests:
  // 7 cols -> 56 (aligned <= 60), 6 cols -> 60, 0 cols (headless fallback) -> 60, list mode -> 60.
  const firstDetail = h.requests.find((r) => r.pathname === '/admin/api/series/s1/detail');
  assert.ok(firstDetail);
  assert.equal(Number(firstDetail.searchParams.get('booksLimit')), 56);

  simCols = 6;
  h.clearLogs();
  await h.MA.shelf.renderSeriesDetail('s1');
  assert.equal(Number(h.requests.find((r) => r.pathname === '/admin/api/series/s1/detail').searchParams.get('booksLimit')), 60);

  simCols = 0;
  h.window.innerWidth = 0;
  h.clearLogs();
  await h.MA.shelf.renderSeriesDetail('s1');
  assert.equal(Number(h.requests.find((r) => r.pathname === '/admin/api/series/s1/detail').searchParams.get('booksLimit')), 60);

  simCols = 7;
  h.window.innerWidth = 1350;
  h.MA.state.seriesBooksViewOverride = { seriesId: 's1', mode: 'list' };
  h.clearLogs();
  await h.MA.shelf.renderSeriesDetail('s1');
  assert.equal(Number(h.requests.find((r) => r.pathname === '/admin/api/series/s1/detail').searchParams.get('booksLimit')), 60);
});

test('paged shelf refreshes at the same offset on a debounced resize and keeps pager requests contiguous', async (t) => {
  let simCols = 7;
  const pages = [];
  const h = createWithPrefs(t, {
    url: '/libraries/lib1?page=3',
    innerWidth: 1350,
    localStorage: { fk115_merge_bangumi: '1' },
    prefs: { shelfInfiniteScroll: false, shelfPageSize: 36 },
    onApi: (req) => {
      if (req.pathname === '/api/v1/libraries') return [{ id: 'lib1', name: '主库', providerType: '115' }];
      if (req.pathname === '/admin/api/bookshelf/series') {
        const page = Number(req.searchParams.get('page'));
        const size = Number(req.searchParams.get('size'));
        pages.push([page, size]);
        const content = Array.from({ length: size }, (_, i) => ({ id: `s${page * size + i}`, name: '作品' }));
        return { content, totalElements: 260, totalPages: Math.ceil(260 / size) };
      }
      return undefined;
    },
  });
  attachGridColumnMock(h, () => simCols);
  await h.settle();
  assert.deepEqual(pages, [[3, 35]]);

  // Two rapid resize events debounce into a single 200ms refresh keeping the same offset (105 -> page 2 of 36).
  simCols = 6;
  h.window.dispatchEvent(new DomEvent('resize', { bubbles: false }));
  h.window.dispatchEvent(new DomEvent('resize', { bubbles: false }));
  await h.advanceTime(199);
  assert.deepEqual(pages, [[3, 35]], 'resize refresh must wait full 200ms debounce');
  await h.advanceTime(1);
  assert.deepEqual(pages, [[3, 35], [2, 36]]);
  assert.equal(h.window.location.pathname + h.window.location.search, '/libraries/lib1?page=2');
  assert.equal(h.document.querySelectorAll('#library-cards [data-series-id]')[0].getAttribute('data-series-id'), 's72');

  // Resize back to 7 columns -> restores page 3 of 35.
  simCols = 7;
  h.window.dispatchEvent(new DomEvent('resize', { bubbles: false }));
  await h.advanceTime(200);
  assert.deepEqual(pages, [[3, 35], [2, 36], [3, 35]]);
  assert.equal(h.window.location.pathname + h.window.location.search, '/libraries/lib1?page=3');
  assert.equal(h.document.querySelectorAll('#library-cards [data-series-id]')[0].getAttribute('data-series-id'), 's105');

  // Next page stays contiguous at s140.
  await h.click('#pg-next-top');
  assert.equal(h.window.location.pathname + h.window.location.search, '/libraries/lib1?page=4');
  assert.deepEqual(pages.at(-1), [4, 35]);
  assert.equal(h.document.querySelectorAll('#library-cards [data-series-id]')[0].getAttribute('data-series-id'), 's140');

  // Teardown removes resize listener cleanly.
  h.MA.core.teardownShelfObserver();
  simCols = 6;
  h.window.dispatchEvent(new DomEvent('resize', { bubbles: false }));
  await h.advanceTime(250);
  assert.equal(pages.length, 4);
});

test('infinite shelf backfills and appends contiguous pages after a change in column count', async (t) => {
  let simCols = 7;
  const pages = [];
  const h = createWithPrefs(t, {
    url: '/libraries/lib1',
    innerWidth: 1350,
    disableIntersectionObserver: true,
    prefs: { shelfInfiniteScroll: true, shelfPageSize: 36 },
    onApi: (req) => {
      if (req.pathname === '/api/v1/libraries') return [{ id: 'lib1', name: '主库', providerType: '115' }];
      if (req.pathname === '/api/v1/series') {
        const page = Number(req.searchParams.get('page'));
        const size = Number(req.searchParams.get('size'));
        pages.push([page, size]);
        return {
          content: Array.from({ length: size }, (_, i) => ({ id: `s${page * size + i}`, name: '作品' })),
          totalElements: 260,
          totalPages: Math.ceil(260 / size),
        };
      }
      return undefined;
    },
  });
  attachGridColumnMock(h, () => simCols);
  await h.settle();

  await h.click('#shelf-load-more');
  assert.deepEqual(pages, [[0, 35], [1, 35]]);

  const gridCardIds = () => h.document.querySelectorAll('#library-cards [data-series-id]').map((c) => c.getAttribute('data-series-id'));
  const cards = h.document.querySelectorAll('#library-cards [data-series-id]');
  h.MA.shelf.recordShelfAnchor(cards[51]);
  const anchor = h.window.history.state.shelfAnchor;

  simCols = 6;
  await h.MA.shelf.renderLibraries('lib1', { shelfAnchor: anchor });
  assert.deepEqual(pages.slice(-2), [[0, 36], [1, 36]]);

  await h.click('#shelf-load-more');
  assert.deepEqual(pages.at(-1), [2, 36]);
  assert.deepEqual(gridCardIds(), Array.from({ length: 108 }, (_, i) => `s${i}`));

  simCols = 7;
  h.window.dispatchEvent(new DomEvent('resize', { bubbles: false }));
  await h.advanceTime(200);
  assert.deepEqual(pages.slice(-4), [[0, 35], [1, 35], [2, 35], [3, 35]]);
  assert.deepEqual(gridCardIds(), Array.from({ length: 140 }, (_, i) => `s${i}`));
});

test('bookshelf #f-nsfw permission gating, comma-safe multi-value URL serialization, and exclude filter chips', async (t) => {
  // 1. Unauthorized or showNsfw=false account must NOT render #f-nsfw.
  for (const auth of [
    { userId: 'u-no-perm', allowNsfw: false, showNsfw: false },
    { userId: 'u-hidden', allowNsfw: true, showNsfw: false },
  ]) {
    const hDenied = await bootWithPrefs(t, {
      url: '/libraries',
      auth,
      prefs: { shelfInfiniteScroll: false },
      onApi: (req) => {
        if (req.pathname === '/api/v1/libraries') return [{ id: 'LIB0000000001', name: '主库', providerType: 'local' }];
        return undefined;
      },
    });
    hDenied.assertNodeAbsent('#f-nsfw');
  }

  // 2. Authorized account with allowNsfw && showNsfw renders #f-nsfw, changes URL only without mutating state.auth.showNsfw.
  const h = await bootWithPrefs(t, {
    url: '/libraries?tag_all=Sci-Fi%2C%20Action&exclude_tag=%E6%81%8B%E7%88%B1&exclude_genre=%E6%81%90%E6%80%96&nsfw=exclude',
    auth: { userId: 'u-nsfw', allowNsfw: true, showNsfw: true },
    prefs: { shelfInfiniteScroll: false },
    onApi: (req) => {
      if (req.pathname === '/api/v1/libraries') return [{ id: 'LIB0000000001', name: '主库', providerType: 'local' }];
      if (req.pathname === '/api/v1/series') {
        return { content: [{ id: 'SER0000000001', name: '作品 1' }], totalElements: 1, totalPages: 1 };
      }
      return undefined;
    },
  });

  const nsfwEl = h.assertNodePresent('#f-nsfw');
  const seriesReq = h.requests.filter((r) => r.pathname === '/api/v1/series').at(-1);
  assert.ok(seriesReq);
  assert.deepEqual(seriesReq.searchParams.getAll('tag_all'), ['Sci-Fi, Action'], 'comma inside tag must remain intact');
  assert.deepEqual(seriesReq.searchParams.getAll('exclude_tag'), ['恋爱']);
  assert.deepEqual(seriesReq.searchParams.getAll('exclude_genre'), ['恐怖']);
  assert.equal(seriesReq.searchParams.get('nsfw'), 'exclude');

  const chipsHtml = h.assertNodePresent('#f-active').innerHTML;
  assert.match(chipsHtml, /filter-chip-exclude[^>]*data-filter-clear="nsfw"[^>]*>分级<strong>排除 NSFW<\/strong>/);
  assert.match(chipsHtml, /data-filter-clear="tag_all" data-filter-value="Sci-Fi, Action"/);
  assert.match(chipsHtml, /filter-chip-exclude[^>]*data-filter-clear="exclude_tag" data-filter-value="恋爱"/);
  assert.match(chipsHtml, /filter-chip-exclude[^>]*data-filter-clear="exclude_genre" data-filter-value="恐怖"/);

  await h.change(nsfwEl, 'only');
  assert.equal(h.MA.state.auth.showNsfw, true, '#f-nsfw change must never mutate account showNsfw preference');
  const nextSearch = h.window.location.search;
  assert.match(nextSearch, /[?&]nsfw=only\b/);
  assert.match(nextSearch, /tag_all=Sci-Fi%2C\+Action/);

  // Removing a single exclude chip strips only that chip and preserves the rest.
  await h.click('button[data-filter-clear="exclude_tag"][data-filter-value="恋爱"]');
  const afterRemove = new URLSearchParams(h.window.location.search);
  assert.deepEqual(afterRemove.getAll('exclude_tag'), []);
  assert.deepEqual(afterRemove.getAll('tag_all'), ['Sci-Fi, Action']);
  assert.equal(afterRemove.get('nsfw'), 'only');
});

test('taxonomy filter picker supports Top 20, 180ms debounced search, IME composition guard, and include/exclude mutual exclusion', async (t) => {
  const fetchLog = [];
  const h = await bootWithPrefs(t, {
    url: '/libraries?tag_all=%E7%83%AD%E9%97%A8',
    prefs: { shelfExpandAdvanced: true, shelfInfiniteScroll: false },
    onApi: (req) => {
      if (req.pathname === '/api/v1/libraries') return [{ id: 'lib1', name: '主库', providerType: 'local' }];
      if (req.pathname === '/admin/api/bookshelf/tags') {
        const q = req.searchParams.get('q') || '';
        fetchLog.push(q);
        if (!q) {
          return {
            items: [
              { name: '热门', count: 42 },
              { name: '恋爱', count: 18 },
              { name: '科幻, 机甲', count: 9 },
            ],
            totalUnique: 65,
            truncated: true,
          };
        }
        return {
          items: [{ name: '冷門繁體', count: 2 }],
          totalUnique: 65,
          truncated: false,
        };
      }
      return undefined;
    },
  });

  await h.click('#f-tag');
  assert.deepEqual(fetchLog, ['']);
  const panel = h.assertNodePresent('.tax-picker-popover[data-tax-picker="tags"]');
  assert.match(h.assertNodePresent('.tax-picker-meta').textContent, /热门前 3.*共 65 个标签/);

  // IME composing input MUST NOT trigger debounced fetch.
  const searchInput = h.assertNodePresent('.tax-picker-search');
  searchInput.value = 'lengmen';
  searchInput.dispatchEvent(new DomEvent('compositionstart', { bubbles: true }));
  searchInput.dispatchEvent(new DomEvent('input', { bubbles: true, isComposing: true }));
  await h.advanceTime(220);
  assert.deepEqual(fetchLog, [''], 'input during IME composition must not fire search');

  // compositionend triggers 180ms debounced search.
  searchInput.value = '冷门繁体';
  searchInput.dispatchEvent(new DomEvent('compositionend', { bubbles: true }));
  await h.advanceTime(179);
  assert.deepEqual(fetchLog, [''], 'debounce must wait full 180ms');
  await h.advanceTime(1);
  assert.deepEqual(fetchLog, ['', '冷门繁体']);

  // Click exclude button on the searched rare tag -> closes popover & updates URL.
  const excBtn = panel.querySelector('button[data-tax-act="exclude"][data-tax-val="冷門繁體"]');
  assert.ok(excBtn, 'rare tag row must render exclude button');
  await h.click(excBtn);
  h.assertNodeAbsent('.tax-picker-popover');
  const sp1 = new URLSearchParams(h.window.location.search);
  assert.deepEqual(sp1.getAll('tag_all'), ['热门']);
  assert.deepEqual(sp1.getAll('exclude_tag'), ['冷門繁體']);

  // Include -> Exclude mutual exclusion -> Toggle off on comma-containing tag ('科幻, 机甲').
  await h.click('#f-tag');
  const incComma = h.assertNodePresent('.tax-picker-popover button[data-tax-act="include"][data-tax-val="科幻, 机甲"]');
  await h.click(incComma);
  assert.deepEqual(new URLSearchParams(h.window.location.search).getAll('tag_all'), ['热门', '科幻, 机甲']);

  await h.click('#f-tag');
  const excComma = h.assertNodePresent('.tax-picker-popover button[data-tax-act="exclude"][data-tax-val="科幻, 机甲"]');
  await h.click(excComma);
  const sp2 = new URLSearchParams(h.window.location.search);
  assert.deepEqual(sp2.getAll('tag_all'), ['热门'], 'switching to exclude must remove from include');
  assert.deepEqual(sp2.getAll('exclude_tag'), ['冷門繁體', '科幻, 机甲']);

  await h.click('#f-tag');
  const excCommaOff = h.assertNodePresent('.tax-picker-popover button[data-tax-act="exclude"][data-tax-val="科幻, 机甲"]');
  await h.click(excCommaOff);
  const sp3 = new URLSearchParams(h.window.location.search);
  assert.deepEqual(sp3.getAll('exclude_tag'), ['冷門繁體'], 'clicking active exclude toggles it back off');
});

test('shelf library pill context menu enforces admin-only desktop right-click/Shift+F10, 1A no-delete, touch ignore, and hide redirect', async (t) => {
  // 0. Non-admin user must never open shelf library context menu.
  const nonAdmin = await bootWithPrefs(t, {
    url: '/libraries/LIB000000000L',
    auth: { userId: 'u-regular', role: 'user', isAdmin: false },
    onApi: (req) => {
      if (req.pathname === '/api/v1/libraries') {
        return [{ id: 'LIB000000000L', name: '本地书库', providerType: 'local', enabled: true }];
      }
      return undefined;
    },
  });
  const nonAdminPill = nonAdmin.assertNodePresent('a.lib-pill[data-shelf-lib-id="LIB000000000L"]');
  nonAdminPill.dispatchEvent(new DomEvent('contextmenu', { bubbles: true, cancelable: true, pointerType: 'mouse', clientX: 80, clientY: 80 }));
  await nonAdmin.settle();
  nonAdmin.assertNodeAbsent('#shelf-lib-context-menu');

  // Admin bookshelf session.
  const libs = [
    { id: 'LIB000000000U', name: '联合主库', providerType: 'union', enabled: true },
    { id: 'LIB000000000L', name: '本地书库', providerType: 'local', enabled: true },
  ];
  const h = await bootWithPrefs(t, {
    url: '/libraries/LIB000000000L',
    auth: { userId: 'admin-1', isAdmin: true },
    onApi: (req) => {
      if (req.pathname === '/api/v1/libraries') return libs;
      if (req.pathname === '/admin/api/libraries/LIB000000000U/union-refresh' && req.method === 'POST') return { ok: true };
      if (req.pathname === '/admin/api/libraries/LIB000000000L' && req.method === 'PUT') return { ok: true };
      return undefined;
    },
    clearBootLogs: true,
  });

  const strip = h.assertNodePresent('.lib-strip');
  const allPill = strip.querySelector('a.lib-pill:not([data-shelf-lib-id])');
  assert.ok(allPill, 'expected All Libraries pill');
  const unionPill = h.assertNodePresent('a.lib-pill[data-shelf-lib-id="LIB000000000U"]');
  const localPill = h.assertNodePresent('a.lib-pill[data-shelf-lib-id="LIB000000000L"]');

  // 1. Right-click on "全部书库" pill MUST NOT open menu.
  allPill.dispatchEvent(new DomEvent('contextmenu', { bubbles: true, cancelable: true, clientX: 50, clientY: 50 }));
  await h.settle();
  h.assertNodeAbsent('#shelf-lib-context-menu');

  // 2. Touch long-press MUST NOT open menu.
  localPill.dispatchEvent(new DomEvent('pointerdown', { bubbles: true, pointerType: 'touch' }));
  localPill.dispatchEvent(new DomEvent('contextmenu', { bubbles: true, cancelable: true, pointerType: 'touch', clientX: 50, clientY: 50 }));
  await h.settle();
  h.assertNodeAbsent('#shelf-lib-context-menu');

  // 3. Desktop right-click on union pill opens menu with 7 items (incl. #25 parse-vc), union rebuild label, and ZERO delete item (1A).
  unionPill.dispatchEvent(new DomEvent('pointerdown', { bubbles: true, pointerType: 'mouse' }));
  unionPill.dispatchEvent(new DomEvent('contextmenu', { bubbles: true, cancelable: true, pointerType: 'mouse', clientX: 120, clientY: 120 }));
  await h.settle();
  const unionMenu = h.assertNodePresent('#shelf-lib-context-menu');
  const unionActs = unionMenu.querySelectorAll('button[data-shelf-ctx-act]').map((b) => b.getAttribute('data-shelf-ctx-act'));
  assert.deepEqual(unionActs, ['sweep', 'scan', 'scrape', 'cover', 'parse-vc', 'edit', 'hide']);
  assert.equal(h.assertNodePresent('#shelf-lib-context-menu button[data-shelf-ctx-act="scan"]').textContent, '重建联合书库');
  assert.equal(/删除/.test(unionMenu.innerHTML), false, '1A forbids destructive Delete option in shelf context menu');

  // Click scan on union pill -> POST union-refresh, stays on shelf without redirecting to /admin.
  await h.click('#shelf-lib-context-menu button[data-shelf-ctx-act="scan"]');
  const refreshReq = h.requests.find((r) => r.pathname === '/admin/api/libraries/LIB000000000U/union-refresh');
  assert.ok(refreshReq, 'expected POST /admin/api/libraries/LIB000000000U/union-refresh');
  assert.equal(refreshReq.method, 'POST');
  assert.equal(h.window.location.pathname, '/libraries/LIB000000000L', 'must stay on bookshelf without navigating to /admin');

  // 4. Shift+F10 on active local pill opens menu, hiding active library redirects to /libraries.
  const freshLocalPill = h.assertNodePresent('a.lib-pill[data-shelf-lib-id="LIB000000000L"]');
  freshLocalPill.dispatchEvent(new DomEvent('keydown', { bubbles: true, cancelable: true, key: 'F10', shiftKey: true }));
  await h.settle();
  assert.equal(h.assertNodePresent('#shelf-lib-context-menu button[data-shelf-ctx-act="scan"]').textContent, '扫描书库');

  await h.click('#shelf-lib-context-menu button[data-shelf-ctx-act="hide"]');
  const hideReq = h.requests.find((r) => r.pathname === '/admin/api/libraries/LIB000000000L' && r.method === 'PUT');
  assert.ok(hideReq, 'expected PUT /admin/api/libraries/LIB000000000L');
  assert.deepEqual(hideReq.body, { enabled: false });
  assert.equal(h.window.location.pathname, '/libraries', 'hiding active library must navigate back to All Libraries');
});

test('backdrop dismiss prevents drag-out accidental close and Escape stack unwinds confirmModal -> popover -> openModal', async (t) => {
  const h = await bootWithPrefs(t, {
    url: '/libraries',
    prefs: { shelfExpandAdvanced: true },
    onApi: (req) => {
      if (req.pathname === '/admin/api/bookshelf/tags') {
        return { items: [{ name: '科幻', count: 10 }], totalUnique: 1, truncated: false };
      }
      return undefined;
    },
  });

  // 1. Open modal and verify backdrop dismiss rejects drag-out, reverse-drag, and right-click.
  h.MA.core.openModal({ title: '底层弹窗', bodyHTML: '<input id="modal-inner-input">', anchored: true, stable: true });
  const bd = h.assertNodePresent('#modal-backdrop');
  const innerInput = h.assertNodePresent('#modal-inner-input');

  // Drag from inside input releasing onto backdrop -> MUST NOT dismiss.
  innerInput.dispatchEvent(new DomEvent('pointerdown', { bubbles: true, button: 0 }));
  innerInput.dispatchEvent(new DomEvent('mousedown', { bubbles: true, button: 0 }));
  bd.dispatchEvent(new DomEvent('pointerup', { bubbles: true, button: 0 }));
  bd.dispatchEvent(new DomEvent('mouseup', { bubbles: true, button: 0 }));
  bd.dispatchEvent(new DomEvent('click', { bubbles: true, button: 0 }));
  await h.settle();
  h.assertNodePresent('#modal-backdrop');

  // Press on backdrop, release inside dialog -> MUST NOT dismiss.
  bd.dispatchEvent(new DomEvent('pointerdown', { bubbles: true, button: 0 }));
  innerInput.dispatchEvent(new DomEvent('pointerup', { bubbles: true, button: 0 }));
  bd.dispatchEvent(new DomEvent('click', { bubbles: true, button: 0 }));
  await h.settle();
  h.assertNodePresent('#modal-backdrop');

  // Right-click on backdrop -> MUST NOT dismiss.
  bd.dispatchEvent(new DomEvent('pointerdown', { bubbles: true, button: 2 }));
  bd.dispatchEvent(new DomEvent('pointerup', { bubbles: true, button: 2 }));
  bd.dispatchEvent(new DomEvent('click', { bubbles: true, button: 2 }));
  await h.settle();
  h.assertNodePresent('#modal-backdrop');

  // 2. Escape stack: openModal + real mid-tier shelf popover + confirmModal unwinds strictly top-down.
  await h.click('#f-tag');
  h.assertNodePresent('.tax-picker-popover');

  const confirmPromise = h.MA.core.confirmModal('确认操作？');
  h.assertNodePresent('#confirm-backdrop');

  // 1st Escape closes ONLY confirmModal (real keydown dispatches on activeElement/body so capture runs before bubble on document).
  await h.keydown(h.document.activeElement || h.document.body, 'Escape');
  assert.equal(await confirmPromise, false);
  h.assertNodeAbsent('#confirm-backdrop');
  h.assertNodePresent('.tax-picker-popover');
  h.assertNodePresent('#modal-backdrop');

  // 2nd Escape closes ONLY mid-tier popover.
  await h.keydown(h.document.activeElement || h.document.body, 'Escape');
  h.assertNodeAbsent('.tax-picker-popover');
  h.assertNodePresent('#modal-backdrop');

  // 3rd Escape closes underlying openModal.
  await h.keydown(h.document.activeElement || h.document.body, 'Escape');
  h.assertNodeAbsent('#modal-backdrop');

  // 3. Clean primary click on backdrop DOES dismiss.
  h.MA.core.openModal({ title: '二次弹窗', bodyHTML: '<p>body</p>' });
  h.assertNodePresent('#modal-backdrop');
  await h.backdropClick('#modal-backdrop');
  h.assertNodeAbsent('#modal-backdrop');
});

test('partialResizeUpdate keeps #f-tag picker, publishers, and library pill context menu alive with fresh AbortSignal, while non-resize silent refresh closes open popovers', async (t) => {
  let simCols = 7;
  const h = createWithPrefs(t, {
    url: '/libraries/lib1?page=3',
    innerWidth: 1350,
    auth: { userId: 'admin-1', isAdmin: true },
    prefs: { shelfInfiniteScroll: false, shelfPageSize: 36 },
    onApi: (req) => {
      if (req.pathname === '/api/v1/libraries' || req.pathname === '/admin/api/libraries') {
        return [{ id: 'lib1', name: '本地书库', providerType: 'local', rootPath: '/books', enabled: true }];
      }
      if (req.pathname === '/admin/api/schedules') return { timezone: 'UTC', schedules: {} };
      if (req.pathname === '/admin/api/metadata/overview') return {};
      if (req.pathname === '/admin/api/sweep-prefs') return { prefs: {} };
      if (req.pathname === '/admin/api/localfs/probe') return { watchSupported: true, fsType: 'ext4' };
      if (req.pathname === '/api/v1/publishers') return ['讲谈社'];
      if (req.pathname === '/admin/api/bookshelf/tags') {
        return { items: [{ name: '科幻', count: 12 }], totalUnique: 1, truncated: false };
      }
      if (req.pathname === '/api/v1/series') {
        const size = Number(req.searchParams.get('size')) || 36;
        const page = Number(req.searchParams.get('page')) || 0;
        const content = Array.from({ length: size }, (_, i) => ({ id: `s${page * size + i}`, name: '作品' }));
        return { content, totalElements: 260, totalPages: Math.ceil(260 / size) };
      }
      return undefined;
    },
  });
  attachGridColumnMock(h, () => simCols);
  await h.settle();

  const firstAbort = h.MA.state.shelfAbort;
  const firstView = h.MA.state.shelfView;
  assert.ok(firstAbort && !firstAbort.signal.aborted);

  // Trigger partialResizeUpdate (7 cols -> 6 cols replaces ?page=3 with ?page=2, swaps shelfAbort & shelfView).
  simCols = 6;
  await h.MA.shelf.renderLibraries('lib1', { silent: true, resize: true });
  await h.settle();
  assert.equal(firstAbort.signal.aborted, true, 'resize refresh must abort previous shelfAbort');
  assert.notEqual(h.MA.state.shelfView, firstView, 'resize refresh must create new shelfView');
  assert.equal(h.MA.state.shelfAbort.signal.aborted, false, 'current shelfAbort must stay live');

  // 1. Expanding advanced filters after partialResizeUpdate loads publishers with live signal.
  await h.click('#f-adv-toggle');
  const pubFetch = h.requests.filter((r) => r.pathname === '/api/v1/publishers').at(-1);
  assert.ok(pubFetch && pubFetch.aborted === false, 'loadPublishers must use fresh AbortSignal after partialResizeUpdate');
  assert.match(h.assertNodePresent('#f-pub').innerHTML, /讲谈社/);

  // 2. #f-tag picker still works after partialResizeUpdate + ?page replaceState using live AbortSignal.
  await h.click('#f-tag');
  const tagFetch = h.requests.filter((r) => r.pathname === '/admin/api/bookshelf/tags').at(-1);
  assert.ok(tagFetch, '#f-tag must fetch taxonomy stats after partialResizeUpdate');
  assert.equal(tagFetch.aborted, false);
  assert.equal(tagFetch.signal, h.MA.state.shelfAbort.signal);
  h.assertNodePresent('.tax-picker-popover [data-tax-name="科幻"]');

  // 3. Admin right-click context menu on library pill still executes async edit flow after partialResizeUpdate.
  const libPill = h.assertNodePresent('a.lib-pill[data-shelf-lib-id="lib1"]');
  libPill.dispatchEvent(new DomEvent('contextmenu', { bubbles: true, cancelable: true, pointerType: 'mouse', clientX: 80, clientY: 90 }));
  await h.settle();
  h.assertNodePresent('#shelf-lib-context-menu');
  await h.click('#shelf-lib-context-menu button[data-shelf-ctx-act="edit"]');
  h.assertNodePresent('#modal-backdrop');
  h.MA.core.closeModal();
  h.assertNodeAbsent('#modal-backdrop');

  // 4. Non-resize silent:true full refresh automatically closes any open shelf popover before replacing content.
  await h.click('#f-tag');
  const openPopover = h.assertNodePresent('.tax-picker-popover[data-tax-picker="tags"]');
  assert.equal(openPopover.isConnected, true);
  await h.MA.shelf.renderLibraries('lib1', { silent: true });
  await h.settle();
  assert.equal(openPopover.isConnected, false, 'non-resize silent refresh must close and remove open popover');
  h.assertNodeAbsent('.tax-picker-popover');
});

test('taxonomy filter picker increments fetchSeq during 180ms debounce and compositionstart to drop late stale responses', async (t) => {
  const pendingFetches = [];
  const h = await bootWithPrefs(t, {
    url: '/libraries',
    prefs: { shelfExpandAdvanced: true },
    onApi: (req) => {
      if (req.pathname === '/admin/api/bookshelf/tags') {
        const d = createDeferred();
        pendingFetches.push({ q: req.searchParams.get('q') || '', deferred: d });
        return d.promise;
      }
      return undefined;
    },
  });

  // 1. Open starts initial Top-20 fetch (seq=1), still in flight.
  await h.click('#f-tag');
  assert.equal(pendingFetches.length, 1);
  assert.equal(pendingFetches[0].q, '');
  const searchInput = h.assertNodePresent('.tax-picker-search');
  const listEl = h.assertNodePresent('.tax-picker-list');

  // 2. Typing 'abc' increments fetchSeq immediately during 180ms debounce window; stale Top-20 response is dropped.
  await h.input(searchInput, 'abc');
  pendingFetches[0].deferred.resolve({ items: [{ name: '旧热门标签', count: 99 }], totalUnique: 99, truncated: true });
  await h.flushMicrotasks();
  assert.doesNotMatch(listEl.innerHTML, /旧热门标签/, 'stale response arriving inside 180ms debounce window must be dropped');

  // 3. Let 180ms debounce fire fetch for 'abc', then start IME composition -> late 'abc' response is dropped.
  await h.advanceTime(180);
  assert.equal(pendingFetches.length, 2);
  assert.equal(pendingFetches[1].q, 'abc');
  searchInput.dispatchEvent(new DomEvent('compositionstart', { bubbles: true }));
  pendingFetches[1].deferred.resolve({ items: [{ name: '中间态标签', count: 10 }], totalUnique: 99, truncated: false });
  await h.flushMicrotasks();
  assert.doesNotMatch(listEl.innerHTML, /中间态标签/, 'in-flight response arriving after compositionstart must be dropped');

  // 4. IME composition finishes with '最终标签' -> renders cleanly.
  searchInput.value = '最终标签';
  searchInput.dispatchEvent(new DomEvent('compositionend', { bubbles: true }));
  await h.advanceTime(180);
  assert.equal(pendingFetches.length, 3);
  assert.equal(pendingFetches[2].q, '最终标签');
  pendingFetches[2].deferred.resolve({ items: [{ name: '最终标签', count: 5 }], totalUnique: 99, truncated: false });
  await h.settle();
  h.assertNodePresent('.tax-picker-list [data-tax-name="最终标签"]');
});

// ---------------------------------------------------------------------------
// 6. X-FK115-Catalog-Revision Sync & Cover Version Bumping
// ---------------------------------------------------------------------------

test('X-FK115-Catalog-Revision header and auth status catalogRevision bump cover version monotonically', async (t) => {
  let seriesRev = '10';
  let authRev = 10;
  const h = await bootWithPrefs(t, {
    url: '/libraries',
    auth: { userId: 'u1', catalogRevision: 10 },
    onApi: (req) => {
      if (req.pathname === '/admin/api/auth/status') {
        return { ...DEFAULT_AUTH, userId: 'u1', catalogRevision: authRev };
      }
      if (req.pathname === '/api/v1/series') {
        return mockResponse(
          200,
          { content: [{ id: 's1', name: 'Work 1' }], totalElements: 1, totalPages: 1 },
          { 'X-FK115-Catalog-Revision': seriesRev },
        );
      }
      return undefined;
    },
    clearBootLogs: true,
  });

  assert.equal(h.MA.state.catalogRev, 10);
  assert.equal(h.localStorage.getItem('fk115_catalog_rev_u1'), '10');
  const initialCoverVer = h.MA.state.coverVer;

  // Same or lower catalog revision header must NOT bump coverVer.
  seriesRev = '10';
  await h.MA.core.api('/api/v1/series');
  assert.equal(h.MA.state.coverVer, initialCoverVer);
  seriesRev = '8';
  await h.MA.core.api('/api/v1/series');
  assert.equal(h.MA.state.coverVer, initialCoverVer);

  // Strictly higher X-FK115-Catalog-Revision bumps coverVer and persists to localStorage.
  seriesRev = '15';
  await h.MA.core.api('/api/v1/series');
  assert.equal(h.MA.state.catalogRev, 15);
  assert.equal(h.localStorage.getItem('fk115_catalog_rev_u1'), '15');
  assert.ok(h.MA.state.coverVer > initialCoverVer);

  // BFCache pageshow observing an even newer catalogRevision bumps coverVer and reroutes.
  const beforeBfcacheVer = h.MA.state.coverVer;
  const beforeBfcacheSeq = h.MA.state.routeSeq;
  authRev = 21;
  dispatchPageshow(h, true);
  await h.settle();
  assert.equal(h.MA.state.catalogRev, 21);
  assert.ok(h.MA.state.coverVer > beforeBfcacheVer);
  assert.ok(h.MA.state.routeSeq > beforeBfcacheSeq);
});

test('filter form serializes q, sort, read_status, publisher, author into URL query, renders chips, and clears all', async (t) => {
  const h = await bootWithPrefs(t, {
    url: '/libraries/lib1?page=2',
    prefs: { shelfInfiniteScroll: false, shelfExpandAdvanced: true },
    onApi: (req) => {
      if (req.pathname === '/api/v1/libraries') return [{ id: 'lib1', name: '主库', providerType: 'local' }];
      if (req.pathname === '/api/v1/publishers') return ['集英社', '讲谈社'];
      if (req.pathname === '/api/v1/series') {
        return { content: [{ id: 's1', libraryId: 'lib1', name: '海贼王' }], totalElements: 1, totalPages: 1 };
      }
      return undefined;
    },
    clearBootLogs: true,
  });

  await h.input('#f-q', '海贼');
  await h.input('#f-author', '尾田');
  h.assertNodePresent('#f-sort').value = 'bgmScore,desc';
  h.assertNodePresent('#f-read').value = 'IN_PROGRESS';
  h.assertNodePresent('#f-pub').value = '集英社';
  await h.submit('#filter-form');

  const sp = new URLSearchParams(h.window.location.search);
  assert.equal(sp.get('page'), null, 'submitting filters must strip stale page param');
  assert.equal(sp.get('q'), '海贼');
  assert.equal(sp.get('sort'), 'bgmScore,desc');
  assert.equal(sp.get('read_status'), 'IN_PROGRESS');
  assert.equal(sp.get('publisher'), '集英社');
  assert.equal(sp.get('author'), '尾田');

  const seriesReq = h.requests.filter((r) => r.pathname === '/api/v1/series').at(-1);
  assert.ok(seriesReq);
  assert.equal(seriesReq.searchParams.get('search'), '海贼');
  assert.equal(seriesReq.searchParams.get('sort'), 'bgmScore,desc');
  assert.equal(seriesReq.searchParams.get('read_status'), 'IN_PROGRESS');
  assert.equal(seriesReq.searchParams.get('publisher'), '集英社');
  assert.equal(seriesReq.searchParams.get('author'), '尾田');

  const activeHtml = h.assertNodePresent('#f-active').innerHTML;
  assert.match(activeHtml, /关键词<strong>海贼<\/strong>/);
  assert.match(activeHtml, /阅读<strong>阅读中<\/strong>/);
  assert.match(activeHtml, /出版社<strong>集英社<\/strong>/);
  assert.match(activeHtml, /作者<strong>尾田<\/strong>/);
  h.assertNodePresent('#f-clear-all');

  await h.click('#f-clear-all');
  assert.equal(h.window.location.pathname + h.window.location.search, '/libraries/lib1');
  h.assertNodeAbsent('#f-clear-all');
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
