'use strict';

const test = require('node:test');
const assert = require('node:assert/strict');
const {
  bootSpaHarness,
  mockResponse,
  createDeferred,
} = require('./lib/spa-test-harness.cjs');
const {
  makeAccountMeFixture,
  createBaseApi,
  makeOneShotDetailFixture,
  makeBookDetailFixture,
  confirmDialog,
} = require('./helpers/ui-mobile-shell-test-helpers.cjs');

// ---------------------------------------------------------------------------
// 1. Sitewide Runtime Button Audit, Client Lists & Bangumi Tracker
// ---------------------------------------------------------------------------

test('sitewide runtime button audit: confirmModal owns btn-danger, zero btn-bgm/btn-ghost, uniform action rows', async (t) => {
  const h = await bootSpaHarness({
    url: '/account',
    onApi: createBaseApi({
      me: makeAccountMeFixture({ isAdmin: true }),
      tracker: { hasToken: true, autoRefresh: true, enabled: true, nsfwMode: 'skip', records: [] },
      adminLibraries: [
        { id: 'lib-1', name: '本地库', providerType: 'local', rootPath: '/comics', enabled: true, seriesCount: 3, bookCount: 9, comicBytes: 1024 },
      ],
    }),
  });
  t.after(() => h.dispose());

  // 1. Account Bangumi tracker row: neutral 30px btn-sm, save is sole btn-primary, zero btn-bgm/btn-ghost/btn-danger
  const oauthBtn = h.assertNodePresent('#acc-bgm-oauth-start');
  assert.equal(oauthBtn.classList.contains('btn'), true);
  assert.equal(oauthBtn.classList.contains('btn-sm'), true);
  assert.equal(oauthBtn.classList.contains('btn-primary'), false);
  const clearBtn = h.assertNodePresent('#acc-bgm-clear');
  assert.equal(clearBtn.classList.contains('btn'), true);
  assert.equal(clearBtn.classList.contains('btn-sm'), true);
  assert.equal(clearBtn.classList.contains('btn-danger'), false);
  const nsfwSel = h.assertNodePresent('#acc-bgm-nsfw-mode');
  assert.equal(nsfwSel.style.height, '30px');
  const saveBtn = h.assertNodePresent('#acc-bgm-save');
  assert.equal(saveBtn.type, 'submit');
  assert.equal(saveBtn.classList.contains('btn-primary'), true);
  assert.equal(saveBtn.classList.contains('btn-sm'), true);
  h.assertNodeAbsent('.btn-bgm');
  h.assertNodeAbsent('.btn-ghost');
  h.assertNodeAbsent('.btn-danger');

  // 2. Admin libraries batch scrape dropdown uses neutral .action-menu-item (never .btn-primary / .btn-bgm)
  await h.navigateTo('/admin?tab=libraries');
  const scrapeItems = h.document.querySelectorAll('button[data-lib-batch-scrape]');
  assert.equal(scrapeItems.length, 3);
  for (const item of scrapeItems) {
    assert.equal(item.classList.contains('action-menu-item'), true);
    assert.equal(item.classList.contains('btn-primary'), false);
    assert.equal(item.classList.contains('btn-bgm'), false);
  }
  h.assertNodeAbsent('.btn-bgm');
  h.assertNodeAbsent('.btn-ghost');
  h.assertNodeAbsent('.btn-danger');

  // 3. Admin settings diagnostics row: neutral btn-sm refresh/clear + primary export link
  await h.navigateTo('/admin?tab=settings');
  const diagRefresh = h.assertNodePresent('#diag-refresh-btn');
  const diagClear = h.assertNodePresent('#diag-clear-btn');
  const diagExport = h.assertNodePresent('a[href="/admin/api/diagnostics/export"]');
  assert.equal(diagRefresh.classList.contains('btn-sm'), true);
  assert.equal(diagRefresh.classList.contains('btn-primary'), false);
  assert.equal(diagClear.classList.contains('btn-sm'), true);
  assert.equal(diagClear.classList.contains('btn-danger'), false);
  assert.equal(diagExport.classList.contains('btn-primary'), true);
  assert.equal(diagExport.classList.contains('btn-sm'), true);
  h.assertNodeAbsent('.btn-bgm');
  h.assertNodeAbsent('.btn-ghost');
  h.assertNodeAbsent('.btn-danger');

  // 4. confirmModal is the sole owner of .btn-danger (only when danger: true)
  const pDanger = h.MA.core.confirmModal('确认删除？', { title: '危险操作', danger: true });
  await h.settle();
  const okDanger = h.assertNodePresent('#confirm-ok-btn');
  assert.equal(okDanger.classList.contains('btn-danger'), true);
  assert.equal(h.document.querySelectorAll('.btn-danger').length, 1);
  await h.click(okDanger);
  assert.equal(await pDanger, true);

  const pSafe = h.MA.core.confirmModal('确认保存？', { title: '普通操作', danger: false });
  await h.settle();
  const okSafe = h.assertNodePresent('#confirm-ok-btn');
  assert.equal(okSafe.classList.contains('btn-primary'), true);
  assert.equal(okSafe.classList.contains('btn-danger'), false);
  await h.click(okSafe);
  assert.equal(await pSafe, true);
});

test('UI client lists on account and admin overview render Koharia (Android), Mihon (Android), and KMReader (iOS / macOS)', async (t) => {
  const h = await bootSpaHarness({
    url: '/account',
    onApi: createBaseApi({ me: makeAccountMeFixture({ isAdmin: true }) }),
  });
  t.after(() => h.dispose());

  const assertClientsRendered = (container, label) => {
    const text = container.textContent;
    assert.ok(text.includes('Koharia（Android）↗'), `${label} must mention Koharia（Android）↗`);
    assert.ok(text.includes('Mihon（Android）↗'), `${label} must mention Mihon（Android）↗`);
    assert.ok(text.includes('KMReader（iOS / macOS）'), `${label} must mention KMReader（iOS / macOS）`);
    assert.ok(container.querySelector('a[href="https://github.com/Mister-album/Koharia"]'), `${label} must link Koharia`);
    assert.ok(container.querySelector('a[href="https://mihon.app/"]'), `${label} must link Mihon`);
  };

  assertClientsRendered(h.assertNodePresent('#page-content'), '/account');

  await h.navigateTo('/admin?tab=overview');
  assertClientsRendered(h.assertNodePresent('#admin-tab-body'), '/admin?tab=overview');
});

