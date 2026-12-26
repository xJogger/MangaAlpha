'use strict';

const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

const {
  ROOT_DIR,
  STRICT_TYPED_SHARDS,
  readAppJSSource,
  loadTypeScriptAPI,
} = require('./ui-bundle.cjs');

const ERROR_CODES_PATH = path.join(ROOT_DIR, 'tests/contracts/error_codes/error_codes.json');
const READER_HOST_DIR = path.join(ROOT_DIR, 'web/reader/host');
const APPLY_HOST_PATH = path.join(ROOT_DIR, 'web/reader/apply-host.py');
const STATIC_DIR = path.join(ROOT_DIR, 'internal/httpserver/static');

function createStorageMock(initial = {}) {
  const map = new Map(Object.entries(initial));
  return {
    get length() { return map.size; },
    key: (i) => Array.from(map.keys())[i] ?? null,
    getItem: (k) => (map.has(String(k)) ? map.get(String(k)) : null),
    setItem: (k, v) => { map.set(String(k), String(v)); },
    removeItem: (k) => { map.delete(String(k)); },
    _map: map,
  };
}

function createInteractiveDom() {
  const docListeners = new Map();
  const byId = new Map();

  function makeEl(tagName = 'DIV') {
    const attrs = new Map();
    const el = {
      tagName: String(tagName).toUpperCase(),
      id: '',
      className: '',
      innerHTML: '',
      textContent: '',
      value: '',
      hidden: false,
      disabled: false,
      isConnected: true,
      style: {},
      dataset: {},
      children: [],
      parentElement: null,
      get parentNode() { return el.parentElement; },
      offsetWidth: 140,
      scrollHeight: 90,
      scrollTop: 0,
      classList: { add() {}, remove() {}, toggle() { return true; } },
      setAttribute(k, v) {
        attrs.set(k, String(v));
        if (k === 'id') {
          el.id = String(v);
          byId.set(el.id, el);
        }
        if (k === 'class') {
          el.className = String(v);
        }
      },
      getAttribute(k) {
        if (k === 'id' && el.id) return el.id;
        if (k === 'class' && el.className) return el.className;
        return attrs.has(k) ? attrs.get(k) : null;
      },
      removeAttribute(k) { attrs.delete(k); },
      hasAttribute(k) { return attrs.has(k); },
      appendChild(child) {
        if (child) {
          if (child.parentElement && Array.isArray(child.parentElement.children)) {
            const prevIdx = child.parentElement.children.indexOf(child);
            if (prevIdx >= 0) child.parentElement.children.splice(prevIdx, 1);
          }
          child.parentElement = el;
          el.children.push(child);
        }
        return child;
      },
      removeChild(child) {
        if (child && Array.isArray(el.children)) {
          const idx = el.children.indexOf(child);
          if (idx >= 0) el.children.splice(idx, 1);
          if (child.parentElement === el) child.parentElement = null;
        }
        return child;
      },
      remove() {
        if (el.parentElement && typeof el.parentElement.removeChild === 'function') {
          el.parentElement.removeChild(el);
        }
      },
      getBoundingClientRect() {
        return { top: 10, bottom: 40, left: 10, right: 100, width: 90, height: 30 };
      },
      contains(node) {
        if (node === el) return true;
        return el.children.some((c) => c === node || (typeof c.contains === 'function' && c.contains(node)));
      },
      closest(selector) {
        let cur = el;
        while (cur) {
          if (matchesSimpleSelector(cur, selector)) return cur;
          cur = cur.parentElement;
        }
        return null;
      },
      focus() {},
      blur() {},
      click() { if (typeof el.onclick === 'function') el.onclick({ target: el, stopPropagation() {}, preventDefault() {} }); },
      addEventListener() {},
      removeEventListener() {},
      querySelector(sel) { return el.querySelectorAll(sel)[0] || null; },
      querySelectorAll(sel) {
        const out = [];
        const walk = (node) => {
          for (const child of node.children || []) {
            if (matchesSimpleSelector(child, sel)) out.push(child);
            walk(child);
          }
        };
        walk(el);
        return out;
      },
    };
    return el;
  }

  function matchesSimpleSelector(el, sel) {
    if (!el || !sel) return false;
    const clsNotDisabled = /^\.([a-zA-Z0-9_-]+):not\(:disabled\)$/.exec(sel);
    if (clsNotDisabled) {
      return !el.disabled && String(el.className || '').split(/\s+/).includes(clsNotDisabled[1]);
    }
    if (sel.startsWith('.')) {
      return String(el.className || '').split(/\s+/).includes(sel.slice(1));
    }
    const attrMatch = /^\[([a-zA-Z0-9_-]+)(?:="([^"]*)")?\]$/.exec(sel);
    if (attrMatch) {
      const val = el.getAttribute?.(attrMatch[1]);
      if (attrMatch[2] !== undefined) return val === attrMatch[2];
      return val !== null && val !== undefined;
    }
    if (sel.startsWith('#')) return el.id === sel.slice(1);
    return false;
  }

  function parseLangControlInto(container, htmlStr) {
    container.innerHTML = htmlStr;
    container.children = [];
    const btnMatch = /<button\b([^>]*)>([\s\S]*?)<\/button>/.exec(htmlStr);
    if (!btnMatch) return;
    const parseAttrs = (rawAttrs, target) => {
      for (const m of rawAttrs.matchAll(/([a-zA-Z0-9_-]+)(?:="([^"]*)")?/g)) {
        if (m[1] === 'hidden') target.hidden = true;
        else target.setAttribute(m[1], m[2] !== undefined ? m[2] : '');
      }
    };

    const isMenu = htmlStr.includes('data-lang-mode="menu"');
    if (!isMenu) {
      const btn = makeEl('button');
      parseAttrs(btnMatch[1], btn);
      btn.textContent = btnMatch[2];
      container.appendChild(btn);
      return;
    }

    const wrap = makeEl('div');
    wrap.setAttribute('data-lang-control', '1');
    const btn = makeEl('button');
    parseAttrs(btnMatch[1], btn);
    btn.textContent = btnMatch[2];
    wrap.appendChild(btn);

    const panelMatch = /<div\b([^>]*data-lang-menu="1"[^>]*)>([\s\S]*?)<\/div>/.exec(htmlStr);
    if (panelMatch) {
      const panel = makeEl('div');
      parseAttrs(panelMatch[1], panel);
      for (const om of panelMatch[2].matchAll(/<button\b([^>]*)>([\s\S]*?)<\/button>/g)) {
        const opt = makeEl('button');
        parseAttrs(om[1], opt);
        opt.textContent = om[2];
        panel.appendChild(opt);
      }
      wrap.appendChild(panel);
    }
    container.appendChild(wrap);
  }

  const appEl = makeEl('div');
  appEl.id = 'app';
  byId.set('app', appEl);
  for (const id of [
    'login-theme-btn', 'login-form', 'login-user', 'login-pass', 'login-submit',
    'setup-theme-btn', 'setup-form', 'setup-user', 'setup-pass', 'setup-pass2', 'setup-submit',
    'theme-toggle-btn', 'logout-btn', 'global-search-form', 'global-search-input',
    'site-footer-version', 'site-footer-sep',
  ]) {
    const e = makeEl('div');
    e.id = id;
    byId.set(id, e);
  }
  const bodyEl = makeEl('body');
  const docEl = {
    lang: 'zh-CN',
    dataset: {},
    classList: { add() {}, remove() {}, toggle() {} },
    style: { setProperty() {} },
    setAttribute(k, v) { if (k === 'lang') docEl.lang = String(v); },
    removeAttribute() {},
    clientWidth: 1280,
    clientHeight: 800,
  };
  const doc = {
    title: '',
    hidden: false,
    visibilityState: 'visible',
    activeElement: null,
    documentElement: docEl,
    body: bodyEl,
    getElementById: (id) => byId.get(id) || null,
    querySelector: (sel) => appEl.querySelector(sel) || bodyEl.querySelector(sel),
    querySelectorAll: (sel) => [...appEl.querySelectorAll(sel), ...bodyEl.querySelectorAll(sel)],
    addEventListener(type, fn) {
      if (!docListeners.has(type)) docListeners.set(type, []);
      docListeners.get(type).push(fn);
    },
    removeEventListener(type, fn) {
      const list = docListeners.get(type) || [];
      const idx = list.indexOf(fn);
      if (idx >= 0) list.splice(idx, 1);
    },
    dispatchEvent(type, ev) {
      for (const fn of (docListeners.get(type) || []).slice()) fn(ev);
    },
    createElement: makeEl,
  };

  return { doc, docEl, appEl, bodyEl, byId, makeEl, parseLangControlInto };
}

