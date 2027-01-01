'use strict';

const test = require('node:test');
const assert = require('node:assert/strict');
const {
  bootSpaHarness,
  createSpaHarness,
  mockResponse,
  createDeferred,
  DomEvent,
  MockFile,
  MockBlob,
} = require('./lib/spa-test-harness.cjs');

// ---------------------------------------------------------------------------
// Shared Fixtures & Helpers
// ---------------------------------------------------------------------------

function makeSeriesFixture(seriesId, count, overrides = {}) {
  const books = Array.from({ length: count }, (_, i) => ({
    id: `${seriesId}-b${i + 1}`,
    name: `Volume ${i + 1}`,
    size: '10 MB',
    number: i + 1,
    media: { pagesCount: 20 },
    metadata: { title: `Volume ${i + 1}`, number: String(i + 1) },
  }));
  return {
    series: {
      id: seriesId,
      libraryId: 'lib-1',
      oneshot: false,
      booksCount: count,
      booksReadCount: 0,
      booksInProgressCount: 0,
      metadata: {
        title: seriesId,
        status: 'ONGOING',
        genres: [],
        tags: [],
        alternateTitles: [],
      },
    },
    rawMeta: { coverSource: 'auto', authors: [] },
    originalName: seriesId,
    relativePath: seriesId,
    totalSize: `${count * 10} MB`,
    library: { id: 'lib-1', name: '主库', providerType: 'local', oneshotsDirectory: '' },
    books,
    bookExtras: {},
    ...overrides,
  };
}

function makeBookDetailFixture(bookId, seriesId, overrides = {}) {
  return {
    book: {
      id: bookId,
      name: 'Vol.01.cbz',
      size: '10 MB',
      media: { pagesCount: 20 },
      metadata: {
        title: '第 1 卷',
        number: '1',
        numberSort: 1,
        authors: [],
        tags: [],
        links: [],
      },
    },
    rawBookMeta: { coverSource: 'auto', comicInfoStatus: '' },
    seriesId,
    seriesTitle: `系列 ${seriesId}`,
    originalSeries: `系列 ${seriesId}`,
    libraryId: 'lib-1',
    libraryName: '主库',
    providerType: '115',
    archiveType: 'CBZ',
    relativePath: `系列 ${seriesId}/Vol.01.cbz`,
    indexStatus: '20 页（已建索引）',
    downloadSpeed: '—',
    ...overrides,
  };
}

function withApiDefaults(customHandler) {
  return async (req) => {
    if (customHandler) {
      const res = await customHandler(req);
      if (res !== undefined) return res;
    }
    const p = req.pathname;
    if (p === '/admin/api/maintenance-jobs') return [];
    if (/^\/api\/v1\/series\/[^/]+\/collections$/.test(p)) return [];
    if (/^\/api\/v1\/books\/[^/]+\/readlists$/.test(p)) return [];
    if (/^\/api\/v1\/(?:series|books)\/[^/]+\/retained-matches$/.test(p)) {
      return { isAdmin: false, canRestore: false, canRestoreOwnProgress: false, records: [] };
    }
    if (p.startsWith('/admin/api/bookshelf/versions/')) return { versions: [], lastRead: null };
    if (p === '/admin/api/auth/api-keys' || p === '/admin/api/auth/sessions') return [];
    if (p === '/admin/api/devices' || p === '/admin/api/kobo/devices') return { devices: [] };
    if (p === '/admin/api/bangumi/tracker') return null;
    if (p === '/admin/api/update/status') return { hasUpdate: false };
    if (p === '/admin/api/webdav-accounts' || p === '/admin/api/gdrive-accounts' || p === '/admin/api/remote-accounts') return [];
    if (p === '/admin/api/schedules') return { timezone: 'Asia/Shanghai', schedules: {} };
    if (p === '/admin/api/metadata/overview') return { sources: [], defaultChain: ['bangumi'], libraryChains: {} };
    if (p === '/admin/api/sweep-prefs') return { prefs: {} };
    if (
      p === '/admin/api/pipelines' ||
      p === '/admin/api/scans' ||
      p === '/admin/api/bangumi/runs' ||
      p === '/admin/api/metadata/scrape-runs' ||
      p === '/admin/api/cover-jobs' ||
      p === '/admin/api/ingest-logs'
    ) {
      return [];
    }
    if (p === '/admin/api/kobo/queue') return null;
    if (p === '/admin/api/localfs/probe' && req.method === 'POST') return { watchSupported: true, fsType: 'ext4' };
    return undefined;
  };
}

function makeAccountMePayload(overrides = {}) {
  return {
    user: { id: 'u-1', username: 'alice', role: 'user', allowNsfw: false, showNsfw: false },
    isAdmin: false,
    authorizedLibraries: [],
    hiddenLibraryIds: [],
    visibleLibraries: [],
    preferences: { lowBandwidthPolicy: 'default_off', lowBandwidthMode: null, lowBandwidthEffective: false },
    ...overrides,
  };
}

function cloneJson(val) {
  return JSON.parse(JSON.stringify(val));
}

// ---------------------------------------------------------------------------
// 1. DISPLAY_PREFS.seriesBooksView, cardSize & /account rendering
// ---------------------------------------------------------------------------
test('DISPLAY_PREFS seriesBooksView and cardSize normalize, serialize, persist, and render in /account', async (t) => {
  const h = await bootSpaHarness({
    pathname: '/account',
    auth: {
      claimed: true,
      authenticated: true,
      userId: 'u-1',
      username: 'alice',
      role: 'user',
      isAdmin: false,
      allowNsfw: false,
      showNsfw: false,
    },
    onApi: withApiDefaults((req) => {
      if (req.pathname === '/api/v1/client-settings/user/list') {
        return {
          'webui.series.booksView': { value: 'COVER', allowUnauthenticated: false },
        };
      }
      if (req.pathname === '/api/v1/client-settings/user' && req.method === 'PATCH') {
        return mockResponse(204, null);
      }
      if (req.pathname === '/admin/api/me') return makeAccountMePayload();
      return undefined;
    }),
  });
  t.after(() => h.dispose());

  // Validation & normalization through public runtime contract
  assert.equal(h.MA.core.DISPLAY_PREFS.seriesBooksView.key, 'webui.series.booksView');
  assert.equal(h.MA.core.displayPref('seriesBooksView'), 'cover', 'uppercase COVER from server must normalize to cover');
  assert.equal(h.localStorage.getItem('fk115_display.u-1.seriesBooksView'), 'cover');

  const select = h.assertNodePresent('#disp-pref-seriesBooksView');
  assert.equal(select.value, 'cover');
  const pageHtml = h.assertNodePresent('#page-content').innerHTML;
  assert.match(pageHtml, /系列默认卷视图/);
  assert.match(pageHtml, /列表模式/);
  assert.match(pageHtml, /封面模式/);

  // Changing select persists PATCH to client-settings and updates localStorage
  await h.change('#disp-pref-seriesBooksView', 'list');
  const patchCall = h.requests.find((r) => r.pathname === '/api/v1/client-settings/user' && r.method === 'PATCH');
  assert.ok(patchCall, 'expected PATCH /api/v1/client-settings/user');
  assert.deepEqual(patchCall.body, { 'webui.series.booksView': { value: 'list' } });
  assert.equal(h.MA.core.displayPref('seriesBooksView'), 'list');
  assert.equal(h.localStorage.getItem('fk115_display.u-1.seriesBooksView'), 'list');

  // Invalid enum values fall back to default 'list' when saved
  await h.MA.core.saveDisplayPref('seriesBooksView', 'invalid-val');
  const invalidPatch = h.requests.filter((r) => r.pathname === '/api/v1/client-settings/user' && r.method === 'PATCH').at(-1);
  assert.deepEqual(invalidPatch.body, { 'webui.series.booksView': { value: 'list' } });
  assert.equal(h.MA.core.displayPref('seriesBooksView'), 'list');

  // Card size (compact / standard / large) updates <html data-card-size> & localStorage
  const cardSelect = h.assertNodePresent('#disp-pref-cardSize');
  assert.equal(cardSelect.value, 'standard');
  assert.equal(h.document.documentElement.dataset.cardSize, undefined);

  await h.change('#disp-pref-cardSize', 'compact');
  assert.equal(h.document.documentElement.dataset.cardSize, 'compact');
  assert.equal(h.localStorage.getItem('fk115_card_size'), 'compact');
  assert.equal(h.MA.core.getCardSize(), 'compact');

  await h.change('#disp-pref-cardSize', 'large');
  assert.equal(h.document.documentElement.dataset.cardSize, 'large');
  assert.equal(h.localStorage.getItem('fk115_card_size'), 'large');

  await h.change('#disp-pref-cardSize', 'standard');
  assert.equal(h.document.documentElement.dataset.cardSize, undefined);
  assert.equal(h.localStorage.getItem('fk115_card_size'), 'standard');

  // resetDisplayPrefs clears override state too
  h.MA.state.seriesBooksViewOverride = { seriesId: 's-1', mode: 'cover' };
  h.MA.core.resetDisplayPrefs();
  assert.deepEqual(cloneJson(h.MA.state.seriesBooksViewOverride), { seriesId: '', mode: '' });
  assert.equal(h.MA.core.displayPref('seriesBooksView'), 'list');
});

// ---------------------------------------------------------------------------
// 2. Temporary series books view lifecycle across routes (zero persistence)
// ---------------------------------------------------------------------------
test('series temporary view override survives /series/A -> /book/b1 -> /series/A, resets on /series/B or other routes, and never writes client-settings/localStorage/query', async (t) => {
  const makeDetail = (sid) => makeSeriesFixture(sid, 2, {
    series: {
      id: sid,
      libraryId: 'lib-1',
      oneshot: false,
      booksCount: 2,
      booksReadCount: 0,
      booksInProgressCount: 0,
      metadata: { title: `系列 ${sid}`, status: 'ONGOING', genres: [], tags: [], alternateTitles: [] },
    },
    originalName: `系列 ${sid}`,
    relativePath: `系列 ${sid}`,
    library: { id: 'lib-1', name: '主库', providerType: '115', oneshotsDirectory: '' },
  });

  const h = await bootSpaHarness({
    pathname: '/series/A',
    onApi: withApiDefaults((req) => {
      if (req.pathname === '/api/v1/client-settings/user/list') {
        return { 'webui.series.booksView': { value: 'list' } };
      }
      if (req.pathname === '/admin/api/series/A/detail') return makeDetail('A');
      if (req.pathname === '/admin/api/series/B/detail') return makeDetail('B');
      if (req.pathname === '/admin/api/books/A-b1/detail') return makeBookDetailFixture('A-b1', 'A');
      return undefined;
    }),
  });
  t.after(() => h.dispose());

  // 1. Enter /series/A -> starts in global default 'list'
  h.assertNodePresent('#series-books-body .volume-list', 'should start in list view');

  // 2. Toggle temporarily to 'cover' -> zero API / localStorage / query changes
  const callsBeforeToggle = h.requests.length;
  const lsBeforeToggle = h.localStorage.getItem('fk115_display.u-admin.seriesBooksView');
  await h.click('button[data-books-view="cover"]');
  assert.equal(h.requests.length, callsBeforeToggle, 'temporary toggle must make zero network requests');
  assert.equal(h.window.location.search, '', 'temporary toggle must not mutate URL query');
  assert.equal(h.localStorage.getItem('fk115_display.u-admin.seriesBooksView'), lsBeforeToggle, 'temporary toggle must not overwrite localStorage');
  h.assertNodePresent('#series-books-body .series-books-cover-grid');

  // 3. Navigate to /book/A-b1 -> override stays intact
  await h.navigateTo('/book/A-b1');
  assert.deepEqual(cloneJson(h.MA.state.seriesBooksViewOverride), { seriesId: 'A', mode: 'cover' });

  // 4. Navigate back to /series/A -> retains temporary 'cover' mode
  await h.navigateTo('/series/A');
  h.assertNodePresent('#series-books-body .series-books-cover-grid', 'returning to /series/A must preserve temporary cover mode');

  // 5. Navigate to /series/B -> clears override and falls back to global 'list'
  await h.navigateTo('/series/B');
  assert.deepEqual(cloneJson(h.MA.state.seriesBooksViewOverride), { seriesId: '', mode: '' });
  h.assertNodePresent('#series-books-body .volume-list', '/series/B must fall back to global default list view');

  // 6. Toggle cover on B, then visit /libraries -> clears override
  await h.click('button[data-books-view="cover"]');
  assert.equal(h.MA.state.seriesBooksViewOverride.seriesId, 'B');
  await h.navigateTo('/libraries');
  assert.deepEqual(cloneJson(h.MA.state.seriesBooksViewOverride), { seriesId: '', mode: '' });

  // Zero PATCH /api/v1/client-settings/user calls anywhere
  assert.equal(
    h.requests.filter((r) => r.pathname === '/api/v1/client-settings/user').length,
    0,
  );
});

// ---------------------------------------------------------------------------
// 3. Cover mode 60-volume batching, IntersectionObserver lazy loading & bounded batch read/unread
// ---------------------------------------------------------------------------
test('series cover mode renders 60 books per batch with IntersectionObserver lazy covers and bounded-concurrency batch read/unread', async (t) => {
  const books = Array.from({ length: 130 }, (_, i) => {
    const idx = i + 1;
    return {
      id: `b-${idx}`,
      name: `Vol.${String(idx).padStart(3, '0')}.cbz`,
      size: '15 MB',
      number: idx,
      media: { pagesCount: 100 },
      readProgress: idx <= 2 ? { page: 100, completed: true } : null,
      metadata: { title: `第 ${idx} 卷`, number: String(idx) },
    };
  });

  const detail = {
    series: {
      id: 's-long',
      libraryId: 'lib-1',
      oneshot: false,
      booksCount: 130,
      booksReadCount: 2,
      booksInProgressCount: 0,
      metadata: { title: '长篇连载', status: 'ONGOING', genres: [], tags: [], alternateTitles: [] },
    },
    rawMeta: { coverSource: 'auto', authors: [] },
    originalName: '长篇连载',
    relativePath: '长篇连载',
    totalSize: '1.9 GB',
    library: { id: 'lib-1', name: '主库', providerType: 'local' },
    books,
    bookExtras: {
      'b-1': { comicInfoStatus: 'parsed', coverSource: 'custom', hasCustomCover: true },
    },
  };

  let inFlight = 0;
  let maxInFlight = 0;
  const heldWrites = [];
  let holdBatchWrites = false;

  const h = await bootSpaHarness({
    pathname: '/series/s-long',
    localStorage: { 'fk115_display.u-admin.seriesBooksView': 'cover' },
    onApi: withApiDefaults((req) => {
      if (req.pathname === '/api/v1/client-settings/user/list') {
        return { 'webui.series.booksView': { value: 'cover' } };
      }
      if (req.pathname === '/admin/api/series/s-long/detail') return detail;
      if (req.pathname.endsWith('/read-progress')) {
        if (!holdBatchWrites) return mockResponse(204, null);
        inFlight += 1;
        if (inFlight > maxInFlight) maxInFlight = inFlight;
        const d = createDeferred();
        heldWrites.push({ req, d });
        return d.promise.then(() => {
          inFlight -= 1;
          return mockResponse(204, null);
        });
      }
      return undefined;
    }),
  });
  t.after(() => h.dispose());

  // First batch renders 60 cards + IntersectionObserver on data-src images
  let cards = h.document.querySelectorAll('#series-books-body .book-poster-card');
  assert.equal(cards.length, 60);
  assert.match(h.assertNodePresent('#series-books-more-bar').innerHTML, /已显示 <strong>60<\/strong> \/ 130 卷/);

  assert.equal(h.intersectionObservers.length, 1);
  assert.equal(h.intersectionObservers[0].observed.length, 60);
  const firstImg = cards[0].querySelector('img');
  const secondImg = cards[1].querySelector('img');
  assert.ok(firstImg && secondImg, 'expected cover img elements inside poster cards');
  assert.equal(firstImg.getAttribute('src'), null, 'lazy cover must not set src before intersection');
  assert.match(firstImg.getAttribute('data-src'), /^\/api\/v1\/books\/b-1\/thumbnail\?u=u-admin&v=\d+&defer=1&placeholder=1$/);

  // Intersect first image only
  h.intersectionObservers[0].trigger([
    { isIntersecting: true, target: firstImg },
    { isIntersecting: false, target: secondImg },
  ]);
  assert.match(firstImg.getAttribute('src'), /^\/api\/v1\/books\/b-1\/thumbnail\?u=u-admin&v=\d+&defer=1&placeholder=1$/);
  assert.equal(firstImg.getAttribute('data-src'), null);
  assert.equal(secondImg.getAttribute('src'), null);

  // Load more 60 -> 120
  await h.click('#btn-books-load-more');
  assert.equal(h.intersectionObservers[0].disconnected, true, 'previous observer must disconnect on batch re-render');
  cards = h.document.querySelectorAll('#series-books-body .book-poster-card');
  assert.equal(cards.length, 120);
  assert.match(h.assertNodePresent('#series-books-more-bar').innerHTML, /已显示 <strong>120<\/strong> \/ 130 卷/);

  // Batch select mode: select 10 books -> mark read with deterministic bounded concurrency (== 4)
  await h.click('#btn-books-batch-toggle');
  const cbs = h.document.querySelectorAll('#series-books-body input[data-book-select]');
  assert.equal(cbs.length, 120);
  for (let i = 2; i < 12; i += 1) {
    await h.change(cbs[i], true, { settleAfter: false });
  }
  assert.equal(h.assertNodePresent('#series-books-selected-count').textContent, '10');

  holdBatchWrites = true;
  const callsBeforeBatch = h.requests.length;
  await h.click('#btn-books-batch-read', { settleAfter: false });
  await h.flushMicrotasks();

  // Strictly 4 in-flight initially
  assert.equal(heldWrites.length, 4, 'initial wave must cap concurrency at 4');
  assert.equal(maxInFlight, 4);

  // Drain all 10 deterministically wave by wave
  while (heldWrites.length > 0) {
    const batch = heldWrites.splice(0, heldWrites.length);
    for (const item of batch) item.d.resolve();
    await h.flushMicrotasks();
    assert.ok(inFlight <= 4, `concurrency must never exceed 4, got ${inFlight}`);
  }
  await h.settle();
  holdBatchWrites = false;

  assert.equal(maxInFlight, 4, `expected bounded concurrency 4, got ${maxInFlight}`);
  const batchCalls = h.requests.slice(callsBeforeBatch).filter((r) => r.pathname.endsWith('/read-progress'));
  assert.equal(batchCalls.length, 10);
  assert.ok(batchCalls.every((r) => (
    r.method === 'PATCH' &&
    r.body?.completed === true &&
    r.getHeader('X-FK115-User-Id') === 'u-admin'
  )));

  // Partial refresh keeps 120 rendered books and updates b-3..b-12 to read
  assert.equal(h.document.querySelectorAll('#series-books-body .book-poster-card').length, 120);
  h.assertNodePresent('#series-books-body button[data-book-unread="b-3"]');

  // Select all visible (120) -> clear selection -> pick 2 -> batch unread (DELETE)
  await h.click('#btn-books-select-all');
  assert.equal(h.assertNodePresent('#series-books-selected-count').textContent, '120');
  await h.click('#btn-books-select-clear');
  assert.equal(h.assertNodePresent('#series-books-selected-count').textContent, '0');

  const cbsAfter = h.document.querySelectorAll('#series-books-body input[data-book-select]');
  await h.change(cbsAfter[0], true, { settleAfter: false });
  await h.change(cbsAfter[1], true, { settleAfter: false });
  await h.click('#btn-books-batch-unread');

  const deleteCalls = h.requests.filter((r) => r.method === 'DELETE' && r.pathname.endsWith('/read-progress'));
  assert.equal(deleteCalls.length, 2);
  assert.ok(deleteCalls.every((r) => r.getHeader('X-FK115-User-Id') === 'u-admin'));
  h.assertNodePresent('#series-books-body button[data-book-read="b-1"]');

  // Fallback without IntersectionObserver sets src directly with loading="lazy"
  const hNoIO = await bootSpaHarness({
    pathname: '/series/s-long',
    disableIntersectionObserver: true,
    localStorage: { 'fk115_display.u-admin.seriesBooksView': 'cover' },
    onApi: withApiDefaults((req) => {
      if (req.pathname === '/api/v1/client-settings/user/list') return { 'webui.series.booksView': { value: 'cover' } };
      if (req.pathname === '/admin/api/series/s-long/detail') return detail;
      return undefined;
    }),
  });
  t.after(() => hNoIO.dispose());
  const fallbackImg = hNoIO.assertNodePresent('#series-books-body img');
  assert.match(fallbackImg.getAttribute('src'), /^\/api\/v1\/books\/b-1\/thumbnail\?u=u-admin&v=\d+&defer=1&placeholder=1$/);
  assert.equal(fallbackImg.getAttribute('loading'), 'lazy');
});

