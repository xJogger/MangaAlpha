'use strict';

const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

const {
  ROOT_DIR,
  readAppJSSource,
  readAppCSSSource,
  loadTypeScriptAPI,
} = require('./ui-bundle.cjs');

const UI_SRC_DIR = path.join(ROOT_DIR, 'internal/httpserver/static/ui/src');
const ERROR_CODES_PATH = path.join(ROOT_DIR, 'tests/contracts/error_codes/error_codes.json');

const USER_EN_EXTRA_DICTS = [
  '01b-i18n-dict-virtual-chapters-en.js',
];

const USER_SHARDS = [
  '00-core.js',
  '03-android-download-bridge.js',
  '10-bookshelf.js',
  '20-detail-series.js',
  '25-detail-modals-book.js',
  '26-virtual-chapters.js',
  '50-account-collections-history-kobo.js',
  '52-page-favorites.js',
  '90-cover-loader-and-init.js',
];

const STATIC_TABLES_IN_CORE = new Set([
  'DISPLAY_PREFS',
  'CARD_SIZE_LABELS',
  'DISPLAY_PREF_ENUM_LABELS',
  'WEEKDAY_NAMES',
  'FILTER_CHIP_DEFS',
]);

const CJK_RE = /[\u3400-\u9fff\uf900-\ufaff]/;
const PLACEHOLDER_RE = /\{([a-zA-Z0-9_]+)\}/g;

function extractPlaceholderSet(str) {
  const names = new Set();
  for (const m of String(str).matchAll(PLACEHOLDER_RE)) {
    names.add(m[1]);
  }
  return Array.from(names).sort();
}

function isTranslationCall(ts, node) {
  if (!ts.isCallExpression(node)) return false;
  const expr = node.expression;
  if (ts.isIdentifier(expr) && (expr.text === '_t' || expr.text === '_tBw')) return true;
  if (ts.isPropertyAccessExpression(expr) && expr.name.text === 't') {
    const target = expr.expression.getText();
    if (target === 'MA.i18n' || target === '_i18n' || target === 'i18n') return true;
  }
  return false;
}

function collectStringsFromExpr(ts, expr, outSet) {
  if (!expr) return;
  if (ts.isParenthesizedExpression(expr)) {
    collectStringsFromExpr(ts, expr.expression, outSet);
    return;
  }
  if (ts.isStringLiteral(expr) || ts.isNoSubstitutionTemplateLiteral(expr)) {
    outSet.add(expr.text);
    return;
  }
  if (ts.isConditionalExpression(expr)) {
    collectStringsFromExpr(ts, expr.whenTrue, outSet);
    collectStringsFromExpr(ts, expr.whenFalse, outSet);
  }
}

function loadEnDictModule() {
  let coreDict = null;
  let errorDict = null;
  let meta = null;
  const dictFiles = ['01-i18n-dict-en.js', ...USER_EN_EXTRA_DICTS];
  const sources = [];
  const overlaps = [];
  const sandbox = {
    window: {
      __MA_INTERNAL__: {
        i18n: {
          registerLocale(m, coreLoader, errLoader) {
            meta = m;
            coreDict = Object.assign({}, typeof coreLoader === 'function' ? coreLoader() : coreLoader);
            errorDict = Object.assign({}, typeof errLoader === 'function' ? errLoader() : errLoader);
          },
          extendLocale(code, extraLoader, extraErrLoader) {
            if (code !== 'en' || !coreDict) return;
            const extra = typeof extraLoader === 'function' ? extraLoader() : extraLoader;
            for (const [k, v] of Object.entries(extra || {})) {
              if (Object.prototype.hasOwnProperty.call(coreDict, k)) overlaps.push(k);
              coreDict[k] = v;
            }
            if (extraErrLoader && errorDict) {
              const extraErr = typeof extraErrLoader === 'function' ? extraErrLoader() : extraErrLoader;
              for (const [k, v] of Object.entries(extraErr || {})) {
                if (Object.prototype.hasOwnProperty.call(errorDict, k)) overlaps.push(`err:${k}`);
                errorDict[k] = v;
              }
            }
          },
        },
      },
    },
  };
  for (const filename of dictFiles) {
    const src = fs.readFileSync(path.join(UI_SRC_DIR, filename), 'utf8');
    sources.push({ filename, src });
    vm.runInNewContext(src, sandbox, { filename });
  }
  return { src: sources[0].src, sources, overlaps, meta, coreDict, errorDict };
}

