'use strict';

const test = require('node:test');
const assert = require('node:assert/strict');

const { plain, createReaderModuleLoader } = require('./lib/reader-ts-harness.cjs');

const CJK_RE = /[\u3400-\u9fff\uf900-\ufaff]/;

const MOCK_READING_DIRECTION = {
  LTR: 0,
  RTL: 1,
};

const MOCK_READING_MODE = {
  SINGLE_PAGE: 0,
  DOUBLE_PAGE: 1,
  CONTINUOUS_VERTICAL: 2,
  CONTINUOUS_HORIZONTAL: 3,
  WEBTOON: 4,
};

function mockGetPage(pageIndex, pages) {
  const pagesIndex = pages.findIndex(({ primary, secondary }) =>
    [primary.index, secondary?.index].includes(pageIndex),
  );
  const clamped = Math.max(0, Math.min(pagesIndex < 0 ? 0 : pagesIndex, pages.length - 1));
  const page = pages[clamped];
  return { ...page, pagesIndex };
}

function loadPageFavoriteModule({ fetchImpl, userId = 'user-42', incognito = false, bookIdByChapter = {} } = {}) {
  const noopComp = () => null;
  const loader = createReaderModuleLoader({
    fetch: fetchImpl || (async () => new Response('{}', { status: 200 })),
    moduleMocks: {
      react: {
        default: {},
        memo: (c) => c,
        useCallback: (fn) => fn,
        useEffect: () => {},
        useMemo: (fn) => fn(),
        useRef: (init) => ({ current: init }),
        useState: (init) => [typeof init === 'function' ? init() : init, () => {}],
        useSyncExternalStore: (_sub, getSnap) => getSnap(),
      },
      '@mui/material/IconButton': { default: noopComp },
      '@mui/material/Menu': { default: noopComp },
      '@mui/material/MenuItem': { default: noopComp },
      '@mui/material/Snackbar': { default: noopComp },
      '@mui/icons-material/Star': { default: noopComp },
      '@mui/icons-material/StarBorder': { default: noopComp },
      '@/base/components/CustomTooltip.tsx': { CustomTooltip: noopComp },
      '@/features/reader/Reader.types.ts': {
        ReadingDirection: MOCK_READING_DIRECTION,
        ReadingMode: MOCK_READING_MODE,
      },
      '@/features/reader/overlay/progress-bar/ReaderProgressBar.utils.tsx': {
        getPage: mockGetPage,
      },
      '@/features/reader/stores/ReaderStore.ts': {
        useReaderChaptersStore: () => null,
        useReaderPagesStore: () => 0,
        useReaderSettingsStore: () => ({ value: 0 }),
      },
      '@/host/KomgaHostBridge.ts': {
        KomgaHostBridge: {
          currentUserId: userId,
          isIncognito: () => Boolean(incognito),
          getBookIdForChapter: (cid) => bookIdByChapter[cid],
        },
      },
    },
  });

  const controlMod = loader.loadHost('ReaderPageFavoriteControl.tsx');
  const i18nMod = loader.loadHost('ReaderHostI18n.ts');
  return { loader, controlMod, i18nMod };
}

