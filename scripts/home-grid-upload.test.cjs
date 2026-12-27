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
  MockFormData,
} = require('./lib/spa-test-harness.cjs');

const MiB = 1024 * 1024;

// ---------------------------------------------------------------------------
// Shared Fixtures & Helpers
// ---------------------------------------------------------------------------

function makeSeriesList(count, prefix) {
  return Array.from({ length: count }, (_, i) => ({
    id: `${prefix}-${i + 1}`,
    libraryId: 'lib1',
    name: `${prefix} ${i + 1}`,
    booksCount: 10,
    booksUnreadCount: 5,
    booksReadCount: 5,
    metadata: { title: `${prefix} ${i + 1}` },
  }));
}

function makeContinueList(count) {
  return Array.from({ length: count }, (_, i) => ({
    primary: {
      id: `b-${i + 1}`,
      seriesId: `s-${i + 1}`,
      seriesTitle: `Series ${i + 1}`,
      name: `Vol ${i + 1}`,
      media: { pagesCount: 40 },
      readProgress: { page: 5, completed: false },
    },
  }));
}

function makeDisplayPrefsResponse({ continueSize = 8, updatedSize = 18, addedSize = 12 } = {}) {
  return {
    'webui.home.continueSize': { value: String(continueSize) },
    'webui.home.updatedSize': { value: String(updatedSize) },
    'webui.home.addedSize': { value: String(addedSize) },
  };
}

function makeDisplayPrefsStorage(userId, { continueSize = 8, updatedSize = 18, addedSize = 12 } = {}) {
  return {
    [`fk115_display.${userId}.homeContinueSize`]: String(continueSize),
    [`fk115_display.${userId}.homeUpdatedSize`]: String(updatedSize),
    [`fk115_display.${userId}.homeAddedSize`]: String(addedSize),
  };
}

function makeGridComputedStyle(colsRef) {
  return (el) => {
    if (!el || !el.className) return { gridTemplateColumns: 'none', getPropertyValue: () => '' };
    const tokens = String(el.className).split(/\s+/);
    if (tokens.includes('continue-grid') && colsRef.continue != null) {
      const gtc = typeof colsRef.continue === 'string'
        ? colsRef.continue
        : Array(colsRef.continue).fill('300px').join(' ');
      return { gridTemplateColumns: gtc, getPropertyValue: () => '' };
    }
    if (tokens.includes('poster-grid') && colsRef.poster != null) {
      const gtc = typeof colsRef.poster === 'string'
        ? colsRef.poster
        : Array(colsRef.poster).fill('170px').join(' ');
      return { gridTemplateColumns: gtc, getPropertyValue: () => '' };
    }
    return { gridTemplateColumns: 'none', getPropertyValue: () => '' };
  };
}

function makeTrackedFile(name, size, options = {}) {
  const file = new MockFile([], name, { size, ...options });
  file.slice = (start = 0, end = size, contentType = '') => {
    const s = Math.max(0, Math.min(size, Number(start) || 0));
    const e = Math.max(s, Math.min(size, Number(end ?? size)));
    const blob = new MockBlob([], { type: contentType, size: e - s });
    blob._sliceStart = s;
    blob._sliceEnd = e;
    blob._sourceName = name;
    return blob;
  };
  return file;
}

function defaultBangumiOverview(sources = []) {
  return {
    repos: [],
    sources,
    syncs: [],
    archive: { ready: true },
    defaultChain: ['bangumi'],
    libraryChains: {},
    chainCandidates: [{ id: 'bangumi', name: '内置 Bangumi 源', kind: 'bangumi_archive', ready: true, enabled: true }],
  };
}

function defaultBangumiStatus() {
  return {
    totalSeries: 10,
    matchedCount: 5,
    pendingCount: 3,
    unmatchedCount: 2,
    showNsfw: true,
    proxyUrl: '',
    archive: { ready: true, state: 'idle' },
    archiveSource: { source: 'zh_cn', customUrl: '', metaUrl: '' },
    archiveSchedule: { enabled: false, frequency: 'weekly', dayOfWeek: 4, dayOfMonth: 1, timeOfDay: '06:00' },
  };
}

// ===========================================================================
// Part 1: #12 Home Grid Last-Row Alignment (H1A + H2A)
// ===========================================================================

test('#12 home poster alignment fills full rows across cols 2,3,5,7,8 and N 8,12,18,24 in all three library size regimes, plus pre-fetch sizing & alignedGridPageSize', async (t) => {
  const colsRef = { poster: 7, continue: 3 };
  const h = await bootSpaHarness({
    url: '/',
    innerWidth: 1440,
    clearBootLogs: true,
    onApi: (req) => {
      if (req.pathname === '/api/v1/libraries') return [{ id: 'lib1', name: '主库', providerType: 'local' }];
      if (req.pathname === '/admin/api/bookshelf/continue-reading') return { content: [], totalElements: 0 };
      return undefined;
    },
  });
  t.after(() => h.dispose());
  h.window.getComputedStyle = makeGridComputedStyle(colsRef);

  // Public helpers: homeContinueFetchSize & alignedGridPageSize
  assert.equal(h.MA.shelf.homeContinueFetchSize(0), 0);
  assert.equal(h.MA.shelf.homeContinueFetchSize(1), 5);
  assert.equal(h.MA.shelf.homeContinueFetchSize(8), 12);
  assert.equal(h.MA.shelf.homeContinueFetchSize(30), 32);
  assert.equal(h.MA.shelf.alignedGridPageSize(18, 1), 18);
  assert.equal(h.MA.shelf.alignedGridPageSize(18, 7), 21);
  assert.equal(h.MA.shelf.alignedGridPageSize(12, 8), 16);
  assert.equal(h.MA.shelf.alignedGridPageSize(4, 7), 7);

  // Verify real home poster pre-fetch query sizes (Math.min(60, Math.max(n + 10, 12)))
  const fetchCases = [
    { updatedSize: 4, expectedUpdated: 14, addedSize: 12, expectedAdded: 22, continueSize: 4, expectedContinue: 8 },
    { updatedSize: 18, expectedUpdated: 28, addedSize: 36, expectedAdded: 46, continueSize: 24, expectedContinue: 28 },
  ];
  for (const fc of fetchCases) {
    const hFetch = await bootSpaHarness({
      url: '/',
      innerWidth: 1440,
      localStorage: makeDisplayPrefsStorage('u-admin', {
        continueSize: fc.continueSize,
        updatedSize: fc.updatedSize,
        addedSize: fc.addedSize,
      }),
      onApi: (req) => {
        if (req.pathname === '/api/v1/client-settings/user/list') {
          return makeDisplayPrefsResponse({
            continueSize: fc.continueSize,
            updatedSize: fc.updatedSize,
            addedSize: fc.addedSize,
          });
        }
        if (req.pathname === '/api/v1/libraries') return [{ id: 'lib1', name: '主库', providerType: 'local' }];
        if (req.pathname === '/admin/api/bookshelf/continue-reading') return { content: [], totalElements: 0 };
        return undefined;
      },
    });
    try {
      const urls = hFetch.requests.map((r) => `${r.pathname}${r.search}`);
      assert.ok(
        urls.includes(`/api/v1/series?sort=lastModifiedDate,desc&size=${fc.expectedUpdated}`),
        `expected updated pre-fetch size=${fc.expectedUpdated}, got ${urls.join(', ')}`,
      );
      assert.ok(
        urls.includes(`/api/v1/series?sort=createdDate,desc&size=${fc.expectedAdded}`),
        `expected added pre-fetch size=${fc.expectedAdded}, got ${urls.join(', ')}`,
      );
      assert.ok(
        urls.includes(`/admin/api/bookshelf/continue-reading?size=${fc.expectedContinue}&merge_bangumi=0`),
        `expected continue pre-fetch size=${fc.expectedContinue}, got ${urls.join(', ')}`,
      );
    } finally {
      hFetch.dispose();
    }
  }

  // Helper to mount a real poster-grid DOM node and run alignHomeGridElement
  const host = h.document.createElement('div');
  h.document.body.appendChild(host);

  function alignPoster(available, targetSize, cols) {
    colsRef.poster = cols;
    const cardsHTML = Array.from({ length: available }, (_, i) => `<a class="poster-card" data-series-id="s-${i + 1}">S${i + 1}</a>`).join('');
    host.innerHTML = `<div class="poster-grid" data-home-grid="poster" data-home-target="${targetSize}">${cardsHTML}</div>`;
    const grid = h.assertNodePresent('.poster-grid');
    const vis = h.MA.shelf.alignHomeGridElement(grid);
    if (available > 0 && targetSize > 0) {
      const children = Array.from(grid.children);
      const shownCount = children.filter((c) => !c.hidden).length;
      assert.equal(shownCount, vis, `DOM visible card count must equal return value (${available}, ${targetSize}, ${cols})`);
      for (let i = 0; i < children.length; i += 1) {
        assert.equal(children[i].hidden, i >= vis, `card[${i}].hidden mismatch for vis=${vis}`);
      }
    }
    return vis;
  }

  // Zero items / zero target / single column
  assert.equal(alignPoster(0, 18, 7), 0);
  assert.equal(alignPoster(20, 0, 7), 0);
  assert.equal(alignPoster(20, 12, 1), 12);
  assert.equal(alignPoster(5, 12, 1), 5);

  // Explicit spot-checks from spec
  assert.equal(alignPoster(26, 18, 7), 21); // 3x7
  assert.equal(alignPoster(20, 12, 7), 14); // 2x7
  assert.equal(alignPoster(26, 18, 8), 16); // 2x8
  assert.equal(alignPoster(20, 12, 8), 16); // 2x8
  assert.equal(alignPoster(15, 12, 8), 8);  // <16 falls back to 1x8
  assert.equal(alignPoster(3, 18, 7), 3);   // <1 row shows all 3

  const colsList = [2, 3, 5, 7, 8];
  const targets = [8, 12, 18, 24];

  for (const cols of colsList) {
    for (const N of targets) {
      const fetchCap = Math.min(60, Math.max(N + 10, 12));

      // Regime 1: Abundant library (available === fetchSize)
      const abundant = alignPoster(fetchCap, N, cols);
      const nearestIdeal = Math.max(1, Math.round(N / cols)) * cols;
      const expectedAbundant = fetchCap >= nearestIdeal
        ? nearestIdeal
        : Math.max(cols, Math.floor(fetchCap / cols) * cols);
      assert.equal(abundant, expectedAbundant, `abundant mismatch cols=${cols} N=${N}`);
      assert.equal(abundant % cols, 0, `abundant must fill last row completely: cols=${cols} N=${N} got=${abundant}`);

      // Regime 2: Total items strictly between 1 and 2 rows (cols + 1 and 2*cols - 1)
      for (const between of [cols + 1, 2 * cols - 1]) {
        const vis = alignPoster(between, N, cols);
        assert.equal(vis, cols, `between 1..2 rows must trim to 1 full row: cols=${cols} N=${N} avail=${between}`);
        assert.equal(vis % cols, 0);
      }

      // Arbitrary >1 row partial count (2*cols + 1)
      const partial2 = 2 * cols + 1;
      const vis2 = alignPoster(partial2, N, cols);
      assert.ok(vis2 >= cols && vis2 <= partial2);
      assert.equal(vis2 % cols, 0, `>1 row must always be a multiple of cols: cols=${cols} N=${N} avail=${partial2} got=${vis2}`);

      // Regime 3: Total items <= 1 row (1, floor(cols/2), cols) -> show all, never trim to 0
      for (const under of [1, Math.max(1, Math.floor(cols / 2)), cols]) {
        const vis = alignPoster(under, N, cols);
        assert.equal(vis, under, `<=1 row must show all available items: cols=${cols} N=${N} avail=${under}`);
      }
    }
  }
});