function parseCssRules(cssText) {
  // Strip /* ... */ comments using a simple scanner (no multiline regex).
  let stripped = '';
  for (let i = 0; i < cssText.length; i += 1) {
    if (cssText[i] === '/' && cssText[i + 1] === '*') {
      const end = cssText.indexOf('*/', i + 2);
      if (end < 0) break;
      i = end + 1;
      continue;
    }
    stripped += cssText[i];
  }

  const rules = [];
  const stack = [];
  let buf = '';
  for (let i = 0; i < stripped.length; i += 1) {
    const ch = stripped[i];
    if (ch === '{') {
      const header = buf.trim();
      buf = '';
      stack.push({ header, isAt: header.startsWith('@'), body: '' });
    } else if (ch === '}') {
      const top = stack.pop();
      if (!top) {
        buf = '';
        continue;
      }
      if (!top.isAt) {
        const mediaCtx = stack.filter((s) => s.isAt).map((s) => s.header).join(' > ');
        rules.push({
          media: mediaCtx,
          selector: top.header.replace(/\s+/g, ' '),
          body: (top.body + buf).trim(),
        });
      }
      buf = '';
    } else if (stack.length > 0 && !stack[stack.length - 1].isAt) {
      stack[stack.length - 1].body += ch;
    } else {
      buf += ch;
    }
  }
  return rules;
}

function createStorageMock(initial = {}) {
  const map = new Map(Object.entries(initial));
  return {
    get length() { return map.size; },
    key: (i) => Array.from(map.keys())[i] ?? null,
    getItem: (k) => (map.has(String(k)) ? map.get(String(k)) : null),
    setItem: (k, v) => { map.set(String(k), String(v)); },
    removeItem: (k) => { map.delete(String(k)); },
  };
}

function createRenderDom() {
  const byId = new Map();
  const makeEl = (tagName = 'DIV') => {
    const attrs = new Map();
    const el = {
      tagName: String(tagName).toUpperCase(),
      id: '',
      className: '',
      innerHTML: '',
      textContent: '',
      value: '',
      checked: false,
      hidden: false,
      disabled: false,
      isConnected: true,
      style: {},
      dataset: {},
      children: [],
      parentElement: null,
      get parentNode() { return el.parentElement; },
      offsetWidth: 1200,
      scrollHeight: 200,
      scrollTop: 0,
      classList: { add() {}, remove() {}, toggle() { return true; }, contains() { return false; } },
      setAttribute(k, v) {
        attrs.set(k, String(v));
        if (k === 'id') { el.id = String(v); byId.set(el.id, el); }
        if (k === 'class') el.className = String(v);
      },
      getAttribute(k) {
        if (k === 'id' && el.id) return el.id;
        if (k === 'class' && el.className) return el.className;
        return attrs.has(k) ? attrs.get(k) : null;
      },
      removeAttribute(k) { attrs.delete(k); },
      hasAttribute(k) { return attrs.has(k); },
      appendChild(child) {
        if (child) { child.parentElement = el; el.children.push(child); }
        return child;
      },
      removeChild(child) {
        const idx = el.children.indexOf(child);
        if (idx >= 0) el.children.splice(idx, 1);
        return child;
      },
      remove() {},
      focus() {},
      blur() {},
      scrollIntoView() {},
      getBoundingClientRect() { return { top: 0, bottom: 30, left: 0, right: 100, width: 100, height: 30 }; },
      contains(n) { return n === el; },
      closest() { return null; },
      addEventListener() {},
      removeEventListener() {},
      querySelector() { return makeEl('DIV'); },
      querySelectorAll() { return []; },
      insertAdjacentHTML() {},
    };
    return el;
  };

  const appEl = makeEl('div');
  appEl.id = 'app';
  byId.set('app', appEl);
  const pageContentEl = makeEl('main');
  pageContentEl.id = 'page-content';
  byId.set('page-content', pageContentEl);
  const modalRootEl = makeEl('div');
  modalRootEl.id = 'modal-root';
  byId.set('modal-root', modalRootEl);
  const toastStackEl = makeEl('div');
  toastStackEl.id = 'toast-stack';
  byId.set('toast-stack', toastStackEl);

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
  const bodyEl = makeEl('body');

  const doc = {
    title: '',
    cookie: '',
    hidden: false,
    visibilityState: 'visible',
    activeElement: null,
    documentElement: docEl,
    body: bodyEl,
    getElementById(id) {
      if (!byId.has(id)) {
        const stub = makeEl('div');
        stub.id = id;
        stub.elements = new Proxy({}, { get: () => makeEl('input') });
        byId.set(id, stub);
      }
      return byId.get(id);
    },
    querySelector() { return null; },
    querySelectorAll() { return []; },
    addEventListener() {},
    removeEventListener() {},
    createElement: makeEl,
  };
  const resetSnapshots = () => {
    for (const el of byId.values()) {
      el.innerHTML = '';
      el.textContent = '';
    }
    doc.title = '';
  };
  const snapshotHTML = () => {
    const chunks = [];
    for (const el of byId.values()) {
      if (el.innerHTML) chunks.push(el.innerHTML);
      if (el.textContent) chunks.push(el.textContent);
    }
    return chunks.join('\n');
  };
  return { doc, docEl, appEl, pageContentEl, byId, resetSnapshots, snapshotHTML };
}