test('Bangumi tracker shows volume and episode progress on series badge and account page', async (t) => {
  const progressCases = [
    { remoteVolStatus: 3, remoteEpStatus: 0, expected: '在读 · 第 3 卷' },
    { remoteVolStatus: 0, remoteEpStatus: 105, expected: '在读 · 第 105 话' },
    { remoteVolStatus: 3, remoteEpStatus: 28, expected: '在读 · 第 3 卷 · 第 28 话' },
    { remoteVolStatus: 3, remoteEpStatus: 28, remotePrivate: true, expected: '在读 · 第 3 卷 · 第 28 话 · 私密' },
  ];
  const records = progressCases.map(({ expected, ...progress }, i) => ({
    ...progress,
    bgmSubjectId: i + 1,
    status: 'synced',
    remoteType: 3,
  }));

  const h = await bootSpaHarness({
    url: '/account',
    onApi: createBaseApi({
      me: makeAccountMeFixture({ isAdmin: false }),
      tracker: { records },
    }),
  });
  t.after(() => h.dispose());

  // 1. Series tracker badge rendering for all 4 combinations
  const probe = h.document.createElement('div');
  records.forEach((record, i) => {
    probe.innerHTML = h.MA.core.renderSeriesTrackerBadge(record);
    const badge = probe.querySelector('.badge-success');
    assert.ok(badge, `expected .badge-success for case ${i}`);
    assert.equal(badge.textContent, `BGM 追踪：${progressCases[i].expected}`);
  });

  // 2. Account page tracker table renders identical progress text & isolation copy
  const content = h.assertNodePresent('#page-content');
  const trackerTable = content.querySelectorAll('table').find((table) =>
    table.querySelectorAll('th').some((th) => th.textContent === '远端进度'));
  assert.ok(trackerTable, 'expected Bangumi tracker table on /account');
  const accountProgress = trackerTable.querySelector('tbody').querySelectorAll('tr')
    .map((row) => row.querySelectorAll('td')[3].textContent);
  assert.deepEqual(accountProgress, progressCases.map(({ expected }) => expected));
  assert.ok(
    content.textContent.includes('绑定你自己的 Bangumi 账号后，至少读完一卷或一话（标为已读）时会自动将卷 / 话进度单向同步到你的 Bangumi 收藏（仅翻页未读完不会触发同步，且与其他用户的进度和账号完全隔离）。'),
    'account page must display per-user Bangumi sync isolation explanation',
  );
});

test('detail-cta buttons on series and book pages share uniform .btn sizing with exactly one primary button', async (t) => {
  const h = await bootSpaHarness({
    url: '/series/s1',
    onApi: createBaseApi({
      custom: (req) => {
        if (req.pathname === '/admin/api/series/s1/detail') {
          return {
            series: { id: 's1', booksCount: 2, booksReadCount: 0, booksInProgressCount: 0, metadata: { title: '测试系列' } },
            rawMeta: { coverSource: 'auto' },
            originalName: '测试系列',
            relativePath: '测试系列',
            totalSize: '10 MB',
            library: { id: 'lib-1', name: '本地库', providerType: 'local' },
            books: [
              { id: 'b1', name: 'Vol 1.cbz', size: '5 MB', number: 1, media: { pagesCount: 20 } },
              { id: 'b2', name: 'Vol 2.cbz', size: '5 MB', number: 2, media: { pagesCount: 20 } },
            ],
            bookExtras: {},
          };
        }
        if (req.pathname === '/admin/api/books/b1/detail') {
          return makeBookDetailFixture();
        }
        return undefined;
      },
    }),
  });
  t.after(() => h.dispose());

  // 1. Series detail .detail-cta
  const seriesCta = h.assertNodePresent('.detail-cta');
  const seriesButtons = seriesCta.querySelectorAll('.btn');
  assert.ok(seriesButtons.length >= 4, 'expected read, collections, mark-read, and action-menu trigger buttons');
  for (const btn of seriesButtons) {
    assert.equal(btn.classList.contains('btn-lg'), false, `series button ${btn.id || btn.textContent} must not use btn-lg`);
    assert.equal(btn.classList.contains('btn-sm'), false, `series button ${btn.id || btn.textContent} must not use btn-sm`);
    assert.equal(btn.classList.contains('btn-danger'), false);
    assert.equal(btn.classList.contains('btn-bgm'), false);
  }
  assert.equal(seriesCta.querySelectorAll('.btn-primary').length, 1);

  // 2. Book detail .detail-cta
  await h.navigateTo('/book/b1');
  const bookCta = h.assertNodePresent('.detail-cta');
  const bookButtons = bookCta.querySelectorAll('.btn');
  assert.ok(bookButtons.length >= 5, 'expected read, prev, next, readlist, mark-read, and action-menu trigger');
  for (const btn of bookButtons) {
    assert.equal(btn.classList.contains('btn-lg'), false, `book button ${btn.id || btn.textContent} must not use btn-lg`);
    assert.equal(btn.classList.contains('btn-sm'), false, `book button ${btn.id || btn.textContent} must not use btn-sm`);
    assert.equal(btn.classList.contains('btn-danger'), false);
    assert.equal(btn.classList.contains('btn-bgm'), false);
  }
  assert.equal(bookCta.querySelectorAll('.btn-primary').length, 1);
});

// ---------------------------------------------------------------------------
// 2. Create-Library Modal, Browse Filter Bar & Admin Bangumi / Jobs Tabs
// ---------------------------------------------------------------------------

test('create-library modal replaces permanent form, places sole primary CTA in batch bar/empty state, and jumps scrape to jobs', async (t) => {
  let currentLibs = [];
  const h = await bootSpaHarness({
    url: '/admin?tab=libraries',
    clearBootLogs: true,
    onApi: createBaseApi({
      adminLibraries: () => currentLibs,
      custom: (req) => {
        if (req.pathname === '/admin/api/localfs/probe' && req.method === 'POST') {
          return { watchRecommended: true, fsType: 'ext4' };
        }
        if (req.pathname === '/admin/api/libraries' && req.method === 'POST') {
          currentLibs = [
            {
              id: 'lib-1',
              name: req.body.name,
              providerType: req.body.providerType,
              rootPath: req.body.rootPath,
              enabled: true,
              seriesCount: 5,
              bookCount: 12,
              comicBytes: 512,
            },
          ];
          return { id: 'lib-1' };
        }
        if (req.pathname === '/admin/api/metadata/scrape' && req.method === 'POST') {
          return { runId: 'scrape-1', status: 'queued' };
        }
        if (req.pathname === '/admin/api/bangumi/scrape' && req.method === 'POST') {
          return { runId: 'bgm-1', status: 'queued' };
        }
        return undefined;
      },
    }),
  });
  t.after(() => h.dispose());

  // 1. 0-library empty state shows primary "+ 新增书库" button and no inline form
  const body = h.assertNodePresent('#admin-tab-body');
  h.assertNodeAbsent('#nl-create-btn');
  assert.deepEqual(
    body.querySelectorAll('button').map((b) => b.textContent.trim()),
    ['+ 新增书库'],
    '0-library empty state must only render the modal trigger button',
  );
  assert.equal(body.querySelectorAll('form, select').length, 0);
  const emptyCreateBtn = h.assertNodePresent('#lib-create-open-btn');
  assert.equal(emptyCreateBtn.textContent.trim(), '+ 新增书库');
  assert.equal(emptyCreateBtn.classList.contains('btn-primary'), true);

  // 2. Open modal, create local library -> closes modal and reloads list
  await h.click(emptyCreateBtn);
  h.assertNodePresent('#nl-provider');
  await h.change('#nl-provider', 'local');
  await h.input('#nl-name', '本地漫画库');
  await h.input('#nl-local-path', '/comics');
  await h.click('#nl-create-btn');

  h.assertNodeAbsent('#nl-create-btn', 'modal must close automatically after creating library');
  const postLib = h.requests.find((r) => r.pathname === '/admin/api/libraries' && r.method === 'POST');
  assert.ok(postLib, 'must POST /admin/api/libraries');
  assert.equal(postLib.body.name, '本地漫画库');
  assert.equal(postLib.body.providerType, 'local');
  assert.equal(postLib.body.rootPath, '/comics');

  // 3. Non-empty library list: batch bar + card primary buttons & dropdown scrape actions
  const batchBar = h.assertNodePresent('.lib-batch-bar');
  assert.deepEqual(
    batchBar.querySelectorAll('.btn-primary').map((btn) => btn.id),
    ['lib-batch-sweep', 'lib-create-open-btn'],
  );
  const batchActions = batchBar.querySelector('.series-books-batch-actions');
  assert.ok(batchActions, 'expected .series-books-batch-actions inside .lib-batch-bar');
  const scrapeButtons = batchActions.querySelectorAll('button[data-lib-batch-scrape]');
  assert.deepEqual(
    scrapeButtons.map((btn) => btn.getAttribute('data-lib-batch-scrape')),
    ['incremental', 'retry_unmatched', 'force'],
  );
  assert.equal(batchActions.children[batchActions.children.length - 1].id, 'lib-create-open-btn');
  assert.equal(h.assertNodePresent('#lib-batch-scan').classList.contains('btn-primary'), false);
  assert.equal(scrapeButtons[1].classList.contains('btn-bgm'), false);

  const libCard = h.assertNodePresent('.lib-card');
  assert.equal(libCard.querySelectorAll('.btn-primary').length, 1);
  assert.equal(libCard.querySelector('.btn-primary').getAttribute('data-lib-sweep'), 'lib-1');
  assert.equal(libCard.querySelectorAll('.btn-danger').length, 0);
  assert.equal(libCard.querySelectorAll('.btn-bgm').length, 0);

  // 4. Selecting library and clicking batch scrape navigates to /admin?tab=jobs&section=scrapes
  await h.change('input[data-lib-select="lib-1"]', true);
  await h.click(scrapeButtons[1]);
  assert.equal(h.window.location.pathname + h.window.location.search, '/admin?tab=jobs&section=scrapes');
});