test('#12 continue-reading alignment (H1A) never hides books when totalInProgress <= N and aligns when truncated', async (t) => {
  const colsRef = { poster: 7, continue: 3 };
  const h = await bootSpaHarness({
    url: '/',
    innerWidth: 1440,
    clearBootLogs: true,
    onApi: (req) => {
      if (req.pathname === '/api/v1/libraries') return [{ id: 'lib1', name: '主库', providerType: 'local' }];
      if (req.pathname === '/admin/api/bookshelf/continue-reading') return { content: [], totalElements: 0 };
      return undefined;
    },
  });
  t.after(() => h.dispose());
  h.window.getComputedStyle = makeGridComputedStyle(colsRef);

  const host = h.document.createElement('div');
  h.document.body.appendChild(host);

  function alignContinue(available, totalElements, targetSize, cols) {
    colsRef.continue = cols;
    const html = h.MA.shelf.renderHomeContinueHTML(
      { content: makeContinueList(available), totalElements },
      targetSize,
    );
    host.innerHTML = html;
    const grid = host.querySelector('[data-home-grid="continue"]');
    assert.ok(grid, `expected rendered continue-grid for avail=${available}`);
    assert.equal(grid.getAttribute('data-home-target'), String(targetSize));
    assert.equal(grid.getAttribute('data-home-total'), String(Math.max(available, totalElements || 0)));
    const vis = h.MA.shelf.alignHomeGridElement(grid);
    const cards = Array.from(grid.children);
    assert.equal(cards.filter((c) => !c.hidden).length, vis);
    return vis;
  }

  // Not truncated (totalInProgress <= N): always show every in-progress book regardless of cols
  assert.equal(alignContinue(4, 4, 8, 3), 4);
  assert.equal(alignContinue(5, 5, 8, 3), 5);
  assert.equal(alignContinue(7, 7, 8, 4), 7);
  assert.equal(alignContinue(8, 8, 8, 3), 8);
  assert.equal(alignContinue(4, 0, 8, 3), 4); // missing totalElements falls back to available (4 <= 8)
  assert.equal(alignContinue(9, 12, 12, 4), 9); // totalInProgress (12) <= N (12): not truncated, keep all 9

  // Truncated (totalInProgress > N) with cols > 1: align to full rows
  assert.equal(alignContinue(12, 15, 8, 3), 9); // 3x3
  assert.equal(alignContinue(12, 15, 8, 4), 8); // 2x4
  assert.equal(alignContinue(12, 15, 8, 2), 8); // 4x2
  assert.equal(alignContinue(10, 10, 8, 3), 9); // 10 fetched (>8), 3x3
  assert.equal(alignContinue(10, 10, 8, 4), 8); // 10 fetched (>8), 2x4
  assert.equal(alignContinue(9, 15, 12, 4), 8); // truncated (15 > 12) & avail < ideal (12) -> floor(9/4)*4 = 8
  assert.equal(alignContinue(2, 12, 8, 3), 2);  // avail < cols -> keep all 2

  // Truncated with cols === 1 (mobile): respect user cap N
  assert.equal(alignContinue(12, 15, 8, 1), 8);
});

test('#12 grid column measurement prefers computed pixel tracks, falls back to responsive widths, and re-aligns on cardSize change', async (t) => {
  const colsRef = { poster: 7, continue: 3 };
  const h = await bootSpaHarness({
    url: '/',
    innerWidth: 1440,
    clearBootLogs: true,
    onApi: (req) => {
      if (req.pathname === '/api/v1/libraries') return [{ id: 'lib1', name: '主库', providerType: 'local' }];
      if (req.pathname === '/admin/api/bookshelf/continue-reading') return { content: [], totalElements: 0 };
      return undefined;
    },
  });
  t.after(() => h.dispose());
  h.window.getComputedStyle = makeGridComputedStyle(colsRef);

  const host = h.document.createElement('div');
  h.document.body.appendChild(host);

  function buildPosterGrid(cardCount, targetSize, clientWidth) {
    const cardsHTML = Array.from({ length: cardCount }, (_, i) => `<a class="poster-card" data-series-id="p-${i}">P${i}</a>`).join('');
    host.innerHTML = `<div class="poster-grid" data-home-grid="poster" data-home-target="${targetSize}">${cardsHTML}</div>`;
    const grid = host.querySelector('.poster-grid');
    assert.ok(grid, 'expected .poster-grid');
    grid.clientWidth = clientWidth;
    return grid;
  }

  function buildContinueGrid(cardCount, totalElements, targetSize, clientWidth) {
    host.innerHTML = h.MA.shelf.renderHomeContinueHTML(
      { content: makeContinueList(cardCount), totalElements },
      targetSize,
    );
    const grid = host.querySelector('.continue-grid');
    assert.ok(grid, 'expected .continue-grid');
    grid.clientWidth = clientWidth;
    return grid;
  }

  // Computed pixel tracks take priority over clientWidth
  const pComputed = buildPosterGrid(26, 18, 400);
  assert.equal(h.MA.shelf.pageGridColumns(pComputed), 7);
  assert.equal(h.MA.shelf.alignHomeGridElement(pComputed), 21); // 3x7
  const cComputed = buildContinueGrid(12, 15, 8, 400);
  assert.equal(h.MA.shelf.alignHomeGridElement(cComputed), 9); // 3x3

  // Unparsed repeat() falls back to width formulas
  colsRef.poster = 'repeat(auto-fill, minmax(164px, 1fr))';
  colsRef.continue = 'repeat(auto-fill, minmax(290px, 1fr))';

  // Desktop widths (> 780px): poster=(w+16)/180, continue=(w+14)/304
  h.window.innerWidth = 1440;
  assert.equal(h.MA.shelf.pageGridColumns(buildPosterGrid(26, 18, 1404)), Math.floor((1404 + 16) / 180)); // 7
  // continue: floor((1260+14)/304) = 4 cols; 12 avail, total=15, target=8 -> 2x4 = 8
  assert.equal(h.MA.shelf.alignHomeGridElement(buildContinueGrid(12, 15, 8, 1260)), 8);

  // Tablet / narrow breakpoint aligned with @media (max-width: 780px)
  h.window.innerWidth = 780;
  // continue collapses to 1 col -> target N=7 caps at 7
  assert.equal(h.MA.shelf.alignHomeGridElement(buildContinueGrid(12, 15, 7, 756)), 7);
  assert.equal(h.MA.shelf.pageGridColumns(buildPosterGrid(20, 12, 756)), Math.floor((756 + 12) / 144)); // 5
  h.window.innerWidth = 700;
  assert.equal(h.MA.shelf.alignHomeGridElement(buildContinueGrid(12, 15, 7, 676)), 7);
  assert.equal(h.MA.shelf.pageGridColumns(buildPosterGrid(20, 12, 676)), Math.floor((676 + 12) / 144)); // 4

  // Just above breakpoint (781px): continue resumes multi-col: floor((745+14)/304) = 2 cols; target=7 -> round(7/2)*2 = 8
  h.window.innerWidth = 781;
  assert.equal(h.MA.shelf.alignHomeGridElement(buildContinueGrid(12, 15, 7, 745)), 8);

  // Mobile widths (<= 780px)
  h.window.innerWidth = 390;
  assert.equal(h.MA.shelf.alignHomeGridElement(buildContinueGrid(12, 15, 7, 366)), 7); // 1 col
  assert.equal(h.MA.shelf.pageGridColumns(buildPosterGrid(20, 12, 366)), Math.floor((366 + 12) / 144)); // 2
  assert.equal(h.MA.shelf.pageGridColumns(buildPosterGrid(20, 12, 460)), Math.floor((460 + 12) / 144)); // 3

  // Zero clientWidth falls back to window.innerWidth (1080 -> floor((1080+16)/180) = 6 cols)
  h.window.innerWidth = 1080;
  const zeroGrid = buildPosterGrid(26, 18, 0);
  // 6 cols, target=18 -> 3x6 = 18; target=10 -> round(10/6)*6 = 12
  zeroGrid.setAttribute('data-home-target', '10');
  assert.equal(h.MA.shelf.alignHomeGridElement(zeroGrid), 12);

  // Switching cardSize via MA.core.setCardSize immediately re-aligns mounted [data-home-grid="poster"]
  h.window.innerWidth = 1440;
  const liveGrid = buildPosterGrid(30, 18, 1404);
  // standard: floor((1404+16)/180) = 7 cols -> 3x7 = 21
  assert.equal(h.MA.shelf.alignHomeGridElement(liveGrid), 21);
  // compact: minCol=132, gap=16 -> floor((1404+16)/148) = 9 cols -> round(18/9)*9 = 18
  h.MA.core.setCardSize('compact', { silent: true });
  assert.equal(Array.from(liveGrid.children).filter((c) => !c.hidden).length, 18);
  // large: minCol=212, gap=16 -> floor((1404+16)/228) = 6 cols -> round(18/6)*6 = 18; with target=14 -> round(14/6)*6 = 12
  liveGrid.setAttribute('data-home-target', '14');
  h.MA.core.setCardSize('large', { silent: true });
  assert.equal(Array.from(liveGrid.children).filter((c) => !c.hidden).length, 12);
});

