'use strict';

const test = require('node:test');
const assert = require('node:assert/strict');
const {
  bootSpaHarness,
  mockResponse,
  createDeferred,
  DomEvent,
} = require('./lib/spa-test-harness.cjs');

/**
 * Mirrors standard browser `HTMLFormControlsCollection` named access on a specific
 * form instance (`form.elements[name]`) without modifying the shared test harness.
 */
function attachNamedFormElements(form) {
  Object.defineProperty(form, 'elements', {
    configurable: true,
    get() {
      const list = form.querySelectorAll('input, select, textarea, button');
      for (const el of list) {
        if (el.name && !(el.name in list)) {
          list[el.name] = el;
        }
      }
      return list;
    },
  });
}

/**
 * Attaches HTML5 constraint validation helpers (`checkValidity`/`reportValidity`)
 * to form controls inside a modal root for modals that invoke native validity checks.
 */
function attachValidityStubs(root) {
  for (const el of root.querySelectorAll('input, select, textarea')) {
    el.checkValidity = () => {
      if (el.disabled) return true;
      if (el.required && !String(el.value || '').trim()) return false;
      if (el.type === 'number') {
        const n = Number(el.value);
        if (!Number.isFinite(n)) return false;
        const minAttr = el.getAttribute('min');
        const maxAttr = el.getAttribute('max');
        if (minAttr !== null && n < Number(minAttr)) return false;
        if (maxAttr !== null && n > Number(maxAttr)) return false;
      }
      return true;
    };
    el.reportValidity = () => el.checkValidity();
  }
}

function findLastRequest(h, method, predicate) {
  const upper = String(method || '').toUpperCase();
  const matches = h.requests.filter((r) => (
    (!upper || r.method === upper)
    && (typeof predicate === 'string' ? r.pathname === predicate : predicate(r))
  ));
  return matches.length > 0 ? matches[matches.length - 1] : null;
}

function countRequests(h, method, predicate) {
  const upper = String(method || '').toUpperCase();
  return h.requests.filter((r) => (
    (!upper || r.method === upper)
    && (typeof predicate === 'string' ? r.pathname === predicate : predicate(r))
  )).length;
}

function findEditButtonForLibrary(doc, libId) {
  return doc.querySelectorAll('button[data-lib-edit]').find((btn) => {
    try {
      return JSON.parse(btn.getAttribute('data-lib-edit') || '{}').id === libId;
    } catch (_) {
      return false;
    }
  }) || null;
}

function defaultAdminJobsResponse(req) {
  if (req.pathname === '/admin/api/pipelines') return [];
  if (req.pathname === '/admin/api/scans') return [];
  if (req.pathname === '/admin/api/bangumi/runs') return [];
  if (req.pathname === '/admin/api/metadata/scrape-runs') return [];
  if (req.pathname === '/admin/api/cover-jobs') return [];
  if (req.pathname === '/admin/api/maintenance-jobs') return [];
  if (req.pathname === '/admin/api/kobo/queue') return null;
  if (req.pathname === '/admin/api/ingest-logs') return [];
  return undefined;
}

function defaultAdminBoilerplate(req) {
  if (req.pathname === '/admin/api/update/status') return { supported: false, hasUpdate: false };
  if (req.pathname === '/admin/api/webdav-accounts') return [];
  if (req.pathname === '/admin/api/gdrive-accounts') return [];
  if (req.pathname === '/admin/api/remote-accounts') return [];
  if (req.pathname === '/admin/api/schedules') return { timezone: 'UTC', schedules: {} };
  if (req.pathname === '/admin/api/sweep-prefs') return { prefs: {} };
  if (req.pathname === '/admin/api/metadata/overview') return { sources: [], libraryChains: {} };
  return defaultAdminJobsResponse(req);
}

// ---------------------------------------------------------------------------
// 1. Account Library Visibility Filter, Home/History Aggregates, Settings & Router
// ---------------------------------------------------------------------------

test('/account library visibility filter renders authorized libraries, saves changes, enforces in-flight guard, and reverts on error', async (t) => {
  const mePayload = {
    user: {
      id: 'u-1',
      username: 'alice',
      role: 'user',
      allowNsfw: true,
      showNsfw: true,
    },
    authorizedLibraries: [
      { id: 'lib-1', name: '115 主库', providerType: '115', hidden: false },
      { id: 'lib-2', name: 'WebDAV 仓库', providerType: 'webdav', webdavAccountName: 'NAS', hidden: true },
    ],
    hiddenLibraryIds: ['lib-2'],
    visibleLibraries: [
      { id: 'lib-1', name: '115 主库', providerType: '115' },
    ],
    preferences: { lowBandwidthPolicy: 'off' },
  };

  let pendingPut = null;
  let failNextPut = false;
  let nextVisibleLibs = [{ id: 'lib-1', name: '115 主库' }];

  const h = await bootSpaHarness({
    url: '/account',
    auth: {
      claimed: true,
      authenticated: true,
      role: 'user',
      isAdmin: false,
      userId: 'u-1',
      username: 'alice',
      allowNsfw: true,
      showNsfw: true,
      hasHiddenLibraries: false,
      authorizedLibrariesCount: 2,
    },
    onApi(req) {
      if (req.pathname === '/admin/api/me') return mePayload;
      if (req.pathname === '/admin/api/auth/api-keys') return [];
      if (req.pathname === '/admin/api/bangumi/tracker') return null;
      if (req.pathname === '/api/v1/libraries') return nextVisibleLibs;
      if (req.pathname === '/admin/api/me/preferences' && req.method === 'PUT') {
        if (pendingPut) return pendingPut.promise;
        if (failNextPut) {
          failNextPut = false;
          return mockResponse(500, { message: '保存失败' });
        }
        return { allowNsfw: true, showNsfw: true, hiddenLibraryIds: req.body.hiddenLibraryIds };
      }
      return undefined;
    },
  });
  t.after(() => h.dispose());

  h.assertNodePresent('#acc-lib-filter-box', 'expected #acc-lib-filter-box when authorizedLibraries is non-empty');
  const checkboxes = h.document.querySelectorAll('input[data-acc-lib-id]');
  assert.equal(checkboxes.length, 2);
  assert.equal(checkboxes[0].checked, true);
  assert.equal(checkboxes[1].checked, false);

  const showAllBtn = h.assertNodePresent('#acc-libs-show-all');
  assert.equal(showAllBtn.disabled, false);

  // Guard against duplicate in-flight PUTs
  pendingPut = createDeferred();
  await h.change(checkboxes[0], false, { settleAfter: false });
  assert.equal(showAllBtn.disabled, true);
  assert.equal(checkboxes[0].disabled, true);
  assert.equal(checkboxes[1].disabled, true);

  // Trigger a duplicate change while the first request is still in-flight
  await h.change(checkboxes[1], true, { settleAfter: false });
  assert.equal(countRequests(h, 'PUT', '/admin/api/me/preferences'), 1);
  const inFlightReq = findLastRequest(h, 'PUT', '/admin/api/me/preferences');
  assert.ok(inFlightReq, 'expected PUT /admin/api/me/preferences');
  assert.equal(inFlightReq.getHeader('X-FK115-UI'), '1');
  assert.deepEqual(inFlightReq.body, { hiddenLibraryIds: ['lib-1', 'lib-2'] });

  nextVisibleLibs = [];
  const d = pendingPut;
  pendingPut = null;
  d.resolve({ allowNsfw: true, showNsfw: true, hiddenLibraryIds: ['lib-1', 'lib-2'] });
  await h.settle();

  assert.equal(h.MA.state.auth.hasHiddenLibraries, true);
  assert.equal(h.MA.state.libraries.length, 0);
  const visibleBox = h.assertNodePresent('#acc-visible-libs');
  assert.match(visibleBox.textContent, /已全部隐藏/);
  assert.ok(h.toastHistory.some((item) => item.text.includes('已隐藏全部已授权书库')));

  // Error rollback restores previous hidden state
  failNextPut = true;
  await h.change(checkboxes[0], true);
  assert.equal(checkboxes[0].checked, false, 'failed PUT must revert checkbox to previous checked=false');
  assert.ok(h.toastHistory.some((item) => item.kind === 'error' && item.text.includes('保存失败')));

  // Clicking "全部显示" clears hiddenLibraryIds and refreshes state.libraries
  nextVisibleLibs = [
    { id: 'lib-1', name: '115 主库' },
    { id: 'lib-2', name: 'WebDAV 仓库' },
  ];
  await h.click(showAllBtn);
  const lastPut = findLastRequest(h, 'PUT', '/admin/api/me/preferences');
  assert.ok(lastPut, 'expected PUT /admin/api/me/preferences on show-all');
  assert.deepEqual(lastPut.body, { hiddenLibraryIds: [] });
  assert.equal(h.MA.state.auth.hasHiddenLibraries, false);
  assert.equal(h.MA.state.libraries.length, 2);
  assert.equal(showAllBtn.disabled, true);
  assert.ok(checkboxes.every((cb) => cb.checked === true));
  assert.ok(h.toastHistory.some((item) => item.text.includes('已设为显示全部已授权书库')));
});

test('/account hides library filter block when user has zero authorized libraries', async (t) => {
  const h = await bootSpaHarness({
    url: '/account',
    auth: {
      claimed: true,
      authenticated: true,
      role: 'user',
      isAdmin: false,
      userId: 'u-2',
      username: 'bob',
      allowNsfw: false,
      showNsfw: false,
      hasHiddenLibraries: false,
      authorizedLibrariesCount: 0,
    },
    onApi(req) {
      if (req.pathname === '/admin/api/me') {
        return {
          user: { id: 'u-2', username: 'bob', role: 'user', allowNsfw: false, showNsfw: false },
          authorizedLibraries: [],
          hiddenLibraryIds: [],
          visibleLibraries: [],
        };
      }
      if (req.pathname === '/admin/api/auth/api-keys') return [];
      if (req.pathname === '/admin/api/bangumi/tracker') return null;
      return undefined;
    },
  });
  t.after(() => h.dispose());

  h.assertNodePresent('#acc-visible-libs');
  h.assertNodeAbsent('#acc-lib-filter-box');
});

test('renderHome and renderLibraries display friendly all-hidden recovery card instead of no-library errors', async (t) => {
  const emptyShelfApi = (req) => {
    if (req.pathname === '/api/v1/libraries') return [];
    if (req.pathname === '/admin/api/bookshelf/continue-reading') return { content: [], totalElements: 0 };
    if (req.pathname === '/api/v1/series') return { content: [], totalElements: 0, totalPages: 0 };
    return undefined;
  };

  // Case 1: regular user with hasHiddenLibraries=true
  const hHidden = await bootSpaHarness({
    url: '/',
    auth: {
      claimed: true,
      authenticated: true,
      role: 'user',
      isAdmin: false,
      userId: 'u-1',
      username: 'alice',
      hasHiddenLibraries: true,
      authorizedLibrariesCount: 2,
    },
    onApi: emptyShelfApi,
  });
  t.after(() => hHidden.dispose());

  const homeLibsHidden = hHidden.assertNodePresent('#home-libs');
  assert.match(homeLibsHidden.textContent, /当前已隐藏全部已授权书库/);
  hHidden.assertNodePresent('#home-libs a[href="/account"]');
  assert.doesNotMatch(homeLibsHidden.textContent, /请联系管理员分配权限/);

  await hHidden.navigateTo('/libraries');
  const pageContentHidden = hHidden.assertNodePresent('#page-content');
  assert.match(pageContentHidden.textContent, /当前已隐藏全部已授权书库/);
  assert.match(pageContentHidden.textContent, /前往账号设置恢复显示/);
  assert.doesNotMatch(pageContentHidden.textContent, /请联系管理员分配权限/);

  // Case 2: zero authorized libraries and none hidden -> original empty guidance remains
  const hNone = await bootSpaHarness({
    url: '/',
    auth: {
      claimed: true,
      authenticated: true,
      role: 'user',
      isAdmin: false,
      userId: 'u-2',
      username: 'bob',
      hasHiddenLibraries: false,
      authorizedLibrariesCount: 0,
    },
    onApi: emptyShelfApi,
  });
  t.after(() => hNone.dispose());

  const homeLibsNone = hNone.assertNodePresent('#home-libs');
  assert.match(homeLibsNone.textContent, /分配书库访问权限/);
  assert.doesNotMatch(homeLibsNone.textContent, /当前已隐藏全部已授权书库/);
});

test('/admin?tab=settings removes show_nsfw checkbox and omits show_nsfw from PUT payload', async (t) => {
  const h = await bootSpaHarness({
    url: '/admin?tab=settings',
    onApi(req) {
      if (req.pathname === '/admin/api/cache') return { entries: {}, seriesThumbnails: {}, bangumiCovers: {} };
      if (req.pathname === '/admin/api/settings' && req.method === 'GET') {
        return {
          show_nsfw: false,
          api_rate_per_second: '5',
          api_rate_burst: '2',
          downurl_ttl_seconds: '1200',
          page_prefetch_count: '6',
          volume_index_prefetch_enabled: 'true',
          volume_index_prefetch_remaining_pages: '4',
          range_block_size: String(1024 * 1024),
          range_cache_max_bytes: String(512 * 1024 * 1024),
          page_cache_max_bytes: String(1024 * 1024 * 1024),
          max_page_size: String(100 * 1024 * 1024),
        };
      }
      if (req.pathname === '/admin/api/settings' && req.method === 'PUT') return { ok: true };
      if (req.pathname === '/admin/api/diagnostics') return { status: {}, events: [] };
      if (req.pathname === '/admin/api/archive-passwords') return { groups: [], totalPasswords: 0, totalBindings: 0 };
      if (req.pathname === '/admin/api/feedback/status') return { available: false };
      if (req.pathname === '/admin/api/retained-records/summary') return { count: 0 };
      return defaultAdminBoilerplate(req);
    },
  });
  t.after(() => h.dispose());

  const form = h.assertNodePresent('#sys-settings-form');
  h.assertNodeAbsent('input[name="show_nsfw"]');
  h.assertNodePresent('#sys-settings-form a[href="/admin?tab=users"]');
  h.assertNodePresent('#sys-settings-form a[href="/account"]');

  attachNamedFormElements(form);
  h.clearLogs();
  await h.submit(form);

  const putReq = findLastRequest(h, 'PUT', '/admin/api/settings');
  assert.ok(putReq, 'expected PUT /admin/api/settings');
  assert.equal(putReq.getHeader('X-FK115-UI'), '1');
  assert.equal(Object.prototype.hasOwnProperty.call(putReq.body, 'show_nsfw'), false);
  assert.equal(putReq.body.api_rate_per_second, '5');
  assert.equal(putReq.body.volume_index_prefetch_enabled, 'true');
});

test('renderHome uses new continue-reading aggregate endpoint with merge_bangumi and renders otherInProgressCount badge', async (t) => {
  const h = await bootSpaHarness({
    url: '/',
    localStorage: { fk115_merge_bangumi: '1' },
    onApi(req) {
      if (req.pathname === '/api/v1/libraries') return [{ id: 'lib-1', name: '主库', providerType: 'local' }];
      if (req.pathname === '/admin/api/bookshelf/continue-reading') {
        return {
          content: [
            {
              groupKey: 'bgm:998',
              mergedByBangumi: true,
              bgmSubjectId: '998',
              otherInProgressCount: 2,
              primary: {
                id: 'b-2',
                seriesId: 's-1',
                seriesTitle: '作品甲',
                name: 'Vol.02.cbz',
                number: 2,
                media: { pagesCount: 100 },
                readProgress: { page: 25, completed: false },
                metadata: { title: 'Vol.02' },
              },
              others: [],
            },
            {
              groupKey: 'series:s-2',
              mergedByBangumi: false,
              otherInProgressCount: 0,
              primary: {
                id: 'b-3',
                seriesId: 's-2',
                seriesTitle: '作品乙',
                name: 'Vol.01.cbz',
                number: 1,
                media: { pagesCount: 50 },
                readProgress: { page: 10, completed: false },
                metadata: { title: 'Vol.01' },
              },
              others: [],
            },
          ],
          totalElements: 2,
        };
      }
      if (req.pathname === '/admin/api/bookshelf/series' || req.pathname === '/api/v1/series') {
        return { content: [], totalElements: 0, totalPages: 0 };
      }
      return undefined;
    },
  });
  t.after(() => h.dispose());

  const crReq = findLastRequest(h, 'GET', '/admin/api/bookshelf/continue-reading');
  assert.ok(crReq, 'expected GET /admin/api/bookshelf/continue-reading');
  assert.equal(crReq.searchParams.get('merge_bangumi'), '1');

  const homeLibs = h.assertNodePresent('#home-libs');
  assert.equal(homeLibs.innerHTML, '');
  h.assertNodeAbsent('#page-content .browse-head');
  h.assertNodeAbsent('#page-content .lib-strip');

  const homeContinue = h.assertNodePresent('#home-continue');
  assert.match(homeContinue.textContent, /另有 2 卷在读/);
  h.assertNodePresent('#home-continue a[href="/series/s-1?versions=1"]');
  // Second item has otherInProgressCount=0 so count only appears once
  assert.equal(homeContinue.textContent.split('卷在读').length - 1, 1);
});