test('browse filter bar stays compact and keeps advanced filters collapsed by default even with URL params', async (t) => {
  const h = await bootSpaHarness({
    url: '/libraries?tag=%E7%A7%91%E5%B9%BB&author=%E6%B5%A6%E6%B3%BD%E7%9B%B4%E6%A0%91',
    auth: { userId: 'u1', username: 'reader', role: 'user', isAdmin: false },
    onApi: createBaseApi({
      libraries: [{ id: 'lib-1', name: '主库', providerType: 'local' }],
      custom: (req) => {
        if (req.pathname === '/api/v1/series') {
          return { content: [{ id: 's1', name: '20世纪少年' }], totalElements: 1, totalPages: 1 };
        }
        return undefined;
      },
    }),
  });
  t.after(() => h.dispose());

  // Advanced filter panel defaults to hidden even when URL has active tag + author filters
  const advPanel = h.assertNodePresent('#filter-advanced-panel');
  const advToggle = h.assertNodePresent('#f-adv-toggle');
  assert.equal(advPanel.hidden, true, 'advanced filter panel must stay collapsed by default even with active URL filters');
  assert.equal(advToggle.getAttribute('aria-expanded'), 'false');
  assert.equal(advToggle.textContent, '高级筛选 (2) ▾');
  assert.equal(advToggle.classList.contains('filter-adv-active'), true);

  // Active filter chips remain visible outside collapsed drawer
  const chips = h.assertNodePresent('#f-active');
  assert.ok(chips.innerHTML.includes('标签<strong>科幻</strong>'));
  assert.ok(chips.innerHTML.includes('作者<strong>浦泽直树</strong>'));
  assert.equal(chips.querySelectorAll('[data-filter-clear]').length, 2);

  // Clicking toggle expands and collapses cleanly
  await h.click(advToggle);
  assert.equal(advPanel.hidden, false);
  assert.equal(advToggle.getAttribute('aria-expanded'), 'true');
  assert.equal(advToggle.textContent, '高级筛选 (2) ▴');

  await h.click(advToggle);
  assert.equal(advPanel.hidden, true);
  assert.equal(advToggle.getAttribute('aria-expanded'), 'false');
  assert.equal(advToggle.textContent, '高级筛选 (2) ▾');

  // Compact primary apply button + neutral reset button
  assert.equal(h.assertNodePresent('#f-apply').classList.contains('btn-primary'), true);
  assert.equal(h.assertNodePresent('#f-reset').classList.contains('btn-primary'), false);
});

test('admin Bangumi tab skips scrape-runs fetches while admin Jobs orders all 6 cards, badges single-lib runs only, bumps coverVer once, and stops polling when idle', async (t) => {
  const libsFixture = [
    { id: 'lib-wd', name: '云盘漫画', providerType: 'webdav', webdavAccountName: 'NAS-DAV', enabled: true },
    { id: 'lib-local', name: '本地珍藏', providerType: 'local', enabled: true },
  ];
  let bgmRuns = [
    {
      id: 'bgm-single',
      libraryId: 'lib-wd',
      libraryName: '云盘漫画',
      mode: 'incremental:offline',
      status: 'running',
      totalSeries: 10,
      processedSeries: 4,
      matchedCount: 3,
      unmatchedCount: 1,
      skippedCount: 0,
      startedAt: '2026-11-29T10:00:00Z',
    },
    {
      id: 'bgm-all',
      libraryId: null,
      libraryName: '全部未隐藏书库',
      mode: 'incremental:offline',
      status: 'success',
      totalSeries: 20,
      processedSeries: 20,
      matchedCount: 18,
      unmatchedCount: 2,
      skippedCount: 0,
      startedAt: '2026-11-29T08:00:00Z',
    },
  ];
  let extRuns = {
    runs: [
      {
        id: 'ext_single_local',
        libraryId: 'lib-local',
        libraryIds: ['lib-local'],
        libraryName: '本地珍藏',
        providerType: 'local',
        mode: 'force',
        allowOnline: false,
        status: 'success',
        totalSeries: 8,
        processedSeries: 8,
        matchedCount: 8,
        unmatchedCount: 0,
        skippedCount: 0,
        startedAt: '2026-11-29T11:00:00Z',
      },
      {
        id: 'ext_multi',
        libraryId: '',
        libraryIds: ['lib-wd', 'lib-local'],
        libraryName: '云盘漫画、本地珍藏',
        mode: 'incremental',
        allowOnline: false,
        status: 'success',
        totalSeries: 30,
        processedSeries: 30,
        matchedCount: 25,
        unmatchedCount: 5,
        skippedCount: 0,
        startedAt: '2026-11-29T09:00:00Z',
      },
    ],
  };
  let coverJobs = [{ id: 'cover-job', status: 'success', completedAt: '2026-11-29T12:00:00Z' }];

  const h = await bootSpaHarness({
    url: '/admin?tab=bangumi',
    onApi: createBaseApi({
      adminLibraries: () => libsFixture,
      custom: (req) => {
        if (req.pathname === '/admin/api/bangumi/runs') return bgmRuns;
        if (req.pathname === '/admin/api/metadata/scrape-runs') return extRuns;
        if (req.pathname === '/admin/api/cover-jobs') return coverJobs;
        return undefined;
      },
    }),
  });
  t.after(() => h.dispose());

  // 1. /admin?tab=bangumi must NOT fetch /bangumi/runs or /metadata/scrape-runs
  assert.equal(
    h.requests.some((r) => r.pathname === '/admin/api/bangumi/runs' || r.pathname === '/admin/api/metadata/scrape-runs'),
    false,
    'renderAdminBangumi must not fetch scrape runs',
  );
  h.assertNodeAbsent('#extmeta-runs-card');
  const bgmBody = h.assertNodePresent('#admin-tab-body');
  assert.equal(
    bgmBody.querySelectorAll('h3').some((el) => /刮削(?:任务|记录|历史)/.test(el.textContent)),
    false,
    'renderAdminBangumi must not render any scrape runs heading',
  );
  h.assertNodePresent('.stat-grid.stat-grid-4');

  // 2. Navigate to /admin?tab=jobs: fetches scrape runs, bumps cover version, renders all 6 cards in exact order
  h.clearLogs();
  await h.navigateTo('/admin?tab=jobs');
  assert.ok(h.requests.some((r) => r.pathname === '/admin/api/bangumi/runs'));
  assert.ok(h.requests.some((r) => r.pathname === '/admin/api/metadata/scrape-runs'));

  const coverVersion = h.localStorage.getItem('fk115_cover_ver_u-admin');
  assert.ok(Number(coverVersion) > 0, 'completed cover job must persist a bumped cover version');

  const jobsHtml = h.assertNodePresent('#admin-tab-body').innerHTML;
  const order = [
    jobsHtml.indexOf('id="job-sec-kobo"'),
    jobsHtml.indexOf('id="job-sec-pipelines"'),
    jobsHtml.indexOf('id="job-sec-scans"'),
    jobsHtml.indexOf('id="job-sec-scrapes"'),
    jobsHtml.indexOf('id="job-sec-covers"'),
    jobsHtml.indexOf('id="job-sec-maint"'),
  ];
  assert.ok(order.every((pos) => pos >= 0), 'all 6 job cards must render');
  for (let i = 1; i < order.length; i += 1) {
    assert.ok(order[i] > order[i - 1], `job card ${i} must appear after ${i - 1}`);
  }

  // Single-lib runs attach storage source badges; multi-lib & all-lib runs do not
  const scrapeSection = h.assertNodePresent('#job-sec-scrapes');
  const scrapeHtml = scrapeSection.innerHTML;
  assert.match(scrapeHtml, /<strong>本地珍藏<\/strong>\s*<span class="badge">本地 \/ SMB<\/span>/);
  assert.match(scrapeHtml, /<strong>云盘漫画<\/strong>\s*<span class="badge">WebDAV · NAS-DAV<\/span>/);
  assert.match(scrapeHtml, /<td><strong>云盘漫画、本地珍藏<\/strong><\/td>/);
  assert.match(scrapeHtml, /<td><strong>全部未隐藏书库<\/strong><\/td>/);

  // 3. Active running scrape polls at 2400ms and does NOT double-bump cover version
  h.clearLogs();
  await h.advanceTime(2399);
  assert.equal(h.requests.length, 0, 'poll must not fire before 2400ms interval');
  await h.advanceTime(1);
  assert.ok(h.requests.some((r) => r.pathname === '/admin/api/metadata/scrape-runs'), 'active scrape run must trigger 2400ms live poll');
  assert.equal(h.localStorage.getItem('fk115_cover_ver_u-admin'), coverVersion, 'same cover job completion must not bump cover version again');

  // 4. Transitioning to idle stops polling completely
  bgmRuns = [];
  extRuns = { runs: [] };
  coverJobs = [];
  h.clearLogs();
  await h.advanceTime(2400);
  assert.ok(h.requests.length > 0, 'poll fetches updated idle jobs');
  h.clearLogs();
  await h.advanceTime(10000);
  assert.equal(h.requests.length, 0, 'idle jobs must call stopPolling and issue zero further polls');
});