test('#12 home skeleton count respects .page-shell max-width/padding on cold start and mounted container, avoiding orphan rows', async (t) => {
  async function measureSkeletonCount({ innerWidth, updatedSize, mountedClientWidth = null }) {
    const pendingSeries = createDeferred();
    const prefs = { continueSize: 0, updatedSize, addedSize: 0 };
    const h = createSpaHarness({
      url: '/',
      innerWidth,
      localStorage: makeDisplayPrefsStorage('u-admin', prefs),
      onApi: (req) => {
        if (req.pathname === '/api/v1/client-settings/user/list') {
          return makeDisplayPrefsResponse(prefs);
        }
        if (req.pathname === '/api/v1/libraries') return [{ id: 'lib1', name: '主库', providerType: 'local' }];
        if (req.pathname === '/api/v1/series') return pendingSeries.promise;
        return undefined;
      },
    });
    t.after(() => h.dispose());

    await h.settle();

    if (mountedClientWidth !== null) {
      // Mounted #page-content with explicit width -> re-run renderHome()
      const pageContent = h.assertNodePresent('#page-content');
      pageContent.clientWidth = mountedClientWidth;
      h.window.innerWidth = innerWidth;
      h.MA.shelf.renderHome();
    }

    const updatedSlot = h.assertNodePresent('#home-updated');
    const count = updatedSlot.querySelectorAll('.poster-card-skeleton').length;
    pendingSeries.resolve({ content: [] });
    await h.settle();
    return count;
  }

  // Cold start (#page-content absent) at 1440px and 1920px: net width = 1440 - 36 = 1404 -> 7 cols (not 8)
  assert.equal(await measureSkeletonCount({ innerWidth: 1440, updatedSize: 18 }), 7);
  assert.equal(await measureSkeletonCount({ innerWidth: 1920, updatedSize: 18 }), 7);

  // Mounted #page-content with clientWidth=1440 & 1920 also caps at 1440 - 36 -> 7 cols
  assert.equal(await measureSkeletonCount({ innerWidth: 1440, updatedSize: 18, mountedClientWidth: 1440 }), 7);
  assert.equal(await measureSkeletonCount({ innerWidth: 1920, updatedSize: 18, mountedClientWidth: 1920 }), 7);

  // 960px - 36px = 924px -> 5 cols; target=8 -> round(8/5)*5 = 10 > 8 -> falls back to floor(8/5)*5 = 5 (no orphan)
  assert.equal(await measureSkeletonCount({ innerWidth: 960, updatedSize: 8 }), 5);
  // n < cols (4 < 5) keeps n = 4
  assert.equal(await measureSkeletonCount({ innerWidth: 960, updatedSize: 4 }), 4);

  // Narrow viewport (<= 780px) subtracts 24px padding: 390 - 24 = 366 -> 2 cols
  assert.equal(await measureSkeletonCount({ innerWidth: 390, updatedSize: 12 }), 8); // 4 full rows
  assert.equal(await measureSkeletonCount({ innerWidth: 390, updatedSize: 5 }), 4);  // round(5/2)*2=6 > 5 -> floor(5/2)*2 = 4
});