async function bootFullSpaBundle({
  initialStorage = {},
  navigatorLanguage = 'en-US',
  navigatorLanguages = ['en-US', 'en'],
  androidBridge = undefined,
  pathname = '/login',
  authResponse = { claimed: true, authenticated: false, username: '' },
} = {}) {
  const source = readAppJSSource();
  const storage = createStorageMock(initialStorage);
  const dom = createInteractiveDom();
  const winListeners = new Map();
  let capturedMA = null;

  const win = {
    matchMedia: () => ({ matches: false, addEventListener() {}, addListener() {} }),
    addEventListener(type, fn) {
      if (!winListeners.has(type)) winListeners.set(type, []);
      winListeners.get(type).push(fn);
    },
    removeEventListener() {},
    dispatchWindowEvent(type, ev) {
      for (const fn of (winListeners.get(type) || []).slice()) fn(ev);
    },
    scrollTo() {},
    scrollX: 0,
    scrollY: 0,
    location: { pathname, search: '', hash: '', origin: 'http://127.0.0.1:25600', href: `http://127.0.0.1:25600${pathname}` },
    history: {
      state: null,
      replaceState(_s, _t, nextUrl) {
        if (typeof nextUrl === 'string') {
          const parsed = new URL(nextUrl, 'http://127.0.0.1:25600');
          win.location.pathname = parsed.pathname;
          win.location.search = parsed.search;
          win.location.hash = parsed.hash;
          win.location.href = parsed.href;
        }
      },
      pushState(_s, _t, nextUrl) {
        win.history.replaceState(_s, _t, nextUrl);
      },
    },
    navigator: {
      userAgent: 'Mozilla/5.0',
      language: navigatorLanguage,
      languages: navigatorLanguages,
    },
    localStorage: storage,
    sessionStorage: createStorageMock(),
    requestAnimationFrame: () => 0,
    URLSearchParams,
    URL,
    AbortController,
    Set, Map, WeakMap, Promise, Error, Object, Array, Number, String, Boolean, Date, JSON, RegExp, Symbol, Math,
    encodeURIComponent, decodeURIComponent, parseFloat, parseInt,
    setTimeout: (fn, ms, ...args) => {
      const handle = setTimeout(fn, ms, ...args);
      if (handle && typeof handle.unref === 'function') handle.unref();
      return handle;
    },
    clearTimeout,
    document: dom.doc,
  };
  if (androidBridge) {
    win.MangaAlphaAndroid = androidBridge;
  }
  win.window = win;
  win.self = win;
  win.fetch = async () => ({
    ok: true,
    status: 200,
    headers: { get: () => 'application/json' },
    json: async () => authResponse,
    text: async () => JSON.stringify(authResponse),
  });

  let internalRef = undefined;
  Object.defineProperty(win, '__MA_INTERNAL__', {
    configurable: true,
    enumerable: true,
    get() { return internalRef; },
    set(v) { internalRef = v; if (v) capturedMA = v; },
  });

  vm.runInContext(source, vm.createContext(win), { filename: 'app.js' });
  await new Promise((r) => setImmediate(r));
  return { win, dom, storage, MA: capturedMA };
}

test('MA.i18n defaults deterministically to zh-CN even when navigator.language is en-US, syncs <html lang>, and rejects unknown codes cleanly', async () => {
  const { dom, storage, MA } = await bootFullSpaBundle({
    navigatorLanguage: 'en-US',
    navigatorLanguages: ['en-US', 'en'],
    initialStorage: {},
  });

  assert.equal(MA.i18n.getUiLang(), 'zh-CN');
  assert.equal(dom.docEl.lang, 'zh-CN');
  assert.equal(storage.getItem('fk115_ui_lang'), null);
  assert.deepEqual(
    Array.from(MA.i18n.listLocales(), (l) => l.code),
    ['zh-CN', 'en'],
  );
  assert.equal(MA.i18n.isSupported('zh-CN'), true);
  assert.equal(MA.i18n.isSupported('en'), true);
  assert.equal(MA.i18n.isSupported('fr'), false);

  // Lexicographically earlier 01-i18n-dict-admin-en.js must merge cleanly into 'en'.
  MA.i18n.setUiLang('en', { rerender: false });
  assert.equal(MA.i18n.getUiLang(), 'en');
  assert.equal(dom.docEl.lang, 'en');
  assert.equal(storage.getItem('fk115_ui_lang'), 'en');
  assert.equal(MA.i18n.t('书架'), 'Home');
  assert.equal(MA.i18n.t('远端挂载'), 'Remote Mounts');
  assert.equal(MA.i18n.t('请求失败 ({status})', { status: 503 }), 'Request failed (HTTP 503)');

  // Unknown locale falls back deterministically to zh-CN.
  assert.equal(MA.i18n.setUiLang('xx-UNKNOWN', { rerender: false }), 'zh-CN');
  assert.equal(MA.i18n.getUiLang(), 'zh-CN');
  assert.equal(dom.docEl.lang, 'zh-CN');
  assert.equal(MA.i18n.t('请求失败 ({status})', { status: 503 }), '请求失败 (503)');
  assert.equal(MA.i18n.formatDate(''), '—');
  assert.notEqual(MA.i18n.formatDate('2026-12-26T10:00:00Z'), '—');
});