// ---------------------------------------------------------------------------
// 3. Series Summary Fallback, One-Shot Cards & One-Shot Integrated Detail
// ---------------------------------------------------------------------------

test('series detail renders first-volume summary fallback with source number and deduplicated book-aggregated tags', async (t) => {
  let seriesSummary = '系列自身简介';
  let seriesTags = ['科幻', 'Both'];
  let booksMetaSummary = '首卷简介';
  let booksMetaTags = ['both', '卷级专属', '悬疑'];

  const h = await bootSpaHarness({
    url: '/series/s-agg',
    auth: { userId: 'u-reader', username: 'reader', role: 'user', isAdmin: false },
    onApi: createBaseApi({
      custom: (req) => {
        if (req.pathname === '/admin/api/series/s-agg/detail') {
          return {
            series: {
              id: 's-agg',
              oneshot: false,
              booksCount: 2,
              booksReadCount: 0,
              booksInProgressCount: 0,
              metadata: { title: '系列作品', summary: seriesSummary, tags: seriesTags },
              booksMetadata: { summary: booksMetaSummary, summaryNumber: '01A', tags: booksMetaTags },
            },
            rawMeta: { coverSource: 'auto', authors: [] },
            originalName: '系列作品',
            relativePath: '系列作品',
            totalSize: '20 MB',
            library: { id: 'lib-1', name: '主库', providerType: 'local' },
            books: [
              { id: 'b1', name: 'Vol 1.cbz', size: '10 MB', number: 1, media: { pagesCount: 20 } },
              { id: 'b2', name: 'Vol 2.cbz', size: '10 MB', number: 2, media: { pagesCount: 20 } },
            ],
            bookExtras: {},
          };
        }
        return undefined;
      },
    }),
  });
  t.after(() => h.dispose());

  // 1. Series summary present -> no fallback note, case-insensitive tag deduplication
  h.assertNodeAbsent('#series-summary-fallback');
  const content = h.assertNodePresent('#page-content');
  assert.ok(content.textContent.includes('系列自身简介'));
  assert.equal(content.textContent.includes('简介来自第'), false);

  const tagsGroup = h.assertNodePresent('#series-tags-group');
  assert.equal(tagsGroup.querySelectorAll('a.chip').length, 4, 'duplicate "both" must deduplicate against "Both"');
  const aggTagLinks = tagsGroup.querySelectorAll('a.chip-book-agg');
  assert.equal(aggTagLinks.length, 2, 'only book-exclusive tags carry .chip-book-agg');
  assert.equal(aggTagLinks[0].getAttribute('title'), '聚合自分卷标签');
  assert.equal(aggTagLinks[0].getAttribute('href'), `/libraries?tag=${encodeURIComponent('卷级专属')}`);
  assert.equal(aggTagLinks[1].getAttribute('href'), `/libraries?tag=${encodeURIComponent('悬疑')}`);

  // 2. Empty series summary -> falls back to booksMetadata.summary with volume source number
  seriesSummary = '';
  seriesTags = [];
  booksMetaSummary = '来自首卷的剧情简介';
  booksMetaTags = ['仅分卷标签'];
  await h.navigateTo('/series/s-agg');

  const fallbackWrap = h.assertNodePresent('#series-summary-fallback');
  assert.ok(fallbackWrap.textContent.includes('来自首卷的剧情简介'));
  assert.ok(fallbackWrap.textContent.includes('简介来自第 01A 卷'));
  const bookOnlyTag = h.assertNodePresent('#series-tags-group a.chip-book-agg');
  assert.equal(bookOnlyTag.getAttribute('href'), `/libraries?tag=${encodeURIComponent('仅分卷标签')}`);
});

