'use strict';

const test = require('node:test');
const assert = require('node:assert/strict');
const {
  bootSpaHarness,
  mockResponse,
} = require('./lib/spa-test-harness.cjs');

const CJK_RE = /[\u4e00-\u9fff]/;

function findRequests(h, method, pathname) {
  const upper = String(method || '').toUpperCase();
  return h.requests.filter((r) => (!upper || r.method === upper) && r.pathname === pathname);
}

function makeAdminApi(stateOverrides = {}) {
  const settingsState = Object.assign({
    listenPort: '25600',
    portEditable: true,
    low_bandwidth_policy: 'off',
    default_cover_policy: 'metadata_first',
    cover_size_preset: 'hd',
    cover_size_preset_legacy: 'false',
    page_prefetch_count: '2',
    eink_server_offload_enabled: 'true',
  }, stateOverrides.settings || {});

  const overviewState = Object.assign({
    recommendedRepoUrl: 'https://raw.githubusercontent.com/BlackMuseCode/mangaalpha-metadata-repo/main/repo.json',
    archive: { ready: true, subjectCount: 450000, updating: false },
    mangabaka: {
      sourceId: 'mangabaka',
      installed: false,
      enabled: false,
      ready: false,
      entryCount: 0,
      fileSize: 0,
      manifestUrl: 'https://api.mangabaka.org/v2/database/manifest.json',
      titlePreference: 'en_official',
      autoUpdate: 'weekly',
      importCovers: true,
      syncing: false,
    },
    repos: [],
    sources: [],
    syncs: [],
    activeSyncs: [],
    libraryChains: {},
    libraryChainStates: {},
    defaultChain: ['bangumi'],
  }, stateOverrides.overview || {});

  const bangumiStatus = Object.assign({
    totalSeries: 120,
    matchedCount: 90,
    pendingCount: 20,
    unmatchedCount: 10,
    nsfwCount: 2,
    showNsfw: false,
    proxyUrl: '',
    archive: { ready: true, subjectCount: 450000, updating: false },
    archiveSource: { source: 'zh_cn', customUrl: '' },
    archiveSchedule: { enabled: false, frequency: 'weekly', dayOfWeek: 4, timeOfDay: '06:00' },
  }, stateOverrides.bangumiStatus || {});

  const handler = (req) => {
    if (typeof stateOverrides.onApi === 'function') {
      const custom = stateOverrides.onApi(req, { settingsState, overviewState, bangumiStatus });
      if (custom !== undefined) return custom;
    }
    const p = req.pathname;
    if (p === '/admin/api/settings' && req.method === 'GET') {
      return Object.assign({}, settingsState);
    }
    if (p === '/admin/api/settings' && req.method === 'PUT') {
      const body = req.body || {};
      if (Object.prototype.hasOwnProperty.call(body, 'cover_size_preset')) {
        settingsState.cover_size_preset = String(body.cover_size_preset);
        settingsState.cover_size_preset_legacy = 'false';
      }
      if (Object.prototype.hasOwnProperty.call(body, 'page_prefetch_count')) {
        settingsState.page_prefetch_count = String(body.page_prefetch_count);
      }
      return Object.assign({}, settingsState);
    }
    if (p === '/admin/api/cache' && req.method === 'GET') {
      return {
        entries: [],
        archiveIndexes: 5,
        derivedThumbnails: { files: 4, bytes: 204800 },
        seriesThumbnails: { files: 4, bytes: 1048576 },
        bangumiCovers: { files: 2, bytes: 512000 },
      };
    }
    if (p === '/admin/api/update/status') return { currentVersion: 'v1.0.0', hasUpdate: false };
    if (p === '/admin/api/diagnostics') return { status: {}, events: [] };
    if (p === '/admin/api/archive-passwords') return { groups: [], totalBindings: 0 };
    if (p === '/admin/api/retained-records') return { items: [], total: 0 };
    if (p === '/admin/api/feedback/status') return { bound: false };
    if (p === '/admin/api/server/info') return { features: [] };
    if (p === '/admin/api/libraries' && req.method === 'GET') {
      return stateOverrides.libraries || [
        { id: 'lib-1', name: 'Local Manga', providerType: 'local', rootPath: '/comics', enabled: true },
      ];
    }
    if (p === '/admin/api/bangumi/status') return bangumiStatus;
    if (p === '/admin/api/bangumi/tracker') return {};
    if (p === '/admin/api/metadata/overview') return overviewState;
    if (p === '/admin/api/metadata/mangabaka/config' && req.method === 'PUT') {
      const body = req.body || {};
      if (body.titlePreference) overviewState.mangabaka.titlePreference = body.titlePreference;
      return Object.assign({}, overviewState.mangabaka);
    }
    if (p === '/admin/api/metadata/mangabaka/sync' && req.method === 'POST') {
      overviewState.mangabaka.installed = true;
      overviewState.mangabaka.enabled = true;
      overviewState.mangabaka.syncing = true;
      return mockResponse(202, { id: 'sync-mb-1', sourceId: 'mangabaka', status: 'running', phase: 'downloading' });
    }
    if (p === '/admin/api/metadata/mangabaka' && req.method === 'DELETE') {
      overviewState.mangabaka.installed = false;
      overviewState.mangabaka.enabled = false;
      overviewState.mangabaka.ready = false;
      overviewState.mangabaka.entryCount = 0;
      overviewState.mangabaka.syncing = false;
      return mockResponse(204, null);
    }
    if (p.startsWith('/admin/api/metadata/sources/') && req.method === 'PUT') {
      return Object.assign({ id: p.split('/').pop(), ok: true }, req.body || {});
    }
    if (p === '/admin/api/metadata/sources' && req.method === 'POST') {
      return mockResponse(201, Object.assign({ id: 'src-new' }, req.body || {}));
    }
    return undefined;
  };
  return { handler, settingsState, overviewState, bangumiStatus };
}

