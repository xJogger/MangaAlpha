'use strict';

const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

const { ROOT_DIR, loadTypeScriptAPI } = require('./ui-bundle.cjs');

const READER_DIR = path.join(ROOT_DIR, 'web/reader');
const HOST_DIR = path.join(READER_DIR, 'host');
const APPLY_HOST_PATH = path.join(READER_DIR, 'apply-host.py');
const READER_DIST_ASSETS = path.join(ROOT_DIR, 'internal/httpserver/static/reader_dist/assets');

const CJK_RE = /[\u4e00-\u9fff]/;
const PLACEHOLDER_RE = /\{([a-zA-Z0-9_]+)\}/g;

function extractPlaceholders(str) {
  const out = new Set();
  for (const m of String(str).matchAll(PLACEHOLDER_RE)) {
    out.add(m[1]);
  }
  return Array.from(out).sort();
}

function listTsFiles(dir) {
  const results = [];
  for (const entry of fs.readdirSync(dir, { withFileTypes: true })) {
    const full = path.join(dir, entry.name);
    if (entry.isDirectory()) {
      results.push(...listTsFiles(full));
    } else if (entry.isFile() && /\.tsx?$/.test(entry.name) && !entry.name.endsWith('.d.ts')) {
      results.push(full);
    }
  }
  return results.sort();
}

function loadReaderEnDict(ts) {
  const enSrc = fs.readFileSync(path.join(HOST_DIR, 'ReaderHostI18nEn.ts'), 'utf8');
  const transpiled = ts.transpileModule(enSrc, {
    fileName: 'ReaderHostI18nEn.ts',
    compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2020 },
  }).outputText;
  const exportsObj = {};
  vm.runInNewContext(`(function(exports){ ${transpiled} })`, { exports: exportsObj })(exportsObj);
  assert.ok(
    exportsObj.READER_HOST_EN_DICT && typeof exportsObj.READER_HOST_EN_DICT === 'object',
    'ReaderHostI18nEn.ts must export READER_HOST_EN_DICT',
  );
  return exportsObj.READER_HOST_EN_DICT;
}

function loadExportedSourceKeys(ts) {
  const keys = new Set();

  const bubbleTypesSrc = fs.readFileSync(path.join(HOST_DIR, 'BubbleDetectorTypes.ts'), 'utf8');
  const bubbleTranspiled = ts.transpileModule(bubbleTypesSrc, {
    fileName: 'BubbleDetectorTypes.ts',
    compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2020 },
  }).outputText;
  const bubbleExports = {};
  vm.runInNewContext(`(function(exports){ ${bubbleTranspiled} })`, {
    exports: bubbleExports,
    Uint8Array,
    WebAssembly,
  })(bubbleExports);
  assert.equal(typeof bubbleExports.BUBBLE_HARDWARE_UNSUPPORTED_MESSAGE, 'string');
  keys.add(bubbleExports.BUBBLE_HARDWARE_UNSUPPORTED_MESSAGE);

  const filterTypesSrc = fs.readFileSync(path.join(HOST_DIR, 'ReaderFilterTypes.ts'), 'utf8');
  const filterTranspiled = ts.transpileModule(filterTypesSrc, {
    fileName: 'ReaderFilterTypes.ts',
    compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2020 },
  }).outputText;
  const filterExports = {};
  vm.runInNewContext(`(function(exports){ ${filterTranspiled} })`, {
    exports: filterExports,
    Float32Array,
    Math,
  })(filterExports);
  assert.ok(Array.isArray(filterExports.MANGA_FILTER_PRESET_LIST) && filterExports.MANGA_FILTER_PRESET_LIST.length > 0);
  for (const preset of filterExports.MANGA_FILTER_PRESET_LIST) {
    if (preset.label) keys.add(preset.label);
    if (preset.description) keys.add(preset.description);
  }

  return keys;
}

function collectStringLiteralsFromExpr(ts, expr, out) {
  if (!expr) return;
  if (ts.isStringLiteral(expr) || ts.isNoSubstitutionTemplateLiteral(expr)) {
    out.push(expr);
    return;
  }
  if (ts.isParenthesizedExpression(expr)) {
    collectStringLiteralsFromExpr(ts, expr.expression, out);
    return;
  }
  if (ts.isConditionalExpression(expr)) {
    collectStringLiteralsFromExpr(ts, expr.whenTrue, out);
    collectStringLiteralsFromExpr(ts, expr.whenFalse, out);
  }
}

