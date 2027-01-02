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
const {
  makeSeriesFixture,
  makeBookDetailFixture,
  withApiDefaults,
  makeAccountMePayload,
  cloneJson,
} = require('./helpers/ui-series-test-helpers.cjs');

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
