'use strict';

const assert = require('node:assert/strict');
const fs = require('node:fs');
const { test } = require('node:test');
const vm = require('node:vm');
const {
  appSource,
  parseRenderedHTML,
  normText,
  flushMicrotasks,
  loadAdminScraperContext,
  sampleBangumiStatus,
  sampleOverview,
  sampleLibraries,
} = require('./helpers/extmeta-ui-test-helpers.cjs');

const cssSource = fs.readFileSync('internal/httpserver/static/ui/app.css', 'utf8');
const htmlSource = fs.readFileSync('internal/httpserver/static/ui/app.html', 'utf8');

test('recommended repo pre-fill populates input without auto-submitting, then subscribes on confirm', async () => {
  const requests = [];
  const h = loadAdminScraperContext({
    apiImpl: async (url, opts = {}) => {
      requests.push([url, opts.method || 'GET', opts.body ? JSON.parse(JSON.stringify(opts.body)) : null]);
      if (url === '/admin/api/bangumi/status') return sampleBangumiStatus();
      if (url.startsWith('/admin/api/bangumi/runs')) return [];
      if (url === '/admin/api/libraries') return sampleLibraries;
      if (url.startsWith('/admin/api/bangumi/tracker')) return {};
      if (url === '/admin/api/metadata/overview') return sampleOverview({ repos: [] });
      if (url.startsWith('/admin/api/pipelines')) return [];
      if (url.startsWith('/admin/api/scans')) return [];
      if (url.startsWith('/admin/api/cover-jobs')) return [];
      if (url.startsWith('/admin/api/maintenance-jobs')) return [];
      if (url === '/admin/api/metadata/scrape-runs') return [];
      return {};
    },
  });

  h.paintAdminBangumi(h.body, sampleBangumiStatus(), sampleLibraries, {}, sampleOverview({ repos: [] }));
  assert.equal(h.pollCalls.length, 0, 'idle page must not schedule polling');
  assert.ok(h.getStopPollCalls() >= 1, 'idle page must call stopPolling');

  const repoInput = h.doc.getElementById('extmeta-repo-url');
  const fillBtn = h.doc.getElementById('extmeta-repo-fill-rec');
  const subBtn = h.doc.getElementById('extmeta-repo-subscribe-btn');

  assert.equal(repoInput.value, '');
  fillBtn.onclick();
  assert.equal(
    repoInput.value,
    'https://raw.githubusercontent.com/BlackMuseCode/mangaalpha-metadata-repo/main/repo.json',
  );
  assert.equal(requests.length, 0, 'filling recommended URL must NOT auto-submit');

  await subBtn.onclick();
  assert.deepEqual(requests[0], [
    '/admin/api/metadata/repos',
    'POST',
    { url: 'https://raw.githubusercontent.com/BlackMuseCode/mangaalpha-metadata-repo/main/repo.json' },
  ]);
});