test('renderHistory uses aggregate history API, displays totalBooks, shows sub-source on cross-source merge, and syncs fk115_merge_bangumi toggle', async (t) => {
  const nowSec = Math.floor(Date.parse('2026-12-27T04:00:00.000Z') / 1000);
  const h = await bootSpaHarness({
    url: '/history',
    localStorage: { fk115_merge_bangumi: '1' },
    onApi(req) {
      if (req.pathname === '/api/v1/libraries') {
        return [
          { id: 'lib-1', name: '115 主库', providerType: '115' },
          { id: 'lib-2', name: 'WebDAV 备库', providerType: 'webdav', webdavAccountName: 'NAS' },
        ];
      }
      if (req.pathname === '/admin/api/bookshelf/history') {
        return {
          content: [
            {
              dayKey: '2026-12-27',
              groupKey: 'bgm:1234',
              mergedByBangumi: true,
              bgmSubjectId: '1234',
              seriesTitle: '测试作品A',
              primary: {
                id: 'b-10',
                seriesId: 's-10',
                libraryId: 'lib-1',
                seriesTitle: '测试作品A',
                name: 'Vol.05.cbz',
                number: 5,
                media: { pagesCount: 180 },
                readProgress: { page: 40, completed: false, readDate: nowSec },
              },
              others: [
                {
                  id: 'b-11',
                  seriesId: 's-11',
                  libraryId: 'lib-2',
                  seriesTitle: '测试作品A (单行本)',
                  name: 'Vol.01.cbz',
                  number: 1,
                  media: { pagesCount: 180 },
                  readProgress: { page: 180, completed: true, readDate: nowSec - 600 },
                },
                {
                  id: 'b-09',
                  seriesId: 's-10',
                  libraryId: 'lib-1',
                  seriesTitle: '测试作品A',
                  name: 'Vol.04.cbz',
                  number: 4,
                  media: { pagesCount: 180 },
                  readProgress: { page: 180, completed: true, readDate: nowSec - 1200 },
                },
              ],
            },
          ],
          page: 0,
          size: 30,
          totalElements: 1,
          totalBooks: 42,
          totalPages: 1,
        };
      }
      return undefined;
    },
  });
  t.after(() => h.dispose());

  const histReq1 = findLastRequest(h, 'GET', '/admin/api/bookshelf/history');
  assert.ok(histReq1, 'expected GET /admin/api/bookshelf/history');
  assert.equal(histReq1.searchParams.get('size'), '30');
  assert.ok(histReq1.searchParams.has('tz_offset'));
  assert.equal(histReq1.searchParams.get('merge_bangumi'), '1');

  const heading = h.assertNodePresent('#history-heading');
  assert.match(heading.textContent, /共 42 卷记录/);
  const pageContent = h.assertNodePresent('#page-content');
  assert.match(pageContent.textContent, /当天另有 2 卷/);

  // b-11 from lib-2 shows sub-source badge; b-09 from same series & lib-1 does NOT
  const subSourceBadges = pageContent.querySelectorAll('.history-sub-source');
  assert.equal(subSourceBadges.length, 1);
  assert.match(subSourceBadges[0].textContent, /WebDAV 备库/);
  h.assertNodeAbsent('.history-sub-source[title^="115 主库"]');

  const mergeCb = h.assertNodePresent('#history-merge-bgm');
  assert.equal(mergeCb.checked, true);
  await h.change(mergeCb, false);

  assert.equal(h.localStorage.getItem('fk115_merge_bangumi'), '0');
  const histReq2 = findLastRequest(h, 'GET', '/admin/api/bookshelf/history');
  assert.ok(histReq2);
  assert.equal(histReq2.searchParams.get('merge_bangumi'), '0');
});

test('route() clears stale DOM, libraries, taxonomies, and displayPrefs immediately on user switch before ensureDisplayPrefs resolves', async (t) => {
  let activeAuth = {
    claimed: true,
    authenticated: true,
    role: 'user',
    isAdmin: false,
    userId: 'u-old',
    username: 'olduser',
  };
  let seenDuringEnsure = null;
  let newUserPrefsDeferred = null;

  const h = await bootSpaHarness({
    url: '/',
    auth: activeAuth,
    onApi(req) {
      if (req.pathname === '/admin/api/auth/status') return activeAuth;
      if (req.pathname === '/api/v1/libraries') return [{ id: 'lib-old', name: 'Old Lib', providerType: 'local' }];
      if (req.pathname === '/api/v1/client-settings/user/list') {
        if (req.getHeader('X-FK115-User-Id') === 'u-old') {
          return { 'webui.home.continueSize': { value: '18' } };
        }
        if (req.getHeader('X-FK115-User-Id') === 'u-new') {
          seenDuringEnsure = {
            appHtml: h.document.getElementById('app').innerHTML,
            librariesLen: h.MA.state.libraries.length,
            taxonomiesLoaded: h.MA.state.taxonomies.loaded,
            homeContinueSizeBeforeResolve: h.MA.core.displayPref('homeContinueSize'),
          };
          return newUserPrefsDeferred.promise;
        }
      }
      if (req.pathname === '/admin/api/bookshelf/continue-reading') return { content: [], totalElements: 0 };
      if (req.pathname === '/api/v1/series') return { content: [], totalElements: 0, totalPages: 0 };
      return undefined;
    },
  });
  t.after(() => h.dispose());

  // Seed user-specific DOM & state for u-old
  assert.equal(h.MA.core.displayPref('homeContinueSize'), 18);
  assert.equal(h.MA.state.libraries.length, 1);
  h.MA.state.taxonomies.loaded = true;
  const appEl = h.assertNodePresent('#app');
  appEl.innerHTML = '<div id="old-user-banner">old secret shelf</div>';

  // Switch active user to u-new and trigger route({ reuseAuth: false })
  activeAuth = {
    claimed: true,
    authenticated: true,
    role: 'user',
    isAdmin: false,
    userId: 'u-new',
    username: 'newuser',
  };
  newUserPrefsDeferred = createDeferred();
  const routePromise = h.MA.core.route({ reuseAuth: false });
  await h.settle();

  // Verify stale DOM/state/displayPrefs were already wiped BEFORE client-settings resolved
  assert.deepEqual(seenDuringEnsure, {
    appHtml: '',
    librariesLen: 0,
    taxonomiesLoaded: false,
    homeContinueSizeBeforeResolve: h.MA.core.DISPLAY_PREFS.homeContinueSize.def,
  });
  h.assertNodeAbsent('#old-user-banner');

  newUserPrefsDeferred.resolve({});
  await routePromise;
  await h.settle();
  h.assertNodePresent('#home-continue');
});

test('route() preserves #app DOM, libraries, and displayPrefs when same userId reloads route', async (t) => {
  const auth = {
    claimed: true,
    authenticated: true,
    role: 'user',
    isAdmin: false,
    userId: 'u-1',
    username: 'alice',
  };
  let collectionsDeferred = null;
  let seenAppHtmlBeforeRender = null;

  const h = await bootSpaHarness({
    url: '/collections',
    auth,
    onApi(req) {
      if (req.pathname === '/admin/api/auth/status') return auth;
      if (req.pathname === '/api/v1/libraries') return [{ id: 'lib-1', name: 'Main Lib', providerType: 'local' }];
      if (req.pathname === '/api/v1/collections') {
        if (collectionsDeferred) {
          seenAppHtmlBeforeRender = h.document.getElementById('app').innerHTML;
          return collectionsDeferred.promise;
        }
        return { content: [], totalElements: 0, totalPages: 0 };
      }
      return undefined;
    },
  });
  t.after(() => h.dispose());

  h.MA.state.libraries = [{ id: 'lib-1', name: 'Main Lib', providerType: 'local' }];
  const appEl = h.assertNodePresent('#app');
  appEl.innerHTML = '<div id="keep-marker">existing</div>';
  const protoDesc = Object.getOwnPropertyDescriptor(Object.getPrototypeOf(appEl), 'innerHTML');
  const innerHtmlWrites = [];
  Object.defineProperty(appEl, 'innerHTML', {
    configurable: true,
    get() { return protoDesc.get.call(this); },
    set(val) {
      innerHtmlWrites.push(String(val));
      return protoDesc.set.call(this, val);
    },
  });
  h.clearLogs();

  // Verify auth reload with identical userId NEVER blanks #app.innerHTML = '',
  // keeps state.libraries intact, and does NOT re-fetch client-settings.
  collectionsDeferred = createDeferred();
  const routePromise = h.MA.core.route({ reuseAuth: false });
  await h.settle();

  assert.equal(innerHtmlWrites.includes(''), false, 'same-user route() must NOT blank #app.innerHTML');
  assert.equal(h.MA.state.libraries.length, 1);
  assert.equal(countRequests(h, 'GET', '/api/v1/client-settings/user/list'), 0);
  assert.equal(h.MA.state.displayPrefsUserId, 'u-1');
  assert.ok(typeof seenAppHtmlBeforeRender === 'string' && seenAppHtmlBeforeRender.length > 0);

  collectionsDeferred.resolve({ content: [], totalElements: 0, totalPages: 0 });
  await routePromise;
  await h.settle();
});

// ---------------------------------------------------------------------------
// 2. Libraries Browse, Sort, Advanced Filters & 3-Tier Card Size
// ---------------------------------------------------------------------------

test('P1-C4: libraries browse lazily loads & caches state.taxonomies/state.libraries and resize preserves #filter-form without blurring input', async (t) => {
  const h = await bootSpaHarness({
    url: '/libraries',
    innerWidth: 1350,
    innerHeight: 900,
    auth: {
      claimed: true,
      authenticated: true,
      role: 'user',
      isAdmin: false,
      userId: 'u1',
      username: 'reader1',
      showNsfw: false,
      authorizedLibrariesCount: 1,
      hasHiddenLibraries: false,
    },
    onApi(req) {
      if (req.pathname === '/api/v1/libraries') return [{ id: 'lib1', name: '主库', providerType: 'local' }];
      if (req.pathname === '/admin/api/bookshelf/genres') {
        return { items: [{ name: '科幻', count: 12 }, { name: '冒险', count: 5 }], totalUnique: 2, truncated: false };
      }
      if (req.pathname === '/admin/api/bookshelf/tags') {
        return { items: [{ name: '经典', count: 9 }], totalUnique: 1, truncated: false };
      }
      if (req.pathname === '/api/v1/publishers') return ['讲谈社'];
      if (req.pathname === '/api/v1/series') {
        return { content: [{ id: 's1', name: '作品 1' }], totalElements: 50, totalPages: 2 };
      }
      return undefined;
    },
  });
  t.after(() => h.dispose());

  // 1. First render with collapsed advanced panel & no URL taxonomy params -> ZERO taxonomy fetches
  assert.equal(countRequests(h, 'GET', '/api/v1/libraries'), 1);
  assert.equal(countRequests(h, 'GET', '/api/v1/publishers'), 0, 'publishers must be deferred while advanced panel is collapsed');
  assert.equal(countRequests(h, 'GET', '/admin/api/bookshelf/genres'), 0);
  assert.equal(countRequests(h, 'GET', '/admin/api/bookshelf/tags'), 0);

  // 2. Expanding #f-adv-toggle fetches /api/v1/publishers ONCE and stores in state.taxonomies
  await h.click('#f-adv-toggle');
  assert.equal(countRequests(h, 'GET', '/api/v1/publishers'), 1);
  assert.equal(h.MA.state.taxonomies.loaded, true);
  assert.deepEqual(h.MA.state.taxonomies.publishers, ['讲谈社']);

  // 3. Turning to page 1 reuses BOTH state.libraries AND state.taxonomies (0 redundant requests)
  await h.navigateTo('/libraries?page=1');
  assert.equal(countRequests(h, 'GET', '/api/v1/libraries'), 1, 'libraries must be reused from cache');
  assert.equal(countRequests(h, 'GET', '/api/v1/publishers'), 1, 'publishers must be reused from state.taxonomies');
  const pubSelect = h.assertNodePresent('#f-pub');
  assert.match(pubSelect.innerHTML, /讲谈社/);

  // 4. Resize silent refresh updates #shelf-results-region WITHOUT recreating #filter-form or blurring #f-q
  const pageContent = h.assertNodePresent('#page-content');
  const libraryCards = h.assertNodePresent('#library-cards');
  pageContent.clientWidth = 1286;
  libraryCards.clientWidth = 1286;
  // Sync once to 1286px (7 cols -> 35/page), then resize to 1100px (6 cols -> 36/page)
  h.window.dispatchEvent(new DomEvent('resize', { bubbles: false }));
  await h.advanceTime(250);

  const formBeforeResize = h.assertNodePresent('#filter-form');
  const searchInput = h.assertNodePresent('#f-q');
  searchInput.value = '正在输入的关键词';
  searchInput.focus();
  assert.equal(h.document.activeElement, searchInput);

  const seriesCallsBeforeResize = countRequests(h, 'GET', '/api/v1/series');
  pageContent.clientWidth = 1100;
  h.assertNodePresent('#library-cards').clientWidth = 1100;
  h.window.dispatchEvent(new DomEvent('resize', { bubbles: false }));
  // Before 200ms debounce expires, no resize refresh yet
  await h.advanceTime(150);
  assert.equal(countRequests(h, 'GET', '/api/v1/series'), seriesCallsBeforeResize);
  // Past 200ms debounce, silent refresh runs with updated page size
  await h.advanceTime(80);
  assert.equal(countRequests(h, 'GET', '/api/v1/series'), seriesCallsBeforeResize + 1);
  assert.equal(h.assertNodePresent('#filter-form'), formBeforeResize, 'resize must preserve exact #filter-form node');
  assert.equal(h.assertNodePresent('#f-q').value, '正在输入的关键词', 'unsaved search draft must survive resize');
  assert.equal(h.document.activeElement, searchInput, 'resize must not blur focused search input');

  // 5. Bumping coverVer invalidates both libraries & taxonomies caches on next navigation
  h.MA.shelf.bumpCoverVersion();
  await h.navigateTo('/libraries?publisher=%E8%AE%B2%E8%B0%88%E7%A4%BE');
  assert.equal(countRequests(h, 'GET', '/api/v1/libraries'), 2, 'coverVer change invalidates libraries cache');
  assert.equal(countRequests(h, 'GET', '/api/v1/publishers'), 2, 'coverVer change invalidates taxonomies cache');
});

test('W2B #9: bookshelf sort dropdown exposes 标题 Z-A (metadata.titleSort,desc) right after 标题 A-Z', async (t) => {
  const h = await bootSpaHarness({
    url: '/libraries?sort=metadata.titleSort,desc',
    onApi(req) {
      if (req.pathname === '/api/v1/libraries') return [{ id: 'lib1', name: '主库', providerType: 'local' }];
      if (req.pathname === '/api/v1/series') {
        return { content: [{ id: 's1', name: 'Z作品' }], totalElements: 1, totalPages: 1 };
      }
      return undefined;
    },
  });
  t.after(() => h.dispose());

  const sortSelect = h.assertNodePresent('#f-sort');
  const opts = sortSelect.options.map((o) => ({ value: o.value, text: o.textContent.trim() }));
  const idxAsc = opts.findIndex((o) => o.value === 'metadata.titleSort,asc');
  const idxDesc = opts.findIndex((o) => o.value === 'metadata.titleSort,desc');
  assert.ok(idxAsc >= 0, 'expected metadata.titleSort,asc option');
  assert.equal(idxDesc, idxAsc + 1, '标题 Z-A must immediately follow 标题 A-Z in #f-sort');
  assert.equal(opts[idxDesc].text, '标题 Z-A');
  assert.equal(sortSelect.value, 'metadata.titleSort,desc');

  const seriesReq = findLastRequest(h, 'GET', '/api/v1/series');
  assert.ok(seriesReq, 'expected GET /api/v1/series');
  assert.equal(seriesReq.searchParams.get('sort'), 'metadata.titleSort,desc');

  await h.change(sortSelect, 'metadata.titleSort,asc');
  assert.match(h.window.location.search, /sort=metadata\.titleSort%2Casc/);
  await h.change(h.assertNodePresent('#f-sort'), 'metadata.titleSort,desc');
  assert.match(h.window.location.search, /sort=metadata\.titleSort%2Cdesc/);
});