test('resolveVisibleFavoritePages handles single page, RTL/LTR spreads, single cover in double-page mode, webtoon, and clamping', () => {
  const { controlMod } = loadPageFavoriteModule();
  const { resolveVisibleFavoritePages, isVisibleFavoriteActive } = controlMod;

  const spreadPages = [
    { primary: { index: 0 } }, // Single cover (page 1)
    { primary: { index: 1 }, secondary: { index: 2 } }, // Pages 2 & 3
    { primary: { index: 3 }, secondary: { index: 4 } }, // Pages 4 & 5
    { primary: { index: 5 }, secondary: { index: 5 } }, // Degenerate duplicate index
  ];

  // 1. Single page mode
  assert.deepEqual(
    plain(resolveVisibleFavoritePages({
      currentPageIndex: 1,
      pages: spreadPages,
      totalPages: 10,
      readingMode: { value: MOCK_READING_MODE.SINGLE_PAGE },
      readingDirection: { value: MOCK_READING_DIRECTION.RTL },
    })),
    { mode: 'single', pageNumber: 2 },
  );

  // 2. Double-page RTL spread: physical left = higher page (3), physical right = lower page (2)
  const rtlSpread = plain(resolveVisibleFavoritePages({
    currentPageIndex: 1,
    pages: spreadPages,
    totalPages: 10,
    readingMode: { value: MOCK_READING_MODE.DOUBLE_PAGE },
    readingDirection: { value: MOCK_READING_DIRECTION.RTL },
  }));
  assert.deepEqual(rtlSpread, { mode: 'spread', leftPage: 3, rightPage: 2 });

  // Matching secondary index still resolves the same RTL spread
  assert.deepEqual(
    plain(resolveVisibleFavoritePages({
      currentPageIndex: 2,
      pages: spreadPages,
      totalPages: 10,
      readingMode: MOCK_READING_MODE.DOUBLE_PAGE,
      readingDirection: MOCK_READING_DIRECTION.RTL,
    })),
    { mode: 'spread', leftPage: 3, rightPage: 2 },
  );

  // 3. Double-page LTR spread: physical left = lower page (4), physical right = higher page (5)
  assert.deepEqual(
    plain(resolveVisibleFavoritePages({
      currentPageIndex: 3,
      pages: spreadPages,
      totalPages: 10,
      readingMode: { value: MOCK_READING_MODE.DOUBLE_PAGE },
      readingDirection: { value: MOCK_READING_DIRECTION.LTR },
    })),
    { mode: 'spread', leftPage: 4, rightPage: 5 },
  );

  // 4. Double-page mode on lone cover (secondary absent) -> single mode
  assert.deepEqual(
    plain(resolveVisibleFavoritePages({
      currentPageIndex: 0,
      pages: spreadPages,
      totalPages: 10,
      readingMode: MOCK_READING_MODE.DOUBLE_PAGE,
      readingDirection: MOCK_READING_DIRECTION.RTL,
    })),
    { mode: 'single', pageNumber: 1 },
  );

  // 5. Degenerate secondary === primary -> single mode
  assert.deepEqual(
    plain(resolveVisibleFavoritePages({
      currentPageIndex: 5,
      pages: spreadPages,
      totalPages: 10,
      readingMode: MOCK_READING_MODE.DOUBLE_PAGE,
      readingDirection: MOCK_READING_DIRECTION.RTL,
    })),
    { mode: 'single', pageNumber: 6 },
  );

  // 6. Webtoon / Continuous modes always single even if page entry has secondary
  for (const mode of [
    MOCK_READING_MODE.WEBTOON,
    MOCK_READING_MODE.CONTINUOUS_VERTICAL,
    MOCK_READING_MODE.CONTINUOUS_HORIZONTAL,
  ]) {
    assert.deepEqual(
      plain(resolveVisibleFavoritePages({
        currentPageIndex: 1,
        pages: spreadPages,
        totalPages: 10,
        readingMode: { value: mode },
        readingDirection: { value: MOCK_READING_DIRECTION.RTL },
      })),
      { mode: 'single', pageNumber: 2 },
    );
  }

  // 7. Empty pages array + out-of-range clamping
  assert.deepEqual(
    plain(resolveVisibleFavoritePages({
      currentPageIndex: 99,
      pages: [],
      totalPages: 12,
      readingMode: MOCK_READING_MODE.DOUBLE_PAGE,
      readingDirection: MOCK_READING_DIRECTION.RTL,
    })),
    { mode: 'single', pageNumber: 12 },
  );

  // 8. Active highlight helper for single vs spread
  assert.equal(isVisibleFavoriteActive({ mode: 'single', pageNumber: 3 }, new Set([3])), true);
  assert.equal(isVisibleFavoriteActive({ mode: 'single', pageNumber: 3 }, new Set([2])), false);
  assert.equal(isVisibleFavoriteActive({ mode: 'spread', leftPage: 3, rightPage: 2 }, new Set([2])), true);
  assert.equal(isVisibleFavoriteActive({ mode: 'spread', leftPage: 3, rightPage: 2 }, new Set([3])), true);
  assert.equal(isVisibleFavoriteActive({ mode: 'spread', leftPage: 3, rightPage: 2 }, new Set([4])), false);
});

