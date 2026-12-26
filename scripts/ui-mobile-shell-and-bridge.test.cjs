const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const { readFileSync } = fs;
const path = require('node:path');
const vm = require('node:vm');
const { readAppJSSource, extractAppJSSlice, createHtmlHelpers } = require('./ui-bundle.cjs');

const appSource = readAppJSSource();

const coverURLSource = appSource.slice(
  appSource.indexOf('  function currentUserId()'),
  appSource.indexOf('  function isSeriesPath('),
);
const cssSource = readFileSync('internal/httpserver/static/ui/app.css', 'utf8');

function extractSlice(startMarker, endMarker) {
  return extractAppJSSlice(startMarker, endMarker, appSource);
}

const gridHelpers = extractSlice('  function measureGridColumns(', '  function calcHomePosterVisibleCount(');
const seriesBatchHelper = extractSlice('  function seriesBooksBatchSize(', '  async function renderSeriesDetail(');
const chainHelper = extractSlice('  function extNormalizeChain(', '  function extDeriveRepoPRURL(');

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
      this.indeterminate = false;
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
      return Object.fromEntries(Object.entries(this.attrs).filter(([key]) => key.startsWith('data-'))
        .map(([key, value]) => [key.slice(5).replace(/-([a-z])/g, (_match, letter) => letter.toUpperCase()), value]));
    }

    focus() {}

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

    addEventListener(type, fn) {
      this[`on${type}`] = fn;
    }

    contains(node) {
      let cur = node;
      while (cur) {
        if (cur === this) return true;
        cur = cur.parentNode;
      }
      return false;
    }

    appendChild(child) {
      child.parentNode = this;
      this.children.push(child);
      if (child.id) byId.set(child.id, child);
      return child;
    }

    removeChild(child) {
      const idx = this.children.indexOf(child);
      if (idx >= 0) {
        this.children.splice(idx, 1);
        child.parentNode = null;
        if (child.id && byId.get(child.id) === child) byId.delete(child.id);
      }
      return child;
    }

    remove() {
      if (this.parentNode) this.parentNode.removeChild(this);
    }

    insertAdjacentHTML(pos, html) {
      if (pos === 'beforeend') {
        const tmp = new FakeElement('div');
        tmp.innerHTML = String(html || '');
        for (const child of tmp.children) {
          this.appendChild(child);
        }
        this._innerHTML += String(html || '');
      }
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
          const opts = node.children.filter((c) => c.tagName === 'OPTION');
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
      const classAttr = sel.match(/^\.([a-zA-Z0-9_-]+)\[([a-zA-Z0-9_-]+)(?:="([^"]*)")?\]$/);
      if (classAttr) {
        const [, cls, attr, val] = classAttr;
        if (!this.classList.contains(cls)) return false;
        if (!Object.prototype.hasOwnProperty.call(this.attrs, attr)) return false;
        return val === undefined ? true : this.attrs[attr] === val;
      }
      if (sel.startsWith('#')) return this.id === sel.slice(1);
      const attrMatch = sel.match(/^([a-zA-Z0-9_-]*)\[([a-zA-Z0-9_-]+)(?:="([^"]*)")?\]$/);
      if (attrMatch) {
        const [, tag, attr, val] = attrMatch;
        if (tag && this.tagName.toLowerCase() !== tag.toLowerCase()) return false;
        if (!Object.prototype.hasOwnProperty.call(this.attrs, attr)) return false;
        return val === undefined ? true : this.attrs[attr] === val;
      }
      if (sel.startsWith('.')) {
        const classes = sel.slice(1).split('.');
        return classes.every((c) => this.classList.contains(c));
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

    querySelector(selector) {
      return this.querySelectorAll(selector)[0] || null;
    }
  }

  const root = new FakeElement('div', { id: 'root' });
  const doc = {
    body: new FakeElement('body'),
    title: '',
    activeElement: null,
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

  return { doc, makeContainer };
}

function createAndroidSettingsContext({ userAgent, admin = true, bridge }) {
  const { doc, makeContainer } = createFakeDOM();
  const app = makeContainer('app');
  const ctx = vm.createContext({
    document: doc,
    navigator: { userAgent },
    window: { FK115AndroidBridge: bridge },
    location: { origin: 'https://manga.example', search: '' },
    URLSearchParams,
    routeSeq: 1,
    state: { auth: { userId: 'u1', username: 'reader', isAdmin: admin }, themeMode: 'auto' },
    isAdminUser: () => admin,
    focusIfDesktop: () => {},
    refreshAdminUpdateBanner: () => {},
    renderAdminOverview: async () => {},
    displayPrefCardHTML: () => '',
    bindDisplayPrefControls: () => {},
    toast: (message) => assert.fail(message),
    api: async (url) => url === '/admin/api/me' ? { isAdmin: admin } : [],
  });
  vm.runInContext([
    extractSlice('  function esc(', '  function safeRedirectTarget('),
    extractSlice('  function themeButtonLabel(', '  function syncBrandIcons('),
    extractSlice('  function renderShell(', '  const mergedWorks ='),
    extractSlice('  // --- Setup & Login Views ---', '  // --- Home View (/) ---'),
    extractSlice('  async function renderAdmin(', '  function paintAdminUpdateBanner('),
    extractSlice('  // --- Personal Account Settings Page (/account) ---', '  // --- AI Agent One-Click Authorization Page'),
  ].join('\n'), ctx);
  return { app, ctx };
}

const settingsLink = 'a[href="/__android/settings"]';
const stopLink = 'a[href="/__android/stop"]';

test('remote Android exposes phone settings on account, admin, login and setup', async () => {
  const userAgent = 'Mozilla/5.0 FK115Android/1';
  const { app, ctx } = createAndroidSettingsContext({ userAgent, bridge: { isLocalMode: () => false } });
  await ctx.renderAdmin();
  assert.ok(app.querySelector('.topbar-actions').querySelector(settingsLink));
  assert.equal(app.querySelector(stopLink), null);

  const regular = createAndroidSettingsContext({ userAgent, admin: false });
  await regular.ctx.renderAccountPage();
  assert.ok(regular.app.querySelector('.topbar-actions').querySelector(settingsLink));
  assert.equal(regular.app.querySelectorAll(settingsLink).length, 1);
  assert.equal(regular.app.querySelector(stopLink), null);

  ctx.renderLogin();
  assert.ok(app.querySelector('#login-theme-btn').parentNode.querySelector(settingsLink));
  assert.equal(app.querySelector(stopLink), null);
  ctx.renderSetup();
  assert.ok(app.querySelector('#setup-theme-btn').parentNode.querySelector(settingsLink));
  assert.equal(app.querySelector(stopLink), null);
});

test('mobile auth card resets the topbar brand order and margin', () => {
  assert.match(cssSource, /@media\s*\(max-width:\s*780px\)\s*\{[\s\S]*?\.brand\s*\{[^}]*order:\s*1;[^}]*\}\s*\.auth-card \.brand\s*\{[^}]*order:\s*0;[^}]*margin-right:\s*0;/);
});

test('reader return retains the final page as in progress until the final half is viewed', () => {
  const { doc, makeContainer } = createFakeDOM();
  const content = makeContainer('page-content');
  content.innerHTML = `<div class="detail-hero" data-oneshot-detail="1" data-oneshot-book-id="book">
    <a data-oneshot-read-link href="/reader/series/series/book/book?page=1"></a>
    <span data-oneshot-read-badge></span>
  </div>`;
  const ctx = vm.createContext({ document: doc, esc: (text) => text });
  vm.runInContext(extractSlice('  function applyOptimisticOneShotProgress(', '  async function handleReaderReturn('), ctx);
  const link = content.querySelector('[data-oneshot-read-link]');
  const badge = content.querySelector('[data-oneshot-read-badge]');
  const update = { bookId: 'book', page: 40, total: 40, completed: false };
  ctx.applyOptimisticOneShotProgress({ progress: [update] });
  assert.match(link.getAttribute('href'), /page=40$/);
  assert.equal(badge.textContent, '阅读中 · 第 40 / 40 页');
  ctx.applyOptimisticOneShotProgress({ progress: [{ ...update, completed: true }] });
  assert.match(link.getAttribute('href'), /page=1$/);
  assert.equal(badge.textContent, '已读完');
});

test('local Android exposes stop only on the admin page for administrators', async () => {
  for (const client of [
    { userAgent: 'Mozilla/5.0 FK115Android/1 FK115AndroidLocal/1' },
    { userAgent: 'Mozilla/5.0 FK115Android/1', bridge: { isLocalMode: () => true } },
  ]) {
    const { app, ctx } = createAndroidSettingsContext(client);
    await ctx.renderAdmin();
    const actions = app.querySelector('.topbar-actions');
    assert.ok(actions.querySelector(settingsLink));
    assert.ok(actions.querySelector(stopLink));
    await ctx.renderAccountPage();
    assert.equal(app.querySelectorAll(settingsLink).length, 1);
    assert.equal(app.querySelector(stopLink), null);

    const regular = createAndroidSettingsContext({ ...client, admin: false });
    regular.ctx.renderShell('admin', '');
    assert.ok(regular.app.querySelector(settingsLink));
    assert.equal(regular.app.querySelector(stopLink), null);
  }
});

test('desktop and mobile browsers have no phone settings or stop actions', async () => {
  for (const userAgent of [
    'Mozilla/5.0 (X11; Linux x86_64) Firefox/145.0',
    'Mozilla/5.0 (Linux; Android 15) Chrome/145.0.0.0 Mobile Safari/537.36',
  ]) {
    const { app, ctx } = createAndroidSettingsContext({ userAgent });
    for (const render of [ctx.renderAccountPage, ctx.renderAdmin, ctx.renderLogin, ctx.renderSetup]) {
      await render();
      assert.equal(app.querySelector(settingsLink), null);
      assert.equal(app.querySelector(stopLink), null);
    }
  }
});

test('v3.6.0 sitewide button audit: zero btn-bgm/btn-ghost, btn-danger only in confirmModal, zero btn-lg in detail-cta', () => {
  assert.doesNotMatch(appSource, /\bbtn-bgm\b/, 'all 4 .btn-bgm buttons must be replaced with neutral .btn');
  assert.doesNotMatch(cssSource, /\.btn-bgm\b/, 'unused .btn-bgm CSS rule should be removed');
  assert.doesNotMatch(appSource, /\bbtn-ghost\b/, 'undefined ghost class btn-ghost must be cleaned up');

  // Every occurrence of btn-danger in app.js must be inside confirmModal's confirm-ok-btn only
  const dangerLines = appSource
    .split('\n')
    .map((line, idx) => ({ line, num: idx + 1 }))
    .filter(({ line }) => /\bbtn-danger\b/.test(line));
  assert.equal(dangerLines.length, 1, `expected btn-danger ONLY in confirmModal, found: ${JSON.stringify(dangerLines)}`);
  assert.match(dangerLines[0].line, /id="confirm-ok-btn"/);

  // .detail-cta must vertically align items
  assert.match(cssSource, /\.detail-cta\s*\{[^}]*align-items:\s*center;/);

  // Batch auto scrape buttons inside standalone action menu must be neutral .action-menu-item (no btn-primary)
  assert.match(appSource, /renderScrapeMenuItems\(\(mode\) => `data-lib-batch-scrape="\$\{mode\}"`/);
  assert.match(appSource, /<button type="button" class="action-menu-item" \$\{attrFn\(mode\)\}/);
  assert.doesNotMatch(appSource, /btn-primary[^>]*data-lib-batch-scrape=/);

  // Account Bangumi tracker action row uses 30px neutral btn-sm, save button is sole btn-primary
  assert.match(appSource, /<button type="button" class="btn btn-sm" id="acc-bgm-oauth-start"/);
  assert.match(appSource, /<button type="button" class="btn btn-sm" id="acc-bgm-clear"/);
  assert.match(appSource, /id="acc-bgm-nsfw-mode" style="height:30px/);
  assert.match(appSource, /<button type="submit" class="btn btn-primary btn-sm" id="acc-bgm-save"/);

  // Diagnostics row uses 30px btn-sm with export link as sole btn-primary and neutral clear button
  assert.match(appSource, /<button type="button" class="btn btn-sm" id="diag-refresh-btn"/);
  assert.match(appSource, /<button type="button" class="btn btn-sm" id="diag-clear-btn"/);
});

test('v3.6.0 Bangumi tracker shows volume and episode progress on series and account pages', async () => {
  const { doc, makeContainer } = createFakeDOM();
  const content = makeContainer('page-content');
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
  const ctx = vm.createContext({
    document: doc,
    window: {},
    navigator: { userAgent: 'Firefox/1' },
    location: { origin: 'https://manga.example', search: '' },
    URLSearchParams,
    routeSeq: 1,
    state: { auth: { userId: 'u1', username: 'reader' } },
    renderShell: (_nav, html) => { content.innerHTML = html; },
    displayPrefCardHTML: () => '',
    bindDisplayPrefControls: () => {},
    toast: (message) => assert.fail(message),
    api: async (url) => url === '/admin/api/bangumi/tracker?limit=20' ? { records } : [],
  });
  const escapeSlice = extractSlice('  function esc(', '  function safeRedirectTarget(');
  const trackerSlice = extractSlice('  function fmtTime(', '  function providerLabel(');
  const accountSlice = extractSlice('  // --- Personal Account Settings Page (/account) ---', '  // --- AI Agent One-Click Authorization Page');
  vm.runInContext(escapeSlice + trackerSlice + accountSlice, ctx);

  const badge = makeContainer('series-tracker-badge');
  records.forEach((record, i) => {
    badge.innerHTML = ctx.renderSeriesTrackerBadge(record);
    assert.equal(badge.querySelector('.badge-success').textContent, `BGM 追踪：${progressCases[i].expected}`);
  });

  await ctx.renderAccountPage();
  const trackerTable = content.querySelectorAll('table').find((table) =>
    table.querySelectorAll('th').some((th) => th.textContent === '远端进度'));
  assert.ok(trackerTable);
  const accountProgress = trackerTable.querySelector('tbody').querySelectorAll('tr')
    .map((row) => row.querySelectorAll('td')[3].textContent);
  assert.deepEqual(accountProgress, progressCases.map(({ expected }) => expected));
  assert.ok(content.innerHTML.includes('绑定你自己的 Bangumi 账号后，至少读完一卷或一话（标为已读）时会自动将卷 / 话进度单向同步到你的 Bangumi 收藏（仅翻页未读完不会触发同步，且与其他用户的进度和账号完全隔离）。'));
});

test('v3.6.0 detail-cta buttons on series and book pages share uniform 36px .btn height with equal-height action menu trigger', () => {
  const { doc, makeContainer } = createFakeDOM();
  const pageContent = makeContainer('page-content');
  const actionMenuSlice = extractSlice('  // --- Action Menus ---', '  // --- Navigation ---');
  const seriesSlice = extractSlice('  function paintSeriesDetail(', '  function openBangumiMatchModal(');
  const bookSlice = extractSlice('  function paintBookDetail(', '  // --- Admin Console (/admin) ---');

  const ctx = vm.createContext({
    document: doc,
    location: { pathname: '/series/s1', search: '', origin: 'http://127.0.0.1:25600' },
    routeSeq: 1,
    state: {
      auth: { userId: 'u-admin', isAdmin: true },
      coverVer: 1,
      libraries: [],
      seriesBooks: null,
      extSourceNames: {},
    },
    SERIES_BOOKS_BATCH_SIZE: 60,
    esc: (v) => String(v ?? '').replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;').replace(/"/g, '&quot;'),
    fmtBytes: (n) => `${Number(n || 0)} B`,
    fmtTime: (t) => String(t || '—'),
    providerLabel: (p) => p || 'local',
    comicInfoStatusMeta: () => ({ label: '未读取', cls: '' }),
    bookSafeHttpURL: (u) => String(u || ''),
    bookCoverSourceLabel: () => '自动',
    renderSeriesTrackerBadge: () => '',
    isAdminUser: () => Boolean(ctx.state.auth.isAdmin),
    currentUserId: () => ctx.state.auth.userId,
    isSeriesPath: () => true,
    resolveSeriesBooksViewMode: () => 'list',
    disconnectBookCoverObserver: () => {},
    bindSeriesBookCovers: () => {},
    pickStartBook: (books) => books[0] ? { book: books[0], page: 1, prefix: '开始阅读', middle: '', suffix: '', fullLabel: '开始阅读' } : null,
    loadSeriesVersions: () => {},
    loadSeriesCollectionsBar: () => {},
    loadBookReadListsBar: () => {},
    openAddSeriesToCollectionModal: () => {},
    openAddBookToReadListModal: () => {},
    openBatchMaintModal: () => {},
    openBangumiMatchModal: () => {},
    openMetadataEditModal: () => {},
    openBookMetadataEditModal: () => {},
    openBookCoverModal: () => {},
    openBookBangumiModal: () => {},
    confirmModal: async () => true,
    toast: () => {},
    navigate: () => {},
    api: async () => ({}),
    renderSeriesDetail: () => {},
    renderBookDetail: () => {},
  });
  vm.runInContext(coverURLSource + '\n' + actionMenuSlice + '\n' + gridHelpers + '\n' + seriesBatchHelper + '\n' + seriesSlice + '\n' + bookSlice, ctx);

  // 1. Series detail .detail-cta
  ctx.paintSeriesDetail('s1', {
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
  }, []);

  const seriesCta = pageContent.querySelector('.detail-cta');
  assert.ok(seriesCta);
  const seriesButtons = seriesCta.querySelectorAll('.btn');
  assert.ok(seriesButtons.length >= 4, 'expected read, collections, mark-read, and action-menu trigger buttons');
  for (const btn of seriesButtons) {
    assert.equal(btn.classList.contains('btn-lg'), false, `series .detail-cta button ${btn.id || btn.textContent} must not use btn-lg`);
    assert.equal(btn.classList.contains('btn-sm'), false, `series .detail-cta button ${btn.id || btn.textContent} must not use btn-sm`);
    assert.equal(btn.classList.contains('btn-danger'), false, 'series .detail-cta must not use btn-danger');
  }
  assert.equal(seriesCta.querySelectorAll('.btn-primary').length, 1, 'series .detail-cta must have exactly 1 primary button');

  // 2. Book detail .detail-cta
  ctx.paintBookDetail('b1', {
    seriesId: 's1',
    seriesTitle: '测试系列',
    libraryName: '本地库',
    providerType: 'local',
    previousBookId: 'b0',
    nextBookId: 'b2',
    book: { id: 'b1', name: 'Vol 1.cbz', size: '5 MB', media: { pagesCount: 20 }, metadata: { title: '第一卷' } },
    rawBookMeta: {},
  }, []);

  const bookCta = pageContent.querySelector('.detail-cta');
  assert.ok(bookCta);
  const bookButtons = bookCta.querySelectorAll('.btn');
  assert.ok(bookButtons.length >= 5, 'expected read, prev, next, readlist, mark-read, and action-menu trigger');
  for (const btn of bookButtons) {
    assert.equal(btn.classList.contains('btn-lg'), false, `book .detail-cta button ${btn.id || btn.textContent} must not use btn-lg`);
    assert.equal(btn.classList.contains('btn-sm'), false, `book .detail-cta button ${btn.id || btn.textContent} must not use btn-sm`);
    assert.equal(btn.classList.contains('btn-danger'), false, 'book .detail-cta must not use btn-danger');
  }
  assert.equal(bookCta.querySelectorAll('.btn-primary').length, 1, 'book .detail-cta must have exactly 1 primary button');
});

test('v3.6.0 create-library modal replaces permanent form, places sole primary CTA in batch bar and empty state, and jumps scrape to jobs', async () => {
  const { doc, makeContainer } = createFakeDOM();
  const body = makeContainer('admin-tab-body');
  const modalBody = makeContainer('modal-body');
  const modalFoot = makeContainer('modal-foot');
  const actionMenuSlice = extractSlice('  // --- Action Menus ---', '  // --- Navigation ---');
  const cryptSectionSlice = extractSlice('  function renderLibraryCryptSectionHTML(', '  function openWebDAVModal(');
  const libSlice = extractSlice('  async function renderAdminLibraries(', '  async function browse115Drawer(');

  let currentLibs = [];
  let modalClosed = 0;
  const requests = [];
  const navigated = [];

  const ctx = vm.createContext({
    document: doc,
    navigator: { userAgent: 'Mozilla/5.0' },
    CSS: { escape: (v) => String(v) },
    WEEKDAY_NAMES: ['周日', '周一', '周二', '周三', '周四', '周五', '周六'],
    state: { auth: { userId: 'u-admin', isAdmin: true }, libraries: [], extMetaBatchSubmitting: false },
    esc: (v) => String(v ?? '').replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;').replace(/"/g, '&quot;').replace(/'/g, '&#39;'),
    fmtBytes: (n) => `${Number(n || 0)} B`,
    fmtTime: (t) => String(t || '—'),
    providerLabel: (p) => p || 'local',
    formatScheduleSummary: () => '',
    toast: () => {},
    confirmModal: async () => true,
    openModal: (opts) => {
      modalBody.innerHTML = opts.bodyHTML || '';
      modalFoot.innerHTML = opts.footHTML || '';
      if (opts.onMount) opts.onMount(modalBody);
    },
    closeModal: () => {
      modalClosed += 1;
      modalBody.innerHTML = '';
      modalFoot.innerHTML = '';
    },
    navigate: (p) => navigated.push(p),
    browse115Drawer: () => {},
    browseLocalDrawer: () => {},
    browseWebDAVDrawer: () => {},
    api: async (url, opts = {}) => {
      requests.push([url, opts.method || 'GET', opts.body ? JSON.parse(JSON.stringify(opts.body)) : null]);
      if (url === '/admin/api/libraries' && !opts.method) return currentLibs;
      if (url === '/admin/api/webdav-accounts') return [];
      if (url === '/admin/api/gdrive-accounts') return [];
      if (url === '/admin/api/schedules') return { timezone: 'Asia/Shanghai', schedules: {} };
      return {};
    },
  });
  vm.runInContext(actionMenuSlice + '\n' + chainHelper + '\n' + cryptSectionSlice + '\n' + libSlice, ctx);

  // 1. 0-library empty state shows primary "+ 新增书库" button and no permanent inline form
  await ctx.renderAdminLibraries(body);
  assert.equal(doc.getElementById('nl-create-btn'), null);
  assert.deepEqual(
    body.querySelectorAll('button').map((b) => b.textContent.trim()),
    ['+ 新增书库'],
    '0-library empty state must only render the modal trigger button, no inline create form',
  );
  assert.equal(body.querySelectorAll('form, select').length, 0);
  const emptyCreateBtn = doc.getElementById('lib-create-open-btn');
  assert.ok(emptyCreateBtn);
  assert.equal(emptyCreateBtn.textContent, '+ 新增书库');
  assert.equal(emptyCreateBtn.classList.contains('btn-primary'), true);

  // Opening modal mounts create form, submitting closes modal and reloads list
  emptyCreateBtn.onclick();
  assert.ok(doc.getElementById('nl-provider'));
  doc.getElementById('nl-provider').value = 'local';
  doc.getElementById('nl-provider').onchange();
  doc.getElementById('nl-name').value = '本地漫画库';
  doc.getElementById('nl-local-path').value = '/comics';
  currentLibs = [
    { id: 'lib-1', name: '本地漫画库', providerType: 'local', rootPath: '/comics', enabled: true, seriesCount: 5, bookCount: 12, comicBytes: 512 },
  ];
  await doc.getElementById('nl-create-btn').onclick();
  await new Promise((r) => setTimeout(r, 0));
  assert.equal(modalClosed, 1, 'modal must close automatically after creating library');
  assert.ok(requests.some(([u, m]) => u === '/admin/api/libraries' && m === 'POST'));

  // 2. Non-empty library list: batch bar has primary Sweep + "+ 新增书库", standalone actions tucked into dropdown, cards have primary Sweep and zero danger/bgm buttons
  const batchBar = body.querySelector('.lib-batch-bar');
  assert.ok(batchBar);
  assert.deepEqual(
    batchBar.querySelectorAll('.btn-primary').map((btn) => btn.id),
    ['lib-batch-sweep', 'lib-create-open-btn'],
  );
  const batchActions = batchBar.querySelector('.series-books-batch-actions');
  assert.ok(batchActions);
  const scrapeButtons = batchActions.querySelectorAll('button[data-lib-batch-scrape]');
  assert.deepEqual(scrapeButtons.map((button) => button.getAttribute('data-lib-batch-scrape')), ['incremental', 'retry_unmatched', 'force']);
  assert.equal(batchActions.children.at(-1).id, 'lib-create-open-btn');
  assert.equal(doc.getElementById('lib-batch-scan').classList.contains('btn-primary'), false);
  assert.equal(scrapeButtons[1].classList.contains('btn-bgm'), false);
  const libCard = body.querySelector('.lib-card');
  assert.ok(libCard);
  assert.equal(libCard.querySelectorAll('.btn-primary').length, 1);
  assert.equal(libCard.querySelector('.btn-primary').getAttribute('data-lib-sweep'), 'lib-1');
  assert.equal(libCard.querySelectorAll('.btn-danger').length, 0);
  assert.equal(libCard.querySelectorAll('.btn-bgm').length, 0);

  // Batch scrape triggers navigation to /admin?tab=jobs
  const cb = body.querySelector('input[data-lib-select="lib-1"]');
  cb.checked = true;
  cb.onchange();
  await scrapeButtons[1].onclick();
  assert.equal(navigated.at(-1), '/admin?tab=jobs&section=scrapes');
});

test('v3.6.0 browse filter bar stays compact and keeps advanced filters collapsed by default even with URL params', async () => {
  const { doc, makeContainer } = createFakeDOM();
  const pageContent = makeContainer('page-content');
  const chipsSlice = extractSlice('  // Human-readable summaries for the currently applied shelf filters.', '  // --- Setup & Login Views ---');
  const libsSlice = extractSlice('  async function renderLibraries(', '  async function openBatchAppendReadlistsModal(');

  const navigated = [];
  const ctx = vm.createContext({
    document: doc,
    location: { pathname: '/libraries', search: '?tag=%E7%A7%91%E5%B9%BB&author=%E6%B5%A6%E6%B3%BD%E7%9B%B4%E6%A0%91', origin: 'http://127.0.0.1:25600' },
    history: { replaceState: () => {} },
    localStorage: { getItem: () => '0', setItem: () => {} },
    URLSearchParams,
    routeSeq: 1,
    state: {
      auth: { userId: 'u1', isAdmin: false },
      libraries: [],
      coverVer: 1,
    },
    esc: (v) => String(v ?? '').replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;').replace(/"/g, '&quot;'),
    providerLabel: (p) => p || 'local',
    displayPref: (k) => (k === 'shelfInfiniteScroll' ? false : 30),
    mergedWorks: () => false,
    teardownShelfObserver: () => {},
    posterSkeletonHTML: () => '',
    seriesCardHTML: (item) => `<div class="poster-card">${item.name}</div>`,
    renderShell: (_nav, html) => { pageContent.innerHTML = html; },
    navigate: (p) => navigated.push(p),
    api: async (url) => {
      if (url === '/api/v1/libraries') return [{ id: 'lib-1', name: '主库', providerType: 'local' }];
      if (url.startsWith('/api/v1/series')) return { content: [{ id: 's1', name: '20世纪少年' }], totalElements: 1, totalPages: 1 };
      return [];
    },
  });
  vm.runInContext(chipsSlice + '\n' + gridHelpers + '\n' + libsSlice, ctx);

  await ctx.renderLibraries('');

  // Even with ?tag=科幻&author=浦泽直树, advanced filter panel MUST default to hidden (collapsed)
  const advPanel = doc.getElementById('filter-advanced-panel');
  const advToggle = doc.getElementById('f-adv-toggle');
  assert.ok(advPanel && advToggle);
  assert.equal(advPanel.hidden, true, 'advanced filter panel must stay collapsed by default even with active URL filters');
  assert.equal(advToggle.getAttribute('aria-expanded'), 'false');
  assert.equal(advToggle.textContent, '高级筛选 (2) ▾');
  assert.equal(advToggle.classList.contains('filter-adv-active'), true);

  // Active chips remain visible outside collapsed drawer for 1-click removal
  const chips = doc.getElementById('f-active');
  assert.ok(chips);
  assert.match(pageContent.innerHTML, /标签<strong>科幻<\/strong>/);
  assert.match(pageContent.innerHTML, /作者<strong>浦泽直树<\/strong>/);
  assert.equal(chips.querySelectorAll('[data-filter-clear]').length, 2);

  // Clicking toggle expands and collapses advanced drawer cleanly
  advToggle.onclick();
  assert.equal(advPanel.hidden, false);
  assert.equal(advToggle.getAttribute('aria-expanded'), 'true');
  assert.equal(advToggle.textContent, '高级筛选 (2) ▴');
  advToggle.onclick();
  assert.equal(advPanel.hidden, true);
  assert.equal(advToggle.getAttribute('aria-expanded'), 'false');
  assert.equal(advToggle.textContent, '高级筛选 (2) ▾');

  // Single-row compact controls exist and search box width is constrained in CSS
  assert.ok(doc.getElementById('f-apply').classList.contains('btn-primary'));
  assert.equal(doc.getElementById('f-reset').classList.contains('btn-primary'), false);
  assert.match(cssSource, /\.filter-search-box\s*\{[^}]*max-width:\s*(?:260|270|280|290|296|300)px;/);
});

test('v3.6.0 renderAdminBangumi skips scrape-runs fetches and renderAdminJobs places scrape runs 3rd with single-lib badges only', async () => {
  const { doc, makeContainer } = createFakeDOM();
  const body = makeContainer('admin-tab-body');
  const slice = extractSlice('  // --- Admin Bangumi Scraper Center ---', '  // --- Admin Cache & Settings Tab ---');

  const requestedURLs = [];
  const pollCalls = [];
  let stopPolls = 0;
  const navigated = [];

  const libsFixture = [
    { id: 'lib-wd', name: '云盘漫画', providerType: 'webdav', webdavAccountName: 'NAS-DAV', enabled: true },
    { id: 'lib-local', name: '本地珍藏', providerType: 'local', enabled: true },
  ];
  const bgmRunsFixture = [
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
  const extRunsFixture = {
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

  const coverStorage = new Map();
  const ctx = vm.createContext({
    localStorage: {
      getItem: (key) => coverStorage.get(key) ?? null,
      setItem: (key, value) => coverStorage.set(key, value),
    },
    document: doc,
    location: { origin: 'http://127.0.0.1:25600', pathname: '/admin', search: '?tab=jobs' },
    URLSearchParams,
    state: {
      auth: { authenticated: true, userId: 'u-admin', isAdmin: true },
      adminTab: 'jobs',
      bgmProxyProbeHTML: '',
      bgmAgentIncludeNsfw: false,
      extSourceNames: {},
      extMetaGuideOpen: false,
      extMetaRepoDraft: null,
      extMetaBatchDraft: null,
      extMetaBatchSubmitting: false,
      extMetaExportDraft: null,
    },
    esc: (v) => String(v ?? '').replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;').replace(/"/g, '&quot;'),
    fmtBytes: (n) => `${Number(n || 0)} B`,
    fmtTime: (t) => String(t || '—'),
    providerLabel: (p, wd = '') => (p === 'webdav' && wd ? `WebDAV · ${wd}` : (p === 'local' ? '本地 / SMB' : (p === 'union' ? '联合库' : '115 网盘'))),
    pipelineStageLabel: (s) => String(s || ''),
    renderMaintJobRows: () => '',
    bindMaintCancelButtons: () => {},
    toast: () => {},
    navigate: (p) => navigated.push(p),
    confirmModal: async () => true,
    openModal: () => {},
    closeModal: () => {},
    schedulePoll: (fn, ms) => pollCalls.push({ fn, ms }),
    stopPolling: () => { stopPolls += 1; },
    api: async (url) => {
      requestedURLs.push(url);
      if (url === '/admin/api/bangumi/status') {
        return { totalSeries: 10, matchedCount: 8, pendingCount: 1, unmatchedCount: 1, archive: { ready: true, updating: false } };
      }
      if (url === '/admin/api/libraries') return libsFixture;
      if (url.startsWith('/admin/api/bangumi/tracker')) return {};
      if (url === '/admin/api/metadata/overview') return { repos: [], sources: [], libraryChains: {}, syncs: [] };
      if (url.startsWith('/admin/api/bangumi/runs')) return bgmRunsFixture;
      if (url === '/admin/api/metadata/scrape-runs') return extRunsFixture;
      if (url.startsWith('/admin/api/cover-jobs')) {
        return [{ id: 'cover-job', status: 'success', completedAt: '2026-11-29T12:00:00Z' }];
      }
      return [];
    },
  });
  vm.runInContext(coverURLSource + '\n' + slice, ctx);

  // 1. renderAdminBangumi must NOT fetch /bangumi/runs or /metadata/scrape-runs
  await ctx.renderAdminBangumi(body);
  assert.equal(requestedURLs.some((u) => u.includes('/bangumi/runs') || u.includes('/metadata/scrape-runs')), false);
  assert.equal(doc.getElementById('extmeta-runs-card'), null);
  assert.equal(
    body.querySelectorAll('h3').some((h) => /刮削(?:任务|记录|历史)/.test(h.textContent)),
    false,
    'renderAdminBangumi must not render any scrape runs card under any id',
  );
  assert.doesNotMatch(body.innerHTML, /ext-run-1|bgm-run-1/);
  assert.match(body.innerHTML, /class="stat-grid stat-grid-4"/);

  // 2. renderAdminJobs fetches scrape runs and places them 3rd of 5 cards
  requestedURLs.length = 0;
  await ctx.renderAdminJobs(body);
  assert.ok(requestedURLs.some((u) => u.startsWith('/admin/api/bangumi/runs')));
  assert.ok(requestedURLs.includes('/admin/api/metadata/scrape-runs'));

  const coverVersion = coverStorage.get('fk115_cover_ver_u-admin');
  assert.ok(Number(coverVersion) > 0, 'a completed cover job must persist a new cover version');

  const html = body.innerHTML;
  const order = [
    html.indexOf('id="job-sec-kobo"'),
    html.indexOf('id="job-sec-pipelines"'),
    html.indexOf('id="job-sec-scans"'),
    html.indexOf('id="job-sec-scrapes"'),
    html.indexOf('id="job-sec-covers"'),
    html.indexOf('id="job-sec-maint"'),
  ];
  assert.ok(order.every((pos) => pos >= 0), 'all 6 job cards must render');
  for (let i = 1; i < order.length; i += 1) {
    assert.ok(order[i] > order[i - 1], `card index ${i} must appear after ${i - 1}`);
  }

  const scrapeHTML = html.slice(order[3], order[4]);
  // Single-library runs render storage source badge (both extmeta JSON and legacy bangumi via libMap fallback)
  assert.match(scrapeHTML, /<strong>本地珍藏<\/strong>\s*<span class="badge">本地 \/ SMB<\/span>/);
  assert.match(scrapeHTML, /<strong>云盘漫画<\/strong>\s*<span class="badge">WebDAV · NAS-DAV<\/span>/);
  // Multi-library & all-library runs do NOT attach a single-source badge
  assert.match(scrapeHTML, /<td><strong>云盘漫画、本地珍藏<\/strong><\/td>/);
  assert.match(scrapeHTML, /<td><strong>全部未隐藏书库<\/strong><\/td>/);
  // Active scrape run schedules 2400ms live poll
  assert.equal(pollCalls.length, 1);
  assert.equal(pollCalls[0].ms, 2400);

  await ctx.renderAdminJobs(body);
  assert.equal(coverStorage.get('fk115_cover_ver_u-admin'), coverVersion);

  // Idle jobs call stopPolling
  const stopsBefore = stopPolls;
  ctx.paintAdminJobs(body, [], [], [], [], [], [], libsFixture);
  assert.ok(stopPolls > stopsBefore);
});

test('v3.6.0 CSS additions use theme CSS variables without hardcoded color literals and support 4-col stats & wrapping chain badges', () => {
  assert.match(cssSource, /\.stat-grid-4\s*\{\s*grid-template-columns:\s*repeat\(4,\s*minmax\(0,\s*1fr\)\);/);
  assert.match(cssSource, /\.extmeta-chain-badges\s*\{[^}]*flex-wrap:\s*wrap;/);
  assert.match(cssSource, /\.lib-batch-row\s*\{[^}]*justify-content:\s*space-between;/);
  assert.match(cssSource, /\.lib-batch-bar \.series-books-batch-actions\s*\{[^}]*flex:\s*1 1 100%;/);
  assert.match(cssSource, /\.lib-create-trigger\s*\{[^}]*margin-left:\s*0;/);
  assert.match(cssSource, /@media \(min-width: 769px\)\s*\{\s*\.lib-create-trigger\s*\{[^}]*margin-left:\s*auto;/);

  const v36RulePatterns = [
    /\.filter-adv-toggle(?:\.filter-adv-active)?\s*\{[^}]*\}/g,
    /\.filter-advanced\s*\{[^}]*\}/g,
    /\.lib-batch-row\s*\{[^}]*\}/g,
    /\.lib-batch-bar \.series-books-batch-actions(?: \.btn-sm)?\s*\{[^}]*\}/g,
    /\.lib-create-trigger\s*\{[^}]*\}/g,
    /\.extmeta-chain-badges\s*\{[^}]*\}/g,
    /\.poster-badge-bottom-left\s*\{[^}]*\}/g,
    /\.detail-summary-source\s*\{[^}]*\}/g,
    /\.oneshot-encrypt-notice\s*\{[^}]*\}/g,
    /\.oneshot-meta-group(?:-head|-hint)?\s*\{[^}]*\}/g,
    /\.chip-book-agg(?::hover)?\s*\{[^}]*\}/g,
  ];
  for (const re of v36RulePatterns) {
    const matches = [...cssSource.matchAll(re)];
    assert.ok(matches.length > 0, `expected CSS rule matching ${re}`);
    for (const m of matches) {
      assert.doesNotMatch(m[0], /#[0-9a-f]{3,8}\b|\b(?:rgba?|hsla?)\(/i, `hardcoded color forbidden in ${m[0]}`);
    }
  }
});

