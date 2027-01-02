#!/usr/bin/env node
'use strict';

const fs = require('node:fs');
const os = require('node:os');
const path = require('node:path');
const vm = require('node:vm');
const { execFileSync, spawnSync } = require('node:child_process');

const ROOT_DIR = path.resolve(__dirname, '..');
const UI_DIR = path.join(ROOT_DIR, 'internal/httpserver/static/ui');
const UI_SRC_DIR = path.join(UI_DIR, 'src');
const UI_CSS_DIR = path.join(UI_DIR, 'css');
const LEGACY_APP_JS = path.join(UI_DIR, 'app.js');
const TSCONFIG_UI_PATH = path.join(ROOT_DIR, 'tsconfig.ui.json');
const UI_GLOBALS_DTS_PATH = path.join(ROOT_DIR, 'scripts/types/ui-globals.d.ts');
const READER_RETURN_JS_PATH = path.join(ROOT_DIR, 'android/app/src/main/assets/reader-return.js');
const MAX_MODULE_LINES = 3500;

// Decision 1A high-SNR cross-shard TypeScript diagnostic allow/block lists.
const EXEMPT_TSC_CODES = new Set([
  'TS2339', // Weakly-typed DOM element properties (HTMLElement.value/checked/disabled/...)
]);

const BLOCKED_TSC_CODES = new Set([
  // Cross-shard undefined / misspelled functions & variables, or beyond-ES2020 global APIs
  'TS2304',
  'TS2552',
  'TS2307',
  // Duplicate declarations across concatenated shards
  'TS2451',
  'TS2300',
  'TS2393',
  // Non-callable invocations
  'TS2349',
  // Argument count / option property / state object shape contract mismatches
  'TS2554',
  'TS2555',
  'TS2561',
  'TS2353',
  'TS2739',
  'TS2740',
  'TS2741',
]);

// Monotonic per-shard strict type ratchet: shards listed here must maintain
// zero TS2345 (argument type mismatch) and TS2322 (assignment type mismatch).
const STRICT_TYPED_SHARDS = new Set([
  '00-core.js',
  '01-i18n-dict-admin-en.js',
  '01-i18n-dict-en.js',
  '01b-i18n-dict-virtual-chapters-en.js',
  '02-i18n-runtime.js',
  '03-android-download-bridge.js',
  '26-virtual-chapters.js',
  '30c-library-cover-reextract.js',
  '31-admin-remote-mounts.js',
  '40b-admin-extmeta-bilingual.js',
  '45b-admin-cover-and-cache.js',
  '52-page-favorites.js',
  '90-cover-loader-and-init.js',
]);

const STRICT_SHARD_EXTRA_TSC_CODES = new Set([
  'TS2345',
  'TS2322',
]);

function isBlockedTscCode(code) {
  if (!code || EXEMPT_TSC_CODES.has(code)) return false;
  if (/^TS1\d{3}$/.test(code)) return true; // All syntax errors
  if (/^TS[56]\d{3}$/.test(code)) return true; // tsconfig / compiler configuration errors
  return BLOCKED_TSC_CODES.has(code);
}

function isBlockedTscCodeForModule(code, moduleName) {
  if (isBlockedTscCode(code)) return true;
  if (moduleName && STRICT_TYPED_SHARDS.has(moduleName) && STRICT_SHARD_EXTRA_TSC_CODES.has(code)) {
    return true;
  }
  return false;
}

function compareLex(a, b) {
  if (a < b) return -1;
  if (a > b) return 1;
  return 0;
}

function toPosixPath(p) {
  return String(p || '').split(path.sep).join('/');
}

function formatDisplayPath(filePath, { rootDir = ROOT_DIR, fallbackPrefix = '' } = {}) {
  const abs = path.resolve(filePath);
  const rel = path.relative(rootDir, abs);
  if (rel && !rel.startsWith('..') && !path.isAbsolute(rel)) {
    return toPosixPath(rel);
  }
  const base = path.basename(abs);
  return fallbackPrefix ? `${fallbackPrefix}/${base}` : base;
}

function listAppJSModules(srcDir = UI_SRC_DIR) {
  if (!fs.existsSync(srcDir)) return [];
  return fs
    .readdirSync(srcDir, { withFileTypes: true })
    .filter((entry) => entry.isFile() && entry.name.endsWith('.js'))
    .map((entry) => entry.name)
    .sort(compareLex);
}

function readAppJSSource({ srcDir = UI_SRC_DIR, legacyPath = LEGACY_APP_JS } = {}) {
  const modules = listAppJSModules(srcDir);
  if (modules.length > 0) {
    return modules
      .map((name) => fs.readFileSync(path.join(srcDir, name), 'utf8'))
      .join('\n');
  }
  return fs.readFileSync(legacyPath, 'utf8');
}

function listAppCSSModules(cssDir = UI_CSS_DIR) {
  if (!fs.existsSync(cssDir)) return [];
  return fs
    .readdirSync(cssDir, { withFileTypes: true })
    .filter((entry) => entry.isFile() && entry.name.endsWith('.css'))
    .map((entry) => entry.name)
    .sort(compareLex);
}

function readAppCSSSource({ basePath = path.join(UI_DIR, 'app.css'), cssDir = UI_CSS_DIR } = {}) {
  const parts = [fs.readFileSync(basePath, 'utf8')];
  for (const name of listAppCSSModules(cssDir)) {
    parts.push(fs.readFileSync(path.join(cssDir, name), 'utf8'));
  }
  return parts.join('\n');
}