test('MA.i18n strict shards include all three new i18n modules', () => {
  for (const mod of ['01-i18n-dict-en.js', '01-i18n-dict-admin-en.js', '02-i18n-runtime.js']) {
    assert.equal(STRICT_TYPED_SHARDS.has(mod), true, `expected ${mod} in STRICT_TYPED_SHARDS`);
  }
});

test('MA.i18n topbar control switches from 2-locale one-click toggle to 3-locale dropdown menu after runtime registerLocale(zh-TW)', async () => {
  const { dom, storage, MA } = await bootFullSpaBundle();

  // 2 locales: one-click toggle showing target locale's shortBadge.
  const htmlZh = MA.i18n.renderLangControlHTML({ id: 'lang-toggle-btn' });
  assert.match(htmlZh, /data-lang-btn="1"/);
  assert.match(htmlZh, /data-lang-mode="toggle"/);
  assert.match(htmlZh, /data-lang-next="en"/);
  assert.match(htmlZh, />EN<\/button>/);

  const slot = dom.makeEl('div');
  dom.parseLangControlInto(slot, htmlZh);
  MA.i18n.bindLangControls(slot);
  slot.querySelector('[data-lang-btn]').click();
  assert.equal(MA.i18n.getUiLang(), 'en');
  assert.equal(dom.docEl.lang, 'en');
  assert.equal(storage.getItem('fk115_ui_lang'), 'en');

  const htmlEn = MA.i18n.renderLangControlHTML({ id: 'lang-toggle-btn' });
  assert.match(htmlEn, /data-lang-mode="toggle"/);
  assert.match(htmlEn, /data-lang-next="zh-CN"/);
  assert.match(htmlEn, />中<\/button>/);

  // Dynamically register a 3rd locale (zh-TW) after boot + Object.freeze(MA.i18n).
  MA.i18n.registerLocale(
    {
      code: 'zh-TW',
      autonym: '繁體中文',
      shortBadge: '繁',
      dateLocale: 'zh-TW',
      readerLocale: 'zh-Hant',
      isSourceLocale: false,
    },
    () => ({ '书架': '書架', '登录': '登入' }),
  );
  assert.deepEqual(
    Array.from(MA.i18n.listLocales(), (l) => l.code),
    ['zh-CN', 'en', 'zh-TW'],
  );

  // >= 3 locales: control automatically becomes a compact dropdown menu listing all autonyms.
  const htmlMenu = MA.i18n.renderLangControlHTML({ id: 'lang-toggle-btn' });
  assert.match(htmlMenu, /data-lang-mode="menu"/);
  assert.match(htmlMenu, /data-lang-menu="1"/);
  assert.match(htmlMenu, /简体中文/);
  assert.match(htmlMenu, /English/);
  assert.match(htmlMenu, /繁體中文/);

  dom.parseLangControlInto(slot, htmlMenu);
  MA.i18n.bindLangControls(slot);
  const triggerBtn = slot.querySelector('[data-lang-btn]');
  const menuPanel = slot.querySelector('[data-lang-menu]');
  assert.equal(menuPanel.hidden, true);
  triggerBtn.click();
  assert.equal(menuPanel.hidden, false);
  assert.equal(triggerBtn.getAttribute('aria-expanded'), 'true');

  const twOpt = menuPanel.querySelector('[data-lang-option="zh-TW"]');
  assert.ok(twOpt, 'expected zh-TW option inside dropdown menu');
  twOpt.click();
  assert.equal(menuPanel.hidden, true);
  assert.equal(MA.i18n.getUiLang(), 'zh-TW');
  assert.equal(dom.docEl.lang, 'zh-TW');
  assert.equal(storage.getItem('fk115_ui_lang'), 'zh-TW');
  assert.equal(MA.i18n.t('书架'), '書架');
  assert.equal(MA.i18n.t('登录'), '登入');

  // Verify shell renders 3-locale menu control when >= 3 locales registered.
  const shellTarget = dom.appEl;
  MA.state.auth = { claimed: true, authenticated: true, userId: 'admin', username: 'admin', isAdmin: true };
  MA.core.renderShell('home', '<div id="page-content"></div>');
  assert.match(shellTarget.innerHTML, /data-lang-mode="menu"/);
  assert.match(shellTarget.innerHTML, /繁體中文/);
});

test('/account language card dynamically renders all registered locales from MA.i18n.listLocales()', async () => {
  const { win, dom, MA } = await bootFullSpaBundle({ pathname: '/login' });
  const pageContent = dom.makeEl('main');
  pageContent.id = 'page-content';
  dom.byId.set('page-content', pageContent);
  for (const id of [
    'acc-low-bandwidth', 'acc-low-bandwidth-hint', 'acc-low-bandwidth-reset', 'acc-low-bandwidth-policy',
    'acc-pw-form', 'acc-ak-create', 'kobo', 'acc-devices', 'acc-connections-count', 'acc-logout-btn',
    'theme-toggle-btn', 'logout-btn', 'global-search-form', 'global-search-input',
  ]) {
    const e = dom.makeEl('div');
    e.id = id;
    dom.byId.set(id, e);
  }
  win.fetch = async (url) => {
    const body = String(url).includes('/admin/api/me')
      ? { user: { username: 'reader' }, preferences: { lowBandwidthPolicy: 'default_off' }, visibleLibraries: [], authorizedLibraries: [], isAdmin: false }
      : [];
    return {
      ok: true,
      status: 200,
      headers: { get: () => 'application/json' },
      json: async () => body,
      text: async () => JSON.stringify(body),
    };
  };
  MA.i18n.registerLocale({
    code: 'zh-TW',
    autonym: '繁體中文',
    shortBadge: '繁',
    dateLocale: 'zh-TW',
    readerLocale: 'zh-Hant',
    isSourceLocale: false,
  });
  MA.state.auth = { claimed: true, authenticated: true, userId: 'u1', username: 'reader', isAdmin: false };
  await MA.shelf.renderAccountPage();
  assert.match(pageContent.innerHTML, /id="acc-lang-card"/);
  assert.match(pageContent.innerHTML, /id="acc-ui-lang-select"/);
  assert.match(pageContent.innerHTML, /<option value="zh-CN"[^>]*>简体中文<\/option>/);
  assert.match(pageContent.innerHTML, /<option value="en"[^>]*>English<\/option>/);
  assert.match(pageContent.innerHTML, /<option value="zh-TW"[^>]*>繁體中文<\/option>/);
});