test('v3.6.0 #7A series detail renders first-volume summary fallback with source number and deduplicated book-aggregated tags', () => {
  const { doc, makeContainer } = createFakeDOM();
  const pageContent = makeContainer('page-content');
  const actionMenuSlice = extractSlice('  // --- Action Menus ---', '  // --- Navigation ---');
  const seriesSlice = extractSlice('  function paintSeriesDetail(', '  function openBangumiMatchModal(');

  const ctx = vm.createContext({
    document: doc,
    location: { pathname: '/series/s-agg', search: '', origin: 'http://127.0.0.1:25600' },
    routeSeq: 1,
    state: {
      auth: { authenticated: true, userId: 'u-reader', isAdmin: false },
      coverVer: 1,
      libraries: [],
      seriesBooks: null,
      extSourceNames: {},
    },
    SERIES_BOOKS_BATCH_SIZE: 60,
    esc: (v) => String(v ?? '').replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;').replace(/"/g, '&quot;'),
    fmtBytes: (n) => `${Number(n || 0)} B`,
    providerLabel: (p) => p || 'local',
    bookCoverSourceLabel: () => '自动',
    renderSeriesTrackerBadge: () => '',
    isAdminUser: () => false,
    currentUserId: () => 'u-reader',
    isSeriesPath: () => true,
    resolveSeriesBooksViewMode: () => 'list',
    disconnectBookCoverObserver: () => {},
    bindSeriesBookCovers: () => {},
    pickStartBook: (books) => books[0] ? { book: books[0], page: 1, prefix: '开始阅读', middle: '', suffix: '', fullLabel: '开始阅读' } : null,
    loadSeriesVersions: () => {},
    loadSeriesCollectionsBar: () => {},
    openAddSeriesToCollectionModal: () => {},
    confirmModal: async () => true,
    toast: () => {},
    api: async () => ({}),
    renderSeriesDetail: () => {},
  });
  vm.runInContext(coverURLSource + '\n' + actionMenuSlice + '\n' + gridHelpers + '\n' + seriesBatchHelper + '\n' + seriesSlice, ctx);

  // 1. Series summary present -> no fallback note; book tags merged & deduplicated case-insensitively
  ctx.paintSeriesDetail('s-agg', {
    series: {
      id: 's-agg',
      oneshot: false,
      booksCount: 2,
      booksReadCount: 0,
      booksInProgressCount: 0,
      metadata: { title: '系列作品', summary: '系列自身简介', tags: ['科幻', 'Both'] },
      booksMetadata: { summary: '首卷简介', summaryNumber: '01A', tags: ['both', '卷级专属', '悬疑'] },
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
  }, []);

  assert.equal(doc.getElementById('series-summary-fallback'), null);
  assert.match(pageContent.innerHTML, /系列自身简介/);
  assert.doesNotMatch(pageContent.innerHTML, /简介来自第/);

  const tagsGroup = doc.getElementById('series-tags-group');
  assert.ok(tagsGroup);
  const allTagLinks = tagsGroup.querySelectorAll('a.chip');
  assert.equal(allTagLinks.length, 4, 'duplicate "both" must be deduplicated against series tag "Both"');
  const aggTagLinks = tagsGroup.querySelectorAll('a.chip-book-agg');
  assert.equal(aggTagLinks.length, 2, 'only book-exclusive tags should carry .chip-book-agg');
  assert.equal(aggTagLinks[0].getAttribute('title'), '聚合自分卷标签');
  assert.equal(aggTagLinks[0].getAttribute('href'), `/libraries?tag=${encodeURIComponent('卷级专属')}`);
  assert.equal(aggTagLinks[1].getAttribute('href'), `/libraries?tag=${encodeURIComponent('悬疑')}`);

  // 2. Series summary empty -> falls back to booksMetadata.summary with source volume label
  ctx.paintSeriesDetail('s-agg', {
    series: {
      id: 's-agg',
      oneshot: false,
      booksCount: 2,
      booksReadCount: 0,
      booksInProgressCount: 0,
      metadata: { title: '系列作品', summary: '', tags: [] },
      booksMetadata: { summary: '来自首卷的剧情简介', summaryNumber: '01A', tags: ['仅分卷标签'] },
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
  }, []);

  const fallbackWrap = doc.getElementById('series-summary-fallback');
  assert.ok(fallbackWrap, 'must render fallback summary container when series summary is empty');
  assert.match(fallbackWrap.textContent, /来自首卷的剧情简介/);
  assert.match(fallbackWrap.textContent, /简介来自第 01A 卷/);
  const bookOnlyTag = doc.getElementById('series-tags-group').querySelector('a.chip-book-agg');
  assert.ok(bookOnlyTag);
  assert.equal(bookOnlyTag.getAttribute('href'), `/libraries?tag=${encodeURIComponent('仅分卷标签')}`);
});

  // Make test async so renderCollectionDetail can be awaited
test('v3.6.0 #7B one-shot poster cards keep badge + subtitle even with origDiff and bypass merged versions URL', async () => {
  const { doc, makeContainer } = createFakeDOM();
  const box = makeContainer('cards-box');
  const cardSlice = extractSlice('  const mergedWorks =', '  function posterSkeletonHTML(');
  let mergeVal = '1';

  const ctx = vm.createContext({
    localStorage: { getItem: (k) => (k === 'fk115_merge_bangumi' ? mergeVal : null) },
    state: { coverVer: 7 },
    esc: (v) => String(v ?? '').replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;').replace(/"/g, '&quot;'),
    ...createHtmlHelpers(),
    librarySourceText: () => '本地单篇库 · 本地 / SMB',
  });
  vm.runInContext(coverURLSource + '\n' + cardSlice, ctx);

  box.innerHTML = ctx.seriesCardHTML({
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
  }) + ctx.seriesCardHTML({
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
  });

  const cards = box.querySelectorAll('a.poster-card');
  assert.equal(cards.length, 2);

  // One-shot card: has bottom-left badge, preserves "单篇 · origDiff" subtitle, direct /series/{id} URL even with merge enabled
  const osCard = cards[0];
  assert.equal(osCard.getAttribute('href'), '/series/os-1');
  assert.equal(osCard.getAttribute('data-series-id'), 'os-1');
  assert.equal(osCard.getAttribute('data-oneshot'), '1');
  assert.equal(osCard.querySelector('.poster-badge-bottom-left').textContent, '单篇');
  assert.equal(osCard.querySelector('.poster-badge-top-left').textContent, '★ 8.8');
  assert.equal(osCard.querySelector('.poster-badge-top-right').textContent, '1');
  assert.equal(osCard.querySelector('.poster-sub').textContent, '单篇 · [藤本树] Look Back.cbz');

  // Multi-volume series card: no oneshot badge, keeps ?versions=1 under merge mode
  const multiCard = cards[1];
  assert.equal(multiCard.getAttribute('href'), '/series/ser-2?versions=1');
  assert.equal(multiCard.querySelector('.poster-badge-bottom-left'), null);
  assert.equal(multiCard.querySelector('.poster-sub').textContent, '[藤本树] Chainsaw Man');

  // Collection detail also renders bottom-left one-shot badge and preserves "单篇 · origDiff"
  const colSlice = extractSlice('  async function renderCollectionDetail(', '  async function renderReadLists(');
  const colPage = makeContainer('page-content');
  const colCtx = vm.createContext({
    document: doc,
    routeSeq: 1,
    state: { coverVer: 7, libraries: [] },
    esc: (v) => String(v ?? '').replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;').replace(/"/g, '&quot;'),
    librarySourceText: () => '',
    ensureLibrariesLoaded: async () => {},
    renderShell: (_nav, html) => { colPage.innerHTML = html; },
    openCollectionFormModal: () => {},
    confirmModal: async () => true,
    toast: () => {},
    navigate: () => {},
    api: async (url) => {
      if (url === '/api/v1/collections/c1') return { id: 'c1', name: '短篇收藏', ordered: false };
      if (url === '/api/v1/collections/c1/series?unpaged=true') {
        return {
          content: [{
            id: 'os-1',
            name: '[藤本树] Look Back.cbz',
            oneshot: true,
            booksCount: 1,
            booksUnreadCount: 1,
            booksReadCount: 0,
            metadata: { title: '蓦然回首' },
          }],
        };
      }
      return {};
    },
  });
  const koboControls = extractSlice('  function koboListControls(', '  function friendlyUALabel(');
  vm.runInContext([coverURLSource, koboControls, colSlice].join('\n'), colCtx);
  await colCtx.renderCollectionDetail('c1');
  const colCard = colPage.querySelector('[data-series-id="os-1"]');
  assert.ok(colCard);
  assert.equal(colCard.querySelector('.poster-badge-bottom-left').textContent, '单篇');
  assert.equal(colCard.querySelector('.poster-sub').textContent, '单篇 · [藤本树] Look Back.cbz');
});

test('v3.6.0 #7B one-shot integrated /series/{id} view hides volume list, honors union active flag, unlocks encrypted archive, and saves atomic grouped metadata', async () => {
  const { doc, makeContainer } = createFakeDOM();
  const pageContent = makeContainer('page-content');
  const modalBody = makeContainer('modal-body');
  const modalFoot = makeContainer('modal-foot');

  const actionMenuSlice = extractSlice('  // --- Action Menus ---', '  // --- Navigation ---');
  const seriesSlice = extractSlice('  // --- Series Detail View (/series/:id) ---', '  // --- Book Detail View (/book/:id & /books/:id) ---');
  const bookSlice = extractSlice('  // --- Book Detail View (/book/:id & /books/:id) ---', '  // --- Admin Console (/admin) ---');

  const requests = [];
  const toasts = [];
  let modalClosed = 0;

  const ctx = vm.createContext({
    document: doc,
    URLSearchParams,
    location: { pathname: '/series/s-os', search: '', origin: 'http://127.0.0.1:25600' },
    window: { scrollX: 0, scrollY: 0, scrollTo: () => {} },
    routeSeq: 1,
    state: {
      auth: { authenticated: true, userId: 'u-admin', isAdmin: true, showNsfw: true },
      coverVer: 1,
      libraries: [],
      seriesBooks: null,
      seriesBooksViewOverride: { seriesId: '', mode: '' },
      extSourceNames: {},
      taxonomies: { loaded: true },
    },
    esc: (v) => String(v ?? '').replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;').replace(/"/g, '&quot;').replace(/'/g, '&#39;'),
    fmtBytes: (n) => `${Number(n || 0)} B`,
    fmtTime: (t) => String(t || '—'),
    providerLabel: (p) => (p === 'union' ? '联合库' : '本地 / SMB'),
    renderSeriesTrackerBadge: () => '',
    isAdminUser: () => Boolean(ctx.state.auth.isAdmin),
    displayPref: () => 'list',
    loadSeriesVersions: () => {},
    loadSeriesCollectionsBar: () => {},
    loadBookReadListsBar: () => {},
    openAddSeriesToCollectionModal: () => {},
    openAddBookToReadListModal: () => {},
    confirmModal: async () => true,
    openModal: (opts) => {
      modalBody.innerHTML = opts.bodyHTML || '';
      modalFoot.innerHTML = opts.footHTML || '';
      if (opts.onMount) opts.onMount(modalBody);
    },
    closeModal: () => {
      modalClosed += 1;
      modalBody.innerHTML = '';
      modalFoot.innerHTML = '';
    },
    renderShell: (_nav, html) => { pageContent.innerHTML = html; },
    schedulePoll: () => {},
    stopPolling: () => {},
    toast: (msg, kind = 'ok') => toasts.push({ msg, kind }),
    navigate: () => {},
    api: async (url, opts = {}) => {
      requests.push({ url, method: (opts.method || 'GET').toUpperCase(), body: opts.body ? JSON.parse(JSON.stringify(opts.body)) : null });
      if (url === '/admin/api/books/b-os/unlock') return { ok: true, bookId: 'b-os', pageCount: 42 };
      if (url === '/admin/api/books/b-os/comicinfo/refresh') return { status: 'parsed' };
      if (url.split('?')[0] === '/admin/api/series/s-os/detail') return oneShotDetailFixture;
      if (url.startsWith('/admin/api/maintenance-jobs')) return [];
      return {};
    },
  });
  vm.runInContext(coverURLSource + '\n' + actionMenuSlice + '\n' + gridHelpers + '\n' + seriesSlice + '\n' + bookSlice, ctx);

  const oneShotDetailFixture = {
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
    books: [{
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
    }],
    bookExtras: {},
    oneShotBookDetail: {
      book: {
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
      },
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

  ctx.paintSeriesDetail('s-os', oneShotDetailFixture, []);

  // 1. Volume list card MUST be hidden
  assert.equal(doc.getElementById('series-books-section'), null, 'redundant 1-book volume list must be hidden in one-shot view');
  assert.equal(pageContent.querySelectorAll('[data-book-row]').length, 0);
  assert.equal(
    pageContent.querySelectorAll('h2, h3').some((h) => /分卷列表|单册列表/.test(h.textContent)),
    false,
    'one-shot view must not render any volume list heading regardless of section id',
  );

  // 2. Book core facts, independent Bgm/Ext badges, encrypted notice & union active layer rendered cleanly
  const facts = doc.getElementById('oneshot-book-facts');
  assert.ok(facts);
  assert.match(pageContent.innerHTML, /<div class="book-meta-fact-val">CBZ /);
  assert.match(facts.textContent, /application\/zip/);
  assert.match(facts.textContent, /42 页/);
  assert.match(facts.textContent, /18 MB/);
  assert.match(facts.textContent, /S-1/);
  assert.match(facts.textContent, /2024-05-01/);
  assert.match(facts.textContent, /978-4-08-882822-0/);
  assert.match(pageContent.innerHTML, /单卷 Bangumi #901 ↗/);
  assert.match(pageContent.innerHTML, /单卷扩展源：扩展图库 #entry-7/);
  assert.match(pageContent.innerHTML, /加密归档 · 未解锁/);
  assert.ok(doc.getElementById('oneshot-encrypt-notice'));

  // Union sources: active:true -> 生效层 #1, active:false -> 备用层 #2
  const unionBox = doc.getElementById('oneshot-union-sources');
  assert.ok(unionBox);
  const unionBadges = unionBox.querySelectorAll('.badge');
  assert.equal(unionBadges[0].textContent, '生效层 #1');
  assert.equal(unionBadges[0].classList.contains('badge-success'), true);
  assert.equal(unionBadges[1].textContent, '备用层 #2');
  assert.equal(unionBadges[1].classList.contains('badge-success'), false);

  // 3. CTA obeys Wave 1 #5 button audit (uniform 36px .btn, exactly 1 .btn-primary, zero btn-danger/btn-bgm)
  const cta = pageContent.querySelector('.detail-cta');
  const ctaBtns = cta.querySelectorAll('.btn');
  assert.equal(cta.querySelectorAll('.btn-primary').length, 1);
  for (const btn of ctaBtns) {
    assert.equal(btn.classList.contains('btn-sm'), false);
    assert.equal(btn.classList.contains('btn-lg'), false);
    assert.equal(btn.classList.contains('btn-danger'), false);
    assert.equal(btn.classList.contains('btn-bgm'), false);
  }
  assert.match(cta.querySelector('[data-oneshot-read-link]').textContent, /继续阅读（第 12 页）/);

  // 4. Encrypted archive unlock modal posts exact password (preserving whitespace) to /admin/api/books/{id}/unlock
  const unlockBtn = doc.getElementById('btn-oneshot-unlock-archive');
  assert.ok(unlockBtn);
  unlockBtn.onclick();
  assert.ok(doc.getElementById('unlock-archive-password'));
  doc.getElementById('unlock-archive-password').value = 'secret pass ';
  await doc.getElementById('unlock-archive-submit').onclick();
  await new Promise((r) => setTimeout(r, 0));
  const unlockReq = requests.find((r) => r.url === '/admin/api/books/b-os/unlock' && r.method === 'POST');
  assert.ok(unlockReq);
  assert.deepEqual(unlockReq.body, { password: 'secret pass ' });

  // 5. Admin management menu exposes single-book actions (ComicInfo, index rebuild, cover, book Bgm, toggle)
  assert.ok(doc.getElementById('btn-oneshot-bind-bangumi'));
  assert.ok(doc.getElementById('btn-oneshot-manage-cover'));
  assert.ok(doc.getElementById('btn-oneshot-refresh-comicinfo'));
  assert.ok(doc.getElementById('btn-oneshot-rebuild-index'));
  assert.match(doc.getElementById('series-oneshot-toggle').textContent, /已开启/);

  await doc.getElementById('btn-oneshot-refresh-comicinfo').onclick();
  await new Promise((r) => setTimeout(r, 0));
  assert.ok(requests.some((r) => r.url === '/admin/api/books/b-os/comicinfo/refresh' && r.method === 'POST'));
  await doc.getElementById('btn-oneshot-rebuild-index').onclick();
  await new Promise((r) => setTimeout(r, 0));
  const idxReq = requests.find((r) => r.url === '/admin/api/maintenance-jobs' && r.method === 'POST');
  assert.deepEqual(idxReq.body, { operation: 'series_index', seriesId: 's-os', force: true });

  // 6. Atomic grouped metadata edit modal (4A) submits single PATCH /admin/api/series/{id}/oneshot-metadata
  doc.getElementById('btn-edit-meta').onclick();
  assert.ok(doc.getElementById('os-meta-group-series'));
  assert.ok(doc.getElementById('os-meta-group-book'));
  const oneShotDirection = doc.getElementById('em-dir');
  assert.deepEqual(oneShotDirection.children.map((option) => option.value), ['', 'RIGHT_TO_LEFT', 'LEFT_TO_RIGHT', 'WEBTOON', 'VERTICAL']);
  assert.equal(oneShotDirection.value, 'RIGHT_TO_LEFT');
  oneShotDirection.value = '';
  // Book authors field must stay empty (from rawBookMeta.authors=[]), NOT copy inherited series author "藤本树"
  assert.equal(doc.getElementById('bm-edit-authors').value, '');
  // Modify fields in both groups while keeping untouched locked series title out of patch
  doc.getElementById('em-sum').value = '新作品简介';
  doc.getElementById('em-sum-lock').checked = true;
  doc.getElementById('bm-edit-summary').value = '新单卷简介';
  doc.getElementById('bm-edit-number').value = 'OS-2';
  doc.getElementById('bm-edit-tags').value = '新卷标\n精装';
  doc.getElementById('bm-edit-summary-lock').checked = true;
  doc.getElementById('bm-edit-clear-numberSort').checked = true;
  await doc.getElementById('em-save').onclick();

  const atomicReq = requests.find((r) => r.url === '/admin/api/series/s-os/oneshot-metadata' && r.method === 'PATCH');
  assert.ok(atomicReq, 'must submit atomic PATCH to /admin/api/series/{id}/oneshot-metadata');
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

  // 7. Scoped reader with only fallback layer (active:false) must NOT label it 生效层
  ctx.state.auth.isAdmin = false;
  const scopedDetail = JSON.parse(JSON.stringify(oneShotDetailFixture));
  scopedDetail.oneShotBookDetail.unionSources = [
    { sourceLibraryName: '备用层', providerType: 'local', sourceSize: 18000000, active: false },
  ];
  ctx.paintSeriesDetail('s-os', scopedDetail, []);
  const scopedUnion = doc.getElementById('oneshot-union-sources');
  assert.doesNotMatch(scopedUnion.textContent, /生效层/);
  assert.match(scopedUnion.textContent, /备用层 #1/);
  assert.equal(scopedUnion.querySelector('.badge').classList.contains('badge-success'), false);
  // Non-admin reader still gets encrypted archive unlock button
  assert.ok(doc.getElementById('btn-oneshot-unlock-archive'));

  // 8. Disabling oneShotOverride restores regular series volume list seamlessly in-place
  ctx.state.auth.isAdmin = true;
  const toggledOff = JSON.parse(JSON.stringify(oneShotDetailFixture));
  toggledOff.effectiveOneShot = false;
  toggledOff.oneShotOverride = false;
  toggledOff.series.oneshot = false;
  delete toggledOff.oneShotBookDetail;
  ctx.paintSeriesDetail('s-os', toggledOff, []);
  assert.ok(doc.getElementById('series-books-section'), 'disabling one-shot must restore volume list card');
  doc.getElementById('btn-edit-meta').onclick();
  const seriesDirection = doc.getElementById('em-dir');
  assert.deepEqual(seriesDirection.children.map((option) => option.value), ['', 'RIGHT_TO_LEFT', 'LEFT_TO_RIGHT', 'WEBTOON', 'VERTICAL']);
  seriesDirection.value = '';
  await doc.getElementById('em-save').onclick();
  const directionReset = requests.find((r) => r.url === '/api/v1/series/s-os/metadata' && r.method === 'PATCH');
  assert.equal(directionReset.body.readingDirection, '');
  toggledOff.rawMeta.readingDirection = '';
  ctx.openMetadataEditModal('s-os', toggledOff);
  const reopenedDirection = doc.getElementById('em-dir');
  assert.equal(reopenedDirection.value, '');
  assert.equal(reopenedDirection.children[0].textContent, '未指定（沿用阅读器默认）');

  // 9. /book/{id} deep-link remains intact and links back to "返回作品" for one-shots
  ctx.paintBookDetail('b-os', {
    ...oneShotDetailFixture.oneShotBookDetail,
    seriesId: 's-os',
    seriesTitle: '蓦然回首',
    libraryName: '联合单篇库',
    providerType: 'union',
  }, []);
  assert.match(pageContent.innerHTML, /← 返回作品：蓦然回首/);
  assert.ok(doc.getElementById('bk-unlock-archive'));
});

test('v3.6.0 #6 mangaalpha:reader-return and __mangaalphaOnReaderReturn silently refresh home, series/oneshot, book, and libraries without resetting scroll', async () => {
  const { doc, makeContainer } = createFakeDOM();
  const pageContent = makeContainer('page-content');
  const cardSlice = extractSlice('  const mergedWorks =', '  function posterSkeletonHTML(');
  const homeSlice = extractSlice('  function renderHome(', '  // --- Libraries Browse View ---');
  const actionMenuSlice = extractSlice('  // --- Action Menus ---', '  // --- Navigation ---');
  const seriesSlice = extractSlice('  // --- Series Detail View (/series/:id) ---', '  function openBangumiMatchModal(');
  const bookSlice = extractSlice('  // --- Book Detail View (/book/:id & /books/:id) ---', '  // --- Admin Console (/admin) ---');
  const returnSlice = extractSlice('  // --- Reader Return Silent Refresh ---', '  // --- Router ---');

  let curPath = '/';
  let curSearch = '';
  let scrollY = 420;
  let scrollCalls = [];
  let renderShellCalls = 0;
  const apiCalls = [];
  const listeners = new Map();

  let homeContinuePage = 12;
  let seriesOneShotPage = 18;
  let bookDetailPage = 24;
  let updatedSeriesDTO = { id: 's1', booksCount: 2, booksReadCount: 2, booksUnreadCount: 0 };

  const ctx = vm.createContext({
    document: doc,
    URLSearchParams,
    CSS: { escape: (s) => String(s) },
    localStorage: { getItem: () => '0', setItem: () => {} },
    location: {
      get pathname() { return curPath; },
      get search() { return curSearch; },
      origin: 'http://127.0.0.1:25600',
    },
    window: {
      get scrollX() { return 0; },
      get scrollY() { return scrollY; },
      scrollTo: (x, y) => { scrollCalls.push([x, y]); scrollY = y; },
      addEventListener: (type, fn) => { listeners.set(type, fn); },
    },
    routeSeq: 1,
    state: {
      auth: { authenticated: true, userId: 'u1', isAdmin: false, showNsfw: false },
      routeSeq: 1,
      coverVer: 1,
      libraries: [],
      seriesBooks: null,
      seriesBooksViewOverride: { seriesId: '', mode: '' },
      extSourceNames: {},
    },
    esc: (v) => String(v ?? '').replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;').replace(/"/g, '&quot;'),
    ...createHtmlHelpers(),
    fmtBytes: (n) => `${Number(n || 0)} B`,
    providerLabel: (p) => p || 'local',
    librarySourceText: () => '',
    renderSeriesTrackerBadge: () => '',
    isAdminUser: () => false,
    displayPref: (k) => (k === 'homeContinueSize' ? 8 : (k === 'shelfInfiniteScroll' ? false : 30)),
    renderShell: (_nav, html) => { renderShellCalls += 1; pageContent.innerHTML = html; },
    loadSeriesVersions: () => {},
    loadSeriesCollectionsBar: () => {},
    loadBookReadListsBar: () => {},
    openAddSeriesToCollectionModal: () => {},
    openAddBookToReadListModal: () => {},
    openMetadataEditModal: () => {},
    openBangumiMatchModal: () => {},
    confirmModal: async () => true,
    toast: () => {},
    navigate: () => {},
    schedulePoll: () => {},
    stopPolling: () => {},
    api: async (url, opts = {}) => {
      apiCalls.push({ url, headers: opts.headers || {} });
      if (url.startsWith('/admin/api/bookshelf/continue-reading')) {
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
      if (url === '/api/v1/series/s1') return updatedSeriesDTO;
      if (url.split('?')[0] === '/admin/api/series/s-os/detail') {
        return {
          series: { id: 's-os', oneshot: true, booksCount: 1, booksReadCount: 0, booksInProgressCount: 1, metadata: { title: '单篇作品' } },
          rawMeta: { coverSource: 'auto', authors: [] },
          effectiveOneShot: true,
          originalName: '单篇作品',
          relativePath: '单篇作品.cbz',
          totalSize: '10 MB',
          library: { id: 'lib-1', name: '主库', providerType: 'local' },
          books: [{ id: 'b-os', name: '单篇作品.cbz', size: '10 MB', media: { pagesCount: 40 }, readProgress: { page: seriesOneShotPage, completed: false } }],
          bookExtras: {},
          oneShotBookDetail: {
            book: { id: 'b-os', name: '单篇作品.cbz', size: '10 MB', media: { pagesCount: 40 }, readProgress: { page: seriesOneShotPage, completed: false } },
            rawBookMeta: {},
            archiveType: 'CBZ',
            relativePath: '单篇作品.cbz',
          },
        };
      }
      if (url === '/admin/api/books/b1/detail') {
        return {
          seriesId: 's1',
          seriesTitle: '测试作品',
          libraryName: '主库',
          providerType: 'local',
          archiveType: 'CBZ',
          relativePath: '测试作品/Vol 1.cbz',
          indexStatus: '40 页',
          downloadSpeed: '10 MB/s',
          book: { id: 'b1', name: 'Vol 1.cbz', size: '10 MB', media: { pagesCount: 40 }, readProgress: { page: bookDetailPage, completed: false } },
          rawBookMeta: {},
        };
      }
      if (url.startsWith('/api/v1/series?')) {
        return { content: [], totalElements: 0, totalPages: 0 };
      }
      return {};
    },
  });
  vm.runInContext([coverURLSource, cardSlice, homeSlice, gridHelpers, actionMenuSlice, seriesSlice, bookSlice, returnSlice].join('\n'), ctx);

  const dispatchReturn = listeners.get('mangaalpha:reader-return');
  assert.equal(typeof dispatchReturn, 'function', 'must register mangaalpha:reader-return listener');
  assert.equal(typeof ctx.window.__mangaalphaOnReaderReturn, 'function', 'must expose window.__mangaalphaOnReaderReturn hook');

  // 0. User mismatch is strictly ignored (zero API calls)
  await ctx.handleReaderReturn({ userId: 'other-user', seriesId: 's1', progress: [{ bookId: 'b1', page: 9, total: 40 }] });
  assert.equal(apiCalls.length, 0);

  // 1. Home (/): silently updates #home-continue + matching poster card, zero renderShell, restores scroll
  curPath = '/';
  scrollY = 420;
  pageContent.innerHTML = `<section id="home-continue"></section><section id="home-updated">${ctx.seriesCardHTML({ id: 's1', name: '测试作品', booksCount: 2, booksReadCount: 0, booksUnreadCount: 2, metadata: { title: '测试作品' } })}</section>`;
  renderShellCalls = 0;
  scrollCalls = [];
  await ctx.handleReaderReturn({ userId: 'u1', seriesId: 's1', bookId: 'b1', page: 12, progress: [{ bookId: 'b1', page: 12, total: 40 }] });
  assert.equal(renderShellCalls, 0);
  assert.match(doc.getElementById('home-continue').innerHTML, /第 12 \/ 40 页/);
  const homeCard = pageContent.querySelector('[data-series-id="s1"]');
  assert.equal(homeCard.querySelector('.poster-badge-top-right'), null, 'unread badge removed when booksUnreadCount becomes 0');
  assert.equal(homeCard.querySelector('.poster-progress-bar').querySelector('span').style.width, '100%');
  assert.deepEqual(scrollCalls.at(-1), [0, 420]);

  // 2. Series / One-shot detail (/series/s-os): silently refreshes CTA & read badge without renderShell and preserves scroll
  curPath = '/series/s-os';
  scrollY = 310;
  renderShellCalls = 0;
  scrollCalls = [];
  seriesOneShotPage = 18;
  await ctx.window.__mangaalphaOnReaderReturn({ userId: 'u1', seriesId: 's-os', bookId: 'b-os', page: 18, progress: [{ bookId: 'b-os', page: 18, total: 40 }] });
  assert.equal(renderShellCalls, 0);
  assert.match(pageContent.querySelector('[data-oneshot-read-link]').textContent, /继续阅读（第 18 页）/);
  assert.match(pageContent.querySelector('[data-oneshot-read-badge]').textContent, /第 18 \/ 40 页/);
  assert.deepEqual(scrollCalls.at(-1), [0, 310]);

  // 3. Book detail (/book/b1): silently refreshes page & badge without renderShell and preserves scroll
  curPath = '/book/b1';
  scrollY = 195;
  renderShellCalls = 0;
  scrollCalls = [];
  bookDetailPage = 24;
  await ctx.handleReaderReturn({ userId: 'u1', seriesId: 's1', bookId: 'b1', page: 24, progress: [{ bookId: 'b1', page: 24, total: 40 }] });
  assert.equal(renderShellCalls, 0);
  assert.match(pageContent.innerHTML, /继续阅读（第 24 页）/);
  assert.match(pageContent.innerHTML, /阅读中 · 第 24 \/ 40 页/);
  assert.deepEqual(scrollCalls.at(-1), [0, 195]);

  // 4. Libraries browse (/libraries): patches card in-place when no read_status filter, refreshes filtered list when read_status active
  curPath = '/libraries';
  curSearch = '';
  scrollY = 640;
  renderShellCalls = 0;
  scrollCalls = [];
  updatedSeriesDTO = { id: 's1', booksCount: 4, booksReadCount: 2, booksUnreadCount: 2 };
  pageContent.innerHTML = `<div id="shelf-count">共 <strong>1</strong> 部作品</div><div id="library-cards">${ctx.seriesCardHTML({ id: 's1', name: '测试作品', booksCount: 4, booksReadCount: 0, booksUnreadCount: 4, metadata: { title: '测试作品' } })}</div>`;
  await ctx.handleReaderReturn({ userId: 'u1', seriesId: 's1', progress: [{ bookId: 'b1', page: 40, total: 40 }] });
  assert.equal(renderShellCalls, 0);
  const libCard = doc.getElementById('library-cards').querySelector('[data-series-id="s1"]');
  assert.equal(libCard.querySelector('.poster-badge-top-right').textContent, '2');
  assert.equal(libCard.querySelector('.poster-progress-bar').querySelector('span').style.width, '50%');
  assert.deepEqual(scrollCalls.at(-1), [0, 640]);

  // With ?read_status=UNREAD -> silently re-fetches filtered list & updates #shelf-count without renderShell
  curSearch = '?read_status=UNREAD';
  scrollY = 200;
  scrollCalls = [];
  await ctx.handleReaderReturn({ userId: 'u1', seriesId: 's1', progress: [{ bookId: 'b1', page: 40, total: 40 }] });
  assert.equal(renderShellCalls, 0);
  assert.equal(doc.getElementById('library-cards').innerHTML, '');
  assert.match(doc.getElementById('shelf-count').innerHTML, /共 <strong>0<\/strong> 部作品/);
  assert.deepEqual(scrollCalls.at(-1), [0, 200]);
});

test('v3.6.0 Review-1 P1-4/P2-1/P1-3: one-shot async callbacks guard route/user switches, NSFW edit uses non-Bangumi notice, and cover modal syncs bangumi series coverSource', async () => {
  const { doc, makeContainer } = createFakeDOM();
  const pageContent = makeContainer('page-content');
  const modalBody = makeContainer('modal-body');
  const modalFoot = makeContainer('modal-foot');

  const actionMenuSlice = extractSlice('  // --- Action Menus ---', '  // --- Navigation ---');
  const seriesSlice = extractSlice('  // --- Series Detail View (/series/:id) ---', '  // --- Book Detail View (/book/:id & /books/:id) ---');
  const bookSlice = extractSlice('  // --- Book Detail View (/book/:id & /books/:id) ---', '  // --- Admin Console (/admin) ---');

  const deferred = new Map();
  const makeDeferred = (key) => {
    let resolve;
    const promise = new Promise((r) => { resolve = r; });
    deferred.set(key, resolve);
    return promise;
  };
  const requests = [];
  const toasts = [];
  const navigated = [];
  let pollCalls = 0;

  const baseDetail = (coverSource = 'bangumi') => ({
    series: { id: 's-os', oneshot: true, booksCount: 1, booksReadCount: 0, booksInProgressCount: 0, metadata: { title: '单篇测试', status: 'ENDED' } },
    rawMeta: { title: '单篇测试', status: 'ENDED', readingDirection: 'RIGHT_TO_LEFT', coverSource, isNsfw: false, authors: [] },
    oneShotOverride: true,
    effectiveOneShot: true,
    canToggleOneShot: true,
    originalName: 'Single',
    relativePath: 'Single.cbz',
    totalSize: '5 MB',
    library: { id: 'lib-1', name: '本地库', providerType: 'local' },
    books: [{ id: 'b-os', name: 'Single.cbz', size: '5 MB', oneshot: true, media: { pagesCount: 20 }, metadata: { title: 'Single.cbz' } }],
    bookExtras: {},
    oneShotBookDetail: {
      book: { id: 'b-os', name: 'Single.cbz', size: '5 MB', oneshot: true, media: { pagesCount: 20 }, metadata: { title: 'Single.cbz' } },
      rawBookMeta: { coverSource: 'auto', authors: [], tags: [], links: [] },
      archiveType: 'CBZ',
      relativePath: 'Single.cbz',
    },
  });

  let detail404 = false;
  let holdRequests = false;
  const ctx = vm.createContext({
    localStorage: { getItem: () => null, setItem: () => {} },
    document: doc,
    URLSearchParams,
    location: { pathname: '/series/s-os', search: '', origin: 'http://127.0.0.1:25600' },
    window: { scrollX: 0, scrollY: 0, scrollTo: () => {} },
    routeSeq: 1,
    state: {
      auth: { authenticated: true, userId: 'u-admin', isAdmin: true, showNsfw: false },
      coverVer: 1,
      libraries: [],
      seriesBooks: null,
      seriesBooksViewOverride: { seriesId: '', mode: '' },
      extSourceNames: {},
      taxonomies: { loaded: true },
    },
    esc: (v) => String(v ?? '').replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;').replace(/"/g, '&quot;').replace(/'/g, '&#39;'),
    fmtBytes: (n) => `${Number(n || 0)} B`,
    fmtTime: (t) => String(t || '—'),
    providerLabel: (p) => p || 'local',
    renderSeriesTrackerBadge: () => '',
    isAdminUser: () => Boolean(ctx.state.auth.isAdmin),
    displayPref: () => 'list',
    loadSeriesVersions: () => {},
    loadSeriesCollectionsBar: () => {},
    loadBookReadListsBar: () => {},
    openAddSeriesToCollectionModal: () => {},
    openAddBookToReadListModal: () => {},
    confirmModal: async () => true,
    openModal: (opts) => {
      modalBody.innerHTML = opts.bodyHTML || '';
      modalFoot.innerHTML = opts.footHTML || '';
      if (opts.onMount) opts.onMount(modalBody);
    },
    closeModal: () => {
      modalBody.innerHTML = '';
      modalFoot.innerHTML = '';
    },
    renderShell: (_nav, html) => { pageContent.innerHTML = html; },
    pollSeriesMaint: () => { pollCalls += 1; },
    schedulePoll: () => {},
    stopPolling: () => {},
    toast: (msg, kind = 'ok') => toasts.push({ msg, kind }),
    navigate: (p) => navigated.push(p),
    api: async (url, opts = {}) => {
      requests.push({ url, method: (opts.method || 'GET').toUpperCase(), body: opts.body ? JSON.parse(JSON.stringify(opts.body)) : null });
      if (holdRequests && (url.includes('/comicinfo/refresh') || url === '/admin/api/maintenance-jobs' || url.endsWith('/oneshot'))) {
        return makeDeferred(url);
      }
      if (url.split('?')[0] === '/admin/api/series/s-os/detail') {
        if (detail404) {
          const err = new Error('Series not found');
          err.status = 404;
          err.code = 'NOT_FOUND';
          throw err;
        }
        return baseDetail('auto');
      }
      if (url === '/admin/api/books/b-os/cover' && (opts.method || '').toUpperCase() === 'POST') {
        return { bookId: 'b-os', coverSource: 'auto', hasCustomCover: true, customCoverUrl: opts.body?.url || '', effectiveCoverSource: 'custom', effectiveCoverLabel: '自定义封面' };
      }
      return {};
    },
  });
  vm.runInContext(coverURLSource + '\n' + actionMenuSlice + '\n' + gridHelpers + '\n' + seriesSlice + '\n' + bookSlice, ctx);

  // 1. P1-3 UI: uploading/saving custom book cover on a one-shot with series coverSource='bangumi' switches series coverSource to 'auto'
  ctx.paintSeriesDetail('s-os', baseDetail('bangumi'), []);
  doc.getElementById('btn-oneshot-manage-cover').onclick();
  modalBody.querySelector('button[data-bkc-tab="url"]').onclick();
  doc.getElementById('bkc-url').value = 'https://covers.example.test/custom.jpg';
  await doc.getElementById('bkc-submit').onclick();
  const seriesCoverPatch = requests.find((r) => r.url === '/api/v1/series/s-os/metadata' && r.method === 'PATCH');
  assert.ok(seriesCoverPatch, 'must switch series coverSource from bangumi to auto on one-shot custom cover save');
  assert.deepEqual(seriesCoverPatch.body, { coverSource: 'auto' });
  assert.match(doc.getElementById('series-cover-img').src, /\/api\/v1\/series\/s-os\/thumbnail\?(?:u=[^&]+&)?v=/);

  // 2. P1-4: stale async callbacks after route navigation / user switch must not re-render, poll, or toast
  requests.length = 0;
  toasts.length = 0;
  pollCalls = 0;
  holdRequests = true;
  ctx.routeSeq = 10;
  ctx.state.routeSeq = 10;
  ctx.paintSeriesDetail('s-os', baseDetail('auto'), []);
  const ciPromise = doc.getElementById('btn-oneshot-refresh-comicinfo').onclick();
  const idxPromise = doc.getElementById('btn-oneshot-rebuild-index').onclick();
  const togglePromise = doc.getElementById('series-oneshot-toggle').onclick();
  // Navigate away before slow requests return
  ctx.routeSeq = 11;
  ctx.state.routeSeq = 11;
  deferred.get('/admin/api/books/b-os/comicinfo/refresh')({ status: 'parsed' });
  deferred.get('/admin/api/maintenance-jobs')({});
  deferred.get('/admin/api/series/s-os/oneshot')({});
  await Promise.all([ciPromise, idxPromise, togglePromise]);
  assert.equal(toasts.length, 0, 'stale async responses after navigation must not toast');
  assert.equal(pollCalls, 0, 'stale index rebuild response must not start maintenance polling');
  assert.equal(requests.some((r) => r.url.split('?')[0] === '/admin/api/series/s-os/detail'), false, 'stale responses must not trigger renderSeriesDetail');
  holdRequests = false;

  // 3. P2-1: marking one-shot as NSFW while showNsfw=false must NOT report "已绑定 Bangumi"
  requests.length = 0;
  toasts.length = 0;
  navigated.length = 0;
  ctx.routeSeq = 12;
  ctx.state.routeSeq = 12;
  ctx.state.auth.showNsfw = false;
  detail404 = true;
  ctx.paintSeriesDetail('s-os', baseDetail('auto'), []);
  doc.getElementById('btn-edit-meta').onclick();
  doc.getElementById('em-nsfw').value = 'true';
  await doc.getElementById('em-save').onclick();
  assert.equal(toasts.length, 1, 'should emit a single clear NSFW-hidden notice');
  assert.equal(toasts[0].msg, '元数据已保存。该作品已标记为 NSFW，在当前显示设置下已隐藏。');
  assert.doesNotMatch(toasts[0].msg, /已绑定 Bangumi/);
  assert.equal(navigated.at(-1), '/libraries');
});

test('v3.6.0 Review-1 P2-2: detail silent refresh rejects out-of-order stale responses and libraries browse syncs infinite scroll & empty state', async () => {
  const { doc, makeContainer } = createFakeDOM();
  const pageContent = makeContainer('page-content');
  const cardSlice = extractSlice('  const mergedWorks =', '  function posterSkeletonHTML(');
  const chipsSlice = extractSlice('  // Human-readable summaries for the currently applied shelf filters.', '  // --- Setup & Login Views ---');
  const homeSlice = extractSlice('  function renderHome(', '  // --- Libraries Browse View ---');
  const libsSlice = extractSlice('  async function renderLibraries(', '  async function openBatchAppendReadlistsModal(');
  const actionMenuSlice = extractSlice('  // --- Action Menus ---', '  // --- Navigation ---');
  const seriesSlice = extractSlice('  // --- Series Detail View (/series/:id) ---', '  function openBangumiMatchModal(');
  const bookSlice = extractSlice('  // --- Book Detail View (/book/:id & /books/:id) ---', '  // --- Admin Console (/admin) ---');
  const returnSlice = extractSlice('  // --- Reader Return Silent Refresh ---', '  // --- Router ---');

  let curPath = '/series/s-os';
  let curSearch = '';
  let scrollY = 300;
  let renderShellCalls = 0;
  let infiniteEnabled = true;
  const observers = [];
  const seriesDetailResolvers = [];
  const bookDetailResolvers = [];
  const libraryRequests = [];

  class FakeIO {
    constructor(cb) {
      this.cb = cb;
      this.disconnected = false;
      observers.push(this);
    }
    observe() {}
    unobserve() {}
    disconnect() { this.disconnected = true; }
    trigger() { if (!this.disconnected) this.cb([{ isIntersecting: true }]); }
  }

  let seriesListResponder = () => ({ content: [], totalElements: 0, totalPages: 0 });
  const makeOneShotResp = (page) => ({
    series: { id: 's-os', oneshot: true, booksCount: 1, booksReadCount: 0, booksInProgressCount: 1, metadata: { title: '单篇' } },
    rawMeta: { coverSource: 'auto', authors: [] },
    effectiveOneShot: true,
    originalName: '单篇',
    relativePath: '单篇.cbz',
    totalSize: '5 MB',
    library: { id: 'lib-1', name: '主库', providerType: 'local' },
    books: [{ id: 'b-os', name: '单篇.cbz', size: '5 MB', media: { pagesCount: 40 }, readProgress: { page, completed: false } }],
    bookExtras: {},
    oneShotBookDetail: {
      book: { id: 'b-os', name: '单篇.cbz', size: '5 MB', media: { pagesCount: 40 }, readProgress: { page, completed: false } },
      rawBookMeta: {},
      archiveType: 'CBZ',
      relativePath: '单篇.cbz',
    },
  });
  const makeBookResp = (page) => ({
    seriesId: 's1',
    seriesTitle: '系列',
    libraryName: '主库',
    providerType: 'local',
    archiveType: 'CBZ',
    relativePath: '系列/Vol1.cbz',
    indexStatus: '40 页',
    downloadSpeed: '10 MB/s',
    book: { id: 'b1', name: 'Vol1.cbz', size: '5 MB', media: { pagesCount: 40 }, readProgress: { page, completed: false } },
    rawBookMeta: {},
  });

  const ctx = vm.createContext({
    document: doc,
    URLSearchParams,
    IntersectionObserver: FakeIO,
    CSS: { escape: (s) => String(s) },
    history: { replaceState: () => {} },
    localStorage: { getItem: () => '0', setItem: () => {} },
    location: {
      get pathname() { return curPath; },
      get search() { return curSearch; },
      origin: 'http://127.0.0.1:25600',
    },
    window: {
      get scrollX() { return 0; },
      get scrollY() { return scrollY; },
      innerHeight: 900,
      scrollTo: (_x, y) => { scrollY = y; },
      addEventListener: () => {},
      IntersectionObserver: FakeIO,
    },
    routeSeq: 1,
    state: {
      auth: { authenticated: true, userId: 'u1', isAdmin: false, showNsfw: false },
      routeSeq: 1,
      coverVer: 1,
      libraries: [{ id: 'lib-1', name: '主库', providerType: 'local' }],
      seriesBooks: null,
      seriesBooksViewOverride: { seriesId: '', mode: '' },
      extSourceNames: {},
      shelfObserver: null,
      shelfAbort: null,
    },
    esc: (v) => String(v ?? '').replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;').replace(/"/g, '&quot;'),
    ...createHtmlHelpers(),
    fmtBytes: (n) => `${Number(n || 0)} B`,
    providerLabel: (p) => p || 'local',
    librarySourceText: () => '',
    renderSeriesTrackerBadge: () => '',
    isAdminUser: () => false,
    isAbortError: (err) => Boolean(err && (err.name === 'AbortError' || err.code === 20)),
    teardownShelfObserver: () => {
      if (ctx.state.shelfObserver) { ctx.state.shelfObserver.disconnect(); ctx.state.shelfObserver = null; }
      if (ctx.state.shelfAbort) { ctx.state.shelfAbort.abort(); ctx.state.shelfAbort = null; }
    },
    posterSkeletonHTML: () => '',
    displayPref: (k) => (k === 'shelfInfiniteScroll' ? infiniteEnabled : (k === 'shelfPageSize' ? 2 : 8)),
    renderShell: (_nav, html) => { renderShellCalls += 1; pageContent.innerHTML = html; },
    loadSeriesVersions: () => {},
    loadSeriesCollectionsBar: () => {},
    loadBookReadListsBar: () => {},
    openAddSeriesToCollectionModal: () => {},
    openAddBookToReadListModal: () => {},
    openMetadataEditModal: () => {},
    openBangumiMatchModal: () => {},
    confirmModal: async () => true,
    toast: () => {},
    navigate: () => {},
    schedulePoll: () => {},
    stopPolling: () => {},
    api: async (url) => {
      if (url.split('?')[0] === '/admin/api/series/s-os/detail') {
        return new Promise((resolve) => seriesDetailResolvers.push(resolve));
      }
      if (url === '/admin/api/books/b1/detail') {
        return new Promise((resolve) => bookDetailResolvers.push(resolve));
      }
      if (url === '/api/v1/libraries') return [{ id: 'lib-1', name: '主库', providerType: 'local' }];
      if (url.startsWith('/api/v1/series?')) {
        libraryRequests.push(url);
        return seriesListResponder(url);
      }
      return [];
    },
  });
  vm.runInContext([coverURLSource, cardSlice, chipsSlice, homeSlice, gridHelpers, libsSlice, actionMenuSlice, seriesSlice, bookSlice, returnSlice].join('\n'), ctx);

  // 1. Out-of-order concurrent silent refreshes on /series/:id must NOT let older slow response overwrite newer fast response
  curPath = '/series/s-os';
  const s1 = ctx.handleReaderReturn({ userId: 'u1', seriesId: 's-os', bookId: 'b-os', page: 10, progress: [{ bookId: 'b-os', page: 10, total: 40 }] });
  const s2 = ctx.handleReaderReturn({ userId: 'u1', seriesId: 's-os', bookId: 'b-os', page: 28, progress: [{ bookId: 'b-os', page: 28, total: 40 }] });
  assert.equal(seriesDetailResolvers.length, 2);
  // Newer request resolves FIRST
  seriesDetailResolvers[1](makeOneShotResp(28));
  await s2;
  assert.match(pageContent.querySelector('[data-oneshot-read-link]').textContent, /继续阅读（第 28 页）/);
  // Older request resolves SECOND and MUST be ignored
  seriesDetailResolvers[0](makeOneShotResp(10));
  await s1;
  assert.match(pageContent.querySelector('[data-oneshot-read-link]').textContent, /继续阅读（第 28 页）/);
  assert.match(pageContent.querySelector('[data-oneshot-read-badge]').textContent, /第 28 \/ 40 页/);

  // 2. Same out-of-order protection on /book/:id
  curPath = '/book/b1';
  const b1 = ctx.handleReaderReturn({ userId: 'u1', seriesId: 's1', bookId: 'b1', page: 6 });
  const b2 = ctx.handleReaderReturn({ userId: 'u1', seriesId: 's1', bookId: 'b1', page: 33 });
  assert.equal(bookDetailResolvers.length, 2);
  bookDetailResolvers[1](makeBookResp(33));
  await b2;
  assert.match(pageContent.innerHTML, /继续阅读（第 33 页）/);
  bookDetailResolvers[0](makeBookResp(6));
  await b1;
  assert.match(pageContent.innerHTML, /继续阅读（第 33 页）/);

  // 3. Infinite scroll with ?read_status=UNREAD after loading multiple pages: reader-return refreshes the already loaded range
  curPath = '/libraries';
  curSearch = '?read_status=UNREAD';
  infiniteEnabled = true;
  libraryRequests.length = 0;
  let phase = 'initial';
  seriesListResponder = (url) => {
    const p = new URLSearchParams(url.split('?')[1] || '').get('page');
    if (phase === 'initial') {
      if (p === '0') return { content: [{ id: 's1', name: 'One' }, { id: 's2', name: 'Two' }], totalElements: 4, totalPages: 2 };
      if (p === '1') return { content: [{ id: 's3', name: 'Three' }, { id: 's4', name: 'Four' }], totalElements: 4, totalPages: 2 };
    }
    if (phase === 'after-read') {
      if (p === '0') return { content: [{ id: 's2', name: 'Two' }, { id: 's3', name: 'Three' }], totalElements: 3, totalPages: 2 };
      if (p === '1') return { content: [{ id: 's4', name: 'Four' }], totalElements: 3, totalPages: 2 };
    }
    return { content: [], totalElements: 0, totalPages: 0 };
  };
  await ctx.renderLibraries('');
  assert.equal(observers.length, 1);
  const firstObserver = observers[0];
  // Simulate loading page 1 via infinite scroll
  firstObserver.trigger();
  await new Promise((r) => setTimeout(r, 10));
  assert.equal(doc.getElementById('library-cards').querySelectorAll('[data-series-id]').length, 4);

  // Now return from reader after reading s1 -> silently redraws both loaded pages and removes the work that no longer matches
  phase = 'after-read';
  renderShellCalls = 0;
  libraryRequests.length = 0;
  await ctx.handleReaderReturn({ userId: 'u1', seriesId: 's1', progress: [{ bookId: 'b1', page: 40, total: 40 }] });
  assert.equal(renderShellCalls, 0, 'silent browse redraw must not call renderShell');
  assert.equal(firstObserver.disconnected, true, 'previous infinite scroll observer must be disconnected');
  assert.equal(observers.length, 1, 'all remaining pages are already loaded');
  assert.match(pageContent.innerHTML, /id="shelf-count">共 <strong>3<\/strong> 部作品/);
  assert.deepEqual(libraryRequests.map((url) => new URLSearchParams(url.split('?')[1]).get('page')), ['0', '1']);
  assert.equal(doc.getElementById('library-cards').querySelectorAll('[data-series-id]').length, 3);
  assert.doesNotMatch(doc.getElementById('library-cards').innerHTML, /data-series-id="s1"/);

  // 4. Empty result after reader-return renders proper empty-state box instead of blank grid
  phase = 'empty';
  renderShellCalls = 0;
  await ctx.handleReaderReturn({ userId: 'u1', seriesId: 's2', progress: [{ bookId: 'b2', page: 40, total: 40 }] });
  assert.equal(renderShellCalls, 0);
  assert.equal(doc.getElementById('library-cards'), null, 'empty result must replace poster grid with empty box');
  assert.ok(pageContent.querySelector('.shelf-empty-box'), 'must render .shelf-empty-box empty state');
  assert.ok(doc.getElementById('empty-reset'), 'must render #empty-reset button when filters active');
  assert.match(pageContent.innerHTML, /id="shelf-count">共 <strong>0<\/strong> 部作品/);
});

test('account groups registered devices, browser sessions and API clients with row-specific actions', async () => {
  const { doc, makeContainer } = createFakeDOM();
  const card = makeContainer('devices');
  card.innerHTML = '<div id="acc-devices"></div>';
  const panel = doc.getElementById('acc-devices');
  const calls = [];
  const counts = [];
  const devices = [
    { deviceId: 'device-a', label: '墨水屏', current: true, isEink: true, lastSeenAt: 4 },
    { deviceId: 'device-b', label: '', userAgent: 'Linux Firefox/7', lastSeenAt: 5 },
  ];
  const sessions = [
    { id: 'current', current: true, lastSeenAt: '1970-01-01T00:00:06Z', userAgent: 'Android Chrome/1' },
    { id: 'same-device', deviceId: 'device-a', lastSeenAt: '1970-01-01T00:00:08Z' },
    { id: 'another', deviceId: 'device-a', lastSeenAt: '1970-01-01T00:00:07Z' },
    { id: 'old', lastSeenAt: '1970-01-01T00:00:03Z', userAgent: 'Windows Chrome/1' },
  ];
  const clients = [
    { id: 'cc-1', authKind: 'apikey', label: 'Koharia', apiKeyId: 'ak-1', apiKeyName: '平板 Koharia', apiKeyPrefix: 'fixture', lastPathKind: 'komga', userAgent: 'Koharia/1.2', lastSeenAt: '1970-01-01T00:00:10Z' },
    { id: 'cc-2', authKind: 'basic', label: 'KOReader', lastPathKind: 'opds', lastSeenAt: '1970-01-01T00:00:09Z' },
  ];
  let refreshed = 0;
  const ctx = vm.createContext({
    document: doc, window: {}, state: { auth: { userId: 'reader' } },
    esc: (value) => String(value ?? ''), fmtTime: (value) => String(value),
    confirmModal: async () => true, toast() {},
    renderAccountPage: async () => { refreshed += 1; },
    api: async (url, { method = 'GET', body } = {}) => {
      calls.push([url, method, body && JSON.parse(JSON.stringify(body))]);
      if (url === '/admin/api/me/devices') return devices;
      if (url === '/admin/api/auth/sessions') return sessions;
      if (url === '/admin/api/me/client-connections') return clients;
      if (method === 'PATCH') return { ...clients[0], ...body };
    },
  });
  vm.runInContext(extractSlice('  function friendlyUALabel(', '  function lowBandwidthPolicyLabel('), ctx);
  await ctx.renderAccountDevices(panel, devices[0], () => true, (count) => counts.push(count));
  assert.deepEqual(calls.map(([url]) => url), [
    '/admin/api/me/devices/register', '/admin/api/me/devices', '/admin/api/auth/sessions', '/admin/api/me/client-connections',
  ]);
  assert.deepEqual(counts, [5]);
  const rows = () => panel.querySelectorAll('[data-account-connection]');
  const name = (row) => row.querySelector('strong').textContent;
  assert.deepEqual(rows().map(name), ['墨水屏', 'Koharia', 'KOReader', 'Linux · Firefox', 'Windows · Chrome']);
  assert.match(rows()[0].textContent, /当前设备[\s\S]*?网页 \/ App 登录[\s\S]*?墨水屏模式[\s\S]*?3 个会话[\s\S]*?8000/);
  assert.match(rows()[1].textContent, /🔑 Key：平板 Koharia \(fixture…\)[\s\S]*?Komga/);
  assert.match(rows()[2].textContent, /🔐 账号密码 · OPDS/);
  assert.equal(panel.querySelector('[data-connection-rename-form]'), null);

  rows()[0].querySelector('[data-connection-rename]').onclick();
  assert.equal(panel.querySelectorAll('[data-connection-rename-form]').length, 1);
  rows()[1].querySelector('[data-connection-rename]').onclick();
  const rename = rows()[1].querySelector('[data-connection-rename-form]');
  assert.equal(panel.querySelectorAll('[data-connection-rename-form]').length, 1);
  rename.querySelector('input').value = '已改名';
  await rename.onsubmit({ preventDefault() {} });
  assert.deepEqual(calls.at(-1), ['/admin/api/me/client-connections/cc-1', 'PATCH', { label: '已改名' }]);
  assert.equal(name(rows()[1]), '已改名');
  assert.equal(panel.querySelector('[data-connection-rename-form]'), null);

  await rows()[0].querySelector('[data-connection-offline]').onclick();
  assert.deepEqual(calls.slice(-2).map(([url]) => url), [
    '/admin/api/auth/sessions/same-device', '/admin/api/auth/sessions/another',
  ]);
  assert.equal(rows()[0].querySelector('[data-connection-offline]'), null);
  await rows()[2].querySelector('[data-client-remove]').onclick();
  assert.deepEqual(calls.at(-1).slice(0, 2), ['/admin/api/me/client-connections/cc-2', 'DELETE']);
  assert.equal(rows().length, 4);
  await rows()[1].querySelector('[data-client-revoke]').onclick();
  assert.deepEqual(calls.at(-1).slice(0, 2), ['/admin/api/auth/api-keys/ak-1', 'DELETE']);
  assert.equal(refreshed, 1);
});


// --- Reading History Incremental Load & Compatible Client Lists (from v40-w2b-ui) ---
test('P1-C4: history "load more" incrementally appends new entries while keeping expanded items open', async () => {
  const historySlice = extractSlice('  // --- Reading History Timeline (/history) ---', '  // --- Personal Account Settings Page (/account) ---');

  // Minimal DOM supporting querySelector, querySelectorAll, insertAdjacentHTML, hidden, attributes
  const attrsToMap = (raw) => {
    const map = new Map();
    for (const m of String(raw || '').matchAll(/([a-zA-Z0-9_-]+)(?:="([^"]*)")?/g)) {
      map.set(m[1], m[2] !== undefined ? m[2] : '');
    }
    return map;
  };
  function createHistoryDOM() {
    const byId = new Map();
    const toggles = new Map();
    const childrenLists = new Map();
    const dayLists = new Map();
    let timelineHTML = '';

    const registerSnippet = (html) => {
      for (const m of html.matchAll(/<button\b([^>]*data-hist-toggle="([^"]+)"[^>]*)>([\s\S]*?)<\/button>/g)) {
        const key = m[2];
        const a = attrsToMap(m[1]);
        const btn = {
          textContent: m[3].trim(),
          getAttribute: (k) => (a.has(k) ? a.get(k) : null),
          setAttribute: (k, v) => a.set(k, String(v)),
        };
        toggles.set(key, btn);
      }
      for (const m of html.matchAll(/<div\b([^>]*data-hist-children="([^"]+)"[^>]*)>/g)) {
        const key = m[2];
        const a = attrsToMap(m[1]);
        const list = {
          hasAttribute: (k) => a.has(k),
          setAttribute: (k, v) => a.set(k, String(v)),
          removeAttribute: (k) => a.delete(k),
        };
        childrenLists.set(key, list);
      }
      for (const m of html.matchAll(/<section\b[^>]*data-hist-day="([^"]+)"[^>]*>/g)) {
        const dayKey = m[1];
        if (!dayLists.has(dayKey)) {
          let listHTML = '';
          const dayList = {
            appends: 0,
            insertAdjacentHTML(_pos, chunk) {
              this.appends += 1;
              listHTML += chunk;
              registerSnippet(chunk);
            },
            get html() { return listHTML; },
          };
          dayLists.set(dayKey, {
            list: dayList,
            querySelector: (sel) => (sel === '.history-list' ? dayList : null),
          });
        }
      }
    };

    const timeline = {
      appends: 0,
      insertAdjacentHTML(_pos, chunk) {
        this.appends += 1;
        timelineHTML += chunk;
        registerSnippet(chunk);
      },
      querySelector(sel) {
        const m = sel.match(/^\[data-hist-day="(.+)"\]$/);
        if (m) return dayLists.get(m[1]) || null;
        return null;
      },
      querySelectorAll(sel) {
        if (sel === 'button[data-hist-toggle]' || sel === '[data-hist-toggle]') return Array.from(toggles.values());
        return [];
      },
    };

    let contentInnerWrites = 0;
    const moreBtn = { disabled: false, textContent: '加载更多历史', hidden: false };
    const moreWrap = { removed: false, remove() { this.removed = true; } };
    const heading = { textContent: '' };
    const content = {
      get writes() { return contentInnerWrites; },
      set innerHTML(val) {
        contentInnerWrites += 1;
        timelineHTML = String(val || '');
        toggles.clear();
        childrenLists.clear();
        dayLists.clear();
        registerSnippet(timelineHTML);
      },
      get innerHTML() { return timelineHTML; },
      querySelector(sel) {
        if (sel === '.history-timeline') return timeline;
        const cm = sel.match(/^\[data-hist-children="(.+)"\]$/);
        if (cm) return childrenLists.get(cm[1]) || null;
        const bm = sel.match(/^button\[data-hist-toggle="(.+)"\]$/);
        if (bm) return toggles.get(bm[1]) || null;
        return null;
      },
      querySelectorAll(sel) {
        if (sel === 'button[data-hist-toggle]' || sel === '[data-hist-toggle]') return Array.from(toggles.values());
        return [];
      },
    };
    byId.set('page-content', content);
    byId.set('history-filter-form', {});
    byId.set('history-search-input', { value: '' });
    byId.set('btn-history-refresh', {});
    byId.set('history-merge-bgm', {});
    byId.set('btn-history-more', moreBtn);
    byId.set('history-more-wrap', moreWrap);
    byId.set('history-heading', heading);

    return { byId, content, timeline, toggles, childrenLists, dayLists, moreBtn, moreWrap };
  }

  const dom = createHistoryDOM();
  const ctx = vm.createContext({
    URLSearchParams,
    Date,
    CSS: { escape: (v) => String(v) },
    document: {
      title: '',
      getElementById: (id) => dom.byId.get(id) || null,
      querySelectorAll: () => [],
    },
    window: { scrollX: 0, scrollY: 0, scrollTo() {} },
    location: { pathname: '/history', search: '' },
    localStorage: { getItem: () => '0', setItem() {} },
    routeSeq: 1,
    state: { coverVer: 1, auth: { authenticated: true, userId: 'u1' } },
    currentUserId: () => 'u1',
    coverThumbURL: (t, id) => `/api/v1/${t}/${id}/thumbnail?u=u1&v=1&defer=1`,
    seriesVersionURL: (id) => `/series/${id}?versions=1`,
    librarySourceText: () => '主库 · local',
    ensureLibrariesLoaded: async () => [],
    mergedWorks: () => false,
    renderShell() {},
    navigate() {},
    toast() {},
    esc: (v) => String(v ?? ''),
    api: async (url) => {
      if (url.includes('page=0')) {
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
    },
  });

  vm.runInContext(historySlice, ctx);
  await ctx.renderHistory();
  assert.equal(dom.content.writes, 1);

  // User expands ser-1 on page 0
  const toggle1 = dom.toggles.get('2026-12-06::ser-1');
  const list1 = dom.childrenLists.get('2026-12-06::ser-1');
  assert.ok(toggle1 && list1);
  toggle1.onclick();
  assert.equal(toggle1.getAttribute('aria-expanded'), 'true');
  assert.equal(list1.hasAttribute('hidden'), false);

  // User clicks "加载更多历史" -> incrementally appends without rewriting #page-content or collapsing toggle1!
  await dom.moreBtn.onclick();
  assert.equal(dom.content.writes, 1, 'load more must incrementally append without wiping #page-content');
  assert.equal(dom.dayLists.get('2026-12-06').list.appends, 1, 'same-day entry appended into existing day list');
  assert.equal(dom.timeline.appends, 1, 'new day section appended into timeline');
  assert.equal(toggle1.getAttribute('aria-expanded'), 'true', 'previously expanded toggle must stay expanded');
  assert.equal(list1.hasAttribute('hidden'), false, 'previously expanded list must stay visible');
  assert.equal(dom.moreWrap.removed, true, 'pagination wrapper removed when no more pages');

  // Newly appended toggle on day 2026-12-05 is also interactive
  const toggle3 = dom.toggles.get('2026-12-05::ser-3');
  const list3 = dom.childrenLists.get('2026-12-05::ser-3');
  assert.ok(toggle3 && list3);
  toggle3.onclick();
  assert.equal(toggle3.getAttribute('aria-expanded'), 'true');
  assert.equal(list3.hasAttribute('hidden'), false);
});


test('W2B #10: README.md and UI client lists include Koharia (Android), Mihon (Android), and KMReader (iOS / macOS)', () => {
  const readme = fs.readFileSync(path.join(__dirname, '../README.md'), 'utf8');
  assert.match(readme, /Koharia（Android）/);
  assert.match(readme, /Mihon（Android/);
  assert.match(readme, /KMReader（iOS \/ macOS）/);
  assert.match(appSource, /Koharia（Android）[\s\S]*Mihon（Android）[\s\S]*KMReader（iOS \/ macOS）/);
});


// --- Pending Progress 3-State Reconciliation & NAS Clock Skew (from v42-ui) ---
test('v4.4.1 Road-2 / Rev44-P1-4: shelf pending progress 3-state reconciliation, beacon grace suppression, and X-FK115-Progress-Client-Updated-At header', async () => {
  const slice = extractSlice('  const PENDING_PROGRESS_PREFIX =', '  function patchSeriesCardProgress(');
  const localMap = new Map();
  const apiCalls = [];
  const storageKey = 'fk115_reader_pending_progress_v1:u1';
  const writerId = 'a'.repeat(32);

  const ctx = vm.createContext({
    Date,
    Number,
    String,
    Boolean,
    Array,
    Object,
    Map,
    Set,
    JSON,
    Math,
    encodeURIComponent,
    decodeURIComponent,
    state: { auth: { authenticated: true, userId: 'u1' } },
    currentUserId: () => 'u1',
    navigator: { onLine: true },
    document: { querySelectorAll: () => [] },
    localStorage: {
      getItem: (k) => (localMap.has(k) ? localMap.get(k) : null),
      setItem: (k, v) => { localMap.set(k, String(v)); },
      removeItem: (k) => { localMap.delete(k); },
    },
    api: async (url, opts) => {
      apiCalls.push({ url, opts });
      return {};
    },
    setTimeout: () => 1,
    clearTimeout: () => {},
  });
  vm.runInContext(slice, ctx);

  const now = Date.now();

  // State 1: server already matches pending (beacon succeeded) -> silently clear localStorage!
  localMap.set(storageKey, JSON.stringify({
    b_match: {
      bookId: 'b_match', seriesId: 's1', page: 12, totalPages: 30, completed: false,
      writerId, sequence: 3, updatedAt: now - 500, beaconQueuedAt: now - 400,
    },
  }));
  const matchedBook = ctx.mergePendingBookProgress({
    id: 'b_match', seriesId: 's1', readProgress: { page: 12, completed: false, lastModified: new Date(now - 300).toISOString() },
  });
  assert.equal(matchedBook.readProgress.page, 12);
  assert.equal(Boolean(matchedBook._pendingSync), false);
  assert.equal(localMap.has(storageKey), false, 'matching server progress must silently remove localStorage draft');

  // State 2: cross-device progress is newer (> pending.updatedAt + 2000ms) -> silently yield & discard stale draft!
  localMap.set(storageKey, JSON.stringify({
    b_newer: {
      bookId: 'b_newer', seriesId: 's2', page: 8, totalPages: 40, completed: false,
      writerId, sequence: 4, updatedAt: now - 10_000, beaconQueuedAt: now - 10_000,
    },
  }));
  const newerServerBook = ctx.mergePendingBookProgress({
    id: 'b_newer', seriesId: 's2',
    readProgress: { page: 25, completed: false, lastModified: new Date(now - 2_000).toISOString() },
  });
  assert.equal(newerServerBook.readProgress.page, 25, 'stale local draft must NEVER overwrite newer cross-device page');
  assert.equal(Boolean(newerServerBook._pendingSync), false);
  assert.equal(localMap.has(storageKey), false, 'newer cross-device server progress must silently discard stale local draft');

  // Replaying now must issue ZERO PATCHes because stale draft was discarded.
  await ctx.replayPendingProgressQueue({ immediate: true });
  assert.equal(apiCalls.length, 0, 'discarded stale draft must NOT replay PATCH');

  // State 3a: fresh beaconQueuedAt (< 1500ms) suppresses _pendingSync badge while showing latest page.
  localMap.set(storageKey, JSON.stringify({
    b_grace: {
      bookId: 'b_grace', seriesId: 's3', page: 15, totalPages: 30, completed: false,
      writerId, sequence: 5, updatedAt: now - 200, beaconQueuedAt: now - 200,
    },
  }));
  const graceBook = ctx.mergePendingBookProgress({
    id: 'b_grace', seriesId: 's3', readProgress: { page: 4, completed: false, lastModified: new Date(now - 5000).toISOString() },
  });
  assert.equal(graceBook.readProgress.page, 15, 'UI still reflects latest local page during beacon grace window');
  assert.equal(Boolean(graceBook._pendingSync), false, 'fresh beaconQueuedAt (<1500ms) must suppress _pendingSync yellow badge');
  const graceOverlay = ctx.pendingSeriesCardOverlay({ id: 's3', booksCount: 1, booksReadCount: 0, booksUnreadCount: 1 });
  assert.equal(graceOverlay.hasPending, false, 'series card overlay must suppress 待同步 badge during beacon grace window');

  // State 3b: expired beaconQueuedAt (>= 1500ms) shows _pendingSync badge and replays with X-FK115-Progress-Client-Updated-At!
  const draftTs = now - 5_000;
  localMap.set(storageKey, JSON.stringify({
    b_replay: {
      bookId: 'b_replay', seriesId: 's4', page: 18, totalPages: 30, completed: false,
      writerId, sequence: 6, updatedAt: draftTs, beaconQueuedAt: draftTs,
    },
  }));
  const expiredGraceBook = ctx.mergePendingBookProgress({
    id: 'b_replay', seriesId: 's4', readProgress: { page: 4, completed: false, lastModified: new Date(now - 10_000).toISOString() },
  });
  assert.equal(expiredGraceBook.readProgress.page, 18);
  assert.equal(expiredGraceBook._pendingSync, true, 'after 1500ms beacon grace expires, _pendingSync badge must appear');

  await ctx.replayPendingProgressQueue({ immediate: true });
  assert.equal(apiCalls.length, 1);
  assert.equal(apiCalls[0].url, '/api/v1/books/b_replay/read-progress');
  assert.equal(apiCalls[0].opts.method, 'PATCH');
  assert.equal(
    apiCalls[0].opts.headers['X-FK115-Progress-Client-Updated-At'],
    new Date(draftTs).toISOString(),
    'replayPendingProgressQueue must send X-FK115-Progress-Client-Updated-At header'
  );
  assert.equal(localMap.has(storageKey), false, 'successful replay clears localStorage');
});

test('v4.4.1 P1-1: +60s NAS clock skew preserves same-device/baseline drafts, uses serverClockOffsetMs fallback, and yields to newer cross-device updates', async () => {
  const slice = extractSlice('  const PENDING_PROGRESS_PREFIX =', '  function patchSeriesCardProgress(');
  const localMap = new Map();
  const apiCalls = [];
  const storageKey = 'fk115_reader_pending_progress_v1:u1';
  const writerId = 'a'.repeat(32);

  const ctx = vm.createContext({
    Date,
    Number,
    String,
    Boolean,
    Array,
    Object,
    Map,
    Set,
    JSON,
    Math,
    encodeURIComponent,
    decodeURIComponent,
    state: { auth: { authenticated: true, userId: 'u1' } },
    currentUserId: () => 'u1',
    navigator: { onLine: true },
    document: { querySelectorAll: () => [] },
    localStorage: {
      getItem: (k) => (localMap.has(k) ? localMap.get(k) : null),
      setItem: (k, v) => { localMap.set(k, String(v)); },
      removeItem: (k) => { localMap.delete(k); },
    },
    api: async (url, opts) => {
      apiCalls.push({ url, opts });
      return {};
    },
    setTimeout: () => 1,
    clearTimeout: () => {},
  });
  vm.runInContext(slice, ctx);

  const browserNow = Date.now();
  const nasNow = browserNow + 60_000; // NAS clock is +60s faster than browser!
  const baselineIso = new Date(nasNow - 1_000).toISOString();

  // Case 1: With serverBaselineUpdatedAt, server still at baselineIso (page 10) while local draft is page 11
  //         recorded at browserNow (60s behind NAS clock!). Must NOT discard draft, and replay must carry baseline header!
  localMap.set(storageKey, JSON.stringify({
    b_skew_base: {
      bookId: 'b_skew_base', seriesId: 's1', page: 11, totalPages: 30, completed: false,
      writerId, sequence: 11, updatedAt: browserNow - 3_000,
      serverBaselineUpdatedAt: baselineIso,
      serverClockOffsetMs: 60_000,
    },
  }));
  const mergedBase = ctx.mergePendingBookProgress({
    id: 'b_skew_base', seriesId: 's1',
    readProgress: { page: 10, completed: false, lastModified: baselineIso },
  });
  assert.equal(mergedBase.readProgress.page, 11, '+60s NAS skew must NOT drop local draft when server == baseline');
  assert.equal(mergedBase._pendingSync, true);
  assert.equal(localMap.has(storageKey), true);

  await ctx.replayPendingProgressQueue({ immediate: true });
  assert.equal(apiCalls.length, 1);
  assert.equal(
    apiCalls[0].opts.headers['X-FK115-Progress-Baseline-Updated-At'],
    baselineIso,
    'replayPendingProgressQueue must send X-FK115-Progress-Baseline-Updated-At header'
  );
  assert.equal(
    apiCalls[0].opts.headers['X-FK115-Progress-Client-Updated-At'],
    new Date(browserNow - 3_000 + 60_000).toISOString(),
    'replayPendingProgressQueue must calibrate X-FK115-Progress-Client-Updated-At with serverClockOffsetMs'
  );
  apiCalls.length = 0;

  // Case 1b: Non-finite / missing serverClockOffsetMs falls back cleanly to 0 offset.
  localMap.set(storageKey, JSON.stringify({
    b_skew_no_offset: {
      bookId: 'b_skew_no_offset', seriesId: 's1', page: 12, totalPages: 30, completed: false,
      writerId, sequence: 11, updatedAt: browserNow - 3_000,
    },
  }));
  await ctx.replayPendingProgressQueue({ immediate: true });
  assert.equal(apiCalls.length, 1);
  assert.equal(
    apiCalls[0].opts.headers['X-FK115-Progress-Client-Updated-At'],
    new Date(browserNow - 3_000).toISOString(),
    'missing serverClockOffsetMs must default to 0 offset'
  );
  apiCalls.length = 0;

  // Case 2: Another device advances server to page 22 at baseline + 5s -> MUST yield & silently discard stale draft!
  localMap.set(storageKey, JSON.stringify({
    b_skew_yield: {
      bookId: 'b_skew_yield', seriesId: 's1', page: 11, totalPages: 30, completed: false,
      writerId, sequence: 12, updatedAt: browserNow - 3_000,
      serverBaselineUpdatedAt: baselineIso,
      serverClockOffsetMs: 60_000,
    },
  }));
  const yieldedBook = ctx.mergePendingBookProgress({
    id: 'b_skew_yield', seriesId: 's1',
    readProgress: { page: 22, completed: false, lastModified: new Date(nasNow + 4_000).toISOString() },
  });
  assert.equal(yieldedBook.readProgress.page, 22, 'newer cross-device server progress (> baseline + 1s) must win');
  assert.equal(Boolean(yieldedBook._pendingSync), false);
  assert.equal(localMap.has(storageKey), false, 'stale draft must be discarded after cross-device advance');

  // Case 3: Legacy draft WITHOUT serverBaselineUpdatedAt, but WITH serverClockOffsetMs=+60000:
  //         adjustedUpdatedAt = (browserNow - 2000) + 60000 = nasNow - 2000;
  //         server at nasNow - 3000 (page 10) is older -> draft page 11 preserved!
  localMap.set(storageKey, JSON.stringify({
    b_skew_offset: {
      bookId: 'b_skew_offset', seriesId: 's2', page: 11, totalPages: 30, completed: false,
      writerId, sequence: 13, updatedAt: browserNow - 2_000,
      serverClockOffsetMs: 60_000,
    },
  }));
  const keptByOffset = ctx.mergePendingBookProgress({
    id: 'b_skew_offset', seriesId: 's2',
    readProgress: { page: 10, completed: false, lastModified: new Date(nasNow - 3_000).toISOString() },
  });
  assert.equal(keptByOffset.readProgress.page, 11, 'serverClockOffsetMs fallback must protect draft under +60s NAS skew');
  assert.equal(localMap.has(storageKey), true);

  // Case 4: Same offset-only draft when another device advances to nasNow + 5000 (> adjustedUpdatedAt + 2000) -> yields!
  const yieldedByOffset = ctx.mergePendingBookProgress({
    id: 'b_skew_offset', seriesId: 's2',
    readProgress: { page: 25, completed: false, lastModified: new Date(nasNow + 5_000).toISOString() },
  });
  assert.equal(yieldedByOffset.readProgress.page, 25, 'newer cross-device progress must still win under offset fallback');
  assert.equal(localMap.has(storageKey), false);

  // Case 5 (Wave-1BF Nit-2): Dirty out-of-range localStorage timestamps (> 8.64e15 or <= 0 after offset)
  //         must NOT throw RangeError in mergePendingBookProgress or replayPendingProgressQueue, and must not break subsequent queue replay!
  apiCalls.length = 0;
  const validDraftTs = browserNow - 5_000;
  localMap.set(storageKey, JSON.stringify({
    b_dirty_overflow: {
      bookId: 'b_dirty_overflow', seriesId: 's3', page: 3, totalPages: 30, completed: false,
      writerId, sequence: 20, updatedAt: 9e15, serverClockOffsetMs: 0,
    },
    b_dirty_underflow: {
      bookId: 'b_dirty_underflow', seriesId: 's3', page: 4, totalPages: 30, completed: false,
      writerId, sequence: 21, updatedAt: 1_000, serverClockOffsetMs: -5_000,
    },
    b_clean_after_dirty: {
      bookId: 'b_clean_after_dirty', seriesId: 's3', page: 14, totalPages: 30, completed: false,
      writerId, sequence: 22, updatedAt: validDraftTs, serverClockOffsetMs: 5_000,
    },
  }));
  const mergedDirty = ctx.mergePendingBookProgress({ id: 'b_dirty_overflow', seriesId: 's3', readProgress: null });
  assert.equal(mergedDirty.readProgress.page, 3);
  assert.ok(Number.isFinite(Date.parse(mergedDirty.readProgress.readDate)), 'mergePendingBookProgress must fall back to valid ISO readDate');

  await ctx.replayPendingProgressQueue({ immediate: true });
  assert.equal(apiCalls.length, 3, 'dirty out-of-range timestamps must not abort replayPendingProgressQueue');
  const overflowCall = apiCalls.find((c) => c.url === '/api/v1/books/b_dirty_overflow/read-progress');
  const underflowCall = apiCalls.find((c) => c.url === '/api/v1/books/b_dirty_underflow/read-progress');
  const cleanCall = apiCalls.find((c) => c.url === '/api/v1/books/b_clean_after_dirty/read-progress');
  assert.ok(overflowCall && !('X-FK115-Progress-Client-Updated-At' in overflowCall.opts.headers));
  assert.ok(underflowCall && !('X-FK115-Progress-Client-Updated-At' in underflowCall.opts.headers));
  assert.ok(cleanCall);
  assert.equal(
    cleanCall.opts.headers['X-FK115-Progress-Client-Updated-At'],
    new Date(validDraftTs + 5_000).toISOString(),
    'valid record after dirty records must still send calibrated X-FK115-Progress-Client-Updated-At'
  );
  assert.equal(localMap.has(storageKey), false, 'all 3 replayed records must be cleared from localStorage');
});

