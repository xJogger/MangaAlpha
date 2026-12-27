'use strict';

const test = require('node:test');
const assert = require('node:assert/strict');
const {
  bootSpaHarness,
  mockResponse,
  createDeferred,
  DomEvent,
} = require('./lib/spa-test-harness.cjs');

// ===========================================================================
// Shared Fixtures & Helpers
// ===========================================================================

const SETTINGS_LINK = 'a[href="/__android/settings"]';
const STOP_LINK = 'a[href="/__android/stop"]';

function makeAdminStatusFixture(overrides = {}) {
  return {
    libraries: 1,
    hiddenLibraries: 0,
    series: 5,
    books: 12,
    comicBytes: 512,
    bgmMatched: 2,
    configured115: false,
    webdavAccounts: 0,
    version: 'v4.0.0',
    dataDir: '/data',
    mihonAddresses: ['http://127.0.0.1:25600'],
    ...overrides,
  };
}

function makeAccountMeFixture({ isAdmin = true, username = 'reader', overrides = {} } = {}) {
  return {
    isAdmin,
    user: { username },
    preferences: {},
    visibleLibraries: [],
    authorizedLibraries: [],
    hiddenLibraryIds: [],
    clients: {
      komgaUrl: 'http://127.0.0.1:25600',
      koreaderOpdsUrl: 'http://127.0.0.1:25600/api/opds/v1.2',
      komgaOpdsUrl: 'http://127.0.0.1:25600/opds/v1.2/catalog',
    },
    ...overrides,
  };
}

function createBaseApi(overrides = {}) {
  return (req) => {
    if (typeof overrides.custom === 'function') {
      const customRes = overrides.custom(req);
      if (customRes !== undefined) return customRes;
    }
    const { pathname, method } = req;
    if (pathname === '/admin/api/update/status' && method === 'GET') {
      return overrides.updateStatus || { currentVersion: 'v4.0.0', hasUpdate: false };
    }
    if (pathname === '/admin/api/status' && method === 'GET') {
      return overrides.status || makeAdminStatusFixture();
    }
    if (pathname === '/admin/api/me' && method === 'GET') {
      return typeof overrides.me === 'function' ? overrides.me(req) : (overrides.me || makeAccountMeFixture());
    }
    if (pathname === '/admin/api/auth/api-keys' && method === 'GET') {
      return overrides.apiKeys || [];
    }
    if (pathname === '/admin/api/bangumi/tracker' && method === 'GET') {
      return typeof overrides.tracker === 'function' ? overrides.tracker(req) : (overrides.tracker || { records: [] });
    }
    if (pathname === '/admin/api/me/devices/register' && method === 'POST') {
      return overrides.registerDevice || { ok: true };
    }
    if (pathname === '/admin/api/me/devices' && method === 'GET') {
      return overrides.devices || [];
    }
    if (pathname === '/admin/api/auth/sessions' && method === 'GET') {
      return overrides.sessions || [];
    }
    if (pathname === '/admin/api/me/client-connections' && method === 'GET') {
      return overrides.clientConnections || [];
    }
    if (pathname === '/admin/api/libraries' && method === 'GET') {
      return typeof overrides.adminLibraries === 'function' ? overrides.adminLibraries(req) : (overrides.adminLibraries || []);
    }
    if (pathname === '/api/v1/libraries' && method === 'GET') {
      return typeof overrides.libraries === 'function' ? overrides.libraries(req) : (overrides.libraries || []);
    }
    if (pathname === '/admin/api/webdav-accounts' && method === 'GET') return [];
    if (pathname === '/admin/api/gdrive-accounts' && method === 'GET') return [];
    if (pathname === '/admin/api/remote-accounts' && method === 'GET') return [];
    if (pathname === '/admin/api/schedules' && method === 'GET') return { timezone: 'Asia/Shanghai', schedules: {} };
    if (pathname === '/admin/api/sweep-prefs' && method === 'GET') return { prefs: {} };
    if (pathname === '/admin/api/metadata/overview' && method === 'GET') {
      return overrides.metadataOverview || { repos: [], sources: [], libraryChains: {}, syncs: [] };
    }
    if (pathname === '/admin/api/bangumi/status' && method === 'GET') {
      return overrides.bangumiStatus || {
        totalSeries: 10,
        matchedCount: 8,
        pendingCount: 1,
        unmatchedCount: 1,
        archive: { ready: true, updating: false },
      };
    }
    if (pathname === '/admin/api/pipelines' && method === 'GET') return overrides.pipelines || [];
    if (pathname === '/admin/api/scans' && method === 'GET') return overrides.scans || [];
    if (pathname === '/admin/api/bangumi/runs' && method === 'GET') return overrides.bgmRuns || [];
    if (pathname === '/admin/api/metadata/scrape-runs' && method === 'GET') return overrides.extRuns || { runs: [] };
    if (pathname === '/admin/api/cover-jobs' && method === 'GET') return overrides.coverJobs || [];
    if (pathname === '/admin/api/maintenance-jobs' && method === 'GET') return overrides.maintJobs || [];
    if (pathname === '/admin/api/kobo/queue' && method === 'GET') return overrides.koboQueue || { koboQueue: null };
    if (pathname === '/admin/api/ingest-logs' && method === 'GET') return overrides.ingestLogs || [];
    if (pathname === '/admin/api/cache' && method === 'GET') {
      return { entries: {}, seriesThumbnails: {}, bangumiCovers: {} };
    }
    if (pathname === '/admin/api/settings' && method === 'GET') {
      return overrides.settings || { listenPort: '25600' };
    }
    if (pathname === '/admin/api/diagnostics' && method === 'GET') {
      return overrides.diagnostics || { status: { eventsCount: 2, totalBytes: 256, verbose: false }, events: [] };
    }
    if (pathname === '/admin/api/archive-passwords' && method === 'GET') {
      return { groups: [], totalPasswords: 0, totalBindings: 0 };
    }
    if (pathname === '/admin/api/retained-records' && method === 'GET') {
      return { items: [], total: 0, page: 0, size: 20, matchedCount: 0 };
    }
    if (pathname === '/admin/api/retained-records/match' && method === 'GET') {
      return { items: [] };
    }
    if (pathname === '/admin/api/feedback/status' && method === 'GET') {
      return { bound: false, portalUrl: 'https://malpha.cc/feedback' };
    }
    if (pathname === '/api/v1/client-settings/user/list' && method === 'GET') {
      return overrides.clientSettings || {};
    }
    if (/^\/admin\/api\/series\/[^/]+\/versions$/.test(pathname) && method === 'GET') return [];
    if (/^\/api\/v1\/series\/[^/]+\/collections$/.test(pathname) && method === 'GET') return [];
    if (/^\/api\/v1\/books\/[^/]+\/readlists$/.test(pathname) && method === 'GET') return [];
    return undefined;
  };
}

