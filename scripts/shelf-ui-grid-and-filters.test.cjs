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