async function bootSpaWithApi(apiHandler) {
  const source = readAppJSSource();
  const storage = createStorageMock();
  const dom = createRenderDom();
  const winListeners = new Map();
  let capturedMA = null;

  const win = {
    innerWidth: 1280,
    innerHeight: 800,
    matchMedia: () => ({ matches: false, addEventListener() {}, addListener() {} }),
    addEventListener(type, fn) {
      if (!winListeners.has(type)) winListeners.set(type, []);
      winListeners.get(type).push(fn);
    },
    removeEventListener(type, fn) {
      const list = winListeners.get(type);
      if (!list) return;
      const idx = list.indexOf(fn);
      if (idx >= 0) list.splice(idx, 1);
    },
    dispatchWindowEvent(type, ev) {
      for (const fn of (winListeners.get(type) || []).slice()) fn(ev);
    },
    scrollTo() {},
    scrollX: 0,
    scrollY: 0,
    location: {
      pathname: '/login',
      search: '',
      hash: '',
      origin: 'http://127.0.0.1:25600',
      href: 'http://127.0.0.1:25600/login',
    },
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
      pushState(_s, _t, nextUrl) { win.history.replaceState(_s, _t, nextUrl); },
    },
    navigator: { userAgent: 'Mozilla/5.0', language: 'zh-CN', languages: ['zh-CN'], onLine: true },
    localStorage: storage,
    sessionStorage: createStorageMock(),
    requestAnimationFrame: () => 0,
    cancelAnimationFrame() {},
    CSS: { escape: (s) => String(s) },
    URLSearchParams,
    URL,
    AbortController,
    Set, Map, WeakMap, Promise, Error, Object, Array, Number, String, Boolean, Date, JSON, RegExp, Symbol, Math,
    encodeURIComponent, decodeURIComponent, parseFloat, parseInt,
    setTimeout: (fn, ms, ...args) => {
      const h = setTimeout(fn, ms, ...args);
      if (h && typeof h.unref === 'function') h.unref();
      return h;
    },
    clearTimeout,
    document: dom.doc,
  };
  win.window = win;
  win.self = win;
  win.fetch = async (url) => {
    const u = String(url);
    const body = apiHandler ? await apiHandler(u) : { claimed: true, authenticated: false, username: '' };
    return {
      ok: true,
      status: 200,
      headers: { get: () => 'application/json' },
      json: async () => body,
      text: async () => JSON.stringify(body),
    };
  };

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

function stripAllowedBilingualTokens(htmlStr) {
  // Intentional bilingual self-identifying anchors and zh-CN autonyms remain visible regardless of active locale.
  return String(htmlStr || '')
    .replaceAll('语言 / Language', '')
    .replaceAll('Language / 语言', '')
    .replaceAll('简体中文', '')
    .replaceAll('>中</button>', '></button>');
}

