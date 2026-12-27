'use strict';

const assert = require('node:assert/strict');
const { test } = require('node:test');
const {
  bootSpaHarness,
  createSpaHarness,
  mockResponse,
  createDeferred,
  DomEvent,
  makeAbortError,
  assertNodeAbsent,
} = require('./lib/spa-test-harness.cjs');

const BASE_OVERVIEW_STATUS = Object.freeze({
  libraries: 3,
  hiddenLibraries: 0,
  series: 240,
  books: 2400,
  comicBytes: 1048576,
  bgmMatched: 180,
  configured115: false,
  webdavAccounts: 1,
  version: 'v4.3.0',
  dataDir: '/data',
  performance: { indexCount: 120, downloadBytes: 4096, downloadSamples: 4 },
});

const BASE_CACHE_PAYLOAD = Object.freeze({
  entries: [],
  archiveIndexes: 0,
  seriesThumbnails: {},
  bangumiCovers: {},
});

const BASE_SETTINGS_PAYLOAD = Object.freeze({
  listenPort: '25600',
  portEditable: 'false',
  portManagedBy: 'docker',
  kobo_convert_qps: '1',
  kobo_cache_max_gib: '4',
  kobo_base_url: '',
  kobo_upload_max_book_mib: '200',
  kobo_upload_user_quota_gib: '2',
  kobo_compat_host: '',
  kobo_offline_compat_enabled: 'true',
});

const BASE_METADATA_OVERVIEW = Object.freeze({
  archive: { updating: false, ready: true },
  repos: [],
  sources: [],
  syncs: [],
  activeSyncs: [],
  libraryChains: {},
  onlineEnrich: { running: false },
});

function createAdminApiHandler(overrides = {}) {
  return (req) => {
    if (typeof overrides.custom === 'function') {
      const customRes = overrides.custom(req);
      if (customRes !== undefined) return customRes;
    }
    const { pathname, method } = req;
    if (pathname === '/admin/api/status' && method === 'GET') {
      return typeof overrides.status === 'function' ? overrides.status(req) : (overrides.status ?? BASE_OVERVIEW_STATUS);
    }
    if (pathname === '/admin/api/update/status' && method === 'GET') {
      return typeof overrides.updateStatus === 'function'
        ? overrides.updateStatus(req)
        : (overrides.updateStatus ?? { currentVersion: 'v4.3.0', hasUpdate: false });
    }
    if (pathname === '/admin/api/account' && method === 'GET') {
      return typeof overrides.account === 'function'
        ? overrides.account(req)
        : (overrides.account ?? { hasRefreshToken: false, hasAccessToken: false, updatedAt: '' });
    }
    if (pathname === '/admin/api/webdav-accounts' && method === 'GET') {
      return typeof overrides.webdavAccounts === 'function'
        ? overrides.webdavAccounts(req)
        : (overrides.webdavAccounts ?? []);
    }
    if (pathname === '/admin/api/gdrive-accounts' && method === 'GET') return [];
    if (pathname === '/admin/api/remote-accounts' && method === 'GET') return [];
    if (pathname === '/admin/api/cd2-watch' && method === 'GET') return null;
    if (pathname === '/admin/api/libraries' && method === 'GET') {
      return typeof overrides.libraries === 'function' ? overrides.libraries(req) : (overrides.libraries ?? []);
    }
    if (pathname === '/admin/api/schedules' && method === 'GET') return { timezone: 'UTC', schedules: {} };
    if (pathname === '/admin/api/sweep-prefs' && method === 'GET') return { prefs: {} };
    if (pathname === '/admin/api/bangumi/status' && method === 'GET') {
      return typeof overrides.bangumiStatus === 'function'
        ? overrides.bangumiStatus(req)
        : (overrides.bangumiStatus ?? {
          totalSeries: 10,
          matchedCount: 8,
          pendingCount: 1,
          unmatchedCount: 1,
          archive: { updating: false, ready: true },
        });
    }
    if (pathname === '/admin/api/bangumi/tracker' && method === 'GET') return {};
    if (pathname === '/admin/api/metadata/overview' && method === 'GET') {
      return typeof overrides.metadataOverview === 'function'
        ? overrides.metadataOverview(req)
        : (overrides.metadataOverview ?? BASE_METADATA_OVERVIEW);
    }
    if (pathname === '/admin/api/pipelines' && method === 'GET') return [];
    if (pathname === '/admin/api/scans' && method === 'GET') {
      return typeof overrides.scans === 'function' ? overrides.scans(req) : (overrides.scans ?? []);
    }
    if (pathname === '/admin/api/bangumi/runs' && method === 'GET') return [];
    if (pathname === '/admin/api/metadata/scrape-runs' && method === 'GET') return [];
    if (pathname === '/admin/api/cover-jobs' && method === 'GET') return [];
    if (pathname === '/admin/api/maintenance-jobs' && method === 'GET') return [];
    if (pathname === '/admin/api/kobo/queue' && method === 'GET') return null;
    if (pathname === '/admin/api/ingest-logs' && method === 'GET') return [];
    if (pathname === '/admin/api/cache' && method === 'GET') {
      return typeof overrides.cache === 'function' ? overrides.cache(req) : (overrides.cache ?? BASE_CACHE_PAYLOAD);
    }
    if (pathname === '/admin/api/settings' && method === 'GET') {
      return typeof overrides.settings === 'function' ? overrides.settings(req) : (overrides.settings ?? BASE_SETTINGS_PAYLOAD);
    }
    if (pathname === '/admin/api/diagnostics' && method === 'GET') {
      return { status: { eventsCount: 0, totalBytes: 0 }, events: [] };
    }
    if (pathname === '/admin/api/archive-passwords' && method === 'GET') {
      return { groups: [], totalPasswords: 0, totalBindings: 0 };
    }
    if (pathname === '/admin/api/retained-records' && method === 'GET') {
      return { items: [], total: 0, page: 0, size: 20, matchedCount: 0 };
    }
    if (pathname === '/admin/api/feedback/status' && method === 'GET') {
      return { bound: false, portalUrl: 'https://malpha.cc/feedback' };
    }
    if (pathname === '/admin/api/users' && method === 'GET') {
      return typeof overrides.users === 'function' ? overrides.users(req) : (overrides.users ?? []);
    }
    return undefined;
  };
}