// ---------------------------------------------------------------------------
// 4. Seven-column series cover grid row alignment
// ---------------------------------------------------------------------------
test('seven-column series cover grids fetch and reveal full rows', async (t) => {
  const books = Array.from({ length: 130 }, (_, i) => ({
    id: `book-${i}`,
    name: `Vol.${i + 1}`,
    size: '10 MB',
    number: i + 1,
    media: { pagesCount: 40 },
    metadata: { title: `Vol.${i + 1}`, number: String(i + 1) },
  }));
  const detailRequests = [];

  const h = await bootSpaHarness({
    pathname: '/series/wide',
    innerWidth: 1350,
    localStorage: { 'fk115_display.u-admin.seriesBooksView': 'cover' },
    extraGlobals: {
      getComputedStyle(el) {
        if (el && (el.id === 'series-books-measure' || el.id === 'series-books-body' || el.classList?.contains('poster-grid'))) {
          return { gridTemplateColumns: '165px 165px 165px 165px 165px 165px 165px', getPropertyValue: () => '' };
        }
        return el && el.style ? el.style : { getPropertyValue: () => '' };
      },
    },
    onApi: withApiDefaults((req) => {
      if (req.pathname === '/api/v1/client-settings/user/list') return { 'webui.series.booksView': { value: 'cover' } };
      if (req.pathname === '/admin/api/series/wide/detail') {
        const offset = Number(req.searchParams.get('booksOffset'));
        const limit = Number(req.searchParams.get('booksLimit'));
        detailRequests.push([offset, limit]);
        const slice = {
          books: books.slice(offset, offset + limit),
          bookExtras: {},
          hasMoreBooks: offset + limit < books.length,
        };
        if (req.searchParams.has('booksOnly')) return slice;
        return {
          ...slice,
          booksTotal: books.length,
          series: { id: 'wide', libraryId: 'lib-1', booksCount: books.length, metadata: { title: '长篇' } },
          rawMeta: { coverSource: 'auto', authors: [] },
          originalName: '长篇',
          relativePath: '长篇',
          totalSize: '1.3 GB',
          library: { id: 'lib-1', name: '主库', providerType: 'local' },
        };
      }
      return undefined;
    }),
  });
  t.after(() => h.dispose());

  const count = () => h.document.querySelectorAll('#series-books-body .book-poster-card').length;
  assert.equal(count(), 56);
  assert.match(h.assertNodePresent('#btn-books-load-more').textContent, /加载更多 56 卷/);

  await h.click('#btn-books-load-more');
  assert.equal(count(), 112);

  await h.click('#btn-books-load-more');
  assert.equal(count(), 130);
  assert.deepEqual(detailRequests, [[0, 56], [56, 56], [112, 18]]);
});

// ---------------------------------------------------------------------------
// 5. Batch read progress stops dispatch on account/logout/route/series/409
// ---------------------------------------------------------------------------
for (const [cause, method] of [
  ['account change', 'PATCH'],
  ['logout', 'DELETE'],
  ['route change', 'PATCH'],
  ['series change', 'DELETE'],
  ['409', 'DELETE'],
]) {
  test(`batch read progress stops dispatch on ${cause}`, async (t) => {
    const progressRequests = [];
    let authStatusCalls = 0;

    const h = await bootSpaHarness({
      pathname: '/series/work',
      onApi: withApiDefaults((req) => {
        if (req.pathname === '/admin/api/auth/status') {
          authStatusCalls += 1;
          return undefined;
        }
        if (req.pathname === '/admin/api/series/work/detail') {
          return makeSeriesFixture('work', 8);
        }
        if (req.pathname.endsWith('/read-progress')) {
          const d = createDeferred();
          progressRequests.push({ req, d });
          if (progressRequests.length > 4) d.resolve(mockResponse(204, null));
          return d.promise;
        }
        return undefined;
      }),
    });
    t.after(() => h.dispose());

    await h.click('#btn-books-batch-toggle');
    await h.click('#btn-books-select-all');

    const authBefore = authStatusCalls;
    await h.click(method === 'PATCH' ? '#btn-books-batch-read' : '#btn-books-batch-unread', { settleAfter: false });
    await h.flushMicrotasks();
    assert.equal(progressRequests.length, 4, 'only 4 concurrent writes may be dispatched initially');

    if (cause === 'account change') h.MA.state.auth.userId = 'new-user';
    if (cause === 'logout') h.MA.state.auth.authenticated = false;
    if (cause === 'route change') h.MA.state.routeSeq += 1;
    if (cause === 'series change') h.window.history.pushState(null, '', '/series/another');
    if (cause === '409') {
      progressRequests[0].d.resolve(mockResponse(409, { error: 'USER_CONTEXT_MISMATCH' }));
      await h.flushMicrotasks();
      assert.equal(authStatusCalls, authBefore + 1, '409 USER_CONTEXT_MISMATCH must trigger auth recovery route refresh');
    }

    for (const item of progressRequests.slice(cause === '409' ? 1 : 0, 4)) {
      item.d.resolve(mockResponse(204, null));
    }
    await h.settle();

    assert.equal(progressRequests.length, 4, 'remaining queued books must not be dispatched after interruption');
    assert.ok(progressRequests.every(({ req }) => (
      req.method === method && req.getHeader('X-FK115-User-Id') === 'u-admin'
    )));
  });
}

// ---------------------------------------------------------------------------
// 6. Single-volume read/unread resync preserves loaded volumes or stops after navigation
// ---------------------------------------------------------------------------
for (const completed of [true, false]) {
  for (const navigateAway of [true, false]) {
    test(`single-volume ${completed ? 'read' : 'unread'} resync ${navigateAway ? 'stops after navigation' : 'preserves loaded volumes'}`, async (t) => {
      const large = !completed && !navigateAway;
      const total = large ? 650 : 130;
      const loaded = large ? 540 : 120;
      const fixture = makeSeriesFixture('work', total);
      const book = fixture.books[large ? 525 : 75];
      if (!completed) book.readProgress = { completed: true, page: 10 };
      const writeDeferred = createDeferred();

      const h = await bootSpaHarness({
        pathname: '/series/work',
        onApi: withApiDefaults((req) => {
          if (req.pathname.endsWith('/read-progress')) {
            assert.equal(req.method, completed ? 'PATCH' : 'DELETE');
            return writeDeferred.promise.then(() => {
              book.readProgress = completed ? { completed: true, page: 10 } : null;
              return mockResponse(204, null);
            });
          }
          if (req.pathname === '/admin/api/series/work/detail') {
            const offset = Number(req.searchParams.get('booksOffset'));
            const limit = Number(req.searchParams.get('booksLimit'));
            const slice = fixture.books.slice(offset, offset + limit);
            return { ...fixture, books: slice, bookExtras: {}, booksTotal: total, hasMoreBooks: offset + limit < total };
          }
          if (req.pathname === '/admin/api/series/another/detail') {
            return makeSeriesFixture('another', 1);
          }
          return undefined;
        }),
      });
      t.after(() => h.dispose());

      for (let count = 60; count < loaded; count += 60) {
        await h.click('#btn-books-load-more');
      }
      await h.click('#btn-books-batch-toggle');

      const checkboxSel = `#series-books-body input[data-book-select="${book.id}"]`;
      await h.change(checkboxSel, true);
      h.MA.state.seriesBooks.selectedBookIds.add('removed-volume');

      const btnSel = (read) => `#series-books-body button[data-book-${read ? 'read' : 'unread'}="${book.id}"]`;
      await h.click(btnSel(completed), { settleAfter: false });
      await h.flushMicrotasks();

      if (navigateAway) {
        await h.navigateTo('/series/another');
      }

      writeDeferred.resolve();
      await h.settle();

      const detailCalls = h.requests.filter((r) => r.pathname === '/admin/api/series/work/detail' && r.searchParams.get('includeMaint') === '0');
      if (navigateAway) {
        assert.equal(detailCalls.length, 1, 'stale resync must not re-fetch old series after navigation');
        h.assertNodePresent('#series-books-body [data-book-row="another-b1"]');
      } else {
        assert.equal(detailCalls.length, 2);
        assert.equal(detailCalls[1].searchParams.get('booksLimit'), String(Math.min(loaded, 500)));
        if (large) {
          const lastPage = h.requests.filter((r) => r.searchParams.get('booksOnly') === '1').at(-1);
          assert.ok(lastPage, 'expected trailing booksOnly=1 page for >500 loaded volumes');
          assert.equal(lastPage.searchParams.get('booksLimit'), '40');
          assert.equal(lastPage.searchParams.get('booksOffset'), '500');
        }
        assert.equal(h.document.querySelectorAll('#series-books-body [data-book-row]').length, loaded);
        h.assertNodePresent(btnSel(!completed));
        assert.equal(h.assertNodePresent(checkboxSel).checked, true);
        assert.deepEqual(Array.from(h.MA.state.seriesBooks.selectedBookIds), [book.id]);
      }
    });
  }
}

// ---------------------------------------------------------------------------
// 7. Batch read preserves Continue Reading on newest active volume & tie-breaks in order
// ---------------------------------------------------------------------------
test('batch marking an earlier volume read keeps Continue Reading on the newest active volume and breaks timestamp ties in volume order', async (t) => {
  const detail = makeSeriesFixture('work', 5);
  detail.books[1].readProgress = { page: 3, completed: false, lastModified: '2026-01-01T00:00:00.001Z' };
  detail.books[3].readProgress = { page: 4, completed: false, lastModified: '2026-01-01T00:00:00.002Z' };
  detail.books[4].readProgress = { page: 9, completed: false, lastModified: '2026-01-01T00:00:00.003Z' };
  detail.startTarget = { bookId: 'work-b5', bookName: 'Volume 5', page: 9, inProgress: true };

  const tieDetail = makeSeriesFixture('tie', 5);
  tieDetail.books[1].readProgress = { page: 3, completed: false, lastModified: '2026-01-01T00:00:00.003Z' };
  tieDetail.books[4].readProgress = { page: 9, completed: false, lastModified: '2026-01-01T00:00:00.003Z' };

  const h = await bootSpaHarness({
    pathname: '/series/work',
    onApi: withApiDefaults((req) => {
      if (req.pathname === '/admin/api/series/work/detail') return detail;
      if (req.pathname === '/admin/api/series/tie/detail') return tieDetail;
      if (req.pathname.endsWith('/read-progress')) return mockResponse(204, null);
      return undefined;
    }),
  });
  t.after(() => h.dispose());

  await h.click('#btn-books-batch-toggle');
  await h.change('#series-books-body input[data-book-select="work-b1"]', true);
  await h.click('#btn-books-batch-read');
  assert.match(h.assertNodePresent('#series-actions').innerHTML, /work-b5\?page=9/);

  // Timestamp tie falls back to earlier volume in order (work-b2 / tie-b2)
  await h.navigateTo('/series/tie');
  assert.match(h.assertNodePresent('#series-actions').innerHTML, /tie-b2\?page=3/);
});

// ---------------------------------------------------------------------------
// 8. Batch update preserves unaffected Continue Reading target on unloaded page
// ---------------------------------------------------------------------------
test('a batch update preserves an unaffected Continue Reading target on an unloaded page', async (t) => {
  const detail = makeSeriesFixture('work', 60, {
    booksTotal: 130,
    hasMoreBooks: true,
    startTarget: { bookId: 'work-b82', bookName: 'Volume 82', page: 9, inProgress: true },
  });

  const h = await bootSpaHarness({
    pathname: '/series/work',
    clearBootLogs: true,
    onApi: withApiDefaults((req) => {
      if (req.pathname === '/admin/api/series/work/detail') return detail;
      if (req.pathname.endsWith('/read-progress')) return mockResponse(204, null);
      return undefined;
    }),
  });
  t.after(() => h.dispose());

  await h.click('#btn-books-batch-toggle');
  await h.change('#series-books-body input[data-book-select="work-b1"]', true);
  await h.click('#btn-books-batch-read');

  assert.match(h.assertNodePresent('#series-actions').innerHTML, /work-b82\?page=9/);
  assert.equal(h.requests.some((r) => r.pathname === '/admin/api/series/work/detail'), false);
});

// ---------------------------------------------------------------------------
// 9. Series maintenance repaint preserves loaded batches, selections, and in-flight batch
// ---------------------------------------------------------------------------
test('series maintenance repaint preserves loaded batches, selections and an in-flight batch', async (t) => {
  const queued = { id: 'maintenance', operation: 'series_index', status: 'queued', totalItems: 130, processedItems: 0 };
  const finished = { id: queued.id, operation: 'series_index', status: 'success', totalItems: 130, processedItems: 130, generatedCount: 130 };
  let maintJobsResp = [queued];
  const batchWrite = createDeferred();
  let activeUserId = 'u-admin';

  const h = await bootSpaHarness({
    pathname: '/series/work',
    onApi: withApiDefaults((req) => {
      if (req.pathname === '/admin/api/auth/status') {
        return { claimed: true, authenticated: true, isAdmin: true, role: 'admin', username: activeUserId, userId: activeUserId };
      }
      if (req.pathname === '/admin/api/maintenance-jobs') return maintJobsResp;
      if (req.pathname.endsWith('/read-progress')) return batchWrite.promise.then(() => mockResponse(204, null));
      if (req.pathname === '/admin/api/series/work/detail') return makeSeriesFixture('work', 130);
      if (req.pathname === '/admin/api/series/another/detail') return makeSeriesFixture('another', 130);
      return undefined;
    }),
  });
  t.after(() => h.dispose());

  await h.click('#btn-books-load-more');
  await h.click('#btn-books-batch-toggle');
  const firstBody = h.assertNodePresent('#series-books-body');
  const selectBox = firstBody.querySelectorAll('input[data-book-select]')[75];
  assert.ok(selectBox, 'expected 76th book checkbox');
  await h.change(selectBox, true);

  // Start batch read and hold in-flight
  await h.click('#btn-books-batch-read', { settleAfter: false });
  await h.flushMicrotasks();
  assert.equal(h.MA.state.seriesBooks.batchBusy, true);

  // Maintenance job completes -> poll fires at 2000ms and repaints series detail
  maintJobsResp = [finished];
  await h.advanceTime(2000);

  assert.equal(h.MA.state.pollFn, null, 'polling must stop once maintenance finishes');
  const refreshedBody = h.assertNodePresent('#series-books-body');
  assert.notEqual(refreshedBody, firstBody, 'series detail repaint must replace #series-books-body');
  assert.equal(refreshedBody.querySelectorAll('input[data-book-select]').length, 120);
  assert.equal(refreshedBody.querySelectorAll('input[data-book-select]')[75].checked, true);
  assert.equal(h.assertNodePresent('#btn-books-batch-toggle').textContent, '退出批量选择');
  assert.equal(h.assertNodePresent('#btn-books-batch-read').disabled, true);
  assert.equal(h.MA.state.seriesBooks.batchBusy, true);

  // Clicking disabled batch-read while in-flight sends no duplicate request
  await h.click('#btn-books-batch-read', { settleAfter: false });
  await h.flushMicrotasks();
  assert.equal(h.requests.filter((r) => r.pathname.endsWith('/read-progress')).length, 1);

  // Resolve in-flight batch write -> updates refreshed DOM cleanly
  batchWrite.resolve();
  await h.settle();
  assert.equal(h.MA.state.seriesBooks.batchBusy, false);
  h.assertNodePresent('#series-books-body button[data-book-unread="work-b76"]');
  assert.equal(h.document.querySelectorAll('#series-books-body input[data-book-select]')[75].checked, false);
  assert.equal(h.document.querySelectorAll('#series-books-body input[data-book-select]').length, 120);

  // Switching user resets batch mode and loaded batch count to 60
  activeUserId = 'another-user';
  await h.MA.core.route({ reuseAuth: false });
  await h.settle();
  assert.equal(h.assertNodePresent('#btn-books-batch-toggle').textContent, '批量选择');
  assert.match(h.assertNodePresent('#series-books-more-bar').innerHTML, /<strong>60<\/strong> \/ 130/);

  // Navigating to another series clears selection and resets batch mode
  await h.click('#btn-books-load-more');
  await h.click('#btn-books-batch-toggle');
  await h.click('#btn-books-select-all');
  await h.navigateTo('/series/another');
  assert.equal(h.assertNodePresent('#btn-books-batch-toggle').textContent, '批量选择');
  assert.match(h.assertNodePresent('#series-books-more-bar').innerHTML, /<strong>60<\/strong> \/ 130/);
  assert.equal(h.MA.state.seriesBooks.selectedBookIds.size, 0);
});