function selectOptionValues(selectEl) {
  return selectEl.querySelectorAll('option').map((opt) => opt.getAttribute('value'));
}

// ---------------------------------------------------------------------------
// 1. #35 Legacy 400px One-Time Transition Preset UI (`45b` + `45`)
// ---------------------------------------------------------------------------

test('#35 legacy_400 renders selected, omits cover_size_preset on unrelated save, and disappears forever after switching to hd', async (t) => {
  const apiMock = makeAdminApi({
    settings: {
      cover_size_preset: 'hd',
      cover_size_preset_legacy: 'true',
      page_prefetch_count: '2',
    },
  });
  const h = await bootSpaHarness({
    url: '/admin?tab=settings',
    onApi: apiMock.handler,
  });
  t.after(() => h.dispose());

  // 1. Initial render shows legacy_400 as first and selected option.
  const presetSel = h.assertNodePresent('#set-cover-size-preset');
  assert.deepEqual(selectOptionValues(presetSel), ['legacy_400', 'compact', 'hd', 'uhd']);
  assert.equal(presetSel.value, 'legacy_400');
  const legacyOpt = presetSel.querySelector('option[value="legacy_400"]');
  assert.ok(legacyOpt);
  assert.match(legacyOpt.textContent, /旧版兼容（约 400px · 当前沿用旧缓存）/);
  const settingsText = h.assertNodePresent('#sys-settings-form').textContent;
  assert.match(settingsText, /高清（600px）与超清（800px）档 Bangumi 封面均按需拉取大图/);
  assert.match(settingsText, /此兼容选项将永久隐藏/);

  // 2. Saving unrelated settings while keeping legacy_400 MUST omit cover_size_preset.
  const prefetchInput = h.assertNodePresent('input[name="page_prefetch_count"]');
  await h.input(prefetchInput, '4');
  await h.submit('#sys-settings-form');

  const put1 = findRequests(h, 'PUT', '/admin/api/settings').at(-1);
  assert.ok(put1, 'expected PUT /admin/api/settings');
  assert.equal(put1.body.page_prefetch_count, '4');
  assert.equal(Object.prototype.hasOwnProperty.call(put1.body, 'cover_size_preset'), false);
  assert.equal(apiMock.settingsState.cover_size_preset_legacy, 'true');

  // After refresh, legacy_400 stays present and selected.
  const presetAfterUnrelated = h.assertNodePresent('#set-cover-size-preset');
  assert.equal(presetAfterUnrelated.value, 'legacy_400');
  assert.ok(presetAfterUnrelated.querySelector('option[value="legacy_400"]'));

  // 3. Explicitly choosing "hd" (600px) and saving sends cover_size_preset:"hd", clears legacy, and removes legacy_400.
  await h.change(presetAfterUnrelated, 'hd');
  await h.submit('#sys-settings-form');

  const put2 = findRequests(h, 'PUT', '/admin/api/settings').at(-1);
  assert.ok(put2);
  assert.equal(put2.body.cover_size_preset, 'hd');
  assert.equal(apiMock.settingsState.cover_size_preset_legacy, 'false');

  const presetAfterSwitch = h.assertNodePresent('#set-cover-size-preset');
  assert.deepEqual(selectOptionValues(presetAfterSwitch), ['compact', 'hd', 'uhd']);
  assert.equal(presetAfterSwitch.querySelector('option[value="legacy_400"]'), null);
  assert.equal(presetAfterSwitch.value, 'hd');
});

