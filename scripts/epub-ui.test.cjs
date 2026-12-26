const test = require('node:test');
const assert = require('node:assert/strict');
const { readFileSync } = require('node:fs');
const vm = require('node:vm');
const { readAppJSSource, extractAppJSSlice } = require('./ui-bundle.cjs');

const appSource = readAppJSSource();
const cssSource = readFileSync('internal/httpserver/static/ui/app.css', 'utf8');

function extractSlice(startMarker, endMarker) {
  return extractAppJSSlice(startMarker, endMarker, appSource);
}

const coverURLSource = extractSlice('  function currentUserId()', '  function isSeriesPath(');
const actionMenuSlice = extractSlice('  // --- Action Menus ---', '  // --- Navigation ---');
const gridHelpers = extractSlice('  function measureGridColumns(', '  function calcHomePosterVisibleCount(');
const seriesBatchHelper = extractSlice('  function seriesBooksBatchSize(', '  async function renderSeriesDetail(');
const seriesAndModalSlice = extractSlice('  function paintSeriesDetail(', '  // --- Metadata Edit Modal ---');
const bookSlice = extractSlice('  function paintBookDetail(', '  // --- Admin Console (/admin) ---');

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
      this.listeners = {};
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

    addEventListener(name, fn) {
      (this.listeners[name] ??= []).push(fn);
    }

    getAttribute(name) {
      if (name === 'class') return this.className;
      return Object.prototype.hasOwnProperty.call(this.attrs, name) ? this.attrs[name] : null;
    }

    hasAttribute(name) {
      return Object.prototype.hasOwnProperty.call(this.attrs, name);
    }

    setAttribute(name, val) {
      this.attrs[name] = String(val);
      if (name === 'id') byId.set(String(val), this);
      if (name === 'value') this.value = String(val);
    }

    appendChild(child) {
      child.parentNode = this;
      this.children.push(child);
      if (child.id) byId.set(child.id, child);
      return child;
    }

    set innerHTML(html) {
      const unregister = (node) => {
        for (const ch of node.children) {
          if (ch.id && byId.get(ch.id) === ch) byId.delete(ch.id);
          unregister(ch);
        }
      };
      unregister(this);
      this.children = [];
      this._text = '';
      this._innerHTML = String(html || '');

      const voidTags = new Set(['input', 'img', 'br', 'hr', 'meta', 'link', 'source']);
      const stack = [this];
      const tokenRe = /<(\/?)([a-zA-Z0-9-]+)([^<>]*?)(\/?)>|([^<]+)/g;
      let match;
      while ((match = tokenRe.exec(this._innerHTML)) !== null) {
        if (match[5] !== undefined) {
          const text = decodeEntities(match[5]);
          if (text) {
            const top = stack[stack.length - 1];
            const textNode = new FakeElement('#TEXT');
            textNode._text = text;
            top.children.push(textNode);
          }
          continue;
        }
        const [, closing, tag, rawAttrs, selfClose] = match;
        const lower = tag.toLowerCase();
        if (closing) {
          while (stack.length > 1) {
            const popped = stack.pop();
            if (popped.tagName === tag.toUpperCase()) break;
          }
          continue;
        }
        const el = new FakeElement(tag, parseAttrs(rawAttrs));
        stack[stack.length - 1].appendChild(el);
        if (!selfClose && !voidTags.has(lower)) {
          stack.push(el);
        }
      }
    }

    get innerHTML() {
      return this._innerHTML;
    }

    matches(selector) {
      const parts = selector.split(',').map((s) => s.trim()).filter(Boolean);
      return parts.some((sel) => {
        if (sel.startsWith('#')) return this.id === sel.slice(1);
        const tagMatch = sel.match(/^([a-zA-Z0-9-]+)/);
        if (tagMatch && this.tagName !== tagMatch[1].toUpperCase()) return false;
        for (const cls of [...sel.matchAll(/\.([a-zA-Z0-9_-]+)/g)].map((m) => m[1])) {
          if (!this.classList.contains(cls)) return false;
        }
        for (const [, attr, op, val] of sel.matchAll(/\[([\w-]+)(?:(\^?=)"([^"]*)")?\]/g)) {
          if (!this.hasAttribute(attr)) return false;
          if (val !== undefined) {
            const actual = this.getAttribute(attr);
            if (op === '^=' ? !actual.startsWith(val) : actual !== val) return false;
          }
        }
        return true;
      });
    }

    querySelectorAll(selector) {
      const out = [];
      const walk = (node) => {
        for (const ch of node.children) {
          if (ch.tagName !== '#TEXT') {
            if (ch.matches(selector)) out.push(ch);
            walk(ch);
          }
        }
      };
      walk(this);
      return out;
    }

    querySelector(selector) {
      return this.querySelectorAll(selector)[0] || null;
    }
  }

  const doc = {
    title: '',
    getElementById: (id) => byId.get(id) || null,
    createElement: (tag) => new FakeElement(tag),
  };

  function makeContainer(id) {
    const el = new FakeElement('div', { id });
    byId.set(id, el);
    return el;
  }

  return { doc, makeContainer, byId };
}