function assertNoHardcodedColors(html, contextLabel) {
  assert.equal(
    /#[0-9a-fA-F]{3,8}\b|\brgba?\s*\(/.test(html),
    false,
    `${contextLabel} must rely solely on dual-theme CSS variables (zero hardcoded #hex/rgb/rgba)`,
  );
}

test('admin error boundary: 504 on /admin/api/status clears spinner, shows #admin-tab-retry-btn, recovers on retry, and honors AbortError/stale guards', async (t) => {
  let apiMode = 'timeout504';
  let statusCalls = 0;
  let pendingDeferred = null;

  const h = await bootSpaHarness({
    url: '/admin?tab=overview',
    onApi: createAdminApiHandler({
      status: () => {
        statusCalls += 1;
        if (apiMode === 'timeout504') {
          return mockResponse(504, { code: 'REQUEST_TIMEOUT', message: 'request timed out' });
        }
        if (apiMode === 'abort') {
          throw makeAbortError('aborted');
        }
        if (apiMode === 'deferred') {
          pendingDeferred = createDeferred();
          return pendingDeferred.promise;
        }
        return BASE_OVERVIEW_STATUS;
      },
    }),
  });
  t.after(() => h.dispose());

  // 1. First load hits HTTP 504 -> spinner removed, error toast emitted, #admin-tab-retry-btn mounted.
  const body = h.assertNodePresent('#admin-tab-body', '#admin-tab-body must exist');
  h.assertNodeAbsent('#admin-tab-body .spinner', '504 failure must clear .spinner (never spin forever)');
  assert.equal(body.innerHTML.includes('spinner'), false, '#admin-tab-body HTML must not retain spinner');
  assertNoHardcodedColors(body.innerHTML, 'renderAdmin error card HTML');
  const errToasts = h.toastHistory.filter((item) => item.kind === 'error');
  assert.equal(errToasts.length, 1, 'expected exactly one error toast for 504');
  assert.match(errToasts[0].text, /request timed out/);
  const retryBtn = h.assertNodePresent('#admin-tab-retry-btn', '#admin-tab-retry-btn must be rendered');
  assert.equal(statusCalls, 1);

  // 2. Clicking #admin-tab-retry-btn triggers route({ reuseAuth: true }), increments routeSeq, and renders overview.
  const seqBeforeRetry = h.MA.state.routeSeq;
  apiMode = 'ok';
  await h.click(retryBtn);
  assert.equal(h.MA.state.routeSeq, seqBeforeRetry + 1, 'retry route() call must increment routeSeq');
  h.assertNodePresent('#admin-tab-body .stat-grid', 'retry click must render overview .stat-grid');
  h.assertNodeAbsent('#admin-tab-retry-btn', 'successful retry must replace error card');
  assert.equal(statusCalls, 2);

  // 3. AbortError must be silently ignored (no toast, no error card).
  h.clearLogs();
  apiMode = 'abort';
  await h.navigateTo('/admin?tab=overview');
  assert.equal(statusCalls, 3, 'AbortError case must actually invoke /admin/api/status');
  assert.equal(h.toastHistory.filter((item) => item.kind === 'error').length, 0, 'AbortError must not toast');
  h.assertNodeAbsent('#admin-tab-retry-btn', 'AbortError must not mount retry error card');

  // 4. Stale tab switch (state.adminTab changes during in-flight 504) must be silently discarded.
  h.clearLogs();
  apiMode = 'deferred';
  const pendingTabSwitch = h.MA.admin.renderAdmin();
  await h.flushMicrotasks();
  assert.ok(pendingDeferred, 'expected in-flight deferred status request');
  const tabDeferred = pendingDeferred;
  pendingDeferred = null;
  h.MA.state.adminTab = 'jobs';
  tabDeferred.resolve(mockResponse(504, { code: 'REQUEST_TIMEOUT', message: 'request timed out' }));
  await pendingTabSwitch;
  await h.settle();
  assert.equal(h.toastHistory.filter((item) => item.kind === 'error').length, 0, 'stale tab 504 must be silently discarded');
  h.assertNodeAbsent('#admin-tab-retry-btn', 'stale tab 504 must not overwrite active tab');

  // 5. Real user click to another tab during in-flight 504 must discard late 504 and keep new tab intact.
  h.clearLogs();
  apiMode = 'deferred';
  const pendingRealSwitch = h.navigateTo('/admin?tab=overview', { settleAfter: false });
  await h.flushMicrotasks();
  assert.ok(pendingDeferred, 'expected in-flight deferred status request before real tab click');
  const realSwitchDeferred = pendingDeferred;
  pendingDeferred = null;
  await h.click('button[data-admin-tab="jobs"]');
  realSwitchDeferred.resolve(mockResponse(504, { code: 'REQUEST_TIMEOUT', message: 'late overview 504' }));
  await pendingRealSwitch;
  await h.settle();
  assert.equal(h.MA.state.adminTab, 'jobs', 'active adminTab must stay jobs');
  assert.equal(h.toastHistory.filter((item) => item.kind === 'error').length, 0, 'late overview 504 after tab click must not toast');
  h.assertNodeAbsent('#admin-tab-retry-btn', 'late overview 504 must not overwrite jobs tab');

  // 6. Stale routeSeq increment during in-flight 504 must be silently discarded.
  h.clearLogs();
  h.MA.state.adminTab = 'overview';
  apiMode = 'deferred';
  const pendingSeq = h.navigateTo('/admin?tab=overview', { settleAfter: false });
  await h.flushMicrotasks();
  assert.ok(pendingDeferred, 'expected in-flight deferred status request for routeSeq test');
  const seqDeferred = pendingDeferred;
  pendingDeferred = null;
  h.MA.state.routeSeq += 1;
  seqDeferred.resolve(mockResponse(504, { code: 'REQUEST_TIMEOUT', message: 'stale seq 504' }));
  await pendingSeq;
  await h.settle();
  assert.equal(h.toastHistory.filter((item) => item.kind === 'error').length, 0, 'stale routeSeq 504 must be silently discarded');
  h.assertNodeAbsent('#admin-tab-retry-btn', 'stale routeSeq 504 must not mount retry card');

  // 7. Detached #admin-tab-body (!body.isConnected) during in-flight 504 must be silently discarded.
  h.clearLogs();
  apiMode = 'deferred';
  const pendingDetached = h.navigateTo('/admin?tab=overview', { settleAfter: false });
  await h.flushMicrotasks();
  assert.ok(pendingDeferred, 'expected in-flight deferred status request for detached body test');
  const detachedDeferred = pendingDeferred;
  pendingDeferred = null;
  const activeBody = h.assertNodePresent('#admin-tab-body');
  activeBody.remove();
  assert.equal(activeBody.isConnected, false, '#admin-tab-body should be detached');
  detachedDeferred.resolve(mockResponse(504, { code: 'REQUEST_TIMEOUT', message: 'detached 504' }));
  await pendingDetached;
  await h.settle();
  assert.equal(h.toastHistory.filter((item) => item.kind === 'error').length, 0, 'detached body 504 must be silently discarded');
  assertNodeAbsent(activeBody, '#admin-tab-retry-btn', 'detached body 504 must not mount retry card');
});