test('#35 fresh install never renders legacy_400 and EN legacy mode renders clean English with zero CJK leaks', async (t) => {
  const freshApi = makeAdminApi({
    settings: { cover_size_preset: 'hd', cover_size_preset_legacy: 'false' },
  });
  const hFresh = await bootSpaHarness({
    url: '/admin?tab=settings',
    onApi: freshApi.handler,
  });
  t.after(() => hFresh.dispose());

  const freshSel = hFresh.assertNodePresent('#set-cover-size-preset');
  assert.deepEqual(selectOptionValues(freshSel), ['compact', 'hd', 'uhd']);
  assert.equal(freshSel.value, 'hd');

  const legacyEnApi = makeAdminApi({
    settings: { cover_size_preset: 'hd', cover_size_preset_legacy: true },
  });
  const hEn = await bootSpaHarness({
    url: '/admin?tab=settings',
    localStorage: { fk115_ui_lang: 'en' },
    onApi: legacyEnApi.handler,
  });
  t.after(() => hEn.dispose());

  const enSel = hEn.assertNodePresent('#set-cover-size-preset');
  assert.equal(enSel.value, 'legacy_400');
  assert.match(enSel.querySelector('option[value="legacy_400"]').textContent, /Legacy compat \(~400px · Keep existing cache\)/);
  const enFormText = hEn.assertNodePresent('#sys-settings-form').textContent;
  assert.match(enFormText, /both HD \(600px\) and UHD \(800px\) fetch high-res Bangumi covers/);
  assert.equal(CJK_RE.test(enFormText), false, `EN settings form leaked CJK: ${enFormText.match(/[\u4e00-\u9fff]+/g)}`);
});

// ---------------------------------------------------------------------------
// 2. #30 + 1A Language-Adaptive Headliners & MangaBaka One-Click Lifecycle
// ---------------------------------------------------------------------------