test('source config modal, custom source creation, and sync invoke exact API contracts', async () => {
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

  // 1. Edit existing source config
  const editBtns = h.body.querySelectorAll('button[data-extmeta-src-edit="src-sqlite-1"]');
  assert.equal(editBtns.length, 1);
  editBtns[0].onclick();

  const emsImportCovers = h.doc.getElementById('ems-import-covers');
  assert.ok(emsImportCovers, 'offline_sqlite edit modal must show #ems-import-covers');
  assert.equal(emsImportCovers.checked, false, 'importCovers defaults to false when unset');
  assert.match(h.modalBody.innerHTML, /匹配时同时导入内嵌封面到本地/);
  assert.match(h.modalBody.innerHTML, /开启后将命中作品的内嵌封面复制到本地缓存，后续删除或替换源库不影响已导入封面。/);
  assert.doesNotMatch(h.modalBody.innerHTML, /原图不压缩/);
  assert.doesNotMatch(h.modalBody.innerHTML, /默认不选/);

  h.doc.getElementById('ems-enabled').checked = false;
  h.doc.getElementById('ems-tag-dict').value = 'src-dict';
  h.doc.getElementById('ems-tag-mode').value = 'bilingual';
  h.doc.getElementById('ems-auto-update').value = 'weekly';
  h.doc.getElementById('ems-local-path').value = '/data/metadata/custom.sqlite';
  h.doc.getElementById('ems-download-url').value = 'https://example.test/v2.sqlite.zst';
  h.doc.getElementById('ems-online-url').value = 'https://api.example.test/lookup';
  h.doc.getElementById('ems-online-enabled').checked = true;
  emsImportCovers.checked = true;
  await h.doc.getElementById('ems-save-btn').onclick();

  assert.deepEqual(requests[0], [
    '/admin/api/metadata/sources/src-sqlite-1',
    'PUT',
    {
      enabled: false,
      tagDictSourceId: 'src-dict',
      tagDisplayMode: 'bilingual',
      autoUpdate: 'weekly',
      localPath: '/data/metadata/custom.sqlite',
      downloadUrl: 'https://example.test/v2.sqlite.zst',
      onlineApiUrl: 'https://api.example.test/lookup',
      onlineEnabled: true,
      importCovers: true,
    },
  ]);

  // 2. Add custom source
  requests.length = 0;
  h.doc.getElementById('extmeta-source-add-btn').onclick();
  const emasImportCovers = h.doc.getElementById('emas-import-covers');
  assert.ok(emasImportCovers, 'add source modal must show #emas-import-covers for offline_sqlite');
  assert.equal(emasImportCovers.checked, true);
  assert.equal(emasImportCovers.indeterminate, true, 'cover import is decided by the detected schema');
  assert.match(h.modalBody.innerHTML, /匹配时同时导入内嵌封面到本地/);
  assert.doesNotMatch(h.modalBody.innerHTML, /原图不压缩/);
  assert.doesNotMatch(h.modalBody.innerHTML, /默认不选/);

  const schema = h.doc.getElementById('emas-schema');
  schema.value = 'komga_sqlite_v1';
  schema.onchange();
  assert.equal(emasImportCovers.checked, true);
  assert.equal(emasImportCovers.indeterminate, false);
  emasImportCovers.checked = false;
  emasImportCovers.onchange();
  schema.value = 'gallery_v1';
  schema.onchange();
  schema.value = 'komga_sqlite_v1';
  schema.onchange();
  assert.equal(emasImportCovers.checked, false);

  h.doc.getElementById('emas-name').value = '本地单表源';
  h.doc.getElementById('emas-kind').value = 'offline_sqlite';
  h.doc.getElementById('emas-schema').value = 'mangaalpha_meta_v1';
  h.doc.getElementById('emas-download-url').value = 'https://example.test/meta.sqlite.zst';
  h.doc.getElementById('emas-local-path').value = '/data/meta.sqlite';
  h.doc.getElementById('emas-online-url').value = '';
  h.doc.getElementById('emas-tag-dict').value = 'src-dict';
  h.doc.getElementById('emas-tag-mode').value = 'zh';
  h.doc.getElementById('emas-auto-update').value = 'monthly';
  h.doc.getElementById('emas-enabled').checked = true;
  await h.doc.getElementById('emas-create-btn').onclick();

  assert.deepEqual(requests[0], [
    '/admin/api/metadata/sources',
    'POST',
    {
      name: '本地单表源',
      kind: 'offline_sqlite',
      schemaType: 'mangaalpha_meta_v1',
      downloadUrl: 'https://example.test/meta.sqlite.zst',
      localPath: '/data/meta.sqlite',
      onlineApiUrl: '',
      tagDictSourceId: 'src-dict',
      tagDisplayMode: 'zh',
      autoUpdate: 'monthly',
      enabled: true,
      importCovers: false,
    },
  ]);

  // 3. Force sync
  requests.length = 0;
  const syncBtns = h.body.querySelectorAll('button[data-extmeta-src-sync="src-sqlite-1"]');
  const forceBtn = syncBtns.find((b) => b.getAttribute('data-force') === 'true');
  assert.ok(forceBtn);
  await forceBtn.onclick();
  assert.deepEqual(requests[0], [
    '/admin/api/metadata/sources/src-sqlite-1/sync',
    'POST',
    { force: true },
  ]);

  const autoOverview = sampleOverview();
  const autoSource = autoOverview.sources.find((source) => source.id === 'src-sqlite-1');
  Object.assign(autoSource, { schemaType: 'auto', importCoversAuto: true });
  const paintAuto = () => h.paintAdminBangumi(h.body, sampleBangumiStatus(), sampleLibraries, {}, autoOverview);
  const editAuto = () => h.body.querySelector('button[data-extmeta-src-edit="src-sqlite-1"]').onclick();
  paintAuto();
  editAuto();
  assert.equal(h.doc.getElementById('ems-import-covers').indeterminate, true);
  requests.length = 0;
  await h.doc.getElementById('ems-save-btn').onclick();
  assert.equal(Object.hasOwn(requests[0][2], 'importCovers'), false);

  paintAuto();
  editAuto();
  const autoCovers = h.doc.getElementById('ems-import-covers');
  autoCovers.checked = false;
  autoCovers.onchange();
  requests.length = 0;
  await h.doc.getElementById('ems-save-btn').onclick();
  assert.equal(requests[0][2].importCovers, false);

  paintAuto();
  const autoEnabled = h.body.querySelector('input[data-extmeta-src-toggle="src-sqlite-1"]');
  autoEnabled.checked = false;
  requests.length = 0;
  await autoEnabled.onchange();
  assert.equal(Object.hasOwn(requests[0][2], 'importCovers'), false);
});

test('source sync progress polls while running and stops when idle', async () => {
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

  // Active sync triggers polling & displays progress bar
  const runningOverview = sampleOverview({
    activeSyncs: [{
      jobId: 'sync-1',
      sourceId: 'src-sqlite-1',
      status: 'running',
      phase: 'building_sidecar',
      downloadedBytes: 512,
      totalBytes: 1024,
      indexedEntries: 1200,
      error: '',
    }],
  });
  h.paintAdminBangumi(h.body, sampleBangumiStatus(), sampleLibraries, {}, runningOverview);
  assert.equal(h.pollCalls.length, 1, 'active sync must schedule polling');
  assert.match(h.body.innerHTML, /building_sidecar/);
  assert.match(h.body.innerHTML, /50%/);

  const stopBefore = h.getStopPollCalls();
  h.paintAdminBangumi(h.body, sampleBangumiStatus(), sampleLibraries, {}, sampleOverview());
  assert.equal(h.pollCalls.length, 1, 'idle repaint must not add new poll timer');
  assert.ok(h.getStopPollCalls() > stopBefore, 'idle repaint must stop polling');
});