test('admin error boundary: all non-overview tabs (sources/libraries/bangumi/jobs/settings/users) clear spinner on 504/500 and recover via #admin-tab-retry-btn', async (t) => {
  const tabCases = [
    {
      tab: 'sources',
      failPath: '/admin/api/account',
      status: 504,
      errMsg: 'sources tab 504 failure',
      recoveredSelector: '#s115-save',
    },
    {
      tab: 'libraries',
      failPath: '/admin/api/libraries',
      status: 500,
      errMsg: 'libraries tab 500 failure',
      recoveredSelector: '#lib-batch-scan',
      libraries: [{ id: 'lib-1', name: '本地库', providerType: 'local', enabled: true, rootPath: '/manga' }],
    },
    {
      tab: 'bangumi',
      failPath: '/admin/api/bangumi/status',
      status: 504,
      errMsg: 'bangumi tab 504 failure',
      recoveredSelector: '#bgm-arch-update',
    },
    {
      tab: 'jobs',
      failPath: '/admin/api/scans',
      status: 500,
      errMsg: 'jobs tab 500 failure',
      recoveredSelector: '#jobs-refresh-btn',
    },
    {
      tab: 'settings',
      failPath: '/admin/api/cache',
      status: 504,
      errMsg: 'settings tab 504 failure',
      recoveredSelector: '#sys-settings-form',
    },
    {
      tab: 'users',
      failPath: '/admin/api/users',
      status: 500,
      errMsg: 'users tab 500 failure',
      recoveredSelector: '#btn-create-user',
      users: [{ id: 'u-admin', username: 'owner', role: 'admin', enabled: true, allLibraries: true }],
    },
  ];

  for (const tc of tabCases) {
    let shouldFail = true;
    let failPathCalls = 0;

    const h = await bootSpaHarness({
      url: `/admin?tab=${tc.tab}`,
      onApi: createAdminApiHandler({
        libraries: tc.libraries ?? [],
        users: tc.users ?? [],
        custom: (req) => {
          if (req.pathname === tc.failPath && req.method === 'GET') {
            failPathCalls += 1;
            if (shouldFail) {
              return mockResponse(tc.status, { message: tc.errMsg });
            }
          }
          return undefined;
        },
      }),
    });
    t.after(() => h.dispose());

    const body = h.assertNodePresent('#admin-tab-body', `${tc.tab}: #admin-tab-body must exist`);
    h.assertNodeAbsent('#admin-tab-body .spinner', `${tc.tab}: failure must clear .spinner`);
    assert.equal(body.innerHTML.includes('spinner'), false, `${tc.tab}: HTML must not keep spinner`);
    assertNoHardcodedColors(body.innerHTML, `${tc.tab} error card HTML`);
    const errToasts = h.toastHistory.filter((item) => item.kind === 'error');
    assert.equal(errToasts.length, 1, `${tc.tab}: expected 1 error toast`);
    assert.match(errToasts[0].text, new RegExp(tc.errMsg));
    const retryBtn = h.assertNodePresent('#admin-tab-retry-btn', `${tc.tab}: #admin-tab-retry-btn must mount`);

    const seqBefore = h.MA.state.routeSeq;
    shouldFail = false;
    await h.click(retryBtn);
    assert.equal(h.MA.state.routeSeq, seqBefore + 1, `${tc.tab}: retry must increment routeSeq`);
    assert.ok(failPathCalls >= 2, `${tc.tab}: retry must re-request ${tc.failPath}`);
    h.assertNodeAbsent('#admin-tab-retry-btn', `${tc.tab}: successful retry must replace error card`);
    h.assertNodePresent(tc.recoveredSelector, `${tc.tab}: recovered view must render ${tc.recoveredSelector}`);
  }
});