test('#30 + 1A EN locale promotes MangaBaka headliner above collapsed Bangumi <details> and wires one-click sync + titlePref', async (t) => {
  const apiMock = makeAdminApi();
  const h = await bootSpaHarness({
    url: '/admin?tab=bangumi',
    localStorage: { fk115_ui_lang: 'en' },
    onApi: apiMock.handler,
  });
  t.after(() => h.dispose());

  const body = h.assertNodePresent('#admin-tab-body');
  const html = body.innerHTML;
  const mbCard = h.assertNodePresent('#extmeta-mangabaka-card[data-extmeta-primary-headliner="mangabaka"]');
  const bgmSecondary = h.assertNodePresent('details.card-collapse[data-extmeta-secondary-headliner="bangumi"]');

  assert.ok(
    html.indexOf('data-extmeta-primary-headliner="mangabaka"') < html.indexOf('data-extmeta-secondary-headliner="bangumi"'),
    'EN locale must render MangaBaka primary headliner before collapsed Bangumi secondary details',
  );
  assert.equal(bgmSecondary.open, false, 'Bangumi secondary headliner must start collapsed in EN locale');
  assert.ok(bgmSecondary.querySelector('#bgm-arch-update'), 'Bangumi controls must remain intact inside collapsed details');
  assert.match(mbCard.textContent, /MangaBaka Global Offline Database/);
  assert.match(mbCard.textContent, /310,000\+ Series · Official Direct & Built-in Covers/);
  assert.match(mbCard.textContent, /Direct Official/);
  assert.equal(CJK_RE.test(body.textContent), false, `EN metadata tab leaked CJK: ${body.textContent.match(/[\u4e00-\u9fff]+/g)}`);

  // Title preference options strictly en_official / romaji / native (no zh_clean).
  const prefSel = h.assertNodePresent('#extmeta-mangabaka-title-pref');
  assert.deepEqual(selectOptionValues(prefSel), ['en_official', 'romaji', 'native']);
  assert.equal(prefSel.value, 'en_official');

  // Changing title preference persists via PUT /admin/api/metadata/mangabaka/config.
  await h.change(prefSel, 'romaji');
  const cfgPut = findRequests(h, 'PUT', '/admin/api/metadata/mangabaka/config').at(-1);
  assert.ok(cfgPut);
  assert.deepEqual(cfgPut.body, { titlePreference: 'romaji' });

  // Clicking one-click Enable & Sync invokes POST /admin/api/metadata/mangabaka/sync with { force: false }.
  await h.click('#extmeta-mangabaka-sync-btn');
  const syncPost = findRequests(h, 'POST', '/admin/api/metadata/mangabaka/sync').at(-1);
  assert.ok(syncPost);
  assert.deepEqual(syncPost.body, { force: false });
});

test('#30 + 1A MangaBaka ready state renders stats, force re-download, and confirm-gated removal', async (t) => {
  const apiMock = makeAdminApi({
    overview: {
      mangabaka: {
        sourceId: 'mangabaka',
        installed: true,
        enabled: true,
        ready: true,
        entryCount: 312450,
        fileSize: 98 * 1024 * 1024,
        manifestUrl: 'https://api.mangabaka.org/v2/database/manifest.json',
        titlePreference: 'native',
        autoUpdate: 'weekly',
        importCovers: true,
        lastUpdatedAt: '2027-01-01T08:00:00Z',
        syncing: false,
      },
    },
  });
  const h = await bootSpaHarness({
    url: '/admin?tab=bangumi',
    localStorage: { fk115_ui_lang: 'en' },
    onApi: apiMock.handler,
  });
  t.after(() => h.dispose());

  const mbCard = h.assertNodePresent('#extmeta-mangabaka-card');
  assert.match(mbCard.textContent, /312,450/);
  assert.equal(h.assertNodePresent('#extmeta-mangabaka-title-pref').value, 'native');

  // Force re-download button posts { force: true }.
  await h.click('#extmeta-mangabaka-force-btn');
  const forcePost = findRequests(h, 'POST', '/admin/api/metadata/mangabaka/sync').at(-1);
  assert.ok(forcePost);
  assert.deepEqual(forcePost.body, { force: true });

  // Reset syncing flag and switch tabs so delete button is enabled, then confirm removal.
  apiMock.overviewState.mangabaka.syncing = false;
  await h.click('button[data-admin-tab="settings"]');
  await h.click('button[data-admin-tab="bangumi"]');
  await h.click('#extmeta-mangabaka-delete-btn');
  h.assertNodePresent('#confirm-backdrop');
  await h.click('#confirm-ok-btn');
  assert.equal(findRequests(h, 'DELETE', '/admin/api/metadata/mangabaka').length, 1);
});