test('W2B #20: shelfExpandAdvanced uses per-pref toast and expands only on wide screens (>780px) with strict === true', async (t) => {
  // 1. Account toggles emit dedicated toast messages (no infinite-scroll toast leak)
  const hAcc = await bootSpaHarness({
    url: '/account',
    onApi(req) {
      if (req.pathname === '/admin/api/me') {
        return { user: { id: 'u-admin', username: 'admin', role: 'admin' }, authorizedLibraries: [], visibleLibraries: [] };
      }
      if (req.pathname === '/admin/api/auth/api-keys') return [];
      if (req.pathname === '/admin/api/bangumi/tracker') return null;
      if (req.pathname === '/api/v1/client-settings/user' && req.method === 'PATCH') return { ok: true };
      return undefined;
    },
  });
  t.after(() => hAcc.dispose());

  const advToggle = hAcc.assertNodePresent('#disp-pref-shelfExpandAdvanced');
  const infToggle = hAcc.assertNodePresent('#disp-pref-shelfInfiniteScroll');

  await hAcc.change(advToggle, true);
  assert.match(hAcc.toastHistory.at(-1).text, /高级筛选/);
  assert.doesNotMatch(hAcc.toastHistory.at(-1).text, /无限滚动|分页浏览/);
  const advPatch = findLastRequest(hAcc, 'PATCH', '/api/v1/client-settings/user');
  assert.ok(advPatch);
  assert.deepEqual(advPatch.body, { 'webui.shelf.expandAdvanced': { value: '1' } });

  await hAcc.change(advToggle, false);
  assert.match(hAcc.toastHistory.at(-1).text, /高级筛选/);
  assert.doesNotMatch(hAcc.toastHistory.at(-1).text, /无限滚动|分页浏览/);

  await hAcc.change(infToggle, true);
  assert.equal(hAcc.toastHistory.at(-1).text, '已开启无限滚动浏览');

  // 2. Remote client-settings sync on /libraries changing shelfExpandAdvanced triggers re-route & auto-expand
  const settingsDeferred = createDeferred();
  const hSync = await bootSpaHarness({
    url: '/libraries',
    innerWidth: 1280,
    onApi(req) {
      if (req.pathname === '/api/v1/client-settings/user/list') return settingsDeferred.promise;
      if (req.pathname === '/api/v1/libraries') return [{ id: 'lib1', name: '主库', providerType: 'local' }];
      if (req.pathname === '/api/v1/publishers') return ['讲谈社'];
      if (req.pathname === '/api/v1/series') return { content: [{ id: 's1', name: '作品1' }], totalElements: 1, totalPages: 1 };
      return undefined;
    },
  });
  t.after(() => hSync.dispose());

  assert.equal(hSync.assertNodePresent('#filter-advanced-panel').hidden, true);
  settingsDeferred.resolve({ 'webui.shelf.expandAdvanced': { value: '1' } });
  await hSync.settle();
  assert.equal(hSync.MA.core.displayPref('shelfExpandAdvanced'), true);
  assert.equal(hSync.assertNodePresent('#filter-advanced-panel').hidden, false);
  assert.equal(hSync.assertNodePresent('#f-adv-toggle').getAttribute('aria-expanded'), 'true');

  // 3. renderLibraries behavior across default/wide/narrow/non-boolean value ('36')
  const runShelfCase = async ({ serverPrefVal, innerWidth }) => {
    const hs = await bootSpaHarness({
      url: '/libraries',
      innerWidth,
      onApi(req) {
        if (req.pathname === '/api/v1/client-settings/user/list') {
          return serverPrefVal !== undefined ? { 'webui.shelf.expandAdvanced': { value: String(serverPrefVal) } } : {};
        }
        if (req.pathname === '/api/v1/libraries') return [{ id: 'lib1', name: '主库', providerType: 'local' }];
        if (req.pathname === '/api/v1/publishers') return ['讲谈社'];
        if (req.pathname === '/admin/api/bookshelf/genres') return { items: [{ name: '科幻', count: 1 }], totalUnique: 1, truncated: false };
        if (req.pathname === '/admin/api/bookshelf/tags') return { items: [{ name: '经典', count: 1 }], totalUnique: 1, truncated: false };
        if (req.pathname === '/api/v1/series') return { content: [{ id: 's1', name: '作品1' }], totalElements: 1, totalPages: 1 };
        return undefined;
      },
    });
    t.after(() => hs.dispose());
    const taxCalls = hs.requests.filter((r) => (
      r.pathname === '/api/v1/publishers'
      || r.pathname === '/admin/api/bookshelf/genres'
      || r.pathname === '/admin/api/bookshelf/tags'
    )).length;
    return {
      panelHidden: hs.assertNodePresent('#filter-advanced-panel').hidden,
      ariaExpanded: hs.assertNodePresent('#f-adv-toggle').getAttribute('aria-expanded'),
      taxCalls,
    };
  };

  // Default false on desktop -> collapsed & 0 taxonomy calls
  const defDesktop = await runShelfCase({ serverPrefVal: '0', innerWidth: 1280 });
  assert.equal(defDesktop.panelHidden, true);
  assert.equal(defDesktop.ariaExpanded, 'false');
  assert.equal(defDesktop.taxCalls, 0);

  // Enabled true on wide screen (>780px) -> auto-expanded & 1 publisher call (genres/tags remain lazy)
  const onDesktop = await runShelfCase({ serverPrefVal: '1', innerWidth: 1280 });
  assert.equal(onDesktop.panelHidden, false);
  assert.equal(onDesktop.ariaExpanded, 'true');
  assert.equal(onDesktop.taxCalls, 1);

  // Enabled true on narrow screen (<=780px) -> collapsed & 0 taxonomy calls
  for (const narrowWidth of [780, 390]) {
    const onNarrow = await runShelfCase({ serverPrefVal: '1', innerWidth: narrowWidth });
    assert.equal(onNarrow.panelHidden, true, `width ${narrowWidth} must stay collapsed`);
    assert.equal(onNarrow.ariaExpanded, 'false');
    assert.equal(onNarrow.taxCalls, 0);
  }

  // Non-boolean truthy value ('36') -> rejected -> collapsed & 0 taxonomy calls
  const nonBool = await runShelfCase({ serverPrefVal: '36', innerWidth: 1280 });
  assert.equal(nonBool.panelHidden, true);
  assert.equal(nonBool.taxCalls, 0);
});

test('W2B #21: 3-tier card size persists in localStorage, drives pageGridColumns/homePosterFetchSize, and updates shelf inline', async (t) => {
  // 1. Account card size control saves only to localStorage (zero server PATCH)
  const hAcc = await bootSpaHarness({
    url: '/account',
    localStorage: { fk115_card_size: 'invalid-val' },
    clearBootLogs: true,
    onApi(req) {
      if (req.pathname === '/admin/api/me') {
        return { user: { id: 'u-admin', username: 'admin', role: 'admin' }, authorizedLibraries: [], visibleLibraries: [] };
      }
      if (req.pathname === '/admin/api/auth/api-keys') return [];
      if (req.pathname === '/admin/api/bangumi/tracker') return null;
      return undefined;
    },
  });
  t.after(() => hAcc.dispose());

  assert.equal(hAcc.MA.core.getCardSize(), 'standard');
  const accCardSelect = hAcc.assertNodePresent('#disp-pref-cardSize');
  assert.equal(accCardSelect.value, 'standard');

  await hAcc.change(accCardSelect, 'compact');
  assert.equal(hAcc.localStorage.getItem('fk115_card_size'), 'compact');
  assert.equal(hAcc.document.documentElement.dataset.cardSize, 'compact');
  assert.equal(hAcc.requests.length, 0, 'card size must remain local-only without server PATCH');

  await hAcc.change(accCardSelect, 'large');
  assert.equal(hAcc.localStorage.getItem('fk115_card_size'), 'large');
  assert.equal(hAcc.document.documentElement.dataset.cardSize, 'large');

  await hAcc.change(accCardSelect, 'standard');
  assert.equal(hAcc.localStorage.getItem('fk115_card_size'), 'standard');
  assert.equal(hAcc.document.documentElement.dataset.cardSize, undefined, 'standard size must remove data-card-size');
  assert.equal(hAcc.requests.length, 0);

  // 2. Verify homePosterFetchSize via real Home requests after server prefs settle
  for (const [prefUpdated, expectedFetchSize] of [[0, null], [4, '14'], [12, '22'], [18, '28'], [36, '46']]) {
    const hHome = await bootSpaHarness({
      url: '/',
      clearBootLogs: true,
      onApi(req) {
        if (req.pathname === '/api/v1/client-settings/user/list') {
          return {
            'webui.home.continueSize': { value: '0' },
            'webui.home.updatedSize': { value: String(prefUpdated) },
            'webui.home.addedSize': { value: '0' },
          };
        }
        if (req.pathname === '/api/v1/libraries') return [{ id: 'lib1', name: '主库', providerType: 'local' }];
        if (req.pathname === '/api/v1/series') return { content: [{ id: 's1', name: '作品1' }], totalElements: 1, totalPages: 1 };
        return undefined;
      },
    });
    t.after(() => hHome.dispose());
    await hHome.navigateTo('/');
    const updatedReq = findLastRequest(hHome, 'GET', (r) => r.pathname === '/api/v1/series' && r.searchParams.get('sort') === 'lastModifiedDate,desc');
    if (expectedFetchSize === null) {
      assert.equal(updatedReq, null, 'homeUpdatedSize=0 must issue 0 recent-updated requests');
    } else {
      assert.ok(updatedReq, `expected recent-updated request for homeUpdatedSize=${prefUpdated}`);
      assert.equal(updatedReq.searchParams.get('size'), expectedFetchSize);
    }
  }

  // 3. pageGridColumns across all 3 card sizes + desktop/mobile AND bookshelf inline #f-card-size switch
  const hShelf = await bootSpaHarness({
    url: '/libraries',
    innerWidth: 1440,
    innerHeight: 900,
    onApi(req) {
      if (req.pathname === '/api/v1/libraries') return [{ id: 'lib1', name: '主库', providerType: 'local' }];
      if (req.pathname === '/api/v1/series') {
        return { content: [{ id: 's1', name: '作品1' }], totalElements: 100, totalPages: 3 };
      }
      return undefined;
    },
  });
  t.after(() => hShelf.dispose());

  hShelf.MA.core.setCardSize('compact', { silent: true });
  hShelf.window.innerWidth = 1440;
  assert.equal(hShelf.MA.shelf.pageGridColumns({ className: 'poster-grid', clientWidth: 1404 }), 9);
  hShelf.window.innerWidth = 360;
  assert.equal(hShelf.MA.shelf.pageGridColumns({ className: 'poster-grid', clientWidth: 336 }), 3);

  hShelf.MA.core.setCardSize('standard', { silent: true });
  hShelf.window.innerWidth = 1440;
  assert.equal(hShelf.MA.shelf.pageGridColumns({ className: 'poster-grid', clientWidth: 1404 }), 7);
  hShelf.window.innerWidth = 360;
  assert.equal(hShelf.MA.shelf.pageGridColumns({ className: 'poster-grid', clientWidth: 336 }), 2);

  hShelf.MA.core.setCardSize('large', { silent: true });
  hShelf.window.innerWidth = 1440;
  assert.equal(hShelf.MA.shelf.pageGridColumns({ className: 'poster-grid', clientWidth: 1404 }), 6);
  hShelf.window.innerWidth = 390;
  assert.equal(hShelf.MA.shelf.pageGridColumns({ className: 'poster-grid', clientWidth: 366 }), 2);

  // Sync shelf to 1440px / 1404px at standard (7 cols -> 35/page), then test inline #f-card-size switching
  hShelf.MA.core.setCardSize('standard', { silent: true });
  hShelf.window.innerWidth = 1440;
  hShelf.assertNodePresent('#page-content').clientWidth = 1440;
  hShelf.assertNodePresent('#library-cards').clientWidth = 1404;
  await hShelf.MA.shelf.renderLibraries('', { silent: true, resize: true });
  await hShelf.settle();
  assert.equal(findLastRequest(hShelf, 'GET', '/api/v1/series').searchParams.get('size'), '35');

  const formBeforeSwitch = hShelf.assertNodePresent('#filter-form');
  const shelfSizeSelect = hShelf.assertNodePresent('#f-card-size');
  await hShelf.change(shelfSizeSelect, 'compact');
  assert.equal(hShelf.document.documentElement.dataset.cardSize, 'compact');
  assert.equal(hShelf.localStorage.getItem('fk115_card_size'), 'compact');
  assert.equal(findLastRequest(hShelf, 'GET', '/api/v1/series').searchParams.get('size'), '36'); // round(36/9)*9 = 36
  assert.equal(hShelf.assertNodePresent('#filter-form'), formBeforeSwitch, 'inline card size switch must preserve #filter-form');

  // Second consecutive inline switch to large on 1200px container (5 cols -> round(36/5)*5 = 35)
  hShelf.assertNodePresent('#library-cards').clientWidth = 1200;
  await hShelf.change(shelfSizeSelect, 'large');
  assert.equal(hShelf.document.documentElement.dataset.cardSize, 'large');
  assert.equal(findLastRequest(hShelf, 'GET', '/api/v1/series').searchParams.get('size'), '35');
  assert.equal(hShelf.assertNodePresent('#filter-form'), formBeforeSwitch, 'second consecutive inline switch must still preserve #filter-form');
});

// ---------------------------------------------------------------------------
// 3. Admin Overview, Chain Rematch Alerts & AI Agent Copy Prompt
// ---------------------------------------------------------------------------

test('v4.2 Item 10 & 11: hidden libraries are excluded from chain rematch alerts, dismiss buttons call POST /admin/api/metadata/chain-reminder/dismiss, and overview/agent copy promote Official Feedback Center', async (t) => {
  let libsPayload = [
    { id: 'lib-visible', name: '可见书库', providerType: 'local', rootPath: '/manga', enabled: true, metadataChainNeedsRematch: true },
    { id: 'lib-hidden', name: '隐藏书库', providerType: 'local', rootPath: '/hidden', enabled: false, metadataChainNeedsRematch: true },
  ];

  const h = await bootSpaHarness({
    url: '/admin?tab=overview',
    onApi(req) {
      if (req.pathname === '/admin/api/status') {
        return { version: 'v4.2.0', dataDir: '/data', libraries: 2, series: 10, books: 50, mihonAddresses: ['http://127.0.0.1:25600'] };
      }
      if (req.pathname === '/admin/api/libraries') return libsPayload.map((l) => ({ ...l }));
      if (req.pathname === '/admin/api/metadata/chain-reminder/dismiss' && req.method === 'POST') {
        const lid = req.body && req.body.libraryId;
        libsPayload = libsPayload.map((l) => (!lid || l.id === lid ? { ...l, metadataChainNeedsRematch: false } : l));
        return { dismissed: true, libraryId: lid || '' };
      }
      if (req.pathname === '/admin/api/bangumi/status') {
        return { totalSeries: 10, matchedCount: 6, pendingCount: 1, unmatchedCount: 3, archive: { ready: true, subjectCount: 1000 }, tracker: {} };
      }
      if (req.pathname === '/admin/api/metadata/repos') return { repos: [] };
      if (req.pathname === '/admin/api/metadata/overview') {
        return { sources: [], libraryChains: {}, chainCandidates: [], archive: { ready: true } };
      }
      return defaultAdminBoilerplate(req);
    },
  });
  t.after(() => h.dispose());

  // 1. Overview feedback card upgrades primary CTA to built-in one-click feedback & official portal
  const feedbackCard = h.assertNodePresent('#admin-overview-feedback-card');
  const bugBtn = h.assertNodePresent('#admin-overview-feedback-card a[href="/admin?tab=settings#diagnostics"]');
  assert.match(bugBtn.textContent, /一键反馈 Bug（附脱敏日志与截图）/);
  const portalLink = h.assertNodePresent('#admin-overview-feedback-card a[href="https://malpha.cc/feedback"]');
  assert.match(portalLink.textContent, /官方反馈中心 ↗/);
  assert.match(feedbackCard.textContent, /提交功能需求（GitHub）↗/);

  // 2. Libraries view excludes hidden lib from rematchLibsCount & badge
  await h.navigateTo('/admin?tab=libraries');
  const tabBody = h.assertNodePresent('#admin-tab-body');
  assert.match(tabBody.textContent, /有 1 个书库的顺延链已变更/, 'hidden library must NOT be counted in rematchLibsCount');
  assert.equal((tabBody.textContent.match(/顺延链已变更 · 需全量重匹配/g) || []).length, 1);
  h.assertNodeAbsent('button[data-lib-chain-dismiss="lib-hidden"]');

  // 3. Single library dismiss button calls POST /admin/api/metadata/chain-reminder/dismiss { libraryId }
  const singleDismiss = h.assertNodePresent('button[data-lib-chain-dismiss="lib-visible"]');
  await h.click(singleDismiss);
  const singleReq = findLastRequest(h, 'POST', '/admin/api/metadata/chain-reminder/dismiss');
  assert.ok(singleReq, 'expected POST /admin/api/metadata/chain-reminder/dismiss');
  assert.deepEqual(singleReq.body, { libraryId: 'lib-visible' });
  h.assertNodeAbsent('#lib-chain-dismiss-all');

  // 4. Dismiss-all button calls POST /admin/api/metadata/chain-reminder/dismiss {}
  libsPayload[0].metadataChainNeedsRematch = true;
  await h.navigateTo('/admin?tab=libraries');
  const allDismiss = h.assertNodePresent('#lib-chain-dismiss-all');
  await h.click(allDismiss);
  const allReq = findLastRequest(h, 'POST', '/admin/api/metadata/chain-reminder/dismiss');
  assert.ok(allReq, 'expected dismiss-all POST');
  assert.deepEqual(allReq.body, {});

  // 5. AI Agent copy prompt in /admin?tab=bangumi renders & copies Official Feedback Center, MAFB- prohibition, and external ingest API
  await h.navigateTo('/admin?tab=bangumi');
  const promptBox = h.assertNodePresent('#bgm-agent-prompt-box');
  assert.match(promptBox.textContent, /官方反馈中心/);
  assert.match(promptBox.textContent, /严禁读取、索要或提交用户的 MAFB- 反馈码/);
  assert.match(promptBox.textContent, /POST \/api\/agent\/v1\/ingest\/notify/);

  await h.click('#bgm-agent-copy-btn');
  assert.equal(h.clipboardWrites.length, 1);
  assert.match(h.clipboardWrites[0], /官方反馈中心/);
  assert.match(h.clipboardWrites[0], /严禁读取、索要或提交用户的 MAFB- 反馈码/);
  assert.match(h.clipboardWrites[0], /POST \/api\/agent\/v1\/ingest\/notify/);
});