test('paintAdminBangumi aligns with backend ov.syncs, indexed, ov.onlineEnrich cooldown, and scrapeRuns target names', async () => {
  const h = loadAdminScraperContext({
    apiImpl: async () => ({}),
  });

  // 1. Backend canonical ov.syncs (with `indexed`) + ov.onlineEnrich (status: 'cooldown', circuitOpen: true, cooldownUntil)
  const cooldownOverview = sampleOverview({
    activeSyncs: undefined,
    onlineEnrichStatus: undefined,
    syncs: [{
      id: 'sync-canonical-1',
      sourceId: 'src-sqlite-1',
      status: 'running',
      phase: 'indexing',
      downloadedBytes: 512,
      totalBytes: 1024,
      indexed: 4321,
    }],
    onlineEnrich: {
      runId: 'scrape-1',
      status: 'cooldown',
      circuitOpen: true,
      total: 12,
      processed: 4,
      matched: 3,
      failed: 1,
      httpStatus: 429,
      cooldownUntil: '2026-11-25T10:30:00Z',
      lastError: 'HTTP 429 Too Many Requests',
    },
  });
  const runsPayload = {
    runs: [{
      id: 'run-union-1',
      libraryId: 'lib-union',
      mode: 'incremental',
      status: 'completed',
      totalSeries: 10,
      processedSeries: 10,
      matchedCount: 9,
      unmatchedCount: 1,
      skippedCount: 0,
      startedAt: '2026-11-25T10:00:00Z',
    }],
  };
  h.paintAdminBangumi(h.body, sampleBangumiStatus(), sampleLibraries, {}, cooldownOverview);
  assert.equal(h.pollCalls.length, 1, 'canonical syncs & onlineEnrich cooldown must trigger polling');
  assert.equal(h.pollCalls[0].ms, 2200);
  assert.match(h.body.innerHTML, /建索引中/);
  assert.match(h.body.innerHTML, /50%/);
  assert.match(h.body.innerHTML, /已建索引 4,321 条/);
  assert.match(h.body.innerHTML, /在线补全已熔断保护/);
  assert.match(h.body.innerHTML, /已处理 4 \/ 12 · 命中 3 · 失败 1/);
  assert.match(h.body.innerHTML, /HTTP 429/);
  assert.match(h.body.innerHTML, /冷却至：2026-11-25T10:30:00Z/);
  assert.match(h.body.innerHTML, /HTTP 429 Too Many Requests/);
  assert.equal(h.doc.getElementById('extmeta-runs-card'), null, 'scrape runs card moved to background jobs tab');
  const bangumiDOM = parseRenderedHTML(h.body.innerHTML);
  assert.equal(
    bangumiDOM.findAll((el) => (el.tag === 'h3' || el.tag === 'summary') && /刮削(?:任务|记录|历史)/.test(normText(el.textContent))).length,
    0,
    'metadata scraper page must not render any scrape runs section regardless of element id',
  );
  assert.doesNotMatch(h.body.innerHTML, /run-1/);

  // Scrape run target names and union_refresh scan badge render on paintAdminJobs
  h.paintAdminJobs(
    h.body,
    [],
    [{
      id: 'scan-union-1',
      libraryId: 'lib-union',
      libraryName: '联合书库',
      providerType: 'union',
      triggerType: 'union_refresh',
      status: 'completed',
      seriesSeen: 20,
      booksSeen: 50,
    }],
    [],
    [],
    [],
    runsPayload,
    sampleLibraries,
  );
  assert.match(h.body.innerHTML, /<strong>联合书库<\/strong>\s*<span class="badge">联合库<\/span>/);
  const jobsDOM = parseRenderedHTML(h.body.innerHTML);
  const scansCard = jobsDOM.find((el) => el.attrs.get('id') === 'job-sec-scans');
  assert.ok(scansCard, 'background jobs must render #job-sec-scans');
  const unionRefreshBadges = scansCard.findAll(
    (el) => el.tag === 'span' && el.hasClass('badge') && normText(el.textContent) === '合并刷新',
  );
  assert.equal(unionRefreshBadges.length, 1, 'union_refresh scan job must keep its 合并刷新 badge');
  assert.match(normText(scansCard.textContent), /合并系列 20 · 单册 50/);

  // 2. Pure backend OnlineStatus cooldown (only status === 'cooldown', no circuitOpen/running/matched/failed) + syncing without phase
  const pureBackendCooldown = sampleOverview({
    activeSyncs: undefined,
    onlineEnrichStatus: undefined,
    syncs: [{
      id: 'sync-canonical-2',
      sourceId: 'src-sqlite-1',
      status: 'running',
      downloadedBytes: 256,
      totalBytes: 1024,
      indexed: 100,
    }],
    onlineEnrich: {
      status: 'cooldown',
      total: 8,
      processed: 2,
      httpStatus: 429,
      cooldownUntil: '2026-11-25T10:35:00Z',
    },
  });
  h.paintAdminBangumi(h.body, sampleBangumiStatus(), sampleLibraries, {}, pureBackendCooldown);
  assert.equal(h.pollCalls.length, 2, 'pure backend onlineEnrich cooldown must trigger polling');
  assert.match(h.body.innerHTML, /同步状态：同步中/);
  assert.match(h.body.innerHTML, /在线补全已熔断保护/);
  assert.match(h.body.innerHTML, /已处理 2 \/ 8/);

  // 3. Pure idle backend overview must not render enrich banner or poll
  const stopBefore = h.getStopPollCalls();
  h.paintAdminBangumi(h.body, sampleBangumiStatus(), sampleLibraries, {}, sampleOverview({
    activeSyncs: undefined,
    onlineEnrichStatus: undefined,
    syncs: [],
    onlineEnrich: { status: 'idle', total: 0, processed: 0 },
  }));
  assert.equal(h.pollCalls.length, 2, 'idle canonical overview must not schedule polling');
  assert.ok(h.getStopPollCalls() > stopBefore, 'idle canonical overview must stop polling');
  assert.doesNotMatch(h.body.innerHTML, /extmeta-enrich-banner/);
  const idleDOM = parseRenderedHTML(h.body.innerHTML);
  assert.doesNotMatch(normText(idleDOM.textContent), /在线补全已熔断保护|在线补全进行中|冷却至：/);
});

