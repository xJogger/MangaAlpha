const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');
const os = require('node:os');
const {
  UI_SRC_DIR,
  LEGACY_APP_JS,
  MAX_MODULE_LINES,
  listAppJSModules,
  readAppJSSource,
  checkAppJSBundle,
} = require('./ui-bundle.cjs');

const ROOT = path.resolve(__dirname, '..');
const APP_CSS_PATH = path.join(ROOT, 'internal/httpserver/static/ui/app.css');

const appSource = readAppJSSource();
const cssSource = fs.readFileSync(APP_CSS_PATH, 'utf8');

function extractSlice(startMarker, endMarker, source = appSource) {
  const start = source.indexOf(startMarker);
  if (start < 0) throw new Error(`missing start marker: ${startMarker}`);
  const end = source.indexOf(endMarker, start + startMarker.length);
  if (end < 0) throw new Error(`missing end marker: ${endMarker}`);
  return source.slice(start, end);
}

function decodeHTML(str) {
  return String(str)
    .replace(/&quot;/g, '"')
    .replace(/&#39;/g, "'")
    .replace(/&lt;/g, '<')
    .replace(/&gt;/g, '>')
    .replace(/&amp;/g, '&');
}

function parseTagAttrs(raw) {
  const attrs = {};
  const attrRe = /([a-zA-Z_:][\w:.-]*)(?:\s*=\s*(?:"([^"]*)"|'([^']*)'|([^\s"'>/]+)))?/g;
  let m;
  while ((m = attrRe.exec(raw)) !== null) {
    const key = m[1].toLowerCase();
    const val = m[2] !== undefined ? m[2] : (m[3] !== undefined ? m[3] : (m[4] !== undefined ? m[4] : ''));
    attrs[key] = decodeHTML(val);
  }
  return attrs;
}

function extractTagInnerHTML(html, openEndIndex, tagName) {
  const openTag = new RegExp(`<${tagName}\\b[^>]*>`, 'gi');
  const closeTag = new RegExp(`</${tagName}>`, 'gi');
  let depth = 1;
  let idx = openEndIndex;
  while (depth > 0 && idx < html.length) {
    openTag.lastIndex = idx;
    closeTag.lastIndex = idx;
    const nextOpen = openTag.exec(html);
    const nextClose = closeTag.exec(html);
    if (!nextClose) return html.slice(openEndIndex);
    if (nextOpen && nextOpen.index < nextClose.index) {
      depth += 1;
      idx = nextOpen.index + nextOpen[0].length;
    } else {
      depth -= 1;
      if (depth === 0) return html.slice(openEndIndex, nextClose.index);
      idx = nextClose.index + nextClose[0].length;
    }
  }
  return '';
}

function createFakeDOM() {
  const registry = new Map();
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
      open: Object.prototype.hasOwnProperty.call(attrMap, 'open'),
      value: attrMap.value !== undefined ? attrMap.value : (tag.toLowerCase() === 'input' && (attrMap.type || '').toLowerCase() === 'checkbox' ? 'on' : ''),
      name: attrMap.name || '',
      type: attrMap.type || '',
      textContent: '',
      title: attrMap.title || '',
      href: attrMap.href || '',
      src: attrMap.src || '',
      files: [],
      isConnected: true,
      _options: [],
      _hasSelectedOption: false,
      _listeners: {},
      _attrMap: attrMap,
      _instanceId: ++autoId,
      get id() {
        return attrMap.id || '';
      },
      set id(v) {
        attrMap.id = String(v || '');
        if (attrMap.id) registry.set(attrMap.id, el);
      },
      get innerHTML() {
        return html;
      },
      set innerHTML(val) {
        const markDisconnected = (nodes) => {
          for (const old of nodes) {
            old.isConnected = false;
            if (old.id && registry.get(old.id) === old) registry.delete(old.id);
            if (old.children && old.children.length > 0) markDisconnected(old.children);
          }
        };
        markDisconnected(childNodes);
        html = String(val || '');
        childNodes = [];
        const voidTags = new Set(['input', 'img', 'br', 'hr', 'meta', 'link']);
        const openStack = [{ el, tag: el.tagName.toLowerCase(), children: childNodes }];
        const tagRe = /<\/?([a-zA-Z0-9-]+)([^>]*)>/g;
        let m;
        while ((m = tagRe.exec(html)) !== null) {
          const full = m[0];
          const childTag = m[1].toLowerCase();
          const isClose = full.startsWith('</');
          if (isClose) {
            for (let i = openStack.length - 1; i >= 1; i -= 1) {
              if (openStack[i].tag === childTag) {
                const popped = openStack[i];
                openStack.length = i;
                if (childTag === 'select') {
                  const sel = popped.el;
                  if (sel._options.length > 0 && !sel._hasSelectedOption) {
                    sel.value = sel._options[0].value;
                  }
                }
                break;
              }
            }
            continue;
          }
          const childAttrs = parseTagAttrs(m[2] || '');
          if (childTag === 'option') {
            const optVal = Object.prototype.hasOwnProperty.call(childAttrs, 'value') ? childAttrs.value : '';
            const isSel = Object.prototype.hasOwnProperty.call(childAttrs, 'selected');
            for (let i = openStack.length - 1; i >= 1; i -= 1) {
              if (openStack[i].tag === 'select') {
                const sel = openStack[i].el;
                sel._options.push({ value: optVal, selected: isSel });
                if (isSel) {
                  sel.value = optVal;
                  sel._hasSelectedOption = true;
                }
                break;
              }
            }
            continue;
          }
          const child = makeElement(childTag, childAttrs);
          const parentEntry = openStack[openStack.length - 1];
          parentEntry.children.push(child);
          if (childAttrs.id) {
            registry.set(childAttrs.id, child);
          }
          const selfClosing = voidTags.has(childTag) || /\/>\s*$/.test(full);
          if (!selfClosing) {
            const inner = extractTagInnerHTML(html, m.index + full.length, childTag);
            child._setParsedInnerHTML(inner);
            if (childTag === 'textarea') {
              child.value = decodeHTML(inner);
            }
            openStack.push({ el: child, tag: childTag, children: child._rawChildren() });
          }
        }
      },
      _rawChildren() {
        return childNodes;
      },
      _setParsedInnerHTML(inner) {
        html = String(inner || '');
        el.textContent = decodeHTML(html.replace(/<[^>]*>/g, ''));
      },
      get children() {
        return childNodes;
      },
      get firstElementChild() {
        return childNodes[0] || null;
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
        if (lk === 'src') el.src = String(v);
      },
      getAttribute(k) {
        const lk = String(k).toLowerCase();
        return Object.prototype.hasOwnProperty.call(attrMap, lk) ? attrMap[lk] : null;
      },
      hasAttribute(k) {
        return Object.prototype.hasOwnProperty.call(attrMap, String(k).toLowerCase());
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
        return queryNodes(childNodes, selector);
      },
      querySelector(selector) {
        return this.querySelectorAll(selector)[0] || null;
      },
      closest() {
        return null;
      },
      contains() {
        return false;
      },
      scrollIntoView() {},
      focus() {},
      blur() {},
      remove() {
        el.isConnected = false;
      },
    };
    if (attrs.id) registry.set(attrs.id, el);
    return el;
  }

  function matchSingleSelector(el, rawSel) {
    const s = String(rawSel || '').trim();
    if (!s) return false;
    if (s.startsWith('#')) return el.getAttribute('id') === s.slice(1);
    if (s.startsWith('.')) return el.classList.contains(s.slice(1));
    const tagAttr = s.match(/^([a-zA-Z0-9-]+)?\[([^\]]+)\]$/);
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

  function matchesSelector(el, selector) {
    return String(selector || '')
      .split(',')
      .map((part) => part.trim())
      .filter(Boolean)
      .some((part) => matchSingleSelector(el, part));
  }

  function collectSubtree(nodes, out = []) {
    for (const node of nodes) {
      out.push(node);
      if (node.children && node.children.length > 0) {
        collectSubtree(node.children, out);
      }
    }
    return out;
  }

  function queryNodes(roots, selector) {
    const out = [];
    const seen = new Set();
    for (const node of collectSubtree(roots)) {
      if (matchesSelector(node, selector) && !seen.has(node._instanceId)) {
        seen.add(node._instanceId);
        out.push(node);
      }
    }
    return out;
  }

  const appEl = makeElement('main', { id: 'app' });
  appEl.innerHTML = '<main class="page-shell" id="page-content"></main>';
  const modalRoot = makeElement('div', { id: 'modal-root' });
  const confirmRoot = makeElement('div', { id: 'confirm-root' });
  const doc = {
    body: makeElement('body'),
    activeElement: null,
    getElementById(id) {
      if (id === 'app') return appEl;
      if (id === 'modal-root') return modalRoot;
      if (id === 'confirm-root') return confirmRoot;
      return registry.get(id) || null;
    },
    querySelectorAll(selector) {
      return queryNodes([appEl, modalRoot, confirmRoot], selector);
    },
    querySelector(selector) {
      return this.querySelectorAll(selector)[0] || null;
    },
    createElement(tag) {
      return makeElement(tag);
    },
  };

  return { doc, appEl, modalRoot, confirmRoot, makeElement };
}

function makeStorage(initial = {}) {
  const map = new Map(Object.entries(initial));
  return {
    _map: map,
    getItem(k) {
      return map.has(k) ? String(map.get(k)) : null;
    },
    setItem(k, v) {
      map.set(String(k), String(v));
    },
    removeItem(k) {
      map.delete(String(k));
    },
    keys() {
      return Array.from(map.keys());
    },
  };
}

class FakeFormData {
  constructor() {
    this._entries = [];
  }
  append(k, v) {
    this._entries.push([String(k), v]);
  }
  get(k) {
    const hit = this._entries.find(([name]) => name === k);
    return hit ? hit[1] : null;
  }
  entries() {
    return this._entries.slice();
  }
}

