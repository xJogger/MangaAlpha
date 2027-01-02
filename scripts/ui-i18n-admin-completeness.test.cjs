'use strict';

const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

const {
  ROOT_DIR,
  UI_SRC_DIR,
  loadTypeScriptAPI,
  extractAppJSSlice,
} = require('./ui-bundle.cjs');

const ADMIN_SHARDS = [
  '30-admin-libraries-sources.js',
  '30b-admin-storage-modals.js',
  '30c-library-cover-reextract.js',
  '31-admin-remote-mounts.js',
  '40-admin-scrape-jobs-settings-users.js',
  '40b-admin-extmeta-bilingual.js',
  '45-admin-settings-users.js',
  '45b-admin-cover-and-cache.js',
];

const ADMIN_EN_DICT_FILE = '01-i18n-dict-admin-en.js';
const CORE_EN_DICT_FILE = '01-i18n-dict-en.js';
const VC_EN_DICT_FILE = '01b-i18n-dict-virtual-chapters-en.js';
const I18N_RUNTIME_FILE = '02-i18n-runtime.js';

const CJK_RE = /[\u4e00-\u9fff]/;
const PLACEHOLDER_RE = /\{([a-zA-Z0-9_]+)\}/g;

const DYNAMIC_TABLE_KEYS = [
  '周日', '周一', '周二', '周三', '周四', '周五', '周六',
  '若挂载 Komga database.sqlite，请先停止 Komga 或执行 WAL Checkpoint，勿遗漏 -wal',
  '中文精简优先', '中文精简优先（保护本地中文）',
  '优先日文/副标题原文', '优先日文/副标题原文 (title_jpn)',
  '优先英文/主标题原文', '优先英文/主标题原文 (title)',
  'Bug 报错', '墨水屏适配', '元数据刮削', '性能与卡顿', '功能建议', '其他问题',
];

function readShard(name) {
  return fs.readFileSync(path.join(UI_SRC_DIR, name), 'utf8');
}

function extractPlaceholders(str) {
  return [...String(str).matchAll(PLACEHOLDER_RE)].map((m) => m[1]).sort();
}

function parseDictEntries(ts, filename, src) {
  const sf = ts.createSourceFile(filename, src, ts.ScriptTarget.Latest, true, ts.ScriptKind.JS);
  const map = new Map();
  const duplicates = [];
  function visit(node) {
    if (
      ts.isPropertyAssignment(node) &&
      (ts.isStringLiteral(node.name) || ts.isNoSubstitutionTemplateLiteral(node.name))
    ) {
      const k = node.name.text;
      const v = (ts.isStringLiteral(node.initializer) || ts.isNoSubstitutionTemplateLiteral(node.initializer))
        ? node.initializer.text
        : null;
      if (map.has(k)) duplicates.push(k);
      map.set(k, v);
    }
    ts.forEachChild(node, visit);
  }
  visit(sf);
  return { map, duplicates };
}

function bootI18nRuntime(initialLocale = 'en') {
  const storageMap = new Map();
  if (initialLocale) storageMap.set('fk115_ui_lang', initialLocale);
  const localStorage = {
    getItem: (k) => (storageMap.has(k) ? storageMap.get(k) : null),
    setItem: (k, v) => { storageMap.set(k, String(v)); },
    removeItem: (k) => { storageMap.delete(k); },
  };
  const MA = { core: {}, state: { auth: {} }, shelf: {}, admin: {} };
  const docEl = { lang: 'zh-CN', setAttribute(k, v) { if (k === 'lang') docEl.lang = String(v); } };
  const ctx = vm.createContext({
    window: null,
    document: { documentElement: docEl },
    localStorage,
    navigator: { language: 'en-US', languages: ['en-US'] },
    console,
    Date,
    Intl,
    Map,
    Set,
    Array,
    Object,
    String,
    Number,
    Boolean,
    RegExp,
    JSON,
    Math,
    Promise,
  });
  ctx.window = ctx;
  ctx.__MA_INTERNAL__ = MA;
  // Load in exact bundle order: 01-i18n-dict-admin-en.js -> 01-i18n-dict-en.js -> 02-i18n-runtime.js
  // Match 00-core.js pre-runtime pending queue structure verbatim.
  MA.i18n = {
    _pending: [],
    registerLocale(meta, dictLoader, errorDictLoader) {
      MA.i18n._pending.push({ kind: 'register', meta, dictLoader, errorDictLoader });
    },
    extendLocale(code, dictOrLoader, errorDictOrLoader) {
      MA.i18n._pending.push({ kind: 'extend', code, dictOrLoader, errorDictOrLoader });
    },
  };
  vm.runInContext(readShard(ADMIN_EN_DICT_FILE), ctx, { filename: ADMIN_EN_DICT_FILE });
  vm.runInContext(readShard(CORE_EN_DICT_FILE), ctx, { filename: CORE_EN_DICT_FILE });
  vm.runInContext(readShard(VC_EN_DICT_FILE), ctx, { filename: VC_EN_DICT_FILE });
  vm.runInContext(readShard(I18N_RUNTIME_FILE), ctx, { filename: I18N_RUNTIME_FILE });
  if (initialLocale && typeof MA.i18n.setUiLang === 'function') {
    MA.i18n.setUiLang(initialLocale, { persist: false, rerender: false });
  }
  return MA;
}