function analyzeHostFile(ts, filePath) {
  const sourceText = fs.readFileSync(filePath, 'utf8');
  const scriptKind = filePath.endsWith('.tsx') ? ts.ScriptKind.TSX : ts.ScriptKind.TS;
  const sf = ts.createSourceFile(filePath, sourceText, ts.ScriptTarget.Latest, true, scriptKind);

  const translatedKeyNodes = new Set();
  const translatedKeys = [];
  const bareCjkViolations = [];

  const TRANSLATOR_NAMES = new Set(['rt', 'translateReaderHost', 'translateBridgeMessage']);

  function lineOf(node) {
    return sf.getLineAndCharacterOfPosition(node.getStart(sf)).line + 1;
  }

  // Pass 1: find all translator calls and <RtText> children.
  function collectTranslatorArgs(node) {
    if (ts.isCallExpression(node)) {
      const callee = node.expression;
      const calleeName = ts.isIdentifier(callee)
        ? callee.text
        : ts.isPropertyAccessExpression(callee)
          ? callee.name.text
          : '';
      if (TRANSLATOR_NAMES.has(calleeName) && node.arguments.length >= 1) {
        const literals = [];
        collectStringLiteralsFromExpr(ts, node.arguments[0], literals);
        for (const lit of literals) {
          translatedKeyNodes.add(lit);
          translatedKeys.push({ key: lit.text, line: lineOf(lit) });
        }
      }
    } else if (ts.isJsxElement(node)) {
      const tag = node.openingElement.tagName;
      if (ts.isIdentifier(tag) && tag.text === 'RtText') {
        for (const child of node.children) {
          if (ts.isJsxExpression(child) && child.expression) {
            const literals = [];
            collectStringLiteralsFromExpr(ts, child.expression, literals);
            for (const lit of literals) {
              translatedKeyNodes.add(lit);
              translatedKeys.push({ key: lit.text, line: lineOf(lit) });
            }
          }
        }
      }
    }
    ts.forEachChild(node, collectTranslatorArgs);
  }
  collectTranslatorArgs(sf);

  // Pass 2: detect any bare CJK strings or JSX text outside translator calls.
  function findBareCjk(node) {
    if (ts.isJsxText(node)) {
      const text = node.text.trim();
      if (text && CJK_RE.test(text)) {
        bareCjkViolations.push({ line: lineOf(node), kind: 'JsxText', snippet: text.slice(0, 80) });
      }
    } else if (ts.isStringLiteral(node) || ts.isNoSubstitutionTemplateLiteral(node)) {
      if (!translatedKeyNodes.has(node) && CJK_RE.test(node.text)) {
        bareCjkViolations.push({ line: lineOf(node), kind: 'StringLiteral', snippet: node.text.slice(0, 80) });
      }
    } else if (ts.isTemplateHead(node) || ts.isTemplateMiddle(node) || ts.isTemplateTail(node)) {
      if (CJK_RE.test(node.text)) {
        bareCjkViolations.push({ line: lineOf(node), kind: 'TemplateChunk', snippet: node.text.slice(0, 80) });
      }
    }
    ts.forEachChild(node, findBareCjk);
  }
  findBareCjk(sf);

  return { translatedKeys, bareCjkViolations };
}