test('01-i18n-dict-en.js covers 100% of user-shard _t/MA.i18n.t keys & static tables with exact {var} parity and zero duplicates', () => {
  const ts = loadTypeScriptAPI();
  assert.ok(ts, 'TypeScript compiler API must be available');

  const { src: dictSrc, sources: dictSources, overlaps, meta, coreDict, errorDict } = loadEnDictModule();
  assert.equal(meta && meta.code, 'en');
  assert.ok(coreDict && typeof coreDict === 'object');
  assert.ok(errorDict && typeof errorDict === 'object');
  assert.deepEqual(overlaps, [], `user EN dictionary shards must have 0 overlapping keys: ${overlaps.join(', ')}`);

  const dictLines = dictSrc.replace(/\r\n/g, '\n').split('\n').length;
  assert.ok(dictLines <= 3000, `01-i18n-dict-en.js must stay <= 3000 lines, got ${dictLines}`);

  // 1. AST duplicate-key check across 01-i18n-dict-en.js and user-side extension dicts
  const dupes = [];
  for (const { filename, src } of dictSources) {
    const sfDict = ts.createSourceFile(filename, src, ts.ScriptTarget.Latest, true, ts.ScriptKind.JS);
    function checkDupes(node) {
      if (ts.isObjectLiteralExpression(node)) {
        const seen = new Set();
        for (const prop of node.properties) {
          if (ts.isPropertyAssignment(prop) && (ts.isStringLiteral(prop.name) || ts.isIdentifier(prop.name))) {
            const name = prop.name.text;
            if (seen.has(name)) dupes.push(`${filename}:${name}`);
            seen.add(name);
          }
        }
      }
      ts.forEachChild(node, checkDupes);
    }
    checkDupes(sfDict);
  }
  assert.deepEqual(dupes, [], `duplicate keys in EN dictionaries: ${dupes.join(', ')}`);

  // 2. Extract every key across the 6 user shards + static tables in 00-core.js
  const extracted = new Set();
  for (const file of USER_SHARDS) {
    const src = fs.readFileSync(path.join(UI_SRC_DIR, file), 'utf8');
    const sf = ts.createSourceFile(file, src, ts.ScriptTarget.Latest, true, ts.ScriptKind.JS);
    function walk(node) {
      if (isTranslationCall(ts, node) && node.arguments.length >= 1) {
        collectStringsFromExpr(ts, node.arguments[0], extracted);
      }
      if (
        file === '00-core.js' &&
        ts.isVariableDeclaration(node) &&
        ts.isIdentifier(node.name) &&
        STATIC_TABLES_IN_CORE.has(node.name.text) &&
        node.initializer
      ) {
        function walkTable(tNode) {
          if ((ts.isStringLiteral(tNode) || ts.isNoSubstitutionTemplateLiteral(tNode)) && CJK_RE.test(tNode.text)) {
            extracted.add(tNode.text);
          }
          ts.forEachChild(tNode, walkTable);
        }
        walkTable(node.initializer);
      }
      ts.forEachChild(node, walk);
    }
    walk(sf);
  }
  assert.ok(extracted.size >= 1000, `expected >= 1000 user-shard i18n keys, extracted ${extracted.size}`);

  const missing = [];
  for (const key of extracted) {
    if (!Object.prototype.hasOwnProperty.call(coreDict, key) || !String(coreDict[key]).trim()) {
      missing.push(key);
    }
  }
  assert.deepEqual(missing, [], `missing or empty EN translations (${missing.length}): ${missing.slice(0, 15).join(' | ')}`);

  // 3. Placeholder set parity & zero untranslated CJK inside EN values
  const placeholderDiffs = [];
  const cjkInEn = [];
  for (const [zh, en] of Object.entries(coreDict)) {
    const zhPh = extractPlaceholderSet(zh);
    const enPh = extractPlaceholderSet(en);
    if (zhPh.join(',') !== enPh.join(',')) {
      placeholderDiffs.push({ zh, en, zhPh, enPh });
    }
    if (CJK_RE.test(en)) {
      cjkInEn.push({ zh, en });
    }
  }
  assert.deepEqual(placeholderDiffs, [], `placeholder mismatches: ${JSON.stringify(placeholderDiffs.slice(0, 5))}`);
  assert.deepEqual(cjkInEn, [], `untranslated CJK found in EN dictionary values: ${JSON.stringify(cjkInEn.slice(0, 5))}`);

  // 4. Verify 100% parity with tests/contracts/error_codes/error_codes.json
  const catalog = JSON.parse(fs.readFileSync(ERROR_CODES_PATH, 'utf8'));
  const missingErrCodes = [];
  for (const item of catalog.active) {
    if (errorDict[item.code] !== item.messages.en) {
      missingErrCodes.push(item.code);
    }
  }
  assert.deepEqual(missingErrCodes, [], `error_codes.json parity mismatch: ${missingErrCodes.join(', ')}`);
});

