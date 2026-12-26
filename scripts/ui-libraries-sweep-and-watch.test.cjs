const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');
const { readAppJSSource, extractAppJSSlice } = require('./ui-bundle.cjs');

const ROOT = path.resolve(__dirname, '..');
const APP_CSS_PATH = path.join(ROOT, 'internal/httpserver/static/ui/app.css');
const APPLY_HOST_PATH = path.join(ROOT, 'web/reader/apply-host.py');
const BRIDGE_TS_PATH = path.join(ROOT, 'web/reader/host/KomgaHostBridge.ts');

const appSource = readAppJSSource();

const coverURLSource = appSource.slice(
  appSource.indexOf('  function currentUserId()'),
  appSource.indexOf('  function isSeriesPath('),
);
const cssSource = fs.readFileSync(APP_CSS_PATH, 'utf8');
const applyHostSource = fs.readFileSync(APPLY_HOST_PATH, 'utf8');
const bridgeSource = fs.readFileSync(BRIDGE_TS_PATH, 'utf8');

function extractSlice(startMarker, endMarker, source = appSource) {
  return extractAppJSSlice(startMarker, endMarker, source);
}

function parseTagAttrs(raw) {
  const attrs = {};
  const attrRe = /([a-zA-Z_:][\w:.-]*)(?:\s*=\s*(?:"([^"]*)"|'([^']*)'|([^\s"'>/]+)))?/g;
  let m;
  while ((m = attrRe.exec(raw)) !== null) {
    const key = m[1].toLowerCase();
    const val = m[2] !== undefined ? m[2] : (m[3] !== undefined ? m[3] : (m[4] !== undefined ? m[4] : ''));
    attrs[key] = val;
  }
  return attrs;
}

