'use strict';

const assert = require('node:assert/strict');
const { test } = require('node:test');
const vm = require('node:vm');
const { extractAppJSSlice } = require('./ui-bundle.cjs');
const {
  appSource,
  actionMenuSource,
  coverReextractSource,
  librariesSource,
  chainSource,
  parseRenderedHTML,
  normText,
  findLibraryCardNode,
  getLibraryCardActions,
  getTopLevelActionLabels,
  createFakeDOM,
  flushMicrotasks,
  loadAdminScraperContext,
  sampleBangumiStatus,
  sampleOverview,
  sampleLibraries,
} = require('./helpers/extmeta-ui-test-helpers.cjs');

test('library priority chain modal reorders sources and saves ordered sourceIds', async () => {
  const requests = [];
  const h = loadAdminScraperContext({
    apiImpl: async (url, opts = {}) => {
      requests.push([url, opts.method || 'GET', opts.body ? JSON.parse(JSON.stringify(opts.body)) : null]);
      if (url === '/admin/api/bangumi/status') return sampleBangumiStatus();
      if (url.startsWith('/admin/api/bangumi/runs')) return [];
      if (url === '/admin/api/libraries') return sampleLibraries;
      if (url.startsWith('/admin/api/bangumi/tracker')) return {};
      if (url === '/admin/api/metadata/overview') return sampleOverview();
      if (url.startsWith('/admin/api/pipelines')) return [];
      if (url.startsWith('/admin/api/scans')) return [];
      if (url.startsWith('/admin/api/cover-jobs')) return [];
      if (url.startsWith('/admin/api/maintenance-jobs')) return [];
      if (url === '/admin/api/metadata/scrape-runs') return [];
      return {};
    },
  });

  h.paintAdminBangumi(h.body, sampleBangumiStatus(), sampleLibraries, {}, sampleOverview());

  assert.equal(h.body.querySelectorAll('input[data-extmeta-export-lib="lib-union"]').length, 1);
  assert.equal(h.body.querySelectorAll('input[data-extmeta-export-lib="lib-member"]').length, 0);
  assert.match(h.body.innerHTML, /已隐藏独立库[\s\S]*已隐藏/);

  await h.renderAdminLibraries(h.body);
  assert.equal(h.body.querySelectorAll('button[data-lib-chain-edit="lib-union"]').length, 1);
  assert.equal(h.body.querySelectorAll('button[data-lib-chain-edit="lib-member"]').length, 0);

  requests.length = 0;
  const editUnionBtn = h.body.querySelector('button[data-lib-chain-edit="lib-union"]');
  assert.ok(editUnionBtn);
  editUnionBtn.onclick();
  const unionSrcCb = h.modalBody.querySelector('input[data-mchain-id="src-sqlite-1"]');
  assert.ok(unionSrcCb);
  unionSrcCb.checked = true;
  unionSrcCb.onchange();
  await h.doc.getElementById('mchain-save').onclick();
  assert.deepEqual(requests[0], [
    '/admin/api/libraries/lib-union/metadata-sources',
    'PUT',
    { sourceIds: ['src-sqlite-1'] },
  ]);

  await flushMicrotasks();
  requests.length = 0;
  const editChainBtn = h.body.querySelector('button[data-lib-chain-edit="lib-1"]');
  assert.ok(editChainBtn);
  editChainBtn.onclick();

  // Currently selected: ['src-sqlite-1']. Check 'bangumi' then move it up to #1.
  // Duplicate bangumi_archive market sources like 'src-bgm-zh' must NOT appear in the chain modal.
  assert.equal(h.modalBody.querySelector('input[data-mchain-id="src-bgm-zh"]'), null);
  const bgmCb = h.modalBody.querySelector('input[data-mchain-id="bangumi"]');
  assert.ok(bgmCb);
  bgmCb.checked = true;
  bgmCb.onchange();

  const moveUpBtn = h.modalBody.querySelectorAll('button[data-mchain-move="bangumi"]')
    .find((b) => b.getAttribute('data-dir') === '-1');
  assert.ok(moveUpBtn);
  moveUpBtn.onclick();

  await h.doc.getElementById('mchain-save').onclick();
  assert.deepEqual(requests[0], [
    '/admin/api/libraries/lib-1/metadata-sources',
    'PUT',
    { sourceIds: ['bangumi', 'src-sqlite-1'] },
  ]);
});