test('top-level route() catches unexpected page renderer exceptions without unhandled rejection and #route-retry-btn recovers with reuseAuth=false', async (t) => {
  const unhandled = [];
  const onUnhandled = (reason) => unhandled.push(reason);
  process.on('unhandledRejection', onUnhandled);
  t.after(() => process.removeListener('unhandledRejection', onUnhandled));

  // 1. /admin renderer throws unexpectedly before its own inner try/catch -> caught by route() -> #route-retry-btn recovers.
  const hAdmin = createSpaHarness({
    url: '/admin?tab=overview',
    onApi: createAdminApiHandler(),
  });
  t.after(() => hAdmin.dispose());

  let adminBoomCount = 0;
  const origQueryAll = hAdmin.document.querySelectorAll.bind(hAdmin.document);
  hAdmin.document.querySelectorAll = (sel) => {
    if (sel === 'button[data-admin-tab]' && adminBoomCount === 0) {
      adminBoomCount += 1;
      throw new Error('unexpected render boom');
    }
    return origQueryAll(sel);
  };

  await hAdmin.settle();
  assert.equal(adminBoomCount, 1, 'expected one-shot unexpected renderer exception');
  const errToasts = hAdmin.toastHistory.filter((item) => item.kind === 'error');
  assert.equal(errToasts.length, 1);
  assert.match(errToasts[0].text, /unexpected render boom/);
  hAdmin.assertNodeAbsent('.spinner', 'route() error fallback must not leave spinner');
  const appEl = hAdmin.assertNodePresent('#app');
  assertNoHardcodedColors(appEl.innerHTML, 'route() error fallback HTML');
  const routeRetryBtn = hAdmin.assertNodePresent('#route-retry-btn', 'route() catch fallback must render interactive #route-retry-btn');

  const seqBeforeAdminRetry = hAdmin.MA.state.routeSeq;
  hAdmin.clearLogs();
  await hAdmin.click(routeRetryBtn);
  assert.equal(hAdmin.MA.state.routeSeq, seqBeforeAdminRetry + 1);
  assert.ok(
    hAdmin.requests.some((r) => r.pathname === '/admin/api/auth/status'),
    '#route-retry-btn must re-verify /admin/api/auth/status',
  );
  hAdmin.assertNodeAbsent('#route-retry-btn', 'successful recovery must replace #route-retry-btn');
  hAdmin.assertNodePresent('#admin-tab-body .stat-grid', 'admin overview must render after #route-retry-btn click');

  // 2. Non-/admin route (/libraries) within 60s auth cache: #route-retry-btn explicitly invokes route({ reuseAuth: false }).
  const hShelf = await bootSpaHarness({
    url: '/libraries',
    clearBootLogs: true,
  });
  t.after(() => hShelf.dispose());

  let shelfBoomCount = 0;
  const origGetById = hShelf.document.getElementById.bind(hShelf.document);
  hShelf.document.getElementById = (id) => {
    if (id === 'library-cards' && shelfBoomCount === 0) {
      shelfBoomCount += 1;
      throw new Error('unexpected shelf boom');
    }
    return origGetById(id);
  };

  await hShelf.MA.core.route({ reuseAuth: true });
  await hShelf.settle();
  assert.equal(shelfBoomCount, 1);
  assert.equal(
    hShelf.requests.filter((r) => r.pathname === '/admin/api/auth/status').length,
    0,
    'fresh route({ reuseAuth: true }) on /libraries skips auth status',
  );
  const shelfRetryBtn = hShelf.assertNodePresent('#route-retry-btn');

  hShelf.clearLogs();
  await hShelf.click(shelfRetryBtn);
  assert.equal(
    hShelf.requests.filter((r) => r.pathname === '/admin/api/auth/status').length,
    1,
    '#route-retry-btn must pass reuseAuth: false and re-check /admin/api/auth/status even within 60s',
  );
  hShelf.assertNodeAbsent('#route-retry-btn');
  assert.equal(unhandled.length, 0, `expected zero unhandled rejections, got ${unhandled}`);
});

test('renderAdminSettings parses /admin/api/cache entries array and stays compatible with legacy object stub', async (t) => {
  async function renderWithCachePayload(cachePayload) {
    const h = await bootSpaHarness({
      url: '/admin?tab=settings',
      onApi: createAdminApiHandler({ cache: cachePayload }),
    });
    t.after(() => h.dispose());
    return h.assertNodePresent('#admin-tab-body').innerHTML;
  }

  // 1. Production /admin/api/cache array shape: entries: [{ type, files, bytes }, ...]
  const arrayHTML = await renderWithCachePayload({
    entries: [
      { type: 'range', files: 3, bytes: 2097152 },
      { type: 'page', files: 5, bytes: 3145728 },
    ],
    archiveIndexes: 12,
    seriesThumbnails: { files: 4, bytes: 1048576 },
    bangumiCovers: { files: 2, bytes: 524288 },
  });
  assert.match(arrayHTML, /2\.0 MiB · 3 块/, 'Range cache card must render 2.0 MiB · 3 块 from entries array');
  assert.match(arrayHTML, /3\.0 MiB · 5 页/, 'Page cache card must render 3.0 MiB · 5 页 from entries array');
  assert.equal(arrayHTML.includes('0.0 MiB · 0 块'), false, 'Range cache must not fall back to 0.0 MiB');
  assert.equal(arrayHTML.includes('0.0 MiB · 0 页'), false, 'Page cache must not fall back to 0.0 MiB');

  // 2. Legacy empty object stub compatibility: { entries: {} }
  const emptyObjHTML = await renderWithCachePayload({
    entries: {},
    archiveIndexes: 0,
    seriesThumbnails: {},
    bangumiCovers: {},
  });
  assert.match(emptyObjHTML, /0\.0 MiB · 0 块/, 'empty object stub should render 0.0 MiB · 0 块 cleanly');
  assert.match(emptyObjHTML, /0\.0 MiB · 0 页/, 'empty object stub should render 0.0 MiB · 0 页 cleanly');

  // 3. Legacy keyed object stub compatibility
  const keyedObjHTML = await renderWithCachePayload({
    entries: {
      range: { files: 2, bytes: 1048576 },
      page: { files: 4, bytes: 4194304 },
    },
    archiveIndexes: 1,
    seriesThumbnails: {},
    bangumiCovers: {},
  });
  assert.match(keyedObjHTML, /1\.0 MiB · 2 块/, 'keyed object stub must remain supported for range');
  assert.match(keyedObjHTML, /4\.0 MiB · 4 页/, 'keyed object stub must remain supported for page');
});

