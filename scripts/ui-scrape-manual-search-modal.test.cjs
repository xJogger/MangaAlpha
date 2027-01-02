'use strict';

const test = require('node:test');
const assert = require('node:assert/strict');
const {
  bootSpaHarness,
  mockResponse,
  createDeferred,
} = require('./lib/spa-test-harness.cjs');
const {
  makeSeriesDetail,
  makeBookDetail,
  withDefaults,
  confirmDialog,
} = require('./helpers/ui-scrape-modals-test-helpers.cjs');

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