test('PageFavoriteSessionController loads book state, tolerates 404 silently, toggles POST/DELETE with auth headers, and enforces per-page re-entry lock', async () => {
  const requests = [];
  let holdPage5 = null;

  const { controlMod } = loadPageFavoriteModule({
    userId: 'reader-u9',
    fetchImpl: async (url, init = {}) => {
      const headers = new Headers(init.headers || {});
      requests.push({
        url: String(url),
        method: init.method || 'GET',
        credentials: init.credentials,
        uiHeader: headers.get('X-FK115-UI'),
        userHeader: headers.get('X-FK115-User-Id'),
        contentType: headers.get('Content-Type'),
        body: init.body ? JSON.parse(String(init.body)) : null,
      });

      if (String(url) === '/api/v1/books/B1/page-favorites' && (init.method || 'GET') === 'GET') {
        return new Response(
          JSON.stringify({
            bookId: 'B1',
            items: [{ id: 'pf1', pageNumber: 3 }, { id: 'pf2', pageNumber: 8 }],
          }),
          { status: 200, headers: { 'content-type': 'application/json' } },
        );
      }
      if (String(url) === '/api/v1/books/B_LEGACY/page-favorites' && (init.method || 'GET') === 'GET') {
        return new Response(JSON.stringify({ error: 'NOT_FOUND' }), { status: 404 });
      }
      if (String(url) === '/api/v1/books/B1/page-favorites' && init.method === 'POST') {
        const parsed = JSON.parse(String(init.body));
        if (parsed.pageNumber === 5) {
          await new Promise((resolve) => { holdPage5 = resolve; });
        }
        return new Response(JSON.stringify({ id: 'pf-new', pageNumber: parsed.pageNumber }), { status: 201 });
      }
      if (String(url) === '/api/v1/books/B1/page-favorites/3' && init.method === 'DELETE') {
        return new Response(null, { status: 204 });
      }
      return new Response(
        JSON.stringify({ code: 'PAGE_TOO_LARGE', message: '单页图像超过上限' }),
        { status: 413, headers: { 'content-type': 'application/json' } },
      );
    },
  });

  const emitted = [];
  const ctrl = new controlMod.PageFavoriteSessionController({
    onChange: (set) => emitted.push(Array.from(set).sort((a, b) => a - b)),
  });

  // 1. Load book B1 -> populates pages 3 and 8
  const loaded = await ctrl.loadBook('B1');
  assert.deepEqual(Array.from(loaded).sort((a, b) => a - b), [3, 8]);
  assert.equal(requests[0].credentials, 'include');
  assert.equal(requests[0].uiHeader, '1');
  assert.equal(requests[0].userHeader, 'reader-u9');

  // 2. Per-page re-entry lock: concurrent POST on page 5 sends only 1 request while page 6 runs independently
  const p5First = ctrl.togglePage('B1', 5);
  assert.equal(ctrl.isPageBusy('B1', 5), true);
  const p5Dup = await ctrl.togglePage('B1', 5);
  assert.equal(p5Dup.status, 'busy');

  const p6Res = await ctrl.togglePage('B1', 6);
  assert.equal(p6Res.status, 'ok');
  assert.equal(p6Res.favorited, true);
  assert.equal(ctrl.getFavoritedPages().has(6), true);

  holdPage5();
  const p5Res = await p5First;
  assert.equal(p5Res.status, 'ok');
  assert.equal(p5Res.favorited, true);
  assert.equal(ctrl.isPageBusy('B1', 5), false);
  assert.equal(ctrl.getFavoritedPages().has(5), true);

  const postReqs = requests.filter((r) => r.method === 'POST');
  assert.equal(postReqs.length, 2);
  assert.deepEqual(postReqs.map((r) => r.body.pageNumber).sort((a, b) => a - b), [5, 6]);
  for (const r of postReqs) {
    assert.equal(r.credentials, 'include');
    assert.equal(r.uiHeader, '1');
    assert.equal(r.userHeader, 'reader-u9');
    assert.equal(r.contentType, 'application/json');
  }

  // 3. Toggle favorited page 3 -> DELETE /api/v1/books/B1/page-favorites/3
  const delRes = await ctrl.togglePage('B1', 3);
  assert.equal(delRes.status, 'ok');
  assert.equal(delRes.favorited, false);
  assert.equal(ctrl.getFavoritedPages().has(3), false);
  const delReq = requests.find((r) => r.method === 'DELETE');
  assert.equal(delReq.url, '/api/v1/books/B1/page-favorites/3');
  assert.equal(delReq.credentials, 'include');
  assert.equal(delReq.userHeader, 'reader-u9');

  // 4. Error response leaves state intact and surfaces translated error message
  const errRes = await ctrl.togglePage('B_FAIL', 1);
  assert.equal(errRes.status, 'error');
  assert.equal(errRes.favorited, false);
  assert.ok(errRes.message && errRes.message.length > 0);

  // 5. Legacy server returning 404 settles silently to empty set
  const legacySet = await ctrl.loadBook('B_LEGACY');
  assert.deepEqual(Array.from(legacySet), []);
  assert.ok(emitted.length >= 4);
  ctrl.dispose();
});

