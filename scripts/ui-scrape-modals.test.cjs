'use strict';

const test = require('node:test');
const assert = require('node:assert/strict');
const {
  bootSpaHarness,
  mockResponse,
  createDeferred,
  MockFile,
  MockBlob,
  MockFormData,
} = require('./lib/spa-test-harness.cjs');

// ---------------------------------------------------------------------------
// Shared Fixtures & Helpers
// ---------------------------------------------------------------------------

function makeSeriesDetail(seriesId, overrides = {}) {
  const books = overrides.books || [
    {
      id: `${seriesId}-b1`,
      name: 'Vol.01.cbz',
      size: '12 MB',
      sizeBytes: 12 * 1024 * 1024,
      number: 1,
      media: { pagesCount: 24, mediaType: 'application/zip' },
      metadata: { title: '第 1 卷', number: '1', numberSort: 1, authors: [], tags: [], links: [] },
    },
  ];
  return {
    series: {
      id: seriesId,
      libraryId: 'lib-1',
      oneshot: false,
      booksCount: books.length,
      booksReadCount: 0,
      booksInProgressCount: 0,
      metadata: {
        title: `作品 ${seriesId}`,
        status: 'ONGOING',
        publisher: '',
        genres: [],
        tags: [],
        summary: '',
        alternateTitles: [],
      },
      ...(overrides.series || {}),
    },
    rawMeta: {
      coverSource: 'auto',
      bgmSubjectId: 0,
      extSourceId: '',
      extEntryId: '',
      scrapeStatus: '',
      authors: [],
      genres: [],
      tags: [],
      ...(overrides.rawMeta || {}),
    },
    originalName: overrides.originalName || `作品 ${seriesId}`,
    relativePath: overrides.relativePath || `作品 ${seriesId}`,
    totalSize: overrides.totalSize || '12 MB',
    library: {
      id: 'lib-1',
      name: '主书库',
      providerType: 'local',
      oneshotsDirectory: '',
      ...(overrides.library || {}),
    },
    books,
    bookExtras: overrides.bookExtras || {},
    ...overrides,
  };
}

function makeBookDetail(bookId, seriesId, overrides = {}) {
  return {
    book: {
      id: bookId,
      name: 'Volume.cbz',
      size: '10 MB',
      media: { pagesCount: 20, mediaType: 'application/zip' },
      metadata: {
        title: 'Local title',
        number: '1',
        numberSort: 1,
        releaseDate: '',
        isbn: '',
        summary: '',
        authors: [],
        tags: [],
        links: [],
      },
      ...(overrides.book || {}),
    },
    rawBookMeta: {
      coverSource: 'auto',
      bgmSubjectId: 0,
      comicInfoStatus: '',
      ...(overrides.rawBookMeta || {}),
    },
    seriesId,
    seriesTitle: 'Fixture series',
    originalSeries: 'Fixture series',
    seriesBangumiBound: false,
    libraryId: 'lib-1',
    libraryName: '主书库',
    providerType: 'local',
    archiveType: 'CBZ',
    relativePath: 'Fixture series/Volume.cbz',
    indexStatus: '20 页（已建索引）',
    downloadSpeed: '—',
    encrypted: false,
    unlocked: false,
    ...overrides,
  };
}

function withDefaults(customHandler) {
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
    if (p === '/admin/api/bangumi/status') {
      return { totalSeries: 10, matchedCount: 5, pendingCount: 2, unmatchedCount: 3, archive: { ready: true, subjectCount: 100 } };
    }
    if (p === '/admin/api/bangumi/tracker') return {};
    if (p === '/admin/api/bangumi/runs' || p === '/admin/api/metadata/scrape-runs') return [];
    if (p === '/admin/api/metadata/overview') {
      return { recommendedRepoUrl: 'https://example.test/repo.json', repos: [], sources: [], libraryChains: {}, syncs: [], scrapeRuns: [] };
    }
    if (p === '/admin/api/libraries') return [];
    if (p === '/admin/api/update/status') return { currentVersion: 'v4.0.0', hasUpdate: false };
    if (p === '/admin/api/cache') return { entries: {}, seriesThumbnails: {}, bangumiCovers: {} };
    if (p === '/admin/api/settings') return { listenPort: '25600' };
    if (p === '/admin/api/diagnostics') return { status: { eventsCount: 0, totalBytes: 0 }, events: [] };
    if (p === '/admin/api/archive-passwords') return { groups: [], totalPasswords: 0, totalBindings: 0 };
    if (p === '/admin/api/retained-records') return { items: [], total: 0, page: 0, size: 20, matchedCount: 0 };
    if (p === '/admin/api/feedback/status') return { bound: false, portalUrl: 'https://malpha.cc/feedback' };
    return undefined;
  };
}

async function confirmDialog(h) {
  const okBtn = h.assertNodePresent('#confirm-ok-btn', 'expected confirm dialog OK button');
  await h.click(okBtn);
}

function captureAnchorDownloads(h) {
  const downloads = [];
  const onClick = (ev) => {
    const t = ev.target;
    const dlName = t && (t.download || t.getAttribute?.('download') || '');
    if (t && t.tagName === 'A' && dlName) {
      downloads.push({
        href: t.getAttribute('href') || t.href || '',
        download: String(dlName),
      });
    }
  };
  h.document.body.addEventListener('click', onClick);
  return {
    downloads,
    stop: () => h.document.body.removeEventListener('click', onClick),
  };
}

// ---------------------------------------------------------------------------
// 1. Scrape Status Filter, Active Chip & Series Detail Badges (3B UI)
// ---------------------------------------------------------------------------

test('bookshelf #f-scrape filter, scrape_status=ambiguous chip, and series detail badges work without a page banner', async (t) => {
  const details = {
    's-amb': makeSeriesDetail('s-amb', { rawMeta: { scrapeStatus: 'ambiguous' } }),
    's-unmatched': makeSeriesDetail('s-unmatched', { rawMeta: { scrapeStatus: 'unmatched' } }),
    's-none': makeSeriesDetail('s-none', { rawMeta: { scrapeStatus: '' } }),
  };
  const h = await bootSpaHarness({
    url: '/libraries?scrape_status=ambiguous',
    onApi: withDefaults((req) => {
      if (req.pathname === '/api/v1/libraries') {
        return [{ id: 'lib-1', name: '主书库', providerType: 'local', enabled: true }];
      }
      if (req.pathname === '/api/v1/series') {
        return { content: [], totalElements: 0, totalPages: 0, number: 0, empty: true, last: true };
      }
      const m = req.pathname.match(/^\/admin\/api\/series\/([^/]+)\/detail$/);
      if (m && details[m[1]]) return details[m[1]];
      return undefined;
    }),
  });
  t.after(() => h.dispose());

  // 1. #f-scrape select includes ambiguous option and stays selected
  const scrapeSelect = h.assertNodePresent('#f-scrape');
  assert.equal(scrapeSelect.value, 'ambiguous');
  const ambOpt = scrapeSelect.options.find((o) => o.value === 'ambiguous');
  assert.ok(ambOpt, '#f-scrape must include option value="ambiguous"');
  assert.equal(ambOpt.textContent.trim(), '同名待确认');

  // 2. Active filter chip maps scrape_status=ambiguous -> 同名待确认
  const chip = h.assertNodePresent('button[data-filter-clear="scrape_status"]');
  assert.match(chip.textContent, /同名待确认/);

  // 3. Series API request forwards scrape_status=ambiguous
  const seriesReq = h.requests.find((r) => r.pathname === '/api/v1/series');
  assert.ok(seriesReq, 'expected GET /api/v1/series');
  assert.equal(seriesReq.searchParams.get('scrape_status'), 'ambiguous');

  // 4. Series detail badge displays 同名待确认 without adding a prominent page banner
  await h.navigateTo('/series/s-amb');
  const ambBadges = h.assertNodePresent('.detail-badges');
  assert.match(ambBadges.textContent, /同名待确认/);
  h.assertNodeAbsent('.extmeta-warn-banner');
  h.assertNodeAbsent('.retained-restore-banner');

  // 5. Unmatched and untouched badges render exact copy
  await h.navigateTo('/series/s-unmatched');
  assert.match(h.assertNodePresent('.detail-badges').textContent, /元数据未命中/);

  await h.navigateTo('/series/s-none');
  assert.match(h.assertNodePresent('.detail-badges').textContent, /尚未匹配元数据/);
});

// ---------------------------------------------------------------------------
// 2. Series Bangumi & External Metadata Match Modal (`openBangumiMatchModal`)
// ---------------------------------------------------------------------------