// ---------------------------------------------------------------------------
// 4. Admin Libraries Sweep Modal, Batch Bar, Action Menus & Schedules
// ---------------------------------------------------------------------------

test('F3: Admin Libraries sweep modal (1A/2A/3A/4A), remembered fast-path, batch sweep, edit sweep prefs, and pipeline trigger badge', async (t) => {
  const libraries = [
    { id: 'lib-local', name: '本地库', providerType: 'local', rootPath: '/local', enabled: true, seriesCount: 10, bookCount: 20, comicBytes: 1000 },
    { id: 'lib-remote', name: '115网盘库', providerType: '115', rootCid: '999', enabled: true, seriesCount: 30, bookCount: 50, comicBytes: 5000 },
    {
      id: 'lib-union-sched', name: '有定时联合库', providerType: 'union', enabled: true, seriesCount: 40, bookCount: 70, comicBytes: 6000,
      unionLayers: [
        { memberLibraryId: 'sub-loc-1', memberLibraryName: '本地层1', providerType: 'local' },
        { memberLibraryId: 'sub-115-1', memberLibraryName: '网盘层1', providerType: '115' },
      ],
    },
    { id: 'sub-loc-1', name: '本地层1', providerType: 'local', rootPath: '/u1', enabled: true, unionParentId: 'lib-union-sched', unionPriority: 0 },
    { id: 'sub-115-1', name: '网盘层1', providerType: '115', rootCid: '101', enabled: true, unionParentId: 'lib-union-sched', unionPriority: 1 },
    {
      id: 'lib-union-fresh', name: '无定时联合库', providerType: 'union', enabled: true, seriesCount: 12, bookCount: 24, comicBytes: 2000,
      unionLayers: [
        { memberLibraryId: 'sub-loc-2', memberLibraryName: '本地层2', providerType: 'local' },
        { memberLibraryId: 'sub-wd-2', memberLibraryName: 'WebDAV层2', providerType: 'webdav', webdavAccountName: 'NAS' },
      ],
    },
    { id: 'sub-loc-2', name: '本地层2', providerType: 'local', rootPath: '/u2', enabled: true, unionParentId: 'lib-union-fresh', unionPriority: 0 },
    { id: 'sub-wd-2', name: 'WebDAV层2', providerType: 'webdav', webdavAccountName: 'NAS', rootPath: '/wd', enabled: true, unionParentId: 'lib-union-fresh', unionPriority: 1 },
  ];

  const schedules = {
    'lib-union-sched': { libraryId: 'lib-union-sched', enabled: true, frequency: 'daily', timeOfDay: '03:00', scanMemberLibraryIds: ['sub-115-1'], autoBangumi: true, autoCoverLimit: 0 },
  };
  const sweepPrefs = {};

  const h = await bootSpaHarness({
    url: '/admin?tab=libraries',
    onApi(req) {
      if (req.pathname === '/admin/api/libraries' && req.method === 'GET') return libraries.map((l) => ({ ...l }));
      if (req.pathname === '/admin/api/schedules') return { timezone: 'Asia/Shanghai', schedules };
      if (req.pathname === '/admin/api/sweep-prefs') return { prefs: JSON.parse(JSON.stringify(sweepPrefs)) };
      if (req.pathname === '/admin/api/localfs/probe' && req.method === 'POST') {
        return { kind: 'local_native', fsType: 'ext4', watchSupported: true };
      }
      if (req.pathname === '/admin/api/libraries/sweep' && req.method === 'POST') {
        const b = req.body || {};
        if (b.remember) {
          for (const lid of b.libraryIds || []) {
            const ov = (b.overrides && b.overrides[lid]) || b.defaultOptions || {};
            sweepPrefs[lid] = {
              libraryId: lid,
              remembered: true,
              extractLocalCover: Boolean(ov.extractLocalCover),
              extractRemoteCover: Boolean(ov.extractRemoteCover),
              remoteCoverLimit: Number(ov.remoteCoverLimit) || 5,
              scanMemberLibraryIds: Array.isArray(ov.scanMemberLibraryIds) ? ov.scanMemberLibraryIds.slice() : [],
            };
          }
        }
        return { started: (b.libraryIds || []).length, alreadyQueued: 0, failed: 0, runIds: ['pl_1'], prefs: JSON.parse(JSON.stringify(sweepPrefs)) };
      }
      if (req.pathname.endsWith('/sweep-pref') && req.method === 'PUT') {
        const lid = decodeURIComponent(req.pathname.split('/')[4]);
        sweepPrefs[lid] = { libraryId: lid, ...req.body };
        return sweepPrefs[lid];
      }
      if (req.pathname.startsWith('/admin/api/libraries/') && req.method === 'PUT') return { ok: true };
      if (req.pathname === '/admin/api/pipelines') {
        return [
          { id: 'pl_sw', libraryId: 'lib-local', libraryName: '本地库', providerType: 'local', triggerType: 'sweep', stage: 'done', status: 'success', summary: '扫库完成' },
        ];
      }
      return defaultAdminBoilerplate(req);
    },
  });
  t.after(() => h.dispose());

  // 1. Top batch bar has disabled 扫库 (0) and 单独操作 ▾ action-menu trigger initially
  const batchSweep = h.assertNodePresent('#lib-batch-sweep');
  const standaloneBtn = h.assertNodePresent('#lib-batch-standalone-btn');
  assert.equal(batchSweep.disabled, true);
  assert.equal(batchSweep.textContent, '扫库 (0)');
  assert.equal(standaloneBtn.classList.contains('action-menu-trigger'), true);
  assert.equal(standaloneBtn.disabled, true);
  assert.match(h.assertNodePresent('#lib-batch-hint').textContent, /单独操作 ▾/);

  // 2. Pure local library sweep (4A): shows ONLY local cover option, remember=true saves & skips modal next time
  await h.click('button[data-lib-sweep="lib-local"]');
  assert.equal(h.assertNodePresent('#modal-root .modal-head h3').textContent, '扫库选项 · 本地库');
  h.assertNodePresent('#sweep-local', 'local library must show local cover option');
  h.assertNodeAbsent('#sweep-remote', 'pure local library must NOT show remote cover option (4A)');

  await h.change('#sweep-local', true);
  await h.change('#sweep-remember', true);
  h.clearLogs();
  await h.click('#sweep-start-btn');

  const localSweepReq = findLastRequest(h, 'POST', '/admin/api/libraries/sweep');
  assert.ok(localSweepReq, 'expected POST /admin/api/libraries/sweep');
  assert.equal(localSweepReq.getHeader('X-FK115-User-Id'), 'u-admin');
  assert.deepEqual(localSweepReq.body, {
    libraryIds: ['lib-local'],
    overrides: { 'lib-local': { scanMemberLibraryIds: [], extractLocalCover: true, extractRemoteCover: false, remoteCoverLimit: 5 } },
    defaultOptions: { scanMemberLibraryIds: [], extractLocalCover: true, extractRemoteCover: false, remoteCoverLimit: 5 },
    remember: true,
  });
  assert.equal(h.window.location.pathname + h.window.location.search, '/admin?tab=jobs&section=pipelines');
  // 8. Verify Jobs view renders '扫库' badge for triggerType='sweep'
  const sweepBadge = h.document.querySelectorAll('#job-sec-pipelines .badge').find((b) => b.textContent.trim() === '扫库');
  assert.ok(sweepBadge, 'Jobs view must render 扫库 badge for triggerType="sweep"');

  // Navigate back to libraries; second click on remembered local library bypasses modal directly
  await h.navigateTo('/admin?tab=libraries');
  h.clearLogs();
  await h.click('button[data-lib-sweep="lib-local"]');
  h.assertNodeAbsent('#sweep-start-btn', 'remembered library must not reopen sweep modal');
  const fastPathReq = findLastRequest(h, 'POST', '/admin/api/libraries/sweep');
  assert.ok(fastPathReq);
  assert.deepEqual(fastPathReq.body, { libraryIds: ['lib-local'], useSaved: true });

  // 3. Pure remote library sweep (4A + 2A): shows ONLY remote option, limit hidden until checked, defaults to 5, unlimited -> -1
  await h.navigateTo('/admin?tab=libraries');
  await h.click('button[data-lib-sweep="lib-remote"]');
  h.assertNodeAbsent('#sweep-local', 'pure remote library must NOT show local cover option (4A)');
  const remCb = h.assertNodePresent('#sweep-remote');
  const limWrap = h.assertNodePresent('#sweep-remote-limit-wrap');
  const limInput = h.assertNodePresent('#sweep-remote-limit');
  const unlimCb = h.assertNodePresent('#sweep-remote-unlimited');
  assert.equal(limWrap.style.display, 'none');
  assert.equal(limInput.value, '5');

  await h.change(remCb, true);
  assert.equal(limWrap.style.display, 'flex');
  await h.change(unlimCb, true);
  assert.equal(limInput.disabled, true);
  await h.change('#sweep-remember', true);
  h.clearLogs();
  await h.click('#sweep-start-btn');

  const remoteSweepReq = findLastRequest(h, 'POST', '/admin/api/libraries/sweep');
  assert.ok(remoteSweepReq);
  assert.equal(remoteSweepReq.body.overrides['lib-remote'].remoteCoverLimit, -1);
  assert.equal(remoteSweepReq.body.overrides['lib-remote'].extractRemoteCover, true);

  // 4. Union library with existing schedule borrows schedule scanMemberLibraryIds on first unremembered open (3A)
  await h.navigateTo('/admin?tab=libraries');
  await h.click('button[data-lib-sweep="lib-union-sched"]');
  h.assertNodePresent('#sweep-local');
  h.assertNodePresent('#sweep-remote');
  const schedMembers = h.document.querySelectorAll('#modal-root .sweep-member-cb');
  assert.deepEqual(
    schedMembers.filter((cb) => cb.checked).map((cb) => cb.value),
    ['sub-115-1'],
    'unremembered union with schedule must borrow schedule scanMemberLibraryIds',
  );
  h.MA.core.closeModal();

  // 5. Union library without schedule defaults ONLY to local sub-library, never auto-checking WebDAV/115 (3A)
  await h.click('button[data-lib-sweep="lib-union-fresh"]');
  const freshMembers = h.document.querySelectorAll('#modal-root .sweep-member-cb');
  assert.deepEqual(
    freshMembers.filter((cb) => cb.checked).map((cb) => cb.value),
    ['sub-loc-2'],
    'unremembered union without schedule must default to local sub-libraries only',
  );
  h.MA.core.closeModal();

  // 6. Batch sweep: all selected remembered (lib-local + lib-remote) submits directly without modal
  await h.change('input[data-lib-select="lib-local"]', true);
  await h.change('input[data-lib-select="lib-remote"]', true);
  assert.equal(h.assertNodePresent('#lib-batch-sweep').disabled, false);
  assert.equal(h.assertNodePresent('#lib-batch-sweep').textContent, '扫库 (2)');
  assert.equal(h.assertNodePresent('#lib-batch-standalone-btn').disabled, false);

  h.clearLogs();
  await h.click('#lib-batch-sweep');
  h.assertNodeAbsent('#sweep-start-btn', 'batch sweep of all-remembered libraries must skip modal');
  const batchSavedReq = findLastRequest(h, 'POST', '/admin/api/libraries/sweep');
  assert.ok(batchSavedReq);
  assert.deepEqual(batchSavedReq.body, { libraryIds: ['lib-local', 'lib-remote'], useSaved: true });

  // Adding an unremembered union library opens the batch sweep modal
  await h.navigateTo('/admin?tab=libraries');
  await h.change('input[data-lib-select="lib-local"]', true);
  await h.change('input[data-lib-select="lib-remote"]', true);
  await h.change('input[data-lib-select="lib-union-fresh"]', true);
  await h.click('#lib-batch-sweep');
  assert.match(h.assertNodePresent('#modal-root .modal-head h3').textContent, /批量扫库选项（已选 3 个书库）/);
  h.MA.core.closeModal();

  // 7. Edit library modal exposes 手动扫库默认选项; unchecking remembered persists via PUT /sweep-pref so next 扫库 reopens modal
  const localEditBtn = findEditButtonForLibrary(h.document, 'lib-local');
  assert.ok(localEditBtn, 'expected edit button for lib-local');
  await h.click(localEditBtn);
  h.assertNodePresent('#el-sweep-pref-section');
  assert.equal(h.assertNodePresent('#el-sweep-remember').checked, true);
  await h.change('#el-sweep-remember', false);
  h.clearLogs();
  await h.click('#el-save');
  const sweepPrefPut = findLastRequest(h, 'PUT', '/admin/api/libraries/lib-local/sweep-pref');
  assert.ok(sweepPrefPut, 'expected PUT /admin/api/libraries/lib-local/sweep-pref');
  assert.equal(sweepPrefPut.body.remembered, false);

  // Confirm next 扫库 on lib-local now reopens modal
  await h.click('button[data-lib-sweep="lib-local"]');
  h.assertNodePresent('#sweep-start-btn');
  h.MA.core.closeModal();

  // Sub-library edit modal must NOT show sweep pref section
  await h.click('button[data-union-toggle="lib-union-sched"]');
  const subEditBtn = findEditButtonForLibrary(h.document, 'sub-loc-1');
  assert.ok(subEditBtn, 'expected edit button for sub-loc-1');
  await h.click(subEditBtn);
  h.assertNodeAbsent('#el-sweep-pref-section');
  h.MA.core.closeModal();

  // 9. Nit-2: Selecting ONLY union sub-libraries uses '已启动' toast prefix (not '已按记住的偏好启动')
  await h.click('#lib-batch-clear');
  await h.change('input[data-lib-select="sub-loc-1"]', true);
  h.clearLogs();
  await h.click('#lib-batch-sweep');
  const subSweepReq = findLastRequest(h, 'POST', '/admin/api/libraries/sweep');
  assert.ok(subSweepReq);
  assert.deepEqual(subSweepReq.body.libraryIds, ['sub-loc-1']);
  assert.equal(h.toastHistory[0].text, '已启动 1 个书库扫库', 'sub-library-only sweep must not claim saved top-level prefs');
});