test('Android WebView bridge syncs language bidirectionally without recursion loops', async () => {
  const nativeSetCalls = [];
  const { win, dom, storage, MA } = await bootFullSpaBundle({
    initialStorage: {},
    androidBridge: {
      getUiLang: () => 'en',
      setUiLang: (code) => { nativeSetCalls.push(code); },
    },
  });

  // Boot honors native bridge language and does not echo back to setUiLang.
  assert.equal(MA.i18n.getUiLang(), 'en');
  assert.equal(dom.docEl.lang, 'en');
  assert.equal(storage.getItem('fk115_ui_lang'), 'en');
  assert.deepEqual(nativeSetCalls, []);

  // User-initiated switch calls MangaAlphaAndroid.setUiLang once.
  MA.i18n.setUiLang('zh-CN', { rerender: false });
  assert.equal(MA.i18n.getUiLang(), 'zh-CN');
  assert.equal(dom.docEl.lang, 'zh-CN');
  assert.deepEqual(nativeSetCalls, ['zh-CN']);

  // Native-initiated callback via window.__MA_SET_LANG__ must NOT call setUiLang back.
  assert.equal(typeof win.__MA_SET_LANG__, 'function');
  win.__MA_SET_LANG__('en');
  assert.equal(MA.i18n.getUiLang(), 'en');
  assert.equal(dom.docEl.lang, 'en');
  assert.deepEqual(nativeSetCalls, ['zh-CN']);
});

test('translateApiError covers 100% of active error_codes.json en messages and falls back cleanly', async () => {
  const { MA } = await bootFullSpaBundle();
  const catalog = JSON.parse(fs.readFileSync(ERROR_CODES_PATH, 'utf8'));
  assert.ok(Array.isArray(catalog.active) && catalog.active.length > 0);

  MA.i18n.setUiLang('en', { rerender: false });
  const missing = [];
  const mismatched = [];
  for (const item of catalog.active) {
    const got = MA.i18n.translateApiError(item.code, '中文回退');
    if (!got || got === '中文回退') {
      missing.push(item.code);
    } else if (got !== item.messages.en) {
      mismatched.push({ code: item.code, expected: item.messages.en, actual: got });
    }
  }
  assert.deepEqual(missing, [], `missing EN error translations: ${missing.join(', ')}`);
  assert.deepEqual(mismatched, [], `mismatched EN error translations: ${JSON.stringify(mismatched.slice(0, 5))}`);

  // Unlisted error codes fall back cleanly to fallback message or HTTP status.
  assert.equal(MA.i18n.translateApiError('UNLISTED_ERROR_XYZ', 'Custom fallback'), 'Custom fallback');
  assert.equal(MA.i18n.translateApiError('UNLISTED_ERROR_XYZ', 'UNLISTED_ERROR_XYZ', 502), 'Request failed (HTTP 502)');

  // Source locale preserves tailored backend Chinese messages.
  MA.i18n.setUiLang('zh-CN', { rerender: false });
  assert.equal(MA.i18n.translateApiError('REMOTE_MOUNT_DISABLED', '后端定制中文说明'), '后端定制中文说明');
});

test('static HTML pages (app.html, web_404.html, web_error.html) sync fk115_ui_lang with zh-CN default', () => {
  for (const rel of ['ui/app.html', 'web_404.html', 'web_error.html']) {
    const html = fs.readFileSync(path.join(STATIC_DIR, rel), 'utf8');
    assert.match(html, /<html lang="zh-CN">/, `${rel} must default to lang="zh-CN"`);
    assert.match(html, /fk115_ui_lang/, `${rel} must read fk115_ui_lang`);
    assert.match(html, /documentElement\.lang/, `${rel} must sync document.documentElement.lang`);
  }
});