test('#30 + 1A zh-CN locale keeps Bangumi primary headliner first and collapses MangaBaka below', async (t) => {
  const apiMock = makeAdminApi();
  const h = await bootSpaHarness({
    url: '/admin?tab=bangumi',
    onApi: apiMock.handler,
  });
  t.after(() => h.dispose());

  const body = h.assertNodePresent('#admin-tab-body');
  const html = body.innerHTML;
  const mbSecondary = h.assertNodePresent('details.card-collapse[data-extmeta-secondary-headliner="mangabaka"]');
  assert.equal(mbSecondary.open, false, 'MangaBaka secondary details must start collapsed in zh-CN');
  h.assertNodeAbsent('[data-extmeta-secondary-headliner="bangumi"]');
  assert.ok(
    html.indexOf('<h3>Bangumi 离线索引库</h3>') < html.indexOf('data-extmeta-secondary-headliner="mangabaka"'),
    'zh-CN locale must render Bangumi primary card before collapsed MangaBaka details',
  );
  assert.match(mbSecondary.querySelector('summary').textContent, /全球英文 \/ 罗马音离线库（MangaBaka · 31 万\+ 系列）/);

  // One-click sync button inside secondary details still triggers built-in MangaBaka sync.
  await h.click('#extmeta-mangabaka-sync-btn');
  const syncPost = findRequests(h, 'POST', '/admin/api/metadata/mangabaka/sync').at(-1);
  assert.ok(syncPost);
  assert.deepEqual(syncPost.body, { force: false });
});

// ---------------------------------------------------------------------------
// 3. Market Bilingual nameEn/descriptionEn, Mirror/Direct Badges & mangabaka_v2 Title Modes
// ---------------------------------------------------------------------------

test('#30 market cards localize nameEn/descriptionEn across locales and render mirror + direct badges', async (t) => {
  const repoManifestRaw = JSON.stringify({
    schema: 'mangaalpha-repo-v1',
    name: '社区开放元数据仓库',
    nameEn: 'Community Open Metadata Repository',
    description: '中文仓库描述',
    descriptionEn: 'Official community bilingual metadata repository',
    sources: [],
  });
  const sharedOverview = {
    repos: [
      {
        id: 'repo-comm',
        name: '社区开放元数据仓库',
        description: '中文仓库描述',
        url: 'https://raw.githubusercontent.com/BlackMuseCode/mangaalpha-metadata-repo/main/repo.json',
        repoVersion: 'v2.0',
        rawJson: repoManifestRaw,
        enabled: true,
        lastSyncedAt: '2027-01-01T00:00:00Z',
      },
    ],
    sources: [
      {
        id: 'src-gcd',
        repoId: 'repo-comm',
        sourceKey: 'gcd-comics-en',
        kind: 'offline_sqlite',
        schemaType: 'mangaalpha_meta_v2',
        name: '美漫离线库（GCD 英文版）',
        nameEn: 'Western Comics Offline DB (GCD English)',
        description: '面向美漫/欧漫的离线元数据',
        descriptionEn: 'Offline Western & European comics metadata powered by GCD',
        mirrorManifestUrl: 'https://dl.malpha.cc/metadata/gcd-comics-en/latest.json',
        autoUpdate: 'monthly',
        enabled: true,
        ready: true,
        entryCount: 42000,
      },
      {
        id: 'src-mb-repo',
        repoId: 'repo-comm',
        sourceKey: 'mangabaka-daily',
        kind: 'offline_sqlite',
        schemaType: 'mangabaka_v2',
        name: 'MangaBaka 每日快照',
        nameEn: 'MangaBaka Daily Snapshot',
        description: 'MangaBaka 全球离线库（官方直连）',
        descriptionEn: 'MangaBaka global offline database via direct official snapshot',
        titleMode: 'romaji',
        autoUpdate: 'weekly',
        importCovers: true,
        enabled: true,
        ready: true,
        entryCount: 310000,
      },
    ],
  };

  // zh-CN locale shows Chinese names/descriptions + Chinese mirror/direct badges.
  const zhApi = makeAdminApi({ overview: sharedOverview });
  const hZh = await bootSpaHarness({ url: '/admin?tab=bangumi', onApi: zhApi.handler });
  t.after(() => hZh.dispose());

  const zhMarket = hZh.assertNodePresent('#extmeta-market-card');
  assert.match(zhMarket.textContent, /社区开放元数据仓库/);
  assert.match(zhMarket.textContent, /美漫离线库（GCD 英文版）/);
  assert.match(zhMarket.textContent, /面向美漫\/欧漫的离线元数据/);
  assert.match(zhMarket.querySelector('[data-extmeta-mirror-badge="true"]').textContent, /国内镜像加速/);
  assert.match(zhMarket.querySelector('[data-extmeta-direct-badge="mangabaka"]').textContent, /官方直连/);
  assert.match(zhMarket.textContent, /标题策略：罗马音优先/);

  // EN locale switches to nameEn/descriptionEn + English mirror/direct badges with zero CJK leaks.
  const enApi = makeAdminApi({ overview: sharedOverview });
  const hEn = await bootSpaHarness({
    url: '/admin?tab=bangumi',
    localStorage: { fk115_ui_lang: 'en' },
    onApi: enApi.handler,
  });
  t.after(() => hEn.dispose());

  const enMarket = hEn.assertNodePresent('#extmeta-market-card');
  assert.match(enMarket.textContent, /Community Open Metadata Repository/);
  assert.match(enMarket.textContent, /Official community bilingual metadata repository/);
  assert.match(enMarket.textContent, /Western Comics Offline DB \(GCD English\)/);
  assert.match(enMarket.textContent, /Offline Western & European comics metadata powered by GCD/);
  assert.match(enMarket.textContent, /MangaBaka Daily Snapshot/);
  assert.match(enMarket.querySelector('[data-extmeta-mirror-badge="true"]').textContent, /Fast Mirror \+ GitHub Fallback/);
  assert.match(enMarket.querySelector('[data-extmeta-direct-badge="mangabaka"]').textContent, /Direct Official/);
  assert.match(enMarket.textContent, /Title Mode: Romaji first/);
  assert.equal(CJK_RE.test(enMarket.textContent), false, `EN market card leaked CJK: ${enMarket.textContent.match(/[\u4e00-\u9fff]+/g)}`);
});