test('admin i18n completeness: 100% of _t() keys across all 5 admin shards exist in EN dict with exact placeholders and 0 duplicates', () => {
  const ts = loadTypeScriptAPI();
  const adminDict = parseDictEntries(ts, ADMIN_EN_DICT_FILE, readShard(ADMIN_EN_DICT_FILE));
  assert.deepEqual(adminDict.duplicates, [], `duplicate keys in ${ADMIN_EN_DICT_FILE}`);
  assert.ok(adminDict.map.size >= 1200, `expected full admin EN dictionary, got ${adminDict.map.size} entries`);

  const coreDict = parseDictEntries(ts, CORE_EN_DICT_FILE, readShard(CORE_EN_DICT_FILE));
  const vcDict = parseDictEntries(ts, VC_EN_DICT_FILE, readShard(VC_EN_DICT_FILE));
  assert.deepEqual(vcDict.duplicates, [], `duplicate keys in ${VC_EN_DICT_FILE}`);
  // Hard gate: core, virtual-chapters, and admin EN dictionaries must have strictly zero overlapping keys
  // so extendLocale() can never silently overwrite user-facing translations (e.g. Genres vs Type).
  const overlappingKeys = [...adminDict.map.keys()].filter((k) => coreDict.map.has(k) || vcDict.map.has(k));
  assert.deepEqual(
    overlappingKeys,
    [],
    `01-i18n-dict-admin-en.js must have 0 overlapping keys with core/virtual-chapters EN dicts (${overlappingKeys.length} found): ${overlappingKeys.slice(0, 15).join(' | ')}`,
  );
  const mergedKeys = new Map([...coreDict.map, ...vcDict.map, ...adminDict.map]);

  const extractedKeys = new Set(DYNAMIC_TABLE_KEYS);
  for (const shard of ADMIN_SHARDS) {
    const src = readShard(shard);
    const sf = ts.createSourceFile(shard, src, ts.ScriptTarget.Latest, true, ts.ScriptKind.JS);
    function visit(node) {
      if (ts.isCallExpression(node)) {
        const expr = node.expression;
        const isT = (ts.isIdentifier(expr) && expr.text === '_t')
          || (ts.isPropertyAccessExpression(expr) && expr.name.text === 't');
        if (isT && node.arguments.length > 0) {
          const arg0 = node.arguments[0];
          if (ts.isStringLiteral(arg0) || ts.isNoSubstitutionTemplateLiteral(arg0)) {
            extractedKeys.add(arg0.text);
          }
        }
        if (
          ts.isIdentifier(expr) &&
          expr.text === 'fmtItem' &&
          node.arguments.length > 0 &&
          ts.isStringLiteral(node.arguments[0]) &&
          CJK_RE.test(node.arguments[0].text)
        ) {
          extractedKeys.add(node.arguments[0].text);
        }
      }
      ts.forEachChild(node, visit);
    }
    visit(sf);
  }

  const missing = [...extractedKeys].filter((k) => !mergedKeys.has(k));
  assert.deepEqual(missing, [], `missing EN dictionary keys (${missing.length}): ${missing.slice(0, 15).join(' | ')}`);

  // Verify live MA.i18n runtime resolution + placeholder symmetry + 0 CJK leaks in EN values.
  const MA = bootI18nRuntime('en');
  assert.equal(MA.i18n.getUiLang(), 'en');
  const phMismatches = [];
  const cjkLeaks = [];
  for (const key of extractedKeys) {
    const enVal = mergedKeys.get(key);
    assert.equal(typeof enVal, 'string', `non-string EN value for ${key}`);
    assert.ok(enVal.length > 0, `empty EN value for ${key}`);
    const srcPh = extractPlaceholders(key);
    const dstPh = extractPlaceholders(enVal);
    if (srcPh.join(',') !== dstPh.join(',')) {
      phMismatches.push({ key, srcPh, dstPh, enVal });
    }
    if (CJK_RE.test(enVal)) {
      cjkLeaks.push({ key, enVal });
    }
    // Live runtime check: MA.i18n.t(key) with no vars returns the EN translation template verbatim.
    assert.equal(MA.i18n.t(key), enVal, `runtime MA.i18n.t mismatch for key: ${key}`);
  }
  assert.deepEqual(phMismatches, [], `placeholder mismatches: ${JSON.stringify(phMismatches.slice(0, 5))}`);
  assert.deepEqual(cjkLeaks, [], `CJK characters leaked into EN values: ${JSON.stringify(cjkLeaks.slice(0, 5))}`);

  // Verify context-disambiguated homonyms resolve distinctly in EN and strip \u0004 cleanly in zh-CN.
  assert.equal(MA.i18n.t('类型'), 'Genres');
  assert.equal(MA.i18n.t('remote_account\u0004类型'), 'Type');
  assert.equal(MA.i18n.t('元数据刮削'), 'Metadata Scraping');
  assert.equal(MA.i18n.t('admin_tab\u0004元数据刮削'), 'Metadata');
  assert.equal(MA.i18n.t('联合库'), 'Union');
  assert.equal(MA.i18n.t('union_toast\u0004联合库'), 'Union library');

  MA.i18n.setUiLang('zh-CN', { persist: false, rerender: false });
  assert.equal(MA.i18n.t('remote_account\u0004类型'), '类型');
  assert.equal(MA.i18n.t('admin_tab\u0004元数据刮削'), '元数据刮削');
  assert.equal(MA.i18n.t('union_toast\u0004联合库'), '联合库');
});