test('user-side SPA shards enforce I18N-1 pluggable registry (zero hardcoded lang === en/zh-CN two-way branches and zero stray CJK UI strings)', () => {
  const ts = loadTypeScriptAPI();
  assert.ok(ts, 'TypeScript compiler API must be available');

  const twoWayBranches = [];
  const strayCjk = [];

  // Allowed CJK literals outside _t() arg0:
  // - 5 static lookup tables in 00-core.js (translated dynamically via _t() at render/toast time)
  // - Offline fallback literals inside api() / xhrUploadFormData() / xhrUploadChunk() when MA.i18n is absent
  // - Legacy raw-source regex preservation `.replace(...)` anchors (translated at runtime)
  // - Bilingual self-identifying "语言 / Language" label in /account
  const ALLOWED_RAW_SUBSTRINGS = [
    '请求失败 (',
    '请先登录',
    '上传失败 (',
    '上传失败 ({status})',
    '分片上传失败 (',
    '分片上传失败 ({status})',
    '仅网页书架生效，第三方客户端仍独立展示，不改卷列表与阅读进度',
    '>已匹配</option>',
    '>已匹配<',
    '>同名待确认</option>',
    '>同名待确认<',
    '>未匹配</option>',
    '>未匹配<',
    '全服省流设置 →',
    '发送到 Kobo',
    '语言 / Language',
  ];

  for (const file of USER_SHARDS) {
    const src = fs.readFileSync(path.join(UI_SRC_DIR, file), 'utf8');
    const sf = ts.createSourceFile(file, src, ts.ScriptTarget.Latest, true, ts.ScriptKind.JS);

    function walk(node, inAllowedContext) {
      if (ts.isBinaryExpression(node)) {
        const op = node.operatorToken.kind;
        if (
          op === ts.SyntaxKind.EqualsEqualsEqualsToken ||
          op === ts.SyntaxKind.ExclamationEqualsEqualsToken ||
          op === ts.SyntaxKind.EqualsEqualsToken ||
          op === ts.SyntaxKind.ExclamationEqualsToken
        ) {
          const leftLit = ts.isStringLiteral(node.left) ? node.left.text : null;
          const rightLit = ts.isStringLiteral(node.right) ? node.right.text : null;
          const lit = leftLit || rightLit;
          if (lit === 'en' || lit === 'zh-CN') {
            const otherText = (leftLit ? node.right : node.left).getText(sf);
            if (/lang/i.test(otherText)) {
              const { line } = sf.getLineAndCharacterOfPosition(node.getStart(sf));
              twoWayBranches.push(`${file}:${line + 1}: ${node.getText(sf)}`);
            }
          }
        }
      }

      if (isTranslationCall(ts, node) && node.arguments.length >= 1) {
        for (let i = 0; i < node.arguments.length; i += 1) {
          walk(node.arguments[i], i === 0);
        }
        return;
      }

      if (
        file === '00-core.js' &&
        ts.isVariableDeclaration(node) &&
        ts.isIdentifier(node.name) &&
        STATIC_TABLES_IN_CORE.has(node.name.text)
      ) {
        return;
      }

      if (!inAllowedContext) {
        if (
          ts.isStringLiteral(node) ||
          ts.isNoSubstitutionTemplateLiteral(node) ||
          ts.isTemplateHead(node) ||
          ts.isTemplateMiddle(node) ||
          ts.isTemplateTail(node)
        ) {
          const text = node.text;
          if (CJK_RE.test(text) && !ALLOWED_RAW_SUBSTRINGS.some((tok) => text.includes(tok))) {
            const { line } = sf.getLineAndCharacterOfPosition(node.getStart(sf));
            strayCjk.push(`${file}:${line + 1}: ${JSON.stringify(text.slice(0, 80))}`);
          }
        }
      }

      ts.forEachChild(node, (child) => walk(child, inAllowedContext));
    }

    walk(sf, false);
  }

  assert.deepEqual(twoWayBranches, [], `hardcoded two-way language branches forbidden by I18N-1: ${twoWayBranches.join(' | ')}`);
  assert.deepEqual(strayCjk, [], `untranslated CJK literals outside _t(): ${strayCjk.join(' | ')}`);
});

