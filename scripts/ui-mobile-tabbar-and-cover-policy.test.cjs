'use strict';

const test = require('node:test');
const assert = require('node:assert/strict');
const {
  bootSpaHarness,
  mockResponse,
  DomEvent,
  MockBlob,
} = require('./lib/spa-test-harness.cjs');

/**
 * Attaches HTML5 constraint validation helpers (`checkValidity`/`reportValidity`)
 * to form controls inside a container for modals that invoke native validity checks.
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

function findRequests(h, method, pathname) {
  const upper = String(method || '').toUpperCase();
  return h.requests.filter((r) => (!upper || r.method === upper) && r.pathname === pathname);
}

function findLastRequest(h, method, pathname) {
  const list = findRequests(h, method, pathname);
  return list.length > 0 ? list[list.length - 1] : null;
}

function dispatchFocusIn(el) {
  el.focus();
  el.dispatchEvent(new DomEvent('focusin', { bubbles: true, cancelable: false }));
}

function dispatchFocusOut(el, nextActiveEl = null) {
  el.blur();
  if (nextActiveEl) nextActiveEl.focus();
  el.dispatchEvent(new DomEvent('focusout', { bubbles: true, cancelable: false }));
}

function assertMobileTabbarState(doc, expectedTabs, expectedActiveKey, contextLabel) {
  const nav = doc.getElementById('mobile-tabbar');
  assert.ok(nav, `${contextLabel}: expected #mobile-tabbar to be rendered`);
  const items = nav.querySelectorAll('.mobile-tabbar-item');
  assert.equal(items.length, 5, `${contextLabel}: expected exact 5 mobile tabbar items`);

  const actualMeta = items.map((a) => {
    const labelEl = a.querySelector('.mobile-tabbar-label');
    assert.ok(labelEl, `${contextLabel}: expected .mobile-tabbar-label inside mobile tabbar item`);
    return {
      key: a.getAttribute('data-mobile-tab'),
      href: a.getAttribute('href'),
      label: labelEl.textContent.trim(),
    };
  });
  assert.deepEqual(actualMeta, expectedTabs, `${contextLabel}: mobile tabbar items mismatch`);

  for (const item of items) {
    const tabKey = item.getAttribute('data-mobile-tab');
    const shouldBeActive = expectedActiveKey !== null && tabKey === expectedActiveKey;
    assert.equal(
      item.classList.contains('active'),
      shouldBeActive,
      `${contextLabel}: tab "${tabKey}" .active expected ${shouldBeActive}`,
    );
    assert.equal(
      item.getAttribute('aria-current'),
      shouldBeActive ? 'page' : null,
      `${contextLabel}: tab "${tabKey}" aria-current expected ${shouldBeActive ? '"page"' : 'null'}`,
    );
  }
}

async function clickLibraryActionItem(h, itemOrSelector) {
  const item = typeof itemOrSelector === 'string'
    ? h.assertNodePresent(itemOrSelector)
    : h.assertNodePresent(itemOrSelector);
  const menu = item.closest('.action-menu');
  if (menu) {
    const trigger = h.assertNodePresent(menu.querySelector('.action-menu-trigger'), 'expected .action-menu-trigger');
    await h.click(trigger);
    assert.equal(trigger.getAttribute('aria-expanded'), 'true');
  }
  await h.click(item);
}

function defaultAdminJobsFallback(req) {
  if (req.pathname === '/admin/api/pipelines') return [];
  if (req.pathname === '/admin/api/scans') return [];
  if (req.pathname === '/admin/api/bangumi/runs') return [];
  if (req.pathname === '/admin/api/metadata/scrape-runs') return [];
  if (req.pathname === '/admin/api/cover-jobs' && req.method === 'GET') return [];
  if (req.pathname === '/admin/api/maintenance-jobs' && req.method === 'GET') return [];
  if (req.pathname === '/admin/api/kobo/queue') return null;
  if (req.pathname === '/admin/api/ingest-logs') return [];
  return undefined;
}

function defaultAdminCommonFallback(req) {
  if (req.pathname === '/admin/api/update/status') {
    return { currentVersion: 'v4.0.0', supported: false, hasUpdate: false };
  }
  if (req.pathname === '/admin/api/webdav-accounts') return [];
  if (req.pathname === '/admin/api/gdrive-accounts') return [];
  if (req.pathname === '/admin/api/remote-accounts') return [];
  if (req.pathname === '/admin/api/schedules') return { timezone: 'UTC', schedules: {} };
  if (req.pathname === '/admin/api/sweep-prefs') return { prefs: {} };
  if (req.pathname === '/admin/api/metadata/overview') return { sources: [], libraryChains: {} };
  if (req.pathname === '/admin/api/retained-records') return { items: [], total: 0 };
  if (req.pathname === '/admin/api/feedback/config') return { enabled: false };
  return defaultAdminJobsFallback(req);
}

function createRouteFixtureApi(userObj) {
  const sampleSeries = {
    id: 's-1',
    libraryId: 'lib-1',
    name: 'Sample Series',
    booksCount: 2,
    booksUnreadCount: 1,
    booksReadCount: 1,
    metadata: { title: '示例作品', status: 'ONGOING', authors: [], genres: [], tags: [] },
  };
  const sampleBook = {
    id: 'b-1',
    seriesId: 's-1',
    libraryId: 'lib-1',
    name: 'Vol 01.cbz',
    number: 1,
    media: { status: 'READY', pagesCount: 20, mediaType: 'application/zip' },
    metadata: { title: '第 1 卷', number: '1', numberSort: 1, authors: [] },
  };
  return (req) => {
    if (req.pathname === '/api/v1/libraries') {
      return [{ id: 'lib-1', name: '本地书库', providerType: 'local', enabled: true }];
    }
    if (req.pathname === '/api/v1/collections') {
      return { content: [{ id: 'col-1', name: '精选收藏', ordered: false, seriesIds: ['s-1'] }], totalElements: 1 };
    }
    if (req.pathname === '/api/v1/collections/col-1') {
      return { id: 'col-1', name: '精选收藏', ordered: false, seriesIds: ['s-1'] };
    }
    if (req.pathname === '/api/v1/collections/col-1/series') {
      return { content: [sampleSeries], totalElements: 1 };
    }
    if (req.pathname === '/api/v1/readlists') {
      return { content: [{ id: 'rl-1', name: '周末清单', summary: '', ordered: true, bookIds: ['b-1'] }], totalElements: 1 };
    }
    if (req.pathname === '/api/v1/readlists/rl-1') {
      return { id: 'rl-1', name: '周末清单', summary: '', ordered: true, bookIds: ['b-1'] };
    }
    if (req.pathname === '/api/v1/readlists/rl-1/books') {
      return { content: [sampleBook], totalElements: 1 };
    }
    if (req.pathname === '/admin/api/series/s-1/detail') {
      return {
        series: sampleSeries,
        library: { id: 'lib-1', name: '本地书库', providerType: 'local', enabled: true },
        books: [sampleBook],
        bookExtras: {},
        totalBooks: 1,
        hasMoreBooks: false,
      };
    }
    if (req.pathname === '/api/v1/series/s-1/collections') return [];
    if (req.pathname === '/admin/api/series/s-1/retained-records') return { items: [] };
    if (req.pathname === '/admin/api/books/b-1/detail') {
      return {
        book: sampleBook,
        series: sampleSeries,
        library: { id: 'lib-1', name: '本地书库', providerType: 'local', enabled: true },
      };
    }
    if (req.pathname === '/api/v1/books/b-1/readlists') return [];
    if (req.pathname === '/admin/api/books/b-1/retained-records') return { items: [] };
    if (req.pathname === '/admin/api/me') {
      return {
        user: userObj,
        authorizedLibraries: [{ id: 'lib-1', name: '本地书库', providerType: 'local', hidden: false }],
        hiddenLibraryIds: [],
        visibleLibraries: [{ id: 'lib-1', name: '本地书库', providerType: 'local' }],
        preferences: { lowBandwidthPolicy: 'off' },
      };
    }
    if (req.pathname === '/admin/api/auth/api-keys') return [];
    if (req.pathname === '/admin/api/me/devices') return { devices: [] };
    if (req.pathname === '/admin/api/me/kobo/devices') return { devices: [], models: [], koboBaseUrl: '' };
    if (req.pathname === '/admin/api/bangumi/tracker') return null;
    return defaultAdminCommonFallback(req);
  };
}

// ---------------------------------------------------------------------------
// 1. Mobile 5-Tab Bottom Navigation, Full-Route Accessibility, Slim Search & Keyboard
// ---------------------------------------------------------------------------

test('mobile 5-Tab navigation enforces exact 5 tabs, .active, and aria-current="page" across all routes for admin and non-admin', async (t) => {
  const adminTabs = [
    { key: 'home', href: '/', label: '书架' },
    { key: 'libraries', href: '/libraries', label: '书库' },
    { key: 'booklists', href: '/collections', label: '书单' },
    { key: 'history', href: '/history', label: '历史' },
    { key: 'admin', href: '/admin', label: '管理' },
  ];

  const adminUser = {
    id: 'u-admin',
    username: 'root',
    role: 'admin',
    isAdmin: true,
    allowNsfw: true,
    showNsfw: false,
  };
  const adminHarness = await bootSpaHarness({
    url: '/',
    innerWidth: 390,
    innerHeight: 844,
    isTouchDevice: true,
    auth: {
      userId: 'u-admin',
      username: 'root',
      role: 'admin',
      isAdmin: true,
      allowNsfw: true,
      showNsfw: false,
    },
    onApi: createRouteFixtureApi(adminUser),
  });
  t.after(() => adminHarness.dispose());

  // Desktop topnav remains 100% intact for admin
  const topnav = adminHarness.assertNodePresent('.topnav', 'expected desktop .topnav');
  assert.deepEqual(
    topnav.querySelectorAll('a').map((a) => [a.getAttribute('href'), a.textContent.trim()]),
    [
      ['/', '书架'],
      ['/libraries', '浏览书库'],
      ['/collections', '收藏夹'],
      ['/readlists', '阅读列表'],
      ['/history', '历史'],
      ['/admin', '管理后台'],
    ],
  );

  // Full admin route matrix
  const adminRoutes = [
    ['/', 'home'],
    ['/libraries', 'libraries'],
    ['/libraries/lib-1', 'libraries'],
    ['/series/s-1', 'libraries'],
    ['/book/b-1', 'libraries'],
    ['/collections', 'booklists'],
    ['/collections/col-1', 'booklists'],
    ['/readlists', 'booklists'],
    ['/readlists/rl-1', 'booklists'],
    ['/history', 'history'],
    ['/admin', 'admin'],
    ['/account', null],
  ];

  for (const [routePath, expectedActive] of adminRoutes) {
    if (adminHarness.window.location.pathname !== routePath) {
      await adminHarness.navigateTo(routePath);
    }
    assertMobileTabbarState(adminHarness.document, adminTabs, expectedActive, `admin ${routePath}`);
    if (routePath === '/account') {
      const userPill = adminHarness.assertNodePresent('.user-pill', 'admin /account must render .user-pill');
      assert.equal(userPill.classList.contains('active'), true);
    }
  }

  // Non-admin 5th tab is 我的 -> /account and desktop topnav ends with 账号设置 -> /account
  const userTabs = [
    { key: 'home', href: '/', label: '书架' },
    { key: 'libraries', href: '/libraries', label: '书库' },
    { key: 'booklists', href: '/collections', label: '书单' },
    { key: 'history', href: '/history', label: '历史' },
    { key: 'account', href: '/account', label: '我的' },
  ];
  const normalUser = {
    id: 'u-alice',
    username: 'alice',
    role: 'user',
    isAdmin: false,
    allowNsfw: false,
    showNsfw: false,
  };
  const userHarness = await bootSpaHarness({
    url: '/',
    innerWidth: 390,
    innerHeight: 844,
    isTouchDevice: true,
    auth: {
      userId: 'u-alice',
      username: 'alice',
      role: 'user',
      isAdmin: false,
      allowNsfw: false,
      showNsfw: false,
    },
    onApi: createRouteFixtureApi(normalUser),
  });
  t.after(() => userHarness.dispose());

  const userTopnav = userHarness.assertNodePresent('.topnav', 'expected desktop .topnav for non-admin');
  const userTopnavLinks = userTopnav.querySelectorAll('a').map((a) => [a.getAttribute('href'), a.textContent.trim()]);
  assert.deepEqual(userTopnavLinks[5], ['/account', '账号设置']);

  const userRoutes = [
    ['/', 'home'],
    ['/libraries', 'libraries'],
    ['/libraries/lib-1', 'libraries'],
    ['/collections', 'booklists'],
    ['/collections/col-1', 'booklists'],
    ['/readlists', 'booklists'],
    ['/readlists/rl-1', 'booklists'],
    ['/history', 'history'],
    ['/account', 'account'],
  ];

  for (const [routePath, expectedActive] of userRoutes) {
    if (userHarness.window.location.pathname !== routePath) {
      await userHarness.navigateTo(routePath);
    }
    assertMobileTabbarState(userHarness.document, userTabs, expectedActive, `user ${routePath}`);
  }

  // Non-admin visiting /admin redirects to /account and activates the 我的 tab (never exposes admin tab)
  await userHarness.navigateTo('/admin');
  assert.equal(userHarness.window.location.pathname, '/account');
  assertMobileTabbarState(userHarness.document, userTabs, 'account', 'user redirected /admin -> /account');
});

test('mobile slim search button toggles .topbar.mobile-search-open, updates aria-expanded, focuses input, and auto-expands on non-empty query', async (t) => {
  const h = await bootSpaHarness({
    url: '/',
    innerWidth: 390,
    innerHeight: 844,
    isTouchDevice: true,
    onApi(req) {
      if (req.pathname === '/api/v1/libraries') {
        return [{ id: 'lib-1', name: '主书库', providerType: 'local', enabled: true }];
      }
      return undefined;
    },
  });
  t.after(() => h.dispose());

  const topbar = h.assertNodePresent('.topbar');
  const searchBtn = h.assertNodePresent('#mobile-search-toggle-btn');
  const searchInput = h.assertNodePresent('#global-search-input');

  assert.equal(topbar.classList.contains('mobile-search-open'), false);
  assert.equal(searchBtn.getAttribute('aria-expanded'), 'false');
  assert.equal(searchBtn.getAttribute('aria-controls'), 'global-search-form');

  await h.click(searchBtn);
  assert.equal(topbar.classList.contains('mobile-search-open'), true);
  assert.equal(searchBtn.getAttribute('aria-expanded'), 'true');
  assert.equal(h.document.activeElement, searchInput);

  await h.click(searchBtn);
  assert.equal(topbar.classList.contains('mobile-search-open'), false);
  assert.equal(searchBtn.getAttribute('aria-expanded'), 'false');

  // Submitting search navigates to /libraries?q=jojo and starts expanded on mobile
  await h.click(searchBtn);
  await h.input(searchInput, 'jojo');
  await h.submit('#global-search-form');

  assert.equal(h.window.location.pathname, '/libraries');
  assert.equal(h.window.location.search, '?q=jojo');
  const nextTopbar = h.assertNodePresent('.topbar');
  const nextSearchBtn = h.assertNodePresent('#mobile-search-toggle-btn');
  const nextSearchInput = h.assertNodePresent('#global-search-input');
  assert.equal(nextTopbar.classList.contains('mobile-search-open'), true);
  assert.equal(nextSearchBtn.getAttribute('aria-expanded'), 'true');
  assert.equal(nextSearchInput.value, 'jojo');
});

test('soft keyboard focusin/focusout and visualViewport height shrink mount/remove html.kb-typing and sync --vvh', async (t) => {
  const h = await bootSpaHarness({
    url: '/',
    innerWidth: 390,
    innerHeight: 844,
    isTouchDevice: true,
  });
  t.after(() => h.dispose());

  const htmlEl = h.document.documentElement;
  assert.equal(htmlEl.classList.contains('kb-typing'), false);
  assert.equal(htmlEl.style.getPropertyValue('--vvh'), '844px');

  // Expand slim search and focus editable input -> kb-typing mounted immediately
  await h.click('#mobile-search-toggle-btn');
  const searchInput = h.assertNodePresent('#global-search-input');
  dispatchFocusIn(searchInput);
  assert.equal(htmlEl.classList.contains('kb-typing'), true);

  // Soft keyboard shrinks visualViewport height -> RAF updates --vvh
  h.window.visualViewport.height = 472;
  h.window.visualViewport.dispatchEvent(new DomEvent('resize', { bubbles: false }));
  await h.stepRaf();
  assert.equal(htmlEl.style.getPropertyValue('--vvh'), '472px');

  // Rapid focus transfer to another editable input within 120ms cancels blur removal
  const secondInput = h.document.createElement('input');
  secondInput.type = 'text';
  h.document.body.appendChild(secondInput);
  dispatchFocusOut(searchInput, h.document.body);
  await h.advanceTime(60);
  assert.equal(htmlEl.classList.contains('kb-typing'), true, 'kb-typing must stay mounted during 120ms blur debounce');
  dispatchFocusIn(secondInput);
  await h.advanceTime(200);
  assert.equal(htmlEl.classList.contains('kb-typing'), true, 'transferring focus to another editable field must cancel blur cleanup');

  // Blurring editable input and restoring visualViewport height removes kb-typing after 120ms and restores --vvh
  dispatchFocusOut(secondInput, h.document.body);
  h.window.visualViewport.height = 844;
  h.window.visualViewport.dispatchEvent(new DomEvent('resize', { bubbles: false }));
  await h.advanceTime(60);
  assert.equal(htmlEl.classList.contains('kb-typing'), true);
  await h.advanceTime(60);
  await h.stepRaf();
  assert.equal(htmlEl.classList.contains('kb-typing'), false);
  assert.equal(htmlEl.style.getPropertyValue('--vvh'), '844px');

  // Non-editable inputs (checkbox, readonly input, disabled input) must never mount kb-typing
  const checkbox = h.document.createElement('input');
  checkbox.type = 'checkbox';
  const readonlyInput = h.document.createElement('input');
  readonlyInput.type = 'text';
  readonlyInput.readOnly = true;
  const disabledInput = h.document.createElement('input');
  disabledInput.type = 'text';
  disabledInput.disabled = true;
  const textarea = h.document.createElement('textarea');
  h.document.body.appendChild(checkbox);
  h.document.body.appendChild(readonlyInput);
  h.document.body.appendChild(disabledInput);
  h.document.body.appendChild(textarea);

  dispatchFocusIn(checkbox);
  assert.equal(htmlEl.classList.contains('kb-typing'), false);
  dispatchFocusIn(readonlyInput);
  assert.equal(htmlEl.classList.contains('kb-typing'), false);
  dispatchFocusIn(disabledInput);
  assert.equal(htmlEl.classList.contains('kb-typing'), false);

  // Focusing an editable textarea mounts kb-typing, and focusing a non-editable control immediately clears it
  dispatchFocusIn(textarea);
  assert.equal(htmlEl.classList.contains('kb-typing'), true);
  dispatchFocusIn(checkbox);
  assert.equal(htmlEl.classList.contains('kb-typing'), false);
});

test('collections and readlists render dual-state segmented capsule switch, keep direct routes, and use coverThumbURL', async (t) => {
  const h = await bootSpaHarness({
    url: '/collections',
    localStorage: {
      fk115_cover_ver_u1: '1700000000000',
      fk115_cover_nsfw_u1: 'false',
      fk115_cover_ver_u2: '1700000000500',
      fk115_cover_nsfw_u2: 'false',
      fk115_cover_user_id: 'u1',
    },
    auth: { userId: 'u1', username: 'admin', isAdmin: true, allowNsfw: true, showNsfw: false },
    onApi(req) {
      if (req.pathname === '/api/v1/collections') {
        return { content: [{ id: 'col-1', name: '精选收藏', ordered: false, seriesIds: ['s1'] }], totalElements: 1 };
      }
      if (req.pathname === '/api/v1/readlists') {
        return { content: [{ id: 'rl-1', name: '连载清单', summary: '测试', ordered: true, bookIds: ['b1'] }], totalElements: 1 };
      }
      return undefined;
    },
  });
  t.after(() => h.dispose());

  const colTabs = h.document.querySelectorAll('.org-booklist-tab');
  assert.deepEqual(
    colTabs.map((tab) => ({
      href: tab.getAttribute('href'),
      text: tab.textContent.trim(),
      active: tab.classList.contains('active'),
      selected: tab.getAttribute('aria-selected'),
    })),
    [
      { href: '/collections', text: '收藏夹', active: true, selected: 'true' },
      { href: '/readlists', text: '阅读列表', active: false, selected: 'false' },
      { href: '/page-favorites', text: '单页收藏', active: false, selected: 'false' },
    ],
  );
  const colImg = h.assertNodePresent('.poster-thumb img', 'expected collection cover image');
  assert.equal(
    colImg.getAttribute('src'),
    '/api/v1/collections/col-1/thumbnail?u=u1&v=1700000000000&defer=1&placeholder=1',
  );

  // Clicking the segmented capsule tab navigates directly to /readlists
  await h.click('a[data-booklist-tab="readlists"]');
  assert.equal(h.window.location.pathname, '/readlists');
  const rlTabs = h.document.querySelectorAll('.org-booklist-tab');
  assert.deepEqual(
    rlTabs.map((tab) => ({
      href: tab.getAttribute('href'),
      text: tab.textContent.trim(),
      active: tab.classList.contains('active'),
      selected: tab.getAttribute('aria-selected'),
    })),
    [
      { href: '/collections', text: '收藏夹', active: false, selected: 'false' },
      { href: '/readlists', text: '阅读列表', active: true, selected: 'true' },
      { href: '/page-favorites', text: '单页收藏', active: false, selected: 'false' },
    ],
  );
  const rlImg = h.assertNodePresent('.poster-thumb img', 'expected readlist cover image');
  assert.equal(
    rlImg.getAttribute('src'),
    '/api/v1/readlists/rl-1/thumbnail?u=u1&v=1700000000000&defer=1&placeholder=1',
  );
  const booklistTab = h.assertNodePresent('a[data-mobile-tab="booklists"]');
  assert.equal(booklistTab.classList.contains('active'), true);
  assert.equal(booklistTab.getAttribute('aria-current'), 'page');
});

// ---------------------------------------------------------------------------
// 2. Global Settings: default_cover_policy, eink_server_offload_enabled & Cache Bust
// ---------------------------------------------------------------------------

test('admin system settings renders & saves default_cover_policy + eink_server_offload_enabled and calls bumpCoverVersion', async (t) => {
  let failNextPut = false;
  const currentSettings = {
    default_cover_policy: 'local_first',
    eink_server_offload_enabled: 'true',
    api_rate_per_second: '1',
    api_rate_burst: '1',
    downurl_ttl_seconds: '1200',
    page_prefetch_count: '2',
    volume_index_prefetch_remaining_pages: '10',
    volume_index_prefetch_enabled: 'false',
  };

  const h = await bootSpaHarness({
    url: '/admin?tab=settings',
    localStorage: {
      'fk115_cover_ver_u-admin': '1700000000000',
      'fk115_cover_nsfw_u-admin': 'true',
      fk115_cover_user_id: 'u-admin',
    },
    onApi(req) {
      if (req.pathname === '/admin/api/cache') return { entries: [] };
      if (req.pathname === '/admin/api/settings' && req.method === 'GET') return { ...currentSettings };
      if (req.pathname === '/admin/api/settings' && req.method === 'PUT') {
        if (failNextPut) {
          failNextPut = false;
          return mockResponse(500, { message: '保存系统设置失败' });
        }
        Object.assign(currentSettings, req.body);
        return { ok: true };
      }
      if (req.pathname === '/admin/api/diagnostics') return { status: {}, events: [] };
      if (req.pathname === '/admin/api/archive-passwords') return { groups: [], totalBindings: 0 };
      return defaultAdminCommonFallback(req);
    },
  });
  t.after(() => h.dispose());

  const body = h.assertNodePresent('#admin-tab-body');
  const policySel = h.assertNodePresent('#sys-default-cover-policy');
  const offloadCb = h.assertNodePresent('#sys-eink-server-offload');
  assert.equal(policySel.value, 'local_first');
  assert.equal(offloadCb.checked, true);
  assert.match(body.textContent, /未提取第 1 页时自动用外源封面兜底/);
  assert.match(body.textContent, /电纸书服务端实时算力卸载/);

  const coverVerBefore = h.MA.state.coverVer;
  assert.equal(coverVerBefore, 1700000000000);
  h.MA.state.taxonomies.loaded = true;

  await h.change(policySel, 'metadata_first');
  await h.change(offloadCb, false);
  await h.submit('#sys-settings-form');

  const putCall = findLastRequest(h, 'PUT', '/admin/api/settings');
  assert.ok(putCall, 'expected PUT /admin/api/settings');
  assert.equal(putCall.getHeader('X-FK115-UI'), '1');
  assert.equal(putCall.getHeader('X-FK115-User-Id'), 'u-admin');
  assert.equal(putCall.body.default_cover_policy, 'metadata_first');
  assert.equal(putCall.body.eink_server_offload_enabled, 'false');

  const coverVerAfter = h.MA.state.coverVer;
  assert.ok(coverVerAfter > coverVerBefore, 'saving default_cover_policy must bump coverVer');
  assert.equal(h.localStorage.getItem('fk115_cover_ver_u-admin'), String(coverVerAfter));
  assert.equal(h.MA.state.auth.defaultCoverPolicy, 'metadata_first');
  assert.equal(h.MA.state.taxonomies.loaded, false);
  assert.equal(
    h.MA.shelf.coverThumbURL('series', 's1'),
    `/api/v1/series/s1/thumbnail?u=u-admin&v=${coverVerAfter}&defer=1&placeholder=1`,
  );

  // Failed PUT must NOT bump coverVer and must surface error toast
  failNextPut = true;
  await h.submit('#sys-settings-form');
  assert.equal(h.MA.state.coverVer, coverVerAfter, 'failed settings save must not bump coverVer');
  assert.ok(h.toastHistory.some((item) => item.kind === 'error' && item.text.includes('保存系统设置失败')));
});

// ---------------------------------------------------------------------------
// 3. Library / Union coverPolicy + Instant Cache Bust + Remote 4B Double-Confirm
// ---------------------------------------------------------------------------

function createLibraryPolicyFixtures() {
  return [
    { id: 'lib-local', name: '本地库', providerType: 'local', rootPath: '/comics', enabled: true, coverPolicy: '' },
    { id: 'lib-115', name: '115网盘', providerType: '115', rootCid: '123', enabled: true, coverPolicy: 'local_first' },
    { id: 'lib-wd', name: 'WebDAV库', providerType: 'webdav', rootPath: '/dav', enabled: true, coverPolicy: '' },
    {
      id: 'lib-union-local',
      name: '纯本地联合',
      providerType: 'union',
      enabled: true,
      coverPolicy: '',
      unionLayers: [{ memberLibraryId: 'sub-l1', memberLibraryName: '本地A', providerType: 'local' }],
    },
    {
      id: 'lib-union-mixed',
      name: '含网盘联合',
      providerType: 'union',
      enabled: true,
      coverPolicy: 'metadata_first',
      unionLayers: [
        { memberLibraryId: 'sub-l2', memberLibraryName: '本地B', providerType: 'local' },
        { memberLibraryId: 'sub-r1', memberLibraryName: '网盘C', providerType: '115' },
      ],
    },
    { id: 'sub-l1', name: '本地A', providerType: 'local', rootPath: '/a', enabled: true, unionParentId: 'lib-union-local' },
    { id: 'sub-l2', name: '本地B', providerType: 'local', rootPath: '/b', enabled: true, unionParentId: 'lib-union-mixed' },
    { id: 'sub-r1', name: '网盘C', providerType: '115', rootCid: '999', enabled: true, unionParentId: 'lib-union-mixed' },
  ];
}

test('library & union modals support coverPolicy, show union non-penetration hint, and bumpCoverVersion on change', async (t) => {
  const libraries = createLibraryPolicyFixtures();

  const h = await bootSpaHarness({
    url: '/admin?tab=libraries',
    localStorage: {
      'fk115_cover_ver_u-admin': '1700000000000',
      'fk115_cover_nsfw_u-admin': 'true',
      fk115_cover_user_id: 'u-admin',
    },
    onApi(req) {
      if (req.pathname === '/admin/api/libraries' && req.method === 'GET') return libraries;
      if (req.pathname === '/admin/api/libraries' && req.method === 'POST') return { id: 'lib-new', ...req.body };
      if (req.pathname.startsWith('/admin/api/libraries/') && req.method === 'PUT') return { ok: true };
      if (req.pathname === '/admin/api/localfs/probe' && req.method === 'POST') return { watchSupported: false };
      return defaultAdminCommonFallback(req);
    },
  });
  t.after(() => h.dispose());

  let lastCoverVer = h.MA.state.coverVer;
  assert.equal(lastCoverVer, 1700000000000);

  // 1. Create library modal shows union hint when provider=union & sends coverPolicy + bumps coverVer
  await h.click('#lib-create-open-btn');
  h.assertNodePresent('#nl-cover-policy');
  await h.change('#nl-provider', 'union');
  const createHint = h.assertNodePresent('#nl-cover-policy-hint');
  assert.match(createHint.textContent, /联合库按自身策略生效，不穿透子库设置/);

  await h.change('#nl-provider', 'local');
  await h.input('#nl-name', '新本地库');
  await h.input('#nl-local-path', '/new-local');
  await h.change('#nl-cover-policy', 'local_first');
  await h.click('#nl-create-btn');

  const createCall = findLastRequest(h, 'POST', '/admin/api/libraries');
  assert.ok(createCall, 'expected POST /admin/api/libraries');
  assert.equal(createCall.body.coverPolicy, 'local_first');
  assert.ok(h.MA.state.coverVer > lastCoverVer, 'creating library with explicit coverPolicy must bump coverVer');
  lastCoverVer = h.MA.state.coverVer;

  // 2. Edit physical library without changing coverPolicy omits coverPolicy and preserves coverVer
  const findEditBtn = (id) => {
    const found = h.document.querySelectorAll('button[data-lib-edit]').find((btn) => {
      try {
        return JSON.parse(btn.getAttribute('data-lib-edit') || '{}').id === id;
      } catch (_) {
        return false;
      }
    });
    assert.ok(found, `expected edit button for ${id}`);
    return found;
  };

  await clickLibraryActionItem(h, findEditBtn('lib-115'));
  assert.equal(h.assertNodePresent('#el-cover-policy').value, 'local_first');
  await h.click('#el-save');
  const unchangedPut = findLastRequest(h, 'PUT', '/admin/api/libraries/lib-115');
  assert.ok(unchangedPut, 'expected PUT /admin/api/libraries/lib-115');
  assert.equal(Object.prototype.hasOwnProperty.call(unchangedPut.body, 'coverPolicy'), false);
  assert.equal(h.MA.state.coverVer, lastCoverVer, 'unchanged coverPolicy must not bump coverVer');

  // 3. Edit physical library: changing coverPolicy sends coverPolicy & bumps coverVer
  await clickLibraryActionItem(h, findEditBtn('lib-115'));
  await h.change('#el-cover-policy', '');
  await h.click('#el-save');
  const put115 = findLastRequest(h, 'PUT', '/admin/api/libraries/lib-115');
  assert.ok(put115);
  assert.equal(put115.body.coverPolicy, '');
  assert.ok(h.MA.state.coverVer > lastCoverVer, 'changing physical library coverPolicy must bump coverVer');
  lastCoverVer = h.MA.state.coverVer;

  // 4. Edit union library: shows union policy hint, updates coverPolicy & bumps coverVer
  await clickLibraryActionItem(h, 'button[data-lib-edit-union="lib-union-mixed"]');
  const modalBody = h.assertNodePresent('#modal-body');
  assert.match(modalBody.textContent, /联合库按自身策略生效，不穿透子库设置/);
  assert.equal(h.assertNodePresent('#eu-cover-policy').value, 'metadata_first');
  await h.change('#eu-cover-policy', 'local_first');
  await h.click('#eu-save');

  const putUnion = findLastRequest(h, 'PUT', '/admin/api/libraries/lib-union-mixed');
  assert.ok(putUnion, 'expected PUT /admin/api/libraries/lib-union-mixed');
  assert.equal(putUnion.body.coverPolicy, 'local_first');
  assert.ok(h.MA.state.coverVer > lastCoverVer, 'changing union coverPolicy must bump coverVer');
});

test('admin libraries Decision 4B enforces remote double-confirm and includeMatched for cover-jobs and batch_book_covers', async (t) => {
  const libraries = createLibraryPolicyFixtures();

  const h = await bootSpaHarness({
    url: '/admin?tab=libraries',
    auth: { defaultCoverPolicy: 'metadata_first' },
    onApi(req) {
      if (req.pathname === '/admin/api/libraries' && req.method === 'GET') return libraries;
      if (req.pathname === '/admin/api/cover-jobs' && req.method === 'POST') return { id: 'cj-1' };
      if (req.pathname === '/admin/api/maintenance-jobs' && req.method === 'POST') return { id: 'mj-1' };
      return defaultAdminCommonFallback(req);
    },
  });
  t.after(() => h.dispose());

  const ensureOnLibrariesTab = async () => {
    if (h.window.location.pathname !== '/admin' || h.window.location.search !== '?tab=libraries') {
      await h.navigateTo('/admin?tab=libraries');
    }
    h.assertNodePresent('#lib-create-open-btn');
  };

  // Part A: Series first-volume extraction (openCoverModal -> POST /admin/api/cover-jobs)
  const runCoverModalCase = async (libId, { uncheckUnbound = false, expectConfirm = false, acceptConfirm = true } = {}) => {
    await ensureOnLibrariesTab();
    const beforeCount = findRequests(h, 'POST', '/admin/api/cover-jobs').length;
    await clickLibraryActionItem(h, `button[data-lib-cover="${libId}"]`);
    const modalRoot = h.assertNodePresent('#modal-root');
    attachValidityStubs(modalRoot);
    if (uncheckUnbound) {
      await h.change('#cover-unbound', false);
    }
    await h.click('#cover-start');

    if (expectConfirm) {
      const confirmBackdrop = h.assertNodePresent('#confirm-backdrop', `${libId} must pop Decision 4B remote confirm modal`);
      assert.match(confirmBackdrop.textContent, /网盘库批量提取第 1 页/);
      if (acceptConfirm) {
        await h.click('#confirm-ok-btn');
      } else {
        await h.click('#confirm-cancel-btn');
        h.assertNodeAbsent('#confirm-backdrop');
        await h.click('#modal-close-btn');
        h.assertNodeAbsent('#modal-backdrop');
      }
    } else {
      h.assertNodeAbsent('#confirm-backdrop', `${libId} must not pop remote confirm modal`);
    }

    return findRequests(h, 'POST', '/admin/api/cover-jobs').slice(beforeCount);
  };

  // Local physical: ZERO confirm modal; unchecking unbound sends includeMatched: true
  const localCoverJobs = await runCoverModalCase('lib-local', { uncheckUnbound: true, expectConfirm: false });
  assert.equal(localCoverJobs.length, 1);
  assert.equal(localCoverJobs[0].body.libraryId, 'lib-local');
  assert.equal(localCoverJobs[0].body.missingUnbound, false);
  assert.equal(localCoverJobs[0].body.includeMatched, true);

  // Pure-local union: ZERO confirm modal; default checked unbound omits includeMatched
  const pureLocalUnionJobs = await runCoverModalCase('lib-union-local', { uncheckUnbound: false, expectConfirm: false });
  assert.equal(pureLocalUnionJobs.length, 1);
  assert.equal(pureLocalUnionJobs[0].body.libraryId, 'lib-union-local');
  assert.equal(pureLocalUnionJobs[0].body.missingUnbound, true);
  assert.equal(pureLocalUnionJobs[0].body.includeMatched, undefined);

  // 115 / WebDAV / Mixed union: MUST pop confirm modal; cancel sends 0 requests; confirm submits
  for (const remoteId of ['lib-115', 'lib-wd', 'lib-union-mixed']) {
    const canceledJobs = await runCoverModalCase(remoteId, { uncheckUnbound: true, expectConfirm: true, acceptConfirm: false });
    assert.equal(canceledJobs.length, 0, `${remoteId} cancel must not submit cover job`);

    const acceptedJobs = await runCoverModalCase(remoteId, { uncheckUnbound: true, expectConfirm: true, acceptConfirm: true });
    assert.equal(acceptedJobs.length, 1, `${remoteId} confirm must submit cover job`);
    assert.equal(acceptedJobs[0].body.libraryId, remoteId);
    assert.equal(acceptedJobs[0].body.includeMatched, true);
  }

  // Part B: Volume batch cover extraction (batch_book_covers -> POST /admin/api/maintenance-jobs)
  const runBatchCoversCase = async (libId, { expectConfirm = false, acceptConfirm = true, unmatchedOnly = undefined } = {}) => {
    await ensureOnLibrariesTab();
    const beforeCount = findRequests(h, 'POST', '/admin/api/maintenance-jobs').length;
    await clickLibraryActionItem(h, `button[data-lib-batch-covers="${libId}"]`);
    const cb = h.assertNodePresent('#bm-job-unmatched-only', 'batch_book_covers modal must render #bm-job-unmatched-only');
    const defaultChecked = cb.checked;
    if (unmatchedOnly !== undefined) {
      await h.change(cb, unmatchedOnly);
    }
    await h.click('#bm-job-start');

    if (expectConfirm) {
      const confirmBackdrop = h.assertNodePresent('#confirm-backdrop', `batch_book_covers on ${libId} must pop remote confirm`);
      assert.match(confirmBackdrop.textContent, /网盘库批量提取第 1 页/);
      if (acceptConfirm) {
        await h.click('#confirm-ok-btn');
      } else {
        await h.click('#confirm-cancel-btn');
        h.assertNodeAbsent('#confirm-backdrop');
        await h.click('#modal-close-btn');
        h.assertNodeAbsent('#modal-backdrop');
      }
    } else {
      h.assertNodeAbsent('#confirm-backdrop', `batch_book_covers on ${libId} must not pop remote confirm`);
    }

    return {
      defaultChecked,
      jobs: findRequests(h, 'POST', '/admin/api/maintenance-jobs').slice(beforeCount),
    };
  };

  const batchLocal = await runBatchCoversCase('lib-local', { expectConfirm: false });
  assert.equal(batchLocal.defaultChecked, true, 'metadata_first default must check unmatched-only');
  assert.equal(batchLocal.jobs.length, 1);
  assert.equal(batchLocal.jobs[0].body.extractPage1, true);
  assert.equal(batchLocal.jobs[0].body.includeMatched, false);

  const batchLocalAll = await runBatchCoversCase('lib-local', { expectConfirm: false, unmatchedOnly: false });
  assert.equal(batchLocalAll.jobs.length, 1);
  assert.equal(batchLocalAll.jobs[0].body.includeMatched, true);

  const batchPureLocalUnion = await runBatchCoversCase('lib-union-local', { expectConfirm: false });
  assert.equal(batchPureLocalUnion.jobs.length, 1);

  for (const remoteId of ['lib-115', 'lib-wd', 'lib-union-mixed']) {
    const canceled = await runBatchCoversCase(remoteId, { expectConfirm: true, acceptConfirm: false });
    assert.equal(canceled.jobs.length, 0, `cancel on ${remoteId} must not submit maintenance job`);

    const accepted = await runBatchCoversCase(remoteId, { expectConfirm: true, acceptConfirm: true });
    assert.equal(accepted.jobs.length, 1);
    assert.equal(accepted.jobs[0].body.extractPage1, true);
    if (remoteId === 'lib-115') {
      assert.equal(accepted.defaultChecked, false, 'lib-115 with local_first must default unmatched-only unchecked');
      assert.equal(accepted.jobs[0].body.includeMatched, true);
    } else {
      assert.equal(accepted.defaultChecked, true, `${remoteId} under metadata_first must default unmatched-only checked`);
      assert.equal(accepted.jobs[0].body.includeMatched, false);
    }
  }
});

test('series detail openBatchMaintModal enforces Decision 4B remote confirm, policy default checkbox, and includeMatched toggle', async (t) => {
  const h = await bootSpaHarness({
    url: '/series/s-1',
    auth: { defaultCoverPolicy: 'metadata_first' },
    onApi(req) {
      if (req.pathname === '/admin/api/series/s-1/detail') {
        return {
          series: {
            id: 's-1',
            libraryId: 'r-115',
            name: '示例系列',
            booksCount: 2,
            booksUnreadCount: 2,
            booksReadCount: 0,
            metadata: { title: '示例系列', status: 'ONGOING', authors: [], genres: [], tags: [] },
          },
          library: { id: 'r-115', name: '115网盘', providerType: '115', enabled: true, coverPolicy: 'local_first' },
          books: [{ id: 'b-1', seriesId: 's-1', libraryId: 'r-115', name: 'Vol 1.cbz', number: 1, media: { pagesCount: 10 }, metadata: { title: 'Vol 1' } }],
          bookExtras: {},
          totalBooks: 1,
          hasMoreBooks: false,
        };
      }
      if (req.pathname === '/api/v1/series/s-1/collections') return [];
      if (req.pathname === '/admin/api/series/s-1/retained-records') return { items: [] };
      if (req.pathname === '/admin/api/maintenance-jobs' && req.method === 'POST') return { id: 'mj-series-1' };
      return defaultAdminCommonFallback(req);
    },
  });
  t.after(() => h.dispose());

  // End-to-end check: clicking real #btn-series-batch-covers on /series/s-1 opens modal with remote confirm & local_first default
  await clickLibraryActionItem(h, '#btn-series-batch-covers');
  const seriesModalBody = h.assertNodePresent('#modal-body');
  assert.match(seriesModalBody.textContent, /始终保留自定义上传/);
  assert.match(seriesModalBody.textContent, /手动锁定的外源封面/);
  assert.equal(h.assertNodePresent('#bm-job-unmatched-only').checked, false, 'series in local_first library defaults unchecked');
  await h.click('#bm-job-start');
  h.assertNodePresent('#confirm-backdrop', 'remote 115 series must pop Decision 4B confirm modal');
  await h.click('#confirm-cancel-btn');
  h.assertNodeAbsent('#confirm-backdrop');
  await h.click('#modal-close-btn');
  h.assertNodeAbsent('#modal-backdrop');
  assert.equal(findRequests(h, 'POST', '/admin/api/maintenance-jobs').length, 0);

  // Exhaustive matrix through public MA.shelf.openBatchMaintModal
  const runCase = async (library, unionSources, { expectConfirm = false, accept = true, unmatchedOnly = undefined } = {}) => {
    const beforeCount = findRequests(h, 'POST', '/admin/api/maintenance-jobs').length;
    h.MA.shelf.openBatchMaintModal({
      operation: 'batch_book_covers',
      targetType: 'series',
      targetId: 's-1',
      targetName: '示例系列',
      library,
      unionSources,
    });
    const cb = h.assertNodePresent('#bm-job-unmatched-only', 'batch_book_covers modal must render #bm-job-unmatched-only');
    const defaultChecked = cb.checked;
    const modalText = h.assertNodePresent('#modal-body').textContent;
    if (unmatchedOnly !== undefined) {
      await h.change(cb, unmatchedOnly);
    }
    await h.click('#bm-job-start');

    let confirmed = false;
    if (expectConfirm) {
      const backdrop = h.assertNodePresent('#confirm-backdrop', 'expected Decision 4B remote confirm modal');
      assert.match(backdrop.textContent, /网盘库批量提取第 1 页/);
      confirmed = true;
      if (accept) {
        await h.click('#confirm-ok-btn');
      } else {
        await h.click('#confirm-cancel-btn');
        h.assertNodeAbsent('#confirm-backdrop');
        await h.click('#modal-close-btn');
        h.assertNodeAbsent('#modal-backdrop');
      }
    } else {
      h.assertNodeAbsent('#confirm-backdrop', 'local/pure-local union must not pop remote confirm');
    }

    const jobs = findRequests(h, 'POST', '/admin/api/maintenance-jobs').slice(beforeCount);
    return { confirmed, jobs: jobs.length, defaultChecked, body: jobs[0]?.body || null, modalText };
  };

  // 1. metadata_first default -> checked -> includeMatched: false
  const c1 = await runCase({ id: 'l1', providerType: 'local' }, null, { expectConfirm: false });
  assert.deepEqual(
    { confirmed: c1.confirmed, jobs: c1.jobs, defaultChecked: c1.defaultChecked, body: c1.body },
    {
      confirmed: false,
      jobs: 1,
      defaultChecked: true,
      body: {
        operation: 'batch_book_covers',
        targetType: 'series',
        targetId: 's-1',
        force: false,
        fallbackPage1: true,
        extractPage1: true,
        includeMatched: false,
      },
    },
  );

  // 2. Unchecking checkbox under metadata_first -> includeMatched: true
  const c2 = await runCase({ id: 'l1', providerType: 'local', coverPolicy: 'metadata_first' }, null, {
    expectConfirm: false,
    unmatchedOnly: false,
  });
  assert.deepEqual(
    { confirmed: c2.confirmed, jobs: c2.jobs, defaultChecked: c2.defaultChecked, body: c2.body },
    {
      confirmed: false,
      jobs: 1,
      defaultChecked: true,
      body: {
        operation: 'batch_book_covers',
        targetType: 'series',
        targetId: 's-1',
        force: false,
        fallbackPage1: true,
        extractPage1: true,
        includeMatched: true,
      },
    },
  );

  // 3. local_first library -> unchecked by default -> includeMatched: true
  const c3 = await runCase({ id: 'l2', providerType: 'local', coverPolicy: 'local_first' }, null, { expectConfirm: false });
  assert.deepEqual(
    { confirmed: c3.confirmed, jobs: c3.jobs, defaultChecked: c3.defaultChecked, body: c3.body },
    {
      confirmed: false,
      jobs: 1,
      defaultChecked: false,
      body: {
        operation: 'batch_book_covers',
        targetType: 'series',
        targetId: 's-1',
        force: false,
        fallbackPage1: true,
        extractPage1: true,
        includeMatched: true,
      },
    },
  );

  // 4. Checking checkbox under effectiveCoverPolicy: local_first -> includeMatched: false
  const c4 = await runCase({ id: 'l2', providerType: 'local', effectiveCoverPolicy: 'local_first' }, null, {
    expectConfirm: false,
    unmatchedOnly: true,
  });
  assert.deepEqual(
    { confirmed: c4.confirmed, jobs: c4.jobs, defaultChecked: c4.defaultChecked, body: c4.body },
    {
      confirmed: false,
      jobs: 1,
      defaultChecked: false,
      body: {
        operation: 'batch_book_covers',
        targetType: 'series',
        targetId: 's-1',
        force: false,
        fallbackPage1: true,
        extractPage1: true,
        includeMatched: false,
      },
    },
  );

  // 5. Global default_cover_policy=local_first applies when union has empty coverPolicy
  h.MA.state.auth.defaultCoverPolicy = 'local_first';
  const c5 = await runCase({ id: 'u1', providerType: 'union', unionLayers: [{ providerType: 'local' }] }, null, {
    expectConfirm: false,
  });
  assert.deepEqual(
    { confirmed: c5.confirmed, jobs: c5.jobs, defaultChecked: c5.defaultChecked, body: c5.body },
    {
      confirmed: false,
      jobs: 1,
      defaultChecked: false,
      body: {
        operation: 'batch_book_covers',
        targetType: 'series',
        targetId: 's-1',
        force: false,
        fallbackPage1: true,
        extractPage1: true,
        includeMatched: true,
      },
    },
  );
  assert.match(c5.modalText, /始终保留自定义上传/);
  assert.match(c5.modalText, /手动锁定的外源封面/);
  h.MA.state.auth.defaultCoverPolicy = 'metadata_first';

  // 6. Remote 115 canceled -> 0 jobs
  const c6 = await runCase({ id: 'r1', providerType: '115' }, null, { expectConfirm: true, accept: false });
  assert.deepEqual(
    { confirmed: c6.confirmed, jobs: c6.jobs, defaultChecked: c6.defaultChecked, body: c6.body },
    { confirmed: true, jobs: 0, defaultChecked: true, body: null },
  );

  // 7. Remote WebDAV confirmed -> submits job
  const c7 = await runCase({ id: 'r2', providerType: 'webdav' }, null, { expectConfirm: true, accept: true });
  assert.deepEqual(
    { confirmed: c7.confirmed, jobs: c7.jobs, defaultChecked: c7.defaultChecked, body: c7.body },
    {
      confirmed: true,
      jobs: 1,
      defaultChecked: true,
      body: {
        operation: 'batch_book_covers',
        targetType: 'series',
        targetId: 's-1',
        force: false,
        fallbackPage1: true,
        extractPage1: true,
        includeMatched: false,
      },
    },
  );

  // 8. Mixed union via unionSources canceled -> 0 jobs
  const c8 = await runCase({ id: 'u2', providerType: 'union' }, [{ providerType: 'local' }, { providerType: 'webdav' }], {
    expectConfirm: true,
    accept: false,
  });
  assert.deepEqual(
    { confirmed: c8.confirmed, jobs: c8.jobs, defaultChecked: c8.defaultChecked, body: c8.body },
    { confirmed: true, jobs: 0, defaultChecked: true, body: null },
  );
});

// ---------------------------------------------------------------------------
// 4. Cover Versioning, shelf_revision.catalog Auto Bust, User/NSFW Isolation & Fallback
// ---------------------------------------------------------------------------

test('syncCatalogRevision records baseline without extra bump, keeps 24h cache stable on equal rev, and bumps coverVer on increment', async (t) => {
  const h = await bootSpaHarness({
    url: '/',
    localStorage: {
      fk115_cover_ver_u1: '1700000000000',
      fk115_cover_nsfw_u1: 'false',
      fk115_cover_ver_u2: '1700000000500',
      fk115_cover_nsfw_u2: 'false',
      fk115_cover_user_id: 'u1',
    },
    auth: { authenticated: true, userId: 'u1', allowNsfw: false, showNsfw: false },
  });
  t.after(() => h.dispose());

  assert.equal(h.MA.state.coverVer, 1700000000000);

  // Baseline observation (rev 42): stores 42, does NOT bust coverVer
  assert.equal(h.MA.shelf.syncCatalogRevision({ shelfRevision: { catalog: 42 } }), false);
  assert.equal(h.MA.state.coverVer, 1700000000000);
  assert.equal(h.localStorage.getItem('fk115_catalog_rev_u1'), '42');

  // Equal revision (rev 42): keeps 24h cache key completely stable
  assert.equal(h.MA.shelf.syncCatalogRevision({ catalogRevision: 42 }), false);
  assert.equal(h.MA.state.coverVer, 1700000000000);

  // Incremented revision (rev 43): immediately calls bumpCoverVersion()
  assert.equal(h.MA.shelf.syncCatalogRevision({ shelf_revision: { catalog: 43 } }), true);
  const afterFirstBump = h.MA.state.coverVer;
  assert.ok(afterFirstBump > 1700000000000);
  assert.equal(h.localStorage.getItem('fk115_catalog_rev_u1'), '43');
  assert.equal(
    h.MA.shelf.coverThumbURL('series', 's1'),
    `/api/v1/series/s1/thumbnail?u=u1&v=${afterFirstBump}&defer=1&placeholder=1`,
  );

  // Header string increment (rev "44") also bumps coverVer
  assert.equal(h.MA.shelf.syncCatalogRevision('44'), true);
  assert.ok(h.MA.state.coverVer > afterFirstBump);
});

test('api() and handleVisibilityAuthCheck propagate shelf_revision.catalog increments to bumpCoverVersion and refresh', async (t) => {
  let nextAuthCatalog = 10;
  let nextHeaderRev = '10';

  const h = await bootSpaHarness({
    url: '/',
    clearBootLogs: true,
    localStorage: {
      fk115_cover_ver_u1: '1700000000000',
      fk115_catalog_rev_u1: '10',
      fk115_cover_nsfw_u1: 'false',
      fk115_cover_user_id: 'u1',
    },
    auth: {
      claimed: true,
      authenticated: true,
      userId: 'u1',
      isAdmin: true,
      allowNsfw: false,
      showNsfw: false,
    },
    onApi(req) {
      if (req.pathname === '/admin/api/auth/status') {
        return mockResponse(
          200,
          {
            claimed: true,
            authenticated: true,
            userId: 'u1',
            username: 'admin',
            isAdmin: true,
            allowNsfw: false,
            showNsfw: false,
            catalogRevision: nextAuthCatalog,
          },
          { 'X-FK115-Catalog-Revision': nextHeaderRev },
        );
      }
      if (req.pathname === '/api/v1/libraries') {
        return mockResponse(
          200,
          [{ id: 'lib-1', name: '主书库', providerType: 'local', enabled: true }],
          { 'X-FK115-Catalog-Revision': nextHeaderRev },
        );
      }
      if (req.pathname === '/api/v1/series') {
        return mockResponse(
          200,
          { content: [{ id: 's-1', libraryId: 'lib-1', name: 'Test Series', booksCount: 1, booksUnreadCount: 1, metadata: { title: 'Test Series' } }], totalElements: 1 },
          { 'X-FK115-Catalog-Revision': nextHeaderRev },
        );
      }
      return undefined;
    },
  });
  t.after(() => h.dispose());

  assert.equal(h.MA.state.coverVer, 1700000000000);
  const initialRouteSeq = h.MA.state.routeSeq;

  // Unchanged catalog=10 on visibility check keeps 24h cache stable with 0 route() refreshes
  await h.MA.core.handleVisibilityAuthCheck({ minIntervalMs: 0 });
  await h.settle();
  assert.equal(h.MA.state.coverVer, 1700000000000);
  assert.equal(h.MA.state.routeSeq, initialRouteSeq);
  assert.equal(findRequests(h, 'GET', '/api/v1/libraries').length, 0);

  // Cross-device catalog bump to 11 via visibilitychange triggers bumpCoverVersion + route refresh
  nextAuthCatalog = 11;
  await h.advanceTime(6000);
  h.document.visibilityState = 'visible';
  h.document.hidden = false;
  h.document.dispatchEvent(new DomEvent('visibilitychange', { bubbles: false }));
  await h.settle();

  const afterVisBump = h.MA.state.coverVer;
  assert.ok(afterVisBump > 1700000000000, 'catalogRevision increment on visibility check must bump coverVer');
  assert.equal(h.MA.state.routeSeq, initialRouteSeq + 1, 'catalogRevision increment must trigger route refresh');
  assert.ok(findRequests(h, 'GET', '/api/v1/libraries').length >= 1);
  const refreshedImg = h.assertNodePresent('.poster-thumb img');
  assert.equal(
    refreshedImg.getAttribute('src'),
    `/api/v1/series/s-1/thumbnail?u=u1&v=${afterVisBump}&defer=1&placeholder=1`,
  );

  // Response header X-FK115-Catalog-Revision: 12 on normal api() GET also bumps coverVer
  nextHeaderRev = '12';
  await h.MA.core.api('/api/v1/series?size=1');
  assert.ok(h.MA.state.coverVer > afterVisBump, 'X-FK115-Catalog-Revision header increment must bump coverVer');
});

test('cover policy enforces user isolation (u=), NSFW toggle coverVer bump, 503 Retry-After warming without _r=, and terminal error fallback', async (t) => {
  let activeAuth = {
    claimed: true,
    authenticated: true,
    userId: 'u1',
    username: 'alice',
    role: 'user',
    isAdmin: false,
    allowNsfw: true,
    showNsfw: false,
  };
  let warmProbeCount = 0;

  const h = await bootSpaHarness({
    url: '/account',
    localStorage: {
      fk115_cover_ver_u1: '1700000000000',
      fk115_cover_nsfw_u1: 'false',
      fk115_cover_ver_u2: '1700000000500',
      fk115_cover_nsfw_u2: 'false',
      fk115_cover_user_id: 'u1',
    },
    auth: activeAuth,
    onApi(req) {
      if (req.pathname === '/admin/api/auth/status') return { ...activeAuth };
      if (req.pathname === '/admin/api/me') {
        return {
          user: { id: activeAuth.userId, username: activeAuth.username, role: activeAuth.role, allowNsfw: activeAuth.allowNsfw, showNsfw: activeAuth.showNsfw },
          authorizedLibraries: [{ id: 'lib-1', name: '主书库', providerType: 'local', hidden: false }],
          hiddenLibraryIds: [],
          visibleLibraries: [{ id: 'lib-1', name: '主书库', providerType: 'local' }],
          preferences: { lowBandwidthPolicy: 'off' },
        };
      }
      if (req.pathname === '/admin/api/me/preferences' && req.method === 'PUT') {
        activeAuth = { ...activeAuth, showNsfw: Boolean(req.body.showNsfw) };
        return { allowNsfw: activeAuth.allowNsfw, showNsfw: activeAuth.showNsfw };
      }
      if (req.pathname === '/admin/api/auth/api-keys') return [];
      if (req.pathname === '/admin/api/me/devices') return { devices: [] };
      if (req.pathname === '/admin/api/me/kobo/devices') return { devices: [], models: [], koboBaseUrl: '' };
      if (req.pathname === '/admin/api/bangumi/tracker') return null;
      if (req.pathname === '/api/v1/libraries') {
        return [{ id: 'lib-1', name: '主书库', providerType: 'local', enabled: true }];
      }
      if (req.pathname === '/api/v1/series') {
        return {
          content: [
            { id: 's-warm', libraryId: 'lib-1', name: 'Warming Series', booksCount: 1, booksUnreadCount: 1, metadata: { title: 'Warming Series' } },
            { id: 's-miss', libraryId: 'lib-1', name: 'Missing Series', booksCount: 1, booksUnreadCount: 1, metadata: { title: 'Missing Series' } },
            { id: 's-offline', libraryId: 'lib-1', name: 'Offline Series', booksCount: 1, booksUnreadCount: 1, metadata: { title: 'Offline Series' } },
          ],
          totalElements: 3,
        };
      }
      if (req.pathname === '/api/v1/series/s-warm/thumbnail') {
        warmProbeCount += 1;
        if (warmProbeCount === 1) {
          return mockResponse(503, null, { 'Retry-After': '3' });
        }
        return mockResponse(200, new MockBlob(['jpeg-bytes'], { type: 'image/jpeg' }), { 'content-type': 'image/jpeg' });
      }
      if (req.pathname === '/api/v1/series/s-miss/thumbnail') {
        return mockResponse(404, null);
      }
      if (req.pathname === '/api/v1/series/s-offline/thumbnail') {
        throw new Error('Network offline');
      }
      return undefined;
    },
  });
  t.after(() => h.dispose());

  // 1. NSFW toggle on /account bumps coverVer and updates fk115_cover_nsfw_<uid>
  const verBeforeNsfw = h.MA.state.coverVer;
  assert.equal(verBeforeNsfw, 1700000000000);
  assert.equal(h.localStorage.getItem('fk115_cover_nsfw_u1'), 'false');

  const nsfwToggle = h.assertNodePresent('#acc-show-nsfw');
  assert.equal(nsfwToggle.checked, false);
  await h.change(nsfwToggle, true);

  const verAfterNsfw = h.MA.state.coverVer;
  assert.ok(verAfterNsfw > verBeforeNsfw, 'toggling showNsfw must bump coverVer');
  assert.equal(h.localStorage.getItem('fk115_cover_nsfw_u1'), 'true');
  assert.equal(
    h.MA.shelf.coverThumbURL('series', 's-warm'),
    `/api/v1/series/s-warm/thumbnail?u=u1&v=${verAfterNsfw}&defer=1&placeholder=1`,
  );

  // 2. Switching accounts isolates u=<uid> and stores separate fk115_cover_ver_<uid>
  activeAuth = {
    claimed: true,
    authenticated: true,
    userId: 'u2',
    username: 'bob',
    role: 'user',
    isAdmin: false,
    allowNsfw: false,
    showNsfw: false,
  };
  await h.navigateTo('/', { reuseAuth: false });

  const u2Ver = h.MA.state.coverVer;
  assert.ok(u2Ver > 1700000000500, 'switching account must bump u2 coverVer instead of reusing stale pre-switch version');
  assert.equal(h.localStorage.getItem('fk115_cover_user_id'), 'u2');
  assert.equal(h.localStorage.getItem('fk115_cover_ver_u2'), String(u2Ver));
  assert.equal(h.localStorage.getItem('fk115_cover_ver_u1'), String(verAfterNsfw), 'u1 coverVer key must remain isolated');

  // 3. Cold cover 503 warming honors Retry-After, preserves defer=1 without _r=, and recovers on 200
  const warmCard = h.assertNodePresent('[data-series-id="s-warm"]');
  const warmThumb = h.assertNodePresent(warmCard.querySelector('.poster-thumb'));
  const warmImg = h.assertNodePresent(warmThumb.querySelector('img'));
  assert.equal(
    warmImg.getAttribute('src'),
    `/api/v1/series/s-warm/thumbnail?u=u2&v=${u2Ver}&defer=1&placeholder=1`,
  );

  h.clearLogs();
  warmImg.dispatchEvent(new DomEvent('error', { bubbles: false }));
  assert.equal(warmImg.classList.contains('cover-warming'), true);
  assert.equal(warmThumb.classList.contains('cover-warming-frame'), true);

  // First retry fires at 1200ms -> 503 with Retry-After: 3
  await h.advanceTime(1200);
  const warmProbes1 = findRequests(h, 'GET', '/api/v1/series/s-warm/thumbnail');
  assert.equal(warmProbes1.length, 1);
  assert.equal(warmProbes1[0].searchParams.get('u'), 'u2');
  assert.equal(warmProbes1[0].searchParams.get('defer'), '1');
  assert.equal(warmProbes1[0].searchParams.get('placeholder'), '1');
  assert.equal(warmProbes1[0].searchParams.get('_r'), null, 'cover retry must never pollute cache key with _r=');

  // Retry-After: 3s overrides default 2000ms backoff
  await h.advanceTime(2900);
  assert.equal(findRequests(h, 'GET', '/api/v1/series/s-warm/thumbnail').length, 1);
  await h.advanceTime(150);
  assert.equal(findRequests(h, 'GET', '/api/v1/series/s-warm/thumbnail').length, 2);

  // 200 response creates blob URL and load event clears warming state & revokes object URL
  assert.match(warmImg.src, /^blob:/);
  const createdBlobUrl = warmImg.src;
  warmImg.dispatchEvent(new DomEvent('load', { bubbles: false }));
  assert.equal(warmImg.classList.contains('cover-warming'), false);
  assert.equal(warmThumb.classList.contains('cover-warming-frame'), false);
  assert.equal(warmImg.classList.contains('cover-empty'), false);
  assert.ok(h.revokedObjectUrls.includes(createdBlobUrl), 'loaded blob cover URL must be revoked');

  // 4. Terminal 404 fallback marks .cover-empty and stops warming cleanly
  const missCard = h.assertNodePresent('[data-series-id="s-miss"]');
  const missImg = h.assertNodePresent(missCard.querySelector('.poster-thumb img'));
  missImg.dispatchEvent(new DomEvent('error', { bubbles: false }));
  assert.equal(missImg.classList.contains('cover-warming'), true);
  await h.advanceTime(1200);
  assert.equal(findRequests(h, 'GET', '/api/v1/series/s-miss/thumbnail').length, 1);
  assert.equal(missImg.classList.contains('cover-empty'), true);
  assert.equal(missImg.classList.contains('cover-warming'), false);

  // 5. Offline network error fallback marks .cover-empty and leaves no lingering warming class
  const offlineCard = h.assertNodePresent('[data-series-id="s-offline"]');
  const offlineImg = h.assertNodePresent(offlineCard.querySelector('.poster-thumb img'));
  offlineImg.dispatchEvent(new DomEvent('error', { bubbles: false }));
  assert.equal(offlineImg.classList.contains('cover-warming'), true);
  await h.advanceTime(1200);
  assert.equal(findRequests(h, 'GET', '/api/v1/series/s-offline/thumbnail').length, 1);
  assert.equal(offlineImg.classList.contains('cover-empty'), true);
  assert.equal(offlineImg.classList.contains('cover-warming'), false);
});

// ---------------------------------------------------------------------------
// 5. Kobo descreen (0..100) + ditherMode (none/floyd16/bayer16) UI & Color Hint
// ---------------------------------------------------------------------------

test('Kobo device form renders & echoes descreen and ditherMode, syncs slider/number bidirectionally, and updates color-screen hint', async (t) => {
  const models = [
    { id: 'libra2', name: 'Kobo Libra 2', width: 1264, height: 1680, isColor: false },
    { id: 'libra_colour', name: 'Kobo Libra Colour', width: 1264, height: 1680, isColor: true },
  ];
  let devices = [
    {
      id: 'dev-1',
      name: 'My Libra',
      tokenPreview: 'abc123',
      modelId: 'libra2',
      readingDirection: 'RTL',
      spreadMode: 'split',
      gamma: 1.1,
      cropMargins: true,
      antiRainbow: false,
      unreadOnly: false,
      descreen: 45,
      ditherMode: 'bayer16',
    },
  ];

  const h = await bootSpaHarness({
    url: '/account',
    onApi(req) {
      if (req.pathname === '/admin/api/me') {
        return {
          user: { id: 'u-admin', username: 'admin', role: 'admin', allowNsfw: true, showNsfw: true },
          authorizedLibraries: [],
          hiddenLibraryIds: [],
          visibleLibraries: [],
          preferences: { lowBandwidthPolicy: 'off' },
        };
      }
      if (req.pathname === '/admin/api/auth/api-keys') return [];
      if (req.pathname === '/admin/api/me/devices') return { devices: [] };
      if (req.pathname === '/admin/api/bangumi/tracker') return null;
      if (req.pathname === '/admin/api/me/kobo/devices' && req.method === 'GET') {
        return { devices, models, koboBaseUrl: 'http://127.0.0.1:25600' };
      }
      if (req.pathname === '/admin/api/me/kobo/devices/dev-1' && req.method === 'PATCH') {
        devices = [{ ...devices[0], ...req.body }];
        return { ok: true };
      }
      return undefined;
    },
  });
  t.after(() => h.dispose());

  const koboPanel = h.assertNodePresent('#kobo [data-kobo-devices]');
  const forms = koboPanel.querySelectorAll('[data-kobo-device-form]');
  assert.equal(forms.length, 2, 'expected 1 existing device form + 1 collapsed add-device form');

  // Existing device echoes descreen=45 & ditherMode=bayer16
  const editForm = forms[0];
  const range = h.assertNodePresent(editForm.querySelector('[data-kobo-descreen-range]'));
  const ditherHint = h.assertNodePresent(editForm.querySelector('[data-kobo-dither-hint]'));
  assert.equal(editForm.elements.descreen.value, '45');
  assert.equal(range.value, '45');
  assert.equal(editForm.elements.ditherMode.value, 'bayer16');
  assert.match(ditherHint.textContent, /仅对黑白墨水屏生效/);

  // Bidirectional slider <-> number sync
  await h.input(range, '60');
  assert.equal(editForm.elements.descreen.value, '60');
  await h.input(editForm.elements.descreen, '75');
  assert.equal(range.value, '75');
  await h.input(range, '60');
  assert.equal(editForm.elements.descreen.value, '60');

  // Color preset hint update
  await h.change(editForm.elements.modelId, 'libra_colour');
  assert.match(ditherHint.textContent, /仅对黑白墨水屏生效/);
  assert.match(ditherHint.textContent, /当前彩墨设备会自动跳过抖动/);

  // Custom resolution color toggle updates dither hint
  await h.change(editForm.elements.modelId, 'custom');
  const customBox = h.assertNodePresent(editForm.querySelector('[data-kobo-custom]'));
  assert.equal(customBox.hidden, false);
  await h.change(editForm.elements.isColor, true);
  assert.match(ditherHint.textContent, /当前彩墨设备会自动跳过抖动/);
  await h.change(editForm.elements.isColor, false);
  assert.doesNotMatch(ditherHint.textContent, /当前彩墨设备会自动跳过抖动/);
  await h.change(editForm.elements.modelId, 'libra_colour');

  // Submit sends integer descreen and string ditherMode
  await h.change(editForm.elements.ditherMode, 'floyd16');
  await h.submit(editForm);
  const patchCall = findLastRequest(h, 'PATCH', '/admin/api/me/kobo/devices/dev-1');
  assert.ok(patchCall, 'expected PATCH /admin/api/me/kobo/devices/dev-1');
  assert.equal(patchCall.body.descreen, 60);
  assert.equal(typeof patchCall.body.descreen, 'number');
  assert.equal(patchCall.body.ditherMode, 'floyd16');

  // New device defaults to descreen=0 & ditherMode=none
  const refreshedForms = h.assertNodePresent('#kobo [data-kobo-devices]').querySelectorAll('[data-kobo-device-form]');
  assert.equal(refreshedForms.length, 2);
  const addForm = refreshedForms[1];
  assert.equal(addForm.elements.descreen.value, '0');
  assert.equal(addForm.elements.ditherMode.value, 'none');
});