test('#30 mangabaka_v2 edit & add modals strictly expose en_official/romaji/native and hide zh_clean', async (t) => {
  const apiMock = makeAdminApi({
    overview: {
      sources: [
        {
          id: 'src-mb-edit',
          repoId: 'repo-1',
          kind: 'offline_sqlite',
          schemaType: 'mangabaka_v2',
          name: 'MangaBaka Snapshot',
          nameEn: 'MangaBaka Snapshot',
          titleMode: 'romaji',
          tagDisplayMode: 'raw',
          autoUpdate: 'weekly',
          importCovers: true,
          enabled: true,
          ready: true,
          entryCount: 310000,
        },
      ],
    },
  });
  const h = await bootSpaHarness({
    url: '/admin?tab=bangumi',
    onApi: apiMock.handler,
  });
  t.after(() => h.dispose());

  // 1. Edit modal for mangabaka_v2 shows ONLY en_official/romaji/native (never zh_clean) and omits gallery-only buttons.
  await h.click('button[data-extmeta-src-edit="src-mb-edit"]');
  const editTitleSel = h.assertNodePresent('#ems-title-mode');
  assert.deepEqual(selectOptionValues(editTitleSel), ['en_official', 'romaji', 'native']);
  assert.equal(editTitleSel.value, 'romaji');
  h.assertNodeAbsent('#ems-refresh-authors');
  h.assertNodeAbsent('#ems-dict-sync');

  await h.change(editTitleSel, 'native');
  await h.click('#ems-save-btn');
  const editPut = findRequests(h, 'PUT', '/admin/api/metadata/sources/src-mb-edit').at(-1);
  assert.ok(editPut);
  assert.equal(editPut.body.titleMode, 'native');

  // 2. Add Custom Source modal dynamically swaps titleMode options when selecting mangabaka_v2 vs gallery_v1.
  await h.click('#extmeta-source-add-btn');
  const schemaSel = h.assertNodePresent('#emas-schema');
  assert.ok(selectOptionValues(schemaSel).includes('mangabaka_v2'));

  await h.change(schemaSel, 'mangabaka_v2');
  const addTitleField = h.assertNodePresent('#emas-title-mode-field');
  const addTitleSel = h.assertNodePresent('#emas-title-mode');
  assert.equal(addTitleField.hidden, false);
  assert.deepEqual(selectOptionValues(addTitleSel), ['en_official', 'romaji', 'native']);
  assert.equal(addTitleSel.value, 'en_official');
  assert.equal(h.assertNodePresent('#emas-tag-dict-field').hidden, true);
  assert.equal(h.assertNodePresent('#emas-gallery-dict-hint').hidden, true);
  assert.equal(h.assertNodePresent('#emas-import-covers').checked, true);

  await h.change(addTitleSel, 'romaji');
  await h.input('#emas-name', 'Custom MangaBaka');
  await h.click('#emas-create-btn');
  const createPost = findRequests(h, 'POST', '/admin/api/metadata/sources').at(-1);
  assert.ok(createPost);
  assert.equal(createPost.body.schemaType, 'mangabaka_v2');
  assert.equal(createPost.body.titleMode, 'romaji');

  // Re-open and verify switching mangabaka_v2 -> gallery_v1 restores gallery options cleanly.
  await h.click('#extmeta-source-add-btn');
  await h.change('#emas-schema', 'mangabaka_v2');
  assert.deepEqual(selectOptionValues(h.assertNodePresent('#emas-title-mode')), ['en_official', 'romaji', 'native']);
  await h.change('#emas-schema', 'gallery_v1');
  assert.deepEqual(selectOptionValues(h.assertNodePresent('#emas-title-mode')), ['zh_clean', 'jpn_raw', 'en_raw']);
  assert.equal(h.assertNodePresent('#emas-gallery-dict-hint').hidden, false);
});