test('app.css forbids word-break: break-all and overflow-wrap: anywhere on interactive controls and includes non-zh typography hardening', () => {
  const css = readAppCSSSource();
  const rules = parseCssRules(css);

  const INTERACTIVE_SELECTOR_RE = /(?:^|[\s,>+~])\.(?:btn|action-menu-item|topnav|mobile-tabbar-item|chip|badge|lib-pill|org-booklist-tab|filter-adv-toggle|cd2-mount-item)(?:$|[\s,.:>+~\[])/;
  const CODE_ONLY_RE = /\bcode\b/;
  const violations = [];

  for (const rule of rules) {
    // Check each comma-separated selector part individually.
    const parts = rule.selector.split(',').map((s) => s.trim());
    const touchesInteractive = parts.some((p) => INTERACTIVE_SELECTOR_RE.test(p) && !CODE_ONLY_RE.test(p));
    if (!touchesInteractive) continue;
    if (/word-break\s*:\s*break-all/i.test(rule.body) || /overflow-wrap\s*:\s*anywhere/i.test(rule.body)) {
      violations.push(`${rule.selector} { ${rule.body.replace(/\s+/g, ' ').slice(0, 120)} }`);
    }
  }
  assert.deepEqual(violations, [], `interactive controls must not use break-all / anywhere: ${violations.join(' | ')}`);

  // Verify non-zh typography protection block exists for desktop + mobile 767px.
  const nonZhRules = rules.filter((r) => r.selector.includes(':root:not([lang^="zh"])'));
  assert.ok(nonZhRules.length >= 6, `expected >= 6 :root:not([lang^="zh"]) typography rules, got ${nonZhRules.length}`);
  assert.ok(
    nonZhRules.some((r) => /overflow-wrap\s*:\s*break-word/i.test(r.body) && /hyphens\s*:\s*none/i.test(r.body)),
    'expected :root:not([lang^="zh"]) interactive word-wrap + hyphens: none rule',
  );
  assert.ok(
    nonZhRules.some((r) => r.media.includes('max-width: 767px') && r.selector.includes('.mobile-tabbar-item')),
    'expected mobile (<=767px) :root:not([lang^="zh"]) .mobile-tabbar-item tightening rule',
  );
  assert.ok(
    nonZhRules.some((r) => r.media.includes('max-width: 767px') && r.selector.includes('.detail-cta .btn')),
    'expected mobile (<=767px) :root:not([lang^="zh"]) button wrapping rule',
  );
});

test('simulated DOM switch zh-CN -> en renders setup, login, shell, home, libraries, series, book, collections, readlists, history, and account with zero Chinese leakage', async () => {
  const mockLibs = [
    { id: 'lib1', name: 'Main Shelf', providerType: 'local', enabled: true },
  ];
  const mockSeries = {
    id: 'ser1',
    libraryId: 'lib1',
    name: 'Test Manga',
    booksCount: 2,
    booksReadCount: 1,
    booksUnreadCount: 1,
    oneshot: false,
    metadata: {
      title: 'Test Manga',
      status: 'ONGOING',
      summary: 'English summary text.',
      publisher: 'Sample Press',
      genres: ['Action'],
      tags: ['Adventure'],
      authors: [{ name: 'Jane Doe', role: 'writer' }],
      links: [{ label: 'Site', url: 'https://example.com' }],
    },
    booksMetadata: { authors: [{ name: 'Jane Doe', role: 'writer' }], tags: [] },
  };
  const mockBook = {
    id: 'book1',
    seriesId: 'ser1',
    libraryId: 'lib1',
    name: 'Vol01.cbz',
    number: 1,
    size: '12 MiB',
    sizeBytes: 12 * 1024 * 1024,
    media: { pagesCount: 120, status: 'READY', mediaType: 'application/zip' },
    readProgress: { page: 42, completed: false, readDate: '2026-12-26T10:00:00Z' },
    metadata: { title: 'Volume 1', number: '1', numberSort: 1, summary: 'First volume.', authors: [], tags: [], links: [] },
  };

  const { dom, MA } = await bootSpaWithApi(async (url) => {
    if (url.includes('/admin/api/auth/status')) return { claimed: true, authenticated: true, userId: 'u1', username: 'alice', isAdmin: false, allowNsfw: true, showNsfw: true };
    if (url.includes('/api/v1/libraries')) return mockLibs;
    if (url.includes('/admin/api/bookshelf/continue-reading')) return { content: [{ ...mockBook, seriesTitle: 'Test Manga' }], totalElements: 1, totalInProgress: 1 };
    if (url.includes('/admin/api/bookshelf/history')) return { content: [{ dayKey: '2026-12-26', seriesTitle: 'Test Manga', primary: mockBook, others: [] }], totalBooks: 1, totalPages: 1 };
    if (url.includes('/api/v1/series/ser1/books')) return { content: [mockBook], totalElements: 1, totalPages: 1 };
    if (url.includes('/api/v1/series/ser1/collections')) return [];
    if (url.includes('/api/v1/series/ser1')) return mockSeries;
    if (url.includes('/api/v1/series')) return { content: [mockSeries], totalElements: 1, totalPages: 1, number: 0, size: 36 };
    if (url.includes('/api/v1/books/book1/readlists')) return [];
    if (url.includes('/api/v1/books/book1')) return mockBook;
    if (url.includes('/api/v1/collections/col1/series')) return { content: [mockSeries], totalElements: 1 };
    if (url.includes('/api/v1/collections/col1')) return { id: 'col1', name: 'Favorites', ordered: true, seriesIds: ['ser1'], koboSync: true };
    if (url.includes('/api/v1/collections')) return { content: [{ id: 'col1', name: 'Favorites', ordered: true, seriesIds: ['ser1'] }], totalElements: 1 };
    if (url.includes('/api/v1/readlists/rl1/books')) return { content: [mockBook], totalElements: 1 };
    if (url.includes('/api/v1/readlists/rl1')) return { id: 'rl1', name: 'Weekend', summary: 'Reading order', ordered: true, bookIds: ['book1'], koboSync: true };
    if (url.includes('/api/v1/readlists')) return { content: [{ id: 'rl1', name: 'Weekend', ordered: true, bookIds: ['book1'] }], totalElements: 1 };
    if (url.includes('/admin/api/kobo-send')) return { usedBytes: 1048576, quotaBytes: 1073741824, maxBookBytes: 52428800, devices: [{ id: 'd1', name: 'Libra' }], uploads: [{ id: 'u1', title: 'Sample EPUB', authors: 'Jane Doe', sizeBytes: 204800, progressPercent: 45, completed: false, hasCover: false }] };
    if (url.includes('/admin/api/series/ser1/detail')) return { series: mockSeries, metadata: { scrapeStatus: 'matched', bgmSubjectId: 1001, bgmScore: 8.5, bgmRank: 12 }, books: { content: [mockBook], totalElements: 1, totalPages: 1 }, coverSource: 'bangumi' };
    if (url.includes('/admin/api/books/book1/detail')) return { book: mockBook, series: mockSeries, bookMeta: { title: 'Volume 1', comicinfoStatus: 'parsed' }, seriesMeta: {}, coverSource: 'archive', effectiveCoverSource: 'archive' };
    if (url.includes('/admin/api/me/kobo/devices')) return { devices: [], models: [], koboBaseUrl: 'http://127.0.0.1:25600/kobo' };
    if (url.includes('/admin/api/me/devices')) return [];
    if (url.includes('/admin/api/me/client-connections')) return [];
    if (url.includes('/admin/api/auth/sessions')) return [];
    if (url.includes('/admin/api/auth/api-keys')) return [];
    if (url.includes('/admin/api/bangumi/tracker')) return { hasToken: false, enabled: false, records: [] };
    if (url.includes('/admin/api/me')) {
      return {
        user: { username: 'alice', allowNsfw: true, showNsfw: true },
        preferences: { lowBandwidthPolicy: 'default_off', lowBandwidthEffective: false },
        visibleLibraries: mockLibs,
        authorizedLibraries: mockLibs,
        hiddenLibraryIds: [],
        clients: { komgaUrl: 'http://127.0.0.1:25600' },
        isAdmin: false,
      };
    }
    if (url.includes('/admin/api/retained-records')) return { count: 0, items: [] };
    if (url.includes('/api/v1/genres') || url.includes('/api/v1/tags') || url.includes('/api/v1/publishers')) return [];
    return {};
  });

  MA.state.auth = { claimed: true, authenticated: true, userId: 'u1', username: 'alice', isAdmin: false, allowNsfw: true, showNsfw: true };

  // Switch zh-CN -> en
  MA.i18n.setUiLang('en', { rerender: false });
  assert.equal(MA.i18n.getUiLang(), 'en');
  assert.equal(dom.docEl.lang, 'en');

  const views = [
    ['setup', () => { MA.core.renderSetup(); }],
    ['login', () => { MA.core.renderLogin(); }],
    ['shell', () => { MA.core.renderShell('home', '<div id="page-content"></div>'); }],
    ['home', async () => { await MA.shelf.renderHome(); }],
    ['libraries', async () => { await MA.shelf.renderLibraries(''); }],
    ['series', async () => { await MA.shelf.renderSeriesDetail('ser1'); }],
    ['book', async () => { await MA.shelf.renderBookDetail('book1'); }],
    ['collections', async () => { await MA.shelf.renderCollections(); }],
    ['collection-detail', async () => { await MA.shelf.renderCollectionDetail('col1'); }],
    ['readlists', async () => { await MA.shelf.renderReadLists(); }],
    ['readlist-detail', async () => { await MA.shelf.renderReadListDetail('rl1'); }],
    ['history', async () => { await MA.shelf.renderHistory(); }],
    ['kobo-send', async () => { await MA.shelf.renderKoboSend(); }],
    ['account', async () => { await MA.shelf.renderAccountPage(); }],
  ];

  for (const [name, renderFn] of views) {
    dom.resetSnapshots();
    await renderFn();
    await new Promise((r) => setImmediate(r));
    const htmlOut = dom.snapshotHTML();
    assert.ok(htmlOut && htmlOut.length > 50, `${name} rendered empty HTML`);
    const cleanedHtml = stripAllowedBilingualTokens(htmlOut);
    const cleanedTitle = stripAllowedBilingualTokens(dom.doc.title);
    const htmlMatch = CJK_RE.exec(cleanedHtml);
    assert.equal(
      htmlMatch,
      null,
      `${name} leaked untranslated CJK in EN mode around: ${htmlMatch ? cleanedHtml.slice(Math.max(0, htmlMatch.index - 20), htmlMatch.index + 40) : ''}`,
    );
    assert.equal(
      CJK_RE.test(cleanedTitle),
      false,
      `${name} leaked untranslated CJK in document.title: ${dom.doc.title}`,
    );
  }

  // Verify switching back to zh-CN restores Chinese UI cleanly
  MA.i18n.setUiLang('zh-CN', { rerender: false });
  assert.equal(dom.docEl.lang, 'zh-CN');
  MA.core.renderShell('home', '<div id="page-content"></div>');
  assert.match(dom.appEl.innerHTML, /浏览书库/);
  assert.match(dom.appEl.innerHTML, /收藏夹/);
  assert.match(dom.appEl.innerHTML, /阅读列表/);
});

test('Bangumi OAuth postMessage callback never leaks Chinese backend data.message in EN mode while preserving full Chinese detail in zh-CN', async () => {
  const { win, dom, MA } = await bootSpaWithApi(async () => ({
    claimed: true,
    authenticated: true,
    userId: 'u1',
    username: 'alice',
    isAdmin: false,
  }));
  const toastRoot = dom.doc.getElementById('toast-root');
  const lastToastText = () => {
    const items = toastRoot.children;
    return items.length ? items[items.length - 1].textContent : '';
  };

  // 1. EN mode: success with Chinese backend message -> clean English fallback (zero CJK)
  MA.i18n.setUiLang('en', { rerender: false });
  win.dispatchWindowEvent('message', {
    origin: win.location.origin,
    data: {
      type: 'MANGAALPHA_BGM_OAUTH_DONE',
      ok: true,
      message: '已成功绑定 Bangumi 账号「Alice」并开启自动续期',
    },
  });
  assert.equal(lastToastText(), 'Bangumi OAuth authorization succeeded');
  assert.equal(CJK_RE.test(lastToastText()), false);

  // 2. EN mode: failure with Chinese backend message -> clean English fallback (zero CJK)
  win.dispatchWindowEvent('message', {
    origin: win.location.origin,
    data: {
      type: 'MANGAALPHA_BGM_OAUTH_DONE',
      ok: false,
      message: '授权状态已过期或无效，请回到页面重新点击「Bangumi OAuth 一键授权」。',
    },
  });
  assert.equal(lastToastText(), 'Bangumi OAuth authorization failed');
  assert.equal(CJK_RE.test(lastToastText()), false);

  // 3. EN mode: failure with structured error code -> translates via error_codes.json
  win.dispatchWindowEvent('message', {
    origin: win.location.origin,
    data: {
      type: 'MANGAALPHA_BGM_OAUTH_DONE',
      ok: false,
      code: 'OAUTH_STATE_MISMATCH',
      message: '该授权状态属于其他账号，请使用当前账号重新发起授权。',
    },
  });
  assert.equal(CJK_RE.test(lastToastText()), false);
  assert.ok(lastToastText().length > 10 && !/^[A-Z0-9_]+$/.test(lastToastText()));

  // 4. zh-CN mode: preserves full backend Chinese message verbatim
  MA.i18n.setUiLang('zh-CN', { rerender: false });
  win.dispatchWindowEvent('message', {
    origin: win.location.origin,
    data: {
      type: 'MANGAALPHA_BGM_OAUTH_DONE',
      ok: true,
      message: '已成功绑定 Bangumi 账号「Alice」并开启自动续期',
    },
  });
  assert.equal(lastToastText(), '已成功绑定 Bangumi 账号「Alice」并开启自动续期');
});