test('series match modal switches to ready external source, queries candidates, binds, and unbinds', async () => {
  const modalStart = appSource.indexOf('  // --- Bangumi Match Modal ---');
  const modalEnd = appSource.indexOf('  // --- Metadata Edit Modal ---', modalStart);
  const detailStart = appSource.indexOf('  // --- Series Detail View (/series/:id) ---');
  assert.ok(detailStart >= 0 && modalStart > detailStart && modalEnd > modalStart);

  const requests = [];
  const { doc, makeContainer } = createFakeDOM();
  const pageContent = makeContainer('page-content');
  const modalSubhead = makeContainer('modal-subhead');
  const modalBody = makeContainer('modal-body');
  const modalFoot = makeContainer('modal-foot');
  let detailRenders = 0;

  const ctx = vm.createContext({
    document: doc,
    location: { origin: 'http://127.0.0.1:25600', pathname: '/series/ser-1', search: '' },
    routeSeq: 1,
    state: {
      auth: { userId: 'admin', isAdmin: true },
      coverVer: 1,
      taxonomies: { loaded: true },
      extSourceNames: {},
    },
    isAdminUser: () => true,
    renderShell: () => { detailRenders += 1; },
    providerLabel: (p) => p || 'local',
    renderSeriesTrackerBadge: () => '',
    renderMaintJobRows: () => '',
    loadSeriesVersions: () => {},
    loadSeriesCollectionsBar: () => {},
    bindMaintCancelButtons: () => {},
    openMetadataEditModal: () => {},
    openAddSeriesToCollectionModal: () => {},
    openAddBookToReadListModal: () => {},
    schedulePoll: () => {},
    stopPolling: () => {},
    fmtBytes: (n) => `${n} B`,
    esc: (v) => (v == null ? '' : String(v)
      .replace(/&/g, '&amp;')
      .replace(/</g, '&lt;')
      .replace(/>/g, '&gt;')
      .replace(/"/g, '&quot;')
      .replace(/'/g, '&#39;')),
    toast: () => {},
    confirmModal: async () => true,
    openModal: (opts) => {
      modalSubhead.innerHTML = opts.subheadHTML || '';
      modalBody.innerHTML = opts.bodyHTML || '';
      modalFoot.innerHTML = opts.footHTML || '';
      const coverStart = doc.getElementById('cover-start');
      if (coverStart && !coverStart.classList) coverStart.classList = { toggle() {} };
      if (opts.onMount) opts.onMount(modalBody);
    },
    closeModal: () => {},
    api: async (url, opts = {}) => {
      requests.push([url, opts.method || 'GET', opts.body ? JSON.parse(JSON.stringify(opts.body)) : null]);
      if (url === '/admin/api/metadata/overview') {
        return sampleOverview();
      }
      if (url.split('?')[0] === '/admin/api/series/ser-1/detail') {
        return detail;
      }
      if (url.startsWith('/admin/api/maintenance-jobs')) {
        return [];
      }
      if (url.startsWith('/admin/api/series/ser-1/bangumi/candidates')) {
        return { parsed: { candidates: ['测试作品'] }, candidates: [] };
      }
      if (url.startsWith('/admin/api/series/ser-1/metadata/candidates')) {
        return {
          sourceId: 'src-sqlite-1',
          query: 'https://gallery.example.test/g/12345/abc/',
          candidates: [
            {
              sourceId: 'src-sqlite-1',
              entryId: '12345',
              title: '测试外部条目',
              titleAlt: 'Test External Work',
              authors: ['画师甲'],
              category: 'Non-H',
              tags: ['中文译名标签', '全彩'],
              summary: '外部条目的简介内容',
              coverUrl: 'https://cdn.example.test/thumb/12345.jpg',
              rating: 4.7,
              isNsfw: false,
              score: 0.96,
              matchReason: 'exact_id',
            },
          ],
        };
      }
      return {};
    },
  });

  const { paintSeriesDetail, openBangumiMatchModal } = vm.runInContext(
    actionMenuSource + extractAppJSSlice('  // --- Series Detail View (/series/:id) ---', '  // --- Metadata Edit Modal ---', appSource) + '\n({ paintSeriesDetail, openBangumiMatchModal });',
    ctx,
  );

  const detail = {
    series: { id: 'ser-1', oneshot: false, booksCount: 2, booksReadCount: 0, booksInProgressCount: 0, metadata: { title: '测试作品', status: 'ONGOING', genres: [], tags: [], alternateTitles: [] } },
    rawMeta: { bgmSubjectId: 0, extSourceId: 'src-sqlite-1', extEntryId: '12345', matchOrigin: 'manual', authors: [] },
    originalName: '测试作品',
    relativePath: '测试作品',
    totalSize: '12 MB',
    library: { id: 'lib-1', name: '本地漫画库', providerType: 'local' },
    books: [],
    bookExtras: {},
  };

  // 1. Series detail shows the external source badge, and unbinding is available in the modal.
  paintSeriesDetail('ser-1', detail, []);
  assert.match(pageContent.innerHTML, /扩展源：/);
  assert.doesNotMatch(pageContent.innerHTML, /btn-clear-ext-meta/);
  const detailDOM = parseRenderedHTML(pageContent.innerHTML);
  const detailButtonLabels = detailDOM.findAll((el) => el.tag === 'button').map((el) => normText(el.textContent));
  assert.equal(
    detailButtonLabels.some((label) => /清除扩展|解除.*绑定|取消扩展/.test(label)),
    false,
    `series detail must not render an inline unbind button (found: ${JSON.stringify(detailButtonLabels)})`,
  );

  // 2. Match modal follows lib-1's chain (['src-sqlite-1']) by default, queries candidates, binds, and unbinds
  openBangumiMatchModal('ser-1', detail);
  await flushMicrotasks();

  const sourceWrap = doc.getElementById('bgm-source-switcher-wrap');
  const sourceSel = doc.getElementById('bgm-source-select');
  assert.equal(sourceWrap.style.display, '');
  assert.equal(sourceSel.value, 'src-sqlite-1');

  requests.length = 0;
  sourceSel.value = 'src-sqlite-1';
  doc.getElementById('bgm-search-q').value = 'https://gallery.example.test/g/12345/abc/';
  sourceSel.onchange();
  await flushMicrotasks();

  assert.equal(
    requests[0][0],
    '/admin/api/series/ser-1/metadata/candidates?sourceId=src-sqlite-1&q=https%3A%2F%2Fgallery.example.test%2Fg%2F12345%2Fabc%2F',
  );
  const candidatesHTML = doc.getElementById('bgm-candidates-box').innerHTML;
  const candImg = modalBody.querySelector('img');
  assert.ok(candImg, 'candidate cover img should exist');
  assert.equal(candImg.getAttribute('src'), '/admin/api/metadata/sources/src-sqlite-1/entries/12345/cover');
  assert.doesNotMatch(candidatesHTML, /\?u=/);
  assert.match(candidatesHTML, /中文译名标签/);
  assert.match(candidatesHTML, /匹配度 96%/);

  const bindBtn = modalBody.querySelector('button[data-bind-ext-entry="12345"]');
  assert.ok(bindBtn);
  await bindBtn.onclick();
  assert.deepEqual(requests[1], [
    '/admin/api/series/ser-1/metadata/bind',
    'POST',
    { sourceId: 'src-sqlite-1', entryId: '12345' },
  ]);
  assert.equal('origin' in requests[1][2], false, 'bind payload must not include origin');

  // 3. Modal unbind button in fresh open modal calls DELETE /metadata/bind
  openBangumiMatchModal('ser-1', detail);
  await flushMicrotasks();
  requests.length = 0;
  const clearModalBtn = doc.getElementById('extmeta-clear-btn');
  assert.ok(clearModalBtn);
  await clearModalBtn.onclick();
  assert.deepEqual(requests[0], ['/admin/api/series/ser-1/metadata/bind', 'DELETE', null]);
  assert.ok(detailRenders >= 2);
});

test('switching a 65-volume series to seven-column covers fills eight rows', async () => {
  const { doc, makeContainer } = createFakeDOM();
  const content = makeContainer('page-content');
  const books = Array.from({ length: 65 }, (_, i) => ({ id: `book-${i + 1}`, name: `卷 ${i + 1}` }));
  const bookRequests = [];
  const ctx = vm.createContext({
    document: doc,
    window: { innerWidth: 1440 },
    location: { pathname: '/series/wide' },
    routeSeq: 1,
    state: { auth: { userId: 'reader' }, coverVer: 1 },
    currentUserId: () => 'reader',
    isAdminUser: () => false,
    esc: (value) => String(value ?? ''),
    providerLabel: (value) => value,
    loadSeriesVersions: () => {},
    loadSeriesCollectionsBar: () => {},
    api: async (url) => {
      const params = new URLSearchParams(url.split('?')[1]);
      const offset = Number(params.get('booksOffset'));
      const limit = Number(params.get('booksLimit'));
      bookRequests.push([offset, limit]);
      return { books: books.slice(offset, offset + limit), hasMoreBooks: false };
    },
  });
  const gridSource = extractAppJSSlice('  function measureGridColumns(', '  function calcHomePosterVisibleCount(', appSource);
  const detailSource = extractAppJSSlice('  // --- Series Detail View (/series/:id) ---', '  // --- Bangumi Match Modal ---', appSource);
  vm.runInContext(actionMenuSource + gridSource + detailSource, ctx);
  ctx.paintSeriesDetail('wide', {
    series: { id: 'wide', booksCount: books.length, metadata: { title: '长篇' } },
    books: books.slice(0, 60), booksTotal: books.length, hasMoreBooks: true,
  }, []);
  const body = doc.getElementById('series-books-body');
  body.clientWidth = 1250;
  assert.equal(body.querySelectorAll('.volume-row').length, 60);
  assert.equal(body.querySelector('.series-books-cover-grid'), null);

  const switchTo = (mode) => content.querySelector(`button[data-books-view="${mode}"]`).onclick();
  switchTo('cover');
  assert.equal(body.querySelectorAll('.book-poster-card').length, 56);
  assert.deepEqual(bookRequests, []);
  switchTo('list');
  assert.equal(body.querySelectorAll('.volume-row').length, 60);
  switchTo('cover');
  await doc.getElementById('btn-books-load-more').onclick();
  assert.deepEqual(bookRequests, [[60, 5]]);
  assert.equal(body.querySelectorAll('.book-poster-card').length, 65);
  switchTo('list');
  switchTo('cover');
  assert.equal(body.querySelectorAll('.book-poster-card').length, 65);
});

test('unified scrape runs table merges, deduplicates, sorts descending, and cancels both engines', async () => {
  const requests = [];
  const h = loadAdminScraperContext({
    apiImpl: async (url, opts = {}) => {
      requests.push([url, opts.method || 'GET']);
      if (url === '/admin/api/bangumi/status') return sampleBangumiStatus();
      if (url.startsWith('/admin/api/bangumi/runs')) return [];
      if (url === '/admin/api/libraries') return sampleLibraries;
      if (url.startsWith('/admin/api/bangumi/tracker')) return {};
      if (url === '/admin/api/metadata/overview') return sampleOverview();
      if (url.startsWith('/admin/api/pipelines')) return [];
      if (url.startsWith('/admin/api/scans')) return [];
      if (url.startsWith('/admin/api/cover-jobs')) return [];
      if (url.startsWith('/admin/api/maintenance-jobs')) return [];
      if (url === '/admin/api/metadata/scrape-runs') return [];
      return {};
    },
  });

  const extRuns = [
    {
      id: 'ext-run-online',
      libraryId: 'lib-1',
      mode: 'retry_unmatched',
      allowOnline: true,
      status: 'running',
      totalSeries: 20,
      processedSeries: 5,
      matchedCount: 4,
      unmatchedCount: 1,
      skippedCount: 0,
      currentSeries: '正在刮削作品 A',
      startedAt: '2026-11-25T11:00:00Z',
    },
    {
      id: 'dup-run-id',
      libraryId: 'lib-2',
      mode: 'incremental',
      allowOnline: false,
      status: 'success',
      totalSeries: 10,
      processedSeries: 10,
      matchedCount: 8,
      unmatchedCount: 2,
      skippedCount: 0,
      startedAt: '2026-11-25T09:00:00Z',
    },
  ];
  const bgmRuns = [
    {
      id: 'bgm-run-active',
      libraryId: '',
      libraryName: '',
      mode: 'incremental',
      status: 'running',
      totalSeries: 40,
      processedSeries: 10,
      matchedCount: 9,
      unmatchedCount: 1,
      skippedCount: 0,
      currentSeries: '历史 Bangumi 作品 B',
      startedAt: '2026-11-25T10:00:00Z',
    },
    {
      id: 'dup-run-id',
      libraryId: 'lib-2',
      mode: 'force',
      status: 'failed',
      totalSeries: 10,
      processedSeries: 1,
      matchedCount: 0,
      unmatchedCount: 0,
      skippedCount: 0,
      startedAt: '2026-11-25T09:00:00Z',
    },
    {
      id: 'bgm-run-queued',
      libraryId: 'lib-1',
      mode: 'incremental',
      status: 'completed',
      totalSeries: 5,
      processedSeries: 5,
      matchedCount: 5,
      unmatchedCount: 0,
      skippedCount: 0,
      startedAt: null,
      createdAt: '2026-11-25T08:00:00Z',
    },
  ];

  h.paintAdminJobs(h.body, [], [], [], [], bgmRuns, extRuns, sampleLibraries);

  const posPipelines = h.body.innerHTML.indexOf('id="job-sec-pipelines"');
  const posScans = h.body.innerHTML.indexOf('id="job-sec-scans"');
  const posScrapes = h.body.innerHTML.indexOf('id="job-sec-scrapes"');
  const posCovers = h.body.innerHTML.indexOf('id="job-sec-covers"');
  const posMaints = h.body.innerHTML.indexOf('id="job-sec-maint"');
  assert.ok(
    posPipelines >= 0 && posScans > posPipelines && posScrapes > posScans && posCovers > posScrapes && posMaints > posCovers,
    'background jobs cards must follow strict 5-card order with metadata scrape runs in 3rd position',
  );

  const runsHTML = h.body.innerHTML.slice(posScrapes, posCovers);

  // Deduplicated by id (4 unique runs total, extmeta wins on dup-run-id)
  assert.equal((runsHTML.match(/<tr>/g) || []).length, 5); // 1 header + 4 rows
  assert.doesNotMatch(runsHTML, /badge-danger">failed</);
  assert.doesNotMatch(runsHTML, /btn-danger/, 'cancel buttons in jobs table must be neutral');

  // Sorted descending by startedAt || createdAt:
  // ext-run-online (11:00) -> bgm-run-active (10:00) -> dup-run-id (09:00) -> bgm-run-queued (08:00)
  const p1 = runsHTML.indexOf('正在刮削作品 A');
  const p2 = runsHTML.indexOf('历史 Bangumi 作品 B');
  const p3 = runsHTML.indexOf('WebDAV 书库');
  const p4 = runsHTML.indexOf('2026-11-25T08:00:00Z');
  assert.ok(p1 > 0 && p2 > p1 && p3 > p2 && p4 > p3, 'runs must be sorted newest first');

  // Engine badges
  assert.match(runsHTML, /多源 · 含在线补全/);
  assert.match(runsHTML, /多源 · 纯离线/);
  assert.match(runsHTML, /<span class="badge badge-bgm">Bangumi<\/span>/);

  // Active scrape runs schedule 2400ms live poll on Background Jobs tab
  assert.equal(h.pollCalls.length, 1);
  assert.equal(h.pollCalls[0].ms, 2400);

  // Cancel buttons trigger corresponding endpoints
  const extCancelBtn = h.body.querySelector('button[data-cancel-extmeta-run="ext-run-online"]');
  const bgmCancelBtn = h.body.querySelector('button[data-cancel-bgm-run="bgm-run-active"]');
  assert.ok(extCancelBtn);
  assert.ok(bgmCancelBtn);

  await extCancelBtn.onclick();
  assert.deepEqual(requests[0], ['/admin/api/metadata/scrape-runs/ext-run-online/cancel', 'POST']);

  requests.length = 0;
  await bgmCancelBtn.onclick();
  assert.deepEqual(requests[0], ['/admin/api/bangumi/runs/bgm-run-active/cancel', 'POST']);
});

test('library cards group batch actions, offer metadata scraping, and run from the schedule modal', async () => {
  const libStart = appSource.indexOf('  async function renderAdminLibraries(');
  const libEnd = appSource.indexOf('  async function browse115Drawer(', libStart);
  assert.ok(libStart >= 0 && libEnd > libStart, 'expected renderAdminLibraries boundaries');

  const { doc, makeContainer } = createFakeDOM();
  const body = makeContainer('admin-tab-body');
  const modalSubhead = makeContainer('modal-subhead');
  const modalBody = makeContainer('modal-body');
  const modalFoot = makeContainer('modal-foot');
  const requests = [];
  const toasts = [];
  const navigated = [];
  let scheduleError = false;
  let modalTitle = '';

  const libsFixture = [
    { id: 'lib-normal', name: '普通本地库', providerType: 'local', rootPath: '/manga', enabled: true, seriesCount: 12, bookCount: 34, comicBytes: 1024, metadataChainNeedsRematch: true },
    { id: 'lib-union', name: '漫画联合库', providerType: 'union', enabled: true, seriesCount: 20, bookCount: 50, comicBytes: 2048, unionLayers: [{ memberLibraryId: 'lib-sub', memberLibraryName: '子库', providerType: 'local' }] },
    { id: 'lib-sub', name: '子库', providerType: 'local', enabled: true, unionParentId: 'lib-union' },
    { id: 'lib-hidden', name: '隐藏库', providerType: 'local', enabled: false },
  ];

  const ctx = vm.createContext({
    document: doc,
    navigator: { userAgent: 'Mozilla/5.0' },
    CSS: { escape: (v) => String(v) },
    WEEKDAY_NAMES: ['周日', '周一', '周二', '周三', '周四', '周五', '周六'],
    state: { auth: { userId: 'admin', isAdmin: true }, libraries: [] },
    esc: (v) => (v == null ? '' : String(v)
      .replace(/&/g, '&amp;')
      .replace(/</g, '&lt;')
      .replace(/>/g, '&gt;')
      .replace(/"/g, '&quot;')
      .replace(/'/g, '&#39;')),
    fmtBytes: (n) => `${Number(n || 0)} B`,
    fmtTime: (t) => t || '—',
    providerLabel: (p) => p || 'local',
    hasCloudArchiveCoverSource: (lib, opts = {}) => ['115', 'webdav', 'gdrive'].includes(
      String((opts && opts.providerOverride) || (lib && lib.providerType) || '').trim().toLowerCase(),
    ),
    formatScheduleSummary: () => '',
    toast: (msg, kind = 'ok') => toasts.push({ msg, kind }),
    confirmModal: async () => true,
    openModal: (opts) => {
      modalTitle = opts.title;
      modalSubhead.innerHTML = opts.subheadHTML || '';
      modalBody.innerHTML = opts.bodyHTML || '';
      modalFoot.innerHTML = opts.footHTML || '';
      const coverStart = doc.getElementById('cover-start');
      if (coverStart && !coverStart.classList) coverStart.classList = { toggle() {} };
      if (opts.onMount) opts.onMount(modalBody);
    },
    closeModal: () => {},
    navigate: (path) => navigated.push(path),
    browse115Drawer: () => {},
    browseLocalDrawer: () => {},
    browseWebDAVDrawer: () => {},
    api: async (url, opts = {}) => {
      requests.push([url, opts.method || 'GET', opts.body ? JSON.parse(JSON.stringify(opts.body)) : null]);
      if (url === '/admin/api/libraries') return libsFixture;
      if (url === '/admin/api/webdav-accounts') return [];
      if (url === '/admin/api/schedules') return { timezone: 'Asia/Shanghai', schedules: {} };
      if (opts.method === 'PUT' && url.endsWith('/schedule')) {
        if (scheduleError) throw new Error('保存失败');
        return opts.body;
      }
      return {};
    },
  });

  const renderAdminLibraries = vm.runInContext(
    actionMenuSource + chainSource + coverReextractSource + extractAppJSSlice('  async function renderAdminLibraries(', '  async function browse115Drawer(', appSource) + '\nrenderAdminLibraries;',
    ctx,
  );
  await renderAdminLibraries(body);

  const libsDOM = parseRenderedHTML(body.innerHTML);
  const normalCard = findLibraryCardNode(libsDOM, 'lib-normal');
  const unionCard = findLibraryCardNode(libsDOM, 'lib-union');
  const subTree = libsDOM.find((el) => el.hasClass('lib-sub-tree') && el.attrs.get('data-union-children') === 'lib-union');
  const subCard = subTree && findLibraryCardNode(subTree, 'lib-sub');
  const hiddenCard = findLibraryCardNode(libsDOM, 'lib-hidden');
  assert.ok(normalCard && unionCard && subCard && hiddenCard, 'expected rendered cards for normal, union, sub, and hidden libraries');

  const warnBanner = libsDOM.find((el) => el.hasClass('extmeta-warn-banner'));
  assert.ok(warnBanner, 'expected chain change warning banner');
  const warnBannerButtons = warnBanner.findAll((el) => el.tag === 'button');
  assert.equal(
    warnBannerButtons.some((btn) => /重匹配/.test(normText(btn.textContent))),
    false,
    'chain change banner must not render a standalone rematch button',
  );
  assert.ok(
    warnBannerButtons.some((btn) => btn.attrs.get('id') === 'lib-chain-dismiss-all'),
    'chain change banner must render dismiss-all button',
  );

  const normalActions = getLibraryCardActions(normalCard);
  const unionActions = getLibraryCardActions(unionCard);
  const subActions = getLibraryCardActions(subCard);
  const hiddenActions = getLibraryCardActions(hiddenCard);

  assert.deepEqual(getTopLevelActionLabels(normalActions), ['扫库', '单独操作 ▾', '顺延链', '定时任务', '更多 ▾']);
  const normalScanNode = normalActions.find((el) => el.tag === 'button' && el.attrs.get('data-lib-scan') === 'lib-normal');
  assert.ok(normalScanNode && normText(normalScanNode.textContent) === '扫描');
  const normalRematchBtns = normalActions
    .findAll((el) => el.tag === 'button' && /重匹配/.test(normText(el.textContent)));
  assert.equal(normalRematchBtns.length, 1, 'rematch must only exist inside standalone actions dropdown');
  assert.equal(normalRematchBtns[0].attrs.get('data-scrape-mode'), 'force');
  assert.match(normText(normalRematchBtns[0].textContent), /^全量重匹配/);

  // Union library main row must never render an inline 合并刷新 / 扫描 button or data-lib-scan pointing to it
  assert.deepEqual(getTopLevelActionLabels(unionActions), ['扫库', '单独操作 ▾', '顺延链', '定时任务', '更多 ▾']);
  const unionActionLabels = unionActions
    .findAll((el) => el.tag === 'button' || el.tag === 'summary')
    .map((el) => normText(el.textContent));
  assert.equal(
    unionActionLabels.some((label) => label === '合并刷新' || label === '扫描' || label === '独立扫描' || /合并刷新|立即运行|流水线|按新.*重匹配/.test(label)),
    false,
    `union library main row must not render inline refresh/scan/pipeline/rematch actions (found: ${JSON.stringify(unionActionLabels)})`,
  );
  assert.equal(unionCard.findAll((el) => el.attrs.has('data-lib-scan')).length, 0, 'union main card must not contain any data-lib-scan button');
  assert.equal(body.querySelector('button[data-lib-scan="lib-union"]'), null);
  assert.deepEqual(
    unionActions.findAll((el) => el.tag === 'button' && el.attrs.has('data-lib-scrape')).map((el) => normText(el.textContent)),
    ['增量匹配（推荐）', '重试未命中', '全量重匹配 顺延链变更时使用，大库耗时较长'],
  );
  const unionMenus = unionActions.children.filter((el) => el.tag === 'div' && el.hasClass('action-menu'));
  assert.equal(unionMenus.length, 2, 'union library card must render both 单独操作 ▾ and 更多 ▾ as action-menu widgets');
  assert.deepEqual(
    unionMenus[0].findAll((el) => el.hasClass('action-menu-item')).map((el) => normText(el.textContent)),
    ['增量匹配（推荐）', '重试未命中', '全量重匹配 顺延链变更时使用，大库耗时较长'],
  );
  assert.deepEqual(
    unionMenus[1].findAll((el) => el.hasClass('action-menu-item')).map((el) => normText(el.textContent)),
    ['提取首卷作为系列封面…', '提取归档卷封面', '批量读取 ComicInfo', '批量解析合集包章节', '编辑层级', '隐藏', '删除'],
  );

  // Union expanded physical member keeps 独立扫描 and omits top-level scrape/chain/more controls
  assert.deepEqual(getTopLevelActionLabels(subActions), ['独立扫描', '定时任务', '编辑', '删除']);
  const subScanNode = subActions.find((el) => el.tag === 'button' && el.attrs.get('data-lib-scan') === 'lib-sub');
  assert.ok(subScanNode && normText(subScanNode.textContent) === '独立扫描');
  assert.equal(
    subActions.findAll((el) => el.tag === 'button' || el.tag === 'summary').some((el) => /刮削|顺延链|更多|合并刷新/.test(normText(el.textContent))),
    false,
  );

  // Hidden library exposes only disabled sweep/standalone triggers, chain edit, unhide, edit, delete
  assert.deepEqual(getTopLevelActionLabels(hiddenActions), ['扫库', '单独操作 ▾', '顺延链', '取消隐藏', '编辑', '删除']);
  assert.equal(
    hiddenActions.findAll((el) => el.tag === 'button').some((el) => /扫描|合并刷新|定时任务/.test(normText(el.textContent))),
    false,
  );

  assert.match(body.innerHTML, /data-lib-scrape="lib-normal" data-scrape-mode="retry_unmatched"/);
  assert.match(body.innerHTML, /data-lib-scrape="lib-union" data-scrape-mode="retry_unmatched"/);
  assert.match(body.innerHTML, /顺延链已变更 · 需全量重匹配/);
  assert.doesNotMatch(body.innerHTML, /data-lib-rematch|按新顺延链重匹配|按新链重匹配/);
  assert.match(body.innerHTML, /action-menu-panel"[^>]* hidden>[\s\S]*action-menu-group-label">批处理/);
  assert.match(body.innerHTML, /action-menu-item-danger" data-lib-del="lib-union">删除/);
  assert.doesNotMatch(body.innerHTML, /data-lib-union-refresh|data-lib-pipeline/);
  assert.match(body.innerHTML, /data-lib-scan="lib-sub"\s*>独立扫描/);
  assert.match(body.innerHTML, /data-lib-toggle-hide="lib-hidden"[^>]*>取消隐藏/);
  assert.doesNotMatch(body.innerHTML, /data-lib-(scrape|schedule)="lib-hidden"|data-lib-scrape="lib-sub"/);
  assert.match(body.innerHTML, /data-lib-cover="lib-normal"[^>]*>提取首卷作为系列封面…<\/button>/);
  assert.match(body.innerHTML, /data-lib-cover="lib-union"[^>]*>提取首卷作为系列封面…<\/button>/);
  assert.match(body.innerHTML, /data-lib-batch-covers="lib-normal"[^>]*>提取归档卷封面<\/button>/);
  assert.match(body.innerHTML, /data-lib-batch-covers="lib-union"[^>]*>提取归档卷封面<\/button>/);
  assert.match(body.innerHTML, /批量读取 ComicInfo/);
  assert.doesNotMatch(body.innerHTML, /刮削 Bangumi/);

  // Inline scan buttons work for ordinary physical library and union physical member
  for (const scanLibId of ['lib-normal', 'lib-sub']) {
    requests.length = 0;
    toasts.length = 0;
    navigated.length = 0;
    const scanBtn = body.querySelector(`button[data-lib-scan="${scanLibId}"]`);
    assert.ok(scanBtn, `expected inline scan button for ${scanLibId}`);
    await scanBtn.onclick();
    assert.deepEqual(requests, [['/admin/api/scans', 'POST', { libraryId: scanLibId }]]);
    assert.deepEqual(toasts, [{ msg: '扫描任务已启动', kind: 'ok' }]);
    assert.deepEqual(navigated, ['/admin?tab=jobs&section=scans']);
  }
  toasts.length = 0;
  navigated.length = 0;

  requests.length = 0;
  for (const libId of ['lib-normal', 'lib-union']) {
    const btn = body.querySelectorAll(`button[data-lib-scrape="${libId}"]`)
      .find((button) => button.getAttribute('data-scrape-mode') === 'retry_unmatched');
    assert.ok(btn, `expected scrape button for ${libId}`);
    await btn.onclick();
  }

  assert.deepEqual(requests, [
    ['/admin/api/metadata/scrape', 'POST', { libraryIds: ['lib-normal'], libraryId: 'lib-normal', mode: 'retry_unmatched', allowOnline: false }],
    ['/admin/api/metadata/scrape', 'POST', { libraryIds: ['lib-union'], libraryId: 'lib-union', mode: 'retry_unmatched', allowOnline: false }],
  ]);
  assert.deepEqual(toasts, [
    { msg: '已启动 1 个书库的元数据刮削', kind: 'ok' },
    { msg: '已启动 1 个书库的元数据刮削', kind: 'ok' },
  ]);
  assert.deepEqual(navigated, ['/admin?tab=jobs&section=scrapes', '/admin?tab=jobs&section=scrapes']);

  // The library menu offers the same force mode as batch actions.
  requests.length = 0;
  await body.querySelectorAll('button[data-lib-scrape="lib-normal"]')
    .find((button) => button.getAttribute('data-scrape-mode') === 'force').onclick();
  assert.deepEqual(requests[0], [
    '/admin/api/metadata/scrape',
    'POST',
    { libraryIds: ['lib-normal'], libraryId: 'lib-normal', mode: 'force', allowOnline: false },
  ]);

  // Schedule & batch cover modals use neutral multi-source copy while preserving ids/payload keys
  const openSchedule = (id) => body.querySelector(`button[data-lib-schedule="${id}"]`).onclick();
  openSchedule('lib-normal');
  assert.equal(modalTitle, '定时任务 · 普通本地库');
  assert.match(modalBody.innerHTML, /若未准备可用的离线元数据索引库，将自动跳过元数据刮削；任一扫库失败则中止后续步骤。/);
  assert.match(modalBody.innerHTML, /扫库成功后自动执行元数据刮削（增量匹配新作品）/);
  assert.ok(doc.getElementById('sch-bgm'));
  requests.length = 0;
  await doc.getElementById('sch-run').onclick();
  assert.deepEqual(requests, [['/admin/api/pipelines', 'POST', { libraryId: 'lib-normal' }]]);
  assert.equal(navigated.at(-1), '/admin?tab=jobs&section=pipelines');

  openSchedule('lib-union');
  const member = modalBody.querySelector('.sch-member-cb');
  assert.equal(member.checked, false);
  member.checked = true;
  const run = doc.getElementById('sch-run');
  scheduleError = true;
  requests.length = 0;
  await run.onclick();
  assert.deepEqual(requests.map(([url, method]) => [url, method]), [['/admin/api/libraries/lib-union/schedule', 'PUT']]);
  assert.equal(run.disabled, false);
  assert.deepEqual(toasts.at(-1), { msg: '保存失败', kind: 'error' });

  scheduleError = false;
  requests.length = 0;
  await run.onclick();
  assert.deepEqual(requests, [
    ['/admin/api/libraries/lib-union/schedule', 'PUT', {
      enabled: false, frequency: 'daily', weekday: 0, timeOfDay: '03:00',
      scanMemberLibraryIds: ['lib-sub'], autoBangumi: true, autoCoverLimit: 0,
    }],
    ['/admin/api/pipelines', 'POST', { libraryId: 'lib-union' }],
  ]);
  assert.deepEqual(toasts.at(-2), { msg: '定时任务配置已保存', kind: 'ok' });

  openSchedule('lib-sub');
  assert.equal(doc.getElementById('sch-run'), null);
  assert.ok(doc.getElementById('sch-save'));

  const coverBtn = body.querySelector('button[data-lib-cover="lib-normal"]');
  coverBtn.dataset = { provider: coverBtn.getAttribute('data-provider'), libCover: 'lib-normal' };
  coverBtn.onclick();
  assert.match(modalBody.innerHTML, /显式读取系列首卷归档第 1 页生成系列缩略图，默认跳过已有数据库封面或缓存的系列/);
  assert.match(modalBody.innerHTML, /仅提取未匹配元数据且缺有效封面的系列/);
  assert.ok(doc.getElementById('cover-unbound'));

  // Selecting union library checkbox and triggering top batch scan still calls POST /union-refresh
  requests.length = 0;
  const unionSelectBox = body.querySelector('input[data-lib-select="lib-union"]');
  assert.ok(unionSelectBox);
  unionSelectBox.checked = true;
  unionSelectBox.onchange();
  await doc.getElementById('lib-batch-scan').onclick();
  assert.equal(
    requests.some(([url, method]) => url === '/admin/api/libraries/lib-union/union-refresh' && method === 'POST'),
    true,
    'top batch scan must still trigger POST /admin/api/libraries/{id}/union-refresh for selected union libraries',
  );
});

test('library chain card and modal display a warning badge for disabled sources', async () => {
  const h = loadAdminScraperContext({
    apiImpl: async (url) => url.endsWith('/libraries') ? sampleLibraries
      : url.endsWith('/metadata/overview') ? ov : {},
  });
  const ov = sampleOverview({
    sources: [
      {
        id: 'src-disabled',
        kind: 'offline_sqlite',
        name: '已停用离线源',
        enabled: false,
        ready: true,
      },
      {
        id: 'src-enabled',
        kind: 'offline_sqlite',
        name: '已启用离线源',
        enabled: true,
        ready: true,
      },
    ],
    libraryChains: {
      'lib-1': ['src-disabled', 'bangumi'],
      'lib-2': ['src-enabled'],
    },
  });

  await h.renderAdminLibraries(h.body);
  assert.match(h.body.innerHTML, /#1 已停用离线源<\/span>\s*<span class="badge badge-warn">已停用<\/span>[\s\S]*?#2 内置 Bangumi 源/);
  assert.doesNotMatch(h.body.innerHTML, /#1 已启用离线源<\/span>\s*<span class="badge badge-warn">已停用<\/span>/);
  assert.match(h.body.innerHTML, /顺延链：默认（内置 Bangumi）/);

  h.body.querySelector('button[data-lib-chain-edit="lib-1"]').onclick();
  const pickerHTML = h.doc.getElementById('mchain-picker').innerHTML;
  const itemBlocks = pickerHTML.split('<div class="union-layer-item">').slice(1);
  const disabledBlock = itemBlocks.find((blk) => blk.includes('已停用离线源'));
  const enabledBlock = itemBlocks.find((blk) => blk.includes('已启用离线源'));
  assert.ok(disabledBlock && enabledBlock);
  assert.match(disabledBlock, /<span class="badge badge-warn">已停用（不生效）<\/span>/);
  assert.doesNotMatch(enabledBlock, /已停用（不生效）/);
});

test('chain change warning, Bangumi tankobon reimport and importCovers work end-to-end', async () => {
  const requests = [];
  const bgmStatus = sampleBangumiStatus();
  bgmStatus.archive.needsTankobonReimport = true;

  const ov = sampleOverview({
    sources: sampleOverview().sources.map((s) => (s.id === 'src-sqlite-1' ? { ...s, importCovers: true } : s)),
    libraryChainStates: {
      'lib-1': { chainVersion: 'v2', appliedChainVersion: 'v1', needsRematch: true },
      'lib-2': { chainVersion: 'v1', appliedChainVersion: 'v1', needsRematch: false },
    },
  });

  let nextChainSaveResp = { sources: [], chainState: { needsRematch: true } };
  const h = loadAdminScraperContext({
    apiImpl: async (url, opts = {}) => {
      requests.push([url, opts.method || 'GET', opts.body ? JSON.parse(JSON.stringify(opts.body)) : null]);
      if (url === '/admin/api/bangumi/archive/sync') {
        throw new Error('unregistered /admin/api/bangumi/archive/sync must never be called');
      }
      if (url.endsWith('/metadata-sources') && opts.method === 'PUT') return nextChainSaveResp;
      if (url === '/admin/api/bangumi/status') return bgmStatus;
      if (url.startsWith('/admin/api/bangumi/runs')) return [];
      if (url === '/admin/api/libraries') return sampleLibraries.map((lib) => ({ ...lib, metadataChainNeedsRematch: lib.id === 'lib-1' }));
      if (url.startsWith('/admin/api/bangumi/tracker')) return {};
      if (url.endsWith('/metadata/overview') || url.endsWith('/ext-meta/overview')) return ov;
      if (url.startsWith('/admin/api/pipelines')) return [];
      if (url.startsWith('/admin/api/scans')) return [];
      if (url.startsWith('/admin/api/cover-jobs')) return [];
      if (url.startsWith('/admin/api/maintenance-jobs')) return [];
      if (url === '/admin/api/metadata/scrape-runs') return [];
      return {};
    },
  });

  h.paintAdminBangumi(h.body, bgmStatus, sampleLibraries, {}, ov);

  const html = h.body.innerHTML;
  assert.doesNotMatch(html, /原图不压缩/);
  assert.doesNotMatch(html, /默认不选/);
  assert.doesNotMatch(appSource, /原图不压缩/);
  assert.doesNotMatch(appSource, /默认不选/);
  assert.doesNotMatch(appSource, /\/admin\/api\/bangumi\/archive\/sync/);

  // Market list displays importCovers badge
  assert.match(html, /匹配时导入内嵌封面/);

  // Bangumi tankobon reimport banner + POST /admin/api/bangumi/archive/update { force: true }
  const reimportBanner = h.doc.getElementById('bgm-arch-tankobon-banner');
  const reimportBtn = h.doc.getElementById('bgm-arch-reimport-tankobon-btn');
  assert.ok(reimportBanner && reimportBtn);
  assert.match(html, /当前 Bangumi 离线库版本早于 v6。重新导入后即可使用完整书籍关联，并自动补匹配番外、画集和第 0 卷。/);
  await reimportBtn.onclick();
  assert.deepEqual(requests[0], ['/admin/api/bangumi/archive/update', 'POST', { force: true }]);
  assert.equal(requests.some((r) => r[0].includes('/archive/sync')), false);

  await h.renderAdminLibraries(h.body);
  assert.match(h.body.innerHTML, /有 1 个书库的顺延链已变更/);
  assert.match(h.body.innerHTML, /顺延链已变更 · 需全量重匹配/);
  assert.doesNotMatch(h.body.innerHTML, /按新顺延链重匹配|按新链重匹配/);
  const rematchDOM = parseRenderedHTML(h.body.innerHTML);
  const rematchBanner = rematchDOM.find((el) => el.hasClass('extmeta-warn-banner'));
  assert.ok(rematchBanner);
  const rematchBannerButtons = rematchBanner.findAll((el) => el.tag === 'button');
  assert.equal(rematchBannerButtons.some((btn) => /重匹配/.test(normText(btn.textContent))), false);
  assert.ok(rematchBannerButtons.some((btn) => btn.attrs.get('id') === 'lib-chain-dismiss-all'));
  const lib1Actions = getLibraryCardActions(findLibraryCardNode(rematchDOM, 'lib-1'));
  assert.equal(
    getTopLevelActionLabels(lib1Actions).some((label) => /重匹配/.test(label)),
    false,
    'library card row must not expose a top-level rematch button outside the scrape dropdown',
  );

  // Chain modal save checks response.chainState.needsRematch for toast copy
  requests.length = 0;
  nextChainSaveResp = { sources: [], chainState: { needsRematch: true } };
  h.body.querySelector('button[data-lib-chain-edit="lib-1"]').onclick();
  await h.doc.getElementById('mchain-save').onclick();
  assert.equal(
    h.toasts.at(-1).msg,
    '顺延链已保存，请通过「单独操作 ▾ → 全量重匹配」应用新优先级',
  );

  nextChainSaveResp = { sources: [], chainState: { needsRematch: false } };
  h.body.querySelector('button[data-lib-chain-edit="lib-2"]').onclick();
  await h.doc.getElementById('mchain-save').onclick();
  assert.equal(h.toasts.at(-1).msg, '顺延链已保存');

  nextChainSaveResp = {};
  h.body.querySelector('button[data-lib-chain-edit="lib-2"]').onclick();
  await h.doc.getElementById('mchain-save').onclick();
  assert.equal(h.toasts.at(-1).msg, '顺延链已保存');

  await flushMicrotasks();
  h.paintAdminBangumi(h.body, bgmStatus, sampleLibraries, {}, ov);

  // Add source modal preserves prevKind across repeated clicks on upload tab
  h.doc.getElementById('extmeta-source-add-btn').onclick();
  const kindSel = h.doc.getElementById('emas-kind');
  const wrap = h.doc.getElementById('emas-import-covers-wrap');
  assert.equal(wrap.style.display, '');
  kindSel.value = 'tag_dictionary';
  kindSel.onchange();
  assert.equal(wrap.style.display, 'none');

  // Clicking upload tab once or repeatedly forces offline_sqlite while keeping original prevKind='tag_dictionary'
  const pathTabBtn = h.modalBody.querySelector('button[data-emas-tab="path"]');
  const uploadTabBtn = h.modalBody.querySelector('button[data-emas-tab="upload"]');
  uploadTabBtn.onclick();
  assert.equal(kindSel.value, 'offline_sqlite');
  assert.equal(kindSel.disabled, true);
  assert.equal(wrap.style.display, '');
  uploadTabBtn.onclick();
  assert.equal(kindSel.value, 'offline_sqlite');
  pathTabBtn.onclick();
  assert.equal(kindSel.disabled, false);
  assert.equal(kindSel.value, 'tag_dictionary');
  assert.equal(wrap.style.display, 'none');

  // Quick-toggle in market list preserves src.importCovers
  await flushMicrotasks();
  requests.length = 0;
  const toggleCb = h.body.querySelector('input[data-extmeta-src-toggle="src-sqlite-1"]');
  assert.ok(toggleCb);
  toggleCb.checked = false;
  await toggleCb.onchange();
  const putReq = requests.find((r) => r[0] === '/admin/api/metadata/sources/src-sqlite-1' && r[1] === 'PUT');
  assert.ok(putReq);
  assert.equal(putReq[2].importCovers, true);
});

test('library batch scrape accepts enabled top-level libraries and locks while confirming and submitting', async () => {
  let releaseRequest;
  const pending = new Promise((resolve) => { releaseRequest = resolve; });
  let shouldConfirm = false;
  const submissions = [];
  const h = loadAdminScraperContext({
    confirmResult: () => shouldConfirm,
    apiImpl: async (url, opts = {}) => {
      if (url.endsWith('/libraries')) return sampleLibraries.map((lib) => lib.id === 'lib-member' ? { ...lib, enabled: true } : lib);
      if (url.endsWith('/metadata/overview')) {
        return sampleOverview({ sources: [{ id: 'online', kind: 'offline_sqlite', enabled: true, onlineEnabled: true }] });
      }
      if (url.endsWith('/metadata/scrape')) {
        submissions.push(JSON.parse(JSON.stringify(opts.body)));
        return pending;
      }
      return {};
    },
  });
  const batch = (mode) => h.body.querySelector(`button[data-lib-batch-scrape="${mode}"]`);
  const allModes = () => h.body.querySelectorAll('button[data-lib-batch-scrape]');
  const select = (id) => {
    const input = h.body.querySelector(`input[data-lib-select="${id}"]`);
    input.checked = true;
    input.onchange();
  };
  await h.renderAdminLibraries(h.body);
  assert.equal(allModes().length, 3);
  assert.ok(allModes().every((button) => button.disabled));
  select('lib-member');
  assert.ok(allModes().every((button) => button.disabled));
  select('lib-union');
  assert.ok(allModes().every((button) => !button.disabled));
  await batch('force').onclick();
  assert.equal(h.confirmCalls.length, 1);
  assert.deepEqual(submissions, []);
  shouldConfirm = true;
  h.doc.getElementById('lib-batch-scrape-online').checked = true;
  const submit = batch('force').onclick();
  await flushMicrotasks();
  assert.deepEqual(submissions, [{ libraryIds: ['lib-union'], mode: 'force', allowOnline: true }]);
  assert.ok(allModes().every((button) => button.disabled));
  await h.renderAdminLibraries(h.body);
  assert.ok(allModes().every((button) => button.disabled));
  await batch('incremental').onclick();
  assert.equal(submissions.length, 1);
  releaseRequest();
  await submit;
  assert.ok(allModes().every((button) => !button.disabled));
  assert.deepEqual(h.navigated, ['/admin?tab=jobs&section=scrapes']);
});

test('library metadata overview requests the canonical endpoint without hitting the legacy route', async () => {
  const requested = [];
  const h = loadAdminScraperContext({
    apiImpl: async (url) => {
      requested.push(url);
      if (url.endsWith('/libraries')) return sampleLibraries;
      if (url.endsWith('/ext-meta/overview')) throw Object.assign(new Error('missing'), { status: 404 });
      if (url.endsWith('/metadata/overview')) {
        return sampleOverview({ sources: [{ id: 'offline', kind: 'offline_sqlite', enabled: false, onlineEnabled: true }] });
      }
      return {};
    },
  });
  await h.renderAdminLibraries(h.body);
  assert.deepEqual(requested.filter((url) => url.endsWith('/overview')), ['/admin/api/metadata/overview']);
  assert.equal(h.doc.getElementById('lib-batch-scrape-online'), null);
});

test('library metadata overview falls back to the legacy route on a 404', async () => {
  const requested = [];
  const h = loadAdminScraperContext({
    apiImpl: async (url) => {
      requested.push(url);
      if (url.endsWith('/libraries')) return sampleLibraries;
      if (url.endsWith('/metadata/overview')) throw Object.assign(new Error('missing'), { status: 404 });
      if (url.endsWith('/ext-meta/overview')) {
        return sampleOverview({ sources: [{ id: 'online', kind: 'offline_sqlite', enabled: true, onlineEnabled: true }] });
      }
      return {};
    },
  });
  await h.renderAdminLibraries(h.body);
  assert.deepEqual(requested.filter((url) => url.endsWith('/overview')), [
    '/admin/api/metadata/overview', '/admin/api/ext-meta/overview',
  ]);
  assert.ok(h.doc.getElementById('lib-batch-scrape-online'));
});

test('batch scan refreshes union-only selections in place and reports physical scans separately', async () => {
  for (const includePhysical of [false, true]) {
    const writes = [];
    let libraryReads = 0;
    const h = loadAdminScraperContext({
      apiImpl: async (url, opts = {}) => {
        if (url === '/admin/api/libraries') {
          libraryReads += 1;
          return sampleLibraries;
        }
        if (opts.method === 'POST') writes.push(url);
        if (url === '/admin/api/scans') return { started: 1 };
        return {};
      },
    });
    await h.renderAdminLibraries(h.body);
    const batchLibsDOM = parseRenderedHTML(h.body.innerHTML);
    const unionCardNode = findLibraryCardNode(batchLibsDOM, 'lib-union');
    assert.ok(unionCardNode, 'expected rendered union library card');
    assert.equal(unionCardNode.findAll((el) => el.attrs.has('data-lib-scan')).length, 0);
    assert.equal(
      getLibraryCardActions(unionCardNode)
        .findAll((el) => el.tag === 'button' || el.tag === 'summary')
        .some((el) => /合并刷新|^扫描$/.test(normText(el.textContent))),
      false,
    );
    for (const id of includePhysical ? ['lib-1', 'lib-union'] : ['lib-union']) {
      const box = h.body.querySelector(`input[data-lib-select="${id}"]`);
      box.checked = true;
      box.onchange();
    }
    await h.doc.getElementById('lib-batch-scan').onclick();
    const refreshURL = '/admin/api/libraries/lib-union/union-refresh';
    if (includePhysical) {
      assert.deepEqual(writes, ['/admin/api/scans', refreshURL]);
      assert.deepEqual(h.navigated, ['/admin?tab=jobs&section=scans']);
      assert.match(h.toasts.at(-1).msg, /已提交 1 个书库扫描.*已刷新 1 个联合库合并视图/);
      assert.equal(libraryReads, 1);
    } else {
      assert.deepEqual(writes, [refreshURL]);
      assert.deepEqual(h.navigated, []);
      assert.equal(h.toasts.at(-1).msg, '已刷新 1 个联合库合并视图');
      assert.equal(libraryReads, 2);
    }
  }
});