function createV34Harness(options = {}) {
  const { doc, appEl, modalRoot } = createFakeDOM();
  const storage = makeStorage(options.storage || {});
  const apiCalls = [];
  const xhrCalls = [];
  const toasts = [];
  const navigated = [];
  const observers = [];
  let currentPath = options.pathname || '/';
  let currentSearch = options.search || '';
  let pollScheduled = null;
  let stopPollCalls = 0;

  class FakeIntersectionObserver {
    constructor(cb, opts) {
      this.cb = cb;
      this.opts = opts;
      this.observed = [];
      this.disconnected = false;
      observers.push(this);
    }
    observe(target) {
      this.observed.push(target);
    }
    unobserve(target) {
      this.observed = this.observed.filter((t) => t !== target);
    }
    disconnect() {
      this.disconnected = true;
    }
    trigger(entries) {
      if (!this.disconnected) this.cb(entries);
    }
  }

  class FakeXMLHttpRequest {
    constructor() {
      this.headers = {};
      this.withCredentials = false;
      this.status = 200;
      this.responseText = '';
      this.upload = {};
      xhrCalls.push(this);
    }
    open(method, url, asyncFlag = true) {
      this.method = method;
      this.url = url;
      this.asyncFlag = asyncFlag;
    }
    setRequestHeader(k, v) {
      this.headers[k] = v;
    }
    send(body) {
      this.body = body;
      if (options.xhrHandler) {
        options.xhrHandler(this);
      } else {
        this.status = 200;
        this.responseText = JSON.stringify({ id: 'src-uploaded', name: 'Uploaded Source', schemaFormat: 'komga_sqlite_v1' });
        if (typeof this.onload === 'function') this.onload();
      }
    }
  }

  const prefsSlice = extractSlice('  const DISPLAY_PREFS = {', '  async function copyTextSafeGlobal(');
  const recoverySlice = extractSlice('  function recoverUserContext()', '  let modalScroll = null;');
  const xhrSlice = extractSlice('  function xhrUploadFormData(', '  // --- Action Menus ---');
  const actionMenuSlice = extractSlice('  // --- Action Menus ---', '  // --- Navigation ---');
  const homeHelperSlice = options.includeHome ? extractSlice('  const mergedWorks =', '  // --- Setup & Login Views ---') : '';
  const homeSlice = options.includeHome ? extractSlice('  function renderHome(', '  // --- Libraries Browse View ---') : '';
  const accountSlice = extractSlice('  // --- Personal Account Settings Page (/account) ---', '  // --- AI Agent One-Click Authorization Page (/agent-auth/:requestID) ---');
  const seriesDetailSlice = extractSlice('  // --- Series Detail View (/series/:id) ---', '  // --- Metadata Edit Modal ---');
  const bookDetailSlice = extractSlice('  // --- Book Detail View (/book/:id & /books/:id) ---', '  // --- Admin Console (/admin) ---');
  const adminOverviewSlice = options.includeAdminOverview ? extractSlice('  async function renderAdminOverview(', '  let sourcesRenderSeq = 0;') : '';
  const cryptSectionSlice = extractSlice('  function renderLibraryCryptSectionHTML(', '  function openWebDAVModal(');
  const adminLibsSlice = extractSlice('  // --- Admin Libraries Tab ---', '  async function browse115Drawer(');
  const scraperSlice = extractSlice('  // --- Admin Bangumi Scraper Center ---', '  // --- Admin Jobs Tab (Adaptive Polling ONLY when active!) ---');
  const adminJobsSlice = extractSlice('  // --- Admin Jobs Tab (Adaptive Polling ONLY when active!) ---', '  // --- Admin Cache & Settings Tab ---');
  const routerSlice = extractSlice('  // --- Router ---', '  route();\n})();');

  let currentRenderTarget = null;

  const ctx = {
    console,
    Date,
    Math,
    JSON,
    Number,
    String,
    Boolean,
    Array,
    Object,
    Map,
    Set,
    Promise,
    Error,
    AbortController,
    URLSearchParams,
    FormData: FakeFormData,
    XMLHttpRequest: options.disableXHR ? undefined : FakeXMLHttpRequest,
    IntersectionObserver: options.disableObserver ? undefined : FakeIntersectionObserver,
    navigator: { userAgent: 'Mozilla/5.0' },
    CSS: { escape: (s) => String(s).replace(/([^a-zA-Z0-9_-])/g, '\\$1') },
    THEME_MODE_KEY: 'fk115_theme_mode',
    WEEKDAY_NAMES: ['周日', '周一', '周二', '周三', '周四', '周五', '周六'],
    document: doc,
    localStorage: storage,
    setTimeout,
    clearTimeout,
    location: {
      get pathname() { return currentPath; },
      get search() { return currentSearch; },
      get origin() { return 'http://127.0.0.1:25600'; },
      get href() { return `http://127.0.0.1:25600${currentPath}${currentSearch}`; },
    },
    history: {
      replaceState(_s, _t, next) {
        const u = new URL(String(next), 'http://127.0.0.1:25600');
        currentPath = u.pathname;
        currentSearch = u.search;
      },
      pushState(_s, _t, next) {
        const u = new URL(String(next), 'http://127.0.0.1:25600');
        currentPath = u.pathname;
        currentSearch = u.search;
      },
    },
    window: {
      location: {
        get pathname() { return currentPath; },
        get search() { return currentSearch; },
        get origin() { return 'http://127.0.0.1:25600'; },
      },
      history: {
        replaceState(_s, _t, next) {
          const u = new URL(String(next), 'http://127.0.0.1:25600');
          currentPath = u.pathname;
          currentSearch = u.search;
        },
        pushState(_s, _t, next) {
          const u = new URL(String(next), 'http://127.0.0.1:25600');
          currentPath = u.pathname;
          currentSearch = u.search;
        },
      },
      scrollTo() {},
    },
    esc: (v) => (v == null ? '' : String(v)
      .replace(/&/g, '&amp;')
      .replace(/</g, '&lt;')
      .replace(/>/g, '&gt;')
      .replace(/"/g, '&quot;')
      .replace(/'/g, '&#39;')),
    fmtBytes: (n) => {
      const v = Number(n || 0);
      if (!v || v < 1024) return `${v || 0} B`;
      const units = ['KB', 'MB', 'GB', 'TB'];
      let size = v;
      for (const u of units) {
        size /= 1024;
        if (size < 1024 || u === 'TB') return `${size.toFixed(1)} ${u}`;
      }
      return `${v} B`;
    },
    fmtTime: (t) => String(t || '—'),
    fmtBgmCollectionType: () => '',
    renderSeriesTrackerBadge: () => '',
    providerLabel: (pt, acc) => (pt === 'webdav' && acc ? `WebDAV · ${acc}` : (pt === 'local' ? '本地 / SMB' : (pt === 'union' ? '联合库' : '115 网盘'))),
    pipelineStageLabel: (s) => String(s || ''),
    librarySourceText: (id) => {
      const lib = (ctx.state?.libraries || []).find((l) => l.id === id);
      return lib ? `${lib.name} · ${ctx.providerLabel(lib.providerType, lib.webdavAccountName)}` : '';
    },
    isAdminUser: () => Boolean(ctx.state?.auth?.isAdmin),
    formatScheduleSummary: () => '',
    safeRedirectTarget: (p) => (String(p || '').startsWith('/') ? String(p) : '/'),
    toast: (msg, kind = 'ok') => { toasts.push({ msg, kind }); },
    confirmModal: async () => (options.confirmResult !== undefined ? options.confirmResult : true),
    closeConfirmModal: () => {},
    openModal: ({ title, subheadHTML = '', bodyHTML = '', footHTML = '', onMount }) => {
      modalRoot.innerHTML = `<div class="modal-backdrop" id="modal-backdrop"><div class="modal-dialog"><div class="modal-head"><h3>${ctx.esc(title)}</h3></div>${subheadHTML ? `<div class="modal-subhead" id="modal-subhead">${subheadHTML}</div>` : ''}<div class="modal-body" id="modal-body">${bodyHTML}</div>${footHTML ? `<div class="modal-foot">${footHTML}</div>` : ''}</div></div>`;
      if (onMount) onMount(doc.getElementById('modal-body'));
    },
    closeModal: () => {
      modalRoot.innerHTML = '';
    },
    renderShell: (_active, html) => {
      appEl.innerHTML = `<main class="page-shell" id="page-content">${html}</main>`;
    },
    schedulePoll: (fn, ms) => { pollScheduled = { fn, ms }; ctx.state.pollFn = fn; },
    stopPolling: () => { pollScheduled = null; ctx.state.pollFn = null; stopPollCalls += 1; },
    updateFooterVersion: () => {},
    loadSeriesVersions: () => {},
    loadSeriesCollectionsBar: () => {},
    loadBookReadListsBar: () => {},
    renderMaintJobRows: () => '',
    bindMaintCancelButtons: () => {},
    openAddSeriesToCollectionModal: () => {},
    openAddBookToReadListModal: () => {},
    openMetadataEditModal: () => {},
    browse115Drawer: () => {},
    browseLocalDrawer: () => {},
    browseWebDAVDrawer: () => {},
    renderSetup: () => { currentRenderTarget = 'setup'; },
    renderLogin: () => { currentRenderTarget = 'login'; },
    renderHome: async () => { currentRenderTarget = 'home'; },
    renderLibraries: async (lid) => { currentRenderTarget = `libraries:${lid}`; },
    renderCollections: async () => { currentRenderTarget = 'collections'; },
    renderCollectionDetail: async (cid) => { currentRenderTarget = `collection:${cid}`; },
    renderReadLists: async () => { currentRenderTarget = 'readlists'; },
    renderReadListDetail: async (rid) => { currentRenderTarget = `readlist:${rid}`; },
    renderHistory: async () => { currentRenderTarget = 'history'; },
    renderAgentAuthPage: async () => { currentRenderTarget = 'agent-auth'; },
    renderAdmin: async () => { currentRenderTarget = 'admin'; },
    navigate: (target) => {
      navigated.push(String(target));
      const u = new URL(String(target), 'http://127.0.0.1:25600');
      currentPath = u.pathname;
      currentSearch = u.search;
    },
    routeSeq: 1,
    api: async (url, opts = {}) => {
      apiCalls.push({ url, method: (opts.method || 'GET').toUpperCase(), opts });
      if (options.apiHandler) {
        return options.apiHandler(url, opts, { ctx, apiCalls });
      }
      return {};
    },
  };
  if (options.disableObserver) delete ctx.IntersectionObserver;
  if (options.disableXHR) delete ctx.XMLHttpRequest;

  vm.createContext(ctx);
  vm.runInContext([prefsSlice, recoverySlice, xhrSlice, actionMenuSlice, 'this.state = state; this.DISPLAY_PREFS = DISPLAY_PREFS;'].join('\n'), ctx);

  if (options.auth) {
    Object.assign(ctx.state.auth, options.auth);
  } else {
    Object.assign(ctx.state.auth, {
      claimed: true,
      authenticated: true,
      userId: 'u-admin',
      username: 'admin',
      role: 'admin',
      isAdmin: true,
    });
  }

  if (options.includeAccount) vm.runInContext(accountSlice, ctx);
  if (options.includeHome) vm.runInContext(homeHelperSlice + '\n' + homeSlice, ctx);
  if (options.includeSeriesDetail) {
    const gridHelpers = options.includeHome ? '' : extractSlice('  function measureGridColumns(', '  function calcHomePosterVisibleCount(');
    vm.runInContext(gridHelpers + '\n' + seriesDetailSlice, ctx);
  }
  else vm.runInContext(extractSlice('  function currentUserId()', '  function isSeriesPath('), ctx);
  if (options.includeBookDetail) vm.runInContext(bookDetailSlice, ctx);
  if (options.includeAdminOverview) vm.runInContext(adminOverviewSlice, ctx);
  if (options.includeAdminLibraries) {
    const chainHelper = options.includeScraper ? '' : extractSlice('  function extNormalizeChain(', '  function extDeriveRepoPRURL(');
    vm.runInContext(chainHelper + '\n' + cryptSectionSlice + '\n' + adminLibsSlice, ctx);
  }
  if (options.includeScraper) vm.runInContext(scraperSlice, ctx);
  if (options.includeAdminJobs) vm.runInContext(adminJobsSlice, ctx);
  if (options.includeRouter) {
    vm.runInContext(routerSlice.replace('  let routeSeq = 0;', '  var routeSeq = 0;'), ctx);
  }

  return {
    ctx,
    doc,
    appEl,
    modalRoot,
    state: ctx.state,
    storage,
    apiCalls,
    xhrCalls,
    toasts,
    navigated,
    observers,
    getPollScheduled: () => pollScheduled,
    getStopPollCalls: () => stopPollCalls,
    getCurrentRenderTarget: () => currentRenderTarget,
    getCurrentPath: () => currentPath,
    getCurrentSearch: () => currentSearch,
    setLocation: (p, s = '') => { currentPath = p; currentSearch = s; },
  };
}

function flushMicrotasks() {
  return new Promise((resolve) => setTimeout(resolve, 0));
}

function makeSeriesFixture(seriesId, count) {
  return {
    series: { id: seriesId, booksCount: count, booksReadCount: 0, metadata: { title: seriesId } },
    originalName: seriesId,
    books: Array.from({ length: count }, (_, i) => ({
      id: seriesId + '-b' + (i + 1),
      name: 'Volume ' + (i + 1),
      metadata: { number: String(i + 1) },
    })),
  };
}

// ---------------------------------------------------------------------------
// 1. DISPLAY_PREFS.seriesBooksView & /account rendering
// ---------------------------------------------------------------------------
test('DISPLAY_PREFS seriesBooksView normalizes, serializes, persists, and renders in /account', async () => {
  const h = createV34Harness({
    includeAccount: true,
    auth: { claimed: true, authenticated: true, userId: 'u-1', username: 'alice', role: 'user', isAdmin: false },
    apiHandler: async (url, opts) => {
      if (url === '/api/v1/client-settings/user/list') {
        return {
          'webui.series.booksView': { value: 'cover', allowUnauthenticated: false },
        };
      }
      if (url === '/api/v1/client-settings/user' && opts.method === 'PATCH') {
        return null;
      }
      if (url === '/admin/api/me') {
        return {
          user: { id: 'u-1', username: 'alice', role: 'user', allowNsfw: false, showNsfw: false },
          authorizedLibraries: [],
          hiddenLibraryIds: [],
          visibleLibraries: [],
        };
      }
      if (url === '/admin/api/auth/api-keys' || url === '/admin/api/auth/sessions') return [];
      if (url.startsWith('/admin/api/bangumi/tracker')) return null;
      return {};
    },
  });

  // Validation & normalization
  const spec = h.ctx.DISPLAY_PREFS.seriesBooksView;
  assert.equal(spec.key, 'webui.series.booksView');
  assert.equal(h.ctx.normalizeDisplayPref(spec, 'COVER'), 'cover');
  assert.equal(h.ctx.normalizeDisplayPref(spec, 'invalid-val'), 'list');
  assert.equal(h.ctx.serializeDisplayPref(spec, 'cover'), 'cover');

  await h.ctx.ensureDisplayPrefs();
  assert.equal(h.ctx.displayPref('seriesBooksView'), 'cover');
  assert.equal(h.storage.getItem('fk115_display.u-1.seriesBooksView'), 'cover');

  await h.ctx.renderAccountPage();
  const select = h.doc.getElementById('disp-pref-seriesBooksView');
  assert.ok(select, 'expected #disp-pref-seriesBooksView in /account display preferences card');
  assert.equal(select.value, 'cover');
  assert.match(h.doc.getElementById('page-content').innerHTML, /系列默认卷视图/);
  assert.match(h.doc.getElementById('page-content').innerHTML, /列表模式/);
  assert.match(h.doc.getElementById('page-content').innerHTML, /封面模式/);

  select.value = 'list';
  await select.dispatch('change');
  const patchCall = h.apiCalls.find((c) => c.url === '/api/v1/client-settings/user' && c.method === 'PATCH');
  assert.ok(patchCall);
  assert.deepEqual(JSON.parse(JSON.stringify(patchCall.opts.body)), {
    'webui.series.booksView': { value: 'list' },
  });
  assert.equal(h.ctx.displayPref('seriesBooksView'), 'list');

  // resetDisplayPrefs clears override state too
  h.state.seriesBooksViewOverride = { seriesId: 's-1', mode: 'cover' };
  h.ctx.resetDisplayPrefs();
  assert.deepEqual(JSON.parse(JSON.stringify(h.state.seriesBooksViewOverride)), { seriesId: '', mode: '' });
  assert.equal(h.ctx.displayPref('seriesBooksView'), 'list');
});

// ---------------------------------------------------------------------------
// 2. Temporary series books view lifecycle across routes (zero persistence)
// ---------------------------------------------------------------------------
test('series temporary view override survives /series/A -> /book/b1 -> /series/A, resets on /series/B or other routes, and never writes client-settings/localStorage/query', async () => {
  const makeSeriesDetailPayload = (sid) => ({
    series: {
      id: sid,
      oneshot: false,
      booksCount: 2,
      booksReadCount: 0,
      booksInProgressCount: 0,
      metadata: { title: `系列 ${sid}`, status: 'ONGOING', genres: [], tags: [], alternateTitles: [] },
    },
    rawMeta: { coverSource: 'auto', authors: [] },
    originalName: `系列 ${sid}`,
    relativePath: `系列 ${sid}`,
    totalSize: '20 MB',
    library: { id: 'lib-1', name: '主库', providerType: '115', oneshotsDirectory: '' },
    books: [
      { id: `${sid}-b1`, name: 'Vol.01.cbz', size: '10 MB', number: 1, media: { pagesCount: 20 }, metadata: { title: '第 1 卷', number: '1' } },
      { id: `${sid}-b2`, name: 'Vol.02.cbz', size: '10 MB', number: 2, media: { pagesCount: 20 }, metadata: { title: '第 2 卷', number: '2' } },
    ],
    bookExtras: {},
  });

  const makeBookDetailPayload = (bid, sid) => ({
    book: {
      id: bid,
      name: 'Vol.01.cbz',
      size: '10 MB',
      media: { pagesCount: 20 },
      metadata: { title: '第 1 卷', number: '1', numberSort: 1, authors: [], tags: [], links: [] },
    },
    rawBookMeta: { coverSource: 'auto', comicInfoStatus: '' },
    seriesId: sid,
    seriesTitle: `系列 ${sid}`,
    originalSeries: `系列 ${sid}`,
    libraryId: 'lib-1',
    libraryName: '主库',
    providerType: '115',
    archiveType: 'CBZ',
    relativePath: `系列 ${sid}/Vol.01.cbz`,
    indexStatus: '20 页（已建索引）',
    downloadSpeed: '—',
  });

  const h = createV34Harness({
    includeSeriesDetail: true,
    includeBookDetail: true,
    includeRouter: true,
    pathname: '/series/A',
    apiHandler: async (url) => {
      if (url === '/admin/api/auth/status') {
        return { claimed: true, authenticated: true, userId: 'u-admin', username: 'admin', role: 'admin', isAdmin: true };
      }
      if (url === '/api/v1/client-settings/user/list') {
        return { 'webui.series.booksView': { value: 'list' } };
      }
      if (url.split('?')[0] === '/admin/api/series/A/detail') return makeSeriesDetailPayload('A');
      if (url.split('?')[0] === '/admin/api/series/B/detail') return makeSeriesDetailPayload('B');
      if (url === '/admin/api/books/A-b1/detail') return makeBookDetailPayload('A-b1', 'A');
      if (url.startsWith('/admin/api/maintenance-jobs')) return [];
      return {};
    },
  });

  // 1. Enter /series/A -> starts in global default 'list'
  await h.ctx.route();
  assert.ok(h.doc.getElementById('series-books-body').querySelector('.volume-list'), 'should start in list view');

  // 2. Toggle temporarily to 'cover' -> zero API / localStorage / query changes, only #series-books-body updates
  const callsBeforeToggle = h.apiCalls.length;
  const lsBeforeToggle = h.storage.getItem('fk115_display.u-admin.seriesBooksView');
  const coverBtn = h.doc.getElementById('page-content').querySelector('button[data-books-view="cover"]');
  assert.ok(coverBtn);
  coverBtn.onclick();
  assert.equal(h.apiCalls.length, callsBeforeToggle, 'temporary toggle must make zero network requests');
  assert.equal(h.getCurrentSearch(), '', 'temporary toggle must not mutate URL query');
  assert.equal(h.storage.getItem('fk115_display.u-admin.seriesBooksView'), lsBeforeToggle, 'temporary toggle must not overwrite localStorage');
  assert.ok(h.doc.getElementById('series-books-body').querySelector('.series-books-cover-grid'));

  // 3. Navigate to /book/A-b1 -> override stays intact
  h.setLocation('/book/A-b1');
  await h.ctx.route();
  assert.deepEqual(JSON.parse(JSON.stringify(h.state.seriesBooksViewOverride)), { seriesId: 'A', mode: 'cover' });

  // 4. Navigate back to /series/A -> retains temporary 'cover' mode
  h.setLocation('/series/A');
  await h.ctx.route();
  assert.ok(h.doc.getElementById('series-books-body').querySelector('.series-books-cover-grid'), 'returning to /series/A must preserve temporary cover mode');

  // 5. Navigate to /series/B -> clears override and falls back to global 'list'
  h.setLocation('/series/B');
  await h.ctx.route();
  assert.deepEqual(JSON.parse(JSON.stringify(h.state.seriesBooksViewOverride)), { seriesId: '', mode: '' });
  assert.ok(h.doc.getElementById('series-books-body').querySelector('.volume-list'), '/series/B must fall back to global default list view');

  // 6. Toggle cover on B, then visit /libraries -> clears override
  h.doc.getElementById('page-content').querySelector('button[data-books-view="cover"]').onclick();
  assert.equal(h.state.seriesBooksViewOverride.seriesId, 'B');
  h.setLocation('/libraries');
  await h.ctx.route();
  assert.deepEqual(JSON.parse(JSON.stringify(h.state.seriesBooksViewOverride)), { seriesId: '', mode: '' });

  // Verify zero PATCH /api/v1/client-settings/user calls happened anywhere
  assert.equal(
    h.apiCalls.filter((c) => c.url === '/api/v1/client-settings/user').length,
    0,
  );
});

// ---------------------------------------------------------------------------
// 3. Cover mode 60-volume batching, IntersectionObserver lazy loading & bounded batch read/unread
// ---------------------------------------------------------------------------
test('series cover mode renders 60 books per batch with IntersectionObserver lazy covers and bounded-concurrency batch read/unread', async () => {
  const books = Array.from({ length: 130 }, (_, i) => {
    const idx = i + 1;
    return {
      id: `b-${idx}`,
      name: `Vol.${String(idx).padStart(3, '0')}.cbz`,
      size: '15 MB',
      number: idx,
      media: { pagesCount: 100 },
      readProgress: idx <= 2 ? { page: 100, completed: true } : null,
      metadata: { title: `第 ${idx} 卷`, number: String(idx) },
    };
  });

  const detail = {
    series: { id: 's-long', oneshot: false, booksCount: 130, booksReadCount: 2, booksInProgressCount: 0, metadata: { title: '长篇连载', status: 'ONGOING', genres: [], tags: [], alternateTitles: [] } },
    rawMeta: { coverSource: 'auto', authors: [] },
    originalName: '长篇连载',
    relativePath: '长篇连载',
    totalSize: '1.9 GB',
    library: { id: 'lib-1', name: '主库', providerType: 'local' },
    books,
    bookExtras: {
      'b-1': { comicInfoStatus: 'parsed', coverSource: 'custom', hasCustomCover: true },
    },
  };

  let inFlight = 0;
  let maxInFlight = 0;
  const h = createV34Harness({
    includeSeriesDetail: true,
    pathname: '/series/s-long',
    storage: { 'fk115_display.u-admin.seriesBooksView': 'cover' },
    apiHandler: async (url, opts) => {
      if (url.includes('/read-progress')) {
        inFlight += 1;
        if (inFlight > maxInFlight) maxInFlight = inFlight;
        await new Promise((r) => setTimeout(r, 8));
        inFlight -= 1;
        return null;
      }
      return {};
    },
  });
  h.state.displayPrefs.seriesBooksView = 'cover';

  h.ctx.paintSeriesDetail('s-long', detail, []);

  // First batch renders 60 cards + IntersectionObserver on data-src images
  let cards = h.doc.getElementById('series-books-body').querySelectorAll('.book-poster-card');
  assert.equal(cards.length, 60);
  assert.match(h.doc.getElementById('series-books-more-bar').innerHTML, /已显示 <strong>60<\/strong> \/ 130 卷/);

  assert.equal(h.observers.length, 1);
  assert.equal(h.observers[0].observed.length, 60);
  const firstImg = cards[0].querySelector('img');
  assert.equal(firstImg.getAttribute('src'), null, 'lazy cover must not set src before intersection');
  assert.match(firstImg.getAttribute('data-src'), /^\/api\/v1\/books\/b-1\/thumbnail\?(?:u=[^&]+&)?v=/);

  // Simulate intersecting first 2 images
  h.observers[0].trigger([
    { isIntersecting: true, target: firstImg },
    { isIntersecting: false, target: cards[1].querySelector('img') },
  ]);
  assert.match(firstImg.getAttribute('src'), /^\/api\/v1\/books\/b-1\/thumbnail\?(?:u=[^&]+&)?v=/);
  assert.equal(firstImg.getAttribute('data-src'), null);
  assert.equal(cards[1].querySelector('img').getAttribute('src'), null);

  // Load more 60 -> 120
  h.doc.getElementById('btn-books-load-more').onclick();
  assert.equal(h.observers[0].disconnected, true, 'previous observer must disconnect on batch re-render');
  cards = h.doc.getElementById('series-books-body').querySelectorAll('.book-poster-card');
  assert.equal(cards.length, 120);
  assert.match(h.doc.getElementById('series-books-more-bar').innerHTML, /已显示 <strong>120<\/strong> \/ 130 卷/);

  // Batch select mode: select 10 books -> mark read with bounded concurrency (<= 4) -> partial refresh
  h.doc.getElementById('btn-books-batch-toggle').onclick();
  const cbs = h.doc.getElementById('series-books-body').querySelectorAll('input[data-book-select]');
  assert.equal(cbs.length, 120);
  for (let i = 2; i < 12; i += 1) {
    cbs[i].checked = true;
    cbs[i].onchange();
  }
  assert.equal(h.doc.getElementById('series-books-selected-count').textContent, '10');

  const callsBeforeBatch = h.apiCalls.length;
  await h.doc.getElementById('btn-books-batch-read').onclick();
  assert.ok(maxInFlight > 1 && maxInFlight <= 4, `expected bounded concurrency 2..4, got ${maxInFlight}`);
  const batchCalls = h.apiCalls.slice(callsBeforeBatch);
  assert.equal(batchCalls.length, 10);
  assert.ok(batchCalls.every((c) => c.method === 'PATCH' && c.url.endsWith('/read-progress') &&
    c.opts.body.completed === true && c.opts.headers['X-FK115-User-Id'] === 'u-admin'));
  // Partial refresh keeps 120 rendered books and updates b-3..b-12 to read
  assert.equal(h.doc.getElementById('series-books-body').querySelectorAll('.book-poster-card').length, 120);
  assert.equal(detail.books[2].readProgress.completed, true);

  // Select all visible (120) -> clear selection -> pick 2 -> batch unread (DELETE)
  h.doc.getElementById('btn-books-select-all').onclick();
  assert.equal(h.doc.getElementById('series-books-selected-count').textContent, '120');
  h.doc.getElementById('btn-books-select-clear').onclick();
  assert.equal(h.doc.getElementById('series-books-selected-count').textContent, '0');

  const cbsAfter = h.doc.getElementById('series-books-body').querySelectorAll('input[data-book-select]');
  cbsAfter[0].checked = true;
  cbsAfter[0].onchange();
  cbsAfter[1].checked = true;
  cbsAfter[1].onchange();
  await h.doc.getElementById('btn-books-batch-unread').onclick();
  const deleteCalls = h.apiCalls.filter((c) => c.method === 'DELETE' && c.url.endsWith('/read-progress'));
  assert.equal(deleteCalls.length, 2);
  assert.ok(deleteCalls.every((c) => c.opts.headers['X-FK115-User-Id'] === 'u-admin'));
  assert.equal(detail.books[0].readProgress, null);

  // Fallback without IntersectionObserver sets src directly with loading="lazy"
  const hNoIO = createV34Harness({
    includeSeriesDetail: true,
    disableObserver: true,
  });
  hNoIO.state.displayPrefs.seriesBooksView = 'cover';
  hNoIO.ctx.paintSeriesDetail('s-long', detail, []);
  const fallbackImg = hNoIO.doc.getElementById('series-books-body').querySelector('img');
  assert.match(fallbackImg.getAttribute('src'), /^\/api\/v1\/books\/b-1\/thumbnail\?(?:u=[^&]+&)?v=/);
  assert.equal(fallbackImg.getAttribute('loading'), 'lazy');
});

for (const [cause, method] of [['account change', 'PATCH'], ['logout', 'DELETE'],
  ['route change', 'PATCH'], ['series change', 'DELETE'], ['409', 'DELETE']]) {
  test('seven-column series cover grids fetch and reveal full rows', async () => {
  const books = Array.from({ length: 130 }, (_, i) => ({
    id: `book-${i}`, name: `Vol.${i + 1}`, number: i + 1, media: { pagesCount: 40 },
  }));
  const detailRequests = [];
  const h = createV34Harness({
    includeSeriesDetail: true,
    pathname: '/series/wide',
    apiHandler: async (url) => {
      if (!url.startsWith('/admin/api/series/wide/detail?')) return [];
      const params = new URLSearchParams(url.split('?')[1]);
      const offset = Number(params.get('booksOffset'));
      const limit = Number(params.get('booksLimit'));
      detailRequests.push([offset, limit]);
      const slice = { books: books.slice(offset, offset + limit), bookExtras: {}, hasMoreBooks: offset + limit < books.length };
      if (params.has('booksOnly')) return slice;
      return {
        ...slice,
        booksTotal: books.length,
        series: { id: 'wide', booksCount: books.length, metadata: { title: '长篇' } },
        library: { id: 'lib-1', name: '主库', providerType: 'local' },
      };
    },
  });
  const renderShell = h.ctx.renderShell;
  h.ctx.window.innerWidth = 1350;
  h.ctx.renderShell = (nav, html) => {
    renderShell(nav, html);
    h.doc.getElementById('page-content').clientWidth = 1324;
    const measure = h.doc.getElementById('series-books-measure');
    if (measure) measure.clientWidth = 1250;
  };
  h.state.displayPrefs.seriesBooksView = 'cover';
  assert.equal(await h.ctx.renderSeriesDetail('wide'), true);
  const count = () => h.doc.getElementById('series-books-body').querySelectorAll('.book-poster-card').length;
  assert.equal(count(), 56);
  assert.match(h.doc.getElementById('btn-books-load-more').textContent, /加载更多 56 卷/);
  await h.doc.getElementById('btn-books-load-more').onclick();
  assert.equal(count(), 112);
  await h.doc.getElementById('btn-books-load-more').onclick();
  assert.equal(count(), 130);
  assert.deepEqual(detailRequests, [[0, 56], [56, 56], [112, 18]]);
});

test('batch read progress stops dispatch on ' + cause, async () => {
    const h = createV34Harness({ includeSeriesDetail: true, pathname: '/series/work' });
    let refreshes = 0;
    h.ctx.route = () => { refreshes += 1; };
    vm.runInContext(extractSlice('  async function api(url, opts = {}) {', '  let modalScroll = null;'), h.ctx);
    const requests = [];
    h.ctx.fetch = (url, opts) => {
      if (url.startsWith('/admin/api/maintenance-jobs?')) return Promise.resolve(Response.json([]));
      const { promise, resolve } = Promise.withResolvers();
      requests.push({ url, opts, resolve });
      if (requests.length > 4) resolve(new Response(null, { status: 204 }));
      return promise;
    };
    h.ctx.paintSeriesDetail('work', makeSeriesFixture('work', 8), []);
    h.doc.getElementById('btn-books-batch-toggle').onclick();
    h.doc.getElementById('btn-books-select-all').onclick();
    const pending = h.doc.getElementById(method === 'PATCH' ? 'btn-books-batch-read' : 'btn-books-batch-unread').onclick();
    assert.equal(requests.length, 4);

    if (cause === 'account change') h.state.auth.userId = 'new-user';
    if (cause === 'logout') h.state.auth.authenticated = false;
    if (cause === 'route change') h.ctx.routeSeq += 1;
    if (cause === 'series change') h.setLocation('/series/another');
    if (cause === '409') {
      requests[0].resolve(Response.json({ error: 'USER_CONTEXT_MISMATCH' }, { status: 409 }));
      await flushMicrotasks();
      assert.equal(refreshes, 1);
    }
    requests.slice(cause === '409' ? 1 : 0, 4).forEach(({ resolve }) => {
      resolve(new Response(null, { status: 204 }));
    });
    await pending;
    assert.equal(requests.length, 4);
    assert.ok(requests.every(({ opts }) => opts.method === method && opts.headers['X-FK115-User-Id'] === 'u-admin'));
  });
}

for (const completed of [true, false]) {
  for (const navigateAway of [true, false]) {
    test(`single-volume ${completed ? 'read' : 'unread'} resync ${navigateAway ? 'stops after navigation' : 'preserves loaded volumes'}`, async () => {
      const large = !completed && !navigateAway;
      const total = large ? 650 : 130;
      const loaded = large ? 540 : 120;
      const fixture = makeSeriesFixture('work', total);
      const book = fixture.books[large ? 525 : 75];
      if (!completed) book.readProgress = { completed: true, page: 10 };
      const write = Promise.withResolvers();
      const h = createV34Harness({
        includeSeriesDetail: true,
        pathname: '/series/work',
        apiHandler: async (url, opts) => {
          if (url.endsWith('/read-progress')) {
            assert.equal(opts.method, completed ? 'PATCH' : 'DELETE');
            assert.equal(opts.isCurrent(), true);
            await write.promise;
            book.readProgress = completed ? { completed: true, page: 10 } : null;
            return null;
          }
          if (url.includes('/detail?')) {
            const query = new URLSearchParams(url.split('?')[1]);
            const offset = Number(query.get('booksOffset'));
            const limit = Number(query.get('booksLimit'));
            const books = fixture.books.slice(offset, offset + limit);
            return { ...fixture, books, bookExtras: {}, booksTotal: total, hasMoreBooks: offset + limit < total };
          }
          return [];
        },
      });
      await h.ctx.renderSeriesDetail('work');
      for (let count = 60; count < loaded; count += 60) {
        await h.doc.getElementById('btn-books-load-more').onclick();
      }
      h.doc.getElementById('btn-books-batch-toggle').onclick();
      const body = h.doc.getElementById('series-books-body');
      const selector = `input[data-book-select="${book.id}"]`;
      const checkbox = body.querySelector(selector);
      checkbox.checked = true;
      checkbox.onchange();
      h.state.seriesBooks.selectedBookIds.add('removed-volume');
      const button = (read) => `button[data-book-${read ? 'read' : 'unread'}="${book.id}"]`;
      const pending = body.querySelector(button(completed)).onclick();
      if (navigateAway) {
        h.setLocation('/series/another');
        h.ctx.routeSeq += 1;
        h.ctx.paintSeriesDetail('another', makeSeriesFixture('another', 1), []);
      }
      write.resolve();
      await pending;
      const detailCalls = h.apiCalls.filter(({ url }) => url.includes('/work/detail?') && url.includes('includeMaint=0'));
      const currentBody = h.doc.getElementById('series-books-body');
      if (navigateAway) {
        assert.equal(detailCalls.length, 1);
        assert.ok(currentBody.querySelector('[data-book-row="another-b1"]'));
      } else {
        assert.equal(detailCalls.length, 2);
        assert.match(detailCalls[1].url, new RegExp(`booksLimit=${Math.min(loaded, 500)}&`));
        if (large) {
          const lastPage = h.apiCalls.filter(({ url }) => url.includes('booksOnly=1')).at(-1);
          assert.match(lastPage.url, /booksOnly=1&booksLimit=40&booksOffset=500/);
        }
        assert.equal(currentBody.querySelectorAll('[data-book-row]').length, loaded);
        assert.ok(currentBody.querySelector(button(!completed)));
        assert.equal(currentBody.querySelector(selector).checked, true);
        assert.deepEqual(Array.from(h.state.seriesBooks.selectedBookIds), [book.id]);
      }
    });
  }
}

test('batch marking an earlier volume read keeps Continue Reading on the newest active volume', async () => {
  const h = createV34Harness({ includeSeriesDetail: true, pathname: '/series/work' });
  const detail = makeSeriesFixture('work', 5);
  detail.books[1].readProgress = { page: 3, completed: false, lastModified: '2026-01-01T00:00:00.001Z' };
  detail.books[3].readProgress = { page: 4, completed: false, lastModified: '2026-01-01T00:00:00.002Z' };
  detail.books[4].readProgress = { page: 9, completed: false, lastModified: '2026-01-01T00:00:00.003Z' };
  detail.startTarget = { bookId: 'work-b5', bookName: 'Volume 5', page: 9, inProgress: true };
  h.ctx.paintSeriesDetail('work', detail, []);
  h.doc.getElementById('btn-books-batch-toggle').onclick();
  const first = h.doc.getElementById('series-books-body').querySelector('input[data-book-select="work-b1"]');
  first.checked = true;
  first.onchange();
  await h.doc.getElementById('btn-books-batch-read').onclick();
  assert.match(h.doc.getElementById('series-actions').innerHTML, /work-b5\?page=9/);
  detail.books[1].readProgress.lastModified = detail.books[4].readProgress.lastModified;
  assert.equal(h.ctx.pickStartBook(detail.books).book.id, 'work-b2');
});

test('a batch update preserves an unaffected Continue Reading target on an unloaded page', async () => {
  const h = createV34Harness({ includeSeriesDetail: true, pathname: '/series/work' });
  const detail = makeSeriesFixture('work', 60);
  detail.booksTotal = 130;
  detail.hasMoreBooks = true;
  detail.startTarget = { bookId: 'work-b82', bookName: 'Volume 82', page: 9, inProgress: true };
  h.ctx.paintSeriesDetail('work', detail, []);
  h.doc.getElementById('btn-books-batch-toggle').onclick();
  const first = h.doc.getElementById('series-books-body').querySelector('input[data-book-select="work-b1"]');
  first.checked = true;
  first.onchange();
  await h.doc.getElementById('btn-books-batch-read').onclick();
  assert.match(h.doc.getElementById('series-actions').innerHTML, /work-b82\?page=9/);
  assert.equal(h.apiCalls.some(({ url }) => url.includes('/work/detail?')), false);
});

test('series maintenance repaint preserves loaded batches, selections and an in-flight batch', async () => {
  const seriesID = 'work';
  const queued = { id: 'maintenance', status: 'queued', totalItems: 130 };
  const finished = { id: queued.id, status: 'success', totalItems: 130, processedItems: 130, generatedCount: 130 };
  const batchWrite = Promise.withResolvers();
  let userId = 'u-admin';
  const h = createV34Harness({
    includeSeriesDetail: true,
    includeRouter: true,
    pathname: '/series/work',
    apiHandler: async (url) => {
      if (url === '/admin/api/auth/status') return { claimed: true, authenticated: true, isAdmin: true, userId };
      if (url.startsWith('/admin/api/maintenance-jobs')) return [finished];
      if (url.endsWith('/read-progress')) return batchWrite.promise;
      if (url.split('?')[0] === '/admin/api/series/work/detail') return makeSeriesFixture(seriesID, 130);
      if (url.split('?')[0] === '/admin/api/series/another/detail') return makeSeriesFixture('another', 130);
      return {};
    },
  });
  h.ctx.paintSeriesDetail(seriesID, makeSeriesFixture(seriesID, 130), [queued]);
  h.doc.getElementById('btn-books-load-more').onclick();
  h.doc.getElementById('btn-books-batch-toggle').onclick();
  const firstBody = h.doc.getElementById('series-books-body');
  const select = firstBody.querySelectorAll('input[data-book-select]')[75];
  select.checked = true;
  select.onchange();
  const pending = h.doc.getElementById('btn-books-batch-read').onclick();

  await h.getPollScheduled().fn();
  assert.equal(h.getPollScheduled(), null);
  const refreshedBody = h.doc.getElementById('series-books-body');
  assert.notEqual(refreshedBody, firstBody);
  assert.equal(refreshedBody.querySelectorAll('input[data-book-select]').length, 120);
  assert.equal(refreshedBody.querySelectorAll('input[data-book-select]')[75].checked, true);
  assert.equal(h.doc.getElementById('btn-books-batch-toggle').textContent, '退出批量选择');
  assert.equal(h.doc.getElementById('btn-books-batch-read').disabled, true);
  assert.equal(h.state.seriesBooks.batchBusy, true);
  await h.doc.getElementById('btn-books-batch-read').onclick();
  assert.equal(h.apiCalls.filter(({ url }) => url.endsWith('/read-progress')).length, 1);

  batchWrite.resolve(null);
  await pending;
  assert.equal(h.state.seriesBooks.batchBusy, false);
  assert.ok(refreshedBody.querySelector('button[data-book-unread="work-b76"]'));
  assert.equal(refreshedBody.querySelectorAll('input[data-book-select]')[75].checked, false);
  assert.equal(refreshedBody.querySelectorAll('input[data-book-select]').length, 120);

  userId = 'another-user';
  await h.ctx.route();
  assert.equal(h.doc.getElementById('btn-books-batch-toggle').textContent, '批量选择');
  assert.match(h.doc.getElementById('series-books-more-bar').innerHTML, /<strong>60<\/strong> \/ 130/);
  h.doc.getElementById('btn-books-load-more').onclick();
  h.doc.getElementById('btn-books-batch-toggle').onclick();
  h.doc.getElementById('btn-books-select-all').onclick();
  h.setLocation('/series/another');
  await h.ctx.route();
  assert.equal(h.doc.getElementById('btn-books-batch-toggle').textContent, '批量选择');
  assert.match(h.doc.getElementById('series-books-more-bar').innerHTML, /<strong>60<\/strong> \/ 130/);
  assert.equal(h.state.seriesBooks.selectedBookIds.size, 0);
});

test('series and admin maintenance rows render DTO progress, error lists, and all statuses', () => {
  const h = createV34Harness({ includeSeriesDetail: true, includeAdminJobs: true });
  const jobs = [
    { id: 'waiting', status: 'queued', totalItems: 12, processedItems: 0 },
    { id: 'active', status: 'running', totalItems: 12, processedItems: 7, generatedCount: 5, skippedCount: 1, failedCount: 1, errors: ['第 2 卷：读取失败 <fixture>'] },
    { id: 'done', status: 'success', totalItems: 12, processedItems: 12, succeededItems: 10, skippedItems: 2, failedItems: 0 },
    { id: 'partial', status: 'partial', totalItems: 12, processedItems: 12, generatedCount: 10, skippedCount: 1, failedCount: 1 },
    { id: 'failed', status: 'failed', totalItems: 2, processedItems: 2, failedCount: 2, errors: ['索引损坏', '图片不可用'] },
    { id: 'canceled', status: 'canceled', totalItems: 12, processedItems: 3 },
  ];
  h.ctx.paintSeriesDetail('work', makeSeriesFixture('work', 12), jobs);
  const seriesJobs = h.doc.getElementById('series-maint-jobs').innerHTML;
  const adminBody = h.doc.createElement('div');
  h.ctx.paintAdminJobs(adminBody, [], [], [], jobs);
  for (const html of [seriesJobs, adminBody.innerHTML]) {
    assert.doesNotMatch(html, /0\/0/);
    assert.match(html, /7\/12 · 成功 5 · 跳过 1 · 失败 1/);
    assert.match(html, /12\/12 · 成功 10 · 跳过 2 · 失败 0/);
    assert.match(html, /<li>第 2 卷：读取失败 &lt;fixture&gt;<\/li>/);
    assert.match(html, /<li>索引损坏<\/li><li>图片不可用<\/li>/);
    for (const label of ['排队中', '运行中', '已完成', '部分成功', '失败', '已取消']) {
      assert.ok(html.includes('>' + label + '</span>'));
    }
    assert.deepEqual([...html.matchAll(/data-cancel-maint="([^"]+)"/g)].map((m) => m[1]), ['waiting', 'active']);
  }
});

test('admin jobs renders storage source badges across pipeline, scan, and cover tables plus union refresh badge', () => {
  const h = createV34Harness({ includeAdminJobs: true });
  const adminBody = h.doc.createElement('div');
  h.ctx.paintAdminJobs(
    adminBody,
    [
      { id: 'p1', libraryId: 'lib-wd', libraryName: 'Alpha', providerType: 'webdav', webdavAccountName: 'RemoteDrive', triggerType: 'manual', stage: 'scan', status: 'running' },
    ],
    [
      { id: 's1', libraryId: 'lib-115', libraryName: 'Alpha', providerType: '115', triggerType: 'manual', status: 'success', directoriesSeen: 3, seriesSeen: 5, booksSeen: 20 },
      { id: 's2', libraryId: 'lib-union', libraryName: 'Alpha Union', providerType: 'union', triggerType: 'union_refresh', status: 'running', seriesSeen: 12, booksSeen: 88 },
    ],
    [
      { id: 'c1', libraryId: 'lib-local', libraryName: 'Alpha', providerType: 'local', status: 'success', processedSeries: 4, totalSeries: 4, generatedCount: 4, skippedCount: 0, failedCount: 0 },
    ],
    [],
  );
  const html = adminBody.innerHTML;
  assert.match(html, /<strong>Alpha<\/strong>\s*<span class="badge">WebDAV · RemoteDrive<\/span>/);
  assert.match(html, /<strong>Alpha<\/strong>\s*<span class="badge">115 网盘<\/span>/);
  assert.match(html, /<strong>Alpha Union<\/strong>\s*<span class="badge">联合库<\/span>\s*<span class="badge badge-accent">合并刷新<\/span>/);
  assert.match(html, /合并系列 12 · 单册 88/);
  assert.match(html, /目录 3 · 系列 5 · 单册 20/);
  assert.match(html, /<strong>Alpha<\/strong>\s*<span class="badge">本地 \/ SMB<\/span>/);
});

// ---------------------------------------------------------------------------
// 4. Single-volume series One-shot toggle & batch maintenance job modals
// ---------------------------------------------------------------------------
test('series detail exposes One-shot toggle when canToggleOneShot=true, read-only badge when fileBackedOneShot=true, and batch maintenance modals', async () => {
  const h = createV34Harness({
    includeSeriesDetail: true,
    pathname: '/series/s-one',
    apiHandler: async (url, opts) => {
      if (url.split('?')[0] === '/admin/api/series/s-one/detail') {
        return {
          series: { id: 's-one', oneshot: true, booksCount: 1, booksReadCount: 0, booksInProgressCount: 0, metadata: { title: '短篇集', status: 'ENDED', genres: [], tags: [], alternateTitles: [] } },
          rawMeta: { coverSource: 'auto', authors: [] },
          originalName: '短篇集',
          relativePath: '短篇集',
          totalSize: '25 MB',
          oneShotOverride: true,
          fileBackedOneShot: false,
          effectiveOneShot: true,
          canToggleOneShot: true,
          library: { id: 'lib-1', name: '主库', providerType: 'local', oneshotsDirectory: '_oneshots' },
          books: [{ id: 'b-one', name: 'OneShot.cbz', size: '25 MB', number: 1, media: { pagesCount: 40 } }],
          bookExtras: {},
        };
      }
      if (url.startsWith('/admin/api/maintenance-jobs?')) return [];
      return {};
    },
  });

  // 1. Toggleable single-volume series
  h.ctx.paintSeriesDetail('s-one', {
    series: { id: 's-one', oneshot: false, booksCount: 1, booksReadCount: 0, booksInProgressCount: 0, metadata: { title: '短篇集', status: 'ONGOING', genres: [], tags: [], alternateTitles: [] } },
    rawMeta: { coverSource: 'auto', authors: [] },
    originalName: '短篇集',
    relativePath: '短篇集',
    totalSize: '25 MB',
    oneShotOverride: false,
    fileBackedOneShot: false,
    effectiveOneShot: false,
    canToggleOneShot: true,
    library: { id: 'lib-1', name: '主库', providerType: 'local' },
    books: [{ id: 'b-one', name: 'OneShot.cbz', size: '25 MB', number: 1, media: { pagesCount: 40 } }],
    bookExtras: {},
  }, []);

  const toggle = h.doc.getElementById('series-oneshot-toggle');
  assert.ok(toggle);
  assert.equal(toggle.getAttribute('aria-pressed'), 'false');
  assert.match(toggle.textContent, /未开启/);
  await toggle.onclick();

  const patchOneshot = h.apiCalls.find((c) => c.url === '/admin/api/series/s-one/oneshot' && c.method === 'PATCH');
  assert.ok(patchOneshot);
  assert.deepEqual(JSON.parse(JSON.stringify(patchOneshot.opts.body)), { oneShotOverride: true });
  await flushMicrotasks();

  // 2. File-backed one-shot shows read-only badge, hides redundant 1-item volume list, and has no toggle
  h.ctx.routeSeq += 1;
  h.ctx.paintSeriesDetail('s-file', {
    series: { id: 's-file', oneshot: true, booksCount: 1, booksReadCount: 0, booksInProgressCount: 0, metadata: { title: '文件单篇', status: 'ENDED', genres: [], tags: [], alternateTitles: [] } },
    rawMeta: { coverSource: 'auto', authors: [] },
    originalName: '文件单篇',
    relativePath: '_oneshots/文件单篇.cbz',
    totalSize: '12 MB',
    oneShotOverride: false,
    fileBackedOneShot: true,
    effectiveOneShot: true,
    canToggleOneShot: false,
    library: { id: 'lib-1', name: '主库', providerType: 'local', oneshotsDirectory: '_oneshots' },
    books: [{ id: 'b-file', name: '文件单篇.cbz', size: '12 MB', number: 1, media: { pagesCount: 30 } }],
    bookExtras: {},
  }, []);
  const fileOneShotPage = h.doc.getElementById('page-content');
  assert.equal(h.doc.getElementById('series-oneshot-toggle'), null);
  assert.equal(h.doc.getElementById('series-books-section'), null);
  assert.equal(fileOneShotPage.querySelectorAll('[data-book-row]').length, 0);
  assert.equal(
    fileOneShotPage.querySelectorAll('button').some((b) => /设为单篇|取消单篇|单篇模式/.test(b.textContent)),
    false,
    'file-backed one-shot must not render any one-shot toggle button regardless of id',
  );
  assert.match(fileOneShotPage.innerHTML, /文件型单篇/);

  // 3. Batch book covers modal (archive page-1 extraction decoupled from metadata matching) & Batch ComicInfo modal on multi-volume series
  h.ctx.routeSeq += 1;
  h.ctx.paintSeriesDetail('s-multi', {
    series: { id: 's-multi', oneshot: false, booksCount: 2, booksReadCount: 0, booksInProgressCount: 0, metadata: { title: '多卷连载', status: 'ONGOING', genres: [], tags: [], alternateTitles: [] } },
    rawMeta: { coverSource: 'auto', authors: [] },
    originalName: '多卷连载',
    relativePath: '多卷连载',
    totalSize: '24 MB',
    oneShotOverride: false,
    fileBackedOneShot: false,
    effectiveOneShot: false,
    canToggleOneShot: false,
    library: { id: 'lib-1', name: '主库', providerType: 'local' },
    books: [
      { id: 'b-m1', name: 'Vol 1.cbz', size: '12 MB', number: 1, media: { pagesCount: 30 } },
      { id: 'b-m2', name: 'Vol 2.cbz', size: '12 MB', number: 2, media: { pagesCount: 30 } },
    ],
    bookExtras: {},
  }, []);
  const batchCoverBtn = h.doc.getElementById('btn-series-batch-covers');
  assert.equal(batchCoverBtn.textContent, '提取归档卷封面');
  batchCoverBtn.onclick();
  assert.match(h.modalRoot.innerHTML, /提取归档卷封面 · 多卷连载/);
  assert.match(h.modalRoot.innerHTML, /始终保留自定义上传封面与手动锁定的 Bangumi\/外部外源封面/);
  assert.match(h.modalRoot.innerHTML, /仅补提未匹配外源封面的分卷（取消勾选将一并提取已匹配分卷的第 1 页，仍始终保留自定义上传与手动锁定的外源封面）/);
  assert.match(h.modalRoot.innerHTML, /重新提取已缓存的本地卷封面（仍始终保留自定义上传与手动锁定的外源封面）/);
  assert.match(h.modalRoot.innerHTML, /离线数据库单卷封面请前往「元数据与刮削」按顺延链匹配/);
  assert.equal(h.doc.getElementById('bm-job-extra'), null, 'archive cover extraction modal must not render fallback toggle');
  assert.deepEqual(
    h.modalRoot.querySelectorAll('input[type="checkbox"]').map((cb) => cb.id),
    ['bm-job-unmatched-only', 'bm-job-force'],
    'archive cover extraction modal must render unmatched-only and force checkboxes',
  );
  const unmatchedCb1 = h.doc.getElementById('bm-job-unmatched-only');
  assert.equal(unmatchedCb1.checked, true);
  const forceCb1 = h.doc.getElementById('bm-job-force');
  assert.equal(forceCb1.checked, false);
  forceCb1.checked = true;
  await h.doc.getElementById('bm-job-start').onclick();

  const coverJobCall = h.apiCalls.filter((c) => c.url === '/admin/api/maintenance-jobs' && c.method === 'POST').pop();
  assert.deepEqual(JSON.parse(JSON.stringify(coverJobCall.opts.body)), {
    operation: 'batch_book_covers',
    targetType: 'series',
    targetId: 's-multi',
    fallbackPage1: true,
    extractPage1: true,
    includeMatched: false,
    force: true,
  });

  h.doc.getElementById('btn-series-batch-comicinfo').onclick();
  h.doc.getElementById('bm-job-extra').checked = true;
  await h.doc.getElementById('bm-job-start').onclick();

  const ciJobCall = h.apiCalls.filter((c) => c.url === '/admin/api/maintenance-jobs' && c.method === 'POST').pop();
  assert.deepEqual(JSON.parse(JSON.stringify(ciJobCall.opts.body)), {
    operation: 'batch_comicinfo',
    targetType: 'series',
    targetId: 's-multi',
    extractPage1: true,
    force: false,
  });
});

// ---------------------------------------------------------------------------
// 5. Book detail two-column view, 9 fields + 9 locks, cover source, cover upload, ComicInfo refresh
// ---------------------------------------------------------------------------
test('book detail renders two-column metadata, edits 9 fields + 9 locks + clearNumberSort, switches cover source, uploads cover, and refreshes ComicInfo', async () => {
  const sampleBookDetail = {
    book: {
      id: 'bk-1',
      name: 'Vol.01.cbz',
      size: '42 MB',
      media: { pagesCount: 196 },
      readProgress: { page: 20, completed: false },
      metadata: {
        title: '第 1 卷：出发',
        titleLock: true,
        summary: '卷简介文本',
        summaryLock: false,
        number: '1',
        numberLock: true,
        numberSort: 1.5,
        numberSortLock: true,
        releaseDate: '2024-05-01',
        releaseDateLock: false,
        isbn: '9784088800000',
        isbnLock: true,
        authors: [{ name: '作者甲', role: 'writer' }, { name: '插画乙', role: 'illustrator' }],
        authorsLock: false,
        tags: ['History, Modern', '热血'],
        tagsLock: true,
        links: [{ label: 'BGM', url: 'https://bgm.tv/subject/100' }],
        linksLock: false,
      },
    },
    rawBookMeta: {
      coverSource: 'ext',
      hasCustomCover: true,
      customCoverUrl: 'https://cdn.example.test/c1.jpg',
      bgmSubjectId: 100,
      extSourceId: 'src-1',
      extEntryId: 'e-9',
      hasExtCover: true,
      seriesGroup: '主线篇章',
      storyArc: '东海篇',
      storyArcNumber: '1',
      comicInfoStatus: 'parsed',
      matchOrigin: 'comicinfo',
      numberSortExplicit: true,
    },
    seriesId: 'ser-1',
    seriesTitle: '示例作品',
    originalSeries: '示例作品',
    libraryId: 'lib-1',
    libraryName: '本地主库',
    providerType: 'local',
    archiveType: 'CBZ',
    relativePath: '示例作品/Vol.01.cbz',
    previousBookId: '',
    nextBookId: 'bk-2',
    indexStatus: '196 页（已建索引）',
    downloadSpeed: '直读无缓存',
  };

  const h = createV34Harness({
    includeBookDetail: true,
    pathname: '/book/bk-1',
    apiHandler: async (url, opts) => {
      if (url === '/admin/api/books/bk-1/detail') return sampleBookDetail;
      if (url.startsWith('/admin/api/maintenance-jobs')) return [];
      if (url === '/admin/api/books/bk-1/comicinfo/refresh') return { bookId: 'bk-1', status: 'parsed' };
      if (url.endsWith('/cover-source')) return { ...opts.body, effectiveCoverSource: 'custom' };
      if (url.endsWith('/cover') && opts.method === 'DELETE') {
        return { coverSource: 'ext', hasCustomCover: false, customCoverUrl: '', effectiveCoverSource: 'bangumi', effectiveCoverLabel: 'Bangumi 封面 · 已缓存' };
      }
      if (url.endsWith('/cover') && opts.method === 'POST') {
        return { coverSource: 'custom', hasCustomCover: true, customCoverUrl: opts.body.url,
          effectiveCoverSource: 'custom', effectiveCoverLabel: '自定义封面' };
      }
      return {};
    },
    xhrHandler: (xhr) => {
      xhr.responseText = JSON.stringify({ hasCustomCover: true, effectiveCoverSource: 'custom', effectiveCoverLabel: '本地上传封面' });
      xhr.onload();
    },
  });

  h.ctx.paintBookDetail('bk-1', sampleBookDetail, []);

  const pageHTML = h.doc.getElementById('page-content').innerHTML;
  assert.match(pageHTML, /class="detail-hero"/);
  assert.match(pageHTML, /class="detail-cover-col"/);
  assert.match(pageHTML, /\/api\/v1\/books\/bk-1\/thumbnail\?(?:u=[^&]+&)?v=/);
  assert.match(pageHTML, /ComicInfo：已解析/);
  assert.match(pageHTML, /分组：主线篇章/);
  assert.match(pageHTML, /故事线：东海篇 #1/);
  assert.match(pageHTML, /9784088800000/);
  assert.match(pageHTML, /插画乙 \(illustrator\)/);
  assert.match(pageHTML, /https:\/\/bgm\.tv\/subject\/100/);
  const bgmBadgeLink = h.doc.getElementById('page-content').querySelector('.badge-bgm');
  assert.ok(bgmBadgeLink, 'expected clickable .badge-bgm link on book detail');
  assert.equal(bgmBadgeLink.tagName, 'A');
  assert.equal(bgmBadgeLink.getAttribute('href'), 'https://bgm.tv/subject/100');
  assert.equal(bgmBadgeLink.getAttribute('target'), '_blank');
  assert.equal(bgmBadgeLink.getAttribute('rel'), 'noopener noreferrer');
  assert.match(bgmBadgeLink.textContent, /Bangumi #100 ↗/);
  assert.match(bgmBadgeLink.getAttribute('title'), /受登录保护/);
  assert.doesNotMatch(pageHTML, />BGM #100</);

  // When bgmSubjectId is 0 (e.g. hidden NSFW), no Bangumi badge link is rendered.
  sampleBookDetail.rawBookMeta.bgmSubjectId = 0;
  h.ctx.paintBookDetail('bk-1', sampleBookDetail, []);
  assert.equal(h.doc.getElementById('page-content').querySelector('.badge-bgm'), null);
  sampleBookDetail.rawBookMeta.bgmSubjectId = 100;
  h.ctx.paintBookDetail('bk-1', sampleBookDetail, []);

  const byID = (id) => h.doc.getElementById(id);
  assert.deepEqual(Array.from(h.doc.getElementById('page-content').querySelector('.detail-cover-col').querySelectorAll('button'), (btn) => btn.textContent), ['管理封面']);
  assert.equal(byID('bk-add-readlist').textContent, '+ 阅读列表');

  sampleBookDetail.rawBookMeta.coverSource = 'custom';
  byID('bk-manage-cover').onclick();
  assert.match(h.modalRoot.innerHTML, /管理单卷封面/);
  const strategies = () => Array.from(h.modalRoot.querySelectorAll('button[data-book-cover-src]'));
  assert.deepEqual(strategies().map((btn) => btn.getAttribute('data-book-cover-src')), ['auto', 'ext', 'bangumi', 'book']);
  assert.equal(strategies()[0].getAttribute('aria-pressed'), 'true');
  assert.equal(byID('bkc-effective').textContent, '自定义封面');
  assert.equal(byID('bkc-custom-note').hidden, false);

  let previousVersion = h.state.coverVer;
  const assertRefreshedCover = (label) => {
    assert.equal(byID('bkc-effective').textContent, label);
    assert.ok(h.state.coverVer > previousVersion);
    assert.ok(byID('book-cover-img').src.endsWith('/thumbnail?u=u-admin&v=' + h.state.coverVer + '&defer=1&placeholder=1'));
    previousVersion = h.state.coverVer;
  };

  await strategies()[2].onclick();
  const csCall = h.apiCalls.find((c) => c.url === '/admin/api/books/bk-1/cover-source' && c.method === 'PATCH');
  assert.deepEqual(JSON.parse(JSON.stringify(csCall.opts.body)), { coverSource: 'bangumi' });
  assert.equal(strategies()[2].getAttribute('aria-pressed'), 'true');
  assert.equal(sampleBookDetail.rawBookMeta.coverSource, 'bangumi');
  assertRefreshedCover('自定义封面');

  await byID('bkc-clear').onclick();
  assert.ok(h.apiCalls.some((c) => c.url === '/admin/api/books/bk-1/cover' && c.method === 'DELETE'));
  assert.equal(byID('bkc-clear').hidden, true);
  assert.equal(byID('bkc-custom-note').hidden, true);
  assert.equal(strategies()[1].getAttribute('aria-pressed'), 'true');
  assertRefreshedCover('Bangumi 封面 · 已缓存');

  const fakeImgFile = { name: 'cover.jpg', size: 2048 };
  byID('bkc-file').files = [fakeImgFile];
  await byID('bkc-submit').onclick();
  assert.equal(h.xhrCalls.length, 1);
  assert.equal(h.xhrCalls[0].url, '/admin/api/books/bk-1/cover');
  assert.equal(h.xhrCalls[0].withCredentials, true);
  assert.equal(h.xhrCalls[0].headers['X-FK115-User-Id'], 'u-admin');
  assert.equal(h.xhrCalls[0].body.get('file'), fakeImgFile);
  assertRefreshedCover('本地上传封面');

  h.modalRoot.querySelector('button[data-bkc-tab="url"]').onclick();
  const coverURL = 'https://covers.example.invalid/another.jpg';
  byID('bkc-url').value = coverURL;
  await byID('bkc-submit').onclick();
  const coverURLCall = h.apiCalls.find((c) => c.url === '/admin/api/books/bk-1/cover' && c.method === 'POST');
  assert.equal(coverURLCall.opts.body.url, coverURL);
  assert.equal(sampleBookDetail.rawBookMeta.customCoverUrl, coverURL);
  assert.equal(byID('bkc-clear').hidden, false);
  assertRefreshedCover('自定义封面');

  // Saving the inherited/default values unchanged sends no PATCH.
  sampleBookDetail.rawBookMeta.numberSortExplicit = false;
  h.doc.getElementById('bk-edit-meta').onclick();
  assert.equal(h.doc.getElementById('bm-edit-tags').value, 'History, Modern\n热血');
  await h.doc.getElementById('bm-edit-save').onclick();
  const metadataPatches = () => h.apiCalls.filter((c) => c.url === '/api/v1/books/bk-1/metadata' && c.method === 'PATCH');
  assert.equal(metadataPatches().length, 0);
  h.doc.getElementById('bk-edit-meta').onclick();
  h.doc.getElementById('bm-edit-summary').value = '只改简介';
  await h.doc.getElementById('bm-edit-save').onclick();
  await flushMicrotasks();
  assert.deepEqual(JSON.parse(JSON.stringify(metadataPatches()[0].opts.body)), { summary: '只改简介' });

  // 4. Edit 9 metadata fields + 9 locks
  h.doc.getElementById('bk-edit-meta').onclick();
  h.doc.getElementById('bm-edit-title').value = '新卷标题';
  h.doc.getElementById('bm-edit-title-lock').checked = true;
  h.doc.getElementById('bm-edit-number').value = '01';
  h.doc.getElementById('bm-edit-number-lock').checked = false;
  h.doc.getElementById('bm-edit-numberSort').value = '2.5';
  h.doc.getElementById('bm-edit-numberSort-lock').checked = true;
  h.doc.getElementById('bm-edit-releaseDate').value = '2025-01-10';
  h.doc.getElementById('bm-edit-releaseDate-lock').checked = true;
  h.doc.getElementById('bm-edit-isbn').value = '9780000000001';
  h.doc.getElementById('bm-edit-isbn-lock').checked = false;
  h.doc.getElementById('bm-edit-authors').value = '作者新 | writer\n助手 | inker';
  h.doc.getElementById('bm-edit-authors-lock').checked = true;
  h.doc.getElementById('bm-edit-tags').value += '\n标签A';
  h.doc.getElementById('bm-edit-tags-lock').checked = true;
  h.doc.getElementById('bm-edit-links').value = '官网 | https://example.org/book';
  h.doc.getElementById('bm-edit-links-lock').checked = true;
  h.doc.getElementById('bm-edit-summary').value = '更新后的简介';
  h.doc.getElementById('bm-edit-summary-lock').checked = true;

  await h.doc.getElementById('bm-edit-save').onclick();
  await flushMicrotasks();
  const patchMetaCall = metadataPatches().at(-1);
  assert.ok(patchMetaCall);
  assert.deepEqual(JSON.parse(JSON.stringify(patchMetaCall.opts.body)), {
    title: '新卷标题',
    number: '01',
    numberLock: false,
    numberSort: 2.5,
    releaseDate: '2025-01-10',
    releaseDateLock: true,
    isbn: '9780000000001',
    isbnLock: false,
    authors: [{ name: '作者新', role: 'writer' }, { name: '助手', role: 'inker' }],
    authorsLock: true,
    tags: ['History, Modern', '热血', '标签A'],
    links: [{ label: '官网', url: 'https://example.org/book' }],
    linksLock: true,
    summary: '更新后的简介',
    summaryLock: true,
  });

  // 4b. Test clearNumberSort: true & unlock-all
  h.doc.getElementById('bk-edit-meta').onclick();
  h.doc.getElementById('bm-edit-unlock-all').onclick();
  const clearCb = h.doc.getElementById('bm-edit-clear-numberSort');
  clearCb.checked = true;
  clearCb.onchange();
  assert.equal(h.doc.getElementById('bm-edit-numberSort').disabled, true);
  await h.doc.getElementById('bm-edit-save').onclick();
  await flushMicrotasks();
  const patchClearCall = h.apiCalls.filter((c) => c.url === '/api/v1/books/bk-1/metadata' && c.method === 'PATCH').pop();
  assert.equal(patchClearCall.opts.body.clearNumberSort, true);
  assert.equal(Object.prototype.hasOwnProperty.call(patchClearCall.opts.body, 'numberSort'), false);
  assert.equal(patchClearCall.opts.body.titleLock, false);

  // 5. Refresh ComicInfo
  await h.doc.getElementById('bk-refresh-comicinfo').onclick();
  await flushMicrotasks();
  const ciCall = h.apiCalls.find((c) => c.url === '/admin/api/books/bk-1/comicinfo/refresh' && c.method === 'POST');
  assert.deepEqual(JSON.parse(JSON.stringify(ciCall.opts.body)), { force: true });
});

for (const [stage, change] of [['jobs', 'route'], ['jobs', 'book'], ['jobs', 'user'],
  ['detail', 'route'], ['detail', 'book'], ['detail', 'user']]) {
  test('book maintenance drops stale ' + stage + ' response after ' + change + ' changes', async () => {
    const deferred = Promise.withResolvers();
    const h = createV34Harness({
      includeBookDetail: true,
      pathname: '/books/volume',
      apiHandler: async (url) => {
        if (url.startsWith('/admin/api/maintenance-jobs')) {
          return stage === 'jobs' ? deferred.promise : [{ status: 'success' }];
        }
        if (url.endsWith('/detail')) return deferred.promise;
        return {};
      },
    });
    let repaints = 0;
    h.ctx.paintBookDetail = () => { repaints += 1; };
    h.ctx.renderShell('libraries', '<div id="book-maint-jobs">old page</div>');
    const pending = h.ctx.pollBookMaint('volume');
    if (stage === 'detail') {
      await flushMicrotasks();
      assert.equal(h.apiCalls.at(-1).url, '/admin/api/books/volume/detail');
    }
    if (change === 'route') h.ctx.routeSeq += 1;
    if (change === 'book') h.setLocation('/book/another');
    if (change === 'user') h.state.auth.userId = 'another-user';
    h.ctx.renderShell('libraries', '<div id="book-maint-jobs">new page</div>');
    h.ctx.schedulePoll(() => {}, 200);
    const newPoll = h.getPollScheduled();

    deferred.resolve(stage === 'jobs' ? [{ status: 'running' }] : { book: { id: 'volume' } });
    await pending;
    assert.equal(h.doc.getElementById('book-maint-jobs').innerHTML, 'new page');
    assert.equal(repaints, 0);
    assert.equal(h.getPollScheduled(), newPoll);
    assert.ok(h.apiCalls.every(({ opts }) => opts.headers['X-FK115-User-Id'] === 'u-admin'));
  });
}

// ---------------------------------------------------------------------------
// 6. Admin Libraries oneshotsDirectory + batch buttons & Metadata Center streaming upload + -wal warning
// ---------------------------------------------------------------------------
test('admin libraries supports oneshotsDirectory quick-fill, create/edit payload, and library-level batch jobs', async () => {
  const libs = [
    { id: 'lib-1', name: '本地主库', providerType: 'local', rootPath: '/comics', enabled: true, oneShot: false, oneshotsDirectory: '_oneshots', seriesCount: 10, bookCount: 40, comicBytes: 1024 },
  ];

  const h = createV34Harness({
    includeSeriesDetail: true, // provides openBatchMaintModal
    includeAdminLibraries: true,
    apiHandler: async (url) => {
      if (url === '/admin/api/libraries') return libs;
      if (url === '/admin/api/webdav-accounts') return [];
      if (url === '/admin/api/gdrive-accounts') return [];
      if (url === '/admin/api/schedules') return { timezone: 'Asia/Shanghai', schedules: {} };
      return {};
    },
  });

  const body = h.doc.createElement('div');
  body.id = 'admin-tab-body';
  await h.ctx.renderAdminLibraries(body);

  assert.match(body.innerHTML, /单篇目录：_oneshots/);
  assert.ok(body.querySelector('button[data-lib-batch-covers="lib-1"]'));
  assert.ok(body.querySelector('button[data-lib-batch-comicinfo="lib-1"]'));

  // Open create-library modal, quick-fill _oneshots & create library
  assert.equal(h.doc.getElementById('nl-create-btn'), null, 'create library form should live inside modal');
  assert.equal(body.querySelectorAll('form').length, 0, 'library list must not render an inline create form');
  assert.equal(
    body.querySelectorAll('button').some((b) => b.textContent.trim() === '创建书库'),
    false,
    'create submit button must remain inside modal before opening',
  );
  h.doc.getElementById('lib-create-open-btn').onclick();
  h.doc.getElementById('nl-oneshots-fill').onclick();
  assert.equal(h.doc.getElementById('nl-oneshots-dir').value, '_oneshots');
  h.doc.getElementById('nl-provider').value = 'local';
  h.doc.getElementById('nl-name').value = '新建测试库';
  h.doc.getElementById('nl-local-path').value = '/new-comics';
  await h.doc.getElementById('nl-create-btn').onclick({ currentTarget: h.doc.getElementById('nl-create-btn') });
  assert.equal(h.modalRoot.innerHTML, '', 'modal should auto-close after creating library');

  const postLib = h.apiCalls.find((c) => c.url === '/admin/api/libraries' && c.method === 'POST');
  assert.ok(postLib);
  assert.equal(postLib.opts.body.oneshotsDirectory, '_oneshots');

  // Edit library modal preserves & updates oneshotsDirectory + oneShot hint
  body.querySelector('button[data-lib-edit]').onclick();
  assert.equal(h.doc.getElementById('el-oneshots-dir').value, '_oneshots');
  const elOneShot = h.doc.getElementById('el-oneshot');
  elOneShot.checked = true;
  elOneShot.onchange();
  assert.match(h.doc.getElementById('el-oneshots-dir-hint').textContent, /全库所有压缩包已作为单篇处理/);
  h.doc.getElementById('el-oneshots-dir').value = 'shorts';
  await h.doc.getElementById('el-save').onclick();

  const putLib = h.apiCalls.find((c) => c.url === '/admin/api/libraries/lib-1' && c.method === 'PUT');
  assert.deepEqual(JSON.parse(JSON.stringify(putLib.opts.body)), {
    name: '本地主库',
    enabled: true,
    oneShot: true,
    oneshotsDirectory: 'shorts',
  });

  // Library-level batch cover job (explicit archive page-1 extraction)
  const libBatchCoverBtn = body.querySelector('button[data-lib-batch-covers="lib-1"]');
  assert.equal(libBatchCoverBtn.textContent, '提取归档卷封面');
  assert.equal(body.querySelectorAll('button[data-lib-scrape="lib-1"]')
    .find((button) => button.getAttribute('data-scrape-mode') === 'retry_unmatched').textContent, '重试未命中');
  assert.equal(body.querySelector('button[data-lib-cover="lib-1"]').textContent, '提取首卷作为系列封面…');
  libBatchCoverBtn.onclick();
  assert.match(h.modalRoot.innerHTML, /离线数据库单卷封面请前往「元数据与刮削」按顺延链匹配/);
  await h.doc.getElementById('bm-job-start').onclick();
  const libBatchCall = h.apiCalls.find((c) => c.url === '/admin/api/maintenance-jobs' && c.method === 'POST');
  assert.deepEqual(JSON.parse(JSON.stringify(libBatchCall.opts.body)), {
    operation: 'batch_book_covers',
    targetType: 'library',
    targetId: 'lib-1',
    fallbackPage1: true,
    extractPage1: true,
    includeMatched: false,
    force: false,
  });
});


// ---------------------------------------------------------------------------
// 7. CSS variable & 360px viewport safety check
// ---------------------------------------------------------------------------
test('app.css v3.4.0 additions use theme CSS variables without hardcoded colors', () => {
  const start = cssSource.indexOf('/* MangaAlpha v3.4.0');
  assert.ok(start >= 0, 'expected v3.4.0 CSS section');
  const slice = cssSource.slice(start);
  assert.doesNotMatch(slice, /#[0-9a-fA-F]{3,8}\b/);
  assert.doesNotMatch(slice, /\brgba?\(/);
  assert.match(cssSource, /\.poster-badge-top-left\s*\{[^}]*color:\s*var\(--warn\)[^}]*background:\s*var\(--overlay-strong\)/);
  assert.doesNotMatch(slice, /\.book-vol-badge\s*\{/);

  const lightTheme = cssSource.match(/\[data-theme="light"\]\s*\{([^}]*)\}/);
  assert.ok(lightTheme && /--warn-text\s*:\s*#[0-9a-fA-F]{6}/.test(lightTheme[1]), 'expected light theme --warn-text variable');
  assert.match(cssSource, /\.extmeta-warn-banner-body strong\s*\{[^}]*color:\s*var\(--warn-text\)/);
  assert.match(slice, /\.extmeta-wal-warning\s*\{[^}]*color:\s*var\(--warn-text\)/);
  assert.match(slice, /\.extmeta-local-wal-hint\s*\{[^}]*color:\s*var\(--warn-text\)/);
});

// ---------------------------------------------------------------------------
// 8. Home 3-section zero toggle (displayPrefs + /account + renderHome)
// ---------------------------------------------------------------------------
test('DISPLAY_PREFS home section sizes support 0 across normalizeDisplayPref, displayPref, localStorage, client-settings, and /account UI', async () => {
  let failNextPatch = false;
  const h = createV34Harness({
    includeAccount: true,
    auth: { claimed: true, authenticated: true, userId: 'u-1', username: 'alice', role: 'user', isAdmin: false },
    storage: {
      'fk115_display.u-1.homeContinueSize': '0',
      'fk115_display.u-1.homeUpdatedSize': '0',
      'fk115_display.u-1.homeAddedSize': '0',
    },
    apiHandler: async (url, opts) => {
      if (url === '/api/v1/client-settings/user/list') {
        return {
          'webui.home.continueSize': { value: '0', allowUnauthenticated: false },
          'webui.home.updatedSize': { value: '18', allowUnauthenticated: false },
          'webui.home.addedSize': { value: '0', allowUnauthenticated: false },
        };
      }
      if (url === '/api/v1/client-settings/user' && opts.method === 'PATCH') {
        if (failNextPatch) {
          failNextPatch = false;
          throw new Error('保存失败');
        }
        return null;
      }
      if (url === '/admin/api/me') {
        return {
          user: { id: 'u-1', username: 'alice', role: 'user', allowNsfw: false, showNsfw: false },
          authorizedLibraries: [],
          hiddenLibraryIds: [],
          visibleLibraries: [],
        };
      }
      if (url === '/admin/api/auth/api-keys' || url === '/admin/api/auth/sessions') return [];
      if (url.startsWith('/admin/api/bangumi/tracker')) return null;
      return {};
    },
  });

  // 1. Spec & normalization checks
  assert.equal(Boolean(h.ctx.DISPLAY_PREFS.shelfPageSize.allowZero), false);
  assert.equal(h.ctx.normalizeDisplayPref(h.ctx.DISPLAY_PREFS.shelfPageSize, 0), 12);

  for (const [name, defVal] of [['homeContinueSize', 8], ['homeUpdatedSize', 18], ['homeAddedSize', 12]]) {
    const spec = h.ctx.DISPLAY_PREFS[name];
    assert.equal(spec.allowZero, true);
    assert.equal(h.ctx.normalizeDisplayPref(spec, 0), 0);
    assert.equal(h.ctx.normalizeDisplayPref(spec, '0'), 0);
    assert.equal(h.ctx.normalizeDisplayPref(spec, 2), 4);
    assert.equal(h.ctx.normalizeDisplayPref(spec, -1), 4);
    assert.equal(h.ctx.normalizeDisplayPref(spec, ''), defVal);
  }

  // 2. readLocalDisplayPrefs & displayPref() must not treat 0 as falsy
  const localPrefs = h.ctx.readLocalDisplayPrefs('u-1');
  assert.equal(localPrefs.homeContinueSize, 0);
  assert.equal(localPrefs.homeUpdatedSize, 0);
  assert.equal(localPrefs.homeAddedSize, 0);

  // 3. ensureDisplayPrefs() preserves '0' from client-settings and syncs localStorage
  await h.ctx.ensureDisplayPrefs();
  assert.equal(h.ctx.displayPref('homeContinueSize'), 0);
  assert.equal(h.ctx.displayPref('homeUpdatedSize'), 18);
  assert.equal(h.ctx.displayPref('homeAddedSize'), 0);
  assert.equal(h.storage.getItem('fk115_display.u-1.homeContinueSize'), '0');
  assert.equal(h.storage.getItem('fk115_display.u-1.homeUpdatedSize'), '18');
  assert.equal(h.storage.getItem('fk115_display.u-1.homeAddedSize'), '0');

  // 4. /account renders <option value="0">关闭</option> with strict wording
  await h.ctx.renderAccountPage();
  const pageHTML = h.doc.getElementById('page-content').innerHTML;
  assert.doesNotMatch(pageHTML, /关闭\s*[（(]0[）)]|0\s*项\s*[（(]关闭[）)]|>\s*0\s*项\s*</);

  const shelfSel = h.doc.getElementById('disp-pref-shelfPageSize');
  assert.doesNotMatch(shelfSel.innerHTML, /value="0"|关闭/);

  const contSel = h.doc.getElementById('disp-pref-homeContinueSize');
  const updSel = h.doc.getElementById('disp-pref-homeUpdatedSize');
  const addSel = h.doc.getElementById('disp-pref-homeAddedSize');
  assert.equal(contSel.value, '0');
  assert.equal(updSel.value, '18');
  assert.equal(addSel.value, '0');
  assert.match(contSel.innerHTML, /<option value="0" selected>关闭<\/option>/);
  assert.match(updSel.innerHTML, /<option value="0" >关闭<\/option>/);
  assert.match(addSel.innerHTML, /<option value="0" selected>关闭<\/option>/);

  // 5. Saving 0 on homeUpdatedSize sends "0", persists to localStorage, and toasts "已保存显示偏好：关闭"
  updSel.value = '0';
  await updSel.dispatch('change');
  const patch0 = h.apiCalls.filter((c) => c.url === '/api/v1/client-settings/user' && c.method === 'PATCH').pop();
  assert.deepEqual(JSON.parse(JSON.stringify(patch0.opts.body)), { 'webui.home.updatedSize': { value: '0' } });
  assert.equal(h.ctx.displayPref('homeUpdatedSize'), 0);
  assert.equal(h.storage.getItem('fk115_display.u-1.homeUpdatedSize'), '0');
  assert.equal(h.toasts.at(-1).msg, '已保存显示偏好：关闭');

  // 6. Error rollback when changing away from 0 restores value "0"
  failNextPatch = true;
  contSel.value = '12';
  await contSel.dispatch('change');
  assert.equal(contSel.value, '0');
  assert.equal(h.ctx.displayPref('homeContinueSize'), 0);

  // 7. Changing back to non-zero emits "已保存显示偏好：12 项"
  contSel.value = '12';
  await contSel.dispatch('change');
  assert.equal(h.ctx.displayPref('homeContinueSize'), 12);
  assert.equal(h.toasts.at(-1).msg, '已保存显示偏好：12 项');
});

test('real renderHome integrates with DISPLAY_PREFS 0 values end-to-end', async () => {
  const h = createV34Harness({
    includeHome: true,
    auth: { claimed: true, authenticated: true, userId: 'u-1', username: 'alice', role: 'user', isAdmin: false },
    apiHandler: async (url) => {
      if (url === '/api/v1/client-settings/user/list') {
        return {
          'webui.home.continueSize': { value: '0' },
          'webui.home.updatedSize': { value: '0' },
          'webui.home.addedSize': { value: '0' },
        };
      }
      if (url === '/api/v1/libraries') {
        return [{ id: 'lib-1', name: '本地主库', providerType: 'local' }];
      }
      return { content: [] };
    },
  });

  await h.ctx.ensureDisplayPrefs();
  assert.equal(h.ctx.displayPref('homeContinueSize'), 0);
  assert.equal(h.ctx.displayPref('homeUpdatedSize'), 0);
  assert.equal(h.ctx.displayPref('homeAddedSize'), 0);

  h.apiCalls.length = 0;
  h.ctx.renderHome();
  assert.equal(h.doc.getElementById('home-updated').innerHTML, '');
  await flushMicrotasks();

  assert.deepEqual(h.apiCalls.map((c) => c.url), ['/api/v1/libraries']);
  assert.equal(h.doc.getElementById('home-libs').innerHTML, '');
  const emptyHTML = h.doc.getElementById('home-empty').innerHTML;
  assert.match(emptyHTML, /首页展示板块已全部关闭/);
  assert.match(emptyHTML, /浏览书库/);
  assert.match(emptyHTML, /账号设置/);
});

test('admin overview and account recommend the Android app and share addresses with compatible clients', async () => {
  const serverURL = 'http://example.invalid:25600';
  const h = createV34Harness({
    includeAdminOverview: true,
    includeAccount: true,
    apiHandler: async (url) => {
      if (url === '/admin/api/status') {
        return {
          libraries: 1,
          series: 2,
          books: 3,
          comicBytes: 1024,
          bgmMatched: 1,
          configured115: false,
          webdavAccounts: 0,
          mihonAddresses: [serverURL],
          performance: {},
        };
      }
      if (url === '/api/v1/client-settings/user/list') return {};
      if (url === '/admin/api/me') {
        return {
          user: { id: 'u-admin', username: 'admin', role: 'admin', allowNsfw: false, showNsfw: false },
          authorizedLibraries: [],
          hiddenLibraryIds: [],
          visibleLibraries: [],
          clients: {
            komgaUrl: serverURL,
            koreaderOpdsUrl: serverURL + '/api/opds/v1.2',
            komgaOpdsUrl: serverURL + '/opds/v1.2/catalog',
          },
        };
      }
      if (url === '/admin/api/auth/api-keys' || url === '/admin/api/auth/sessions') return [];
      if (url.startsWith('/admin/api/bangumi/tracker')) return null;
      return {};
    },
  });

  const adminBody = h.doc.createElement('div');
  adminBody.id = 'admin-tab-body';
  const addresses = [serverURL, serverURL + '/api/opds/v1.2', serverURL + '/opds/v1.2/catalog'];
  const releaseURL = 'https://github.com/xJogger/MangaAlpha/releases/latest';
  for (const isAndroidApp of [false, true]) {
    h.ctx.navigator.userAgent = isAndroidApp ? 'Mozilla/5.0 FK115Android/1' : 'Mozilla/5.0 (Android) Chrome/145';
    await h.ctx.renderAdminOverview(adminBody);
    await h.ctx.renderAccountPage();
    const accountBody = h.doc.getElementById('page-content');

    for (const [body, title, badge] of [
      [adminBody, '客户端接入地址', '当前正在使用'],
      [accountBody, '阅读客户端接入地址', '当前客户端'],
    ]) {
      const card = body.querySelectorAll('.card').find((el) => el.querySelector('h3')?.textContent === title);
      assert.ok(card, title);
      const download = card.querySelector(`a[href="${releaseURL}"]`);
      assert.match(download.textContent, /MangaAlpha 官方 Android 客户端/);
      assert.equal(download.getAttribute('rel'), 'noopener noreferrer');
      assert.match(card.innerHTML, /Android 首选[\s\S]*电纸书模式（连接远程服务器）[\s\S]*阅读器模式（连接远程服务器）[\s\S]*服务器 \+ 阅读器模式（本机内嵌服务）/);
      assert.match(card.innerHTML, /Koharia（Android）[\s\S]*Mihon（Android）[\s\S]*Komga 扩展[\s\S]*KMReader（iOS \/ macOS）/);
      assert.match(card.innerHTML, /封闭式墨水屏阅读器.*opdsforcomic\.koplugin/);
      assert.deepEqual(card.querySelectorAll('.code-box').map((el) => el.textContent.trim()), addresses);
      assert.equal(card.querySelectorAll('.badge-success').map((el) => el.textContent).includes(badge), isAndroidApp);
    }
    assert.ok(accountBody.querySelector(`button[data-acc-copy="${serverURL}"]`));
  }
});


test('series batch append preserves display order and retries only the failed create step', async () => {
  let failCreate = true;
  let hasLists = true;
  let createCount = 1;
  const h = createV34Harness({
    includeSeriesDetail: true,
    pathname: '/series/title',
    apiHandler: async (url) => {
      if (url === '/api/v1/readlists?unpaged=true') {
        return { content: hasLists ? [
          { id: 'list-a', name: '列表 A', bookIds: ['title-b1', 'other'] },
          { id: 'list-b', name: '列表 B', bookIds: [] },
        ] : [] };
      }
      if (url === '/api/v1/readlists/batch-append') {
        return { updated: [
          { id: 'list-a', addedCount: 1, skippedCount: 1, totalBooks: 3 },
          { id: 'list-b', addedCount: 2, skippedCount: 0, totalBooks: 2 },
        ] };
      }
      if (url === '/api/v1/readlists' && failCreate) throw new Error('名称已存在');
      if (url === '/api/v1/readlists') return { bookIds: ['title-b1', 'title-b3'].slice(0, createCount) };
      return {};
    },
  });
  const byID = (id) => h.doc.getElementById(id);
  const callsTo = (url) => h.apiCalls.filter((call) => call.url === url);
  h.ctx.paintSeriesDetail('title', makeSeriesFixture('title', 3), []);
  byID('btn-books-batch-toggle').onclick();
  assert.equal(byID('btn-books-batch-readlist').disabled, true);
  const volumes = byID('series-books-body').querySelectorAll('input[data-book-select]');
  for (const index of [2, 0]) {
    volumes[index].checked = true;
    volumes[index].onchange();
  }
  await byID('btn-books-batch-readlist').onclick();
  const checkboxes = h.modalRoot.querySelectorAll('input[data-batch-readlist]');
  assert.equal(checkboxes.length, 2);
  assert.ok(checkboxes.every((box) => !box.checked));
  assert.equal(byID('batch-rl-save').disabled, true);
  for (const box of checkboxes) {
    box.checked = true;
    box.onchange();
  }
  byID('batch-rl-name').value = ' 新列表 ';
  byID('batch-rl-summary').value = ' 简介 ';
  await byID('batch-rl-save').onclick();
  const [append] = callsTo('/api/v1/readlists/batch-append');
  assert.equal(append.method, 'POST');
  assert.equal(append.opts.headers['X-FK115-User-Id'], 'u-admin');
  assert.deepEqual(JSON.parse(JSON.stringify(append.opts.body)), {
    readlistIds: ['list-a', 'list-b'], bookIds: ['title-b1', 'title-b3'],
  });
  assert.match(h.toasts.at(-1).msg, /新增 3 册，去重跳过 1 册。名称已存在/);
  assert.ok(checkboxes.every((box) => !box.checked));

  failCreate = false;
  await byID('batch-rl-save').onclick();
  assert.equal(callsTo('/api/v1/readlists/batch-append').length, 1);
  const created = callsTo('/api/v1/readlists').at(-1);
  assert.equal(created.method, 'POST');
  assert.deepEqual(JSON.parse(JSON.stringify(created.opts.body)), {
    name: '新列表', summary: '简介', ordered: true, bookIds: ['title-b1', 'title-b3'],
  });
  assert.match(h.toasts.at(-1).msg, /新增 4 册，去重跳过 1 册/);
  assert.equal(h.modalRoot.innerHTML, '');
  assert.equal(byID('series-books-selected-count').textContent, '2');
  hasLists = false;
  createCount = 2;
  await byID('btn-books-batch-readlist').onclick();
  assert.match(h.modalRoot.innerHTML, /还没有阅读列表/);
  const nameInput = byID('batch-rl-name');
  nameInput.value = '第一个列表';
  nameInput.oninput();
  assert.equal(byID('batch-rl-save').disabled, false);
  await byID('batch-rl-save').onclick();
  assert.equal(callsTo('/api/v1/readlists/batch-append').length, 1);
  assert.equal(callsTo('/api/v1/readlists').at(-1).opts.body.name, '第一个列表');
  assert.match(h.toasts.at(-1).msg, /新增 2 册，去重跳过 0 册/);
  assert.match(appSource, /可在系列页开启「批量选择」后点「加入阅读列表」，或在单卷详情页点击「\+ 阅读列表」/);
});

test('series batch append enforces the book and list limits before writing', async () => {
  const h = createV34Harness({
    includeSeriesDetail: true,
    apiHandler: async () => ({
      content: Array.from({ length: 101 }, (_, i) => ({ id: `list-${i}`, name: `列表 ${i}` })),
    }),
  });
  await h.ctx.openBatchAppendReadlistsModal(Array.from({ length: 501 }, (_, i) => `book-${i}`), 'u-admin', () => true);
  assert.equal(h.apiCalls.length, 0);
  assert.match(h.toasts.at(-1).msg, /最多加入 500 卷/);

  await h.ctx.openBatchAppendReadlistsModal(['book'], 'u-admin', () => true);
  for (const box of h.modalRoot.querySelectorAll('input[data-batch-readlist]')) {
    box.checked = true;
    box.onchange();
  }
  await h.doc.getElementById('batch-rl-save').onclick();
  assert.equal(h.apiCalls.length, 1);
  assert.match(h.toasts.at(-1).msg, /最多追加到 100 个阅读列表/);
});

test('library batch selection separates scan and scrape targets and survives folding', async () => {
  const libraries = [
    { id: 'standalone', name: '独立库', providerType: 'local', enabled: true },
    { id: 'inactive', name: '隐藏库', providerType: 'local', enabled: false },
    { id: 'union', name: '联合库', providerType: 'union', enabled: true },
    { id: 'member-a', name: '子库 A', providerType: 'local', enabled: true, unionParentId: 'union' },
    { id: 'member-b', name: '子库 B', providerType: 'webdav', enabled: true, unionParentId: 'union' },
    { id: 'hidden-member', name: '隐藏子库', providerType: 'local', enabled: false, unionParentId: 'union' },
  ];
  const h = createV34Harness({
    includeAdminLibraries: true,
    apiHandler: async (url, opts) => {
      if (url === '/admin/api/libraries') return libraries;
      if (url === '/admin/api/webdav-accounts') return [];
      if (url === '/admin/api/scans') return { started: 1, alreadyQueued: 1, failed: 1 };
      return {};
    },
  });
  const body = h.doc.createElement('div');
  await h.ctx.renderAdminLibraries(body);
  const byID = (id) => h.doc.getElementById(id);
  const box = (id) => body.querySelector(`input[data-lib-select="${id}"]`);
  const select = (id, checked = true) => {
    const checkbox = box(id);
    checkbox.checked = checked;
    checkbox.onchange();
  };
  const getScrape = () => body.querySelector('button[data-lib-batch-scrape="retry_unmatched"]');
  assert.equal(byID('lib-scan-all'), null);
  const batchBarLabels = body.querySelector('.lib-batch-bar').querySelectorAll('button').map((b) => b.textContent.trim());
  assert.equal(batchBarLabels.some((label) => /全部扫描|扫描全部/.test(label)), false);
  assert.equal(body.querySelector('button[data-lib-scan="union"]'), null, 'union library row must not render inline scan/refresh button');
  assert.equal(
    body.querySelectorAll('button').some((b) => b.textContent.trim() === '合并刷新'),
    false,
    'library list must not render any inline 合并刷新 button',
  );
  assert.equal(body.querySelector('button[data-lib-scan="standalone"]').textContent.trim(), '扫描');
  assert.equal(body.querySelector('button[data-lib-scan="member-a"]').textContent.trim(), '独立扫描');
  assert.equal(byID('lib-batch-select-all').textContent, '全选');
  assert.equal(byID('lib-batch-select-all').disabled, false);
  assert.equal(box('inactive').disabled, true);
  assert.equal(box('hidden-member').disabled, true);
  assert.ok(byID('lib-batch-scan').disabled && getScrape().disabled);

  select('union');
  assert.equal(box('member-a').checked, false);
  assert.equal(byID('lib-batch-scan').disabled, false);
  assert.equal(getScrape().disabled, false);
  await byID('lib-batch-scan').onclick();
  assert.ok(h.apiCalls.some(({ url, method }) => url === '/admin/api/libraries/union/union-refresh' && method === 'POST'));
  assert.equal(box('union').checked, true);
  const scan = byID('lib-batch-scan');
  const scrape = getScrape();
  const selectAll = byID('lib-batch-select-all');
  const clear = byID('lib-batch-clear');
  const hint = byID('lib-batch-hint');
  const toggle = body.querySelector('button[data-union-toggle="union"]');
  const tree = body.querySelector('[data-union-children="union"]');
  const badge = body.querySelector('[data-union-selected="union"]');
  toggle.onclick();
  assert.ok(!tree.hasAttribute('hidden'));
  select('member-a');
  select('member-b');
  toggle.onclick();
  assert.ok(tree.hasAttribute('hidden'));
  assert.equal(badge.textContent, '已选 2 个子库');
  select('union', false);
  assert.ok(scrape.disabled);
  assert.match(hint.textContent, /请选择联合库或独立物理库/);
  clear.onclick();
  assert.ok(tree.hasAttribute('hidden'));
  selectAll.onclick();
  assert.ok(tree.hasAttribute('hidden'));
  assert.equal(badge.hidden, false);
  assert.equal(badge.textContent, '已选 2 个子库');
  for (const { id, enabled } of libraries) {
    assert.equal(box(id).checked, enabled, id);
  }
  assert.equal(selectAll.disabled, true);
  toggle.onclick();
  assert.equal(box('member-a').checked, true);
  assert.equal(byID('lib-batch-count').textContent, '已选 4 个');
  assert.equal(scan.textContent, '批量扫描 (4)');
  assert.equal(scrape.textContent, '重试未命中');
  assert.match(hint.textContent, /刮削仅提交已选的顶层书库/);

  select('union', false);
  assert.equal(selectAll.disabled, false);
  const scanSubmission = scan.onclick();
  assert.equal(selectAll.disabled, true);
  await scanSubmission;
  assert.equal(selectAll.disabled, false);
  const scans = h.apiCalls.filter(({ url }) => url === '/admin/api/scans');
  assert.equal(scans.length, 1);
  assert.equal(scans[0].method, 'POST');
  assert.equal(scans[0].opts.headers['X-FK115-User-Id'], 'u-admin');
  assert.deepEqual(Array.from(scans[0].opts.body.libraryIds), ['standalone', 'member-a', 'member-b']);
  assert.match(h.toasts.at(-1).msg, /已提交 1 个书库扫描，已在队列或运行 1 个，失败 1 个/);

  selectAll.onclick();
  select('member-b', false);
  assert.equal(selectAll.disabled, false);
  const scrapeSubmission = scrape.onclick();
  assert.equal(selectAll.disabled, true);
  await scrapeSubmission;
  assert.equal(selectAll.disabled, false);
  const batch = h.apiCalls.find(({ url }) => url === '/admin/api/metadata/scrape');
  assert.equal(batch.method, 'POST');
  assert.deepEqual(JSON.parse(JSON.stringify(batch.opts.body)), {
    libraryIds: ['standalone', 'union'], mode: 'retry_unmatched', allowOnline: false,
  });
  selectAll.onclick();
  assert.equal(selectAll.disabled, true);
  clear.onclick();
  assert.equal(selectAll.disabled, false);
  assert.equal(badge.hidden, true);
  assert.ok(scan.disabled && scrape.disabled);
  assert.equal(box('member-b').checked, false);

  for (const lib of libraries) lib.enabled = false;
  await h.ctx.renderAdminLibraries(body);
  assert.equal(byID('lib-batch-select-all').disabled, true);
});

test('union creation checks both One-Shots fields and editing submits the shared rule', async () => {
  const libraries = [
    { id: 'standard', name: '标准源库', providerType: 'local', enabled: true },
    { id: 'directory', name: '目录源库', providerType: 'local', enabled: true, oneshotsDirectory: '_oneshots' },
    { id: 'directory-case', name: '目录副本', providerType: 'local', enabled: true, oneshotsDirectory: '\u0085_ONESHOTS ' },
    { id: 'single', name: '单篇源库', providerType: 'local', enabled: true, oneShot: true, oneshotsDirectory: 'Shorts' },
    { id: 'single-alt', name: '单篇副本', providerType: 'local', enabled: true, oneShot: true, oneshotsDirectory: 'Other' },
    { id: 'union', name: '联合书库', providerType: 'union', enabled: true, oneShot: true,
      unionLayers: [{ memberLibraryId: 'member', memberLibraryName: '物理子库' }] },
    { id: 'member', name: '物理子库', providerType: 'local', enabled: true, unionParentId: 'union', oneShot: true },
  ];
  const h = createV34Harness({
    includeAdminLibraries: true,
    apiHandler: async (url, opts) => {
      if (url === '/admin/api/libraries' && !opts.method) return libraries;
      if (url === '/admin/api/webdav-accounts') return [];
      if (url === '/admin/api/gdrive-accounts') return [];
      if (url.endsWith('/union') && opts.method === 'PUT') return { regrouped: true, regroupMovedBooks: 3 };
      if (url.endsWith('/standard') && opts.method === 'PUT') return { regroupNeedsRescan: true };
      return {};
    },
  });
  const body = h.doc.createElement('div');
  await h.ctx.renderAdminLibraries(body);
  const byID = (id) => h.doc.getElementById(id);
  byID('lib-create-open-btn').onclick();
  assert.match(byID('nl-union-picker').innerHTML, /标准连载/);
  assert.match(byID('nl-union-picker').innerHTML, /单篇目录：_oneshots/);
  assert.match(byID('nl-union-picker').innerHTML, /全库单篇/);
  const select = (id, checked = true) => {
    const box = byID('nl-union-picker').querySelector(`input[data-upick-id="${id}"]`);
    box.checked = checked;
    box.onchange();
  };
  byID('nl-provider').value = 'union';
  byID('nl-provider').onchange();
  byID('nl-name').value = '测试联合库';
  select('standard');
  const warning = byID('nl-union-rule-warning');
  const create = () => byID('nl-create-btn').onclick({ currentTarget: byID('nl-create-btn') });
  for (const id of ['directory', 'single']) {
    select(id);
    assert.equal(warning.hidden, false);
    assert.match(warning.textContent, /One-Shots 模式与单篇目录名必须一致/);
    await create();
    assert.equal(h.apiCalls.filter(({ method }) => method === 'POST').length, 0);
    select(id, false);
    assert.equal(warning.hidden, true);
  }
  await create();
  assert.deepEqual(JSON.parse(JSON.stringify(h.apiCalls.find(({ method }) => method === 'POST').opts.body)), {
    name: '测试联合库', providerType: 'union', enabled: true, oneShot: false, oneshotsDirectory: '', memberLibraryIds: ['standard'],
  });
  byID('lib-create-open-btn').onclick();
  byID('nl-provider').value = 'union';
  byID('nl-provider').onchange();
  const warning2 = byID('nl-union-rule-warning');
  select('directory');
  select('directory-case');
  assert.equal(warning2.hidden, true);
  select('directory', false);
  select('directory-case', false);
  select('single');
  select('single-alt');
  assert.equal(warning2.hidden, true);

  const union = body.querySelector('button[data-lib-edit-union]');
  union.onclick();
  assert.match(byID('eu-picker').innerHTML, /全库单篇/);
  byID('eu-oneshots-fill').onclick();
  const oneShot = byID('eu-oneshot');
  oneShot.checked = false;
  oneShot.onchange();
  assert.equal(byID('eu-save').textContent, '保存并重新分组…');
  await byID('eu-save').onclick();
  assert.deepEqual(JSON.parse(JSON.stringify(h.apiCalls.find(({ url }) => url.endsWith('/union')).opts.body)), {
    name: '联合书库', enabled: true, memberLibraryIds: ['member'], oneShot: false, oneshotsDirectory: '_oneshots',
  });
  assert.match(h.toasts.at(-1).msg, /本地完成重新分组（移动 3 册），无需重扫存储源/);

  const editLibrary = (id) => Array.from(body.querySelectorAll('button[data-lib-edit]'))
    .find((button) => JSON.parse(button.getAttribute('data-lib-edit')).id === id).onclick();
  editLibrary('member');
  assert.equal(byID('el-oneshot').disabled, true);
  assert.equal(byID('el-oneshots-dir').disabled, true);
  assert.match(byID('el-oneshots-dir-hint').textContent, /由所属联合库统一管理，请在联合库编辑中修改/);
  await byID('el-save').onclick();
  assert.deepEqual(JSON.parse(JSON.stringify(h.apiCalls.find(({ url }) => url.endsWith('/member')).opts.body)), {
    name: '物理子库', enabled: true,
  });

  editLibrary('standard');
  assert.match(byID('el-oneshots-dir-hint').textContent, /修改后将自动在本地重新分组（无需重扫存储源）/);
  byID('el-oneshots-fill').onclick();
  assert.equal(byID('el-save').textContent, '保存并重新分组…');
  await byID('el-save').onclick();
  assert.match(h.toasts.at(-1).msg, /历史数据需要手动扫描一次/);
});

test('mixed union editing submits the displayed default rule only when explicitly selected', async () => {
  const libraries = [
    { id: 'union', name: '联合书库', providerType: 'union', enabled: true,
      unionLayers: [{ memberLibraryId: 'regular' }, { memberLibraryId: 'single' }] },
    { id: 'regular', name: '标准层', providerType: 'local', enabled: true, unionParentId: 'union' },
    { id: 'single', name: '单篇层', providerType: 'local', enabled: true, unionParentId: 'union', oneShot: true },
  ];
  const h = createV34Harness({
    includeAdminLibraries: true,
    apiHandler: async (url) => {
      if (url === '/admin/api/libraries') return libraries;
      if (url === '/admin/api/webdav-accounts') return [];
      return {};
    },
  });
  const body = h.doc.createElement('div');
  await h.ctx.renderAdminLibraries(body);
  const edit = () => body.querySelector('button[data-lib-edit-union]').onclick();
  const byID = (id) => h.doc.getElementById(id);
  edit();
  byID('eu-name').value = '重命名';
  await byID('eu-save').onclick();
  edit();
  byID('eu-unify-rule').checked = true;
  await byID('eu-save').onclick();
  const updates = h.apiCalls.filter(({ method }) => method === 'PUT').map(({ opts }) => opts.body);
  assert.equal(Object.hasOwn(updates[0], 'oneShot'), false);
  assert.equal(Object.hasOwn(updates[0], 'oneshotsDirectory'), false);
  assert.equal(updates[1].oneShot, false);
  assert.equal(updates[1].oneshotsDirectory, '');
});

test('account links both roles to the global reader settings without issuing client settings requests', async () => {
  for (const isAdmin of [false, true]) {
    const h = createV34Harness({
      includeAccount: true,
      pathname: '/account',
      auth: { authenticated: true, isAdmin, userId: 'account-fixture' },
      apiHandler: async (url) => url === '/admin/api/me' ? { user: { id: 'account-fixture' }, isAdmin } : [],
    });
    await h.ctx.renderAccountPage();
    const page = h.doc.getElementById('page-content');
    const link = page.querySelector('a[href="/reader/settings/reader?from=account"]');
    assert.equal(link.textContent, '打开全局阅读器设置');
    assert.match(page.innerHTML, /所有阅读模式、双页错位、翻页方向、滤镜与快捷键默认值均按账号云端同步/);
    assert.equal(h.doc.getElementById('acc-reader-offset'), null);
    assert.equal(
      page.querySelectorAll('select, input').some((el) => /offset|错位|偏移/i.test(`${el.id} ${el.name}`)),
      false,
      'account page must not render any inline reader offset form control',
    );
    assert.ok(h.apiCalls.every(({ url }) => !url.startsWith('/api/v1/client-settings/')));
  }
});

test('series and book actions follow reading state for readers and admins', async () => {
  const h = createV34Harness({ includeSeriesDetail: true, includeBookDetail: true, pathname: '/series/title' });
  h.state.auth.isAdmin = false;
  const series = makeSeriesFixture('title', 2);
  const [firstBook, secondBook] = series.books;
  h.ctx.paintSeriesDetail('title', series, []);
  const cta = () => h.doc.getElementById('page-content').querySelector('.detail-cta');
  const actionLabels = (container) => Array.from(container.children, (button) => button.textContent);
  assert.ok(cta().querySelector('#btn-mark-series-read'));
  assert.equal(cta().querySelector('#btn-reset-series-read'), null);

  secondBook.readProgress = { completed: false, page: 3 };
  series.tracker = { status: 'failed' };
  h.ctx.paintSeriesDetail('title', series, []);
  assert.ok(cta().querySelector('.action-menu-panel').querySelector('#btn-reset-series-read'));
  h.ctx.renderSeriesDetail = () => {};
  await h.doc.getElementById('btn-retry-bgm-tracker').onclick();
  assert.ok(h.apiCalls.some(({ url, method }) => url === '/admin/api/series/title/bangumi/tracker/retry' && method === 'POST'));

  firstBook.readProgress = { completed: true };
  h.ctx.paintSeriesDetail('title', series, []);
  assert.equal(cta().querySelector('.action-menu-trigger').textContent, '⋯');
  assert.ok(cta().querySelector('.action-menu-panel').querySelector('#btn-reset-series-read'));
  h.ctx.renderSeriesDetail = () => {};
  await h.doc.getElementById('btn-reset-series-read').onclick();
  assert.ok(h.apiCalls.some(({ url, method }) => url === '/api/v1/series/title/read-progress' && method === 'DELETE'));

  const readLabels = [['阅读', '标未读'], ['继续读', '标已读']];
  const bookButtons = (className) => h.doc.getElementById('series-books-body').querySelectorAll(className);
  assert.deepEqual(Array.from(bookButtons('.volume-actions'), actionLabels), readLabels);
  h.doc.getElementById('page-content').querySelector('button[data-books-view="cover"]').onclick();
  assert.deepEqual(Array.from(bookButtons('.book-poster-actions'), actionLabels), readLabels);

  h.state.auth.isAdmin = true;
  series.tracker = { status: 'failed' };
  h.ctx.paintSeriesDetail('title', series, []);
  assert.equal(cta().querySelector('.action-menu-trigger').textContent, '管理 ▾');
  const adminActions = cta().querySelector('.action-menu-panel');
  assert.ok(adminActions.querySelector('#btn-retry-bgm-tracker'));
  assert.ok(adminActions.querySelector('#btn-reset-series-read'));
  assert.equal(h.doc.getElementById('series-generate-cover'), null);
  assert.equal(
    cta().querySelectorAll('button').some((b) => /生成封面|提取首卷封面/.test(b.textContent)),
    false,
    'series CTA must not render removed legacy cover generation button',
  );
  secondBook.readProgress.completed = true;
  h.ctx.paintSeriesDetail('title', series, []);
  assert.equal(h.doc.getElementById('btn-mark-series-read'), null);
  assert.equal(h.doc.getElementById('btn-reset-series-read').textContent, '标为未读');

  const bookDetail = { book: secondBook, seriesId: 'title' };
  secondBook.readProgress.completed = false;
  h.ctx.paintBookDetail(secondBook.id, bookDetail, []);
  assert.equal(cta().querySelector('.action-menu-panel').querySelector('#bk-idx-force').textContent, '强制重建归档索引');
  assert.ok(h.doc.getElementById('bk-manage-cover'));
  assert.ok(h.doc.getElementById('book-maint-jobs'));

  h.state.auth.isAdmin = false;
  h.ctx.paintBookDetail(secondBook.id, bookDetail, []);
  assert.equal(h.doc.getElementById('bk-mark-read').textContent, '标为已读');
  assert.equal(h.doc.getElementById('bk-manage-cover'), null);
  assert.equal(h.doc.getElementById('bk-add-readlist').textContent, '+ 阅读列表');
  assert.equal(cta().querySelector('.action-menu-trigger').textContent, '⋯');
  assert.equal(cta().querySelector('.action-menu-panel').querySelector('#bk-mark-unread').textContent, '重置未读');
  h.ctx.renderBookDetail = () => {};
  await h.doc.getElementById('bk-mark-unread').onclick();
  assert.ok(h.apiCalls.some(({ url, method }) => url === `/api/v1/books/${secondBook.id}/read-progress` && method === 'DELETE'));

  secondBook.readProgress.completed = true;
  h.ctx.paintBookDetail(secondBook.id, bookDetail, []);
  assert.equal(h.doc.getElementById('bk-mark-read'), null);
  assert.equal(h.doc.getElementById('bk-mark-unread').textContent, '标为未读');
  assert.equal(cta().querySelector('.action-menu-trigger'), null);
});

test('book metadata edits omit the fallback filename and submit explicit title changes', async () => {
  const h = createV34Harness({ includeBookDetail: true });
  h.ctx.renderBookDetail = () => {};
  const book = { name: '图 & 卷 01.cbz', metadata: { title: '图 & 卷 01' } };
  const detail = { book, rawBookMeta: {} };
  const open = () => h.ctx.openBookMetadataEditModal('volume', detail);
  const title = () => h.doc.getElementById('bm-edit-title');
  const save = async () => {
    await h.doc.getElementById('bm-edit-save').onclick();
    const call = h.apiCalls.at(-1);
    assert.equal(call.url, '/api/v1/books/volume/metadata');
    return JSON.parse(JSON.stringify(call.opts.body));
  };
  open();
  assert.equal(title().value, '');
  assert.equal(title().getAttribute('placeholder'), '留空默认显示文件名：图 & 卷 01.cbz');
  h.doc.getElementById('bm-edit-isbn').value = '9780000000000';
  assert.deepEqual(await save(), { isbn: '9780000000000' });

  detail.rawBookMeta.title = '';
  book.metadata.title = '标题由服务端显示';
  open();
  assert.equal(title().value, '');
  title().value = '新标题';
  assert.deepEqual(await save(), { title: '新标题' });

  detail.rawBookMeta.title = book.name;
  open();
  assert.equal(title().value, book.name);
  title().value = '';
  assert.deepEqual(await save(), { title: '' });
});

test('action menus are positioned within the viewport and close on toggle, outside click, selection, or Escape', () => {
  const document = {
    documentElement: { clientWidth: 360, clientHeight: 640 },
    body: { appendChild(panel) { panel.parentElement = this; } },
  };
  const ctx = vm.createContext({ document });
  vm.runInContext(extractSlice('  // --- Action Menus ---', '  // --- Navigation ---'), ctx);

  function createMenu(rect) {
    const menu = {
      parentElement: { getBoundingClientRect: () => ({ right: 344 }) },
      appendChild(panel) { panel.parentElement = this; },
      querySelector: () => panel,
    };
    const trigger = {
      isConnected: true,
      getBoundingClientRect: () => rect,
      closest: (selector) => selector === '.action-menu-trigger' ? trigger : menu,
      setAttribute: (_name, value) => { trigger.expanded = value; },
      focus: () => { document.activeElement = trigger; },
    };
    const item = {
      closest: (selector) => selector === '.action-menu-item' ? item : null,
      focus: () => { document.activeElement = item; },
    };
    const panel = {
      hidden: true,
      style: {},
      offsetWidth: 180,
      scrollHeight: 230,
      contains: (element) => element === item,
      querySelector: () => item,
    };
    return { menu, trigger, panel, item };
  }

  const first = createMenu({ left: 278, right: 338, top: 560, bottom: 590 });
  const second = createMenu({ left: 24, right: 84, top: 110, bottom: 140 });
  const click = (target) => ctx.handleActionMenuClick({ target });

  click(first.trigger);
  assert.equal(first.panel.parentElement, document.body);
  assert.equal(first.panel.style.right, '22px');
  assert.equal(first.panel.style.bottom, '86px');
  assert.equal(first.trigger.expanded, 'true');
  assert.equal(document.activeElement, first.item);

  click(second.trigger);
  assert.equal(first.panel.parentElement, first.menu);
  assert.equal(first.panel.hidden, true);
  assert.equal(second.panel.style.right, '172px');
  assert.equal(second.panel.style.top, '146px');
  click(second.trigger);
  assert.equal(second.panel.hidden, true);

  click(first.trigger);
  ctx.handleActionMenuKeydown({ key: 'Escape', preventDefault() {} });
  assert.equal(first.panel.hidden, true);
  assert.equal(first.trigger.expanded, 'false');
  assert.equal(document.activeElement, first.trigger);

  click(first.trigger);
  click({ closest: () => null });
  assert.equal(first.panel.hidden, true);

  click(first.trigger);
  click(first.item);
  assert.equal(first.panel.hidden, true);
});

test('warm detail navigation renders before client preferences or maintenance jobs resolve', async () => {
  const prefs = Promise.withResolvers();
  const jobs = Promise.withResolvers();
  const user = { claimed: true, authenticated: true, isAdmin: true, userId: 'u-admin' };
  const detail = makeSeriesFixture('work', 60);
  delete detail.indexSummary;
  const h = createV34Harness({
    includeRouter: true,
    includeSeriesDetail: true,
    pathname: '/',
    apiHandler: async (url) => {
      if (url === '/admin/api/auth/status') return user;
      if (url === '/api/v1/client-settings/user/list') return prefs.promise;
      if (url.startsWith('/admin/api/maintenance-jobs?')) return jobs.promise;
      if (url.includes('includeMaint=0')) return detail;
      return {};
    },
  });
  await h.ctx.route();
  h.setLocation('/series/work');
  await h.ctx.route({ reuseAuth: true });
  assert.equal(h.apiCalls.filter(({ url }) => url === '/admin/api/auth/status').length, 1);
  assert.ok(h.doc.getElementById('series-books-body'));
  assert.ok(h.doc.getElementById('series-maint-jobs'));
  assert.equal(h.apiCalls.some(({ url }) => url.includes('maintOnly=1')), false);
  prefs.resolve({ 'webui.series.booksView': { value: 'cover' } });
  jobs.resolve([]);
  await flushMicrotasks();
  assert.ok(h.doc.getElementById('series-books-body').querySelector('.series-books-cover-grid'));
});

test('paginated series uses the whole-series CTA, fetches additional pages and defers maintenance stats', async () => {
  const fixture = makeSeriesFixture('work', 130);
  const stats = Promise.withResolvers();
  const first = {
    ...fixture, books: fixture.books.slice(0, 60), booksTotal: 130, hasMoreBooks: true,
    readBooksCount: 0, startTarget: {
      bookId: 'work-b82', bookName: '第 82 卷', bookTitle: '第 82 卷', inProgress: true, page: 9,
    },
  };
  delete first.indexSummary;
  const h = createV34Harness({
    includeSeriesDetail: true,
    pathname: '/series/work',
    apiHandler: async (url) => {
      const query = new URLSearchParams(url.split('?')[1]);
      if (query.get('maintOnly') === '1') return stats.promise;
      if (query.get('booksOnly') === '1') {
        const offset = Number(query.get('booksOffset'));
        const limit = Number(query.get('booksLimit'));
        return { books: fixture.books.slice(offset, offset + limit), hasMoreBooks: offset + limit < 130 };
      }
      if (query.get('includeMaint') === '0') return first;
      return [];
    },
  });
  await h.ctx.renderSeriesDetail('work');
  const actions = h.doc.getElementById('series-actions');
  assert.match(actions.innerHTML, /work-b82\?page=9/);
  assert.match(actions.innerHTML, /继续阅读 · 第 82 卷/);
  assert.match(h.doc.getElementById('series-books-section').innerHTML, /卷列表（130）/);
  assert.match(h.doc.getElementById('series-books-more-bar').innerHTML, /<strong>60<\/strong> \/ 130/);
  await h.doc.getElementById('btn-books-load-more').onclick();
  assert.match(h.doc.getElementById('series-books-more-bar').innerHTML, /<strong>120<\/strong> \/ 130/);
  h.doc.getElementById('btn-books-batch-toggle').onclick();
  const body = h.doc.getElementById('series-books-body');
  const checkbox = body.querySelector('input[data-book-select="work-b82"]');
  checkbox.checked = true;
  checkbox.onchange();
  assert.doesNotMatch(body.querySelector('[data-book-row="work-b82"]').innerHTML, /索引：25 页/);
  const scrollRestores = [];
  Object.assign(h.ctx.window, { scrollX: 0, scrollY: 900, scrollTo: (...args) => scrollRestores.push(args) });
  assert.equal(h.apiCalls.some(({ url }) => url.includes('maintOnly=1')), false);
  const panel = h.doc.getElementById('series-maint-panel');
  panel.open = true;
  const pending = panel.ontoggle();
  await panel.ontoggle();
  assert.equal(h.apiCalls.filter(({ url }) => url.includes('maintOnly=1')).length, 1);
  stats.resolve({
    indexSummary: '已有 2 卷索引', coverSummary: '已缓存', downloadStat: '尚无统计',
    bookMaint: {
      'work-b82': { indexStatus: '索引：25 页', downloadStat: '真实下载：2 KB/s', inferredProgress: '推断进度：第 9 页' },
      'work-b125': { indexStatus: '索引：30 页' },
    },
  });
  await pending;
  assert.match(h.doc.getElementById('series-maint-stats').innerHTML, /已有 2 卷索引/);
  const row = body.querySelector('[data-book-row="work-b82"]');
  assert.match(row.innerHTML, /索引：25 页.*真实下载：2 KB\/s.*推断进度：第 9 页/s);
  assert.equal(body.querySelector('input[data-book-select="work-b82"]').checked, true);
  assert.deepEqual(scrollRestores, [[0, 900]]);
  await h.doc.getElementById('btn-books-show-all').onclick();
  assert.match(h.doc.getElementById('series-books-more-bar').innerHTML, /已显示全部 <strong>130<\/strong>/);
  assert.match(body.querySelector('[data-book-row="work-b125"]').innerHTML, /索引：30 页/);
  assert.deepEqual(h.apiCalls.filter(({ url }) => url.includes('booksOnly=1')).map(({ url }) => url.split('?')[1]), [
    'booksOnly=1&booksLimit=60&booksOffset=60', 'booksOnly=1&booksLimit=10&booksOffset=120',
  ]);
});


// --- Modular UI, Cover Warmer & Centralized Polling (from v40-w2b-ui & v451-watch-ui) ---
test('2A: static/ui/src modules satisfy count, line limits, syntax validity, legacy removal, and fallback', () => {
  const modules = listAppJSModules();
  assert.ok(modules.length >= 6, `expected >= 6 modules, got ${modules.length}`);
  assert.deepEqual(modules, [...modules].sort((a, b) => (a < b ? -1 : a > b ? 1 : 0)));
  assert.equal(fs.existsSync(LEGACY_APP_JS), false, 'legacy monolithic app.js must be deleted');

  const report = checkAppJSBundle();
  assert.equal(report.modules.length, modules.length);
  for (const mod of report.modules) {
    assert.ok(mod.lines > 0 && mod.lines <= 3000, `module ${mod.name} has ${mod.lines} lines (limit <= 3000)`);
    assert.ok(mod.lines <= MAX_MODULE_LINES);
  }
  assert.doesNotThrow(() => new vm.Script(appSource, { filename: 'app.js' }));

  // Verify readAppJSSource falls back to legacyPath when srcDir is missing/empty
  const tmpDir = fs.mkdtempSync(path.join(os.tmpdir(), 'ui-bundle-test-'));
  try {
    const legacyFixture = path.join(tmpDir, 'app.js');
    fs.writeFileSync(legacyFixture, '(() => { /* legacy fallback */ })();\n', 'utf8');
    const fallbackSrc = readAppJSSource({ srcDir: path.join(tmpDir, 'nonexistent-src'), legacyPath: legacyFixture });
    assert.match(fallbackSrc, /legacy fallback/);
  } finally {
    fs.rmSync(tmpDir, { recursive: true, force: true });
  }
});

test('3A + P1-B6: 4-way bounded fetch cover warmer caps concurrency at 4, never appends _r=, honors Retry-After, and aborts on route change', async () => {
  const origin = 'https://fixture.example';
  const listeners = new Map();
  const timers = [];
  const inFlight = [];
  const abortedUrls = [];
  const seenUrls = [];
  let maxObservedConcurrency = 0;

  const MockURL = class extends URL {};
  MockURL.createObjectURL = () => `blob:${origin}/cover`;
  MockURL.revokeObjectURL = () => {};

  const ctx = vm.createContext({
    URL: MockURL,
    AbortController,
    location: { origin },
    state: { coverVer: 42 },
    currentUserId: () => 'u-warm',
    document: {
      addEventListener(type, listener) { listeners.set(type, listener); },
    },
    fetch: (url, opts = {}) => new Promise((resolve, reject) => {
      seenUrls.push(url);
      const entry = { url, opts, resolve, reject };
      inFlight.push(entry);
      maxObservedConcurrency = Math.max(maxObservedConcurrency, inFlight.length);
      if (opts.signal) {
        opts.signal.addEventListener('abort', () => {
          abortedUrls.push(url);
          const idx = inFlight.indexOf(entry);
          if (idx >= 0) inFlight.splice(idx, 1);
          const err = new Error('Aborted');
          err.name = 'AbortError';
          reject(err);
        }, { once: true });
      }
    }),
    setTimeout(run, delay) {
      const t = { run, delay, cleared: false };
      timers.push(t);
      return t;
    },
    clearTimeout(t) {
      if (t) t.cleared = true;
    },
  });

  vm.runInContext([
    extractSlice('  function coverThumbURL(', '  function isSeriesPath('),
    extractSlice('  const coverRetryDelays', '  // --- Reader Return Silent Refresh ---'),
    'globalThis.abortCoverWarmers = abortCoverWarmers;',
  ].join('\n'), ctx);

  const makeImg = (id) => {
    const classes = new Set();
    const frameClasses = new Set();
    const frame = {
      classes: frameClasses,
      classList: { add: (n) => frameClasses.add(n), remove: (n) => frameClasses.delete(n) },
    };
    return {
      tagName: 'IMG',
      src: origin + ctx.coverThumbURL('series', id),
      isConnected: true,
      classes,
      frame,
      parentElement: frame,
      closest: () => frame,
      classList: { add: (n) => classes.add(n), remove: (n) => classes.delete(n) },
    };
  };

  // Trigger 10 cold cover errors simultaneously
  const imgs = Array.from({ length: 10 }, (_, i) => makeImg(`s-${i}`));
  for (const img of imgs) {
    listeners.get('error')({ type: 'error', target: img });
    assert.equal(img.classes.has('cover-warming'), true);
    assert.equal(img.frame.classes.has('cover-warming-frame'), true);
  }
  assert.equal(timers.length, 10);
  // Fire all initial 1200ms timers
  for (const t of timers.splice(0)) {
    assert.equal(t.delay, 1200);
    t.run();
  }

  // Strictly capped at 4 concurrent in-flight fetch probes
  assert.equal(inFlight.length, 4);
  assert.equal(maxObservedConcurrency, 4);

  // First in-flight returns 503 with Retry-After: 6 -> releases slot immediately and schedules 6000ms backoff
  const first = inFlight.shift();
  first.resolve({ status: 503, headers: { get: (k) => (k === 'Retry-After' ? '6' : null) } });
  await new Promise((r) => setImmediate(r));

  assert.equal(inFlight.length, 4, 'queued 5th cover must take the freed slot');
  assert.equal(maxObservedConcurrency, 4, 'concurrency must never exceed 4');
  assert.equal(timers.length, 1);
  assert.equal(timers[0].delay, 6000, 'Retry-After: 6 must override shorter default backoff');

  // Every fetch URL must remain completely clean without &_r=
  for (const u of seenUrls) {
    assert.equal(u.includes('_r='), false, `unexpected _r= in ${u}`);
    assert.match(u, /\?u=u-warm&v=42&defer=1&placeholder=1$/);
  }

  // Route transition aborts all 4 active fetches, clears queued covers & timers, and removes warming classes
  ctx.abortCoverWarmers();
  await new Promise((r) => setImmediate(r));
  assert.equal(abortedUrls.length, 4, 'all 4 in-flight fetch controllers must be aborted');
  assert.equal(inFlight.length, 0);
  assert.equal(timers[0].cleared, true);
  for (const img of imgs) {
    assert.equal(img.classes.has('cover-warming'), false);
    assert.equal(img.frame.classes.has('cover-warming-frame'), false);
  }
});

test('3A + P1-2: collections and readlists cold covers warm via bounded 503 -> 200 retry without _r=', async () => {
  const origin = 'https://fixture.example';
  const listeners = new Map();
  const timers = [];
  const inFlight = [];
  const seenUrls = [];
  const createdBlobs = [];
  const revokedBlobs = [];

  const MockURL = class extends URL {};
  MockURL.createObjectURL = (blob) => {
    const u = `blob:${origin}/warmed-${createdBlobs.length + 1}`;
    createdBlobs.push({ u, blob });
    return u;
  };
  MockURL.revokeObjectURL = (u) => { revokedBlobs.push(u); };

  const ctx = vm.createContext({
    URL: MockURL,
    AbortController,
    location: { origin },
    state: { coverVer: 77 },
    currentUserId: () => 'u-org',
    document: {
      addEventListener(type, listener) { listeners.set(type, listener); },
    },
    fetch: (url, opts = {}) => new Promise((resolve, reject) => {
      seenUrls.push(url);
      inFlight.push({ url, opts, resolve, reject });
    }),
    setTimeout(run, delay) {
      const t = { run, delay, cleared: false };
      timers.push(t);
      return t;
    },
    clearTimeout(t) {
      if (t) t.cleared = true;
    },
  });

  vm.runInContext([
    extractSlice('  function coverThumbURL(', '  function isSeriesPath('),
    extractSlice('  const coverRetryDelays', '  // --- Reader Return Silent Refresh ---'),
  ].join('\n'), ctx);

  const makeImg = (type, id) => {
    const classes = new Set();
    const frameClasses = new Set();
    const frame = {
      classes: frameClasses,
      classList: { add: (n) => frameClasses.add(n), remove: (n) => frameClasses.delete(n) },
    };
    return {
      tagName: 'IMG',
      src: origin + ctx.coverThumbURL(type, id),
      isConnected: true,
      classes,
      frame,
      parentElement: frame,
      closest: () => frame,
      classList: { add: (n) => classes.add(n), remove: (n) => classes.delete(n) },
    };
  };

  const colImg = makeImg('collections', 'col-1');
  const rlImg = makeImg('readlists', 'rl-1');

  listeners.get('error')({ type: 'error', target: colImg });
  listeners.get('error')({ type: 'error', target: rlImg });
  assert.equal(colImg.classes.has('cover-warming'), true);
  assert.equal(rlImg.classes.has('cover-warming'), true);
  assert.equal(timers.length, 2, 'both collections and readlists cold covers must schedule warming probes');

  // Fire initial 1200ms retry timers -> both enter fetch warmer
  for (const t of timers.splice(0)) {
    assert.equal(t.delay, 1200);
    t.run();
  }
  assert.equal(inFlight.length, 2);

  // First probe returns 503 for both -> schedules second backoff (2000ms)
  for (const req of inFlight.splice(0)) {
    assert.equal(req.url.includes('_r='), false);
    assert.match(req.url, /^https:\/\/fixture\.example\/api\/v1\/(collections|readlists)\/[^/]+\/thumbnail\?u=u-org&v=77&defer=1&placeholder=1$/);
    req.resolve({ status: 503, headers: { get: () => null } });
  }
  await new Promise((r) => setImmediate(r));
  assert.equal(timers.length, 2);

  // Second probe returns 200 with blob payload
  for (const t of timers.splice(0)) {
    assert.equal(t.delay, 2000);
    t.run();
  }
  assert.equal(inFlight.length, 2);
  for (const req of inFlight.splice(0)) {
    req.resolve({
      status: 200,
      headers: { get: () => null },
      blob: async () => ({ type: 'image/jpeg', size: 128 }),
    });
  }
  await new Promise((r) => setImmediate(r));
  await new Promise((r) => setImmediate(r));

  assert.match(colImg.src, /^blob:https:\/\/fixture\.example\/warmed-/);
  assert.match(rlImg.src, /^blob:https:\/\/fixture\.example\/warmed-/);
  for (const u of seenUrls) {
    assert.equal(u.includes('_r='), false, `unexpected _r= in ${u}`);
  }

  // Simulating image load clears warming classes and revokes temporary object URLs
  listeners.get('load')({ type: 'load', target: colImg });
  listeners.get('load')({ type: 'load', target: rlImg });
  assert.equal(colImg.classes.has('cover-warming'), false);
  assert.equal(rlImg.classes.has('cover-warming'), false);
  assert.equal(revokedBlobs.length, 2);
});

test('3A + P1-B6: CSS warming skeleton uses theme variables only, detached new Image() removed, and collections/readlists use coverThumbURL', () => {
  const warmingIdx = cssSource.indexOf('.cover-warming-frame,');
  assert.ok(warmingIdx >= 0, 'expected .cover-warming-frame skeleton rule in app.css');
  const warmingSlice = cssSource.slice(warmingIdx);
  assert.equal(/#[0-9a-fA-F]{3,8}\b|rgba?\(/.test(warmingSlice), false, 'warming skeleton CSS must not hardcode colors');
  assert.match(warmingSlice, /var\(--bg-hover\)/);
  assert.match(warmingSlice, /var\(--bg-card\)/);
  assert.match(warmingSlice, /prefers-reduced-motion:\s*reduce/);

  // No detached new Image() preloads in series/book detail
  assert.equal(appSource.includes("new Image().src = coverThumbURL("), false);

  // All collection & readlist thumbnails go through coverThumbURL(...)
  const orgSlice = extractSlice('  async function renderCollections()', '  // --- Reading History Timeline (/history) ---');
  assert.equal(/\/api\/v1\/(collections|readlists)\/[^'"]+\/thumbnail/.test(orgSlice), false, 'raw thumbnail URL strings must be replaced with coverThumbURL');
  assert.ok(orgSlice.includes("coverThumbURL('collections', c.id)"));
  assert.ok(orgSlice.includes("coverThumbURL('collections', col.id)"));
  assert.ok(orgSlice.includes("coverThumbURL('readlists', rl.id)"));
});

test('3A: series detail in cover mode does not destroy or re-render cover <img> nodes when async maintOnly=1 resolves', async () => {
  const maintDeferred = Promise.withResolvers();
  const detailSlice = extractSlice('  // --- Series Detail View (/series/:id) ---', '  // --- Bangumi Match Modal ---');
  const actionMenuSlice = extractSlice('  // --- Action Menus ---', '  // --- Navigation ---');

  let booksBodyInnerHTMLWrites = 0;
  let coverObserverBinds = 0;
  const elements = new Map();
  const makeNode = (id = '') => {
    let html = '';
    const node = {
      id,
      open: false,
      isConnected: true,
      textContent: '',
      className: '',
      classList: { add() {}, remove() {}, toggle() {}, contains: () => false },
      get innerHTML() { return html; },
      set innerHTML(val) {
        if (id === 'series-books-body') booksBodyInnerHTMLWrites += 1;
        html = String(val || '');
        for (const m of html.matchAll(/\bid="([^"]+)"/g)) {
          if (!elements.has(m[1])) makeNode(m[1]);
        }
      },
      getAttribute: () => null,
      setAttribute() {},
      querySelector: () => null,
      querySelectorAll: () => [],
    };
    if (id) elements.set(id, node);
    return node;
  };
  const pageContent = makeNode('page-content');
  const booksBody = makeNode('series-books-body');
  const maintPanel = makeNode('series-maint-panel');
  const maintStats = makeNode('series-maint-stats');
  const maintJobs = makeNode('series-maint-jobs');
  makeNode('series-actions');
  makeNode('series-versions');

  const ctx = vm.createContext({
    URLSearchParams,
    CSS: { escape: (v) => String(v) },
    document: {
      title: '',
      getElementById: (id) => elements.get(id) || null,
      addEventListener() {},
    },
    window: {
      scrollX: 0,
      scrollY: 0,
      scrollTo() {},
      addEventListener() {},
      IntersectionObserver: class {
        constructor() { coverObserverBinds += 1; }
        observe() {}
        unobserve() {}
        disconnect() {}
      },
    },
    location: { pathname: '/series/ser-cover', search: '', origin: 'http://localhost' },
    localStorage: { getItem: () => null, setItem() {} },
    routeSeq: 1,
    state: {
      auth: { authenticated: true, userId: 'u-admin', isAdmin: true, role: 'admin' },
      coverVer: 5,
      seriesBooksViewOverride: { seriesId: 'ser-cover', mode: 'cover' },
      seriesBooks: null,
      libraries: [],
    },
    isAdminUser: () => true,
    displayPref: () => 'cover',
    saveDisplayPref: async () => {},
    pageGridColumns: () => 5,
    alignedGridPageSize: () => 60,
    esc: (v) => String(v ?? ''),
    fmtBytes: (n) => `${n} B`,
    fmtTime: (t) => String(t || ''),
    providerLabel: () => 'local',
    librarySourceText: () => '',
    renderSeriesTrackerBadge: () => '',
    renderShell: (_nav, html) => { pageContent.innerHTML = html; },
    navigate() {},
    toast() {},
    confirmModal: async () => true,
    openModal() {},
    closeModal() {},
    schedulePoll() {},
    stopPolling() {},
    loadSeriesCollectionsBar() {},
    api: async (url) => {
      if (url.includes('maintOnly=1')) return maintDeferred.promise;
      if (url.includes('/maintenance-jobs')) return [];
      return {
        series: { id: 'ser-cover', name: 'Cover Mode Test', booksCount: 2, booksReadCount: 0, metadata: { title: 'Cover Mode Test' } },
        books: [
          { id: 'b1', name: 'Vol 1', number: 1, size: '10 MB', media: { pagesCount: 20 } },
          { id: 'b2', name: 'Vol 2', number: 2, size: '12 MB', media: { pagesCount: 22 } },
        ],
        booksTotal: 2,
        hasMoreBooks: false,
        bookExtras: {},
        library: { id: 'l1', name: '主库', providerType: 'local' },
      };
    },
  });

  vm.runInContext(actionMenuSlice + '\n' + detailSlice, ctx);
  await ctx.renderSeriesDetail('ser-cover', { throwOnError: true });
  assert.equal(booksBodyInnerHTMLWrites, 1, 'initial render writes booksBody once');

  // Open maintenance panel and resolve async maintOnly=1 with bookMaint payload
  maintPanel.open = true;
  const statsPending = maintPanel.ontoggle();
  maintDeferred.resolve({
    indexSummary: '已有 2 卷索引',
    coverSummary: '已缓存',
    downloadStat: '尚无统计',
    bookMaint: {
      b1: { indexStatus: '索引：20 页', downloadStat: '5 MB/s' },
    },
  });
  await statsPending;

  assert.equal(booksBodyInnerHTMLWrites, 1, 'cover mode must NOT rewrite booksBody.innerHTML on maintOnly=1 resolve');
  assert.match(maintStats.innerHTML, /已有 2 卷索引/);
});

test('P1-C1: centralized schedulePoll/stopPolling prevents visibilitychange double-fire and rejects stale routeSeq', async () => {
  const timers = [];
  const docListeners = new Map();
  const doc = {
    hidden: false,
    visibilityState: 'visible',
    addEventListener(type, fn) { docListeners.set(type, fn); },
  };
  const pollSlice = extractSlice('  let pollRunSeq = 0;', '  async function api(');
  const state = {
    routeSeq: 1,
    pollTimer: null,
    pollFn: null,
    pollRun: null,
    pollSeq: null,
    pollToken: 0,
    pollInFlight: false,
    pollInFlightToken: 0,
    authCheckedAt: 123,
  };
  const ctx = vm.createContext({
    document: doc,
    state,
    routeSeq: 1,
    setTimeout(fn, ms) {
      const t = { fn, ms, cleared: false };
      timers.push(t);
      return t;
    },
    clearTimeout(t) { if (t) t.cleared = true; },
  });
  vm.runInContext(pollSlice, ctx);

  // 1. In-flight poll must NOT be double-fired by visibilitychange
  let inFlightCalls = 0;
  const gate = Promise.withResolvers();
  ctx.schedulePoll(async () => {
    inFlightCalls += 1;
    await gate.promise;
  }, 1000, 1);
  assert.equal(timers.length, 1);
  timers.shift().fn();
  assert.equal(inFlightCalls, 1);
  assert.equal(state.pollInFlight, true);

  // Simulate tab switch back while poll is still in flight
  docListeners.get('visibilitychange')();
  assert.equal(inFlightCalls, 1, 'visibilitychange must NOT re-enter while pollInFlight is true');

  gate.resolve();
  await new Promise((r) => setImmediate(r));
  assert.equal(state.pollInFlight, false);

  // 2. After route advances to seq=2, stale seq=1 calls to schedulePoll/stopPolling are ignored
  ctx.routeSeq = 2;
  state.routeSeq = 2;
  let newRoutePollRan = 0;
  ctx.schedulePoll(() => { newRoutePollRan += 1; }, 2000, 2);
  assert.equal(timers.length, 1);

  // Stale route seq=1 tries to stopPolling and schedulePoll
  ctx.stopPolling(1);
  assert.equal(timers[0].cleared, false, 'stale stopPolling(1) must NOT cancel seq=2 timer');
  assert.notEqual(state.pollFn, null);

  let zombieRan = 0;
  ctx.schedulePoll(() => { zombieRan += 1; }, 500, 1);
  assert.equal(timers.length, 1, 'stale schedulePoll(..., 1) must NOT schedule zombie timer');

  timers.shift().fn();
  assert.equal(newRoutePollRan, 1);
  assert.equal(zombieRan, 0);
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


test('W2B #16: detail cover uses contain with var(--bg-input) and webui.ui.coverFit controls data-cover-fit', async () => {
  // CSS checks: detail cover contain, zero #141821 in cover frames, contain preference selectors
  assert.match(cssSource, /\.detail-cover-frame\s*\{[^}]*background:\s*var\(--bg-input\)/);
  assert.match(cssSource, /\.detail-cover-frame img\s*\{[^}]*object-fit:\s*contain;/);
  assert.doesNotMatch(cssSource, /#141821\b/, 'legacy #141821 cover frame backgrounds must be replaced with var(--bg-input)');
  for (const sel of [
    'html[data-cover-fit="contain"] .poster-thumb img',
    'html[data-cover-fit="contain"] .bgm-candidate img',
    'html[data-cover-fit="contain"] .book-bangumi-candidate img',
    'html[data-cover-fit="contain"] .continue-card img',
    'html[data-cover-fit="contain"] .org-header-cover img',
    'html[data-cover-fit="contain"] .history-cover img',
  ]) {
    assert.ok(cssSource.includes(sel), `app.css must contain selector ${sel}`);
  }

  // JS displayPref & /account integration
  const h = makePrefsSandbox({
    pathname: '/account',
    apiHandler: async (url) => {
      if (url === '/api/v1/client-settings/user/list') {
        return { 'webui.ui.coverFit': { value: 'contain' } };
      }
      return null;
    },
  });

  assert.equal(h.ctx.DISPLAY_PREFS.coverFit.key, 'webui.ui.coverFit');
  assert.equal(h.ctx.displayPref('coverFit'), 'cover');
  assert.equal(h.dataset.coverFit, undefined);

  const html = h.ctx.displayPrefCardHTML();
  h.parseControlsFromHTML(html);
  h.ctx.bindDisplayPrefControls(h.root);
  const coverSelect = h.controls.get('disp-pref-coverFit');
  assert.ok(coverSelect, '#disp-pref-coverFit must render in displayPrefCardHTML');

  // Remote sync applies contain immediately and updates /account select
  await h.ctx.ensureDisplayPrefs();
  assert.equal(h.ctx.displayPref('coverFit'), 'contain');
  assert.equal(h.dataset.coverFit, 'contain');
  assert.equal(coverSelect.value, 'contain');

  // Changing back to cover persists PATCH, removes data-cover-fit, and emits label toast
  coverSelect.value = 'cover';
  await coverSelect.onchange();
  const patch = h.apiCalls.filter((c) => c.method === 'PATCH').at(-1);
  assert.deepEqual(JSON.parse(JSON.stringify(patch.body)), { 'webui.ui.coverFit': { value: 'cover' } });
  assert.equal(h.dataset.coverFit, undefined);
  assert.equal(h.toasts.at(-1).msg, '已保存显示偏好：裁剪铺满');

  // Saving contain sets dataset.coverFit and emits label toast
  coverSelect.value = 'contain';
  await coverSelect.onchange();
  assert.equal(h.dataset.coverFit, 'contain');
  assert.equal(h.toasts.at(-1).msg, '已保存显示偏好：完整显示不裁切');

  // resetDisplayPrefs clears dataset.coverFit
  h.ctx.resetDisplayPrefs();
  assert.equal(h.dataset.coverFit, undefined);
});


test('v4.5.1 1A: coverThumbURL includes placeholder=1 and 404/exhausted cover adds cover-empty with zero secondary refetch', async () => {
  const origin = 'https://fixture.example';
  const listeners = new Map();
  const timers = new Set();
  const fetchCalls = [];
  let fetchResponder = async () => ({ status: 404, headers: { get: () => null } });

  const ctx = vm.createContext({
    URL,
    AbortController,
    location: { origin },
    state: { coverVer: 99 },
    currentUserId: () => 'u-reader',
    document: { addEventListener: (type, fn) => listeners.set(type, fn) },
    fetch: async (url, opts) => {
      fetchCalls.push({ url, opts });
      return fetchResponder(url, opts);
    },
    setTimeout(run, delay) {
      const t = { run, delay };
      timers.add(t);
      return t;
    },
    clearTimeout(t) { timers.delete(t); },
  });

  vm.runInContext([
    extractSlice('  function coverThumbURL(', '  function isSeriesPath('),
    extractSlice('  const coverRetryDelays', '  // --- Reader Return Silent Refresh ---'),
    'globalThis.coverRetries = coverRetries;',
  ].join('\n'), ctx);

  for (const type of ['series', 'books', 'collections', 'readlists']) {
    assert.equal(
      ctx.coverThumbURL(type, 'item-1'),
      `/api/v1/${type}/item-1/thumbnail?u=u-reader&v=99&defer=1&placeholder=1`,
    );
  }

  const makeImg = (src) => {
    const classes = new Set();
    const frameClasses = new Set();
    const frame = {
      classes: frameClasses,
      classList: { add: (c) => frameClasses.add(c), remove: (c) => frameClasses.delete(c) },
    };
    return {
      tagName: 'IMG',
      src,
      isConnected: true,
      classes,
      frame,
      parentElement: frame,
      closest: () => frame,
      classList: { add: (c) => classes.add(c), remove: (c) => classes.delete(c) },
    };
  };

  // 1. 404 permanent missing cover -> single probe, adds cover-empty, does NOT strip defer or mutate img.src
  const origSrc = origin + ctx.coverThumbURL('series', 'missing-1');
  const img404 = makeImg(origSrc);
  listeners.get('error')({ type: 'error', target: img404 });
  assert.equal(timers.size, 1);
  const [t1] = timers;
  timers.delete(t1);
  t1.run();
  await flushMicrotasks();

  assert.equal(fetchCalls.length, 1);
  assert.equal(img404.src, origSrc, '404 fallback must NOT strip defer or rewrite img.src');
  assert.equal(img404.classes.has('cover-empty'), true, '404 fallback must mark img.cover-empty');
  assert.equal(img404.classes.has('cover-warming'), false);
  assert.equal(ctx.coverRetries.has(img404), false);

  // Duplicate error on same failed src schedules zero timers and zero fetches
  listeners.get('error')({ type: 'error', target: img404 });
  assert.equal(timers.size, 0);
  assert.equal(fetchCalls.length, 1);

  // Subsequent successful load removes cover-empty
  listeners.get('load')({ type: 'load', target: img404 });
  assert.equal(img404.classes.has('cover-empty'), false);
});

test('detail retained restore banner differentiates admin full restore vs non-admin self-progress restore', async () => {
  const retainedSlice = extractSlice('  // --- Retained User Records Vault Card & Detail Restore Banner ---', '  // --- Admin Console (/admin) ---');

  async function runCase({ uid, kind, entityID, matchResponse }) {
    const apiCalls = [];
    const toasts = [];
    let restoredCalled = 0;
    let coverBumped = 0;
    const bannerBox = {
      _html: '',
      _btn: null,
      get innerHTML() { return this._html; },
      set innerHTML(v) {
        this._html = String(v);
        this._btn = this._html.includes('id="detail-retained-restore-btn"')
          ? { id: 'detail-retained-restore-btn', disabled: false, isConnected: true, textContent: '', onclick: null }
          : null;
      },
      querySelector(sel) { return sel === '#detail-retained-restore-btn' ? this._btn : null; },
    };
    const ctx = vm.createContext({
      document: {
        getElementById: (id) => (id === 'series-retained-banner' || id === 'book-retained-banner' ? bannerBox : bannerBox._btn),
      },
      currentUserId: () => uid,
      esc: (v) => String(v == null ? '' : v),
      bumpCoverVersion: () => { coverBumped += 1; },
      toast: (msg, type) => toasts.push({ msg, type }),
      api: async (url, opts = {}) => {
        apiCalls.push({ url, method: (opts.method || 'GET').toUpperCase(), headers: opts.headers || {} });
        if (url.endsWith('/retained-matches')) return matchResponse;
        if (url.endsWith('/retained-restore')) return { restoredCount: 1, progressRestored: 1 };
        return {};
      },
    });
    vm.runInNewContext(`${retainedSlice}\nthis.loadDetailRetainedBanner = loadDetailRetainedBanner;`, ctx);
    ctx.loadDetailRetainedBanner(kind, entityID, {
      isCurrent: () => true,
      onRestored: () => { restoredCalled += 1; },
    });
    await flushMicrotasks();
    return { bannerBox, apiCalls, toasts, getRestoredCalled: () => restoredCalled, getCoverBumped: () => coverBumped };
  }

  // 1. Admin on series detail sees "恢复数据记录" and POSTs /api/v1/series/{id}/retained-restore with X-FK115-User-Id
  const adm = await runCase({
    uid: 'admin',
    kind: 'series',
    entityID: '0000000000SN1',
    matchResponse: {
      isAdmin: true,
      canRestore: true,
      hasManualMeta: true,
      hasCustomCover: true,
      progressUserCount: 2,
      collectionCount: 1,
      records: [{ id: 'ret_1' }],
    },
  });
  assert.ok(adm.bannerBox.innerHTML.includes('恢复数据记录'));
  assert.ok(adm.bannerBox.innerHTML.includes('手工元数据'));
  assert.ok(adm.bannerBox._btn && typeof adm.bannerBox._btn.onclick === 'function');
  await adm.bannerBox._btn.onclick();
  const admPost = adm.apiCalls.find((c) => c.url === '/api/v1/series/0000000000SN1/retained-restore' && c.method === 'POST');
  assert.ok(admPost && admPost.headers['X-FK115-User-Id'] === 'admin');
  assert.equal(adm.getRestoredCalled(), 1);
  assert.equal(adm.getCoverBumped(), 1);

  // 2. Non-admin with own progress on book detail sees ONLY "恢复我的阅读进度"
  const bob = await runCase({
    uid: 'u-bob',
    kind: 'book',
    entityID: '0000000000BN1',
    matchResponse: {
      isAdmin: false,
      canRestore: false,
      canRestoreOwnProgress: true,
      records: [{ id: 'ret_2', targetBookName: 'Vol01.cbz', page: 33, completed: false }],
    },
  });
  assert.ok(bob.bannerBox.innerHTML.includes('恢复我的阅读进度'));
  assert.equal(bob.bannerBox.innerHTML.includes('恢复数据记录'), false);
  await bob.bannerBox._btn.onclick();
  const bobPost = bob.apiCalls.find((c) => c.url === '/api/v1/books/0000000000BN1/retained-restore' && c.method === 'POST');
  assert.ok(bobPost && bobPost.headers['X-FK115-User-Id'] === 'u-bob');
  assert.equal(bob.getRestoredCalled(), 1);
  assert.equal(bob.getCoverBumped(), 0, 'non-admin self-progress restore must not bump cover version');

  // 3. Non-admin without own progress sees ZERO banner
  const carol = await runCase({
    uid: 'u-carol',
    kind: 'series',
    entityID: '0000000000SN1',
    matchResponse: { isAdmin: false, canRestore: false, canRestoreOwnProgress: false, records: [] },
  });
  assert.equal(carol.bannerBox.innerHTML, '');
});