test('R2-P1: 单独操作 ▾ action menu clamps within 360px viewport, handles Escape/outside/mutual-exclusion, keeps online checkbox open & remembers state', async (t) => {
  const libraries = [
    { id: 'lib-1', name: '独立库', providerType: 'local', rootPath: '/l1', enabled: true, seriesCount: 1, bookCount: 1, comicBytes: 10 },
    {
      id: 'lib-u', name: '联合库', providerType: 'union', enabled: true, seriesCount: 1, bookCount: 1, comicBytes: 10,
      unionLayers: [{ memberLibraryId: 'sub-1', memberLibraryName: '子库1', providerType: 'local' }],
    },
    { id: 'sub-1', name: '子库1', providerType: 'local', rootPath: '/s1', enabled: true, unionParentId: 'lib-u', unionPriority: 0 },
  ];
  let failSweepPref = false;

  const h = await bootSpaHarness({
    url: '/admin?tab=libraries',
    innerWidth: 360,
    innerHeight: 640,
    clientWidth: 360,
    clientHeight: 640,
    onApi(req) {
      if (req.pathname === '/admin/api/libraries' && req.method === 'GET') return libraries.map((l) => ({ ...l }));
      if (req.pathname === '/admin/api/metadata/overview') return { hasOnlineCapable: true, sources: [], libraryChains: {} };
      if (req.pathname === '/admin/api/localfs/probe' && req.method === 'POST') {
        return { kind: 'local_native', fsType: 'ext4', watchSupported: true };
      }
      if (req.pathname.endsWith('/sweep-pref') && req.method === 'PUT' && failSweepPref) {
        return mockResponse(500, { message: 'sweep-pref failed' });
      }
      if (req.pathname === '/admin/api/metadata/scrape' && req.method === 'POST') return { ok: true };
      if (req.pathname.startsWith('/admin/api/libraries/') && req.method === 'PUT') return { ok: true };
      return defaultAdminBoilerplate(req);
    },
  });
  t.after(() => h.dispose());

  // Part A: 360px viewport clamping, disabled trigger guard, click-outside, Escape, mutual exclusion, and checkbox staying open
  const batchTrigger = h.assertNodePresent('#lib-batch-standalone-btn');
  const batchPanel = h.assertNodePresent(`#${batchTrigger.getAttribute('aria-controls')}`);
  assert.equal(batchTrigger.disabled, true);
  await h.click(batchTrigger);
  assert.equal(batchPanel.hidden, true, 'disabled trigger must never open');

  // Locate lib-1's 单独操作 ▾ and 更多 ▾ action menus
  const lib1Card = h.assertNodePresent('button[data-lib-sweep="lib-1"]').closest('.lib-card');
  assert.ok(lib1Card);
  const cardTriggers = lib1Card.querySelectorAll('.action-menu-trigger');
  assert.equal(cardTriggers.length, 2, 'expected 单独操作 ▾ and 更多 ▾ triggers on card');
  const [cardStandaloneTrigger, cardMoreTrigger] = cardTriggers;
  const cardStandaloneMenu = cardStandaloneTrigger.closest('.action-menu');
  const cardStandalonePanel = h.assertNodePresent(`#${cardStandaloneTrigger.getAttribute('aria-controls')}`);
  const cardMorePanel = h.assertNodePresent(`#${cardMoreTrigger.getAttribute('aria-controls')}`);

  cardStandaloneMenu.parentElement.setBoundingRect({ left: 0, right: 348, top: 0, bottom: 600 });
  cardStandaloneTrigger.setBoundingRect({ left: 250, right: 336, top: 120, bottom: 150 });
  cardMoreTrigger.setBoundingRect({ left: 20, right: 90, top: 560, bottom: 590 });
  cardStandalonePanel.offsetWidth = 260;
  cardStandalonePanel.scrollHeight = 220;
  cardMorePanel.offsetWidth = 260;
  cardMorePanel.scrollHeight = 220;

  // Open right-side 单独操作 ▾ at 360px viewport: clamped inside [8, 352]
  await h.click(cardStandaloneTrigger);
  assert.equal(cardStandalonePanel.hidden, false);
  assert.equal(cardStandalonePanel.parentElement, h.document.body);
  const rightPx = parseFloat(cardStandalonePanel.style.right);
  const renderedRight = 360 - rightPx;
  const renderedLeft = renderedRight - cardStandalonePanel.offsetWidth;
  assert.ok(renderedLeft >= 8 && renderedRight <= 352, `panel [${renderedLeft}, ${renderedRight}] must clamp inside [8, 352]`);

  // Clicking the online-scrape checkbox inside panel must NOT close the menu
  const cardOnline = h.assertNodePresent('input[data-lib-scrape-online="lib-1"]');
  await h.click(cardOnline);
  assert.equal(cardOnline.checked, true);
  assert.equal(cardStandalonePanel.hidden, false, 'clicking checkbox inside panel must keep menu open');

  // Opening 更多 ▾ closes 单独操作 ▾ (mutual exclusion) and clamps left-side trigger too
  await h.click(cardMoreTrigger);
  assert.equal(cardStandalonePanel.hidden, true);
  assert.equal(cardStandalonePanel.parentElement, cardStandaloneMenu);
  assert.equal(cardMorePanel.hidden, false);
  const moreRightPx = parseFloat(cardMorePanel.style.right);
  const moreLeft = 360 - moreRightPx - cardMorePanel.offsetWidth;
  assert.ok(moreLeft >= 8 && (360 - moreRightPx) <= 352, `left-edge menu [${moreLeft}, ${360 - moreRightPx}] must clamp inside [8, 352]`);
  assert.equal(cardMorePanel.style.top, '', 'bottom-edge trigger must flip panel above');
  assert.ok(parseFloat(cardMorePanel.style.bottom) > 0, 'bottom-edge trigger must set bottom offset');

  // Reopen 单独操作 ▾ -> checkbox state persisted! Escape closes and restores focus to trigger
  await h.click(cardStandaloneTrigger);
  assert.equal(cardOnline.checked, true);
  await h.keydown(h.document, 'Escape');
  assert.equal(cardStandalonePanel.hidden, true);
  assert.equal(h.document.activeElement, cardStandaloneTrigger);

  // Click outside closes menu
  await h.click(cardStandaloneTrigger);
  assert.equal(cardStandalonePanel.hidden, false);
  await h.click('#admin-tab-body');
  assert.equal(cardStandalonePanel.hidden, true);

  // Part B: Clicking incremental scrape item closes menu and passes allowOnline: true
  await h.click(cardStandaloneTrigger);
  h.clearLogs();
  const cardIncBtn = h.assertNodePresent('button[data-lib-scrape="lib-1"][data-scrape-mode="incremental"]');
  await h.click(cardIncBtn);
  assert.equal(cardStandalonePanel.hidden, true, 'clicking .action-menu-item must close menu');
  const scrapeReq = findLastRequest(h, 'POST', '/admin/api/metadata/scrape');
  assert.ok(scrapeReq, 'expected POST /admin/api/metadata/scrape');
  assert.equal(scrapeReq.getHeader('X-FK115-User-Id'), 'u-admin');
  assert.deepEqual(scrapeReq.body, {
    libraryIds: ['lib-1'],
    libraryId: 'lib-1',
    mode: 'incremental',
    allowOnline: true,
  });

  // Return to libraries for Nit-3 checks
  await h.navigateTo('/admin?tab=libraries');

  // Nit-3: Standalone edit modal clears state.libraries = [] immediately after PUT /admin/api/libraries/{id} even when PUT /sweep-pref throws
  failSweepPref = true;
  h.MA.state.libraries = [{ id: 'stale-standalone' }];
  const editLib1 = findEditButtonForLibrary(h.document, 'lib-1');
  assert.ok(editLib1);
  await h.click(editLib1);
  await h.change('#el-sweep-remember', true);
  await h.click('#el-save');
  assert.deepEqual(Array.from(h.MA.state.libraries), [], 'standalone edit modal must invalidate state.libraries before PUT /sweep-pref');
  h.MA.core.closeModal();

  // Nit-3: Union edit modal clears state.libraries = [] immediately after PUT /admin/api/libraries/{id} even when PUT /sweep-pref throws
  h.MA.state.libraries = [{ id: 'stale-union' }];
  await h.click('button[data-lib-edit-union="lib-u"]');
  await h.change('#eu-sweep-remember', true);
  await h.click('#eu-save');
  assert.deepEqual(Array.from(h.MA.state.libraries), [], 'union edit modal must invalidate state.libraries before PUT /sweep-pref');
  h.MA.core.closeModal();
});

// ---------------------------------------------------------------------------
// 5. Realtime Local Watch Probe, Races, 3-State Badges & CloudDrive2 Card
// ---------------------------------------------------------------------------

test('v4.5.1 Watch UI: openSweepModal shows checkbox only when supported, saves watchEnabled without remember, and links guide when unsupported', async (t) => {
  const libraries = [
    { id: 'lib-local-ok', name: '本地EXT4库', providerType: 'local', rootPath: '/data/local-ok', enabled: true, watchEnabled: false, seriesCount: 5, bookCount: 10, comicBytes: 100 },
    { id: 'lib-local-smb', name: 'SMB挂载库', providerType: 'local', rootPath: '/mnt/smb-share', enabled: true, watchEnabled: false, seriesCount: 5, bookCount: 10, comicBytes: 100 },
    { id: 'lib-115', name: '115网盘库', providerType: '115', rootCid: '777', enabled: true, seriesCount: 8, bookCount: 20, comicBytes: 200 },
    {
      id: 'lib-union', name: '混合联合库', providerType: 'union', enabled: true, seriesCount: 12, bookCount: 30, comicBytes: 300,
      unionLayers: [
        { memberLibraryId: 'sub-local-ok', memberLibraryName: '本地子库', providerType: 'local' },
        { memberLibraryId: 'sub-115', memberLibraryName: '网盘子库', providerType: '115' },
      ],
    },
    { id: 'sub-local-ok', name: '本地子库', providerType: 'local', rootPath: '/data/sub-ok', enabled: true, watchEnabled: false, unionParentId: 'lib-union', unionPriority: 0 },
    { id: 'sub-115', name: '网盘子库', providerType: '115', rootCid: '888', enabled: true, unionParentId: 'lib-union', unionPriority: 1 },
  ];

  const h = await bootSpaHarness({
    url: '/admin?tab=libraries',
    onApi(req) {
      if (req.pathname === '/admin/api/libraries' && req.method === 'GET') return libraries.map((l) => ({ ...l }));
      if (req.pathname === '/admin/api/localfs/probe' && req.method === 'POST') {
        if (req.body.path === '/mnt/smb-share') {
          return { kind: 'network_smb', fsType: 'cifs', watchSupported: false, reason: '检测到 Linux SMB/CIFS 挂载，不支持本地 inotify 实时监听。' };
        }
        return { kind: 'local_native', fsType: 'ext4', watchSupported: true };
      }
      if (req.pathname.startsWith('/admin/api/libraries/') && req.method === 'PUT') {
        const lid = decodeURIComponent(req.pathname.split('/')[4]);
        const target = libraries.find((l) => l.id === lid);
        if (target && Object.prototype.hasOwnProperty.call(req.body || {}, 'watchEnabled')) {
          target.watchEnabled = Boolean(req.body.watchEnabled);
        }
        return target || { ok: true };
      }
      if (req.pathname === '/admin/api/libraries/sweep' && req.method === 'POST') {
        return { started: (req.body.libraryIds || []).length, alreadyQueued: 0, failed: 0, prefs: {} };
      }
      return defaultAdminBoilerplate(req);
    },
  });
  t.after(() => h.dispose());

  // 1. Supported local library sweep: renders checkbox, defaults unchecked, saves PUT watchEnabled=true WITHOUT remember
  h.clearLogs();
  await h.click('button[data-lib-sweep="lib-local-ok"]');
  const probe1 = findLastRequest(h, 'POST', '/admin/api/localfs/probe');
  assert.ok(probe1);
  assert.deepEqual(probe1.body, { path: '/data/local-ok' });

  const watchCb = h.assertNodePresent('#sweep-watch-enabled', 'supported local library sweep modal must render #sweep-watch-enabled');
  assert.equal(watchCb.checked, false);
  await h.change(watchCb, true);
  assert.equal(h.assertNodePresent('#sweep-remember').checked, false);

  h.clearLogs();
  await h.click('#sweep-start-btn');
  const putIdx = h.requests.findIndex((r) => r.pathname === '/admin/api/libraries/lib-local-ok' && r.method === 'PUT');
  const sweepIdx = h.requests.findIndex((r) => r.pathname === '/admin/api/libraries/sweep' && r.method === 'POST');
  assert.ok(putIdx >= 0 && sweepIdx > putIdx, 'PUT watchEnabled must run before POST sweep');
  assert.deepEqual(h.requests[putIdx].body, { watchEnabled: true });
  assert.equal(libraries[0].watchEnabled, true);

  // Re-opening sweep modal when already watchEnabled=true defaults checkbox checked
  await h.navigateTo('/admin?tab=libraries');
  await h.click('button[data-lib-sweep="lib-local-ok"]');
  assert.equal(h.assertNodePresent('#sweep-watch-enabled').checked, true);
  h.MA.core.closeModal();

  // 2. Union library sweep: probes local sub-library, displays 作用于本地书库 note, saves sub-library watchEnabled
  h.clearLogs();
  await h.click('button[data-lib-sweep="lib-union"]');
  const unionProbe = findLastRequest(h, 'POST', '/admin/api/localfs/probe');
  assert.ok(unionProbe);
  assert.deepEqual(unionProbe.body, { path: '/data/sub-ok' });
  h.assertNodePresent('#sweep-watch-enabled');
  assert.match(h.assertNodePresent('#sweep-watch-slot').textContent, /作用于本地书库/);
  await h.change('#sweep-watch-enabled', true);

  h.clearLogs();
  await h.click('#sweep-start-btn');
  const subPut = findLastRequest(h, 'PUT', '/admin/api/libraries/sub-local-ok');
  assert.ok(subPut);
  assert.deepEqual(subPut.body, { watchEnabled: true });
  assert.equal(libraries[4].watchEnabled, true);

  // 3. Unsupported SMB local library: NO checkbox rendered, renders hint with external guide link
  await h.navigateTo('/admin?tab=libraries');
  await h.click('button[data-lib-sweep="lib-local-smb"]');
  h.assertNodeAbsent('#sweep-watch-enabled', 'unsupported mount must NOT render watch checkbox');
  h.assertNodePresent('#sweep-watch-unsupported-hint', 'unsupported mount must render hint line');
  const watchSlot = h.assertNodePresent('#sweep-watch-slot');
  h.assertNodePresent('#sweep-watch-slot a[href="https://malpha.cc/guide/realtime-watch"]');
  assert.match(watchSlot.textContent, /跨机实时监控 \/ CD2 配置指南 ↗/);
  h.MA.core.closeModal();

  // 4. Pure 115 remote library: neither checkbox nor watch hint rendered, zero localfs/probe calls
  h.clearLogs();
  await h.click('button[data-lib-sweep="lib-115"]');
  assert.equal(countRequests(h, 'POST', '/admin/api/localfs/probe'), 0);
  h.assertNodeAbsent('#sweep-watch-enabled');
  h.assertNodeAbsent('#sweep-watch-unsupported-hint');
  h.MA.core.closeModal();
});

test('v4.5.1 Watch UI: create/edit library modals probe mount support, toggle/disable watchEnabled, and show 实时监控 card badge', async (t) => {
  const libraries = [
    { id: 'lib-loc-watched', name: '实时本地库', providerType: 'local', rootPath: '/mnt/ext4-ok', enabled: true, watchEnabled: true, seriesCount: 2, bookCount: 4, comicBytes: 50 },
    { id: 'lib-loc-smb', name: 'SMB库', providerType: 'local', rootPath: '/mnt/smb', enabled: true, watchEnabled: false, seriesCount: 1, bookCount: 2, comicBytes: 20 },
    {
      id: 'lib-u', name: '联合库', providerType: 'union', enabled: true, seriesCount: 2, bookCount: 4, comicBytes: 50,
      unionLayers: [{ memberLibraryId: 'sub-loc-watched', memberLibraryName: '本地监控子库', providerType: 'local' }],
    },
    { id: 'sub-loc-watched', name: '本地监控子库', providerType: 'local', rootPath: '/mnt/unraid', enabled: true, watchEnabled: true, unionParentId: 'lib-u', unionPriority: 0 },
  ];

  const h = await bootSpaHarness({
    url: '/admin?tab=libraries',
    onApi(req) {
      if (req.pathname === '/admin/api/libraries' && req.method === 'GET') return libraries.map((l) => ({ ...l }));
      if (req.pathname === '/admin/api/localfs/probe' && req.method === 'POST') {
        if (req.body.path === '/mnt/smb') {
          return { kind: 'network_smb', fsType: 'cifs', watchSupported: false, reason: 'Linux SMB 挂载不支持原生监听。' };
        }
        if (req.body.path === '/mnt/unraid') {
          return { kind: 'local_aggregate_fuse', fsType: 'fuse.shfs', watchSupported: true, watchCaveat: '检测到 Unraid fuse.shfs 聚合挂载，若变更延迟建议调大 max_user_watches。' };
        }
        return { kind: 'local_native', fsType: 'ext4', watchSupported: true };
      }
      if (req.pathname.startsWith('/admin/api/libraries') && (req.method === 'PUT' || req.method === 'POST')) return { ok: true };
      return defaultAdminBoilerplate(req);
    },
  });
  t.after(() => h.dispose());

  // 1. Both standalone local card and union local sub-library card render 实时监控 badge
  const tabBody = h.assertNodePresent('#admin-tab-body');
  const watchBadges = tabBody.querySelectorAll('.badge').filter((b) => b.textContent.trim() === '实时监控');
  assert.equal(watchBadges.length, 2);

  // 2. Edit supported local library: probes immediately, echoes watchEnabled=true, toggles off & saves watchEnabled=false
  const editWatched = findEditButtonForLibrary(h.document, 'lib-loc-watched');
  assert.ok(editWatched);
  await h.click(editWatched);
  const elWatch = h.assertNodePresent('#el-watch-enabled');
  assert.equal(elWatch.disabled, false);
  assert.equal(elWatch.checked, true);
  await h.change(elWatch, false);

  h.clearLogs();
  await h.click('#el-save');
  const putReq = findLastRequest(h, 'PUT', '/admin/api/libraries/lib-loc-watched');
  assert.ok(putReq);
  assert.equal(putReq.body.watchEnabled, false);

  // 3. Edit unsupported SMB library: disables & unchecks checkbox, displays reason + external guide link
  const editSMB = findEditButtonForLibrary(h.document, 'lib-loc-smb');
  assert.ok(editSMB);
  await h.click(editSMB);
  assert.equal(h.assertNodePresent('#el-watch-enabled').disabled, true);
  assert.equal(h.assertNodePresent('#el-watch-enabled').checked, false);
  const elWatchHint = h.assertNodePresent('#el-watch-hint');
  assert.match(elWatchHint.textContent, /Linux SMB 挂载不支持原生监听/);
  h.assertNodePresent('#el-watch-hint a[href="https://malpha.cc/guide/realtime-watch"]');
  h.MA.core.closeModal();

  // 4. Create library modal: debounced probe 400ms on input, shows watchCaveat, and posts watchEnabled=true
  await h.click('#lib-create-open-btn');
  await h.change('#nl-provider', 'local');
  await h.input('#nl-name', 'Unraid 本地库');
  h.clearLogs();
  await h.input('#nl-local-path', '/mnt/unraid');

  // Verify exact 400ms debounce window using deterministic virtual clock
  await h.advanceTime(399);
  assert.equal(countRequests(h, 'POST', '/admin/api/localfs/probe'), 0, 'probe must wait full 400ms debounce');
  await h.advanceTime(1);
  assert.equal(countRequests(h, 'POST', '/admin/api/localfs/probe'), 1, 'probe must fire at 400ms');

  const nlWatch = h.assertNodePresent('#nl-watch-enabled');
  assert.equal(nlWatch.disabled, false);
  assert.match(h.assertNodePresent('#nl-watch-hint').textContent, /fuse\.shfs/);
  await h.change(nlWatch, true);

  h.clearLogs();
  await h.click('#nl-create-btn');
  const postReq = findLastRequest(h, 'POST', '/admin/api/libraries');
  assert.ok(postReq);
  assert.equal(postReq.body.watchEnabled, true);
  assert.equal(/docker-compose|compose\.ya?ml/i.test(h.document.body.innerHTML), false);
});