test('#12 full / home route pre-fetches candidates, resizes via ResizeObserver without refetching, handles disabled sections, and disconnects on route leave or detach', async (t) => {
  const colsRef = { poster: 7, continue: 3 };
  const continueDef = createDeferred();
  const updatedDef = createDeferred();
  const addedDef = createDeferred();

  const h = createSpaHarness({
    url: '/',
    innerWidth: 1440,
    localStorage: makeDisplayPrefsStorage('u-admin', { continueSize: 8, updatedSize: 18, addedSize: 12 }),
    onApi: (req) => {
      if (req.pathname === '/api/v1/client-settings/user/list') {
        return makeDisplayPrefsResponse({ continueSize: 8, updatedSize: 18, addedSize: 12 });
      }
      if (req.pathname === '/api/v1/libraries') return [{ id: 'lib1', name: '主库', providerType: 'local' }];
      if (req.pathname === '/admin/api/bookshelf/continue-reading') return continueDef.promise;
      if (req.pathname === '/api/v1/series' && req.searchParams.get('sort') === 'lastModifiedDate,desc') {
        return updatedDef.promise;
      }
      if (req.pathname === '/api/v1/series' && req.searchParams.get('sort') === 'createdDate,desc') {
        return addedDef.promise;
      }
      return undefined;
    },
  });
  t.after(() => h.dispose());
  h.window.getComputedStyle = makeGridComputedStyle(colsRef);

  await h.settle();

  // Skeleton aligns to full rows while loading (cols=7 -> 7 skeleton cards)
  const updatedSlotLoading = h.assertNodePresent('#home-updated');
  assert.equal(updatedSlotLoading.querySelectorAll('.poster-card-skeleton').length, 7);

  // Resolve all 3 data feeds
  continueDef.resolve({ content: makeContinueList(12), totalElements: 15 });
  updatedDef.resolve({ content: makeSeriesList(28, 'upd') });
  addedDef.resolve({ content: makeSeriesList(22, 'add') });
  await h.settle();

  // Pre-fetch sizes verified (H2A + #21 card-size headroom)
  const urls = h.requests.map((r) => `${r.pathname}${r.search}`);
  assert.ok(urls.includes('/admin/api/bookshelf/continue-reading?size=12&merge_bangumi=0'));
  assert.ok(urls.includes('/api/v1/series?sort=lastModifiedDate,desc&size=28'));
  assert.ok(urls.includes('/api/v1/series?sort=createdDate,desc&size=22'));
  const initialRequestCount = h.requests.length;

  const visibleOf = (slotId) => {
    const grid = h.assertNodePresent(`#${slotId} [data-home-grid]`);
    return Array.from(grid.children).filter((c) => !c.hidden).length;
  };
  const hiddenOf = (slotId) => {
    const grid = h.assertNodePresent(`#${slotId} [data-home-grid]`);
    return Array.from(grid.children).filter((c) => c.hidden).length;
  };

  // Initial alignment: poster cols=7 -> updated=21/28, added=14/22; continue cols=3 (truncated 15>8) -> 9/12
  assert.equal(visibleOf('home-updated'), 21);
  assert.equal(hiddenOf('home-updated'), 7);
  assert.equal(visibleOf('home-added'), 14);
  assert.equal(hiddenOf('home-added'), 8);
  assert.equal(visibleOf('home-continue'), 9);
  assert.equal(hiddenOf('home-continue'), 3);

  assert.equal(h.resizeObservers.length, 1);
  const ro = h.resizeObservers[0];
  assert.equal(ro.disconnected, false);
  assert.equal(ro.observed.length, 3);

  // Resize window wider: poster cols 7 -> 8, continue cols 3 -> 4 (ZERO refetches)
  colsRef.poster = 8;
  colsRef.continue = 4;
  ro.trigger();
  assert.equal(visibleOf('home-updated'), 16); // 2x8
  assert.equal(visibleOf('home-added'), 16);   // 2x8
  assert.equal(visibleOf('home-continue'), 8); // 2x4
  assert.equal(h.requests.length, initialRequestCount, 'resize must not re-fetch APIs');

  // Resize window narrower: poster cols 8 -> 5, continue cols 4 -> 1 (ZERO refetches)
  colsRef.poster = 5;
  colsRef.continue = 1;
  ro.trigger();
  assert.equal(visibleOf('home-updated'), 20); // 4x5
  assert.equal(visibleOf('home-added'), 10);   // 2x5
  assert.equal(visibleOf('home-continue'), 8); // cols=1 caps at user target N=8
  assert.equal(h.requests.length, initialRequestCount, 'narrow resize must not re-fetch APIs');

  // Clearing a previously observed slot unobserves the stale grid node immediately
  const contSlot = h.assertNodePresent('#home-continue');
  const prevContGrid = h.assertNodePresent('#home-continue [data-home-grid]');
  assert.equal(ro.observed.includes(prevContGrid), true);
  contSlot.innerHTML = '';
  h.MA.shelf.syncHomeSlotGrid(contSlot, h.MA.state.routeSeq);
  assert.equal(ro.observed.includes(prevContGrid), false, 'empty slot must unobserve previous grid');
  assert.equal(ro.observed.length, 2);

  // A slot with an empty grid element (0 cards) also unobserves its previous node
  const addedSlot = h.assertNodePresent('#home-added');
  const prevAddedGrid = h.assertNodePresent('#home-added [data-home-grid]');
  assert.equal(ro.observed.includes(prevAddedGrid), true);
  addedSlot.innerHTML = '<div class="poster-grid" data-home-grid="poster" data-home-target="12"></div>';
  h.MA.shelf.syncHomeSlotGrid(addedSlot, h.MA.state.routeSeq);
  assert.equal(ro.observed.includes(prevAddedGrid), false, 'zero-card slot must unobserve previous grid');
  assert.equal(ro.observed.length, 1);

  // Leaving / disconnects observer immediately on route transition
  await h.navigateTo('/libraries');
  assert.equal(ro.disconnected, true, 'navigating away from / must disconnect home ResizeObserver');

  // Second instance: homeAddedSize=0 hides added section; 4 continue books (<=8) never hide; detaching #home-updated disconnects observer
  const colsRef2 = { poster: 7, continue: 3 };
  const h2 = await bootSpaHarness({
    url: '/',
    innerWidth: 1440,
    localStorage: makeDisplayPrefsStorage('u-admin', { continueSize: 8, updatedSize: 18, addedSize: 0 }),
    onApi: (req) => {
      if (req.pathname === '/api/v1/client-settings/user/list') {
        return makeDisplayPrefsResponse({ continueSize: 8, updatedSize: 18, addedSize: 0 });
      }
      if (req.pathname === '/api/v1/libraries') return [{ id: 'lib1', name: '主库', providerType: 'local' }];
      if (req.pathname === '/admin/api/bookshelf/continue-reading') {
        return { content: makeContinueList(4), totalElements: 4 };
      }
      if (req.pathname === '/api/v1/series' && req.searchParams.get('sort') === 'lastModifiedDate,desc') {
        return { content: makeSeriesList(26, 'u') };
      }
      return undefined;
    },
  });
  t.after(() => h2.dispose());
  h2.window.getComputedStyle = makeGridComputedStyle(colsRef2);
  // Trigger alignment with our custom computedStyle tracks
  const ro2 = h2.resizeObservers[0];
  assert.ok(ro2, 'expected ResizeObserver on h2');
  ro2.trigger();

  assert.equal(
    h2.requests.some((r) => r.pathname === '/api/v1/series' && r.searchParams.get('sort') === 'createdDate,desc'),
    false,
    'homeAddedSize=0 must skip fetching newest added series',
  );
  assert.equal(h2.assertNodePresent('#home-added').innerHTML.trim(), '');
  const contCards2 = Array.from(h2.assertNodePresent('#home-continue [data-home-grid]').children);
  assert.equal(contCards2.filter((c) => !c.hidden).length, 4, '4 in-progress books (<=8) must all remain visible');

  assert.equal(ro2.disconnected, false);
  h2.assertNodePresent('#home-updated').isConnected = false;
  ro2.trigger();
  assert.equal(ro2.disconnected, true, 'detached #home-updated must disconnect observer on callback');

  // Third instance: all 3 display prefs = 0 shows all-disabled empty card and skips all 3 feeds
  const h3 = await bootSpaHarness({
    url: '/',
    innerWidth: 1440,
    localStorage: makeDisplayPrefsStorage('u-admin', { continueSize: 0, updatedSize: 0, addedSize: 0 }),
    onApi: (req) => {
      if (req.pathname === '/api/v1/client-settings/user/list') {
        return makeDisplayPrefsResponse({ continueSize: 0, updatedSize: 0, addedSize: 0 });
      }
      if (req.pathname === '/api/v1/libraries') return [{ id: 'lib1', name: '主库', providerType: 'local' }];
      return undefined;
    },
  });
  t.after(() => h3.dispose());
  assert.equal(h3.requests.some((r) => r.pathname === '/admin/api/bookshelf/continue-reading'), false);
  assert.equal(h3.requests.some((r) => r.pathname === '/api/v1/series'), false);
  assert.match(h3.assertNodePresent('#home-empty').textContent, /首页展示板块已全部关闭/);
});

// ===========================================================================
// Part 2: #6 Chunked Streaming Upload Frontend (C1A)
// ===========================================================================

test('#6 xhrUploadFormData sends credentials + user headers, reports progress, and handles 401, 409 USER_CONTEXT_MISMATCH, user-switch, network error & abort', async (t) => {
  let nextBehavior = 'ok';
  let sessionExpired = false;
  const h = await bootSpaHarness({
    url: '/admin?tab=overview',
    clearBootLogs: true,
    onApi: (req) => {
      if (req.pathname === '/admin/api/auth/status' && sessionExpired) {
        return { claimed: true, authenticated: false, userId: '', username: '' };
      }
      return undefined;
    },
    onXhr: (_rec, xhr) => {
      if (nextBehavior === 'ok') {
        xhr.triggerUploadProgress(5 * MiB, 10 * MiB, true);
        xhr.respond(200, { id: 'ok-1' });
        return;
      }
      if (nextBehavior === '401') {
        sessionExpired = true;
        xhr.respond(401, { message: 'session expired' });
        return;
      }
      if (nextBehavior === '409') {
        xhr.respond(409, { error: 'USER_CONTEXT_MISMATCH' });
        return;
      }
      if (nextBehavior === 'switch') {
        h.MA.state.auth.userId = 'u-other';
        xhr.respond(200, { id: 'stale-user' });
        return;
      }
      if (nextBehavior === 'network') {
        xhr.failNetwork();
        return;
      }
      if (nextBehavior === 'abort') {
        xhr.abort();
      }
    },
  });
  t.after(() => h.dispose());

  // 1. Happy path with progress & headers
  const progressEvents = [];
  const fd = new MockFormData();
  fd.append('file', makeTrackedFile('sample.sqlite', 10 * MiB));
  const okRes = await h.MA.core.xhrUploadFormData('/admin/api/metadata/sources/upload', fd, {
    onProgress: (ev) => progressEvents.push(ev),
  });
  assert.equal(okRes.id, 'ok-1');
  assert.equal(h.xhrRequests.length, 1);
  assert.equal(h.xhrRequests[0].method, 'POST');
  assert.equal(h.xhrRequests[0].withCredentials, true);
  assert.equal(h.xhrRequests[0].headers['X-FK115-UI'], '1');
  assert.equal(h.xhrRequests[0].headers['X-FK115-User-Id'], 'u-admin');
  assert.deepEqual(
    JSON.parse(JSON.stringify(progressEvents)),
    [{ loaded: 5 * MiB, total: 10 * MiB, computable: true, pct: 50 }],
  );

  // 2. Network error & abort
  nextBehavior = 'network';
  await assert.rejects(
    h.MA.core.xhrUploadFormData('/admin/api/metadata/sources/upload', fd),
    { message: '网络错误，上传中断' },
  );
  nextBehavior = 'abort';
  await assert.rejects(
    h.MA.core.xhrUploadFormData('/admin/api/metadata/sources/upload', fd),
    { message: '上传已取消' },
  );

  // 3. 409 USER_CONTEXT_MISMATCH triggers recoverUserContext
  nextBehavior = '409';
  await assert.rejects(
    h.MA.core.xhrUploadFormData('/admin/api/metadata/sources/upload', fd),
    (err) => err.status === 409 && err.code === 'USER_CONTEXT_MISMATCH' && err.recovered === true,
  );
  await h.settle();

  // 4. Mid-flight user switch triggers recoverUserContext
  nextBehavior = 'switch';
  await assert.rejects(
    h.MA.core.xhrUploadFormData('/admin/api/metadata/sources/upload', fd),
    (err) => err.status === 409 && err.code === 'USER_CONTEXT_MISMATCH' && err.recovered === true,
  );
  await h.settle();

  // 5. 401 triggers recoverUnauthorized and redirects to /login
  h.setAuth({ userId: 'u-admin', isAdmin: true, authenticated: true });
  nextBehavior = '401';
  await assert.rejects(
    h.MA.core.xhrUploadFormData('/admin/api/metadata/sources/upload', fd),
    (err) => err.status === 401 && err.recovered === true,
  );
  await h.settle();
  assert.equal(h.window.location.pathname, '/login');
  assert.equal(h.MA.state.auth.authenticated, false);
});