test('Web Reader ReaderHostI18n.ts enforces RawLocalStorage (forbids AppStorage.local), registry lookup, and apply-host.py <= 450 lines', () => {
  const hostI18nPath = path.join(READER_HOST_DIR, 'ReaderHostI18n.ts');
  const hostI18nEnPath = path.join(READER_HOST_DIR, 'ReaderHostI18nEn.ts');
  const themeJsPath = path.join(READER_HOST_DIR, 'reader-theme.js');

  const hostI18nSrc = fs.readFileSync(hostI18nPath, 'utf8');
  const hostI18nEnSrc = fs.readFileSync(hostI18nEnPath, 'utf8');
  const themeJsSrc = fs.readFileSync(themeJsPath, 'utf8');
  const applyHostSrc = fs.readFileSync(APPLY_HOST_PATH, 'utf8');

  // Source contracts
  assert.match(hostI18nSrc, /RawLocalStorage\.get\(\s*UI_LANG_STORAGE_KEY\s*\)/);
  assert.equal(/\bAppStorage\.local\b/.test(hostI18nSrc.replace(/\/\/[^\n]*/g, '')), false, 'ReaderHostI18n.ts must NEVER touch AppStorage.local');
  assert.match(themeJsSrc, /fk115_ui_lang/);
  assert.match(themeJsSrc, /document\.documentElement\.lang/);
  assert.match(applyHostSrc, /"ReaderHostI18n\.ts"/);
  assert.match(applyHostSrc, /"ReaderHostI18nEn\.ts"/);
  assert.match(applyHostSrc, /resolveReaderSuwayomiLocale/);
  const applyHostLines = applyHostSrc.replace(/\r\n/g, '\n').trimEnd().split('\n').length;
  assert.ok(applyHostLines <= 450, `apply-host.py must stay <= 450 lines, got ${applyHostLines}`);

  // Behavioral test of ReaderHostI18n.ts transpiled via TypeScript API
  const ts = loadTypeScriptAPI();
  assert.ok(ts, 'TypeScript compiler API must be available to execute ReaderHostI18n.ts tests');

  const storage = createStorageMock();
  const docEl = { lang: 'zh-CN', dataset: {} };
  const sandbox = {
    window: {
      localStorage: storage,
      navigator: { language: 'en-US', languages: ['en-US', 'en'] },
      addEventListener() {},
      removeEventListener() {},
    },
    localStorage: storage,
    document: { documentElement: docEl },
    exports: {},
  };
  const ctx = vm.createContext(sandbox);

  const transpile = (src, fileName) => ts.transpileModule(src, {
    fileName,
    compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2020 },
  }).outputText;

  const enExports = {};
  vm.runInContext(
    `(function(exports){ ${transpile(hostI18nEnSrc, 'ReaderHostI18nEn.ts')} })`,
    ctx,
  )(enExports);

  const i18nExports = {};
  const requireShim = (spec) => {
    if (spec === './ReaderHostI18nEn.ts') return enExports;
    if (spec === './ReaderProgressAndStorageSync.ts') {
      return {
        UI_LANG_STORAGE_KEY: 'fk115_ui_lang',
        RawLocalStorage: {
          get: (k) => storage.getItem(k),
          set: (k, v) => { storage.setItem(k, v); return true; },
        },
      };
    }
    throw new Error(`unexpected require in ReaderHostI18n test: ${spec}`);
  };
  vm.runInContext(
    `(function(exports, require){ ${transpile(hostI18nSrc, 'ReaderHostI18n.ts')} })`,
    ctx,
  )(i18nExports, requireShim);

  // Default with en-US browser & empty storage -> zh-CN / zh-Hans
  assert.equal(i18nExports.resolveReaderUiLang(), 'zh-CN');
  assert.equal(i18nExports.resolveReaderSuwayomiLocale(), 'zh-Hans');
  assert.equal(docEl.lang, 'zh-CN');

  // Switch storage to raw 'en' string -> must not delete key, resolves to 'en'
  storage.setItem('fk115_ui_lang', 'en');
  assert.equal(i18nExports.resolveReaderUiLang(), 'en');
  assert.equal(i18nExports.resolveReaderSuwayomiLocale(), 'en');
  assert.equal(docEl.lang, 'en');
  assert.equal(storage.getItem('fk115_ui_lang'), 'en');
  assert.equal(i18nExports.rt('返回书架'), 'Back to Bookshelf');

  // Dynamic pluggable 3rd locale (zh-TW -> zh-Hant)
  i18nExports.registerReaderLocale({
    code: 'zh-TW',
    autonym: '繁體中文',
    suwayomiCatalogCode: 'zh-Hant',
    fallbackCode: 'zh-CN',
    dayjsLocale: 'zh-tw',
    getDict: () => ({ '返回书架': '返回書架' }),
  });
  storage.setItem('fk115_ui_lang', 'zh-TW');
  assert.equal(i18nExports.resolveReaderUiLang(), 'zh-TW');
  assert.equal(i18nExports.resolveReaderSuwayomiLocale(), 'zh-Hant');
  assert.equal(i18nExports.resolveReaderDayJsLocale(), 'zh-tw');
  assert.equal(docEl.lang, 'zh-TW');
  assert.equal(i18nExports.rt('返回书架'), '返回書架');
});

test('>=3 locale dropdown cleans up reparented body panel on closeActionMenu/bindLangControls/clearProtectedDom, excludes .action-menu, and closes on focusin outside', async () => {
  const { dom, MA } = await bootFullSpaBundle();
  MA.i18n.registerLocale(
    {
      code: 'zh-TW',
      autonym: '繁體中文',
      shortBadge: '繁',
      dateLocale: 'zh-TW',
      readerLocale: 'zh-Hant',
      isSourceLocale: false,
    },
    () => ({ '书架': '書架' }),
  );

  const slot = dom.makeEl('div');
  dom.appEl.appendChild(slot);
  dom.parseLangControlInto(slot, MA.i18n.renderLangControlHTML({ id: 'lang-toggle-btn' }));
  MA.i18n.bindLangControls(slot);

  const langBtn = slot.querySelector('[data-lang-btn]');
  const langPanel = slot.querySelector('[data-lang-menu]');
  const langWrap = slot.querySelector('[data-lang-control]');
  const langOpt = langPanel.querySelector('[data-lang-option="en"]');

  // Opening reparents panel to document.body; closeActionMenu() must close & return it.
  langBtn.click();
  dom.doc.dispatchEvent('click', { target: langBtn });
  assert.equal(langPanel.hidden, false);
  assert.equal(dom.bodyEl.children.includes(langPanel), true);
  assert.equal(langBtn.getAttribute('aria-expanded'), 'true');

  MA.core.closeActionMenu(false);
  assert.equal(langPanel.hidden, true);
  assert.equal(dom.bodyEl.children.includes(langPanel), false);
  assert.equal(langBtn.getAttribute('aria-expanded'), 'false');

  // Re-open, then detach original container (simulating route DOM swap) and call bindLangControls():
  // orphan panel in document.body must be destroyed cleanly.
  langBtn.click();
  assert.equal(dom.bodyEl.children.includes(langPanel), true);
  langWrap.isConnected = false;
  slot.children = [];
  MA.i18n.bindLangControls(slot);
  assert.equal(langPanel.hidden, true);
  assert.equal(dom.bodyEl.children.includes(langPanel), false);

  // Re-mount fresh lang control + an .action-menu to test mutual exclusion, clearProtectedDom, and focusin.
  dom.parseLangControlInto(slot, MA.i18n.renderLangControlHTML({ id: 'lang-toggle-btn' }));
  MA.i18n.bindLangControls(slot);
  const langBtn2 = slot.querySelector('[data-lang-btn]');
  const langPanel2 = slot.querySelector('[data-lang-menu]');
  const langOpt2 = langPanel2.querySelector('[data-lang-option="en"]');

  const actionMenu = dom.makeEl('div');
  actionMenu.className = 'action-menu';
  const actionTrigger = dom.makeEl('button');
  actionTrigger.className = 'btn btn-sm action-menu-trigger';
  const actionPanel = dom.makeEl('div');
  actionPanel.className = 'action-menu-panel';
  actionPanel.hidden = true;
  const actionItem = dom.makeEl('button');
  actionItem.className = 'action-menu-item';
  actionPanel.appendChild(actionItem);
  actionMenu.appendChild(actionTrigger);
  actionMenu.appendChild(actionPanel);
  dom.appEl.appendChild(actionMenu);

  // Open .action-menu -> clicking langBtn2 closes .action-menu and keeps langPanel2 open (no stopPropagation needed).
  dom.doc.dispatchEvent('click', { target: actionTrigger });
  assert.equal(actionPanel.hidden, false);
  assert.equal(dom.bodyEl.children.includes(actionPanel), true);

  langBtn2.click();
  dom.doc.dispatchEvent('click', { target: langBtn2 });
  assert.equal(actionPanel.hidden, true);
  assert.equal(dom.bodyEl.children.includes(actionPanel), false);
  assert.equal(langPanel2.hidden, false);
  assert.equal(dom.bodyEl.children.includes(langPanel2), true);

  // Clicking .action-menu trigger closes langPanel2 and opens actionPanel.
  dom.doc.dispatchEvent('click', { target: actionTrigger });
  assert.equal(langPanel2.hidden, true);
  assert.equal(dom.bodyEl.children.includes(langPanel2), false);
  assert.equal(actionPanel.hidden, false);

  // Open langPanel2 again -> focusin inside panel keeps it open; focusin outside closes it.
  langBtn2.click();
  dom.doc.dispatchEvent('click', { target: langBtn2 });
  assert.equal(langPanel2.hidden, false);
  dom.doc.dispatchEvent('focusin', { target: langOpt2 });
  assert.equal(langPanel2.hidden, false);
  const outsideBtn = dom.makeEl('button');
  dom.doc.dispatchEvent('focusin', { target: outsideBtn });
  assert.equal(langPanel2.hidden, true);
  assert.equal(dom.bodyEl.children.includes(langPanel2), false);

  // clearProtectedDom() must also close and remove reparented lang menu from document.body.
  langBtn2.click();
  assert.equal(langPanel2.hidden, false);
  assert.equal(dom.bodyEl.children.includes(langPanel2), true);
  MA.core.clearProtectedDom();
  assert.equal(langPanel2.hidden, true);
  assert.equal(dom.bodyEl.children.includes(langPanel2), false);
  assert.ok(langOpt);
});

