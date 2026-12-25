'use strict';

const test = require('node:test');
const assert = require('node:assert/strict');
const { readFileSync } = require('node:fs');
const vm = require('node:vm');
const { readAppJSSource } = require('./ui-bundle.cjs');

const appSource = readAppJSSource();
const cssSource = readFileSync('internal/httpserver/static/ui/app.css', 'utf8');

function extractSlice(startMarker, endMarker) {
  const start = appSource.indexOf(startMarker);
  assert.ok(start >= 0, `missing start marker: ${startMarker}`);
  const end = endMarker ? appSource.indexOf(endMarker, start + startMarker.length) : appSource.length;
  assert.ok(end > start, `missing end marker: ${endMarker}`);
  return appSource.slice(start, end);
}

function createFakeDOM() {
  const byId = new Map();

  function parseAttrs(raw) {
    const attrs = {};
    const re = /([\w:-]+)(?:\s*=\s*(?:"([^"]*)"|'([^']*)'|([^\s"'>]+)))?/g;
    let m;
    while ((m = re.exec(raw)) !== null) {
      attrs[m[1]] = m[2] ?? m[3] ?? m[4] ?? '';
    }
    return attrs;
  }

  function decodeEntities(s) {
    return String(s || '')
      .replace(/&quot;/g, '"')
      .replace(/&#39;/g, "'")
      .replace(/&lt;/g, '<')
      .replace(/&gt;/g, '>')
      .replace(/&amp;/g, '&');
  }

  class FakeElement {
    constructor(tag, attrs = {}) {
      this.tagName = String(tag || 'DIV').toUpperCase();
      this.attrs = {};
      this.children = [];
      this.parentNode = null;
      this.style = {};
      this.isConnected = true;
      this._text = '';
      this._innerHTML = '';
      this.value = '';
      this.checked = false;
      this.disabled = false;
      this.hidden = false;
      this.focused = false;
      for (const [k, v] of Object.entries(attrs)) {
        const val = decodeEntities(v);
        this.attrs[k] = val;
        if (k === 'value') this.value = val;
        if (k === 'checked') this.checked = true;
        if (k === 'disabled') this.disabled = true;
        if (k === 'hidden') this.hidden = true;
      }
      this.classList = {
        contains: (cls) => this.className.split(/\s+/).filter(Boolean).includes(cls),
        add: (...clss) => {
          const cur = new Set(this.className.split(/\s+/).filter(Boolean));
          clss.forEach((c) => cur.add(c));
          this.className = Array.from(cur).join(' ');
        },
        remove: (...clss) => {
          const cur = new Set(this.className.split(/\s+/).filter(Boolean));
          clss.forEach((c) => cur.delete(c));
          this.className = Array.from(cur).join(' ');
        },
        toggle: (cls, force) => {
          const has = this.classList.contains(cls);
          const next = force === undefined ? !has : Boolean(force);
          if (next) this.classList.add(cls);
          else this.classList.remove(cls);
          return next;
        },
      };
    }

    get id() { return this.attrs.id || ''; }
    set id(v) {
      if (this.attrs.id) byId.delete(this.attrs.id);
      this.attrs.id = String(v || '');
      if (this.attrs.id) byId.set(this.attrs.id, this);
    }

    get dataset() {
      return Object.fromEntries(
        Object.entries(this.attrs)
          .filter(([key]) => key.startsWith('data-'))
          .map(([key, value]) => [key.slice(5).replace(/-([a-z])/g, (_m, l) => l.toUpperCase()), value]),
      );
    }

    get className() { return this.attrs.class || ''; }
    set className(v) { this.attrs.class = String(v || ''); }

    get textContent() {
      if (this.children.length === 0) return this._text;
      return this.children.map((c) => c.textContent).join('');
    }
    set textContent(v) {
      this._text = String(v ?? '');
      this.children = [];
    }

    get elements() {
      const map = {};
      for (const el of this.querySelectorAll('input, select, textarea, button')) {
        const name = el.getAttribute('name');
        if (name) map[name] = el;
      }
      return map;
    }

    focus() { this.focused = true; }
    checkValidity() { return true; }
    reportValidity() { return true; }

    getAttribute(name) {
      if (name === 'class') return this.className;
      return Object.prototype.hasOwnProperty.call(this.attrs, name) ? this.attrs[name] : null;
    }
    setAttribute(name, val) {
      const s = String(val);
      this.attrs[name] = s;
      if (name === 'id') byId.set(s, this);
      if (name === 'hidden') this.hidden = true;
    }
    removeAttribute(name) {
      delete this.attrs[name];
      if (name === 'hidden') this.hidden = false;
    }
    hasAttribute(name) {
      if (name === 'hidden') return Boolean(this.hidden);
      return Object.prototype.hasOwnProperty.call(this.attrs, name);
    }
    addEventListener(type, fn) { this[`on${type}`] = fn; }

    closest(selector) {
      let cur = this;
      while (cur) {
        if (cur.matches && cur.matches(selector)) return cur;
        cur = cur.parentNode;
      }
      return null;
    }

    appendChild(child) {
      child.parentNode = this;
      this.children.push(child);
      if (child.id) byId.set(child.id, child);
      return child;
    }

    get innerHTML() { return this._innerHTML; }
    set innerHTML(html) {
      const unregister = (node) => {
        if (node.id && byId.get(node.id) === node) byId.delete(node.id);
        node.children.forEach(unregister);
      };
      this.children.forEach(unregister);
      this.children = [];
      this._innerHTML = String(html || '');

      const voidTags = new Set(['input', 'img', 'br', 'hr', 'meta', 'link', 'circle', 'path']);
      const stack = [this];
      const tokenRe = /<(\/)?([a-zA-Z][\w-]*)([^<>]*?)(\/)?>|([^<]+)/g;
      let m;
      while ((m = tokenRe.exec(this._innerHTML)) !== null) {
        if (m[5] !== undefined) {
          const top = stack[stack.length - 1];
          if (top) top._text += decodeEntities(m[5]);
          continue;
        }
        const closing = Boolean(m[1]);
        const tag = m[2].toLowerCase();
        const rawAttrs = m[3] || '';
        const selfClosing = Boolean(m[4]) || voidTags.has(tag);
        if (closing) {
          for (let i = stack.length - 1; i > 0; i -= 1) {
            if (stack[i].tagName.toLowerCase() === tag) {
              stack.length = i;
              break;
            }
          }
          continue;
        }
        const el = new FakeElement(tag, parseAttrs(rawAttrs));
        stack[stack.length - 1].appendChild(el);
        if (!selfClosing) stack.push(el);
      }

      const syncSelects = (node) => {
        if (node.tagName === 'SELECT') {
          const opts = node.querySelectorAll('option');
          const sel = opts.find((o) => o.hasAttribute('selected')) || opts[0];
          if (sel) node.value = sel.value;
        } else if (node.tagName === 'TEXTAREA') {
          node.value = node._text;
        }
        node.children.forEach(syncSelects);
      };
      syncSelects(this);
    }

    matches(selector) {
      const sel = selector.trim();
      if (sel.startsWith('#')) return this.id === sel.slice(1);
      const classAttr = sel.match(/^\.([a-zA-Z0-9_-]+)\[([a-zA-Z0-9_-]+)(?:="([^"]*)")?\]$/);
      if (classAttr) {
        const [, cls, attr, val] = classAttr;
        if (!this.classList.contains(cls)) return false;
        if (!Object.prototype.hasOwnProperty.call(this.attrs, attr)) return false;
        return val === undefined ? true : this.attrs[attr] === val;
      }
      const attrMatch = sel.match(/^([a-zA-Z0-9_-]*)\[([a-zA-Z0-9_-]+)(?:="([^"]*)")?\]$/);
      if (attrMatch) {
        const [, tag, attr, val] = attrMatch;
        if (tag && this.tagName.toLowerCase() !== tag.toLowerCase()) return false;
        if (!Object.prototype.hasOwnProperty.call(this.attrs, attr)) return false;
        return val === undefined ? true : this.attrs[attr] === val;
      }
      if (sel.startsWith('.')) {
        return sel.slice(1).split('.').every((c) => this.classList.contains(c));
      }
      const tagClass = sel.match(/^([a-zA-Z0-9_-]+)\.([a-zA-Z0-9_.-]+)$/);
      if (tagClass) {
        return this.tagName.toLowerCase() === tagClass[1].toLowerCase()
          && tagClass[2].split('.').every((c) => this.classList.contains(c));
      }
      return this.tagName.toLowerCase() === sel.toLowerCase();
    }

    querySelectorAll(selector) {
      const parts = selector.split(',').map((s) => s.trim()).filter(Boolean);
      const out = [];
      const walk = (node) => {
        for (const child of node.children) {
          if (parts.some((p) => child.matches(p))) out.push(child);
          walk(child);
        }
      };
      walk(this);
      return out;
    }

    querySelector(selector) { return this.querySelectorAll(selector)[0] || null; }
  }

  class FakeFormData {
    constructor(form) {
      this._entries = new Map();
      if (form && typeof form.querySelectorAll === 'function') {
        for (const el of form.querySelectorAll('input, select, textarea')) {
          const name = el.getAttribute('name');
          if (!name || el.disabled) continue;
          if (el.getAttribute('type') === 'checkbox') {
            if (el.checked) this._entries.set(name, el.value || 'on');
          } else {
            this._entries.set(name, el.value);
          }
        }
      }
    }
    get(key) { return this._entries.has(key) ? this._entries.get(key) : null; }
  }

  const root = new FakeElement('div', { id: 'root' });
  const doc = {
    body: new FakeElement('body'),
    title: '',
    getElementById: (id) => byId.get(id) || null,
    createElement: (tag) => new FakeElement(tag),
    querySelectorAll: (sel) => root.querySelectorAll(sel),
    querySelector: (sel) => root.querySelector(sel),
    addEventListener: () => {},
  };

  function makeContainer(id) {
    const el = new FakeElement('div', { id });
    root.appendChild(el);
    return el;
  }

  return { doc, makeContainer, FakeFormData };
}

function createStorage(initial = {}) {
  const map = new Map(Object.entries(initial).map(([k, v]) => [k, String(v)]));
  return {
    map,
    getItem: (k) => (map.has(k) ? map.get(k) : null),
    setItem: (k, v) => { map.set(k, String(v)); },
    removeItem: (k) => { map.delete(k); },
  };
}

// ---------------------------------------------------------------------------
// 1. Mobile 5-Tab Bottom Navigation, Desktop Preservation & Booklist Switch
// ---------------------------------------------------------------------------
test('mobile 5-Tab navigation renders exact 5 tabs for admin/non-admin, preserves desktop topnav, and toggles slim search', () => {
  const runShell = (activeNav, { admin = true, searchVal = '' } = {}) => {
    const { doc, makeContainer } = createFakeDOM();
    const app = makeContainer('app');
    const ctx = vm.createContext({
      document: doc,
      navigator: { userAgent: 'Mozilla/5.0' },
      window: {},
      location: { origin: 'http://127.0.0.1:25600', search: '' },
      state: { auth: { userId: 'u1', username: admin ? 'root' : 'alice', isAdmin: admin }, themeMode: 'auto', theme: 'dark' },
      isAdminUser: () => admin,
      isAndroidClient: () => false,
      isAndroidLocalClient: () => false,
      androidSettingsLink: () => '',
      navigate: () => {},
      bumpCoverVersion: () => {},
      resetDisplayPrefs: () => {},
      setThemeMode: () => {},
      api: async () => ({}),
    });
    vm.runInContext([
      extractSlice('  function esc(', '  function safeRedirectTarget('),
      extractSlice('  function themeButtonLabel(', '  function syncBrandIcons('),
      extractSlice('  function renderShell(', '  const mergedWorks ='),
    ].join('\n'), ctx);
    ctx.renderShell(activeNav, '<div>body</div>', searchVal);
    return { doc, app };
  };

  // Admin 5 tabs: 书架 / 书库 / 书单 / 历史 / 管理
  const adminHome = runShell('home', { admin: true });
  const adminTabs = adminHome.app.querySelectorAll('.mobile-tabbar-item').map((a) => ({
    href: a.getAttribute('href'),
    label: a.querySelector('.mobile-tabbar-label').textContent.trim(),
    active: a.classList.contains('active'),
  }));
  assert.deepEqual(adminTabs, [
    { href: '/', label: '书架', active: true },
    { href: '/libraries', label: '书库', active: false },
    { href: '/collections', label: '书单', active: false },
    { href: '/history', label: '历史', active: false },
    { href: '/admin', label: '管理', active: false },
  ]);
  // Desktop topnav remains 100% intact
  assert.deepEqual(
    adminHome.app.querySelector('.topnav').querySelectorAll('a').map((a) => [a.getAttribute('href'), a.textContent.trim()]),
    [
      ['/', '书架'],
      ['/libraries', '浏览书库'],
      ['/collections', '收藏夹'],
      ['/readlists', '阅读列表'],
      ['/history', '历史'],
      ['/admin', '管理后台'],
    ],
  );

  // Non-admin 5th tab is 我的 -> /account
  const userAccount = runShell('account', { admin: false });
  const userTabs = userAccount.app.querySelectorAll('.mobile-tabbar-item').map((a) => ({
    href: a.getAttribute('href'),
    label: a.querySelector('.mobile-tabbar-label').textContent.trim(),
    active: a.classList.contains('active'),
  }));
  assert.deepEqual(userTabs[4], { href: '/account', label: '我的', active: true });

  // Both collections and readlists activate the 书单 tab
  for (const nav of ['collections', 'readlists']) {
    const view = runShell(nav, { admin: true });
    const booklistTab = view.app.querySelector('a[data-mobile-tab="booklists"]');
    assert.ok(booklistTab && booklistTab.classList.contains('active'));
    assert.equal(booklistTab.getAttribute('aria-current'), 'page');
  }

  // Mobile search toggle expands .topbar.mobile-search-open and focuses #global-search-input
  const searchBtn = adminHome.doc.getElementById('mobile-search-toggle-btn');
  const topbar = adminHome.app.querySelector('.topbar');
  assert.ok(searchBtn);
  assert.equal(topbar.classList.contains('mobile-search-open'), false);
  assert.equal(searchBtn.getAttribute('aria-expanded'), 'false');
  searchBtn.onclick();
  assert.equal(topbar.classList.contains('mobile-search-open'), true);
  assert.equal(searchBtn.getAttribute('aria-expanded'), 'true');
  assert.equal(adminHome.doc.getElementById('global-search-input').focused, true);
  searchBtn.onclick();
  assert.equal(topbar.classList.contains('mobile-search-open'), false);
  assert.equal(searchBtn.getAttribute('aria-expanded'), 'false');

  // Non-empty searchVal starts expanded on mobile
  const prefilled = runShell('libraries', { searchVal: 'jojo' });
  assert.equal(prefilled.app.querySelector('.topbar').classList.contains('mobile-search-open'), true);
});

test('collections and readlists render dual-state segmented capsule switch while keeping direct routes', async () => {
  const { doc, makeContainer } = createFakeDOM();
  const content = makeContainer('page-content');
  const ctx = vm.createContext({
    document: doc,
    location: { search: '' },
    URLSearchParams,
    routeSeq: 1,
    state: { auth: { userId: 'u1', authenticated: true } },
    esc: (v) => String(v ?? ''),
    coverThumbURL: (t, id) => `/api/v1/${t}/${id}/thumbnail?u=u1&v=1&defer=1&placeholder=1`,
    renderShell: (_nav, html) => { content.innerHTML = html; },
    navigate: () => {},
    toast: () => {},
    openCollectionFormModal: () => {},
    openReadListFormModal: () => {},
    api: async () => ({ content: [], totalElements: 0 }),
  });
  vm.runInContext([
    extractSlice('  async function renderCollections()', '  async function renderCollectionDetail('),
    extractSlice('  async function renderReadLists()', '  let readListRenderSeq = 0;'),
  ].join('\n'), ctx);

  await ctx.renderCollections();
  const colTabs = content.querySelectorAll('.org-booklist-tab');
  assert.deepEqual(
    colTabs.map((t) => ({ href: t.getAttribute('href'), text: t.textContent.trim(), active: t.classList.contains('active'), selected: t.getAttribute('aria-selected') })),
    [
      { href: '/collections', text: '收藏夹', active: true, selected: 'true' },
      { href: '/readlists', text: '阅读列表', active: false, selected: 'false' },
    ],
  );

  await ctx.renderReadLists();
  const rlTabs = content.querySelectorAll('.org-booklist-tab');
  assert.deepEqual(
    rlTabs.map((t) => ({ href: t.getAttribute('href'), text: t.textContent.trim(), active: t.classList.contains('active'), selected: t.getAttribute('aria-selected') })),
    [
      { href: '/collections', text: '收藏夹', active: false, selected: 'false' },
      { href: '/readlists', text: '阅读列表', active: true, selected: 'true' },
    ],
  );
});

test('app.css defines --mobile-tabbar-offset, hides tabbar on desktop & kb-typing, and lifts bottom surfaces', () => {
  assert.match(cssSource, /--mobile-tabbar-offset:\s*0px;/);
  assert.match(cssSource, /\.mobile-tabbar\s*\{\s*display:\s*none;\s*\}/);
  assert.match(cssSource, /\.mobile-search-btn\s*\{\s*display:\s*none;\s*\}/);
  const mobileIdx = cssSource.indexOf('@media (max-width: 767px)');
  assert.ok(mobileIdx > 0, 'expected @media (max-width: 767px) block in app.css');
  const mobileSlice = cssSource.slice(mobileIdx);
  assert.match(mobileSlice, /--mobile-tabbar-offset:\s*calc\(var\(--mobile-tabbar-h\)\s*\+\s*env\(safe-area-inset-bottom,\s*0px\)\)/);
  assert.match(mobileSlice, /html\.kb-typing\s*\{\s*--mobile-tabbar-offset:\s*0px;\s*\}/);
  assert.match(mobileSlice, /html\.kb-typing \.mobile-tabbar\s*\{\s*display:\s*none;\s*\}/);
  assert.match(mobileSlice, /\.topnav\s*\{\s*display:\s*none;\s*\}/);
  assert.match(mobileSlice, /\.toast-stack\s*\{[^}]*var\(--mobile-tabbar-offset\)/);
  assert.match(mobileSlice, /\.pagination\s*\{[^}]*var\(--mobile-tabbar-offset\)/);
  assert.match(mobileSlice, /\.series-books-batch-bar\s*\{[^}]*var\(--mobile-tabbar-offset\)/);
  assert.match(mobileSlice, /\.page-shell\s*\{[^}]*var\(--mobile-tabbar-offset\)/);
});

// ---------------------------------------------------------------------------
// 2. Global Settings: default_cover_policy, eink_server_offload_enabled & Cache Bust
// ---------------------------------------------------------------------------
test('admin system settings renders & saves default_cover_policy + eink_server_offload_enabled and calls bumpCoverVersion', async () => {
  const { doc, makeContainer, FakeFormData } = createFakeDOM();
  const body = makeContainer('admin-tab-body');
  const apiCalls = [];
  let coverBumps = 0;

  const ctx = vm.createContext({
    document: doc,
    navigator: { userAgent: 'Mozilla/5.0' },
    location: { protocol: 'http:', hostname: '127.0.0.1', port: '25600', pathname: '/admin', search: '?tab=settings', hash: '', origin: 'http://127.0.0.1:25600' },
    history: { replaceState() {} },
    URLSearchParams,
    FormData: FakeFormData,
    requestAnimationFrame: (fn) => fn(),
    routeSeq: 1,
    state: { auth: { userId: 'u-admin', isAdmin: true }, routeSeq: 1, taxonomies: { loaded: true } },
    esc: (v) => String(v ?? '').replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;').replace(/"/g, '&quot;'),
    fmtBytes: (n) => `${n || 0} B`,
    fmtMiB: (n) => `${n || 0} MiB`,
    fmtTime: (t) => String(t || '-'),
    bytesToMiBInput: (v, d) => String(v ? Number(v) / 1048576 : d),
    mibInputToBytes: (v) => String(Math.round(Number(v) * 1048576)),
    paintAdminUpdateBanner: () => {},
    bumpCoverVersion: () => { coverBumps += 1; },
    toast: () => {},
    api: async (url, opts = {}) => {
      apiCalls.push({ url, method: (opts.method || 'GET').toUpperCase(), body: opts.body ? JSON.parse(JSON.stringify(opts.body)) : null });
      if (url === '/admin/api/cache') return { entries: [] };
      if (url === '/admin/api/settings' && !opts.method) {
        return {
          default_cover_policy: 'local_first',
          eink_server_offload_enabled: 'true',
          api_rate_per_second: '1',
          api_rate_burst: '1',
          downurl_ttl_seconds: '1200',
          page_prefetch_count: '2',
          volume_index_prefetch_remaining_pages: '10',
          volume_index_prefetch_enabled: 'false',
        };
      }
      if (url.startsWith('/admin/api/diagnostics')) return { status: {}, events: [] };
      if (url === '/admin/api/update/status') return { currentVersion: 'test' };
      if (url === '/admin/api/archive-passwords') return { groups: [], totalBindings: 0 };
      return {};
    },
  });
  vm.runInContext(
    extractSlice('  // --- Admin Cache & Settings Tab ---', '  // --- Admin Security & API Keys Tab ---'),
    ctx,
  );

  await ctx.renderAdminSettings(body);
  const policySel = doc.getElementById('sys-default-cover-policy');
  const offloadCb = doc.getElementById('sys-eink-server-offload');
  assert.ok(policySel && offloadCb);
  assert.equal(policySel.value, 'local_first');
  assert.equal(offloadCb.checked, true);
  assert.match(body.innerHTML, /未提取第 1 页时自动用外源封面兜底/);
  assert.match(body.innerHTML, /电纸书服务端实时算力卸载/);

  policySel.value = 'metadata_first';
  offloadCb.checked = false;
  const form = doc.getElementById('sys-settings-form');
  await form.onsubmit({ preventDefault() {}, target: form });

  const putCall = apiCalls.find((c) => c.url === '/admin/api/settings' && c.method === 'PUT');
  assert.ok(putCall);
  assert.equal(putCall.body.default_cover_policy, 'metadata_first');
  assert.equal(putCall.body.eink_server_offload_enabled, 'false');
  assert.equal(coverBumps, 1, 'saving default_cover_policy must call bumpCoverVersion()');
});

// ---------------------------------------------------------------------------
// 3. Library / Union coverPolicy + Instant Cache Bust + Remote 4B Double-Confirm
// ---------------------------------------------------------------------------
test('library & union modals support coverPolicy, bumpCoverVersion on change, and enforce 4B remote confirm + includeMatched', async () => {
  const { doc, makeContainer } = createFakeDOM();
  const body = makeContainer('admin-tab-body');
  const modalBody = makeContainer('modal-body');
  const modalFoot = makeContainer('modal-foot');
  const apiCalls = [];
  const confirmCalls = [];
  let confirmReply = true;
  let coverBumps = 0;

  const libraries = [
    { id: 'lib-local', name: '本地库', providerType: 'local', rootPath: '/comics', enabled: true, coverPolicy: '' },
    { id: 'lib-115', name: '115网盘', providerType: '115', rootCid: '123', enabled: true, coverPolicy: 'local_first' },
    { id: 'lib-wd', name: 'WebDAV库', providerType: 'webdav', rootPath: '/dav', enabled: true, coverPolicy: '' },
    {
      id: 'lib-union-local', name: '纯本地联合', providerType: 'union', enabled: true, coverPolicy: '',
      unionLayers: [{ memberLibraryId: 'sub-l1', memberLibraryName: '本地A', providerType: 'local' }],
    },
    {
      id: 'lib-union-mixed', name: '含网盘联合', providerType: 'union', enabled: true, coverPolicy: 'metadata_first',
      unionLayers: [
        { memberLibraryId: 'sub-l2', memberLibraryName: '本地B', providerType: 'local' },
        { memberLibraryId: 'sub-r1', memberLibraryName: '网盘C', providerType: '115' },
      ],
    },
    { id: 'sub-l1', name: '本地A', providerType: 'local', rootPath: '/a', enabled: true, unionParentId: 'lib-union-local' },
    { id: 'sub-l2', name: '本地B', providerType: 'local', rootPath: '/b', enabled: true, unionParentId: 'lib-union-mixed' },
    { id: 'sub-r1', name: '网盘C', providerType: '115', rootCid: '999', enabled: true, unionParentId: 'lib-union-mixed' },
  ];

  const ctx = vm.createContext({
    document: doc,
    navigator: { userAgent: 'Mozilla/5.0' },
    CSS: { escape: (s) => String(s) },
    WEEKDAY_NAMES: ['周日', '周一', '周二', '周三', '周四', '周五', '周六'],
    routeSeq: 1,
    state: { auth: { userId: 'u-admin', isAdmin: true }, libraries: [], taxonomies: { loaded: true } },
    esc: (v) => String(v ?? '').replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;').replace(/"/g, '&quot;').replace(/'/g, '&#39;'),
    fmtBytes: (n) => `${n || 0} B`,
    fmtTime: (t) => String(t || '-'),
    providerLabel: (p) => p || '115',
    formatScheduleSummary: () => '',
    bumpCoverVersion: () => { coverBumps += 1; },
    toast: () => {},
    navigate: () => {},
    browse115Drawer: () => {},
    browseLocalDrawer: () => {},
    browseWebDAVDrawer: () => {},
    confirmModal: async (msg, opts) => {
      confirmCalls.push({ msg, opts });
      return confirmReply;
    },
    openModal: (opts) => {
      modalBody.innerHTML = opts.bodyHTML || '';
      modalFoot.innerHTML = opts.footHTML || '';
      if (opts.onMount) opts.onMount(modalBody);
    },
    closeModal: () => { modalBody.innerHTML = ''; modalFoot.innerHTML = ''; },
    api: async (url, opts = {}) => {
      apiCalls.push({ url, method: (opts.method || 'GET').toUpperCase(), body: opts.body ? JSON.parse(JSON.stringify(opts.body)) : null });
      if (url === '/admin/api/libraries' && !opts.method) return libraries;
      if (url === '/admin/api/webdav-accounts') return [];
      if (url === '/admin/api/gdrive-accounts') return [];
      if (url === '/admin/api/schedules') return { timezone: 'UTC', schedules: {} };
      if (url === '/admin/api/sweep-prefs') return { prefs: {} };
      return {};
    },
  });

  vm.runInContext([
    extractSlice('  // --- Action Menus ---', '  // --- Navigation ---'),
    extractSlice('  function extNormalizeChain(', '  function extDeriveRepoPRURL('),
    extractSlice('  function openBatchMaintModal(', '  function pickStartBook('),
    extractSlice('  function renderLibraryCryptSectionHTML(', '  function openWebDAVModal('),
    extractSlice('  // --- Admin Libraries Tab ---', '  async function browse115Drawer('),
  ].join('\n'), ctx);

  await ctx.renderAdminLibraries(body);

  // 1. Create library modal shows union hint when provider=union & sends coverPolicy
  doc.getElementById('lib-create-open-btn').onclick();
  assert.ok(doc.getElementById('nl-cover-policy'));
  doc.getElementById('nl-provider').value = 'union';
  doc.getElementById('nl-provider').onchange();
  assert.match(doc.getElementById('nl-cover-policy-hint').textContent, /联合库按自身策略生效，不穿透子库设置/);
  doc.getElementById('nl-provider').value = 'local';
  doc.getElementById('nl-provider').onchange();
  doc.getElementById('nl-name').value = '新本地库';
  doc.getElementById('nl-local-path').value = '/new-local';
  doc.getElementById('nl-cover-policy').value = 'local_first';
  await doc.getElementById('nl-create-btn').onclick({ currentTarget: doc.getElementById('nl-create-btn') });
  const createCall = apiCalls.find((c) => c.url === '/admin/api/libraries' && c.method === 'POST');
  assert.equal(createCall.body.coverPolicy, 'local_first');
  assert.equal(coverBumps, 1);

  // 2. Edit physical library: changing coverPolicy sends coverPolicy & bumps cover version
  const editBtn115 = body.querySelectorAll('button[data-lib-edit]').find((b) => JSON.parse(b.getAttribute('data-lib-edit')).id === 'lib-115');
  editBtn115.onclick();
  assert.equal(doc.getElementById('el-cover-policy').value, 'local_first');
  doc.getElementById('el-cover-policy').value = '';
  await doc.getElementById('el-save').onclick();
  const put115 = apiCalls.find((c) => c.url === '/admin/api/libraries/lib-115' && c.method === 'PUT');
  assert.equal(put115.body.coverPolicy, '');
  assert.equal(coverBumps, 2);

  // 3. Edit union library: shows union policy hint, updates coverPolicy & bumps cover version
  body.querySelector('button[data-lib-edit-union="lib-union-mixed"]').onclick();
  assert.match(modalBody.innerHTML, /联合库按自身策略生效，不穿透子库设置/);
  assert.equal(doc.getElementById('eu-cover-policy').value, 'metadata_first');
  doc.getElementById('eu-cover-policy').value = 'local_first';
  await doc.getElementById('eu-save').onclick();
  const putUnion = apiCalls.find((c) => c.url === '/admin/api/libraries/lib-union-mixed' && c.method === 'PUT');
  assert.equal(putUnion.body.coverPolicy, 'local_first');
  assert.equal(coverBumps, 3);

  // 4. Decision 4B for series first-volume extraction (openCoverModal -> POST /admin/api/cover-jobs)
  const clickLibCover = async (libId, { uncheckUnbound = false, acceptConfirm = true } = {}) => {
    confirmCalls.length = 0;
    confirmReply = acceptConfirm;
    const beforeCount = apiCalls.filter((c) => c.url === '/admin/api/cover-jobs').length;
    const btn = body.querySelector(`button[data-lib-cover="${libId}"]`);
    btn.onclick();
    if (uncheckUnbound) doc.getElementById('cover-unbound').checked = false;
    await doc.getElementById('cover-start').onclick();
    const jobs = apiCalls.filter((c) => c.url === '/admin/api/cover-jobs').slice(beforeCount);
    return { confirmed: confirmCalls.slice(), jobs };
  };

  // Local physical: ZERO confirmModal; unchecking unbound sends includeMatched: true
  const localRes = await clickLibCover('lib-local', { uncheckUnbound: true });
  assert.equal(localRes.confirmed.length, 0, 'local library must not pop remote confirm modal');
  assert.equal(localRes.jobs.length, 1);
  assert.equal(localRes.jobs[0].body.missingUnbound, false);
  assert.equal(localRes.jobs[0].body.includeMatched, true);

  // Pure-local union: ZERO confirmModal
  const pureLocalUnionRes = await clickLibCover('lib-union-local', { uncheckUnbound: false });
  assert.equal(pureLocalUnionRes.confirmed.length, 0, 'pure-local union library must not pop remote confirm modal');
  assert.equal(pureLocalUnionRes.jobs.length, 1);
  assert.equal(pureLocalUnionRes.jobs[0].body.missingUnbound, true);
  assert.equal(pureLocalUnionRes.jobs[0].body.includeMatched, undefined);

  // 115 / WebDAV / Mixed union: MUST pop confirmModal; cancel sends 0 requests; confirm submits
  for (const remoteId of ['lib-115', 'lib-wd', 'lib-union-mixed']) {
    const canceled = await clickLibCover(remoteId, { uncheckUnbound: true, acceptConfirm: false });
    assert.equal(canceled.confirmed.length, 1, `${remoteId} must pop remote confirm modal`);
    assert.match(canceled.confirmed[0].msg, /网盘库批量提取第 1 页/);
    assert.equal(canceled.jobs.length, 0, `${remoteId} cancel must not send API request`);

    const accepted = await clickLibCover(remoteId, { uncheckUnbound: true, acceptConfirm: true });
    assert.equal(accepted.confirmed.length, 1);
    assert.equal(accepted.jobs.length, 1);
    assert.equal(accepted.jobs[0].body.includeMatched, true);
  }

  // 5. Decision 4B for volume batch cover extraction (batch_book_covers -> POST /admin/api/maintenance-jobs)
  const clickBatchCovers = async (libId, { acceptConfirm = true, unmatchedOnly = undefined } = {}) => {
    confirmCalls.length = 0;
    confirmReply = acceptConfirm;
    const beforeCount = apiCalls.filter((c) => c.url === '/admin/api/maintenance-jobs').length;
    body.querySelector(`button[data-lib-batch-covers="${libId}"]`).onclick();
    const cb = doc.getElementById('bm-job-unmatched-only');
    assert.ok(cb, 'batch_book_covers modal must render #bm-job-unmatched-only checkbox');
    const defaultChecked = cb.checked;
    if (unmatchedOnly !== undefined) cb.checked = unmatchedOnly;
    await doc.getElementById('bm-job-start').onclick();
    const jobs = apiCalls.filter((c) => c.url === '/admin/api/maintenance-jobs').slice(beforeCount);
    return { confirmed: confirmCalls.slice(), jobs, defaultChecked };
  };

  const batchLocal = await clickBatchCovers('lib-local');
  assert.equal(batchLocal.confirmed.length, 0);
  assert.equal(batchLocal.defaultChecked, true, 'metadata_first default must check unmatched-only');
  assert.equal(batchLocal.jobs.length, 1);
  assert.equal(batchLocal.jobs[0].body.extractPage1, true);
  assert.equal(batchLocal.jobs[0].body.includeMatched, false);

  const batchLocalAll = await clickBatchCovers('lib-local', { unmatchedOnly: false });
  assert.equal(batchLocalAll.jobs.length, 1);
  assert.equal(batchLocalAll.jobs[0].body.includeMatched, true);

  const batchPureLocalUnion = await clickBatchCovers('lib-union-local');
  assert.equal(batchPureLocalUnion.confirmed.length, 0);
  assert.equal(batchPureLocalUnion.jobs.length, 1);

  for (const remoteId of ['lib-115', 'lib-wd', 'lib-union-mixed']) {
    const canceled = await clickBatchCovers(remoteId, { acceptConfirm: false });
    assert.equal(canceled.confirmed.length, 1, `batch_book_covers on ${remoteId} must pop remote confirm`);
    assert.equal(canceled.jobs.length, 0, `cancel on ${remoteId} must not submit maintenance job`);

    const accepted = await clickBatchCovers(remoteId, { acceptConfirm: true });
    assert.equal(accepted.confirmed.length, 1);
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

// ---------------------------------------------------------------------------
// 4. Cross-Device / Cross-Tab shelf_revision.catalog Auto Cache Bust
// ---------------------------------------------------------------------------
test('syncCatalogRevision records baseline without extra bump, keeps 24h cache stable on equal rev, and bumps coverVer on increment', () => {
  const storage = createStorage({ fk115_cover_ver_u1: '1700000000000' });
  const ctx = vm.createContext({
    localStorage: storage,
    Date,
    state: {
      auth: { authenticated: true, userId: 'u1', showNsfw: false },
      coverVer: 1700000000000,
      coverVerUserId: 'u1',
      catalogRev: null,
      catalogRevUserId: '',
    },
  });
  vm.runInContext(
    extractSlice('  function currentUserId()', '  function isSeriesPath('),
    ctx,
  );

  // Baseline observation (rev 42): stores 42, does NOT bust coverVer
  assert.equal(ctx.syncCatalogRevision({ shelfRevision: { catalog: 42 } }), false);
  assert.equal(ctx.state.coverVer, 1700000000000);
  assert.equal(storage.getItem('fk115_catalog_rev_u1'), '42');

  // Equal revision (rev 42): keeps 24h cache key completely stable
  assert.equal(ctx.syncCatalogRevision({ catalogRevision: 42 }), false);
  assert.equal(ctx.state.coverVer, 1700000000000);

  // Incremented revision (rev 43): immediately calls bumpCoverVersion()
  assert.equal(ctx.syncCatalogRevision({ shelf_revision: { catalog: 43 } }), true);
  const afterFirstBump = ctx.state.coverVer;
  assert.ok(afterFirstBump > 1700000000000);
  assert.equal(storage.getItem('fk115_catalog_rev_u1'), '43');
  assert.equal(
    ctx.coverThumbURL('series', 's1'),
    `/api/v1/series/s1/thumbnail?u=u1&v=${afterFirstBump}&defer=1&placeholder=1`,
  );

  // Header string increment (rev "44") also bumps coverVer
  assert.equal(ctx.syncCatalogRevision('44'), true);
  assert.ok(ctx.state.coverVer > afterFirstBump);
});

test('api() and handleVisibilityAuthCheck propagate shelf_revision.catalog increments to bumpCoverVersion and refresh', async () => {
  const storage = createStorage({ fk115_cover_ver_u1: '1700000000000', fk115_catalog_rev_u1: '10' });
  let routeCalls = 0;
  let nextAuthCatalog = 10;
  let nextHeaderRev = '10';
  const ctx = vm.createContext({
    localStorage: storage,
    Date,
    URLSearchParams,
    document: { visibilityState: 'visible' },
    location: { pathname: '/', search: '' },
    routeSeq: 1,
    route: async () => { routeCalls += 1; },
    clearProtectedDom: () => {},
    recoverUnauthorized: () => new Error('unauth'),
    recoverUserContext: () => new Error('mismatch'),
    fetch: async (url) => ({
      ok: true,
      status: 200,
      headers: {
        get: (name) => {
          const key = String(name || '').toLowerCase();
          if (key === 'content-type') return 'application/json';
          if (key === 'x-fk115-catalog-revision') return nextHeaderRev;
          return null;
        },
      },
      json: async () => (url === '/admin/api/auth/status'
        ? { claimed: true, authenticated: true, userId: 'u1', isAdmin: true, allowNsfw: false, showNsfw: false, catalogRevision: nextAuthCatalog }
        : { content: [] }),
    }),
    state: {
      auth: { claimed: true, authenticated: true, userId: 'u1', isAdmin: true, allowNsfw: false, showNsfw: false },
      coverVer: 1700000000000,
      coverVerUserId: 'u1',
      catalogRev: 10,
      catalogRevUserId: 'u1',
      authCheckedAt: 0,
    },
  });
  vm.runInContext([
    extractSlice('  async function api(url, opts = {}) {', '  async function startOfflineDownload('),
    extractSlice('  function currentUserId()', '  function isSeriesPath('),
    extractSlice('  function unauthAuthState(', '  function renderBfcacheVisibilityRetry('),
    extractSlice('  let lastVisibilityAuthCheckAt = 0;', '  if (typeof window !== \'undefined\') {'),
  ].join('\n'), ctx);

  // Unchanged catalog=10 on visibility check keeps 24h cache stable with 0 route() calls
  await ctx.handleVisibilityAuthCheck({ minIntervalMs: 0 });
  assert.equal(ctx.state.coverVer, 1700000000000);
  assert.equal(routeCalls, 0);

  // Cross-device catalog bump to 11 via auth/status triggers bumpCoverVersion + route refresh
  nextAuthCatalog = 11;
  await ctx.handleVisibilityAuthCheck({ minIntervalMs: 0 });
  const afterVisBump = ctx.state.coverVer;
  assert.ok(afterVisBump > 1700000000000);
  assert.equal(routeCalls, 1);

  // Response header X-FK115-Catalog-Revision: 12 on normal api() GET also bumps coverVer
  nextHeaderRev = '12';
  await ctx.api('/api/v1/series?size=1');
  assert.ok(ctx.state.coverVer > afterVisBump);
});

test('series detail openBatchMaintModal enforces Decision 4B remote confirm, policy default checkbox, and includeMatched toggle', async () => {
  const { doc, makeContainer } = createFakeDOM();
  const modalBody = makeContainer('modal-body');
  const modalFoot = makeContainer('modal-foot');
  const apiCalls = [];
  const confirmCalls = [];
  let confirmReply = true;

  const ctx = vm.createContext({
    document: doc,
    state: { auth: { defaultCoverPolicy: 'metadata_first' } },
    esc: (v) => String(v ?? ''),
    toast: () => {},
    confirmModal: async (msg, opts) => {
      confirmCalls.push({ msg, opts });
      return confirmReply;
    },
    openModal: (opts) => {
      modalBody.innerHTML = opts.bodyHTML || '';
      modalFoot.innerHTML = opts.footHTML || '';
      if (opts.onMount) opts.onMount(modalBody);
    },
    closeModal: () => {},
    api: async (url, opts = {}) => {
      apiCalls.push({ url, method: opts.method || 'GET', body: opts.body ? JSON.parse(JSON.stringify(opts.body)) : null });
      return {};
    },
  });
  vm.runInContext(extractSlice('  function openBatchMaintModal(', '  function pickStartBook('), ctx);

  const runCase = async (library, unionSources, accept, { unmatchedOnly = undefined } = {}) => {
    apiCalls.length = 0;
    confirmCalls.length = 0;
    confirmReply = accept;
    ctx.openBatchMaintModal({
      operation: 'batch_book_covers',
      targetType: 'series',
      targetId: 's-1',
      targetName: '示例系列',
      library,
      unionSources,
    });
    const cb = doc.getElementById('bm-job-unmatched-only');
    assert.ok(cb, 'batch_book_covers modal must render #bm-job-unmatched-only checkbox');
    const defaultChecked = cb.checked;
    if (unmatchedOnly !== undefined) cb.checked = unmatchedOnly;
    await doc.getElementById('bm-job-start').onclick();
    return { confirms: confirmCalls.length, jobs: apiCalls.length, defaultChecked, body: apiCalls[0]?.body || null };
  };

  // metadata_first default -> checked -> submits includeMatched: false
  assert.deepEqual(await runCase({ id: 'l1', providerType: 'local' }, null, false), {
    confirms: 0, jobs: 1, defaultChecked: true,
    body: { operation: 'batch_book_covers', targetType: 'series', targetId: 's-1', force: false, fallbackPage1: true, extractPage1: true, includeMatched: false },
  });
  // Unchecking checkbox under metadata_first -> submits includeMatched: true
  assert.deepEqual(await runCase({ id: 'l1', providerType: 'local', coverPolicy: 'metadata_first' }, null, false, { unmatchedOnly: false }), {
    confirms: 0, jobs: 1, defaultChecked: true,
    body: { operation: 'batch_book_covers', targetType: 'series', targetId: 's-1', force: false, fallbackPage1: true, extractPage1: true, includeMatched: true },
  });
  // local_first library -> unchecked by default -> submits includeMatched: true
  assert.deepEqual(await runCase({ id: 'l2', providerType: 'local', coverPolicy: 'local_first' }, null, false), {
    confirms: 0, jobs: 1, defaultChecked: false,
    body: { operation: 'batch_book_covers', targetType: 'series', targetId: 's-1', force: false, fallbackPage1: true, extractPage1: true, includeMatched: true },
  });
  // Checking checkbox under local_first -> submits includeMatched: false
  assert.deepEqual(await runCase({ id: 'l2', providerType: 'local', effectiveCoverPolicy: 'local_first' }, null, false, { unmatchedOnly: true }), {
    confirms: 0, jobs: 1, defaultChecked: false,
    body: { operation: 'batch_book_covers', targetType: 'series', targetId: 's-1', force: false, fallbackPage1: true, extractPage1: true, includeMatched: false },
  });
  // Global default_cover_policy=local_first applies when library has empty coverPolicy
  ctx.state.auth.defaultCoverPolicy = 'local_first';
  assert.deepEqual(await runCase({ id: 'u1', providerType: 'union', unionLayers: [{ providerType: 'local' }] }, null, false), {
    confirms: 0, jobs: 1, defaultChecked: false,
    body: { operation: 'batch_book_covers', targetType: 'series', targetId: 's-1', force: false, fallbackPage1: true, extractPage1: true, includeMatched: true },
  });
  ctx.state.auth.defaultCoverPolicy = 'metadata_first';
  assert.match(modalBody.innerHTML, /始终保留自定义上传/);
  assert.match(modalBody.innerHTML, /手动锁定的外源封面/);

  // Remote 4B confirm checks
  assert.deepEqual(await runCase({ id: 'r1', providerType: '115' }, null, false), { confirms: 1, jobs: 0, defaultChecked: true, body: null });
  assert.deepEqual(await runCase({ id: 'r2', providerType: 'webdav' }, null, true), {
    confirms: 1, jobs: 1, defaultChecked: true,
    body: { operation: 'batch_book_covers', targetType: 'series', targetId: 's-1', force: false, fallbackPage1: true, extractPage1: true, includeMatched: false },
  });
  assert.deepEqual(await runCase({ id: 'u2', providerType: 'union' }, [{ providerType: 'local' }, { providerType: 'webdav' }], false), {
    confirms: 1, jobs: 0, defaultChecked: true, body: null,
  });
});

// ---------------------------------------------------------------------------
// 5. Kobo descreen (0..100) + ditherMode (none/floyd16/bayer16) UI & Color Hint
// ---------------------------------------------------------------------------
test('Kobo device form renders & echoes descreen and ditherMode, syncs slider/number, and updates color-screen hint', async () => {
  const { doc, makeContainer } = createFakeDOM();
  const panel = makeContainer('kobo');
  panel.innerHTML = '<div data-kobo-devices></div>';
  const apiCalls = [];
  const models = [
    { id: 'libra2', name: 'Kobo Libra 2', width: 1264, height: 1680, isColor: false },
    { id: 'libra_colour', name: 'Kobo Libra Colour', width: 1264, height: 1680, isColor: true },
  ];
  const devices = [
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

  const ctx = vm.createContext({
    document: doc,
    koboDeviceAPI: '/admin/api/me/kobo/devices',
    esc: (v) => String(v ?? '').replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;').replace(/"/g, '&quot;'),
    fmtTime: (t) => String(t || '-'),
    toast: () => {},
    confirmModal: async () => true,
    copyTextSafeGlobal: async () => true,
    api: async (url, opts = {}) => {
      apiCalls.push({ url, method: (opts.method || 'GET').toUpperCase(), body: opts.body ? JSON.parse(JSON.stringify(opts.body)) : null });
      if (url === '/admin/api/me/kobo/devices' && !opts.method) return { devices, models, koboBaseUrl: 'http://127.0.0.1:25600' };
      return { ok: true };
    },
  });
  vm.runInContext(
    extractSlice('  function koboDeviceFormHTML(', '  function koboListControls('),
    ctx,
  );

  await ctx.renderKoboDevices(panel, () => true);

  const forms = panel.querySelectorAll('[data-kobo-device-form]');
  assert.equal(forms.length, 2, 'expected 1 existing device form + 1 collapsed add-device form');

  // Existing device echoes descreen=45 & ditherMode=bayer16
  const editForm = forms[0];
  assert.equal(editForm.elements.descreen.value, '45');
  assert.equal(editForm.querySelector('[data-kobo-descreen-range]').value, '45');
  assert.equal(editForm.elements.ditherMode.value, 'bayer16');

  // Slider -> number sync & color preset hint update
  const range = editForm.querySelector('[data-kobo-descreen-range]');
  range.value = '60';
  range.oninput();
  assert.equal(editForm.elements.descreen.value, '60');

  editForm.elements.modelId.value = 'libra_colour';
  editForm.elements.modelId.onchange();
  assert.match(editForm.querySelector('[data-kobo-dither-hint]').textContent, /仅对黑白墨水屏生效/);

  // Submit sends integer descreen and string ditherMode
  editForm.elements.ditherMode.value = 'floyd16';
  await editForm.onsubmit({ preventDefault() {} });
  const patchCall = apiCalls.find((c) => c.url === '/admin/api/me/kobo/devices/dev-1' && c.method === 'PATCH');
  assert.ok(patchCall);
  assert.equal(patchCall.body.descreen, 60);
  assert.equal(patchCall.body.ditherMode, 'floyd16');

  // New device defaults to descreen=0 & ditherMode=none
  const addForm = forms[1];
  assert.equal(addForm.elements.descreen.value, '0');
  assert.equal(addForm.elements.ditherMode.value, 'none');
});