test('#6 metadata upload via real /admin?tab=bangumi modals: <= 20 MiB keeps single multipart POST; > 20 MiB runs init -> parts -> complete with 502 backoff retry', async (t) => {
  const existingSources = [
    {
      id: 'src-komga',
      name: 'Komga Offline',
      kind: 'offline_sqlite',
      schemaFormat: 'komga_sqlite_v1',
      enabled: true,
      ready: true,
      tagDictSourceId: '',
      tagDisplayMode: 'zh',
      autoUpdate: 'manual',
      importCovers: true,
      importCoversAuto: false,
    },
    {
      id: 'dict-zh',
      name: '中文标签词典',
      kind: 'tag_dictionary',
      enabled: true,
      ready: true,
    },
  ];

  // --- Sub-case 1: Small file (exact 20 MiB boundary) in Add Source modal -> single multipart POST ---
  let smallMidStatus = '';
  const hSmall = await bootSpaHarness({
    url: '/admin?tab=bangumi',
    clearBootLogs: true,
    onApi: (req) => {
      if (req.pathname === '/admin/api/bangumi/status') return defaultBangumiStatus();
      if (req.pathname === '/admin/api/libraries') return [];
      if (req.pathname === '/admin/api/bangumi/tracker') return {};
      if (req.pathname === '/admin/api/metadata/overview') return defaultBangumiOverview(existingSources);
      if (req.pathname === '/admin/api/update/status') return { hasUpdate: false };
      return undefined;
    },
    onXhr: (_rec, xhr) => {
      xhr.triggerUploadProgress(10 * MiB, 20 * MiB, true);
      const statusEl = hSmall.document.getElementById('emas-upload-status');
      smallMidStatus = statusEl ? statusEl.textContent : '';
      xhr.respond(200, { id: 'src-1', schemaFormat: 'komga_sqlite_v1' });
    },
  });
  t.after(() => hSmall.dispose());
  assert.equal(hSmall.MA.core.CHUNKED_UPLOAD_THRESHOLD, 20 * MiB);

  await hSmall.click('#extmeta-source-add-btn');
  await hSmall.click('button[data-emas-tab="upload"]');
  await hSmall.input('#emas-name', 'Small DB');
  const smallFileInput = hSmall.assertNodePresent('#emas-upload-file');
  smallFileInput.files = [makeTrackedFile('small.sqlite', 20 * MiB)];
  smallFileInput.dispatchEvent(new DomEvent('change', { bubbles: true }));
  assert.match(hSmall.assertNodePresent('#emas-upload-file-meta').textContent, /small\.sqlite/);

  hSmall.clearLogs();
  await hSmall.click('#emas-upload-btn');

  assert.equal(
    hSmall.requests.some((r) => r.pathname.startsWith('/admin/api/metadata/sources/upload/')),
    false,
    '20 MiB boundary file must NOT call chunked init/complete',
  );
  assert.equal(hSmall.xhrRequests.length, 1);
  assert.equal(hSmall.xhrRequests[0].method, 'POST');
  assert.equal(hSmall.xhrRequests[0].pathname, '/admin/api/metadata/sources/upload');
  assert.equal(hSmall.xhrRequests[0].body.get('name'), 'Small DB');
  assert.equal(hSmall.xhrRequests[0].body.get('kind'), 'offline_sqlite');
  assert.equal(hSmall.xhrRequests[0].body.get('enabled'), 'true');
  assert.equal(hSmall.xhrRequests[0].body.get('file').name, 'small.sqlite');
  assert.match(smallMidStatus, /50%/);
  hSmall.assertNodeAbsent('#modal-backdrop', 'modal must close on upload success');
  assert.ok(hSmall.toastHistory.some((x) => x.kind === 'ok' && /已上传并导入/.test(x.text)));

  // --- Sub-case 2: Large file (45 MiB -> 3 chunks: 20M, 20M, 5M) in Edit Source modal with 502 retry on part 1 ---
  const progressLog = [];
  let part1Attempts = 0;
  let statusAtComplete = '';
  const hLarge = await bootSpaHarness({
    url: '/admin?tab=bangumi',
    clearBootLogs: true,
    onApi: (req) => {
      if (req.pathname === '/admin/api/bangumi/status') return defaultBangumiStatus();
      if (req.pathname === '/admin/api/libraries') return [];
      if (req.pathname === '/admin/api/bangumi/tracker') return {};
      if (req.pathname === '/admin/api/metadata/overview') return defaultBangumiOverview(existingSources);
      if (req.pathname === '/admin/api/update/status') return { hasUpdate: false };
      if (req.pathname === '/admin/api/metadata/sources/upload/init' && req.method === 'POST') {
        return { uploadId: 'up/meta 01', chunkBytes: 20 * MiB };
      }
      if (req.pathname === '/admin/api/metadata/sources/upload/up%2Fmeta%2001/complete' && req.method === 'POST') {
        const statusEl = hLarge.document.getElementById('ems-upload-status');
        statusAtComplete = statusEl ? statusEl.textContent : '';
        return { id: 'src-komga', schemaFormat: 'komga_sqlite_v1' };
      }
      return undefined;
    },
    onXhr: (rec, xhr) => {
      const partIdx = Number(rec.pathname.split('/').pop());
      if (partIdx === 1) {
        part1Attempts += 1;
        if (part1Attempts === 1) {
          xhr.triggerUploadProgress(5 * MiB, rec.body.size, true);
          xhr.respond(502, { message: 'Bad Gateway' });
          return;
        }
      }
      xhr.triggerUploadProgress(Math.floor(rec.body.size / 2), rec.body.size, true);
      const statusEl = hLarge.document.getElementById('ems-upload-status');
      progressLog.push(statusEl ? statusEl.textContent : '');
      xhr.triggerUploadProgress(rec.body.size, rec.body.size, true);
      xhr.respond(200, { ok: true });
    },
  });
  t.after(() => hLarge.dispose());

  await hLarge.click('button[data-extmeta-src-edit="src-komga"]');
  await hLarge.click('button[data-ems-tab="upload"]');
  await hLarge.change('#ems-tag-mode', 'bilingual');
  await hLarge.change('#ems-auto-update', 'weekly');
  await hLarge.change('#ems-import-covers', false);
  const largeFileInput = hLarge.assertNodePresent('#ems-upload-file');
  largeFileInput.files = [makeTrackedFile('huge-komga.sqlite', 45 * MiB)];

  hLarge.clearLogs();
  await hLarge.click('#ems-upload-btn');

  // Part 0 succeeded and Part 1 attempt 1 got 502 -> parked on 600ms virtual retry timer
  assert.equal(hLarge.xhrRequests.length, 2, 'should pause after first 502 before 600ms backoff');
  await hLarge.advanceTime(599);
  assert.equal(hLarge.xhrRequests.length, 2, 'retry must NOT fire before 600ms');
  await hLarge.advanceTime(1);
  await hLarge.settle();

  // Verify init -> part 0 -> part 1 (502) -> part 1 (retry ok) -> part 2 -> complete
  const uploadApiCalls = hLarge.requests.filter((r) => r.pathname.startsWith('/admin/api/metadata/sources/upload'));
  assert.equal(uploadApiCalls.length, 2);
  assert.equal(uploadApiCalls[0].pathname, '/admin/api/metadata/sources/upload/init');
  assert.deepEqual(uploadApiCalls[0].body, {
    filename: 'huge-komga.sqlite',
    totalBytes: 45 * MiB,
    chunkBytes: 20 * MiB,
  });

  assert.equal(hLarge.xhrRequests.length, 4);
  assert.deepEqual(hLarge.xhrRequests.map((x) => `${x.method} ${x.pathname}`), [
    'PUT /admin/api/metadata/sources/upload/up%2Fmeta%2001/parts/0',
    'PUT /admin/api/metadata/sources/upload/up%2Fmeta%2001/parts/1',
    'PUT /admin/api/metadata/sources/upload/up%2Fmeta%2001/parts/1',
    'PUT /admin/api/metadata/sources/upload/up%2Fmeta%2001/parts/2',
  ]);
  assert.deepEqual(hLarge.xhrRequests.map((x) => [x.body._sliceStart, x.body._sliceEnd]), [
    [0, 20 * MiB],
    [20 * MiB, 40 * MiB],
    [20 * MiB, 40 * MiB],
    [40 * MiB, 45 * MiB],
  ]);
  for (const x of hLarge.xhrRequests) {
    assert.equal(x.withCredentials, true);
    assert.equal(x.headers['Content-Type'], 'application/octet-stream');
    assert.equal(x.headers['X-FK115-UI'], '1');
    assert.equal(x.headers['X-FK115-User-Id'], 'u-admin');
  }

  assert.equal(progressLog.length, 3);
  assert.match(progressLog[0], /22%.*分片 1\/3/);
  assert.match(progressLog[1], /67%.*分片 2\/3/);
  assert.match(progressLog[2], /94%.*分片 3\/3/);

  assert.equal(statusAtComplete, '已上传 100%，服务端正在合并校验并建立索引…');
  assert.equal(uploadApiCalls[1].pathname, '/admin/api/metadata/sources/upload/up%2Fmeta%2001/complete');
  assert.deepEqual(uploadApiCalls[1].body, {
    sourceId: 'src-komga',
    kind: 'offline_sqlite',
    enabled: true,
    tagDictSourceId: '',
    tagDisplayMode: 'bilingual',
    autoUpdate: 'weekly',
    importCovers: false,
  });
  hLarge.assertNodeAbsent('#modal-backdrop', 'modal must close after chunked complete');
});