test('api(), xhrUploadFormData(), and xhrUploadChunk() translate non-JSON status and network errors cleanly in EN while preserving zh-CN', async () => {
  const { win, MA } = await bootFullSpaBundle();
  MA.state.auth = { claimed: true, authenticated: true, userId: 'admin', username: 'admin', isAdmin: true };

  let nextXhrMode = 'status502';
  class MockXHR {
    constructor() {
      this.status = 0;
      this.responseText = '';
      this.upload = {};
    }
    open() {}
    setRequestHeader() {}
    send() {
      queueMicrotask(() => {
        if (nextXhrMode === 'status502') {
          this.status = 502;
          this.responseText = '<html>502 Bad Gateway</html>';
          this.onload && this.onload();
        } else if (nextXhrMode === 'error') {
          this.onerror && this.onerror();
        } else if (nextXhrMode === 'abort') {
          this.onabort && this.onabort();
        } else if (nextXhrMode === 'timeout') {
          this.ontimeout && this.ontimeout();
        }
      });
    }
  }
  win.XMLHttpRequest = MockXHR;

  // English mode: non-JSON 502 must translate to English template, never leak Chinese.
  MA.i18n.setUiLang('en', { rerender: false });
  win.fetch = async (url) => {
    if (String(url).endsWith('/init')) {
      return {
        ok: true,
        status: 200,
        headers: { get: () => 'application/json' },
        json: async () => ({ uploadId: 'up-1', chunkBytes: 1024 }),
        text: async () => JSON.stringify({ uploadId: 'up-1', chunkBytes: 1024 }),
      };
    }
    return {
      ok: false,
      status: 502,
      headers: { get: () => 'text/html' },
      text: async () => '<html>502 Bad Gateway</html>',
    };
  };

  await assert.rejects(() => MA.core.api('/api/v1/series'), (err) => {
    assert.equal(err.status, 502);
    assert.equal(err.message, 'Request failed (HTTP 502)');
    return true;
  });

  nextXhrMode = 'status502';
  await assert.rejects(() => MA.core.xhrUploadFormData('/admin/api/upload', {}), (err) => {
    assert.equal(err.status, 502);
    assert.equal(err.message, 'Upload failed (HTTP 502)');
    return true;
  });

  nextXhrMode = 'error';
  await assert.rejects(() => MA.core.xhrUploadFormData('/admin/api/upload', {}), (err) => {
    assert.equal(err.message, 'Network error: upload interrupted');
    return true;
  });

  nextXhrMode = 'abort';
  await assert.rejects(() => MA.core.xhrUploadFormData('/admin/api/upload', {}), (err) => {
    assert.equal(err.message, 'Upload canceled');
    return true;
  });

  nextXhrMode = 'status502';
  await assert.rejects(
    () => MA.core.uploadFileInChunks({
      baseURL: '/admin/api/chunks',
      file: { name: 'a.cbz', size: 10, slice: () => ({ size: 10 }) },
      retryDelays: [],
    }),
    (err) => {
      assert.equal(err.status, 502);
      assert.equal(err.message, 'Chunk upload failed (HTTP 502)');
      return true;
    },
  );

  nextXhrMode = 'error';
  await assert.rejects(
    () => MA.core.uploadFileInChunks({
      baseURL: '/admin/api/chunks',
      file: { name: 'a.cbz', size: 10, slice: () => ({ size: 10 }) },
      retryDelays: [],
    }),
    (err) => {
      assert.equal(err.message, 'Network error: chunk upload interrupted');
      return true;
    },
  );

  nextXhrMode = 'timeout';
  await assert.rejects(
    () => MA.core.uploadFileInChunks({
      baseURL: '/admin/api/chunks',
      file: { name: 'a.cbz', size: 10, slice: () => ({ size: 10 }) },
      retryDelays: [],
    }),
    (err) => {
      assert.equal(err.message, 'Chunk upload timed out');
      return true;
    },
  );

  // zh-CN mode preserves original Chinese messages 100%.
  MA.i18n.setUiLang('zh-CN', { rerender: false });
  await assert.rejects(() => MA.core.api('/api/v1/series'), (err) => {
    assert.equal(err.message, '请求失败 (502)');
    return true;
  });
  nextXhrMode = 'status502';
  await assert.rejects(() => MA.core.xhrUploadFormData('/admin/api/upload', {}), (err) => {
    assert.equal(err.message, '上传失败 (502)');
    return true;
  });
  await assert.rejects(
    () => MA.core.uploadFileInChunks({
      baseURL: '/admin/api/chunks',
      file: { name: 'a.cbz', size: 10, slice: () => ({ size: 10 }) },
      retryDelays: [],
    }),
    (err) => {
      assert.equal(err.message, '分片上传失败 (502)');
      return true;
    },
  );
});