function makeOneShotDetailFixture(overrides = {}) {
  const baseBook = {
    id: 'b-os',
    name: 'Look Back.cbz',
    size: '18 MB',
    sizeBytes: 18874368,
    oneshot: true,
    media: { status: 'READY', mediaType: 'application/zip', pagesCount: 42 },
    metadata: {
      title: 'Look Back.cbz',
      number: 'S-1',
      numberSort: 1,
      releaseDate: '2024-05-01',
      isbn: '978-4-08-882822-0',
      authors: [{ name: '藤本树', role: 'writer' }],
      tags: ['卷级标签'],
      links: [{ label: '官方页', url: 'https://example.test/look-back' }],
      summary: '单卷精彩简介',
    },
    readProgress: { completed: false, page: 12 },
  };
  const base = {
    series: {
      id: 's-os',
      oneshot: true,
      booksCount: 1,
      booksReadCount: 0,
      booksInProgressCount: 1,
      metadata: { title: '蓦然回首', status: 'ENDED', summary: '', genres: ['剧情'], tags: ['短篇'] },
      booksMetadata: { summary: '单卷精彩简介', summaryNumber: 'S-1', tags: ['短篇', '卷级标签'] },
    },
    rawMeta: {
      title: '蓦然回首',
      titleLock: true,
      status: 'ENDED',
      readingDirection: 'RIGHT_TO_LEFT',
      coverSource: 'auto',
      bgmSubjectId: 900,
      isNsfw: false,
      authors: [{ name: '藤本树', role: 'writer' }],
      genres: ['剧情'],
      tags: ['短篇'],
      summary: '',
    },
    oneShotOverride: true,
    fileBackedOneShot: false,
    effectiveOneShot: true,
    canToggleOneShot: true,
    originalName: 'Look Back',
    relativePath: '_oneshots/Look Back.cbz',
    totalSize: '18 MB',
    library: { id: 'lib-u', name: '联合单篇库', providerType: 'union' },
    books: [structuredClone(baseBook)],
    bookExtras: {},
    oneShotBookDetail: {
      book: structuredClone(baseBook),
      rawBookMeta: {
        title: '',
        summary: '单卷精彩简介',
        number: 'S-1',
        numberSort: 1,
        releaseDate: '2024-05-01',
        isbn: '978-4-08-882822-0',
        authors: [],
        tags: ['卷级标签'],
        links: [{ label: '官方页', url: 'https://example.test/look-back' }],
        summaryLock: false,
        comicInfoStatus: 'parsed',
        coverSource: 'auto',
      },
      seriesBangumiBound: true,
      relativePath: '_oneshots/Look Back.cbz',
      archiveType: 'CBZ',
      encrypted: true,
      unlocked: false,
      bgmVolume: { subjectId: 901, seriesSubjectId: 900, isNsfw: false },
      extSource: { sourceId: 'catalog', entryId: 'entry-7', sourceName: '扩展图库' },
      unionSources: [
        { sourceLibraryName: '优先层', providerType: 'local', sourceSize: 18874368, active: true },
        { sourceLibraryName: '备用层', providerType: 'local', sourceSize: 18000000, active: false },
      ],
      indexStatus: '42 页（已建索引）',
      downloadSpeed: '12 MB/s',
    },
  };
  return { ...base, ...overrides };
}

function makeBookDetailFixture(overrides = {}) {
  return {
    seriesId: 's1',
    seriesTitle: '测试系列',
    libraryName: '本地库',
    providerType: 'local',
    archiveType: 'CBZ',
    relativePath: '测试系列/Vol 1.cbz',
    indexStatus: '40 页',
    downloadSpeed: '10 MB/s',
    previousBookId: 'b0',
    nextBookId: 'b2',
    book: {
      id: 'b1',
      name: 'Vol 1.cbz',
      size: '5 MB',
      media: { pagesCount: 40 },
      metadata: { title: '第一卷' },
      readProgress: { page: 8, completed: false },
    },
    rawBookMeta: {},
    ...overrides,
  };
}

async function confirmDialog(h) {
  const okBtn = h.assertNodePresent('#confirm-ok-btn', 'expected confirm modal OK button');
  await h.click(okBtn);
}

// ===========================================================================
// 1. Android Client Bridge, Shell Settings/Stop, Language & Folder Picker
// ===========================================================================

test('remote Android exposes phone settings on account, admin, login, and setup without stop action', async (t) => {
  const userAgent = 'Mozilla/5.0 FK115Android/1';
  const bridge = { isLocalMode: () => false };

  // 1. Admin page
  const hAdmin = await bootSpaHarness({
    url: '/admin?tab=overview',
    userAgent,
    fk115AndroidBridge: bridge,
    onApi: createBaseApi({ me: makeAccountMeFixture({ isAdmin: true }) }),
  });
  t.after(() => hAdmin.dispose());
  assert.equal(hAdmin.MA.core.isAndroidClient(), true);
  assert.equal(hAdmin.MA.core.isAndroidLocalClient(), false);
  assert.match(hAdmin.MA.core.androidSettingsLink(), /href="\/__android\/settings"/);
  const adminActions = hAdmin.assertNodePresent('.topbar-actions');
  assert.ok(adminActions.querySelector(SETTINGS_LINK), 'admin topbar must expose phone settings link');
  hAdmin.assertNodeAbsent(STOP_LINK, 'remote Android admin must not expose stop link');
  assert.match(hAdmin.document.getElementById('admin-tab-body').textContent, /当前正在使用/);

  // 2. Regular non-admin user on /account
  const hAccount = await bootSpaHarness({
    url: '/account',
    userAgent,
    auth: { userId: 'u-reader', username: 'reader', role: 'user', isAdmin: false },
    onApi: createBaseApi({ me: makeAccountMeFixture({ isAdmin: false }) }),
  });
  t.after(() => hAccount.dispose());
  const accActions = hAccount.assertNodePresent('.topbar-actions');
  assert.ok(accActions.querySelector(SETTINGS_LINK), 'account topbar must expose phone settings link');
  assert.equal(hAccount.document.querySelectorAll(SETTINGS_LINK).length, 1);
  hAccount.assertNodeAbsent(STOP_LINK);

  // 3. Login screen (unauthenticated)
  const hLogin = await bootSpaHarness({
    url: '/login',
    userAgent,
    fk115AndroidBridge: bridge,
    auth: null,
    onApi: createBaseApi(),
  });
  t.after(() => hLogin.dispose());
  const loginThemeBtn = hLogin.assertNodePresent('#login-theme-btn');
  assert.ok(loginThemeBtn.parentElement.querySelector(SETTINGS_LINK), 'login screen must expose phone settings link');
  hLogin.assertNodeAbsent(STOP_LINK);

  // 4. Setup screen (unclaimed)
  const hSetup = await bootSpaHarness({
    url: '/setup',
    userAgent,
    fk115AndroidBridge: bridge,
    auth: { claimed: false, authenticated: false, userId: '', username: '', isAdmin: false },
    onApi: createBaseApi(),
  });
  t.after(() => hSetup.dispose());
  const setupThemeBtn = hSetup.assertNodePresent('#setup-theme-btn');
  assert.ok(setupThemeBtn.parentElement.querySelector(SETTINGS_LINK), 'setup screen must expose phone settings link');
  hSetup.assertNodeAbsent(STOP_LINK);
});

test('local Android exposes stop only on the admin page for administrators', async (t) => {
  const clients = [
    { userAgent: 'Mozilla/5.0 FK115Android/1 FK115AndroidLocal/1', fk115AndroidBridge: undefined },
    { userAgent: 'Mozilla/5.0 FK115Android/1', fk115AndroidBridge: { isLocalMode: () => true } },
  ];
  for (const client of clients) {
    const h = await bootSpaHarness({
      url: '/admin?tab=overview',
      userAgent: client.userAgent,
      fk115AndroidBridge: client.fk115AndroidBridge,
      onApi: createBaseApi({ me: makeAccountMeFixture({ isAdmin: true }) }),
    });
    t.after(() => h.dispose());

    assert.equal(h.MA.core.isAndroidClient(), true);
    assert.equal(h.MA.core.isAndroidLocalClient(), true);
    const adminActions = h.assertNodePresent('.topbar-actions');
    assert.ok(adminActions.querySelector(SETTINGS_LINK), 'local Android admin must expose settings link');
    assert.ok(adminActions.querySelector(STOP_LINK), 'local Android admin must expose stop link');

    // Navigating to /account hides stop link while keeping single settings link
    await h.navigateTo('/account');
    assert.equal(h.document.querySelectorAll(SETTINGS_LINK).length, 1);
    h.assertNodeAbsent(STOP_LINK, 'account page must never expose stop link');

    // Non-admin regular user never gets stop link even if renderShell("admin", ...) is invoked
    const hRegular = await bootSpaHarness({
      url: '/account',
      userAgent: client.userAgent,
      fk115AndroidBridge: client.fk115AndroidBridge,
      auth: { userId: 'u2', username: 'reader', role: 'user', isAdmin: false },
      onApi: createBaseApi({ me: makeAccountMeFixture({ isAdmin: false }) }),
    });
    t.after(() => hRegular.dispose());
    hRegular.MA.core.renderShell('admin', '');
    hRegular.assertNodePresent(SETTINGS_LINK);
    hRegular.assertNodeAbsent(STOP_LINK, 'non-admin user must never see stop link');
  }
});