test('all Web Reader host rt()/translateBridgeMessage()/<RtText> keys and exported constants exist in READER_HOST_EN_DICT with symmetric placeholders', () => {
  const ts = loadTypeScriptAPI();
  assert.ok(ts, 'TypeScript compiler API must be available');

  const enDict = loadReaderEnDict(ts);
  const allFiles = listTsFiles(HOST_DIR);
  const usedKeys = new Map();

  for (const filePath of allFiles) {
    const rel = path.relative(ROOT_DIR, filePath);
    if (rel === 'web/reader/host/ReaderHostI18nEn.ts') continue;
    const { translatedKeys } = analyzeHostFile(ts, filePath);
    for (const item of translatedKeys) {
      if (!usedKeys.has(item.key)) usedKeys.set(item.key, []);
      usedKeys.get(item.key).push(`${rel}:${item.line}`);
    }
  }

  for (const exportedKey of loadExportedSourceKeys(ts)) {
    if (!usedKeys.has(exportedKey)) usedKeys.set(exportedKey, ['exported-constant']);
  }

  assert.ok(usedKeys.size >= 100, `expected >= 100 reader host i18n keys, found ${usedKeys.size}`);

  const missing = [];
  const empty = [];
  const placeholderMismatch = [];
  const cjkInEn = [];

  for (const [key, locs] of usedKeys.entries()) {
    if (!Object.prototype.hasOwnProperty.call(enDict, key)) {
      missing.push(`${JSON.stringify(key)} (${locs[0]})`);
      continue;
    }
    const enVal = enDict[key];
    if (typeof enVal !== 'string' || !enVal.trim()) {
      empty.push(`${JSON.stringify(key)} (${locs[0]})`);
      continue;
    }
    if (CJK_RE.test(enVal)) {
      cjkInEn.push(`${JSON.stringify(key)} => ${JSON.stringify(enVal)}`);
    }
    const zhVars = extractPlaceholders(key);
    const enVars = extractPlaceholders(enVal);
    if (JSON.stringify(zhVars) !== JSON.stringify(enVars)) {
      placeholderMismatch.push(`${JSON.stringify(key)}: zh=${JSON.stringify(zhVars)} en=${JSON.stringify(enVars)}`);
    }
  }

  // Also check every entry in READER_HOST_EN_DICT itself for placeholder symmetry and non-empty EN text.
  for (const [key, enVal] of Object.entries(enDict)) {
    if (typeof enVal !== 'string' || !enVal.trim()) {
      empty.push(`dict-entry ${JSON.stringify(key)}`);
      continue;
    }
    if (CJK_RE.test(enVal)) {
      cjkInEn.push(`dict-entry ${JSON.stringify(key)} => ${JSON.stringify(enVal)}`);
    }
    const zhVars = extractPlaceholders(key);
    const enVars = extractPlaceholders(enVal);
    if (JSON.stringify(zhVars) !== JSON.stringify(enVars)) {
      placeholderMismatch.push(`dict-entry ${JSON.stringify(key)}: zh=${JSON.stringify(zhVars)} en=${JSON.stringify(enVars)}`);
    }
  }

  assert.deepEqual(missing, [], `Missing EN translations in ReaderHostI18nEn.ts:\n${missing.join('\n')}`);
  assert.deepEqual(empty, [], `Empty EN translations in ReaderHostI18nEn.ts:\n${empty.join('\n')}`);
  assert.deepEqual(cjkInEn, [], `Residual CJK inside EN values:\n${cjkInEn.join('\n')}`);
  assert.deepEqual(placeholderMismatch, [], `Placeholder mismatch in ReaderHostI18nEn.ts:\n${placeholderMismatch.join('\n')}`);
});

test('zero residual hardcoded Chinese UI strings exist outside rt()/translateBridgeMessage()/<RtText> in Web Reader host UI and bridge modules', () => {
  const ts = loadTypeScriptAPI();
  assert.ok(ts, 'TypeScript compiler API must be available');

  // Non-UI data/dictionary modules where CJK source strings are intentional constants or tag tables.
  const ALLOWED_NON_UI_DATA_FILES = new Set([
    'web/reader/host/ReaderHostI18n.ts',
    'web/reader/host/ReaderHostI18nEn.ts',
    'web/reader/host/BubbleDetectorTypes.ts',
    'web/reader/host/ReaderFilterTypes.ts',
    'web/reader/host/patches/MangaConstantsPatch.ts',
  ]);

  const allFiles = listTsFiles(HOST_DIR);
  const violations = [];

  for (const filePath of allFiles) {
    const rel = path.relative(ROOT_DIR, filePath);
    if (ALLOWED_NON_UI_DATA_FILES.has(rel)) continue;
    const { bareCjkViolations } = analyzeHostFile(ts, filePath);
    for (const v of bareCjkViolations) {
      violations.push(`${rel}:${v.line} [${v.kind}] ${JSON.stringify(v.snippet)}`);
    }
  }

  assert.deepEqual(
    violations,
    [],
    `Found unwrapped hardcoded Chinese UI strings in Web Reader host files:\n${violations.join('\n')}`,
  );
});