test('runAdminSubRender catches sub-page refresh errors into toast and respects stale guards', async (t) => {
  const h = await bootSpaHarness({
    url: '/admin?tab=settings',
    onApi: createAdminApiHandler(),
    clearBootLogs: true,
  });
  t.after(() => h.dispose());

  const body = h.assertNodePresent('#admin-tab-body');

  // 1. Rejection turns into error toast without propagating an unhandled rejection.
  await h.MA.admin.runAdminSubRender('settings', body, async () => {
    throw new Error('backend 504 timeout');
  });
  assert.equal(h.toastHistory.filter((item) => item.kind === 'error').length, 1);
  assert.match(h.toastHistory[0].text, /backend 504 timeout/);

  // 2. AbortError is silently discarded.
  h.clearLogs();
  await h.MA.admin.runAdminSubRender('settings', body, async () => {
    throw makeAbortError('aborted');
  });
  assert.equal(h.toastHistory.length, 0);

  // 3. Cross-account switch during in-flight refresh silently discards late error.
  const dUser = createDeferred();
  const pUser = h.MA.admin.runAdminSubRender('settings', body, () => dUser.promise);
  h.setAuth({ userId: 'u-other' });
  dUser.reject(new Error('late error'));
  await pUser;
  assert.equal(h.toastHistory.length, 0, 'cross-account stale sub-render error must be silenced');

  // 4. Tab switch during in-flight refresh silently discards late error.
  h.setAuth({ userId: 'u-admin' });
  const dTab = createDeferred();
  const pTab = h.MA.admin.runAdminSubRender('settings', body, () => dTab.promise);
  h.MA.state.adminTab = 'jobs';
  dTab.reject(new Error('switched tab error'));
  await pTab;
  assert.equal(h.toastHistory.length, 0, 'switched-tab stale sub-render error must be silenced');

  // 5. Detached body during in-flight refresh silently discards late error.
  h.MA.state.adminTab = 'settings';
  const dDetach = createDeferred();
  const pDetach = h.MA.admin.runAdminSubRender('settings', body, () => dDetach.promise);
  body.remove();
  dDetach.reject(new Error('detached body error'));
  await pDetach;
  assert.equal(h.toastHistory.length, 0, 'detached body stale sub-render error must be silenced');
});

test('renderAdminSources discards stale responses after cross-account switch (uid === currentUserId())', async (t) => {
  let accountDeferred = null;
  let webdavDeferred = null;

  const h = createSpaHarness({
    url: '/admin?tab=sources',
    auth: { userId: 'u-admin-a', username: 'admin-a', isAdmin: true },
    onApi: createAdminApiHandler({
      account: () => {
        accountDeferred = createDeferred();
        return accountDeferred.promise;
      },
      webdavAccounts: () => {
        webdavDeferred = createDeferred();
        return webdavDeferred.promise;
      },
    }),
  });
  t.after(() => h.dispose());

  await h.flushMicrotasks();
  assert.ok(accountDeferred && webdavDeferred, 'expected in-flight sources API requests');
  const body = h.assertNodePresent('#admin-tab-body');
  const initialHTML = body.innerHTML;

  // Switch active user before API responses arrive.
  h.setAuth({ userId: 'u-admin-b', username: 'admin-b', isAdmin: true });
  accountDeferred.resolve({ hasRefreshToken: true, hasAccessToken: true, updatedAt: '2026-01-01T00:00:00Z' });
  webdavDeferred.resolve([{ id: 'wd-1', name: 'Private NAS', baseUrl: 'http://example.invalid/dav' }]);
  await h.settle();

  assert.equal(body.innerHTML, initialHTML, 'renderAdminSources must discard cross-account stale response');
  assert.equal(body.textContent.includes('Private NAS'), false, 'stale account WebDAV data must never land in DOM');
});

test('renderAdminUsers wraps all 6 post-write refreshes in runAdminSubRender into toast without unhandled rejections', async (t) => {
  const unhandled = [];
  const onUnhandled = (reason) => unhandled.push(reason);
  process.on('unhandledRejection', onUnhandled);
  t.after(() => process.removeListener('unhandledRejection', onUnhandled));

  let failRefresh = false;
  const h = await bootSpaHarness({
    url: '/admin?tab=users',
    onApi: createAdminApiHandler({
      users: () => {
        if (failRefresh) {
          return mockResponse(504, { code: 'REQUEST_TIMEOUT', message: 'users refresh 504 timeout' });
        }
        return [
          { id: 'u-admin', username: 'owner', role: 'admin', enabled: true, allLibraries: true },
          { id: 'u-2', username: 'reader', role: 'user', enabled: true, allLibraries: true },
        ];
      },
      custom: (req) => {
        if (req.pathname === '/admin/api/users' && req.method === 'POST') return { id: 'u-3', username: 'alice' };
        if (req.pathname === '/admin/api/users/u-2' && req.method === 'PUT') return { ok: true };
        if (req.pathname === '/admin/api/users/u-2/reset-password' && req.method === 'POST') return { ok: true };
        if (req.pathname === '/admin/api/users/u-2/kick' && req.method === 'POST') return { kickedSessions: 1 };
        if (req.pathname === '/admin/api/users/u-2' && req.method === 'DELETE') return { ok: true };
        return undefined;
      },
    }),
    clearBootLogs: true,
  });
  t.after(() => h.dispose());

  failRefresh = true;

  // 1. Create user modal -> POST /admin/api/users -> refresh 504 toasted.
  await h.click('#btn-create-user');
  await h.input('#usr-f-name', 'alice');
  await h.input('#usr-f-pw', 'Secret!1234');
  await h.input('#usr-f-pw2', 'Secret!1234');
  await h.submit('#usr-form');

  // 2. Edit user modal -> PUT /admin/api/users/u-2 -> refresh 504 toasted.
  await h.click('button[data-usr-edit="u-2"]');
  await h.submit('#usr-form');

  // 3. Reset password modal -> POST /admin/api/users/u-2/reset-password -> refresh 504 toasted.
  await h.click('button[data-usr-reset="u-2"]');
  await h.input('#usr-reset-pw', 'NewSecret!123');
  await h.input('#usr-reset-pw2', 'NewSecret!123');
  await h.submit('#usr-reset-form');

  // 4. Toggle user enabled -> confirmModal -> PUT /admin/api/users/u-2 -> refresh 504 toasted.
  await h.click('button[data-usr-toggle="u-2"]');
  await h.click('#confirm-ok-btn');

  // 5. Kick sessions -> confirmModal -> POST /admin/api/users/u-2/kick -> refresh 504 toasted.
  await h.click('button[data-usr-kick="u-2"]');
  await h.click('#confirm-ok-btn');

  // 6. Delete user -> confirmModal -> DELETE /admin/api/users/u-2 -> refresh 504 toasted.
  await h.click('button[data-usr-del="u-2"]');
  await h.click('#confirm-ok-btn');

  const errToasts = h.toastHistory.filter((item) => item.kind === 'error');
  assert.equal(errToasts.length, 6, `expected all 6 users refresh failures toasted, got ${JSON.stringify(errToasts)}`);
  for (const item of errToasts) {
    assert.match(item.text, /users refresh 504 timeout/);
  }
  assert.equal(unhandled.length, 0, `expected zero unhandled rejections, got ${unhandled}`);
});