test('one-shot poster cards keep badge + subtitle even with origDiff, bypass merged versions URL, and match on collection detail', async (t) => {
  const oneShotItem = {
    id: 'os-1',
    name: '[藤本树] Look Back.cbz',
    oneshot: true,
    booksCount: 1,
    booksUnreadCount: 1,
    booksReadCount: 0,
    bgmSubjectId: 339991,
    bgmScore: 8.8,
    libraryId: 'lib-1',
    metadata: { title: '蓦然回首' },
  };
  const multiVolItem = {
    id: 'ser-2',
    name: '[藤本树] Chainsaw Man',
    oneshot: false,
    booksCount: 18,
    booksUnreadCount: 3,
    booksReadCount: 15,
    bgmSubjectId: 267419,
    bgmScore: 8.4,
    libraryId: 'lib-1',
    metadata: { title: '链锯人' },
  };

  const h = await bootSpaHarness({
    url: '/libraries',
    localStorage: { fk115_merge_bangumi: '1' },
    onApi: createBaseApi({
      libraries: [{ id: 'lib-1', name: '本地单篇库', providerType: 'local' }],
      custom: (req) => {
        if (req.pathname === '/admin/api/bookshelf/series' || req.pathname === '/api/v1/series') {
          return { content: [oneShotItem, multiVolItem], totalElements: 2, totalPages: 1 };
        }
        if (req.pathname === '/api/v1/collections/c1') {
          return { id: 'c1', name: '短篇收藏', ordered: false };
        }
        if (req.pathname === '/api/v1/collections/c1/series') {
          return { content: [oneShotItem] };
        }
        return undefined;
      },
    }),
  });
  t.after(() => h.dispose());

  const cards = h.document.querySelectorAll('#library-cards a.poster-card');
  assert.equal(cards.length, 2);

  // One-shot card bypasses ?versions=1, keeps bottom-left badge & "单篇 · origDiff" subtitle
  const osCard = cards[0];
  assert.equal(osCard.getAttribute('href'), '/series/os-1');
  assert.equal(osCard.getAttribute('data-series-id'), 'os-1');
  assert.equal(osCard.getAttribute('data-oneshot'), '1');
  assert.equal(osCard.querySelector('.poster-badge-bottom-left').textContent, '单篇');
  assert.equal(osCard.querySelector('.poster-badge-top-left').textContent, '★ 8.8');
  assert.equal(osCard.querySelector('.poster-badge-top-right').textContent, '1');
  assert.equal(osCard.querySelector('.poster-sub').textContent, '单篇 · [藤本树] Look Back.cbz');

  // Multi-volume card keeps ?versions=1 under merge mode and has no one-shot badge
  const multiCard = cards[1];
  assert.equal(multiCard.getAttribute('href'), '/series/ser-2?versions=1');
  assert.equal(Boolean(multiCard.querySelector('.poster-badge-bottom-left')), false);
  assert.equal(multiCard.querySelector('.poster-sub').textContent, '[藤本树] Chainsaw Man');

  // Collection detail renders identical one-shot badge and subtitle
  await h.navigateTo('/collections/c1');
  const colCard = h.assertNodePresent('[data-series-id="os-1"]');
  assert.equal(colCard.querySelector('.poster-badge-bottom-left').textContent, '单篇');
  assert.equal(colCard.querySelector('.poster-sub').textContent, '单篇 · [藤本树] Look Back.cbz');
});