test('renderShell() translates all 7 desktop topnav items in EN mode', async () => {
  const { dom, MA } = await bootFullSpaBundle();
  MA.i18n.setUiLang('en', { rerender: false });

  MA.state.auth = { claimed: true, authenticated: true, userId: 'admin', username: 'admin', isAdmin: true };
  MA.core.renderShell('home', '<div id="page-content"></div>');
  for (const label of ['Home', 'Libraries', 'Collections', 'Read Lists', 'History', 'Admin']) {
    assert.match(dom.appEl.innerHTML, new RegExp(`>${label}</a>`), `expected desktop topnav item "${label}"`);
  }

  MA.state.auth = { claimed: true, authenticated: true, userId: 'u1', username: 'reader', isAdmin: false };
  MA.core.renderShell('account', '<div id="page-content"></div>');
  assert.match(dom.appEl.innerHTML, />Account<\/a>/, 'expected non-admin desktop topnav item "Account"');
});

test('SPA pageshow bfcache restore re-syncs language from localStorage and native bridge without recursion', async () => {
  let nativeLang = '';
  const nativeSetCalls = [];
  const { win, dom, storage, MA } = await bootFullSpaBundle({
    initialStorage: { fk115_ui_lang: 'zh-CN' },
    androidBridge: {
      getUiLang: () => nativeLang,
      setUiLang: (code) => nativeSetCalls.push(code),
    },
  });

  assert.equal(MA.i18n.getUiLang(), 'zh-CN');
  // Simulate another tab/page switching fk115_ui_lang before bfcache restore.
  storage._map.set('fk115_ui_lang', 'en');
  let setItemCalls = 0;
  const origSetItem = storage.setItem;
  storage.setItem = (k, v) => {
    setItemCalls += 1;
    return origSetItem(k, v);
  };

  win.dispatchWindowEvent('pageshow', { persisted: true });
  assert.equal(MA.i18n.getUiLang(), 'en');
  assert.equal(dom.docEl.lang, 'en');
  assert.deepEqual(nativeSetCalls, []);
  assert.equal(setItemCalls, 0);

  // Simulate Android native language change before bfcache restore.
  nativeLang = 'zh-CN';
  win.dispatchWindowEvent('pageshow', { persisted: true });
  assert.equal(MA.i18n.getUiLang(), 'zh-CN');
  assert.equal(dom.docEl.lang, 'zh-CN');
  assert.equal(storage.getItem('fk115_ui_lang'), 'zh-CN');
  assert.deepEqual(nativeSetCalls, []);
});