function createHtmlHelpers(escFn) {
  const esc = typeof escFn === 'function'
    ? escFn
    : (val) => (val == null ? '' : String(val)
      .replace(/&/g, '&amp;')
      .replace(/</g, '&lt;')
      .replace(/>/g, '&gt;')
      .replace(/"/g, '&quot;')
      .replace(/'/g, '&#39;'));
  const sym = Symbol('MA.rawHtml');
  const rawHtml = (trustedStr) => {
    const value = String(trustedStr == null ? '' : trustedStr);
    return { [sym]: true, value, toString() { return value; } };
  };
  const renderVal = (val) => {
    if (val == null || val === false) return '';
    if (typeof val === 'object' && val[sym] === true) return val.value;
    if (Array.isArray(val)) return val.map(renderVal).join('');
    return esc(val);
  };
  const html = (strings, ...values) => {
    let out = strings[0] || '';
    for (let i = 0; i < values.length; i += 1) {
      out += renderVal(values[i]) + (strings[i + 1] || '');
    }
    return out;
  };
  return { html, rawHtml };
}

function stripShardSeamsForSlice(slice) {
  // Remove self-contained IIFE boundary seams that occur when a unit test extracts
  // a slice spanning adjacent shards. Production bundles never call this helper.
  let out = String(slice || '');
  out = out.replace(/[ \t]*\/\/ <shard-exports>[\s\S]*?\/\/ <\/shard-imports>[ \t]*\n?/g, '\n');
  out = out.replace(/[ \t]*\/\/ <shard-exports>[\s\S]*$/g, '');
  out = out.replace(/^[\s\S]*?\/\/ <\/shard-imports>[ \t]*\n?/g, '');
  return out;
}

function extractAppJSSlice(startMarker, endMarker, source) {
  const src = typeof source === 'string' ? source : readAppJSSource();
  const start = src.indexOf(startMarker);
  if (start < 0) throw new Error(`missing start marker: ${startMarker}`);
  const end = endMarker ? src.indexOf(endMarker, start + startMarker.length) : src.length;
  if (end < 0) throw new Error(`missing end marker: ${endMarker}`);
  return stripShardSeamsForSlice(src.slice(start, end));
}

function countLines(text) {
  if (!text) return 0;
  const normalized = text.replace(/\r\n/g, '\n');
  return normalized.endsWith('\n')
    ? normalized.slice(0, -1).split('\n').length
    : normalized.split('\n').length;
}

function concatAppJSWithLineMap({ srcDir = UI_SRC_DIR } = {}) {
  const modules = listAppJSModules(srcDir);
  if (modules.length === 0) {
    throw new Error(`No UI source modules found in ${srcDir}`);
  }
  const stats = [];
  const lineMap = [];
  const parts = [];
  let cursor = 1;
  for (const name of modules) {
    const filePath = path.join(srcDir, name);
    const raw = fs.readFileSync(filePath, 'utf8');
    const normalized = raw.replace(/\r\n/g, '\n');
    const lines = countLines(normalized);
    const slotCount = normalized.split('\n').length;
    const startLine = cursor;
    const endLine = cursor + slotCount - 1;
    stats.push({ name, filePath, raw: normalized, lines, bytes: Buffer.byteLength(raw, 'utf8') });
    lineMap.push({ name, filePath, startLine, endLine, lines });
    parts.push(normalized);
    cursor = endLine + 1;
  }
  const combined = parts.join('\n');
  return {
    modules: stats,
    lineMap,
    combined,
    totalLines: countLines(combined),
    totalBytes: Buffer.byteLength(combined, 'utf8'),
  };
}

function mapConcatLineToModule(lineMap, concatLine, { rootDir = ROOT_DIR } = {}) {
  for (const entry of lineMap) {
    if (concatLine >= entry.startLine && concatLine <= entry.endLine) {
      const relLine = concatLine - entry.startLine + 1;
      const displayPath = formatDisplayPath(entry.filePath, {
        rootDir,
        fallbackPrefix: 'src',
      });
      return {
        name: entry.name,
        filePath: entry.filePath,
        displayPath,
        line: relLine,
      };
    }
  }
  return {
    name: 'app.concat.js',
    filePath: 'app.concat.js',
    displayPath: 'app.concat.js',
    line: concatLine,
  };
}

function checkAppJSBundle({
  srcDir = UI_SRC_DIR,
  legacyPath = LEGACY_APP_JS,
  maxLines = MAX_MODULE_LINES,
} = {}) {
  const modules = listAppJSModules(srcDir);
  if (modules.length === 0) {
    throw new Error(`No UI source modules found in ${srcDir}`);
  }
  if (legacyPath && fs.existsSync(legacyPath)) {
    throw new Error(`Legacy monolithic file still exists: ${legacyPath}`);
  }
  const bundle = concatAppJSWithLineMap({ srcDir });
  for (const mod of bundle.modules) {
    if (mod.lines > maxLines) {
      throw new Error(`UI module ${mod.name} has ${mod.lines} lines (limit: ${maxLines})`);
    }
    try {
      new vm.Script(mod.raw, { filename: mod.name });
    } catch (err) {
      throw new Error(`UI module ${mod.name} is not standalone valid JS: ${err.message}`);
    }
  }
  new vm.Script(bundle.combined, { filename: 'app.js' });
  return {
    modules: bundle.modules.map(({ name, lines, bytes }) => ({ name, lines, bytes })),
    lineMap: bundle.lineMap,
    totalLines: bundle.totalLines,
    totalBytes: bundle.totalBytes,
  };
}

function isUsableFile(filePath) {
  if (!filePath) return false;
  try {
    const st = fs.statSync(filePath);
    if (!st.isFile()) return false;
    if (process.platform !== 'win32') {
      fs.accessSync(filePath, fs.constants.X_OK);
    }
    return true;
  } catch (_) {
    return false;
  }
}

function resolveTypescriptEntry(tscBin) {
  if (!tscBin) return null;
  const candidates = [];
  const binDir = path.dirname(tscBin);
  candidates.push(path.resolve(binDir, '..', 'typescript', 'lib', 'typescript.js'));
  try {
    const realTsc = fs.realpathSync(tscBin);
    const realDir = path.dirname(realTsc);
    candidates.push(path.resolve(realDir, '..', 'lib', 'typescript.js'));
    candidates.push(path.resolve(realDir, '..', 'typescript', 'lib', 'typescript.js'));
    try {
      candidates.push(require.resolve('typescript', { paths: [binDir, realDir] }));
    } catch (_) {}
  } catch (_) {}
  for (const candidate of candidates) {
    if (candidate && fs.existsSync(candidate)) {
      try {
        if (fs.statSync(candidate).isFile()) return candidate;
      } catch (_) {}
    }
  }
  return null;
}

function findTscInWorkDirRoot(cacheDir, sourceLabel) {
  if (!cacheDir || !fs.existsSync(cacheDir)) return null;
  const dirsToScan = [];
  const seenDirs = new Set();
  const enqueueDir = (dir, label) => {
    let real;
    try {
      real = fs.realpathSync(dir);
    } catch (_) {
      return;
    }
    if (seenDirs.has(real)) return;
    seenDirs.add(real);
    dirsToScan.push({ dir: real, label });
  };

  enqueueDir(cacheDir, sourceLabel);

  // If the cache directory contains symlinks (e.g., shared tarball symlinks in
  // isolated job worktrees), also inspect their real parent cache directory.
  try {
    for (const entry of fs.readdirSync(cacheDir, { withFileTypes: true })) {
      if (!entry.isSymbolicLink()) continue;
      const full = path.join(cacheDir, entry.name);
      try {
        const target = fs.realpathSync(full);
        enqueueDir(path.dirname(target), `${sourceLabel}(symlink-cache)`);
      } catch (_) {}
    }
  } catch (_) {}

  const binNames = process.platform === 'win32' ? ['tsc.cmd', 'tsc'] : ['tsc'];
  for (const { dir, label } of dirsToScan) {
    let entries = [];
    try {
      entries = fs.readdirSync(dir, { withFileTypes: true });
    } catch (_) {
      continue;
    }
    const workDirs = [];
    for (const entry of entries) {
      if (!entry.name.startsWith('work-')) continue;
      const full = path.join(dir, entry.name);
      try {
        const st = fs.statSync(full);
        if (!st.isDirectory()) continue;
        workDirs.push({ name: entry.name, full, mtimeMs: st.mtimeMs });
      } catch (_) {}
    }
    workDirs.sort((a, b) => (b.mtimeMs - a.mtimeMs) || compareLex(b.name, a.name));
    for (const wd of workDirs) {
      for (const binName of binNames) {
        const candidate = path.join(wd.full, 'node_modules', '.bin', binName);
        if (isUsableFile(candidate)) {
          return {
            tscBin: candidate,
            typescriptEntry: resolveTypescriptEntry(candidate),
            source: label,
          };
        }
      }
    }
  }
  return null;
}

function discoverTscBinary({ rootDir = ROOT_DIR, env = process.env } = {}) {
  // 1. Explicit env override
  if (env && typeof env.FK115_TSC_BIN === 'string' && env.FK115_TSC_BIN.trim() !== '') {
    const explicit = path.resolve(env.FK115_TSC_BIN.trim());
    if (isUsableFile(explicit)) {
      return {
        tscBin: explicit,
        typescriptEntry: resolveTypescriptEntry(explicit),
        source: 'env:FK115_TSC_BIN',
      };
    }
    return null;
  }

  // 2. Local repo .cache/suwayomi-webui/work-*/node_modules/.bin/tsc (and symlinked shared cache)
  const localHit = findTscInWorkDirRoot(
    path.join(rootDir, '.cache', 'suwayomi-webui'),
    'repo-cache',
  );
  if (localHit) return localHit;

  // 3. FK115_READER_CACHE_DIR/work-*/node_modules/.bin/tsc
  if (env && typeof env.FK115_READER_CACHE_DIR === 'string' && env.FK115_READER_CACHE_DIR.trim() !== '') {
    const envCacheHit = findTscInWorkDirRoot(
      path.resolve(env.FK115_READER_CACHE_DIR.trim()),
      'env:FK115_READER_CACHE_DIR',
    );
    if (envCacheHit) return envCacheHit;
  }

  // 4. Git worktree common repo root .cache/suwayomi-webui/work-*/node_modules/.bin/tsc
  try {
    const commonDirRaw = execFileSync(
      'git',
      ['-C', rootDir, 'rev-parse', '--git-common-dir'],
      { encoding: 'utf8', stdio: ['ignore', 'pipe', 'ignore'] },
    ).trim();
    if (commonDirRaw) {
      const commonDirAbs = path.resolve(rootDir, commonDirRaw);
      const mainRepoRoot = path.dirname(commonDirAbs);
      if (path.resolve(mainRepoRoot) !== path.resolve(rootDir)) {
        const worktreeHit = findTscInWorkDirRoot(
          path.join(mainRepoRoot, '.cache', 'suwayomi-webui'),
          'git-common-dir-cache',
        );
        if (worktreeHit) return worktreeHit;
      }
    }
  } catch (_) {}

  // 5. Fallback to PATH
  const pathEnv = env && typeof env.PATH === 'string' ? env.PATH : '';
  const binNames = process.platform === 'win32' ? ['tsc.cmd', 'tsc'] : ['tsc'];
  for (const dir of pathEnv.split(path.delimiter).filter(Boolean)) {
    for (const binName of binNames) {
      const candidate = path.join(dir, binName);
      if (isUsableFile(candidate)) {
        return {
          tscBin: candidate,
          typescriptEntry: resolveTypescriptEntry(candidate),
          source: 'PATH',
        };
      }
    }
  }

  return null;
}

function loadTypeScriptAPI({ tscInfo = null, tscBin = null, rootDir = ROOT_DIR, env = process.env } = {}) {
  const resolved = tscInfo || (tscBin
    ? { tscBin, typescriptEntry: resolveTypescriptEntry(tscBin) }
    : discoverTscBinary({ rootDir, env }));
  if (!resolved || !resolved.typescriptEntry) return null;
  return require(resolved.typescriptEntry);
}

function parseTscOutput(output) {
  const diagnostics = [];
  const fileDiagRe = /^(.+?)\((\d+),(\d+)\):\s+(error|warning)\s+(TS\d+):\s+(.*)$/;
  const globalDiagRe = /^(error|warning)\s+(TS\d+):\s+(.*)$/;
  for (const rawLine of String(output || '').split(/\r?\n/)) {
    if (!rawLine) continue;
    const fm = fileDiagRe.exec(rawLine);
    if (fm) {
      diagnostics.push({
        file: fm[1],
        line: Number(fm[2]),
        column: Number(fm[3]),
        severity: fm[4],
        code: fm[5],
        message: fm[6],
        details: [],
      });
      continue;
    }
    const gm = globalDiagRe.exec(rawLine);
    if (gm) {
      diagnostics.push({
        file: '',
        line: 0,
        column: 0,
        severity: gm[1],
        code: gm[2],
        message: gm[3],
        details: [],
      });
      continue;
    }
    if (/^\s+/.test(rawLine) && diagnostics.length > 0) {
      diagnostics[diagnostics.length - 1].details.push(rawLine.trim());
    }
  }
  return diagnostics;
}

function checkAppJSTypeScript({
  srcDir = UI_SRC_DIR,
  tsconfigPath = TSCONFIG_UI_PATH,
  globalsDtsPath = UI_GLOBALS_DTS_PATH,
  tscBin = undefined,
  tscInfo = undefined,
  skipDiscovery = false,
  rootDir = ROOT_DIR,
  env = process.env,
} = {}) {
  let resolvedInfo = tscInfo || null;
  if (!resolvedInfo && tscBin) {
    resolvedInfo = {
      tscBin: path.resolve(tscBin),
      typescriptEntry: resolveTypescriptEntry(tscBin),
      source: 'explicit',
    };
  }
  if (!resolvedInfo && !skipDiscovery && tscBin !== null) {
    resolvedInfo = discoverTscBinary({ rootDir, env });
  }
  if (!resolvedInfo) {
    return {
      skipped: true,
      reason: 'tsc not found',
      tscBin: null,
      source: null,
      errors: [],
      exemptCount: 0,
      ignoredCount: 0,
      totalDiagnostics: 0,
      ignored: [],
    };
  }

  const bundle = concatAppJSWithLineMap({ srcDir });
  const tmpDir = fs.mkdtempSync(path.join(os.tmpdir(), 'ma-ui-tsc-'));
  try {
    const concatPath = path.join(tmpDir, 'app.concat.js');
    const tempTsconfigPath = path.join(tmpDir, 'tsconfig.json');
    fs.writeFileSync(concatPath, bundle.combined, 'utf8');

    const files = ['./app.concat.js'];
    if (globalsDtsPath && fs.existsSync(globalsDtsPath)) {
      files.push(path.resolve(globalsDtsPath));
    }
    const tempConfig = {
      extends: path.resolve(tsconfigPath),
      files,
      include: [],
      exclude: [],
    };
    fs.writeFileSync(tempTsconfigPath, JSON.stringify(tempConfig, null, 2) + '\n', 'utf8');

    const run = spawnSync(
      resolvedInfo.tscBin,
      ['-p', tempTsconfigPath, '--pretty', 'false'],
      {
        cwd: tmpDir,
        encoding: 'utf8',
        maxBuffer: 32 * 1024 * 1024,
      },
    );
    if (run.error) {
      throw new Error(`Failed to execute tsc (${resolvedInfo.tscBin}): ${run.error.message}`);
    }
    const rawOutput = `${run.stdout || ''}\n${run.stderr || ''}`.trim();
    const parsed = parseTscOutput(rawOutput);
    if (run.status !== 0 && parsed.length === 0) {
      throw new Error(`tsc exited with status ${run.status} and produced no parseable diagnostics:\n${rawOutput}`);
    }

    const absConcatPath = path.resolve(concatPath);
    const errors = [];
    const ignored = [];
    let exemptCount = 0;
    let ignoredCount = 0;

    for (const diag of parsed) {
      const resolvedFile = diag.file ? path.resolve(tmpDir, diag.file) : '';
      const isConcatFile = resolvedFile === absConcatPath;
      let displayFile = '';
      let mappedLine = diag.line;
      let moduleName = '';

      if (isConcatFile) {
        const mapped = mapConcatLineToModule(bundle.lineMap, diag.line, { rootDir });
        displayFile = mapped.displayPath;
        mappedLine = mapped.line;
        moduleName = mapped.name;
      } else if (resolvedFile) {
        displayFile = formatDisplayPath(resolvedFile, { rootDir });
        moduleName = path.basename(resolvedFile);
      } else {
        displayFile = formatDisplayPath(tsconfigPath, { rootDir });
        moduleName = path.basename(tsconfigPath);
      }

      const loc = mappedLine > 0 ? `${displayFile}:${mappedLine}:${diag.column}` : displayFile;
      const formatted = `${loc} [${diag.code}] ${diag.message}`;
      const record = {
        file: displayFile,
        moduleName,
        line: mappedLine,
        column: diag.column,
        code: diag.code,
        message: diag.message,
        details: diag.details,
        formatted,
      };

      if (EXEMPT_TSC_CODES.has(diag.code)) {
        exemptCount += 1;
        continue;
      }
      if (isBlockedTscCodeForModule(diag.code, moduleName)) {
        errors.push(record);
      } else {
        ignoredCount += 1;
        ignored.push(record);
      }
    }

    return {
      skipped: false,
      reason: '',
      tscBin: resolvedInfo.tscBin,
      source: resolvedInfo.source,
      errors,
      exemptCount,
      ignoredCount,
      totalDiagnostics: parsed.length,
      ignored,
    };
  } finally {
    fs.rmSync(tmpDir, { recursive: true, force: true });
  }
}

function unwrapParens(ts, expr) {
  let cur = expr;
  while (cur && ts.isParenthesizedExpression(cur)) {
    cur = cur.expression;
  }
  return cur;
}

function checkStrictES5Source(source, displayPath, ts) {
  const normalized = String(source || '').replace(/\r\n/g, '\n');
  if (!ts) {
    return checkStrictES5SourceFallback(normalized, displayPath);
  }
  const sf = ts.createSourceFile(
    displayPath,
    normalized,
    ts.ScriptTarget.ES5,
    true,
    ts.ScriptKind.JS,
  );
  const errors = [];
  const report = (nodeOrPos, message) => {
    const pos = typeof nodeOrPos === 'number' ? nodeOrPos : nodeOrPos.getStart(sf);
    const { line, character } = sf.getLineAndCharacterOfPosition(pos);
    const lineNum = line + 1;
    const colNum = character + 1;
    errors.push({
      file: displayPath,
      line: lineNum,
      column: colNum,
      code: 'ES5',
      message,
      formatted: `${displayPath}:${lineNum}:${colNum} [ES5] ${message}`,
    });
  };

  for (const diag of sf.parseDiagnostics || []) {
    const msg = ts.flattenDiagnosticMessageText(diag.messageText, ' ');
    report(diag.start || 0, `Syntax error: ${msg}`);
  }

  const forbiddenBinaryOps = new Set([
    ts.SyntaxKind.QuestionQuestionToken,
    ts.SyntaxKind.AsteriskAsteriskToken,
    ts.SyntaxKind.AsteriskAsteriskEqualsToken,
    ts.SyntaxKind.AmpersandAmpersandEqualsToken,
    ts.SyntaxKind.BarBarEqualsToken,
    ts.SyntaxKind.QuestionQuestionEqualsToken,
  ]);

  const visit = (node) => {
    const k = node.kind;
    if (ts.isVariableDeclarationList(node)) {
      if (node.flags & ts.NodeFlags.Let) {
        report(node, 'ES6 `let` declaration is forbidden in strict ES5 file');
      }
      if (node.flags & ts.NodeFlags.Const) {
        report(node, 'ES6 `const` declaration is forbidden in strict ES5 file');
      }
      if (node.flags & (ts.NodeFlags.Using | ts.NodeFlags.AwaitUsing)) {
        report(node, 'ES2025 `using` declaration is forbidden in strict ES5 file');
      }
    } else if (k === ts.SyntaxKind.ArrowFunction) {
      report(node, 'ES6 arrow function (`=>`) is forbidden in strict ES5 file');
    } else if (
      k === ts.SyntaxKind.NoSubstitutionTemplateLiteral ||
      k === ts.SyntaxKind.TemplateExpression
    ) {
      report(node, 'ES6 template literal (``) is forbidden in strict ES5 file');
    } else if (k === ts.SyntaxKind.ClassDeclaration || k === ts.SyntaxKind.ClassExpression) {
      report(node, 'ES6 `class` syntax is forbidden in strict ES5 file');
    } else if (
      k === ts.SyntaxKind.ObjectBindingPattern ||
      k === ts.SyntaxKind.ArrayBindingPattern
    ) {
      report(node, 'ES6 destructuring binding pattern is forbidden in strict ES5 file');
    } else if (k === ts.SyntaxKind.SpreadElement || k === ts.SyntaxKind.SpreadAssignment) {
      report(node, 'ES6+ spread syntax (`...`) is forbidden in strict ES5 file');
    } else if (k === ts.SyntaxKind.ShorthandPropertyAssignment) {
      report(node, 'ES6 shorthand object property is forbidden in strict ES5 file');
    } else if (k === ts.SyntaxKind.ComputedPropertyName) {
      report(node, 'ES6 computed property name is forbidden in strict ES5 file');
    } else if (k === ts.SyntaxKind.MethodDeclaration) {
      report(node, 'ES6 method shorthand is forbidden in strict ES5 file');
    } else if (k === ts.SyntaxKind.ForOfStatement) {
      report(node, 'ES6 `for..of` loop is forbidden in strict ES5 file');
    } else if (k === ts.SyntaxKind.AwaitExpression) {
      report(node, 'ES2017 `await` expression is forbidden in strict ES5 file');
    } else if (k === ts.SyntaxKind.YieldExpression) {
      report(node, 'ES6 `yield` expression is forbidden in strict ES5 file');
    } else if (
      k === ts.SyntaxKind.ImportDeclaration ||
      k === ts.SyntaxKind.ExportDeclaration ||
      k === ts.SyntaxKind.ExportAssignment ||
      k === ts.SyntaxKind.ImportKeyword
    ) {
      report(node, 'ES6 module `import`/`export` syntax is forbidden in strict ES5 file');
    } else if (k === ts.SyntaxKind.MetaProperty) {
      report(node, 'ES6+ meta property (`new.target`/`import.meta`) is forbidden in strict ES5 file');
    } else if (k === ts.SyntaxKind.BigIntLiteral) {
      report(node, 'ES2020 BigInt literal is forbidden in strict ES5 file');
    } else if (k === ts.SyntaxKind.SuperKeyword) {
      report(node, 'ES6 `super` keyword is forbidden in strict ES5 file');
    } else if (
      k === ts.SyntaxKind.PrivateIdentifier ||
      k === ts.SyntaxKind.ClassStaticBlockDeclaration
    ) {
      report(node, 'ES2022 private/static class feature is forbidden in strict ES5 file');
    }

    if (ts.isParameter(node)) {
      if (node.initializer) {
        report(node, 'ES6 default parameter value is forbidden in strict ES5 file');
      }
      if (node.dotDotDotToken) {
        report(node, 'ES6 rest parameter (`...`) is forbidden in strict ES5 file');
      }
    }

    if (ts.isCatchClause(node) && !node.variableDeclaration) {
      report(node, 'ES2019 optional catch binding (`catch {}`) is forbidden in strict ES5 file');
    }

    if (node.questionDotToken) {
      report(node.questionDotToken, 'ES2020 optional chaining (`?.`) is forbidden in strict ES5 file');
    }
    if (node.asteriskToken) {
      report(node.asteriskToken, 'ES6 generator (`function*`) is forbidden in strict ES5 file');
    }
    if (ts.canHaveModifiers(node)) {
      const mods = ts.getModifiers(node) || [];
      for (const mod of mods) {
        if (mod.kind === ts.SyntaxKind.AsyncKeyword) {
          report(mod, 'ES2017 `async` modifier is forbidden in strict ES5 file');
        }
      }
    }

    if (ts.isBinaryExpression(node)) {
      if (forbiddenBinaryOps.has(node.operatorToken.kind)) {
        const opText = ts.tokenToString(node.operatorToken.kind) || 'ES6+ operator';
        report(node.operatorToken, `ES6+ operator (\`${opText}\`) is forbidden in strict ES5 file`);
      }
      if (node.operatorToken.kind === ts.SyntaxKind.EqualsToken) {
        const lhs = unwrapParens(ts, node.left);
        if (lhs && (ts.isArrayLiteralExpression(lhs) || ts.isObjectLiteralExpression(lhs))) {
          report(lhs, 'ES6 destructuring assignment is forbidden in strict ES5 file');
        }
      }
    }

    if (ts.isNumericLiteral(node)) {
      const raw = node.getText(sf);
      if (/^0[bBoO]/.test(raw) || raw.includes('_')) {
        report(node, `ES6+ numeric literal (\`${raw}\`) is forbidden in strict ES5 file`);
      }
    }
    if (ts.isStringLiteral(node)) {
      const raw = node.getText(sf);
      if (/(?:^|[^\\])(?:\\\\)*\\u\{/.test(raw)) {
        report(node, 'ES6 Unicode code point escape (`\\u{...}`) is forbidden in strict ES5 file');
      }
    }
    if (ts.isRegularExpressionLiteral(node)) {
      const raw = node.getText(sf);
      const flags = raw.slice(raw.lastIndexOf('/') + 1);
      if (/[uysdv]/.test(flags)) {
        report(node, `ES6+ RegExp flag (\`${flags}\`) is forbidden in strict ES5 file`);
      }
    }

    ts.forEachChild(node, visit);
  };

  visit(sf);
  return {
    file: displayPath,
    mode: 'ts-ast',
    errors,
  };
}

function checkStrictES5SourceFallback(source, displayPath) {
  const errors = [];
  try {
    new vm.Script(source, { filename: displayPath });
  } catch (err) {
    errors.push({
      file: displayPath,
      line: 1,
      column: 1,
      code: 'ES5',
      message: `Syntax error: ${err.message}`,
      formatted: `${displayPath}:1:1 [ES5] Syntax error: ${err.message}`,
    });
    return { file: displayPath, mode: 'fallback', errors };
  }

  // Strip comments and single/double-quoted strings preserving line breaks so line numbers remain accurate.
  const stripped = source
    .replace(/\/\*[\s\S]*?\*\//g, (m) => m.replace(/[^\n]/g, ' '))
    .replace(/\/\/[^\n]*/g, '')
    .replace(/'(?:\\.|[^'\\\n])*'/g, "''")
    .replace(/"(?:\\.|[^"\\\n])*"/g, '""');

  const rules = [
    { re: /\bconst\b/, msg: 'ES6 `const` declaration is forbidden in strict ES5 file' },
    { re: /\blet\b/, msg: 'ES6 `let` declaration is forbidden in strict ES5 file' },
    { re: /=>/, msg: 'ES6 arrow function (`=>`) is forbidden in strict ES5 file' },
    { re: /`/, msg: 'ES6 template literal (``) is forbidden in strict ES5 file' },
    { re: /\?\./, msg: 'ES2020 optional chaining (`?.`) is forbidden in strict ES5 file' },
    { re: /\?\?/, msg: 'ES2020 nullish coalescing (`??`) is forbidden in strict ES5 file' },
    { re: /\bclass\b/, msg: 'ES6 `class` syntax is forbidden in strict ES5 file' },
  ];
  const lines = stripped.split('\n');
  for (let i = 0; i < lines.length; i += 1) {
    for (const rule of rules) {
      const m = rule.re.exec(lines[i]);
      if (m) {
        const lineNum = i + 1;
        const colNum = m.index + 1;
        errors.push({
          file: displayPath,
          line: lineNum,
          column: colNum,
          code: 'ES5',
          message: rule.msg,
          formatted: `${displayPath}:${lineNum}:${colNum} [ES5] ${rule.msg}`,
        });
      }
    }
  }
  return { file: displayPath, mode: 'fallback', errors };
}

function checkStrictES5File(filePath, { ts = null, displayPath = '', rootDir = ROOT_DIR } = {}) {
  const source = fs.readFileSync(filePath, 'utf8');
  const label = displayPath || formatDisplayPath(filePath, { rootDir });
  return checkStrictES5Source(source, label, ts);
}

function parseCLIArgs(argv) {
  const opts = {
    check: false,
    print: false,
    syntaxOnly: false,
    requireTsc: false,
    srcDir: UI_SRC_DIR,
    legacyPath: LEGACY_APP_JS,
    tsconfigPath: TSCONFIG_UI_PATH,
    globalsDtsPath: UI_GLOBALS_DTS_PATH,
    es5Files: null,
  };
  for (let i = 0; i < argv.length; i += 1) {
    const arg = argv[i];
    if (arg === '--check') {
      opts.check = true;
    } else if (arg === '--print') {
      opts.print = true;
    } else if (arg === '--syntax-only') {
      opts.syntaxOnly = true;
      opts.check = true;
    } else if (arg === '--require-tsc') {
      opts.requireTsc = true;
      opts.check = true;
    } else if (arg === '--src-dir' && i + 1 < argv.length) {
      opts.srcDir = path.resolve(argv[++i]);
      opts.legacyPath = null;
    } else if (arg === '--tsconfig' && i + 1 < argv.length) {
      opts.tsconfigPath = path.resolve(argv[++i]);
    } else if (arg === '--globals-dts' && i + 1 < argv.length) {
      opts.globalsDtsPath = path.resolve(argv[++i]);
    } else if (arg === '--es5-file' && i + 1 < argv.length) {
      if (!opts.es5Files) opts.es5Files = [];
      opts.es5Files.push(path.resolve(argv[++i]));
    } else {
      throw new Error(`Unknown argument: ${arg}`);
    }
  }
  return opts;
}

function runCLI(argv = process.argv.slice(2)) {
  const opts = parseCLIArgs(argv);
  if (opts.print) {
    process.stdout.write(readAppJSSource({ srcDir: opts.srcDir }));
    return;
  }
  if (!opts.check) {
    console.log('Usage: node scripts/ui-bundle.cjs [--check [--require-tsc | --syntax-only] | --print]');
    return;
  }

  const modules = listAppJSModules(opts.srcDir);
  if (modules.length === 0) {
    throw new Error(`No UI source modules found in ${opts.srcDir}`);
  }
  if (opts.legacyPath && fs.existsSync(opts.legacyPath)) {
    throw new Error(`Legacy monolithic file still exists: ${opts.legacyPath}`);
  }
  const bundle = concatAppJSWithLineMap({ srcDir: opts.srcDir });
  const shardSyntaxErrors = [];
  for (const mod of bundle.modules) {
    if (mod.lines > MAX_MODULE_LINES) {
      throw new Error(`UI module ${mod.name} has ${mod.lines} lines (limit: ${MAX_MODULE_LINES})`);
    }
    console.log(`${mod.name}: ${mod.lines} lines`);
    try {
      new vm.Script(mod.raw, { filename: mod.name });
    } catch (err) {
      shardSyntaxErrors.push(new Error(`UI module ${mod.name} is not standalone valid JS: ${err.message}`));
    }
  }

  let syntaxErr = null;
  try {
    new vm.Script(bundle.combined, { filename: 'app.js' });
  } catch (err) {
    syntaxErr = err;
  }

  if (opts.syntaxOnly) {
    if (shardSyntaxErrors.length > 0) throw shardSyntaxErrors[0];
    if (syntaxErr) throw syntaxErr;
    console.log(
      `OK: ${bundle.modules.length} modules, ${bundle.totalLines} combined lines, all shards standalone valid (max ${MAX_MODULE_LINES} lines/file).`,
    );
    return;
  }

  if (shardSyntaxErrors.length === 0 && !syntaxErr) {
    console.log(
      `OK: ${bundle.modules.length} modules, ${bundle.totalLines} combined lines, all shards standalone valid (max ${MAX_MODULE_LINES} lines/file).`,
    );
  }

  const tscInfo = discoverTscBinary({ rootDir: ROOT_DIR, env: process.env });
  const tsAPI = tscInfo ? loadTypeScriptAPI({ tscInfo }) : null;

  if (opts.requireTsc) {
    if (!tscInfo) {
      throw new Error(
        'tsc binary not found (--require-tsc active). Run `bash scripts/build-reader.sh` or set FK115_TSC_BIN.',
      );
    }
    if (!tsAPI) {
      throw new Error(
        `TypeScript compiler API not found next to tsc (${tscInfo.tscBin}); strict ES5 AST lock requires the typescript package.`,
      );
    }
  }

  // Strict ES5 dialect check on reader-return.js (or explicit --es5-file overrides).
  const es5Targets = opts.es5Files !== null
    ? opts.es5Files
    : [READER_RETURN_JS_PATH].filter((p) => fs.existsSync(p));

  const es5Failures = [];
  for (const target of es5Targets) {
    if (!fs.existsSync(target)) {
      throw new Error(`ES5 check target not found: ${target}`);
    }
    const res = checkStrictES5File(target, { ts: tsAPI, rootDir: ROOT_DIR });
    if (res.errors.length > 0) {
      es5Failures.push(...res.errors);
    } else {
      console.log(`OK [ES5/${res.mode}]: ${res.file} (0 violations)`);
    }
  }
  if (es5Failures.length > 0) {
    for (const err of es5Failures) {
      console.error(`ERROR: ${err.formatted}`);
    }
    throw new Error(`Strict ES5 dialect check failed with ${es5Failures.length} violation(s).`);
  }

  if (!tscInfo) {
    if (shardSyntaxErrors.length > 0) throw shardSyntaxErrors[0];
    if (syntaxErr) throw syntaxErr;
    console.log('[SKIP] tsc not found; skipped cross-shard TypeScript check (run `bash scripts/build-reader.sh` or set FK115_TSC_BIN to enable).');
    return;
  }

  const tscReport = checkAppJSTypeScript({
    srcDir: opts.srcDir,
    tsconfigPath: opts.tsconfigPath,
    globalsDtsPath: opts.globalsDtsPath,
    tscInfo,
    rootDir: ROOT_DIR,
  });

  if (tscReport.errors.length > 0) {
    for (const err of tscReport.errors) {
      console.error(`ERROR: ${err.formatted}`);
    }
    throw new Error(
      `TypeScript cross-shard check failed with ${tscReport.errors.length} blocked error(s) (exempt TS2339: ${tscReport.exemptCount}).`,
    );
  }

  if (shardSyntaxErrors.length > 0) {
    throw shardSyntaxErrors[0];
  }

  if (syntaxErr) {
    throw syntaxErr;
  }

  console.log(
    `OK [tsc]: 0 blocked errors (strict shards: ${STRICT_TYPED_SHARDS.size}, exempt TS2339: ${tscReport.exemptCount}, non-blocking info: ${tscReport.ignoredCount}, via ${tscReport.source}).`,
  );
}

if (require.main === module) {
  try {
    runCLI(process.argv.slice(2));
  } catch (err) {
    console.error(`ERROR: ${err.message}`);
    process.exit(1);
  }
}

module.exports = {
  ROOT_DIR,
  UI_DIR,
  UI_SRC_DIR,
  UI_CSS_DIR,
  LEGACY_APP_JS,
  TSCONFIG_UI_PATH,
  UI_GLOBALS_DTS_PATH,
  READER_RETURN_JS_PATH,
  MAX_MODULE_LINES,
  EXEMPT_TSC_CODES,
  BLOCKED_TSC_CODES,
  STRICT_TYPED_SHARDS,
  STRICT_SHARD_EXTRA_TSC_CODES,
  isBlockedTscCode,
  isBlockedTscCodeForModule,
  listAppJSModules,
  readAppJSSource,
  listAppCSSModules,
  readAppCSSSource,
  createHtmlHelpers,
  stripShardSeamsForSlice,
  extractAppJSSlice,
  concatAppJSWithLineMap,
  mapConcatLineToModule,
  checkAppJSBundle,
  discoverTscBinary,
  loadTypeScriptAPI,
  parseTscOutput,
  checkAppJSTypeScript,
  checkStrictES5Source,
  checkStrictES5File,
};