test('Bangumi OAuth postMessage callback wraps renderAdminBangumi in runAdminSubRender into toast without unhandled rejections', async (t) => {
  const unhandled = [];
  const onUnhandled = (reason) => unhandled.push(reason);
  process.on('unhandledRejection', onUnhandled);
  t.after(() => process.removeListener('unhandledRejection', onUnhandled));

  let failBangumiRefresh = false;
  const h = await bootSpaHarness({
    url: '/admin?tab=bangumi',
    onApi: createAdminApiHandler({
      bangumiStatus: () => {
        if (failBangumiRefresh) {
          return mockResponse(504, { message: 'bangumi oauth refresh 504 timeout' });
        }
        return { totalSeries: 10, matchedCount: 8, pendingCount: 1, unmatchedCount: 1, archive: { updating: false, ready: true } };
      },
    }),
    clearBootLogs: true,
  });
  t.after(() => h.dispose());

  failBangumiRefresh = true;

  // Cross-origin postMessage must be ignored.
  h.window.dispatchEvent(new DomEvent('message', {
    origin: 'https://evil.example.invalid',
    data: { type: 'MANGAALPHA_BGM_OAUTH_DONE', ok: true, message: '授权成功' },
  }));
  await h.settle();
  assert.equal(h.toastHistory.length, 0, 'cross-origin OAuth message must be ignored');

  // Same-origin OAuth message triggers success toast + refresh via runAdminSubRender (504 caught into error toast).
  h.window.dispatchEvent(new DomEvent('message', {
    origin: 'http://127.0.0.1:25600',
    data: { type: 'MANGAALPHA_BGM_OAUTH_DONE', ok: true, message: '授权成功' },
  }));
  await h.settle();

  const errToasts = h.toastHistory.filter((item) => item.kind === 'error');
  assert.equal(errToasts.length, 1, `expected OAuth refresh error toasted, got ${JSON.stringify(h.toastHistory)}`);
  assert.match(errToasts[0].text, /bangumi oauth refresh 504 timeout/);
  assert.equal(unhandled.length, 0, `expected zero unhandled rejections, got ${unhandled}`);
});

test('schedulePoll swallows rejected async poll without unhandledRejection and resets pollInFlight', async (t) => {
  const unhandled = [];
  const onUnhandled = (reason) => unhandled.push(reason);
  process.on('unhandledRejection', onUnhandled);
  t.after(() => process.removeListener('unhandledRejection', onUnhandled));

  const h = await bootSpaHarness({ url: '/libraries', clearBootLogs: true });
  t.after(() => h.dispose());

  const d = createDeferred();
  let calls = 0;
  h.MA.core.schedulePoll(async () => {
    calls += 1;
    await d.promise;
  }, 1000, h.MA.state.routeSeq);

  await h.advanceTime(999);
  assert.equal(calls, 0, 'poll must not fire before delay elapses');
  await h.advanceTime(1);
  assert.equal(calls, 1, 'poll must fire at 1000ms');
  assert.equal(h.MA.state.pollInFlight, true, 'pollInFlight must be true while async poll is running');

  d.reject(new Error('transient poll 504'));
  await h.settle();
  assert.equal(h.MA.state.pollInFlight, false, 'pollInFlight must reset in finally after rejection');
  assert.equal(h.MA.state.pollInFlightToken, 0);
  assert.equal(unhandled.length, 0, `expected zero unhandledRejection from schedulePoll, got ${unhandled}`);
});