function createHarness({ isAdmin = true, role = 'admin', booksView = 'list', apiHandler } = {}) {
  const { doc, makeContainer } = createFakeDOM();
  const pageContent = makeContainer('page-content');
  const modalSubhead = makeContainer('modal-subhead');
  const modalBody = makeContainer('modal-body');
  const apiCalls = [];
  const toasts = [];
  const renderedSeries = [];
  const renderedBooks = [];
  let modalTitle = '';
  let coverBumps = 0;

  const state = {
    auth: {
      authenticated: true,
      userId: isAdmin || role === 'admin' ? 'u-admin' : 'u-reader',
      ...(isAdmin === undefined ? {} : { isAdmin }),
      role,
    },
    coverVer: 1,
    libraries: [],
    seriesBooks: null,
    extSourceNames: {},
    taxonomies: { loaded: true },
  };

  const storageMap = new Map();
  const ctx = vm.createContext({
    document: doc,
    window: { innerWidth: 1280 },
    localStorage: {
      getItem: (k) => (storageMap.has(k) ? storageMap.get(k) : null),
      setItem: (k, v) => { storageMap.set(k, String(v)); },
      removeItem: (k) => { storageMap.delete(k); },
    },
    location: { pathname: '/series/s1', search: '', origin: 'http://127.0.0.1:25600' },
    CSS: { escape: (v) => String(v) },
    routeSeq: 1,
    state,
    SERIES_BOOKS_BATCH_SIZE: 60,
    esc: (v) => String(v ?? '')
      .replace(/&/g, '&amp;')
      .replace(/</g, '&lt;')
      .replace(/>/g, '&gt;')
      .replace(/"/g, '&quot;')
      .replace(/'/g, '&#39;'),
    fmtBytes: (n) => `${Number(n || 0)} B`,
    fmtTime: (t) => String(t || '—'),
    providerLabel: (p) => p || 'local',
    comicInfoStatusMeta: () => ({ label: '未读取', cls: '' }),
    bookSafeHttpURL: (u) => String(u || ''),
    bookCoverSourceLabel: () => '自动',
    renderSeriesTrackerBadge: () => '',
    renderMaintJobRows: () => '',
    bindMaintCancelButtons: () => {},
    isAdminUser: () => Boolean(state.auth && (state.auth.isAdmin === true || (state.auth.isAdmin === undefined && state.auth.role === 'admin'))),
    isSeriesPath: () => true,
    resolveSeriesBooksViewMode: () => booksView,
    setSeriesBooksViewOverride: (_sid, nextMode) => { booksView = nextMode; },
    disconnectBookCoverObserver: () => {},
    bindSeriesBookCovers: () => {},
    pickStartBook: (books) => (books[0] ? { book: books[0], page: 1, prefix: '开始阅读', middle: '', suffix: '', fullLabel: '开始阅读' } : null),
    loadSeriesVersions: () => {},
    loadSeriesCollectionsBar: () => {},
    loadBookReadListsBar: () => {},
    openAddSeriesToCollectionModal: () => {},
    openAddBookToReadListModal: () => {},
    openBatchMaintModal: () => {},
    openMetadataEditModal: () => {},
    openBookMetadataEditModal: () => {},
    openBookCoverModal: () => {},
    openBookBangumiModal: () => {},
    openModal: ({ title, subheadHTML = '', bodyHTML = '', onMount }) => {
      modalTitle = title;
      modalSubhead.innerHTML = subheadHTML;
      modalBody.innerHTML = bodyHTML;
      if (typeof onMount === 'function') onMount();
    },
    closeModal: () => {},
    confirmModal: async () => true,
    bumpCoverVersion: () => { coverBumps += 1; },
    toast: (msg, kind = 'info') => toasts.push({ msg, kind }),
    navigate: () => {},
    api: async (url, opts = {}) => {
      apiCalls.push(JSON.parse(JSON.stringify({
        url,
        method: (opts.method || 'GET').toUpperCase(),
        headers: opts.headers || {},
        body: opts.body,
      })));
      if (apiHandler) return apiHandler(url, opts);
      return {};
    },
    renderSeriesDetail: (sid) => renderedSeries.push(sid),
    renderBookDetail: (bid) => renderedBooks.push(bid),
  });

  vm.runInContext(
    [coverURLSource, actionMenuSlice, gridHelpers, seriesBatchHelper, seriesAndModalSlice, bookSlice].join('\n'),
    ctx,
  );

  return {
    ctx, doc, pageContent, modalSubhead, modalBody, state, apiCalls, toasts, renderedSeries, renderedBooks,
    getModalTitle: () => modalTitle,
    getCoverBumps: () => coverBumps,
  };
}

test('A2: stripArchiveExt and openBangumiMatchModal strip known archive suffixes while preserving non-extension dots', () => {
  const h = createHarness();
  const cases = [
    ['COMIC BAVEL 2020年7月号 [中国翻訳] [無修正] [DL版].zip', 'COMIC BAVEL 2020年7月号 [中国翻訳] [無修正] [DL版]'],
    ['My Novel.kepub.epub', 'My Novel'],
    ['My Novel.KEPUB.EPUB', 'My Novel'],
    ['Manga Vol.01.EPUB', 'Manga Vol.01'],
    ['Archive.cbz', 'Archive'],
    ['Archive.CBR', 'Archive'],
    ['Archive.cb7', 'Archive'],
    ['Archive.cbt', 'Archive'],
    ['Archive.rar', 'Archive'],
    ['Archive.7z', 'Archive'],
    ['Archive.tar', 'Archive'],
    ['Archive.pdf', 'Archive'],
    ['Archive.kepub', 'Archive'],
    ['Archive.mobi', 'Archive'],
    ['Archive.azw3', 'Archive'],
    ['Nested.epub.zip', 'Nested.epub'],
    ['D.Gray-man', 'D.Gray-man'],
    ['Vol.01', 'Vol.01'],
    ['.hack', '.hack'],
    ['.hack.zip', '.hack'],
    ['.epub', '.epub'],
  ];
  for (const [input, expected] of cases) {
    assert.equal(h.ctx.stripArchiveExt(input), expected, input);
  }

  for (const [originalName, expectedInput] of [
    ['COMIC BAVEL 2020年7月号 [中国翻訳] [無修正] [DL版].zip', 'COMIC BAVEL 2020年7月号 [中国翻訳] [無修正] [DL版]'],
    ['轻小说 Vol.01.kepub.epub', '轻小说 Vol.01'],
    ['画集.EPUB', '画集'],
  ]) {
    h.ctx.openBangumiMatchModal('ser-a2', {
      originalName,
      rawMeta: {},
      metadataSources: [],
    });
    assert.equal(h.doc.getElementById('bgm-search-q').value, expectedInput);
    assert.ok(h.getModalTitle().includes(originalName), 'modal title keeps original name for reference');
  }
});

test('Book detail (7A + 8A): reflow/drm/comic EPUB vs CBZ download buttons, badges, and admin epub-mode toggle', async () => {
  const h = createHarness({
    isAdmin: undefined,
    role: 'admin',
    apiHandler: async (url, opts) => {
      if (url.endsWith('/epub-mode')) {
        return {
          ok: true,
          epubModeOverride: opts.body.mode,
          epubLayout: opts.body.mode === 'force_images' ? 'comic' : 'reflow',
          pageCount: opts.body.mode === 'force_images' ? 12 : 0,
        };
      }
      return {};
    },
  });

  // 1. Reflow EPUB: EPUB · 文本 badge, notice, primary Download EPUB, no reader link, admin "按图片页提取"
  h.ctx.paintBookDetail('b-reflow', {
    seriesId: 's1',
    seriesTitle: '轻小说系列',
    libraryName: '本地库',
    providerType: 'local',
    archiveType: 'EPUB',
    epubLayout: 'reflow',
    epubModeOverride: 'auto',
    fileDownloadUrl: '/api/v1/books/b-reflow/file',
    book: {
      id: 'b-reflow',
      name: 'Vol 01.epub',
      size: '1.2 MB',
      epubLayout: 'reflow',
      epubModeOverride: 'auto',
      fileDownloadUrl: '/api/v1/books/b-reflow/file',
      media: { mediaType: 'application/epub+zip', pagesCount: 0 },
      metadata: { title: '第一卷（文字版）' },
    },
    rawBookMeta: {},
  }, []);

  assert.match(h.pageContent.innerHTML, /EPUB · 文本/);
  assert.doesNotMatch(h.pageContent.innerHTML, /\b0 页/);
  assert.ok(h.doc.getElementById('book-epub-notice'));
  assert.match(h.doc.getElementById('book-epub-notice').textContent, /文字排版型 EPUB/);
  const dlBtn = h.doc.getElementById('bk-download-epub');
  assert.ok(dlBtn);
  assert.equal(dlBtn.getAttribute('href'), '/api/v1/books/b-reflow/file');
  assert.equal(dlBtn.hasAttribute('download'), true);
  assert.equal(dlBtn.classList.contains('btn-primary'), true);
  assert.equal(dlBtn.textContent.trim(), '下载 EPUB');
  assert.equal(h.pageContent.querySelectorAll('a[href^="/reader/"]').length, 0);

  const toggleBtn = h.doc.getElementById('bk-epub-mode-toggle');
  assert.ok(toggleBtn);
  assert.equal(toggleBtn.textContent.trim(), '按图片页提取');
  await toggleBtn.onclick();
  assert.deepEqual(h.apiCalls.at(-1), {
    url: '/admin/api/books/b-reflow/epub-mode',
    method: 'POST',
    headers: { 'X-FK115-User-Id': 'u-admin' },
    body: { mode: 'force_images' },
  });
  assert.deepEqual(h.renderedBooks, ['b-reflow']);
  assert.ok(h.state.coverVer > 1, 'cover version bumped after epub-mode change');

  // 2. Comic EPUB with force_images override: keeps reader link + secondary Download EPUB + "恢复自动判定"
  h.apiCalls.length = 0;
  h.ctx.paintBookDetail('b-comic-epub', {
    seriesId: 's1',
    seriesTitle: '画集系列',
    libraryName: '本地库',
    providerType: 'local',
    archiveType: 'EPUB',
    epubLayout: 'comic',
    epubModeOverride: 'force_images',
    fileDownloadUrl: '/api/v1/books/b-comic-epub/file',
    book: {
      id: 'b-comic-epub',
      name: 'Artbook.epub',
      size: '42 MB',
      epubLayout: 'comic',
      epubModeOverride: 'force_images',
      fileDownloadUrl: '/api/v1/books/b-comic-epub/file',
      media: { mediaType: 'application/epub+zip', pagesCount: 12 },
      metadata: { title: '画集' },
    },
    rawBookMeta: {},
  }, []);
  assert.equal(h.pageContent.querySelectorAll('a[href^="/reader/"]').length, 1);
  const comicDlBtn = h.doc.getElementById('bk-download-epub');
  assert.ok(comicDlBtn);
  assert.equal(comicDlBtn.classList.contains('btn-primary'), false);
  assert.match(h.pageContent.innerHTML, /强制按图片页提取/);
  const restoreBtn = h.doc.getElementById('bk-epub-mode-toggle');
  assert.ok(restoreBtn);
  assert.equal(restoreBtn.textContent.trim(), '恢复自动判定');
  await restoreBtn.onclick();
  assert.deepEqual(h.apiCalls.at(-1), {
    url: '/admin/api/books/b-comic-epub/epub-mode',
    method: 'POST',
    headers: { 'X-FK115-User-Id': 'u-admin' },
    body: { mode: 'auto' },
  });

  // 3. DRM EPUB: EPUB · DRM badge, primary Download EPUB, NO reader link, NO epub-mode toggle
  h.ctx.paintBookDetail('b-drm', {
    seriesId: 's1',
    seriesTitle: '加密系列',
    libraryName: '本地库',
    providerType: 'local',
    archiveType: 'EPUB',
    epubLayout: 'drm',
    epubModeOverride: 'auto',
    fileDownloadUrl: '/api/v1/books/b-drm/file',
    book: {
      id: 'b-drm',
      name: 'Protected.epub',
      size: '2 MB',
      epubLayout: 'drm',
      fileDownloadUrl: '/api/v1/books/b-drm/file',
      media: { pagesCount: 0 },
      metadata: { title: '受保护卷' },
    },
    rawBookMeta: {},
  }, []);
  assert.match(h.pageContent.innerHTML, /EPUB · DRM/);
  assert.ok(h.doc.getElementById('bk-download-epub'));
  assert.equal(h.pageContent.querySelectorAll('a[href^="/reader/"]').length, 0);
  assert.equal(h.doc.getElementById('bk-epub-mode-toggle'), null);

  // 4. Ordinary CBZ: NO download button, NO epub-mode toggle
  h.ctx.paintBookDetail('b-cbz', {
    seriesId: 's1',
    seriesTitle: '漫画系列',
    libraryName: '本地库',
    providerType: 'local',
    archiveType: 'CBZ 漫画归档',
    epubLayout: '',
    fileDownloadUrl: '',
    book: {
      id: 'b-cbz',
      name: 'Vol 01.cbz',
      size: '18 MB',
      epubLayout: '',
      fileDownloadUrl: '',
      media: { pagesCount: 28 },
      metadata: { title: '第一卷' },
    },
    rawBookMeta: {},
  }, []);
  assert.equal(h.doc.getElementById('bk-download-epub'), null);
  assert.equal(h.doc.getElementById('bk-epub-mode-toggle'), null);
  assert.equal(h.pageContent.querySelectorAll('a[href^="/reader/"]').length, 1);

  // 5. Non-admin user cannot see epub-mode toggle even on reflow EPUB
  const readerH = createHarness({ isAdmin: false, role: 'user' });
  readerH.ctx.paintBookDetail('b-reflow', {
    seriesId: 's1',
    seriesTitle: '轻小说系列',
    libraryName: '本地库',
    providerType: 'local',
    archiveType: 'EPUB',
    epubLayout: 'reflow',
    fileDownloadUrl: '/api/v1/books/b-reflow/file',
    book: {
      id: 'b-reflow',
      name: 'Vol 01.epub',
      size: '1.2 MB',
      epubLayout: 'reflow',
      fileDownloadUrl: '/api/v1/books/b-reflow/file',
      media: { pagesCount: 0 },
      metadata: { title: '第一卷' },
    },
    rawBookMeta: {},
  }, []);
  assert.ok(readerH.doc.getElementById('bk-download-epub'));
  assert.equal(readerH.doc.getElementById('bk-epub-mode-toggle'), null);
});

test('Series detail list/cover views and One-shot detail adapt EPUB reflow/drm/comic vs CBZ correctly', async () => {
  const h = createHarness({
    isAdmin: true,
    role: 'admin',
    apiHandler: async () => ({ ok: true, pageCount: 16, epubLayout: 'comic', epubModeOverride: 'force_images' }),
  });

  const mixedDetail = {
    series: { id: 's-mix', booksCount: 4, booksReadCount: 0, booksInProgressCount: 0, metadata: { title: '混合系列' } },
    rawMeta: { coverSource: 'auto' },
    originalName: '混合系列',
    relativePath: '混合系列',
    totalSize: '80 MB',
    library: { id: 'lib-1', name: '本地库', providerType: 'local' },
    books: [
      { id: 'b-cbz', name: 'Vol 01.cbz', size: '20 MB', number: 1, epubLayout: '', fileDownloadUrl: '', media: { pagesCount: 24 } },
      { id: 'b-reflow', name: 'Vol 02 特典小说.epub', size: '1.5 MB', number: 2, epubLayout: 'reflow', fileDownloadUrl: '/api/v1/books/b-reflow/file', media: { pagesCount: 0 } },
      { id: 'b-comic-epub', name: 'Vol 03.epub', size: '55 MB', number: 3, epubLayout: 'comic', fileDownloadUrl: '/api/v1/books/b-comic-epub/file', media: { pagesCount: 40 } },
      { id: 'b-drm', name: 'Vol 04.epub', size: '3 MB', number: 4, epubLayout: 'drm', fileDownloadUrl: '/api/v1/books/b-drm/file', media: { pagesCount: 0 } },
    ],
    bookExtras: {},
  };

  // List view
  h.ctx.paintSeriesDetail('s-mix', mixedDetail, []);
  const row = (id) => h.doc.getElementById('series-books-body').querySelector(`[data-book-row="${id}"]`);

  assert.equal(row('b-cbz').querySelector('[data-book-download-epub]'), null);
  assert.ok(row('b-cbz').querySelector('a[href^="/reader/"]'));

  assert.match(row('b-reflow').textContent, /EPUB · 文本/);
  assert.match(row('b-reflow').textContent, /文本排版/);
  assert.doesNotMatch(row('b-reflow').textContent, /未建页数索引|\b0 页/);
  const reflowDl = row('b-reflow').querySelector('[data-book-download-epub="b-reflow"]');
  assert.ok(reflowDl);
  assert.equal(reflowDl.classList.contains('btn-primary'), true);
  assert.equal(row('b-reflow').querySelector('a[href^="/reader/"]'), null);

  const comicEpubDl = row('b-comic-epub').querySelector('[data-book-download-epub="b-comic-epub"]');
  assert.ok(comicEpubDl);
  assert.equal(comicEpubDl.classList.contains('btn-primary'), false);
  assert.ok(row('b-comic-epub').querySelector('a[href^="/reader/"]'));

  assert.match(row('b-drm').textContent, /EPUB · DRM/);
  assert.ok(row('b-drm').querySelector('[data-book-download-epub="b-drm"]').classList.contains('btn-primary'));
  assert.equal(row('b-drm').querySelector('a[href^="/reader/"]'), null);

  // Switch to cover view and verify the same behavior
  h.pageContent.querySelector('button[data-books-view="cover"]').onclick();
  const card = (id) => h.doc.getElementById('series-books-body').querySelector(`[data-book-card="${id}"]`);
  assert.equal(card('b-cbz').querySelector('[data-book-download-epub]'), null);
  assert.match(card('b-reflow').textContent, /EPUB · 文本/);
  assert.match(card('b-reflow').textContent, /文本排版/);
  assert.ok(card('b-reflow').querySelector('[data-book-download-epub="b-reflow"]').classList.contains('btn-primary'));
  assert.equal(card('b-reflow').querySelector('a[href^="/reader/"]'), null);
  assert.ok(card('b-comic-epub').querySelector('[data-book-download-epub="b-comic-epub"]'));
  assert.ok(card('b-comic-epub').querySelector('a[href^="/reader/"]'));

  // One-shot reflow EPUB detail + admin 8A toggle
  const oneShotReflow = {
    series: { id: 's-os', oneshot: true, booksCount: 1, booksReadCount: 0, booksInProgressCount: 0, metadata: { title: '单篇轻小说' } },
    effectiveOneShot: true,
    fileBackedOneShot: true,
    rawMeta: { coverSource: 'auto' },
    originalName: '单篇轻小说.epub',
    relativePath: '单篇轻小说.epub',
    totalSize: '2.1 MB',
    library: { id: 'lib-1', name: '单篇库', providerType: 'local' },
    books: [{
      id: 'b-os',
      name: '单篇轻小说.epub',
      size: '2.1 MB',
      epubLayout: 'reflow',
      epubModeOverride: 'auto',
      fileDownloadUrl: '/api/v1/books/b-os/file',
      media: { mediaType: 'application/epub+zip', pagesCount: 0 },
      metadata: { title: '单篇轻小说' },
    }],
    oneShotBookDetail: {
      archiveType: 'EPUB',
      epubLayout: 'reflow',
      epubModeOverride: 'auto',
      fileDownloadUrl: '/api/v1/books/b-os/file',
      book: {
        id: 'b-os',
        name: '单篇轻小说.epub',
        size: '2.1 MB',
        epubLayout: 'reflow',
        epubModeOverride: 'auto',
        fileDownloadUrl: '/api/v1/books/b-os/file',
        media: { mediaType: 'application/epub+zip', pagesCount: 0 },
        metadata: { title: '单篇轻小说' },
      },
      rawBookMeta: {},
    },
    bookExtras: {},
  };

  h.ctx.paintSeriesDetail('s-os', oneShotReflow, []);
  assert.match(h.pageContent.innerHTML, /EPUB · 文本/);
  assert.match(h.pageContent.innerHTML, /文本排版/);
  assert.doesNotMatch(h.pageContent.innerHTML, /未建页数索引|\b0 页/);
  assert.ok(h.doc.getElementById('oneshot-epub-notice'));
  const osDl = h.doc.getElementById('btn-oneshot-download-epub');
  assert.ok(osDl);
  assert.equal(osDl.classList.contains('btn-primary'), true);
  assert.equal(osDl.getAttribute('href'), '/api/v1/books/b-os/file');
  assert.equal(h.pageContent.querySelector('[data-oneshot-read-link]'), null);

  const osToggle = h.doc.getElementById('btn-oneshot-epub-mode-toggle');
  assert.ok(osToggle);
  assert.equal(osToggle.textContent.trim(), '按图片页提取');
  await osToggle.onclick();
  assert.deepEqual(h.apiCalls.at(-1), {
    url: '/admin/api/books/b-os/epub-mode',
    method: 'POST',
    headers: { 'X-FK115-User-Id': 'u-admin' },
    body: { mode: 'force_images' },
  });
  assert.deepEqual(h.renderedSeries, ['s-os']);

  // One-shot CBZ has NO download button and NO epub-mode toggle
  h.ctx.paintSeriesDetail('s-os-cbz', {
    ...oneShotReflow,
    series: { ...oneShotReflow.series, id: 's-os-cbz' },
    books: [{ id: 'b-os-cbz', name: 'Oneshot.cbz', size: '9 MB', epubLayout: '', fileDownloadUrl: '', media: { pagesCount: 32 } }],
    oneShotBookDetail: {
      archiveType: 'CBZ 漫画归档',
      epubLayout: '',
      fileDownloadUrl: '',
      book: { id: 'b-os-cbz', name: 'Oneshot.cbz', size: '9 MB', epubLayout: '', fileDownloadUrl: '', media: { pagesCount: 32 } },
      rawBookMeta: {},
    },
  }, []);
  assert.equal(h.doc.getElementById('btn-oneshot-download-epub'), null);
  assert.equal(h.doc.getElementById('btn-oneshot-epub-mode-toggle'), null);
  assert.ok(h.pageContent.querySelector('[data-oneshot-read-link]'));
});

test('EPUB UI CSS rules use theme CSS variables without hardcoded color literals', () => {
  for (const selector of ['.epub-notice', '.epub-notice.is-drm', '.book-poster-badges']) {
    const pos = cssSource.indexOf(`${selector} {`);
    assert.ok(pos >= 0, `missing CSS rule for ${selector}`);
    const block = cssSource.slice(pos, cssSource.indexOf('}', pos) + 1);
    assert.doesNotMatch(block, /#[0-9a-f]{3,8}\b|rgba?\(|hsla?\(/i, `${selector} must use theme CSS variables`);
  }
});