test('one-shot integrated /series/{id} view hides volume list, honors union active flag, unlocks encrypted archive, saves atomic grouped metadata, and preserves /book/{id} deep link', async (t) => {
  let detailFixture = makeOneShotDetailFixture();
  const h = await bootSpaHarness({
    url: '/series/s-os',
    clearBootLogs: true,
    onApi: createBaseApi({
      custom: (req) => {
        if (req.pathname === '/admin/api/series/s-os/detail') return structuredClone(detailFixture);
        if (req.pathname === '/admin/api/books/b-os/unlock' && req.method === 'POST') {
          return { ok: true, bookId: 'b-os', pageCount: 42 };
        }
        if (req.pathname === '/admin/api/books/b-os/comicinfo/refresh' && req.method === 'POST') {
          return { status: 'parsed' };
        }
        if (req.pathname === '/admin/api/maintenance-jobs' && req.method === 'POST') {
          return { id: 'mj-1', status: 'queued' };
        }
        if (req.pathname === '/admin/api/series/s-os/oneshot-metadata' && req.method === 'PATCH') {
          return { ok: true };
        }
        if (req.pathname === '/api/v1/series/s-os/metadata' && req.method === 'PATCH') {
          if (req.body && 'readingDirection' in req.body) {
            detailFixture.rawMeta.readingDirection = req.body.readingDirection;
          }
          return { ok: true };
        }
        if (req.pathname === '/admin/api/books/b-os/detail') {
          return {
            ...structuredClone(detailFixture.oneShotBookDetail),
            seriesId: 's-os',
            seriesTitle: '蓦然回首',
            libraryName: '联合单篇库',
            providerType: 'union',
          };
        }
        return undefined;
      },
    }),
  });
  t.after(() => h.dispose());

  // 1. Volume list card MUST be hidden
  h.assertNodeAbsent('#series-books-section', 'redundant 1-book volume list must be hidden in one-shot view');
  assert.equal(h.document.querySelectorAll('[data-book-row]').length, 0);
  const pageContent = h.assertNodePresent('#page-content');
  assert.equal(
    pageContent.querySelectorAll('h2, h3').some((el) => /分卷列表|单册列表/.test(el.textContent)),
    false,
    'one-shot view must not render any volume list heading',
  );

  // 2. Book core facts, independent Bgm/Ext badges, encrypted notice & union active layer
  const facts = h.assertNodePresent('#oneshot-book-facts');
  assert.ok(pageContent.innerHTML.includes('<div class="book-meta-fact-val">CBZ '));
  assert.ok(facts.textContent.includes('application/zip'));
  assert.ok(facts.textContent.includes('42 页'));
  assert.ok(facts.textContent.includes('18 MB'));
  assert.ok(facts.textContent.includes('S-1'));
  assert.ok(facts.textContent.includes('2024-05-01'));
  assert.ok(facts.textContent.includes('978-4-08-882822-0'));
  assert.ok(pageContent.textContent.includes('单卷 Bangumi #901 ↗'));
  assert.ok(pageContent.textContent.includes('单卷扩展源：扩展图库 #entry-7'));
  assert.ok(pageContent.textContent.includes('加密归档 · 未解锁'));
  h.assertNodePresent('#oneshot-encrypt-notice');

  const unionBox = h.assertNodePresent('#oneshot-union-sources');
  const unionBadges = unionBox.querySelectorAll('.badge');
  assert.equal(unionBadges[0].textContent, '生效层 #1');
  assert.equal(unionBadges[0].classList.contains('badge-success'), true);
  assert.equal(unionBadges[1].textContent, '备用层 #2');
  assert.equal(unionBadges[1].classList.contains('badge-success'), false);

  // 3. CTA obeys uniform 36px .btn contract
  const cta = h.assertNodePresent('.detail-cta');
  assert.equal(cta.querySelectorAll('.btn-primary').length, 1);
  for (const btn of cta.querySelectorAll('.btn')) {
    assert.equal(btn.classList.contains('btn-sm'), false);
    assert.equal(btn.classList.contains('btn-lg'), false);
    assert.equal(btn.classList.contains('btn-danger'), false);
    assert.equal(btn.classList.contains('btn-bgm'), false);
  }
  assert.ok(h.assertNodePresent('[data-oneshot-read-link]').textContent.includes('继续阅读（第 12 页）'));

  // 4. Encrypted archive unlock modal preserves exact password whitespace
  await h.click('#btn-oneshot-unlock-archive');
  await h.input('#unlock-archive-password', 'secret pass ');
  await h.click('#unlock-archive-submit');
  const unlockReq = h.requests.find((r) => r.pathname === '/admin/api/books/b-os/unlock' && r.method === 'POST');
  assert.ok(unlockReq, 'must POST unlock request');
  assert.deepEqual(unlockReq.body, { password: 'secret pass ' });

  // 5. Admin management menu actions (ComicInfo refresh & index rebuild)
  h.assertNodePresent('#btn-oneshot-bind-bangumi');
  h.assertNodePresent('#btn-oneshot-manage-cover');
  h.assertNodePresent('#btn-oneshot-refresh-comicinfo');
  h.assertNodePresent('#btn-oneshot-rebuild-index');
  assert.ok(h.assertNodePresent('#series-oneshot-toggle').textContent.includes('已开启'));

  await h.click('#btn-oneshot-refresh-comicinfo');
  assert.ok(h.requests.some((r) => r.pathname === '/admin/api/books/b-os/comicinfo/refresh' && r.method === 'POST'));

  await h.click('#btn-oneshot-rebuild-index');
  const idxReq = h.requests.find((r) => r.pathname === '/admin/api/maintenance-jobs' && r.method === 'POST');
  assert.ok(idxReq, 'rebuild index must POST /admin/api/maintenance-jobs');
  assert.deepEqual(idxReq.body, { operation: 'series_index', seriesId: 's-os', force: true });
  assert.equal(h.window.location.pathname + h.window.location.search, '/admin?tab=jobs&section=maint');

  // 6. Atomic grouped metadata edit submits single PATCH /admin/api/series/{id}/oneshot-metadata
  await h.navigateTo('/series/s-os');
  await h.click('#btn-edit-meta');
  h.assertNodePresent('#os-meta-group-series');
  h.assertNodePresent('#os-meta-group-book');
  const oneShotDirection = h.assertNodePresent('#em-dir');
  assert.deepEqual(
    oneShotDirection.options.map((opt) => opt.value),
    ['', 'RIGHT_TO_LEFT', 'LEFT_TO_RIGHT', 'WEBTOON', 'VERTICAL'],
  );
  assert.equal(oneShotDirection.value, 'RIGHT_TO_LEFT');
  assert.equal(h.assertNodePresent('#bm-edit-authors').value, '', 'book authors must not inherit series author');

  await h.change(oneShotDirection, '');
  await h.input('#em-sum', '新作品简介');
  await h.change('#em-sum-lock', true);
  await h.input('#bm-edit-summary', '新单卷简介');
  await h.input('#bm-edit-number', 'OS-2');
  await h.input('#bm-edit-tags', '新卷标\n精装');
  await h.change('#bm-edit-summary-lock', true);
  await h.change('#bm-edit-clear-numberSort', true);
  await h.click('#em-save');

  const atomicReq = h.requests.find((r) => r.pathname === '/admin/api/series/s-os/oneshot-metadata' && r.method === 'PATCH');
  assert.ok(atomicReq, 'must submit atomic PATCH to /admin/api/series/s-os/oneshot-metadata');
  assert.equal(atomicReq.body.title, undefined, 'untouched locked series title must not be overwritten');
  assert.equal(atomicReq.body.summary, '新作品简介');
  assert.equal(atomicReq.body.summaryLock, true);
  assert.equal(atomicReq.body.readingDirection, '');
  assert.deepEqual(atomicReq.body.bookPatch, {
    bookId: 'b-os',
    number: 'OS-2',
    clearNumberSort: true,
    tags: ['新卷标', '精装'],
    summary: '新单卷简介',
    summaryLock: true,
  });

  // 7. Scoped non-admin reader with only fallback layer (active:false) must NOT label it 生效层
  h.setAuth({ userId: 'u-reader', username: 'reader', role: 'user', isAdmin: false, showNsfw: true });
  detailFixture = makeOneShotDetailFixture();
  detailFixture.oneShotBookDetail.unionSources = [
    { sourceLibraryName: '备用层', providerType: 'local', sourceSize: 18000000, active: false },
  ];
  await h.navigateTo('/series/s-os');
  const scopedUnion = h.assertNodePresent('#oneshot-union-sources');
  assert.equal(scopedUnion.textContent.includes('生效层'), false);
  assert.ok(scopedUnion.textContent.includes('备用层 #1'));
  assert.equal(scopedUnion.querySelector('.badge').classList.contains('badge-success'), false);
  h.assertNodePresent('#btn-oneshot-unlock-archive', 'non-admin reader still gets archive unlock button');

  // 8. Disabling oneShotOverride restores regular volume list & series direction reset
  h.setAuth({ userId: 'u-admin', username: 'admin', role: 'admin', isAdmin: true, showNsfw: true });
  detailFixture = makeOneShotDetailFixture({
    effectiveOneShot: false,
    oneShotOverride: false,
  });
  detailFixture.series.oneshot = false;
  delete detailFixture.oneShotBookDetail;
  await h.navigateTo('/series/s-os');
  h.assertNodePresent('#series-books-section', 'disabling one-shot must restore volume list card');

  await h.click('#btn-edit-meta');
  const seriesDir = h.assertNodePresent('#em-dir');
  assert.deepEqual(seriesDir.options.map((opt) => opt.value), ['', 'RIGHT_TO_LEFT', 'LEFT_TO_RIGHT', 'WEBTOON', 'VERTICAL']);
  await h.change(seriesDir, '');
  await h.click('#em-save');
  const dirReset = h.requests.find((r) => r.pathname === '/api/v1/series/s-os/metadata' && r.method === 'PATCH');
  assert.ok(dirReset, 'must PATCH /api/v1/series/s-os/metadata');
  assert.equal(dirReset.body.readingDirection, '');

  await h.click('#btn-edit-meta');
  const reopenedDir = h.assertNodePresent('#em-dir');
  assert.equal(reopenedDir.value, '');
  assert.equal(reopenedDir.options[0].textContent, '未指定（沿用阅读器默认）');
  h.MA.core.closeModal();

  // 9. /book/{id} deep-link remains intact and links back to "返回作品" for one-shots
  detailFixture = makeOneShotDetailFixture();
  await h.navigateTo('/book/b-os');
  assert.ok(h.assertNodePresent('#page-content').textContent.includes('← 返回作品：蓦然回首'));
  h.assertNodePresent('#bk-unlock-archive');
});