test('Bangumi & Jobs active polling backs off 4500ms on transient error, recovers when idle, and stops on tab switch or detach', async (t) => {
  const unhandled = [];
  const onUnhandled = (reason) => unhandled.push(reason);
  process.on('unhandledRejection', onUnhandled);
  t.after(() => process.removeListener('unhandledRejection', onUnhandled));

  // 1. Bangumi active polling: 2200ms active -> transient 504 -> 4500ms backoff -> idle stops polling.
  let bgmMode = 'active';
  let bgmDeferred = null;
  const hBgm = await bootSpaHarness({
    url: '/admin?tab=bangumi',
    onApi: createAdminApiHandler({
      bangumiStatus: () => {
        if (bgmMode === 'fail504') return mockResponse(504, { message: 'bangumi poll 504' });
        if (bgmMode === 'deferred') {
          bgmDeferred = createDeferred();
          return bgmDeferred.promise;
        }
        return {
          totalSeries: 10,
          matchedCount: 8,
          pendingCount: 1,
          unmatchedCount: 1,
          archive: { updating: bgmMode === 'active', ready: true },
        };
      },
      metadataOverview: () => ({
        ...BASE_METADATA_OVERVIEW,
        archive: { updating: bgmMode === 'active', ready: true },
      }),
    }),
    clearBootLogs: true,
  });
  t.after(() => hBgm.dispose());

  const countBgmStatus = () => hBgm.requests.filter((r) => r.pathname === '/admin/api/bangumi/status').length;

  // Initial active Bangumi poll fires at 2200ms (not before).
  bgmMode = 'fail504';
  await hBgm.advanceTime(2199);
  assert.equal(countBgmStatus(), 0, 'Bangumi poll must not fire before 2200ms');
  await hBgm.advanceTime(1);
  assert.equal(countBgmStatus(), 1, 'initial active Bangumi poll should fire at 2200ms');

  // Transient 504 backs off to 4500ms.
  bgmMode = 'idle';
  await hBgm.advanceTime(4499);
  assert.equal(countBgmStatus(), 1, 'transient Bangumi poll backoff must wait full 4500ms');
  await hBgm.advanceTime(1);
  assert.equal(countBgmStatus(), 2, 'transient Bangumi poll retry must fire at 4500ms');

  // Recovered idle status stops polling completely.
  await hBgm.advanceTime(10000);
  assert.equal(countBgmStatus(), 2, 'recovered idle Bangumi poll must stop scheduling further ticks');

  // Switching tab before transient error rejects stops polling instead of scheduling 4500ms.
  bgmMode = 'active';
  await hBgm.navigateTo('/admin?tab=bangumi');
  hBgm.clearLogs();
  bgmMode = 'deferred';
  await hBgm.advanceTime(2200);
  assert.equal(countBgmStatus(), 1);
  assert.ok(bgmDeferred, 'expected in-flight Bangumi poll tick');
  hBgm.MA.state.adminTab = 'overview';
  bgmDeferred.resolve(mockResponse(504, { message: 'bangumi poll 504 after tab switch' }));
  await hBgm.settle();
  await hBgm.advanceTime(10000);
  assert.equal(countBgmStatus(), 1, 'tab switch must stop Bangumi polling instead of scheduling 4500ms retry');

  // 2. Jobs active polling: 2400ms active -> transient 504 -> 4500ms backoff -> detached body stops polling.
  let jobsMode = 'active';
  const hJobs = await bootSpaHarness({
    url: '/admin?tab=jobs',
    onApi: createAdminApiHandler({
      scans: () => {
        if (jobsMode === 'fail504') return mockResponse(504, { message: 'jobs poll 504' });
        return jobsMode === 'active'
          ? [{ id: 'sc-1', libraryId: 'l1', status: 'running', trigger: 'manual' }]
          : [];
      },
    }),
    clearBootLogs: true,
  });
  t.after(() => hJobs.dispose());

  const countJobsScans = () => hJobs.requests.filter((r) => r.pathname === '/admin/api/scans').length;

  jobsMode = 'fail504';
  await hJobs.advanceTime(2399);
  assert.equal(countJobsScans(), 0, 'Jobs poll must not fire before 2400ms');
  await hJobs.advanceTime(1);
  assert.equal(countJobsScans(), 1, 'initial active Jobs poll should fire at 2400ms');

  // Transient 504 backs off to 4500ms.
  await hJobs.advanceTime(4499);
  assert.equal(countJobsScans(), 1, 'transient Jobs poll backoff must wait full 4500ms');
  await hJobs.advanceTime(1);
  assert.equal(countJobsScans(), 2, 'transient Jobs poll retry must fire at 4500ms');

  // Detaching #admin-tab-body stops polling cleanly on next tick without rescheduling.
  const jobsBody = hJobs.assertNodePresent('#admin-tab-body');
  jobsBody.remove();
  await hJobs.advanceTime(10000);
  assert.equal(countJobsScans(), 2, 'detached Jobs body must stop polling and not invoke further API calls');
  assert.equal(hJobs.MA.state.pollFn, null, 'detached Jobs body must call stopPolling');
  assert.equal(unhandled.length, 0, `expected zero unhandled rejections, got ${unhandled}`);
});