test('v4.5.1 Sources Tab CD2 Card: collapsed default, status badges, test connection mount points, mapping CRUD excluding non-eligible libs, and save', async (t) => {
  const initialCD2 = {
    enabled: true,
    baseUrl: 'http://127.0.0.1:19798',
    insecureTls: false,
    hasToken: true,
    mappings: [{ cd2Prefix: '/115open/漫画', libraryId: 'lib-115' }],
    status: {
      state: 'connected',
      enabled: true,
      connected: true,
      eventsReceived: 42,
      lastError: '上次短时重连已恢复',
    },
  };
  const libs = [
    { id: 'lib-115', name: '115主库', providerType: '115', enabled: true },
    { id: 'lib-local', name: 'CD2挂载库', providerType: 'local', rootPath: '/CloudNAS/115', enabled: true, unionParentName: '总联合库' },
    { id: 'lib-union', name: '总联合库', providerType: 'union', enabled: true },
    { id: 'lib-crypt', name: '加密库', providerType: 'local', rootPath: '/enc', enabled: true, cryptEnabled: true },
    { id: 'lib-gd', name: 'GDrive库', providerType: 'gdrive', enabled: true },
  ];

  const h = await bootSpaHarness({
    url: '/admin?tab=sources',
    onApi(req) {
      if (req.pathname === '/admin/api/account') return { hasRefreshToken: true, hasAccessToken: true, updatedAt: '2026-12-16T12:00:00Z' };
      if (req.pathname === '/admin/api/cd2-watch' && req.method === 'GET') return initialCD2;
      if (req.pathname === '/admin/api/libraries') return libs;
      if (req.pathname === '/admin/api/cd2-watch/test' && req.method === 'POST') {
        return {
          status: 'ok',
          systemInfo: { isLogin: true, userName: 'cd2-tester', systemReady: true },
          mountPoints: [
            { sourceDir: '/115open/漫画', mountPoint: '/CloudNAS/115/漫画', isMounted: true, name: '115' },
            { sourceDir: '/115open/杂志', mountPoint: '/CloudNAS/115/杂志', isMounted: true, name: '115-mag' },
          ],
        };
      }
      if (req.pathname === '/admin/api/cd2-watch' && req.method === 'PUT') {
        return {
          enabled: Boolean(req.body.enabled),
          baseUrl: req.body.baseUrl,
          insecureTls: Boolean(req.body.insecureTls),
          hasToken: !req.body.clearToken,
          mappings: req.body.mappings,
          status: { state: 'connecting', enabled: Boolean(req.body.enabled), connected: false, eventsReceived: 42, lastError: '' },
        };
      }
      return defaultAdminBoilerplate(req);
    },
  });
  t.after(() => h.dispose());

  // 1. Collapsed <details class="card"> by default even when enabled=true, with status badge + events count + guide link
  const card = h.assertNodePresent('#admin-cd2-watch-card');
  assert.equal(card.tagName, 'DETAILS');
  assert.equal(card.open, false, 'CD2 card must stay collapsed by default');
  assert.equal(h.assertNodePresent('#cd2-status-badge').textContent, '已连接');
  assert.match(h.assertNodePresent('#cd2-events-badge').textContent, /42/);
  h.assertNodePresent('#admin-cd2-watch-card a[href="https://malpha.cc/guide/realtime-watch#clouddrive2"]');
  assert.equal(/docker-compose|compose\.ya?ml/i.test(card.innerHTML), false);
  assert.equal(h.assertNodePresent('#cd2-token').value, '', 'plaintext token must NEVER be echoed');
  assert.match(h.assertNodePresent('#cd2-token').placeholder, /已保存，留空保留现有/);
  assert.equal(h.assertNodePresent('#cd2-last-error').hidden, false);

  // 2. Physical library dropdown excludes union, crypt, and gdrive libraries
  const libSelects = h.document.querySelectorAll('#cd2-mappings-list .cd2-map-library');
  assert.equal(libSelects.length, 1);
  const optValues = libSelects[0].options.map((o) => o.value);
  assert.ok(optValues.includes('lib-115') && optValues.includes('lib-local'));
  assert.equal(optValues.includes('lib-union'), false, 'union library must be filtered out of CD2 mapping dropdown');
  assert.equal(optValues.includes('lib-crypt'), false, 'crypt library must be filtered out of CD2 mapping dropdown');
  assert.equal(optValues.includes('lib-gd'), false, 'gdrive library must be filtered out of CD2 mapping dropdown');

  // 3. Test Connection displays CD2 user + mount points (sourceDir -> mountPoint) and quick-fills prefix
  await h.click('#cd2-test-btn');
  const testCall = findLastRequest(h, 'POST', '/admin/api/cd2-watch/test');
  assert.ok(testCall);
  const testRes = h.assertNodePresent('#cd2-test-result');
  assert.equal(testRes.hidden, false);
  assert.match(testRes.textContent, /cd2-tester/);
  assert.match(testRes.textContent, /\/115open\/漫画/);
  assert.match(testRes.textContent, /\/CloudNAS\/115\/漫画/);

  // 4. Add mapping row, quick-fill second mount point, validate incomplete mapping rejects save without PUT
  await h.click('#cd2-add-mapping-btn');
  assert.equal(h.document.querySelectorAll('#cd2-mappings-list .cd2-map-prefix').length, 2);
  const fillBtns = testRes.querySelectorAll('button[data-cd2-fill-prefix]');
  assert.equal(fillBtns.length, 2);
  await h.click(fillBtns[1]); // fills /115open/杂志 into empty second row
  const prefixesAfterFill = h.document.querySelectorAll('#cd2-mappings-list .cd2-map-prefix');
  const libsAfterFill = h.document.querySelectorAll('#cd2-mappings-list .cd2-map-library');
  assert.equal(prefixesAfterFill[1].value, '/115open/杂志');

  // Saving while row 2 has prefix but no target library must toast error and NOT issue PUT
  h.clearLogs();
  await h.click('#cd2-save-btn');
  assert.equal(countRequests(h, 'PUT', '/admin/api/cd2-watch'), 0);
  assert.ok(h.toastHistory.some((item) => item.kind === 'error' && item.text.includes('每条映射必须同时填写')));

  // Select target library for row 2, delete row 1, then save with new token
  await h.change(libsAfterFill[1], 'lib-local');
  const delBtns = h.document.querySelectorAll('#cd2-mappings-list .cd2-map-del');
  await h.click(delBtns[0]);
  assert.equal(h.document.querySelectorAll('#cd2-mappings-list .cd2-map-prefix').length, 1);
  assert.equal(h.document.querySelectorAll('#cd2-mappings-list .cd2-map-prefix')[0].value, '/115open/杂志');

  await h.input('#cd2-token', 'new-secret-tok');
  h.clearLogs();
  await h.click('#cd2-save-btn');
  const putCall = findLastRequest(h, 'PUT', '/admin/api/cd2-watch');
  assert.ok(putCall);
  assert.deepEqual(putCall.body, {
    enabled: true,
    baseUrl: 'http://127.0.0.1:19798',
    insecureTls: false,
    clearToken: false,
    token: 'new-secret-tok',
    mappings: [{ cd2Prefix: '/115open/杂志', libraryId: 'lib-local' }],
  });
  assert.equal(h.assertNodePresent('#cd2-token').value, '', 'token input must be cleared immediately after save');
  assert.equal(h.assertNodePresent('#cd2-status-badge').textContent, '连接中');
  assert.equal(h.assertNodePresent('#cd2-last-error').hidden, true);
});

test('v4.5.1 R2-P1-1: bindLocalWatchField flushes in-flight/debounced probe before create/edit submit and restores button on error', async (t) => {
  const libraries = [
    { id: 'lib-edit-race', name: '编辑竞态库', providerType: 'local', rootPath: '/data/ext4-live', enabled: true, watchEnabled: true, seriesCount: 1, bookCount: 2, comicBytes: 10 },
  ];

  let pendingProbeDeferred = null;
  let failNextPost = false;

  const h = await bootSpaHarness({
    url: '/admin?tab=libraries',
    onApi(req) {
      if (req.pathname === '/admin/api/libraries' && req.method === 'GET') return libraries.map((l) => ({ ...l }));
      if (req.pathname === '/admin/api/localfs/probe' && req.method === 'POST') {
        if (req.body.path === '/data/ext4-live') {
          pendingProbeDeferred = createDeferred();
          return pendingProbeDeferred.promise;
        }
        if (req.body.path === '/mnt/smb-unsup') {
          return { kind: 'network_smb', fsType: 'cifs', watchSupported: false, reason: 'SMB 不支持本地监听' };
        }
        return { kind: 'local_native', fsType: 'ext4', watchSupported: true };
      }
      if (req.pathname === '/admin/api/libraries' && req.method === 'POST' && failNextPost) {
        failNextPost = false;
        return mockResponse(500, { message: '模拟创建失败' });
      }
      if (req.pathname.startsWith('/admin/api/libraries/') && req.method === 'PUT') return { ok: true };
      return defaultAdminBoilerplate(req);
    },
  });
  t.after(() => h.dispose());

  // 1. Edit modal: clicking #el-save while immediate probe is still in-flight MUST await flush() and preserve watchEnabled=true
  h.clearLogs();
  const editBtn = findEditButtonForLibrary(h.document, 'lib-edit-race');
  assert.ok(editBtn);
  await h.click(editBtn);
  assert.equal(h.assertNodePresent('#el-watch-enabled').disabled, true, 'checkbox must stay disabled while probe is in-flight');
  assert.ok(pendingProbeDeferred, 'expected immediate probe in-flight');

  const saveBtn = h.assertNodePresent('#el-save');
  await h.click(saveBtn);
  assert.equal(saveBtn.disabled, true);
  assert.equal(countRequests(h, 'PUT', '/admin/api/libraries/lib-edit-race'), 0, 'PUT must wait for in-flight probe flush()');

  pendingProbeDeferred.resolve({ kind: 'local_native', fsType: 'ext4', watchSupported: true });
  pendingProbeDeferred = null;
  await h.settle();

  const editPut = findLastRequest(h, 'PUT', '/admin/api/libraries/lib-edit-race');
  assert.ok(editPut);
  assert.equal(editPut.body.watchEnabled, true, 'edit save must flush in-flight probe so watchEnabled=true is not clobbered');

  // 2. Create modal: user checks watchEnabled=true on supported path, switches path to unsupported SMB,
  //    and clicks Create WITHIN 400ms debounce window -> checkbox disables immediately, flush() cancels timer & probes SMB, submits watchEnabled=false.
  await h.click('#lib-create-open-btn');
  await h.change('#nl-provider', 'local');
  await h.input('#nl-name', '竞态新库');
  await h.change('#nl-local-path', '/data/ext4-ok');
  assert.equal(h.assertNodePresent('#nl-watch-enabled').disabled, false);
  await h.change('#nl-watch-enabled', true);

  // Switch path to unsupported SMB via input (starts 400ms debounce timer) WITHOUT advancing clock
  h.clearLogs();
  await h.input('#nl-local-path', '/mnt/smb-unsup');
  assert.equal(h.assertNodePresent('#nl-watch-enabled').disabled, true, 'trigger() must immediately disable checkbox during 400ms debounce');
  assert.equal(countRequests(h, 'POST', '/admin/api/localfs/probe'), 0);

  // Test error recovery: POST fails -> button re-enables with original text, debounce timer was cancelled
  failNextPost = true;
  const createBtn = h.assertNodePresent('#nl-create-btn');
  await h.click(createBtn);
  assert.equal(createBtn.disabled, false, 'finally must restore createBtn.disabled on error');
  assert.equal(createBtn.textContent, '创建书库', 'finally must restore createBtn.textContent on error');
  const failedPost = findLastRequest(h, 'POST', '/admin/api/libraries');
  assert.ok(failedPost);
  assert.equal(failedPost.body.watchEnabled, false, 'flushed probe on /mnt/smb-unsup must force watchEnabled=false');

  // Advancing past the original 400ms debounce window must NOT trigger a redundant probe
  const probeCountAfterFlush = countRequests(h, 'POST', '/admin/api/localfs/probe');
  await h.advanceTime(500);
  assert.equal(countRequests(h, 'POST', '/admin/api/localfs/probe'), probeCountAfterFlush, 'flush() must cancel pending 400ms debounce timer');
});

test('v4.5.1 R2-P2-1: openSweepModal refreshes cards after partial watch failure or failed sweep, and data-lib-edit reads live libByID', async (t) => {
  const libraries = [
    { id: 'lib-a', name: '本地库A', providerType: 'local', rootPath: '/data/a', enabled: true, watchEnabled: false, seriesCount: 1, bookCount: 1, comicBytes: 10 },
    { id: 'lib-b', name: '本地库B', providerType: 'local', rootPath: '/data/b', enabled: true, watchEnabled: false, seriesCount: 1, bookCount: 1, comicBytes: 10 },
  ];

  const sweepShouldFail = true;
  let failPutLibB = false;
  let librariesGetCount = 0;
  let deferNextLibrariesGet = false;
  let deferredLibsGet = null;

  const h = await bootSpaHarness({
    url: '/admin?tab=libraries',
    onApi(req) {
      if (req.pathname === '/admin/api/libraries' && req.method === 'GET') {
        librariesGetCount += 1;
        if (deferNextLibrariesGet) {
          deferNextLibrariesGet = false;
          deferredLibsGet = createDeferred();
          return deferredLibsGet.promise;
        }
        return libraries.map((x) => ({ ...x }));
      }
      if (req.pathname === '/admin/api/localfs/probe' && req.method === 'POST') {
        return { kind: 'local_native', fsType: 'ext4', watchSupported: true };
      }
      if (req.pathname === '/admin/api/libraries/lib-a' && req.method === 'PUT') {
        libraries[0].watchEnabled = Boolean(req.body.watchEnabled);
        return { ...libraries[0] };
      }
      if (req.pathname === '/admin/api/libraries/lib-b' && req.method === 'PUT') {
        if (failPutLibB) return mockResponse(500, { message: 'lib-b 保存失败' });
        libraries[1].watchEnabled = Boolean(req.body.watchEnabled);
        return { ...libraries[1] };
      }
      if (req.pathname === '/admin/api/libraries/sweep' && req.method === 'POST') {
        return sweepShouldFail
          ? { started: 0, alreadyQueued: 0, failed: 1, prefs: {} }
          : { started: 1, alreadyQueued: 0, failed: 0, prefs: {} };
      }
      return defaultAdminBoilerplate(req);
    },
  });
  t.after(() => h.dispose());

  assert.equal(librariesGetCount, 1);

  // 1. Single sweep: watchEnabled PUT succeeds, then submitSweep returns failed=1 ->
  //    state.libraries cleared, refreshLibraries triggered, and pre-repaint data-lib-edit reads live libByID!
  h.MA.state.libraries = [{ id: 'stale' }];
  deferNextLibrariesGet = true;
  await h.click('button[data-lib-sweep="lib-a"]');
  await h.change('#sweep-watch-enabled', true);
  await h.click('#sweep-start-btn');

  assert.equal(h.MA.state.libraries.length, 0, 'state.libraries must be cleared when watchEnabled persisted');
  assert.equal(librariesGetCount, 2, 'refreshLibraries must be triggered when sweep fails after watchEnabled update');

  // Before the deferred refresh completes, clicking the old data-lib-edit button (whose attribute JSON still has watchEnabled:false)
  // MUST read the live libByID snapshot (watchEnabled:true)!
  const oldEditA = findEditButtonForLibrary(h.document, 'lib-a');
  assert.ok(oldEditA);
  assert.equal(JSON.parse(oldEditA.getAttribute('data-lib-edit')).watchEnabled, false, 'DOM attribute snapshot is stale');
  await h.click(oldEditA);
  assert.equal(h.assertNodePresent('#el-watch-enabled').checked, true, 'data-lib-edit must read live libByID entry rather than stale attribute JSON');
  h.MA.core.closeModal();

  // Finish deferred refresh and verify 实时监控 badge now appears on card A
  assert.ok(deferredLibsGet);
  deferredLibsGet.resolve(libraries.map((x) => ({ ...x })));
  deferredLibsGet = null;
  await h.settle();
  const watchBadges = h.document.querySelectorAll('#admin-tab-body .badge').filter((b) => b.textContent.trim() === '实时监控');
  assert.equal(watchBadges.length, 1);

  // 2. Batch sweep partial watchEnabled failure: lib-a updates, lib-b fails ->
  //    err.updatedCount=1 triggers state.libraries=[] and refreshLibraries(), sweep is NOT called.
  h.MA.state.libraries = [{ id: 'stale-again' }];
  libraries[0].watchEnabled = false;
  libraries[1].watchEnabled = false;
  await h.navigateTo('/admin?tab=libraries');
  const getsBeforeBatch = librariesGetCount;

  for (const box of h.document.querySelectorAll('input[data-lib-select]')) {
    await h.change(box, true);
  }
  failPutLibB = true;
  h.clearLogs();
  await h.click('#lib-batch-sweep');
  await h.change('#sweep-watch-enabled', true);
  await h.click('#sweep-start-btn');

  assert.equal(h.MA.state.libraries.length, 0, 'finally must clear state.libraries after partial watchEnabled update');
  assert.equal(librariesGetCount, getsBeforeBatch + 1, 'partial applySweepWatchChanges failure with updatedCount>0 must call refreshLibraries');
  assert.equal(countRequests(h, 'POST', '/admin/api/libraries/sweep'), 0, 'sweep must not submit after watchEnabled error');
});