test('desktop and mobile browsers expose neither phone settings nor stop actions', async (t) => {
  const browsers = [
    'Mozilla/5.0 (X11; Linux x86_64) Firefox/145.0',
    'Mozilla/5.0 (Linux; Android 15) Chrome/145.0.0.0 Mobile Safari/537.36',
  ];
  for (const userAgent of browsers) {
    const hAuth = await bootSpaHarness({
      url: '/account',
      userAgent,
      onApi: createBaseApi({ me: makeAccountMeFixture({ isAdmin: true }) }),
    });
    t.after(() => hAuth.dispose());
    assert.equal(hAuth.MA.core.isAndroidClient(), false);
    assert.equal(hAuth.MA.core.isAndroidLocalClient(), false);
    hAuth.assertNodeAbsent(SETTINGS_LINK);
    hAuth.assertNodeAbsent(STOP_LINK);

    await hAuth.navigateTo('/admin?tab=overview');
    hAuth.assertNodeAbsent(SETTINGS_LINK);
    hAuth.assertNodeAbsent(STOP_LINK);

    const hLogin = await bootSpaHarness({ url: '/login', userAgent, auth: null, onApi: createBaseApi() });
    t.after(() => hLogin.dispose());
    hLogin.assertNodePresent('#login-theme-btn');
    hLogin.assertNodeAbsent(SETTINGS_LINK);
    hLogin.assertNodeAbsent(STOP_LINK);

    const hSetup = await bootSpaHarness({
      url: '/setup',
      userAgent,
      auth: { claimed: false, authenticated: false, userId: '', username: '', isAdmin: false },
      onApi: createBaseApi(),
    });
    t.after(() => hSetup.dispose());
    hSetup.assertNodePresent('#setup-theme-btn');
    hSetup.assertNodeAbsent(SETTINGS_LINK);
    hSetup.assertNodeAbsent(STOP_LINK);
  }
});