test('admin shards contain zero unwrapped user-visible CJK literals, zero hardcoded 2-locale branches, zero ES2021 logical assignments, and respect line ceilings', () => {
  const ts = loadTypeScriptAPI();
  const ALLOWED_CONST_CJK = new Set([
    ...DYNAMIC_TABLE_KEYS,
    '<div class="stat-box"><div class="k">元数据已匹配</div><div class="v">',
    '>元数据已匹配<',
    'GitHub 离线库源',
    'GitHub 发布页',
  ]);
  const FORBIDDEN_LOCALE_LITERALS = new Set(['en', 'en-US', 'zh-CN', 'zh', 'zh-TW']);

  for (const shard of [...ADMIN_SHARDS, ADMIN_EN_DICT_FILE]) {
    const src = readShard(shard);
    const lineCount = src.split('\n').length;
    assert.ok(lineCount <= 3000, `${shard} exceeds 3000 lines (${lineCount})`);
    if (shard === '30-admin-libraries-sources.js' || shard === '30b-admin-storage-modals.js') {
      assert.ok(lineCount <= 1800, `${shard} exceeds 1800-line ceiling (${lineCount})`);
    }

    const sf = ts.createSourceFile(shard, src, ts.ScriptTarget.Latest, true, ts.ScriptKind.JS);
    const logicalAssigns = [];
    const hardLocaleBranches = [];
    const strayCJK = [];

    function visit(node, inTCall) {
      if (ts.isBinaryExpression(node)) {
        const op = node.operatorToken.kind;
        if (
          op === ts.SyntaxKind.QuestionQuestionEqualsToken ||
          op === ts.SyntaxKind.BarBarEqualsToken ||
          op === ts.SyntaxKind.AmpersandAmpersandEqualsToken
        ) {
          const pos = sf.getLineAndCharacterOfPosition(node.getStart(sf));
          logicalAssigns.push(`${shard}:${pos.line + 1}`);
        }
        if (
          shard !== ADMIN_EN_DICT_FILE &&
          (op === ts.SyntaxKind.EqualsEqualsEqualsToken ||
            op === ts.SyntaxKind.ExclamationEqualsEqualsToken ||
            op === ts.SyntaxKind.EqualsEqualsToken ||
            op === ts.SyntaxKind.ExclamationEqualsToken)
        ) {
          const lText = ts.isStringLiteral(node.left) ? node.left.text : '';
          const rText = ts.isStringLiteral(node.right) ? node.right.text : '';
          const otherText = ts.isStringLiteral(node.left) ? node.right.getText(sf) : node.left.getText(sf);
          if (
            (FORBIDDEN_LOCALE_LITERALS.has(lText) || FORBIDDEN_LOCALE_LITERALS.has(rText)) &&
            /lang|locale/i.test(otherText)
          ) {
            const pos = sf.getLineAndCharacterOfPosition(node.getStart(sf));
            hardLocaleBranches.push(`${shard}:${pos.line + 1}: ${node.getText(sf)}`);
          }
        }
      }

      if (shard !== ADMIN_EN_DICT_FILE && ts.isCallExpression(node)) {
        const expr = node.expression;
        const isT = (ts.isIdentifier(expr) && expr.text === '_t')
          || (ts.isPropertyAccessExpression(expr) && expr.name.text === 't');
        if (isT && node.arguments.length > 0) {
          visit(node.arguments[0], true);
          for (let i = 1; i < node.arguments.length; i += 1) visit(node.arguments[i], false);
          return;
        }
      }

      if (
        shard !== ADMIN_EN_DICT_FILE &&
        !inTCall &&
        (ts.isStringLiteral(node) ||
          ts.isNoSubstitutionTemplateLiteral(node) ||
          ts.isTemplateHead(node) ||
          ts.isTemplateMiddle(node) ||
          ts.isTemplateTail(node))
      ) {
        const txt = node.text || '';
        if (CJK_RE.test(txt) && !ALLOWED_CONST_CJK.has(txt)) {
          const pos = sf.getLineAndCharacterOfPosition(node.getStart(sf));
          strayCJK.push(`${shard}:${pos.line + 1}: ${JSON.stringify(txt.slice(0, 80))}`);
        }
      }

      ts.forEachChild(node, (ch) => visit(ch, inTCall));
    }

    visit(sf, false);
    assert.deepEqual(logicalAssigns, [], `forbidden ES2021 logical assignments in ${shard}`);
    assert.deepEqual(hardLocaleBranches, [], `forbidden hardcoded locale branch in ${shard}`);
    assert.deepEqual(strayCJK, [], `unwrapped CJK string literals in ${shard}`);
  }
});