test('v4.5.1 R2-P2-2 & R2-Nit-1: CD2 token/clearToken mutual exclusion, blank retain vs clearToken, and load-failure disables save button', async (t) => {
  let failCD2Get = false;

  const h = await bootSpaHarness({
    url: '/admin?tab=sources',
    onApi(req) {
      if (req.pathname === '/admin/api/account') return { hasRefreshToken: true, hasAccessToken: true, updatedAt: '2026-12-16T12:00:00Z' };
      if (req.pathname === '/admin/api/libraries') return [{ id: 'lib-115', name: '115主库', providerType: '115', enabled: true }];
      if (req.pathname === '/admin/api/cd2-watch' && req.method === 'GET') {
        if (failCD2Get) return mockResponse(500, { message: '500 internal error' });
        return {
          enabled: false,
          baseUrl: 'http://127.0.0.1:19798',
          insecureTls: false,
          hasToken: true,
          mappings: [],
          status: { state: 'disabled', eventsReceived: 0 },
        };
      }
      if (req.pathname === '/admin/api/cd2-watch' && req.method === 'PUT') {
        return {
          enabled: Boolean(req.body.enabled),
          baseUrl: req.body.baseUrl,
          insecureTls: Boolean(req.body.insecureTls),
          hasToken: !req.body.clearToken,
          mappings: req.body.mappings,
          status: { state: 'disabled', eventsReceived: 0 },
        };
      }
      return defaultAdminBoilerplate(req);
    },
  });
  t.after(() => h.dispose());

  // 1. Blank token + unchecked clearToken retains saved token (omits token, clearToken: false)
  const tokInput = h.assertNodePresent('#cd2-token');
  const clearCb = h.assertNodePresent('#cd2-clear-token');
  const saveBtn = h.assertNodePresent('#cd2-save-btn');
  assert.equal(saveBtn.disabled, false);

  h.clearLogs();
  await h.click(saveBtn);
  const retainPut = findLastRequest(h, 'PUT', '/admin/api/cd2-watch');
  assert.ok(retainPut);
  assert.equal(retainPut.body.clearToken, false);
  assert.equal(Object.prototype.hasOwnProperty.call(retainPut.body, 'token'), false, 'blank token must omit payload.token to retain existing secret');

  // 2. Typing non-empty token unchecks clearCb; checking clearCb clears token input
  await h.change(clearCb, true);
  assert.equal(clearCb.checked, true);
  await h.input(tokInput, 'typed-token');
  assert.equal(clearCb.checked, false, 'non-empty token input must uncheck #cd2-clear-token');

  await h.change(clearCb, true);
  assert.equal(tokInput.value, '', 'checking #cd2-clear-token must clear #cd2-token');

  // Saving with clearToken=true & empty token sends clearToken=true and omits token
  h.clearLogs();
  await h.click(saveBtn);
  const clearPut = findLastRequest(h, 'PUT', '/admin/api/cd2-watch');
  assert.ok(clearPut);
  assert.equal(clearPut.body.clearToken, true);
  assert.equal(Object.prototype.hasOwnProperty.call(clearPut.body, 'token'), false);

  // 3. Even if both are set programmatically without events, saveBtn forces clearToken=false and sends token
  tokInput.value = 'override-token';
  clearCb.checked = true;
  h.clearLogs();
  await h.click(saveBtn);
  const overridePut = findLastRequest(h, 'PUT', '/admin/api/cd2-watch');
  assert.ok(overridePut);
  assert.equal(overridePut.body.clearToken, false, 'non-empty rawToken must force clearToken=false on save');
  assert.equal(overridePut.body.token, 'override-token', 'non-empty rawToken must be sent in payload.token');

  // 4. R2-Nit-1: GET /admin/api/cd2-watch failure displays error and disables #cd2-save-btn
  failCD2Get = true;
  await h.navigateTo('/admin?tab=sources');
  const errBox = h.assertNodePresent('#cd2-last-error');
  const disabledSave = h.assertNodePresent('#cd2-save-btn');
  assert.equal(errBox.hidden, false, 'load failure must unhide #cd2-last-error');
  assert.match(errBox.textContent, /读取 CloudDrive2 配置失败，请刷新页面后重试/);
  assert.equal(disabledSave.disabled, true, 'load failure must disable #cd2-save-btn to prevent overwriting saved config');
  h.clearLogs();
  await h.click(disabledSave);
  assert.equal(countRequests(h, 'PUT', '/admin/api/cd2-watch'), 0, 'disabled save button must not issue PUT');
});