test('one-shot cover modal syncs bangumi coverSource to auto, stale async callbacks guard route switches, and NSFW edit emits non-Bangumi notice', async (t) => {
  let coverSource = 'bangumi';
  let detail404 = false;
  let holdMap = null;

  const h = await bootSpaHarness({
    url: '/series/s-os',
    auth: { userId: 'u-admin', username: 'admin', role: 'admin', isAdmin: true, showNsfw: false },
    onApi: createBaseApi({
      custom: (req) => {
        if (holdMap && holdMap.has(req.pathname)) {
          return holdMap.get(req.pathname).promise;
        }
        if (req.pathname === '/admin/api/series/s-os/detail') {
          if (detail404) return mockResponse(404, { code: 'NOT_FOUND', message: 'Series not found' });
          const fix = makeOneShotDetailFixture();
          fix.rawMeta.coverSource = coverSource;
          return fix;
        }
        if (req.pathname === '/admin/api/books/b-os/cover' && req.method === 'POST') {
          return {
            bookId: 'b-os',
            coverSource: 'auto',
            hasCustomCover: true,
            customCoverUrl: req.body?.url || '',
            effectiveCoverSource: 'custom',
            effectiveCoverLabel: '自定义封面',
          };
        }
        if (req.pathname === '/api/v1/series/s-os/metadata' && req.method === 'PATCH') {
          if (req.body?.coverSource) coverSource = req.body.coverSource;
          return { ok: true };
        }
        if (req.pathname === '/admin/api/series/s-os/oneshot-metadata' && req.method === 'PATCH') {
          return { ok: true };
        }
        if (req.pathname === '/admin/api/bookshelf/continue-reading') return { content: [] };
        if (req.pathname === '/admin/api/bookshelf/updated') return { content: [] };
        if (req.pathname === '/admin/api/bookshelf/added') return { content: [] };
        return undefined;
      },
    }),
  });
  t.after(() => h.dispose());

  // 1. P1-3: Saving custom book cover on one-shot with coverSource='bangumi' switches series coverSource to 'auto'
  h.clearLogs();
  await h.click('#btn-oneshot-manage-cover');
  await h.click('button[data-bkc-tab="url"]');
  await h.input('#bkc-url', 'https://covers.example.test/custom.jpg');
  await h.click('#bkc-submit');

  const coverPatch = h.requests.find((r) => r.pathname === '/api/v1/series/s-os/metadata' && r.method === 'PATCH');
  assert.ok(coverPatch, 'must switch series coverSource from bangumi to auto on one-shot custom cover save');
  assert.deepEqual(coverPatch.body, { coverSource: 'auto' });
  const coverImg = h.assertNodePresent('#series-cover-img');
  assert.match(coverImg.getAttribute('src'), /^\/api\/v1\/series\/s-os\/thumbnail\?u=u-admin&v=/);
  h.MA.core.closeModal();

  // 2. P1-4: Stale async callbacks resolving after navigating away must NOT toast, navigate, or re-fetch series detail
  const ciDef = createDeferred();
  const idxDef = createDeferred();
  const toggleDef = createDeferred();
  holdMap = new Map([
    ['/admin/api/books/b-os/comicinfo/refresh', ciDef],
    ['/admin/api/maintenance-jobs', idxDef],
    ['/admin/api/series/s-os/oneshot', toggleDef],
  ]);

  h.clearLogs();
  await h.click('#btn-oneshot-refresh-comicinfo', { settleAfter: false });
  await h.click('#btn-oneshot-rebuild-index', { settleAfter: false });
  await h.click('#series-oneshot-toggle', { settleAfter: false });
  await h.flushMicrotasks();

  // Navigate away before slow mutations resolve
  await h.navigateTo('/');
  h.clearLogs();

  ciDef.resolve({ status: 'parsed' });
  idxDef.resolve({ id: 'mj-2' });
  toggleDef.resolve({ ok: true });
  await h.settle();

  assert.equal(h.toastHistory.length, 0, 'stale async responses after navigation must not toast');
  assert.equal(h.window.location.pathname, '/', 'stale rebuild-index response must not hijack navigation');
  assert.equal(
    h.requests.some((r) => r.pathname === '/admin/api/series/s-os/detail'),
    false,
    'stale async callbacks must not re-fetch series detail',
  );
  holdMap = null;

  // 3. P2-1: Marking one-shot as NSFW while showNsfw=false emits non-Bangumi notice and navigates to /libraries
  await h.navigateTo('/series/s-os');
  h.clearLogs();
  detail404 = true;
  await h.click('#btn-edit-meta');
  await h.change('#em-nsfw', 'true');
  await h.click('#em-save');

  assert.equal(h.toastHistory.length, 1, 'should emit a single clear NSFW-hidden notice');
  assert.equal(h.toastHistory[0].text, '元数据已保存。该作品已标记为 NSFW，在当前显示设置下已隐藏。');
  assert.equal(h.toastHistory[0].text.includes('已绑定 Bangumi'), false);
  assert.equal(h.window.location.pathname, '/libraries');
});

// ---------------------------------------------------------------------------
// 4. Account Connections/Devices & Reading History Incremental Load
// ---------------------------------------------------------------------------

test('account page groups registered devices, browser sessions, and API clients with row-specific actions', async (t) => {
  const devices = [
    { deviceId: 'device-a', label: '墨水屏', current: true, isEink: true, lastSeenAt: 4 },
    { deviceId: 'device-b', label: '', userAgent: 'Linux Firefox/7', lastSeenAt: 5 },
  ];
  let sessions = [
    { id: 'current', current: true, lastSeenAt: '1970-01-01T00:00:06Z', userAgent: 'Android Chrome/1' },
    { id: 'same-device', deviceId: 'device-a', lastSeenAt: '1970-01-01T00:00:08Z' },
    { id: 'another', deviceId: 'device-a', lastSeenAt: '1970-01-01T00:00:07Z' },
    { id: 'old', lastSeenAt: '1970-01-01T00:00:03Z', userAgent: 'Windows Chrome/1' },
  ];
  let clients = [
    {
      id: 'cc-1',
      authKind: 'apikey',
      label: 'Koharia',
      apiKeyId: 'ak-1',
      apiKeyName: '平板 Koharia',
      apiKeyPrefix: 'fixture',
      lastPathKind: 'komga',
      userAgent: 'Koharia/1.2',
      lastSeenAt: '1970-01-01T00:00:10Z',
    },
    {
      id: 'cc-2',
      authKind: 'basic',
      label: 'KOReader',
      lastPathKind: 'opds',
      lastSeenAt: '1970-01-01T00:00:09Z',
    },
  ];
  let meFetches = 0;

  const h = await bootSpaHarness({
    url: '/account',
    auth: { userId: 'reader', username: 'reader', role: 'user', isAdmin: false },
    onApi: createBaseApi({
      custom: (req) => {
        if (req.pathname === '/admin/api/me') {
          meFetches += 1;
          return makeAccountMeFixture({ isAdmin: false });
        }
        if (req.pathname === '/admin/api/me/devices' && req.method === 'GET') return structuredClone(devices);
        if (req.pathname === '/admin/api/auth/sessions' && req.method === 'GET') return structuredClone(sessions);
        if (req.pathname === '/admin/api/me/client-connections' && req.method === 'GET') return structuredClone(clients);
        if (req.pathname === '/admin/api/me/client-connections/cc-1' && req.method === 'PATCH') {
          clients = clients.map((c) => (c.id === 'cc-1' ? { ...c, ...req.body } : c));
          return { ...clients[0] };
        }
        if (req.pathname === '/admin/api/me/client-connections/cc-2' && req.method === 'DELETE') {
          clients = clients.filter((c) => c.id !== 'cc-2');
          return { ok: true };
        }
        if (req.pathname.startsWith('/admin/api/auth/sessions/') && req.method === 'DELETE') {
          const sid = req.pathname.slice('/admin/api/auth/sessions/'.length);
          sessions = sessions.filter((s) => s.id !== sid);
          return { ok: true };
        }
        if (req.pathname === '/admin/api/auth/api-keys/ak-1' && req.method === 'DELETE') {
          return { ok: true };
        }
        return undefined;
      },
    }),
  });
  t.after(() => h.dispose());

  // Initial API call sequence
  const devPaths = h.requests
    .map((r) => r.pathname)
    .filter((p) => p.startsWith('/admin/api/me/devices') || p === '/admin/api/auth/sessions' || p === '/admin/api/me/client-connections');
  assert.deepEqual(devPaths, [
    '/admin/api/me/devices/register',
    '/admin/api/me/devices',
    '/admin/api/auth/sessions',
    '/admin/api/me/client-connections',
  ]);

  const panel = h.assertNodePresent('#acc-devices');
  assert.equal(h.assertNodePresent('#acc-connections-count').textContent, '5 个连接');
  const rows = () => panel.querySelectorAll('[data-account-connection]');
  const rowName = (row) => row.querySelector('strong').textContent;

  assert.deepEqual(rows().map(rowName), ['墨水屏', 'Koharia', 'KOReader', 'Linux · Firefox', 'Windows · Chrome']);
  const r0Text = rows()[0].textContent;
  assert.ok(r0Text.includes('当前设备') && r0Text.includes('网页 / App 登录') && r0Text.includes('墨水屏模式') && r0Text.includes('3 个会话'));
  assert.equal(rows()[0].querySelectorAll('td')[3].textContent, h.MA.core.fmtTime(8000), 'current device lastSeen must reflect newest linked session');
  const r1Text = rows()[1].textContent;
  assert.ok(r1Text.includes('🔑 Key：平板 Koharia (fixture…)') && r1Text.includes('Komga'));
  assert.ok(rows()[2].textContent.includes('🔐 账号密码 · OPDS'));
  h.assertNodeAbsent('[data-connection-rename-form]');

  // Only one inline rename form open at a time; submitting client rename updates row
  await h.click(rows()[0].querySelector('[data-connection-rename]'));
  assert.equal(panel.querySelectorAll('[data-connection-rename-form]').length, 1);
  await h.click(rows()[1].querySelector('[data-connection-rename]'));
  assert.equal(panel.querySelectorAll('[data-connection-rename-form]').length, 1);
  const renameForm = rows()[1].querySelector('[data-connection-rename-form]');
  assert.ok(renameForm);
  await h.input(renameForm.querySelector('input'), '已改名');
  await h.submit(renameForm);

  const patchClient = h.requests.find((r) => r.pathname === '/admin/api/me/client-connections/cc-1' && r.method === 'PATCH');
  assert.ok(patchClient);
  assert.deepEqual(patchClient.body, { label: '已改名' });
  assert.equal(rowName(rows()[1]), '已改名');
  h.assertNodeAbsent('[data-connection-rename-form]');

  // Force offline revokes non-current sessions for device-a and removes button
  h.clearLogs();
  await h.click(rows()[0].querySelector('[data-connection-offline]'));
  assert.deepEqual(
    h.requests.filter((r) => r.method === 'DELETE').map((r) => r.pathname),
    ['/admin/api/auth/sessions/same-device', '/admin/api/auth/sessions/another'],
  );
  assert.equal(Boolean(rows()[0].querySelector('[data-connection-offline]')), false);

  // Remove basic client record
  h.clearLogs();
  await h.click(rows()[2].querySelector('[data-client-remove]'));
  assert.ok(h.requests.some((r) => r.pathname === '/admin/api/me/client-connections/cc-2' && r.method === 'DELETE'));
  assert.equal(rows().length, 4);

  // Revoke API key opens confirmModal, sends DELETE, and refreshes account page
  const meBeforeRevoke = meFetches;
  h.clearLogs();
  await h.click(rows()[1].querySelector('[data-client-revoke]'));
  await confirmDialog(h);
  assert.ok(h.requests.some((r) => r.pathname === '/admin/api/auth/api-keys/ak-1' && r.method === 'DELETE'));
  assert.ok(meFetches > meBeforeRevoke, 'revoking API key must refresh account page');
});