test('Android bridges sync UI language, system bar theme, SAF folder picker event, and default Android device label', async (t) => {
  // 1. MangaAlphaAndroid bridge: language read/write + default device registration label
  const nativeLangCalls = [];
  const registerBodies = [];
  const hMa = await bootSpaHarness({
    url: '/account',
    userAgent: 'Mozilla/5.0 FK115Android/1',
    androidBridge: {
      getUiLang: () => 'en',
      setUiLang: (code) => nativeLangCalls.push(code),
    },
    onApi: createBaseApi({
      me: makeAccountMeFixture({ isAdmin: false }),
      custom: (req) => {
        if (req.pathname === '/admin/api/me/devices/register' && req.method === 'POST') {
          registerBodies.push(req.body);
          return { ok: true };
        }
        return undefined;
      },
    }),
  });
  t.after(() => hMa.dispose());

  assert.equal(hMa.document.documentElement.lang, 'en', 'boot must adopt MangaAlphaAndroid.getUiLang()');
  assert.ok(registerBodies.length >= 1, 'account page must register current device');
  assert.equal(registerBodies[0].label, 'MangaAlpha Android', 'MangaAlphaAndroid bridge must supply default device label');

  const langSel = hMa.assertNodePresent('#acc-ui-lang-select');
  assert.equal(langSel.value, 'en');
  await hMa.change(langSel, 'zh-CN');
  assert.deepEqual(nativeLangCalls, ['zh-CN'], 'switching UI language must notify MangaAlphaAndroid.setUiLang');
  assert.equal(hMa.document.documentElement.lang, 'zh-CN');

  // 2. FK115AndroidBridge fallback: language sync + system bar theme + Android SAF folder picker
  const fkLangCalls = [];
  const barThemeCalls = [];
  const hFk = await bootSpaHarness({
    url: '/account',
    userAgent: 'Mozilla/5.0 FK115Android/1',
    fk115AndroidBridge: {
      isLocalMode: () => true,
      getAppLanguage: () => 'en',
      setAppLanguage: (code) => fkLangCalls.push(code),
      setSystemBarTheme: (color, isLight) => barThemeCalls.push({ color, isLight }),
    },
    onApi: createBaseApi({ me: makeAccountMeFixture({ isAdmin: true }) }),
  });
  t.after(() => hFk.dispose());

  assert.equal(hFk.document.documentElement.lang, 'en');
  await hFk.change('#acc-ui-lang-select', 'zh-CN');
  assert.deepEqual(fkLangCalls, ['zh-CN'], 'fallback bridge must receive FK115AndroidBridge.setAppLanguage');

  // Theme toggle triggers setSystemBarTheme
  barThemeCalls.length = 0;
  await hFk.click('[data-theme-btn]');
  assert.ok(barThemeCalls.length >= 1, 'theme change must call FK115AndroidBridge.setSystemBarTheme');
  assert.match(barThemeCalls[barThemeCalls.length - 1].color, /^#(?:f4f6fa|0f1117)$/);
  assert.equal(typeof barThemeCalls[barThemeCalls.length - 1].isLight, 'boolean');

  // Android folder picker link + fk115-folder event in create-library modal
  await hFk.navigateTo('/admin?tab=libraries');
  await hFk.click('#lib-create-open-btn');
  await hFk.change('#nl-provider', 'local');
  const localPath = hFk.assertNodePresent('#nl-local-path');
  assert.equal(localPath.readOnly, true, 'Android create-library local path input must be readOnly');
  const pickLink = hFk.assertNodePresent('a[href="/__android/pick-folder"]');
  assert.equal(pickLink.textContent.trim(), '选择手机目录');

  let pathChangedCount = 0;
  const prevOnchange = localPath.onchange;
  localPath.onchange = (ev) => {
    pathChangedCount += 1;
    if (typeof prevOnchange === 'function') prevOnchange(ev);
  };
  hFk.window.dispatchEvent(new DomEvent('fk115-folder', { detail: 'content://tree/manga-shelf' }));
  await hFk.settle();
  assert.equal(localPath.value, 'content://tree/manga-shelf', 'fk115-folder event must populate #nl-local-path');
  assert.equal(pathChangedCount, 1);

  // Android admin settings routes diagnostics export to /__android/settings instead of direct download
  hFk.MA.core.closeModal();
  await hFk.navigateTo('/admin?tab=settings');
  const androidDiagExport = hFk.assertNodePresent('#admin-tab-body a[href="/__android/settings"]');
  assert.ok(androidDiagExport.textContent.includes('前往手机端设置导出 (.txt)'));
  hFk.assertNodeAbsent('a[href="/admin/api/diagnostics/export"]');
});

// ===========================================================================
// 2. Sitewide Runtime Button Audit, Client Lists & Bangumi Tracker
// ===========================================================================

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

// ===========================================================================
// 3. Create-Library Modal, Browse Filter Bar & Admin Bangumi / Jobs Tabs
// ===========================================================================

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

// ===========================================================================
// 4. Series Summary Fallback, One-Shot Cards & One-Shot Integrated Detail
// ===========================================================================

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

// ===========================================================================
// 5. Account Connections/Devices & Reading History Incremental Load
// ===========================================================================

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

// ===========================================================================
// 6. Reader-Return Silent Refresh, Optimistic Final Page, Stale Guards & Infinite Scroll
// ===========================================================================

test('reader-return retains final page as in-progress until completed on optimistic one-shot fallback', async (t) => {
  let transientFail = false;
  const h = await bootSpaHarness({
    url: '/series/s-os',
    onApi: createBaseApi({
      custom: (req) => {
        if (req.pathname === '/admin/api/series/s-os/detail') {
          if (transientFail) return mockResponse(503, { message: 'temporarily busy' });
          const fix = makeOneShotDetailFixture();
          fix.books[0].media.pagesCount = 40;
          fix.books[0].readProgress = { page: 1, completed: false };
          fix.oneShotBookDetail.book.media.pagesCount = 40;
          fix.oneShotBookDetail.book.readProgress = { page: 1, completed: false };
          return fix;
        }
        return undefined;
      },
    }),
  });
  t.after(() => h.dispose());

  // Make subsequent silent refresh fail transiently so optimistic one-shot fallback runs
  transientFail = true;
  const update = { bookId: 'b-os', page: 40, total: 40, completed: false };

  h.window.dispatchEvent(new DomEvent('mangaalpha:reader-return', {
    detail: { userId: 'u-admin', seriesId: 's-os', progress: [update] },
  }));
  await h.settle();

  const link = h.assertNodePresent('[data-oneshot-read-link]');
  const badge = h.assertNodePresent('[data-oneshot-read-badge]');
  assert.match(link.getAttribute('href'), /page=40$/, 'final page with completed=false must stay on page=40');
  assert.equal(badge.textContent, '阅读中 · 第 40 / 40 页');

  h.window.dispatchEvent(new DomEvent('mangaalpha:reader-return', {
    detail: { userId: 'u-admin', seriesId: 's-os', progress: [{ ...update, completed: true }] },
  }));
  await h.settle();

  assert.match(link.getAttribute('href'), /page=1$/, 'completed=true must reset read link to page=1');
  assert.equal(badge.textContent, '已读完');
});

test('mangaalpha:reader-return and __mangaalphaOnReaderReturn silently refresh home, series/oneshot, book, and libraries without resetting scroll', async (t) => {
  let homeContinuePage = 5;
  let seriesOneShotPage = 12;
  let bookDetailPage = 8;
  let updatedSeriesDTO = { id: 's1', booksCount: 2, booksReadCount: 2, booksUnreadCount: 0 };
  let librariesListRes = {
    content: [{ id: 's1', name: '测试作品', booksCount: 4, booksReadCount: 0, booksUnreadCount: 4, metadata: { title: '测试作品' } }],
    totalElements: 1,
    totalPages: 1,
  };

  const h = await bootSpaHarness({
    url: '/',
    auth: { userId: 'u1', username: 'reader', role: 'user', isAdmin: false, showNsfw: false },
    onApi: createBaseApi({
      libraries: [{ id: 'lib-1', name: '主库', providerType: 'local' }],
      custom: (req) => {
        if (req.pathname === '/admin/api/bookshelf/continue-reading') {
          return {
            content: [{
              primary: {
                id: 'b1',
                seriesId: 's1',
                seriesTitle: '测试作品',
                name: 'Vol 1.cbz',
                media: { pagesCount: 40 },
                readProgress: { page: homeContinuePage, completed: false },
              },
            }],
          };
        }
        if (req.pathname === '/admin/api/bookshelf/updated') {
          return {
            content: [{ id: 's1', name: '测试作品', booksCount: 2, booksReadCount: 0, booksUnreadCount: 2, metadata: { title: '测试作品' } }],
          };
        }
        if (req.pathname === '/admin/api/bookshelf/added') return { content: [] };
        if (req.pathname === '/api/v1/series/s1') return updatedSeriesDTO;
        if (req.pathname === '/api/v1/series') return librariesListRes;
        if (req.pathname === '/admin/api/series/s-os/detail') {
          const fix = makeOneShotDetailFixture();
          fix.books[0].media.pagesCount = 40;
          fix.books[0].readProgress = { page: seriesOneShotPage, completed: false };
          fix.oneShotBookDetail.book.media.pagesCount = 40;
          fix.oneShotBookDetail.book.readProgress = { page: seriesOneShotPage, completed: false };
          return fix;
        }
        if (req.pathname === '/admin/api/books/b1/detail') {
          const fix = makeBookDetailFixture();
          fix.book.readProgress = { page: bookDetailPage, completed: false };
          return fix;
        }
        return undefined;
      },
    }),
  });
  t.after(() => h.dispose());

  assert.equal(typeof h.window.__mangaalphaOnReaderReturn, 'function', 'must expose window.__mangaalphaOnReaderReturn');

  // 0. User mismatch is strictly ignored (zero API calls)
  h.clearLogs();
  await h.window.__mangaalphaOnReaderReturn({ userId: 'other-user', seriesId: 's1', progress: [{ bookId: 'b1', page: 9, total: 40 }] });
  await h.settle();
  assert.equal(h.requests.length, 0, 'mismatched userId reader-return must issue zero API requests');

  // 1. Home (/): silently updates #home-continue + poster card, keeps .topbar node & scrollY=420
  const homeTopbar = h.assertNodePresent('.topbar');
  h.window.scrollY = 420;
  homeContinuePage = 12;
  h.clearLogs();
  h.window.dispatchEvent(new DomEvent('mangaalpha:reader-return', {
    detail: { userId: 'u1', seriesId: 's1', bookId: 'b1', page: 12, progress: [{ bookId: 'b1', page: 12, total: 40 }] },
  }));
  await h.settle();
  assert.strictEqual(h.assertNodePresent('.topbar'), homeTopbar, 'home silent refresh must not re-render shell');
  assert.ok(h.assertNodePresent('#home-continue').textContent.includes('第 12 / 40 页'));
  const homeCard = h.assertNodePresent('[data-series-id="s1"]');
  assert.equal(Boolean(homeCard.querySelector('.poster-badge-top-right')), false, 'unread badge removed when booksUnreadCount=0');
  assert.equal(homeCard.querySelector('.poster-progress-bar span').style.width, '100%');
  assert.equal(h.window.scrollY, 420);

  // 2. Series / One-shot detail (/series/s-os): silently refreshes CTA & badge via __mangaalphaOnReaderReturn
  await h.navigateTo('/series/s-os');
  const seriesTopbar = h.assertNodePresent('.topbar');
  h.window.scrollY = 310;
  seriesOneShotPage = 18;
  h.clearLogs();
  await h.window.__mangaalphaOnReaderReturn({ userId: 'u1', seriesId: 's-os', bookId: 'b-os', page: 18, progress: [{ bookId: 'b-os', page: 18, total: 40 }] });
  await h.settle();
  assert.strictEqual(h.assertNodePresent('.topbar'), seriesTopbar, 'series silent refresh must not re-render shell');
  assert.ok(h.assertNodePresent('[data-oneshot-read-link]').textContent.includes('继续阅读（第 18 页）'));
  assert.ok(h.assertNodePresent('[data-oneshot-read-badge]').textContent.includes('第 18 / 40 页'));
  assert.equal(h.window.scrollY, 310);

  // 3. Book detail (/book/b1): silently refreshes page & badge keeping scrollY=195
  await h.navigateTo('/book/b1');
  const bookTopbar = h.assertNodePresent('.topbar');
  h.window.scrollY = 195;
  bookDetailPage = 24;
  h.clearLogs();
  h.window.dispatchEvent(new DomEvent('mangaalpha:reader-return', {
    detail: { userId: 'u1', seriesId: 's1', bookId: 'b1', page: 24, progress: [{ bookId: 'b1', page: 24, total: 40 }] },
  }));
  await h.settle();
  assert.strictEqual(h.assertNodePresent('.topbar'), bookTopbar, 'book silent refresh must not re-render shell');
  const bookContent = h.assertNodePresent('#page-content').textContent;
  assert.ok(bookContent.includes('继续阅读（第 24 页）'));
  assert.ok(bookContent.includes('阅读中 · 第 24 / 40 页'));
  assert.equal(h.window.scrollY, 195);

  // 4. Libraries (/libraries): patches card in-place without read_status filter
  await h.navigateTo('/libraries');
  const libTopbar = h.assertNodePresent('.topbar');
  h.window.scrollY = 640;
  updatedSeriesDTO = { id: 's1', booksCount: 4, booksReadCount: 2, booksUnreadCount: 2 };
  h.clearLogs();
  await h.window.__mangaalphaOnReaderReturn({ userId: 'u1', seriesId: 's1', progress: [{ bookId: 'b1', page: 40, total: 40 }] });
  await h.settle();
  assert.strictEqual(h.assertNodePresent('.topbar'), libTopbar, 'libraries in-place patch must not re-render shell');
  const libCard = h.assertNodePresent('#library-cards [data-series-id="s1"]');
  assert.equal(libCard.querySelector('.poster-badge-top-right').textContent, '2');
  assert.equal(libCard.querySelector('.poster-progress-bar span').style.width, '50%');
  assert.equal(h.window.scrollY, 640);

  // 5. Libraries with ?read_status=UNREAD: silently re-fetches filtered list & updates #shelf-count
  await h.navigateTo('/libraries?read_status=UNREAD');
  const unreadTopbar = h.assertNodePresent('.topbar');
  h.window.scrollY = 200;
  librariesListRes = { content: [], totalElements: 0, totalPages: 0 };
  h.clearLogs();
  await h.window.__mangaalphaOnReaderReturn({ userId: 'u1', seriesId: 's1', progress: [{ bookId: 'b1', page: 40, total: 40 }] });
  await h.settle();
  assert.strictEqual(h.assertNodePresent('.topbar'), unreadTopbar, 'filtered libraries silent refresh must not re-render shell');
  h.assertNodeAbsent('#library-cards', 'empty filtered result replaces poster grid with empty box');
  h.assertNodePresent('.shelf-empty-box');
  assert.ok(h.assertNodePresent('#shelf-count').innerHTML.includes('共 <strong>0</strong> 部作品'));
  assert.equal(h.window.scrollY, 200);
});

test('detail silent refresh rejects out-of-order stale responses, libraries infinite scroll refreshes loaded pages & empty state, and 403/404 fails closed', async (t) => {
  const seriesDetailDefs = [];
  const bookDetailDefs = [];
  let deferSeriesDetail = false;
  let deferBookDetail = false;
  let revokeSeriesAccess = false;
  let shelfPhase = 'initial';

  const makeOneShotResp = (page) => {
    const fix = makeOneShotDetailFixture();
    fix.books[0].media.pagesCount = 40;
    fix.books[0].readProgress = { page, completed: false };
    fix.oneShotBookDetail.book.media.pagesCount = 40;
    fix.oneShotBookDetail.book.readProgress = { page, completed: false };
    return fix;
  };
  const makeBookResp = (page) => {
    const fix = makeBookDetailFixture();
    fix.book.readProgress = { page, completed: false };
    return fix;
  };

  const h = await bootSpaHarness({
    url: '/series/s-os',
    auth: { userId: 'u1', username: 'reader', role: 'user', isAdmin: false, showNsfw: false },
    onApi: createBaseApi({
      libraries: [{ id: 'lib-1', name: '主库', providerType: 'local' }],
      clientSettings: {
        'webui.shelf.infiniteScroll': { value: '1' },
        'webui.shelf.pageSize': { value: '12' },
      },
      custom: (req) => {
        if (req.pathname === '/admin/api/series/s-os/detail') {
          if (revokeSeriesAccess) return mockResponse(404, { code: 'NOT_FOUND', message: 'access revoked' });
          if (deferSeriesDetail) {
            const d = createDeferred();
            seriesDetailDefs.push(d);
            return d.promise;
          }
          return makeOneShotResp(5);
        }
        if (req.pathname === '/admin/api/books/b1/detail') {
          if (deferBookDetail) {
            const d = createDeferred();
            bookDetailDefs.push(d);
            return d.promise;
          }
          return makeBookResp(4);
        }
        if (req.pathname === '/api/v1/series') {
          const p = req.searchParams.get('page');
          if (shelfPhase === 'initial') {
            if (p === '0') return { content: [{ id: 's1', name: 'One' }, { id: 's2', name: 'Two' }], totalElements: 4, totalPages: 2 };
            if (p === '1') return { content: [{ id: 's3', name: 'Three' }, { id: 's4', name: 'Four' }], totalElements: 4, totalPages: 2 };
          }
          if (shelfPhase === 'after-read') {
            if (p === '0') return { content: [{ id: 's2', name: 'Two' }, { id: 's3', name: 'Three' }], totalElements: 3, totalPages: 2 };
            if (p === '1') return { content: [{ id: 's4', name: 'Four' }], totalElements: 3, totalPages: 2 };
          }
          return { content: [], totalElements: 0, totalPages: 0 };
        }
        return undefined;
      },
    }),
  });
  t.after(() => h.dispose());

  // 1. Out-of-order concurrent silent refreshes on /series/s-os: newer (28) wins over slower older (10)
  deferSeriesDetail = true;
  const s1 = h.window.__mangaalphaOnReaderReturn({ userId: 'u1', seriesId: 's-os', bookId: 'b-os', page: 10, progress: [{ bookId: 'b-os', page: 10, total: 40 }] });
  const s2 = h.window.__mangaalphaOnReaderReturn({ userId: 'u1', seriesId: 's-os', bookId: 'b-os', page: 28, progress: [{ bookId: 'b-os', page: 28, total: 40 }] });
  await h.flushMicrotasks();
  assert.equal(seriesDetailDefs.length, 2);
  seriesDetailDefs[1].resolve(makeOneShotResp(28));
  await s2;
  await h.settle();
  assert.ok(h.assertNodePresent('[data-oneshot-read-link]').textContent.includes('继续阅读（第 28 页）'));
  seriesDetailDefs[0].resolve(makeOneShotResp(10));
  await s1;
  await h.settle();
  assert.ok(h.assertNodePresent('[data-oneshot-read-link]').textContent.includes('继续阅读（第 28 页）'));
  assert.ok(h.assertNodePresent('[data-oneshot-read-badge]').textContent.includes('第 28 / 40 页'));
  deferSeriesDetail = false;

  // 2. Same out-of-order protection on /book/b1
  await h.navigateTo('/book/b1');
  deferBookDetail = true;
  const b1 = h.window.__mangaalphaOnReaderReturn({ userId: 'u1', seriesId: 's1', bookId: 'b1', page: 6 });
  const b2 = h.window.__mangaalphaOnReaderReturn({ userId: 'u1', seriesId: 's1', bookId: 'b1', page: 33 });
  await h.flushMicrotasks();
  assert.equal(bookDetailDefs.length, 2);
  bookDetailDefs[1].resolve(makeBookResp(33));
  await b2;
  await h.settle();
  assert.ok(h.assertNodePresent('#page-content').textContent.includes('继续阅读（第 33 页）'));
  bookDetailDefs[0].resolve(makeBookResp(6));
  await b1;
  await h.settle();
  assert.ok(h.assertNodePresent('#page-content').textContent.includes('继续阅读（第 33 页）'));
  deferBookDetail = false;

  // 3. Infinite scroll with ?read_status=UNREAD after loading multiple pages: silent refresh redraws loaded range & keeps scroll
  await h.navigateTo('/libraries?read_status=UNREAD');
  const activeObserversBefore = h.intersectionObservers.filter((io) => !io.disconnected);
  assert.equal(activeObserversBefore.length, 1, 'infinite scroll must create 1 active IntersectionObserver');
  const firstObserver = activeObserversBefore[0];
  firstObserver.trigger(true);
  await h.settle();
  assert.equal(h.document.querySelectorAll('#library-cards [data-series-id]').length, 4);

  const shelfTopbar = h.assertNodePresent('.topbar');
  h.window.scrollY = 360;
  shelfPhase = 'after-read';
  h.clearLogs();
  await h.window.__mangaalphaOnReaderReturn({ userId: 'u1', seriesId: 's1', progress: [{ bookId: 'b1', page: 40, total: 40 }] });
  await h.settle();
  assert.strictEqual(h.assertNodePresent('.topbar'), shelfTopbar, 'silent infinite scroll refresh must not re-render shell');
  assert.equal(firstObserver.disconnected, true, 'previous infinite scroll observer must be disconnected');
  assert.equal(h.intersectionObservers.filter((io) => !io.disconnected).length, 0, 'all remaining pages already loaded');
  assert.ok(h.assertNodePresent('#shelf-count').innerHTML.includes('共 <strong>3</strong> 部作品'));
  assert.deepEqual(
    h.requests.filter((r) => r.pathname === '/api/v1/series').map((r) => r.searchParams.get('page')),
    ['0', '1'],
    'must refresh both previously loaded pages',
  );
  assert.equal(h.document.querySelectorAll('#library-cards [data-series-id]').length, 3);
  h.assertNodeAbsent('#library-cards [data-series-id="s1"]');
  assert.equal(h.window.scrollY, 360, 'infinite scroll silent refresh must not reset scrollY');

  // 4. Empty result after reader-return replaces grid with proper empty-state box
  shelfPhase = 'empty';
  await h.window.__mangaalphaOnReaderReturn({ userId: 'u1', seriesId: 's2', progress: [{ bookId: 'b2', page: 40, total: 40 }] });
  await h.settle();
  assert.strictEqual(h.assertNodePresent('.topbar'), shelfTopbar);
  h.assertNodeAbsent('#library-cards', 'empty result must replace poster grid');
  h.assertNodePresent('.shelf-empty-box');
  h.assertNodePresent('#empty-reset');
  assert.ok(h.assertNodePresent('#shelf-count').innerHTML.includes('共 <strong>0</strong> 部作品'));

  // 5. Access revoked (404/403) during reader-return clears protected DOM and falls back safely
  await h.navigateTo('/series/s-os');
  h.assertNodePresent('[data-oneshot-read-link]');
  h.MA.core.openModal({ title: '测试弹窗', bodyHTML: '<p id="sensitive-modal-text">secret</p>' });
  h.assertNodePresent('#sensitive-modal-text');
  revokeSeriesAccess = true;
  await h.window.__mangaalphaOnReaderReturn({ userId: 'u1', seriesId: 's-os', bookId: 'b-os', page: 20 });
  await h.settle();
  h.assertNodeAbsent('#sensitive-modal-text', '404 access revocation must clear protected modal DOM');
  h.assertNodeAbsent('[data-oneshot-read-link]', 'stale series detail must be wiped on 404 revocation');
  assert.ok(h.assertNodePresent('#page-content').textContent.includes('无法加载该作品'));
});

// ===========================================================================
// 7. Pending Progress Queue, SessionStorage Migration, NAS Clock Skew & TSID Flush
// ===========================================================================

test('pending progress 3-state reconciliation, beacon grace suppression, sessionStorage migration, and calibrated replay headers', async (t) => {
  const storageKey = 'fk115_reader_pending_progress_v1:u1';
  const writerId = 'a'.repeat(32);

  const h = await bootSpaHarness({
    url: '/',
    auth: { userId: 'u1', username: 'reader', role: 'user', isAdmin: false },
    clearBootLogs: true,
    onApi: createBaseApi({
      custom: (req) => {
        if (/^\/api\/v1\/books\/[^/]+\/read-progress$/.test(req.pathname) && req.method === 'PATCH') {
          return mockResponse(204, null);
        }
        return undefined;
      },
    }),
  });
  t.after(() => h.dispose());

  const { mergePendingBookProgress, pendingSeriesCardOverlay, replayPendingProgressQueue } = h.MA.shelf;
  const now = h.nowMs;

  // State 1: server already matches pending (beacon succeeded) -> silently clears localStorage
  h.localStorage.setItem(storageKey, JSON.stringify({
    b_match: {
      bookId: 'b_match', seriesId: 's1', page: 12, totalPages: 30, completed: false,
      writerId, sequence: 3, updatedAt: now - 500, beaconQueuedAt: now - 400,
    },
  }));
  const matchedBook = mergePendingBookProgress({
    id: 'b_match',
    seriesId: 's1',
    readProgress: { page: 12, completed: false, lastModified: new Date(now - 300).toISOString() },
  });
  assert.equal(matchedBook.readProgress.page, 12);
  assert.equal(Boolean(matchedBook._pendingSync), false);
  assert.equal(h.localStorage.getItem(storageKey), null, 'matching server progress must silently remove localStorage draft');

  // State 2: cross-device progress newer (> pending.updatedAt + 2000ms) -> yields & discards stale draft
  h.localStorage.setItem(storageKey, JSON.stringify({
    b_newer: {
      bookId: 'b_newer', seriesId: 's2', page: 8, totalPages: 40, completed: false,
      writerId, sequence: 4, updatedAt: now - 10_000, beaconQueuedAt: now - 10_000,
    },
  }));
  const newerServerBook = mergePendingBookProgress({
    id: 'b_newer',
    seriesId: 's2',
    readProgress: { page: 25, completed: false, lastModified: new Date(now - 2_000).toISOString() },
  });
  assert.equal(newerServerBook.readProgress.page, 25, 'stale local draft must never overwrite newer cross-device page');
  assert.equal(Boolean(newerServerBook._pendingSync), false);
  assert.equal(h.localStorage.getItem(storageKey), null);

  h.clearLogs();
  await replayPendingProgressQueue({ immediate: true, skipReturnRefresh: true });
  assert.equal(h.requests.length, 0, 'discarded stale draft must not replay PATCH');

  // State 3a: fresh beaconQueuedAt (< 1500ms) shows latest page while suppressing _pendingSync badge
  h.localStorage.setItem(storageKey, JSON.stringify({
    b_grace: {
      bookId: 'b_grace', seriesId: 's3', page: 15, totalPages: 30, completed: false,
      writerId, sequence: 5, updatedAt: now - 200, beaconQueuedAt: now - 200,
    },
  }));
  const graceBook = mergePendingBookProgress({
    id: 'b_grace',
    seriesId: 's3',
    readProgress: { page: 4, completed: false, lastModified: new Date(now - 5000).toISOString() },
  });
  assert.equal(graceBook.readProgress.page, 15);
  assert.equal(Boolean(graceBook._pendingSync), false, 'fresh beaconQueuedAt (<1500ms) must suppress _pendingSync badge');
  const graceOverlay = pendingSeriesCardOverlay({ id: 's3', booksCount: 1, booksReadCount: 0, booksUnreadCount: 1 });
  assert.equal(graceOverlay.hasPending, false, 'series card overlay must suppress 待同步 badge during beacon grace window');

  // State 3b: after beacon grace expires (advanceTime), _pendingSync appears & replay sends calibrated header
  await h.advanceTime(1500);
  const expiredBook = mergePendingBookProgress({
    id: 'b_grace',
    seriesId: 's3',
    readProgress: { page: 4, completed: false, lastModified: new Date(now - 5000).toISOString() },
  });
  assert.equal(expiredBook.readProgress.page, 15);
  assert.equal(expiredBook._pendingSync, true, 'after 1500ms beacon grace expires, _pendingSync badge must appear');

  h.clearLogs();
  await replayPendingProgressQueue({ immediate: true, skipReturnRefresh: true });
  const patchReq = h.requests.find((r) => r.pathname === '/api/v1/books/b_grace/read-progress' && r.method === 'PATCH');
  assert.ok(patchReq, 'expired pending progress must replay PATCH');
  assert.equal(patchReq.getHeader('X-FK115-User-Id'), 'u1');
  assert.equal(patchReq.getHeader('X-FK115-Progress-Order'), `${writerId}:5`);
  assert.equal(patchReq.getHeader('X-FK115-Progress-Client-Updated-At'), new Date(now - 200).toISOString());
  assert.equal(h.localStorage.getItem(storageKey), null, 'successful replay clears localStorage');

  // State 4: legacy sessionStorage key migration into localStorage + replay
  const legacyWriter = 'b'.repeat(32);
  h.sessionStorage.setItem('fk115_reader_progress_writer_v1:u1', JSON.stringify({ id: legacyWriter }));
  h.sessionStorage.setItem(
    `${storageKey}:b_legacy_ss`,
    JSON.stringify({ sequence: 9, updatedAt: h.nowMs - 4000, payload: { page: 19, completed: false } }),
  );
  const migratedBook = mergePendingBookProgress({ id: 'b_legacy_ss', seriesId: 's9', readProgress: null });
  assert.equal(migratedBook.readProgress.page, 19);
  assert.equal(migratedBook._pendingSync, true);
  assert.equal(h.sessionStorage.getItem(`${storageKey}:b_legacy_ss`), null, 'migrated sessionStorage key must be removed');
  assert.ok(h.localStorage.getItem(storageKey), 'migrated draft must be persisted in localStorage');

  h.clearLogs();
  await replayPendingProgressQueue({ immediate: true, skipReturnRefresh: true });
  const ssReplay = h.requests.find((r) => r.pathname === '/api/v1/books/b_legacy_ss/read-progress' && r.method === 'PATCH');
  assert.ok(ssReplay, 'migrated sessionStorage draft must replay cleanly');
  assert.equal(ssReplay.getHeader('X-FK115-Progress-Order'), `${legacyWriter}:9`);
  assert.equal(h.localStorage.getItem(storageKey), null);
});

test('+60s NAS clock skew preserves baseline/offset drafts, survives dirty timestamps, and flushes legacy non-TSID keys on boot/pageshow', async (t) => {
  const storageKey = 'fk115_reader_pending_progress_v1:u1';
  const writerId = 'a'.repeat(32);
  const bootNow = Date.parse('2026-12-27T04:00:00.000Z');

  // Boot with a legacy non-13-char TSID key in localStorage -> route() must flush it BEFORE first shelf render!
  const requestOrder = [];
  const h = await bootSpaHarness({
    url: '/',
    nowMs: bootNow,
    auth: { userId: 'u1', username: 'reader', role: 'user', isAdmin: false },
    localStorage: {
      [storageKey]: JSON.stringify({
        legacy_non_tsid_book: {
          bookId: 'legacy_non_tsid_book',
          seriesId: 'legacy_series',
          page: 7,
          totalPages: 20,
          completed: false,
          writerId,
          sequence: 1,
          updatedAt: bootNow - 200,
        },
      }),
    },
    onApi: createBaseApi({
      custom: (req) => {
        requestOrder.push(`${req.method} ${req.pathname}`);
        if (/^\/api\/v1\/books\/[^/]+\/read-progress$/.test(req.pathname) && req.method === 'PATCH') {
          return mockResponse(204, null);
        }
        return undefined;
      },
    }),
  });
  t.after(() => h.dispose());

  // Legacy non-TSID key was flushed immediately on boot before home shelf requests
  const flushIdx = requestOrder.indexOf('PATCH /api/v1/books/legacy_non_tsid_book/read-progress');
  const shelfIdx = requestOrder.findIndex((entry) => entry.startsWith('GET /admin/api/bookshelf/'));
  assert.ok(flushIdx >= 0, 'boot route() must flush legacy non-TSID pending progress key');
  assert.ok(shelfIdx < 0 || flushIdx < shelfIdx, 'legacy non-TSID flush must complete before initial shelf fetch');
  assert.equal(h.localStorage.getItem(storageKey), null, 'flushed legacy key must be cleared');

  // Non-persisted pageshow also immediately flushes legacy non-TSID keys
  h.localStorage.setItem(storageKey, JSON.stringify({
    legacy_pageshow_book: {
      bookId: 'legacy_pageshow_book', seriesId: '0A1B2C3D4E5F6', page: 5, totalPages: 20, completed: false,
      writerId, sequence: 2, updatedAt: h.nowMs - 100,
    },
  }));
  h.clearLogs();
  h.window.dispatchEvent(new DomEvent('pageshow', { persisted: false }));
  await h.settle();
  assert.ok(
    h.requests.some((r) => r.pathname === '/api/v1/books/legacy_pageshow_book/read-progress' && r.method === 'PATCH'),
    'pageshow (persisted=false) must immediately flush legacy non-TSID keys',
  );
  assert.equal(h.localStorage.getItem(storageKey), null);

  // Now verify +60s NAS clock skew cases
  const { mergePendingBookProgress, replayPendingProgressQueue } = h.MA.shelf;
  const browserNow = h.nowMs;
  const nasNow = browserNow + 60_000;
  const baselineIso = new Date(nasNow - 1_000).toISOString();

  // Case 1: With serverBaselineUpdatedAt matching server lastModified under +60s NAS skew -> keep draft & send calibrated headers
  h.localStorage.setItem(storageKey, JSON.stringify({
    b_skew_base: {
      bookId: 'b_skew_base', seriesId: '0A1B2C3D4E5F6', page: 11, totalPages: 30, completed: false,
      writerId, sequence: 11, updatedAt: browserNow - 3_000,
      serverBaselineUpdatedAt: baselineIso,
      serverClockOffsetMs: 60_000,
    },
  }));
  const mergedBase = mergePendingBookProgress({
    id: 'b_skew_base', seriesId: '0A1B2C3D4E5F6',
    readProgress: { page: 10, completed: false, lastModified: baselineIso },
  });
  assert.equal(mergedBase.readProgress.page, 11, '+60s NAS skew must not drop local draft when server == baseline');
  assert.equal(mergedBase._pendingSync, true);
  assert.ok(h.localStorage.getItem(storageKey));

  h.clearLogs();
  await replayPendingProgressQueue({ immediate: true, skipReturnRefresh: true });
  const skewCall = h.requests.find((r) => r.pathname === '/api/v1/books/b_skew_base/read-progress' && r.method === 'PATCH');
  assert.ok(skewCall);
  assert.equal(skewCall.getHeader('X-FK115-Progress-Baseline-Updated-At'), baselineIso);
  assert.equal(
    skewCall.getHeader('X-FK115-Progress-Client-Updated-At'),
    new Date(browserNow - 3_000 + 60_000).toISOString(),
  );

  // Case 1b: Missing serverClockOffsetMs falls back cleanly to 0 offset
  h.localStorage.setItem(storageKey, JSON.stringify({
    b_skew_no_offset: {
      bookId: 'b_skew_no_offset', seriesId: '0A1B2C3D4E5F6', page: 12, totalPages: 30, completed: false,
      writerId, sequence: 11, updatedAt: browserNow - 3_000,
    },
  }));
  h.clearLogs();
  await replayPendingProgressQueue({ immediate: true, skipReturnRefresh: true });
  const noOffsetCall = h.requests.find((r) => r.pathname === '/api/v1/books/b_skew_no_offset/read-progress' && r.method === 'PATCH');
  assert.ok(noOffsetCall);
  assert.equal(noOffsetCall.getHeader('X-FK115-Progress-Client-Updated-At'), new Date(browserNow - 3_000).toISOString());

  // Case 2: Another device advances server beyond baseline + 1s -> yields & discards stale draft
  h.localStorage.setItem(storageKey, JSON.stringify({
    b_skew_yield: {
      bookId: 'b_skew_yield', seriesId: '0A1B2C3D4E5F6', page: 11, totalPages: 30, completed: false,
      writerId, sequence: 12, updatedAt: browserNow - 3_000,
      serverBaselineUpdatedAt: baselineIso,
      serverClockOffsetMs: 60_000,
    },
  }));
  const yieldedBook = mergePendingBookProgress({
    id: 'b_skew_yield', seriesId: '0A1B2C3D4E5F6',
    readProgress: { page: 22, completed: false, lastModified: new Date(nasNow + 4_000).toISOString() },
  });
  assert.equal(yieldedBook.readProgress.page, 22);
  assert.equal(Boolean(yieldedBook._pendingSync), false);
  assert.equal(h.localStorage.getItem(storageKey), null);

  // Case 3 & 4: Offset-only draft (no baseline) protected under +60s skew, yields on newer cross-device advance
  h.localStorage.setItem(storageKey, JSON.stringify({
    b_skew_offset: {
      bookId: 'b_skew_offset', seriesId: '0A1B2C3D4E5F7', page: 11, totalPages: 30, completed: false,
      writerId, sequence: 13, updatedAt: browserNow - 2_000,
      serverClockOffsetMs: 60_000,
    },
  }));
  const keptByOffset = mergePendingBookProgress({
    id: 'b_skew_offset', seriesId: '0A1B2C3D4E5F7',
    readProgress: { page: 10, completed: false, lastModified: new Date(nasNow - 3_000).toISOString() },
  });
  assert.equal(keptByOffset.readProgress.page, 11);
  assert.ok(h.localStorage.getItem(storageKey));

  const yieldedByOffset = mergePendingBookProgress({
    id: 'b_skew_offset', seriesId: '0A1B2C3D4E5F7',
    readProgress: { page: 25, completed: false, lastModified: new Date(nasNow + 5_000).toISOString() },
  });
  assert.equal(yieldedByOffset.readProgress.page, 25);
  assert.equal(h.localStorage.getItem(storageKey), null);

  // Case 5: Dirty out-of-range timestamps do not throw RangeError and do not abort subsequent queue replay
  const validDraftTs = browserNow - 5_000;
  h.localStorage.setItem(storageKey, JSON.stringify({
    b_dirty_overflow: {
      bookId: 'b_dirty_overflow', seriesId: '0A1B2C3D4E5F8', page: 3, totalPages: 30, completed: false,
      writerId, sequence: 20, updatedAt: 9e15, serverClockOffsetMs: 0,
    },
    b_dirty_underflow: {
      bookId: 'b_dirty_underflow', seriesId: '0A1B2C3D4E5F8', page: 4, totalPages: 30, completed: false,
      writerId, sequence: 21, updatedAt: 1_000, serverClockOffsetMs: -5_000,
    },
    b_clean_after_dirty: {
      bookId: 'b_clean_after_dirty', seriesId: '0A1B2C3D4E5F8', page: 14, totalPages: 30, completed: false,
      writerId, sequence: 22, updatedAt: validDraftTs, serverClockOffsetMs: 5_000,
    },
  }));
  const mergedDirty = mergePendingBookProgress({ id: 'b_dirty_overflow', seriesId: '0A1B2C3D4E5F8', readProgress: null });
  assert.equal(mergedDirty.readProgress.page, 3);
  assert.ok(Number.isFinite(Date.parse(mergedDirty.readProgress.readDate)));

  h.clearLogs();
  await replayPendingProgressQueue({ immediate: true, skipReturnRefresh: true });
  const replayCalls = h.requests.filter((r) => r.method === 'PATCH' && r.pathname.endsWith('/read-progress'));
  assert.equal(replayCalls.length, 3, 'dirty timestamps must not abort replayPendingProgressQueue');
  const overflowCall = replayCalls.find((r) => r.pathname === '/api/v1/books/b_dirty_overflow/read-progress');
  const underflowCall = replayCalls.find((r) => r.pathname === '/api/v1/books/b_dirty_underflow/read-progress');
  const cleanCall = replayCalls.find((r) => r.pathname === '/api/v1/books/b_clean_after_dirty/read-progress');
  assert.ok(overflowCall && overflowCall.getHeader('X-FK115-Progress-Client-Updated-At') === null);
  assert.ok(underflowCall && underflowCall.getHeader('X-FK115-Progress-Client-Updated-At') === null);
  assert.ok(cleanCall);
  assert.equal(
    cleanCall.getHeader('X-FK115-Progress-Client-Updated-At'),
    new Date(validDraftTs + 5_000).toISOString(),
  );
  assert.equal(h.localStorage.getItem(storageKey), null);
});

// ===========================================================================
// 8. bfcache pageshow 8000ms Timeout, Protected DOM Masking & Visibility Auth Guard
// ===========================================================================

test('bfcache pageshow masks protected DOM, enforces 8000ms timeout with #btn-bfcache-retry recovery, and visibilitychange fails closed on downgrade/401', async (t) => {
  let authBehavior = 'ok';
  let detailHang = false;
  let authPayload = {
    claimed: true,
    authenticated: true,
    userId: 'u-admin',
    username: 'admin',
    role: 'admin',
    isAdmin: true,
    allowNsfw: true,
    showNsfw: true,
    version: 'v4.0.0',
  };

  const h = await bootSpaHarness({
    url: '/series/s-os',
    auth: authPayload,
    onApi: createBaseApi({
      custom: (req) => {
        if (req.pathname === '/admin/api/auth/status') {
          if (authBehavior === 'hang') return createDeferred().promise;
          if (authBehavior === '401') return mockResponse(401, { code: 'UNAUTHORIZED', message: 'session expired' });
          return { ...authPayload };
        }
        if (req.pathname === '/admin/api/series/s-os/detail') {
          if (detailHang) return createDeferred().promise;
          return makeOneShotDetailFixture();
        }
        return undefined;
      },
    }),
  });
  t.after(() => h.dispose());

  // 1. bfcache pageshow (persisted: true) synchronously masks #app (`visibility: hidden` + `inert`)
  h.MA.core.openModal({ title: '敏感弹窗', bodyHTML: '<div id="bfcache-secret-modal">private</div>' });
  h.assertNodePresent('#bfcache-secret-modal');
  authBehavior = 'hang';

  h.window.dispatchEvent(new DomEvent('pageshow', { persisted: true }));
  const appEl = h.assertNodePresent('#app');
  assert.equal(appEl.style.visibility, 'hidden', 'bfcache return must synchronously hide #app');
  assert.equal(appEl.hasAttribute('inert'), true, 'bfcache return must synchronously set inert on #app');

  // At 7999ms timeout has NOT fired yet; at 8000ms AUTH_STATUS_TIMEOUT clears protected DOM and shows #btn-bfcache-retry
  await h.advanceTime(7999);
  h.assertNodeAbsent('#btn-bfcache-retry');
  await h.advanceTime(1);

  h.assertNodeAbsent('#bfcache-secret-modal', 'timeout must invoke clearProtectedDom and close open modals');
  assert.equal(appEl.style.visibility, '', 'retry screen must unmask #app visibility');
  assert.equal(appEl.hasAttribute('inert'), false, 'retry screen must clear inert attribute');
  const retryBtn = h.assertNodePresent('#btn-bfcache-retry');
  assert.ok(appEl.textContent.includes('登录状态复核超时'), 'must explain auth status timeout');

  // Clicking #btn-bfcache-retry once auth recovers restores /series/s-os
  authBehavior = 'ok';
  await h.click(retryBtn);
  h.assertNodeAbsent('#btn-bfcache-retry');
  h.assertNodePresent('[data-oneshot-read-link]', 'clicking #btn-bfcache-retry must recover and re-render target view');

  // 2. bfcache pageshow consumes valid sessionStorage reader-return hint and refreshes, and handles 8000ms refresh timeout
  h.sessionStorage.setItem('fk115_web_reader_return_v1', JSON.stringify({
    userId: 'u-admin',
    seriesId: 's-os',
    bookId: 'b-os',
    ts: h.nowMs,
  }));
  detailHang = true;
  h.window.dispatchEvent(new DomEvent('pageshow', { persisted: true }));
  await h.flushMicrotasks();
  assert.equal(h.sessionStorage.getItem('fk115_web_reader_return_v1'), null, 'bfcache return must consume sessionStorage hint');
  await h.advanceTime(8000);
  const visRetryBtn = h.assertNodePresent('#btn-bfcache-retry');
  assert.ok(appEl.textContent.includes('暂时无法验证当前页面的最新内容与访问权限'));

  detailHang = false;
  await h.click(visRetryBtn);
  h.assertNodePresent('[data-oneshot-read-link]');

  // 3. visibilitychange privilege downgrade clears protected DOM, bumps cover version, and re-routes
  const verBefore = h.MA.state.coverVer;
  h.MA.core.openModal({ title: 'NSFW 弹窗', bodyHTML: '<div id="vis-downgrade-modal">nsfw</div>' });
  h.assertNodePresent('#vis-downgrade-modal');
  authPayload = { ...authPayload, showNsfw: false };
  h.document.visibilityState = 'visible';
  h.document.hidden = false;
  h.document.dispatchEvent(new DomEvent('visibilitychange', { bubbles: false }));
  await h.settle();

  h.assertNodeAbsent('#vis-downgrade-modal', 'visibilitychange privilege downgrade must call clearProtectedDom');
  assert.equal(h.MA.state.auth.showNsfw, false);
  assert.ok(h.MA.state.coverVer > verBefore, 'privilege downgrade must bump coverVer');

  // 4. After 5000ms min-interval, visibilitychange receiving 401 fails closed to /login and clears protected DOM
  await h.advanceTime(5500);
  h.MA.core.openModal({ title: '会话弹窗', bodyHTML: '<div id="vis-401-modal">session</div>' });
  h.assertNodePresent('#vis-401-modal');
  authBehavior = '401';
  h.document.dispatchEvent(new DomEvent('visibilitychange', { bubbles: false }));
  await h.settle();

  h.assertNodeAbsent('#vis-401-modal', 'visibilitychange 401 must clear protected modal DOM');
  h.assertNodeAbsent('[data-oneshot-read-link]', 'visibilitychange 401 must clear protected series DOM');
  assert.equal(h.window.location.pathname, '/login');
});
