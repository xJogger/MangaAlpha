'use strict';

const test = require('node:test');
const assert = require('node:assert/strict');
const {
  bootSpaHarness,
  mockResponse,
  createDeferred,
  DomEvent,
} = require('./lib/spa-test-harness.cjs');
const {
  SETTINGS_LINK,
  STOP_LINK,
  makeAccountMeFixture,
  createBaseApi,
  makeOneShotDetailFixture,
  makeBookDetailFixture,
} = require('./helpers/ui-mobile-shell-test-helpers.cjs');

// ---------------------------------------------------------------------------
// 1. Android Client Bridge, Shell Settings/Stop, Language & Folder Picker
// ---------------------------------------------------------------------------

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

// ---------------------------------------------------------------------------
// 2. Reader-Return Silent Refresh, Optimistic Final Page, Stale Guards & Infinite Scroll
// ---------------------------------------------------------------------------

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

// ---------------------------------------------------------------------------
// 3. Pending Progress Queue, SessionStorage Migration, NAS Clock Skew & TSID Flush
// ---------------------------------------------------------------------------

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

// ---------------------------------------------------------------------------
// 4. bfcache pageshow 8000ms Timeout, Protected DOM Masking & Visibility Auth Guard
// ---------------------------------------------------------------------------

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