test('sanitized mapping export defaults includeNsfw=false and invokes preview:true before download', async () => {
  const requests = [];
  const previewPayload = {
    count: 2,
    excludedNsfw: 5,
    skippedPrivacy: 1,
    sample: [
      {
        schema: 'mangaalpha_mapping_v1',
        key: '水星领航员',
        rawKey: 'ARIA',
        author: '天野梢',
        targetSource: 'bangumi',
        targetId: '539',
        isNsfw: false,
        origin: 'manual',
      },
      {
        schema: 'mangaalpha_mapping_v1',
        key: '魔法少女',
        rawKey: 'Mahou Shoujo',
        author: '作者A',
        targetSource: 'mangaalpha_meta_v1',
        targetId: 'm-1',
        isNsfw: false,
        origin: 'agent',
      },
    ],
    ndjson: '{"schema":"mangaalpha_mapping_v1","key":"水星领航员","targetSource":"bangumi","targetId":"539"}\n',
  };

  const h = loadAdminScraperContext({
    apiImpl: async (url, opts = {}) => {
      requests.push([url, opts.method || 'GET', opts.body ? JSON.parse(JSON.stringify(opts.body)) : null]);
      if (url === '/admin/api/metadata/mappings/export') return previewPayload;
      return {};
    },
  });

  h.paintAdminBangumi(h.body, sampleBangumiStatus(), sampleLibraries, {}, sampleOverview());

  const includeNsfwCb = h.doc.getElementById('extmeta-export-include-nsfw');
  assert.equal(includeNsfwCb.checked, false, 'includeNsfw must default to unchecked');

  const originCbs = h.body.querySelectorAll('input[data-extmeta-export-origin]');
  const checkedOrigins = originCbs.filter((c) => c.checked).map((c) => c.value);
  assert.deepEqual(checkedOrigins, ['manual', 'agent']);

  await h.doc.getElementById('extmeta-export-preview-btn').onclick();
  assert.deepEqual(requests[0], [
    '/admin/api/metadata/mappings/export',
    'POST',
    {
      libraryIds: [],
      origins: ['manual', 'agent'],
      includeNsfw: false,
      preview: true,
    },
  ]);

  assert.match(h.modalBody.innerHTML, /可导出脱敏条数：2/);
  assert.match(h.modalBody.innerHTML, /已排除 NSFW：5/);
  assert.match(h.modalBody.innerHTML, /水星领航员/);

  await h.doc.getElementById('extmeta-export-download-btn').onclick();
  assert.equal(h.blobDownloads.length, 1);
  assert.equal(h.createdAnchors.length, 1);
  assert.equal(h.createdAnchors[0].download, 'mangaalpha-mappings.ndjson');
});

test('app.css external metadata classes use theme variables without hardcoded colors', () => {
  const idx = cssSource.indexOf('/* External Metadata & Multi-Source Scraper UI */');
  assert.ok(idx >= 0, 'expected new CSS section in app.css');
  const addedCSS = cssSource.slice(idx);
  assert.doesNotMatch(addedCSS, /#[0-9a-fA-F]{3,8}\b|rgb\(|rgba\(/);

  const rootMatch = cssSource.match(/:root\s*\{([^}]*)\}/);
  const lightMatch = cssSource.match(/\[data-theme="light"\]\s*\{([^}]*)\}/);
  assert.ok(rootMatch && lightMatch, 'expected :root and [data-theme="light"] blocks');
  assert.match(rootMatch[1], /--warn-text\s*:/);
  const lightWarnMatch = lightMatch[1].match(/--warn-text\s*:\s*#([0-9a-fA-F]{6})\b/);
  assert.ok(lightWarnMatch, 'expected [data-theme="light"] to define high-contrast --warn-text hex');

  // Verify WCAG AA contrast (>= 4.5:1) of light-theme --warn-text on white #ffffff card background
  const hex = lightWarnMatch[1];
  const lin = (c) => {
    const s = parseInt(c, 16) / 255;
    return s <= 0.03928 ? s / 12.92 : ((s + 0.055) / 1.055) ** 2.4;
  };
  const lum = 0.2126 * lin(hex.slice(0, 2)) + 0.7152 * lin(hex.slice(2, 4)) + 0.0722 * lin(hex.slice(4, 6));
  const contrastOnWhite = 1.05 / (lum + 0.05);
  assert.ok(contrastOnWhite >= 4.5, `expected light --warn-text contrast >= 4.5 on #fff, got ${contrastOnWhite.toFixed(2)}`);

  for (const sel of ['.extmeta-warn-banner-body strong', '.extmeta-wal-warning', '.extmeta-local-wal-hint']) {
    const pos = cssSource.indexOf(sel);
    assert.ok(pos >= 0, `expected ${sel} rule`);
    const block = cssSource.slice(pos, cssSource.indexOf('}', pos) + 1);
    assert.match(block, /color:\s*var\(--warn-text\)/, `${sel} must use var(--warn-text)`);
  }
});

test('footer separator renders pure CSS circle using currentColor without middle-dot glyph', () => {
  assert.match(
    htmlSource,
    /<span id="site-footer-sep" class="site-footer-sep" hidden aria-hidden="true"><\/span>/,
  );
  assert.doesNotMatch(htmlSource, /id="site-footer-sep"[^>]*>·</);

  const sepRuleMatch = cssSource.match(/\.site-footer-sep\s*\{([^}]*)\}/);
  assert.ok(sepRuleMatch, 'expected .site-footer-sep rule in app.css');
  const ruleBody = sepRuleMatch[1];
  assert.match(ruleBody, /width:\s*3px/);
  assert.match(ruleBody, /height:\s*3px/);
  assert.match(ruleBody, /border-radius:\s*50%/);
  assert.match(ruleBody, /background:\s*currentColor/);
  assert.match(ruleBody, /opacity:\s*0\.72/);
});