test('PageFavoriteSessionController aborts superseded book load and ignores stale in-flight toggle after switching books', async () => {
  let abortedLoad1 = false;
  let releaseToggle = null;

  const { controlMod } = loadPageFavoriteModule({
    fetchImpl: async (url, init = {}) => {
      if (String(url) === '/api/v1/books/BOOK_A/page-favorites' && (init.method || 'GET') === 'GET') {
        return new Promise((_resolve, reject) => {
          init.signal.addEventListener('abort', () => {
            abortedLoad1 = true;
            reject(new DOMException('Aborted', 'AbortError'));
          }, { once: true });
        });
      }
      if (String(url) === '/api/v1/books/BOOK_B/page-favorites' && (init.method || 'GET') === 'GET') {
        return new Response(JSON.stringify({ items: [{ pageNumber: 2 }] }), { status: 200 });
      }
      if (String(url) === '/api/v1/books/BOOK_B/page-favorites' && init.method === 'POST') {
        await new Promise((resolve) => { releaseToggle = resolve; });
        return new Response(JSON.stringify({ id: 'pf-b', pageNumber: 9 }), { status: 201 });
      }
      if (String(url) === '/api/v1/books/BOOK_C/page-favorites' && (init.method || 'GET') === 'GET') {
        return new Response(JSON.stringify({ items: [] }), { status: 200 });
      }
      return new Response('{}', { status: 200 });
    },
  });

  const ctrl = new controlMod.PageFavoriteSessionController();
  const loadA = ctrl.loadBook('BOOK_A');
  const loadB = await ctrl.loadBook('BOOK_B');
  await loadA;
  assert.equal(abortedLoad1, true, 'switching book must abort previous GET request');
  assert.deepEqual(Array.from(loadB), [2]);

  // Start toggling page 9 on BOOK_B, then switch to BOOK_C before it settles
  const staleToggle = ctrl.togglePage('BOOK_B', 9);
  await ctrl.loadBook('BOOK_C');
  releaseToggle();
  const res = await staleToggle;
  assert.equal(res.status, 'stale');
  assert.deepEqual(Array.from(ctrl.getFavoritedPages()), [], 'stale toggle must not pollute BOOK_C');
  ctrl.dispose();
});