test('WebDAV delete, Kobo settings save, and batch union-only scan refresh route redraws through runAdminSubRender', async (t) => {
  const unhandled = [];
  const onUnhandled = (reason) => unhandled.push(reason);
  process.on('unhandledRejection', onUnhandled);
  t.after(() => process.removeListener('unhandledRejection', onUnhandled));

  // 1. WebDAV delete in /admin?tab=sources -> refreshSources() via runAdminSubRender
  let sourcesRefreshMode = 'ok';
  let sourcesDeferred = null;
  const hSrc = await bootSpaHarness({
    url: '/admin?tab=sources',
    onApi: createAdminApiHandler({
      account: () => {
        if (sourcesRefreshMode === 'fail504') return mockResponse(504, { message: 'sources refresh 504' });
        if (sourcesRefreshMode === 'deferred') {
          sourcesDeferred = createDeferred();
          return sourcesDeferred.promise;
        }
        return { hasRefreshToken: false, hasAccessToken: false };
      },
      webdavAccounts: () => [
        { id: 'wd-1', name: 'NAS One', baseUrl: 'http://example.invalid/dav1' },
        { id: 'wd-2', name: 'NAS Two', baseUrl: 'http://example.invalid/dav2' },
      ],
      custom: (req) => {
        if (req.pathname.startsWith('/admin/api/webdav-accounts/') && req.method === 'DELETE') return { ok: true };
        return undefined;
      },
    }),
    clearBootLogs: true,
  });
  t.after(() => hSrc.dispose());

  sourcesRefreshMode = 'fail504';
  await hSrc.click('button[data-wd-del="wd-1"]');
  await hSrc.click('#confirm-ok-btn');
  assert.ok(
    hSrc.toastHistory.some((item) => item.kind === 'error' && /sources refresh 504/.test(item.text)),
    'WebDAV delete refresh failure must toast via runAdminSubRender',
  );

  // Switched tab during WebDAV delete refresh silences error via runAdminSubRender.
  hSrc.clearLogs();
  sourcesRefreshMode = 'deferred';
  await hSrc.click('button[data-wd-del="wd-2"]');
  const confirmClick = hSrc.click('#confirm-ok-btn', { settleAfter: false });
  await hSrc.flushMicrotasks();
  assert.ok(sourcesDeferred, 'expected in-flight sources refresh after WebDAV delete');
  hSrc.MA.state.adminTab = 'overview';
  sourcesDeferred.resolve(mockResponse(504, { message: 'sources refresh 504 after tab switch' }));
  await confirmClick;
  await hSrc.settle();
  assert.equal(
    hSrc.toastHistory.filter((item) => item.kind === 'error').length,
    0,
    'switched-tab WebDAV delete refresh failure must be silenced by runAdminSubRender',
  );

  // 2. Kobo settings save in /admin?tab=settings -> refreshSettings() via runAdminSubRender
  let settingsRefreshMode = 'ok';
  const hSet = await bootSpaHarness({
    url: '/admin?tab=settings',
    onApi: createAdminApiHandler({
      cache: () => {
        if (settingsRefreshMode === 'fail504') return mockResponse(504, { message: 'settings refresh 504' });
        return BASE_CACHE_PAYLOAD;
      },
      custom: (req) => {
        if (req.pathname === '/admin/api/settings' && req.method === 'PUT') return { ok: true };
        return undefined;
      },
    }),
    clearBootLogs: true,
  });
  t.after(() => hSet.dispose());

  hSet.assertNodePresent('#kobo-settings');
  settingsRefreshMode = 'fail504';
  await hSet.submit('#kobo-settings');
  assert.ok(
    hSet.toastHistory.some((item) => item.kind === 'error' && /settings refresh 504/.test(item.text)),
    'Kobo save refresh failure must toast via runAdminSubRender',
  );

  // Switched tab silences Kobo post-save refresh error.
  hSet.clearLogs();
  hSet.MA.state.adminTab = 'jobs';
  await hSet.submit('#kobo-settings');
  assert.equal(
    hSet.toastHistory.filter((item) => item.kind === 'error').length,
    0,
    'switched-tab Kobo save refresh failure must be silenced',
  );

  // 3. Batch union-only scan refresh in /admin?tab=libraries routes redraw through refreshLibraries() (runAdminSubRender)
  const unionLibs = [
    {
      id: 'lib-union',
      name: '联合主库',
      providerType: 'union',
      enabled: true,
      unionLayers: [{ memberLibraryId: 'lib-sub', memberLibraryName: '物理层', providerType: 'local' }],
    },
    {
      id: 'lib-sub',
      name: '物理层',
      providerType: 'local',
      enabled: true,
      unionParentId: 'lib-union',
      unionParentName: '联合主库',
      unionPriority: 0,
      rootPath: '/manga',
    },
  ];
  let libsRefreshMode = 'ok';
  let libsDeferred = null;
  let unionRefreshCalls = 0;

  const hLib = await bootSpaHarness({
    url: '/admin?tab=libraries',
    onApi: createAdminApiHandler({
      libraries: () => {
        if (libsRefreshMode === 'fail504') return mockResponse(504, { message: 'libraries refresh 504' });
        if (libsRefreshMode === 'abort') throw makeAbortError('aborted');
        if (libsRefreshMode === 'deferred') {
          libsDeferred = createDeferred();
          return libsDeferred.promise;
        }
        return unionLibs;
      },
      custom: (req) => {
        if (req.pathname === '/admin/api/libraries/lib-union/union-refresh' && req.method === 'POST') {
          unionRefreshCalls += 1;
          return { ok: true };
        }
        return undefined;
      },
    }),
    clearBootLogs: true,
  });
  t.after(() => hLib.dispose());

  // Select union library only and click batch scan -> calls union-refresh then refreshLibraries() (runAdminSubRender).
  await hLib.change('input[data-lib-select="lib-union"]', true);
  libsRefreshMode = 'fail504';
  await hLib.click('#lib-batch-scan');
  assert.equal(unionRefreshCalls, 1, 'batch union-only scan must call union-refresh endpoint');
  assert.ok(
    hLib.toastHistory.some((item) => item.kind === 'error' && /libraries refresh 504/.test(item.text)),
    'batch union refresh failure must toast via runAdminSubRender',
  );

  // AbortError during post-union refresh must be silenced by runAdminSubRender (bare renderAdminLibraries would toast it!).
  hLib.clearLogs();
  libsRefreshMode = 'abort';
  await hLib.click('#lib-batch-scan');
  assert.equal(unionRefreshCalls, 2);
  assert.equal(
    hLib.toastHistory.filter((item) => item.kind === 'error').length,
    0,
    'AbortError during batch union refresh must be silenced by runAdminSubRender',
  );

  // Switched tab during post-union refresh must also be silenced by runAdminSubRender.
  hLib.clearLogs();
  libsRefreshMode = 'deferred';
  const batchClick = hLib.click('#lib-batch-scan', { settleAfter: false });
  await hLib.flushMicrotasks();
  assert.ok(libsDeferred, 'expected in-flight libraries refresh after union-refresh');
  hLib.MA.state.adminTab = 'overview';
  libsDeferred.resolve(mockResponse(504, { message: 'switched-tab union refresh 504' }));
  await batchClick;
  await hLib.settle();
  assert.equal(
    hLib.toastHistory.filter((item) => item.kind === 'error').length,
    0,
    'switched-tab batch union refresh failure must be silenced by runAdminSubRender',
  );
  assert.equal(unhandled.length, 0, `expected zero unhandled rejections, got ${unhandled}`);
});