test('#6 chunked upload enforces max 2 retries (600ms, 1500ms), sends best-effort DELETE cleanup, handles 400/network/timeout/429/422/401/409, and aborts cleanly on modal close', async (t) => {
  const existingSources = [
    {
      id: 'src-komga',
      name: 'Komga Offline',
      kind: 'offline_sqlite',
      schemaFormat: 'komga_sqlite_v1',
      enabled: true,
      ready: true,
      tagDictSourceId: '',
      tagDisplayMode: 'zh',
      autoUpdate: 'manual',
      importCovers: true,
      importCoversAuto: false,
    },
  ];

  // --- Case A: Permanent 502 via real edit-source modal (initial + 2 retries at 600ms & 1500ms + best-effort DELETE) ---
  const hPerm = await bootSpaHarness({
    url: '/admin?tab=bangumi',
    clearBootLogs: true,
    onApi: (req) => {
      if (req.pathname === '/admin/api/bangumi/status') return defaultBangumiStatus();
      if (req.pathname === '/admin/api/libraries') return [];
      if (req.pathname === '/admin/api/bangumi/tracker') return {};
      if (req.pathname === '/admin/api/metadata/overview') return defaultBangumiOverview(existingSources);
      if (req.pathname === '/admin/api/update/status') return { hasUpdate: false };
      if (req.pathname === '/admin/api/metadata/sources/upload/init' && req.method === 'POST') {
        return { uploadId: 'up-fail-1', chunkBytes: 20 * MiB };
      }
      if (req.pathname === '/admin/api/metadata/sources/upload/up-fail-1' && req.method === 'DELETE') {
        return Promise.reject(new Error('cleanup network error ignored'));
      }
      return undefined;
    },
    onXhr: (rec, xhr) => {
      const partIdx = Number(rec.pathname.split('/').pop());
      if (partIdx === 0) {
        xhr.respond(200, { ok: true });
        return;
      }
      xhr.respond(502, { message: 'upstream 502' });
    },
  });
  t.after(() => hPerm.dispose());

  await hPerm.click('button[data-extmeta-src-edit="src-komga"]');
  await hPerm.click('button[data-ems-tab="upload"]');
  hPerm.assertNodePresent('#ems-upload-file').files = [makeTrackedFile('broken.sqlite', 45 * MiB)];
  hPerm.clearLogs();
  await hPerm.click('#ems-upload-btn');

  // Part 0 OK + Part 1 attempt 1 (502) -> parked on 600ms delay
  assert.equal(hPerm.xhrRequests.length, 2);
  await hPerm.advanceTime(599);
  assert.equal(hPerm.xhrRequests.length, 2);
  await hPerm.advanceTime(1);
  // Part 1 attempt 2 (502) -> parked on 1500ms delay
  assert.equal(hPerm.xhrRequests.length, 3);
  await hPerm.advanceTime(1499);
  assert.equal(hPerm.xhrRequests.length, 3);
  await hPerm.advanceTime(1);
  await hPerm.settle();

  // Part 0 (1 try) + Part 1 (1 initial + 2 retries = 3 tries) = 4 XHR calls
  assert.equal(hPerm.xhrRequests.length, 4);
  const permUploadApis = hPerm.requests.filter((r) => r.pathname.startsWith('/admin/api/metadata/sources/upload'));
  assert.deepEqual(permUploadApis.map((c) => `${c.method} ${c.pathname}`), [
    'POST /admin/api/metadata/sources/upload/init',
    'DELETE /admin/api/metadata/sources/upload/up-fail-1',
  ]);
  assert.equal(hPerm.assertNodePresent('#ems-upload-btn').disabled, false);
  assert.match(hPerm.assertNodePresent('#ems-upload-status').textContent, /上传失败：upstream 502/);
  const lastToast = hPerm.toastHistory[hPerm.toastHistory.length - 1];
  assert.ok(lastToast, 'expected error toast');
  assert.equal(lastToast.kind, 'error');
  assert.equal(lastToast.text, 'upstream 502');

  // --- Case B: Non-retryable 400 fails immediately without retrying and still sends DELETE ---
  const h400 = await bootSpaHarness({
    url: '/admin?tab=overview',
    clearBootLogs: true,
    onApi: (req) => {
      if (req.pathname.endsWith('/init')) return { uploadId: 'up-400', chunkBytes: 20 * MiB };
      if (req.method === 'DELETE') return mockResponse(204, null);
      return undefined;
    },
    onXhr: (_rec, xhr) => {
      xhr.respond(400, { message: 'bad chunk' });
    },
  });
  t.after(() => h400.dispose());

  await assert.rejects(
    h400.MA.core.uploadFileInChunks({
      baseURL: '/admin/api/metadata/sources/upload',
      file: makeTrackedFile('bad.sqlite', 25 * MiB),
    }),
    { message: 'bad chunk', status: 400 },
  );
  assert.equal(h400.xhrRequests.length, 1);
  assert.equal(h400.pendingTimerCount, 0);
  const del400 = h400.requests[h400.requests.length - 1];
  assert.equal(del400.method, 'DELETE');
  assert.equal(del400.pathname, '/admin/api/metadata/sources/upload/up-400');

  // --- Case C: Network error, timeout, and 429 all retry; server-returned chunkBytes (15 MiB) is honored ---
  let part0Tries = 0;
  let part1Tries = 0;
  const hNet = await bootSpaHarness({
    url: '/admin?tab=overview',
    clearBootLogs: true,
    onApi: (req) => {
      if (req.pathname.endsWith('/init')) return { uploadId: 'up-net', chunkBytes: 15 * MiB };
      if (req.pathname.endsWith('/complete')) return { id: 'ok' };
      return undefined;
    },
    onXhr: (rec, xhr) => {
      const partIdx = Number(rec.pathname.split('/').pop());
      if (partIdx === 0) {
        part0Tries += 1;
        if (part0Tries === 1) { xhr.failNetwork(); return; }
        if (part0Tries === 2) { xhr.failTimeout(); return; }
      }
      if (partIdx === 1) {
        part1Tries += 1;
        if (part1Tries === 1) { xhr.respond(429, {}); return; }
      }
      xhr.respond(200, { ok: true });
    },
  });
  t.after(() => hNet.dispose());

  const netUploadPromise = hNet.MA.core.uploadFileInChunks({
    baseURL: '/admin/api/metadata/sources/upload',
    file: makeTrackedFile('retry.sqlite', 35 * MiB),
  });
  await hNet.flushMicrotasks();
  // Part 0 attempt 1 network error -> 600ms
  assert.equal(hNet.xhrRequests.length, 1);
  await hNet.advanceTime(600);
  // Part 0 attempt 2 timeout -> 1500ms
  assert.equal(hNet.xhrRequests.length, 2);
  await hNet.advanceTime(1500);
  // Part 0 attempt 3 OK -> Part 1 attempt 1 429 -> 600ms
  assert.equal(hNet.xhrRequests.length, 4);
  await hNet.advanceTime(600);
  const resNet = await netUploadPromise;
  assert.equal(resNet.id, 'ok');
  // 35 MiB / 15 MiB = 3 parts: part0 (3 tries) + part1 (2 tries) + part2 (1 try) = 6 XHRs
  assert.equal(hNet.xhrRequests.length, 6);
  const lastChunk = hNet.xhrRequests[hNet.xhrRequests.length - 1].body;
  assert.equal(lastChunk._sliceStart, 30 * MiB);
  assert.equal(lastChunk._sliceEnd, 35 * MiB);
  assert.equal(lastChunk.size, 5 * MiB);

  // --- Case D: Complete 422 failure triggers best-effort DELETE cleanup and propagates error ---
  const hCompFail = await bootSpaHarness({
    url: '/admin?tab=overview',
    clearBootLogs: true,
    onApi: (req) => {
      if (req.pathname.endsWith('/init')) return { uploadId: 'up-comp-err', chunkBytes: 25 * MiB };
      if (req.pathname.endsWith('/complete')) return mockResponse(422, { message: 'invalid sqlite header' });
      if (req.method === 'DELETE') return mockResponse(204, null);
      return undefined;
    },
    onXhr: (_rec, xhr) => { xhr.respond(200, { ok: true }); },
  });
  t.after(() => hCompFail.dispose());

  await assert.rejects(
    hCompFail.MA.core.uploadFileInChunks({
      baseURL: '/admin/api/metadata/sources/upload',
      file: makeTrackedFile('corrupt.sqlite', 25 * MiB),
    }),
    { message: 'invalid sqlite header', status: 422 },
  );
  const delComp = hCompFail.requests[hCompFail.requests.length - 1];
  assert.equal(delComp.method, 'DELETE');
  assert.equal(delComp.pathname, '/admin/api/metadata/sources/upload/up-comp-err');

  // --- Case E: 409 USER_CONTEXT_MISMATCH on chunk PUT recovers without retry or spurious DELETE ---
  const h409 = await bootSpaHarness({
    url: '/admin?tab=overview',
    clearBootLogs: true,
    onApi: (req) => {
      if (req.pathname.endsWith('/init')) return { uploadId: 'up-409', chunkBytes: 25 * MiB };
      return undefined;
    },
    onXhr: (_rec, xhr) => {
      xhr.respond(409, { error: 'USER_CONTEXT_MISMATCH' });
    },
  });
  t.after(() => h409.dispose());

  await assert.rejects(
    h409.MA.core.uploadFileInChunks({
      baseURL: '/admin/api/metadata/sources/upload',
      file: makeTrackedFile('mismatch.sqlite', 25 * MiB),
    }),
    (err) => err.status === 409 && err.code === 'USER_CONTEXT_MISMATCH' && err.recovered === true,
  );
  await h409.settle();
  assert.equal(h409.xhrRequests.length, 1, 'recovered 409 must not retry');
  assert.equal(
    h409.requests.some((r) => r.method === 'DELETE' && r.pathname.includes('up-409')),
    false,
    'recovered auth mismatch error must not send DELETE cleanup',
  );

  // --- Case F: Closing the metadata upload modal mid-upload aborts active XHR, sends DELETE cleanup, and shows no error toast ---
  let activeXhr = null;
  const hAbort = await bootSpaHarness({
    url: '/admin?tab=bangumi',
    clearBootLogs: true,
    onApi: (req) => {
      if (req.pathname === '/admin/api/bangumi/status') return defaultBangumiStatus();
      if (req.pathname === '/admin/api/libraries') return [];
      if (req.pathname === '/admin/api/bangumi/tracker') return {};
      if (req.pathname === '/admin/api/metadata/overview') return defaultBangumiOverview(existingSources);
      if (req.pathname === '/admin/api/update/status') return { hasUpdate: false };
      if (req.pathname === '/admin/api/metadata/sources/upload/init' && req.method === 'POST') {
        return { uploadId: 'up-modal-close', chunkBytes: 20 * MiB };
      }
      if (req.pathname === '/admin/api/metadata/sources/upload/up-modal-close' && req.method === 'DELETE') {
        return mockResponse(204, null);
      }
      return undefined;
    },
    onXhr: (_rec, xhr) => {
      activeXhr = xhr;
      // Leave part 0 in-flight so we can close the modal mid-upload
    },
  });
  t.after(() => hAbort.dispose());

  await hAbort.click('button[data-extmeta-src-edit="src-komga"]');
  await hAbort.click('button[data-ems-tab="upload"]');
  hAbort.assertNodePresent('#ems-upload-file').files = [makeTrackedFile('cancel.sqlite', 45 * MiB)];
  hAbort.clearLogs();
  await hAbort.click('#ems-upload-btn');

  assert.ok(activeXhr, 'expected in-flight part 0 XHR');
  assert.equal(activeXhr.aborted, false);
  // Close modal via real closeModal() so #ems-upload-btn is detached from DOM, then emit upload progress
  hAbort.MA.core.closeModal();
  activeXhr.triggerUploadProgress(2 * MiB, 20 * MiB, true);
  await hAbort.settle();

  assert.equal(activeXhr.aborted, true, 'closing modal must abort active chunk XHR');
  assert.equal(hAbort.xhrRequests.length, 1);
  const abortUploadApis = hAbort.requests.filter((r) => r.pathname.startsWith('/admin/api/metadata/sources/upload'));
  assert.deepEqual(abortUploadApis.map((c) => `${c.method} ${c.pathname}`), [
    'POST /admin/api/metadata/sources/upload/init',
    'DELETE /admin/api/metadata/sources/upload/up-modal-close',
  ]);
  assert.equal(hAbort.toastHistory.length, 0, 'aborting metadata upload on modal close must not show error toast');
});