test('#30 built-in MangaBaka card isolates state from repo mangabaka_v2 sources, disables titlePref during sync, and localizes sync phase', async (t) => {
  const apiMock = makeAdminApi({
    overview: {
      mangabaka: {
        sourceId: 'mangabaka',
        installed: false,
        enabled: false,
        ready: false,
        entryCount: 0,
        fileSize: 0,
        titlePreference: 'en_official',
        syncing: false,
      },
      sources: [
        {
          id: 'repo-mb-mirror',
          repoId: 'repo-community',
          kind: 'offline_sqlite',
          schemaType: 'mangabaka_v2',
          name: 'Third-party MB',
          nameEn: 'Third-party MB',
          enabled: true,
          ready: true,
          entryCount: 99999,
          fileSize: 12345678,
          lastError: 'OTHER_SOURCE_ERR_MUST_NOT_LEAK',
        },
      ],
    },
  });
  const h = await bootSpaHarness({
    url: '/admin?tab=bangumi',
    lang: 'en',
    onApi: apiMock.handler,
  });
  t.after(() => h.dispose());

  // 1. Built-in card must NOT bleed entryCount or lastError from unrelated repo mangabaka_v2 source.
  const mbCard = h.assertNodePresent('#extmeta-mangabaka-card');
  assert.doesNotMatch(mbCard.textContent, /OTHER_SOURCE_ERR_MUST_NOT_LEAK/);
  assert.doesNotMatch(mbCard.textContent, /99,999/);
  assert.equal(h.assertNodePresent('#extmeta-mangabaka-title-pref').disabled, false);

  // 2. While built-in MangaBaka is syncing, title-preference select is disabled and phase is localized (not raw 'downloading').
  const syncMock = makeAdminApi({
    overview: {
      mangabaka: {
        sourceId: 'mangabaka',
        installed: true,
        enabled: true,
        ready: false,
        entryCount: 0,
        titlePreference: 'romaji',
        syncing: true,
        activeSync: {
          sourceId: 'mangabaka',
          status: 'running',
          phase: 'downloading',
          downloadedBytes: 512000,
          totalBytes: 1024000,
        },
      },
      sources: [],
    },
  });
  const hSyncZh = await bootSpaHarness({
    url: '/admin?tab=bangumi',
    lang: 'zh-CN',
    onApi: syncMock.handler,
  });
  t.after(() => hSyncZh.dispose());

  const mbCardSync = hSyncZh.assertNodePresent('#extmeta-mangabaka-card');
  assert.equal(hSyncZh.assertNodePresent('#extmeta-mangabaka-title-pref').disabled, true);
  assert.match(mbCardSync.textContent, /下载中/);
  assert.doesNotMatch(mbCardSync.textContent, /同步状态：downloading/);
});