function createV33FakeDOM() {
  const registry = new Map();
  const allNodes = [];
  let autoId = 0;

  function makeElement(tag = 'div', attrs = {}) {
    let html = '';
    let childNodes = [];
    const attrMap = { ...attrs };
    const el = {
      tagName: tag.toUpperCase(),
      style: {},
      dataset: {},
      className: attrMap.class || '',
      disabled: Object.prototype.hasOwnProperty.call(attrMap, 'disabled'),
      checked: Object.prototype.hasOwnProperty.call(attrMap, 'checked'),
      hidden: Object.prototype.hasOwnProperty.call(attrMap, 'hidden'),
      value: attrMap.value !== undefined ? attrMap.value : '',
      name: attrMap.name || '',
      type: attrMap.type || '',
      textContent: '',
      title: attrMap.title || '',
      href: attrMap.href || '',
      _listeners: {},
      _attrMap: attrMap,
      _instanceId: ++autoId,
      get innerHTML() {
        return html;
      },
      set innerHTML(val) {
        html = String(val || '');
        childNodes = [];
        const tagRe = /<(div|span|a|button|form|input|select|textarea|label|section|h[1-4]|p|img|option)\b([^>]*)>/gi;
        let m;
        while ((m = tagRe.exec(html)) !== null) {
          const childTag = m[1];
          const childAttrs = parseTagAttrs(m[2] || '');
          const child = makeElement(childTag, childAttrs);
          childNodes.push(child);
          if (childAttrs.id) {
            registry.set(childAttrs.id, child);
          }
        }
      },
      get children() {
        return childNodes;
      },
      get elements() {
        const map = {};
        const pool = childNodes.length ? childNodes : allNodes;
        for (const c of pool) {
          if (c.name) map[c.name] = c;
        }
        return map;
      },
      get classList() {
        return {
          add(...cls) {
            const cur = new Set(String(el.className || '').split(/\s+/).filter(Boolean));
            cls.forEach((c) => cur.add(c));
            el.className = Array.from(cur).join(' ');
          },
          remove(...cls) {
            const cur = new Set(String(el.className || '').split(/\s+/).filter(Boolean));
            cls.forEach((c) => cur.delete(c));
            el.className = Array.from(cur).join(' ');
          },
          contains(c) {
            return String(el.className || '').split(/\s+/).includes(c);
          },
          toggle(c, force) {
            if (force === undefined) {
              if (this.contains(c)) this.remove(c);
              else this.add(c);
              return this.contains(c);
            }
            if (force) this.add(c);
            else this.remove(c);
            return Boolean(force);
          },
        };
      },
      setAttribute(k, v) {
        const lk = String(k).toLowerCase();
        attrMap[lk] = String(v);
        if (lk === 'id') registry.set(String(v), el);
        if (lk === 'class') el.className = String(v);
      },
      getAttribute(k) {
        const lk = String(k).toLowerCase();
        return Object.prototype.hasOwnProperty.call(attrMap, lk) ? attrMap[lk] : null;
      },
      removeAttribute(k) {
        const lk = String(k).toLowerCase();
        delete attrMap[lk];
        if (lk === 'disabled') el.disabled = false;
      },
      addEventListener(type, fn) {
        if (!el._listeners[type]) el._listeners[type] = [];
        el._listeners[type].push(fn);
      },
      removeEventListener(type, fn) {
        if (!el._listeners[type]) return;
        el._listeners[type] = el._listeners[type].filter((f) => f !== fn);
      },
      async dispatch(type, ev = {}) {
        const eventObj = { target: el, currentTarget: el, preventDefault() {}, ...ev };
        const prop = el[`on${type}`];
        if (typeof prop === 'function') await prop.call(el, eventObj);
        for (const fn of (el._listeners[type] || []).slice()) {
          await fn.call(el, eventObj);
        }
      },
      querySelectorAll(selector) {
        return queryNodes(childNodes.length ? childNodes : allNodes, selector);
      },
      querySelector(selector) {
        return this.querySelectorAll(selector)[0] || null;
      },
      closest() {
        return null;
      },
      scrollIntoView() {},
      focus() {},
      remove() {},
    };
    if (attrs.id) registry.set(attrs.id, el);
    allNodes.push(el);
    return el;
  }

  function matchesSelector(el, selector) {
    const s = String(selector || '').trim();
    if (!s) return false;
    if (s.startsWith('#')) return el.getAttribute('id') === s.slice(1);
    if (s.startsWith('.')) return el.classList.contains(s.slice(1));
    const tagAttr = s.match(/^([a-zA-Z]+)?\[([^\]]+)\]$/);
    if (tagAttr) {
      const wantTag = tagAttr[1] ? tagAttr[1].toUpperCase() : '';
      if (wantTag && el.tagName !== wantTag) return false;
      const inner = tagAttr[2];
      const eq = inner.indexOf('=');
      if (eq < 0) return el.getAttribute(inner) !== null;
      const attrName = inner.slice(0, eq).trim();
      const attrVal = inner.slice(eq + 1).trim().replace(/^["']|["']$/g, '');
      return el.getAttribute(attrName) === attrVal;
    }
    return el.tagName === s.toUpperCase();
  }

  function queryNodes(nodes, selector) {
    const out = [];
    const seen = new Set();
    for (const node of nodes) {
      if (matchesSelector(node, selector) && !seen.has(node._instanceId)) {
        seen.add(node._instanceId);
        out.push(node);
      }
      for (const child of node.children || []) {
        if (matchesSelector(child, selector) && !seen.has(child._instanceId)) {
          seen.add(child._instanceId);
          out.push(child);
        }
      }
    }
    return out;
  }

  const appEl = makeElement('main', { id: 'app' });
  const doc = {
    body: makeElement('body'),
    getElementById(id) {
      if (id === 'app') return appEl;
      return registry.get(id) || null;
    },
    querySelectorAll(selector) {
      return queryNodes([appEl, ...Array.from(registry.values())], selector);
    },
    querySelector(selector) {
      return this.querySelectorAll(selector)[0] || null;
    },
    createElement(tag) {
      return makeElement(tag);
    },
  };

  return { doc, appEl, registry };
}

function makeStorage(initial = {}) {
  const map = new Map(Object.entries(initial));
  return {
    getItem(k) {
      return map.has(k) ? String(map.get(k)) : null;
    },
    setItem(k, v) {
      map.set(String(k), String(v));
    },
    removeItem(k) {
      map.delete(String(k));
    },
  };
}

function createV33Harness(options = {}) {
  const { doc, appEl } = createV33FakeDOM();
  const storage = makeStorage(options.storage || {});
  const apiCalls = [];
  const toasts = [];
  let currentPath = options.pathname || '/';
  let currentSearch = options.search || '';
  let resetDisplayPrefsCalls = 0;
  let ensureDisplayPrefsCalls = 0;

  const state = {
    auth: options.auth || {
      claimed: true,
      authenticated: true,
      role: 'user',
      userId: 'u-1',
      username: 'alice',
      hasHiddenLibraries: false,
      authorizedLibrariesCount: 0,
    },
    libraries: options.libraries || [],
    taxonomies: { loaded: false, genres: [], tags: [], publishers: [] },
    searchQuery: '',
    displayPrefsLoaded: false,
    userMenuOpen: false,
  };

  const displayPrefs = {
    homeContinueSize: 6,
    homeUpdatedSize: 18,
    homeAddedSize: 12,
    shelfPageSize: 24,
    seriesPageSize: 24,
    historyPreviewCount: 3,
    defaultBrowseView: 'series',
    defaultSort: 'createdDate,desc',
    mergeBangumiWorks: true,
    ...(options.displayPrefs || {}),
  };

  const api = async (url, opts = {}) => {
    apiCalls.push({ url, opts });
    if (options.apiHandler) {
      return options.apiHandler(url, opts, { state, apiCalls });
    }
    return {};
  };

  const esc = (v) => String(v ?? '')
    .replace(/&/g, '&amp;')
    .replace(/</g, '&lt;')
    .replace(/>/g, '&gt;')
    .replace(/"/g, '&quot;');

  const routeListeners = {};
  const ctx = {
    console,
    Date,
    Math,
    JSON,
    navigator: { userAgent: 'Mozilla/5.0' },
    URLSearchParams,
    Map,
    Set,
    Promise,
    AbortController,
    CSS: { escape: (s) => String(s).replace(/([^a-zA-Z0-9_-])/g, '\\$1') },
    FormData: class FakeFormData {
      constructor(form) {
        this._entries = [];
        for (const el of form.querySelectorAll('input') || []) {
          if (!el.name) continue;
          if (el.type === 'checkbox') {
            if (el.checked) this._entries.push([el.name, el.value || 'on']);
          } else {
            this._entries.push([el.name, el.value]);
          }
        }
      }
      get(k) {
        const hit = this._entries.find(([name]) => name === k);
        return hit ? hit[1] : null;
      }
      has(k) {
        return this._entries.some(([name]) => name === k);
      }
    },
    document: doc,
    window: {
      __appShellRendered: true,
      location: {
        get pathname() { return currentPath; },
        get search() { return currentSearch; },
        get origin() { return 'http://127.0.0.1:25600'; },
      },
      history: {
        replaceState(_s, _t, next) { currentPath = String(next); },
        pushState(_s, _t, next) { currentPath = String(next); },
      },
      addEventListener() {},
      scrollTo() {},
    },
    location: {
      get pathname() { return currentPath; },
      get search() { return currentSearch; },
      get origin() { return 'http://127.0.0.1:25600'; },
      href: 'http://127.0.0.1:25600/',
    },
    history: {
      replaceState(_s, _t, next) { currentPath = String(next); },
      pushState(_s, _t, next) { currentPath = String(next); },
    },
    localStorage: storage,
    state,
    api,
    esc,
    setTimeout,
    clearTimeout,
    toast: (msg, type = 'info') => { toasts.push({ msg, type }); },
    navigate: (p) => { currentPath = String(p); },
    safeRedirectTarget: (p) => (String(p || '').startsWith('/') ? String(p) : '/'),
    isAdmin: () => String(state.auth?.role || '') === 'admin',
    canEdit: () => String(state.auth?.role || '') === 'admin',
    displayPref: (k) => displayPrefs[k],
    mergedWorks: () => {
      const saved = storage.getItem('fk115_merge_bangumi');
      if (saved === '1') return true;
      if (saved === '0') return false;
      return Boolean(displayPrefs.mergeBangumiWorks);
    },
    resetDisplayPrefs: () => { resetDisplayPrefsCalls += 1; },
    ensureDisplayPrefs: async () => {
      ensureDisplayPrefsCalls += 1;
      if (options.onEnsureDisplayPrefs) {
        await options.onEnsureDisplayPrefs({ appEl, state, apiCalls });
      }
    },
    renderShell: (_active, html) => {
      appEl.innerHTML = `<div id="page-content">${html}</div>`;
    },
    isAdminUser: () => String(state.auth?.role || '') === 'admin',
    providerLabel: (pt, acc) => (pt === 'webdav' && acc ? `WebDAV (${acc})` : (pt || '')),
    seriesVersionURL: (sid) => `/series/${encodeURIComponent(sid)}?versions=1`,
    teardownShelfObserver: () => {},
    closeConfirmModal: () => {},
    confirmModal: async () => true,
    paintAdminUpdateBanner: () => {},
    updateNavSearchInput: () => {},
    syncShelfMergeToggle: () => {},
    setFilterExpanded: () => {},
    normalizeBrowseView: (v) => v || 'series',
    librarySourceText: (libId) => {
      const lib = (state.libraries || []).find((l) => l.id === libId);
      return lib ? lib.name : (libId ? `书库 ${libId}` : '');
    },
    renderGrid: (items) => `<div class="grid">${(items || []).map((it) => `<div class="card">${esc(it.title || it.name)}</div>`).join('')}</div>`,
    bookTitleText: (b) => b.metadata?.title || b.name || '',
    fmtMiB: (b) => `${Math.round((Number(b) || 0) / (1024 * 1024))} MiB`,
    fmtBytes: (b) => `${Number(b) || 0} B`,
    fmtTime: (t) => String(t || '—'),
    fmtBgmCollectionType: () => '',
    displayPrefCardHTML: () => '<div id="display-pref-card"></div>',
    bindDisplayPrefControls: () => {},
    bytesToMiBInput: (b) => String(Math.round((Number(b) || 0) / (1024 * 1024))),
    mibInputToBytes: (v, min) => Math.max(Number(min) || 0, Number(v || 0) * 1024 * 1024),
    thumbURL: (url, params) => `${url}?${new URLSearchParams(params).toString()}`,
    renderPager: () => '',
    bindSeriesGridCards: () => {},
    bindLazyCovers: () => {},
    bindFavoriteButtons: () => {},
    buildFilterBarHTML: () => '<div id="filter-bar"></div>',
    bindFilterBarEvents: () => {},
    filterBarLoading: () => {},
    renderTaxonomyCheckboxes: () => '',
    refreshLibrarySelects: async () => {},
    ensureTaxonomies: async () => {},
    ensureLibrariesLoaded: async () => state.libraries,
    buildSeriesSearchHref: () => '/libraries',
    syncAdminTabChrome: () => {},
    loadAdminJobs: async () => {},
    renderSetup: () => { appEl.innerHTML = '<div id="setup-view"></div>'; },
    renderLogin: () => { appEl.innerHTML = '<div id="login-view"></div>'; },
    renderCollections: async () => { appEl.innerHTML = '<div id="collections-view"></div>'; },
    renderCollectionDetail: async () => {},
    renderReadLists: async () => {},
    renderReadListDetail: async () => {},
    renderSeriesDetail: async () => {},
    renderBookDetail: async () => {},
    renderAgentAuthPage: async () => {},
    renderAdmin: async () => {},
    addEventListener: (k, fn) => { routeListeners[k] = fn; },
    routeSeq: 1,
  };

  vm.createContext(ctx);
  vm.runInContext(coverURLSource, ctx);
  if (options.includeHomeAndLibraries) {
    const helperSlice = extractSlice('  function posterSkeletonHTML(', '  // --- Setup & Login Views ---');
    const homeLibSlice = extractSlice('  function renderHome(', '  // --- Series Detail View (/series/:id) ---');
    vm.runInContext(helperSlice + '\n' + homeLibSlice, ctx);
  }
  if (options.includeHistory) {
    const historySlice = extractSlice('  // --- Reading History Timeline (/history) ---', '  // --- Personal Account Settings Page (/account) ---');
    vm.runInContext(historySlice, ctx);
  }
  if (options.includeAccount) {
    const accountSlice = extractSlice('  // --- Personal Account Settings Page (/account) ---', '  // --- AI Agent One-Click Authorization Page (/agent-auth/:requestID) ---');
    vm.runInContext(accountSlice, ctx);
  }
  if (options.includeAdminSettings) {
    const settingsSlice = extractSlice('  // --- Admin Cache & Settings Tab ---', '  // --- Admin Security & API Keys Tab ---');
    vm.runInContext(settingsSlice, ctx);
  }
  if (options.includeRouter) {
    const routerSlice = extractSlice('  // --- Router ---', '  route();\n})();');
    const actionMenuSlice = extractSlice('  // --- Action Menus ---', '  // --- Navigation ---');
    vm.runInContext(actionMenuSlice + '\n' + routerSlice, ctx);
  }

  return {
    ctx,
    doc,
    appEl,
    state,
    storage,
    apiCalls,
    toasts,
    getResetDisplayPrefsCalls: () => resetDisplayPrefsCalls,
    getEnsureDisplayPrefsCalls: () => ensureDisplayPrefsCalls,
    getCurrentPath: () => currentPath,
    setLocation: (p, s = '') => { currentPath = p; currentSearch = s; },
  };
}

function deferred() {
  let resolve;
  let reject;
  const promise = new Promise((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
}

test('/account library visibility filter renders authorized libraries, saves changes, enforces in-flight guard, and reverts on error', async () => {
  let mePayload = {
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
    apiKeys: [],
    bangumiTracker: { enabled: false, hasToken: false, nsfwMode: 'skip' },
    bangumiOAuthConfigured: false,
  };

  let pendingPut = null;
  let failNextPut = false;
  const latestLibs = [{ id: 'lib-1', name: '115 主库' }];

  const h = createV33Harness({
    includeAccount: true,
    libraries: latestLibs,
    apiHandler: async (url, opts) => {
      if (url === '/admin/api/me') return mePayload;
      if (url === '/admin/api/me/preferences' && opts.method === 'PUT') {
        if (pendingPut) return pendingPut.promise;
        if (failNextPut) {
          failNextPut = false;
          throw new Error('保存失败');
        }
        return { allowNsfw: true, showNsfw: true, hiddenLibraryIds: opts.body.hiddenLibraryIds };
      }
      if (url === '/api/v1/libraries') {
        return mePayload._nextLibs || latestLibs;
      }
      if (url === '/admin/api/auth/api-keys' || url === '/admin/api/auth/sessions') {
        return [];
      }
      if (url.startsWith('/admin/api/bangumi/tracker')) {
        return null;
      }
      return {};
    },
  });

  await h.ctx.renderAccountPage();

  const filterBox = h.doc.getElementById('acc-lib-filter-box');
  assert.ok(filterBox, 'expected #acc-lib-filter-box when authorizedLibraries is non-empty');
  const checkboxes = h.appEl.querySelectorAll('input[data-acc-lib-id]');
  assert.equal(checkboxes.length, 2);
  assert.equal(checkboxes[0].checked, true);
  assert.equal(checkboxes[1].checked, false);

  const showAllBtn = h.doc.getElementById('acc-libs-show-all');
  assert.equal(showAllBtn.disabled, false);

  // Guard against duplicate in-flight PUTs
  pendingPut = deferred();
  checkboxes[0].checked = false;
  const firstSave = checkboxes[0].dispatch('change');
  assert.equal(showAllBtn.disabled, true);
  assert.equal(checkboxes[0].disabled, true);

  // Trigger a duplicate change while first request is still pending
  await checkboxes[1].dispatch('change');
  const putCallsDuringFlight = h.apiCalls.filter((c) => c.url === '/admin/api/me/preferences');
  assert.equal(putCallsDuringFlight.length, 1);

  mePayload._nextLibs = [];
  const p = pendingPut;
  pendingPut = null;
  p.resolve({ allowNsfw: true, showNsfw: true, hiddenLibraryIds: ['lib-1', 'lib-2'] });
  await firstSave;
  await new Promise((r) => setTimeout(r, 0));

  assert.equal(h.state.auth.hasHiddenLibraries, true);
  assert.equal(h.state.libraries.length, 0);
  assert.ok(h.doc.getElementById('acc-visible-libs').innerHTML.includes('已全部隐藏'));
  assert.ok(h.toasts.some((t) => t.msg.includes('已隐藏全部已授权书库')));

  // Error rollback restores previous hidden state
  failNextPut = true;
  checkboxes[0].checked = true;
  await checkboxes[0].dispatch('change');
  await new Promise((r) => setTimeout(r, 0));
  assert.equal(checkboxes[0].checked, false, 'failed PUT should revert checkbox to previous checked=false');
  assert.ok(h.toasts.some((t) => t.type === 'error' && t.msg.includes('保存失败')));

  // Clicking "全部显示" clears hiddenLibraryIds and refreshes state.libraries
  mePayload._nextLibs = [
    { id: 'lib-1', name: '115 主库' },
    { id: 'lib-2', name: 'WebDAV 仓库' },
  ];
  await showAllBtn.dispatch('click');
  await new Promise((r) => setTimeout(r, 0));
  const lastPut = h.apiCalls.filter((c) => c.url === '/admin/api/me/preferences').pop();
  assert.deepEqual(JSON.parse(JSON.stringify(lastPut.opts.body)), { hiddenLibraryIds: [] });
  assert.equal(h.state.auth.hasHiddenLibraries, false);
  assert.equal(h.state.libraries.length, 2);
  assert.equal(showAllBtn.disabled, true);
  assert.ok(checkboxes.every((cb) => cb.checked === true));
  assert.ok(h.toasts.some((t) => t.msg.includes('已设为显示全部已授权书库')));
});

test('/account hides library filter block when user has zero authorized libraries', async () => {
  const h = createV33Harness({
    includeAccount: true,
    apiHandler: async (url) => {
      if (url === '/admin/api/me') {
        return {
          user: {
            id: 'u-2',
            username: 'bob',
            role: 'user',
            allowNsfw: false,
            showNsfw: false,
            authorizedLibraries: [],
            hiddenLibraryIds: [],
          },
          apiKeys: [],
          bangumiTracker: { enabled: false, hasToken: false, nsfwMode: 'skip' },
          bangumiOAuthConfigured: false,
        };
      }
      if (url === '/admin/api/auth/api-keys' || url === '/admin/api/auth/sessions') {
        return [];
      }
      if (url.startsWith('/admin/api/bangumi/tracker')) {
        return null;
      }
      return {};
    },
  });

  await h.ctx.renderAccountPage();
  assert.equal(h.doc.getElementById('acc-lib-filter-box'), null);
});

test('renderHome and renderLibraries display friendly all-hidden recovery card instead of no-library errors', async () => {
  const emptyApi = async (url) => {
    if (url === '/api/v1/libraries') return [];
    if (url.startsWith('/api/v1/genres') || url.startsWith('/api/v1/tags') || url.startsWith('/api/v1/publishers') || url.startsWith('/api/v1/authors')) return [];
    if (url.startsWith('/admin/api/bookshelf/continue-reading')) return { content: [], totalElements: 0 };
    if (url.startsWith('/api/v1/series')) return { content: [], totalElements: 0, totalPages: 0 };
    return {};
  };

  // Case 1: regular user with hasHiddenLibraries=true
  const hHidden = createV33Harness({
    includeHomeAndLibraries: true,
    auth: {
      claimed: true,
      authenticated: true,
      role: 'user',
      userId: 'u-1',
      hasHiddenLibraries: true,
      authorizedLibrariesCount: 2,
    },
    libraries: [],
    apiHandler: emptyApi,
  });

  await hHidden.ctx.renderHome();
  await new Promise((r) => setTimeout(r, 0));
  const homeLibsHidden = hHidden.doc.getElementById('home-libs');
  assert.ok(homeLibsHidden && homeLibsHidden.innerHTML.includes('当前已隐藏全部已授权书库'));
  assert.ok(homeLibsHidden.innerHTML.includes('href="/account"'));
  assert.ok(!homeLibsHidden.innerHTML.includes('请联系管理员分配权限'));

  await hHidden.ctx.renderLibraries('');
  const pageContentHidden = hHidden.doc.getElementById('page-content');
  assert.ok(pageContentHidden && pageContentHidden.innerHTML.includes('当前已隐藏全部已授权书库'));
  assert.ok(pageContentHidden.innerHTML.includes('前往账号设置恢复显示'));
  assert.ok(!pageContentHidden.innerHTML.includes('请联系管理员分配权限'));

  // Case 2: zero authorized libraries and none hidden -> original empty guidance remains
  const hNone = createV33Harness({
    includeHomeAndLibraries: true,
    auth: {
      claimed: true,
      authenticated: true,
      role: 'user',
      userId: 'u-2',
      hasHiddenLibraries: false,
      authorizedLibrariesCount: 0,
    },
    libraries: [],
    apiHandler: emptyApi,
  });

  await hNone.ctx.renderHome();
  await new Promise((r) => setTimeout(r, 0));
  const homeLibsNone = hNone.doc.getElementById('home-libs');
  assert.ok(homeLibsNone && homeLibsNone.innerHTML.includes('分配书库访问权限'));
  assert.ok(!homeLibsNone.innerHTML.includes('当前已隐藏全部已授权书库'));
});

test('/admin?tab=settings removes show_nsfw checkbox and omits show_nsfw from PUT payload', async () => {
  const h = createV33Harness({
    includeAdminSettings: true,
    auth: { claimed: true, authenticated: true, role: 'admin', userId: 'u-admin' },
    apiHandler: async (url, opts) => {
      if (url === '/admin/api/settings' && !opts.method) {
        return {
          show_nsfw: false,
          api_rate_per_second: 5,
          downurl_ttl_seconds: 1200,
          page_prefetch_count: 6,
          volume_index_prefetch_enabled: true,
          volume_index_prefetch_remaining_pages: 4,
          range_cache_max_bytes: 512 * 1024 * 1024,
          page_cache_max_bytes: 1024 * 1024 * 1024,
          thumb_cache_max_bytes: 512 * 1024 * 1024,
        };
      }
      if (url === '/admin/api/cache/stats') return { range_bytes: 0, page_bytes: 0, thumb_bytes: 0 };
      if (url === '/admin/api/archive-passwords') return [];
      if (url === '/admin/api/settings' && opts.method === 'PUT') return { ok: true };
      return {};
    },
  });

  const container = h.doc.createElement('div');
  await h.ctx.renderAdminSettings(container);

  assert.ok(!container.innerHTML.includes('name="show_nsfw"'));
  assert.ok(container.innerHTML.includes('/admin?tab=users') && container.innerHTML.includes('/account'));

  const form = h.doc.getElementById('sys-settings-form');
  assert.ok(form);
  await form.dispatch('submit');

  const putCall = h.apiCalls.find((c) => c.url === '/admin/api/settings' && c.opts.method === 'PUT');
  assert.ok(putCall, 'expected PUT /admin/api/settings');
  assert.equal(Object.prototype.hasOwnProperty.call(putCall.opts.body, 'show_nsfw'), false);
});

test('renderHome uses new continue-reading aggregate endpoint with merge_bangumi and renders otherInProgressCount badge', async () => {
  const h = createV33Harness({
    includeHomeAndLibraries: true,
    storage: { fk115_merge_bangumi: '1' },
    libraries: [{ id: 'lib-1', name: '主库' }],
    apiHandler: async (url) => {
      if (url.startsWith('/admin/api/bookshelf/continue-reading')) {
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
                seriesTitle: '链锯人',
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
                seriesTitle: '胆大党',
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
      if (url.startsWith('/api/v1/series')) return { content: [], totalElements: 0, totalPages: 0 };
      return {};
    },
  });

  await h.ctx.renderHome();
  await new Promise((r) => setTimeout(r, 0));

  const crCall = h.apiCalls.find((c) => c.url.startsWith('/admin/api/bookshelf/continue-reading'));
  assert.ok(crCall);
  assert.match(crCall.url, /merge_bangumi=1/);

  const homeContinue = h.doc.getElementById('home-continue');
  assert.equal(h.doc.getElementById('home-libs').innerHTML, '');
  assert.ok(!h.doc.getElementById('page-content').innerHTML.includes('browse-head'));
  assert.ok(!h.doc.getElementById('page-content').innerHTML.includes('lib-strip'));
  assert.ok(homeContinue.innerHTML.includes('另有 2 卷在读'));
  assert.ok(homeContinue.innerHTML.includes('?versions=1'));
  // Second item has otherInProgressCount=0 so count only appears once
  assert.equal(homeContinue.innerHTML.split('卷在读').length - 1, 1);
});

test('renderHistory uses aggregate history API, displays totalBooks, shows sub-source on cross-source merge, and syncs fk115_merge_bangumi toggle', async () => {
  const nowSec = Math.floor(Date.now() / 1000);
  const h = createV33Harness({
    includeHistory: true,
    storage: { fk115_merge_bangumi: '1' },
    libraries: [
      { id: 'lib-1', name: '115 主库' },
      { id: 'lib-2', name: 'WebDAV 备库' },
    ],
    apiHandler: async (url) => {
      if (url.startsWith('/admin/api/bookshelf/history')) {
        return {
          content: [
            {
              dayKey: '2026-11-26',
              groupKey: 'bgm:1234',
              mergedByBangumi: true,
              bgmSubjectId: '1234',
              seriesTitle: '葬送的芙莉莲',
              primary: {
                id: 'b-10',
                seriesId: 's-10',
                libraryId: 'lib-1',
                seriesTitle: '葬送的芙莉莲',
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
                  seriesTitle: '葬送的芙莉莲 (单行本)',
                  name: 'Vol.01.cbz',
                  number: 1,
                  media: { pagesCount: 180 },
                  readProgress: { page: 180, completed: true, readDate: nowSec - 600 },
                },
                {
                  id: 'b-09',
                  seriesId: 's-10',
                  libraryId: 'lib-1',
                  seriesTitle: '葬送的芙莉莲',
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
      return {};
    },
  });

  await h.ctx.renderHistory();

  const histCall1 = h.apiCalls.find((c) => c.url.startsWith('/admin/api/bookshelf/history'));
  assert.ok(histCall1);
  assert.match(histCall1.url, /size=30/);
  assert.match(histCall1.url, /tz_offset=/);
  assert.match(histCall1.url, /merge_bangumi=1/);

  const histContent = h.doc.getElementById('page-content').innerHTML;
  assert.ok(histContent.includes('共 42 卷记录'));
  assert.ok(histContent.includes('当天另有 2 卷'));
  // b-11 from lib-2 should show source badge, while b-09 from same s-10 & lib-1 should appear only once for lib-2
  assert.ok(histContent.includes('WebDAV 备库'));
  assert.ok(!histContent.includes('<span class="history-sub-source" title="115 主库">'));

  const mergeCb = h.doc.getElementById('history-merge-bgm');
  assert.ok(mergeCb && mergeCb.checked === true);
  mergeCb.checked = false;
  await mergeCb.dispatch('change');

  assert.equal(h.storage.getItem('fk115_merge_bangumi'), '0');
  const histCall2 = h.apiCalls.filter((c) => c.url.startsWith('/admin/api/bookshelf/history')).pop();
  assert.match(histCall2.url, /merge_bangumi=0/);
});

test('route() clears stale DOM, libraries, taxonomies, and displayPrefs immediately on user switch before ensureDisplayPrefs resolves', async () => {
  let seenDuringEnsure = null;
  const h = createV33Harness({
    includeRouter: true,
    pathname: '/',
    auth: { claimed: true, authenticated: true, role: 'user', userId: 'u-old', username: 'olduser' },
    libraries: [{ id: 'lib-old', name: 'Old Lib' }],
    apiHandler: async (url) => {
      if (url === '/admin/api/auth/status') {
        return { claimed: true, authenticated: true, role: 'user', userId: 'u-new', username: 'newuser' };
      }
      return {};
    },
    onEnsureDisplayPrefs: async ({ appEl, state }) => {
      seenDuringEnsure = {
        appHtml: appEl.innerHTML,
        librariesLen: state.libraries.length,
        taxonomiesLoaded: state.taxonomies.loaded,
      };
    },
  });

  h.appEl.innerHTML = '<div id="old-user-banner">old secret shelf</div>';
  h.state.taxonomies.loaded = true;
  h.ctx.renderHome = async () => { h.appEl.innerHTML = '<div id="new-home">new home</div>'; };

  await h.ctx.route();

  assert.deepEqual(seenDuringEnsure, {
    appHtml: '',
    librariesLen: 0,
    taxonomiesLoaded: false,
  });
  assert.equal(h.getResetDisplayPrefsCalls(), 1);
  assert.equal(h.getEnsureDisplayPrefsCalls(), 1);
  assert.equal(h.appEl.innerHTML, '<div id="new-home">new home</div>');
});

test('route() preserves #app DOM when same userId reloads route', async () => {
  let seenAppHtml = null;
  const h = createV33Harness({
    includeRouter: true,
    pathname: '/collections',
    auth: { claimed: true, authenticated: true, role: 'user', userId: 'u-1', username: 'alice' },
    libraries: [{ id: 'lib-1', name: 'Main Lib' }],
    apiHandler: async (url) => {
      if (url === '/admin/api/auth/status') {
        return { claimed: true, authenticated: true, role: 'user', userId: 'u-1', username: 'alice' };
      }
      return {};
    },
    onEnsureDisplayPrefs: async ({ appEl }) => {
      seenAppHtml = appEl.innerHTML;
    },
  });

  h.appEl.innerHTML = '<div class="keep">existing</div>';
  await h.ctx.route();

  assert.equal(seenAppHtml, '<div class="keep">existing</div>');
  assert.equal(h.getResetDisplayPrefsCalls(), 0);
  assert.equal(h.state.libraries.length, 1);
});

test('reader auto-webtoon page sampling helpers exclude covers/tiny/wide pages and trigger at >=2x(2.5) or >=1x(3.5)', () => {
  const fnStart = bridgeSource.indexOf('export function shouldRecordAutoWebtoonSample');
  const fnEnd = bridgeSource.indexOf('const READER_ENTRY_ORIGIN_KEY');
  assert.ok(fnStart >= 0 && fnEnd > fnStart);
  const rawSlice = bridgeSource.slice(fnStart, fnEnd)
    .replace(/export function /g, 'function ')
    .replace('(sample: AutoWebtoonPageSample): number | null', '(sample)')
    .replace('(sampledRatios: ReadonlyMap<number, number>): boolean', '(sampledRatios)');
  const readerCtx = { Map, Number };
  vm.createContext(readerCtx);
  vm.runInContext(rawSlice, readerCtx);

  const { shouldRecordAutoWebtoonSample, isAutoWebtoonRatioTriggered } = readerCtx;

  // Cover page (index 0) with totalPages >= 4 and ratio < 2.2 is skipped
  assert.equal(shouldRecordAutoWebtoonSample({ pageIndex: 0, naturalWidth: 800, naturalHeight: 1400, totalPages: 20 }), null);
  // Short gallery (<4 pages) allows index 0
  assert.equal(shouldRecordAutoWebtoonSample({ pageIndex: 0, naturalWidth: 800, naturalHeight: 2100, totalPages: 3 }), 2.625);
  // Cover with extreme strip ratio >= 2.2 still counts
  assert.equal(shouldRecordAutoWebtoonSample({ pageIndex: 0, naturalWidth: 800, naturalHeight: 2800, totalPages: 20 }), 3.5);
  // Tiny decoration < 200px wide or wide spread (ratio < 1) or pageIndex >= 5 are skipped
  assert.equal(shouldRecordAutoWebtoonSample({ pageIndex: 1, naturalWidth: 150, naturalHeight: 900, totalPages: 20 }), null);
  assert.equal(shouldRecordAutoWebtoonSample({ pageIndex: 1, naturalWidth: 1600, naturalHeight: 1100, totalPages: 20 }), null);
  assert.equal(shouldRecordAutoWebtoonSample({ pageIndex: 5, naturalWidth: 800, naturalHeight: 3200, totalPages: 20 }), null);

  // Ratio trigger rules
  const singleMedium = new Map([[1, 2.7]]);
  assert.equal(isAutoWebtoonRatioTriggered(singleMedium), false);

  const twoMedium = new Map([[1, 2.5], [2, 2.6]]);
  assert.equal(isAutoWebtoonRatioTriggered(twoMedium), true);

  const oneExtreme = new Map([[3, 3.5]]);
  assert.equal(isAutoWebtoonRatioTriggered(oneExtreme), true);
});

test('reader apply-host.py and KomgaHostBridge.ts restore shouldUseAutoWebtoonMode=true, narrow tags, and wire readingDirection + memory', () => {
  // Default shouldUseAutoWebtoonMode is NOT forced to false
  assert.ok(!applyHostSource.includes('shouldUseAutoWebtoonMode: false'));

  // Narrow MANGA_TAGS_BY_MANGA_TYPE replacement block excludes generic regional words
  const mangaConstantsPatch = fs.readFileSync(
    path.join(ROOT, 'web/reader/host/patches/MangaConstantsPatch.ts'),
    'utf8',
  );
  const viewerPatch = fs.readFileSync(
    path.join(ROOT, 'web/reader/host/patches/ReaderViewerHostPatch.tsx'),
    'utf8',
  );
  const allBridgeSources = [
    'KomgaHostBridge.ts',
    'ReaderProgressAndStorageSync.ts',
    'ReaderPageUrlPolicy.ts',
    'KomgaGraphqlShim.ts',
  ].map((f) => fs.readFileSync(path.join(ROOT, 'web/reader/host', f), 'utf8')).join('\n');

  assert.ok(applyHostSource.includes('MangaConstantsPatch.ts'), 'apply-host.py must wire MangaConstantsPatch.ts');
  const webtoonStart = mangaConstantsPatch.indexOf('[MangaType.WEBTOON]:');
  const tblEnd = mangaConstantsPatch.indexOf('};', webtoonStart);
  assert.ok(webtoonStart >= 0 && tblEnd > webtoonStart, 'expected replacement MANGA_TAGS_BY_MANGA_TYPE table');
  const tagsSection = mangaConstantsPatch.slice(webtoonStart, tblEnd);
  for (const forbidden of ["'韩漫'", "'国漫'", "'Manhwa'", "'Manhua'", "'만화'", "'漫画'"]) {
    assert.ok(!tagsSection.includes(forbidden), `generic tag ${forbidden} must not force webtoon`);
  }
  for (const required of ["'条漫'", "'长图'", "'Long Strip'", "'Webtoon'", "'웹툰'", "'Vertical'"]) {
    assert.ok(tagsSection.includes(required), `explicit strip tag ${required} missing`);
  }

  // Host bridge & reader wiring checks
  assert.ok(allBridgeSources.includes('tags?: string[]'));
  assert.ok(allBridgeSources.includes('readingDirectionLock?: boolean'));
  assert.ok(allBridgeSources.includes('forceWebtoon'));
  assert.ok(allBridgeSources.includes('suppressAutoWebtoon'));
  assert.ok(allBridgeSources.includes('fk115_autoWebtoonDetected'));
  assert.ok(allBridgeSources.includes('items'));
  assert.ok(viewerPatch.includes('markAutoWebtoonDetected'));
  assert.ok(viewerPatch.includes('shouldRecordAutoWebtoonSample'));
  assert.ok(viewerPatch.includes('isAutoWebtoonRatioTriggered'));
});

test('app.css new v3.3.0 UI classes use theme CSS variables without hardcoded colors', () => {
  const selectors = [
    '.continue-badges',
    '.acc-lib-filter-box',
    '.acc-lib-item',
    '.history-toolbar .history-merge-toggle',
    '.history-sub-meta',
    '.history-sub-source',
  ];
  for (const sel of selectors) {
    const start = cssSource.indexOf(sel);
    assert.ok(start >= 0, `expected ${sel} in app.css`);
    const closeBrace = cssSource.indexOf('}', start);
    const block = cssSource.slice(start, closeBrace + 1);
    assert.ok(!/#[0-9a-fA-F]{3,8}\b/.test(block), `hardcoded hex color in ${sel}: ${block}`);
    assert.ok(!/\brgba?\(/.test(block), `hardcoded rgb/rgba color in ${sel}: ${block}`);
  }
});


// --- Libraries Browse, Sort, Advanced Filters & Card Size (from v40-w2b-ui) ---
test('P1-C4: libraries browse lazily loads & caches state.taxonomies/state.libraries and resize preserves #filter-form without blurring input', async () => {
  const apiCalls = [];
  const chipsSlice = extractSlice('  function posterSkeletonHTML(', '  // --- Setup & Login Views ---');
  const shelfSlice = extractSlice('  function renderHome(', '  // --- Series Detail View (/series/:id) ---');

  const elements = new Map();
  let filterFormCreateCount = 0;
  function makeEl(id = '', tag = 'div') {
    let html = '';
    const attrs = new Map();
    const el = {
      id,
      tagName: tag.toUpperCase(),
      value: '',
      hidden: false,
      disabled: false,
      checked: false,
      textContent: '',
      className: '',
      clientWidth: 1286,
      isConnected: true,
      getAttribute: (k) => (attrs.has(k) ? attrs.get(k) : null),
      setAttribute: (k, v) => attrs.set(k, String(v)),
      querySelectorAll: () => [],
      querySelector: () => null,
      get innerHTML() { return html; },
      set innerHTML(val) {
        html = String(val || '');
        const tagRe = /<([a-z0-9-]+)\b([^>]*?\sid="([^"]+)"[^>]*)>/gi;
        for (const m of html.matchAll(tagRe)) {
          const cid = m[3];
          if (cid === 'filter-form') filterFormCreateCount += 1;
          const child = makeEl(cid, m[1]);
          if (/\bhidden\b/i.test(m[2])) child.hidden = true;
          if (/\bdisabled\b/i.test(m[2])) child.disabled = true;
          const valMatch = m[2].match(/\bvalue="([^"]*)"/i);
          if (valMatch) child.value = valMatch[1];
          elements.set(cid, child);
        }
      },
    };
    if (id) elements.set(id, el);
    return el;
  }
  const pageContent = makeEl('page-content', 'main');
  const winEvents = new Map();
  const win = {
    innerWidth: 1350,
    innerHeight: 900,
    scrollX: 0,
    scrollY: 0,
    scrollTo() {},
    addEventListener: (t, fn) => winEvents.set(t, fn),
    removeEventListener: (t, fn) => { if (winEvents.get(t) === fn) winEvents.delete(t); },
  };
  const ctx = vm.createContext({
    URLSearchParams,
    AbortController,
    setTimeout,
    clearTimeout,
    window: win,
    document: {
      title: '',
      getElementById: (id) => elements.get(id) || null,
    },
    location: { pathname: '/libraries', search: '' },
    history: { state: null, replaceState() {} },
    localStorage: { getItem: () => '0', setItem() {} },
    routeSeq: 1,
    state: {
      auth: { authenticated: true, userId: 'u1', showNsfw: false, authorizedLibrariesCount: 1, hasHiddenLibraries: false },
      libraries: [],
      librariesScopeKey: '',
      taxonomies: { loaded: false, key: '', genres: [], tags: [], publishers: [] },
      coverVer: 100,
      shelfObserver: null,
      shelfAbort: null,
    },
    isAbortError: (e) => Boolean(e && e.name === 'AbortError'),
    teardownShelfObserver() {
      ctx.state.shelfResizeCleanup?.();
      ctx.state.shelfResizeCleanup = null;
    },
    displayPref: (name) => (name === 'shelfInfiniteScroll' ? false : 36),
    mergedWorks: () => false,
    providerLabel: () => 'local',
    seriesCardHTML: (s) => `<a class="poster-card" data-series-id="${s.id}">${s.name}</a>`,
    renderShell: (_nav, html) => { pageContent.innerHTML = html; },
    navigate() {},
    esc: (v) => String(v ?? ''),
    api: async (url) => {
      apiCalls.push(url);
      if (url === '/api/v1/libraries') return [{ id: 'lib1', name: '主库', providerType: 'local' }];
      if (url.startsWith('/admin/api/bookshelf/genres')) return { items: [{ name: '科幻', count: 12 }, { name: '冒险', count: 5 }], totalUnique: 2, truncated: false };
      if (url.startsWith('/admin/api/bookshelf/tags')) return { items: [{ name: '经典', count: 9 }], totalUnique: 1, truncated: false };
      if (url === '/api/v1/publishers') return ['讲谈社'];
      if (url.startsWith('/api/v1/series?')) {
        return { content: [{ id: 's1', name: '作品 1' }], totalElements: 50, totalPages: 2 };
      }
      return [];
    },
  });
  vm.runInContext(chipsSlice + '\n' + shelfSlice, ctx);

  // 1. First render with collapsed advanced panel & no URL taxonomy params -> ZERO taxonomy fetches!
  await ctx.renderLibraries('');
  assert.equal(apiCalls.filter((u) => u === '/api/v1/libraries').length, 1);
  assert.equal(apiCalls.filter((u) => u === '/api/v1/publishers' || u.startsWith('/admin/api/bookshelf/genres') || u.startsWith('/admin/api/bookshelf/tags')).length, 0, 'taxonomies must be deferred while advanced panel is collapsed');

  // 2. Expanding #f-adv-toggle fetches /api/v1/publishers ONCE and stores in state.taxonomies (genres/tags stay lazy until picker click)
  elements.get('f-adv-toggle').onclick();
  await new Promise((r) => setImmediate(r));
  assert.equal(apiCalls.filter((u) => u === '/api/v1/publishers').length, 1);
  assert.equal(ctx.state.taxonomies.loaded, true);
  assert.deepEqual(ctx.state.taxonomies.publishers, ['讲谈社']);

  // 3. Turning to page 1 reuses BOTH state.libraries AND state.taxonomies (0 redundant requests!)
  ctx.location.search = '?page=1';
  await ctx.renderLibraries('');
  assert.equal(apiCalls.filter((u) => u === '/api/v1/libraries').length, 1, 'libraries must be reused from cache');
  assert.equal(apiCalls.filter((u) => u === '/api/v1/publishers').length, 1, 'publishers must be reused from state.taxonomies');
  assert.match(elements.get('f-pub').innerHTML, /讲谈社/);

  // 4. Resize silent refresh updates #shelf-results-region WITHOUT recreating #filter-form or clearing #f-q draft text
  const formBeforeResize = elements.get('filter-form');
  const formCreatesBeforeResize = filterFormCreateCount;
  elements.get('f-q').value = '正在输入的关键词';
  pageContent.clientWidth = 1140;
  elements.get('library-cards').clientWidth = 1140;
  winEvents.get('resize')();
  await new Promise((r) => setTimeout(r, 230));
  assert.equal(filterFormCreateCount, formCreatesBeforeResize, 'resize must not overwrite #filter-form');
  assert.equal(elements.get('filter-form'), formBeforeResize);
  assert.equal(elements.get('f-q').value, '正在输入的关键词', 'unsaved search input must survive resize');

  // 5. Bumping coverVer invalidates cache on next navigation + publisher filter
  ctx.state.coverVer = 101;
  ctx.location.search = '?publisher=%E8%AE%B2%E8%B0%88%E7%A4%BE';
  await ctx.renderLibraries('');
  assert.equal(apiCalls.filter((u) => u === '/api/v1/libraries').length, 2, 'coverVer change invalidates libraries cache');
  assert.equal(apiCalls.filter((u) => u === '/api/v1/publishers').length, 2, 'coverVer change invalidates taxonomies cache');
});


function makePrefsSandbox({ storageInit = {}, pathname = '/account', apiHandler } = {}) {
  const storeMap = new Map(Object.entries(storageInit));
  const localStorage = {
    getItem: (k) => (storeMap.has(k) ? String(storeMap.get(k)) : null),
    setItem: (k, v) => storeMap.set(String(k), String(v)),
    removeItem: (k) => storeMap.delete(String(k)),
  };
  const dataset = {};
  const controls = new Map();
  const toasts = [];
  const routeCalls = [];
  const apiCalls = [];

  function parseControlsFromHTML(html) {
    controls.clear();
    for (const m of html.matchAll(/<select\b([^>]*?\sid="([^"]+)"[^>]*)>([\s\S]*?)<\/select>/gi)) {
      const attrs = m[1];
      const id = m[2];
      const body = m[3];
      const prefMatch = attrs.match(/data-display-pref="([^"]+)"/);
      const isCardSize = /data-card-size-select/.test(attrs);
      const selMatch = body.match(/<option\b[^>]*value="([^"]*)"[^>]*selected/i);
      controls.set(id, {
        id,
        type: 'select-one',
        value: selMatch ? selMatch[1] : '',
        disabled: false,
        innerHTML: body,
        isCardSize,
        prefName: prefMatch ? prefMatch[1] : null,
        getAttribute: (k) => (k === 'data-display-pref' ? (prefMatch ? prefMatch[1] : null) : null),
        onchange: null,
      });
    }
    for (const m of html.matchAll(/<input\b([^>]*?\sid="([^"]+)"[^>]*)>/gi)) {
      const attrs = m[1];
      const id = m[2];
      const prefMatch = attrs.match(/data-display-pref="([^"]+)"/);
      controls.set(id, {
        id,
        type: /type="checkbox"/i.test(attrs) ? 'checkbox' : 'text',
        checked: /\bchecked\b/i.test(attrs),
        value: '',
        disabled: false,
        prefName: prefMatch ? prefMatch[1] : null,
        getAttribute: (k) => (k === 'data-display-pref' ? (prefMatch ? prefMatch[1] : null) : null),
        onchange: null,
      });
    }
  }

  const root = {
    querySelectorAll(sel) {
      if (sel === '[data-display-pref]') return Array.from(controls.values()).filter((c) => c.prefName);
      if (sel === '[data-card-size-select]') return Array.from(controls.values()).filter((c) => c.isCardSize);
      return [];
    },
  };

  const doc = {
    documentElement: { dataset },
    querySelectorAll: (sel) => root.querySelectorAll(sel),
    getElementById: (id) => controls.get(id) || null,
  };

  const ctx = vm.createContext({
    Object,
    Array,
    Map,
    Set,
    Number,
    String,
    Boolean,
    Math,
    Promise,
    THEME_MODE_KEY: 'fk115_theme_mode',
    localStorage,
    document: doc,
    location: { pathname },
    esc: (v) => String(v ?? '').replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;').replace(/"/g, '&quot;'),
    toast: (msg, kind = 'ok') => toasts.push({ msg, kind }),
    route: async (opts) => { routeCalls.push(opts); },
    api: async (url, opts = {}) => {
      apiCalls.push({ url, method: (opts.method || 'GET').toUpperCase(), body: opts.body });
      if (apiHandler) return apiHandler(url, opts);
      return {};
    },
  });

  const prefsSlice = extractSlice('  const DISPLAY_PREFS = {', '  async function copyTextSafeGlobal(');
  vm.runInContext(prefsSlice + '\nthis.state = state; this.DISPLAY_PREFS = DISPLAY_PREFS;', ctx);
  ctx.state.auth.authenticated = true;
  ctx.state.auth.userId = 'u-w2b';

  return { ctx, storeMap, dataset, controls, toasts, routeCalls, apiCalls, root, parseControlsFromHTML };
}


test('W2B #9: bookshelf sort dropdown exposes 标题 Z-A (metadata.titleSort,desc) right after 标题 A-Z', async () => {
  const chipsSlice = extractSlice('  function posterSkeletonHTML(', '  // --- Setup & Login Views ---');
  const shelfSlice = extractSlice('  function renderHome(', '  // --- Series Detail View (/series/:id) ---');
  const elements = new Map();
  const navigated = [];
  const apiCalls = [];

  function makeEl(id = '', tag = 'div') {
    let html = '';
    const attrs = new Map();
    const el = {
      id,
      tagName: tag.toUpperCase(),
      value: '',
      hidden: false,
      disabled: false,
      checked: false,
      textContent: '',
      className: '',
      clientWidth: 1200,
      isConnected: true,
      getAttribute: (k) => (attrs.has(k) ? attrs.get(k) : null),
      setAttribute: (k, v) => attrs.set(k, String(v)),
      querySelectorAll: () => [],
      querySelector: () => null,
      get innerHTML() { return html; },
      set innerHTML(val) {
        html = String(val || '');
        const tagRe = /<([a-z0-9-]+)\b([^>]*?\sid="([^"]+)"[^>]*)>/gi;
        for (const m of html.matchAll(tagRe)) {
          const cid = m[3];
          const child = makeEl(cid, m[1]);
          if (/\bhidden\b/i.test(m[2])) child.hidden = true;
          const valMatch = m[2].match(/\bvalue="([^"]*)"/i);
          if (valMatch) child.value = valMatch[1];
          elements.set(cid, child);
        }
        const sortSel = html.match(/<select\b[^>]*id="f-sort"[^>]*>([\s\S]*?)<\/select>/i);
        if (sortSel && elements.has('f-sort')) {
          elements.get('f-sort').innerHTML = sortSel[1];
          const selOpt = sortSel[1].match(/<option\b[^>]*value="([^"]*)"[^>]*selected/i);
          if (selOpt) elements.get('f-sort').value = selOpt[1];
        }
      },
    };
    if (id) elements.set(id, el);
    return el;
  }
  const pageContent = makeEl('page-content', 'main');
  const ctx = vm.createContext({
    URLSearchParams,
    AbortController,
    setTimeout,
    clearTimeout,
    window: { innerWidth: 1280, innerHeight: 800, scrollX: 0, scrollY: 0, scrollTo() {}, addEventListener() {}, removeEventListener() {} },
    document: { title: '', documentElement: { dataset: {} }, getElementById: (id) => elements.get(id) || null },
    location: { pathname: '/libraries', search: '?sort=metadata.titleSort,desc' },
    history: { state: null, replaceState() {} },
    localStorage: { getItem: () => null, setItem() {} },
    routeSeq: 1,
    state: {
      auth: { authenticated: true, userId: 'u1', showNsfw: false, authorizedLibrariesCount: 1, hasHiddenLibraries: false },
      libraries: [],
      librariesScopeKey: '',
      taxonomies: { loaded: false, key: '', genres: [], tags: [], publishers: [] },
      coverVer: 1,
    },
    isAbortError: (e) => Boolean(e && e.name === 'AbortError'),
    teardownShelfObserver() {},
    displayPref: (name) => (name === 'shelfPageSize' ? 36 : false),
    mergedWorks: () => false,
    providerLabel: () => 'local',
    seriesCardHTML: (s) => `<a class="poster-card" data-series-id="${s.id}">${s.name}</a>`,
    renderShell: (_nav, html) => { pageContent.innerHTML = html; },
    navigate: (url) => navigated.push(url),
    esc: (v) => String(v ?? ''),
    api: async (url) => {
      apiCalls.push(url);
      if (url === '/api/v1/libraries') return [{ id: 'lib1', name: '主库', providerType: 'local' }];
      if (url.startsWith('/api/v1/series?')) return { content: [{ id: 's1', name: 'Z作品' }], totalElements: 1, totalPages: 1 };
      return [];
    },
  });
  vm.runInContext(chipsSlice + '\n' + shelfSlice, ctx);
  await ctx.renderLibraries('');

  const sortHTML = elements.get('f-sort').innerHTML;
  const idxAsc = sortHTML.indexOf('value="metadata.titleSort,asc"');
  const idxDesc = sortHTML.indexOf('value="metadata.titleSort,desc"');
  assert.ok(idxAsc >= 0 && idxDesc > idxAsc, '标题 Z-A must follow 标题 A-Z in #f-sort');
  assert.match(sortHTML, /<option value="metadata\.titleSort,desc"\s+selected>标题 Z-A<\/option>/);
  assert.ok(apiCalls.some((u) => u.includes('sort=metadata.titleSort%2Cdesc')), 'API request must pass metadata.titleSort,desc');

  elements.get('f-sort').value = 'metadata.titleSort,desc';
  elements.get('f-sort').onchange();
  assert.ok(navigated.at(-1).includes('sort=metadata.titleSort%2Cdesc'));
});


test('W2B #20: shelfExpandAdvanced uses per-pref toast and expands only on wide screens (>780px) with strict === true', async () => {
  // 1. Account toggles emit dedicated toast messages (no infinite-scroll toast leak!)
  const hPrefs = makePrefsSandbox({
    pathname: '/libraries',
    apiHandler: async (url) => {
      if (url === '/api/v1/client-settings/user/list') {
        return { 'webui.shelf.expandAdvanced': { value: '1' } };
      }
      return null;
    },
  });
  const html = hPrefs.ctx.displayPrefCardHTML();
  hPrefs.parseControlsFromHTML(html);
  hPrefs.ctx.bindDisplayPrefControls(hPrefs.root);

  const advToggle = hPrefs.controls.get('disp-pref-shelfExpandAdvanced');
  const infToggle = hPrefs.controls.get('disp-pref-shelfInfiniteScroll');
  assert.ok(advToggle && infToggle);

  advToggle.checked = true;
  await advToggle.onchange();
  assert.match(hPrefs.toasts.at(-1).msg, /高级筛选/);
  assert.doesNotMatch(hPrefs.toasts.at(-1).msg, /无限滚动|分页浏览/);

  advToggle.checked = false;
  await advToggle.onchange();
  assert.match(hPrefs.toasts.at(-1).msg, /高级筛选/);
  assert.doesNotMatch(hPrefs.toasts.at(-1).msg, /无限滚动|分页浏览/);

  infToggle.checked = true;
  await infToggle.onchange();
  assert.equal(hPrefs.toasts.at(-1).msg, '已开启无限滚动浏览');

  // Remote sync on /libraries changing shelfExpandAdvanced triggers route({ reuseAuth: true })
  hPrefs.ctx.resetDisplayPrefs();
  await hPrefs.ctx.ensureDisplayPrefs();
  assert.equal(hPrefs.ctx.displayPref('shelfExpandAdvanced'), true);
  assert.equal(hPrefs.routeCalls.length, 1);
  assert.deepEqual(JSON.parse(JSON.stringify(hPrefs.routeCalls[0])), { reuseAuth: true });

  // 2. renderLibraries behavior across wide/narrow/default/non-boolean truthy mock
  const chipsSlice = extractSlice('  function posterSkeletonHTML(', '  // --- Setup & Login Views ---');
  const shelfSlice = extractSlice('  function renderHome(', '  // --- Series Detail View (/series/:id) ---');

  async function runShelfCase({ prefVal, innerWidth }) {
    const elements = new Map();
    const apiCalls = [];
    function makeEl(id = '', tag = 'div') {
      let inner = '';
      const attrs = new Map();
      const el = {
        id,
        tagName: tag.toUpperCase(),
        value: '',
        hidden: false,
        disabled: false,
        textContent: '',
        className: '',
        clientWidth: Math.max(320, innerWidth - 40),
        isConnected: true,
        getAttribute: (k) => (attrs.has(k) ? attrs.get(k) : null),
        setAttribute: (k, v) => attrs.set(k, String(v)),
        querySelectorAll: () => [],
        querySelector: () => null,
        get innerHTML() { return inner; },
        set innerHTML(val) {
          inner = String(val || '');
          for (const m of inner.matchAll(/<([a-z0-9-]+)\b([^>]*?\sid="([^"]+)"[^>]*)>/gi)) {
            const child = makeEl(m[3], m[1]);
            if (/\bhidden\b/i.test(m[2])) child.hidden = true;
            const ariaExp = m[2].match(/aria-expanded="([^"]+)"/i);
            if (ariaExp) child.setAttribute('aria-expanded', ariaExp[1]);
            elements.set(m[3], child);
          }
        },
      };
      if (id) elements.set(id, el);
      return el;
    }
    const pageContent = makeEl('page-content', 'main');
    const ctx = vm.createContext({
      URLSearchParams,
      AbortController,
      setTimeout,
      clearTimeout,
      window: { innerWidth, innerHeight: 800, scrollX: 0, scrollY: 0, scrollTo() {}, addEventListener() {}, removeEventListener() {} },
      document: { title: '', documentElement: { dataset: {} }, getElementById: (id) => elements.get(id) || null },
      location: { pathname: '/libraries', search: '' },
      history: { state: null, replaceState() {} },
      localStorage: { getItem: () => null, setItem() {} },
      routeSeq: 1,
      state: {
        auth: { authenticated: true, userId: 'u1', showNsfw: false, authorizedLibrariesCount: 1, hasHiddenLibraries: false },
        libraries: [],
        librariesScopeKey: '',
        taxonomies: { loaded: false, key: '', genres: [], tags: [], publishers: [] },
        coverVer: 1,
      },
      isAbortError: (e) => Boolean(e && e.name === 'AbortError'),
      teardownShelfObserver() {},
      displayPref: (name) => (name === 'shelfExpandAdvanced' ? prefVal : (name === 'shelfPageSize' ? 36 : false)),
      mergedWorks: () => false,
      providerLabel: () => 'local',
      seriesCardHTML: (s) => `<a class="poster-card" data-series-id="${s.id}">${s.name}</a>`,
      renderShell: (_nav, bodyHTML) => { pageContent.innerHTML = bodyHTML; },
      navigate() {},
      esc: (v) => String(v ?? ''),
      api: async (url) => {
        apiCalls.push(url);
        if (url === '/api/v1/libraries') return [{ id: 'lib1', name: '主库', providerType: 'local' }];
        if (url.startsWith('/admin/api/bookshelf/genres')) return { items: [{ name: '科幻', count: 1 }], totalUnique: 1, truncated: false };
        if (url.startsWith('/admin/api/bookshelf/tags')) return { items: [{ name: '经典', count: 1 }], totalUnique: 1, truncated: false };
        if (url === '/api/v1/publishers') return ['讲谈社'];
        if (url.startsWith('/api/v1/series?')) return { content: [{ id: 's1', name: '作品1' }], totalElements: 1, totalPages: 1 };
        return [];
      },
    });
    vm.runInContext(chipsSlice + '\n' + shelfSlice, ctx);
    await ctx.renderLibraries('');
    await new Promise((r) => setImmediate(r));
    return {
      panelHidden: elements.get('filter-advanced-panel').hidden,
      ariaExpanded: elements.get('f-adv-toggle').getAttribute('aria-expanded'),
      taxCalls: apiCalls.filter((u) => u === '/api/v1/publishers' || u.startsWith('/admin/api/bookshelf/')).length,
    };
  }

  // Default false on desktop -> collapsed & 0 taxonomy calls
  const defDesktop = await runShelfCase({ prefVal: false, innerWidth: 1280 });
  assert.equal(defDesktop.panelHidden, true);
  assert.equal(defDesktop.ariaExpanded, 'false');
  assert.equal(defDesktop.taxCalls, 0);

  // Enabled true on wide screen (>780px) -> auto-expanded & publisher call (genres/tags remain lazy on picker open)
  const onDesktop = await runShelfCase({ prefVal: true, innerWidth: 1280 });
  assert.equal(onDesktop.panelHidden, false);
  assert.equal(onDesktop.ariaExpanded, 'true');
  assert.equal(onDesktop.taxCalls, 1);

  // Enabled true on narrow screen (<=780px) -> collapsed & 0 taxonomy calls
  for (const narrowWidth of [780, 390]) {
    const onNarrow = await runShelfCase({ prefVal: true, innerWidth: narrowWidth });
    assert.equal(onNarrow.panelHidden, true, `width ${narrowWidth} must stay collapsed`);
    assert.equal(onNarrow.ariaExpanded, 'false');
    assert.equal(onNarrow.taxCalls, 0);
  }

  // Non-boolean truthy mock (36) -> strict === true rejects it -> collapsed & 0 taxonomy calls
  const nonBool = await runShelfCase({ prefVal: 36, innerWidth: 1280 });
  assert.equal(nonBool.panelHidden, true);
  assert.equal(nonBool.taxCalls, 0);
});

test('W2B #21: 3-tier card size persists in localStorage, drives measureGridColumns/homePosterFetchSize, and updates shelf inline', async () => {
  // CSS checks: default rule preserved + compact/large overrides + compact mobile button stack
  assert.match(cssSource, /html\[data-card-size="compact"\] \.poster-grid\s*\{\s*grid-template-columns:\s*repeat\(auto-fill,\s*minmax\(132px,\s*1fr\)\);/);
  assert.match(cssSource, /html\[data-card-size="large"\] \.poster-grid\s*\{\s*grid-template-columns:\s*repeat\(auto-fill,\s*minmax\(212px,\s*1fr\)\);/);
  assert.match(cssSource, /html\[data-card-size="compact"\] \.poster-grid\s*\{\s*grid-template-columns:\s*repeat\(auto-fill,\s*minmax\(104px,\s*1fr\)\);/);
  assert.match(cssSource, /html\[data-card-size="large"\] \.poster-grid\s*\{\s*grid-template-columns:\s*repeat\(auto-fill,\s*minmax\(164px,\s*1fr\)\);/);
  assert.match(cssSource, /html\[data-card-size="compact"\] \.book-poster-actions\s*\{[^}]*flex-direction:\s*column;/);

  // 1. Account card size control saves only to localStorage (zero client-settings PATCH)
  const h = makePrefsSandbox({ storageInit: { fk115_card_size: 'invalid-val' } });
  assert.equal(h.ctx.getCardSize(), 'standard');
  const html = h.ctx.displayPrefCardHTML();
  h.parseControlsFromHTML(html);
  h.ctx.bindDisplayPrefControls(h.root);
  const accCardSelect = h.controls.get('disp-pref-cardSize');
  assert.ok(accCardSelect, '#disp-pref-cardSize must render on /account');
  assert.equal(accCardSelect.value, 'standard');

  accCardSelect.value = 'compact';
  accCardSelect.onchange();
  assert.equal(h.storeMap.get('fk115_card_size'), 'compact');
  assert.equal(h.dataset.cardSize, 'compact');
  assert.equal(h.apiCalls.length, 0, 'card size must remain local-only without server PATCH');

  accCardSelect.value = 'large';
  accCardSelect.onchange();
  assert.equal(h.storeMap.get('fk115_card_size'), 'large');
  assert.equal(h.dataset.cardSize, 'large');

  accCardSelect.value = 'standard';
  accCardSelect.onchange();
  assert.equal(h.storeMap.get('fk115_card_size'), 'standard');
  assert.equal(h.dataset.cardSize, undefined, 'standard size must remove data-card-size to use default CSS rule');

  // 2. measureGridColumns & homePosterFetchSize + bookshelf inline #f-card-size switch
  const prefsSlice = extractSlice('  const DISPLAY_PREFS = {', '  async function copyTextSafeGlobal(');
  const chipsSlice = extractSlice('  function posterSkeletonHTML(', '  // --- Setup & Login Views ---');
  const shelfSlice = extractSlice('  function renderHome(', '  // --- Series Detail View (/series/:id) ---');

  const elements = new Map();
  let formCreates = 0;
  function makeEl(id = '', tag = 'div') {
    let inner = '';
    const attrs = new Map();
    const el = {
      id,
      tagName: tag.toUpperCase(),
      value: '',
      hidden: false,
      disabled: false,
      textContent: '',
      className: '',
      clientWidth: 1404,
      isConnected: true,
      getAttribute: (k) => (attrs.has(k) ? attrs.get(k) : null),
      setAttribute: (k, v) => attrs.set(k, String(v)),
      querySelectorAll: () => [],
      querySelector: () => null,
      get innerHTML() { return inner; },
      set innerHTML(val) {
        inner = String(val || '');
        for (const m of inner.matchAll(/<([a-z0-9-]+)\b([^>]*?\sid="([^"]+)"[^>]*)>/gi)) {
          if (m[3] === 'filter-form') formCreates += 1;
          const child = makeEl(m[3], m[1]);
          if (/\bhidden\b/i.test(m[2])) child.hidden = true;
          elements.set(m[3], child);
        }
      },
    };
    if (id) elements.set(id, el);
    return el;
  }
  const pageContent = makeEl('page-content', 'main');
  const storeMap = new Map();
  const dataset = {};
  const requestedSizes = [];
  const win = { innerWidth: 1440, innerHeight: 900, scrollX: 0, scrollY: 0, scrollTo() {}, addEventListener() {}, removeEventListener() {} };
  const ctx = vm.createContext({
    Object,
    Array,
    Map,
    Set,
    Number,
    String,
    Boolean,
    Math,
    Promise,
    URLSearchParams,
    AbortController,
    setTimeout,
    clearTimeout,
    THEME_MODE_KEY: 'fk115_theme_mode',
    window: win,
    document: {
      title: '',
      documentElement: { dataset },
      getElementById: (id) => elements.get(id) || null,
      querySelectorAll: () => [],
    },
    location: { pathname: '/libraries', search: '' },
    history: { state: null, replaceState() {} },
    localStorage: {
      getItem: (k) => (storeMap.has(k) ? storeMap.get(k) : null),
      setItem: (k, v) => storeMap.set(k, String(v)),
      removeItem: (k) => storeMap.delete(k),
    },
    routeSeq: 1,
    mergedWorks: () => false,
    providerLabel: () => 'local',
    seriesCardHTML: (s) => `<a class="poster-card" data-series-id="${s.id}">${s.name}</a>`,
    renderShell: (_nav, bodyHTML) => { pageContent.innerHTML = bodyHTML; },
    navigate() {},
    toast() {},
    esc: (v) => String(v ?? ''),
    api: async (url) => {
      if (url === '/api/v1/libraries') return [{ id: 'lib1', name: '主库', providerType: 'local' }];
      if (url.startsWith('/api/v1/series?')) {
        const u = new URL(url, 'http://test.invalid');
        requestedSizes.push(Number(u.searchParams.get('size')));
        return { content: [{ id: 's1', name: '作品1' }], totalElements: 100, totalPages: 3 };
      }
      return [];
    },
  });
  vm.runInContext(prefsSlice + '\n' + chipsSlice + '\n' + shelfSlice + '\nthis.state = state;', ctx);
  ctx.state.auth.authenticated = true;
  ctx.state.auth.userId = 'u1';

  // Verify homePosterFetchSize formula
  assert.equal(ctx.homePosterFetchSize(0), 0);
  assert.equal(ctx.homePosterFetchSize(1), 12);
  assert.equal(ctx.homePosterFetchSize(12), 22);
  assert.equal(ctx.homePosterFetchSize(18), 28);
  assert.equal(ctx.homePosterFetchSize(36), 46);
  assert.equal(ctx.homePosterFetchSize(60), 60);

  // Verify measureGridColumns for all 3 sizes across desktop (1404px) & mobile (336px = 360px viewport)
  ctx.setCardSize('compact', { silent: true });
  win.innerWidth = 1440;
  assert.equal(ctx.measureGridColumns({ className: 'poster-grid', clientWidth: 1404 }, 'poster'), Math.floor((1404 + 16) / (132 + 16))); // 9
  win.innerWidth = 360;
  assert.equal(ctx.measureGridColumns({ className: 'poster-grid', clientWidth: 336 }, 'poster'), 3); // 3 cols on 360px!

  ctx.setCardSize('standard', { silent: true });
  win.innerWidth = 1440;
  assert.equal(ctx.measureGridColumns({ className: 'poster-grid', clientWidth: 1404 }, 'poster'), 7);
  win.innerWidth = 360;
  assert.equal(ctx.measureGridColumns({ className: 'poster-grid', clientWidth: 336 }, 'poster'), 2);

  ctx.setCardSize('large', { silent: true });
  win.innerWidth = 1440;
  assert.equal(ctx.measureGridColumns({ className: 'poster-grid', clientWidth: 1404 }, 'poster'), 6);
  win.innerWidth = 390;
  assert.equal(ctx.measureGridColumns({ className: 'poster-grid', clientWidth: 366 }, 'poster'), 2);

  // Render shelf at standard (7 cols -> 35/page), switch inline to compact (9 cols -> 36/page) then large (6 cols -> 36, then test 1260px -> 5 cols -> 35/page)
  ctx.setCardSize('standard', { silent: true });
  win.innerWidth = 1440;
  await ctx.renderLibraries('');
  assert.equal(formCreates, 1);
  assert.equal(requestedSizes.at(-1), 35); // round(36/7)*7 = 35

  const shelfSizeSelect = elements.get('f-card-size');
  assert.ok(shelfSizeSelect, '#f-card-size must render in bookshelf filter bar');
  shelfSizeSelect.onchange({ target: { value: 'compact' } });
  await new Promise((r) => setImmediate(r));
  assert.equal(dataset.cardSize, 'compact');
  assert.equal(storeMap.get('fk115_card_size'), 'compact');
  assert.equal(requestedSizes.at(-1), 36); // round(36/9)*9 = 36
  assert.equal(formCreates, 1, 'inline card size switch must partially update grid without recreating #filter-form');

  // Switch a second time to large on 1200px container (5 cols -> round(36/5)*5 = 35)
  elements.get('library-cards').clientWidth = 1200;
  shelfSizeSelect.onchange({ target: { value: 'large' } });
  await new Promise((r) => setImmediate(r));
  assert.equal(dataset.cardSize, 'large');
  assert.equal(requestedSizes.at(-1), 35);
  assert.equal(formCreates, 1, 'second consecutive inline switch must still preserve #filter-form');
});


// --- Hidden Libraries Chain Rematch Exclusion (from v42-ui) ---
// Lightweight DOM container parser supporting nested card updates, querySelector, querySelectorAll, form/input/select/textarea/button controls.
function createInteractiveContainer() {
  const byId = new Map();
  let controls = [];

  function parseAttrs(raw) {
    const map = new Map();
    for (const m of String(raw || '').matchAll(/([a-zA-Z0-9_-]+)(?:=(?:"([^"]*)"|'([^']*)'))?/g)) {
      map.set(m[1], m[2] !== undefined ? m[2] : (m[3] !== undefined ? m[3] : ''));
    }
    return map;
  }

  function makeNode(tag, attrsRaw = '', innerText = '') {
    const attrs = parseAttrs(attrsRaw);
    let html = '';
    const node = {
      tagName: tag.toUpperCase(),
      id: attrs.get('id') || '',
      name: attrs.get('name') || '',
      type: attrs.get('type') || (tag.toLowerCase() === 'button' ? 'button' : ''),
      value: attrs.get('value') || '',
      checked: attrs.has('checked'),
      disabled: attrs.has('disabled'),
      hidden: attrs.has('hidden'),
      isConnected: true,
      files: [],
      textContent: innerText.replace(/<[^>]+>/g, '').trim(),
      classList: {
        _set: new Set((attrs.get('class') || '').split(/\s+/).filter(Boolean)),
        add(c) { this._set.add(c); },
        remove(c) { this._set.delete(c); },
        contains(c) { return this._set.has(c); },
        toggle(c, force) {
          if (force === undefined) {
            if (this._set.has(c)) this._set.delete(c);
            else this._set.add(c);
          } else if (force) this._set.add(c);
          else this._set.delete(c);
        },
      },
      getAttribute(k) { return attrs.has(k) ? attrs.get(k) : null; },
      setAttribute(k, v) { attrs.set(k, String(v)); },
      removeAttribute(k) { attrs.delete(k); },
      hasAttribute(k) { return attrs.has(k); },
      get innerHTML() { return html; },
      set innerHTML(val) {
        html = String(val || '');
        if (this.id === 'admin-feedback-card' || this.id === 'root-body' || this.id === 'fb-images-list') {
          indexTree(this, html);
        }
      },
      querySelector(sel) { return queryOne(this, sel); },
      querySelectorAll(sel) { return queryAll(this, sel); },
      closest() { return null; },
    };
    if (node.id) byId.set(node.id, node);
    return node;
  }

  function indexTree(scopeNode, html) {
    const prevNodes = scopeNode._descendants || [];
    for (const prev of prevNodes) {
      if (prev.id && byId.get(prev.id) === prev && prev !== scopeNode) byId.delete(prev.id);
    }
    const found = [];
    const register = (tag, attrsRaw, inner = '') => {
      const n = makeNode(tag, attrsRaw, inner);
      found.push(n);
      return n;
    };

    for (const m of html.matchAll(/<(div|section|nav|form|button|input|select|textarea|span|a|details)\b([^>]*)>/gi)) {
      const tag = m[1].toLowerCase();
      const attrsRaw = m[2];
      if (tag === 'div' && /\bid="admin-feedback-card"/.test(attrsRaw) && scopeNode.id !== 'admin-feedback-card') {
        const cardStart = m.index + m[0].length;
        const diagIdx = html.indexOf('<div class="card" id="admin-diagnostics-card">', cardStart);
        const cardHTML = diagIdx > cardStart ? html.slice(cardStart, diagIdx) : html.slice(cardStart);
        const cardNode = register('div', attrsRaw);
        cardNode._rawHTML = cardHTML;
        cardNode.innerHTML = cardHTML;
        continue;
      }
      if (tag === 'select') {
        const closeIdx = html.indexOf('</select>', m.index);
        const body = closeIdx > m.index ? html.slice(m.index + m[0].length, closeIdx) : '';
        const node = register(tag, attrsRaw, body);
        const firstOpt = body.match(/<option\b[^>]*value="([^"]*)"/i);
        const selOpt = body.match(/<option\b[^>]*value="([^"]*)"[^>]*selected/i);
        node.value = selOpt ? selOpt[1] : (firstOpt ? firstOpt[1] : '');
        continue;
      }
      if (tag === 'button' || tag === 'a') {
        const closeIdx = html.indexOf(`</${tag}>`, m.index);
        const inner = closeIdx > m.index ? html.slice(m.index + m[0].length, closeIdx) : '';
        register(tag, attrsRaw, inner);
        continue;
      }
      register(tag, attrsRaw);
    }
    scopeNode._descendants = found;
    if (scopeNode.id === 'root-body') controls = found;
  }

  function matchSel(node, sel) {
    if (!node) return false;
    if (sel.startsWith('#')) return node.id === sel.slice(1);
    const attrEq = sel.match(/^([a-z0-9-]*)?\[([a-zA-Z0-9_-]+)(?:="([^"]*)")?\]$/);
    if (attrEq) {
      if (attrEq[1] && node.tagName.toLowerCase() !== attrEq[1].toLowerCase()) return false;
      if (attrEq[3] !== undefined) return node.getAttribute(attrEq[2]) === attrEq[3];
      return node.hasAttribute(attrEq[2]);
    }
    return false;
  }

  function queryAll(scopeNode, sel) {
    const list = scopeNode._descendants || controls;
    const out = [];
    for (const n of list) {
      if (matchSel(n, sel)) out.push(n);
      if (n._descendants && n !== scopeNode) {
        for (const sub of n._descendants) {
          if (matchSel(sub, sel)) out.push(sub);
        }
      }
    }
    return out;
  }

  function queryOne(scopeNode, sel) {
    if (sel.startsWith('#')) {
      const list = scopeNode._descendants || controls;
      for (const n of list) {
        if (n.id === sel.slice(1)) return n;
        if (n._descendants && n !== scopeNode) {
          const hit = n._descendants.find((sub) => sub.id === sel.slice(1));
          if (hit) return hit;
        }
      }
      return byId.get(sel.slice(1)) || null;
    }
    return queryAll(scopeNode, sel)[0] || null;
  }

  const root = makeNode('div', 'id="root-body"');
  return { root, byId };
}

test('v4.2 Item 10 & 11: hidden libraries are excluded from chain rematch alerts, dismiss buttons call POST /admin/api/metadata/chain-reminder/dismiss, and overview/agent copy promote Official Feedback Center', async () => {
  const overviewSlice = extractSlice('  async function renderAdminOverview(body) {', '  let sourcesRenderSeq = 0;');
  const libsSlice = extractSlice('  // --- Admin Libraries Tab ---', '  async function browse115Drawer(');
  const actionMenuSlice = extractSlice('  // --- Action Menus ---', '  // --- Navigation ---');

  const dom = createInteractiveContainer();
  const apiCalls = [];
  const toasts = [];
  let libsPayload = [
    { id: 'lib-visible', name: '可见书库', providerType: 'local', rootPath: '/manga', enabled: true, metadataChainNeedsRematch: true },
    { id: 'lib-hidden', name: '隐藏书库', providerType: 'local', rootPath: '/hidden', enabled: false, metadataChainNeedsRematch: true },
  ];

  const ctx = vm.createContext({
    Object,
    Array,
    Map,
    Set,
    Number,
    String,
    Boolean,
    Math,
    URLSearchParams,
    CSS: { escape: (v) => String(v) },
    navigator: { userAgent: 'Mozilla/5.0' },
    location: { origin: 'http://localhost:25600', pathname: '/admin', search: '?tab=libraries' },
    document: {
      getElementById: (id) => dom.byId.get(id) || null,
      addEventListener() {},
      removeEventListener() {},
    },
    window: { addEventListener() {}, removeEventListener() {} },
    routeSeq: 1,
    state: { routeSeq: 1, auth: { userId: 'u-admin', isAdmin: true }, libraries: [], extMetaBatchSubmitting: false },
    isAndroidClient: () => false,
    esc: (v) => String(v ?? '').replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;').replace(/"/g, '&quot;'),
    fmtBytes: (n) => `${n || 0} B`,
    fmtTime: (t) => String(t || '-'),
    providerLabel: (p) => String(p || ''),
    formatScheduleSummary: () => '',
    extNormalizeChain: (v) => (Array.isArray(v) ? v : []),
    openLibraryChainModal() {},
    openModal() {},
    closeModal() {},
    confirmModal: async () => true,
    navigate() {},
    toast: (msg, kind = 'ok') => toasts.push({ msg, kind }),
    api: async (url, opts = {}) => {
      apiCalls.push({ url, method: (opts.method || 'GET').toUpperCase(), body: opts.body });
      if (url === '/admin/api/status') {
        return { version: 'v4.2.0', dataDir: '/data', libraries: 2, series: 10, books: 50, addresses: ['http://127.0.0.1:25600'] };
      }
      if (url === '/admin/api/libraries') return libsPayload;
      if (url === '/admin/api/webdav-accounts') return [];
      if (url === '/admin/api/gdrive-accounts') return [];
      if (url === '/admin/api/schedules') return { schedules: [], serverTimezone: 'UTC' };
      if (url === '/admin/api/metadata/overview') return { sources: [], libraryChains: {}, chainCandidates: [] };
      if (url === '/admin/api/metadata/chain-reminder/dismiss' && opts.method === 'POST') {
        const lid = opts.body && opts.body.libraryId;
        libsPayload = libsPayload.map((l) => (!lid || l.id === lid ? { ...l, metadataChainNeedsRematch: false } : l));
        return { dismissed: true, libraryId: lid || '' };
      }
      return {};
    },
  });
  vm.runInContext(actionMenuSlice + '\n' + overviewSlice + '\n' + libsSlice, ctx);

  // 1. Overview feedback card upgrades primary CTA to built-in one-click feedback & official portal
  await ctx.renderAdminOverview(dom.root);
  assert.match(dom.root.innerHTML, /href="\/admin\?tab=settings#diagnostics"[^>]*>一键反馈 Bug（附脱敏日志与截图）/);
  assert.match(dom.root.innerHTML, /href="https:\/\/malpha\.cc\/feedback"[^>]*>官方反馈中心 ↗/);
  assert.match(dom.root.innerHTML, /提交功能需求（GitHub）↗/);

  // 2. Libraries view excludes hidden lib from rematchLibsCount & badge
  await ctx.renderAdminLibraries(dom.root);
  assert.match(dom.root.innerHTML, /有 1 个书库的顺延链已变更/, 'hidden library must NOT be counted in rematchLibsCount');
  assert.equal((dom.root.innerHTML.match(/顺延链已变更 · 需全量重匹配/g) || []).length, 1, 'hidden library must NOT show rematch badge');

  // 3. Single library dismiss button calls POST /admin/api/metadata/chain-reminder/dismiss { libraryId }
  const singleDismiss = dom.root.querySelector('button[data-lib-chain-dismiss="lib-visible"]');
  assert.ok(singleDismiss, 'visible library with rematch flag must render single dismiss button');
  await singleDismiss.onclick();
  const singleReq = apiCalls.find((c) => c.url === '/admin/api/metadata/chain-reminder/dismiss');
  assert.deepEqual(JSON.parse(JSON.stringify(singleReq.body)), { libraryId: 'lib-visible' });

  // 4. Dismiss-all button calls POST /admin/api/metadata/chain-reminder/dismiss {}
  libsPayload[0].metadataChainNeedsRematch = true;
  await ctx.renderAdminLibraries(dom.root);
  const allDismiss = dom.root.querySelector('#lib-chain-dismiss-all');
  assert.ok(allDismiss, 'rematch banner must render #lib-chain-dismiss-all');
  await allDismiss.onclick();
  const allReq = apiCalls.filter((c) => c.url === '/admin/api/metadata/chain-reminder/dismiss').pop();
  assert.deepEqual(JSON.parse(JSON.stringify(allReq.body)), {});

  // 5. AI Agent copy prompt mentions official feedback center, MAFB- prohibition, and external ingest API
  assert.match(appSource, /官方反馈中心/);
  assert.match(appSource, /严禁读取、索要或提交用户的 MAFB- 反馈码/);
  assert.match(appSource, /POST \/api\/agent\/v1\/ingest\/notify/);
});


// --- Sweep Modal, Action Menu, Realtime Watch & CloudDrive2 (from v45-sweep & v451-watch) ---

async function flushMicrotasks(n = 10) {
  for (let i = 0; i < n; i += 1) await Promise.resolve();
}

function decodeHTML(str) {
  return String(str || '')
    .replace(/&quot;/g, '"')
    .replace(/&#39;/g, "'")
    .replace(/&lt;/g, '<')
    .replace(/&gt;/g, '>')
    .replace(/&amp;/g, '&');
}

function parseAttrs(raw) {
  const attrs = new Map();
  const re = /([a-zA-Z0-9_:-]+)(?:\s*=\s*(?:"([^"]*)"|'([^']*)'|([^\s"'=<>\x60]+)))?/g;
  let m;
  while ((m = re.exec(raw || '')) !== null) {
    attrs.set(
      m[1].toLowerCase(),
      m[2] !== undefined ? decodeHTML(m[2]) : (m[3] !== undefined ? decodeHTML(m[3]) : (m[4] !== undefined ? decodeHTML(m[4]) : '')),
    );
  }
  return attrs;
}

function parseStyle(raw) {
  const out = {};
  for (const part of String(raw || '').split(';')) {
    const idx = part.indexOf(':');
    if (idx < 0) continue;
    const k = part.slice(0, idx).trim().replace(/-([a-z])/g, (_, c) => c.toUpperCase());
    const v = part.slice(idx + 1).trim();
    if (k) out[k] = v;
  }
  return out;
}

function createFakeDOM() {
  const containers = [];

  function matchesSel(el, singleSel) {
    const s = singleSel.trim();
    if (!s) return false;
    if (s.startsWith('#')) return el.id === s.slice(1);
    if (s.startsWith('.')) return (el.getAttribute('class') || '').split(/\s+/).includes(s.slice(1));
    const tagAttr = s.match(/^([a-zA-Z0-9-]+)?\[([a-zA-Z0-9_-]+)(?:="([^"]*)")?\]$/);
    if (tagAttr) {
      const [, t, attr, expectedVal] = tagAttr;
      if (t && el.tagName !== t.toUpperCase()) return false;
      if (!el.attrs.has(attr.toLowerCase())) return false;
      if (expectedVal !== undefined && el.attrs.get(attr.toLowerCase()) !== expectedVal) return false;
      return true;
    }
    if (/^[a-zA-Z0-9-]+$/.test(s)) return el.tagName === s.toUpperCase();
    return false;
  }

  function queryOnList(list, selector) {
    const parts = String(selector).split(',').map((p) => p.trim()).filter(Boolean);
    return list.filter((el) => parts.some((p) => matchesSel(el, p)));
  }

  function parseElements(html, owner) {
    const elements = [];
    const stack = [];
    const tagRe = /<\/?([a-zA-Z0-9-]+)([^>]*)>/g;
    let m;
    while ((m = tagRe.exec(html)) !== null) {
      const full = m[0];
      const tag = m[1].toLowerCase();
      if (full.startsWith('</')) {
        if (tag === 'select') {
          for (let i = stack.length - 1; i >= 0; i -= 1) {
            if (stack[i].tagName === 'SELECT') {
              const sel = stack[i];
              stack.splice(i, 1);
              if (sel._options.length > 0 && !sel._hasSelectedOption) sel.value = sel._options[0].value;
              break;
            }
          }
        }
        continue;
      }
      const attrs = parseAttrs(m[2] || '');
      if (tag === 'option') {
        const optVal = attrs.has('value') ? attrs.get('value') : '';
        const isSel = attrs.has('selected');
        for (let i = stack.length - 1; i >= 0; i -= 1) {
          if (stack[i].tagName === 'SELECT') {
            stack[i]._options.push({ value: optVal, selected: isSel });
            if (isSel) {
              stack[i].value = optVal;
              stack[i]._hasSelectedOption = true;
            }
            break;
          }
        }
        continue;
      }
      let innerText = '';
      if (tag === 'button' || tag === 'span' || tag === 'div' || tag === 'a') {
        const closeIdx = html.indexOf(`</${tag}>`, m.index + full.length);
        if (closeIdx > m.index) {
          innerText = decodeHTML(html.slice(m.index + full.length, closeIdx).replace(/<[^>]+>/g, '')).trim();
        }
      }
      const el = {
        tagName: tag.toUpperCase(),
        id: attrs.get('id') || '',
        attrs,
        style: parseStyle(attrs.get('style') || ''),
        isConnected: true,
        disabled: attrs.has('disabled'),
        checked: attrs.has('checked'),
        open: attrs.has('open'),
        hidden: attrs.has('hidden'),
        value: attrs.has('value') ? attrs.get('value') : '',
        textContent: innerText,
        placeholder: attrs.get('placeholder') || '',
        title: attrs.get('title') || '',
        className: attrs.get('class') || '',
        _options: [],
        _hasSelectedOption: false,
        _listeners: new Map(),
        _owner: owner,
        reportValidity() { return true; },
        getAttribute(name) {
          const k = String(name).toLowerCase();
          return this.attrs.has(k) ? this.attrs.get(k) : null;
        },
        setAttribute(name, val) {
          this.attrs.set(String(name).toLowerCase(), String(val));
        },
        removeAttribute(name) {
          this.attrs.delete(String(name).toLowerCase());
        },
        hasAttribute(name) {
          return this.attrs.has(String(name).toLowerCase());
        },
        addEventListener(type, fn) {
          const list = this._listeners.get(type) || [];
          list.push(fn);
          this._listeners.set(type, list);
        },
        querySelectorAll(sel) {
          if (this._subElements) return queryOnList(this._subElements, sel);
          return queryOnList(owner ? owner._elements : elements, sel);
        },
        querySelector(sel) {
          return this.querySelectorAll(sel)[0] || null;
        },
        contains() { return false; },
        closest() { return null; },
        classList: {
          contains(name) { return (attrs.get('class') || '').split(/\s+/).includes(name); },
          add(name) {
            const set = new Set((attrs.get('class') || '').split(/\s+/).filter(Boolean));
            set.add(name);
            attrs.set('class', Array.from(set).join(' '));
            el.className = attrs.get('class');
          },
          remove(name) {
            const set = new Set((attrs.get('class') || '').split(/\s+/).filter(Boolean));
            set.delete(name);
            attrs.set('class', Array.from(set).join(' '));
            el.className = attrs.get('class');
          },
          toggle(name, enabled) {
            const set = new Set((attrs.get('class') || '').split(/\s+/).filter(Boolean));
            if (enabled) set.add(name);
            else set.delete(name);
            attrs.set('class', Array.from(set).join(' '));
            el.className = attrs.get('class');
          },
        },
      };
      if (tag === 'select') {
        let selHTML = '';
        Object.defineProperty(el, 'innerHTML', {
          get() { return selHTML; },
          set(v) {
            selHTML = String(v || '');
            const parsed = parseElements(`<select>${selHTML}</select>`, this);
            const innerSel = parsed[0];
            if (innerSel) {
              el._options = innerSel._options;
              el._hasSelectedOption = innerSel._hasSelectedOption;
              if (el._options.length > 0) {
                el.value = innerSel._hasSelectedOption ? innerSel.value : el._options[0].value;
              }
            }
          },
          configurable: true,
        });
        stack.push(el);
      } else if (tag === 'div' || tag === 'details') {
        let subHTML = '';
        Object.defineProperty(el, 'innerHTML', {
          get() { return subHTML; },
          set(v) {
            subHTML = String(v || '');
            const parsed = parseElements(subHTML, owner);
            for (const old of el._subElements || []) old.isConnected = false;
            el._subElements = parsed;
            if (owner) {
              owner._elements = owner._elements.filter((x) => x._subParent !== el);
              for (const p of parsed) {
                p._subParent = el;
                owner._elements.push(p);
              }
            }
          },
          configurable: true,
        });
      }
      elements.push(el);
    }
    return elements;
  }

  function makeContainer(id = '') {
    const box = {
      id,
      isConnected: true,
      style: {},
      _html: '',
      _elements: [],
      get innerHTML() { return this._html; },
      set innerHTML(val) {
        for (const old of this._elements) old.isConnected = false;
        this._html = String(val || '');
        this._elements = parseElements(this._html, this);
      },
      querySelectorAll(sel) { return queryOnList(this._elements, sel); },
      querySelector(sel) { return queryOnList(this._elements, sel)[0] || null; },
      contains() { return false; },
    };
    containers.push(box);
    return box;
  }

  const doc = {
    getElementById(id) {
      for (let i = containers.length - 1; i >= 0; i -= 1) {
        const c = containers[i];
        if (c.id === id) return c;
        for (let j = c._elements.length - 1; j >= 0; j -= 1) {
          if (c._elements[j].id === id) return c._elements[j];
        }
      }
      return null;
    },
    addEventListener() {},
    removeEventListener() {},
  };

  return { doc, makeContainer };
}


test('F3: Admin Libraries sweep modal (1A/2A/3A/4A), remembered fast-path, batch sweep, edit sweep prefs, and pipeline trigger badge', async () => {
  const actionMenuSlice = extractSlice('  // --- Action Menus ---', '  // --- Navigation ---');
  const cryptSectionSlice = extractSlice('  function renderLibraryCryptSectionHTML(', '  function openWebDAVModal(');
  const libSlice = extractSlice('  async function renderAdminLibraries(', '  async function browse115Drawer(');
  const jobsSlice = extractSlice('  function paintAdminJobs(', '  // --- Admin Cache & Settings Tab ---');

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
  let sweepPrefs = {};
  const requests = [];
  const toasts = [];
  const navigated = [];
  const { doc, makeContainer } = createFakeDOM();
  const body = makeContainer('admin-body');
  const modalBody = makeContainer('modal-body');
  const modalFoot = makeContainer('modal-foot');
  let modalOpenCount = 0;
  let lastModalTitle = '';

  const ctx = vm.createContext({
    document: doc,
    window: { addEventListener() {}, removeEventListener() {}, matchMedia: () => ({ matches: false }) },
    navigator: { userAgent: 'Mozilla/5.0' },
    location: { pathname: '/admin', search: '?tab=libraries' },
    history: { replaceState() {} },
    localStorage: { getItem: () => null, setItem() {} },
    URLSearchParams,
    CSS: { escape: (v) => String(v) },
    routeSeq: 1,
    state: { routeSeq: 1, auth: { userId: 'u-admin', isAdmin: true }, libraries: [], extMetaBatchSubmitting: false, adminTab: 'libraries' },
    currentUserId: () => 'u-admin',
    esc: (v) => String(v == null ? '' : v).replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;').replace(/"/g, '&quot;'),
    fmtBytes: (n) => `${n || 0} B`,
    fmtTime: (t) => String(t || '-'),
    providerLabel: (p, w) => (p === 'local' ? '本地' : (p === 'webdav' ? `WebDAV (${w || ''})` : p)),
    formatScheduleSummary: () => '',
    pipelineStageLabel: (s) => s,
    extNormalizeChain: (v) => (Array.isArray(v) ? v : []),
    openLibraryChainModal: () => {},
    openBatchMaintModal: () => {},
    bumpCoverVersion: () => {},
    schedulePoll: () => {},
    stopPolling: () => {},
    jumpToSection: () => {},
    renderMaintJobRows: () => '',
    bindMaintCancelButtons: () => {},
    confirmModal: async () => true,
    toast: (msg, kind = 'ok') => toasts.push({ msg, kind }),
    navigate: (url) => navigated.push(url),
    closeModal: () => {},
    openModal: (cfg) => {
      modalOpenCount += 1;
      lastModalTitle = cfg.title || '';
      modalBody.innerHTML = cfg.bodyHTML || '';
      modalFoot.innerHTML = cfg.footHTML || '';
      if (cfg.onMount) cfg.onMount(modalBody);
    },
    api: async (url, opts = {}) => {
      const method = (opts.method || 'GET').toUpperCase();
      requests.push([url, method, opts.body ? JSON.parse(JSON.stringify(opts.body)) : null]);
      if (url === '/admin/api/libraries') return libraries;
      if (url === '/admin/api/webdav-accounts') return [];
      if (url === '/admin/api/gdrive-accounts') return [];
      if (url === '/admin/api/schedules') return { timezone: 'Asia/Shanghai', schedules };
      if (url === '/admin/api/sweep-prefs') return { prefs: JSON.parse(JSON.stringify(sweepPrefs)) };
      if (url === '/admin/api/metadata/overview') return { sources: [], libraryChains: {} };
      if (url === '/admin/api/libraries/sweep' && method === 'POST') {
        const b = opts.body || {};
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
      if (url.endsWith('/sweep-pref') && method === 'PUT') {
        const lid = decodeURIComponent(url.split('/')[4]);
        sweepPrefs[lid] = Object.assign({ libraryId: lid }, opts.body);
        return sweepPrefs[lid];
      }
      return {};
    },
  });

  vm.runInNewContext(`${actionMenuSlice}\n${cryptSectionSlice}\n${libSlice}\n${jobsSlice}\nthis.renderAdminLibraries = renderAdminLibraries;\nthis.paintAdminJobs = paintAdminJobs;`, ctx);
  await ctx.renderAdminLibraries(body);

  // 1. Top batch bar has disabled 扫库 (0) and 单独操作 ▾ action-menu trigger initially
  const batchSweep = doc.getElementById('lib-batch-sweep');
  const standaloneBtn = doc.getElementById('lib-batch-standalone-btn');
  assert.equal(batchSweep.disabled, true);
  assert.equal(batchSweep.textContent, '扫库 (0)');
  assert.ok(standaloneBtn && standaloneBtn.classList.contains('action-menu-trigger'));
  assert.equal(standaloneBtn.disabled, true);
  assert.match(doc.getElementById('lib-batch-hint').textContent, /单独操作 ▾/);

  // 2. Pure local library sweep (4A): shows ONLY local cover option (no remote option), remember=true saves & skips modal next time!
  modalOpenCount = 0;
  body.querySelector('button[data-lib-sweep="lib-local"]').onclick();
  assert.equal(modalOpenCount, 1);
  assert.equal(lastModalTitle, '扫库选项 · 本地库');
  assert.ok(doc.getElementById('sweep-local'), 'local library must show local cover option');
  assert.equal(doc.getElementById('sweep-remote'), null, 'pure local library must NOT show remote cover option (4A)');
  doc.getElementById('sweep-local').checked = true;
  doc.getElementById('sweep-remember').checked = true;
  requests.length = 0;
  await doc.getElementById('sweep-start-btn').onclick();
  assert.deepEqual(requests[0], [
    '/admin/api/libraries/sweep', 'POST',
    {
      libraryIds: ['lib-local'],
      overrides: { 'lib-local': { scanMemberLibraryIds: [], extractLocalCover: true, extractRemoteCover: false, remoteCoverLimit: 5 } },
      defaultOptions: { scanMemberLibraryIds: [], extractLocalCover: true, extractRemoteCover: false, remoteCoverLimit: 5 },
      remember: true,
    },
  ]);
  assert.equal(navigated.at(-1), '/admin?tab=jobs&section=pipelines');

  // Second click on remembered local library bypasses modal directly!
  requests.length = 0;
  modalOpenCount = 0;
  await body.querySelector('button[data-lib-sweep="lib-local"]').onclick();
  assert.equal(modalOpenCount, 0, 'remembered library must not reopen sweep modal');
  assert.deepEqual(requests[0], ['/admin/api/libraries/sweep', 'POST', { libraryIds: ['lib-local'], useSaved: true }]);

  // 3. Pure remote library sweep (4A + 2A): shows ONLY remote option, limit hidden until checked, defaults to 5, unlimited -> -1
  modalOpenCount = 0;
  body.querySelector('button[data-lib-sweep="lib-remote"]').onclick();
  assert.equal(modalOpenCount, 1);
  assert.equal(doc.getElementById('sweep-local'), null, 'pure remote library must NOT show local cover option (4A)');
  const remCb = doc.getElementById('sweep-remote');
  const limWrap = doc.getElementById('sweep-remote-limit-wrap');
  const limInput = doc.getElementById('sweep-remote-limit');
  const unlimCb = doc.getElementById('sweep-remote-unlimited');
  assert.ok(remCb && limWrap && limInput && unlimCb);
  assert.equal(limWrap.style.display, 'none');
  assert.equal(limInput.value, '5');
  remCb.checked = true;
  remCb.onchange();
  assert.equal(limWrap.style.display, 'flex');
  unlimCb.checked = true;
  unlimCb.onchange();
  assert.equal(limInput.disabled, true);
  doc.getElementById('sweep-remember').checked = true;
  requests.length = 0;
  await doc.getElementById('sweep-start-btn').onclick();
  assert.equal(requests[0][2].overrides['lib-remote'].remoteCoverLimit, -1);
  assert.equal(requests[0][2].overrides['lib-remote'].extractRemoteCover, true);

  // 4. Union library with existing schedule borrows schedule scanMemberLibraryIds on first unremembered open (3A)
  body.querySelector('button[data-lib-sweep="lib-union-sched"]').onclick();
  assert.ok(doc.getElementById('sweep-local') && doc.getElementById('sweep-remote'), 'mixed union must show both local and remote cover options');
  const schedMembers = modalBody.querySelectorAll('.sweep-member-cb');
  assert.deepEqual(
    schedMembers.filter((cb) => cb.checked).map((cb) => cb.value),
    ['sub-115-1'],
    'unremembered union with schedule must borrow schedule scanMemberLibraryIds',
  );

  // 5. Union library without schedule defaults ONLY to local sub-library, never auto-checking WebDAV/115 (3A)
  body.querySelector('button[data-lib-sweep="lib-union-fresh"]').onclick();
  const freshMembers = modalBody.querySelectorAll('.sweep-member-cb');
  assert.deepEqual(
    freshMembers.filter((cb) => cb.checked).map((cb) => cb.value),
    ['sub-loc-2'],
    'unremembered union without schedule must default to local sub-libraries only',
  );

  // 6. Batch sweep: all selected remembered (lib-local + lib-remote) submits directly without modal!
  const selBox = (id, checked) => {
    const cb = body.querySelector(`input[data-lib-select="${id}"]`);
    cb.checked = checked;
    cb.onchange();
  };
  selBox('lib-local', true);
  selBox('lib-remote', true);
  assert.equal(batchSweep.disabled, false);
  assert.equal(batchSweep.textContent, '扫库 (2)');
  assert.equal(standaloneBtn.disabled, false);
  modalOpenCount = 0;
  requests.length = 0;
  await batchSweep.onclick();
  assert.equal(modalOpenCount, 0, 'batch sweep of all-remembered libraries must skip modal');
  assert.deepEqual(requests[0], ['/admin/api/libraries/sweep', 'POST', { libraryIds: ['lib-local', 'lib-remote'], useSaved: true }]);

  // Adding an unremembered union library opens the batch sweep modal
  selBox('lib-union-fresh', true);
  modalOpenCount = 0;
  batchSweep.onclick();
  assert.equal(modalOpenCount, 1, 'batch sweep with any unremembered top-level library must open modal');
  assert.match(lastModalTitle, /批量扫库选项（已选 3 个书库）/);

  // 7. Edit library modal exposes 手动扫库默认选项; unchecking remembered persists via PUT /sweep-pref so next 扫库 reopens modal!
  const localEditBtn = body.querySelectorAll('button[data-lib-edit]').find((b) => JSON.parse(b.getAttribute('data-lib-edit')).id === 'lib-local');
  localEditBtn.onclick();
  assert.ok(doc.getElementById('el-sweep-pref-section'));
  assert.equal(doc.getElementById('el-sweep-remember').checked, true);
  doc.getElementById('el-sweep-remember').checked = false;
  requests.length = 0;
  await doc.getElementById('el-save').onclick();
  assert.ok(requests.some(([u, m, b]) => u === '/admin/api/libraries/lib-local/sweep-pref' && m === 'PUT' && b.remembered === false));

  // Sub-library edit modal must NOT show sweep pref section
  const subEditBtn = body.querySelectorAll('button[data-lib-edit]').find((b) => JSON.parse(b.getAttribute('data-lib-edit')).id === 'sub-loc-1');
  subEditBtn.onclick();
  assert.equal(doc.getElementById('el-sweep-pref-section'), null);

  // 8. Jobs view renders '扫库' badge for triggerType='sweep'
  const jobsBody = makeContainer('jobs-body');
  ctx.paintAdminJobs(jobsBody, [
    { id: 'pl_sw', libraryId: 'lib-local', libraryName: '本地库', providerType: 'local', triggerType: 'sweep', stage: 'done', status: 'success', summary: '扫库完成' },
  ]);
  assert.match(jobsBody.innerHTML, />扫库<\/span>/);

  // 9. Nit-2: Selecting ONLY union sub-libraries (topTargets.length === 0) uses '已启动' toast prefix (not '已按记住的偏好启动')
  selBox('lib-local', false);
  selBox('lib-remote', false);
  selBox('lib-union-fresh', false);
  selBox('sub-loc-1', true);
  toasts.length = 0;
  requests.length = 0;
  await batchSweep.onclick();
  assert.equal(requests[0][0], '/admin/api/libraries/sweep');
  assert.deepEqual(requests[0][2].libraryIds, ['sub-loc-1']);
  assert.equal(toasts[0].msg, '已启动 1 个书库扫库', 'sub-library-only sweep must not claim saved top-level prefs');
});

test('R2-P1: 单独操作 ▾ action menu clamps within 360px viewport, handles Escape/outside/mutual-exclusion, keeps online checkbox open & remembers state', async () => {
  const actionMenuSlice = extractSlice('  // --- Action Menus ---', '  // --- Navigation ---');
  const cryptSectionSlice = extractSlice('  function renderLibraryCryptSectionHTML(', '  function openWebDAVModal(');
  const libSlice = extractSlice('  async function renderAdminLibraries(', '  async function browse115Drawer(');

  // Part A: 360px viewport clamping, disabled trigger guard, click-outside, Escape, mutual exclusion, and non-item checkbox click staying open
  {
    const doc = {
      documentElement: { clientWidth: 360, clientHeight: 640 },
      body: { appendChild(panel) { panel.parentElement = this; } },
      activeElement: null,
    };
    const menuCtx = vm.createContext({ document: doc });
    vm.runInContext(actionMenuSlice, menuCtx);

    const makeMenu = (rect, { disabled = false, panelWidth = 260 } = {}) => {
      const menu = {
        parentElement: { getBoundingClientRect: () => ({ right: 348 }) },
        appendChild(panel) { panel.parentElement = this; },
        querySelector: () => panel,
      };
      const trigger = {
        isConnected: true,
        disabled,
        getBoundingClientRect: () => rect,
        closest: (sel) => (sel === '.action-menu-trigger' ? trigger : menu),
        setAttribute(_k, v) { trigger.expanded = v; },
        focus() { doc.activeElement = trigger; },
      };
      const item = {
        disabled: false,
        closest: (sel) => (sel === '.action-menu-item' ? item : null),
        focus() { doc.activeElement = item; },
      };
      const checkbox = {
        checked: false,
        closest: () => null,
      };
      const panel = {
        hidden: true,
        style: {},
        offsetWidth: panelWidth,
        scrollHeight: 220,
        contains: (el) => el === item || el === checkbox,
        querySelector: () => item,
      };
      return { menu, trigger, panel, item, checkbox };
    };

    const disabledBatch = makeMenu({ left: 16, right: 102, top: 80, bottom: 110 }, { disabled: true });
    const cardStandalone = makeMenu({ left: 250, right: 336, top: 120, bottom: 150 });
    const cardMore = makeMenu({ left: 20, right: 90, top: 560, bottom: 590 });
    const click = (target) => menuCtx.handleActionMenuClick({ target });

    // Disabled trigger must never open
    click(disabledBatch.trigger);
    assert.equal(disabledBatch.panel.hidden, true);

    // Open right-side 单独操作 ▾ at 360px viewport: clamped inside [8, 352]
    click(cardStandalone.trigger);
    assert.equal(cardStandalone.panel.hidden, false);
    assert.equal(cardStandalone.panel.parentElement, doc.body);
    const rightPx = parseFloat(cardStandalone.panel.style.right);
    const renderedRight = 360 - rightPx;
    const renderedLeft = renderedRight - cardStandalone.panel.offsetWidth;
    assert.ok(renderedLeft >= 8 && renderedRight <= 352, `panel [${renderedLeft}, ${renderedRight}] must clamp inside [8, 352]`);

    // Clicking the online-scrape checkbox inside panel must NOT close the menu!
    cardStandalone.checkbox.checked = true;
    click(cardStandalone.checkbox);
    assert.equal(cardStandalone.panel.hidden, false, 'clicking checkbox inside panel must keep menu open');

    // Opening another action menu (更多 ▾) closes 单独操作 ▾ (mutual exclusion) and clamps left-side trigger too
    click(cardMore.trigger);
    assert.equal(cardStandalone.panel.hidden, true);
    assert.equal(cardStandalone.panel.parentElement, cardStandalone.menu);
    assert.equal(cardMore.panel.hidden, false);
    const moreRightPx = parseFloat(cardMore.panel.style.right);
    const moreLeft = 360 - moreRightPx - cardMore.panel.offsetWidth;
    assert.ok(moreLeft >= 8 && (360 - moreRightPx) <= 352, `left-edge menu [${moreLeft}, ${360 - moreRightPx}] must clamp inside [8, 352]`);

    // Reopen 单独操作 ▾ -> checkbox state persisted! Escape closes and restores focus to trigger
    click(cardStandalone.trigger);
    assert.equal(cardStandalone.checkbox.checked, true);
    menuCtx.handleActionMenuKeydown({ key: 'Escape', preventDefault() {} });
    assert.equal(cardStandalone.panel.hidden, true);
    assert.equal(doc.activeElement, cardStandalone.trigger);

    // Click outside closes menu; clicking .action-menu-item closes menu
    click(cardStandalone.trigger);
    click({ closest: () => null });
    assert.equal(cardStandalone.panel.hidden, true);

    click(cardStandalone.trigger);
    click(cardStandalone.item);
    assert.equal(cardStandalone.panel.hidden, true);
  }

  // Part B: Card-level online checkbox inside 单独操作 ▾ passes allowOnline: true to POST /admin/api/metadata/scrape
  //         and Nit-3 clears state.libraries = [] immediately after PUT /admin/api/libraries/{id} even if PUT /sweep-pref fails
  {
    const libraries = [
      { id: 'lib-1', name: '独立库', providerType: 'local', rootPath: '/l1', enabled: true, seriesCount: 1, bookCount: 1, comicBytes: 10 },
      {
        id: 'lib-u', name: '联合库', providerType: 'union', enabled: true, seriesCount: 1, bookCount: 1, comicBytes: 10,
        unionLayers: [{ memberLibraryId: 'sub-1', memberLibraryName: '子库1', providerType: 'local' }],
      },
      { id: 'sub-1', name: '子库1', providerType: 'local', rootPath: '/s1', enabled: true, unionParentId: 'lib-u', unionPriority: 0 },
    ];
    const requests = [];
    const toasts = [];
    let failSweepPref = false;
    const { doc, makeContainer } = createFakeDOM();
    const body = makeContainer('admin-body');
    const modalBody = makeContainer('modal-body');
    const modalFoot = makeContainer('modal-foot');
    const state = { routeSeq: 1, auth: { userId: 'u-admin', isAdmin: true }, libraries: [{ id: 'stale' }], extMetaBatchSubmitting: false, adminTab: 'libraries' };

    const ctx = vm.createContext({
      document: doc,
      window: { addEventListener() {}, removeEventListener() {} },
      navigator: { userAgent: 'Mozilla/5.0' },
      location: { pathname: '/admin', search: '?tab=libraries' },
      routeSeq: 1,
      state,
      currentUserId: () => 'u-admin',
      esc: (v) => String(v == null ? '' : v).replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;').replace(/"/g, '&quot;'),
      fmtBytes: () => '0 B',
      fmtTime: () => '-',
      providerLabel: (p) => p,
      formatScheduleSummary: () => '',
      extNormalizeChain: () => [],
      openLibraryChainModal: () => {},
      openBatchMaintModal: () => {},
      confirmModal: async () => true,
      toast: (msg, kind = 'ok') => toasts.push({ msg, kind }),
      navigate: () => {},
      closeModal: () => {},
      openModal: (cfg) => {
        modalBody.innerHTML = cfg.bodyHTML || '';
        modalFoot.innerHTML = cfg.footHTML || '';
        if (cfg.onMount) cfg.onMount(modalBody);
      },
      api: async (url, opts = {}) => {
        const method = (opts.method || 'GET').toUpperCase();
        requests.push([url, method, opts.body ? JSON.parse(JSON.stringify(opts.body)) : null]);
        if (url === '/admin/api/libraries') return libraries;
        if (url === '/admin/api/webdav-accounts') return [];
        if (url === '/admin/api/schedules') return { timezone: 'UTC', schedules: {} };
        if (url === '/admin/api/sweep-prefs') return { prefs: {} };
        if (url === '/admin/api/metadata/overview') return { hasOnlineCapable: true, sources: [], libraryChains: {} };
        if (url.endsWith('/sweep-pref') && method === 'PUT' && failSweepPref) {
          throw new Error('sweep-pref failed');
        }
        return {};
      },
    });
    vm.runInNewContext(`${actionMenuSlice}\n${cryptSectionSlice}\n${libSlice}\nthis.renderAdminLibraries = renderAdminLibraries;`, ctx);
    await ctx.renderAdminLibraries(body);

    // Check online checkbox for lib-1 and click incremental scrape inside its action menu
    const cardOnline = body.querySelector('input[data-lib-scrape-online="lib-1"]');
    assert.ok(cardOnline, 'card 单独操作 ▾ menu must render online scrape checkbox when hasOnlineCapable');
    cardOnline.checked = true;
    requests.length = 0;
    const cardIncBtn = body.querySelectorAll('button[data-lib-scrape="lib-1"]').find((b) => b.getAttribute('data-scrape-mode') === 'incremental');
    await cardIncBtn.onclick();
    assert.deepEqual(requests[0], ['/admin/api/metadata/scrape', 'POST', { libraryIds: ['lib-1'], libraryId: 'lib-1', mode: 'incremental', allowOnline: true }]);

    // Nit-3: Standalone edit modal clears state.libraries = [] immediately after PUT /admin/api/libraries/{id} even when PUT /sweep-pref throws!
    failSweepPref = true;
    state.libraries = [{ id: 'stale-standalone' }];
    const editLib1 = body.querySelectorAll('button[data-lib-edit]').find((b) => JSON.parse(b.getAttribute('data-lib-edit')).id === 'lib-1');
    editLib1.onclick();
    doc.getElementById('el-sweep-remember').checked = true;
    await doc.getElementById('el-save').onclick();
    assert.deepEqual(Array.from(state.libraries), [], 'standalone edit modal must invalidate state.libraries before PUT /sweep-pref');

    // Nit-3: Union edit modal clears state.libraries = [] immediately after PUT /admin/api/libraries/{id} even when PUT /sweep-pref throws!
    state.libraries = [{ id: 'stale-union' }];
    const editUnion = body.querySelector('button[data-lib-edit-union="lib-u"]');
    editUnion.onclick();
    doc.getElementById('eu-sweep-remember').checked = true;
    await doc.getElementById('eu-save').onclick();
    assert.deepEqual(Array.from(state.libraries), [], 'union edit modal must invalidate state.libraries before PUT /sweep-pref');
  }
});


test('v4.5.1 Watch UI: openSweepModal shows checkbox only when supported, saves watchEnabled without remember, and links guide when unsupported', async () => {
  const actionMenuSlice = extractSlice('  // --- Action Menus ---', '  // --- Navigation ---');
  const watchHelpersSlice = extractSlice('  // --- Realtime Watch & CloudDrive2 Helpers ---', '  // --- Home View (/) ---');
  const cryptSectionSlice = extractSlice('  function renderLibraryCryptSectionHTML(', '  function openWebDAVModal(');
  const libSlice = extractSlice('  async function renderAdminLibraries(', '  async function browse115Drawer(');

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

  const requests = [];
  const toasts = [];
  const { doc, makeContainer } = createFakeDOM();
  const body = makeContainer('admin-body');
  const modalBody = makeContainer('modal-body');
  const modalFoot = makeContainer('modal-foot');

  const ctx = vm.createContext({
    document: doc,
    window: { addEventListener() {}, removeEventListener() {} },
    navigator: { userAgent: 'Mozilla/5.0' },
    location: { pathname: '/admin', search: '?tab=libraries' },
    CSS: { escape: (v) => String(v) },
    routeSeq: 1,
    state: { routeSeq: 1, auth: { userId: 'u-admin', isAdmin: true }, libraries: [], extMetaBatchSubmitting: false, adminTab: 'libraries' },
    currentUserId: () => 'u-admin',
    esc: (v) => String(v == null ? '' : v).replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;').replace(/"/g, '&quot;'),
    fmtBytes: (n) => `${n || 0} B`,
    fmtTime: () => '-',
    providerLabel: (p) => (p === 'local' ? '本地' : p),
    formatScheduleSummary: () => '',
    extNormalizeChain: () => [],
    openLibraryChainModal: () => {},
    openBatchMaintModal: () => {},
    confirmModal: async () => true,
    toast: (msg, kind = 'ok') => toasts.push({ msg, kind }),
    navigate: () => {},
    closeModal: () => {},
    setTimeout,
    clearTimeout,
    openModal: (cfg) => {
      modalBody.innerHTML = cfg.bodyHTML || '';
      modalFoot.innerHTML = cfg.footHTML || '';
      if (cfg.onMount) cfg.onMount(modalBody);
    },
    api: async (url, opts = {}) => {
      const method = (opts.method || 'GET').toUpperCase();
      requests.push([url, method, opts.body ? JSON.parse(JSON.stringify(opts.body)) : null]);
      if (url === '/admin/api/libraries') return libraries;
      if (url === '/admin/api/webdav-accounts') return [];
      if (url === '/admin/api/gdrive-accounts') return [];
      if (url === '/admin/api/schedules') return { timezone: 'UTC', schedules: {} };
      if (url === '/admin/api/sweep-prefs') return { prefs: {} };
      if (url === '/admin/api/metadata/overview') return { sources: [], libraryChains: {} };
      if (url === '/admin/api/localfs/probe' && method === 'POST') {
        if (opts.body.path === '/mnt/smb-share') {
          return { kind: 'network_smb', fsType: 'cifs', watchSupported: false, reason: '检测到 Linux SMB/CIFS 挂载，不支持本地 inotify 实时监听。' };
        }
        return { kind: 'local_native', fsType: 'ext4', watchSupported: true };
      }
      if (url === '/admin/api/libraries/sweep' && method === 'POST') {
        return { started: (opts.body.libraryIds || []).length, alreadyQueued: 0, failed: 0, prefs: {} };
      }
      return {};
    },
  });

  vm.runInNewContext(`${actionMenuSlice}\n${watchHelpersSlice}\n${cryptSectionSlice}\n${libSlice}\nthis.renderAdminLibraries = renderAdminLibraries;`, ctx);
  await ctx.renderAdminLibraries(body);

  // 1. Supported local library sweep: renders checkbox, defaults unchecked, saves PUT watchEnabled=true EVEN WITHOUT remember!
  requests.length = 0;
  body.querySelector('button[data-lib-sweep="lib-local-ok"]').onclick();
  await flushMicrotasks();
  assert.ok(requests.some(([u, m, b]) => u === '/admin/api/localfs/probe' && m === 'POST' && b.path === '/data/local-ok'));
  const watchCb = doc.getElementById('sweep-watch-enabled');
  assert.ok(watchCb, 'supported local library sweep modal must render #sweep-watch-enabled');
  assert.equal(watchCb.checked, false);
  watchCb.checked = true;
  if (watchCb.onchange) watchCb.onchange();
  assert.equal(doc.getElementById('sweep-remember').checked, false);

  requests.length = 0;
  await doc.getElementById('sweep-start-btn').onclick();
  assert.deepEqual(requests[0], ['/admin/api/libraries/lib-local-ok', 'PUT', { watchEnabled: true }]);
  assert.equal(requests[1][0], '/admin/api/libraries/sweep');
  assert.equal(libraries[0].watchEnabled, true, 'in-memory lib.watchEnabled must be synced immediately');

  // Re-opening sweep modal when already watchEnabled=true defaults checkbox checked
  body.querySelector('button[data-lib-sweep="lib-local-ok"]').onclick();
  await flushMicrotasks();
  assert.equal(doc.getElementById('sweep-watch-enabled').checked, true);

  // 2. Union library sweep: probes local sub-library, displays 作用于本地书库 note, saves sub-library watchEnabled
  requests.length = 0;
  body.querySelector('button[data-lib-sweep="lib-union"]').onclick();
  await flushMicrotasks();
  assert.ok(requests.some(([u, m, b]) => u === '/admin/api/localfs/probe' && m === 'POST' && b.path === '/data/sub-ok'));
  assert.ok(doc.getElementById('sweep-watch-enabled'));
  assert.match(doc.getElementById('sweep-watch-slot').innerHTML, /作用于本地书库/);
  doc.getElementById('sweep-watch-enabled').checked = true;
  requests.length = 0;
  await doc.getElementById('sweep-start-btn').onclick();
  assert.deepEqual(requests[0], ['/admin/api/libraries/sub-local-ok', 'PUT', { watchEnabled: true }]);
  assert.equal(libraries[4].watchEnabled, true);

  // 3. Unsupported SMB local library: NO checkbox rendered, renders light hint with external guide link
  body.querySelector('button[data-lib-sweep="lib-local-smb"]').onclick();
  await flushMicrotasks();
  assert.equal(doc.getElementById('sweep-watch-enabled'), null, 'unsupported mount must NOT render watch checkbox');
  const unsupHint = doc.getElementById('sweep-watch-unsupported-hint');
  assert.ok(unsupHint, 'unsupported mount must render hint line');
  assert.match(doc.getElementById('sweep-watch-slot').innerHTML, /https:\/\/malpha\.cc\/guide\/realtime-watch/);
  assert.match(doc.getElementById('sweep-watch-slot').innerHTML, /跨机实时监控 \/ CD2 配置指南 ↗/);

  // 4. Pure 115 remote library: neither checkbox nor watch hint rendered, zero localfs/probe calls
  requests.length = 0;
  body.querySelector('button[data-lib-sweep="lib-115"]').onclick();
  await flushMicrotasks();
  assert.equal(requests.some(([u]) => u === '/admin/api/localfs/probe'), false);
  assert.equal(doc.getElementById('sweep-watch-enabled'), null);
  assert.equal(doc.getElementById('sweep-watch-unsupported-hint'), null);
});

test('v4.5.1 Watch UI: create/edit library modals probe mount support, toggle/disable watchEnabled, and show 实时监控 card badge', async () => {
  const actionMenuSlice = extractSlice('  // --- Action Menus ---', '  // --- Navigation ---');
  const watchHelpersSlice = extractSlice('  // --- Realtime Watch & CloudDrive2 Helpers ---', '  // --- Home View (/) ---');
  const cryptSectionSlice = extractSlice('  function renderLibraryCryptSectionHTML(', '  function openWebDAVModal(');
  const libSlice = extractSlice('  async function renderAdminLibraries(', '  async function browse115Drawer(');

  const libraries = [
    { id: 'lib-loc-watched', name: '实时本地库', providerType: 'local', rootPath: '/mnt/ext4-ok', enabled: true, watchEnabled: true, seriesCount: 2, bookCount: 4, comicBytes: 50 },
    { id: 'lib-loc-smb', name: 'SMB库', providerType: 'local', rootPath: '/mnt/smb', enabled: true, watchEnabled: false, seriesCount: 1, bookCount: 2, comicBytes: 20 },
    {
      id: 'lib-u', name: '联合库', providerType: 'union', enabled: true, seriesCount: 2, bookCount: 4, comicBytes: 50,
      unionLayers: [{ memberLibraryId: 'sub-loc-watched', memberLibraryName: '本地监控子库', providerType: 'local' }],
    },
    { id: 'sub-loc-watched', name: '本地监控子库', providerType: 'local', rootPath: '/mnt/unraid', enabled: true, watchEnabled: true, unionParentId: 'lib-u', unionPriority: 0 },
  ];

  const requests = [];
  const scheduled = [];
  const { doc, makeContainer } = createFakeDOM();
  const body = makeContainer('admin-body');
  const modalBody = makeContainer('modal-body');
  const modalFoot = makeContainer('modal-foot');

  const ctx = vm.createContext({
    document: doc,
    window: { addEventListener() {}, removeEventListener() {} },
    navigator: { userAgent: 'Mozilla/5.0' },
    location: { pathname: '/admin', search: '?tab=libraries' },
    CSS: { escape: (v) => String(v) },
    routeSeq: 1,
    state: { routeSeq: 1, auth: { userId: 'u-admin', isAdmin: true }, libraries: [], extMetaBatchSubmitting: false, adminTab: 'libraries' },
    currentUserId: () => 'u-admin',
    esc: (v) => String(v == null ? '' : v).replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;').replace(/"/g, '&quot;'),
    fmtBytes: () => '0 B',
    fmtTime: () => '-',
    providerLabel: (p) => p,
    formatScheduleSummary: () => '',
    extNormalizeChain: () => [],
    openLibraryChainModal: () => {},
    openBatchMaintModal: () => {},
    confirmModal: async () => true,
    toast: () => {},
    navigate: () => {},
    closeModal: () => {},
    setTimeout: (fn, ms) => {
      const t = { fn, ms, cleared: false };
      scheduled.push(t);
      return t;
    },
    clearTimeout: (t) => { if (t) t.cleared = true; },
    openModal: (cfg) => {
      modalBody.innerHTML = cfg.bodyHTML || '';
      modalFoot.innerHTML = cfg.footHTML || '';
      if (cfg.onMount) cfg.onMount(modalBody);
    },
    api: async (url, opts = {}) => {
      const method = (opts.method || 'GET').toUpperCase();
      requests.push([url, method, opts.body ? JSON.parse(JSON.stringify(opts.body)) : null]);
      if (url === '/admin/api/libraries') return libraries;
      if (url === '/admin/api/webdav-accounts') return [];
      if (url === '/admin/api/gdrive-accounts') return [];
      if (url === '/admin/api/schedules') return { timezone: 'UTC', schedules: {} };
      if (url === '/admin/api/sweep-prefs') return { prefs: {} };
      if (url === '/admin/api/metadata/overview') return { sources: [], libraryChains: {} };
      if (url === '/admin/api/localfs/probe' && method === 'POST') {
        if (opts.body.path === '/mnt/smb') {
          return { kind: 'network_smb', fsType: 'cifs', watchSupported: false, reason: 'Linux SMB 挂载不支持原生监听。' };
        }
        if (opts.body.path === '/mnt/unraid') {
          return { kind: 'local_aggregate_fuse', fsType: 'fuse.shfs', watchSupported: true, watchCaveat: '检测到 Unraid fuse.shfs 聚合挂载，若变更延迟建议调大 max_user_watches。' };
        }
        return { kind: 'local_native', fsType: 'ext4', watchSupported: true };
      }
      return {};
    },
  });

  vm.runInNewContext(`${actionMenuSlice}\n${watchHelpersSlice}\n${cryptSectionSlice}\n${libSlice}\nthis.renderAdminLibraries = renderAdminLibraries;`, ctx);
  await ctx.renderAdminLibraries(body);

  // 1. Both standalone local card and expanded union local sub-library card render 实时监控 badge
  assert.equal((body.innerHTML.match(/>实时监控<\/span>/g) || []).length, 2);

  // 2. Edit supported local library: probes immediately, echoes watchEnabled=true, toggles off & saves watchEnabled=false
  const editWatched = body.querySelectorAll('button[data-lib-edit]').find((b) => JSON.parse(b.getAttribute('data-lib-edit')).id === 'lib-loc-watched');
  editWatched.onclick();
  await flushMicrotasks();
  const elWatch = doc.getElementById('el-watch-enabled');
  assert.ok(elWatch);
  assert.equal(elWatch.disabled, false);
  assert.equal(elWatch.checked, true);
  elWatch.checked = false;
  requests.length = 0;
  await doc.getElementById('el-save').onclick();
  const putReq = requests.find(([u, m]) => u === '/admin/api/libraries/lib-loc-watched' && m === 'PUT');
  assert.ok(putReq);
  assert.equal(putReq[2].watchEnabled, false);

  // 3. Edit unsupported SMB library: disables & unchecks checkbox, displays reason + external guide link
  const editSMB = body.querySelectorAll('button[data-lib-edit]').find((b) => JSON.parse(b.getAttribute('data-lib-edit')).id === 'lib-loc-smb');
  editSMB.onclick();
  await flushMicrotasks();
  assert.equal(doc.getElementById('el-watch-enabled').disabled, true);
  assert.equal(doc.getElementById('el-watch-enabled').checked, false);
  assert.match(doc.getElementById('el-watch-hint').innerHTML, /Linux SMB 挂载不支持原生监听/);
  assert.match(doc.getElementById('el-watch-hint').innerHTML, /https:\/\/malpha\.cc\/guide\/realtime-watch/);

  // 4. Create library modal: debounced probe 400ms on input, shows watchCaveat, and posts watchEnabled=true
  doc.getElementById('lib-create-open-btn').onclick();
  const provSel = doc.getElementById('nl-provider');
  provSel.value = 'local';
  provSel.onchange();
  doc.getElementById('nl-name').value = 'Unraid 本地库';
  const nlPath = doc.getElementById('nl-local-path');
  nlPath.value = '/mnt/unraid';
  scheduled.length = 0;
  nlPath.oninput();
  assert.equal(scheduled.length, 1);
  assert.equal(scheduled[0].ms, 400);
  scheduled[0].fn();
  await flushMicrotasks();
  assert.equal(doc.getElementById('nl-watch-enabled').disabled, false);
  assert.match(doc.getElementById('nl-watch-hint').innerHTML, /fuse\.shfs/);
  doc.getElementById('nl-watch-enabled').checked = true;
  requests.length = 0;
  await doc.getElementById('nl-create-btn').onclick({ currentTarget: doc.getElementById('nl-create-btn') });
  const postReq = requests.find(([u, m]) => u === '/admin/api/libraries' && m === 'POST');
  assert.ok(postReq);
  assert.equal(postReq[2].watchEnabled, true);
  assert.equal(/docker-compose|compose\.ya?ml/i.test(body.innerHTML + modalBody.innerHTML), false);
});

test('v4.5.1 Sources Tab CD2 Card: collapsed default, status badges, test connection mount points, mapping CRUD excluding union, and save', async () => {
  const watchHelpersSlice = extractSlice('  // --- Realtime Watch & CloudDrive2 Helpers ---', '  // --- Home View (/) ---');
  const sourcesSlice = extractSlice('  let sourcesRenderSeq = 0;', '  // --- Admin Libraries Tab ---');

  const requests = [];
  const toasts = [];
  const { doc, makeContainer } = createFakeDOM();
  const body = makeContainer('admin-tab-body');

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
  ];

  const ctx = vm.createContext({
    document: doc,
    routeSeq: 1,
    state: { routeSeq: 1, adminTab: 'sources', auth: { authenticated: true, userId: 'u-admin', isAdmin: true } },
    currentUserId: () => 'u-admin',
    esc: (v) => String(v == null ? '' : v).replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;').replace(/"/g, '&quot;'),
    fmtTime: () => '2026-12-16 12:00',
    providerLabel: (p) => (p === 'local' ? '本地' : p),
    confirmModal: async () => true,
    openWebDAVModal: () => {},
    runAdminSubRender: async (_tab, _b, fn) => fn(),
    toast: (msg, kind = 'ok') => toasts.push({ msg, kind }),
    api: async (url, opts = {}) => {
      const method = (opts.method || 'GET').toUpperCase();
      requests.push([url, method, opts.body ? JSON.parse(JSON.stringify(opts.body)) : null]);
      if (url === '/admin/api/account') return { hasRefreshToken: true, hasAccessToken: true, updatedAt: '2026-12-16T12:00:00Z' };
      if (url === '/admin/api/webdav-accounts') return [];
      if (url === '/admin/api/gdrive-accounts') return [];
      if (url === '/admin/api/cd2-watch' && method === 'GET') return initialCD2;
      if (url === '/admin/api/libraries') return libs;
      if (url === '/admin/api/cd2-watch/test' && method === 'POST') {
        return {
          status: 'ok',
          systemInfo: { isLogin: true, userName: 'cd2-tester', systemReady: true },
          mountPoints: [
            { sourceDir: '/115open/漫画', mountPoint: '/CloudNAS/115/漫画', isMounted: true, name: '115' },
            { sourceDir: '/115open/杂志', mountPoint: '/CloudNAS/115/杂志', isMounted: true, name: '115-mag' },
          ],
        };
      }
      if (url === '/admin/api/cd2-watch' && method === 'PUT') {
        return {
          enabled: Boolean(opts.body.enabled),
          baseUrl: opts.body.baseUrl,
          insecureTls: Boolean(opts.body.insecureTls),
          hasToken: !opts.body.clearToken,
          mappings: opts.body.mappings,
          status: { state: 'connecting', enabled: Boolean(opts.body.enabled), connected: false, eventsReceived: 42, lastError: '' },
        };
      }
      return {};
    },
  });

  vm.runInNewContext(`${watchHelpersSlice}\n${sourcesSlice}\nthis.renderAdminSources = renderAdminSources;`, ctx);
  await ctx.renderAdminSources(body);

  // 1. Collapsed <details class="card"> by default even when enabled=true, with status badge + events count + guide link
  const card = doc.getElementById('admin-cd2-watch-card');
  assert.ok(card && card.tagName === 'DETAILS');
  assert.equal(card.open, false, 'CD2 card must stay collapsed by default');
  assert.equal(doc.getElementById('cd2-status-badge').textContent, '已连接');
  assert.match(doc.getElementById('cd2-events-badge').textContent, /42/);
  assert.match(body.innerHTML, /https:\/\/malpha\.cc\/guide\/realtime-watch#clouddrive2/);
  assert.equal(/docker-compose|compose\.ya?ml/i.test(body.innerHTML), false);
  assert.equal(doc.getElementById('cd2-token').value, '', 'plaintext token must NEVER be echoed');
  assert.match(doc.getElementById('cd2-token').placeholder, /已保存，留空保留现有/);
  assert.equal(doc.getElementById('cd2-last-error').hidden, false);

  // 2. Physical library dropdown excludes union libraries
  const libSelects = doc.getElementById('cd2-mappings-list').querySelectorAll('.cd2-map-library');
  assert.equal(libSelects.length, 1);
  const optValues = libSelects[0]._options.map((o) => o.value);
  assert.ok(optValues.includes('lib-115') && optValues.includes('lib-local'));
  assert.equal(optValues.includes('lib-union'), false, 'union library must be filtered out of CD2 mapping dropdown');

  // 3. Test Connection displays CD2 user + mount points (sourceDir -> mountPoint) and quick-fills prefix
  await doc.getElementById('cd2-test-btn').onclick();
  const testCall = requests.find(([u, m]) => u === '/admin/api/cd2-watch/test' && m === 'POST');
  assert.ok(testCall);
  const testRes = doc.getElementById('cd2-test-result');
  assert.equal(testRes.hidden, false);
  assert.match(testRes.innerHTML, /cd2-tester/);
  assert.match(testRes.innerHTML, /\/115open\/漫画/);
  assert.match(testRes.innerHTML, /\/CloudNAS\/115\/漫画/);

  // 4. Add mapping row, fill second mount point, delete first row, and save via PUT /admin/api/cd2-watch
  doc.getElementById('cd2-add-mapping-btn').onclick();
  assert.equal(doc.getElementById('cd2-mappings-list').querySelectorAll('.cd2-map-prefix').length, 2);
  const fillBtns = testRes.querySelectorAll('button[data-cd2-fill-prefix]');
  fillBtns[1].onclick(); // fills /115open/杂志 into empty second row
  const prefixesAfterFill = doc.getElementById('cd2-mappings-list').querySelectorAll('.cd2-map-prefix');
  const libsAfterFill = doc.getElementById('cd2-mappings-list').querySelectorAll('.cd2-map-library');
  assert.equal(prefixesAfterFill[1].value, '/115open/杂志');
  libsAfterFill[1].value = 'lib-local';

  // Delete first row
  doc.getElementById('cd2-mappings-list').querySelectorAll('.cd2-map-del')[0].onclick();
  assert.equal(doc.getElementById('cd2-mappings-list').querySelectorAll('.cd2-map-prefix').length, 1);
  assert.equal(doc.getElementById('cd2-mappings-list').querySelectorAll('.cd2-map-prefix')[0].value, '/115open/杂志');

  // Save & Apply
  doc.getElementById('cd2-token').value = 'new-secret-tok';
  requests.length = 0;
  await doc.getElementById('cd2-save-btn').onclick();
  const putCall = requests.find(([u, m]) => u === '/admin/api/cd2-watch' && m === 'PUT');
  assert.ok(putCall);
  assert.deepEqual(putCall[2], {
    enabled: true,
    baseUrl: 'http://127.0.0.1:19798',
    insecureTls: false,
    clearToken: false,
    token: 'new-secret-tok',
    mappings: [{ cd2Prefix: '/115open/杂志', libraryId: 'lib-local' }],
  });
  assert.equal(doc.getElementById('cd2-token').value, '', 'token input must be cleared immediately after save');
  assert.equal(doc.getElementById('cd2-status-badge').textContent, '连接中');
  assert.equal(doc.getElementById('cd2-last-error').hidden, true);
});

test('v4.5.1 R2-P1-1: bindLocalWatchField flushes in-flight/debounced probe before create/edit submit and restores button on error', async () => {
  const actionMenuSlice = extractSlice('  // --- Action Menus ---', '  // --- Navigation ---');
  const watchHelpersSlice = extractSlice('  // --- Realtime Watch & CloudDrive2 Helpers ---', '  // --- Home View (/) ---');
  const cryptSectionSlice = extractSlice('  function renderLibraryCryptSectionHTML(', '  function openWebDAVModal(');
  const libSlice = extractSlice('  async function renderAdminLibraries(', '  async function browse115Drawer(');

  const libraries = [
    { id: 'lib-edit-race', name: '编辑竞态库', providerType: 'local', rootPath: '/data/ext4-live', enabled: true, watchEnabled: true, seriesCount: 1, bookCount: 2, comicBytes: 10 },
  ];

  const requests = [];
  const scheduled = [];
  let pendingProbeResolve = null;
  let failNextPost = false;
  const { doc, makeContainer } = createFakeDOM();
  const body = makeContainer('admin-body');
  const modalBody = makeContainer('modal-body');
  const modalFoot = makeContainer('modal-foot');

  const ctx = vm.createContext({
    document: doc,
    window: { addEventListener() {}, removeEventListener() {} },
    navigator: { userAgent: 'Mozilla/5.0' },
    location: { pathname: '/admin', search: '?tab=libraries' },
    CSS: { escape: (v) => String(v) },
    routeSeq: 1,
    state: { routeSeq: 1, auth: { userId: 'u-admin', isAdmin: true }, libraries: [], extMetaBatchSubmitting: false, adminTab: 'libraries' },
    currentUserId: () => 'u-admin',
    esc: (v) => String(v == null ? '' : v).replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;').replace(/"/g, '&quot;'),
    fmtBytes: () => '0 B',
    fmtTime: () => '-',
    providerLabel: (p) => p,
    formatScheduleSummary: () => '',
    extNormalizeChain: () => [],
    openLibraryChainModal: () => {},
    openBatchMaintModal: () => {},
    confirmModal: async () => true,
    toast: () => {},
    navigate: () => {},
    closeModal: () => {},
    setTimeout: (fn, ms) => {
      const t = { fn, ms, cleared: false };
      scheduled.push(t);
      return t;
    },
    clearTimeout: (t) => { if (t) t.cleared = true; },
    openModal: (cfg) => {
      modalBody.innerHTML = cfg.bodyHTML || '';
      modalFoot.innerHTML = cfg.footHTML || '';
      if (cfg.onMount) cfg.onMount(modalBody);
    },
    api: async (url, opts = {}) => {
      const method = (opts.method || 'GET').toUpperCase();
      requests.push([url, method, opts.body ? JSON.parse(JSON.stringify(opts.body)) : null]);
      if (url === '/admin/api/libraries' && method === 'GET') return libraries;
      if (url === '/admin/api/webdav-accounts') return [];
      if (url === '/admin/api/gdrive-accounts') return [];
      if (url === '/admin/api/schedules') return { timezone: 'UTC', schedules: {} };
      if (url === '/admin/api/sweep-prefs') return { prefs: {} };
      if (url === '/admin/api/metadata/overview') return { sources: [], libraryChains: {} };
      if (url === '/admin/api/localfs/probe' && method === 'POST') {
        if (opts.body.path === '/data/ext4-live') {
          return new Promise((resolve) => { pendingProbeResolve = resolve; });
        }
        if (opts.body.path === '/mnt/smb-unsup') {
          return { kind: 'network_smb', fsType: 'cifs', watchSupported: false, reason: 'SMB 不支持本地监听' };
        }
        return { kind: 'local_native', fsType: 'ext4', watchSupported: true };
      }
      if (url === '/admin/api/libraries' && method === 'POST' && failNextPost) {
        failNextPost = false;
        throw new Error('模拟创建失败');
      }
      return {};
    },
  });

  vm.runInNewContext(`${actionMenuSlice}\n${watchHelpersSlice}\n${cryptSectionSlice}\n${libSlice}\nthis.renderAdminLibraries = renderAdminLibraries;`, ctx);
  await ctx.renderAdminLibraries(body);

  // 1. Edit modal: clicking #el-save while immediate probe is still in-flight MUST await flush() and preserve watchEnabled=true
  requests.length = 0;
  body.querySelector('button[data-lib-edit]').onclick();
  assert.equal(doc.getElementById('el-watch-enabled').disabled, true, 'checkbox must stay disabled while probe is in-flight');
  assert.ok(pendingProbeResolve, 'expected immediate probe in-flight');
  const saveBtn = doc.getElementById('el-save');
  const savePromise = saveBtn.onclick();
  await flushMicrotasks();
  assert.equal(saveBtn.disabled, true);
  assert.equal(requests.some(([u, m]) => u.startsWith('/admin/api/libraries/') && m === 'PUT'), false, 'PUT must wait for in-flight probe flush()');

  pendingProbeResolve({ kind: 'local_native', fsType: 'ext4', watchSupported: true });
  pendingProbeResolve = null;
  await savePromise;
  const editPut = requests.find(([u, m]) => u === '/admin/api/libraries/lib-edit-race' && m === 'PUT');
  assert.ok(editPut);
  assert.equal(editPut[2].watchEnabled, true, 'edit save must flush in-flight probe so watchEnabled=true is not clobbered to false');

  // 2. Create modal: user checks watchEnabled=true on supported path, switches path to unsupported SMB,
  //    and clicks Create WITHIN 400ms debounce window -> checkbox disables immediately, flush() cancels timer & probes SMB, submits watchEnabled=false.
  doc.getElementById('lib-create-open-btn').onclick();
  const provSel = doc.getElementById('nl-provider');
  provSel.value = 'local';
  provSel.onchange();
  doc.getElementById('nl-name').value = '竞态新库';
  const nlPath = doc.getElementById('nl-local-path');
  nlPath.value = '/data/ext4-ok';
  await nlPath.onchange();
  assert.equal(doc.getElementById('nl-watch-enabled').disabled, false);
  doc.getElementById('nl-watch-enabled').checked = true;
  doc.getElementById('nl-watch-enabled').onchange();

  // Switch path to unsupported SMB and trigger 400ms debounced oninput WITHOUT running the timer
  scheduled.length = 0;
  requests.length = 0;
  nlPath.value = '/mnt/smb-unsup';
  nlPath.oninput();
  assert.equal(doc.getElementById('nl-watch-enabled').disabled, true, 'trigger() must immediately disable checkbox during 400ms debounce');
  assert.equal(scheduled.length, 1);
  assert.equal(scheduled[0].ms, 400);

  // First test error recovery: POST fails -> button re-enables with original text
  failNextPost = true;
  const createBtn = doc.getElementById('nl-create-btn');
  await createBtn.onclick({ currentTarget: createBtn });
  assert.equal(scheduled[0].cleared, true, 'flush() must cancel pending 400ms debounce timer');
  assert.equal(createBtn.disabled, false, 'finally must restore createBtn.disabled on error');
  assert.equal(createBtn.textContent, '创建书库', 'finally must restore createBtn.textContent on error');
  const failedPost = requests.find(([u, m]) => u === '/admin/api/libraries' && m === 'POST');
  assert.ok(failedPost);
  assert.equal(failedPost[2].watchEnabled, false, 'flushed probe on /mnt/smb-unsup must force watchEnabled=false');
});

test('v4.5.1 R2-P2-1: openSweepModal refreshes cards after partial watch failure or failed sweep, and data-lib-edit reads live libByID', async () => {
  const actionMenuSlice = extractSlice('  // --- Action Menus ---', '  // --- Navigation ---');
  const watchHelpersSlice = extractSlice('  // --- Realtime Watch & CloudDrive2 Helpers ---', '  // --- Home View (/) ---');
  const cryptSectionSlice = extractSlice('  function renderLibraryCryptSectionHTML(', '  function openWebDAVModal(');
  const libSlice = extractSlice('  async function renderAdminLibraries(', '  async function browse115Drawer(');

  const libraries = [
    { id: 'lib-a', name: '本地库A', providerType: 'local', rootPath: '/data/a', enabled: true, watchEnabled: false, seriesCount: 1, bookCount: 1, comicBytes: 10 },
    { id: 'lib-b', name: '本地库B', providerType: 'local', rootPath: '/data/b', enabled: true, watchEnabled: false, seriesCount: 1, bookCount: 1, comicBytes: 10 },
  ];

  const requests = [];
  let sweepShouldFail = true;
  let failPutLibB = false;
  let librariesGetCount = 0;
  let deferNextLibrariesGet = false;
  let resolveDeferredGet = null;
  const { doc, makeContainer } = createFakeDOM();
  const body = makeContainer('admin-body');
  const modalBody = makeContainer('modal-body');
  const modalFoot = makeContainer('modal-foot');

  const ctx = vm.createContext({
    document: doc,
    window: { addEventListener() {}, removeEventListener() {} },
    navigator: { userAgent: 'Mozilla/5.0' },
    location: { pathname: '/admin', search: '?tab=libraries' },
    CSS: { escape: (v) => String(v) },
    routeSeq: 1,
    state: { routeSeq: 1, auth: { userId: 'u-admin', isAdmin: true }, libraries: [{ id: 'stale' }], extMetaBatchSubmitting: false, adminTab: 'libraries' },
    currentUserId: () => 'u-admin',
    esc: (v) => String(v == null ? '' : v).replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;').replace(/"/g, '&quot;'),
    fmtBytes: () => '0 B',
    fmtTime: () => '-',
    providerLabel: (p) => p,
    formatScheduleSummary: () => '',
    extNormalizeChain: () => [],
    openLibraryChainModal: () => {},
    openBatchMaintModal: () => {},
    confirmModal: async () => true,
    toast: () => {},
    navigate: () => {},
    closeModal: () => {},
    setTimeout,
    clearTimeout,
    openModal: (cfg) => {
      modalBody.innerHTML = cfg.bodyHTML || '';
      modalFoot.innerHTML = cfg.footHTML || '';
      if (cfg.onMount) cfg.onMount(modalBody);
    },
    api: async (url, opts = {}) => {
      const method = (opts.method || 'GET').toUpperCase();
      requests.push([url, method, opts.body ? JSON.parse(JSON.stringify(opts.body)) : null]);
      if (url === '/admin/api/libraries' && method === 'GET') {
        librariesGetCount += 1;
        if (deferNextLibrariesGet) {
          deferNextLibrariesGet = false;
          return new Promise((resolve) => { resolveDeferredGet = () => resolve(libraries.map((x) => ({ ...x }))); });
        }
        return libraries.map((x) => ({ ...x }));
      }
      if (url === '/admin/api/webdav-accounts') return [];
      if (url === '/admin/api/gdrive-accounts') return [];
      if (url === '/admin/api/schedules') return { timezone: 'UTC', schedules: {} };
      if (url === '/admin/api/sweep-prefs') return { prefs: {} };
      if (url === '/admin/api/metadata/overview') return { sources: [], libraryChains: {} };
      if (url === '/admin/api/localfs/probe' && method === 'POST') {
        return { kind: 'local_native', fsType: 'ext4', watchSupported: true };
      }
      if (url === '/admin/api/libraries/lib-a' && method === 'PUT') {
        libraries[0].watchEnabled = Boolean(opts.body.watchEnabled);
        return libraries[0];
      }
      if (url === '/admin/api/libraries/lib-b' && method === 'PUT') {
        if (failPutLibB) throw new Error('lib-b 保存失败');
        libraries[1].watchEnabled = Boolean(opts.body.watchEnabled);
        return libraries[1];
      }
      if (url === '/admin/api/libraries/sweep' && method === 'POST') {
        if (sweepShouldFail) return { started: 0, alreadyQueued: 0, failed: 1, prefs: {} };
        return { started: 1, alreadyQueued: 0, failed: 0, prefs: {} };
      }
      return {};
    },
  });

  vm.runInNewContext(`${actionMenuSlice}\n${watchHelpersSlice}\n${cryptSectionSlice}\n${libSlice}\nthis.renderAdminLibraries = renderAdminLibraries;`, ctx);
  await ctx.renderAdminLibraries(body);
  assert.equal(librariesGetCount, 1);

  // 1. Single sweep: watchEnabled PUT succeeds, then submitSweep returns false ->
  //    state.libraries cleared, refreshLibraries triggered, and pre-repaint data-lib-edit reads live libByID!
  deferNextLibrariesGet = true;
  body.querySelector('button[data-lib-sweep="lib-a"]').onclick();
  await flushMicrotasks();
  const sweepCb = doc.getElementById('sweep-watch-enabled');
  sweepCb.checked = true;
  sweepCb.onchange();
  await doc.getElementById('sweep-start-btn').onclick();
  assert.equal(ctx.state.libraries.length, 0, 'state.libraries must be cleared when watchEnabled persisted');
  assert.equal(librariesGetCount, 2, 'refreshLibraries must be triggered when sweep fails after watchEnabled update');

  // Before the deferred refresh completes, clicking the old data-lib-edit button (whose attribute JSON still has watchEnabled:false)
  // MUST read the live libByID snapshot (watchEnabled:true)!
  const oldEditA = body.querySelectorAll('button[data-lib-edit]').find((b) => JSON.parse(b.getAttribute('data-lib-edit')).id === 'lib-a');
  assert.equal(JSON.parse(oldEditA.getAttribute('data-lib-edit')).watchEnabled, false, 'DOM attribute snapshot is stale');
  oldEditA.onclick();
  await flushMicrotasks();
  assert.equal(doc.getElementById('el-watch-enabled').checked, true, 'data-lib-edit must read live libByID entry rather than stale attribute JSON');

  // Finish deferred refresh and verify 实时监控 badge now appears on card A
  resolveDeferredGet();
  await flushMicrotasks(20);
  assert.equal((body.innerHTML.match(/>实时监控<\/span>/g) || []).length, 1);

  // 2. Batch sweep partial watchEnabled failure: lib-a updates (true->false), lib-b fails ->
  //    err.updatedCount=1 triggers state.libraries=[] and refreshLibraries(), sweep is NOT called.
  ctx.state.libraries = [{ id: 'stale-again' }];
  libraries[0].watchEnabled = false;
  libraries[1].watchEnabled = false;
  await ctx.renderAdminLibraries(body);
  const getsBeforeBatch = librariesGetCount;

  // Select both lib-a and lib-b
  body.querySelectorAll('input[data-lib-select]').forEach((box) => {
    box.checked = true;
    box.onchange();
  });
  failPutLibB = true;
  requests.length = 0;
  doc.getElementById('lib-batch-sweep').onclick();
  await flushMicrotasks();
  const batchCb = doc.getElementById('sweep-watch-enabled');
  batchCb.checked = true;
  batchCb.onchange();
  await doc.getElementById('sweep-start-btn').onclick();
  await flushMicrotasks(20);

  assert.equal(ctx.state.libraries.length, 0, 'finally must clear state.libraries after partial watchEnabled update');
  assert.equal(librariesGetCount, getsBeforeBatch + 1, 'partial applySweepWatchChanges failure with updatedCount>0 must call refreshLibraries');
  assert.equal(requests.some(([u]) => u === '/admin/api/libraries/sweep'), false, 'sweep must not submit after watchEnabled error');
});

test('v4.5.1 R2-P2-2 & R2-Nit-1: CD2 token/clearToken mutual exclusion and load-failure disables save button', async () => {
  const watchHelpersSlice = extractSlice('  // --- Realtime Watch & CloudDrive2 Helpers ---', '  // --- Home View (/) ---');
  const sourcesSlice = extractSlice('  let sourcesRenderSeq = 0;', '  // --- Admin Libraries Tab ---');

  const requests = [];
  const { doc, makeContainer } = createFakeDOM();
  const body = makeContainer('admin-tab-body');

  let failCD2Get = false;
  const ctx = vm.createContext({
    document: doc,
    routeSeq: 1,
    state: { routeSeq: 1, adminTab: 'sources', auth: { authenticated: true, userId: 'u-admin', isAdmin: true } },
    currentUserId: () => 'u-admin',
    esc: (v) => String(v == null ? '' : v).replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;').replace(/"/g, '&quot;'),
    fmtTime: () => '2026-12-16 12:00',
    providerLabel: (p) => p,
    confirmModal: async () => true,
    openWebDAVModal: () => {},
    runAdminSubRender: async (_tab, _b, fn) => fn(),
    toast: () => {},
    api: async (url, opts = {}) => {
      const method = (opts.method || 'GET').toUpperCase();
      requests.push([url, method, opts.body ? JSON.parse(JSON.stringify(opts.body)) : null]);
      if (url === '/admin/api/account') return { hasRefreshToken: true, hasAccessToken: true, updatedAt: '2026-12-16T12:00:00Z' };
      if (url === '/admin/api/webdav-accounts') return [];
      if (url === '/admin/api/gdrive-accounts') return [];
      if (url === '/admin/api/libraries') return [{ id: 'lib-115', name: '115主库', providerType: '115', enabled: true }];
      if (url === '/admin/api/cd2-watch' && method === 'GET') {
        if (failCD2Get) throw new Error('500 internal error');
        return {
          enabled: false,
          baseUrl: 'http://127.0.0.1:19798',
          insecureTls: false,
          hasToken: true,
          mappings: [],
          status: { state: 'disabled', eventsReceived: 0 },
        };
      }
      if (url === '/admin/api/cd2-watch' && method === 'PUT') {
        return {
          enabled: Boolean(opts.body.enabled),
          baseUrl: opts.body.baseUrl,
          insecureTls: Boolean(opts.body.insecureTls),
          hasToken: !opts.body.clearToken && Boolean(opts.body.token || true),
          mappings: opts.body.mappings,
          status: { state: 'disabled', eventsReceived: 0 },
        };
      }
      return {};
    },
  });

  vm.runInNewContext(`${watchHelpersSlice}\n${sourcesSlice}\nthis.renderAdminSources = renderAdminSources;`, ctx);

  // 1. R2-P2-2: #cd2-token and #cd2-clear-token mutual exclusion & save override
  await ctx.renderAdminSources(body);
  const tokInput = doc.getElementById('cd2-token');
  const clearCb = doc.getElementById('cd2-clear-token');
  const saveBtn = doc.getElementById('cd2-save-btn');
  assert.equal(saveBtn.disabled, false);

  // Typing non-empty token unchecks clearCb
  clearCb.checked = true;
  tokInput.value = 'typed-token';
  tokInput.oninput();
  assert.equal(clearCb.checked, false, 'non-empty token input must uncheck #cd2-clear-token');

  // Checking clearCb clears token input
  clearCb.checked = true;
  clearCb.onchange();
  assert.equal(tokInput.value, '', 'checking #cd2-clear-token must clear #cd2-token');

  // Even if both are set programmatically without events, saveBtn forces clearToken=false and sends token
  tokInput.value = 'override-token';
  clearCb.checked = true;
  requests.length = 0;
  await saveBtn.onclick();
  const putCall = requests.find(([u, m]) => u === '/admin/api/cd2-watch' && m === 'PUT');
  assert.ok(putCall);
  assert.equal(putCall[2].clearToken, false, 'non-empty rawToken must force clearToken=false on save');
  assert.equal(putCall[2].token, 'override-token', 'non-empty rawToken must be sent in payload.token');

  // 2. R2-Nit-1: GET /admin/api/cd2-watch failure (cd2Cfg === null) displays error and disables #cd2-save-btn
  failCD2Get = true;
  requests.length = 0;
  await ctx.renderAdminSources(body);
  const errBox = doc.getElementById('cd2-last-error');
  const disabledSave = doc.getElementById('cd2-save-btn');
  assert.equal(errBox.hidden, false, 'load failure must unhide #cd2-last-error');
  assert.match(errBox.textContent, /读取 CloudDrive2 配置失败，请刷新页面后重试/);
  assert.equal(disabledSave.disabled, true, 'load failure must disable #cd2-save-btn to prevent overwriting saved config');
  requests.length = 0;
  await disabledSave.onclick();
  assert.equal(requests.some(([u, m]) => u === '/admin/api/cd2-watch' && m === 'PUT'), false, 'disabled save button must not issue PUT');
});

test('v4.5.2 2-P2-1 & 2-P2-3: library cards render 3-state watchStatus and edit modal preserves watchEnabled on transient probe error', async () => {
  const actionMenuSlice = extractSlice('  // --- Action Menus ---', '  // --- Navigation ---');
  const watchHelpersSlice = extractSlice('  // --- Realtime Watch & CloudDrive2 Helpers ---', '  // --- Home View (/) ---');
  const cryptSectionSlice = extractSlice('  function renderLibraryCryptSectionHTML(', '  function openWebDAVModal(');
  const libSlice = extractSlice('  async function renderAdminLibraries(', '  async function browse115Drawer(');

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

  const requests = [];
  let probeMode = 'error504';
  const { doc, makeContainer } = createFakeDOM();
  const body = makeContainer('admin-body');
  const modalBody = makeContainer('modal-body');
  const modalFoot = makeContainer('modal-foot');

  const ctx = vm.createContext({
    document: doc,
    window: { addEventListener() {}, removeEventListener() {} },
    navigator: { userAgent: 'Mozilla/5.0' },
    location: { pathname: '/admin', search: '?tab=libraries' },
    CSS: { escape: (v) => String(v) },
    routeSeq: 1,
    state: { routeSeq: 1, auth: { userId: 'u-admin', isAdmin: true }, libraries: [], extMetaBatchSubmitting: false, adminTab: 'libraries' },
    currentUserId: () => 'u-admin',
    esc: (v) => String(v == null ? '' : v).replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;').replace(/"/g, '&quot;').replace(/'/g, '&#39;'),
    fmtBytes: () => '0 B',
    fmtTime: () => '-',
    providerLabel: (p) => p,
    formatScheduleSummary: () => '',
    extNormalizeChain: () => [],
    openLibraryChainModal: () => {},
    openBatchMaintModal: () => {},
    confirmModal: async () => true,
    toast: () => {},
    navigate: () => {},
    closeModal: () => {},
    setTimeout: (fn) => { fn(); return 1; },
    clearTimeout: () => {},
    openModal: (cfg) => {
      modalBody.innerHTML = cfg.bodyHTML || '';
      modalFoot.innerHTML = cfg.footHTML || '';
      if (cfg.onMount) cfg.onMount(modalBody);
    },
    api: async (url, opts = {}) => {
      const method = (opts.method || 'GET').toUpperCase();
      requests.push([url, method, opts.body ? JSON.parse(JSON.stringify(opts.body)) : null]);
      if (url === '/admin/api/libraries' && method === 'GET') return libraries;
      if (url === '/admin/api/webdav-accounts') return [];
      if (url === '/admin/api/gdrive-accounts') return [];
      if (url === '/admin/api/schedules') return { timezone: 'UTC', schedules: {} };
      if (url === '/admin/api/sweep-prefs') return { prefs: {} };
      if (url === '/admin/api/metadata/overview') return { sources: [], libraryChains: {} };
      if (url === '/admin/api/localfs/probe' && method === 'POST') {
        if (probeMode === 'error504') {
          const err = new Error('gateway timeout 504');
          err.status = 504;
          throw err;
        }
        return { kind: 'network_smb', fsType: 'cifs', watchSupported: false, reason: 'SMB 挂载不支持本地监听' };
      }
      return {};
    },
  });

  vm.runInNewContext(`${actionMenuSlice}\n${watchHelpersSlice}\n${cryptSectionSlice}\n${libSlice}\nthis.renderAdminLibraries = renderAdminLibraries;`, ctx);
  await ctx.renderAdminLibraries(body);

  // 1. 3-state watchStatus badges + degraded lastError detail line (zero hardcoded colors)
  assert.match(body.innerHTML, /badge-success"[^>]*title="监听中 · 128 个目录 \/ 上限 524288">实时监控<\/span>/);
  assert.match(body.innerHTML, /badge-accent"[^>]*>监控初始化中…<\/span>/);
  assert.match(body.innerHTML, /badge-danger"[^>]*>实时监控异常<\/span>/);
  assert.match(body.innerHTML, /实时监控异常：inotify max_user_watches limit reached \(ENOSPC\)/);
  assert.equal(/#[0-9a-fA-F]{3,8}\b|\brgba?\s*\(/.test(body.innerHTML), false, 'watchStatus rendering must not hardcode colors');

  // 2. Transient probe error (504) during edit preserves cb.checked=true, displays preservation hint,
  //    and OMITS watchEnabled from PUT payload so backend *bool keeps existing value!
  const editOkBtn = body.querySelectorAll('button[data-lib-edit]').find((b) => JSON.parse(b.getAttribute('data-lib-edit')).id === 'lib-w-ok');
  assert.ok(editOkBtn);
  probeMode = 'error504';
  editOkBtn.onclick();
  await flushMicrotasks();
  const cb = doc.getElementById('el-watch-enabled');
  const hint = doc.getElementById('el-watch-hint');
  assert.equal(cb.disabled, true, 'transient probe error must disable checkbox');
  assert.equal(cb.checked, true, 'transient probe error must NOT clobber existing cb.checked=true');
  assert.match(hint.innerHTML, /检测目录挂载类型失败，本次保存将保留原有实时监控设置/);

  requests.length = 0;
  await doc.getElementById('el-save').onclick();
  const putOnErr = requests.find(([u, m]) => u === '/admin/api/libraries/lib-w-ok' && m === 'PUT');
  assert.ok(putOnErr, 'expected PUT /admin/api/libraries/lib-w-ok');
  assert.equal(Object.prototype.hasOwnProperty.call(putOnErr[2], 'watchEnabled'), false, 'transient probe error must omit watchEnabled from PUT body');

  // 3. Explicit server watchSupported=false DOES uncheck and send watchEnabled=false
  probeMode = 'unsupported';
  editOkBtn.onclick();
  await flushMicrotasks();
  assert.equal(doc.getElementById('el-watch-enabled').disabled, true);
  assert.equal(doc.getElementById('el-watch-enabled').checked, false);
  requests.length = 0;
  await doc.getElementById('el-save').onclick();
  const putUnsup = requests.find(([u, m]) => u === '/admin/api/libraries/lib-w-ok' && m === 'PUT');
  assert.ok(putUnsup);
  assert.equal(putUnsup[2].watchEnabled, false, 'explicit watchSupported=false must send watchEnabled=false');
});

test('delete library modal defaults retain_user_records checked and passes ?retain_user_records=0 when unchecked', async () => {
  const actionMenuSlice = extractSlice('  // --- Action Menus ---', '  // --- Navigation ---');
  const watchHelpersSlice = extractSlice('  // --- Realtime Watch & CloudDrive2 Helpers ---', '  // --- Home View (/) ---');
  const cryptSectionSlice = extractSlice('  function renderLibraryCryptSectionHTML(', '  function openWebDAVModal(');
  const libSlice = extractSlice('  async function renderAdminLibraries(', '  async function browse115Drawer(');

  const libraries = [
    { id: 'lib-phys', name: '本地主库', providerType: 'local', rootPath: '/comics', enabled: true, seriesCount: 3, bookCount: 10, comicBytes: 512 },
  ];
  const requests = [];
  const { doc, makeContainer } = createFakeDOM();
  const body = makeContainer('admin-body');
  const modalBody = makeContainer('modal-body');
  const modalFoot = makeContainer('modal-foot');

  const ctx = vm.createContext({
    document: doc,
    window: { addEventListener() {}, removeEventListener() {} },
    navigator: { userAgent: 'Mozilla/5.0' },
    location: { pathname: '/admin', search: '?tab=libraries' },
    CSS: { escape: (v) => String(v) },
    routeSeq: 1,
    state: { routeSeq: 1, auth: { userId: 'u-admin', isAdmin: true }, libraries: [], extMetaBatchSubmitting: false, adminTab: 'libraries' },
    currentUserId: () => 'u-admin',
    esc: (v) => String(v == null ? '' : v).replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;').replace(/"/g, '&quot;').replace(/'/g, '&#39;'),
    fmtBytes: () => '0 B',
    fmtTime: () => '-',
    providerLabel: (p) => p,
    formatScheduleSummary: () => '',
    extNormalizeChain: () => [],
    openLibraryChainModal: () => {},
    openBatchMaintModal: () => {},
    confirmModal: async () => true,
    toast: () => {},
    navigate: () => {},
    closeModal: () => {},
    setTimeout: (fn) => { fn(); return 1; },
    clearTimeout: () => {},
    openModal: (cfg) => {
      modalBody.innerHTML = cfg.bodyHTML || '';
      modalFoot.innerHTML = cfg.footHTML || '';
      if (cfg.onMount) cfg.onMount(modalBody);
    },
    api: async (url, opts = {}) => {
      const method = (opts.method || 'GET').toUpperCase();
      requests.push([url, method]);
      if (url === '/admin/api/libraries' && method === 'GET') return libraries;
      if (url === '/admin/api/webdav-accounts') return [];
      if (url === '/admin/api/gdrive-accounts') return [];
      if (url === '/admin/api/schedules') return { timezone: 'UTC', schedules: {} };
      if (url === '/admin/api/sweep-prefs') return { prefs: {} };
      if (url === '/admin/api/metadata/overview') return { sources: [], libraryChains: {} };
      return {};
    },
  });

  vm.runInNewContext(`${actionMenuSlice}\n${watchHelpersSlice}\n${cryptSectionSlice}\n${libSlice}\nthis.renderAdminLibraries = renderAdminLibraries;`, ctx);
  await ctx.renderAdminLibraries(body);

  // 1. Clicking delete opens modal with default-checked retention checkbox and sends DELETE without ?retain_user_records=0
  let delBtn = body.querySelectorAll('button[data-lib-del]').find((b) => b.getAttribute('data-lib-del') === 'lib-phys');
  assert.ok(delBtn);
  delBtn.onclick();
  const retainBox = doc.getElementById('lib-del-retain-records');
  assert.ok(retainBox, 'delete library modal must render #lib-del-retain-records checkbox');
  assert.equal(retainBox.checked, true, 'retention checkbox must be checked by default');
  assert.match(modalBody.innerHTML, /保留该书库内的阅读记录与人工修改过的元数据/);
  requests.length = 0;
  doc.getElementById('lib-del-confirm').onclick();
  await flushMicrotasks();
  assert.ok(
    requests.some(([u, m]) => u === '/admin/api/libraries/lib-phys' && m === 'DELETE'),
    'default checked confirmation must call DELETE /admin/api/libraries/lib-phys',
  );

  // 2. Unchecking the retention checkbox sends ?retain_user_records=0
  await ctx.renderAdminLibraries(body);
  delBtn = body.querySelectorAll('button[data-lib-del]').find((b) => b.getAttribute('data-lib-del') === 'lib-phys');
  delBtn.onclick();
  const retainBox2 = doc.getElementById('lib-del-retain-records');
  retainBox2.checked = false;
  requests.length = 0;
  doc.getElementById('lib-del-confirm').onclick();
  await flushMicrotasks();
  assert.ok(
    requests.some(([u, m]) => u === '/admin/api/libraries/lib-phys?retain_user_records=0' && m === 'DELETE'),
    'unchecked confirmation must call DELETE /admin/api/libraries/lib-phys?retain_user_records=0',
  );
});

test('P0-1 / P2-2 / P2-4 UI: crypt disables local watch, edit exposes clearPassword2, and openGDriveModal cleans up message listener & updates Client ID label', async () => {
  const actionMenuSlice = extractSlice('  // --- Action Menus ---', '  // --- Navigation ---');
  const watchHelpersSlice = extractSlice('  // --- Realtime Watch & CloudDrive2 Helpers ---', '  // --- Home View (/) ---');
  const gdriveModalSlice = extractSlice('  let activeGDriveOAuthMsgCleanup = null;', '  function openWebDAVModal(');
  const libSlice = extractSlice('  async function renderAdminLibraries(', '  async function browse115Drawer(');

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
  const requests = [];
  const winListeners = [];
  const { doc, makeContainer } = createFakeDOM();
  const body = makeContainer('admin-body');
  const modalBody = makeContainer('modal-body');
  const modalFoot = makeContainer('modal-foot');

  const ctx = vm.createContext({
    document: doc,
    window: {
      location: { origin: 'http://127.0.0.1:25600' },
      addEventListener(type, fn) { winListeners.push({ type, fn }); },
      removeEventListener(type, fn) {
        const idx = winListeners.findIndex((x) => x.type === type && x.fn === fn);
        if (idx >= 0) winListeners.splice(idx, 1);
      },
      open() {},
    },
    navigator: { userAgent: 'Mozilla/5.0' },
    location: { pathname: '/admin', search: '?tab=libraries', origin: 'http://127.0.0.1:25600' },
    CSS: { escape: (v) => String(v) },
    routeSeq: 1,
    state: { routeSeq: 1, auth: { userId: 'u-admin', isAdmin: true }, libraries: [], extMetaBatchSubmitting: false, adminTab: 'libraries' },
    currentUserId: () => 'u-admin',
    esc: (v) => String(v == null ? '' : v).replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;').replace(/"/g, '&quot;').replace(/'/g, '&#39;'),
    fmtBytes: () => '0 B',
    fmtTime: () => '-',
    providerLabel: (p) => p,
    formatScheduleSummary: () => '',
    extNormalizeChain: () => [],
    openLibraryChainModal: () => {},
    openBatchMaintModal: () => {},
    confirmModal: async () => true,
    toast: () => {},
    navigate: () => {},
    closeModal: () => {
      modalBody.isConnected = false;
      modalBody.innerHTML = '';
      modalFoot.innerHTML = '';
    },
    setTimeout: (fn) => { fn(); return 1; },
    clearTimeout: () => {},
    openModal: (cfg) => {
      modalBody.isConnected = true;
      modalBody.innerHTML = cfg.bodyHTML || '';
      modalFoot.innerHTML = cfg.footHTML || '';
      if (cfg.onMount) cfg.onMount(modalBody);
    },
    api: async (url, opts = {}) => {
      const method = (opts.method || 'GET').toUpperCase();
      requests.push([url, method, opts.body ? JSON.parse(JSON.stringify(opts.body)) : null]);
      if (url === '/admin/api/libraries' && method === 'GET') return libraries;
      if (url === '/admin/api/webdav-accounts') return [];
      if (url === '/admin/api/gdrive-accounts') return [];
      if (url === '/admin/api/schedules') return { timezone: 'UTC', schedules: {} };
      if (url === '/admin/api/sweep-prefs') return { prefs: {} };
      if (url === '/admin/api/metadata/overview') return { sources: [], libraryChains: {} };
      if (url === '/admin/api/localfs/probe' && method === 'POST') {
        return { kind: 'local_native', fsType: 'ext4', watchSupported: true };
      }
      return {};
    },
  });

  vm.runInNewContext(`${actionMenuSlice}\n${watchHelpersSlice}\n${gdriveModalSlice}\n${libSlice}\nthis.renderAdminLibraries = renderAdminLibraries;\nthis.openGDriveModal = openGDriveModal;`, ctx);
  await ctx.renderAdminLibraries(body);

  // 1. Create modal: enabling Crypt automatically unchecks & disables local watch with hint
  doc.getElementById('lib-create-open-btn').onclick();
  doc.getElementById('nl-provider').value = 'local';
  doc.getElementById('nl-provider').onchange();
  doc.getElementById('nl-local-path').value = '/data/ext4';
  await doc.getElementById('nl-local-path').onchange();
  assert.equal(doc.getElementById('nl-watch-enabled').disabled, false);
  doc.getElementById('nl-watch-enabled').checked = true;
  doc.getElementById('nl-watch-enabled').onchange();

  const nlCryptCb = doc.getElementById('nl-crypt-enabled');
  nlCryptCb.checked = true;
  nlCryptCb.onchange();
  assert.equal(doc.getElementById('nl-watch-enabled').disabled, true);
  assert.equal(doc.getElementById('nl-watch-enabled').checked, false);
  assert.match(doc.getElementById('nl-watch-hint').textContent, /加密书库不支持实时单目录监听/);

  // 2. Edit encrypted library with hasCryptPassword2=true: watch disabled without probing, clearPassword2 checkbox works
  requests.length = 0;
  body.querySelector('button[data-lib-edit]').onclick();
  await flushMicrotasks();
  assert.equal(requests.some(([u]) => u === '/admin/api/localfs/probe'), false, 'encrypted local edit must not probe watch');
  assert.equal(doc.getElementById('el-watch-enabled').disabled, true);
  assert.match(doc.getElementById('el-watch-hint').textContent, /加密书库不支持实时单目录监听/);
  const clearPw2 = doc.getElementById('el-crypt-clear-pw2');
  assert.ok(clearPw2, 'expected #el-crypt-clear-pw2 checkbox when hasCryptPassword2 is true');
  clearPw2.checked = true;
  clearPw2.onchange();
  requests.length = 0;
  await doc.getElementById('el-save').onclick();
  const putCrypt = requests.find(([u, m]) => u === '/admin/api/libraries/lib-crypt-local' && m === 'PUT');
  assert.ok(putCrypt);
  assert.equal(putCrypt[2].watchEnabled, false);
  assert.equal(putCrypt[2].crypt.clearPassword2, true);

  // 3. openGDriveModal: singleton message listener cleans up on reopen & disconnected self-cleanup + syncMode updates label
  ctx.openGDriveModal(null, () => {});
  assert.equal(winListeners.filter((x) => x.type === 'message').length, 1);
  const modeSel = doc.getElementById('gd-mode');
  modeSel.value = 'token_json';
  modeSel.onchange();
  const gdLabel = modalBody.querySelector('label[for="gd-client-id"]');
  assert.ok(gdLabel && /可选/.test(gdLabel.textContent), 'syncMode(token_json) must update Client ID label');
  modeSel.value = 'oauth';
  modeSel.onchange();
  assert.equal(gdLabel.textContent, 'Client ID');

  // Reopening replaces previous listener without leaking
  ctx.openGDriveModal(null, () => {});
  assert.equal(winListeners.filter((x) => x.type === 'message').length, 1, 'reopening openGDriveModal must not leak window message listeners');

  // Closing modal (modalBody.isConnected=false) causes next message event to self-cleanup
  ctx.closeModal();
  const activeListener = winListeners.find((x) => x.type === 'message');
  assert.ok(activeListener);
  activeListener.fn({ origin: 'http://127.0.0.1:25600', data: { type: 'mangaalpha-gdrive-oauth', ok: true } });
  assert.equal(winListeners.filter((x) => x.type === 'message').length, 0, 'disconnected modal must self-cleanup message listener');
});