test('#6 external gallery tag dictionary upload via real /admin?tab=bangumi edit-source modal', async (t) => {
  const gallerySources = [
    {
      id: 'src-gal',
      name: 'Gallery Meta',
      kind: 'offline_sqlite',
      schemaFormat: 'gallery_v1',
      schemaType: 'gallery_v1',
      titleMode: 'zh_clean',
      tagDictSourceId: 'dict-gal',
      enabled: true,
      ready: true,
    },
    {
      id: 'dict-gal',
      name: 'Gallery Tag Dict',
      kind: 'tag_dictionary',
      enabled: true,
      ready: false,
    },
  ];
  let dictReady = false;
  const h = await bootSpaHarness({
    url: '/admin?tab=bangumi',
    clearBootLogs: true,
    onApi: (req) => {
      if (req.pathname === '/admin/api/bangumi/status') return defaultBangumiStatus();
      if (req.pathname === '/admin/api/libraries') return [];
      if (req.pathname === '/admin/api/bangumi/tracker') return {};
      if (req.pathname === '/admin/api/metadata/overview') {
        return defaultBangumiOverview(gallerySources.map((s) => (
          s.id === 'dict-gal'
            ? { ...s, ready: dictReady, lastUpdatedAt: dictReady ? '2026-12-27T04:00:00Z' : '' }
            : s
        )));
      }
      if (req.pathname === '/admin/api/update/status') return { hasUpdate: false };
      if (req.pathname === '/admin/api/metadata/sources/src-gal/tag-dict/upload' && req.method === 'POST') {
        dictReady = true;
        return { id: 'dict-gal', ready: true, enabled: true, lastUpdatedAt: '2026-12-27T04:00:00Z' };
      }
      return undefined;
    },
  });
  t.after(() => h.dispose());

  await h.click('button[data-extmeta-src-edit="src-gal"]');
  const dictFileInput = h.assertNodePresent('#ems-dict-file');
  const dictUploadBtn = h.assertNodePresent('#ems-dict-upload');
  const dictStatus = h.assertNodePresent('#ems-dict-status');

  // Clicking upload without selecting a file shows validation error toast
  h.clearLogs();
  await h.click(dictUploadBtn);
  assert.equal(h.requests.length, 0);
  assert.ok(h.toastHistory.some((x) => x.kind === 'error' && /\.json/.test(x.text)));

  // Selecting a dictionary file submits FormData to tag-dict/upload and updates status
  h.clearLogs();
  dictFileInput.files = [makeTrackedFile('db.text.json.gz', 120000)];
  await h.click(dictUploadBtn);

  const uploadReq = h.requests.find((r) => r.pathname === '/admin/api/metadata/sources/src-gal/tag-dict/upload' && r.method === 'POST');
  assert.ok(uploadReq, 'expected POST tag-dict/upload');
  assert.ok(uploadReq.body instanceof MockFormData);
  assert.equal(uploadReq.body.get('file').name, 'db.text.json.gz');
  assert.match(dictStatus.textContent, /词典已就绪/);
  assert.ok(h.toastHistory.some((x) => x.kind === 'ok' && /词典已上传并生效/.test(x.text)));
});