test('PageFavoriteSessionController preserves early toggle mutation across slow initial GET and suppresses all requests in incognito mode', async () => {
  let resolveSlowGet = null;
  const seenCalls = [];

  const { controlMod } = loadPageFavoriteModule({
    fetchImpl: async (url, init = {}) => {
      seenCalls.push(`${init.method || 'GET'} ${url}`);
      if (String(url) === '/api/v1/books/B_RACE/page-favorites' && (init.method || 'GET') === 'GET') {
        await new Promise((resolve) => { resolveSlowGet = resolve; });
        return new Response(JSON.stringify({ items: [{ pageNumber: 2 }] }), { status: 200 });
      }
      if (String(url) === '/api/v1/books/B_RACE/page-favorites' && init.method === 'POST') {
        const body = JSON.parse(String(init.body));
        return new Response(JSON.stringify({ id: 'pf-race', pageNumber: body.pageNumber }), { status: 201 });
      }
      return new Response('{}', { status: 200 });
    },
  });

  const ctrl = new controlMod.PageFavoriteSessionController();
  const pendingLoad = ctrl.loadBook('B_RACE');
  // User clicks star on page 7 BEFORE slow initial GET returns
  const earlyPost = await ctrl.togglePage('B_RACE', 7);
  assert.equal(earlyPost.status, 'ok');
  assert.equal(earlyPost.favorited, true);
  assert.equal(ctrl.getFavoritedPages().has(7), true);

  // Slow GET now resolves with server snapshot [2] taken before POST(7)
  resolveSlowGet();
  await pendingLoad;
  assert.deepEqual(
    Array.from(ctrl.getFavoritedPages()).sort((a, b) => a - b),
    [2, 7],
    'late initial GET must merge locallyMutatedPages instead of wiping early POST',
  );
  ctrl.dispose();

  // Incognito mode: zero GET/POST/DELETE requests and component renders null
  const incogCalls = [];
  const { controlMod: incogMod } = loadPageFavoriteModule({
    incognito: true,
    bookIdByChapter: { 101: 'B_INCOG' },
    fetchImpl: async (url, init = {}) => {
      incogCalls.push(`${init.method || 'GET'} ${url}`);
      return new Response('{}', { status: 200 });
    },
  });
  const incogCtrl = new incogMod.PageFavoriteSessionController();
  await incogCtrl.loadBook('B_INCOG');
  const incogToggle = await incogCtrl.togglePage('B_INCOG', 3);
  assert.equal(incogToggle.status, 'incognito');
  assert.equal(incogCalls.length, 0, 'incognito mode must issue zero network requests');
  assert.equal(incogMod.ReaderPageFavoriteControl({ variant: 'desktop' }), null);
  incogCtrl.dispose();
});

test('ReaderHostI18n provides complete zh-CN and EN translations for page favorite toolbar and spread menu labels', () => {
  const { i18nMod } = loadPageFavoriteModule();
  const { rt } = i18nMod;

  const cases = [
    ['收藏本页', undefined, 'Favorite Page'],
    ['取消收藏本页', undefined, 'Remove Page Favorite'],
    ['收藏当前双页', undefined, 'Favorite Spread Pages'],
    ['☆ 收藏左页（第 {page} 页）', { page: 4 }, '☆ Favorite Left Page (Page 4)'],
    ['★ 取消左页收藏（第 {page} 页）', { page: 4 }, '★ Unfavorite Left Page (Page 4)'],
    ['☆ 收藏右页（第 {page} 页）', { page: 3 }, '☆ Favorite Right Page (Page 3)'],
    ['★ 取消右页收藏（第 {page} 页）', { page: 3 }, '★ Unfavorite Right Page (Page 3)'],
    ['已收藏第 {page} 页', { page: 7 }, 'Favorited page 7'],
    ['已取消第 {page} 页收藏', { page: 7 }, 'Removed page 7 favorite'],
    ['单页收藏操作失败', undefined, 'Failed to update page favorite'],
  ];

  for (const [key, vars, expectedEn] of cases) {
    const en = rt(key, vars, 'en');
    assert.equal(en, expectedEn);
    assert.equal(CJK_RE.test(en), false, `EN translation leaked CJK for ${key}: ${en}`);
    const zh = rt(key, vars, 'zh-CN');
    assert.ok(zh.length > 0);
  }
});