function createGDriveModalHarness({ locale = 'zh-CN', bangumiStatusImpl = null, apiImpl = null } = {}) {
  const MA = bootI18nRuntime(locale);
  const calls = [];
  const toasts = [];
  const openedWindows = [];
  let modalCfg = null;
  let closedCount = 0;

  const elements = new Map();
  function makeControl(id, { tag = 'input', type = 'text', value = '', checked = false } = {}) {
    const el = {
      id,
      tagName: tag.toUpperCase(),
      type,
      value,
      checked,
      textContent: '',
      innerHTML: '',
      isConnected: true,
      style: {},
      onclick: null,
      onchange: null,
    };
    elements.set(id, el);
    return el;
  }

  function hydrateModalControls(bodyHTML, footHTML) {
    elements.clear();
    const combined = `${bodyHTML}\n${footHTML}`;
    const inputRe = /<(input|select|textarea|button|div)\b([^>]*)>/gi;
    let m;
    while ((m = inputRe.exec(combined)) !== null) {
      const tag = m[1].toLowerCase();
      const attrs = m[2];
      const idM = attrs.match(/\bid="([^"]+)"/);
      if (!idM) continue;
      const id = idM[1];
      const typeM = attrs.match(/\btype="([^"]+)"/);
      const valM = attrs.match(/\bvalue="([^"]*)"/);
      const checked = /\bchecked(?:\s|>|$|=)/.test(attrs);
      let value = valM ? valM[1] : '';
      if (tag === 'select') {
        const after = combined.slice(m.index, combined.indexOf('</select>', m.index));
        const selOpt = after.match(/<option\b[^>]*value="([^"]+)"[^>]*\bselected\b/);
        const firstOpt = after.match(/<option\b[^>]*value="([^"]+)"/);
        value = selOpt ? selOpt[1] : (firstOpt ? firstOpt[1] : '');
      }
      makeControl(id, { tag, type: typeM ? typeM[1] : 'text', value, checked });
    }
    const labelEl = { textContent: '' };
    return {
      isConnected: true,
      querySelector: (sel) => (sel === 'label[for="gd-client-id"]' ? labelEl : null),
    };
  }

  const winListeners = [];
  const ctx = vm.createContext({
    MA,
    esc: (s) => String(s == null ? '' : s)
      .replace(/&/g, '&amp;')
      .replace(/</g, '&lt;')
      .replace(/>/g, '&gt;')
      .replace(/"/g, '&quot;')
      .replace(/'/g, '&#39;'),
    api: async (url, opts = {}) => {
      calls.push({ url, method: opts.method || 'GET', body: opts.body });
      if (url === '/admin/api/bangumi/status') {
        if (typeof bangumiStatusImpl === 'function') return bangumiStatusImpl();
        return { proxyUrl: 'http://127.0.0.1:7890' };
      }
      if (typeof apiImpl === 'function') return apiImpl(url, opts);
      if (url === '/admin/api/gdrive-accounts/oauth/start') return { authorizeUrl: 'https://accounts.google.com/o/oauth2/auth?mock=1' };
      if (url === '/admin/api/gdrive-accounts/test') return { email: 'reader@example.com' };
      return { id: 'gd_saved' };
    },
    openModal: (cfg) => {
      modalCfg = cfg;
      const modalBody = hydrateModalControls(cfg.bodyHTML || '', cfg.footHTML || '');
      if (typeof cfg.onMount === 'function') cfg.onMount(modalBody);
    },
    closeModal: () => { closedCount += 1; },
    toast: (msg, kind = 'ok') => { toasts.push({ msg, kind }); },
    getModalSignal: () => undefined,
    document: {
      getElementById: (id) => elements.get(id) || null,
      querySelector: () => null,
    },
    window: {
      location: { origin: 'http://127.0.0.1:25600' },
      open: (url, name, feat) => { openedWindows.push({ url, name, feat }); },
      addEventListener: (ev, fn) => { winListeners.push({ ev, fn }); },
      removeEventListener: (ev, fn) => {
        const idx = winListeners.findIndex((x) => x.ev === ev && x.fn === fn);
        if (idx >= 0) winListeners.splice(idx, 1);
      },
    },
    encodeURIComponent,
    parseFloat,
    Promise,
    Boolean,
    String,
    Number,
    Object,
    Array,
    Set,
    Map,
    JSON,
  });

  const slice = extractAppJSSlice(
    '  let activeGDriveOAuthMsgCleanup = null;',
    '  function renderLibraryCryptSectionHTML(',
  );
  vm.runInContext(`${slice}\nthis.openGDriveModal = openGDriveModal;`, ctx);
  return {
    ctx,
    elements,
    calls,
    toasts,
    openedWindows,
    dispatchMessage: (ev) => {
      for (const l of winListeners.slice()) {
        if (l.ev === 'message') l.fn(ev);
      }
    },
    getModal: () => modalCfg,
    getClosedCount: () => closedCount,
  };
}

test('GDRIVE-PROXY-1: openGDriveModal defaults #gd-use-proxy checked, has zero second proxy URL input, shows non-blocking proxy status, and passes useProxy in all 4 requests', async () => {
  // 1. Create mode (zh-CN) with configured scraping proxy
  const hCreate = createGDriveModalHarness({
    locale: 'zh-CN',
    bangumiStatusImpl: async () => ({ proxyUrl: 'http://127.0.0.1:7890' }),
  });
  let savedCount = 0;
  hCreate.ctx.openGDriveModal(null, () => { savedCount += 1; });
  await new Promise((r) => setImmediate(r));

  const html = hCreate.getModal().bodyHTML;
  assert.match(html, /id="gd-use-proxy"/, 'must render #gd-use-proxy checkbox');
  assert.match(html, /使用「元数据刮削」页面配置的出站代理/);
  assert.match(html, /默认开启；若元数据刮削页未配置代理则自动直连。海外服务器或透明网关环境可取消勾选以直连。/);

  // Zero second proxy URL input box: only allowed text/url/password/number/checkbox inputs exist
  const inputIds = [...html.matchAll(/<input\b[^>]*\bid="([^"]+)"/g)].map((m) => m[1]);
  assert.deepEqual(
    inputIds.filter((id) => /proxy/i.test(id)),
    ['gd-use-proxy'],
    'must NOT contain a second proxy URL input box',
  );
  assert.equal(hCreate.elements.get('gd-use-proxy').checked, true, 'create mode must default #gd-use-proxy checked');
  assert.equal(
    hCreate.elements.get('gd-proxy-status-hint').textContent,
    '当前刮削代理：已配置（http://127.0.0.1:7890）',
  );

  // Fill fields and trigger OAuth start, Test, and Create Save with useProxy=true
  hCreate.elements.get('gd-name').value = 'My Drive';
  hCreate.elements.get('gd-client-id').value = 'cid-1';
  hCreate.elements.get('gd-client-secret').value = 'csec-1';
  await hCreate.elements.get('gd-modal-oauth').onclick();
  await hCreate.elements.get('gd-modal-test').onclick();
  await hCreate.elements.get('gd-modal-save').onclick();
  assert.equal(savedCount, 1);

  const oauthCall = hCreate.calls.find((c) => c.url === '/admin/api/gdrive-accounts/oauth/start');
  const testCall = hCreate.calls.find((c) => c.url === '/admin/api/gdrive-accounts/test');
  const createCall = hCreate.calls.find((c) => c.url === '/admin/api/gdrive-accounts' && c.method === 'POST');
  assert.equal(oauthCall.body.useProxy, true, 'oauth/start must send useProxy: true');
  assert.equal(testCall.body.useProxy, true, 'test must send useProxy: true');
  assert.equal(createCall.body.useProxy, true, 'POST create must send useProxy: true');

  // 2. Edit mode (EN) with existing.useProxy === false and unconfigured scraping proxy
  const hEdit = createGDriveModalHarness({
    locale: 'en',
    bangumiStatusImpl: async () => ({ proxyUrl: '' }),
  });
  hEdit.ctx.openGDriveModal(
    { id: 'gd_direct', name: 'Direct Drive', authMode: 'oauth', clientId: 'cid-2', useProxy: false, ratePerSecond: 6 },
    () => {},
  );
  await new Promise((r) => setImmediate(r));

  assert.match(hEdit.getModal().bodyHTML, /Use outbound proxy configured on the Metadata Scraping page/);
  assert.match(hEdit.getModal().bodyHTML, /Enabled by default; falls back to direct connection when no scraping proxy is set\. Uncheck for direct connection\./);
  assert.equal(hEdit.elements.get('gd-use-proxy').checked, false, 'edit mode with useProxy:false must uncheck #gd-use-proxy');
  assert.equal(
    hEdit.elements.get('gd-proxy-status-hint').textContent,
    'Current scraping proxy: Not set (direct connection)',
  );

  await hEdit.elements.get('gd-modal-oauth').onclick();
  await hEdit.elements.get('gd-modal-test').onclick();
  await hEdit.elements.get('gd-modal-save').onclick();

  const editOAuth = hEdit.calls.find((c) => c.url === '/admin/api/gdrive-accounts/oauth/start');
  const editTest = hEdit.calls.find((c) => c.url === '/admin/api/gdrive-accounts/test');
  const editPut = hEdit.calls.find((c) => c.url === '/admin/api/gdrive-accounts/gd_direct' && c.method === 'PUT');
  assert.equal(editOAuth.body.useProxy, false, 'edit oauth/start must send useProxy: false');
  assert.equal(editTest.body.useProxy, false, 'edit test must send useProxy: false');
  assert.equal(editPut.body.useProxy, false, 'PUT update must send useProxy: false');

  // Toggle checkbox on and verify PUT sends useProxy: true
  hEdit.elements.get('gd-use-proxy').checked = true;
  await hEdit.elements.get('gd-modal-save').onclick();
  const editPut2 = hEdit.calls.filter((c) => c.url === '/admin/api/gdrive-accounts/gd_direct' && c.method === 'PUT')[1];
  assert.equal(editPut2.body.useProxy, true, 'PUT update after toggling must send useProxy: true');
});

test('GDRIVE-PROXY-1 & EN runtime rendering: renderAdminSources renders Proxy/Direct badges in zh-CN and EN', async () => {
  async function renderSourcesInLocale(locale) {
    const MA = bootI18nRuntime(locale);
    const body = {
      innerHTML: '',
      isConnected: true,
      querySelectorAll: () => [],
    };
    const stubEl = () => ({ onclick: null, value: '', disabled: false });
    const ctx = vm.createContext({
      MA,
      state: { routeSeq: 1, auth: { userId: 'admin' }, adminTab: 'sources' },
      currentUserId: () => 'admin',
      esc: (s) => String(s == null ? '' : s)
        .replace(/&/g, '&amp;')
        .replace(/</g, '&lt;')
        .replace(/>/g, '&gt;')
        .replace(/"/g, '&quot;')
        .replace(/'/g, '&#39;'),
      fmtTime: (t) => String(t || '—'),
      api: async (url) => {
        if (url === '/admin/api/account') return { hasRefreshToken: false, hasAccessToken: false };
        if (url === '/admin/api/webdav-accounts') return [];
        if (url === '/admin/api/gdrive-accounts') {
          return [
            { id: 'gd_1', name: 'Cloud Proxy Drive', authMode: 'oauth', hasToken: true, email: 'a@example.com', ratePerSecond: 8, useProxy: true },
            { id: 'gd_2', name: 'Direct Drive', authMode: 'token_json', hasToken: true, email: 'b@example.com', ratePerSecond: 10, useProxy: false },
          ];
        }
        if (url === '/admin/api/remote-accounts') return [];
        if (url === '/admin/api/cd2-watch') return {};
        if (url === '/admin/api/libraries') return [];
        return {};
      },
      document: { getElementById: () => stubEl() },
      openWebDAVModal: () => {},
      openGDriveModal: () => {},
      confirmModal: async () => true,
      toast: () => {},
      runAdminSubRender: async (_t, _b, fn) => fn(),
      renderRemoteAccountsCardHTML: () => '',
      bindRemoteAccountsCard: () => {},
      renderCD2WatchCardHTML: () => '',
      bindCD2WatchCard: () => {},
      Promise,
      Array,
      JSON,
      encodeURIComponent,
    });
    const slice = extractAppJSSlice('  let sourcesRenderSeq = 0;', '  // --- Admin Libraries Tab ---');
    vm.runInContext(`${slice}\nthis.renderAdminSources = renderAdminSources;`, ctx);
    await ctx.renderAdminSources(body);
    return body.innerHTML;
  }

  const zhHtml = await renderSourcesInLocale('zh-CN');
  assert.match(zhHtml, /data-gd-proxy-badge="proxy">代理<\/span>/);
  assert.match(zhHtml, /data-gd-proxy-badge="direct">直连<\/span>/);

  const enHtml = await renderSourcesInLocale('en');
  assert.match(enHtml, /Google Drive Accounts \(Read-Only OAuth \/ rclone Token JSON\)/);
  assert.match(enHtml, /data-gd-proxy-badge="proxy">Proxy<\/span>/);
  assert.match(enHtml, /data-gd-proxy-badge="direct">Direct<\/span>/);
  assert.equal(CJK_RE.test(enHtml), false, `EN renderAdminSources leaked Chinese characters: ${enHtml.match(/[\u4e00-\u9fff]+/g)}`);
});

test('EN runtime rendering: renderAdminSettings and renderAdminUsers render zero Chinese UI text when locale is en', async () => {
  const MA = bootI18nRuntime('en');
  const noopEl = () => ({
    onclick: null,
    onchange: null,
    onsubmit: null,
    disabled: false,
    textContent: '',
    innerHTML: '',
    value: '',
    elements: {},
    querySelector: () => null,
    querySelectorAll: () => [],
  });
  const body = {
    innerHTML: '',
    isConnected: true,
    querySelector: () => null,
    querySelectorAll: () => [],
  };
  const ctx = vm.createContext({
    MA,
    state: {
      routeSeq: 1,
      adminTab: 'settings',
      auth: { userId: 'admin', isAdmin: true },
      taxonomies: { loaded: false },
      updateStatus: null,
      selfUpdateTracker: null,
    },
    navigator: { userAgent: 'Mozilla/5.0' },
    location: { pathname: '/admin', search: '?tab=settings', hash: '', origin: 'http://127.0.0.1:25600', protocol: 'http:', hostname: '127.0.0.1', port: '25600' },
    history: { replaceState() {} },
    requestAnimationFrame: () => {},
    document: { getElementById: () => noopEl(), querySelector: () => null, querySelectorAll: () => [] },
    esc: (s) => String(s == null ? '' : s)
      .replace(/&/g, '&amp;')
      .replace(/</g, '&lt;')
      .replace(/>/g, '&gt;')
      .replace(/"/g, '&quot;')
      .replace(/'/g, '&#39;'),
    fmtBytes: (n) => `${Number(n || 0)} B`,
    fmtMiB: (n) => `${Number(n || 0)} MiB`,
    fmtTime: (t) => String(t || '-'),
    bytesToMiBInput: (n, d) => String(n || d || 0),
    mibInputToBytes: (v) => Number(v || 0),
    providerLabel: (p) => String(p || ''),
    paintAdminUpdateBanner: () => {},
    runAdminSubRender: async (_t, _b, fn) => fn(),
    jumpToSection: () => {},
    bumpCoverVersion: () => {},
    schedulePoll: () => {},
    stopPolling: () => {},
    openModal: () => {},
    closeModal: () => {},
    confirmModal: async () => true,
    toast: () => {},
    renderAdminRetainedRecordsCardHTML: () => '',
    bindAdminRetainedRecordsCard: () => {},
    bindFeedbackTelemetryControls: () => {},
    api: async (url) => {
      if (url === '/admin/api/cache') return { entries: [], archiveIndexes: 12 };
      if (url === '/admin/api/settings') return { low_bandwidth_policy: 'off', listenPort: 25600, portEditable: true, allow_downstream_mount: 'false' };
      if (url.startsWith('/admin/api/diagnostics')) return { status: { verbose: false, eventsCount: 0, totalBytes: 0 }, events: [] };
      if (url === '/admin/api/update/status') return { currentVersion: 'v1.0.0', latestVersion: 'v1.0.0', hasUpdate: false, selfUpdateLayout: 'standalone' };
      if (url === '/admin/api/archive-passwords') return { groups: [], totalPasswords: 0, totalBindings: 0 };
      if (url === '/admin/api/feedback/status') return { bound: false, portalUrl: 'https://malpha.cc/feedback' };
      if (url === '/admin/api/users') {
        return [
          { id: 'admin', username: 'admin', role: 'admin', enabled: true, allLibraries: true, allowNsfw: true, showNsfw: false, createdAt: '2026-01-01', sessionCount: 1, apiKeyCount: 0 },
          { id: 'u2', username: 'alice', role: 'user', enabled: true, allLibraries: false, allowedLibraryIds: ['lib1'], mountableLibraryIds: ['lib1'], allowNsfw: false, showNsfw: false, createdAt: '2026-01-02', sessionCount: 0, apiKeyCount: 1 },
        ];
      }
      if (url === '/admin/api/libraries') return [{ id: 'lib1', name: 'Manga', providerType: 'local', enabled: true }];
      return {};
    },
    Promise,
    Array,
    Map,
    Set,
    Object,
    String,
    Number,
    Boolean,
    JSON,
    URLSearchParams,
    encodeURIComponent,
  });

  const stripShard = (name) => readShard(name)
    .replace(/^\/\/.*$/gm, '')
    .replace(/\(function\s*\(MA\)\s*\{[\s\S]*?\/\/\s*<\/shard-imports>/, '')
    .replace(/\/\/\s*<shard-exports>[\s\S]*$/, '');
  vm.runInContext(`${stripShard('45b-admin-cover-and-cache.js')}\n${stripShard('45-admin-settings-users.js')}\nthis.renderAdminSettings = renderAdminSettings;\nthis.renderAdminUsers = renderAdminUsers;`, ctx);

  await ctx.renderAdminSettings(body);
  assert.match(body.innerHTML, /Global Low-Bandwidth Policy/);
  assert.match(body.innerHTML, /Software Version &amp; Updates|Software Version & Updates/);
  assert.match(body.innerHTML, /Official Feedback Center/);
  assert.equal(CJK_RE.test(body.innerHTML), false, `EN renderAdminSettings leaked CJK: ${body.innerHTML.match(/[\u4e00-\u9fff]+/g)}`);

  const usersBody = {
    innerHTML: '',
    isConnected: true,
    querySelector: () => null,
    querySelectorAll: () => [],
  };
  await ctx.renderAdminUsers(usersBody);
  assert.match(usersBody.innerHTML, /Users &amp; Permissions \(2 accounts\)|Users & Permissions \(2 accounts\)/);
  assert.match(usersBody.innerHTML, /Primary Admin/);
  assert.match(usersBody.innerHTML, /Mountable: 1/);
  assert.equal(CJK_RE.test(usersBody.innerHTML), false, `EN renderAdminUsers leaked CJK: ${usersBody.innerHTML.match(/[\u4e00-\u9fff]+/g)}`);
});

test('GDrive OAuth postMessage callback never leaks Chinese backend data.message in EN mode while preserving full Chinese detail in zh-CN', async () => {
  // 1. EN mode: success with Chinese backend message -> clean English fallback (zero CJK)
  const hEnOk = createGDriveModalHarness({ locale: 'en' });
  let savedCount = 0;
  hEnOk.ctx.openGDriveModal(null, () => { savedCount += 1; });
  hEnOk.dispatchMessage({
    origin: 'http://127.0.0.1:25600',
    data: {
      type: 'mangaalpha-gdrive-oauth',
      ok: true,
      message: '已成功绑定 Google Drive 账号（reader@example.com）',
    },
  });
  assert.equal(savedCount, 1);
  assert.equal(hEnOk.toasts.length, 1);
  assert.equal(hEnOk.toasts[0].msg, 'Google Drive authorized');
  assert.equal(hEnOk.toasts[0].kind, 'ok');
  assert.equal(CJK_RE.test(hEnOk.toasts[0].msg), false);

  // 2. EN mode: failure with Chinese backend message -> clean English fallback (zero CJK)
  const hEnFail = createGDriveModalHarness({ locale: 'en' });
  hEnFail.ctx.openGDriveModal(null, () => {});
  hEnFail.dispatchMessage({
    origin: 'http://127.0.0.1:25600',
    data: {
      type: 'mangaalpha-gdrive-oauth',
      ok: false,
      message: '换取 Google Drive OAuth Token 失败，请核对回调地址与代理配置。',
    },
  });
  assert.equal(hEnFail.toasts.length, 1);
  assert.equal(hEnFail.toasts[0].msg, 'Google Drive authorization failed');
  assert.equal(hEnFail.toasts[0].kind, 'error');
  assert.equal(CJK_RE.test(hEnFail.toasts[0].msg), false);

  // 3. EN mode: failure with structured error code -> translates via error_codes.json
  const hEnCode = createGDriveModalHarness({ locale: 'en' });
  hEnCode.ctx.openGDriveModal(null, () => {});
  hEnCode.dispatchMessage({
    origin: 'http://127.0.0.1:25600',
    data: {
      type: 'mangaalpha-gdrive-oauth',
      ok: false,
      code: 'GDRIVE_TEST_FAILED',
      message: '后端中文提示',
    },
  });
  assert.equal(hEnCode.toasts.length, 1);
  assert.equal(hEnCode.toasts[0].msg, 'Google Drive connectivity test failed. Check credentials and network settings.');
  assert.equal(hEnCode.toasts[0].kind, 'error');
  assert.equal(CJK_RE.test(hEnCode.toasts[0].msg), false);

  // 4. zh-CN mode: preserves exact Chinese detail from backend callback
  const hZh = createGDriveModalHarness({ locale: 'zh-CN' });
  hZh.ctx.openGDriveModal(null, () => {});
  hZh.dispatchMessage({
    origin: 'http://127.0.0.1:25600',
    data: {
      type: 'mangaalpha-gdrive-oauth',
      ok: true,
      message: '已成功绑定 Google Drive 账号（reader@example.com）',
    },
  });
  assert.equal(hZh.toasts.length, 1);
  assert.equal(hZh.toasts[0].msg, '已成功绑定 Google Drive 账号（reader@example.com）');
});