test('reading history "load more" incrementally appends new entries while keeping expanded items open and preserving DOM identity', async (t) => {
  const h = await bootSpaHarness({
    url: '/history',
    onApi: createBaseApi({
      custom: (req) => {
        if (req.pathname === '/admin/api/bookshelf/history') {
          const page = req.searchParams.get('page');
          if (page === '0') {
            return {
              totalElements: 2,
              totalBooks: 5,
              totalPages: 2,
              content: [{
                dayKey: '2026-12-06',
                groupKey: 'ser-1',
                seriesTitle: '系列一',
                primary: { id: 'b1', seriesId: 'ser-1', name: '第1卷', readProgress: { page: 5, readDate: '2026-12-06T10:00:00Z' } },
                others: [{ id: 'b2', seriesId: 'ser-1', name: '第2卷', readProgress: { page: 3, readDate: '2026-12-06T09:00:00Z' } }],
              }],
            };
          }
          return {
            totalElements: 2,
            totalBooks: 5,
            totalPages: 2,
            content: [
              {
                dayKey: '2026-12-06',
                groupKey: 'ser-2',
                seriesTitle: '系列二',
                primary: { id: 'b3', seriesId: 'ser-2', name: '第1卷', readProgress: { page: 2, readDate: '2026-12-06T08:00:00Z' } },
                others: [],
              },
              {
                dayKey: '2026-12-05',
                groupKey: 'ser-3',
                seriesTitle: '系列三',
                primary: { id: 'b4', seriesId: 'ser-3', name: '第1卷', readProgress: { page: 8, readDate: '2026-12-05T12:00:00Z' } },
                others: [{ id: 'b5', seriesId: 'ser-3', name: '第2卷', readProgress: { page: 1, readDate: '2026-12-05T11:00:00Z' } }],
              },
            ],
          };
        }
        return undefined;
      },
    }),
  });
  t.after(() => h.dispose());

  // Capture DOM node identities before clicking "load more"
  const timelineBefore = h.assertNodePresent('#history-timeline');
  const toggle1 = h.assertNodePresent('button[data-hist-toggle="2026-12-06::ser-1"]');
  const list1 = h.assertNodePresent('[data-hist-children="2026-12-06::ser-1"]');
  assert.equal(list1.hasAttribute('hidden'), true);

  // Expand ser-1 on page 0
  await h.click(toggle1);
  assert.equal(toggle1.getAttribute('aria-expanded'), 'true');
  assert.equal(list1.hasAttribute('hidden'), false);

  // Load page 1 -> appends incrementally without replacing #history-timeline or collapsing ser-1
  await h.click('#btn-history-more');
  assert.strictEqual(h.assertNodePresent('#history-timeline'), timelineBefore, 'load more must incrementally append without wiping #history-timeline');
  assert.strictEqual(h.assertNodePresent('button[data-hist-toggle="2026-12-06::ser-1"]'), toggle1);
  assert.equal(toggle1.getAttribute('aria-expanded'), 'true', 'expanded toggle must remain expanded');
  assert.equal(list1.hasAttribute('hidden'), false, 'expanded children list must remain visible');

  // Same-day entry appended into existing day section; new day section appended
  const day06 = h.assertNodePresent('[data-hist-day="2026-12-06"]');
  assert.ok(day06.textContent.includes('系列一') && day06.textContent.includes('系列二'));
  const day05 = h.assertNodePresent('[data-hist-day="2026-12-05"]');
  assert.ok(day05.textContent.includes('系列三'));
  h.assertNodeAbsent('#history-more-wrap', 'pagination wrapper must be removed when no more pages');

  // Newly appended toggle is interactive
  const toggle3 = h.assertNodePresent('button[data-hist-toggle="2026-12-05::ser-3"]');
  const list3 = h.assertNodePresent('[data-hist-children="2026-12-05::ser-3"]');
  assert.equal(list3.hasAttribute('hidden'), true);
  await h.click(toggle3);
  assert.equal(toggle3.getAttribute('aria-expanded'), 'true');
  assert.equal(list3.hasAttribute('hidden'), false);
});