test('openBangumiMatchModal renders saved scrapeCandidates with zero search requests, supports manual search + Enter, and binds Bangumi subject', async (t) => {
  const detail = makeSeriesDetail('s_amb_1', {
    originalName: '星海奇谭',
    metadataSources: [],
    rawMeta: {
      scrapeStatus: 'ambiguous',
      scrapeCandidates: [
        {
          subjectId: 55001,
          name: 'Hoshi A',
          nameCn: '星海奇谭A',
          authors: ['作者甲', '作者丙'],
          platformLabel: '漫画',
          totalVolumes: 10,
          rank: 4000,
          score: 8.1,
          confidence: 0.99,
          coverUrl: 'https://api.bgm.tv/v0/subjects/55001/image?type=common',
          reason: '同名候选 · 漫画 · 10卷 · 排名#4000',
        },
        {
          subjectId: 55002,
          name: 'Hoshi B',
          nameCn: '星海奇谭B',
          authors: ['作者乙'],
          platformLabel: '漫画',
          totalVolumes: 12,
          rank: 4200,
          score: 7.9,
          confidence: 0.98,
          coverUrl: 'https://api.bgm.tv/v0/subjects/55002/image?type=common',
          reason: '同名候选 · 漫画 · 12卷 · 排名#4200',
        },
      ],
    },
  });

  const h = await bootSpaHarness({
    url: '/series/s_amb_1',
    clearBootLogs: true,
    onApi: withDefaults((req) => {
      if (req.pathname === '/admin/api/series/s_amb_1/detail') return detail;
      if (req.pathname === '/admin/api/series/s_amb_1/bangumi/candidates') {
        const q = req.searchParams.get('q') || '';
        return {
          parsed: { candidates: [q || '星海奇谭'], authors: ['检索作者'] },
          candidates: [
            { id: 99999, name: 'ManualHit', nameCn: `手动检索命中:${q}`, authors: [{ name: '检索作者' }], platformLabel: '漫画', confidence: 0.91 },
          ],
        };
      }
      if (req.pathname === '/admin/api/series/s_amb_1/bangumi/bind' && req.method === 'POST') {
        detail.rawMeta.bgmSubjectId = req.body.subjectId;
        detail.rawMeta.scrapeStatus = 'manual';
        detail.rawMeta.scrapeCandidates = [];
        return { ok: true };
      }
      return undefined;
    }),
  });
  t.after(() => h.dispose());

  h.MA.state.taxonomies.loaded = true;
  const coverVerBefore = h.MA.state.coverVer;

  // 1. Mount with saved scrapeCandidates & metadataSources: [] -> ZERO network requests!
  h.MA.shelf.openBangumiMatchModal('s_amb_1', detail);
  await h.settle();
  assert.equal(h.requests.length, 0, `expected 0 network requests when rendering saved scrapeCandidates, got ${JSON.stringify(h.requests.map((r) => r.url))}`);

  const box = h.assertNodePresent('#bgm-candidates-box');
  assert.match(box.textContent, /以下为离线刮削发现的同名高优候选，可直接一键绑定，也可点击上方『搜索候选』手动检索：/);
  assert.match(box.textContent, /星海奇谭A/);
  assert.match(box.textContent, /星海奇谭B/);
  assert.match(box.textContent, /作者甲 \/ 作者丙/);
  assert.match(box.textContent, /#55001/);
  assert.match(box.textContent, /#55002/);
  assert.equal(box.querySelectorAll('button[data-bind-bgm]').length, 2);

  // 2. Manual search via button click triggers /bangumi/candidates?q=
  await h.input('#bgm-search-q', '手动关键词');
  await h.click('#bgm-search-btn');
  assert.equal(h.requests.length, 1);
  assert.equal(h.requests[0].pathname, '/admin/api/series/s_amb_1/bangumi/candidates');
  assert.equal(h.requests[0].searchParams.get('q'), '手动关键词');
  assert.equal(h.requests[0].getHeader('X-FK115-User-Id'), 'u-admin');
  assert.match(box.textContent, /手动检索命中:手动关键词/);
  assert.match(h.assertNodePresent('#bgm-parsed-hint').textContent, /识别作者：检索作者/);

  // 3. Enter key triggers search, while IME composing Enter does NOT
  await h.input('#bgm-search-q', '回车测试');
  await h.keydown('#bgm-search-q', 'Enter', { isComposing: true });
  assert.equal(h.requests.length, 1, 'IME composing Enter must not fire search');
  await h.keydown('#bgm-search-q', 'Enter');
  assert.equal(h.requests.length, 2);
  assert.equal(h.requests[1].searchParams.get('q'), '回车测试');

  // 4. Reopen with saved candidates and one-click bind #55002
  h.MA.core.closeModal();
  h.clearLogs();
  const reopenDetail = makeSeriesDetail('s_amb_1', {
    originalName: '星海奇谭',
    metadataSources: [],
    rawMeta: {
      scrapeStatus: 'ambiguous',
      scrapeCandidates: [
        { subjectId: 55002, name: 'Hoshi B', nameCn: '星海奇谭B', authors: ['作者乙'], platformLabel: '漫画', confidence: 0.98 },
      ],
    },
  });
  h.MA.shelf.openBangumiMatchModal('s_amb_1', reopenDetail);
  await h.settle();
  assert.equal(h.requests.length, 0);

  await h.click('button[data-bind-bgm="55002"]');
  const bindReq = h.requests.find((r) => r.pathname === '/admin/api/series/s_amb_1/bangumi/bind' && r.method === 'POST');
  assert.ok(bindReq, 'expected POST /admin/api/series/s_amb_1/bangumi/bind');
  assert.deepEqual(bindReq.body, { subjectId: 55002 });
  h.assertNodeAbsent('#modal-backdrop', 'modal must close after bind');
  assert.ok(h.MA.state.coverVer > coverVerBefore, 'bind must bump coverVer');
  assert.equal(h.MA.state.taxonomies.loaded, false, 'bind must invalidate taxonomies cache');
  assert.ok(
    h.requests.some((r) => r.pathname === '/admin/api/series/s_amb_1/detail'),
    'bind must reload series detail',
  );
  assert.ok(h.toastHistory.some((x) => x.text.includes('55002')), 'bind must toast subject ID');
});

test('openBangumiMatchModal with savedAmbiguousCandidates renders synchronously, keeps bangumi on async overview, supports external bind, guards fast #bgm-auto-btn race, and unbinds', async (t) => {
  // Case 1: savedAmbiguousCandidates renders synchronously before async overview resolves,
  // keeps bangumi selected even if library chain starts with ext-gallery, and allows manual switch + external bind.
  {
    const overviewDeferred = createDeferred();
    const detail = makeSeriesDetail('s_amb_async', {
      originalName: '星海奇谭',
      series: { id: 's_amb_async', libraryId: 'lib-ext-first' },
      rawMeta: {
        scrapeStatus: 'ambiguous',
        scrapeCandidates: [
          { subjectId: 77001, name: 'Ambig A', nameCn: '同名候选项甲', authors: ['甲'], platformLabel: '漫画', confidence: 0.99 },
        ],
      },
    });
    const h = await bootSpaHarness({
      url: '/series/s_amb_async',
      clearBootLogs: true,
      onApi: withDefaults((req) => {
        if (req.pathname === '/admin/api/series/s_amb_async/detail') return detail;
        if (req.pathname === '/admin/api/metadata/overview') return overviewDeferred.promise;
        if (req.pathname === '/admin/api/series/s_amb_async/metadata/candidates') {
          return {
            sourceId: 'ext-gallery',
            candidates: [{ sourceId: 'ext-gallery', entryId: '9', title: 'ExtHit', authors: ['社团甲'], tags: ['tag1'], score: 0.96 }],
          };
        }
        if (req.pathname === '/admin/api/series/s_amb_async/metadata/bind' && req.method === 'POST') {
          detail.rawMeta.extSourceId = req.body.sourceId;
          detail.rawMeta.extEntryId = req.body.entryId;
          return { ok: true };
        }
        return undefined;
      }),
    });
    t.after(() => h.dispose());

    h.MA.shelf.openBangumiMatchModal('s_amb_async', detail);

    // Synchronously rendered BEFORE overview resolves!
    const box = h.assertNodePresent('#bgm-candidates-box');
    assert.match(box.textContent, /同名候选项甲/, 'saved ambiguous candidates must render synchronously');
    assert.deepEqual(h.requests.map((r) => r.pathname), ['/admin/api/metadata/overview']);

    overviewDeferred.resolve({
      sources: [
        { id: 'ext-gallery', name: '离线图库', kind: 'offline_sqlite', schemaType: 'gallery_v1', enabled: true, ready: true },
      ],
      libraryChains: { 'lib-ext-first': ['ext-gallery', 'bangumi'] },
    });
    await h.settle();

    const sel = h.assertNodePresent('#bgm-source-select');
    assert.equal(sel.value, 'bangumi', 'async overview must keep bangumi selected when savedAmbiguousCandidates exist');
    const chainGroup = h.assertNodePresent('#bgm-source-select optgroup[label="当前书库顺延链"]');
    assert.ok(
      chainGroup.querySelector('option[value="ext-gallery"]'),
      'optgroup must still populate ext-gallery for manual switching',
    );
    assert.deepEqual(
      h.requests.map((r) => r.pathname),
      ['/admin/api/metadata/overview'],
      'async overview must not overwrite saved ambiguous candidates with an external search',
    );
    assert.match(box.textContent, /同名候选项甲/);

    // Manually switch to ext-gallery, search, and bind external entry #9
    await h.change('#bgm-source-select', 'ext-gallery');
    const extCandReq = h.requests.find((r) => r.pathname === '/admin/api/series/s_amb_async/metadata/candidates');
    assert.ok(extCandReq, 'switching to ext-gallery must fetch external candidates');
    assert.equal(extCandReq.searchParams.get('sourceId'), 'ext-gallery');
    assert.equal(h.assertNodePresent('#bgm-auto-btn').style.display, 'none');

    await h.click('button[data-bind-ext-entry="9"]');
    const extBindReq = h.requests.find((r) => r.pathname === '/admin/api/series/s_amb_async/metadata/bind' && r.method === 'POST');
    assert.ok(extBindReq, 'expected POST /admin/api/series/s_amb_async/metadata/bind');
    assert.deepEqual(extBindReq.body, { sourceId: 'ext-gallery', entryId: '9' });
    h.assertNodeAbsent('#modal-backdrop');
    assert.ok(h.toastHistory.some((x) => x.text.includes('#9')));
  }

  // Case 2: Fast click on #bgm-auto-btn before async overview resolves must not be clobbered,
  // plus unbind Bangumi and external bindings require confirmation.
  {
    const overviewDeferred = createDeferred();
    const autoDeferred = createDeferred();
    const detail = makeSeriesDetail('s_race', {
      originalName: '竞态测试',
      series: { id: 's_race', libraryId: 'lib-ext-first' },
      rawMeta: { bgmSubjectId: 12345, extSourceId: 'ext-gallery', extEntryId: '77' },
    });
    const h = await bootSpaHarness({
      url: '/series/s_race',
      clearBootLogs: true,
      onApi: withDefaults((req) => {
        if (req.pathname === '/admin/api/series/s_race/detail') return detail;
        if (req.pathname === '/admin/api/metadata/overview') return overviewDeferred.promise;
        if (req.pathname === '/admin/api/series/s_race/bangumi/auto' && req.method === 'POST') return autoDeferred.promise;
        if (req.pathname === '/admin/api/series/s_race/bangumi/bind' && req.method === 'DELETE') return { ok: true };
        if (req.pathname === '/admin/api/series/s_race/metadata/bind' && req.method === 'DELETE') return { ok: true };
        return undefined;
      }),
    });
    t.after(() => h.dispose());

    h.MA.shelf.openBangumiMatchModal('s_race', detail);

    // Click #bgm-auto-btn immediately while overview is pending
    const autoBtn = h.assertNodePresent('#bgm-auto-btn');
    autoBtn.click();
    await h.flushMicrotasks();
    assert.equal(autoBtn.disabled, true, 'auto button must be disabled while in flight');

    // Late overview resolves with ext-gallery first while /bangumi/auto is still in flight
    overviewDeferred.resolve({
      sources: [
        { id: 'ext-gallery', name: '离线图库', kind: 'offline_sqlite', schemaType: 'gallery_v1', enabled: true, ready: true },
      ],
      libraryChains: { 'lib-ext-first': ['ext-gallery'] },
    });
    await h.settle();

    assert.equal(h.assertNodePresent('#bgm-source-select').value, 'bangumi', 'late overview must not flip source away from bangumi during auto-match');
    assert.equal(h.requests.some((r) => r.pathname.includes('/candidates')), false, 'late overview must not fire initial search after fast autoBtn click');

    // Resolve auto-match with low-confidence candidate list
    autoDeferred.resolve({
      matched: false,
      threshold: 0.72,
      candidates: [{ id: 88001, name: 'AutoCand', nameCn: '自动匹配候选', authors: [], confidence: 0.68 }],
    });
    await h.settle();
    assert.match(h.assertNodePresent('#bgm-candidates-box').textContent, /自动匹配候选/);
    assert.equal(h.requests.some((r) => r.pathname.includes('/candidates')), false);

    // Unbind Bangumi requires confirmModal and sends DELETE /bangumi/bind
    await h.click('#bgm-clear-btn');
    assert.equal(
      h.requests.some((r) => r.pathname === '/admin/api/series/s_race/bangumi/bind' && r.method === 'DELETE'),
      false,
      'must wait for confirm before unbinding Bangumi',
    );
    await confirmDialog(h);
    assert.ok(
      h.requests.some((r) => r.pathname === '/admin/api/series/s_race/bangumi/bind' && r.method === 'DELETE'),
      'expected DELETE /admin/api/series/s_race/bangumi/bind after confirm',
    );
    h.assertNodeAbsent('#modal-backdrop');

    // Reopen and unbind external source -> DELETE /metadata/bind
    h.MA.shelf.openBangumiMatchModal('s_race', { ...detail, metadataSources: [] });
    await h.settle();
    await h.click('#extmeta-clear-btn');
    await confirmDialog(h);
    assert.ok(
      h.requests.some((r) => r.pathname === '/admin/api/series/s_race/metadata/bind' && r.method === 'DELETE'),
      'expected DELETE /admin/api/series/s_race/metadata/bind after confirm',
    );
    h.assertNodeAbsent('#modal-backdrop');

    // Auto-match success path closes modal, bumps cover version, and reloads series detail
    let autoMatched = false;
    h.setApiHandler(withDefaults((req) => {
      if (req.pathname === '/admin/api/series/s_race/detail') return detail;
      if (req.pathname === '/admin/api/series/s_race/bangumi/auto' && req.method === 'POST') {
        autoMatched = true;
        return { matched: true };
      }
      return undefined;
    }));
    h.clearLogs();
    const coverBeforeAuto = h.MA.state.coverVer;
    h.MA.state.taxonomies.loaded = true;
    h.MA.shelf.openBangumiMatchModal('s_race', { ...detail, metadataSources: [] });
    await h.settle();
    await h.click('#bgm-auto-btn');
    assert.equal(autoMatched, true);
    h.assertNodeAbsent('#modal-backdrop');
    assert.ok(h.MA.state.coverVer > coverBeforeAuto);
    assert.equal(h.MA.state.taxonomies.loaded, false);
    assert.ok(h.requests.some((r) => r.pathname === '/admin/api/series/s_race/detail'));
    assert.ok(h.toastHistory.some((x) => x.text.includes('自动匹配成功')));
  }
});

test('openBangumiMatchModal orders sources by library metadata chain, strips archive ext, selects first ready source, and avoids wasted Bangumi search', async (t) => {
  const baseSources = [
    { id: 'ext-gallery', name: '社区离线图库', kind: 'offline_sqlite', schemaType: 'gallery_v1', enabled: true, ready: true },
    { id: 'ext-other', name: '备用离线库', kind: 'offline_sqlite', schemaType: 'mangaalpha_meta_v2', enabled: true, ready: true },
    { id: 'ext-unready', name: '未就绪源', kind: 'offline_sqlite', schemaType: 'gallery_v1', enabled: true, ready: false },
  ];

  const runCase = async ({ detail, overview }) => {
    const h = await bootSpaHarness({
      url: '/series/ser-1',
      clearBootLogs: true,
      onApi: withDefaults((req) => {
        if (req.pathname === '/admin/api/series/ser-1/detail') return detail;
        if (req.pathname === '/admin/api/metadata/overview') return overview;
        if (req.pathname === '/admin/api/series/ser-1/metadata/candidates') {
          return { sourceId: req.searchParams.get('sourceId'), candidates: [{ sourceId: req.searchParams.get('sourceId'), entryId: '42', title: 'External Match' }] };
        }
        if (req.pathname === '/admin/api/series/ser-1/bangumi/candidates') {
          return { parsed: { candidates: [] }, candidates: [{ id: 100, name: 'BGM Match', nameCn: 'BGM 命中' }] };
        }
        return undefined;
      }),
    });
    t.after(() => h.dispose());
    h.MA.shelf.openBangumiMatchModal('ser-1', detail);
    await h.settle();
    return h;
  };

  // 1. Library chain binds ONLY ext-gallery: ext-gallery first & selected, .cbz stripped, ZERO Bangumi calls
  {
    const h = await runCase({
      detail: makeSeriesDetail('ser-1', {
        originalName: '同人志测试.cbz',
        series: { id: 'ser-1', libraryId: 'lib-gallery' },
      }),
      overview: {
        sources: baseSources,
        libraryChains: { 'lib-gallery': [{ sourceId: 'ext-gallery', enabled: true }] },
      },
    });
    const sel = h.assertNodePresent('#bgm-source-select');
    assert.equal(sel.value, 'ext-gallery');
    assert.deepEqual(sel.options.map((o) => o.value), ['ext-gallery', 'bangumi', 'ext-other']);
    const optgroups = sel.querySelectorAll('optgroup');
    assert.equal(optgroups.length, 2);
    assert.equal(optgroups[0].getAttribute('label'), '当前书库顺延链');
    assert.deepEqual(optgroups[0].querySelectorAll('option').map((o) => o.value), ['ext-gallery']);
    assert.equal(optgroups[1].getAttribute('label'), '其他可用源');
    assert.deepEqual(optgroups[1].querySelectorAll('option').map((o) => o.value), ['bangumi', 'ext-other']);
    assert.equal(h.assertNodePresent('#bgm-auto-btn').style.display, 'none');
    assert.equal(h.requests.some((r) => r.pathname.includes('/bangumi/candidates')), false, 'must not call Bangumi when ext-gallery is default');
    const extReq = h.requests.find((r) => r.pathname.includes('/metadata/candidates'));
    assert.ok(extReq, 'expected external metadata candidate search');
    assert.equal(extReq.searchParams.get('sourceId'), 'ext-gallery');
    assert.equal(extReq.searchParams.get('q'), '同人志测试', 'archive extension .cbz must be stripped from initial query');
  }

  // 2. Multi-source chain [ext-unready, ext-other, bangumi]: skips unready, defaults to ext-other
  {
    const h = await runCase({
      detail: makeSeriesDetail('ser-1', {
        originalName: '多源测试',
        series: { id: 'ser-1', libraryId: 'lib-multi' },
      }),
      overview: {
        sources: baseSources,
        libraryChains: { 'lib-multi': ['ext-unready', 'ext-other', 'bangumi'] },
      },
    });
    const sel = h.assertNodePresent('#bgm-source-select');
    assert.equal(sel.value, 'ext-other');
    assert.deepEqual(sel.options.map((o) => o.value), ['ext-other', 'bangumi', 'ext-gallery']);
    assert.ok(
      h.requests.some((r) => r.pathname.includes('/metadata/candidates') && r.searchParams.get('sourceId') === 'ext-other'),
    );

    // Manually switching to bangumi restores auto button and searches Bangumi
    h.clearLogs();
    await h.change('#bgm-source-select', 'bangumi');
    assert.equal(h.assertNodePresent('#bgm-auto-btn').style.display, '');
    assert.ok(h.requests.some((r) => r.pathname.includes('/bangumi/candidates')));
  }

  // 3. Default library (empty chain) gracefully falls back to bangumi first & selected
  {
    const h = await runCase({
      detail: makeSeriesDetail('ser-1', {
        originalName: '默认链测试',
        series: { id: 'ser-1', libraryId: 'lib-default' },
      }),
      overview: {
        sources: baseSources,
        libraryChains: {},
      },
    });
    const sel = h.assertNodePresent('#bgm-source-select');
    assert.equal(sel.value, 'bangumi');
    assert.equal(sel.options[0].value, 'bangumi');
    assert.ok(h.requests.some((r) => r.pathname.includes('/bangumi/candidates')));
  }
});

test('openBangumiMatchModal anchors top, uses stable dialog height, places source switcher below search input, and guards userEditedSearch against async overview', async (t) => {
  const overviewDeferred = createDeferred();
  const detail = makeSeriesDetail('SER1234567890', {
    originalName: '原始标题',
    libraryId: 'LIB1234567890',
    series: { id: 'SER1234567890', libraryId: 'LIB1234567890' },
  });

  const h = await bootSpaHarness({
    url: '/series/SER1234567890',
    clearBootLogs: true,
    onApi: withDefaults((req) => {
      if (req.pathname === '/admin/api/series/SER1234567890/detail') return detail;
      if (req.pathname === '/admin/api/metadata/overview') return overviewDeferred.promise;
      return undefined;
    }),
  });
  t.after(() => h.dispose());

  h.MA.shelf.openBangumiMatchModal('SER1234567890', detail);

  const backdrop = h.assertNodePresent('#modal-backdrop');
  assert.equal(backdrop.classList.contains('modal-backdrop-anchored'), true, 'openBangumiMatchModal must use anchored top layout');
  const dialog = h.assertNodePresent('.modal-dialog');
  assert.equal(dialog.classList.contains('modal-dialog-stable'), true, 'openBangumiMatchModal must use stable dialog height');

  const subhead = h.assertNodePresent('#modal-subhead');
  const searchPos = subhead.innerHTML.indexOf('id="bgm-search-q"');
  const switcherPos = subhead.innerHTML.indexOf('id="bgm-source-switcher-wrap"');
  assert.ok(searchPos >= 0 && switcherPos > searchPos, '#bgm-source-switcher-wrap must render below #bgm-search-q');
  h.assertNodePresent('#bgm-candidates-box .spinner', 'initial body must render loading spinner before overview resolves');

  // User starts typing before async /admin/api/metadata/overview resolves
  await h.input('#bgm-search-q', '用户正在输入的词');

  // Resolve overview preferring an external source first in the library chain
  overviewDeferred.resolve({
    sources: [{ id: 'ext-1', name: '离线扩展源', kind: 'offline_sqlite', ready: true, enabled: true }],
    libraryChains: { LIB1234567890: ['ext-1', 'bangumi'] },
  });
  await h.settle();

  assert.equal(h.assertNodePresent('#bgm-search-q').value, '用户正在输入的词');
  assert.equal(h.assertNodePresent('#bgm-source-select').value, 'bangumi', 'must keep active source while user is editing');
  assert.equal(
    h.requests.some((r) => r.pathname.includes('/candidates')),
    false,
    'must not auto-trigger search while user is editing',
  );
  h.assertNodeAbsent('#bgm-candidates-box .spinner', 'must clear permanent loading spinner when user edited query without submitting');
  assert.match(h.assertNodePresent('#bgm-candidates-box').textContent, /已修改关键词，请按回车或点击「搜索候选」开始检索。/);
});

// ---------------------------------------------------------------------------
// 3. Book Bangumi Modal (`openBookBangumiModal`)
// ---------------------------------------------------------------------------

test('book Bangumi modal lists and filters relations, then refreshes metadata and cover on bind and clear', async (t) => {
  const base = '/admin/api/books/fixture/bangumi';
  const detail = makeBookDetail('fixture', 'series', {
    seriesBangumiBound: false,
    book: { id: 'fixture', name: 'Volume.cbz', size: '10 MB', media: { pagesCount: 20 }, metadata: { title: 'Local title' } },
    rawBookMeta: { bgmSubjectId: 0 },
  });
  let failWrite = '';
  const candidates = [
    { subjectId: 101, group: 'tankobon', relationLabel: '单行本', name: 'Volume 1', date: '2020-01-01' },
    { subjectId: 102, group: 'related', relationLabel: '前传', nameCn: '第０卷', name: 'ゼロ巻', coverUrl: 'https://covers.example/prequel' },
    { subjectId: 103, group: 'related', relationLabel: '番外篇', name: 'Side story', isNsfw: true },
    { subjectId: 100, group: 'parent', relationLabel: '所属系列', name: 'Fixture series' },
  ];

  const h = await bootSpaHarness({
    url: '/book/fixture',
    onApi: withDefaults((req) => {
      if (req.pathname === '/admin/api/books/fixture/detail') return detail;
      if (req.pathname === `${base}/candidates`) {
        return {
          seriesBound: detail.seriesBangumiBound,
          currentSubjectId: detail.rawBookMeta.bgmSubjectId,
          candidates,
        };
      }
      if (req.pathname === `${base}/binding`) {
        if (req.method === failWrite) return mockResponse(500, { message: '匹配操作失败' });
        detail.rawBookMeta.bgmSubjectId = req.method === 'PUT' ? req.body.subjectId : 0;
        detail.book.metadata.title = req.method === 'PUT' ? '新卷标题' : 'Local title';
        return {};
      }
      return undefined;
    }),
  });
  t.after(() => h.dispose());

  const hasBookBindBtn = () => h.assertNodePresent('#page-content').querySelectorAll('button')
    .some((b) => /选择 Bangumi 单卷|绑定 Bangumi|单卷 Bangumi/.test(b.textContent));

  // Unbound series & unbound book: no bind button
  h.assertNodeAbsent('#bk-bind-bangumi');
  assert.equal(hasBookBindBtn(), false);

  // Bound series: button appears and opens modal
  detail.seriesBangumiBound = true;
  await h.MA.shelf.renderBookDetail('fixture');
  await h.settle();
  assert.match(h.assertNodePresent('#bk-bind-bangumi').textContent, /选择 Bangumi 单卷/);
  h.assertNodeAbsent('#bkb-clear');

  await h.click('#bk-bind-bangumi');
  const list = h.assertNodePresent('#bkb-candidates');
  assert.match(list.innerHTML, /<h4>单行本<\/h4>/);
  assert.match(list.textContent, /番外 \/ 前传 \/ 画集 \/ 其他关联书籍/);
  assert.match(list.textContent, /2020-01-01/);
  assert.ok(list.querySelector('img[src="https://covers.example/prequel"]'));
  assert.equal(h.assertNodePresent('#bkb-clear').hidden, true);
  assert.ok(h.assertNodePresent('button[data-bkb-subject="103"] .badge-danger').textContent.includes('NSFW'));
  h.assertNodeAbsent('button[data-bkb-subject="101"] .badge-danger');

  // NFKC / Japanese / relation label live filtering
  for (const query of ['0', '前传', 'ゼロ巻']) {
    await h.input('#bkb-filter', query);
    h.assertNodePresent('#bkb-candidates button[data-bkb-subject="102"]');
    h.assertNodeAbsent('#bkb-candidates button[data-bkb-subject="101"]');
    h.assertNodeAbsent('#bkb-candidates button[data-bkb-subject="103"]');
  }

  // Refresh live candidates
  await h.click('#bkb-refresh');
  assert.ok(h.requests.some((r) => r.pathname === `${base}/candidates` && r.searchParams.get('live') === '1'));

  const coverBefore = h.assertNodePresent('#book-cover-img').src;

  // Bind write failure keeps modal open and shows error
  failWrite = 'PUT';
  await h.click('button[data-bkb-subject="102"]');
  assert.equal(h.assertNodePresent('#bkb-status').textContent, '匹配操作失败');
  assert.equal(h.toastHistory.at(-1).text, '匹配操作失败');
  assert.equal(h.toastHistory.at(-1).kind, 'error');
  h.assertNodePresent('#bkb-refresh');

  // Bind write success sends PUT ?live=1, closes modal, refreshes title/badge/cover
  failWrite = '';
  await h.click('button[data-bkb-subject="102"]');
  const bindReq = h.requests.find((r) => r.pathname === `${base}/binding` && r.method === 'PUT');
  assert.ok(bindReq, 'expected PUT /binding');
  assert.equal(bindReq.searchParams.get('live'), '1');
  assert.equal(bindReq.body.subjectId, 102);
  assert.equal(bindReq.getHeader('X-FK115-User-Id'), 'u-admin');
  h.assertNodeAbsent('#modal-backdrop');
  assert.equal(h.assertNodePresent('#page-content .badge-bgm').href, 'https://bgm.tv/subject/102');
  assert.match(h.assertNodePresent('#page-content').textContent, /新卷标题/);
  const boundCover = h.assertNodePresent('#book-cover-img').src;
  assert.notEqual(boundCover, coverBefore);

  // Reopen -> clear button visible, 102 marked aria-pressed="true", error then success on DELETE
  await h.click('#bk-bind-bangumi');
  const clearBtn = h.assertNodePresent('#bkb-clear');
  assert.equal(clearBtn.hidden, false);
  assert.equal(clearBtn.className, 'book-bangumi-clear');
  assert.equal(h.assertNodePresent('button[data-bkb-subject="102"]').getAttribute('aria-pressed'), 'true');

  failWrite = 'DELETE';
  await h.click('#bkb-clear');
  assert.equal(h.assertNodePresent('#bkb-status').textContent, '匹配操作失败');
  assert.equal(h.toastHistory.at(-1).kind, 'error');
  assert.equal(h.assertNodePresent('#bkb-clear').hidden, false);

  failWrite = '';
  await h.click('#bkb-clear');
  assert.ok(h.requests.some((r) => r.pathname === `${base}/binding` && r.method === 'DELETE'));
  h.assertNodeAbsent('#page-content .badge-bgm');
  assert.notEqual(h.assertNodePresent('#book-cover-img').src, boundCover);

  // Non-admin never sees bind button
  h.setAuth({ isAdmin: false, role: 'user', userId: 'u-sub', username: 'reader' });
  await h.MA.shelf.renderBookDetail('fixture');
  await h.settle();
  h.assertNodeAbsent('#bk-bind-bangumi');
  assert.equal(hasBookBindBtn(), false);
});

test('book Bangumi modal navigates away when a newly NSFW series is hidden', async (t) => {
  const detail = makeBookDetail('fixture', 'fixture-series', { seriesBangumiBound: true });
  let saved = false;
  const h = await bootSpaHarness({
    url: '/book/fixture',
    auth: { showNsfw: false },
    onApi: withDefaults((req) => {
      if (req.pathname === '/admin/api/books/fixture/bangumi/candidates') {
        return {
          seriesBound: true,
          candidates: [{ subjectId: 101, group: 'tankobon', name: 'Volume', isNsfw: true }],
        };
      }
      if (req.pathname === '/admin/api/books/fixture/bangumi/binding' && req.method === 'PUT') {
        saved = true;
        return { isNsfw: true };
      }
      if (req.pathname === '/admin/api/books/fixture/detail') {
        if (saved) return mockResponse(404, { code: 'NOT_FOUND', message: 'Book not found.' });
        return detail;
      }
      return undefined;
    }),
  });
  t.after(() => h.dispose());

  await h.click('#bk-bind-bangumi');
  await h.click('button[data-bkb-subject="101"]');
  h.assertNodeAbsent('#modal-backdrop');
  assert.equal(h.window.location.pathname, '/libraries');
  assert.ok(h.toastHistory.some((x) => /NSFW.*已隐藏/.test(x.text)));
  assert.equal(h.toastHistory.some((x) => x.kind === 'error'), false);
});

test('book details let admins clear a residual Bangumi binding after the series is unbound', async (t) => {
  const detail = makeBookDetail('fixture', 'fixture-series', {
    seriesBangumiBound: false,
    rawBookMeta: { bgmSubjectId: 101 },
  });
  const h = await bootSpaHarness({
    url: '/book/fixture',
    onApi: withDefaults((req) => {
      if (req.pathname === '/admin/api/books/fixture/detail') return detail;
      if (req.pathname === '/admin/api/books/fixture/bangumi/candidates') {
        return { seriesBound: false, currentSubjectId: detail.rawBookMeta.bgmSubjectId, candidates: [] };
      }
      if (req.pathname === '/admin/api/books/fixture/bangumi/binding' && req.method === 'DELETE') {
        detail.rawBookMeta.bgmSubjectId = 0;
        return {};
      }
      return undefined;
    }),
  });
  t.after(() => h.dispose());

  assert.match(h.assertNodePresent('#bk-bind-bangumi').textContent, /管理单卷 Bangumi 匹配/);
  await h.click('#bk-bind-bangumi');
  assert.match(h.assertNodePresent('#bkb-status').textContent, /所属系列未绑定 Bangumi，暂不支持重新选择关联书籍/);
  assert.equal(h.assertNodePresent('#bkb-refresh').hidden, true);
  assert.equal(h.assertNodePresent('#bkb-filter-field').hidden, true);
  assert.equal(h.assertNodePresent('#bkb-clear').hidden, false);
  assert.equal(h.assertNodePresent('#bkb-candidates').innerHTML, '');

  await h.click('#bkb-clear');
  assert.ok(h.requests.some((r) => r.method === 'DELETE' && r.pathname.endsWith('/bangumi/binding')));
  h.assertNodeAbsent('#bk-bind-bangumi');
  h.assertNodeAbsent('#page-content .badge-bgm');
});

// ---------------------------------------------------------------------------
// 4. Series, One-Shot & Book Metadata Edit Modals
// ---------------------------------------------------------------------------

test('series openMetadataEditModal syncs lock checkboxes, parses CSV arrays, submits strict booleans, omits unchanged readingDirection, and handles NSFW hide redirect', async (t) => {
  let hiddenAfterNsfw = false;
  const detail = makeSeriesDetail('s-meta-1', {
    originalName: '原系列名',
    rawMeta: {
      title: '旧标题',
      titleLock: true,
      titleSort: '旧排序',
      titleSortLock: true,
      status: 'ONGOING',
      statusLock: true,
      readingDirection: 'RIGHT_TO_LEFT',
      readingDirectionLock: true,
      publisher: '讲谈社',
      publisherLock: true,
      releaseDate: '2022-05-01',
      releaseDateLock: true,
      isNsfw: false,
      nsfwLock: true,
      genres: ['奇幻'],
      genresLock: true,
      tags: ['旧标签'],
      tagsLock: true,
      summary: '旧简介',
      summaryLock: true,
    },
  });

  const h = await bootSpaHarness({
    url: '/series/s-meta-1',
    auth: { showNsfw: true },
    clearBootLogs: true,
    onApi: withDefaults((req) => {
      if (req.pathname === '/admin/api/series/s-meta-1/detail') {
        if (hiddenAfterNsfw) return mockResponse(404, { code: 'NOT_FOUND', message: 'Series not found' });
        return detail;
      }
      if (req.pathname === '/api/v1/series/s-meta-1/metadata' && req.method === 'PATCH') {
        Object.assign(detail.rawMeta, req.body);
        detail.series.metadata.title = req.body.title;
        return mockResponse(204, null);
      }
      return undefined;
    }),
  });
  t.after(() => h.dispose());

  h.MA.state.taxonomies.loaded = true;
  await h.click('#btn-edit-meta');

  const allLockIds = [
    '#em-title-lock', '#em-sort-lock', '#em-status-lock', '#em-dir-lock',
    '#em-pub-lock', '#em-date-lock', '#em-nsfw-lock', '#em-genres-lock',
    '#em-tags-lock', '#em-sum-lock',
  ];
  for (const id of allLockIds) {
    assert.equal(h.assertNodePresent(id).checked, true, `${id} must initialize checked from rawMeta`);
  }

  // Unlock all clears every lock checkbox
  await h.click('#em-unlock-all');
  for (const id of allLockIds) {
    assert.equal(h.assertNodePresent(id).checked, false, `${id} must be unchecked after #em-unlock-all`);
  }

  // Selectively re-lock & edit fields (keeping readingDirection unchanged)
  await h.change('#em-title-lock', true);
  await h.change('#em-tags-lock', true);
  await h.change('#em-nsfw-lock', true);
  await h.input('#em-title', '  新系列标题  ');
  await h.input('#em-sort', '  新排序标题  ');
  await h.change('#em-status', 'ENDED');
  await h.input('#em-pub', '  集英社  ');
  await h.input('#em-date', '2024-08-15');
  await h.change('#em-nsfw', 'true');
  await h.input('#em-genres', ' 科幻 , , 冒险 , ');
  await h.input('#em-tags', ' 经典, 热血 , ');
  await h.input('#em-sum', '  精简简介  ');
  await h.click('#em-save');

  const patchReq = h.requests.find((r) => r.pathname === '/api/v1/series/s-meta-1/metadata' && r.method === 'PATCH');
  assert.ok(patchReq, 'expected PATCH /api/v1/series/s-meta-1/metadata');
  assert.strictEqual(patchReq.body.isNsfw, true);
  assert.strictEqual(typeof patchReq.body.isNsfw, 'boolean');
  assert.deepEqual(patchReq.body, {
    title: '新系列标题',
    titleLock: true,
    titleSort: '新排序标题',
    titleSortLock: false,
    status: 'ENDED',
    statusLock: false,
    readingDirectionLock: false,
    publisher: '集英社',
    publisherLock: false,
    releaseDate: '2024-08-15',
    releaseDateLock: false,
    isNsfw: true,
    nsfwLock: true,
    genres: ['科幻', '冒险'],
    genresLock: false,
    tags: ['经典', '热血'],
    tagsLock: true,
    summary: '精简简介',
    summaryLock: false,
  });
  assert.equal(
    Object.prototype.hasOwnProperty.call(patchReq.body, 'readingDirection'),
    false,
    'unchanged readingDirection must be omitted from PATCH body',
  );
  assert.equal(h.MA.state.taxonomies.loaded, false);
  h.assertNodeAbsent('#modal-backdrop');
  assert.ok(h.toastHistory.some((x) => x.text.includes('元数据已保存')));

  // Second save: change readingDirection and simulate showNsfw=false -> 404 redirect to /libraries
  h.setAuth({ showNsfw: false });
  hiddenAfterNsfw = true;
  h.clearLogs();
  await h.click('#btn-edit-meta');
  await h.change('#em-dir', 'WEBTOON');
  await h.change('#em-nsfw', 'true');
  await h.click('#em-save');

  const patchReq2 = h.requests.find((r) => r.pathname === '/api/v1/series/s-meta-1/metadata' && r.method === 'PATCH');
  assert.ok(patchReq2);
  assert.equal(patchReq2.body.readingDirection, 'WEBTOON');
  assert.equal(h.window.location.pathname, '/libraries');
  assert.ok(h.toastHistory.some((x) => /NSFW.*已隐藏/.test(x.text)));
});

test('one-shot openMetadataEditModal sends diff-only atomic PATCH to oneshot-metadata with group unlocks, line parsing, and clearNumberSort', async (t) => {
  const detail = makeSeriesDetail('s-os-1', {
    originalName: '单篇原名.cbz',
    effectiveOneShot: true,
    series: { id: 's-os-1', oneshot: true, metadata: { title: '单篇作品' } },
    rawMeta: {
      title: '单篇作品',
      titleLock: true,
      publisher: '旧社',
      publisherLock: true,
      authors: [{ name: '原作者', role: 'writer' }],
      genres: ['短篇'],
      tags: ['日常'],
    },
    books: [
      {
        id: 'b-os-1',
        name: '单篇原名.cbz',
        size: '8 MB',
        media: { pagesCount: 32 },
        metadata: { title: '单篇原名', number: '1', numberSort: 5 },
      },
    ],
    oneShotBookDetail: {
      book: {
        id: 'b-os-1',
        name: '单篇原名.cbz',
        size: '8 MB',
        media: { pagesCount: 32 },
        metadata: { title: '单篇原名', number: '1', numberSort: 5, tags: ['OldTag'], links: [] },
      },
      rawBookMeta: {
        titleLock: true,
        numberSort: 5,
        numberSortExplicit: true,
        numberSortLock: true,
        tags: ['OldTag'],
      },
    },
  });

  const h = await bootSpaHarness({
    url: '/series/s-os-1',
    clearBootLogs: true,
    onApi: withDefaults((req) => {
      if (req.pathname === '/admin/api/series/s-os-1/detail') return detail;
      if (req.pathname === '/admin/api/series/s-os-1/oneshot-metadata' && req.method === 'PATCH') return { ok: true };
      return undefined;
    }),
  });
  t.after(() => h.dispose());

  // 1. Unchanged save closes modal with 0 PATCH requests
  await h.click('#btn-edit-meta');
  h.assertNodePresent('#os-meta-group-series');
  h.assertNodePresent('#os-meta-group-book');
  await h.click('#em-save');
  h.assertNodeAbsent('#modal-backdrop');
  assert.equal(h.requests.some((r) => r.method === 'PATCH'), false, 'unchanged one-shot modal must not send PATCH');

  // 2. Group unlock buttons isolate series vs book locks; invalid numberSort rejected
  await h.click('#btn-edit-meta');
  await h.click('#em-unlock-series');
  assert.equal(h.assertNodePresent('#em-title-lock').checked, false);
  assert.equal(h.assertNodePresent('#em-pub-lock').checked, false);
  assert.equal(h.assertNodePresent('#bm-edit-title-lock').checked, true, 'unlocking series group must preserve book locks');

  await h.click('#em-unlock-book');
  assert.equal(h.assertNodePresent('#bm-edit-title-lock').checked, false);
  assert.equal(h.assertNodePresent('#bm-edit-numberSort-lock').checked, false);

  await h.input('#bm-edit-numberSort', 'not-a-number');
  await h.click('#em-save');
  assert.equal(h.toastHistory.at(-1).kind, 'error');
  assert.match(h.toastHistory.at(-1).text, /排序值.*有效数字/);
  assert.equal(h.requests.some((r) => r.method === 'PATCH'), false);

  // 3. Valid diff-only atomic PATCH with clearNumberSort + parsed authors/tags/links
  await h.change('#bm-edit-clear-numberSort', true);
  assert.equal(h.assertNodePresent('#bm-edit-numberSort').disabled, true, 'clearNumberSort must disable numberSort input');
  await h.input('#em-title', '单篇新标题');
  await h.input('#em-authors', '画师甲 | artist\n脚本乙');
  await h.input('#bm-edit-tags', 'History, Modern\nSci-Fi');
  await h.input('#bm-edit-links', 'Bangumi | https://bgm.tv/subject/1\nhttps://example.test/raw');
  await h.click('#em-save');

  const patchReq = h.requests.find((r) => r.pathname === '/admin/api/series/s-os-1/oneshot-metadata' && r.method === 'PATCH');
  assert.ok(patchReq, 'expected PATCH /admin/api/series/s-os-1/oneshot-metadata');
  assert.deepEqual(patchReq.body, {
    title: '单篇新标题',
    titleLock: false,
    publisherLock: false,
    authors: [
      { name: '画师甲', role: 'artist' },
      { name: '脚本乙', role: 'writer' },
    ],
    bookPatch: {
      bookId: 'b-os-1',
      titleLock: false,
      numberSortLock: false,
      clearNumberSort: true,
      tags: ['History, Modern', 'Sci-Fi'],
      links: [
        { label: 'Bangumi', url: 'https://bgm.tv/subject/1' },
        { label: 'Link', url: 'https://example.test/raw' },
      ],
    },
  });
  h.assertNodeAbsent('#modal-backdrop');
  assert.ok(h.toastHistory.some((x) => x.text.includes('单篇元数据已保存')));
});

test('book detail openBookMetadataEditModal sends diff-only 9-field PATCH, preserves tag commas, unlocks all, and rejects bad numberSort', async (t) => {
  const detail = makeBookDetail('b-meta-1', 's-1', {
    book: {
      id: 'b-meta-1',
      name: 'Vol02.cbz',
      size: '15 MB',
      media: { pagesCount: 40 },
      metadata: {
        title: '第二卷',
        titleLock: true,
        number: '2',
        numberLock: true,
        numberSort: 2,
        numberSortLock: true,
        releaseDate: '2023-01-01',
        releaseDateLock: true,
        isbn: '978-0000',
        isbnLock: true,
        authors: [{ name: '旧作者', role: 'writer' }],
        authorsLock: true,
        tags: ['Old'],
        tagsLock: true,
        links: [],
        linksLock: true,
        summary: '旧卷简介',
        summaryLock: true,
      },
    },
    rawBookMeta: { title: '第二卷', numberSortExplicit: true },
  });

  const h = await bootSpaHarness({
    url: '/book/b-meta-1',
    clearBootLogs: true,
    onApi: withDefaults((req) => {
      if (req.pathname === '/admin/api/books/b-meta-1/detail') return detail;
      if (req.pathname === '/api/v1/books/b-meta-1/metadata' && req.method === 'PATCH') return mockResponse(204, null);
      return undefined;
    }),
  });
  t.after(() => h.dispose());

  // 1. Unchanged modal closes with 0 API calls
  await h.click('#bk-edit-meta');
  await h.click('#bm-edit-save');
  h.assertNodeAbsent('#modal-backdrop');
  assert.equal(h.requests.some((r) => r.method === 'PATCH'), false);

  // 2. Unlock all, validate bad numberSort, then save valid diff-only patch
  await h.click('#bk-edit-meta');
  await h.click('#bm-edit-unlock-all');
  for (const key of ['title', 'number', 'numberSort', 'releaseDate', 'isbn', 'authors', 'tags', 'links', 'summary']) {
    assert.equal(h.assertNodePresent(`#bm-edit-${key}-lock`).checked, false);
  }

  await h.input('#bm-edit-numberSort', 'NaN-val');
  await h.click('#bm-edit-save');
  assert.equal(h.toastHistory.at(-1).kind, 'error');
  assert.equal(h.requests.some((r) => r.method === 'PATCH'), false);

  await h.input('#bm-edit-numberSort', '2.5');
  await h.input('#bm-edit-title', '第二卷 修订版');
  await h.input('#bm-edit-tags', 'Tag, With Comma\nSecond Tag');
  await h.input('#bm-edit-authors', '尾田荣一郎 | penciller\n助手甲');
  await h.input('#bm-edit-links', '官网 | https://example.test/book\nhttps://example.test/alt');
  await h.change('#bm-edit-title-lock', true);
  await h.click('#bm-edit-save');

  const patchReq = h.requests.find((r) => r.pathname === '/api/v1/books/b-meta-1/metadata' && r.method === 'PATCH');
  assert.ok(patchReq, 'expected PATCH /api/v1/books/b-meta-1/metadata');
  assert.deepEqual(patchReq.body, {
    title: '第二卷 修订版',
    numberLock: false,
    numberSort: 2.5,
    numberSortLock: false,
    releaseDateLock: false,
    isbnLock: false,
    authors: [
      { name: '尾田荣一郎', role: 'penciller' },
      { name: '助手甲', role: 'writer' },
    ],
    authorsLock: false,
    tags: ['Tag, With Comma', 'Second Tag'],
    tagsLock: false,
    links: [
      { label: '官网', url: 'https://example.test/book' },
      { label: 'Link', url: 'https://example.test/alt' },
    ],
    linksLock: false,
    summaryLock: false,
  });
  h.assertNodeAbsent('#modal-backdrop');
  assert.ok(h.requests.some((r) => r.pathname === '/admin/api/books/b-meta-1/detail'));
});

// ---------------------------------------------------------------------------
// 5. Encrypted Archive Unlock Modal (`openBookUnlockModal`)
// ---------------------------------------------------------------------------

test('openBookUnlockModal preserves exact leading/trailing/whitespace-only passwords verbatim (no .trim()), blocks empty password, retries on error, and refreshes page count', async (t) => {
  const detail = makeBookDetail('b-enc-1', 's-enc-1', {
    encrypted: true,
    unlocked: false,
    indexStatus: '未建索引',
    book: {
      id: 'b-enc-1',
      name: 'Locked.zip',
      size: '14 MB',
      media: { pagesCount: 0 },
      metadata: { title: '加密漫画第1卷' },
    },
  });
  let unlockMode = 'fail';

  const h = await bootSpaHarness({
    url: '/book/b-enc-1',
    clearBootLogs: true,
    onApi: withDefaults((req) => {
      if (req.pathname === '/admin/api/books/b-enc-1/detail') return detail;
      if (req.pathname === '/admin/api/books/b-enc-1/unlock' && req.method === 'POST') {
        if (unlockMode === 'fail') {
          return mockResponse(422, { code: 'INVALID_ARCHIVE_PASSWORD', message: '解压密码错误' });
        }
        detail.unlocked = true;
        detail.book.media.pagesCount = unlockMode === 'zero' ? 0 : 24;
        detail.indexStatus = unlockMode === 'zero' ? '已解锁' : '24 页（已建索引）';
        return { unlocked: true, pageCount: unlockMode === 'zero' ? 0 : 24 };
      }
      return undefined;
    }),
  });
  t.after(() => h.dispose());

  assert.match(h.assertNodePresent('#bk-unlock-archive').textContent, /解锁加密归档/);
  await h.click('#bk-unlock-archive');

  // 1. Empty password is blocked client-side with zero network requests
  await h.click('#unlock-archive-submit');
  assert.equal(h.requests.length, 0, 'empty password must not call unlock API');
  assert.equal(h.toastHistory.at(-1).kind, 'error');
  assert.match(h.toastHistory.at(-1).text, /请输入解压密码/);

  // 2. Password with trailing space MUST NOT be trimmed; failed unlock keeps modal open and re-enables button
  await h.input('#unlock-archive-password', 'secret pass ');
  await h.click('#unlock-archive-submit');
  const failReq = h.requests.find((r) => r.pathname === '/admin/api/books/b-enc-1/unlock' && r.method === 'POST');
  assert.ok(failReq, 'expected POST /admin/api/books/b-enc-1/unlock');
  assert.strictEqual(failReq.body.password, 'secret pass ', 'trailing space in archive password must be sent verbatim');
  assert.equal(failReq.getHeader('X-FK115-User-Id'), 'u-admin');
  assert.equal(h.toastHistory.at(-1).kind, 'error');
  assert.match(h.toastHistory.at(-1).text, /解压密码错误/);
  assert.equal(h.assertNodePresent('#unlock-archive-submit').disabled, false, 'submit button must re-enable after error');
  h.assertNodePresent('#modal-backdrop', 'modal must stay open on unlock failure');

  // 3. Password with both leading and trailing spaces via form submit succeeds, bumps coverVer, closes modal & refreshes detail
  unlockMode = 'ok';
  const coverVerBefore = h.MA.state.coverVer;
  h.clearLogs();
  await h.input('#unlock-archive-password', '  my secret pass  ');
  await h.submit('#unlock-archive-form');

  const okReq = h.requests.find((r) => r.pathname === '/admin/api/books/b-enc-1/unlock' && r.method === 'POST');
  assert.ok(okReq, 'expected POST /admin/api/books/b-enc-1/unlock via form submit');
  assert.strictEqual(okReq.body.password, '  my secret pass  ', 'leading & trailing whitespace must not be stripped');
  assert.ok(h.MA.state.coverVer > coverVerBefore, 'successful unlock must bump coverVer');
  h.assertNodeAbsent('#modal-backdrop');
  assert.ok(h.toastHistory.some((x) => x.text.includes('加密归档已解锁（共 24 页）')));
  assert.match(h.assertNodePresent('#page-content').textContent, /加密归档 · 已解锁/);
  assert.match(h.assertNodePresent('#page-content').textContent, /24 页（已建索引）/);
  assert.match(h.assertNodePresent('#bk-unlock-archive').textContent, /重新解锁归档/);

  // 4. Re-unlock mode accepts whitespace-only password '   ' verbatim (not treated as empty)
  unlockMode = 'zero';
  h.clearLogs();
  await h.click('#bk-unlock-archive');
  assert.match(h.assertNodePresent('#modal-body').textContent, /当前归档已绑定有效解压密码/);
  await h.input('#unlock-archive-password', '   ');
  await h.click('#unlock-archive-submit');
  const wsReq = h.requests.find((r) => r.pathname === '/admin/api/books/b-enc-1/unlock' && r.method === 'POST');
  assert.ok(wsReq, 'whitespace-only password must be submitted');
  assert.strictEqual(wsReq.body.password, '   ');
  assert.ok(h.toastHistory.some((x) => x.text === '加密归档已解锁'));

  // 5. Cancel button dismisses modal without network call
  h.clearLogs();
  await h.click('#bk-unlock-archive');
  await h.click('#unlock-archive-cancel');
  h.assertNodeAbsent('#modal-backdrop');
  assert.equal(h.requests.length, 0);

  // 6. One-shot series detail #btn-oneshot-unlock-archive preserves whitespace password & reloads series detail
  const osDetail = makeSeriesDetail('s-os-enc', {
    effectiveOneShot: true,
    series: { id: 's-os-enc', oneshot: true, metadata: { title: '加密单篇' } },
    books: [{ id: 'b-os-enc', name: 'OneShot.zip', size: '5 MB', media: { pagesCount: 0 }, metadata: { title: '加密单篇' } }],
    oneShotBookDetail: {
      book: { id: 'b-os-enc', name: 'OneShot.zip', size: '5 MB', media: { pagesCount: 0 }, metadata: { title: '加密单篇' } },
      rawBookMeta: {},
      encrypted: true,
      unlocked: false,
      archiveType: 'ZIP',
    },
  });
  const hOs = await bootSpaHarness({
    url: '/series/s-os-enc',
    clearBootLogs: true,
    onApi: withDefaults((req) => {
      if (req.pathname === '/admin/api/series/s-os-enc/detail') return osDetail;
      if (req.pathname === '/admin/api/books/b-os-enc/unlock' && req.method === 'POST') {
        osDetail.oneShotBookDetail.unlocked = true;
        osDetail.oneShotBookDetail.book.media.pagesCount = 16;
        return { unlocked: true, pageCount: 16 };
      }
      return undefined;
    }),
  });
  t.after(() => hOs.dispose());

  await hOs.click('#btn-oneshot-unlock-archive');
  await hOs.input('#unlock-archive-password', ' oneshot-pw ');
  await hOs.click('#unlock-archive-submit');
  const osUnlockReq = hOs.requests.find((r) => r.pathname === '/admin/api/books/b-os-enc/unlock' && r.method === 'POST');
  assert.ok(osUnlockReq);
  assert.strictEqual(osUnlockReq.body.password, ' oneshot-pw ');
  assert.ok(hOs.requests.some((r) => r.pathname === '/admin/api/series/s-os-enc/detail'), 'one-shot unlock must refresh series detail');
  assert.match(hOs.assertNodePresent('#oneshot-encrypt-badge').textContent, /加密归档 · 已解锁/);
});

// ---------------------------------------------------------------------------
// 6. Metadata Center: Schema Badges, -wal Warnings, XHR Streaming Uploads & Auth Recovery
// ---------------------------------------------------------------------------

test('metadata center renders schemaFormat badges, -wal warnings, streams SQLite uploads via XHR + FormData with progress, and supports source add/edit/refresh-authors', async (t) => {
  const progressSnapshots = [];
  const overview = {
    recommendedRepoUrl: 'https://example.test/repo.json',
    repos: [],
    sources: [
      {
        id: 'src-komga',
        kind: 'offline_sqlite',
        schemaFormat: 'komga_sqlite_v1',
        name: 'Komga DB 挂载源',
        localPath: '/data/komga/database.sqlite',
        enabled: true,
        ready: true,
        entryCount: 1200,
        tagDictSourceId: 'dict-1',
        walWarning: true,
        walWarningBytes: 4 * 1024 * 1024,
        walWarningMessage: '检测到同目录存在未 Checkpoint 的 -wal 日志，可能缺少最新增量数据；请先停止 Komga 或执行 Checkpoint 后再同步',
      },
      {
        id: 'src-v2',
        kind: 'offline_sqlite',
        schemaFormat: 'mangaalpha_meta_v2',
        name: '开放包 v2',
        repoId: 'fixture-repo',
        tagDictSourceId: 'dict-1',
        enabled: true,
        ready: true,
        entryCount: 500,
      },
      {
        id: 'src-v1',
        kind: 'offline_sqlite',
        schemaFormat: 'mangaalpha_meta_v1',
        name: '开放包 v1',
        enabled: true,
        ready: true,
        entryCount: 300,
      },
      {
        id: 'src-gal',
        kind: 'offline_sqlite',
        schemaFormat: 'gallery_v1',
        name: '图库源',
        enabled: true,
        ready: true,
        entryCount: 900,
      },
    ],
    libraryChains: {},
    syncs: [],
    scrapeRuns: [],
  };

  const h = await bootSpaHarness({
    url: '/admin?tab=bangumi',
    onApi: withDefaults((req) => {
      if (req.pathname === '/admin/api/metadata/overview') return overview;
      if (req.pathname === '/admin/api/metadata/sources' && req.method === 'POST') {
        return { id: 'src-new-path', ...req.body };
      }
      if (/^\/admin\/api\/metadata\/sources\/[^/]+$/.test(req.pathname) && req.method === 'PUT') {
        return { ok: true };
      }
      if (req.pathname === '/admin/api/metadata/sources/src-gal/refresh-authors' && req.method === 'POST') {
        return { scanned: 25, updated: 18, skippedBangumi: 4, skippedHigherMatch: 1, skippedLockedOrManual: 2 };
      }
      return undefined;
    }),
    onXhr: (record, xhr) => {
      xhr.triggerUploadProgress(512 * 1024, 1024 * 1024);
      const stEl = h.document.getElementById('emas-upload-status') || h.document.getElementById('ems-upload-status');
      progressSnapshots.push(stEl ? stEl.textContent : '');
      xhr.triggerUploadProgress(1024 * 1024, 1024 * 1024);
      xhr.respond(201, {
        id: 'src-komga-up',
        name: 'Komga 导入库',
        kind: 'offline_sqlite',
        schemaFormat: 'komga_sqlite_v1',
        walWarning: false,
      });
    },
  });
  t.after(() => h.dispose());

  const body = h.assertNodePresent('#admin-tab-body');
  assert.match(body.innerHTML, />Komga DB</);
  assert.match(body.innerHTML, />开放规范 v2</);
  assert.match(body.innerHTML, />开放规范 v1</);
  assert.match(body.innerHTML, />图库 v1</);
  h.assertNodePresent('#admin-tab-body .extmeta-wal-warning');
  assert.match(body.textContent, /未 Checkpoint 的 -wal 日志/);

  // 1. Add source modal: path tab shows -wal hint; upload tab preserves kind toggle & streams metadata before file
  await h.click('#extmeta-source-add-btn');
  assert.match(h.assertNodePresent('#emas-pane-path').textContent, /请先停止 Komga 或执行 WAL Checkpoint，勿遗漏 -wal/);
  const emasImportCovers = h.assertNodePresent('#emas-import-covers');
  assert.equal(emasImportCovers.indeterminate, true);
  assert.doesNotMatch(h.assertNodePresent('#modal-root').textContent, /原图不压缩/);
  assert.doesNotMatch(h.assertNodePresent('#modal-root').textContent, /默认不选/);

  const kindSel = h.assertNodePresent('#emas-kind');
  await h.change('#emas-kind', 'tag_dictionary');
  await h.click('button[data-emas-tab="upload"]');
  await h.click('button[data-emas-tab="upload"]');
  assert.equal(kindSel.value, 'offline_sqlite');
  assert.equal(kindSel.disabled, true);
  await h.click('button[data-emas-tab="path"]');
  assert.equal(kindSel.value, 'tag_dictionary');
  assert.equal(kindSel.disabled, false);
  await h.click('button[data-emas-tab="upload"]');
  assert.match(h.assertNodePresent('#emas-pane-upload').textContent, /client_max_body_size/);

  const schemaSel = h.assertNodePresent('#emas-schema');
  assert.equal(schemaSel.disabled, false);
  await h.change('#emas-schema', 'komga_sqlite_v1');
  assert.equal(emasImportCovers.checked, true);
  await h.change('#emas-schema', 'gallery_v1');
  assert.equal(emasImportCovers.checked, false);
  await h.change('#emas-schema', 'komga_sqlite_v1');
  assert.equal(emasImportCovers.checked, true);
  await h.change('#emas-schema', '');
  assert.equal(emasImportCovers.indeterminate, true);

  await h.input('#emas-name', '我的 Komga DB');
  const fakeDbFile = new MockFile(['sqlite-header'], 'database.sqlite', { size: 1024 * 1024 });
  h.assertNodePresent('#emas-upload-file').files = [fakeDbFile];
  await h.click('#emas-upload-btn');

  assert.equal(h.xhrRequests.length, 1);
  const addXhr = h.xhrRequests[0];
  assert.equal(addXhr.method, 'POST');
  assert.equal(addXhr.pathname, '/admin/api/metadata/sources/upload');
  assert.equal(addXhr.withCredentials, true);
  assert.equal(addXhr.headers['X-FK115-User-Id'], 'u-admin');
  assert.equal(addXhr.headers['X-FK115-UI'], '1');
  const addEntries = Array.from(addXhr.body.entries());
  assert.equal(addEntries[0][0], 'name', 'metadata fields must precede file part for direct streaming');
  assert.equal(addXhr.body.get('importCovers'), null);
  assert.equal(addEntries[addEntries.length - 1][0], 'file');
  assert.equal(addEntries[addEntries.length - 1][1], fakeDbFile);
  assert.match(progressSnapshots[0], /50%/);

  // 2. Edit source modal (src-komga): shows walWarning & uploads with sourceId first
  await h.click('button[data-extmeta-src-edit="src-komga"]');
  assert.match(h.assertNodePresent('#modal-body').textContent, /未 Checkpoint 的 -wal 日志/);
  assert.match(h.assertNodePresent('#ems-pane-path').textContent, /请先停止 Komga 或执行 WAL Checkpoint/);
  assert.equal(h.assertNodePresent('#ems-import-covers').checked, false);

  await h.click('button[data-ems-tab="upload"]');
  const dictSel = h.assertNodePresent('#ems-tag-dict');
  assert.equal(dictSel.value, 'dict-1');
  await h.change('#ems-tag-dict', '');
  h.assertNodePresent('#ems-upload-file').files = [fakeDbFile];
  await h.click('#ems-upload-btn');

  assert.equal(h.xhrRequests.length, 2);
  const editEntries = Array.from(h.xhrRequests[1].body.entries());
  assert.deepEqual(editEntries[0], ['sourceId', 'src-komga']);
  assert.equal(editEntries[editEntries.length - 1][0], 'file');
  assert.equal(h.xhrRequests[1].body.get('tagDictSourceId'), '');
  assert.equal(h.xhrRequests[1].body.get('importCovers'), 'false');

  // 3. Repo-managed source (src-v2): upload tab locks managed fields and keeps tagDictSourceId
  await h.click('button[data-extmeta-src-edit="src-v2"]');
  await h.click('button[data-ems-tab="upload"]');
  assert.match(h.assertNodePresent('#ems-pane-upload').textContent, /仓库订阅管理.*关联标签词典/);
  for (const id of ['#ems-enabled', '#ems-tag-dict', '#ems-tag-mode', '#ems-auto-update']) {
    assert.equal(h.assertNodePresent(id).disabled, true, `${id} must be disabled on upload tab for repo source`);
  }
  h.assertNodePresent('#ems-upload-file').files = [fakeDbFile];
  await h.click('#ems-upload-btn');
  assert.equal(h.xhrRequests.length, 3);
  assert.equal(h.xhrRequests[2].body.get('tagDictSourceId'), 'dict-1');

  await h.click('button[data-extmeta-src-edit="src-v2"]');
  await h.click('button[data-ems-tab="upload"]');
  await h.click('button[data-ems-tab="path"]');
  assert.equal(h.assertNodePresent('#ems-tag-dict').disabled, false);
  h.MA.core.closeModal();

  // 4. Gallery source edit modal supports in-place refresh-authors & saving path-tab config (PUT)
  await h.click('button[data-extmeta-src-edit="src-gal"]');
  await h.click('#ems-refresh-authors');
  assert.ok(
    h.requests.some((r) => r.pathname === '/admin/api/metadata/sources/src-gal/refresh-authors' && r.method === 'POST'),
  );
  assert.match(h.assertNodePresent('#ems-refresh-authors-status').textContent, /已扫描 25 部：更新 18 部/);
  await h.change('#ems-tag-mode', 'bilingual');
  await h.change('#ems-auto-update', 'weekly');
  await h.click('#ems-save-btn');
  const putSrcReq = h.requests.find((r) => r.pathname === '/admin/api/metadata/sources/src-gal' && r.method === 'PUT');
  assert.ok(putSrcReq, 'expected PUT /admin/api/metadata/sources/src-gal');
  assert.equal(putSrcReq.body.tagDisplayMode, 'bilingual');
  assert.equal(putSrcReq.body.autoUpdate, 'weekly');
  assert.strictEqual(putSrcReq.body.enabled, true);

  // 5. Add source modal Path tab validates empty name and posts exact JSON body
  await h.click('#extmeta-source-add-btn');
  await h.click('#emas-create-btn');
  assert.equal(h.toastHistory.at(-1).kind, 'error');
  assert.match(h.toastHistory.at(-1).text, /请输入数据源名称/);
  assert.equal(h.requests.some((r) => r.pathname === '/admin/api/metadata/sources' && r.method === 'POST'), false);

  await h.input('#emas-name', '本机自定义库');
  await h.change('#emas-schema', 'mangaalpha_meta_v2');
  await h.input('#emas-local-path', '/data/custom.sqlite');
  await h.click('#emas-create-btn');
  const createSrcReq = h.requests.find((r) => r.pathname === '/admin/api/metadata/sources' && r.method === 'POST');
  assert.ok(createSrcReq, 'expected POST /admin/api/metadata/sources');
  assert.equal(createSrcReq.body.name, '本机自定义库');
  assert.equal(createSrcReq.body.kind, 'offline_sqlite');
  assert.equal(createSrcReq.body.schemaType, 'mangaalpha_meta_v2');
  assert.equal(createSrcReq.body.localPath, '/data/custom.sqlite');
  assert.strictEqual(createSrcReq.body.enabled, true);

  // 6. Toggle source enabled switch sends PUT
  await h.change('input[data-extmeta-src-toggle="src-v1"]', false);
  const toggleReq = h.requests.find((r) => r.pathname === '/admin/api/metadata/sources/src-v1' && r.method === 'PUT');
  assert.ok(toggleReq, 'expected PUT /admin/api/metadata/sources/src-v1 on toggle');
  assert.strictEqual(toggleReq.body.enabled, false);
});

test('upload authentication failures close the modal and recover the current route', async (t) => {
  let activeAuthResponse = { claimed: true, authenticated: true, userId: 'u-admin', username: 'admin', role: 'admin', isAdmin: true };
  let pendingXhr = null;

  const h = await bootSpaHarness({
    url: '/admin?tab=bangumi',
    onApi: withDefaults((req) => {
      if (req.pathname === '/admin/api/auth/status') return activeAuthResponse;
      return undefined;
    }),
    onXhr: (_record, xhr) => {
      pendingXhr = xhr;
    },
  });
  t.after(() => h.dispose());

  const runUpload = async (status, code, changeUserMidFlight = false) => {
    pendingXhr = null;
    h.MA.core.openModal({ title: 'Upload', bodyHTML: '<input type="file">' });
    const promise = h.MA.core.xhrUploadFormData('/admin/api/metadata/sources/upload', new MockFormData());
    await h.flushMicrotasks();
    assert.ok(pendingXhr, 'expected MockXMLHttpRequest to be captured');
    if (changeUserMidFlight) h.MA.state.auth.userId = 'new-admin';
    pendingXhr.respond(status, code ? { error: code } : { ok: true });
    return promise;
  };

  // 1. 401 UNAUTHORIZED closes modal and redirects to /login?redirect=...
  activeAuthResponse = { claimed: true, authenticated: false, userId: '', username: '' };
  await assert.rejects(runUpload(401, 'UNAUTHORIZED'), { status: 401, code: 'UNAUTHORIZED' });
  await h.settle();
  h.assertNodeAbsent('#modal-backdrop');
  assert.equal(h.window.location.pathname, '/login');
  assert.equal(h.window.location.search, '?redirect=%2Fadmin%3Ftab%3Dbangumi');
  h.assertNodePresent('#login-form');

  // Restore admin session on /admin?tab=bangumi
  activeAuthResponse = { claimed: true, authenticated: true, userId: 'new-admin', username: 'admin', role: 'admin', isAdmin: true };
  h.setAuth({ userId: 'u-admin' });
  await h.navigateTo('/admin?tab=bangumi', { reuseAuth: true });

  // 2. 409 OTHER_CONFLICT keeps modal open
  await assert.rejects(runUpload(409, 'OTHER_CONFLICT'), { status: 409, code: 'OTHER_CONFLICT' });
  h.assertNodePresent('#modal-backdrop', 'non-user-mismatch 409 must keep modal open');

  // 3. 409 USER_CONTEXT_MISMATCH closes modal, recovers auth to new-admin, and re-renders /admin
  await assert.rejects(runUpload(409, 'USER_CONTEXT_MISMATCH'), { status: 409, code: 'USER_CONTEXT_MISMATCH' });
  await h.settle();
  h.assertNodeAbsent('#modal-backdrop');
  assert.equal(h.MA.state.auth.userId, 'new-admin');
  assert.equal(h.window.location.pathname, '/admin');

  // 4. 200 response after mid-flight account switch rejects USER_CONTEXT_MISMATCH and closes modal
  h.MA.state.auth.userId = 'old-admin';
  await assert.rejects(runUpload(200, '', true), { code: 'USER_CONTEXT_MISMATCH' });
  await h.settle();
  h.assertNodeAbsent('#modal-backdrop');

  // 5. route() closes an open modal when auth user changes
  h.MA.state.auth.userId = 'old-admin';
  h.MA.core.openModal({ title: 'Upload', bodyHTML: '<input type="file">' });
  h.assertNodePresent('#modal-backdrop');
  await h.MA.core.route();
  await h.settle();
  h.assertNodeAbsent('#modal-backdrop');
});

// ---------------------------------------------------------------------------
// 7. Library Metadata Chain Modal (`openLibraryChainModal`)
// ---------------------------------------------------------------------------

test('openLibraryChainModal toggles sources, reorders priorities with disabled edge buttons, saves sourceIds, and notifies needsRematch', async (t) => {
  let savedCallbackCount = 0;
  let needsRematch = true;

  const h = await bootSpaHarness({
    url: '/admin?tab=bangumi',
    clearBootLogs: true,
    onApi: withDefaults((req) => {
      if (req.pathname === '/admin/api/libraries/lib-chain-1/metadata-sources' && req.method === 'PUT') {
        return { chainState: { needsRematch } };
      }
      return undefined;
    }),
  });
  t.after(() => h.dispose());

  const lib = { id: 'lib-chain-1', name: '主力漫画库' };
  const candidates = [
    { id: 'bangumi', name: '内置 Bangumi 源', kind: 'bangumi_archive', ready: true, enabled: true },
    { id: 'ext-gal', name: '社区离线图库', kind: 'offline_sqlite', ready: true, enabled: true },
    { id: 'ext-v2', name: '开放规范 v2 源', kind: 'offline_sqlite', ready: false, enabled: false },
  ];

  h.MA.admin.openLibraryChainModal(lib, candidates, ['bangumi', 'ext-gal'], () => { savedCallbackCount += 1; });
  await h.settle();

  // Verify initial ordering & boundary disabled states
  assert.equal(h.assertNodePresent('button[data-mchain-move="bangumi"][data-dir="-1"]').disabled, true);
  assert.equal(h.assertNodePresent('button[data-mchain-move="bangumi"][data-dir="1"]').disabled, false);
  assert.equal(h.assertNodePresent('button[data-mchain-move="ext-gal"][data-dir="-1"]').disabled, false);
  assert.equal(h.assertNodePresent('button[data-mchain-move="ext-gal"][data-dir="1"]').disabled, true);
  h.assertNodeAbsent('button[data-mchain-move="ext-v2"]');
  assert.match(h.assertNodePresent('#mchain-picker').textContent, /未就绪/);
  assert.match(h.assertNodePresent('#mchain-picker').textContent, /已停用（不生效）/);

  // Check ext-v2, move it up twice to #1, and uncheck bangumi -> final order ['ext-v2', 'ext-gal']
  await h.change('input[data-mchain-id="ext-v2"]', true);
  await h.click('button[data-mchain-move="ext-v2"][data-dir="-1"]');
  await h.click('button[data-mchain-move="ext-v2"][data-dir="-1"]');
  await h.change('input[data-mchain-id="bangumi"]', false);

  await h.click('#mchain-save');
  const putReq = h.requests.find((r) => r.pathname === '/admin/api/libraries/lib-chain-1/metadata-sources' && r.method === 'PUT');
  assert.ok(putReq, 'expected PUT /admin/api/libraries/lib-chain-1/metadata-sources');
  assert.deepEqual(putReq.body, { sourceIds: ['ext-v2', 'ext-gal'] });
  assert.equal(savedCallbackCount, 1);
  h.assertNodeAbsent('#modal-backdrop');
  assert.ok(h.toastHistory.some((x) => x.text.includes('全量重匹配')));

  // Saving empty chain restores default Bangumi without needsRematch toast
  needsRematch = false;
  h.clearLogs();
  h.MA.admin.openLibraryChainModal(lib, candidates, ['ext-gal'], () => { savedCallbackCount += 1; });
  await h.settle();
  await h.change('input[data-mchain-id="ext-gal"]', false);
  await h.click('#mchain-save');

  const putEmpty = h.requests.find((r) => r.pathname === '/admin/api/libraries/lib-chain-1/metadata-sources' && r.method === 'PUT');
  assert.ok(putEmpty);
  assert.deepEqual(putEmpty.body, { sourceIds: [] });
  assert.equal(savedCallbackCount, 2);
  assert.ok(h.toastHistory.some((x) => x.text === '顺延链已保存'));
});

// ---------------------------------------------------------------------------
// 8. Retained Records Vault Card & Detail Restore Banner
// ---------------------------------------------------------------------------

test('admin RetainedRecords card supports search, reset, pagination, single restore, batch restore matched, single delete, and clear all', async (t) => {
  let retainedData = {
    total: 45,
    page: 0,
    size: 20,
    matchedCount: 2,
    items: [
      {
        id: 'rec-1',
        recordKind: 'series',
        origName: '海贼王典藏版',
        origLibraryName: '本地主库',
        hasProgress: true,
        progressUserCount: 2,
        hasManualMeta: true,
        hasCustomCover: true,
        collectionCount: 1,
        readListCount: 2,
        matchedSeriesId: 's-new-1',
        matchedLibraryName: '新书库',
        matchedTarget: { seriesId: 's-new-1', name: '海贼王', libraryName: '新书库' },
        deletedAt: '2026-12-20T10:00:00Z',
      },
      {
        id: 'rec-2',
        recordKind: 'book',
        origName: '孤儿单卷',
        origFileName: 'orphan-v1.cbz',
        origLibraryName: '旧库',
        hasProgress: true,
        progressUserCount: 1,
        deletedAt: '2026-12-21T10:00:00Z',
      },
    ],
  };

  const h = await bootSpaHarness({
    url: '/admin?tab=settings',
    onApi: withDefaults((req) => {
      if (req.pathname === '/admin/api/retained-records' && req.method === 'GET') {
        const q = req.searchParams.get('q') || '';
        const page = Number(req.searchParams.get('page') || 0);
        const filtered = q
          ? retainedData.items.filter((it) => (it.origName || '').includes(q))
          : retainedData.items;
        return {
          ...retainedData,
          page,
          total: q ? filtered.length : retainedData.total,
          items: filtered,
        };
      }
      if (req.pathname === '/admin/api/retained-records/rec-1/restore' && req.method === 'POST') {
        return { ok: true };
      }
      if (req.pathname === '/admin/api/retained-records/restore-matched' && req.method === 'POST') {
        return { restoredCount: 2 };
      }
      if (req.pathname === '/admin/api/retained-records/rec-2' && req.method === 'DELETE') {
        return { ok: true };
      }
      if (req.pathname === '/admin/api/retained-records' && req.method === 'DELETE') {
        retainedData = { total: 0, page: 0, size: 20, matchedCount: 0, items: [] };
        return { ok: true };
      }
      return undefined;
    }),
  });
  t.after(() => h.dispose());

  const card = h.assertNodePresent('#admin-retained-records-card');
  assert.match(card.textContent, /共 45 条/);
  assert.match(card.textContent, /可恢复 2 条/);
  assert.match(card.textContent, /阅读进度 2 账号/);
  assert.match(card.textContent, /手工元数据/);
  assert.match(card.textContent, /自定义封面/);
  assert.match(card.textContent, /收藏夹 1/);
  assert.match(card.textContent, /阅读列表 2/);
  assert.equal(h.assertNodePresent('button[data-retained-restore="rec-1"]').disabled, false);
  assert.equal(h.assertNodePresent('button[data-retained-restore="rec-2"]').disabled, true, 'unmatched record restore button must be disabled');

  // Pagination: prev disabled on page 0, next requests page=1
  assert.equal(h.assertNodePresent('#retained-page-prev').disabled, true);
  await h.click('#retained-page-next');
  const page1Req = h.requests.filter((r) => r.pathname === '/admin/api/retained-records' && r.method === 'GET').at(-1);
  assert.equal(page1Req.searchParams.get('page'), '1');
  assert.equal(page1Req.searchParams.get('size'), '20');

  // Search & reset
  await h.input('#retained-search-input', '海贼');
  await h.submit('#retained-search-form');
  const searchReq = h.requests.filter((r) => r.pathname === '/admin/api/retained-records' && r.method === 'GET').at(-1);
  assert.equal(searchReq.searchParams.get('q'), '海贼');
  assert.equal(searchReq.searchParams.get('page'), '0');
  h.assertNodePresent('#retained-search-clear');
  await h.click('#retained-search-clear');
  const resetReq = h.requests.filter((r) => r.pathname === '/admin/api/retained-records' && r.method === 'GET').at(-1);
  assert.equal(resetReq.searchParams.get('q'), null);

  // Single restore bumps cover version and posts to /restore
  const coverVerBefore = h.MA.state.coverVer;
  await h.click('button[data-retained-restore="rec-1"]');
  assert.ok(h.requests.some((r) => r.pathname === '/admin/api/retained-records/rec-1/restore' && r.method === 'POST'));
  assert.ok(h.MA.state.coverVer > coverVerBefore);
  assert.ok(h.toastHistory.some((x) => x.text === '历史记录已恢复'));

  // Batch restore all matched (requires confirm)
  await h.click('#retained-restore-all-matched');
  await confirmDialog(h);
  assert.ok(h.requests.some((r) => r.pathname === '/admin/api/retained-records/restore-matched' && r.method === 'POST'));
  assert.ok(h.toastHistory.some((x) => x.text.includes('已恢复 2 条历史记录')));

  // Single delete (requires confirm)
  await h.click('button[data-retained-del="rec-2"]');
  await confirmDialog(h);
  assert.ok(h.requests.some((r) => r.pathname === '/admin/api/retained-records/rec-2' && r.method === 'DELETE'));
  assert.ok(h.toastHistory.some((x) => x.text === '已彻底删除该条历史记录'));

  // Clear all (requires confirm)
  await h.click('#retained-clear-all');
  await confirmDialog(h);
  assert.ok(h.requests.some((r) => r.pathname === '/admin/api/retained-records' && r.method === 'DELETE'));
  assert.match(h.assertNodePresent('#admin-retained-records-card').textContent, /暂无已移除的用户历史记录/);
});

test('detail retained-records banner isolates admin full restore from non-admin self-progress restore', async (t) => {
  // 1. Admin on /series/s-ret-1
  {
    let adminRestored = false;
    const detail = makeSeriesDetail('s-ret-1');
    const h = await bootSpaHarness({
      url: '/series/s-ret-1',
      onApi: withDefaults((req) => {
        if (req.pathname === '/admin/api/series/s-ret-1/detail') return detail;
        if (req.pathname === '/api/v1/series/s-ret-1/retained-matches') {
          if (adminRestored) {
            return { isAdmin: true, canRestore: false, records: [] };
          }
          return {
            isAdmin: true,
            canRestore: true,
            hasManualMeta: true,
            hasCustomCover: true,
            progressUserCount: 2,
            collectionCount: 1,
            readListCount: 1,
            records: [{ id: 'r1' }, { id: 'r2' }],
          };
        }
        if (req.pathname === '/api/v1/series/s-ret-1/retained-restore' && req.method === 'POST') {
          adminRestored = true;
          return { restoredCount: 2 };
        }
        return undefined;
      }),
    });
    t.after(() => h.dispose());

    const banner = h.assertNodePresent('#series-retained-banner .retained-restore-banner');
    assert.match(banner.textContent, /手工元数据/);
    assert.match(banner.textContent, /自定义封面/);
    assert.match(banner.textContent, /2 个账号阅读进度/);
    assert.equal(h.assertNodePresent('#detail-retained-restore-btn').textContent.trim(), '恢复数据记录');

    const coverVerBefore = h.MA.state.coverVer;
    await h.click('#detail-retained-restore-btn');
    const restoreReq = h.requests.find((r) => r.pathname === '/api/v1/series/s-ret-1/retained-restore' && r.method === 'POST');
    assert.ok(restoreReq);
    assert.equal(restoreReq.getHeader('X-FK115-User-Id'), 'u-admin');
    assert.ok(h.MA.state.coverVer > coverVerBefore);
    h.assertNodeAbsent('#series-retained-banner .retained-restore-banner');
    assert.ok(h.toastHistory.some((x) => x.text.includes('已恢复 2 条历史数据记录')));
  }

  // 2. Non-admin on /book/b-ret-1 only sees own reading progress restore
  {
    let selfRestored = false;
    const detail = makeBookDetail('b-ret-1', 's-ret-1');
    const h = await bootSpaHarness({
      url: '/book/b-ret-1',
      auth: { isAdmin: false, role: 'user', userId: 'u-sub', username: 'reader' },
      onApi: withDefaults((req) => {
        if (req.pathname === '/admin/api/books/b-ret-1/detail') return detail;
        if (req.pathname === '/api/v1/books/b-ret-1/retained-matches') {
          if (selfRestored) {
            return { isAdmin: false, canRestore: false, canRestoreOwnProgress: false, records: [] };
          }
          return {
            isAdmin: false,
            canRestore: false,
            canRestoreOwnProgress: true,
            records: [{ id: 'r-self', targetBookName: 'Vol 1', page: 12, completed: false }],
          };
        }
        if (req.pathname === '/api/v1/books/b-ret-1/retained-restore' && req.method === 'POST') {
          selfRestored = true;
          return { restoredCount: 1 };
        }
        return undefined;
      }),
    });
    t.after(() => h.dispose());

    const banner = h.assertNodePresent('#book-retained-banner .retained-restore-banner');
    assert.match(banner.textContent, /Vol 1（第 12 页）/);
    assert.equal(h.assertNodePresent('#detail-retained-restore-btn').textContent.trim(), '恢复我的阅读进度');

    const coverVerBefore = h.MA.state.coverVer;
    await h.click('#detail-retained-restore-btn');
    const restoreReq = h.requests.find((r) => r.pathname === '/api/v1/books/b-ret-1/retained-restore' && r.method === 'POST');
    assert.ok(restoreReq);
    assert.equal(restoreReq.getHeader('X-FK115-User-Id'), 'u-sub');
    assert.equal(h.MA.state.coverVer, coverVerBefore, 'non-admin self-progress restore must not bump cover version');
    h.assertNodeAbsent('#book-retained-banner .retained-restore-banner');
    assert.ok(h.toastHistory.some((x) => x.text === '已恢复您的历史阅读进度'));
  }
});

// ---------------------------------------------------------------------------
// 9. Metadata Data Tools: Library SQLite Export, Duplicates Log, ComicInfo ZIP & Mapping Preview
// ---------------------------------------------------------------------------

test('metadata import/export tools exclude virtual libraries, convert/export sqlite source, run HEAD-preflight native downloads, and preview/download desensitized mappings', async (t) => {
  const libs = [
    { id: 'lib-local', name: '本地书库', providerType: 'local', enabled: true },
    { id: 'lib-115', name: '115 书库', providerType: '115', enabled: true },
    { id: 'lib-union', name: '虚拟联合库', providerType: 'union', enabled: true },
    { id: 'lib-remote', name: '远端挂载库', providerType: 'remote_ma', enabled: true },
  ];
  let dupHeadBusy = true;

  const h = await bootSpaHarness({
    url: '/admin?tab=bangumi',
    onApi: withDefaults((req) => {
      if (req.pathname === '/admin/api/libraries') return libs;
      if (req.pathname === '/admin/api/metadata/convert-library-source' && req.method === 'POST') {
        return { sourceName: req.body.sourceName || '书库源', seriesCount: 42, coverCount: 80, progressCount: 15, pinnedToTop: req.body.pinToTop };
      }
      if (req.pathname === '/admin/api/metadata/export-library-source' && req.method === 'POST') {
        return mockResponse(
          200,
          new MockBlob(['SQLite format 3'], { type: 'application/octet-stream' }),
          { 'Content-Disposition': 'attachment; filename="custom-lib-export.sqlite"' },
        );
      }
      if (req.pathname === '/admin/api/metadata/export-duplicates-log' && req.method === 'HEAD') {
        if (dupHeadBusy) return mockResponse(429, null);
        return mockResponse(200, null, { 'Content-Disposition': 'attachment; filename="dup-report.txt"' });
      }
      if (req.pathname === '/admin/api/metadata/export-comicinfo-zip' && req.method === 'HEAD') {
        return mockResponse(200, null, { 'Content-Disposition': 'attachment; filename="comicinfo-batch.zip"' });
      }
      if (req.pathname === '/admin/api/metadata/mappings/export' && req.method === 'POST') {
        return {
          count: 2,
          excludedNsfw: 1,
          skippedPrivacy: 0,
          sample: [
            { key: 'title-a', rawKey: 'Title A', author: '作者甲', targetSource: 'bangumi', targetId: '1001', origin: 'manual', isNsfw: false },
          ],
          ndjson: '{"key":"title-a","targetSource":"bangumi","targetId":"1001"}\n',
        };
      }
      return undefined;
    }),
  });
  t.after(() => h.dispose());

  const dlSpy = captureAnchorDownloads(h);
  t.after(() => dlSpy.stop());

  // 1. Virtual libraries (union & remote_ma) must be excluded from physical export cards
  for (const pfx of ['libexp', 'dup', 'ci']) {
    const checkboxes = h.document.querySelectorAll(`input[data-extmeta-${pfx}-lib]`);
    assert.deepEqual(checkboxes.map((c) => c.value), ['lib-local', 'lib-115'], `${pfx} must only list physical libraries`);
  }

  // 2. Convert physical library to local offline source
  await h.change('input[data-extmeta-libexp-lib="lib-local"]', true);
  assert.equal(h.assertNodePresent('#extmeta-libexp-all-libs').checked, false);
  await h.change('#extmeta-libexp-cover-mode', 'series_only');
  await h.change('#extmeta-libexp-progress', true);
  await h.change('#extmeta-libexp-pin', false);
  await h.input('#extmeta-libexp-name', '自用迁移源');
  await h.click('#extmeta-libexp-convert-btn');

  const convReq = h.requests.find((r) => r.pathname === '/admin/api/metadata/convert-library-source' && r.method === 'POST');
  assert.ok(convReq);
  assert.deepEqual(convReq.body, {
    libraryIds: ['lib-local'],
    coverMode: 'series_only',
    includeReadingProgress: true,
    pinToTop: false,
    sourceName: '自用迁移源',
  });
  assert.ok(h.toastHistory.some((x) => x.text.includes('自用迁移源') && x.text.includes('42')));

  // 3. Export library SQLite blob download + ObjectURL revocation via virtual clock
  await h.click('#extmeta-libexp-download-btn');
  const expSqliteReq = h.requests.find((r) => r.pathname === '/admin/api/metadata/export-library-source' && r.method === 'POST');
  assert.ok(expSqliteReq);
  assert.equal(expSqliteReq.getHeader('X-FK115-User-Id'), 'u-admin');
  assert.equal(dlSpy.downloads.at(-1).download, 'custom-lib-export.sqlite');
  assert.match(dlSpy.downloads.at(-1).href, /^blob:/);
  const blobUrl = dlSpy.downloads.at(-1).href;
  await h.advanceTime(1600);
  assert.ok(h.revokedObjectUrls.includes(blobUrl), 'temporary export blob URL must be revoked after delay');

  // 4. Duplicates log HEAD preflight: 429 rate-limit error, then 200 native download
  await h.click('#extmeta-dup-export-btn');
  assert.equal(h.toastHistory.at(-1).kind, 'error');
  assert.match(h.toastHistory.at(-1).text, /已有元数据导出任务正在进行/);

  dupHeadBusy = false;
  await h.click('#extmeta-dup-export-btn');
  const dupHead = h.requests.filter((r) => r.pathname === '/admin/api/metadata/export-duplicates-log' && r.method === 'HEAD').at(-1);
  assert.ok(dupHead);
  assert.equal(dupHead.getHeader('X-FK115-UI'), '1');
  assert.equal(dupHead.getHeader('X-FK115-User-Id'), 'u-admin');
  assert.equal(dlSpy.downloads.at(-1).download, 'dup-report.txt');
  assert.equal(dlSpy.downloads.at(-1).href, '/admin/api/metadata/export-duplicates-log');

  // 5. ComicInfo.xml batch export with scope=all_scraped & filtered libraryIds
  await h.change('#extmeta-ci-scope-all', true);
  await h.change('input[data-extmeta-ci-lib="lib-115"]', true);
  await h.click('#extmeta-ci-export-btn');
  const ciHead = h.requests.find((r) => r.pathname === '/admin/api/metadata/export-comicinfo-zip' && r.method === 'HEAD');
  assert.ok(ciHead);
  assert.equal(ciHead.searchParams.get('scope'), 'all_scraped');
  assert.deepEqual(ciHead.searchParams.getAll('libraryIds'), ['lib-115']);
  assert.equal(dlSpy.downloads.at(-1).download, 'comicinfo-batch.zip');
  assert.equal(dlSpy.downloads.at(-1).href, '/admin/api/metadata/export-comicinfo-zip?scope=all_scraped&libraryIds=lib-115');

  // 6. Community desensitized mapping export: blocks empty origins, previews & downloads .ndjson
  await h.change('input[data-extmeta-export-origin="manual"]', false);
  await h.change('input[data-extmeta-export-origin="agent"]', false);
  await h.click('#extmeta-export-preview-btn');
  assert.equal(h.toastHistory.at(-1).kind, 'error');
  assert.match(h.toastHistory.at(-1).text, /请至少勾选一种绑定来源/);
  assert.equal(h.requests.some((r) => r.pathname === '/admin/api/metadata/mappings/export'), false);

  await h.change('input[data-extmeta-export-origin="manual"]', true);
  await h.change('input[data-extmeta-export-origin="agent"]', true);
  await h.change('#extmeta-export-include-nsfw', true);
  await h.click('#extmeta-export-preview-btn');

  const mapReq = h.requests.find((r) => r.pathname === '/admin/api/metadata/mappings/export' && r.method === 'POST');
  assert.ok(mapReq);
  assert.deepEqual(mapReq.body, {
    libraryIds: [],
    origins: ['manual', 'agent'],
    includeNsfw: true,
    preview: true,
  });
  const modalBody = h.assertNodePresent('#modal-body');
  assert.match(modalBody.textContent, /可导出脱敏条数：2/);
  assert.match(modalBody.textContent, /已排除 NSFW：1/);
  assert.match(modalBody.textContent, /title-a/);

  await h.click('#extmeta-export-download-btn');
  assert.equal(dlSpy.downloads.at(-1).download, 'mangaalpha-mappings.ndjson');
  const ndjsonBlobUrl = dlSpy.downloads.at(-1).href;
  assert.match(ndjsonBlobUrl, /^blob:/);
  await h.advanceTime(1600);
  assert.ok(h.revokedObjectUrls.includes(ndjsonBlobUrl));
});