// ---------------------------------------------------------------------------
// 10. Series & Admin maintenance rows render DTO progress, escaped errors & all statuses
// ---------------------------------------------------------------------------
test('series and admin maintenance rows render DTO progress, error lists, and all statuses', async (t) => {
  const jobs = [
    { id: 'waiting', operation: 'series_index', status: 'queued', totalItems: 12, processedItems: 0 },
    { id: 'active', operation: 'series_index', status: 'running', totalItems: 12, processedItems: 7, generatedCount: 5, skippedCount: 1, failedCount: 1, errors: ['第 2 卷：读取失败 <fixture>'] },
    { id: 'done', operation: 'series_index', status: 'success', totalItems: 12, processedItems: 12, succeededItems: 10, skippedItems: 2, failedItems: 0 },
    { id: 'partial', operation: 'series_index', status: 'partial', totalItems: 12, processedItems: 12, generatedCount: 10, skippedCount: 1, failedCount: 1 },
    { id: 'failed', operation: 'series_index', status: 'failed', totalItems: 2, processedItems: 2, failedCount: 2, errors: ['索引损坏', '图片不可用'] },
    { id: 'canceled', operation: 'series_index', status: 'canceled', totalItems: 12, processedItems: 3 },
  ];

  const h = await bootSpaHarness({
    pathname: '/series/work',
    onApi: withApiDefaults((req) => {
      if (req.pathname === '/admin/api/series/work/detail') return makeSeriesFixture('work', 12);
      if (req.pathname === '/admin/api/maintenance-jobs') return jobs;
      return undefined;
    }),
  });
  t.after(() => h.dispose());

  const seriesJobsHtml = h.assertNodePresent('#series-maint-jobs').innerHTML;

  await h.navigateTo('/admin?tab=jobs');
  const adminJobsHtml = h.assertNodePresent('#job-sec-maint').innerHTML;

  for (const html of [seriesJobsHtml, adminJobsHtml]) {
    assert.doesNotMatch(html, /0\/0/);
    assert.match(html, /7\/12 · 成功 5 · 跳过 1 · 失败 1/);
    assert.match(html, /12\/12 · 成功 10 · 跳过 2 · 失败 0/);
    assert.match(html, /<li>第 2 卷：读取失败 &lt;fixture&gt;<\/li>/);
    assert.match(html, /<li>索引损坏<\/li><li>图片不可用<\/li>/);
    for (const label of ['排队中', '运行中', '已完成', '部分成功', '失败', '已取消']) {
      assert.ok(html.includes(`>${label}</span>`), `missing status badge ${label}`);
    }
    assert.deepEqual([...html.matchAll(/data-cancel-maint="([^"]+)"/g)].map((m) => m[1]), ['waiting', 'active']);
  }
});

// ---------------------------------------------------------------------------
// 11. Admin jobs storage source badges & union refresh badge
// ---------------------------------------------------------------------------
test('admin jobs renders storage source badges across pipeline, scan, and cover tables plus union refresh badge', async (t) => {
  const h = await bootSpaHarness({
    pathname: '/admin?tab=jobs',
    onApi: withApiDefaults((req) => {
      if (req.pathname === '/admin/api/pipelines') {
        return [
          { id: 'p1', libraryId: 'lib-wd', libraryName: 'Alpha', providerType: 'webdav', webdavAccountName: 'RemoteDrive', triggerType: 'manual', stage: 'scan', status: 'running' },
        ];
      }
      if (req.pathname === '/admin/api/scans') {
        return [
          { id: 's1', libraryId: 'lib-115', libraryName: 'Alpha', providerType: '115', triggerType: 'manual', status: 'success', directoriesSeen: 3, seriesSeen: 5, booksSeen: 20 },
          { id: 's2', libraryId: 'lib-union', libraryName: 'Alpha Union', providerType: 'union', triggerType: 'union_refresh', status: 'running', seriesSeen: 12, booksSeen: 88 },
        ];
      }
      if (req.pathname === '/admin/api/cover-jobs') {
        return [
          { id: 'c1', libraryId: 'lib-local', libraryName: 'Alpha', providerType: 'local', status: 'success', processedSeries: 4, totalSeries: 4, generatedCount: 4, skippedCount: 0, failedCount: 0 },
        ];
      }
      return undefined;
    }),
  });
  t.after(() => h.dispose());

  const html = h.assertNodePresent('#admin-tab-body').innerHTML;
  assert.match(html, /<strong>Alpha<\/strong>\s*<span class="badge">WebDAV · RemoteDrive<\/span>/);
  assert.match(html, /<strong>Alpha<\/strong>\s*<span class="badge">115 网盘<\/span>/);
  assert.match(html, /<strong>Alpha Union<\/strong>\s*<span class="badge">联合库<\/span>\s*<span class="badge badge-accent">合并刷新<\/span>/);
  assert.match(html, /合并系列 12 · 单册 88/);
  assert.match(html, /目录 3 · 系列 5 · 单册 20/);
  assert.match(html, /<strong>Alpha<\/strong>\s*<span class="badge">本地 \/ SMB<\/span>/);
});

// ---------------------------------------------------------------------------
// 12. One-shot toggle, read-only file-backed one-shot detail & batch maintenance modals
// ---------------------------------------------------------------------------
test('series detail exposes One-shot toggle when canToggleOneShot=true, read-only badge when fileBackedOneShot=true, and batch maintenance modals', async (t) => {
  let sOneOverride = false;

  const h = await bootSpaHarness({
    pathname: '/series/s-one',
    onApi: withApiDefaults((req) => {
      if (req.pathname === '/admin/api/series/s-one/oneshot' && req.method === 'PATCH') {
        sOneOverride = Boolean(req.body?.oneShotOverride);
        return { oneShotOverride: sOneOverride };
      }
      if (req.pathname === '/admin/api/series/s-one/detail') {
        return {
          series: { id: 's-one', libraryId: 'lib-1', oneshot: sOneOverride, booksCount: 1, booksReadCount: 0, booksInProgressCount: 0, metadata: { title: '短篇集', status: 'ONGOING', genres: [], tags: [], alternateTitles: [] } },
          rawMeta: { coverSource: 'auto', authors: [] },
          originalName: '短篇集',
          relativePath: '短篇集',
          totalSize: '25 MB',
          oneShotOverride: sOneOverride,
          fileBackedOneShot: false,
          effectiveOneShot: sOneOverride,
          canToggleOneShot: true,
          library: { id: 'lib-1', name: '主库', providerType: 'local', oneshotsDirectory: '_oneshots' },
          books: [{ id: 'b-one', name: 'OneShot.cbz', size: '25 MB', number: 1, media: { pagesCount: 40 }, metadata: { title: 'OneShot' } }],
          bookExtras: {},
        };
      }
      if (req.pathname === '/admin/api/series/s-file/detail') {
        return {
          series: { id: 's-file', libraryId: 'lib-1', oneshot: true, booksCount: 1, booksReadCount: 0, booksInProgressCount: 0, metadata: { title: '文件单篇', status: 'ENDED', genres: [], tags: [], alternateTitles: [] } },
          rawMeta: { coverSource: 'auto', authors: [] },
          originalName: '文件单篇',
          relativePath: '_oneshots/文件单篇.cbz',
          totalSize: '12 MB',
          oneShotOverride: false,
          fileBackedOneShot: true,
          effectiveOneShot: true,
          canToggleOneShot: false,
          library: { id: 'lib-1', name: '主库', providerType: 'local', oneshotsDirectory: '_oneshots' },
          books: [{ id: 'b-file', name: '文件单篇.cbz', size: '12 MB', number: 1, media: { pagesCount: 30 }, metadata: { title: '文件单篇' } }],
          bookExtras: {},
        };
      }
      if (req.pathname === '/admin/api/series/s-multi/detail') {
        return {
          series: { id: 's-multi', libraryId: 'lib-1', oneshot: false, booksCount: 2, booksReadCount: 0, booksInProgressCount: 0, metadata: { title: '多卷连载', status: 'ONGOING', genres: [], tags: [], alternateTitles: [] } },
          rawMeta: { coverSource: 'auto', authors: [] },
          originalName: '多卷连载',
          relativePath: '多卷连载',
          totalSize: '24 MB',
          oneShotOverride: false,
          fileBackedOneShot: false,
          effectiveOneShot: false,
          canToggleOneShot: false,
          library: { id: 'lib-1', name: '主库', providerType: 'local' },
          books: [
            { id: 'b-m1', name: 'Vol 1.cbz', size: '12 MB', number: 1, media: { pagesCount: 30 }, metadata: { title: 'Vol 1' } },
            { id: 'b-m2', name: 'Vol 2.cbz', size: '12 MB', number: 2, media: { pagesCount: 30 }, metadata: { title: 'Vol 2' } },
          ],
          bookExtras: {},
        };
      }
      if (req.pathname === '/admin/api/maintenance-jobs' && req.method === 'POST') return { id: 'mj-1', status: 'queued' };
      return undefined;
    }),
  });
  t.after(() => h.dispose());

  // 1. Toggleable single-volume series
  const toggle = h.assertNodePresent('#series-oneshot-toggle');
  assert.equal(toggle.getAttribute('aria-pressed'), 'false');
  assert.match(toggle.textContent, /未开启/);
  await h.click('#series-oneshot-toggle');

  const patchOneshot = h.requests.find((r) => r.pathname === '/admin/api/series/s-one/oneshot' && r.method === 'PATCH');
  assert.ok(patchOneshot, 'expected PATCH /oneshot');
  assert.deepEqual(patchOneshot.body, { oneShotOverride: true });
  h.assertNodePresent('.detail-hero[data-oneshot-detail="1"]');
  h.assertNodePresent('#oneshot-book-facts');

  // 2. File-backed one-shot shows read-only badge, hides redundant 1-item volume list, and has no toggle
  await h.navigateTo('/series/s-file');
  const fileOneShotPage = h.assertNodePresent('#page-content');
  h.assertNodeAbsent('#series-oneshot-toggle');
  h.assertNodeAbsent('#series-books-section');
  assert.equal(fileOneShotPage.querySelectorAll('[data-book-row]').length, 0);
  assert.equal(
    fileOneShotPage.querySelectorAll('button').some((b) => /设为单篇|取消单篇|单篇模式/.test(b.textContent)),
    false,
    'file-backed one-shot must not render any one-shot toggle button regardless of id',
  );
  assert.match(fileOneShotPage.innerHTML, /文件型单篇/);
  h.assertNodePresent('#oneshot-book-facts');

  // 3. Batch book covers modal & Batch ComicInfo modal on multi-volume series
  await h.navigateTo('/series/s-multi');
  const batchCoverBtn = h.assertNodePresent('#btn-series-batch-covers');
  assert.equal(batchCoverBtn.textContent, '提取归档卷封面');
  await h.click('#btn-series-batch-covers');

  const modalHtml = h.assertNodePresent('#modal-root').innerHTML;
  assert.match(modalHtml, /提取归档卷封面 · 多卷连载/);
  assert.match(modalHtml, /始终保留自定义上传封面与手动锁定的 Bangumi\/外部外源封面/);
  assert.match(modalHtml, /仅补提未匹配外源封面的分卷（取消勾选将一并提取已匹配分卷的第 1 页，仍始终保留自定义上传与手动锁定的外源封面）/);
  assert.match(modalHtml, /重新提取已缓存的本地卷封面（仍始终保留自定义上传与手动锁定的外源封面）/);
  assert.match(modalHtml, /离线数据库单卷封面请前往「元数据与刮削」按顺延链匹配/);
  h.assertNodeAbsent('#bm-job-extra', 'archive cover extraction modal must not render fallback toggle');
  assert.deepEqual(
    h.document.querySelectorAll('#modal-root input[type="checkbox"]').map((cb) => cb.id),
    ['bm-job-unmatched-only', 'bm-job-force'],
    'archive cover extraction modal must render unmatched-only and force checkboxes',
  );
  assert.equal(h.assertNodePresent('#bm-job-unmatched-only').checked, true);
  assert.equal(h.assertNodePresent('#bm-job-force').checked, false);
  await h.change('#bm-job-force', true);
  await h.click('#bm-job-start');

  const coverJobCall = h.requests.filter((r) => r.pathname === '/admin/api/maintenance-jobs' && r.method === 'POST').at(-1);
  assert.deepEqual(coverJobCall.body, {
    operation: 'batch_book_covers',
    targetType: 'series',
    targetId: 's-multi',
    fallbackPage1: true,
    extractPage1: true,
    includeMatched: false,
    force: true,
  });

  // Navigate back to series to open batch ComicInfo modal
  await h.navigateTo('/series/s-multi');
  await h.click('#btn-series-batch-comicinfo');
  await h.change('#bm-job-extra', true);
  await h.click('#bm-job-start');

  const ciJobCall = h.requests.filter((r) => r.pathname === '/admin/api/maintenance-jobs' && r.method === 'POST').at(-1);
  assert.deepEqual(ciJobCall.body, {
    operation: 'batch_comicinfo',
    targetType: 'series',
    targetId: 's-multi',
    extractPage1: true,
    force: false,
  });
});

// ---------------------------------------------------------------------------
// 13. Book detail two-column view, 9 fields + 9 locks, cover modal, XHR upload & ComicInfo refresh
// ---------------------------------------------------------------------------
test('book detail renders two-column metadata, edits 9 fields + 9 locks + clearNumberSort, switches cover source, uploads cover, and refreshes ComicInfo', async (t) => {
  const sampleBookDetail = {
    book: {
      id: 'bk-1',
      name: 'Vol.01.cbz',
      size: '42 MB',
      media: { pagesCount: 196 },
      readProgress: { page: 20, completed: false },
      metadata: {
        title: '第 1 卷：出发',
        titleLock: true,
        summary: '卷简介文本',
        summaryLock: false,
        number: '1',
        numberLock: true,
        numberSort: 1.5,
        numberSortLock: true,
        releaseDate: '2024-05-01',
        releaseDateLock: false,
        isbn: '9784088800000',
        isbnLock: true,
        authors: [{ name: '作者甲', role: 'writer' }, { name: '插画乙', role: 'illustrator' }],
        authorsLock: false,
        tags: ['History, Modern', '热血'],
        tagsLock: true,
        links: [{ label: 'BGM', url: 'https://bgm.tv/subject/100' }],
        linksLock: false,
      },
    },
    rawBookMeta: {
      coverSource: 'custom',
      hasCustomCover: true,
      customCoverUrl: 'https://cdn.example.test/c1.jpg',
      bgmSubjectId: 100,
      extSourceId: 'src-1',
      extEntryId: 'e-9',
      hasExtCover: true,
      seriesGroup: '主线篇章',
      storyArc: '东海篇',
      storyArcNumber: '1',
      comicInfoStatus: 'parsed',
      matchOrigin: 'comicinfo',
      numberSortExplicit: true,
    },
    seriesId: 'ser-1',
    seriesTitle: '示例作品',
    originalSeries: '示例作品',
    libraryId: 'lib-1',
    libraryName: '本地主库',
    providerType: 'local',
    archiveType: 'CBZ',
    relativePath: '示例作品/Vol.01.cbz',
    previousBookId: '',
    nextBookId: 'bk-2',
    indexStatus: '196 页（已建索引）',
    downloadSpeed: '直读无缓存',
  };

  const h = await bootSpaHarness({
    pathname: '/book/bk-1',
    onApi: withApiDefaults((req) => {
      if (req.pathname === '/admin/api/books/bk-1/detail') return sampleBookDetail;
      if (req.pathname === '/admin/api/books/bk-1/comicinfo/refresh' && req.method === 'POST') {
        return { bookId: 'bk-1', status: 'parsed' };
      }
      if (req.pathname === '/admin/api/books/bk-1/cover-source' && req.method === 'PATCH') {
        return { ...req.body, effectiveCoverSource: 'custom' };
      }
      if (req.pathname === '/admin/api/books/bk-1/cover' && req.method === 'DELETE') {
        return {
          coverSource: 'ext',
          hasCustomCover: false,
          customCoverUrl: '',
          effectiveCoverSource: 'bangumi',
          effectiveCoverLabel: 'Bangumi 封面 · 已缓存',
        };
      }
      if (req.pathname === '/admin/api/books/bk-1/cover' && req.method === 'POST') {
        return {
          coverSource: 'custom',
          hasCustomCover: true,
          customCoverUrl: req.body.url,
          effectiveCoverSource: 'custom',
          effectiveCoverLabel: '自定义封面',
        };
      }
      if (req.pathname === '/api/v1/books/bk-1/metadata' && req.method === 'PATCH') {
        return mockResponse(204, null);
      }
      return undefined;
    }),
    onXhr: (_record, xhr) => {
      xhr.respond(200, {
        hasCustomCover: true,
        effectiveCoverSource: 'custom',
        effectiveCoverLabel: '本地上传封面',
      });
    },
  });
  t.after(() => h.dispose());

  const pageHTML = h.assertNodePresent('#page-content').innerHTML;
  assert.match(pageHTML, /class="detail-hero"/);
  assert.match(pageHTML, /class="detail-cover-col"/);
  assert.match(
    h.assertNodePresent('#book-cover-img').getAttribute('src'),
    /^\/api\/v1\/books\/bk-1\/thumbnail\?u=u-admin&v=\d+&defer=1&placeholder=1$/,
  );
  assert.match(pageHTML, /ComicInfo：已解析/);
  assert.match(pageHTML, /分组：主线篇章/);
  assert.match(pageHTML, /故事线：东海篇 #1/);
  assert.match(pageHTML, /9784088800000/);
  assert.match(pageHTML, /插画乙 \(illustrator\)/);
  assert.match(pageHTML, /https:\/\/bgm\.tv\/subject\/100/);

  const bgmBadgeLink = h.assertNodePresent('#page-content .badge-bgm');
  assert.equal(bgmBadgeLink.tagName, 'A');
  assert.equal(bgmBadgeLink.getAttribute('href'), 'https://bgm.tv/subject/100');
  assert.equal(bgmBadgeLink.getAttribute('target'), '_blank');
  assert.equal(bgmBadgeLink.getAttribute('rel'), 'noopener noreferrer');
  assert.match(bgmBadgeLink.textContent, /Bangumi #100 ↗/);
  assert.match(bgmBadgeLink.getAttribute('title'), /受登录保护/);
  assert.doesNotMatch(pageHTML, />BGM #100</);

  // When bgmSubjectId is 0 (e.g. hidden NSFW), no Bangumi badge link is rendered
  sampleBookDetail.rawBookMeta.bgmSubjectId = 0;
  await h.MA.shelf.renderBookDetail('bk-1');
  await h.settle();
  h.assertNodeAbsent('#page-content .badge-bgm');

  sampleBookDetail.rawBookMeta.bgmSubjectId = 100;
  await h.MA.shelf.renderBookDetail('bk-1');
  await h.settle();

  assert.deepEqual(
    h.document.querySelectorAll('#page-content .detail-cover-col button').map((btn) => btn.textContent),
    ['管理封面'],
  );
  assert.equal(h.assertNodePresent('#bk-add-readlist').textContent, '+ 阅读列表');

  // Open cover management modal
  await h.click('#bk-manage-cover');
  assert.match(h.assertNodePresent('#modal-root').innerHTML, /管理单卷封面/);
  const strategies = () => h.document.querySelectorAll('#modal-root button[data-book-cover-src]');
  assert.deepEqual(strategies().map((btn) => btn.getAttribute('data-book-cover-src')), ['auto', 'ext', 'bangumi', 'book']);
  assert.equal(strategies()[0].getAttribute('aria-pressed'), 'true');
  assert.equal(h.assertNodePresent('#bkc-effective').textContent, '自定义封面');
  assert.equal(h.assertNodePresent('#bkc-custom-note').hidden, false);

  let previousVersion = h.MA.state.coverVer;
  const assertRefreshedCover = (label) => {
    assert.equal(h.assertNodePresent('#bkc-effective').textContent, label);
    assert.ok(h.MA.state.coverVer > previousVersion, 'coverVer must bump on cover change');
    assert.ok(
      h.assertNodePresent('#book-cover-img').src.endsWith(`/thumbnail?u=u-admin&v=${h.MA.state.coverVer}&defer=1&placeholder=1`),
      'book cover img src must refresh to new coverVer',
    );
    previousVersion = h.MA.state.coverVer;
  };

  // Switch strategy to bangumi
  await h.click(strategies()[2]);
  const csCall = h.requests.find((r) => r.pathname === '/admin/api/books/bk-1/cover-source' && r.method === 'PATCH');
  assert.ok(csCall, 'expected PATCH cover-source');
  assert.deepEqual(csCall.body, { coverSource: 'bangumi' });
  assert.equal(strategies()[2].getAttribute('aria-pressed'), 'true');
  assertRefreshedCover('自定义封面');

  // Clear custom cover -> confirm modal -> DELETE /cover
  await h.click('#bkc-clear');
  h.assertNodePresent('#confirm-backdrop');
  await h.click('#confirm-ok-btn');
  assert.ok(h.requests.some((r) => r.pathname === '/admin/api/books/bk-1/cover' && r.method === 'DELETE'));
  assert.equal(h.assertNodePresent('#bkc-clear').hidden, true);
  assert.equal(h.assertNodePresent('#bkc-custom-note').hidden, true);
  assert.equal(strategies()[1].getAttribute('aria-pressed'), 'true');
  assertRefreshedCover('Bangumi 封面 · 已缓存');

  // Upload local cover via XHR FormData
  const fakeImgFile = new MockFile(['jpegdata'], 'cover.jpg', { type: 'image/jpeg', size: 2048 });
  h.assertNodePresent('#bkc-file').files = [fakeImgFile];
  await h.click('#bkc-submit');
  assert.equal(h.xhrRequests.length, 1);
  assert.equal(h.xhrRequests[0].url, '/admin/api/books/bk-1/cover');
  assert.equal(h.xhrRequests[0].withCredentials, true);
  assert.equal(h.xhrRequests[0].headers['X-FK115-User-Id'], 'u-admin');
  assert.equal(h.xhrRequests[0].body.get('file'), fakeImgFile);
  assertRefreshedCover('本地上传封面');

  // Save cover by URL
  await h.click('#modal-root button[data-bkc-tab="url"]');
  const coverURL = 'https://covers.example.invalid/another.jpg';
  await h.input('#bkc-url', coverURL);
  await h.click('#bkc-submit');
  const coverURLCall = h.requests.find((r) => r.pathname === '/admin/api/books/bk-1/cover' && r.method === 'POST');
  assert.ok(coverURLCall, 'expected POST cover URL');
  assert.equal(coverURLCall.body.url, coverURL);
  assert.equal(h.assertNodePresent('#bkc-clear').hidden, false);
  assertRefreshedCover('自定义封面');
  await h.click('#modal-close-btn');

  // Saving unchanged metadata sends ZERO PATCH
  sampleBookDetail.rawBookMeta.numberSortExplicit = false;
  await h.click('#bk-edit-meta');
  assert.equal(h.assertNodePresent('#bm-edit-tags').value, 'History, Modern\n热血');
  await h.click('#bm-edit-save');
  const metadataPatches = () => h.requests.filter((r) => r.pathname === '/api/v1/books/bk-1/metadata' && r.method === 'PATCH');
  assert.equal(metadataPatches().length, 0);

  // Changing only summary sends minimal diff
  await h.click('#bk-edit-meta');
  await h.input('#bm-edit-summary', '只改简介');
  await h.click('#bm-edit-save');
  assert.deepEqual(metadataPatches()[0].body, { summary: '只改简介' });

  // Edit all 9 metadata fields + 9 locks
  await h.click('#bk-edit-meta');
  await h.input('#bm-edit-title', '新卷标题', { settleAfter: false });
  await h.change('#bm-edit-title-lock', true, { settleAfter: false });
  await h.input('#bm-edit-number', '01', { settleAfter: false });
  await h.change('#bm-edit-number-lock', false, { settleAfter: false });
  await h.input('#bm-edit-numberSort', '2.5', { settleAfter: false });
  await h.change('#bm-edit-numberSort-lock', true, { settleAfter: false });
  await h.input('#bm-edit-releaseDate', '2025-01-10', { settleAfter: false });
  await h.change('#bm-edit-releaseDate-lock', true, { settleAfter: false });
  await h.input('#bm-edit-isbn', '9780000000001', { settleAfter: false });
  await h.change('#bm-edit-isbn-lock', false, { settleAfter: false });
  await h.input('#bm-edit-authors', '作者新 | writer\n助手 | inker', { settleAfter: false });
  await h.change('#bm-edit-authors-lock', true, { settleAfter: false });
  const tagsEl = h.assertNodePresent('#bm-edit-tags');
  await h.input(tagsEl, `${tagsEl.value}\n标签A`, { settleAfter: false });
  await h.change('#bm-edit-tags-lock', true, { settleAfter: false });
  await h.input('#bm-edit-links', '官网 | https://example.org/book', { settleAfter: false });
  await h.change('#bm-edit-links-lock', true, { settleAfter: false });
  await h.input('#bm-edit-summary', '更新后的简介', { settleAfter: false });
  await h.change('#bm-edit-summary-lock', true, { settleAfter: false });

  await h.click('#bm-edit-save');
  const patchMetaCall = metadataPatches().at(-1);
  assert.ok(patchMetaCall, 'expected full metadata PATCH');
  assert.deepEqual(patchMetaCall.body, {
    title: '新卷标题',
    number: '01',
    numberLock: false,
    numberSort: 2.5,
    releaseDate: '2025-01-10',
    releaseDateLock: true,
    isbn: '9780000000001',
    isbnLock: false,
    authors: [{ name: '作者新', role: 'writer' }, { name: '助手', role: 'inker' }],
    authorsLock: true,
    tags: ['History, Modern', '热血', '标签A'],
    links: [{ label: '官网', url: 'https://example.org/book' }],
    linksLock: true,
    summary: '更新后的简介',
    summaryLock: true,
  });

  // Test clearNumberSort: true & unlock-all
  await h.click('#bk-edit-meta');
  await h.click('#bm-edit-unlock-all');
  await h.change('#bm-edit-clear-numberSort', true);
  assert.equal(h.assertNodePresent('#bm-edit-numberSort').disabled, true);
  await h.click('#bm-edit-save');
  const patchClearCall = metadataPatches().at(-1);
  assert.equal(patchClearCall.body.clearNumberSort, true);
  assert.equal(Object.prototype.hasOwnProperty.call(patchClearCall.body, 'numberSort'), false);
  assert.equal(patchClearCall.body.titleLock, false);

  // Refresh ComicInfo
  await h.click('#bk-refresh-comicinfo');
  const ciCall = h.requests.find((r) => r.pathname === '/admin/api/books/bk-1/comicinfo/refresh' && r.method === 'POST');
  assert.ok(ciCall, 'expected POST comicinfo/refresh');
  assert.deepEqual(ciCall.body, { force: true });
});

// ---------------------------------------------------------------------------
// 14. Book maintenance poll drops stale responses after route/book/user changes
// ---------------------------------------------------------------------------
for (const [stage, change] of [
  ['jobs', 'route'],
  ['jobs', 'book'],
  ['jobs', 'user'],
  ['detail', 'route'],
  ['detail', 'book'],
  ['detail', 'user'],
]) {
  test(`book maintenance drops stale ${stage} response after ${change} changes`, async (t) => {
    let pollPhase = false;
    const deferred = createDeferred();
    const pollRequests = [];

    const h = await bootSpaHarness({
      pathname: '/books/volume',
      onApi: withApiDefaults((req) => {
        if (req.pathname === '/admin/api/books/volume/detail') {
          if (pollPhase && stage === 'detail') {
            pollRequests.push(req);
            return deferred.promise;
          }
          return makeBookDetailFixture('volume', 'ser-1');
        }
        if (req.pathname === '/admin/api/maintenance-jobs') {
          if (!pollPhase) {
            return [{ id: 'mj-1', operation: 'book_index', status: 'queued', totalItems: 10, processedItems: 0 }];
          }
          pollRequests.push(req);
          return stage === 'jobs' ? deferred.promise : [{ id: 'mj-1', operation: 'book_index', status: 'success', totalItems: 10, processedItems: 10 }];
        }
        return undefined;
      }),
    });
    t.after(() => h.dispose());

    // Advance 1800ms to fire real pollBookMaint('volume') and hold the target stage
    pollPhase = true;
    await h.advanceTime(1800);
    assert.ok(pollRequests.length >= 1, 'pollBookMaint must issue in-flight poll request');
    if (stage === 'detail') {
      assert.equal(pollRequests.at(-1).pathname, '/admin/api/books/volume/detail');
    }

    const coverVerBefore = h.MA.state.coverVer;
    if (change === 'route') h.MA.state.routeSeq += 1;
    if (change === 'book') h.window.history.pushState(null, '', '/book/another');
    if (change === 'user') h.MA.state.auth.userId = 'another-user';

    // Replace page shell and schedule a newer poll on the new routeSeq
    h.MA.core.renderShell('libraries', '<div id="book-maint-jobs">new page</div>');
    let newPollRan = 0;
    const newPollFn = () => { newPollRan += 1; };
    h.MA.core.schedulePoll(newPollFn, 200, h.MA.state.routeSeq);

    // Resolve stale response
    deferred.resolve(stage === 'jobs'
      ? [{ id: 'mj-1', operation: 'book_index', status: 'running', totalItems: 10, processedItems: 5 }]
      : makeBookDetailFixture('volume', 'ser-1'));
    await h.flushMicrotasks();

    assert.equal(h.assertNodePresent('#book-maint-jobs').innerHTML, 'new page');
    assert.equal(h.MA.state.coverVer, coverVerBefore, 'stale maintenance response must not bump coverVer');
    assert.equal(h.MA.state.pollFn, newPollFn, 'stale maintenance response must not cancel or replace newer poll');
    assert.ok(pollRequests.every((r) => r.getHeader('X-FK115-User-Id') === 'u-admin'));

    await h.advanceTime(200);
    assert.equal(newPollRan, 1, 'newer poll must still execute cleanly');
  });
}

// ---------------------------------------------------------------------------
// 15. Admin Libraries oneshotsDirectory quick-fill, create/edit payload & library batch jobs
// ---------------------------------------------------------------------------
test('admin libraries supports oneshotsDirectory quick-fill, create/edit payload, and library-level batch jobs', async (t) => {
  const libs = [
    {
      id: 'lib-1',
      name: '本地主库',
      providerType: 'local',
      rootPath: '/comics',
      enabled: true,
      oneShot: false,
      oneshotsDirectory: '_oneshots',
      seriesCount: 10,
      bookCount: 40,
      comicBytes: 1024,
    },
  ];

  const h = await bootSpaHarness({
    pathname: '/admin?tab=libraries',
    onApi: withApiDefaults((req) => {
      if (req.pathname === '/admin/api/libraries' && req.method === 'GET') return libs;
      if (req.pathname === '/admin/api/libraries' && req.method === 'POST') return { id: 'lib-new', ...req.body };
      if (req.pathname === '/admin/api/libraries/lib-1' && req.method === 'PUT') return { id: 'lib-1', ...req.body };
      if (req.pathname === '/admin/api/maintenance-jobs' && req.method === 'POST') return { id: 'mj-lib', status: 'queued' };
      return undefined;
    }),
  });
  t.after(() => h.dispose());

  const body = h.assertNodePresent('#admin-tab-body');
  assert.match(body.innerHTML, /单篇目录：_oneshots/);
  h.assertNodePresent('#admin-tab-body button[data-lib-batch-covers="lib-1"]');
  h.assertNodePresent('#admin-tab-body button[data-lib-batch-comicinfo="lib-1"]');

  // Create library form lives inside modal only
  h.assertNodeAbsent('#nl-create-btn', 'create library form should live inside modal');
  assert.equal(body.querySelectorAll('form').length, 0, 'library list must not render an inline create form');
  assert.equal(
    body.querySelectorAll('button').some((b) => b.textContent.trim() === '创建书库'),
    false,
    'create submit button must remain inside modal before opening',
  );

  // Open create-library modal, quick-fill _oneshots & create library
  await h.click('#lib-create-open-btn');
  await h.click('#nl-oneshots-fill');
  assert.equal(h.assertNodePresent('#nl-oneshots-dir').value, '_oneshots');
  await h.change('#nl-provider', 'local');
  await h.input('#nl-name', '新建测试库');
  await h.input('#nl-local-path', '/new-comics');
  await h.click('#nl-create-btn');
  assert.equal(h.assertNodePresent('#modal-root').innerHTML, '', 'modal should auto-close after creating library');

  const postLib = h.requests.find((r) => r.pathname === '/admin/api/libraries' && r.method === 'POST');
  assert.ok(postLib, 'expected POST /admin/api/libraries');
  assert.equal(postLib.body.oneshotsDirectory, '_oneshots');

  // Edit library modal preserves & updates oneshotsDirectory + oneShot hint
  await h.click('#admin-tab-body button[data-lib-edit]');
  assert.equal(h.assertNodePresent('#el-oneshots-dir').value, '_oneshots');
  await h.change('#el-oneshot', true);
  assert.match(h.assertNodePresent('#el-oneshots-dir-hint').textContent, /全库所有压缩包已作为单篇处理/);
  await h.input('#el-oneshots-dir', 'shorts');
  await h.click('#el-save');

  const putLib = h.requests.find((r) => r.pathname === '/admin/api/libraries/lib-1' && r.method === 'PUT');
  assert.ok(putLib, 'expected PUT /admin/api/libraries/lib-1');
  assert.deepEqual(putLib.body, {
    name: '本地主库',
    enabled: true,
    watchEnabled: false,
    oneShot: true,
    oneshotsDirectory: 'shorts',
  });

  // Library-level batch cover job
  const libBatchCoverBtn = h.assertNodePresent('#admin-tab-body button[data-lib-batch-covers="lib-1"]');
  assert.equal(libBatchCoverBtn.textContent, '提取归档卷封面');
  const retryUnmatchedBtn = h.document.querySelectorAll('#admin-tab-body button[data-lib-scrape="lib-1"]')
    .find((btn) => btn.getAttribute('data-scrape-mode') === 'retry_unmatched');
  assert.ok(retryUnmatchedBtn, 'expected retry_unmatched scrape button');
  assert.equal(retryUnmatchedBtn.textContent, '重试未命中');
  assert.equal(h.assertNodePresent('#admin-tab-body button[data-lib-cover="lib-1"]').textContent, '提取首卷作为系列封面…');

  await h.click(libBatchCoverBtn);
  assert.match(h.assertNodePresent('#modal-root').innerHTML, /离线数据库单卷封面请前往「元数据与刮削」按顺延链匹配/);
  await h.click('#bm-job-start');
  const libBatchCall = h.requests.find((r) => r.pathname === '/admin/api/maintenance-jobs' && r.method === 'POST');
  assert.ok(libBatchCall, 'expected POST /admin/api/maintenance-jobs');
  assert.deepEqual(libBatchCall.body, {
    operation: 'batch_book_covers',
    targetType: 'library',
    targetId: 'lib-1',
    fallbackPage1: true,
    extractPage1: true,
    includeMatched: false,
    force: false,
  });
});

// ---------------------------------------------------------------------------
// 16. DISPLAY_PREFS home section sizes support 0 across storage, sync & /account UI
// ---------------------------------------------------------------------------
test('DISPLAY_PREFS home section sizes support 0 across localStorage, client-settings, and /account UI', async (t) => {
  let failNextPatch = false;

  const h = await bootSpaHarness({
    pathname: '/account',
    auth: {
      claimed: true,
      authenticated: true,
      userId: 'u-1',
      username: 'alice',
      role: 'user',
      isAdmin: false,
      allowNsfw: false,
      showNsfw: false,
    },
    localStorage: {
      'fk115_display.u-1.homeContinueSize': '0',
      'fk115_display.u-1.homeUpdatedSize': '0',
      'fk115_display.u-1.homeAddedSize': '0',
    },
    onApi: withApiDefaults((req) => {
      if (req.pathname === '/api/v1/client-settings/user/list') {
        return {
          'webui.home.continueSize': { value: '0', allowUnauthenticated: false },
          'webui.home.updatedSize': { value: '18', allowUnauthenticated: false },
          'webui.home.addedSize': { value: '0', allowUnauthenticated: false },
        };
      }
      if (req.pathname === '/api/v1/client-settings/user' && req.method === 'PATCH') {
        if (failNextPatch) {
          failNextPatch = false;
          return mockResponse(500, { message: '保存失败' });
        }
        return mockResponse(204, null);
      }
      if (req.pathname === '/admin/api/me') return makeAccountMePayload();
      return undefined;
    }),
  });
  t.after(() => h.dispose());

  // 1. Spec & boundary clamping via saveDisplayPref
  assert.equal(Boolean(h.MA.core.DISPLAY_PREFS.shelfPageSize.allowZero), false);
  assert.equal(await h.MA.core.saveDisplayPref('shelfPageSize', 0), 12);

  for (const [name, defVal] of [['homeContinueSize', 8], ['homeUpdatedSize', 18], ['homeAddedSize', 12]]) {
    assert.equal(h.MA.core.DISPLAY_PREFS[name].allowZero, true);
    assert.equal(await h.MA.core.saveDisplayPref(name, 2), 4);
    assert.equal(await h.MA.core.saveDisplayPref(name, -1), 4);
    assert.equal(await h.MA.core.saveDisplayPref(name, ''), defVal);
    assert.equal(await h.MA.core.saveDisplayPref(name, '0'), 0);
  }

  // Re-sync from server list to confirm 0 is preserved and synced to localStorage
  h.MA.core.resetDisplayPrefs();
  await h.MA.core.ensureDisplayPrefs();
  assert.equal(h.MA.core.displayPref('homeContinueSize'), 0);
  assert.equal(h.MA.core.displayPref('homeUpdatedSize'), 18);
  assert.equal(h.MA.core.displayPref('homeAddedSize'), 0);
  assert.equal(h.localStorage.getItem('fk115_display.u-1.homeContinueSize'), '0');
  assert.equal(h.localStorage.getItem('fk115_display.u-1.homeUpdatedSize'), '18');
  assert.equal(h.localStorage.getItem('fk115_display.u-1.homeAddedSize'), '0');

  await h.MA.shelf.renderAccountPage();
  await h.settle();
  const pageHTML = h.assertNodePresent('#page-content').innerHTML;
  assert.doesNotMatch(pageHTML, /关闭\s*[（(]0[）)]|0\s*项\s*[（(]关闭[）)]|>\s*0\s*项\s*</);

  const shelfSel = h.assertNodePresent('#disp-pref-shelfPageSize');
  assert.doesNotMatch(shelfSel.innerHTML, /value="0"|关闭/);

  const contSel = h.assertNodePresent('#disp-pref-homeContinueSize');
  const updSel = h.assertNodePresent('#disp-pref-homeUpdatedSize');
  const addSel = h.assertNodePresent('#disp-pref-homeAddedSize');
  assert.equal(contSel.value, '0');
  assert.equal(updSel.value, '18');
  assert.equal(addSel.value, '0');
  assert.match(contSel.innerHTML, /<option value="0" selected>关闭<\/option>/);
  assert.match(updSel.innerHTML, /<option value="0">关闭<\/option>/);
  assert.match(addSel.innerHTML, /<option value="0" selected>关闭<\/option>/);

  // Saving 0 on homeUpdatedSize sends "0", persists to localStorage, and toasts "已保存显示偏好：关闭"
  await h.change('#disp-pref-homeUpdatedSize', '0');
  const patch0 = h.requests.filter((r) => r.pathname === '/api/v1/client-settings/user' && r.method === 'PATCH').at(-1);
  assert.deepEqual(patch0.body, { 'webui.home.updatedSize': { value: '0' } });
  assert.equal(h.MA.core.displayPref('homeUpdatedSize'), 0);
  assert.equal(h.localStorage.getItem('fk115_display.u-1.homeUpdatedSize'), '0');
  assert.equal(h.toastHistory.at(-1).text, '已保存显示偏好：关闭');

  // Error rollback when changing away from 0 restores value "0"
  failNextPatch = true;
  await h.change('#disp-pref-homeContinueSize', '12');
  assert.equal(contSel.value, '0');
  assert.equal(h.MA.core.displayPref('homeContinueSize'), 0);

  // Changing back to non-zero emits "已保存显示偏好：12 项"
  await h.change('#disp-pref-homeContinueSize', '12');
  assert.equal(h.MA.core.displayPref('homeContinueSize'), 12);
  assert.equal(h.toastHistory.at(-1).text, '已保存显示偏好：12 项');
});

// ---------------------------------------------------------------------------
// 17. Real renderHome integrates with DISPLAY_PREFS 0 values end-to-end
// ---------------------------------------------------------------------------
test('real renderHome integrates with DISPLAY_PREFS 0 values end-to-end', async (t) => {
  const h = await bootSpaHarness({
    pathname: '/',
    auth: {
      claimed: true,
      authenticated: true,
      userId: 'u-1',
      username: 'alice',
      role: 'user',
      isAdmin: false,
      allowNsfw: false,
      showNsfw: false,
    },
    localStorage: {
      'fk115_display.u-1.homeContinueSize': '0',
      'fk115_display.u-1.homeUpdatedSize': '0',
      'fk115_display.u-1.homeAddedSize': '0',
    },
    onApi: withApiDefaults((req) => {
      if (req.pathname === '/api/v1/client-settings/user/list') {
        return {
          'webui.home.continueSize': { value: '0' },
          'webui.home.updatedSize': { value: '0' },
          'webui.home.addedSize': { value: '0' },
        };
      }
      if (req.pathname === '/api/v1/libraries') {
        return [{ id: 'lib-1', name: '本地主库', providerType: 'local' }];
      }
      return undefined;
    }),
  });
  t.after(() => h.dispose());

  assert.equal(h.MA.core.displayPref('homeContinueSize'), 0);
  assert.equal(h.MA.core.displayPref('homeUpdatedSize'), 0);
  assert.equal(h.MA.core.displayPref('homeAddedSize'), 0);

  h.clearLogs();
  h.MA.shelf.renderHome();
  assert.equal(h.assertNodePresent('#home-updated').innerHTML, '');
  await h.settle();

  assert.deepEqual(h.requests.map((r) => r.pathname), ['/api/v1/libraries']);
  assert.equal(h.assertNodePresent('#home-libs').innerHTML, '');
  const emptyHTML = h.assertNodePresent('#home-empty').innerHTML;
  assert.match(emptyHTML, /首页展示板块已全部关闭/);
  assert.match(emptyHTML, /浏览书库/);
  assert.match(emptyHTML, /账号设置/);
});

// ---------------------------------------------------------------------------
// 18. Admin overview and /account recommend Android app & share compatible client URLs
// ---------------------------------------------------------------------------
test('admin overview and account recommend the Android app and share addresses with compatible clients', async (t) => {
  const serverURL = 'http://example.invalid:25600';
  const addresses = [serverURL, `${serverURL}/api/opds/v1.2`, `${serverURL}/opds/v1.2/catalog`];
  const releaseURL = 'https://github.com/xJogger/MangaAlpha/releases/latest';

  for (const isAndroidApp of [false, true]) {
    const h = await bootSpaHarness({
      pathname: '/admin?tab=overview',
      userAgent: isAndroidApp ? 'Mozilla/5.0 FK115Android/1' : 'Mozilla/5.0 (Android) Chrome/145',
      onApi: withApiDefaults((req) => {
        if (req.pathname === '/admin/api/status') {
          return {
            libraries: 1,
            series: 2,
            books: 3,
            comicBytes: 1024,
            bgmMatched: 1,
            configured115: false,
            webdavAccounts: 0,
            mihonAddresses: [serverURL],
            performance: {},
          };
        }
        if (req.pathname === '/admin/api/me') {
          return makeAccountMePayload({
            user: { id: 'u-admin', username: 'admin', role: 'admin', allowNsfw: true, showNsfw: true },
            isAdmin: true,
            clients: {
              komgaUrl: serverURL,
              koreaderOpdsUrl: `${serverURL}/api/opds/v1.2`,
              komgaOpdsUrl: `${serverURL}/opds/v1.2/catalog`,
            },
          });
        }
        return undefined;
      }),
    });
    t.after(() => h.dispose());

    const verifyCard = (container, title, badge) => {
      const card = container.querySelectorAll('.card').find((el) => el.querySelector('h3')?.textContent === title);
      assert.ok(card, `expected card "${title}"`);
      const download = card.querySelector(`a[href="${releaseURL}"]`);
      assert.ok(download, 'expected Android release download link');
      assert.match(download.textContent, /MangaAlpha 官方 Android 客户端/);
      assert.equal(download.getAttribute('rel'), 'noopener noreferrer');
      assert.match(card.innerHTML, /Android 首选[\s\S]*电纸书模式（连接远程服务器）[\s\S]*阅读器模式（连接远程服务器）[\s\S]*服务器 \+ 阅读器模式（本机内嵌服务）/);
      assert.match(card.innerHTML, /Koharia（Android）[\s\S]*Mihon（Android）[\s\S]*Komga 扩展[\s\S]*KMReader（iOS \/ macOS）/);
      assert.match(card.innerHTML, /封闭式墨水屏阅读器.*opdsforcomic\.koplugin/);
      assert.deepEqual(card.querySelectorAll('.code-box').map((el) => el.textContent.trim()), addresses);
      assert.equal(card.querySelectorAll('.badge-success').map((el) => el.textContent).includes(badge), isAndroidApp);
    };

    verifyCard(h.assertNodePresent('#admin-tab-body'), '客户端接入地址', '当前正在使用');

    await h.navigateTo('/account');
    const accountBody = h.assertNodePresent('#page-content');
    verifyCard(accountBody, '阅读客户端接入地址', '当前客户端');
    h.assertNodePresent(`#page-content button[data-acc-copy="${serverURL}"]`);
  }
});

// ---------------------------------------------------------------------------
// 19. Series batch append to readlists preserves display order & retries failed create only
// ---------------------------------------------------------------------------
test('series batch append preserves display order, retries only the failed create step, and empty readlist shows batch-append hint', async (t) => {
  let failCreate = true;
  let hasLists = true;
  let createCount = 1;

  const h = await bootSpaHarness({
    pathname: '/series/title',
    onApi: withApiDefaults((req) => {
      if (req.pathname === '/admin/api/series/title/detail') return makeSeriesFixture('title', 3);
      if (req.pathname === '/api/v1/readlists' && req.method === 'GET') {
        return {
          content: hasLists
            ? [
                { id: 'list-a', name: '列表 A', bookIds: ['title-b1', 'other'] },
                { id: 'list-b', name: '列表 B', bookIds: [] },
              ]
            : [],
        };
      }
      if (req.pathname === '/api/v1/readlists/batch-append' && req.method === 'POST') {
        return {
          updated: [
            { id: 'list-a', addedCount: 1, skippedCount: 1, totalBooks: 3 },
            { id: 'list-b', addedCount: 2, skippedCount: 0, totalBooks: 2 },
          ],
        };
      }
      if (req.pathname === '/api/v1/readlists' && req.method === 'POST') {
        if (failCreate) return mockResponse(400, { message: '名称已存在' });
        return { id: 'list-new', bookIds: ['title-b1', 'title-b3'].slice(0, createCount) };
      }
      if (req.pathname === '/api/v1/readlists/empty-rl' && req.method === 'GET') {
        return { id: 'empty-rl', name: '空列表', ordered: true, bookIds: [] };
      }
      if (req.pathname === '/api/v1/readlists/empty-rl/books' && req.method === 'GET') {
        return { content: [] };
      }
      return undefined;
    }),
  });
  t.after(() => h.dispose());

  const callsTo = (p, method) => h.requests.filter((r) => r.pathname === p && (!method || r.method === method));

  await h.click('#btn-books-batch-toggle');
  assert.equal(h.assertNodePresent('#btn-books-batch-readlist').disabled, true);

  // Check volume 3 before volume 1 -> display order ['title-b1', 'title-b3'] must still be preserved
  const volumes = h.document.querySelectorAll('#series-books-body input[data-book-select]');
  await h.change(volumes[2], true);
  await h.change(volumes[0], true);

  await h.click('#btn-books-batch-readlist');
  const checkboxes = h.document.querySelectorAll('#modal-root input[data-batch-readlist]');
  assert.equal(checkboxes.length, 2);
  assert.ok(checkboxes.every((box) => !box.checked));
  assert.equal(h.assertNodePresent('#batch-rl-save').disabled, true);

  for (const box of checkboxes) await h.change(box, true);
  await h.input('#batch-rl-name', ' 新列表 ');
  await h.input('#batch-rl-summary', ' 简介 ');
  await h.click('#batch-rl-save');

  const [append] = callsTo('/api/v1/readlists/batch-append', 'POST');
  assert.ok(append, 'expected POST /api/v1/readlists/batch-append');
  assert.equal(append.getHeader('X-FK115-User-Id'), 'u-admin');
  assert.deepEqual(append.body, {
    readlistIds: ['list-a', 'list-b'],
    bookIds: ['title-b1', 'title-b3'],
  });
  assert.match(h.toastHistory.at(-1).text, /新增 3 册，去重跳过 1 册。名称已存在/);
  assert.ok(checkboxes.every((box) => !box.checked), 'already-appended readlists must uncheck before retry');

  // Retry create step only (zero duplicate batch-append)
  failCreate = false;
  await h.click('#batch-rl-save');
  assert.equal(callsTo('/api/v1/readlists/batch-append', 'POST').length, 1);
  const created = callsTo('/api/v1/readlists', 'POST').at(-1);
  assert.deepEqual(created.body, {
    name: '新列表',
    summary: '简介',
    ordered: true,
    bookIds: ['title-b1', 'title-b3'],
  });
  assert.match(h.toastHistory.at(-1).text, /新增 4 册，去重跳过 1 册/);
  assert.equal(h.assertNodePresent('#modal-root').innerHTML, '');
  assert.equal(h.assertNodePresent('#series-books-selected-count').textContent, '2');

  // Empty readlists state still lets user create first readlist
  hasLists = false;
  createCount = 2;
  await h.click('#btn-books-batch-readlist');
  assert.match(h.assertNodePresent('#modal-root').innerHTML, /还没有阅读列表/);
  await h.input('#batch-rl-name', '第一个列表');
  assert.equal(h.assertNodePresent('#batch-rl-save').disabled, false);
  await h.click('#batch-rl-save');
  assert.equal(callsTo('/api/v1/readlists/batch-append', 'POST').length, 1);
  assert.equal(callsTo('/api/v1/readlists', 'POST').at(-1).body.name, '第一个列表');
  assert.match(h.toastHistory.at(-1).text, /新增 2 册，去重跳过 0 册/);

  // Runtime verification of empty readlist detail hint copy
  await h.navigateTo('/readlists/empty-rl');
  assert.match(
    h.assertNodePresent('#page-content').textContent,
    /可在系列页开启「批量选择」后点「加入阅读列表」，或在单卷详情页点击「\+ 阅读列表」/,
  );
});

// ---------------------------------------------------------------------------
// 20. Series batch append enforces 500-book and 100-readlist limits before writing
// ---------------------------------------------------------------------------
test('series batch append enforces the 500-book and 100-readlist limits before writing', async (t) => {
  const fullFixture = makeSeriesFixture('huge', 501);
  const h = await bootSpaHarness({
    pathname: '/series/huge',
    onApi: withApiDefaults((req) => {
      if (req.pathname === '/admin/api/series/huge/detail') {
        const offset = Number(req.searchParams.get('booksOffset') || 0);
        const limit = Number(req.searchParams.get('booksLimit') || 60);
        const slice = fullFixture.books.slice(offset, offset + limit);
        if (req.searchParams.get('booksOnly') === '1') {
          return { books: slice, bookExtras: {}, hasMoreBooks: offset + limit < 501 };
        }
        return { ...fullFixture, books: slice, booksTotal: 501, hasMoreBooks: offset + limit < 501 };
      }
      if (req.pathname === '/api/v1/readlists' && req.method === 'GET') {
        return {
          content: Array.from({ length: 101 }, (_, i) => ({ id: `list-${i}`, name: `列表 ${i}`, bookIds: [] })),
        };
      }
      return undefined;
    }),
  });
  t.after(() => h.dispose());

  // Reveal all 501 books -> select all -> click batch append -> blocked client-side before GET/POST
  await h.click('#btn-books-show-all');
  assert.equal(h.document.querySelectorAll('#series-books-body [data-book-row]').length, 501);
  await h.click('#btn-books-batch-toggle');
  await h.click('#btn-books-select-all');
  h.clearLogs();

  await h.click('#btn-books-batch-readlist');
  assert.equal(h.requests.length, 0, 'selecting >500 books must abort before any network request');
  assert.match(h.toastHistory.at(-1).text, /最多加入 500 卷/);

  // Clear selection, select 1 book -> open modal with 101 readlists -> check all 101 -> blocked before write
  await h.click('#btn-books-select-clear');
  await h.change('#series-books-body input[data-book-select="huge-b1"]', true);
  h.clearLogs();

  await h.click('#btn-books-batch-readlist');
  const boxes = h.document.querySelectorAll('#modal-root input[data-batch-readlist]');
  assert.equal(boxes.length, 101);
  for (const box of boxes) {
    box.checked = true;
    box.dispatchEvent(new DomEvent('change', { bubbles: true }));
  }
  await h.settle();
  await h.click('#batch-rl-save');

  assert.equal(
    h.requests.filter((r) => r.method === 'POST').length,
    0,
    'selecting >100 readlists must not send any POST request',
  );
  assert.match(h.toastHistory.at(-1).text, /最多追加到 100 个阅读列表/);
});

// ---------------------------------------------------------------------------
// 21. Library batch selection separates scan & scrape targets and survives folding
// ---------------------------------------------------------------------------
test('library batch selection separates scan and scrape targets and survives folding', async (t) => {
  const libraries = [
    { id: 'standalone', name: '独立库', providerType: 'local', enabled: true },
    { id: 'inactive', name: '隐藏库', providerType: 'local', enabled: false },
    { id: 'union', name: '联合库', providerType: 'union', enabled: true },
    { id: 'member-a', name: '子库 A', providerType: 'local', enabled: true, unionParentId: 'union' },
    { id: 'member-b', name: '子库 B', providerType: 'webdav', enabled: true, unionParentId: 'union' },
    { id: 'hidden-member', name: '隐藏子库', providerType: 'local', enabled: false, unionParentId: 'union' },
  ];

  let scanDeferred = null;
  let scrapeDeferred = null;

  const h = await bootSpaHarness({
    pathname: '/admin?tab=libraries',
    onApi: withApiDefaults((req) => {
      if (req.pathname === '/admin/api/libraries' && req.method === 'GET') return libraries;
      if (req.pathname === '/admin/api/libraries/union/union-refresh' && req.method === 'POST') return { ok: true };
      if (req.pathname === '/admin/api/scans' && req.method === 'POST') {
        if (scanDeferred) return scanDeferred.promise;
        return { started: 1, alreadyQueued: 1, failed: 1 };
      }
      if (req.pathname === '/admin/api/metadata/scrape' && req.method === 'POST') {
        if (scrapeDeferred) return scrapeDeferred.promise;
        return { started: 2 };
      }
      return undefined;
    }),
  });
  t.after(() => h.dispose());

  const body = () => h.assertNodePresent('#admin-tab-body');
  const box = (id) => h.assertNodePresent(`#admin-tab-body input[data-lib-select="${id}"]`);
  const select = (id, checked = true) => h.change(box(id), checked);
  const getScrape = () => h.assertNodePresent('#admin-tab-body button[data-lib-batch-scrape="retry_unmatched"]');

  h.assertNodeAbsent('#lib-scan-all');
  const batchBarLabels = h.assertNodePresent('.lib-batch-bar').querySelectorAll('button').map((b) => b.textContent.trim());
  assert.equal(batchBarLabels.some((label) => /全部扫描|扫描全部/.test(label)), false);
  h.assertNodeAbsent('#admin-tab-body button[data-lib-scan="union"]', 'union library row must not render inline scan/refresh button');
  assert.equal(
    body().querySelectorAll('button').some((b) => b.textContent.trim() === '合并刷新'),
    false,
    'library list must not render any inline 合并刷新 button',
  );
  assert.equal(h.assertNodePresent('#admin-tab-body button[data-lib-scan="standalone"]').textContent.trim(), '扫描');
  assert.equal(h.assertNodePresent('#admin-tab-body button[data-lib-scan="member-a"]').textContent.trim(), '独立扫描');
  assert.equal(h.assertNodePresent('#lib-batch-select-all').textContent, '全选');
  assert.equal(h.assertNodePresent('#lib-batch-select-all').disabled, false);
  assert.equal(box('inactive').disabled, true);
  assert.equal(box('hidden-member').disabled, true);
  assert.ok(h.assertNodePresent('#lib-batch-scan').disabled && getScrape().disabled);

  // Select union alone -> triggers union-refresh and preserves selection across re-render
  await select('union');
  assert.equal(box('member-a').checked, false);
  assert.equal(h.assertNodePresent('#lib-batch-scan').disabled, false);
  assert.equal(getScrape().disabled, false);
  await h.click('#lib-batch-scan');
  assert.ok(h.requests.some((r) => r.pathname === '/admin/api/libraries/union/union-refresh' && r.method === 'POST'));
  assert.equal(box('union').checked, true);

  // Expand union tree, select children, fold back -> badge shows 2 selected children
  await h.click('#admin-tab-body button[data-union-toggle="union"]');
  assert.equal(h.assertNodePresent('#admin-tab-body [data-union-children="union"]').hasAttribute('hidden'), false);
  await select('member-a');
  await select('member-b');
  await h.click('#admin-tab-body button[data-union-toggle="union"]');
  assert.equal(h.assertNodePresent('#admin-tab-body [data-union-children="union"]').hasAttribute('hidden'), true);
  assert.equal(h.assertNodePresent('#admin-tab-body [data-union-selected="union"]').textContent, '已选 2 个子库');

  // Deselect union -> only child libs selected -> scrape disabled with hint
  await select('union', false);
  assert.equal(getScrape().disabled, true);
  assert.match(h.assertNodePresent('#lib-batch-hint').textContent, /请选择联合库或独立物理库/);

  // Clear -> Select All while tree stays folded
  await h.click('#lib-batch-clear');
  assert.equal(h.assertNodePresent('#admin-tab-body [data-union-children="union"]').hasAttribute('hidden'), true);
  await h.click('#lib-batch-select-all');
  assert.equal(h.assertNodePresent('#admin-tab-body [data-union-children="union"]').hasAttribute('hidden'), true);
  assert.equal(h.assertNodePresent('#admin-tab-body [data-union-selected="union"]').hidden, false);
  assert.equal(h.assertNodePresent('#admin-tab-body [data-union-selected="union"]').textContent, '已选 2 个子库');
  for (const { id, enabled } of libraries) {
    assert.equal(box(id).checked, enabled, `checkbox state for ${id}`);
  }
  assert.equal(h.assertNodePresent('#lib-batch-select-all').disabled, true);

  await h.click('#admin-tab-body button[data-union-toggle="union"]');
  assert.equal(box('member-a').checked, true);
  assert.equal(h.assertNodePresent('#lib-batch-count').textContent, '已选 4 个');
  assert.equal(h.assertNodePresent('#lib-batch-scan').textContent, '批量扫描 (4)');
  assert.equal(getScrape().textContent, '重试未命中');
  assert.match(h.assertNodePresent('#lib-batch-hint').textContent, /刮削仅提交已选的顶层书库/);

  // Submit batch scan (without union) -> holds selectAll disabled while in-flight, sends physical IDs only
  await select('union', false);
  assert.equal(h.assertNodePresent('#lib-batch-select-all').disabled, false);
  scanDeferred = createDeferred();
  await h.click('#lib-batch-scan', { settleAfter: false });
  await h.flushMicrotasks();
  assert.equal(h.assertNodePresent('#lib-batch-select-all').disabled, true);
  scanDeferred.resolve({ started: 1, alreadyQueued: 1, failed: 1 });
  scanDeferred = null;
  await h.settle();

  const scans = h.requests.filter((r) => r.pathname === '/admin/api/scans' && r.method === 'POST');
  assert.equal(scans.length, 1);
  assert.equal(scans[0].getHeader('X-FK115-User-Id'), 'u-admin');
  assert.deepEqual(scans[0].body.libraryIds, ['standalone', 'member-a', 'member-b']);
  assert.match(h.toastHistory.at(-1).text, /已提交 1 个书库扫描，已在队列或运行 1 个，失败 1 个/);
  assert.equal(h.window.location.pathname + h.window.location.search, '/admin?tab=jobs&section=scans');

  // Return to libraries tab to test batch scrape (submits top-level libraries only)
  await h.navigateTo('/admin?tab=libraries');
  await h.click('#lib-batch-select-all');
  await select('member-b', false);
  assert.equal(h.assertNodePresent('#lib-batch-select-all').disabled, false);

  scrapeDeferred = createDeferred();
  await h.click(getScrape(), { settleAfter: false });
  await h.flushMicrotasks();
  assert.equal(h.assertNodePresent('#lib-batch-select-all').disabled, true);
  scrapeDeferred.resolve({ started: 2 });
  scrapeDeferred = null;
  await h.settle();

  const batchScrape = h.requests.find((r) => r.pathname === '/admin/api/metadata/scrape' && r.method === 'POST');
  assert.ok(batchScrape, 'expected POST /admin/api/metadata/scrape');
  assert.deepEqual(batchScrape.body, {
    libraryIds: ['standalone', 'union'],
    mode: 'retry_unmatched',
    allowOnline: false,
  });

  // Return to libraries tab, verify select-all -> clear resets badge & disables actions
  await h.navigateTo('/admin?tab=libraries');
  await h.click('#lib-batch-select-all');
  assert.equal(h.assertNodePresent('#lib-batch-select-all').disabled, true);
  await h.click('#lib-batch-clear');
  assert.equal(h.assertNodePresent('#lib-batch-select-all').disabled, false);
  assert.equal(h.assertNodePresent('#admin-tab-body [data-union-selected="union"]').hidden, true);
  assert.ok(h.assertNodePresent('#lib-batch-scan').disabled && getScrape().disabled);
  assert.equal(box('member-b').checked, false);

  // When all libraries are disabled, select-all is disabled
  for (const lib of libraries) lib.enabled = false;
  await h.navigateTo('/admin?tab=libraries');
  assert.equal(h.assertNodePresent('#lib-batch-select-all').disabled, true);
});

// ---------------------------------------------------------------------------
// 22. Union creation checks both One-Shots fields & editing submits shared rule
// ---------------------------------------------------------------------------
test('union creation checks both One-Shots fields and editing submits the shared rule', async (t) => {
  const libraries = [
    { id: 'standard', name: '标准源库', providerType: 'local', enabled: true },
    { id: 'directory', name: '目录源库', providerType: 'local', enabled: true, oneshotsDirectory: '_oneshots' },
    { id: 'directory-case', name: '目录副本', providerType: 'local', enabled: true, oneshotsDirectory: '\u0085_ONESHOTS ' },
    { id: 'single', name: '单篇源库', providerType: 'local', enabled: true, oneShot: true, oneshotsDirectory: 'Shorts' },
    { id: 'single-alt', name: '单篇副本', providerType: 'local', enabled: true, oneShot: true, oneshotsDirectory: 'Other' },
    {
      id: 'union',
      name: '联合书库',
      providerType: 'union',
      enabled: true,
      oneShot: true,
      unionLayers: [{ memberLibraryId: 'member', memberLibraryName: '物理子库' }],
    },
    { id: 'member', name: '物理子库', providerType: 'local', enabled: true, unionParentId: 'union', oneShot: true },
  ];

  const h = await bootSpaHarness({
    pathname: '/admin?tab=libraries',
    onApi: withApiDefaults((req) => {
      if (req.pathname === '/admin/api/libraries' && req.method === 'GET') return libraries;
      if (req.pathname === '/admin/api/libraries' && req.method === 'POST') return { id: 'u-created', ...req.body };
      if (req.pathname === '/admin/api/libraries/union' && req.method === 'PUT') return { regrouped: true, regroupMovedBooks: 3 };
      if (req.pathname === '/admin/api/libraries/member' && req.method === 'PUT') return { ok: true };
      if (req.pathname === '/admin/api/libraries/standard' && req.method === 'PUT') return { regroupNeedsRescan: true };
      return undefined;
    }),
  });
  t.after(() => h.dispose());

  // Create union modal checks rule compatibility
  await h.click('#lib-create-open-btn');
  const pickerHtml = h.assertNodePresent('#nl-union-picker').innerHTML;
  assert.match(pickerHtml, /标准连载/);
  assert.match(pickerHtml, /单篇目录：_oneshots/);
  assert.match(pickerHtml, /全库单篇/);

  const pick = (id, checked = true) => h.change(`#nl-union-picker input[data-upick-id="${id}"]`, checked);
  await h.change('#nl-provider', 'union');
  await h.input('#nl-name', '测试联合库');
  await pick('standard');

  for (const id of ['directory', 'single']) {
    await pick(id);
    const warning = h.assertNodePresent('#nl-union-rule-warning');
    assert.equal(warning.hidden, false);
    assert.match(warning.textContent, /One-Shots 模式与单篇目录名必须一致/);
    await h.click('#nl-create-btn');
    assert.equal(h.requests.filter((r) => r.pathname === '/admin/api/libraries' && r.method === 'POST').length, 0);
    await pick(id, false);
    assert.equal(h.assertNodePresent('#nl-union-rule-warning').hidden, true);
  }

  await h.click('#nl-create-btn');
  const postUnion = h.requests.find((r) => r.pathname === '/admin/api/libraries' && r.method === 'POST');
  assert.ok(postUnion, 'expected POST /admin/api/libraries for union');
  assert.deepEqual(postUnion.body, {
    name: '测试联合库',
    providerType: 'union',
    enabled: true,
    oneShot: false,
    oneshotsDirectory: '',
    memberLibraryIds: ['standard'],
  });

  // Case/whitespace-insensitive oneshotsDirectory and oneShot=true ignoring oneshotsDirectory are compatible
  await h.click('#lib-create-open-btn');
  await h.change('#nl-provider', 'union');
  await pick('directory');
  await pick('directory-case');
  assert.equal(h.assertNodePresent('#nl-union-rule-warning').hidden, true);
  await pick('directory', false);
  await pick('directory-case', false);
  await pick('single');
  await pick('single-alt');
  assert.equal(h.assertNodePresent('#nl-union-rule-warning').hidden, true);
  await h.click('#modal-close-btn');

  // Edit union submits shared One-Shots rule and reports local regrouping
  await h.click('#admin-tab-body button[data-lib-edit-union]');
  assert.match(h.assertNodePresent('#eu-picker').innerHTML, /全库单篇/);
  await h.click('#eu-oneshots-fill');
  await h.change('#eu-oneshot', false);
  assert.equal(h.assertNodePresent('#eu-save').textContent, '保存并重新分组…');
  await h.click('#eu-save');

  const putUnion = h.requests.find((r) => r.pathname === '/admin/api/libraries/union' && r.method === 'PUT');
  assert.ok(putUnion, 'expected PUT /admin/api/libraries/union');
  assert.deepEqual(putUnion.body, {
    name: '联合书库',
    enabled: true,
    memberLibraryIds: ['member'],
    oneShot: false,
    oneshotsDirectory: '_oneshots',
  });
  assert.match(h.toastHistory.at(-1).text, /本地完成重新分组（移动 3 册），无需重扫存储源/);

  // Edit union member -> One-Shots fields disabled & managed by parent union
  const openEditById = async (id) => {
    const btn = h.document.querySelectorAll('#admin-tab-body button[data-lib-edit]')
      .find((b) => JSON.parse(b.getAttribute('data-lib-edit')).id === id);
    assert.ok(btn, `expected edit button for library ${id}`);
    await h.click(btn);
  };

  await openEditById('member');
  assert.equal(h.assertNodePresent('#el-oneshot').disabled, true);
  assert.equal(h.assertNodePresent('#el-oneshots-dir').disabled, true);
  assert.match(h.assertNodePresent('#el-oneshots-dir-hint').textContent, /由所属联合库统一管理，请在联合库编辑中修改/);
  await h.click('#el-save');
  const putMember = h.requests.find((r) => r.pathname === '/admin/api/libraries/member' && r.method === 'PUT');
  assert.ok(putMember, 'expected PUT /admin/api/libraries/member');
  assert.equal(Object.prototype.hasOwnProperty.call(putMember.body, 'oneShot'), false);
  assert.equal(Object.prototype.hasOwnProperty.call(putMember.body, 'oneshotsDirectory'), false);
  assert.deepEqual(putMember.body, { name: '物理子库', enabled: true, watchEnabled: false });

  // Edit standalone library -> filling oneshotsDirectory switches CTA to regrouping & reports rescan hint
  await openEditById('standard');
  assert.match(h.assertNodePresent('#el-oneshots-dir-hint').textContent, /修改后将自动在本地重新分组（无需重扫存储源）/);
  await h.click('#el-oneshots-fill');
  assert.equal(h.assertNodePresent('#el-save').textContent, '保存并重新分组…');
  await h.click('#el-save');
  assert.match(h.toastHistory.at(-1).text, /历史数据需要手动扫描一次/);
});

// ---------------------------------------------------------------------------
// 23. Mixed union editing submits default rule only when explicitly unified
// ---------------------------------------------------------------------------
test('mixed union editing submits the displayed default rule only when explicitly selected', async (t) => {
  const libraries = [
    {
      id: 'union',
      name: '联合书库',
      providerType: 'union',
      enabled: true,
      unionLayers: [{ memberLibraryId: 'regular' }, { memberLibraryId: 'single' }],
    },
    { id: 'regular', name: '标准层', providerType: 'local', enabled: true, unionParentId: 'union' },
    { id: 'single', name: '单篇层', providerType: 'local', enabled: true, unionParentId: 'union', oneShot: true },
  ];

  const h = await bootSpaHarness({
    pathname: '/admin?tab=libraries',
    onApi: withApiDefaults((req) => {
      if (req.pathname === '/admin/api/libraries' && req.method === 'GET') return libraries;
      if (req.pathname === '/admin/api/libraries/union' && req.method === 'PUT') return { ok: true };
      return undefined;
    }),
  });
  t.after(() => h.dispose());

  // Rename only without checking #eu-unify-rule
  await h.click('#admin-tab-body button[data-lib-edit-union]');
  await h.input('#eu-name', '重命名');
  await h.click('#eu-save');

  // Check #eu-unify-rule to explicitly submit shared rule
  await h.click('#admin-tab-body button[data-lib-edit-union]');
  await h.change('#eu-unify-rule', true);
  await h.click('#eu-save');

  const updates = h.requests
    .filter((r) => r.pathname === '/admin/api/libraries/union' && r.method === 'PUT')
    .map((r) => r.body);
  assert.equal(updates.length, 2);
  assert.equal(Object.prototype.hasOwnProperty.call(updates[0], 'oneShot'), false);
  assert.equal(Object.prototype.hasOwnProperty.call(updates[0], 'oneshotsDirectory'), false);
  assert.equal(updates[1].oneShot, false);
  assert.equal(updates[1].oneshotsDirectory, '');
});

// ---------------------------------------------------------------------------
// 24. Account links both roles to global reader settings without client-settings requests
// ---------------------------------------------------------------------------
test('account links both roles to the global reader settings without issuing client settings requests', async (t) => {
  for (const isAdmin of [false, true]) {
    const h = await bootSpaHarness({
      pathname: '/account',
      clearBootLogs: true,
      auth: {
        claimed: true,
        authenticated: true,
        isAdmin,
        role: isAdmin ? 'admin' : 'user',
        userId: 'account-fixture',
        username: isAdmin ? 'admin' : 'reader',
      },
      onApi: withApiDefaults((req) => {
        if (req.pathname === '/admin/api/me') {
          return makeAccountMePayload({
            user: { id: 'account-fixture', username: isAdmin ? 'admin' : 'reader', role: isAdmin ? 'admin' : 'user' },
            isAdmin,
          });
        }
        return undefined;
      }),
    });
    t.after(() => h.dispose());

    await h.MA.shelf.renderAccountPage();
    await h.settle();

    const page = h.assertNodePresent('#page-content');
    const link = h.assertNodePresent('#page-content a[href="/reader/settings/reader?from=account"]');
    assert.equal(link.textContent, '打开全局阅读器设置');
    assert.match(page.innerHTML, /所有阅读模式、双页错位、翻页方向、滤镜与快捷键默认值均按账号云端同步/);
    h.assertNodeAbsent('#acc-reader-offset');
    assert.equal(
      page.querySelectorAll('select, input').some((el) => /offset|错位|偏移/i.test(`${el.id} ${el.name}`)),
      false,
      'account page must not render any inline reader offset form control',
    );
    assert.ok(
      h.requests.every((r) => !r.pathname.startsWith('/api/v1/client-settings/')),
      'renderAccountPage must not issue client-settings requests',
    );
  }
});

// ---------------------------------------------------------------------------
// 25. Series and book actions follow reading state for readers and admins
// ---------------------------------------------------------------------------
test('series and book actions follow reading state for readers and admins', async (t) => {
  const series = makeSeriesFixture('title', 2);
  const [firstBook, secondBook] = series.books;
  let bookDetailFixture = makeBookDetailFixture(secondBook.id, 'title', { book: secondBook });

  const h = await bootSpaHarness({
    pathname: '/series/title',
    auth: {
      claimed: true,
      authenticated: true,
      userId: 'u-reader',
      username: 'reader',
      role: 'user',
      isAdmin: false,
    },
    onApi: withApiDefaults((req) => {
      if (req.pathname === '/admin/api/series/title/detail') return series;
      if (req.pathname === `/admin/api/books/${secondBook.id}/detail`) return bookDetailFixture;
      if (req.pathname === '/admin/api/series/title/bangumi/tracker/retry' && req.method === 'POST') return { ok: true };
      if (req.pathname.endsWith('/read-progress')) return mockResponse(204, null);
      return undefined;
    }),
  });
  t.after(() => h.dispose());

  const cta = () => h.assertNodePresent('#page-content .detail-cta');
  const actionLabels = (container) => container.children.map((btn) => btn.textContent);

  // Reader + unread series
  h.assertNodePresent('#page-content .detail-cta #btn-mark-series-read');
  h.assertNodeAbsent('#page-content .detail-cta #btn-reset-series-read');

  // Reader + in-progress + failed tracker
  secondBook.readProgress = { completed: false, page: 3 };
  series.tracker = { status: 'failed' };
  await h.MA.shelf.renderSeriesDetail('title');
  await h.settle();
  h.assertNodePresent('#page-content .detail-cta .action-menu-panel #btn-reset-series-read');
  await h.click('#btn-retry-bgm-tracker');
  assert.ok(h.requests.some((r) => r.pathname === '/admin/api/series/title/bangumi/tracker/retry' && r.method === 'POST'));

  // Reader + partially read -> overflow menu '⋯' + confirm reset
  firstBook.readProgress = { completed: true, page: 20 };
  await h.MA.shelf.renderSeriesDetail('title');
  await h.settle();
  assert.equal(h.assertNodePresent('#page-content .detail-cta .action-menu-trigger').textContent, '⋯');
  h.assertNodePresent('#page-content .detail-cta .action-menu-panel #btn-reset-series-read');
  await h.click('#btn-reset-series-read');
  h.assertNodePresent('#confirm-backdrop');
  await h.click('#confirm-ok-btn');
  assert.ok(h.requests.some((r) => r.pathname === '/api/v1/series/title/read-progress' && r.method === 'DELETE'));

  // List & cover view per-volume button labels match reading state
  const readLabels = [['阅读', '标未读'], ['继续读', '标已读']];
  assert.deepEqual(
    h.document.querySelectorAll('#series-books-body .volume-actions').map(actionLabels),
    readLabels,
  );
  await h.click('button[data-books-view="cover"]');
  assert.deepEqual(
    h.document.querySelectorAll('#series-books-body .book-poster-actions').map(actionLabels),
    readLabels,
  );

  // Admin on series detail
  h.setAuth({ userId: 'u-admin', username: 'admin', role: 'admin', isAdmin: true });
  series.tracker = { status: 'failed' };
  await h.MA.shelf.renderSeriesDetail('title');
  await h.settle();
  assert.equal(h.assertNodePresent('#page-content .detail-cta .action-menu-trigger').textContent, '管理 ▾');
  h.assertNodePresent('#page-content .detail-cta .action-menu-panel #btn-retry-bgm-tracker');
  h.assertNodePresent('#page-content .detail-cta .action-menu-panel #btn-reset-series-read');
  h.assertNodeAbsent('#series-generate-cover');
  assert.equal(
    cta().querySelectorAll('button').some((b) => /生成封面|提取首卷封面/.test(b.textContent)),
    false,
    'series CTA must not render removed legacy cover generation button',
  );

  // Admin + all volumes completed
  secondBook.readProgress = { completed: true, page: 20 };
  await h.MA.shelf.renderSeriesDetail('title');
  await h.settle();
  h.assertNodeAbsent('#btn-mark-series-read');
  assert.equal(h.assertNodePresent('#btn-reset-series-read').textContent, '标为未读');

  // Book detail as admin (in-progress)
  secondBook.readProgress = { completed: false, page: 3 };
  bookDetailFixture = makeBookDetailFixture(secondBook.id, 'title', { book: secondBook });
  await h.navigateTo(`/book/${secondBook.id}`);
  assert.equal(h.assertNodePresent('#page-content .detail-cta .action-menu-panel #bk-idx-force').textContent, '强制重建归档索引');
  h.assertNodePresent('#bk-manage-cover');
  h.assertNodePresent('#book-maint-jobs');

  // Book detail as non-admin (in-progress)
  h.setAuth({ userId: 'u-reader', username: 'reader', role: 'user', isAdmin: false });
  await h.MA.shelf.renderBookDetail(secondBook.id);
  await h.settle();
  assert.equal(h.assertNodePresent('#bk-mark-read').textContent, '标为已读');
  h.assertNodeAbsent('#bk-manage-cover');
  assert.equal(h.assertNodePresent('#bk-add-readlist').textContent, '+ 阅读列表');
  assert.equal(h.assertNodePresent('#page-content .detail-cta .action-menu-trigger').textContent, '⋯');
  assert.equal(h.assertNodePresent('#page-content .detail-cta .action-menu-panel #bk-mark-unread').textContent, '重置未读');
  await h.click('#bk-mark-unread');
  assert.ok(h.requests.some((r) => r.pathname === `/api/v1/books/${secondBook.id}/read-progress` && r.method === 'DELETE'));

  // Book detail as non-admin (completed)
  secondBook.readProgress = { completed: true, page: 20 };
  await h.MA.shelf.renderBookDetail(secondBook.id);
  await h.settle();
  h.assertNodeAbsent('#bk-mark-read');
  assert.equal(h.assertNodePresent('#bk-mark-unread').textContent, '标为未读');
  h.assertNodeAbsent('#page-content .detail-cta .action-menu-trigger');
});

// ---------------------------------------------------------------------------
// 26. Book metadata edits omit fallback filename and submit explicit title changes
// ---------------------------------------------------------------------------
test('book metadata edits omit the fallback filename and submit explicit title changes', async (t) => {
  const detail = makeBookDetailFixture('volume', 'ser-1', {
    book: {
      id: 'volume',
      name: '图 & 卷 01.cbz',
      size: '10 MB',
      media: { pagesCount: 20 },
      metadata: { title: '图 & 卷 01', number: '1', numberSort: 1, authors: [], tags: [], links: [] },
    },
    rawBookMeta: {},
  });

  const h = await bootSpaHarness({
    pathname: '/book/volume',
    onApi: withApiDefaults((req) => {
      if (req.pathname === '/admin/api/books/volume/detail') return detail;
      if (req.pathname === '/api/v1/books/volume/metadata' && req.method === 'PATCH') return mockResponse(204, null);
      return undefined;
    }),
  });
  t.after(() => h.dispose());

  const saveAndGetPatch = async () => {
    await h.click('#bm-edit-save');
    const call = h.requests.filter((r) => r.pathname === '/api/v1/books/volume/metadata' && r.method === 'PATCH').at(-1);
    assert.ok(call, 'expected PATCH /api/v1/books/volume/metadata');
    return call.body;
  };

  // Fallback filename title is empty in input and omitted from PATCH when only ISBN changes
  await h.click('#bk-edit-meta');
  assert.equal(h.assertNodePresent('#bm-edit-title').value, '');
  assert.equal(h.assertNodePresent('#bm-edit-title').getAttribute('placeholder'), '留空默认显示文件名：图 & 卷 01.cbz');
  await h.input('#bm-edit-isbn', '9780000000000');
  assert.deepEqual(await saveAndGetPatch(), { isbn: '9780000000000' });

  // Explicit empty rawBookMeta.title with server display title submits new title when typed
  detail.rawBookMeta.title = '';
  detail.book.metadata.title = '标题由服务端显示';
  await h.MA.shelf.renderBookDetail('volume');
  await h.settle();
  await h.click('#bk-edit-meta');
  assert.equal(h.assertNodePresent('#bm-edit-title').value, '');
  await h.input('#bm-edit-title', '新标题');
  assert.deepEqual(await saveAndGetPatch(), { title: '新标题' });

  // Explicit custom title matching filename can be cleared back to ''
  detail.rawBookMeta.title = detail.book.name;
  await h.MA.shelf.renderBookDetail('volume');
  await h.settle();
  await h.click('#bk-edit-meta');
  assert.equal(h.assertNodePresent('#bm-edit-title').value, detail.book.name);
  await h.input('#bm-edit-title', '');
  assert.deepEqual(await saveAndGetPatch(), { title: '' });
});

// ---------------------------------------------------------------------------
// 27. Action menus viewport positioning & close on toggle / outside click / selection / Escape
// ---------------------------------------------------------------------------
test('action menus are positioned within the viewport and close on toggle, outside click, selection, or Escape', async (t) => {
  const h = await bootSpaHarness({
    pathname: '/libraries',
    clientWidth: 360,
    clientHeight: 640,
    innerWidth: 360,
    innerHeight: 640,
    onApi: withApiDefaults(),
  });
  t.after(() => h.dispose());

  const page = h.assertNodePresent('#page-content');
  page.innerHTML = `
    <div id="menu-host">
      ${h.MA.core.renderActionMenu('菜单一', h.MA.core.actionMenuItem('项一', 'id="m1-item"'), '菜单一', 'btn-sm', 'id="m1-trigger"')}
      ${h.MA.core.renderActionMenu('菜单二', h.MA.core.actionMenuItem('项二', 'id="m2-item"'), '菜单二', 'btn-sm', 'id="m2-trigger"')}
    </div>
    <div id="outside-click-target">outside</div>
  `;

  const host = h.assertNodePresent('#menu-host');
  host.setBoundingRect({ left: 0, right: 344, top: 0, bottom: 640 });

  const t1 = h.assertNodePresent('#m1-trigger');
  const m1 = t1.closest('.action-menu');
  const p1 = m1.querySelector('.action-menu-panel');
  const i1 = h.assertNodePresent('#m1-item');
  t1.setBoundingRect({ left: 278, right: 338, top: 560, bottom: 590 });
  p1.offsetWidth = 180;
  p1.scrollHeight = 230;

  const t2 = h.assertNodePresent('#m2-trigger');
  const m2 = t2.closest('.action-menu');
  const p2 = m2.querySelector('.action-menu-panel');
  t2.setBoundingRect({ left: 24, right: 84, top: 110, bottom: 140 });
  p2.offsetWidth = 180;
  p2.scrollHeight = 230;

  // Open first menu -> hoisted to document.body, opens above & aligned right within 360x640 viewport
  await h.click(t1);
  assert.equal(p1.parentElement, h.document.body);
  assert.equal(p1.style.right, '22px');
  assert.equal(p1.style.bottom, '86px');
  assert.equal(t1.getAttribute('aria-expanded'), 'true');
  assert.equal(h.document.activeElement, i1);

  // Open second menu -> closes & returns first panel, opens second below
  await h.click(t2);
  assert.equal(p1.parentElement, m1);
  assert.equal(p1.hidden, true);
  assert.equal(p2.style.right, '172px');
  assert.equal(p2.style.top, '146px');

  // Toggle second menu closed
  await h.click(t2);
  assert.equal(p2.hidden, true);

  // Escape closes and restores focus to trigger
  await h.click(t1);
  await h.keydown(h.document, 'Escape');
  assert.equal(p1.hidden, true);
  assert.equal(t1.getAttribute('aria-expanded'), 'false');
  assert.equal(h.document.activeElement, t1);

  // Outside click closes
  await h.click(t1);
  await h.click('#outside-click-target');
  assert.equal(p1.hidden, true);

  // Selecting an item closes
  await h.click(t1);
  await h.click(i1);
  assert.equal(p1.hidden, true);
});

// ---------------------------------------------------------------------------
// 28. Warm detail navigation renders before client preferences or maintenance jobs resolve
// ---------------------------------------------------------------------------
test('warm detail navigation renders before client preferences or maintenance jobs resolve', async (t) => {
  const prefs = createDeferred();
  const jobs = createDeferred();
  const detail = makeSeriesFixture('work', 60);
  delete detail.indexSummary;

  const h = createSpaHarness({
    pathname: '/',
    onApi: withApiDefaults((req) => {
      if (req.pathname === '/api/v1/client-settings/user/list') return prefs.promise;
      if (req.pathname === '/admin/api/maintenance-jobs') return jobs.promise;
      if (req.pathname === '/admin/api/series/work/detail' && req.searchParams.get('includeMaint') === '0') return detail;
      return undefined;
    }),
  });
  t.after(() => h.dispose());

  // Let initial home route finish while prefs remains pending
  await h.flushMicrotasks();

  // Warm navigation reuses auth and paints detail before prefs/jobs resolve
  await h.navigateTo('/series/work', { reuseAuth: true, settleAfter: false });
  await h.flushMicrotasks();

  assert.equal(h.requests.filter((r) => r.pathname === '/admin/api/auth/status').length, 1);
  h.assertNodePresent('#series-books-body');
  h.assertNodePresent('#series-maint-jobs');
  assert.equal(h.requests.some((r) => r.searchParams.get('maintOnly') === '1'), false);

  // Resolving prefs switches live series view to cover mode
  prefs.resolve({ 'webui.series.booksView': { value: 'cover' } });
  jobs.resolve([]);
  await h.settle();
  h.assertNodePresent('#series-books-body .series-books-cover-grid');
});

// ---------------------------------------------------------------------------
// 29. Paginated series uses whole-series CTA, fetches additional pages & defers maint stats
// ---------------------------------------------------------------------------
test('paginated series uses the whole-series CTA, fetches additional pages and defers maintenance stats', async (t) => {
  const fixture = makeSeriesFixture('work', 130);
  const stats = createDeferred();
  const first = {
    ...fixture,
    books: fixture.books.slice(0, 60),
    booksTotal: 130,
    hasMoreBooks: true,
    readBooksCount: 0,
    startTarget: {
      bookId: 'work-b82',
      bookName: '第 82 卷',
      bookTitle: '第 82 卷',
      inProgress: true,
      page: 9,
    },
  };
  delete first.indexSummary;

  const h = await bootSpaHarness({
    pathname: '/series/work',
    onApi: withApiDefaults((req) => {
      if (req.pathname === '/admin/api/series/work/detail') {
        if (req.searchParams.get('maintOnly') === '1') return stats.promise;
        if (req.searchParams.get('booksOnly') === '1') {
          const offset = Number(req.searchParams.get('booksOffset'));
          const limit = Number(req.searchParams.get('booksLimit'));
          return { books: fixture.books.slice(offset, offset + limit), bookExtras: {}, hasMoreBooks: offset + limit < 130 };
        }
        if (req.searchParams.get('includeMaint') === '0') return first;
      }
      return undefined;
    }),
  });
  t.after(() => h.dispose());

  const actions = h.assertNodePresent('#series-actions');
  assert.match(actions.innerHTML, /work-b82\?page=9/);
  assert.match(actions.innerHTML, /继续阅读 · 第 82 卷/);
  assert.match(h.assertNodePresent('#series-books-section').innerHTML, /卷列表（130）/);
  assert.match(h.assertNodePresent('#series-books-more-bar').innerHTML, /<strong>60<\/strong> \/ 130/);

  await h.click('#btn-books-load-more');
  assert.match(h.assertNodePresent('#series-books-more-bar').innerHTML, /<strong>120<\/strong> \/ 130/);

  await h.click('#btn-books-batch-toggle');
  await h.change('#series-books-body input[data-book-select="work-b82"]', true);
  assert.doesNotMatch(h.assertNodePresent('#series-books-body [data-book-row="work-b82"]').innerHTML, /索引：25 页/);

  h.window.scrollX = 0;
  h.window.scrollY = 900;
  h.scrollCalls.length = 0;
  assert.equal(h.requests.some((r) => r.searchParams.get('maintOnly') === '1'), false);

  // Opening maintenance panel twice while in-flight triggers singleflight maintOnly=1
  const panel = h.assertNodePresent('#series-maint-panel');
  panel.open = true;
  panel.dispatchEvent(new DomEvent('toggle', { bubbles: false }));
  panel.dispatchEvent(new DomEvent('toggle', { bubbles: false }));
  await h.flushMicrotasks();
  assert.equal(h.requests.filter((r) => r.searchParams.get('maintOnly') === '1').length, 1);

  stats.resolve({
    indexSummary: '已有 2 卷索引',
    coverSummary: '已缓存',
    downloadStat: '尚无统计',
    bookMaint: {
      'work-b82': { indexStatus: '索引：25 页', downloadStat: '真实下载：2 KB/s', inferredProgress: '推断进度：第 9 页' },
      'work-b125': { indexStatus: '索引：30 页' },
    },
  });
  await h.settle();

  assert.match(h.assertNodePresent('#series-maint-stats').innerHTML, /已有 2 卷索引/);
  const row82 = h.assertNodePresent('#series-books-body [data-book-row="work-b82"]');
  assert.match(row82.innerHTML, /索引：25 页.*真实下载：2 KB\/s.*推断进度：第 9 页/s);
  assert.equal(h.assertNodePresent('#series-books-body input[data-book-select="work-b82"]').checked, true);
  assert.deepEqual(h.scrollCalls, [{ left: 0, top: 900 }]);

  // Show all remaining volumes -> merges cached bookMaint into newly loaded row
  await h.click('#btn-books-show-all');
  assert.match(h.assertNodePresent('#series-books-more-bar').innerHTML, /已显示全部 <strong>130<\/strong>/);
  assert.match(h.assertNodePresent('#series-books-body [data-book-row="work-b125"]').innerHTML, /索引：30 页/);
  assert.deepEqual(
    h.requests.filter((r) => r.searchParams.get('booksOnly') === '1').map((r) => r.search.slice(1)),
    ['booksOnly=1&booksLimit=60&booksOffset=60', 'booksOnly=1&booksLimit=10&booksOffset=120'],
  );
});

// ---------------------------------------------------------------------------
// 30. Protocol-adaptive (4 H1 / 8 H2) bounded fetch cover warmer: concurrency cap, Retry-After, warming fast first probe & route abort
// ---------------------------------------------------------------------------
test('protocol-adaptive bounded fetch cover warmer caps at 4 on HTTP/1.1 and 8 on HTTP/2, never appends _r=, honors Retry-After & 600ms warming fast probe, and aborts on route change', async (t) => {
  const seriesItems = Array.from({ length: 12 }, (_, i) => ({ id: `s-${i}`, name: `Series ${i}`, libraryId: 'lib-1', booksCount: 5, booksUnreadCount: 5, booksReadCount: 0, metadata: { title: `Series ${i}` } }));

  const inFlight = [];
  const seenUrls = [];
  let maxObservedConcurrency = 0;

  const h = await bootSpaHarness({
    pathname: '/libraries',
    auth: { claimed: true, authenticated: true, userId: 'u-warm', username: 'warmer', role: 'admin', isAdmin: true, allowNsfw: true, showNsfw: true },
    localStorage: { 'fk115_cover_ver_u-warm': '42', fk115_cover_user_id: 'u-warm', 'fk115_cover_nsfw_u-warm': 'true' },
    onApi: withApiDefaults((req) => {
      if (req.pathname === '/api/v1/libraries') return [{ id: 'lib-1', name: '主库', providerType: 'local' }];
      if (req.pathname === '/api/v1/series') return { content: seriesItems, totalElements: 12, totalPages: 1, number: 0, empty: false, last: true };
      if (req.pathname === '/admin/api/me') return makeAccountMePayload({ user: { id: 'u-warm', username: 'warmer', role: 'admin' }, isAdmin: true });
      if (/^\/api\/v1\/series\/[^/]+\/thumbnail$/.test(req.pathname)) {
        seenUrls.push(req.url);
        const d = createDeferred();
        const entry = { req, d };
        inFlight.push(entry);
        maxObservedConcurrency = Math.max(maxObservedConcurrency, inFlight.length);
        if (req.signal) {
          req.signal.addEventListener('abort', () => { const idx = inFlight.indexOf(entry); if (idx >= 0) inFlight.splice(idx, 1); }, { once: true });
        }
        return d.promise;
      }
      return undefined;
    }),
  });
  t.after(() => h.dispose());

  const imgs = h.document.querySelectorAll('#library-cards .poster-thumb img');
  assert.equal(imgs.length, 12);

  // Trigger 12 cold cover errors simultaneously on default HTTP/1.1 protocol
  for (const img of imgs) {
    img.dispatchEvent(new DomEvent('error', { bubbles: false }));
    assert.equal(img.classList.contains('cover-warming'), true);
    assert.equal(img.closest('.poster-thumb').classList.contains('cover-warming-frame'), true);
  }

  // Nothing fires before 600ms initial backoff; at 600ms strictly capped at 4 on HTTP/1.1 (reserving 2 TCP slots for in-page JSON)
  await h.advanceTime(599);
  assert.equal(inFlight.length, 0);
  await h.advanceTime(1);
  assert.equal(inFlight.length, 4);
  assert.equal(maxObservedConcurrency, 4);

  // First probe returns 503 with Retry-After: 6 -> frees slot for 5th cover and schedules 6000ms backoff
  const first = inFlight.shift();
  first.d.resolve(mockResponse(503, null, { 'Retry-After': '6' }));
  await h.flushMicrotasks();
  assert.equal(inFlight.length, 4, 'queued 5th cover must immediately take the freed slot');
  assert.equal(maxObservedConcurrency, 4, 'HTTP/1.1 concurrency must never exceed 4');

  const expectedVer = h.MA.state.coverVer;
  for (const u of seenUrls) {
    assert.equal(u.includes('_r='), false, `unexpected _r= in ${u}`);
    assert.match(u, new RegExp(`\\?u=u-warm&v=${expectedVer}&defer=1&placeholder=1$`));
  }

  const activeSnapshot = inFlight.slice();
  await h.navigateTo('/account');
  assert.ok(activeSnapshot.every(({ req }) => req.aborted), 'all 4 in-flight fetch controllers must be aborted on route change');
  assert.equal(inFlight.length, 0);
  for (const img of imgs) {
    assert.equal(img.classList.contains('cover-warming'), false);
    assert.equal(img.closest('.poster-thumb').classList.contains('cover-warming-frame'), false);
  }
  const countAfterAbort = seenUrls.length;
  await h.advanceTime(10000);
  assert.equal(seenUrls.length, countAfterAbort, 'aborted Retry-After timer must not fire after route change');

  // Verify HTTP/2 lifts concurrency cap to 8, while Retry-After: 6 waits 6000ms and warming+Retry-After: 1 fast-probes at 600ms
  const h2InFlight = [];
  let h2MaxConc = 0;
  const hH2 = await bootSpaHarness({
    pathname: '/libraries',
    auth: { claimed: true, authenticated: true, userId: 'u-warm', username: 'warmer', role: 'admin', isAdmin: true },
    onApi: withApiDefaults((req) => {
      if (req.pathname === '/api/v1/libraries') return [{ id: 'lib-1', name: '主库', providerType: 'local' }];
      if (req.pathname === '/api/v1/series') return { content: seriesItems, totalElements: 12, totalPages: 1, number: 0, empty: false, last: true };
      if (/^\/api\/v1\/series\/[^/]+\/thumbnail$/.test(req.pathname)) {
        const d = createDeferred();
        h2InFlight.push(d);
        h2MaxConc = Math.max(h2MaxConc, h2InFlight.length);
        return d.promise;
      }
      return undefined;
    }),
  });
  t.after(() => hH2.dispose());
  hH2.window.performance.getEntriesByType = (tName) => (tName === 'navigation' ? [{ nextHopProtocol: 'h2' }] : []);
  for (const img of hH2.document.querySelectorAll('#library-cards .poster-thumb img')) img.dispatchEvent(new DomEvent('error', { bubbles: false }));
  await hH2.advanceTime(600);
  assert.equal(h2InFlight.length, 8, 'HTTP/2 must allow up to 8 concurrent cover warm probes');
  assert.equal(h2MaxConc, 8);

  const s0Fetches = [];
  const s1Fetches = [];
  const hRetry = await bootSpaHarness({
    pathname: '/libraries',
    auth: { claimed: true, authenticated: true, userId: 'u-warm', username: 'warmer', role: 'admin', isAdmin: true },
    onApi: withApiDefaults((req) => {
      if (req.pathname === '/api/v1/libraries') return [{ id: 'lib-1', name: '主库', providerType: 'local' }];
      if (req.pathname === '/api/v1/series') return { content: [seriesItems[0], seriesItems[1]], totalElements: 2, totalPages: 1, number: 0, empty: false, last: true };
      if (req.pathname === '/api/v1/series/s-0/thumbnail') { s0Fetches.push(req.url); return mockResponse(503, null, { 'Retry-After': '6' }); }
      if (req.pathname === '/api/v1/series/s-1/thumbnail') { s1Fetches.push(req.url); return mockResponse(503, null, { 'Retry-After': '1', 'X-FK115-Cover-Status': 'warming' }); }
      return undefined;
    }),
  });
  t.after(() => hRetry.dispose());

  const [img0, img1] = hRetry.document.querySelectorAll('#library-cards .poster-thumb img');
  img0.dispatchEvent(new DomEvent('error', { bubbles: false }));
  img1.dispatchEvent(new DomEvent('error', { bubbles: false }));
  await hRetry.advanceTime(600);
  assert.equal(s0Fetches.length, 1);
  assert.equal(s1Fetches.length, 1);
  await hRetry.advanceTime(599);
  assert.equal(s1Fetches.length, 1, 'warming fast probe must wait full 600ms');
  await hRetry.advanceTime(1);
  assert.equal(s1Fetches.length, 2, 'warming + Retry-After: 1 on attempt 1 must fast-probe at 600ms instead of 1000ms');
  assert.equal(s0Fetches.length, 1, 'Retry-After: 6 must still wait');
  await hRetry.advanceTime(5399);
  assert.equal(s0Fetches.length, 1, 'Retry-After: 6 must hold retry until 6000ms');
  await hRetry.advanceTime(1);
  assert.equal(s0Fetches.length, 2, 'Retry-After: 6 must retry at 6000ms');
});

// ---------------------------------------------------------------------------
// 31. Collections & readlists cold covers warm via 503 -> 200 blob + revokeObjectURL zero leak
// ---------------------------------------------------------------------------
test('collections and readlists render coverThumbURL and cold covers warm via 503 -> 200 blob with zero URL leak', async (t) => {
  const probeCounts = new Map();
  const seenUrls = [];

  const h = await bootSpaHarness({
    pathname: '/collections',
    auth: { claimed: true, authenticated: true, userId: 'u-org', username: 'org', role: 'user', isAdmin: false },
    onApi: withApiDefaults((req) => {
      if (req.pathname === '/api/v1/collections') {
        return { content: [{ id: 'col-1', name: '精选合集', ordered: false, seriesIds: ['s-1'] }], totalElements: 1 };
      }
      if (req.pathname === '/api/v1/collections/col-1') {
        return { id: 'col-1', name: '精选合集', ordered: false, seriesIds: ['s-1'] };
      }
      if (req.pathname === '/api/v1/collections/col-1/series') return { content: [] };
      if (req.pathname === '/api/v1/readlists') {
        return { content: [{ id: 'rl-1', name: '周末清单', ordered: true, bookIds: ['b-1'] }], totalElements: 1 };
      }
      if (req.pathname === '/api/v1/readlists/rl-1') {
        return { id: 'rl-1', name: '周末清单', ordered: true, bookIds: ['b-1'] };
      }
      if (req.pathname === '/api/v1/readlists/rl-1/books') return { content: [] };
      if (/^\/api\/v1\/(collections|readlists)\/[^/]+\/thumbnail$/.test(req.pathname)) {
        seenUrls.push(req.url);
        const count = (probeCounts.get(req.pathname) || 0) + 1;
        probeCounts.set(req.pathname, count);
        if (count === 1) return mockResponse(503, null);
        return mockResponse(200, new MockBlob(['jpeg-bytes'], { type: 'image/jpeg', size: 128 }));
      }
      return undefined;
    }),
  });
  t.after(() => h.dispose());

  const ver = h.MA.state.coverVer;

  // 1. /collections grid image uses coverThumbURL and warms 503 -> 200 -> load revokes blob URL
  const colImg = h.assertNodePresent('#page-content .poster-thumb img');
  assert.equal(colImg.getAttribute('src'), `/api/v1/collections/col-1/thumbnail?u=u-org&v=${ver}&defer=1&placeholder=1`);

  colImg.dispatchEvent(new DomEvent('error', { bubbles: false }));
  assert.equal(colImg.classList.contains('cover-warming'), true);

  await h.advanceTime(600);
  assert.equal(probeCounts.get('/api/v1/collections/col-1/thumbnail'), 1);
  await h.advanceTime(999);
  assert.equal(probeCounts.get('/api/v1/collections/col-1/thumbnail'), 1, 'second backoff must wait 1000ms');
  await h.advanceTime(1);
  assert.equal(probeCounts.get('/api/v1/collections/col-1/thumbnail'), 2);
  assert.match(colImg.src, /^blob:http:\/\/127\.0\.0\.1:25600\/mock-blob-/);
  assert.equal(h.objectUrls.size, 1);

  colImg.dispatchEvent(new DomEvent('load', { bubbles: false }));
  assert.equal(colImg.classList.contains('cover-warming'), false);
  assert.equal(h.objectUrls.size, 0, 'loading warmed blob must revoke object URL');
  assert.equal(h.revokedObjectUrls.length, 1);

  // 2. /collections/col-1 detail header cover also uses coverThumbURL
  await h.navigateTo('/collections/col-1');
  assert.equal(
    h.assertNodePresent('.org-header-cover img').getAttribute('src'),
    `/api/v1/collections/col-1/thumbnail?u=u-org&v=${ver}&defer=1&placeholder=1`,
  );

  // 3. /readlists grid image warms 503 -> 200 and revokes blob URL cleanly even if navigated away before load
  await h.navigateTo('/readlists');
  const rlImg = h.assertNodePresent('#page-content .poster-thumb img');
  assert.equal(rlImg.getAttribute('src'), `/api/v1/readlists/rl-1/thumbnail?u=u-org&v=${ver}&defer=1&placeholder=1`);

  rlImg.dispatchEvent(new DomEvent('error', { bubbles: false }));
  await h.advanceTime(600);
  assert.equal(probeCounts.get('/api/v1/readlists/rl-1/thumbnail'), 1);
  await h.advanceTime(1000);
  assert.equal(probeCounts.get('/api/v1/readlists/rl-1/thumbnail'), 2);
  assert.match(rlImg.src, /^blob:http:\/\/127\.0\.0\.1:25600\/mock-blob-/);
  assert.equal(h.objectUrls.size, 1);

  // Navigating away to /readlists/rl-1 before img load fires must still revoke blob URL (zero leak!)
  await h.navigateTo('/readlists/rl-1');
  assert.equal(h.objectUrls.size, 0, 'route abort must revoke active blob object URL');
  assert.equal(h.revokedObjectUrls.length, 2);
  assert.equal(
    h.assertNodePresent('.org-header-cover img').getAttribute('src'),
    `/api/v1/readlists/rl-1/thumbnail?u=u-org&v=${ver}&defer=1&placeholder=1`,
  );

  for (const u of seenUrls) {
    assert.equal(u.includes('_r='), false, `unexpected _r= in ${u}`);
    assert.match(u, /^http:\/\/127\.0\.0\.1:25600\/api\/v1\/(collections|readlists)\/[^/]+\/thumbnail\?u=u-org&v=\d+&defer=1&placeholder=1$/);
  }
});

// ---------------------------------------------------------------------------
// 32. Series detail in cover mode preserves mounted <img> nodes on maintOnly=1 resolve & zero detached new Image()
// ---------------------------------------------------------------------------
test('series detail in cover mode preserves mounted cover <img> nodes when async maintOnly=1 resolves and instantiates zero detached Image preloads', async (t) => {
  const maintDeferred = createDeferred();
  let detachedImageConstructs = 0;

  const h = await bootSpaHarness({
    pathname: '/series/ser-cover',
    localStorage: { 'fk115_display.u-admin.seriesBooksView': 'cover' },
    onApi: withApiDefaults((req) => {
      if (req.pathname === '/api/v1/client-settings/user/list') return { 'webui.series.booksView': { value: 'cover' } };
      if (req.pathname === '/admin/api/series/ser-cover/detail') {
        if (req.searchParams.get('maintOnly') === '1') return maintDeferred.promise;
        const d = makeSeriesFixture('ser-cover', 2);
        delete d.indexSummary;
        return d;
      }
      return undefined;
    }),
  });
  t.after(() => h.dispose());

  // Instrument window.Image to ensure zero detached `new Image()` preloads occur
  const OrigImage = h.window.Image;
  h.window.Image = class TrackedImage extends OrigImage {
    constructor() {
      super();
      detachedImageConstructs += 1;
    }
  };

  const initialImgs = h.document.querySelectorAll('#series-books-body img');
  assert.equal(initialImgs.length, 2);

  // Open maintenance panel and resolve async maintOnly=1 with bookMaint payload
  const maintPanel = h.assertNodePresent('#series-maint-panel');
  maintPanel.open = true;
  maintPanel.dispatchEvent(new DomEvent('toggle', { bubbles: false }));
  await h.flushMicrotasks();

  maintDeferred.resolve({
    indexSummary: '已有 2 卷索引',
    coverSummary: '已缓存',
    downloadStat: '尚无统计',
    bookMaint: {
      'ser-cover-b1': { indexStatus: '索引：20 页', downloadStat: '5 MB/s' },
    },
  });
  await h.settle();

  const currentImgs = h.document.querySelectorAll('#series-books-body img');
  assert.equal(currentImgs.length, 2);
  assert.equal(currentImgs[0], initialImgs[0], 'cover mode must NOT destroy/recreate cover <img> node #1 on maintOnly=1');
  assert.equal(currentImgs[1], initialImgs[1], 'cover mode must NOT destroy/recreate cover <img> node #2 on maintOnly=1');
  assert.match(h.assertNodePresent('#series-maint-stats').innerHTML, /已有 2 卷索引/);
  assert.equal(detachedImageConstructs, 0, 'series detail must not create detached new Image() preloads');
});

// ---------------------------------------------------------------------------
// 33. Centralized schedulePoll/stopPolling prevents visibilitychange double-fire & rejects stale routeSeq
// ---------------------------------------------------------------------------
test('centralized schedulePoll/stopPolling prevents visibilitychange double-fire and rejects stale routeSeq', async (t) => {
  const h = await bootSpaHarness({
    pathname: '/libraries',
    onApi: withApiDefaults(),
  });
  t.after(() => h.dispose());

  const seq1 = h.MA.state.routeSeq;

  // 1. In-flight poll must NOT be double-fired by visibilitychange
  let inFlightCalls = 0;
  const gate = createDeferred();
  h.MA.core.schedulePoll(async () => {
    inFlightCalls += 1;
    await gate.promise;
  }, 1000, seq1);

  await h.advanceTime(1000);
  assert.equal(inFlightCalls, 1);
  assert.equal(h.MA.state.pollInFlight, true);

  h.document.dispatchEvent(new DomEvent('visibilitychange', { bubbles: false }));
  await h.flushMicrotasks();
  assert.equal(inFlightCalls, 1, 'visibilitychange must NOT re-enter while pollInFlight is true');

  gate.resolve();
  await h.settle();
  assert.equal(h.MA.state.pollInFlight, false);

  // 2. After route advances to seq2, stale seq1 calls to stopPolling/schedulePoll are ignored
  await h.navigateTo('/collections');
  const seq2 = h.MA.state.routeSeq;
  assert.ok(seq2 > seq1);

  let newRoutePollRan = 0;
  let zombieRan = 0;
  h.MA.core.schedulePoll(() => { newRoutePollRan += 1; }, 2000, seq2);

  h.MA.core.stopPolling(seq1);
  assert.notEqual(h.MA.state.pollFn, null, 'stale stopPolling(seq1) must NOT cancel seq2 poll');

  h.MA.core.schedulePoll(() => { zombieRan += 1; }, 500, seq1);
  await h.advanceTime(500);
  assert.equal(zombieRan, 0, 'stale schedulePoll(..., seq1) must NOT schedule zombie timer');

  await h.advanceTime(1500);
  assert.equal(newRoutePollRan, 1);
  assert.equal(zombieRan, 0);
});

// ---------------------------------------------------------------------------
// 34. webui.ui.coverFit syncs <html data-cover-fit="contain"> & /account control
// ---------------------------------------------------------------------------
test('webui.ui.coverFit controls <html data-cover-fit="contain"> across sync, save, and reset', async (t) => {
  const prefsDeferred = createDeferred();

  const h = createSpaHarness({
    pathname: '/account',
    auth: { claimed: true, authenticated: true, userId: 'u-w2b', username: 'w2b', role: 'user', isAdmin: false },
    onApi: withApiDefaults((req) => {
      if (req.pathname === '/api/v1/client-settings/user/list') return prefsDeferred.promise;
      if (req.pathname === '/api/v1/client-settings/user' && req.method === 'PATCH') return mockResponse(204, null);
      if (req.pathname === '/admin/api/me') return makeAccountMePayload({ user: { id: 'u-w2b', username: 'w2b', role: 'user' } });
      return undefined;
    }),
  });
  t.after(() => h.dispose());

  // Wait for /account DOM to render before remote prefs resolve
  await h.flushMicrotasks();
  assert.equal(h.MA.core.DISPLAY_PREFS.coverFit.key, 'webui.ui.coverFit');
  assert.equal(h.MA.core.displayPref('coverFit'), 'cover');
  assert.equal(h.document.documentElement.dataset.coverFit, undefined);
  const coverSelect = h.assertNodePresent('#disp-pref-coverFit');
  assert.equal(coverSelect.value, 'cover');

  // Remote sync applies contain immediately and updates /account select
  prefsDeferred.resolve({ 'webui.ui.coverFit': { value: 'contain' } });
  await h.settle();
  assert.equal(h.MA.core.displayPref('coverFit'), 'contain');
  assert.equal(h.document.documentElement.dataset.coverFit, 'contain');
  assert.equal(coverSelect.value, 'contain');

  // Changing back to cover persists PATCH, removes data-cover-fit, and emits label toast
  await h.change('#disp-pref-coverFit', 'cover');
  const patch = h.requests.filter((r) => r.pathname === '/api/v1/client-settings/user' && r.method === 'PATCH').at(-1);
  assert.deepEqual(patch.body, { 'webui.ui.coverFit': { value: 'cover' } });
  assert.equal(h.document.documentElement.dataset.coverFit, undefined);
  assert.equal(h.toastHistory.at(-1).text, '已保存显示偏好：裁剪铺满');

  // Saving contain sets dataset.coverFit and emits label toast
  await h.change('#disp-pref-coverFit', 'contain');
  assert.equal(h.document.documentElement.dataset.coverFit, 'contain');
  assert.equal(h.toastHistory.at(-1).text, '已保存显示偏好：完整显示不裁切');

  // resetDisplayPrefs clears dataset.coverFit
  h.MA.core.resetDisplayPrefs();
  assert.equal(h.document.documentElement.dataset.coverFit, undefined);
});

// ---------------------------------------------------------------------------
// 35. coverThumbURL versioning, auto-bump on account/showNsfw switch, 404 & exhausted 503 fallback
// ---------------------------------------------------------------------------
test('coverThumbURL scopes u/v/defer/placeholder, auto-bumps on account or showNsfw change, and marks 404/exhausted covers cover-empty with zero refetch', async (t) => {
  const fetchCalls = [];
  let authPayload = {
    claimed: true,
    authenticated: true,
    userId: 'u-reader',
    username: 'reader',
    role: 'user',
    isAdmin: false,
    allowNsfw: true,
    showNsfw: false,
  };

  const h = await bootSpaHarness({
    pathname: '/libraries',
    auth: authPayload,
    onApi: withApiDefaults((req) => {
      if (req.pathname === '/admin/api/auth/status') return authPayload;
      if (req.pathname === '/api/v1/libraries') return [{ id: 'lib-1', name: '主库', providerType: 'local' }];
      if (req.pathname === '/api/v1/series') {
        return {
          content: [
            { id: 'missing-1', name: 'Missing', libraryId: 'lib-1', booksCount: 1, metadata: { title: 'Missing' } },
            { id: 'exhaust-1', name: 'Exhaust', libraryId: 'lib-1', booksCount: 1, metadata: { title: 'Exhaust' } },
          ],
          totalElements: 2,
          totalPages: 1,
          number: 0,
          empty: false,
          last: true,
        };
      }
      if (req.pathname === '/api/v1/series/missing-1/thumbnail') {
        fetchCalls.push(req.url);
        return mockResponse(404, null);
      }
      if (req.pathname === '/api/v1/series/exhaust-1/thumbnail') {
        fetchCalls.push(req.url);
        return mockResponse(503, null);
      }
      return undefined;
    }),
  });
  t.after(() => h.dispose());

  const v1 = h.MA.state.coverVer;
  assert.ok(v1 > 0);
  for (const type of ['series', 'books', 'collections', 'readlists']) {
    assert.equal(
      h.MA.shelf.coverThumbURL(type, 'item-1'),
      `/api/v1/${type}/item-1/thumbnail?u=u-reader&v=${v1}&defer=1&placeholder=1`,
    );
  }

  // 1. 404 permanent missing cover -> single probe, adds cover-empty, does NOT mutate img.src
  const imgs = h.document.querySelectorAll('#library-cards .poster-thumb img');
  assert.equal(imgs.length, 2);
  const img404 = imgs[0];
  const origSrc = img404.src;
  img404.dispatchEvent(new DomEvent('error', { bubbles: false }));
  await h.advanceTime(600);

  assert.equal(fetchCalls.length, 1);
  assert.equal(img404.src, origSrc, '404 fallback must NOT strip defer or rewrite img.src');
  assert.equal(img404.classList.contains('cover-empty'), true, '404 fallback must mark img.cover-empty');
  assert.equal(img404.classList.contains('cover-warming'), false);

  // Duplicate error on same failed src schedules zero timers and zero fetches
  img404.dispatchEvent(new DomEvent('error', { bubbles: false }));
  await h.advanceTime(10000);
  assert.equal(fetchCalls.length, 1);

  // Subsequent successful load removes cover-empty
  img404.dispatchEvent(new DomEvent('load', { bubbles: false }));
  assert.equal(img404.classList.contains('cover-empty'), false);

  // 2. Exhausted 503 retries across all 6 delays [600, 1000, 1600, 2500, 3500, 5000] -> falls back to cover-empty
  const imgExhaust = imgs[1];
  const callsBeforeExhaust = fetchCalls.length;
  imgExhaust.dispatchEvent(new DomEvent('error', { bubbles: false }));
  for (const delay of [600, 1000, 1600, 2500, 3500, 5000]) {
    await h.advanceTime(delay);
  }
  assert.equal(fetchCalls.length - callsBeforeExhaust, 6, 'exhausted 503 warmer must stop after 6 probes');
  assert.equal(imgExhaust.classList.contains('cover-empty'), true);
  assert.equal(imgExhaust.classList.contains('cover-warming'), false);
  assert.equal(imgExhaust.closest('.poster-thumb').classList.contains('cover-warming-frame'), false);
  await h.advanceTime(10000);
  assert.equal(fetchCalls.length - callsBeforeExhaust, 6, 'no 7th probe after exhaustion');

  // 3. Toggling showNsfw automatically bumps coverVer via router
  authPayload = { ...authPayload, showNsfw: true };
  await h.MA.core.route({ reuseAuth: false });
  await h.settle();
  const v2 = h.MA.state.coverVer;
  assert.ok(v2 > v1, 'showNsfw change must automatically bump coverVer');
  assert.equal(h.localStorage.getItem('fk115_cover_nsfw_u-reader'), 'true');

  // 4. Switching account automatically bumps coverVer (both for a new user with elapsed time and returning to a previous user at same tick)
  h.localStorage.setItem('fk115_cover_ver_u-second', String(v2));
  authPayload = { ...authPayload, userId: 'u-second', username: 'second', showNsfw: false };
  await h.MA.core.route({ reuseAuth: false });
  await h.settle();
  const v3 = h.MA.state.coverVer;
  assert.ok(v3 > v2, 'switching account must automatically bump coverVer');
  assert.equal(h.localStorage.getItem('fk115_cover_user_id'), 'u-second');
  assert.equal(
    h.MA.shelf.coverThumbURL('series', 'item-1'),
    `/api/v1/series/item-1/thumbnail?u=u-second&v=${v3}&defer=1&placeholder=1`,
  );
});

// ---------------------------------------------------------------------------
// 36. Detail retained restore banner: admin full restore vs non-admin self-progress restore
// ---------------------------------------------------------------------------
test('detail retained restore banner differentiates admin full restore vs non-admin self-progress restore', async (t) => {
  // 1. Admin on series detail sees "恢复数据记录", POSTs with X-FK115-User-Id, bumps coverVer, reloads detail
  const hAdm = await bootSpaHarness({
    pathname: '/series/0000000000SN1',
    auth: { claimed: true, authenticated: true, userId: 'admin', username: 'admin', role: 'admin', isAdmin: true },
    onApi: withApiDefaults((req) => {
      if (req.pathname === '/admin/api/series/0000000000SN1/detail') return makeSeriesFixture('0000000000SN1', 1);
      if (req.pathname === '/api/v1/series/0000000000SN1/retained-matches') {
        return {
          isAdmin: true,
          canRestore: true,
          hasManualMeta: true,
          hasCustomCover: true,
          progressUserCount: 2,
          collectionCount: 1,
          records: [{ id: 'ret_1' }],
        };
      }
      if (req.pathname === '/api/v1/series/0000000000SN1/retained-restore' && req.method === 'POST') {
        return { restoredCount: 1, progressRestored: 1 };
      }
      return undefined;
    }),
  });
  t.after(() => hAdm.dispose());

  const admBanner = hAdm.assertNodePresent('#series-retained-banner');
  assert.ok(admBanner.innerHTML.includes('恢复数据记录'));
  assert.ok(admBanner.innerHTML.includes('手工元数据'));

  const admCoverBefore = hAdm.MA.state.coverVer;
  const admDetailBefore = hAdm.requests.filter((r) => r.pathname === '/admin/api/series/0000000000SN1/detail').length;
  await hAdm.click('#detail-retained-restore-btn');

  const admPost = hAdm.requests.find((r) => r.pathname === '/api/v1/series/0000000000SN1/retained-restore' && r.method === 'POST');
  assert.ok(admPost, 'expected admin POST retained-restore');
  assert.equal(admPost.getHeader('X-FK115-User-Id'), 'admin');
  assert.ok(hAdm.MA.state.coverVer > admCoverBefore, 'admin restore must bump coverVer');
  assert.equal(
    hAdm.requests.filter((r) => r.pathname === '/admin/api/series/0000000000SN1/detail').length,
    admDetailBefore + 1,
    'admin restore must silently reload series detail',
  );

  // 2. Non-admin with own progress on book detail sees ONLY "恢复我的阅读进度" and does NOT bump coverVer
  const hBob = await bootSpaHarness({
    pathname: '/book/0000000000BN1',
    auth: { claimed: true, authenticated: true, userId: 'u-bob', username: 'bob', role: 'user', isAdmin: false },
    onApi: withApiDefaults((req) => {
      if (req.pathname === '/admin/api/books/0000000000BN1/detail') return makeBookDetailFixture('0000000000BN1', '0000000000SN1');
      if (req.pathname === '/api/v1/books/0000000000BN1/retained-matches') {
        return {
          isAdmin: false,
          canRestore: false,
          canRestoreOwnProgress: true,
          records: [{ id: 'ret_2', targetBookName: 'Vol01.cbz', page: 33, completed: false }],
        };
      }
      if (req.pathname === '/api/v1/books/0000000000BN1/retained-restore' && req.method === 'POST') {
        return { restoredCount: 1, progressRestored: 1 };
      }
      return undefined;
    }),
  });
  t.after(() => hBob.dispose());

  const bobBanner = hBob.assertNodePresent('#book-retained-banner');
  assert.ok(bobBanner.innerHTML.includes('恢复我的阅读进度'));
  assert.equal(bobBanner.innerHTML.includes('恢复数据记录'), false);

  const bobCoverBefore = hBob.MA.state.coverVer;
  const bobDetailBefore = hBob.requests.filter((r) => r.pathname === '/admin/api/books/0000000000BN1/detail').length;
  await hBob.click('#detail-retained-restore-btn');

  const bobPost = hBob.requests.find((r) => r.pathname === '/api/v1/books/0000000000BN1/retained-restore' && r.method === 'POST');
  assert.ok(bobPost, 'expected non-admin POST retained-restore');
  assert.equal(bobPost.getHeader('X-FK115-User-Id'), 'u-bob');
  assert.equal(hBob.MA.state.coverVer, bobCoverBefore, 'non-admin self-progress restore must not bump cover version');
  assert.equal(
    hBob.requests.filter((r) => r.pathname === '/admin/api/books/0000000000BN1/detail').length,
    bobDetailBefore + 1,
    'non-admin restore must silently reload book detail',
  );

  // 3. Non-admin without own progress sees ZERO banner
  const hCarol = await bootSpaHarness({
    pathname: '/series/0000000000SN1',
    auth: { claimed: true, authenticated: true, userId: 'u-carol', username: 'carol', role: 'user', isAdmin: false },
    onApi: withApiDefaults((req) => {
      if (req.pathname === '/admin/api/series/0000000000SN1/detail') return makeSeriesFixture('0000000000SN1', 1);
      if (req.pathname === '/api/v1/series/0000000000SN1/retained-matches') {
        return { isAdmin: false, canRestore: false, canRestoreOwnProgress: false, records: [] };
      }
      return undefined;
    }),
  });
  t.after(() => hCarol.dispose());

  assert.equal(hCarol.assertNodePresent('#series-retained-banner').innerHTML, '');
});

// ---------------------------------------------------------------------------
// 37. Series detail "+ 收藏夹" and Book detail "+ 阅读列表" modals
// ---------------------------------------------------------------------------
test('series detail adds series to collection and book detail adds book to readlist via modals', async (t) => {
  const collections = [{ id: 'col-1', name: '必看合集', seriesIds: ['other-s'] }];
  const readlists = [{ id: 'rl-1', name: '精读清单', bookIds: ['other-b'] }];

  const h = await bootSpaHarness({
    pathname: '/series/ser-org',
    onApi: withApiDefaults((req) => {
      if (req.pathname === '/admin/api/series/ser-org/detail') return makeSeriesFixture('ser-org', 2);
      if (req.pathname === '/admin/api/books/ser-org-b1/detail') return makeBookDetailFixture('ser-org-b1', 'ser-org');
      if (req.pathname === '/api/v1/collections' && req.method === 'GET') return { content: collections };
      if (req.pathname === '/api/v1/collections/col-1' && req.method === 'PATCH') {
        collections[0].seriesIds = req.body.seriesIds;
        return mockResponse(204, null);
      }
      if (req.pathname === '/api/v1/series/ser-org/collections') {
        return collections.filter((c) => c.seriesIds.includes('ser-org'));
      }
      if (req.pathname === '/api/v1/readlists' && req.method === 'GET') return { content: readlists };
      if (req.pathname === '/api/v1/readlists/rl-1' && req.method === 'PATCH') {
        readlists[0].bookIds = req.body.bookIds;
        return mockResponse(204, null);
      }
      if (req.pathname === '/api/v1/books/ser-org-b1/readlists') {
        return readlists.filter((r) => r.bookIds.includes('ser-org-b1'));
      }
      return undefined;
    }),
  });
  t.after(() => h.dispose());

  // 1. Add series to collection via modal
  await h.click('#btn-series-collections');
  await h.change('#modal-root input[data-pick-col="col-1"]', true);
  await h.click('#org-col-pick-save');
  const colPatch = h.requests.find((r) => r.pathname === '/api/v1/collections/col-1' && r.method === 'PATCH');
  assert.ok(colPatch, 'expected PATCH /api/v1/collections/col-1');
  assert.deepEqual(colPatch.body, { seriesIds: ['other-s', 'ser-org'] });
  assert.match(h.assertNodePresent('#series-collections-bar').textContent, /必看合集/);

  // 2. Add book to readlist via modal
  await h.navigateTo('/book/ser-org-b1');
  await h.click('#bk-add-readlist');
  await h.change('#modal-root input[data-pick-rl="rl-1"]', true);
  await h.click('#org-rl-pick-save');
  const rlPatch = h.requests.find((r) => r.pathname === '/api/v1/readlists/rl-1' && r.method === 'PATCH');
  assert.ok(rlPatch, 'expected PATCH /api/v1/readlists/rl-1');
  assert.deepEqual(rlPatch.body, { bookIds: ['other-b', 'ser-org-b1'] });
  assert.match(h.assertNodePresent('#book-readlists-bar').textContent, /精读清单/);
});