test('apply-host.py stays <= 450 lines, copies useReaderHostI18n.ts, forbids AppStorage.local on fk115_ui_lang, and forbids binary lang === "en" branches', () => {
  const applyHostSrc = fs.readFileSync(APPLY_HOST_PATH, 'utf8');
  const applyHostLines = applyHostSrc.replace(/\r\n/g, '\n').trimEnd().split('\n').length;
  assert.ok(applyHostLines <= 450, `apply-host.py must stay <= 450 lines, got ${applyHostLines}`);
  assert.match(applyHostSrc, /"ReaderHostI18n\.ts"/);
  assert.match(applyHostSrc, /"ReaderHostI18nEn\.ts"/);
  assert.match(applyHostSrc, /"useReaderHostI18n\.ts"/);

  // Neither apply-host.py nor any host TS/TSX file may touch fk115_ui_lang via AppStorage.local,
  // and host files must use READER_LOCALE_REGISTRY instead of binary `lang === 'en'` hardcoding.
  const filesToInspect = [APPLY_HOST_PATH, ...listTsFiles(HOST_DIR), path.join(HOST_DIR, 'reader-theme.js')];
  const binaryBranchViolations = [];
  const appStorageViolations = [];

  for (const filePath of filesToInspect) {
    const rel = path.relative(ROOT_DIR, filePath);
    const raw = fs.readFileSync(filePath, 'utf8');
    const stripped = raw
      .replace(/\/\*[\s\S]*?\*\//g, '')
      .replace(/\/\/[^\n]*/g, '');
    if (/AppStorage\.local[\s\S]{0,80}(?:fk115_ui_lang|UI_LANG_STORAGE_KEY)/.test(stripped)) {
      appStorageViolations.push(rel);
    }
    if (/\b(?:lang|uiLang|activeUiLang|locale)\s*===?\s*['"]en['"]/.test(stripped)) {
      binaryBranchViolations.push(rel);
    }
  }

  assert.deepEqual(appStorageViolations, [], `AppStorage.local must NEVER touch fk115_ui_lang: ${appStorageViolations.join(', ')}`);
  assert.deepEqual(binaryBranchViolations, [], `Registry-driven i18n forbids binary lang === 'en' branches: ${binaryBranchViolations.join(', ')}`);
});

test('useReaderHostI18n.ts subscribes reactively to subscribeReaderUiLang and delegates to rt()', () => {
  const hookSrc = fs.readFileSync(path.join(HOST_DIR, 'useReaderHostI18n.ts'), 'utf8');
  assert.match(hookSrc, /useSyncExternalStore\s*\(\s*subscribeReaderUiLang\s*,\s*resolveReaderUiLang\s*\)/);
  assert.match(hookSrc, /translateReaderHost\s*\(\s*key\s*,\s*vars\s*,\s*lang\s*\)/);
});

const builtCatalogSkip = fs.existsSync(READER_DIST_ASSETS) ? false : 'requires bash scripts/build-reader.sh';

test('built reader en and zh-Hans Lingui catalogs include all custom host msgids with zero missing translations', { skip: builtCatalogSkip }, () => {
  const files = fs.readdirSync(READER_DIST_ASSETS);
  const pickLinguiCatalog = (pattern) => {
    const candidates = files
      .filter((f) => pattern.test(f))
      .map((f) => ({ name: f, size: fs.statSync(path.join(READER_DIST_ASSETS, f)).size }))
      .sort((a, b) => b.size - a.size);
    return candidates.find((c) => c.size >= 10_000)?.name;
  };
  const enFile = pickLinguiCatalog(/^en-[^.]+\.js$/);
  const zhFile = pickLinguiCatalog(/^zh-Hans-[^.]+\.js$/);
  assert.ok(enFile, 'built reader_dist/assets must contain en-*.js Lingui catalog (>= 10 KB)');
  assert.ok(zhFile, 'built reader_dist/assets must contain zh-Hans-*.js Lingui catalog (>= 10 KB)');

  const enContent = fs.readFileSync(path.join(READER_DIST_ASSETS, enFile), 'utf8');
  const zhContent = fs.readFileSync(path.join(READER_DIST_ASSETS, zhFile), 'utf8');

  for (const expectedEn of [
    'Bubble',
    'Magnify bubble',
    'Crop borders',
    'Show a preview when switching reading modes',
    'Show a preview when switching tap zone layouts',
    'Works only over HTTPS or when accessing locally.',
    'Read in fullscreen',
  ]) {
    assert.ok(enContent.includes(expectedEn), `en catalog (${enFile}) missing ${JSON.stringify(expectedEn)}`);
  }

  for (const expectedZh of [
    '气泡',
    '气泡放大',
    '自动裁切白边',
    '切换阅读模式时显示预览',
    '切换触控区域时显示预览',
    '仅在 HTTPS 或本地访问环境下生效',
    '全屏阅读',
  ]) {
    assert.ok(zhContent.includes(expectedZh), `zh-Hans catalog (${zhFile}) missing ${JSON.stringify(expectedZh)}`);
  }
});

test('translateReaderApiError and komgaResponse localize reader API error codes in EN, support pluggable 3rd locales, and pass through Chinese in zh-CN', async () => {
  const ts = loadTypeScriptAPI();
  assert.ok(ts, 'TypeScript compiler API must be available');

  const errorCatalog = JSON.parse(
    fs.readFileSync(path.join(ROOT_DIR, 'tests/contracts/error_codes/error_codes.json'), 'utf8'),
  );
  const catalogByCode = new Map(errorCatalog.active.map((item) => [item.code, item]));

  const transpile = (fileName) => {
    const src = fs.readFileSync(path.join(HOST_DIR, fileName), 'utf8');
    return ts.transpileModule(src, {
      fileName,
      compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2020 },
    }).outputText;
  };

  let storedLang = 'en';
  let mockResp = null;
  const sandbox = {
    window: {
      location: { pathname: '/reader/series/s1/book/b1', search: '', origin: 'http://127.0.0.1:25600', assign() {} },
      addEventListener() {},
      removeEventListener() {},
    },
    document: { documentElement: { lang: 'en', dataset: {} } },
    Headers,
    URL,
    fetch: async () => mockResp,
    exports: {},
  };
  const ctx = vm.createContext(sandbox);

  const enExports = {};
  vm.runInContext(`(function(exports){ ${transpile('ReaderHostI18nEn.ts')} })`, ctx)(enExports);
  assert.ok(
    enExports.READER_HOST_EN_ERROR_CODES && typeof enExports.READER_HOST_EN_ERROR_CODES === 'object',
    'ReaderHostI18nEn.ts must export READER_HOST_EN_ERROR_CODES',
  );

  // Verify zero CJK / empty entries and catalog parity for every shared code in READER_HOST_EN_ERROR_CODES.
  for (const [code, msg] of Object.entries(enExports.READER_HOST_EN_ERROR_CODES)) {
    assert.equal(typeof msg, 'string', `non-string error message for ${code}`);
    assert.ok(msg.trim().length > 0, `empty error message for ${code}`);
    assert.equal(CJK_RE.test(msg), false, `residual CJK in READER_HOST_EN_ERROR_CODES[${code}]: ${msg}`);
    if (catalogByCode.has(code)) {
      assert.equal(
        msg,
        catalogByCode.get(code).messages.en,
        `READER_HOST_EN_ERROR_CODES[${code}] drifted from error_codes.json`,
      );
    }
  }

  const i18nExports = {};
  vm.runInContext(`(function(exports, require){ ${transpile('ReaderHostI18n.ts')} })`, ctx)(
    i18nExports,
    (spec) => {
      if (spec === './ReaderHostI18nEn.ts') return enExports;
      if (spec === './ReaderProgressAndStorageSync.ts') {
        return {
          UI_LANG_STORAGE_KEY: 'fk115_ui_lang',
          RawLocalStorage: {
            get: () => storedLang,
            set: (_k, v) => { storedLang = v; return true; },
          },
        };
      }
      throw new Error(`unexpected require: ${spec}`);
    },
  );

  const policyExports = {};
  vm.runInContext(`(function(exports, require){ ${transpile('ReaderPageUrlPolicy.ts')} })`, ctx)(
    policyExports,
    (spec) => {
      if (spec === './ReaderHostI18n.ts') return i18nExports;
      throw new Error(`unexpected require: ${spec}`);
    },
  );

  // 1. Direct translateReaderApiError coverage in EN
  storedLang = 'en';
  const enCases = [
    ['ARCHIVE_PASSWORD_INVALID', '解压密码不正确，请重新输入。', 422, catalogByCode.get('ARCHIVE_PASSWORD_INVALID').messages.en],
    ['ARCHIVE_PASSWORD_REQUIRED', '此压缩包已加密，请输入解压密码。', 422, catalogByCode.get('ARCHIVE_PASSWORD_REQUIRED').messages.en],
    ['TOO_MANY_REQUESTS', '远端解压密码验证过于频繁，请稍后再试。', 429, catalogByCode.get('TOO_MANY_REQUESTS').messages.en],
    ['VIRTUAL_UNLOCK_UNSUPPORTED', '该远端挂载源不支持代理校验归档密码。', 400, catalogByCode.get('VIRTUAL_UNLOCK_UNSUPPORTED').messages.en],
    ['NOT_FOUND', '未找到对应漫画卷', 404, catalogByCode.get('NOT_FOUND').messages.en],
    ['FORBIDDEN', '无权访问该书库', 403, catalogByCode.get('FORBIDDEN').messages.en],
    ['REMOTE_MOUNT_DISABLED', '该服务器未开启允许下级挂载', 403, catalogByCode.get('REMOTE_MOUNT_DISABLED').messages.en],
    ['UNLISTED_READER_ERR', '未登记的后端中文提示', 502, 'HTTP 502'],
    ['UNLISTED_READER_ERR', '保存省流模式失败', 500, 'Failed to save low-bandwidth setting'],
  ];
  for (const [code, rawMsg, status, expected] of enCases) {
    const got = i18nExports.translateReaderApiError(code, rawMsg, status);
    assert.equal(got, expected, `EN translateReaderApiError(${code}) mismatch`);
    assert.equal(CJK_RE.test(got), false, `EN translateReaderApiError(${code}) leaked CJK: ${got}`);
  }

  // 2. zh-CN passthrough preserves tailored backend Chinese messages verbatim
  storedLang = 'zh-CN';
  assert.equal(
    i18nExports.translateReaderApiError('ARCHIVE_PASSWORD_INVALID', '解压密码不正确，请重新输入。', 422),
    '解压密码不正确，请重新输入。',
  );
  assert.equal(
    i18nExports.translateReaderApiError('TOO_MANY_REQUESTS', '远端解压密码验证过于频繁，请稍后再试。', 429),
    '远端解压密码验证过于频繁，请稍后再试。',
  );
  assert.equal(i18nExports.translateReaderApiError('NOT_FOUND', '', 404), 'HTTP 404');

  // 3. Pluggable 3rd locale (zh-TW) uses its registered errorCodes (zero hardcoded binary branch)
  i18nExports.registerReaderLocale({
    code: 'zh-TW',
    autonym: '繁體中文',
    suwayomiCatalogCode: 'zh-Hant',
    fallbackCode: 'zh-CN',
    isSourceLocale: false,
    getDict: () => ({}),
    errorCodes: { ARCHIVE_PASSWORD_INVALID: '壓縮包密碼不正確，請重新輸入。' },
  });
  storedLang = 'zh-TW';
  assert.equal(
    i18nExports.translateReaderApiError('ARCHIVE_PASSWORD_INVALID', '解压密码不正确，请重新输入。', 422),
    '壓縮包密碼不正確，請重新輸入。',
  );

  // 4. End-to-end komgaResponse() preserves err.code / err.status / err.fileDownloadUrl while translating err.message
  storedLang = 'en';
  mockResp = {
    ok: false,
    status: 422,
    headers: new Headers(),
    json: async () => ({
      code: 'ARCHIVE_PASSWORD_INVALID',
      message: '解压密码不正确，请重新输入。',
      fileDownloadUrl: '/api/v1/books/b1/file',
    }),
  };
  await assert.rejects(
    () => policyExports.komgaResponse('/admin/api/books/b1/unlock', { method: 'POST', body: '{}' }),
    (err) => {
      assert.equal(err.code, 'ARCHIVE_PASSWORD_INVALID');
      assert.equal(err.status, 422);
      assert.equal(err.fileDownloadUrl, '/api/v1/books/b1/file');
      assert.equal(err.message, catalogByCode.get('ARCHIVE_PASSWORD_INVALID').messages.en);
      assert.equal(CJK_RE.test(err.message), false);
      return true;
    },
  );
});