test('#6 Kobo send (/kobo-send): small EPUB <= 20 MiB uses single POST with progress; large EPUB > 20 MiB uses chunked upload with 502 retry, leave-page DELETE abort, 413 error, and client validation', async (t) => {
  const koboAuth = {
    userId: 'u-kobo',
    username: 'kobo-user',
    role: 'user',
    isAdmin: false,
  };
  const baseKoboList = {
    uploads: [],
    usedBytes: 0,
    quotaBytes: 1024 * MiB,
    maxBookBytes: 300 * MiB,
    devices: [{ id: 'dev-1', name: 'Clara' }],
  };

  // --- 1. Small EPUB (8 MiB) + client validation (non-EPUB & over-quota) ---
  let smallStatusMid = '';
  const hSmall = await bootSpaHarness({
    url: '/kobo-send',
    auth: koboAuth,
    clearBootLogs: true,
    onApi: (req) => {
      if (req.pathname === '/admin/api/kobo-send') return baseKoboList;
      return undefined;
    },
    onXhr: (_rec, xhr) => {
      xhr.triggerUploadProgress(4 * MiB, 8 * MiB, true);
      const st = hSmall.document.querySelector('#kobo-upload-form [role="status"]');
      smallStatusMid = st ? st.textContent : '';
      xhr.respond(201, { id: 'up-small' });
    },
  });
  t.after(() => hSmall.dispose());

  const formSmall = hSmall.assertNodePresent('#kobo-upload-form');
  const fileSmall = formSmall.elements.file;
  const devSelectSmall = formSmall.elements.targetDeviceId;
  assert.ok(fileSmall && devSelectSmall, 'expected kobo upload form controls');

  // Validation: non-EPUB rejected without XHR
  fileSmall.files = [makeTrackedFile('notes.pdf', 2 * MiB)];
  await hSmall.submit(formSmall);
  assert.equal(hSmall.xhrRequests.length, 0);
  assert.ok(hSmall.toastHistory.some((x) => x.kind === 'error' && /\.epub/.test(x.text)));

  // Validation: over maxBookBytes rejected without XHR
  hSmall.clearLogs();
  fileSmall.files = [makeTrackedFile('giant.epub', 350 * MiB)];
  await hSmall.submit(formSmall);
  assert.equal(hSmall.xhrRequests.length, 0);
  assert.ok(hSmall.toastHistory.some((x) => x.kind === 'error' && /上限|配额/.test(x.text)));

  // Small valid EPUB -> single POST /admin/api/kobo-send/upload
  hSmall.clearLogs();
  devSelectSmall.value = 'dev-1';
  fileSmall.files = [makeTrackedFile('short.epub', 8 * MiB)];
  await hSmall.submit(formSmall);

  assert.equal(hSmall.xhrRequests.length, 1);
  assert.equal(hSmall.xhrRequests[0].method, 'POST');
  assert.equal(hSmall.xhrRequests[0].pathname, '/admin/api/kobo-send/upload');
  assert.equal(hSmall.xhrRequests[0].headers['X-FK115-User-Id'], 'u-kobo');
  assert.equal(hSmall.xhrRequests[0].body.get('convertToKepub'), 'true');
  assert.equal(hSmall.xhrRequests[0].body.get('targetDeviceId'), 'dev-1');
  assert.match(smallStatusMid, /50%/);
  assert.equal(hSmall.toastHistory[hSmall.toastHistory.length - 1].text, '上传成功');

  // --- 2. Large EPUB (45 MiB) -> init -> PUT parts 0 / 1 (502 -> 600ms retry) / 2 -> complete ---
  const statusHistory = [];
  let part1Tries = 0;
  let completingStatus = '';
  const hLarge = await bootSpaHarness({
    url: '/kobo-send',
    auth: koboAuth,
    clearBootLogs: true,
    onApi: (req) => {
      if (req.pathname === '/admin/api/kobo-send') return baseKoboList;
      if (req.pathname === '/admin/api/kobo-send/upload/init' && req.method === 'POST') {
        return { uploadId: 'kobo-up-9', chunkBytes: 20 * MiB };
      }
      if (req.pathname === '/admin/api/kobo-send/upload/kobo-up-9/complete' && req.method === 'POST') {
        const st = hLarge.document.querySelector('#kobo-upload-form [role="status"]');
        completingStatus = st ? st.textContent : '';
        return { id: 'book-9' };
      }
      return undefined;
    },
    onXhr: (rec, xhr) => {
      const partIdx = Number(rec.pathname.split('/').pop());
      if (partIdx === 1 && ++part1Tries === 1) {
        xhr.respond(502, {});
        return;
      }
      xhr.triggerUploadProgress(rec.body.size, rec.body.size, true);
      const st = hLarge.document.querySelector('#kobo-upload-form [role="status"]');
      statusHistory.push(st ? st.textContent : '');
      xhr.respond(200, { ok: true });
    },
  });
  t.after(() => hLarge.dispose());

  const formLarge = hLarge.assertNodePresent('#kobo-upload-form');
  formLarge.elements.convertToKepub.checked = false;
  formLarge.elements.targetDeviceId.value = 'dev-1';
  formLarge.elements.file.files = [makeTrackedFile('manga-vol1.epub', 45 * MiB)];
  hLarge.clearLogs();
  await hLarge.submit(formLarge);

  // Parked on 600ms retry timer after Part 1's first 502
  assert.equal(hLarge.xhrRequests.length, 2);
  await hLarge.advanceTime(600);
  await hLarge.settle();

  const koboWrites = hLarge.requests.filter((r) => r.pathname.startsWith('/admin/api/kobo-send/upload'));
  assert.deepEqual(koboWrites.map((c) => `${c.method} ${c.pathname}`), [
    'POST /admin/api/kobo-send/upload/init',
    'POST /admin/api/kobo-send/upload/kobo-up-9/complete',
  ]);
  assert.deepEqual(koboWrites[0].body, {
    filename: 'manga-vol1.epub',
    totalBytes: 45 * MiB,
    chunkBytes: 20 * MiB,
    convertToKepub: false,
    targetDeviceId: 'dev-1',
  });
  assert.deepEqual(koboWrites[1].body, {
    convertToKepub: false,
    targetDeviceId: 'dev-1',
  });
  assert.deepEqual(hLarge.xhrRequests.map((x) => `${x.method} ${x.pathname}`), [
    'PUT /admin/api/kobo-send/upload/kobo-up-9/parts/0',
    'PUT /admin/api/kobo-send/upload/kobo-up-9/parts/1',
    'PUT /admin/api/kobo-send/upload/kobo-up-9/parts/1',
    'PUT /admin/api/kobo-send/upload/kobo-up-9/parts/2',
  ]);
  assert.match(statusHistory[0], /^正在分片上传：44%（/);
  assert.match(statusHistory[1], /^正在分片上传：89%（/);
  assert.equal(completingStatus, '已上传 100%，正在解析转换 EPUB…');
  assert.equal(hLarge.toastHistory[hLarge.toastHistory.length - 1].text, '上传成功');

  // --- 3. Leaving /kobo-send mid-upload (!isCurrent()) aborts and triggers best-effort DELETE ---
  let part0Xhr = null;
  const hLeave = await bootSpaHarness({
    url: '/kobo-send',
    auth: koboAuth,
    clearBootLogs: true,
    onApi: (req) => {
      if (req.pathname === '/admin/api/kobo-send') return baseKoboList;
      if (req.pathname === '/admin/api/kobo-send/upload/init' && req.method === 'POST') {
        return { uploadId: 'kobo-abort-1', chunkBytes: 20 * MiB };
      }
      if (req.pathname === '/admin/api/kobo-send/upload/kobo-abort-1' && req.method === 'DELETE') {
        return mockResponse(204, null);
      }
      if (req.pathname === '/admin/api/me') {
        return { user: { id: 'u-kobo', username: 'kobo-user', role: 'user' }, authorizedLibraries: [] };
      }
      return undefined;
    },
    onXhr: (rec, xhr) => {
      const partIdx = Number(rec.pathname.split('/').pop());
      assert.equal(partIdx, 0, 'part 1 must never start after navigating away');
      part0Xhr = xhr;
      // Hold Part 0 open until we navigate away, then finish Part 0
    },
  });
  t.after(() => hLeave.dispose());

  const formLeave = hLeave.assertNodePresent('#kobo-upload-form');
  formLeave.elements.file.files = [makeTrackedFile('leave.epub', 45 * MiB)];
  hLeave.clearLogs();
  await hLeave.submit(formLeave);

  assert.ok(part0Xhr, 'expected Part 0 XHR in flight');
  // Navigate away from /kobo-send while Part 0 is in flight, then respond to Part 0
  await hLeave.navigateTo('/libraries');
  part0Xhr.respond(200, { ok: true });
  await hLeave.settle();

  assert.equal(hLeave.xhrRequests.length, 1);
  const leaveUploadApis = hLeave.requests.filter((r) => r.pathname.startsWith('/admin/api/kobo-send/upload'));
  assert.deepEqual(leaveUploadApis.map((c) => `${c.method} ${c.pathname}`), [
    'POST /admin/api/kobo-send/upload/init',
    'DELETE /admin/api/kobo-send/upload/kobo-abort-1',
  ]);
  assert.equal(hLeave.toastHistory.length, 0);

  // --- 4. Permanent 413 failure on Kobo chunk upload sends DELETE, displays error & re-enables button ---
  const hFail = await bootSpaHarness({
    url: '/kobo-send',
    auth: koboAuth,
    clearBootLogs: true,
    onApi: (req) => {
      if (req.pathname === '/admin/api/kobo-send') return baseKoboList;
      if (req.pathname === '/admin/api/kobo-send/upload/init' && req.method === 'POST') {
        return { uploadId: 'kobo-err-2', chunkBytes: 20 * MiB };
      }
      if (req.pathname === '/admin/api/kobo-send/upload/kobo-err-2' && req.method === 'DELETE') {
        return mockResponse(204, null);
      }
      return undefined;
    },
    onXhr: (_rec, xhr) => {
      xhr.respond(413, { message: 'Kobo quota exceeded' });
    },
  });
  t.after(() => hFail.dispose());

  const formFail = hFail.assertNodePresent('#kobo-upload-form');
  formFail.elements.file.files = [makeTrackedFile('quota.epub', 45 * MiB)];
  hFail.clearLogs();
  await hFail.submit(formFail);

  assert.equal(hFail.assertNodePresent('#kobo-upload-form [role="status"]').textContent, 'Kobo quota exceeded');
  assert.equal(hFail.assertNodePresent('#kobo-upload-form button[type="submit"]').disabled, false);
  const failDel = hFail.requests[hFail.requests.length - 1];
  assert.equal(failDel.method, 'DELETE');
  assert.equal(failDel.pathname, '/admin/api/kobo-send/upload/kobo-err-2');
});