test('ReaderHostI18n.ts syncs Android native bridge + pageshow + __MA_SET_LANG__ without recursion, Day.js bypasses navigator.language, and reader-theme.js allows BCP-47 3rd locales', () => {
  const hostI18nSrc = fs.readFileSync(path.join(READER_HOST_DIR, 'ReaderHostI18n.ts'), 'utf8');
  const hostI18nEnSrc = fs.readFileSync(path.join(READER_HOST_DIR, 'ReaderHostI18nEn.ts'), 'utf8');
  const themeJsSrc = fs.readFileSync(path.join(READER_HOST_DIR, 'reader-theme.js'), 'utf8');
  const appThemeSrc = fs.readFileSync(path.join(READER_HOST_DIR, 'patches/AppThemeContext.tsx'), 'utf8');
  const applyHostSrc = fs.readFileSync(APPLY_HOST_PATH, 'utf8');

  // Verify Day.js patches in apply-host.py and AppThemeContext.tsx.
  assert.match(applyHostSrc, /src\/lib\/dayjs\/LocaleImporter\.ts/);
  assert.match(applyHostSrc, /export const getDayJsLocale = \(_locale\?: string\): DayJsLocale/);
  assert.match(applyHostSrc, /src\/lib\/dayjs\/Setup\.ts/);
  assert.match(applyHostSrc, /importDayJsLocale\(resolveReaderDayJsLocale\(\)\)/);
  assert.match(appThemeSrc, /importDayJsLocale\(resolveReaderDayJsLocale\(/);
  assert.match(appThemeSrc, /dayjs\.locale\(/);

  // Behavioral test: ReaderHostI18n.ts native bridge + pageshow + __MA_SET_LANG__
  const ts = loadTypeScriptAPI();
  assert.ok(ts, 'TypeScript compiler API must be available');

  const storage = createStorageMock();
  const docEl = { lang: 'zh-CN', dataset: {} };
  const listeners = new Map();
  let nativeLang = 'en';
  const nativeSetCalls = [];
  const dispatchedEvents = [];

  const mockWin = {
    localStorage: storage,
    navigator: { language: 'fr-FR', languages: ['fr-FR'] },
    MangaAlphaAndroid: {
      getUiLang: () => nativeLang,
      setUiLang: (code) => nativeSetCalls.push(code),
    },
    addEventListener(type, fn) {
      if (!listeners.has(type)) listeners.set(type, []);
      listeners.get(type).push(fn);
    },
    removeEventListener(type, fn) {
      const list = listeners.get(type) || [];
      const idx = list.indexOf(fn);
      if (idx >= 0) list.splice(idx, 1);
    },
    dispatchEvent(ev) {
      dispatchedEvents.push(ev.type);
      for (const fn of (listeners.get(ev.type) || []).slice()) fn(ev);
      return true;
    },
  };
  const ctx = vm.createContext({
    window: mockWin,
    localStorage: storage,
    document: { documentElement: docEl },
    Event,
    exports: {},
  });
  const transpile = (src, fileName) => ts.transpileModule(src, {
    fileName,
    compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2020 },
  }).outputText;

  const enExports = {};
  vm.runInContext(`(function(exports){ ${transpile(hostI18nEnSrc, 'ReaderHostI18nEn.ts')} })`, ctx)(enExports);
  const i18nExports = {};
  vm.runInContext(`(function(exports, require){ ${transpile(hostI18nSrc, 'ReaderHostI18n.ts')} })`, ctx)(
    i18nExports,
    (spec) => {
      if (spec === './ReaderHostI18nEn.ts') return enExports;
      if (spec === './ReaderProgressAndStorageSync.ts') {
        return {
          UI_LANG_STORAGE_KEY: 'fk115_ui_lang',
          RawLocalStorage: {
            get: (k) => storage.getItem(k),
            set: (k, v) => { storage.setItem(k, v); return true; },
          },
        };
      }
      throw new Error(`unexpected require: ${spec}`);
    },
  );

  // resolveReaderUiLang prefers native bridge and mirrors into RawLocalStorage.
  assert.equal(i18nExports.resolveReaderUiLang(), 'en');
  assert.equal(storage.getItem('fk115_ui_lang'), 'en');
  assert.deepEqual(nativeSetCalls, []);

  // subscribeReaderUiLang listens to pageshow and re-syncs documentElement.lang.
  let changeCount = 0;
  const unsub = i18nExports.subscribeReaderUiLang(() => { changeCount += 1; });
  nativeLang = 'zh-CN';
  mockWin.dispatchEvent(new Event('pageshow'));
  assert.equal(changeCount, 1);
  assert.equal(docEl.lang, 'zh-CN');
  assert.equal(storage.getItem('fk115_ui_lang'), 'zh-CN');

  // window.__MA_SET_LANG__ === window.__fk115SetUiLangFromNative updates storage + lang + event without calling native.
  assert.equal(typeof mockWin.__MA_SET_LANG__, 'function');
  assert.equal(mockWin.__MA_SET_LANG__, mockWin.__fk115SetUiLangFromNative);
  nativeLang = 'en';
  mockWin.__MA_SET_LANG__('en');
  assert.equal(storage.getItem('fk115_ui_lang'), 'en');
  assert.equal(docEl.lang, 'en');
  assert.ok(dispatchedEvents.includes('reader-lang-change'));
  assert.equal(changeCount, 2);
  assert.deepEqual(nativeSetCalls, []);
  unsub();

  // Behavioral test: reader-theme.js passes valid BCP-47 3rd locales (zh-TW / ja) to <html lang>
  // and rejects invalid strings cleanly.
  const runReaderTheme = (storedLang, initialTitle = '阅读器 · MangaAlpha') => {
    const winTarget = new EventTarget();
    winTarget.location = { pathname: '/reader/series/s1/book/b1' };
    winTarget.matchMedia = () => Object.assign(new EventTarget(), { matches: false });
    const themeDoc = {
      title: initialTitle,
      documentElement: { lang: 'zh-CN', dataset: {} },
      getElementById: () => ({ href: '' }),
    };
    const themeStorage = createStorageMock(storedLang != null ? { fk115_ui_lang: storedLang } : {});
    vm.runInNewContext(themeJsSrc, { window: winTarget, document: themeDoc, localStorage: themeStorage, Event });
    return { lang: themeDoc.documentElement.lang, title: themeDoc.title };
  };

  assert.deepEqual(runReaderTheme('zh-TW'), { lang: 'zh-TW', title: '阅读器 · MangaAlpha' });
  assert.deepEqual(runReaderTheme('ja'), { lang: 'ja', title: '阅读器 · MangaAlpha' });
  assert.deepEqual(runReaderTheme('en'), { lang: 'en', title: 'Reader · MangaAlpha' });
  assert.deepEqual(runReaderTheme('en', 'Custom Manga Title'), { lang: 'en', title: 'Custom Manga Title' });
  assert.deepEqual(runReaderTheme('invalid;lang!'), { lang: 'zh-CN', title: '阅读器 · MangaAlpha' });
});

test('MA.i18n.t supports \\u0004 context disambiguation and localizeCallbackMessage prevents CJK leakage across locales', async () => {
  const { MA } = await bootFullSpaBundle();

  // zh-CN strips context prefix cleanly on fallback (never exposes \u0004).
  assert.equal(MA.i18n.getUiLang(), 'zh-CN');
  assert.equal(MA.i18n.t('remote_account\u0004类型'), '类型');
  assert.equal(MA.i18n.t('admin_tab\u0004元数据刮削'), '元数据刮削');
  assert.equal(MA.i18n.t('union_toast\u0004联合库'), '联合库');
  assert.equal(MA.i18n.t('custom_ctx\u0004共 {n} 项', { n: 5 }), '共 5 项');

  // EN distinguishes context-disambiguated keys from core keys cleanly.
  MA.i18n.setUiLang('en', { rerender: false });
  assert.equal(MA.i18n.t('类型'), 'Genres');
  assert.equal(MA.i18n.t('remote_account\u0004类型'), 'Type');
  assert.equal(MA.i18n.t('元数据刮削'), 'Metadata Scraping');
  assert.equal(MA.i18n.t('admin_tab\u0004元数据刮削'), 'Metadata');
  assert.equal(MA.i18n.t('联合库'), 'Union');
  assert.equal(MA.i18n.t('union_toast\u0004联合库'), 'Union library');
  assert.equal(MA.i18n.t('untranslated_ctx\u0004示例'), '示例');

  // Dynamic 3rd locale (zh-TW) falls back without exposing \u0004.
  MA.i18n.registerLocale(
    {
      code: 'zh-TW',
      autonym: '繁體中文',
      shortBadge: '繁',
      dateLocale: 'zh-TW',
      readerLocale: 'zh-Hant',
      isSourceLocale: false,
    },
    () => ({ 'remote_account\u0004类型': '類型' }),
  );
  MA.i18n.setUiLang('zh-TW', { rerender: false });
  assert.equal(MA.i18n.t('remote_account\u0004类型'), '類型');
  assert.equal(MA.i18n.t('other_ctx\u0004测试'), '测试');

  // localizeCallbackMessage behavior across EN and zh-CN.
  MA.i18n.setUiLang('en', { rerender: false });
  assert.equal(
    MA.i18n.localizeCallbackMessage({ message: '已成功绑定 Google Drive 账号（a@b.com）' }, 'Google Drive authorized'),
    'Google Drive authorized',
  );
  assert.equal(
    MA.i18n.localizeCallbackMessage({ code: 'BANGUMI_UNAVAILABLE', message: '后端中文' }, 'Fallback'),
    'The Bangumi service is currently unavailable. Please try again later.',
  );
  assert.equal(
    MA.i18n.localizeCallbackMessage({ message: 'oauth2: invalid_grant' }, 'Fallback'),
    'oauth2: invalid_grant',
  );

  MA.i18n.setUiLang('zh-CN', { rerender: false });
  assert.equal(
    MA.i18n.localizeCallbackMessage({ message: '已成功绑定 Google Drive 账号（a@b.com）' }, 'Google Drive 授权成功'),
    '已成功绑定 Google Drive 账号（a@b.com）',
  );
});