test('copy unification removes engine-one and Mihon-style phrasing and orders scraper cards properly', () => {
  const h = loadAdminScraperContext({
    apiImpl: async () => ({}),
  });

  h.paintAdminBangumi(h.body, sampleBangumiStatus(), sampleLibraries, {}, sampleOverview());
  const html = h.body.innerHTML;

  // Forbidden legacy strings
  assert.doesNotMatch(html, /引擎一：/);
  assert.doesNotMatch(html, /Mihon\s*风格/);
  assert.doesNotMatch(appSource, /引擎一：/);
  assert.doesNotMatch(appSource, /Mihon\s*风格/);

  // Stat cards & filter dropdown unification
  assert.match(html, /<div class="k">已匹配<\/div>/);
  assert.match(html, /<div class="k">未匹配<\/div>/);
  assert.doesNotMatch(html, /<div class="k">已匹配 Bangumi<\/div>/);
  assert.doesNotMatch(html, /<div class="k">自动未命中<\/div>/);
  assert.match(appSource, /<option value="matched"[^>]*>已匹配<\/option>/);
  assert.match(appSource, /<option value="unmatched"[^>]*>未匹配<\/option>/);
  assert.match(appSource, /<div class="k">元数据已匹配<\/div><div class="v">/);

  // Docs retain Mihon client links while removing Mihon-style market phrasing
  for (const docPath of ['README.md', 'docs/ARCHITECTURE.md', 'docs/METADATA_SOURCES.md']) {
    const docText = fs.readFileSync(docPath, 'utf8');
    assert.doesNotMatch(docText, /Mihon\s*风格/, `${docPath} must not contain Mihon 风格`);
  }
  const readmeText = fs.readFileSync('README.md', 'utf8');
  assert.match(readmeText, /https:\/\/mihon\.app\//);

  const orderedMarkers = [
    'class="stat-grid stat-grid-4"', 'id="extmeta-guide-details"', 'id="extmeta-agent-card"',
    'id="bgm-nsfw-info-card"', '网络代理设置', '<h3>Bangumi 离线索引库</h3>',
    'id="extmeta-market-card"', 'id="extmeta-lib-export-card"', 'id="extmeta-duplicates-card"', 'id="extmeta-comicinfo-card"', 'id="extmeta-export-card"', 'id="bgm-oauth-app-box"',
  ];
  const positions = orderedMarkers.map((marker) => html.indexOf(marker));
  assert.ok(positions.every((pos, index) => pos >= 0 && (!index || pos > positions[index - 1])));
  assert.match(html, /<\/details>\s*<div class="card" id="extmeta-agent-card">/);
  assert.match(html, /<div class="grid-2" style="align-items:start">\s*<div class="card" id="bgm-nsfw-info-card">[\s\S]*?网络代理设置[\s\S]*?<\/div>\s*<\/div>\s*<div class="card">\s*<h3>Bangumi 离线索引库/);
  assert.match(html, /<a href="\/admin\?tab=libraries" data-nav[^>]+>前往书库管理 →<\/a>/);
  assert.match(html, /<details class="card" id="extmeta-export-card">\s*<summary>[\s\S]*?社区脱敏映射包导出[\s\S]*?<\/summary>[\s\S]*?前往社区仓库提 PR/);
  assert.equal(h.doc.getElementById('extmeta-export-card').open, false);
  assert.doesNotMatch(html, /启动批量自动刮削|书库多源顺延优先级链|extmeta-batch-card|extmeta-chains-card|extmeta-runs-card/);
  const scraperDOM = parseRenderedHTML(html);
  const scraperHeadings = scraperDOM
    .findAll((el) => el.tag === 'h3')
    .map((el) => normText(el.textContent));
  assert.deepEqual(scraperHeadings, [
    '使用 AI Agent 协助匹配未命中作品',
    'NSFW 分级识别与按账号隔离',
    '网络代理设置（Bangumi 与扩展元数据通用）',
    'Bangumi 离线索引库',
    '元数据市场与源管理',
    '书库刮削成果导出 / 转为离线源',
    '导出重复漫画排查日志 (.txt)',
    '批量打包导出 ComicInfo.xml (.zip)',
    'Bangumi 进度追踪器（全局 OAuth 应用配置）',
  ]);
  assert.equal(
    scraperDOM
      .findAll((el) => el.tag === 'button')
      .some((el) => /启动批量|全量重匹配|按新.*重匹配/.test(normText(el.textContent))),
    false,
    'scraper page must not expose moved batch scrape or rematch trigger buttons',
  );
  assert.ok(html.includes('/admin?tab=users') && html.includes('/account'));
  assert.equal(h.doc.getElementById('bgm-show-nsfw'), null);
  const nsfwInfoCard = scraperDOM.find((el) => el.attrs.get('id') === 'bgm-nsfw-info-card');
  assert.ok(nsfwInfoCard);
  assert.equal(
    nsfwInfoCard.findAll((el) => el.tag === 'input' && el.attrs.get('type') === 'checkbox').length,
    0,
    'NSFW info card must remain read-only without global toggle checkboxes',
  );
  assert.doesNotMatch(html, /原图不压缩|默认不选/);
});

test('market hides duplicate bangumi_archive sources and chain modal collapses Bangumi into single option', async () => {
  const h = loadAdminScraperContext({
    apiImpl: async (url) => url.endsWith('/libraries') ? sampleLibraries
      : url.endsWith('/metadata/overview') ? twoBgmOverview : {},
  });

  const twoBgmOverview = sampleOverview({
    sources: [
      ...sampleOverview().sources,
      {
        id: 'src-bgm-official',
        repoId: 'repo-1',
        sourceKey: 'bgm-official',
        kind: 'bangumi_archive',
        schemaType: 'bangumi_archive',
        name: 'Bangumi 官方归档源',
        enabled: true,
        ready: true,
        entryCount: 50000,
      },
    ],
  });

  h.paintAdminBangumi(h.body, sampleBangumiStatus(), sampleLibraries, {}, twoBgmOverview);

  const marketCardHTML = h.doc.getElementById('extmeta-market-card')
    ? h.body.innerHTML.slice(
      h.body.innerHTML.indexOf('id="extmeta-market-card"'),
      h.body.innerHTML.indexOf('id="extmeta-export-card"'),
    )
    : '';
  assert.match(marketCardHTML, /已配置扩展数据源（2）/);
  assert.match(marketCardHTML, /2 个已就绪/);
  assert.doesNotMatch(marketCardHTML, /Bangumi 中文增强库/);
  assert.doesNotMatch(marketCardHTML, /Bangumi 官方归档源/);
  assert.match(marketCardHTML, /中文标签词典/);
  assert.match(marketCardHTML, /通用离线图库 A/);

  // Priority chain edit modal only shows single 'bangumi' + offline_sqlite sources
  await h.renderAdminLibraries(h.body);
  const editChainBtn = h.body.querySelector('button[data-lib-chain-edit="lib-1"]');
  assert.ok(editChainBtn);
  editChainBtn.onclick();

  const chainCheckboxes = h.modalBody.querySelectorAll('input[data-mchain-id]');
  assert.deepEqual(
    chainCheckboxes.map((c) => c.getAttribute('data-mchain-id')),
    ['src-sqlite-1', 'bangumi'],
  );
  assert.match(h.modalBody.innerHTML, /内置 Bangumi 源/);
  assert.doesNotMatch(h.modalBody.innerHTML, /Bangumi 中文增强库/);
  assert.doesNotMatch(h.modalBody.innerHTML, /Bangumi 官方归档源/);
});

test('source modals wrap online API fields in collapsible details with neutral hint', () => {
  const h = loadAdminScraperContext({ apiImpl: async () => ({}) });
  const expectedHint = '高级可选：仅用于接入自建或第三方兼容 GET ?q= 协议的查询服务；日常离线图库刮削与封面加载无需填写。';

  // 1. Edit modal without onlineApiUrl/onlineEnabled: collapsed by default
  h.openExtMetaSourceModal({
    id: 'src-1',
    name: '离线源 A',
    kind: 'offline_sqlite',
    enabled: true,
    ready: true,
    onlineApiUrl: '',
    onlineEnabled: false,
  }, [], () => {});
  let detailsEl = h.doc.getElementById('ems-online-details');
  assert.ok(detailsEl && detailsEl.tagName === 'DETAILS');
  assert.equal(detailsEl.open, false);
  let detailsSlice = h.modalBody.innerHTML.slice(
    h.modalBody.innerHTML.indexOf('<details id="ems-online-details"'),
    h.modalBody.innerHTML.indexOf('</details>'),
  );
  assert.match(detailsSlice, /高级选项（可选：自定义在线 API）/);
  assert.ok(detailsSlice.includes(expectedHint));
  assert.match(detailsSlice, /id="ems-online-url"/);
  assert.match(detailsSlice, /id="ems-online-enabled"/);

  // 2. Edit modal with onlineApiUrl set: auto-open
  h.openExtMetaSourceModal({
    id: 'src-2',
    name: '在线源 B',
    kind: 'offline_sqlite',
    enabled: true,
    ready: true,
    onlineApiUrl: 'https://api.example.test/search',
    onlineEnabled: false,
  }, [], () => {});
  detailsEl = h.doc.getElementById('ems-online-details');
  assert.equal(detailsEl.open, true);

  // 3. Edit modal with onlineEnabled set: auto-open
  h.openExtMetaSourceModal({
    id: 'src-3',
    name: '在线源 C',
    kind: 'offline_sqlite',
    enabled: true,
    ready: true,
    onlineApiUrl: '',
    onlineEnabled: true,
  }, [], () => {});
  assert.equal(h.doc.getElementById('ems-online-details').open, true);

  // 4. Add custom source modal: collapsed by default and contains emas-online-url inside details
  h.openExtMetaAddSourceModal([], () => {});
  const addDetails = h.doc.getElementById('emas-online-details');
  assert.ok(addDetails && addDetails.tagName === 'DETAILS');
  assert.equal(addDetails.open, false);
  detailsSlice = h.modalBody.innerHTML.slice(
    h.modalBody.innerHTML.indexOf('<details id="emas-online-details"'),
    h.modalBody.innerHTML.indexOf('</details>'),
  );
  assert.match(detailsSlice, /高级选项（可选：自定义在线 API）/);
  assert.ok(detailsSlice.includes(expectedHint));
  assert.match(detailsSlice, /id="emas-online-url"/);
});

test('legacy Bangumi scrape labels are unified to neutral metadata wording across UI and jump page', () => {
  const stageStart = appSource.indexOf('  function pipelineStageLabel(');
  const stageEnd = appSource.indexOf('  function toast(', stageStart);
  assert.ok(stageStart >= 0 && stageEnd > stageStart);
  const pipelineStageLabel = vm.runInContext(
    appSource.slice(stageStart, stageEnd) + '\npipelineStageLabel;',
    vm.createContext({}),
  );
  assert.equal(pipelineStageLabel('bangumi'), '元数据刮削');

  assert.doesNotMatch(appSource, /刮削 Bangumi/);
  assert.doesNotMatch(appSource, /Bangumi 刮削/);
  assert.doesNotMatch(appSource, /Bangumi 增量刮削/);
  assert.doesNotMatch(appSource, /不改变 Bangumi 绑定/);
  assert.doesNotMatch(appSource, /仅补未绑定 Bangumi/);
  assert.match(appSource, /请在「书库管理」的「定时任务」中配置定时扫库、元数据刮削与自动补封面。/);

  const jumpSource = fs.readFileSync('internal/httpserver/bangumi_jump.go', 'utf8');
  assert.match(jumpSource, /backLabel := "返回元数据刮削中心"/);
  assert.doesNotMatch(jumpSource, /返回 Bangumi 刮削中心/);
});

test('job navigation scrolls and highlights the chosen card once on entry, with live pills on refresh', async () => {
  const keys = ['kobo', 'pipelines', 'scans', 'scrapes', 'covers', 'maint'];
  for (const key of keys) {
    const h = loadAdminScraperContext({
      search: `?tab=jobs&section=${key}`,
      stateInit: { adminTab: 'jobs' },
      apiImpl: async (url) => url.startsWith('/admin/api/scans') ? [{ id: 'scan-1', status: 'running' }] : [],
    });
    await h.renderAdminJobs(h.body);
    assert.match(h.body.innerHTML, /^\s*<nav class="jobs-subnav"/);
    assert.deepEqual(h.body.querySelectorAll('button[data-job-jump]').map((pill) => pill.getAttribute('data-job-jump')), keys);
    assert.match(h.body.innerHTML, /data-job-jump="scans"[^>]*>\s*书库扫描 <span class="badge badge-accent">运行中 1/);
    const card = h.doc.getElementById(`job-sec-${key}`);
    assert.equal(card.getAttribute('data-job-section'), key);
    assert.equal(card.classList.contains('section-jump-flash'), true);
    assert.equal(card.scrolls.length, 1);
    assert.equal(card.scrolls[0].behavior, 'smooth');

    await h.pollCalls[0].fn();
    assert.equal(h.doc.getElementById(`job-sec-${key}`).scrolls, undefined);
    const maintPill = h.body.querySelector('button[data-job-jump="maint"]');
    maintPill.onclick();
    assert.equal(h.ctx.location.search, '?tab=jobs&section=maint');
    assert.equal(maintPill.getAttribute('aria-current'), 'location');
    assert.equal(maintPill.classList.contains('active'), true);
    const maintCard = h.doc.getElementById('job-sec-maint');
    assert.equal(maintCard.classList.contains('section-jump-flash'), true);
    assert.equal(maintCard.scrolls.length, 1);
  }
  assert.match(cssSource, /\[data-job-section\][^{]*\{\s*scroll-margin-top: 84px/);
  assert.match(cssSource, /\.section-jump-flash\s*\{[^}]*1\.8s/);
});

test('library source export card excludes union libraries, defaults to all_covers + no progress + pinToTop, and submits exact payloads', async () => {
  const apiCalls = [];
  const fetchCalls = [];
  const libsWithUnion = [
    { id: 'lib-local-1', name: '本地主库', providerType: 'local', enabled: true },
    { id: 'lib-115-2', name: '网盘归档库', providerType: '115', enabled: true, unionParentId: 'lib-union-9' },
    { id: 'lib-union-9', name: '联合汇总库', providerType: 'union', enabled: true },
  ];

  const h = loadAdminScraperContext({
    apiImpl: async (url, opts = {}) => {
      apiCalls.push({ url, opts });
      if (url === '/admin/api/metadata/convert-library-source') {
        return {
          sourceId: 'msrc_test1',
          sourceName: opts.body.sourceName || '默认离线源',
          seriesCount: 42,
          bookCount: 180,
          coverCount: 150,
          progressCount: opts.body.includeReadingProgress ? 12 : 0,
          pinnedToTop: Boolean(opts.body.pinToTop),
        };
      }
      if (url === '/admin/api/libraries') return libsWithUnion;
      if (url === '/admin/api/bangumi/status') return sampleBangumiStatus();
      if (url === '/admin/api/metadata/overview') return sampleOverview();
      return {};
    },
    fetchImpl: async (url, opts) => {
      fetchCalls.push({ url, opts });
      return {
        ok: true,
        status: 200,
        headers: { get: (k) => (String(k).toLowerCase() === 'content-disposition' ? 'attachment; filename="mangaalpha-library-meta-test.sqlite"' : '') },
        blob: async () => new h.ctx.Blob(['SQLite format 3\0'], { type: 'application/vnd.sqlite3' }),
      };
    },
  });

  h.paintAdminBangumi(h.body, sampleBangumiStatus(), libsWithUnion, {}, sampleOverview());

  // Verify physical library checkboxes exclude virtual union library.
  const libCbs = h.body.querySelectorAll('input[data-extmeta-libexp-lib]');
  assert.deepEqual(libCbs.map((cb) => cb.value), ['lib-local-1', 'lib-115-2']);

  // Verify default control states (allLibs=true, coverMode=all_covers, includeReadingProgress=false, pinToTop=true).
  const allCb = h.doc.getElementById('extmeta-libexp-all-libs');
  const coverSel = h.doc.getElementById('extmeta-libexp-cover-mode');
  const progCb = h.doc.getElementById('extmeta-libexp-progress');
  const pinCb = h.doc.getElementById('extmeta-libexp-pin');
  const nameInput = h.doc.getElementById('extmeta-libexp-name');
  assert.equal(allCb.checked, true);
  assert.equal(coverSel.value, 'all_covers');
  assert.equal(progCb.checked, false);
  assert.equal(pinCb.checked, true);

  // Select a single physical library, opt into progress, set custom name, and trigger one-click convert.
  libCbs[0].checked = true;
  libCbs[0].onchange();
  assert.equal(allCb.checked, false);
  progCb.checked = true;
  progCb.onchange();
  nameInput.value = '迁移备份源';
  nameInput.oninput();

  await h.doc.getElementById('extmeta-libexp-convert-btn').onclick();
  await flushMicrotasks();

  const convertCall = apiCalls.find((c) => c.url === '/admin/api/metadata/convert-library-source');
  assert.ok(convertCall, 'convert-library-source should be called');
  assert.equal(convertCall.opts.method, 'POST');
  assert.deepEqual(JSON.parse(JSON.stringify(convertCall.opts.body)), {
    libraryIds: ['lib-local-1'],
    coverMode: 'all_covers',
    includeReadingProgress: true,
    pinToTop: true,
    sourceName: '迁移备份源',
  });
  assert.ok(h.toasts.some((t) => /迁移备份源/.test(t.msg) && /已置顶第 1 优先级/.test(t.msg)));

  // Switch back to share mode (no progress, series_only covers) and test .sqlite Blob download.
  const progCb2 = h.doc.getElementById('extmeta-libexp-progress');
  const coverSel2 = h.doc.getElementById('extmeta-libexp-cover-mode');
  progCb2.checked = false;
  progCb2.onchange();
  coverSel2.value = 'series_only';
  coverSel2.onchange();

  await h.doc.getElementById('extmeta-libexp-download-btn').onclick();
  await flushMicrotasks();

  assert.equal(fetchCalls.length, 1);
  assert.equal(fetchCalls[0].url, '/admin/api/metadata/export-library-source');
  assert.equal(fetchCalls[0].opts.method, 'POST');
  assert.equal(fetchCalls[0].opts.headers['X-FK115-UI'], '1');
  assert.equal(fetchCalls[0].opts.headers['X-FK115-User-Id'], 'admin');
  assert.deepEqual(JSON.parse(fetchCalls[0].opts.body), {
    libraryIds: ['lib-local-1'],
    coverMode: 'series_only',
    includeReadingProgress: false,
    sourceName: '迁移备份源',
  });
  assert.equal(h.createdAnchors.at(-1).download, 'mangaalpha-library-meta-test.sqlite');
});

test('metadata data tools cards exclude union libraries, default ComicInfo to edited_only, and trigger native GET streaming downloads without resp.blob()', async () => {
  const fetchCalls = [];
  let blobCalled = false;
  let busyMode = false;
  const libsWithUnion = [
    { id: 'lib-local-1', name: '本地主库', providerType: 'local', enabled: true },
    { id: 'lib-115-2', name: '网盘归档库', providerType: '115', enabled: true, unionParentId: 'lib-union-9' },
    { id: 'lib-union-9', name: '联合汇总库', providerType: 'union', enabled: true },
  ];

  const h = loadAdminScraperContext({
    apiImpl: async () => ({}),
    fetchImpl: async (url, opts) => {
      fetchCalls.push({ url, opts });
      if (busyMode) {
        return { ok: false, status: 429, headers: { get: () => '' } };
      }
      if (url.startsWith('/admin/api/metadata/export-duplicates-log')) {
        return {
          ok: true,
          status: 200,
          headers: { get: (k) => (String(k).toLowerCase() === 'content-disposition' ? 'attachment; filename="mangaalpha-duplicates-20250115.txt"' : '') },
          blob: async () => { blobCalled = true; throw new Error('must not buffer large download into JS Blob'); },
        };
      }
      if (url.startsWith('/admin/api/metadata/export-comicinfo-zip')) {
        return {
          ok: true,
          status: 200,
          headers: { get: (k) => (String(k).toLowerCase() === 'content-disposition' ? 'attachment; filename="mangaalpha-comicinfo-20250115.zip"' : '') },
          blob: async () => { blobCalled = true; throw new Error('must not buffer large download into JS Blob'); },
        };
      }
      throw new Error(`unexpected fetch url: ${url}`);
    },
  });

  h.paintAdminBangumi(h.body, sampleBangumiStatus(), libsWithUnion, {}, sampleOverview());

  // Both cards must exist and strictly exclude virtual union library from physical checkboxes.
  assert.ok(h.doc.getElementById('extmeta-duplicates-card'), 'expected duplicates audit log card');
  assert.ok(h.doc.getElementById('extmeta-comicinfo-card'), 'expected ComicInfo.xml batch export card');
  const dupLibCbs = h.body.querySelectorAll('input[data-extmeta-dup-lib]');
  const ciLibCbs = h.body.querySelectorAll('input[data-extmeta-ci-lib]');
  assert.deepEqual(dupLibCbs.map((cb) => cb.value), ['lib-local-1', 'lib-115-2']);
  assert.deepEqual(ciLibCbs.map((cb) => cb.value), ['lib-local-1', 'lib-115-2']);

  // Verify default options: all physical libraries checked; ComicInfo defaults to edited_only.
  const dupAll = h.doc.getElementById('extmeta-dup-all-libs');
  const ciAll = h.doc.getElementById('extmeta-ci-all-libs');
  const ciEdited = h.doc.getElementById('extmeta-ci-scope-edited');
  const ciAllScraped = h.doc.getElementById('extmeta-ci-scope-all');
  assert.equal(dupAll.checked, true);
  assert.equal(ciAll.checked, true);
  assert.equal(ciEdited.checked, true);
  assert.equal(ciAllScraped.checked, false);

  // 1. Export duplicates log with default all physical libraries: HEAD preflight + native <a href download>.
  await h.doc.getElementById('extmeta-dup-export-btn').onclick();
  await flushMicrotasks();
  assert.equal(fetchCalls.length, 1);
  assert.equal(fetchCalls[0].url, '/admin/api/metadata/export-duplicates-log');
  assert.equal(fetchCalls[0].opts.method, 'HEAD');
  assert.equal(fetchCalls[0].opts.headers['X-FK115-UI'], '1');
  assert.equal(fetchCalls[0].opts.headers['X-FK115-User-Id'], 'admin');
  assert.equal(h.createdAnchors.at(-1).href, '/admin/api/metadata/export-duplicates-log');
  assert.equal(h.createdAnchors.at(-1).download, 'mangaalpha-duplicates-20250115.txt');

  // 2. Export ComicInfo.xml with default edited_only scope and all physical libraries.
  await h.doc.getElementById('extmeta-ci-export-btn').onclick();
  await flushMicrotasks();
  assert.equal(fetchCalls.length, 2);
  assert.equal(fetchCalls[1].url, '/admin/api/metadata/export-comicinfo-zip?scope=edited_only');
  assert.equal(fetchCalls[1].opts.method, 'HEAD');
  assert.equal(h.createdAnchors.at(-1).href, '/admin/api/metadata/export-comicinfo-zip?scope=edited_only');
  assert.equal(h.createdAnchors.at(-1).download, 'mangaalpha-comicinfo-20250115.zip');

  // 3. Switch ComicInfo scope to all_scraped and select a specific physical library; verify draft survives repaint.
  ciAllScraped.checked = true;
  ciAllScraped.onchange();
  assert.equal(ciEdited.checked, false);
  ciLibCbs[0].checked = true;
  ciLibCbs[0].onchange();
  assert.equal(ciAll.checked, false);

  h.paintAdminBangumi(h.body, sampleBangumiStatus(), libsWithUnion, {}, sampleOverview());
  assert.equal(h.doc.getElementById('extmeta-ci-scope-all').checked, true);
  assert.equal(h.doc.getElementById('extmeta-ci-all-libs').checked, false);

  await h.doc.getElementById('extmeta-ci-export-btn').onclick();
  await flushMicrotasks();
  assert.equal(fetchCalls.length, 3);
  assert.equal(fetchCalls[2].url, '/admin/api/metadata/export-comicinfo-zip?scope=all_scraped&libraryIds=lib-local-1');
  assert.equal(fetchCalls[2].opts.method, 'HEAD');
  assert.equal(h.createdAnchors.at(-1).href, '/admin/api/metadata/export-comicinfo-zip?scope=all_scraped&libraryIds=lib-local-1');

  // 4. Busy server (429 EXPORT_IN_PROGRESS) shows error toast and does NOT trigger anchor navigation.
  const anchorsBefore429 = h.createdAnchors.length;
  busyMode = true;
  await h.doc.getElementById('extmeta-ci-export-btn').onclick();
  await flushMicrotasks();
  assert.equal(h.createdAnchors.length, anchorsBefore429);
  assert.ok(h.toasts.some((t) => t.kind === 'error' && /正在进行/.test(t.msg)));

  // Confirm zero JS Blob buffering occurred across all streaming exports.
  assert.equal(blobCalled, false);
  assert.equal(h.blobDownloads.length, 0);
});