test('v4.5.2 2-P2-1 & 2-P2-3: library cards render 3-state watchStatus and edit modal preserves watchEnabled on transient probe error', async (t) => {
  const libraries = [
    {
      id: 'lib-w-ok', name: '正常监控库', providerType: 'local', rootPath: '/data/ok', enabled: true, watchEnabled: true,
      watchStatus: { libraryId: 'lib-w-ok', active: true, initializing: false, degraded: false, watchCount: 128, watchLimit: 524288 },
      seriesCount: 10, bookCount: 20, comicBytes: 100,
    },
    {
      id: 'lib-w-init', name: '初始化监控库', providerType: 'local', rootPath: '/data/init', enabled: true, watchEnabled: true,
      watchStatus: { libraryId: 'lib-w-init', active: true, initializing: true, degraded: false, watchCount: 12 },
      seriesCount: 5, bookCount: 10, comicBytes: 50,
    },
    {
      id: 'lib-w-deg', name: '异常监控库', providerType: 'local', rootPath: '/data/deg', enabled: true, watchEnabled: true,
      watchStatus: { libraryId: 'lib-w-deg', active: false, initializing: false, degraded: true, lastError: 'inotify max_user_watches limit reached (ENOSPC)' },
      seriesCount: 8, bookCount: 16, comicBytes: 80,
    },
  ];
  let probeMode = 'error504';

  const h = await bootSpaHarness({
    url: '/admin?tab=libraries',
    onApi(req) {
      if (req.pathname === '/admin/api/libraries' && req.method === 'GET') return libraries.map((l) => ({ ...l }));
      if (req.pathname === '/admin/api/localfs/probe' && req.method === 'POST') {
        if (probeMode === 'error504') {
          return mockResponse(504, { message: 'gateway timeout 504' });
        }
        return { kind: 'network_smb', fsType: 'cifs', watchSupported: false, reason: 'SMB 挂载不支持本地监听' };
      }
      if (req.pathname.startsWith('/admin/api/libraries/') && req.method === 'PUT') return { ok: true };
      return defaultAdminBoilerplate(req);
    },
  });
  t.after(() => h.dispose());

  // 1. 3-state watchStatus badges + degraded lastError detail line (zero hardcoded colors)
  const tabBody = h.assertNodePresent('#admin-tab-body');
  const okBadge = tabBody.querySelector('.badge-success[title="监听中 · 128 个目录 / 上限 524288"]');
  assert.ok(okBadge && okBadge.textContent.trim() === '实时监控');
  const initBadge = tabBody.querySelectorAll('.badge-accent').find((b) => b.textContent.trim() === '监控初始化中…');
  assert.ok(initBadge, 'expected initializing badge');
  const degBadge = tabBody.querySelectorAll('.badge-danger').find((b) => b.textContent.trim() === '实时监控异常');
  assert.ok(degBadge, 'expected degraded badge');
  assert.match(tabBody.textContent, /实时监控异常：inotify max_user_watches limit reached \(ENOSPC\)/);
  assert.equal(/#[0-9a-fA-F]{3,8}\b|\brgba?\s*\(/.test(tabBody.innerHTML), false, 'watchStatus rendering must not hardcode colors');

  // 2. Transient probe error (504) during edit preserves cb.checked=true, displays preservation hint,
  //    and OMITS watchEnabled from PUT payload so backend *bool keeps existing value
  const editOkBtn = findEditButtonForLibrary(h.document, 'lib-w-ok');
  assert.ok(editOkBtn);
  probeMode = 'error504';
  await h.click(editOkBtn);

  const cb = h.assertNodePresent('#el-watch-enabled');
  const hint = h.assertNodePresent('#el-watch-hint');
  assert.equal(cb.disabled, true, 'transient probe error must disable checkbox');
  assert.equal(cb.checked, true, 'transient probe error must NOT clobber existing cb.checked=true');
  assert.match(hint.textContent, /检测目录挂载类型失败，本次保存将保留原有实时监控设置/);

  h.clearLogs();
  await h.click('#el-save');
  const putOnErr = findLastRequest(h, 'PUT', '/admin/api/libraries/lib-w-ok');
  assert.ok(putOnErr, 'expected PUT /admin/api/libraries/lib-w-ok');
  assert.equal(Object.prototype.hasOwnProperty.call(putOnErr.body, 'watchEnabled'), false, 'transient probe error must omit watchEnabled from PUT body');

  // 3. Explicit server watchSupported=false DOES uncheck and send watchEnabled=false
  probeMode = 'unsupported';
  const editOkBtn2 = findEditButtonForLibrary(h.document, 'lib-w-ok');
  assert.ok(editOkBtn2);
  await h.click(editOkBtn2);
  assert.equal(h.assertNodePresent('#el-watch-enabled').disabled, true);
  assert.equal(h.assertNodePresent('#el-watch-enabled').checked, false);

  h.clearLogs();
  await h.click('#el-save');
  const putUnsup = findLastRequest(h, 'PUT', '/admin/api/libraries/lib-w-ok');
  assert.ok(putUnsup);
  assert.equal(putUnsup.body.watchEnabled, false, 'explicit watchSupported=false must send watchEnabled=false');
});

// ---------------------------------------------------------------------------
// 6. Delete Library Retention, Crypt Watch Mutual Exclusion & GDrive OAuth Modal
// ---------------------------------------------------------------------------

test('delete library modal defaults retain_user_records checked and passes ?retain_user_records=0 when unchecked', async (t) => {
  const libraries = [
    { id: 'lib-phys', name: '本地主库', providerType: 'local', rootPath: '/comics', enabled: true, seriesCount: 3, bookCount: 10, comicBytes: 512 },
  ];

  const h = await bootSpaHarness({
    url: '/admin?tab=libraries',
    onApi(req) {
      if (req.pathname === '/admin/api/libraries' && req.method === 'GET') return libraries.map((l) => ({ ...l }));
      if (req.pathname === '/admin/api/libraries/lib-phys' && req.method === 'DELETE') return { ok: true };
      return defaultAdminBoilerplate(req);
    },
  });
  t.after(() => h.dispose());

  // 1. Clicking delete opens modal with default-checked retention checkbox and sends DELETE without ?retain_user_records=0
  await h.click('button[data-lib-del="lib-phys"]');
  const retainBox = h.assertNodePresent('#lib-del-retain-records', 'delete library modal must render #lib-del-retain-records checkbox');
  assert.equal(retainBox.checked, true, 'retention checkbox must be checked by default');
  assert.match(h.assertNodePresent('#modal-root').textContent, /保留该书库内的阅读记录与人工修改过的元数据/);

  h.clearLogs();
  await h.click('#lib-del-confirm');
  const delDefault = findLastRequest(h, 'DELETE', '/admin/api/libraries/lib-phys');
  assert.ok(delDefault, 'default checked confirmation must call DELETE /admin/api/libraries/lib-phys');
  assert.equal(delDefault.search, '');

  // 2. Unchecking the retention checkbox sends ?retain_user_records=0
  await h.click('button[data-lib-del="lib-phys"]');
  await h.change('#lib-del-retain-records', false);
  h.clearLogs();
  await h.click('#lib-del-confirm');
  const delDrop = findLastRequest(h, 'DELETE', '/admin/api/libraries/lib-phys');
  assert.ok(delDrop, 'unchecked confirmation must call DELETE /admin/api/libraries/lib-phys?retain_user_records=0');
  assert.equal(delDrop.search, '?retain_user_records=0');
});

test('P0-1 / P2-2 / P2-4 UI: crypt disables local watch, edit exposes clearPassword2, and openGDriveModal cleans up message listener & updates Client ID label', async (t) => {
  const libraries = [
    {
      id: 'lib-crypt-local',
      name: '加密本地库',
      providerType: 'local',
      rootPath: '/data/crypt',
      enabled: true,
      watchEnabled: false,
      cryptEnabled: true,
      hasCryptPassword: true,
      hasCryptPassword2: true,
      cryptFilenameEncryption: 'standard',
      cryptDirectoryNameEncryption: true,
      cryptFilenameEncoding: 'base64',
      cryptEncryptedSuffix: '.bin',
      seriesCount: 1,
      bookCount: 2,
      comicBytes: 100,
    },
  ];

  const h = await bootSpaHarness({
    url: '/admin?tab=libraries',
    onApi(req) {
      if (req.pathname === '/admin/api/libraries' && req.method === 'GET') return libraries.map((l) => ({ ...l }));
      if (req.pathname === '/admin/api/localfs/probe' && req.method === 'POST') {
        return { kind: 'local_native', fsType: 'ext4', watchSupported: true };
      }
      if (req.pathname === '/admin/api/bangumi/status') return { proxyUrl: '' };
      if (req.pathname.startsWith('/admin/api/libraries/') && req.method === 'PUT') return { ok: true };
      return defaultAdminBoilerplate(req);
    },
  });
  t.after(() => h.dispose());

  // 1. Create modal: enabling Crypt automatically unchecks & disables local watch with hint
  await h.click('#lib-create-open-btn');
  await h.change('#nl-provider', 'local');
  await h.change('#nl-local-path', '/data/ext4');
  assert.equal(h.assertNodePresent('#nl-watch-enabled').disabled, false);
  await h.change('#nl-watch-enabled', true);

  await h.change('#nl-crypt-enabled', true);
  assert.equal(h.assertNodePresent('#nl-watch-enabled').disabled, true);
  assert.equal(h.assertNodePresent('#nl-watch-enabled').checked, false);
  assert.match(h.assertNodePresent('#nl-watch-hint').textContent, /加密书库不支持实时单目录监听/);
  h.MA.core.closeModal();

  // 2. Edit encrypted library with hasCryptPassword2=true: watch disabled without probing, clearPassword2 checkbox works
  h.clearLogs();
  const editCryptBtn = findEditButtonForLibrary(h.document, 'lib-crypt-local');
  assert.ok(editCryptBtn);
  await h.click(editCryptBtn);
  assert.equal(countRequests(h, 'POST', '/admin/api/localfs/probe'), 0, 'encrypted local edit must not probe watch');
  assert.equal(h.assertNodePresent('#el-watch-enabled').disabled, true);
  assert.match(h.assertNodePresent('#el-watch-hint').textContent, /加密书库不支持实时单目录监听/);
  const clearPw2 = h.assertNodePresent('#el-crypt-clear-pw2', 'expected #el-crypt-clear-pw2 checkbox when hasCryptPassword2 is true');
  await h.change(clearPw2, true);

  h.clearLogs();
  await h.click('#el-save');
  const putCrypt = findLastRequest(h, 'PUT', '/admin/api/libraries/lib-crypt-local');
  assert.ok(putCrypt);
  assert.equal(putCrypt.body.watchEnabled, false);
  assert.equal(putCrypt.body.crypt.clearPassword2, true);

  // 3. openGDriveModal: syncMode updates Client ID label, singleton message listener cleans up on reopen, ignores cross-origin, and cleans up on close
  let savedCount = 0;
  h.MA.admin.openGDriveModal(null, () => { savedCount += 1; });
  await h.settle();

  const gdLabel = h.assertNodePresent('#modal-root label[for="gd-client-id"]');
  await h.change('#gd-mode', 'token_json');
  assert.match(gdLabel.textContent, /可选/, 'syncMode(token_json) must update Client ID label');
  await h.change('#gd-mode', 'oauth');
  assert.equal(gdLabel.textContent, 'Client ID');

  // Reopening replaces previous listener without leaking (single OAuth message fires onSaved exactly once)
  h.MA.admin.openGDriveModal(null, () => { savedCount += 1; });
  await h.settle();

  // Cross-origin message must be ignored
  h.clearLogs();
  h.window.dispatchEvent(new DomEvent('message', {
    bubbles: false,
    origin: 'https://evil.example',
    data: { type: 'mangaalpha-gdrive-oauth', ok: true },
  }));
  await h.settle();
  assert.equal(savedCount, 0);
  h.assertNodePresent('#gd-mode', 'cross-origin message must not close modal');

  // Same-origin OAuth success message triggers exactly once and closes modal
  h.window.dispatchEvent(new DomEvent('message', {
    bubbles: false,
    origin: 'http://127.0.0.1:25600',
    data: { type: 'mangaalpha-gdrive-oauth', ok: true },
  }));
  await h.settle();
  assert.equal(savedCount, 1, 'reopening openGDriveModal must not leak duplicate window message listeners');
  h.assertNodeAbsent('#gd-mode');

  // Reopen then close modal -> subsequent OAuth message must be ignored (0 callbacks, 0 toasts)
  h.MA.admin.openGDriveModal(null, () => { savedCount += 1; });
  await h.settle();
  h.MA.core.closeModal();
  h.clearLogs();
  h.window.dispatchEvent(new DomEvent('message', {
    bubbles: false,
    origin: 'http://127.0.0.1:25600',
    data: { type: 'mangaalpha-gdrive-oauth', ok: true },
  }));
  await h.settle();
  assert.equal(savedCount, 1, 'closed modal must clean up window message listener');
  assert.equal(h.toastHistory.length, 0);
});

// ---------------------------------------------------------------------------
// 7. Schedule Modal, Cover/ComicInfo/Batch Action Menus & Jobs Cancel/Polling
// ---------------------------------------------------------------------------

test('Admin Libraries schedule modal configures weekly union schedule, persists PUT /schedule, and triggers manual pipeline run', async (t) => {
  const libraries = [
    {
      id: 'lib-u', name: '联合书库', providerType: 'union', enabled: true, seriesCount: 10, bookCount: 20, comicBytes: 500,
      unionLayers: [
        { memberLibraryId: 'sub-loc', memberLibraryName: '本地层', providerType: 'local' },
        { memberLibraryId: 'sub-115', memberLibraryName: '115层', providerType: '115' },
      ],
    },
    { id: 'sub-loc', name: '本地层', providerType: 'local', rootPath: '/loc', enabled: true, unionParentId: 'lib-u', unionPriority: 0 },
    { id: 'sub-115', name: '115层', providerType: '115', rootCid: '55', enabled: true, unionParentId: 'lib-u', unionPriority: 1 },
  ];
  const schedules = {};

  const h = await bootSpaHarness({
    url: '/admin?tab=libraries',
    onApi(req) {
      if (req.pathname === '/admin/api/libraries') return libraries.map((l) => ({ ...l }));
      if (req.pathname === '/admin/api/schedules') return { timezone: 'Asia/Shanghai', schedules };
      if (req.pathname === '/admin/api/libraries/lib-u/schedule' && req.method === 'PUT') {
        schedules['lib-u'] = { libraryId: 'lib-u', ...req.body };
        return schedules['lib-u'];
      }
      if (req.pathname === '/admin/api/pipelines' && req.method === 'POST') return { id: 'pl_manual_1' };
      return defaultAdminBoilerplate(req);
    },
  });
  t.after(() => h.dispose());

  await h.click('button[data-lib-schedule="lib-u"]');
  const modalRoot = h.assertNodePresent('#modal-root');
  attachValidityStubs(modalRoot);

  assert.equal(h.assertNodePresent('#sch-weekday-wrap').style.display, 'none');
  await h.change('#sch-enabled', true);
  await h.change('#sch-freq', 'weekly');
  assert.equal(h.assertNodePresent('#sch-weekday-wrap').style.display, '');
  await h.change('#sch-weekday', '3');
  await h.input('#sch-time', '04:30');

  const memberCbs = modalRoot.querySelectorAll('.sch-member-cb');
  assert.equal(memberCbs.length, 2);
  await h.change(memberCbs[0], true);
  await h.change('#sch-cover-unlimited', true);
  assert.equal(h.assertNodePresent('#sch-cover-limit').disabled, true);

  h.clearLogs();
  await h.click('#sch-save');
  const putSched = findLastRequest(h, 'PUT', '/admin/api/libraries/lib-u/schedule');
  assert.ok(putSched, 'expected PUT /admin/api/libraries/lib-u/schedule');
  assert.equal(putSched.getHeader('X-FK115-User-Id'), 'u-admin');
  assert.deepEqual(putSched.body, {
    enabled: true,
    frequency: 'weekly',
    weekday: 3,
    timeOfDay: '04:30',
    scanMemberLibraryIds: ['sub-loc'],
    autoBangumi: true,
    autoCoverLimit: -1,
  });

  // Reopen schedule modal (now populated with saved schedule) and click 手动运行 -> posts pipeline without redundant PUT
  await h.click('button[data-lib-schedule="lib-u"]');
  attachValidityStubs(h.assertNodePresent('#modal-root'));
  h.clearLogs();
  await h.click('#sch-run');
  assert.equal(countRequests(h, 'PUT', '/admin/api/libraries/lib-u/schedule'), 0, 'unchanged schedule must not re-PUT before manual run');
  const pipePost = findLastRequest(h, 'POST', '/admin/api/pipelines');
  assert.ok(pipePost, 'expected POST /admin/api/pipelines');
  assert.equal(pipePost.getHeader('X-FK115-User-Id'), 'u-admin');
  assert.deepEqual(pipePost.body, { libraryId: 'lib-u' });
  assert.equal(h.window.location.pathname + h.window.location.search, '/admin?tab=jobs&section=pipelines');
});

test('Admin Libraries action menus drive remote cover confirmation, batch book covers, ComicInfo, batch scan, and force-rematch confirmation', async (t) => {
  const libraries = [
    { id: 'lib-115', name: '115主库', providerType: '115', rootCid: '10', enabled: true, seriesCount: 5, bookCount: 15, comicBytes: 500 },
    {
      id: 'lib-u', name: '纯本地联合库', providerType: 'union', enabled: true, coverPolicy: 'local_first', seriesCount: 4, bookCount: 12, comicBytes: 400,
      unionLayers: [{ memberLibraryId: 'sub-loc', memberLibraryName: '本地子库', providerType: 'local' }],
    },
    { id: 'sub-loc', name: '本地子库', providerType: 'local', rootPath: '/loc', enabled: true, unionParentId: 'lib-u', unionPriority: 0 },
  ];

  const h = await bootSpaHarness({
    url: '/admin?tab=libraries',
    onApi(req) {
      if (req.pathname === '/admin/api/libraries') return libraries.map((l) => ({ ...l }));
      if (req.pathname === '/admin/api/cover-jobs' && req.method === 'POST') return { id: 'cov_1' };
      if (req.pathname === '/admin/api/maintenance-jobs' && req.method === 'POST') return { id: 'maint_1' };
      if (req.pathname === '/admin/api/scans' && req.method === 'POST') return { started: 1, alreadyQueued: 0, failed: 0 };
      if (req.pathname === '/admin/api/libraries/lib-u/union-refresh' && req.method === 'POST') return { ok: true };
      if (req.pathname === '/admin/api/metadata/scrape' && req.method === 'POST') return { ok: true };
      return defaultAdminBoilerplate(req);
    },
  });
  t.after(() => h.dispose());

  // 1. Remote library "提取首卷作为系列封面…" defaults all=false, limit=5, requires confirmModal before POST /admin/api/cover-jobs
  await h.click('button[data-lib-cover="lib-115"]');
  attachValidityStubs(h.assertNodePresent('#modal-root'));
  assert.equal(h.assertNodePresent('#cover-all').checked, false);
  assert.equal(h.assertNodePresent('#cover-limit').value, '5');
  assert.equal(h.assertNodePresent('#cover-unbound').checked, true);

  h.clearLogs();
  await h.click('#cover-start');
  assert.equal(countRequests(h, 'POST', '/admin/api/cover-jobs'), 0, 'remote cover job must wait for confirmModal');
  await h.click('#confirm-ok-btn');

  const coverPost = findLastRequest(h, 'POST', '/admin/api/cover-jobs');
  assert.ok(coverPost, 'expected POST /admin/api/cover-jobs');
  assert.deepEqual(coverPost.body, {
    libraryId: 'lib-115',
    missingUnbound: true,
    all: false,
    limit: 5,
  });
  assert.equal(h.window.location.pathname + h.window.location.search, '/admin?tab=jobs&section=covers');

  // 2. Local-first union library "提取归档卷封面" defaults unmatched-only=false -> includeMatched: true, zero remote confirm modal
  await h.navigateTo('/admin?tab=libraries');
  await h.click('button[data-lib-batch-covers="lib-u"]');
  assert.equal(h.assertNodePresent('#bm-job-unmatched-only').checked, false, 'local_first policy must default includeMatched=true');
  h.clearLogs();
  await h.click('#bm-job-start');
  h.assertNodeAbsent('#confirm-backdrop', 'pure local union must not show remote traffic confirm modal');
  const maintCoverPost = findLastRequest(h, 'POST', '/admin/api/maintenance-jobs');
  assert.ok(maintCoverPost);
  assert.deepEqual(maintCoverPost.body, {
    operation: 'batch_book_covers',
    targetType: 'library',
    targetId: 'lib-u',
    force: false,
    fallbackPage1: true,
    extractPage1: true,
    includeMatched: true,
  });

  // 3. "批量读取 ComicInfo" sends extractPage1 + force flags to POST /admin/api/maintenance-jobs
  await h.navigateTo('/admin?tab=libraries');
  await h.click('button[data-lib-batch-comicinfo="lib-115"]');
  await h.change('#bm-job-extra', true);
  await h.change('#bm-job-force', true);
  h.clearLogs();
  await h.click('#bm-job-start');
  const comicInfoPost = findLastRequest(h, 'POST', '/admin/api/maintenance-jobs');
  assert.ok(comicInfoPost);
  assert.deepEqual(comicInfoPost.body, {
    operation: 'batch_comicinfo',
    targetType: 'library',
    targetId: 'lib-115',
    force: true,
    extractPage1: true,
  });
  assert.equal(h.window.location.pathname + h.window.location.search, '/admin?tab=jobs&section=maint');

  // 4. Batch scan submits physical library to POST /admin/api/scans and union library to POST .../union-refresh
  await h.navigateTo('/admin?tab=libraries');
  await h.change('input[data-lib-select="lib-115"]', true);
  await h.change('input[data-lib-select="lib-u"]', true);
  h.clearLogs();
  await h.click('#lib-batch-scan');
  const scanPost = findLastRequest(h, 'POST', '/admin/api/scans');
  assert.ok(scanPost);
  assert.deepEqual(scanPost.body, { libraryIds: ['lib-115'] });
  assert.equal(scanPost.getHeader('X-FK115-User-Id'), 'u-admin');
  const unionRefreshPost = findLastRequest(h, 'POST', '/admin/api/libraries/lib-u/union-refresh');
  assert.ok(unionRefreshPost);

  // 5. Batch force rematch requires confirmModal before POST /admin/api/metadata/scrape
  await h.navigateTo('/admin?tab=libraries');
  await h.change('input[data-lib-select="lib-115"]', true);
  h.clearLogs();
  await h.click('button[data-lib-batch-scrape="force"]');
  assert.equal(countRequests(h, 'POST', '/admin/api/metadata/scrape'), 0, 'force rematch must wait for confirmModal');
  await h.click('#confirm-ok-btn');
  const forceScrape = findLastRequest(h, 'POST', '/admin/api/metadata/scrape');
  assert.ok(forceScrape);
  assert.deepEqual(forceScrape.body, { libraryIds: ['lib-115'], mode: 'force', allowOnline: false });
});

test('Admin Jobs page cancels active pipeline/scan/scrape/cover jobs and stops polling when idle or navigating away', async (t) => {
  let pipelines = [
    { id: 'pl-1', libraryId: 'lib-1', libraryName: '本地库', providerType: 'local', triggerType: 'sweep', stage: 'scanning', status: 'running', summary: '扫描中' },
  ];
  let scans = [
    { id: 'sc-1', libraryId: 'lib-1', libraryName: '本地库', providerType: 'local', status: 'running', directoriesSeen: 2, seriesSeen: 5, booksSeen: 10 },
  ];
  let extRuns = [
    { id: 'ext-1', libraryIds: ['lib-1'], libraryName: '本地库', mode: 'incremental', status: 'running', totalSeries: 10, processedSeries: 3, matchedCount: 2, unmatchedCount: 1, skippedCount: 0 },
  ];
  let covers = [
    { id: 'cov-1', libraryId: 'lib-1', libraryName: '本地库', status: 'running', totalSeries: 10, processedSeries: 4, generatedCount: 4, skippedCount: 0, failedCount: 0 },
  ];

  const h = await bootSpaHarness({
    url: '/admin?tab=jobs',
    onApi(req) {
      if (req.pathname === '/admin/api/pipelines' && req.method === 'GET') return pipelines.map((x) => ({ ...x }));
      if (req.pathname === '/admin/api/scans' && req.method === 'GET') return scans.map((x) => ({ ...x }));
      if (req.pathname === '/admin/api/metadata/scrape-runs' && req.method === 'GET') return extRuns.map((x) => ({ ...x }));
      if (req.pathname === '/admin/api/cover-jobs' && req.method === 'GET') return covers.map((x) => ({ ...x }));
      if (req.pathname === '/admin/api/pipelines/pl-1/cancel' && req.method === 'POST') {
        pipelines = [{ ...pipelines[0], status: 'canceled' }];
        return { ok: true };
      }
      if (req.pathname === '/admin/api/scans/sc-1/cancel' && req.method === 'POST') {
        scans = [{ ...scans[0], status: 'canceled' }];
        return { ok: true };
      }
      if (req.pathname === '/admin/api/metadata/scrape-runs/ext-1/cancel' && req.method === 'POST') {
        extRuns = [{ ...extRuns[0], status: 'canceled' }];
        return { ok: true };
      }
      if (req.pathname === '/admin/api/cover-jobs/cov-1/cancel' && req.method === 'POST') {
        covers = [{ ...covers[0], status: 'canceled' }];
        return { ok: true };
      }
      return defaultAdminBoilerplate(req);
    },
  });
  t.after(() => h.dispose());

  // 1. Active jobs schedule 2400ms deterministic poll
  assert.match(h.assertNodePresent('#admin-tab-body').textContent, /检测到运行中任务，正在自动同步进度/);
  h.clearLogs();
  await h.advanceTime(2399);
  assert.equal(countRequests(h, 'GET', '/admin/api/pipelines'), 0);
  await h.advanceTime(1);
  assert.equal(countRequests(h, 'GET', '/admin/api/pipelines'), 1, 'active jobs must poll after 2400ms');

  // 2. Cancel all 4 active jobs via their real cancel buttons
  h.clearLogs();
  await h.click('button[data-cancel-pipeline="pl-1"]');
  assert.ok(findLastRequest(h, 'POST', '/admin/api/pipelines/pl-1/cancel'));

  await h.click('button[data-cancel-scan="sc-1"]');
  assert.ok(findLastRequest(h, 'POST', '/admin/api/scans/sc-1/cancel'));

  await h.click('button[data-cancel-extmeta-run="ext-1"]');
  assert.ok(findLastRequest(h, 'POST', '/admin/api/metadata/scrape-runs/ext-1/cancel'));

  await h.click('button[data-cancel-cover="cov-1"]');
  assert.ok(findLastRequest(h, 'POST', '/admin/api/cover-jobs/cov-1/cancel'));

  // 3. Once all jobs are canceled/idle, polling stops completely (0 requests across 6000ms)
  assert.match(h.assertNodePresent('#admin-tab-body').textContent, /当前无运行中任务/);
  h.clearLogs();
  await h.advanceTime(6000);
  assert.equal(countRequests(h, 'GET', '/admin/api/pipelines'), 0, 'idle jobs view must NOT poll in background');

  // 4. Re-activate a job, verify navigating away from /admin?tab=jobs stops polling immediately
  pipelines = [{ ...pipelines[0], status: 'running' }];
  await h.click('#jobs-refresh-btn');
  await h.navigateTo('/admin?tab=overview');
  h.clearLogs();
  await h.advanceTime(6000);
  assert.equal(countRequests(h, 'GET', '/admin/api/pipelines'), 0, 'navigating away must cancel scheduled job poll');
});
