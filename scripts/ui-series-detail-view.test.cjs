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
