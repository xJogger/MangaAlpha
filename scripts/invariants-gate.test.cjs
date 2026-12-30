'use strict';

const test = require('node:test');
const assert = require('node:assert/strict');
const crypto = require('node:crypto');
const fs = require('node:fs');
const os = require('node:os');
const path = require('node:path');
const vm = require('node:vm');
const { execFileSync } = require('node:child_process');
const {
  UI_SRC_DIR,
  LEGACY_APP_JS,
  MAX_MODULE_LINES,
  listAppJSModules,
  readAppJSSource,
  checkAppJSBundle,
  loadTypeScriptAPI,
} = require('./ui-bundle.cjs');
const {
  bootSpaHarness,
  createDeferred,
  DomDocument,
  DomEvent,
  MockHeaders,
  createStorageMock,
} = require('./lib/spa-test-harness.cjs');

const REPO_ROOT = path.resolve(__dirname, '..');
const READER_RETURN_JS = path.join(REPO_ROOT, 'android/app/src/main/assets/reader-return.js');
const HOST_DIR = path.join(REPO_ROOT, 'web/reader/host');
const APPLY_HOST_PATH = path.join(REPO_ROOT, 'web/reader/apply-host.py');

function readUIModules() {
  const names = listAppJSModules(UI_SRC_DIR);
  assert.ok(names.length > 0, 'static/ui/src must contain modular JS files');
  return names.map((name) => ({
    name,
    content: fs.readFileSync(path.join(UI_SRC_DIR, name), 'utf8'),
  }));
}

function readInvariantsLedger() {
  const overview = fs.readFileSync(path.join(REPO_ROOT, 'docs/INVARIANTS.md'), 'utf8');
  const shardsDir = path.join(REPO_ROOT, 'docs/invariants');
  const shardNames = fs
    .readdirSync(shardsDir)
    .filter((name) => name.endsWith('.md'))
    .sort();
  assert.ok(shardNames.length > 0, 'docs/invariants must contain shard markdown files');
  const shards = shardNames.map((name) => fs.readFileSync(path.join(shardsDir, name), 'utf8'));
  return [overview, ...shards].join('\n\n');
}

function stripCLikeComments(source) {
  return source
    .replace(/\/\*[\s\S]*?\*\//g, '')
    .replace(/\/\/[^\n]*/g, '');
}

function stripFunctionBody(source, fnName) {
  const sigRe = new RegExp(`function\\s+${fnName}\\s*\\([^)]*\\)\\s*\\{`);
  const match = sigRe.exec(source);
  if (!match) return { found: false, stripped: source };
  let depth = 0;
  let end = match.index + match[0].length;
  for (let i = match.index + match[0].length - 1; i < source.length; i += 1) {
    if (source[i] === '{') depth += 1;
    else if (source[i] === '}') {
      depth -= 1;
      if (depth === 0) {
        end = i + 1;
        break;
      }
    }
  }
  return {
    found: true,
    stripped: source.slice(0, match.index) + source.slice(end),
  };
}

function extractMarkdownSection(markdown, sectionNum) {
  const normalized = markdown.replace(/\r\n/g, '\n');
  const escaped = sectionNum.replace(/\./g, '\\.');
  const startMatch = new RegExp(`^###\\s+${escaped}(?:\\s|$)`, 'm').exec(normalized);
  assert.ok(startMatch, `docs/INVARIANTS.md must define ### ${sectionNum} section heading`);
  const startIdx = startMatch.index;
  const bodyStart = startIdx + startMatch[0].length;
  const nextHeadingOffset = normalized.slice(bodyStart).search(/\n###?\s+/);
  return nextHeadingOffset >= 0
    ? normalized.slice(startIdx, bodyStart + nextHeadingOffset)
    : normalized.slice(startIdx);
}

function extractBalancedDelimited(source, openIndex, openCh, closeCh) {
  if (openIndex < 0 || source[openIndex] !== openCh) return null;
  let depth = 0;
  for (let i = openIndex; i < source.length; i += 1) {
    const ch = source[i];
    if (ch === openCh) depth += 1;
    else if (ch === closeCh) {
      depth -= 1;
      if (depth === 0) {
        return source.slice(openIndex, i + 1);
      }
    }
  }
  return null;
}

function extractBalancedBlockFrom(source, openBraceIndex) {
  return extractBalancedDelimited(source, openBraceIndex, '{', '}');
}

function extractBalancedParensFrom(source, openParenIndex) {
  return extractBalancedDelimited(source, openParenIndex, '(', ')');
}

function extractFunctionBlock(source, anchor, label) {
  const idx = source.indexOf(anchor);
  assert.ok(idx >= 0, `missing anchor ${label || anchor}`);
  const braceIdx = source.indexOf('{', idx + anchor.length - 1);
  const block = extractBalancedBlockFrom(source, braceIdx);
  assert.ok(block, `${label || anchor} must have balanced braces`);
  return block;
}

function assertTokensInOrder(text, tokens, contextLabel) {
  let cursor = 0;
  for (const token of tokens) {
    const pos = text.indexOf(token, cursor);
    assert.ok(
      pos >= 0,
      `${contextLabel}: expected token ${JSON.stringify(token)} at or after offset ${cursor}`
    );
    cursor = pos + token.length;
  }
}

function listSourceFilesRecursive(dir, exts) {
  const results = [];
  if (!fs.existsSync(dir)) return results;
  for (const entry of fs.readdirSync(dir, { withFileTypes: true })) {
    const full = path.join(dir, entry.name);
    if (entry.isDirectory()) {
      results.push(...listSourceFilesRecursive(full, exts));
    } else if (entry.isFile() && exts.some((ext) => entry.name.endsWith(ext))) {
      results.push(full);
    }
  }
  return results.sort();
}

test('invariant: no raw /api/v1/(series|books|collections|readlists)/.../thumbnail URL assembly outside coverThumbURL', () => {
  const modules = readUIModules();
  let coverThumbDefCount = 0;

  // Match string or template literals building thumbnail URLs (excludes regex path matchers like /^\/api\/v1\/.../).
  const rawThumbURLPatterns = [
    /['"`]\/api\/v1\/(?:series|books|collections|readlists)\/[^'"`\n]*\/thumbnail\b/g,
    /['"`]\/api\/v1\/['"`]\s*\+\s*[^;\n]+\+\s*['"`]\/thumbnail\b/g,
  ];

  for (const mod of modules) {
    const { found, stripped } = stripFunctionBody(mod.content, 'coverThumbURL');
    if (found) coverThumbDefCount += 1;
    for (const pattern of rawThumbURLPatterns) {
      const hits = stripped.match(pattern) || [];
      assert.deepEqual(
        hits,
        [],
        `${mod.name} must route all thumbnail URLs through coverThumbURL(), found: ${hits.join(', ')}`
      );
    }
  }
  assert.equal(coverThumbDefCount, 1, 'coverThumbURL must be defined exactly once across static/ui/src/*.js');
});

test('invariant: cover retry logic never pollutes cache keys with _r query parameter', () => {
  const modules = readUIModules();
  const forbiddenRetryPatterns = [
    /searchParams\.(?:set|append)\(\s*['"`]_r['"`]/,
    /[?&]_r=/,
  ];

  for (const mod of modules) {
    for (const re of forbiddenRetryPatterns) {
      assert.equal(
        re.test(mod.content),
        false,
        `${mod.name} must not pollute cover cache keys with _r query parameter (${re})`
      );
    }
  }
});

test('invariant: SPA exposes window.__mangaalphaOnReaderReturn and Android reader-return.js yields to it', () => {
  const modules = readUIModules();
  const combined = modules.map((m) => m.content).join('\n');
  assert.match(
    combined,
    /window\.__mangaalphaOnReaderReturn\s*=/,
    'static/ui/src must register window.__mangaalphaOnReaderReturn to coordinate Android reader return'
  );

  const readerReturn = fs.readFileSync(READER_RETURN_JS, 'utf8');
  assert.match(
    readerReturn,
    /typeof\s+window\.__mangaalphaOnReaderReturn\s*===\s*['"]function['"]/,
    'android reader-return.js must detect window.__mangaalphaOnReaderReturn and yield'
  );
});

test('invariant: reader image filter bakes reuse page singleflight and low-bandwidth invalidation', () => {
  const filterService = fs.readFileSync(path.join(HOST_DIR, 'ReaderImageFilterService.ts'), 'utf8');

  assert.match(
    filterService,
    /requestManager\.requestImage\s*\(/,
    'ReaderImageFilterService must load page pixels through requestManager.requestImage (ImageSingleflight)'
  );
  assert.match(
    filterService,
    /useReaderPageURL\s*\(/,
    'ReaderImageFilterService must resolve page URLs through useReaderPageURL (?u=<userId>, low_bw=1)'
  );
  assert.match(
    filterService,
    /subscribeLowBandwidthInvalidation\s*\(/,
    'ReaderImageFilterService must subscribe to low-bandwidth invalidation'
  );
  assert.match(
    filterService,
    /clearReaderImageFilterCache/,
    'ReaderImageFilterService must expose cache clearing for low-bandwidth switches'
  );

  const rawPageFetchPatterns = [
    /fetch\s*\(\s*['"`]\/api\/v1\/books\//,
    /fetch\s*\(\s*['"`]\/api\/v1\/series\//,
    /['"`]\/api\/v1\/books\/[^'"`\n]*\/pages\//,
  ];
  for (const pattern of rawPageFetchPatterns) {
    assert.equal(
      pattern.test(filterService),
      false,
      `ReaderImageFilterService must not bypass useReaderPageURL/ImageSingleflight with ${pattern}`
    );
  }
});

test('invariant: SPA sources forbid unpolyfilled Object.hasOwn, Object.groupBy, and AbortSignal.any', () => {
  const forbiddenPatterns = [
    /\bObject\.hasOwn\b/,
    /\bObject\.groupBy\b/,
    /\bAbortSignal\.any\b/,
  ];
  const modules = readUIModules();
  for (const mod of modules) {
    for (const pattern of forbiddenPatterns) {
      assert.equal(
        pattern.test(mod.content),
        false,
        `${mod.name} must not call unpolyfilled ${pattern}`
      );
    }
  }
});

test('invariant: §6.8 Android updater FileProvider path, §6.4 download chunk limits, ZipFile probe, and §6.2 port-switch schedulePoll', () => {
  const readRepo = (rel) => fs.readFileSync(path.join(REPO_ROOT, rel), 'utf8');
  const filePathsXml = readRepo('android/app/src/main/res/xml/file_paths.xml');
  assert.match(filePathsXml, /<cache-path\s+name="updates"\s+path="updates\/"\s*\/>/, 'file_paths.xml must retain updates/ cache-path for FileProvider APK installs');
  assert.match(filePathsXml, /<external-path\s+name="public_downloads"\s+path="Download\/MangaAlpha\/"\s*\/>/, 'file_paths.xml must retain public_downloads external-path for API 23-28 FileProvider download URIs');
  for (const rel of ['android/app/src/main/java/io/github/xjogger/fakekomga115/updater/GitHubApkUpdater.java', 'android/app/src/standard/java/io/github/xjogger/fakekomga115/ReaderService.java']) {
    assert.equal(/cleanupStaleApks\([^;]*,\s*0L\s*\)/.test(readRepo(rel)), false, `${rel} must NOT wipe cache/updates with maxAge=0L before download`);
  }
  const probeSrc = readRepo('android/app/src/main/java/io/github/xjogger/fakekomga115/shell/EinkDeviceProbe.kt');
  assert.match(probeSrc, /\bZipFile\s*\(/, 'EinkDeviceProbe.kt must use ZipFile random access for APK/JAR scanning');
  assert.equal(/\bZipInputStream\b/.test(probeSrc), false, 'EinkDeviceProbe.kt must not use sequential ZipInputStream');
  assert.match(probeSrc, /SystemClock\.elapsedRealtime\(\)\s*>=\s*deadlineMs/, 'EinkDeviceProbe.kt collectServiceGetters must check SystemClock.elapsedRealtime() >= deadlineMs');
  const settingsModule = readRepo('internal/httpserver/static/ui/src/45-admin-settings-users.js');
  assert.equal(/const\s+fallbackTimer\s*=\s*setTimeout\(/.test(settingsModule), false, '45-admin-settings-users.js must route port-switch probe through schedulePoll/routeSeq without bare fallbackTimer');
  assert.match(settingsModule, /schedulePoll\(fn,\s*ms,\s*probeRouteSeq\)/, '45-admin-settings-users.js port-switch probe must bind routeSeq via schedulePoll');
  const parseMulInt = (m, label) => { assert.ok(m, `missing ${label}`); return m[1].replace(/_/g, '').split('*').reduce((a, p) => a * Number(p.trim()), 1); };
  const jsBridge = readRepo('internal/httpserver/static/ui/src/03-android-download-bridge.js');
  const ktBridge = readRepo('android/app/src/standard/java/io/github/xjogger/fakekomga115/shell/WebViewDownloadBridge.kt');
  const jsRawChunk = parseMulInt(jsBridge.match(/\bBLOB_RAW_CHUNK_BYTES\s*=\s*([0-9_*\s]+);/), 'BLOB_RAW_CHUNK_BYTES');
  const ktMaxChunk = parseMulInt(ktBridge.match(/\bMAX_BLOB_CHUNK_BYTES\s*=\s*([0-9_*\s]+)/), 'MAX_BLOB_CHUNK_BYTES');
  const ktMaxB64 = parseMulInt(ktBridge.match(/\bMAX_BASE64_CHUNK_CHARS\s*=\s*([0-9_*\s]+)/), 'MAX_BASE64_CHUNK_CHARS');
  const jsB64Len = Math.ceil(jsRawChunk / 3) * 4;
  assert.ok(jsRawChunk > 0 && jsRawChunk % 3 === 0 && jsB64Len <= ktMaxChunk && jsB64Len <= ktMaxB64, `§6.4 JS chunk ${jsRawChunk} (base64=${jsB64Len}) must fit within Android MAX_BLOB_CHUNK_BYTES=${ktMaxChunk} and MAX_BASE64_CHUNK_CHARS=${ktMaxB64}`);
});

test('invariant: §6.1 static/ui/src module count (>= 6), single-file line limit (<= 3000), and zero ES2021 logical assignments', () => {
  const modules = readUIModules();
  assert.ok(modules.length >= 6, `expected >= 6 UI modules, got ${modules.length}`);
  const logicalAssignRe = /\?\?=|\|\|=|&&=/;
  for (const mod of modules) {
    const normalized = mod.content.replace(/\r\n/g, '\n');
    const lines = normalized.endsWith('\n')
      ? normalized.slice(0, -1).split('\n').length
      : normalized.split('\n').length;
    assert.ok(
      lines > 0 && lines <= 3000,
      `${mod.name} has ${lines} lines (must stay within 1..3000)`
    );
    assert.equal(
      logicalAssignRe.test(mod.content),
      false,
      `${mod.name} must not use ES2021 logical assignment operators (??=, ||=, &&=) for Chrome 80+ WebView compatibility`
    );
  }
});

test('invariant: §6.1 Android reader-return.js stays strictly ES5 syntax', () => {
  const src = fs.readFileSync(READER_RETURN_JS, 'utf8');
  // Strip comments and single/double-quoted string literals so checks target code tokens only.
  const codeOnly = stripCLikeComments(src)
    .replace(/'(?:\\.|[^'\\])*'/g, "''")
    .replace(/"(?:\\.|[^"\\])*"/g, '""');

  assert.equal(/\bconst\b/.test(codeOnly), false, 'reader-return.js must not use ES6 const');
  assert.equal(/\blet\b/.test(codeOnly), false, 'reader-return.js must not use ES6 let');
  assert.equal(/=>/.test(codeOnly), false, 'reader-return.js must not use arrow functions');
  assert.equal(/\?\./.test(codeOnly), false, 'reader-return.js must not use optional chaining (?.)');
  assert.equal(/\?\?/.test(codeOnly), false, 'reader-return.js must not use nullish coalescing (??)');
  assert.equal(/`/.test(codeOnly), false, 'reader-return.js must not use template literals');
  assert.equal(/\?\?=|\|\|=|&&=/.test(codeOnly), false, 'reader-return.js must not use logical assignments');
});

test('invariant: §6.1 app.css protects :where/:has/color-mix, splits :hover/:focus-visible, and has zero hardcoded colors after .cover-warming-frame,', () => {
  const cssPath = path.join(REPO_ROOT, 'internal/httpserver/static/ui/app.css');
  const css = fs.readFileSync(cssPath, 'utf8');
  const stripped = stripCLikeComments(css);

  // 1. No :where( anywhere outside @supports
  let depth = 0;
  let supportsWhereDepth = -1;
  let supportsHasDepth = -1;
  let supportsMixDepth = -1;
  const lines = stripped.split('\n');
  const badWhere = [];
  const badHas = [];
  const badMix = [];
  for (let i = 0; i < lines.length; i += 1) {
    const line = lines[i];
    if (/@supports\s+selector\(:where\(/.test(line) && supportsWhereDepth < 0) supportsWhereDepth = depth + 1;
    if (/@supports\s+selector\(:has\(/.test(line) && supportsHasDepth < 0) supportsHasDepth = depth + 1;
    if (/@supports\s*\([^)]*color-mix/.test(line) && supportsMixDepth < 0) supportsMixDepth = depth + 1;
    if (/:where\(/.test(line) && !/@supports/.test(line) && supportsWhereDepth < 0) badWhere.push(`${i + 1}: ${line.trim()}`);
    if (/:has\(/.test(line) && !/@supports/.test(line) && supportsHasDepth < 0) badHas.push(`${i + 1}: ${line.trim()}`);
    if (/color-mix\(/.test(line) && !/@supports/.test(line) && supportsMixDepth < 0) badMix.push(`${i + 1}: ${line.trim()}`);
    for (const ch of line) {
      if (ch === '{') depth += 1;
      else if (ch === '}') {
        depth -= 1;
        if (depth < supportsWhereDepth) supportsWhereDepth = -1;
        if (depth < supportsHasDepth) supportsHasDepth = -1;
        if (depth < supportsMixDepth) supportsMixDepth = -1;
      }
    }
  }
  assert.deepEqual(badWhere, [], `app.css must not contain unprotected :where(: ${badWhere.join('; ')}`);
  assert.deepEqual(badHas, [], `app.css must not contain unprotected :has(: ${badHas.join('; ')}`);
  assert.deepEqual(badMix, [], `app.css must not contain unprotected color-mix(: ${badMix.join('; ')}`);

  // 2. No :hover and :focus-visible combined in the same comma-separated selector list
  const badFocusLists = [];
  for (const m of stripped.matchAll(/([^{}@]+)\{/g)) {
    const sel = m[1].trim();
    if (sel.includes(',') && sel.includes(':focus-visible') && sel.includes(':hover')) {
      badFocusLists.push(sel);
    }
  }
  assert.deepEqual(badFocusLists, [], `app.css must split :hover and :focus-visible rules: ${badFocusLists.join(' | ')}`);

  // 3. No hardcoded hex/rgb/rgba colors after .cover-warming-frame,
  const warmingIdx = css.indexOf('.cover-warming-frame,');
  assert.ok(warmingIdx >= 0, 'expected .cover-warming-frame, marker in app.css');
  const afterWarming = css.slice(warmingIdx);
  assert.equal(
    /#[0-9a-fA-F]{3,8}\b|rgba?\(/.test(afterWarming),
    false,
    'app.css must contain zero hardcoded #hex / rgb() / rgba() color literals after .cover-warming-frame,'
  );

  // 4. .field input focus rule must match the specificity of .field input:not(...) base rule
  assert.match(
    stripped,
    /\.field input:not\(\[type="checkbox"\]\):not\(\[type="radio"\]\):not\(\[type="file"\]\):not\(\[type="range"\]\):focus\s*,\s*\.field select:focus\s*,\s*\.field textarea:focus\s*\{/,
    'app.css must keep .field input:not(...):focus specificity parity with base .field input rule'
  );

  // 5. .app-root must use overflow-x: clip without overflow-x: hidden (keeps position: sticky in Chromium 80-89),
  //    and fall back to body { overflow-x: hidden; } inside @supports not (overflow-x: clip).
  const appRootMatches = [...stripped.matchAll(/\.app-root\s*\{([^}]*)\}/g)];
  assert.ok(appRootMatches.length > 0, 'app.css must define .app-root');
  for (const m of appRootMatches) {
    assert.equal(
      /overflow-x:\s*hidden\b/.test(m[1]),
      false,
      '.app-root must not declare overflow-x: hidden (breaks position: sticky in Chromium 80-89)'
    );
  }
  assert.match(
    stripped,
    /@supports\s+not\s*\(\s*overflow-x:\s*clip\s*\)\s*\{\s*body\s*\{[^}]*overflow-x:\s*hidden\s*;[^}]*\}\s*\}/,
    'app.css must protect Chromium 80-89 via @supports not (overflow-x: clip) { body { overflow-x: hidden; } }'
  );
});

// ---------------------------------------------------------------------------
// §6.9 / §3.7 Speech-Bubble Magnifier & Progress Beacon Invariants (Modularized)
// ---------------------------------------------------------------------------

test('invariant: §6.9 bubble_core.wasm single source, retired TS cores, Android.mk exclusion, build-reader.sh checks & dataset licenses', () => {
  const applyHost = fs.readFileSync(APPLY_HOST_PATH, 'utf8');

  // Retired duplicate TS algorithm cores MUST NOT exist (single-source C++17 -> bubble_core.wasm).
  for (const retired of ['BubbleDetectorCore.ts', 'BubbleMicroUnetCore.ts']) {
    assert.equal(
      fs.existsSync(path.join(HOST_DIR, retired)),
      false,
      `${retired} must remain retired (replaced by single-source bubble_core.wasm)`
    );
  }

  assert.equal(
    applyHost.includes('bubble_micro_unet_v2.mabm'),
    true,
    'apply-host.py must copy web/reader/public/models/bubble_micro_unet_v2.mabm into public/models/'
  );
  assert.equal(
    applyHost.includes('bubble_core.wasm'),
    true,
    'apply-host.py must copy web/reader/public/models/bubble_core.wasm into public/models/'
  );

  const wasmPath = path.join(REPO_ROOT, 'web/reader/public/models/bubble_core.wasm');
  assert.equal(fs.existsSync(wasmPath), true, 'web/reader/public/models/bubble_core.wasm must exist');
  const wasmMagic = fs.readFileSync(wasmPath).subarray(0, 4);
  assert.deepEqual(Array.from(wasmMagic), [0x00, 0x61, 0x73, 0x6d], 'bubble_core.wasm must start with \\0asm magic');
  assert.equal(
    fs.existsSync(path.join(REPO_ROOT, 'scripts/build-bubble-wasm.sh')),
    true,
    'scripts/build-bubble-wasm.sh must exist'
  );

  // Android.mk must exclude bubble_wasm_exports.cpp (WASM export glue is Web-only).
  const androidMk = fs.readFileSync(path.join(REPO_ROOT, 'android/app/src/main/jni/Android.mk'), 'utf8');
  assert.equal(
    androidMk.includes('bubble_wasm_exports.cpp'),
    false,
    'android/app/src/main/jni/Android.mk must never include bubble_wasm_exports.cpp'
  );

  // scripts/build-reader.sh must validate arch=2/3/4/5 MABM header + CRC32 and bubble_core.wasm \x00asm magic.
  const buildReaderSh = fs.readFileSync(path.join(REPO_ROOT, 'scripts/build-reader.sh'), 'utf8');
  assertTokensInOrder(
    buildReaderSh,
    ['bubble_micro_unet_v2.mabm', 'arch_id not in (2, 3, 4, 5)', 'zlib.crc32'],
    'scripts/build-reader.sh MABM validator'
  );
  assertTokensInOrder(
    buildReaderSh,
    ['bubble_core.wasm', '\\x00asm'],
    'scripts/build-reader.sh WASM magic validator'
  );

  const datasetsLicensePath = path.join(REPO_ROOT, 'docs/licenses/BUBBLE_MODEL_DATASETS.md');
  assert.equal(fs.existsSync(datasetsLicensePath), true, 'docs/licenses/BUBBLE_MODEL_DATASETS.md must exist');
  const datasetsDoc = fs.readFileSync(datasetsLicensePath, 'utf8');
  assert.match(datasetsDoc, /Manga109-s/, 'BUBBLE_MODEL_DATASETS.md must acknowledge Manga109-s');
  assert.match(
    datasetsDoc,
    /Copyrighted by Minshan Xie/,
    'BUBBLE_MODEL_DATASETS.md must include verbatim MS92/MangaSegmentation attribution "Copyrighted by Minshan Xie"'
  );
});

test('invariant: §6.9 bubble modules enforce zero page refetch, static asset allowlist, no CSS drop-shadow & Worker zero-copy transfer', () => {
  const applyHost = fs.readFileSync(APPLY_HOST_PATH, 'utf8');
  const bubbleModules = [
    'BubbleDetectorTypes.ts',
    'BubbleCoreWasm.ts',
    'BubbleModelAssetLoader.ts',
    'NaturalBubbleStickerEngine.ts',
    'BubbleDetectorWorker.ts',
    'BubbleDetectionService.ts',
    'BubbleGeometry.ts',
    'BubbleInteraction.ts',
    'ReaderBubbleMagnifier.tsx',
    'ReaderBubbleSettings.tsx',
    'ReaderBubbleQuickControl.tsx',
  ];

  assert.equal(
    applyHost.includes('for name in HOST_MODULES:') && applyHost.includes('shutil.copy2(host_src_dir / name, target_host / name)'),
    true,
    'apply-host.py must copy all HOST_MODULES into src/host/'
  );
  for (const name of bubbleModules) {
    assert.equal(
      applyHost.includes(`"${name}"`),
      true,
      `${name} must be included in apply-host.py HOST_MODULES`
    );

    const source = fs.readFileSync(path.join(HOST_DIR, name), 'utf8');
    const codeOnly = stripCLikeComments(source);

    // Main-thread / bubble sticker rendering must NEVER use CSS drop-shadow (WASM 3-pass box shadow only).
    assert.equal(
      /drop-shadow/i.test(codeOnly),
      false,
      `${name} must not use CSS drop-shadow; contour shadow must be pre-composited in bubble_core.wasm`
    );

    if (name === 'BubbleModelAssetLoader.ts') {
      assert.match(
        codeOnly,
        /BUBBLE_MODEL_ASSET_URL\s*=\s*['"]\.\/models\/bubble_micro_unet_v2\.mabm['"]/,
        'BubbleModelAssetLoader.ts must lock static constant BUBBLE_MODEL_ASSET_URL to ./models/bubble_micro_unet_v2.mabm'
      );
      assert.match(
        codeOnly,
        /BUBBLE_WASM_ASSET_URL\s*=\s*['"]\.\/models\/bubble_core\.wasm['"]/,
        'BubbleModelAssetLoader.ts must lock static constant BUBBLE_WASM_ASSET_URL to ./models/bubble_core.wasm'
      );
      assert.match(
        codeOnly,
        /export\s+function\s+loadBubbleModelAsset\s*\(\s*\)/,
        'BubbleModelAssetLoader.loadBubbleModelAsset must accept zero dynamic URL parameters'
      );
      assert.match(
        codeOnly,
        /export\s+function\s+loadBubbleWasmAsset\s*\(\s*\)/,
        'BubbleModelAssetLoader.loadBubbleWasmAsset must accept zero dynamic URL parameters'
      );
      assert.equal(
        codeOnly.includes('force-cache'),
        false,
        'BubbleModelAssetLoader.ts must use cache: "default" instead of force-cache so ETag upgrades propagate'
      );
      assert.match(
        codeOnly,
        /cache:\s*['"]default['"]/,
        'BubbleModelAssetLoader.ts must pass cache: "default" on /reader/models/* fetches'
      );
      for (const token of ['XMLHttpRequest', 'requestManager.requestImage', 'useReaderPageURL', 'URL.createObjectURL', '/api/']) {
        assert.equal(
          codeOnly.includes(token),
          false,
          `BubbleModelAssetLoader.ts must never access pages or APIs (${token})`
        );
      }
      continue;
    }

    if (name === 'BubbleCoreWasm.ts') {
      assert.match(
        codeOnly,
        /endsWith\(\s*['"]\/models\/bubble_core\.wasm['"]\s*\)/,
        'BubbleCoreWasm.ts must restrict URL loading strictly to /models/bubble_core.wasm'
      );
      assert.match(
        codeOnly,
        /WebAssembly\.instantiateStreaming/,
        'BubbleCoreWasm.ts must prefer WebAssembly.instantiateStreaming with arrayBuffer fallback'
      );
      assert.match(
        codeOnly,
        /class\s+WasmOomError\s+extends\s+Error/,
        'BubbleCoreWasm.ts must expose WasmOomError for OOM circuit breaking'
      );
      assert.equal(
        codeOnly.includes('force-cache'),
        false,
        'BubbleCoreWasm.ts must use cache: "default" instead of force-cache so ETag upgrades propagate'
      );
      assert.match(
        codeOnly,
        /cache:\s*['"]default['"]/,
        'BubbleCoreWasm.ts must pass cache: "default" on /models/bubble_core.wasm fetch'
      );
      for (const requiredExport of [
        'ma_detect_bubbles_rgba_with_context',
        'ma_detect_local_seed_rgba_ex',
        'ma_unet_model_in_channels',
        'ma_unet_build_input_rgba_v4',
        'ma_compute_corner_safe_geodesic_ch4',
        'ma_unet_forward_v4',
        'ma_stage3_extract_tight_bounds_v4',
      ]) {
        assert.equal(
          codeOnly.includes(requiredExport),
          true,
          `BubbleCoreWasm.ts must bind WASM export ${requiredExport}`
        );
      }
      for (const token of ['XMLHttpRequest', 'requestManager.requestImage', 'useReaderPageURL', 'URL.createObjectURL', '/api/']) {
        assert.equal(
          codeOnly.includes(token),
          false,
          `BubbleCoreWasm.ts must never access pages or APIs (${token})`
        );
      }
      continue;
    }

    for (const token of ['fetch(', 'XMLHttpRequest', 'requestManager.requestImage', 'useReaderPageURL', 'URL.createObjectURL']) {
      assert.equal(
        source.includes(token),
        false,
        `${name} must reuse the already-displayed bitmap and never load page pixels via ${token}`
      );
    }
    assert.equal(
      /['"`]\/api\/v1\/books\/[^'"`\n]*\/pages\//.test(source),
      false,
      `${name} must not build raw /api/v1/books/.../pages/ URLs`
    );
  }

  // Module worker construction and zero-copy [rgbaBuffer] transferable list.
  const service = fs.readFileSync(path.join(HOST_DIR, 'BubbleDetectionService.ts'), 'utf8');
  assert.match(
    service,
    /new\s+Worker\(\s*new\s+URL\(\s*['"]\.\/BubbleDetectorWorker\.ts['"]\s*,\s*import\.meta\.url\s*\)\s*,\s*\{\s*type:\s*['"]module['"]\s*\}\s*\)/,
    'BubbleDetectionService must construct the detector worker from a module URL'
  );
  assert.equal(
    service.includes('?worker&inline'),
    false,
    'BubbleDetectionService must not inline the detector worker (?worker&inline)'
  );

  const workerSrc = fs.readFileSync(path.join(HOST_DIR, 'BubbleDetectorWorker.ts'), 'utf8');
  const rgbaPostAnchor = workerSrc.indexOf('const { rgbaBuffer } = rendered;');
  assert.ok(rgbaPostAnchor >= 0, 'BubbleDetectorWorker must destructure rgbaBuffer from rendered sticker');
  const postCallIdx = workerSrc.indexOf('workerScope.postMessage(', rgbaPostAnchor);
  const postCallArgs = extractBalancedParensFrom(workerSrc, workerSrc.indexOf('(', postCallIdx));
  assert.ok(postCallArgs, 'BubbleDetectorWorker sticker postMessage call must have balanced parens');
  assert.match(
    postCallArgs,
    /,\s*\[rgbaBuffer\],?\s*\)$/,
    'BubbleDetectorWorker must transfer pre-composited sticker RGBA buffer via [rgbaBuffer]'
  );
  assert.match(
    workerSrc,
    /stage3EffArea:\s*rendered\.stage3EffArea[\s\S]{0,120}?stage3Aspect:\s*rendered\.stage3Aspect[\s\S]{0,120}?tightNaturalRect:\s*rendered\.tightNaturalRect/,
    'BubbleDetectorWorker.ts must forward stage3EffArea, stage3Aspect, and tightNaturalRect to main thread'
  );
});

test('invariant: §6.9 BubbleDetectionService & NaturalBubbleStickerEngine lock R1/R2/R3/R6/R8-c/4A thresholds, 384/320/256 grids & WASM SIMD gate', () => {
  const service = fs.readFileSync(path.join(HOST_DIR, 'BubbleDetectionService.ts'), 'utf8');
  const serviceCodeOnly = stripCLikeComments(service);

  assert.match(service, /__mangaalphaUnfilteredPageSources/, 'BubbleDetectionService must maintain WeakMap registry for unfiltered page sources');
  assert.match(service, /MAX_UNFILTERED_DECODE_CACHE\s*=\s*8\b/, 'BubbleDetectionService must cap offscreen unfiltered decode LRU at 8');
  assert.match(service, /while\s*\(\s*unfilteredDecodeCache\.size\s*>\s*MAX_UNFILTERED_DECODE_CACHE\s*\)/);

  const setEnabledBlock = extractFunctionBlock(serviceCodeOnly, 'export function setBubbleMagnifierEnabled(', 'setBubbleMagnifierEnabled');
  assert.match(setEnabledBlock, /unfilteredDecodeCache\.clear\s*\(\s*\)/, 'setBubbleMagnifierEnabled(false) must clear unfilteredDecodeCache');

  assert.equal(/\ballowSilent\s*:\s*true\b/.test(serviceCodeOnly), false, 'BubbleDetectionService must not hardcode allowSilent: true');
  assert.match(serviceCodeOnly, /SINGLE_TAP_TIER2_RESCUE_MIN_SCORE\s*=\s*0\.34\b/);
  const tier2Block = extractFunctionBlock(serviceCodeOnly, 'export function evaluateSingleTapTier2RescueCandidate(', 'evaluateSingleTapTier2RescueCandidate');
  assert.match(tier2Block, /findBubbleAt\(\s*\[\s*candidate\s*\]\s*,\s*tapX\s*,\s*tapY\s*,\s*0\s*\)/);

  assert.match(serviceCodeOnly, /LONG_PRESS_LOCAL_CANDIDATE_MIN_SCORE\s*=\s*0\.20\b/);
  const lpBlock = extractFunctionBlock(serviceCodeOnly, 'export function evaluateLongPressLocalCandidate(', 'evaluateLongPressLocalCandidate');
  assert.match(lpBlock, /candidate\.score\s*>\s*LONG_PRESS_LOCAL_CANDIDATE_MIN_SCORE/);
  assert.match(lpBlock, /findBubbleAt\(\s*\[\s*candidate\s*\]\s*,\s*tapX\s*,\s*tapY\s*,\s*toleranceNatural\s*\)/);

  const probeSyncBlock = extractFunctionBlock(serviceCodeOnly, 'export function probeLocalBubbleCandidateSync(', 'probeLocalBubbleCandidateSync');
  assert.match(probeSyncBlock, /allowFallback:\s*false/);
  assert.match(probeSyncBlock, /evaluateLongPressLocalCandidate\s*\(/);

  assert.match(serviceCodeOnly, /R6_SECOND_HOP_MIN_ASPECT\s*=\s*2\.2\b/);
  assert.match(serviceCodeOnly, /R6_MAX_AREA_GROWTH_RATIO\s*=\s*2\.35\b/);
  assert.match(serviceCodeOnly, /R6_PANEL_SWALLOW_MAX_W_RATIO\s*=\s*0\.62\b[\s\S]{0,120}?R6_PANEL_SWALLOW_MAX_H_RATIO\s*=\s*0\.42\b/);
  assert.match(serviceCodeOnly, /export\s+function\s+canAttemptSecondR6Hop\s*\(/);
  assert.match(serviceCodeOnly, /export\s+function\s+shouldAcceptR6ExpandedHop\s*\(/);
  assert.match(serviceCodeOnly, /MAX_CONSECUTIVE_STICKER_TIMEOUTS\s*=\s*2\b/);
  assert.match(serviceCodeOnly, /STICKER_WORKER_TIMEOUT_MS\s*=\s*6000\b/);

  // R1 FastROI expansion (280 / 720 / 0.65)
  assert.match(serviceCodeOnly, /export\s+function\s+computeLocalRegionBounds\([\s\S]{0,220}?ratio\s*=\s*0\.65\b/);
  const localRoiExpandedCalls = serviceCodeOnly.match(/computeLocalRegionBounds\([\s\S]{0,180}?,\s*280,\s*720,\s*0\.65,?\s*\)/g) || [];
  assert.ok(localRoiExpandedCalls.length >= 2, `expected >= 2 expanded local ROI calls, found ${localRoiExpandedCalls.length}`);
  assert.equal(/computeLocalRegionBounds\([\s\S]{0,180}?,\s*(?:240|256),\s*480,\s*0\.5\b/.test(serviceCodeOnly), false);

  const toWorkerBlock = extractFunctionBlock(serviceCodeOnly, 'export function toWorkerDetectorOptions(', 'toWorkerDetectorOptions');
  assert.match(toWorkerBlock, /options\.referencePageArea\s*!==\s*undefined/);
  assert.match(toWorkerBlock, /options\.physicalEdgeMask\s*!==\s*undefined/);

  // 384/320/256 grids support
  assert.match(
    serviceCodeOnly,
    /function\s+normalizeModelGridSize\s*\([^)]*\)[^{]*\{[\s\S]{0,160}?===\s*384\s*\?\s*384\s*:[\s\S]{0,80}?===\s*320\s*\?\s*320\s*:\s*MABM_INPUT_SIZE/
  );
  const readSquareRoiBlock = extractFunctionBlock(serviceCodeOnly, 'function readSquareModelRoi(', 'readSquareModelRoi');
  assert.match(readSquareRoiBlock, /\bnormalizeModelGridSize\s*\(\s*modelSize\s*\)/);
  assert.equal(/modelSize\s*===\s*320\s*\?\s*320\s*:\s*MABM_INPUT_SIZE/.test(readSquareRoiBlock), false);

  const renderStickerBlock = extractFunctionBlock(serviceCodeOnly, 'function renderNaturalStickerForImage(', 'renderNaturalStickerForImage');
  assert.match(renderStickerBlock, /const\s+gridSize\s*=\s*normalizeModelGridSize\s*\(\s*roi\.modelSize\s*\)/);
  assert.equal(/roi\.modelSize\s*===\s*320\s*\?\s*320\s*:\s*MABM_INPUT_SIZE/.test(renderStickerBlock), false);

  const breakerBlock = extractFunctionBlock(serviceCodeOnly, 'export function tripBubbleSessionCircuitBreaker(', 'tripBubbleSessionCircuitBreaker');
  assertTokensInOrder(
    breakerBlock,
    ['freeArena()', 'freeModel()', 'mainThreadWasm = null', 'setBubbleMagnifierEnabled(false)'],
    'tripBubbleSessionCircuitBreaker'
  );

  // NaturalBubbleStickerEngine must stay a thin geometric coordinator delegating pixel algorithms to WASM.
  const stickerEngineRaw = fs.readFileSync(path.join(HOST_DIR, 'NaturalBubbleStickerEngine.ts'), 'utf8');
  const stickerEngineLines = stickerEngineRaw.split(/\r?\n/).length;
  assert.ok(stickerEngineLines < 1150, `NaturalBubbleStickerEngine.ts must stay < 1150 lines, got ${stickerEngineLines}`);
  const stickerEngineSrc = stripCLikeComments(stickerEngineRaw);
  for (const retiredFn of [
    'computeSquaredEuclideanDistance',
    'isolateAndGateBubbleMask256',
    'boxBlurAlphaZeroPad',
    'shaveExternalDarkSpikes',
    'closeInteriorHolesPreservingAA',
    'floodFill4',
    'unpremultiplyInPlace',
  ]) {
    assert.equal(stickerEngineSrc.includes(retiredFn), false, `NaturalBubbleStickerEngine.ts must not contain retired ${retiredFn}`);
  }
  assert.match(stickerEngineSrc, /MAX_WALL_HIT_EXPANSION_HOPS\s*=\s*2\b/);
  assert.match(stickerEngineSrc, /candLongSide\s*>\s*0\.72\s*\*\s*pageMinSide\s*\|\|\s*candArea\s*>\s*0\.28\s*\*\s*pageArea/);
  assert.match(stickerEngineSrc, /if\s*\(\s*nearBubble\s*&&\s*tapPoint\s*\)\s*\{[\s\S]{0,160}?0\.45\s*\+\s*tapPoint\.x\s*\*\s*0\.55/);
  assert.match(stickerEngineSrc, /0\.70\s*\*\s*tapPoint\.x\s*\+\s*0\.30\s*\*\s*bubbleCenterX/);
  assert.match(stickerEngineSrc, /wallMargin\s*=\s*Math\.floor\(\(\s*3\s*\*\s*gridSize\s*\)\s*\/\s*256\s*\+\s*0\.5\)/);
  assert.match(stickerEngineSrc, /dualX\s*\|\|\s*dualY\s*\?\s*1\.52\s*:\s*1\.42/);
  assert.equal(/\?\s*1\.72\s*:\s*1\.60/.test(stickerEngineSrc), false);
  assert.match(stickerEngineSrc, /stage3EffArea\s*=\s*stage3\.area\s*\*\s*scale\s*\*\s*scale[\s\S]{0,120}?stage3Aspect\s*=/);
  assert.match(stickerEngineSrc, /0\.14\s*\*\s*oldSpan/);
  assert.match(stickerEngineSrc, /0\.60\s*\*\s*roiCx\s*\+\s*0\.40\s*\*\s*clamp\(/);

  const renderNaturalBlock = extractFunctionBlock(stickerEngineSrc, 'export function renderNaturalBubbleSticker(', 'renderNaturalBubbleSticker');
  assertTokensInOrder(
    renderNaturalBlock,
    ['wasm.buildMicroUNetInputRgbaV4(', 'wasm.forwardV4('],
    'renderNaturalBubbleSticker v4 inference'
  );
  assertTokensInOrder(
    renderNaturalBlock,
    ['wasm.extractTightBoundsV4(', 'wasm.extractTightBubbleBoundsClipped(', 'wasm.applyGuidedStickerCutoutDualClipped('],
    'renderNaturalBubbleSticker Stage-3/4 delegation'
  );

  const manualCapsuleIdx = stickerEngineSrc.indexOf('function renderManualRoundedCapsuleSticker(');
  assert.ok(manualCapsuleIdx >= 0);
  const manualCapsuleBraceIdx = stickerEngineSrc.indexOf('{', manualCapsuleIdx);
  const manualCapsuleSig = stickerEngineSrc.slice(manualCapsuleIdx, manualCapsuleBraceIdx);
  const manualCapsuleBlock = extractBalancedBlockFrom(stickerEngineSrc, manualCapsuleBraceIdx);
  assert.match(manualCapsuleSig, /\bprobNeckWall\b/);
  assert.ok(
    manualCapsuleBlock.includes('return {') && manualCapsuleBlock.includes('probNeckWall'),
    'renderManualRoundedCapsuleSticker must preserve probNeckWall in its return payload'
  );

  // Hardware/WASM SIMD admission gate in Types + QuickControl + Settings
  const typesCodeOnly = stripCLikeComments(fs.readFileSync(path.join(HOST_DIR, 'BubbleDetectorTypes.ts'), 'utf8'));
  assert.match(typesCodeOnly, /MABM_ARCH_V4_ID\s*=\s*4\b/);
  assert.match(typesCodeOnly, /MABM_MAX_INPUT_SIZE\s*=\s*384\b/);
  assert.match(typesCodeOnly, /export\s+function\s+computeArch4MabmParamCounts\s*\(/);
  assert.match(
    typesCodeOnly,
    /0,\s*97,\s*115,\s*109,\s*1,\s*0,\s*0,\s*0,\s*1,\s*5,\s*1,\s*96,\s*0,\s*1,\s*123,\s*3,\s*2,\s*1,\s*0,\s*10,\s*10,\s*1,\s*8,\s*0,\s*65,\s*0,\s*253,\s*15,\s*253,\s*98,\s*11/
  );
  assert.match(typesCodeOnly, /MIN_BUBBLE_DEVICE_MEMORY_GB\s*=\s*2\b/);
  assert.match(typesCodeOnly, /DEFAULT_BUBBLE_SETTINGS[\s\S]{0,160}?enabled:\s*false/);

  const quickControlSrc = stripCLikeComments(fs.readFileSync(path.join(HOST_DIR, 'ReaderBubbleQuickControl.tsx'), 'utf8'));
  assert.match(quickControlSrc, /if\s*\(\s*!isBubbleZoomHardwareSupported\s*\(\s*\)\s*\)\s*\{\s*return\s+null;\s*\}/);

  const settingsPanelSrc = stripCLikeComments(fs.readFileSync(path.join(HOST_DIR, 'ReaderBubbleSettings.tsx'), 'utf8'));
  assert.ok(
    settingsPanelSrc.includes('isBubbleZoomHardwareSupported()') && settingsPanelSrc.includes('BUBBLE_HARDWARE_UNSUPPORTED_MESSAGE'),
    'ReaderBubbleSettings must check isBubbleZoomHardwareSupported() and show Chinese unsupported notice'
  );
});

test('invariant: §6.9 ReaderBubbleMagnifier & SpinnerImage enforce 1A close, Rev44-P1-2 unfiltered bitmap decoupling, 3B-P1-1 disable cleanup & 4A blank pass-through', () => {
  const applyHost = fs.readFileSync(APPLY_HOST_PATH, 'utf8');
  const magnifierSrc = fs.readFileSync(path.join(HOST_DIR, 'ReaderBubbleMagnifier.tsx'), 'utf8');
  const magnifierCodeOnly = stripCLikeComments(magnifierSrc);

  // 1A deterministic close & Rev44-P1-2 invert decoupling
  assert.equal(magnifierSrc.includes('trySwitchToBubbleAt'), false, 'ReaderBubbleMagnifier must remove trySwitchToBubbleAt');
  assert.match(magnifierSrc, /const\s+handleBackdropClick\s*=\s*\(\s*\)\s*=>\s*\{\s*if\s*\(!popup\)\s*return;\s*close\(\);\s*\};/);
  assert.match(magnifierSrc, /dataset\.readerHasInvert\s*===\s*['"]true['"]/);
  assert.match(magnifierSrc, /activeCanvas\.style\.filter\s*=\s*['"]['"]/);
  assert.match(magnifierSrc, /setBubbleMagnifierEnabled\s*\(\s*settings\.enabled\s*\)/);
  assert.match(magnifierSrc, /\blocalReqSeqRef\b/);
  assert.match(magnifierSrc, /putImageData\s*\(/);
  assert.match(magnifierSrc, /activeCanvas\.dataset\.readerBubbleTightRect\s*=[\s\S]{0,200}?activeCanvas\.dataset\.readerBubblePads\s*=/);
  assert.match(magnifierSrc, /export\s+function\s+createHoverToZoomController\b/);
  assert.match(magnifierSrc, /\[data-reader-bubble-backdrop="true"\],\s*\[data-reader-bubble-popup="true"\]/);

  // 3B-P1-1 SpinnerImage ImageBitmap lifecycle & disable broadcast in extracted host patch modules
  const spinnerPatchSrc = [
    fs.readFileSync(path.join(HOST_DIR, 'patches/SpinnerImage.tsx'), 'utf8'),
    fs.readFileSync(path.join(HOST_DIR, 'patches/SpinnerImageHostHook.ts'), 'utf8'),
    fs.readFileSync(path.join(HOST_DIR, 'patches/ReaderPageHostHook.ts'), 'utf8'),
    applyHost,
  ].join('\n');
  assert.match(spinnerPatchSrc, /data-reader-has-invert/);
  assert.match(spinnerPatchSrc, /registerUnfilteredPageSource\s*\(/);
  assert.match(spinnerPatchSrc, /const\s+bubbleEnabled\s*=\s*useReaderSettingsStore\(\s*\(state\)\s*=>\s*Boolean\(\s*state\.bubbleMagnifier\?\.value\?\.enabled\s*\)\s*\)/);
  assert.match(spinnerPatchSrc, /dataBubbleEnabled=\{(?:host\.)?bubbleEnabled\}/);
  assert.match(spinnerPatchSrc, /canUseBubbleMagnifier\s*\(\s*\)\s*&&\s*!bubbleBusForcedOff\s*&&\s*Boolean\(\s*dataBubbleEnabled/);

  const releaseBitmapBlock = extractFunctionBlock(spinnerPatchSrc, 'const releaseUnfilteredBitmap = useCallback(', 'releaseUnfilteredBitmap');
  assert.match(releaseBitmapBlock, /current\.bitmap\.close\s*\(\s*\)/);

  const captureBitmapBlock = extractFunctionBlock(spinnerPatchSrc, 'const captureUnfilteredBitmap = useCallback(', 'captureUnfilteredBitmap');
  assert.match(captureBitmapBlock, /!bubbleEnabled\s*\|\|\s*!bubbleEnabledRef\.current/);
  assert.match(captureBitmapBlock, /!bubbleEnabledRef\.current/);
  assert.match(captureBitmapBlock, /bmp\.close\s*\(\s*\)/);

  const subEnableBlock = extractFunctionBlock(spinnerPatchSrc, 'subscribeBubbleMagnifierEnabled((enabled) => {', 'subscribeBubbleMagnifierEnabled');
  assertTokensInOrder(subEnableBlock, ['if (!enabled)', 'releaseUnfilteredBitmap()'], 'SpinnerImage subscribeBubbleMagnifierEnabled');

  // 3B-P2-1 lazy step guard
  const nextPopupIdx = magnifierCodeOnly.indexOf('const nextPopup = resolveLazyStepPopupState(');
  assert.ok(nextPopupIdx >= 0, 'ReaderBubbleMagnifier must invoke resolveLazyStepPopupState');
  const nextPopupArgs = extractBalancedParensFrom(magnifierCodeOnly, magnifierCodeOnly.indexOf('(', nextPopupIdx));
  assert.ok(nextPopupArgs);
  const afterNextPopup = magnifierCodeOnly.slice(nextPopupIdx + 'const nextPopup = resolveLazyStepPopupState'.length + nextPopupArgs.length, nextPopupIdx + 'const nextPopup = resolveLazyStepPopupState'.length + nextPopupArgs.length + 220);
  assert.match(afterNextPopup, /if\s*\(\s*!nextPopup\s*\)\s*return;\s*clearSingleClickCloseTimer\s*\(\s*\);\s*setStickerZoomOverride\s*\(\s*null\s*\)/);

  // Session-level committedToken visibility & Rev441-P1-3 stepping anchor
  const magnifierComponentIdx = magnifierCodeOnly.indexOf('export const ReaderBubbleMagnifier =');
  assert.ok(magnifierComponentIdx >= 0);
  const magnifierComponentBody = magnifierCodeOnly.slice(magnifierComponentIdx);
  assert.equal(
    /\bexport\s+function\s+(?:isNaturalStickerSessionVisible|resolveStage3RejectionAction|remapLastValidBubbleIndex)\b/.test(magnifierComponentBody),
    false
  );
  assert.match(magnifierComponentBody, /const\s+\[committedToken,\s*setCommittedToken\]\s*=\s*useState<string>\(\s*''\s*\)/);
  assert.match(magnifierComponentBody, /const\s+isStickerSessionCommitted\s*=\s*isNaturalStickerSessionVisible\s*\(/);
  assert.match(magnifierComponentBody, /=\s*resolveStage3RejectionAction\s*\(/);
  assert.match(magnifierComponentBody, /const\s+lastValidBubbleRef\s*=\s*useRef<BubbleCandidate\s*\|\s*null>\(\s*null\s*\)/);
  assert.match(magnifierComponentBody, /=\s*remapLastValidBubbleIndex\s*\(/);
  assert.match(magnifierComponentBody, /=\s*resolveDisplayedNaturalStickerState\s*\(/);
  assert.match(magnifierComponentBody, /bubbleCenterPoint\s*\(/);

  const backdropIdx = magnifierComponentBody.indexOf('data-reader-bubble-backdrop="true"');
  assert.ok(backdropIdx >= 0);
  const backdropSx = extractBalancedBlockFrom(magnifierComponentBody, magnifierComponentBody.indexOf('sx={{', backdropIdx) + 4);
  assert.match(backdropSx, /opacity:\s*isStickerSessionCommitted\s*\?\s*1\s*:\s*0/);
  assert.match(backdropSx, /pointerEvents:\s*isStickerSessionCommitted\s*\?\s*'auto'\s*:\s*'none'/);

  const sourceBoxIdx = magnifierComponentBody.indexOf('data-reader-bubble-source="true"');
  assert.ok(sourceBoxIdx >= 0);
  const sourceBoxSx = extractBalancedBlockFrom(magnifierComponentBody, magnifierComponentBody.indexOf('sx={{', sourceBoxIdx) + 4);
  assert.match(sourceBoxSx, /opacity:\s*isStickerSessionCommitted\s*\?/);

  const capsuleRadiusIdx = magnifierComponentBody.indexOf("borderRadius: '999px'");
  assert.ok(capsuleRadiusIdx >= 0);
  const capsuleSx = extractBalancedBlockFrom(magnifierComponentBody, magnifierComponentBody.lastIndexOf('sx={{', capsuleRadiusIdx) + 4);
  assert.match(capsuleSx, /opacity:\s*isStickerSessionCommitted\s*\?\s*0\.92\s*:\s*0/);
  assert.match(capsuleSx, /pointerEvents:\s*isStickerSessionCommitted\s*\?\s*'auto'\s*:\s*'none'/);

  const rejectionFnBody = extractFunctionBlock(magnifierComponentBody, 'const handleStage3NullRejection =', 'handleStage3NullRejection');
  assert.match(rejectionFnBody, /syncLastValidAnchorToList\s*\(/);
  assert.match(rejectionFnBody, /=\s*resolveStage3RejectionAction\s*\(/);
  assert.equal(rejectionFnBody.includes('clearSingleClickCloseTimer('), false);

  // 4A long-press / right-click blank pass-through & default allowFallback: false
  const openLocalIdx = magnifierComponentBody.indexOf('const openLocalAt = useCallback(');
  assert.ok(openLocalIdx >= 0);
  const openLocalBlock = extractBalancedBlockFrom(
    magnifierComponentBody,
    magnifierComponentBody.indexOf('{', magnifierComponentBody.indexOf('=>', openLocalIdx))
  );
  assert.match(openLocalBlock, /const\s+allowFallback\s*=\s*options\?\.allowFallback\s*===\s*true\s*;/);
  assert.match(openLocalBlock, /bubble\.score\s*<=\s*LONG_PRESS_LOCAL_CANDIDATE_MIN_SCORE/);
  assert.equal(/allowFallback\s*:\s*true\b/.test(openLocalBlock), false);

  const toggleCenterBlock = extractFunctionBlock(magnifierComponentBody, 'const toggleAtViewportCenter = useCallback(', 'toggleAtViewportCenter');
  assert.match(toggleCenterBlock, /openLocalAt\([\s\S]{0,80}?allowFallback:\s*true/);
  assert.equal((magnifierComponentBody.match(/allowFallback\s*:\s*true\b/g) || []).length, 1);

  const ctxMenuBlock = extractFunctionBlock(magnifierComponentBody, 'const handleContextMenu =', 'handleContextMenu');
  assert.match(ctxMenuBlock, /probeLocalBubbleCandidateSync\s*\(/);
  const notHitPos = ctxMenuBlock.search(/if\s*\(\s*!hit\s*\)\s*return;/);
  const preventPos = ctxMenuBlock.indexOf('event.preventDefault()');
  assert.ok(notHitPos >= 0 && preventPos > notHitPos);

  const touchEndBlock = extractFunctionBlock(magnifierComponentBody, 'const handleTouchEnd =', 'handleTouchEnd');
  assert.match(touchEndBlock, /suppressBubbleClickFor\(\s*800\s*\)[\s\S]{0,80}?suppressBubbleSwipeFor\(\s*900\s*\)/);

  const swipe = fs.readFileSync(path.join(HOST_DIR, 'ReaderSwipeGesture.ts'), 'utf8');
  assert.match(swipe, /export\s+function\s+suppressReaderSwipeFor\s*\(/);
  for (const key of ["'Escape'", "'ArrowLeft'", "'ArrowRight'"]) {
    assert.equal(magnifierSrc.includes(key), true, `ReaderBubbleMagnifier must handle ${key}`);
  }
  assert.match(magnifierSrc, /stopPropagation\s*\(/);
});

test('invariant: §3.7 KomgaHostBridge & shelf pending progress enforce beacon handoff, 3-state reconciliation & anti-rollback headers', () => {
  const bridgeSrc = fs.readFileSync(path.join(HOST_DIR, 'ReaderProgressAndStorageSync.ts'), 'utf8');
  assert.match(bridgeSrc, /navigator\.sendBeacon\s*\(/);
  assert.match(bridgeSrc, /\/read-progress\/beacon\?u=/);

  const trySendBeaconIdx = bridgeSrc.indexOf('public trySendProgressBeacon(');
  const flushAllIdx = bridgeSrc.indexOf('public flushAllProgress(', trySendBeaconIdx);
  assert.ok(trySendBeaconIdx >= 0 && flushAllIdx > trySendBeaconIdx);
  const trySendBeaconBody = bridgeSrc.slice(trySendBeaconIdx, flushAllIdx);
  assert.match(trySendBeaconBody, /markLocalPendingProgressBeaconQueued\s*\(/);
  assert.equal(trySendBeaconBody.includes('removeLocalPendingProgress('), false);
  assert.match(trySendBeaconBody, /clearLegacySessionPendingProgress\s*\(/);

  assert.match(bridgeSrc, /beaconQueuedAt:\s*now/);
  assert.match(bridgeSrc, /X-FK115-Progress-Baseline-Updated-At/);
  assert.match(bridgeSrc, /X-FK115-Progress-Client-Updated-At/);
  assert.match(bridgeSrc, /reconcileLocalPendingProgressWithBook\s*\(/);
  assert.match(bridgeSrc, /rp\?\.lastModified\s*\|\|\s*rp\?\.readDate/);

  const beaconHandoffBlock = extractFunctionBlock(bridgeSrc, 'if (this.trySendProgressBeacon(bookId, latest))', 'flushAllProgress beacon handoff');
  assertTokensInOrder(
    beaconHandoffBlock,
    ['superseded.entry.sequence < latest.sequence', 'superseded.controller.abort()', 'this.notifyProgressDrained(write)'],
    'KomgaHostBridge flushAllProgress beacon handoff'
  );

  const initUiSrc = fs.readFileSync(path.join(UI_SRC_DIR, '90-cover-loader-and-init.js'), 'utf8');
  assert.match(initUiSrc, /PENDING_BEACON_BADGE_GRACE_MS\s*=\s*1500/);
  assert.match(initUiSrc, /PENDING_SERVER_BASELINE_TOLERANCE_MS\s*=\s*1000/);
  assert.match(initUiSrc, /PENDING_SERVER_NEWER_TOLERANCE_MS\s*=\s*2000/);
  assert.match(initUiSrc, /X-FK115-Progress-Baseline-Updated-At/);
  assert.match(initUiSrc, /X-FK115-Progress-Client-Updated-At/);

  const mergePendingBlock = extractFunctionBlock(initUiSrc, 'function mergePendingBookProgress(', 'mergePendingBookProgress');
  assert.match(mergePendingBlock, /removePendingIfUnchanged\s*\(/);
});

test('invariant: §6.9/§6.11/§2.7 invariants headings, progress.e2e.py zero WebKit skip & apply-host.py per-series settings/i18n wiring', () => {
  const applyHost = fs.readFileSync(APPLY_HOST_PATH, 'utf8');
  const invariantsLedger = readInvariantsLedger();

  assert.match(invariantsLedger, /^###\s+2\.7\s+/m, 'docs/INVARIANTS.md must define §2.7 section heading');

  // Verify §6.9, §6.11 and §6.15 section headings and non-overlapping boundaries exist.
  const section69 = extractMarkdownSection(invariantsLedger, '6.9');
  const section611 = extractMarkdownSection(invariantsLedger, '6.11');
  const section615 = extractMarkdownSection(invariantsLedger, '6.15');
  assert.equal(/\n###\s+/.test(section69), false);
  assert.equal(/\n###\s+/.test(section611), false);
  assert.equal(/\n###\s+/.test(section615), false);
  assert.equal(/^###\s+6\.(?:10|11)\b/m.test(section69), false);
  assert.equal(/^###\s+6\.12\b/m.test(section611), false);

  const progressE2E = fs.readFileSync(path.join(REPO_ROOT, 'web/reader/progress.e2e.py'), 'utf8');
  assert.equal(
    progressE2E.includes('SKIP (webkit Linux engine cancels non-beacon PATCH keepalive'),
    false,
    'web/reader/progress.e2e.py must not keep the legacy WebKit pagehide SKIP bypass (Pro-Test-3)'
  );

  // apply-host.py + patches/ per-series bubble settings, click interception & i18n wiring
  const patchDir = path.join(HOST_DIR, 'patches');
  const patchSources = fs.readdirSync(patchDir)
    .filter((f) => /\.(?:ts|tsx)$/.test(f))
    .map((f) => fs.readFileSync(path.join(patchDir, f), 'utf8'))
    .join('\n');
  const applyHostAndPatches = applyHost + '\n' + patchSources;
  assert.match(applyHost, /src\/features\/metadata\/Metadata\.constants\.ts/, 'apply-host.py must patch Metadata.constants.ts for APP_METADATA.bubbleMagnifier');
  const bubbleMetaBlock = extractFunctionBlock(applyHost, 'bubbleMagnifier: {', 'APP_METADATA.bubbleMagnifier');
  assert.match(bubbleMetaBlock, /\bsanitizeBubbleSettings\b/, 'APP_METADATA.bubbleMagnifier must sanitize converted metadata');
  assert.match(applyHost, /src\/features\/reader\/settings\/ReaderSettingsMetadata\.ts/);
  assert.match(applyHost, /bubbleMagnifier:\s*JSON\.stringify\(\s*settings\.bubbleMagnifier/);
  assert.match(applyHost, /consumeBubbleClick/);
  assert.match(applyHostAndPatches, /data-reader-page-image/);
  assert.match(applyHostAndPatches, /bubbleMagnifier:\s*DEFAULT_BUBBLE_SETTINGS/);

  // bubbleMagnifier is per-series only and must never be added to GLOBAL_READER_SETTING_OBJECT.
  const globalRe = /\bGLOBAL_READER_SETTING_OBJECT\b/g;
  let globalMatch;
  while ((globalMatch = globalRe.exec(applyHost)) !== null) {
    const idx = globalMatch.index;
    const prefix = applyHost.slice(Math.max(0, idx - 2500), idx);
    const callIdx = prefix.lastIndexOf('replace_exact(');
    let block;
    if (callIdx >= 0) {
      const start = Math.max(0, idx - 2500) + callIdx;
      let parenDepth = 0;
      let end = Math.min(applyHost.length, idx + 1200);
      let inTripleDouble = false;
      let inTripleSingle = false;
      for (let i = start; i < applyHost.length; i += 1) {
        if (!inTripleSingle && applyHost.startsWith('"""', i)) {
          inTripleDouble = !inTripleDouble;
          i += 2;
          continue;
        }
        if (!inTripleDouble && applyHost.startsWith("'''", i)) {
          inTripleSingle = !inTripleSingle;
          i += 2;
          continue;
        }
        if (inTripleDouble || inTripleSingle) continue;
        const ch = applyHost[i];
        if (ch === '(') parenDepth += 1;
        else if (ch === ')') {
          parenDepth -= 1;
          if (parenDepth === 0) {
            end = i + 1;
            break;
          }
        }
      }
      block = applyHost.slice(start, end);
    } else {
      block = applyHost.slice(Math.max(0, idx - 200), Math.min(applyHost.length, idx + 800));
    }
    assert.equal(
      /\bbubbleMagnifier\b/.test(block),
      false,
      'bubbleMagnifier is per-series only and must not be added to GLOBAL_READER_SETTING_OBJECT'
    );
  }

  assert.match(applyHost, /\.glob\(\s*["']\*\.po["']\s*\)/);
  assert.equal(
    applyHost.includes('("Bubble", "气泡")') && applyHost.includes('("Magnify bubble", "气泡放大")'),
    true
  );
  assert.equal(
    applyHost.includes('("Bubble", "氣泡")') && applyHost.includes('("Magnify bubble", "氣泡放大")'),
    true
  );
  assert.equal(applyHost.includes('translations.get(msgid, msgid)'), true);
});

test('invariant: §6.10/§6.11 Android JNI Application.mk maintains APP_STL := none and C++17 cores forbid STL/JNI/Android headers', () => {
  const appMkPath = path.join(REPO_ROOT, 'android/app/src/main/jni/Application.mk');
  const appMk = fs.readFileSync(appMkPath, 'utf8').replace(/#[^\n]*/g, '');
  assert.match(
    appMk,
    /^\s*APP_STL\s*:=\s*none\s*$/m,
    'android/app/src/main/jni/Application.mk must keep APP_STL := none'
  );
  assert.equal(
    /\bc\+\+_(?:shared|static)\b/.test(appMk),
    false,
    'Application.mk must never introduce c++_shared or c++_static'
  );

  const coreFiles = [
    'spatial_filter_core.h',
    'spatial_filter_core.cpp',
    'color_lut_core.h',
    'color_lut_core.cpp',
    'bubble_detector_core.h',
    'bubble_detector_core.cpp',
    'bubble_micro_unet_core.h',
    'bubble_micro_unet_core.cpp',
  ];
  const forbiddenIncludes = [
    /#\s*include\s*<\s*vector\s*>/,
    /#\s*include\s*<\s*string\s*>/,
    /#\s*include\s*<\s*algorithm\s*>/,
    /#\s*include\s*<\s*jni\.h\s*>/,
    /#\s*include\s*<\s*android\//,
  ];
  for (const name of coreFiles) {
    const filePath = path.join(REPO_ROOT, 'android/app/src/main/jni', name);
    const codeOnly = stripCLikeComments(fs.readFileSync(filePath, 'utf8'));
    for (const pattern of forbiddenIncludes) {
      assert.equal(
        pattern.test(codeOnly),
        false,
        `${name} must remain zero-STL & host-compilable (forbidden include ${pattern})`
      );
    }
  }
});

test('invariant: §6.10 MangaAgslColorEffect.kt stays isolated with @RequiresApi(33), pm.a early-exit, and zero layout(color)', () => {
  const agslPath = path.join(
    REPO_ROOT,
    'android/app/src/main/java/io/github/xjogger/fakekomga115/reader/viewer/MangaAgslColorEffect.kt'
  );
  const src = fs.readFileSync(agslPath, 'utf8');
  const codeOnly = stripCLikeComments(src);

  assert.match(
    codeOnly,
    /@RequiresApi\(\s*(?:Build\.VERSION_CODES\.TIRAMISU|33)\s*\)\s*(?:internal\s+)?object\s+MangaAgslColorEffect\b/,
    'MangaAgslColorEffect.kt must annotate MangaAgslColorEffect with @RequiresApi(Build.VERSION_CODES.TIRAMISU / 33)'
  );

  const shaderAnchor = src.indexOf('const val AGSL_SOURCE');
  assert.ok(shaderAnchor >= 0, 'MangaAgslColorEffect.kt must define AGSL_SOURCE');
  const tripleStart = src.indexOf('"""', shaderAnchor);
  const tripleEnd = src.indexOf('"""', tripleStart + 3);
  assert.ok(tripleStart >= 0 && tripleEnd > tripleStart, 'AGSL_SOURCE must be a triple-quoted string');
  const shaderCode = stripCLikeComments(src.slice(tripleStart + 3, tripleEnd));

  assert.match(
    shaderCode,
    /if\s*\(\s*pm\.a\s*<=\s*1e-4\s*\)/,
    'MangaAgslColorEffect AGSL_SOURCE must enforce transparent early-exit (pm.a <= 1e-4)'
  );
  assert.equal(
    /\blayout\s*\(\s*color\s*\)/.test(shaderCode),
    false,
    'MangaAgslColorEffect AGSL_SOURCE must never use layout(color) on uLevelLut or color uniforms'
  );
  assert.equal(
    /\blayout\s*\(\s*color\s*\)/.test(codeOnly),
    false,
    'MangaAgslColorEffect.kt code must never use layout(color)'
  );
  assert.match(
    shaderCode,
    /uLevelLut\.eval\(\s*float2\([^)]*\*\s*255\.0\s*\+\s*0\.5\s*,\s*0\.5\s*\)\s*\)/,
    'MangaAgslColorEffect must sample 256x1 uLevelLut at exact pixel centers (* 255.0 + 0.5, 0.5)'
  );
});

test('invariant: §6.11 ReaderPageStore.openCachedOnly and BubbleDetectionCoordinator enforce zero-network read-only pixel bounds', () => {
  const storePath = path.join(
    REPO_ROOT,
    'android/app/src/main/java/io/github/xjogger/fakekomga115/reader/data/ReaderPageStore.kt'
  );
  const storeSrc = fs.readFileSync(storePath, 'utf8');
  const openCachedIdx = storeSrc.indexOf('suspend fun openCachedOnly(');
  assert.ok(openCachedIdx >= 0, 'ReaderPageStore.kt must define openCachedOnly');
  const withCtxIdx = storeSrc.indexOf('withContext(', openCachedIdx);
  assert.ok(withCtxIdx > openCachedIdx, 'openCachedOnly must wrap body in withContext(...)');
  const braceStart = storeSrc.indexOf('{', withCtxIdx);
  const openCachedBody = extractBalancedBlockFrom(storeSrc, braceStart);
  assert.ok(openCachedBody, 'ReaderPageStore.openCachedOnly body must have balanced braces');
  const openCachedCode = stripCLikeComments(openCachedBody);

  for (const forbidden of [/\bdownload/i, /\bfetch/i, /\bapi\./, /\bOkHttpClient\b/, /\bopenFile\s*\(/, /\binFlight\b/]) {
    assert.equal(
      forbidden.test(openCachedCode),
      false,
      `ReaderPageStore.openCachedOnly must remain pure local cache lookup without ${forbidden}`
    );
  }

  const coordPath = path.join(
    REPO_ROOT,
    'android/app/src/main/java/io/github/xjogger/fakekomga115/reader/bubble/BubbleDetectionCoordinator.kt'
  );
  const coordCode = stripCLikeComments(fs.readFileSync(coordPath, 'utf8'));
  for (const forbidden of [/\bReaderApi\b/, /\bOkHttpClient\b/, /\.open\s*\(/]) {
    assert.equal(
      forbidden.test(coordCode),
      false,
      `BubbleDetectionCoordinator.kt must never reference ${forbidden}; use openCachedOnly / RetainedBitmap`
    );
  }
  assert.match(coordCode, /\bopenCachedOnly\b/, 'BubbleDetectionCoordinator must read cached files via openCachedOnly');
  assert.match(coordCode, /\bRetainedBitmap\b/, 'BubbleDetectionCoordinator must lease display pixels via RetainedBitmap');
});

test('invariant: §6.9 BubbleDetectionService enforces per-image WeakMap generation and never falls back to sync CV on cancel/supersede', () => {
  const servicePath = path.join(HOST_DIR, 'BubbleDetectionService.ts');
  const service = fs.readFileSync(servicePath, 'utf8');

  assert.match(
    service,
    /new\s+WeakMap<\s*HTMLImageElement\s*,\s*number\s*>\s*\(\s*\)/,
    'BubbleDetectionService must track per-image generation via WeakMap<HTMLImageElement, number>'
  );
  assert.match(
    service,
    /export\s+class\s+BubbleSupersededError\s+extends\s+Error\b/,
    'BubbleDetectionService must define a dedicated BubbleSupersededError cancellation error class'
  );

  // Every catch block that falls back to main-thread WASM must exit early on BubbleSupersededError / stale.
  const catchRe = /catch\s*\(\s*(\w+)\s*\)\s*\{/g;
  let checkedFallbacks = 0;
  let match;
  while ((match = catchRe.exec(service)) !== null) {
    const block = extractBalancedBlockFrom(service, match.index + match[0].length - 1);
    assert.ok(block, 'catch block in BubbleDetectionService must be balanced');
    const fallbackMatch = /\b(?:detectWithMainThreadWasm|detectLocalSeedRgba)\s*\(/.exec(block);
    if (fallbackMatch) {
      checkedFallbacks += 1;
      const beforeFallback = block.slice(0, fallbackMatch.index);
      const errVar = match[1];
      const guardRe = new RegExp(`if\\s*\\([^\\n]*isSupersededError\\s*\\(\\s*${errVar}\\s*\\)[^\\n]*\\)\\s*return\\b`);
      assert.match(
        beforeFallback,
        guardRe,
        'catch block falling back to main-thread WASM must immediately return on BubbleSupersededError before running sync WASM'
      );
    }
  }
  assert.ok(
    checkedFallbacks >= 2,
    `expected at least 2 worker-to-main-thread fallback catch blocks (band + local), checked ${checkedFallbacks}`
  );
});

test('invariant: §6.7/§6.10/§6.11 filter golden fixture matches export-filter-golden.cjs and INVARIANTS.md documents §6.10 and §6.11', () => {
  const goldenPath = path.join(REPO_ROOT, 'tests/fixtures/manga-filter-golden.json');
  assert.equal(fs.existsSync(goldenPath), true, 'tests/fixtures/manga-filter-golden.json must exist');
  const golden = JSON.parse(fs.readFileSync(goldenPath, 'utf8'));
  assert.equal(golden.schemaVersion, 1, 'manga-filter-golden.json must declare schemaVersion 1');
  assert.equal(
    golden.generator,
    'scripts/export-filter-golden.cjs',
    'manga-filter-golden.json generator must match scripts/export-filter-golden.cjs'
  );
  assert.ok(Object.keys(golden.presets || {}).length > 0, 'manga-filter-golden.json must include presets');
  assert.ok(Array.isArray(golden.levelLutCases) && golden.levelLutCases.length > 0, 'levelLutCases must be non-empty');
  assert.ok(Array.isArray(golden.colorCases) && golden.colorCases.length > 0, 'colorCases must be non-empty');
  assert.ok(Array.isArray(golden.spatialCases) && golden.spatialCases.length > 0, 'spatialCases must be non-empty');

  const nodeMajor = Number(process.versions.node.split('.')[0]);
  const exportArgs = nodeMajor === 22
    ? ['--experimental-strip-types', path.join(REPO_ROOT, 'scripts/export-filter-golden.cjs'), '--check']
    : [path.join(REPO_ROOT, 'scripts/export-filter-golden.cjs'), '--check'];
  const checkOut = execFileSync(
    process.execPath,
    exportArgs,
    { cwd: REPO_ROOT, encoding: 'utf8' }
  );
  assert.match(checkOut, /\bOK:/, 'export-filter-golden.cjs --check must report OK (zero drift)');

  const invariantsDoc = readInvariantsLedger();
  assert.match(invariantsDoc, /^###\s+6\.10\s+/m, 'docs/INVARIANTS.md must define §6.10 section heading');
  assert.match(invariantsDoc, /^###\s+6\.11\s+/m, 'docs/INVARIANTS.md must define §6.11 section heading');
});

test('invariant: §6.12 Android dual-flavor physical isolation, minSdk 23 TLS/NDK boundaries, B&W icons, and VeraDroid refresh order', () => {
  const mainJavaDir = path.join(REPO_ROOT, 'android/app/src/main/java');
  const einkJavaDir = path.join(REPO_ROOT, 'android/app/src/eink/java');
  const mainFiles = listSourceFilesRecursive(mainJavaDir, ['.java', '.kt']);
  const einkFiles = listSourceFilesRecursive(einkJavaDir, ['.java', '.kt']);
  assert.ok(mainFiles.length > 0, 'android/app/src/main/java must contain source files');
  assert.ok(einkFiles.length > 0, 'android/app/src/eink/java must contain source files');

  const forbiddenSourcePatterns = [
    { name: 'android.webkit', re: /\bandroid\.webkit\b/ },
    { name: 'import mobile.', re: /\bimport\s+mobile\./ },
    { name: 'LazyVerticalGrid', re: /\bLazyVerticalGrid\b/ },
    { name: 'ripple(', re: /\bripple\s*\(/ },
    { name: 'java.nio.file', re: /\bjava\.nio\.file\b/ },
    { name: 'Color.luminance(', re: /\bColor\.luminance\s*\(/ },
    { name: '.parameterCount', re: /\.parameterCount\b/ },
    { name: 'Signature.getInstance("Ed25519")', re: /Signature\.getInstance\s*\(\s*"Ed25519"\s*\)/ },
  ];

  for (const filePath of [...mainFiles, ...einkFiles]) {
    const rel = path.relative(REPO_ROOT, filePath);
    const codeOnly = stripCLikeComments(fs.readFileSync(filePath, 'utf8'));
    for (const { name, re } of forbiddenSourcePatterns) {
      assert.equal(
        re.test(codeOnly),
        false,
        `${rel} violates §6.12 minSdk 23 / zero-WebView / monochrome gate (found forbidden ${name})`
      );
    }
  }

  const updaterPath = path.join(
    REPO_ROOT,
    'android/app/src/main/java/io/github/xjogger/fakekomga115/updater/GitHubApkUpdater.java'
  );
  const updaterRaw = fs.readFileSync(updaterPath, 'utf8');
  const updaterCode = stripCLikeComments(updaterRaw);
  assert.equal(updaterCode.includes('"mangaalpha-arm64.apk"'), false);
  assert.match(updaterCode, /\bBuildConfig\.UPDATER_APK_ASSET\b/);
  assert.match(updaterCode, /\bServerHttp\.publicHttpsClient\s*\(\s*\)/);
  assert.match(updaterCode, /\bshouldDegradeTagApiError\s*\(/);
  assert.match(updaterCode, /\bdiscoveryHttpClient\s*\(\s*\)/);
  assert.match(updaterCode, /\.readTimeout\s*\(\s*12\s*,\s*TimeUnit\.SECONDS\s*\)/);

  // Download host whitelists (releaseAsset & assetRequest) must strictly exclude malpha.cc (§6.12).
  for (const fnSig of [
    /static\s+URI\s+releaseAsset\s*\([^)]*\)[^{]*\{/,
    /private\s+static\s+Response\s+assetRequest\s*\([^)]*\)[^{]*\{/,
  ]) {
    const m = fnSig.exec(updaterCode);
    assert.ok(m, `GitHubApkUpdater.java missing download host whitelist method matching ${fnSig}`);
    const body = extractBalancedBlockFrom(updaterCode, m.index + m[0].length - 1);
    assert.ok(body && body.length > 0, `failed to extract balanced body for ${fnSig}`);
    assert.equal(
      body.toLowerCase().includes('malpha.cc'),
      false,
      `GitHubApkUpdater download host whitelist (${fnSig}) must NEVER contain malpha.cc (§6.12)`
    );
  }

  // Domain 3 (dl.malpha.cc) must be isolated in dedicated signedMirror* methods guarded by offline Ed25519 (§6.12).
  assert.match(updaterRaw, /DEFAULT_SIGNED_DOWNLOAD_MIRROR_BASE_URL\s*=\s*"https:\/\/dl\.malpha\.cc\/releases\/"/);
  assert.match(updaterCode, /SIGNED_DOWNLOAD_MIRROR_HOST\s*=\s*"dl\.malpha\.cc"/);
  assert.match(updaterCode, /\bsignedMirrorAssetUri\s*\(/);
  assert.match(updaterCode, /\bisAllowedSignedDownloadMirrorUri\s*\(/);
  assert.match(updaterCode, /\bsignedMirrorRequest\s*\(/);
  assert.match(updaterCode, /\bEd25519Verifier\.verifyReleaseManifest\s*\(/);
  assert.match(updaterCode, /\bEd25519Verifier\.isAllowedOfficialApkAsset\s*\(/);
  assert.match(updaterCode, /\bMAX_SIGNED_MIRROR_APK_BYTES\b/);
  {
    const m = /private\s+static\s+File\s+downloadFromSignedMirror\s*\([^)]*\)[^{]*\{/.exec(updaterCode);
    assert.ok(m, 'GitHubApkUpdater.java missing downloadFromSignedMirror');
    const body = extractBalancedBlockFrom(updaterCode, m.index + m[0].length - 1);
    assert.ok(body && body.length > 0, 'failed to extract balanced body for downloadFromSignedMirror');
    assert.match(body, /\bverifyReleaseManifestForDownload\s*\(/);
    assert.match(body, /\bMAX_SIGNED_MIRROR_APK_BYTES\b/);
  }

  // Pure BigInteger + SHA-512 Ed25519Verifier minSdk 23 gate: zero Signature.getInstance, zero java.util.Base64,
  // frozen production public key, and zero synthetic test keys in production trust ring (§6.12).
  const verifierPath = path.join(
    REPO_ROOT,
    'android/app/src/main/java/io/github/xjogger/fakekomga115/updater/Ed25519Verifier.java'
  );
  assert.equal(fs.existsSync(verifierPath), true, 'Ed25519Verifier.java must exist under android updater package');
  const verifierCode = stripCLikeComments(fs.readFileSync(verifierPath, 'utf8'));
  assert.equal(/\bSignature\.getInstance\b/.test(verifierCode), false, 'Ed25519Verifier must not call java.security.Signature.getInstance');
  assert.equal(/\bjava\.util\.Base64\b/.test(verifierCode), false, 'Ed25519Verifier must not use API 26+ java.util.Base64');
  assert.match(verifierCode, /\bBigInteger\b/);
  assert.match(verifierCode, /MessageDigest\.getInstance\s*\(\s*"SHA-512"\s*\)/);
  assert.match(verifierCode, /PRODUCTION_KEY_ID\s*=\s*"ma-rel-2026-01"/);
  assert.match(
    verifierCode,
    /0df87567b3446ab2f4f424d2bcc30b67f34a53cd1802f513b7f69f1b29be9ac1/
  );
  const releaseVectorsGolden = JSON.parse(
    fs.readFileSync(
      path.join(REPO_ROOT, 'tests/contracts/release_signing/ed25519_verification_vectors.golden.json'),
      'utf8'
    )
  );
  assert.equal(
    verifierCode.includes(releaseVectorsGolden.syntheticTestKey.publicKeyHex),
    false,
    'Ed25519Verifier production source must NEVER embed synthetic test public key'
  );
  assert.equal(
    verifierCode.includes(releaseVectorsGolden.syntheticTestKey.seedHex),
    false,
    'Ed25519Verifier production source must NEVER embed synthetic test private seed'
  );

  const appMk = fs
    .readFileSync(path.join(REPO_ROOT, 'android/app/src/main/jni/Application.mk'), 'utf8')
    .replace(/#[^\n]*/g, '');
  assert.match(appMk, /^\s*APP_PLATFORM\s*:=\s*android-23\s*$/m);
  assert.match(appMk, /^\s*APP_STL\s*:=\s*none\s*$/m);

  const androidMk = fs
    .readFileSync(path.join(REPO_ROOT, 'android/app/src/main/jni/Android.mk'), 'utf8')
    .replace(/#[^\n]*/g, '');
  assert.equal(androidMk.includes('-mcpu=cortex-a53'), false);
  assert.match(androidMk, /16384/);

  const pngMagic = Buffer.from([0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a]);
  const expectedDensities = [
    ['mdpi', 48],
    ['hdpi', 72],
    ['xhdpi', 96],
    ['xxhdpi', 144],
    ['xxxhdpi', 192],
  ];
  for (const [density, size] of expectedDensities) {
    const iconPath = path.join(REPO_ROOT, `android/app/src/eink/res/mipmap-${density}/ic_launcher.png`);
    assert.equal(fs.existsSync(iconPath), true, `missing e-ink launcher icon: mipmap-${density}/ic_launcher.png`);
    const buf = fs.readFileSync(iconPath);
    assert.ok(buf.length >= 26);
    assert.equal(buf.subarray(0, 8).equals(pngMagic), true);
    assert.equal(buf.subarray(12, 16).toString('ascii'), 'IHDR');
    assert.equal(buf.readUInt32BE(16), size);
    assert.equal(buf.readUInt32BE(20), size);
  }

  for (const pemName of ['isrg_root_x1.pem', 'isrg_root_x2.pem', 'gts_root_r1.pem', 'gts_root_r4.pem']) {
    const pemPath = path.join(
      REPO_ROOT,
      'android/app/src/main/resources/io/github/xjogger/fakekomga115/shell',
      pemName
    );
    assert.equal(fs.existsSync(pemPath), true, `missing bundled CA resource: ${pemName}`);
    const pem = fs.readFileSync(pemPath, 'utf8');
    assert.match(pem, /-----BEGIN CERTIFICATE-----/);
    assert.match(pem, /-----END CERTIFICATE-----/);
  }

  const refreshSrc = stripCLikeComments(
    fs.readFileSync(
      path.join(REPO_ROOT, 'android/app/src/main/java/io/github/xjogger/fakekomga115/reader/ui/EinkRefreshHelper.kt'),
      'utf8'
    )
  );
  assert.match(refreshSrc, /\bVERADROID_FULL_REFRESH_HINT\s*=\s*0x12\b/);
  const probesStart = refreshSrc.indexOf('fun vendorProbes(');
  assert.ok(probesStart >= 0);
  const probesSection = refreshSrc.slice(probesStart, probesStart + 1600);
  const idxOnyxFramework = probesSection.indexOf('onyxFrameworkRefresh(');
  const idxVeradroid = probesSection.indexOf('veradroidEpdHintRefresh(');
  const idxOnyxRegion = probesSection.indexOf('onyxRegionRefresh(');
  assert.ok(idxOnyxFramework >= 0 && idxVeradroid >= 0 && idxOnyxRegion >= 0);
  assert.ok(idxOnyxFramework < idxVeradroid && idxVeradroid < idxOnyxRegion);

  const invariantsDoc = readInvariantsLedger();
  assert.match(invariantsDoc, /^###\s+6\.12\s+/m, 'docs/INVARIANTS.md must define §6.12 section heading');
});

test('invariant: §6.9 real-manga bubble visual & conflict test scripts keep public repo zero-pollution and gitignore guards', () => {
  const gitignore = fs.readFileSync(path.join(REPO_ROOT, '.gitignore'), 'utf8');
  assert.match(gitignore, /^\.real-bubble-corpus\/$/m, '.gitignore must ignore .real-bubble-corpus/');
  assert.match(gitignore, /^real-bubble-report\*\/$/m, '.gitignore must ignore real-bubble-report*/');

  const invariantShardFiles = fs
    .readdirSync(path.join(REPO_ROOT, 'docs/invariants'))
    .filter((n) => n.endsWith('.md'))
    .sort()
    .map((n) => 'docs/invariants/' + n);
  assert.ok(invariantShardFiles.length > 0, 'docs/invariants must contain shard markdown files');

  const suiteFiles = [
    'scripts/bubble-corpus-annotator.py',
    'scripts/verify-real-bubble-suite.sh',
    'scripts/verify-android-real-bubble.sh',
    'scripts/lib/android_harness/real_bubble_runner.py',
    'scripts/lib/real_bubble_ratchet.py',
    'web/reader/real_bubble_visual.e2e.py',
    'web/reader/progress.e2e.py',
    'docs/INVARIANTS.md',
    ...invariantShardFiles,
    'internal/database/AGENTS.md',
    'internal/httpserver/AGENTS.md',
    'internal/httpserver/static/ui/AGENTS.md',
    'internal/bangumi/AGENTS.md',
    'internal/extmeta/AGENTS.md',
    'web/reader/AGENTS.md',
    'android/AGENTS.md',
    'android/app/src/main/jni/AGENTS.md',
    'scripts/AGENTS.md',
  ];
  // Construct patterns dynamically so the gate file itself stays free of private literals.
  const privateChecks = [
    { re: new RegExp('/home/' + 'tal\\b'), label: 'private home path' },
    { re: new RegExp('(?:^|[\\s\"\'(=:])/share/[A-Za-z0-9_.-]+/'), label: 'private NAS mount path' },
    { re: new RegExp('192\\.168\\.26\\.\\d+'), label: 'private LAN IP' },
    { re: new RegExp('\\b26' + '070\\b'), label: 'private control port' },
    {
      re: new RegExp(
        '\\u8dc3\\u52a8\\u9752\\u6625|\\u8df3\\u8dc3\\u548c\\u4e50\\u798f\\u978b|' +
          '\\u7b11\\u6ce2\\u51b2\\u5929|\\u7b11\\u6ce2\\u885d\\u5929|' +
          '\\u5f7b\\u591c\\u4e4b\\u6b4c|\\u5bbf\\u9189\\u72d7'
      ),
      label: 'real manga title or dialogue',
    },
  ];
  for (const rel of suiteFiles) {
    const abs = path.join(REPO_ROOT, rel);
    assert.ok(fs.existsSync(abs), `real-bubble suite file must exist: ${rel}`);
    const content = fs.readFileSync(abs, 'utf8');
    for (const { re, label } of privateChecks) {
      assert.equal(re.test(content), false, `${rel} must not contain ${label}`);
    }
  }
});

test('invariant: §5.14/§6.1 v4.5.1 1A cover placeholder=1, cover-empty zero-refetch, and realtime watch / CD2 UI boundaries', () => {
  const seriesMod = fs.readFileSync(path.join(UI_SRC_DIR, '20-detail-series.js'), 'utf8');
  const coverThumbBlock = extractFunctionBlock(seriesMod, 'function coverThumbURL(', 'coverThumbURL');
  assert.match(coverThumbBlock, /&defer=1&placeholder=1/, 'coverThumbURL must append &defer=1&placeholder=1 (§5.14)');

  const css = fs.readFileSync(path.join(REPO_ROOT, 'internal/httpserver/static/ui/app.css'), 'utf8');
  assert.match(css, /img\.cover-empty\s*\{\s*opacity:\s*0;\s*\}/, 'app.css must define img.cover-empty { opacity: 0; } (§5.14)');

  const initMod = fs.readFileSync(path.join(UI_SRC_DIR, '90-cover-loader-and-init.js'), 'utf8');
  const fallbackBlock = extractFunctionBlock(initMod, 'function applyCoverFallback(', 'applyCoverFallback');
  assert.match(fallbackBlock, /cover-empty/, 'applyCoverFallback must apply cover-empty class (§5.14)');
  assert.equal(
    fallbackBlock.includes("delete('defer')") || fallbackBlock.includes('delete("defer")'),
    false,
    'applyCoverFallback must NOT strip defer to trigger a secondary refetch storm (§5.14)'
  );

  const pageUrlPolicySrc = fs.readFileSync(path.join(HOST_DIR, 'ReaderPageUrlPolicy.ts'), 'utf8');
  const buildThumbBlock = extractFunctionBlock(pageUrlPolicySrc, 'public buildSeriesThumbnailUrl(', 'buildSeriesThumbnailUrl');
  assert.match(buildThumbBlock, /\?placeholder=1/, 'buildSeriesThumbnailUrl must append ?placeholder=1 when no query exists');
  assert.match(buildThumbBlock, /&placeholder=1/, 'buildSeriesThumbnailUrl must append &placeholder=1 when query exists');

  const readerReturn = fs.readFileSync(READER_RETURN_JS, 'utf8');
  assert.match(
    readerReturn,
    /\/api\/v1\/series\/'\s*\+\s*seriesId\s*\+\s*'\/thumbnail\?u='\s*\+\s*encodeURIComponent\(userId\)[\s\S]{0,120}&defer=1&placeholder=1/,
    'android reader-return.js must request /thumbnail?u=<uid>[&v=<ver>]&defer=1&placeholder=1 (§3.1/§5.14)'
  );

  const modules = readUIModules();
  const combined = modules.map((m) => m.content).join('\n');
  assert.match(combined, /https:\/\/malpha\.cc\/guide\/realtime-watch/);
  assert.match(combined, /https:\/\/malpha\.cc\/guide\/realtime-watch#clouddrive2/);
  assert.equal(/docker-compose\.ya?ml|compose\.ya?ml/i.test(combined), false);

  const sourcesMod = fs.readFileSync(path.join(UI_SRC_DIR, '30-admin-libraries-sources.js'), 'utf8');
  assert.match(sourcesMod, /api\('\/admin\/api\/cd2-watch'\)\.catch\(/);
  assert.match(sourcesMod, /renderCD2WatchCardHTML/);

  const invariantsDoc = readInvariantsLedger();
  assert.match(invariantsDoc, /^###\s+5\.14\s+/m, 'docs/INVARIANTS.md must define §5.14');
});

// ---------------------------------------------------------------------------
// Test Architecture v3.0 (WP3) Anti-Regression Discipline Gates
// ---------------------------------------------------------------------------

test('invariant: WP3 scripts/ forbids version-numbered vXX-*.test.cjs test files', () => {
  const scriptsDir = path.join(REPO_ROOT, 'scripts');
  const entries = fs.readdirSync(scriptsDir);
  const versioned = entries.filter((name) => /^v\d+.*\.test\.cjs$/i.test(name));
  assert.deepEqual(
    versioned,
    [],
    `scripts/ must organize tests by stable functional domain, never by version number: found ${versioned.join(', ')}`
  );
});

function stripCommentsPreserveLines(source) {
  let out = '';
  let i = 0;
  const n = source.length;
  let lastSig = '';
  let lastWord = '';
  const regexPrevKeywords = new Set([
    'return', 'case', 'throw', 'in', 'of', 'typeof', 'void', 'delete', 'new', 'else', 'do', 'yield', 'await',
  ]);
  const regexPrevChars = new Set(['', '(', '[', '{', ',', ';', '=', ':', '!', '?', '&', '|', '^', '~', '+', '-', '*', '%', '<', '>']);

  while (i < n) {
    const ch = source[i];
    const next = i + 1 < n ? source[i + 1] : '';

    // Kotlin triple-quoted raw string: """..."""
    if (ch === '"' && next === '"' && source[i + 2] === '"') {
      const end = source.indexOf('"""', i + 3);
      const stop = end >= 0 ? end + 3 : n;
      out += source.slice(i, stop);
      i = stop;
      lastSig = '"';
      lastWord = '';
      continue;
    }

    // Single-quoted, double-quoted, or template string literals
    if (ch === '\'' || ch === '"' || ch === '`') {
      const quote = ch;
      let j = i + 1;
      while (j < n) {
        if (source[j] === '\\') {
          j += 2;
          continue;
        }
        if (source[j] === quote) {
          j += 1;
          break;
        }
        j += 1;
      }
      out += source.slice(i, j);
      i = j;
      lastSig = quote;
      lastWord = '';
      continue;
    }

    // Line comment // ...
    if (ch === '/' && next === '/') {
      let j = i + 2;
      while (j < n && source[j] !== '\n') j += 1;
      i = j;
      continue;
    }

    // Block comment /* ... */ (preserve line breaks so line numbers stay accurate)
    if (ch === '/' && next === '*') {
      const end = source.indexOf('*/', i + 2);
      const stop = end >= 0 ? end + 2 : n;
      for (let k = i; k < stop; k += 1) {
        if (source[k] === '\n') out += '\n';
      }
      i = stop;
      continue;
    }

    // JS regex literal /.../flags (only when '/' cannot be division)
    if (ch === '/' && (regexPrevChars.has(lastSig) || regexPrevKeywords.has(lastWord))) {
      let j = i + 1;
      let inClass = false;
      let closed = false;
      while (j < n && source[j] !== '\n') {
        if (source[j] === '\\') {
          j += 2;
          continue;
        }
        if (source[j] === '[') {
          inClass = true;
        } else if (source[j] === ']') {
          inClass = false;
        } else if (source[j] === '/' && !inClass) {
          j += 1;
          closed = true;
          break;
        }
        j += 1;
      }
      if (closed) {
        while (j < n && /[a-z]/i.test(source[j])) j += 1;
        out += source.slice(i, j);
        i = j;
        lastSig = '/';
        lastWord = '';
        continue;
      }
    }

    out += ch;
    if (/[A-Za-z0-9_$]/.test(ch)) {
      if (lastSig === 'W') lastWord += ch;
      else lastWord = ch;
      lastSig = 'W';
    } else if (!/\s/.test(ch)) {
      lastSig = ch;
      lastWord = '';
    }
    i += 1;
  }
  return out;
}

function buildCrossLineClassPattern() {
  // Dynamically construct wildcard atoms so this gate file never embeds them literally.
  const atoms = [
    '[' + '\\s' + '\\S' + ']',
    '[' + '\\S' + '\\s' + ']',
    '[' + '\\d' + '\\D' + ']',
    '[' + '\\w' + '\\W' + ']',
    '[' + '^' + ']',
  ];
  return '(?:' + atoms.map((a) => a.replace(/[[\]\\^]/g, '\\$&')).join('|') + ')';
}

function isWideSpanQuantifier(rawQuant, minStr, maxStr) {
  if (rawQuant.includes(',')) {
    if (maxStr === undefined || maxStr === '') return true; // unbounded {m,}
    return Number(maxStr) >= 300;
  }
  return Number(minStr) >= 300; // fixed {n} with n >= 300
}

function isDotAllRegexContext(code, matchIdx, matchEnd) {
  const lineStart = code.lastIndexOf('\n', matchIdx - 1) + 1;
  const lineEndRaw = code.indexOf('\n', matchEnd);
  const lineEnd = lineEndRaw >= 0 ? lineEndRaw : code.length;
  const beforeOnLine = code.slice(lineStart, matchIdx);
  const afterOnLine = code.slice(matchEnd, lineEnd);

  // 1. Inline (?s) or (?[flags]s[flags]:) flag before the dot on the same line
  if (/\(\?[a-z]*s[a-z]*(?:\)|:)/.test(beforeOnLine)) {
    return true;
  }

  // 2. JS regex literal /.../s (scan forward on the same line to closing / skipping escapes and [...])
  let inClass = false;
  for (let i = 0; i < afterOnLine.length; i += 1) {
    const ch = afterOnLine[i];
    if (ch === '\\') {
      i += 1;
      continue;
    }
    if (ch === '[') inClass = true;
    else if (ch === ']') inClass = false;
    else if (ch === '/' && !inClass) {
      const flagsMatch = /^([a-z]+)/.exec(afterOnLine.slice(i + 1));
      if (flagsMatch && flagsMatch[1].includes('s')) {
        // Confirm an unescaped opening '/' exists earlier on the line before matchIdx.
        const prevSlash = beforeOnLine.lastIndexOf('/');
        if (prevSlash >= 0 && beforeOnLine[prevSlash - 1] !== '\\') {
          return true;
        }
      }
      break;
    }
  }

  // 3. Kotlin Regex(..., RegexOption.DOT_MATCHES_ALL), Java Pattern.DOTALL, or JS new RegExp(..., '...s...')
  // Locate the nearest enclosing '(' for Regex( / Pattern.compile( / new RegExp(
  let depth = 0;
  let openParen = -1;
  const searchFloor = Math.max(0, matchIdx - 260);
  for (let p = matchIdx - 1; p >= searchFloor; p -= 1) {
    if (code[p] === ')') depth += 1;
    else if (code[p] === '(') {
      if (depth === 0) {
        openParen = p;
        break;
      }
      depth -= 1;
    }
  }
  if (openParen >= 0) {
    const prefix = code.slice(Math.max(0, openParen - 32), openParen);
    const callSlice = extractBalancedParensFrom(code, openParen);
    if (callSlice && callSlice.length <= 600) {
      if (/\b(?:Regex|Pattern\.compile)\s*$/.test(prefix)) {
        if (/\b(?:DOT_MATCHES_ALL|Pattern\.DOTALL)\b/.test(callSlice)) return true;
        if (/\(\?[a-z]*s[a-z]*(?:\)|:)/.test(callSlice.slice(0, matchIdx - openParen))) return true;
      }
      if (/\bRegExp\s*$/.test(prefix)) {
        if (/,\s*['"`][a-z]*s[a-z]*['"`]\s*\)$/.test(callSlice)) return true;
      }
    }
  }
  return false;
}

function isExactBlockCommentStripAtom(code, matchIdx, matchEnd) {
  const before = code.slice(Math.max(0, matchIdx - 4), matchIdx);
  const after = code.slice(matchEnd, Math.min(code.length, matchEnd + 4));
  const hasEscapedOpen = before.endsWith('\\/\\*');
  const hasEscapedClose = after.startsWith('\\*\\/');
  const hasRawOpen = before.endsWith('/\\*');
  const hasRawClose = after.startsWith('\\*/');
  return (hasEscapedOpen && hasEscapedClose) || (hasRawOpen && hasRawClose);
}

function findWideSpanCrossLineRegexViolations(source) {
  const codeOnly = stripCommentsPreserveLines(source);
  const clsPat = buildCrossLineClassPattern();
  const wideClassRe = new RegExp(clsPat + '(\\{\\s*(\\d+)\\s*(?:,\\s*(\\d*)\\s*)?\\})', 'g');
  const wideDotRe = /(?<!\\)\.(\{\s*(\d+)\s*(?:,\s*(\d*)\s*)?\})/g;
  const hits = [];

  let m;
  while ((m = wideClassRe.exec(codeOnly)) !== null) {
    if (isWideSpanQuantifier(m[1], m[2], m[3])) {
      hits.push(m[0]);
    }
  }
  while ((m = wideDotRe.exec(codeOnly)) !== null) {
    if (isWideSpanQuantifier(m[1], m[2], m[3]) && isDotAllRegexContext(codeOnly, m.index, m.index + m[0].length)) {
      hits.push(m[0]);
    }
  }
  return hits;
}

function findUnboundedCrossLineRegexViolations(source, relPath) {
  const codeOnly = stripCommentsPreserveLines(source);
  const clsPat = buildCrossLineClassPattern();
  const unboundedClassRe = new RegExp(clsPat + '[*+]\\??', 'g');
  const unboundedDotRe = /(?<!\\)\.[*+]\??/g;
  const lines = codeOnly.split(/\r?\n/);
  const violations = [];

  const lineNumberAt = (idx) => codeOnly.slice(0, idx).split('\n').length;

  let m;
  while ((m = unboundedClassRe.exec(codeOnly)) !== null) {
    const end = m.index + m[0].length;
    if (isExactBlockCommentStripAtom(codeOnly, m.index, end)) continue;
    const lineNo = lineNumberAt(m.index);
    violations.push(`${relPath}:${lineNo}: ${(lines[lineNo - 1] || '').trim()}`);
  }
  while ((m = unboundedDotRe.exec(codeOnly)) !== null) {
    const end = m.index + m[0].length;
    if (isExactBlockCommentStripAtom(codeOnly, m.index, end)) continue;
    if (!isDotAllRegexContext(codeOnly, m.index, end)) continue;
    const lineNo = lineNumberAt(m.index);
    violations.push(`${relPath}:${lineNo}: ${(lines[lineNo - 1] || '').trim()}`);
  }
  return violations;
}

test('invariant: WP3 tests forbid wide-span cross-line source regexes (>= 300 chars) across scripts/*.test.cjs and Android Kotlin/Java tests', () => {
  // Strict non-increasing ratchet ceiling for untouched legacy file outside WP3 scope;
  // all other scripts/*.test.cjs (including invariants-gate.test.cjs) and ALL Android Kotlin/Java tests must stay at 0.
  const LEGACY_WIDE_SPAN_CEILING = {
    'scripts/bubble-detector.test.cjs': 4,
  };

  const scriptTests = fs
    .readdirSync(path.join(REPO_ROOT, 'scripts'))
    .filter((f) => f.endsWith('.test.cjs'))
    .sort()
    .map((f) => path.join(REPO_ROOT, 'scripts', f));

  const androidTestDirs = [
    path.join(REPO_ROOT, 'android/app/src/test'),
    path.join(REPO_ROOT, 'android/app/src/testStandard'),
    path.join(REPO_ROOT, 'android/app/src/testEink'),
  ];
  const androidTests = androidTestDirs.flatMap((dir) => listSourceFilesRecursive(dir, ['.kt', '.java']));
  assert.ok(androidTests.some((f) => f.endsWith('.kt')), 'expected Android Kotlin unit tests to scan');
  assert.ok(androidTests.some((f) => f.endsWith('.java')), 'expected Android Java unit tests to scan');

  const violations = [];
  for (const absPath of [...scriptTests, ...androidTests]) {
    const rel = path.relative(REPO_ROOT, absPath).replace(/\\/g, '/');
    const hits = findWideSpanCrossLineRegexViolations(fs.readFileSync(absPath, 'utf8'));
    const ceiling = Object.prototype.hasOwnProperty.call(LEGACY_WIDE_SPAN_CEILING, rel)
      ? LEGACY_WIDE_SPAN_CEILING[rel]
      : 0;
    if (hits.length > ceiling) {
      violations.push(`${rel} has ${hits.length} wide-span regex(es) >= 300 chars (allowed <= ${ceiling}): ${hits.join(', ')}`);
    }
  }
  assert.deepEqual(
    violations,
    [],
    `Brittle wide-span cross-line source regexes (>= 300 chars) are forbidden; use behavioral tests or balanced-block checks:\n${violations.join('\n')}`
  );

  // Also ensure invariants-gate.test.cjs and AndroidInvariantsGateTest.kt never introduce unbounded multi-line source regexes
  // (scanned on comment-stripped code; exempts ONLY the exact per-match C-block-comment stripping idiom).
  const gateFiles = [
    path.join(REPO_ROOT, 'scripts/invariants-gate.test.cjs'),
    path.join(REPO_ROOT, 'android/app/src/test/java/io/github/xjogger/fakekomga115/reader/AndroidInvariantsGateTest.kt'),
  ];
  const unboundedViolations = [];
  for (const absPath of gateFiles) {
    const rel = path.relative(REPO_ROOT, absPath).replace(/\\/g, '/');
    unboundedViolations.push(...findUnboundedCrossLineRegexViolations(fs.readFileSync(absPath, 'utf8'), rel));
  }
  assert.deepEqual(
    unboundedViolations,
    [],
    `Gate files must not use unbounded multi-line source regexes; use behavioral tests or scoped assertions:\n${unboundedViolations.join('\n')}`
  );
});

test('invariant: WP3 cross-line regex discipline detector catches all wildcards, quantifiers, dotAll flags, and same-line bypasses while ignoring comments', () => {
  const mk = (...parts) => parts.join('');
  // 1. All 5 cross-line character class wildcards + {m,n} (>=300), {m,} unbounded, {n} (>=300)
  const sampleWide = [
    mk('const a = /foo[\\', 's\\', 'S]{0,300}bar/;'),
    mk('const b = /foo[\\', 'S\\', 's]{1,500}bar/;'),
    mk('const c = /foo[\\', 'd\\', 'D]{0,}bar/;'),
    mk('const d = /foo[\\', 'w\\', 'W]{300}bar/;'),
    mk('const e = /foo[', '^]{10,}bar/;'),
    mk('const f = /(?s)foo.', '{0,350}bar/;'),
    mk('const g = /foo.', '{300}bar/gs;'),
    mk('val h = Regex("foo.', '{5,}bar", RegexOption.DOT_MATCHES_ALL)'),
    mk("const j = new RegExp('foo.", "{0,400}bar', 'is');"),
    // Allowed: < 300 bounded or non-dotAll single-line dot
    mk('const ok1 = /foo[\\', 's\\', 'S]{0,299}bar/;'),
    'const ok2 = /foo.{0,500}bar/g;',
    mk('// comment [\\', 's\\', 'S]{0,900} ignored'),
    mk('/* block [\\', 's\\', 'S]{500} ignored */'),
  ].join('\n');
  const wideHits = findWideSpanCrossLineRegexViolations(sampleWide);
  assert.equal(wideHits.length, 9, `expected exactly 9 wide-span hits, got ${JSON.stringify(wideHits)}`);

  // 2. Unbounded checks: ignore comments, allow exact C-block-comment strip idiom, catch same-line second regex & dotAll .*
  const sampleUnbounded = [
    mk('// [\\', 's\\', 'S]* in comment must NOT fail'),
    mk('/* [\\', 'S\\', 's]+ in block comment must NOT fail */'),
    mk('const stripOk = src.replace(/\\/\\*[\\', 's\\', 'S]*?\\*\\//g, "");'),
    mk('const sameLineBypass = /\\/\\*[\\', 's\\', 'S]*?\\*\\//; const evil = /a[\\', 's\\', 'S]*b/;'),
    mk('const evil2 = /a[\\', 'd\\', 'D]+b/;'),
    mk('const evil3 = /a[', '^]*b/;'),
    mk('const evil4 = /foo.', '*bar/s;'),
    mk('val evil5 = Regex("foo.', '+bar", RegexOption.DOT_MATCHES_ALL)'),
    mk('const evil6 = /(?s)foo.', '*?bar/;'),
    'const singleLineOk = /foo.*bar/g;',
  ].join('\n');
  const unbHits = findUnboundedCrossLineRegexViolations(sampleUnbounded, 'synthetic.test.cjs');
  assert.equal(unbHits.length, 6, `expected exactly 6 unbounded hits, got ${JSON.stringify(unbHits)}`);
  assert.match(unbHits[0], /synthetic\.test\.cjs:4:/, 'same-line bypass after /*...*/ must be caught');
});

test('invariant: §6.13/§6.14 WP4 dual-layer pre-push/receipts & WP5 5A zero-tolerance ratchet contracts and section headings', () => {
  const invariantsDoc = readInvariantsLedger();
  assert.match(invariantsDoc, /^###\s+6\.13\s+/m, 'docs/invariants/ must define §6.13 section heading');
  assert.match(invariantsDoc, /^###\s+6\.14\s+/m, 'docs/invariants/ must define §6.14 section heading');

  const testYml = fs.readFileSync(path.join(REPO_ROOT, '.github/workflows/test.yml'), 'utf8');
  assert.match(testYml, /python3 scripts\/privacy-history-scan\.py --working-tree/);
  assert.equal(/^\s*schedule\s*:/m.test(testYml), false, 'test.yml must not declare schedule/cron triggers');

  const gatesPy = fs.readFileSync(path.join(REPO_ROOT, 'scripts/compute-required-gates.py'), 'utf8');
  assert.match(gatesPy, /python3 scripts\/privacy-history-scan\.py --working-tree/);
  assert.match(gatesPy, /"--no-renames",\s*"-z",\s*"--name-only"/);
  assert.equal(
    /add_argument\(\s*["']--record-receipt["']/.test(gatesPy),
    false,
    'compute-required-gates.py must NOT reintroduce --record-receipt CLI backdoor'
  );

  const attestPy = fs.readFileSync(path.join(REPO_ROOT, 'scripts/lib/gate_attestation.py'), 'utf8');
  for (const token of [
    'SCHEMA_VERSION = 2',
    'ATTEST_KEY_FILENAME = ".attest.key"',
    'ANDROID_KVM_SLOT_EXPECTATIONS',
    '"./docker-compose*.yml"',
    'GCP_HEAVY_ALL_STAGES',
    'GCP_STAGE_PATH_RULES',
    'def compute_required_gcp_stages(',
    'NON_INHERITABLE_GATES',
    'sandbox_aux_core_migration_ms',
    'commit_sha != head_sha',
    'def compute_gate_hmac(',
    'def validate_gate_metrics(',
  ]) {
    assert.ok(
      attestPy.includes(token),
      `scripts/lib/gate_attestation.py must enforce ${token}`
    );
  }

  for (const forbiddenLegacyConst of [
    ['RE_RELEASE', 'MINOR', 'TAG'].join('_'),
    ['RE_RELEASE', 'PATCH', 'TAG'].join('_'),
  ]) {
    assert.equal(
      attestPy.includes(forbiddenLegacyConst),
      false,
      `scripts/lib/gate_attestation.py must not retain legacy ${forbiddenLegacyConst}`
    );
    assert.equal(
      gatesPy.includes(forbiddenLegacyConst),
      false,
      `scripts/compute-required-gates.py must not retain legacy ${forbiddenLegacyConst}`
    );
  }

  const privacyPy = fs.readFileSync(path.join(REPO_ROOT, 'scripts/privacy-history-scan.py'), 'utf8');
  assert.match(privacyPy, /"-c",\s*"core\.quotePath=false"/);
  assert.match(privacyPy, /def decode_bytes_for_scan\(/);
  const binExtStart = privacyPy.indexOf('BINARY_EXTENSIONS');
  assert.ok(binExtStart >= 0);
  const binExtBlock = extractBalancedDelimited(privacyPy, privacyPy.indexOf('{', binExtStart), '{', '}');
  assert.ok(binExtBlock, 'BINARY_EXTENSIONS set block must be balanced');
  assert.equal(/"\.db"|"\.sqlite"|"\.sqlite3"/.test(binExtBlock), false, 'SQLite DB extensions must NOT be skipped in BINARY_EXTENSIONS');

  const prePush = fs.readFileSync(path.join(REPO_ROOT, 'scripts/git-hooks/pre-push'), 'utf8');
  assert.match(prePush, /" "\.join\(sys\.argv\[1\]\.split\(\)\)/);
  for (const lockToken of [
    'LOCK 0',
    'MA_ALLOW_TAG_REWRITE_APPROVED_BY_USER',
    'MA_ALLOW_TAG_REWRITE_REASON',
    'verify-decisions.py',
    'LOCK 2.1',
    'LOCK 2.2',
    'LOCK 2.3',
    'LOCK 2.4',
    'per_page=100',
    'head_branch") == "main"',
  ]) {
    assert.ok(prePush.includes(lockToken), `scripts/git-hooks/pre-push must enforce ${lockToken}`);
  }
  assert.equal(
    prePush.includes('main_runs if main_runs else matched'),
    false,
    'scripts/git-hooks/pre-push Lock 2.4 must never fall back to non-main branch runs'
  );

  for (const runnerRel of [
    'scripts/verify-fast-ci.sh',
    'scripts/go-test-race.sh',
    'scripts/verify-web-e2e-dual.sh',
    'scripts/verify-android-kvm-matrix.sh',
    'scripts/heavy-verify/run-all.sh',
    'scripts/verify-real-bubble-suite.sh',
  ]) {
    const runnerSrc = fs.readFileSync(path.join(REPO_ROOT, runnerRel), 'utf8');
    assert.ok(runnerSrc.includes('START_HEAD_SHA='), `${runnerRel} must capture START_HEAD_SHA before execution`);
    assert.ok(runnerSrc.includes('END_HEAD_SHA='), `${runnerRel} must verify END_HEAD_SHA before attesting`);
    assert.ok(runnerSrc.includes('--commit "${START_HEAD_SHA}"'), `${runnerRel} must pass --commit "\${START_HEAD_SHA}" explicitly`);
  }

  const goRaceSh = fs.readFileSync(path.join(REPO_ROOT, 'scripts/go-test-race.sh'), 'utf8');
  assert.match(goRaceSh, /status --porcelain --untracked-files=normal/);

  const suiteSh = fs.readFileSync(path.join(REPO_ROOT, 'scripts/verify-real-bubble-suite.sh'), 'utf8');
  assert.match(suiteSh, /validate_record_receipt_preconditions/);
  assert.match(suiteSh, /status --porcelain --untracked-files=normal/);

  const ratchetPy = fs.readFileSync(path.join(REPO_ROOT, 'scripts/lib/real_bubble_ratchet.py'), 'utf8');
  for (const ztToken of [
    '"page_crash"',
    '"worker_crash"',
    '"circuit_breaker"',
    '"same_page_refetch"',
    '"static_asset_refetch"',
    '"conflicts_skipped"',
    '"mode_a_menu"',
    '"mode_b_menu"',
  ]) {
    assert.ok(ratchetPy.includes(ztToken), `real_bubble_ratchet.py must guard zero-tolerance category ${ztToken}`);
  }
  assert.match(ratchetPy, /if tighten and ev\.passed and ev\.tightenable_entries/);
});

test('invariant: §6.12/§6.15 bubble_micro_unet_core.cpp preserves double FP centroid division (forbids ARMv7 __aeabi_ldivmod)', () => {
  const unetPath = path.join(REPO_ROOT, 'android/app/src/main/jni/bubble_micro_unet_core.cpp');
  const codeOnly = stripCLikeComments(fs.readFileSync(unetPath, 'utf8'));

  assert.equal(
    codeOnly.includes('static_cast<double>(sumX) / static_cast<double>(areaCore)'),
    true,
    'bubble_micro_unet_core.cpp must compute centroid X via double FP division to avoid ARMv7 __aeabi_ldivmod'
  );
  assert.equal(
    codeOnly.includes('static_cast<double>(sumY) / static_cast<double>(areaCore)'),
    true,
    'bubble_micro_unet_core.cpp must compute centroid Y via double FP division to avoid ARMv7 __aeabi_ldivmod'
  );
  assert.equal(
    /\bsum[XY]\s*\/\s*areaCore\b/.test(codeOnly),
    false,
    'bubble_micro_unet_core.cpp must never perform raw 64-bit integer sumX/areaCore or sumY/areaCore division'
  );
});

test('invariant: §6.1/§6.2/§6.3/§6.9/§6.12 userscript hash pairing, SPA api abort guards, reader user/cache safety & e-ink/WebViewCompat boundaries', () => {
  // 1. Userscript pairing uses #fragment + history.replaceState and never reads ?key= query params.
  const userscriptPath = path.join(REPO_ROOT, 'internal/httpserver/static/mangaalpha-bangumi.user.js');
  const userscriptCode = stripCommentsPreserveLines(fs.readFileSync(userscriptPath, 'utf8'));
  assert.equal(
    userscriptCode.includes('location.hash'),
    true,
    'mangaalpha-bangumi.user.js must read pairing key from location.hash'
  );
  assert.equal(
    userscriptCode.includes('history.replaceState('),
    true,
    'mangaalpha-bangumi.user.js must wipe pairing fragment via history.replaceState'
  );
  assert.equal(
    /searchParams\.get\(\s*['"`]key['"`]\s*\)/.test(userscriptCode),
    false,
    'mangaalpha-bangumi.user.js must never read pairing key from searchParams.get("key")'
  );
  assert.equal(
    /[?&]key=/.test(userscriptCode),
    false,
    'mangaalpha-bangumi.user.js must never read or construct ?key= / &key= query parameters'
  );

  // 2. SPA api() must call throwIfAborted() at least twice (after fetch and after reading response body).
  const coreUiPath = path.join(UI_SRC_DIR, '00-core.js');
  const coreUiCode = stripCommentsPreserveLines(fs.readFileSync(coreUiPath, 'utf8'));
  const apiDeclIdx = coreUiCode.indexOf('function api(');
  assert.ok(apiDeclIdx >= 0, '00-core.js must define function api(');
  const apiOpenParen = coreUiCode.indexOf('(', apiDeclIdx);
  const apiParams = extractBalancedParensFrom(coreUiCode, apiOpenParen);
  assert.ok(apiParams, '00-core.js api() parameter list must have balanced parens');
  const apiBodyBrace = coreUiCode.indexOf('{', apiOpenParen + apiParams.length);
  const apiBlock = extractBalancedBlockFrom(coreUiCode, apiBodyBrace);
  assert.ok(apiBlock, '00-core.js api() body must have balanced braces');
  const abortCallMatches = apiBlock.match(/\bthrowIfAborted\s*\(/g) || [];
  assert.ok(
    abortCallMatches.length >= 2,
    `00-core.js api() must call throwIfAborted() at least twice (post-fetch & post-body), found ${abortCallMatches.length}`
  );
  assertTokensInOrder(
    apiBlock,
    ['await fetch(', 'throwIfAborted(', 'await resp.json()', 'throwIfAborted('],
    '00-core.js api() post-fetch and post-body abort checks'
  );

  // 3. KomgaHostBridge & split modules must never fall back to hardcoded 'admin', and BubbleDetectorWorker must clear probCache on model load.
  for (const bridgeFile of [
    'KomgaHostBridge.ts',
    'ReaderProgressAndStorageSync.ts',
    'ReaderPageUrlPolicy.ts',
    'KomgaGraphqlShim.ts',
  ]) {
    const bridgeCode = stripCommentsPreserveLines(
      fs.readFileSync(path.join(HOST_DIR, bridgeFile), 'utf8')
    );
    assert.equal(
      /(?:\|\||\?\?)\s*['"`]admin['"`]/.test(bridgeCode),
      false,
      `${bridgeFile} must never fall back to hardcoded 'admin' user ID`
    );
  }
  const workerCode = stripCommentsPreserveLines(
    fs.readFileSync(path.join(HOST_DIR, 'BubbleDetectorWorker.ts'), 'utf8')
  );
  assert.equal(
    workerCode.includes('probCache.clear()'),
    true,
    'BubbleDetectorWorker.ts must clear probCache whenever a new neural model loads'
  );

  // 4. EinkBookshelfActivity must evict cover memory for reader, and WebViewCompat must keep Chrome/ UA extraction + null guard.
  const einkActPath = path.join(
    REPO_ROOT,
    'android/app/src/main/java/io/github/xjogger/fakekomga115/EinkBookshelfActivity.kt'
  );
  const einkActCode = stripCommentsPreserveLines(fs.readFileSync(einkActPath, 'utf8'));
  assert.equal(
    einkActCode.includes('coverLoader.evictMemoryForReader()'),
    true,
    'EinkBookshelfActivity.kt must call coverLoader.evictMemoryForReader() to free cover bitmaps before reader entry'
  );
  const onStopBlock = extractFunctionBlock(einkActCode, 'override fun onStop()', 'EinkBookshelfActivity.onStop()');
  assert.equal(
    onStopBlock.includes('coverLoader.evictMemoryForReader()'),
    true,
    'EinkBookshelfActivity.onStop() must call coverLoader.evictMemoryForReader()'
  );

  const webViewCompatPath = path.join(
    REPO_ROOT,
    'android/app/src/standard/java/io/github/xjogger/fakekomga115/shell/WebViewCompat.java'
  );
  const webViewCompatCode = stripCommentsPreserveLines(fs.readFileSync(webViewCompatPath, 'utf8'));
  assert.equal(
    webViewCompatCode.includes('Chrome/'),
    true,
    'WebViewCompat.java must extract Chrome/ major version from WebView User-Agent'
  );
  const detectUaFirstBlock = extractFunctionBlock(
    webViewCompatCode,
    'public static int detectChromiumMajor(String userAgent, String packageName, String versionName)',
    'WebViewCompat.detectChromiumMajor(ua, pkg, ver)'
  );
  assertTokensInOrder(
    detectUaFirstBlock,
    ['parseChromiumMajorFromUserAgent(userAgent)', 'parseChromiumMajorFromPackage(packageName, versionName)'],
    'WebViewCompat UA-first detection order'
  );
  assert.equal(
    webViewCompatCode.includes('WebView.getCurrentWebViewPackage()'),
    true,
    'WebViewCompat.java must query WebView.getCurrentWebViewPackage()'
  );
  const detectCtxBlock = extractFunctionBlock(
    webViewCompatCode,
    'public static int detectChromiumMajor(Context context)',
    'WebViewCompat.detectChromiumMajor(Context)'
  );
  assertTokensInOrder(
    detectCtxBlock,
    ['safeCurrentWebViewPackage()', 'if (pkg == null) return UNKNOWN_CHROMIUM_MAJOR;', 'WebSettings.getDefaultUserAgent(context)'],
    'WebViewCompat getCurrentWebViewPackage null guard'
  );
});

const INVARIANT_BULLET_MAX_BYTES = 1350;
const INVARIANT_BULLET_LIMIT_GUIDANCE =
  'invariant bullet exceeds 1350 bytes: keep cross-module redlines in telegraphic form with source function pointers, and leave local step-by-step details in source comments (or split distinct fault domains)';
const HISTORICAL_BASELINE_SECTIONS = [
  '1.1', '1.2', '1.3', '1.4',
  '2.1', '2.2', '2.3', '2.4', '2.5', '2.6', '2.7', '2.8', '2.9',
  '3.1', '3.2', '3.3', '3.4', '3.5', '3.6', '3.7',
  '4.1', '4.2', '4.3', '4.4',
  '5.1', '5.2', '5.3', '5.4', '5.5', '5.6', '5.7', '5.8', '5.9', '5.10', '5.11', '5.12', '5.13', '5.14', '5.15', '5.16',
  '6.1', '6.2', '6.3', '6.4', '6.5', '6.6', '6.7', '6.8', '6.9', '6.10', '6.11', '6.12', '6.13', '6.14', '6.15',
];

const INVARIANT_ANCHOR_SCAN_ROOTS = [
  'cmd',
  'internal',
  'mobile',
  'web/reader/host',
  'android/app/src/main',
  'android/app/src/standard',
  'android/app/src/eink',
];
const INVARIANT_ANCHOR_ALLOWED_EXTS = new Set(['.go', '.ts', '.tsx', '.js', '.kt', '.java', '.cpp', '.h']);
const INVARIANT_ANCHOR_SKIP_SEGMENTS = ['/testdata/', '/build/', '/node_modules/', '/static/reader/', '/static/reader_dist/'];
const INVARIANT_ANCHOR_SKIP_EXACT = new Set([
  'internal/httpserver/static/ui/app.js',
  'android/app/src/main/jni/stb_image_resize2.h',
]);
const RE_INVARIANT_ANCHOR_STRICT = /^INVARIANT\(§\d+\.\d+(?:,\s*§\d+\.\d+)*\)/;
const RE_INVARIANT_SECTION_REF = /§(\d+\.\d+)/g;

function checkInvariantBulletLengthsNode(fileLabel, content, maxBytes = INVARIANT_BULLET_MAX_BYTES) {
  const lines = content.replace(/\r\n/g, '\n').split('\n');
  const fenceOpenRe = /^\s*(```+|~~~+)/;
  const bulletStartRe = /^\s*-\s+/;
  const thematicBreakRe = /^\s*(?:(?:-\s*){3,}|(?:_\s*){3,}|(?:\*\s*){3,})$/;
  const stopRe = /^(?:\s*$|\s*#|\s*(?:```|~~~)|\s*-\s+|\s*\d+[.)]\s+|\s*\||\s*>|\s*(?:---+|\*\*\*+|___+)\s*$)/;

  let inFence = false;
  let fenceChar = '';
  let fenceLen = 0;
  let maxFound = 0;
  let maxLine = 0;
  const violations = [];

  for (let i = 0; i < lines.length; ) {
    const line = lines[i];
    if (!inFence) {
      const fm = fenceOpenRe.exec(line);
      if (fm) {
        inFence = true;
        fenceChar = fm[1][0];
        fenceLen = fm[1].length;
        i += 1;
        continue;
      }
    } else {
      const trimmed = line.trim();
      if (trimmed.length >= fenceLen && [...trimmed].every((c) => c === fenceChar)) {
        inFence = false;
        fenceChar = '';
        fenceLen = 0;
      }
      i += 1;
      continue;
    }

    if (bulletStartRe.test(line) && !thematicBreakRe.test(line)) {
      let j = i + 1;
      while (j < lines.length && !stopRe.test(lines[j]) && !thematicBreakRe.test(lines[j])) {
        j += 1;
      }
      const chunk = lines.slice(i, j).join('\n');
      const byteLen = Buffer.byteLength(chunk, 'utf8');
      if (byteLen > maxFound) {
        maxFound = byteLen;
        maxLine = i + 1;
      }
      if (byteLen > maxBytes) {
        violations.push({
          file: fileLabel,
          line: i + 1,
          bytes: byteLen,
          snippet: chunk.trim().slice(0, 96),
        });
      }
      i = j;
      continue;
    }
    i += 1;
  }
  return { maxFound, maxLine, violations };
}

function splitMarkdownTableRowNode(line) {
  let trimmed = line.trim();
  if (trimmed.startsWith('|')) trimmed = trimmed.slice(1);
  if (trimmed.endsWith('|')) trimmed = trimmed.slice(0, -1);
  return trimmed.split('|').map((c) => c.trim());
}

function parseOverviewRoutingTableSectionsNode(overviewText) {
  const lines = overviewText.replace(/\r\n/g, '\n').split('\n');
  const sepRe = /^\|[\s:|-]+\|$/;
  const shardLinkRe = /invariants\/([A-Za-z0-9._-]+\.md)/;
  const rangeRe = /§(\d+)\.(\d+)(?:\s*~\s*§(\d+)\.(\d+))?/g;
  const leftoverRe = /§|\b\d+\.\d+\b/;
  const registered = new Map();
  const errs = [];
  let rowCount = 0;

  lines.forEach((line, idx) => {
    const trimmed = line.trim();
    if (!trimmed.startsWith('|') || sepRe.test(trimmed)) return;
    const cols = splitMarkdownTableRowNode(trimmed);
    if (cols.length < 3) return;
    const linkMatch = shardLinkRe.exec(cols[0]);
    if (!linkMatch) return;
    rowCount += 1;
    const shardName = linkMatch[1];
    const col2 = cols[1];
    const matches = [...col2.matchAll(rangeRe)];
    if (matches.length === 0) {
      errs.push(`docs/INVARIANTS.md:${idx + 1} routing row for ${shardName} declares no §X.Y sections in column 2 (${JSON.stringify(col2)})`);
      return;
    }
    const remainder = col2.replace(rangeRe, '');
    const bad = leftoverRe.exec(remainder);
    if (bad) {
      errs.push(`docs/INVARIANTS.md:${idx + 1} routing row for ${shardName} has unparsed section token ${JSON.stringify(bad[0])} in column 2 (${JSON.stringify(col2)})`);
    }
    for (const m of matches) {
      const major1 = Number(m[1]);
      const minor1 = Number(m[2]);
      const major2 = m[3] !== undefined ? Number(m[3]) : major1;
      const minor2 = m[4] !== undefined ? Number(m[4]) : minor1;
      if (major1 !== major2 || minor2 < minor1) {
        errs.push(`docs/INVARIANTS.md:${idx + 1} invalid section range §${m[1]}.${m[2]} ~ §${m[3]}.${m[4]} for ${shardName}`);
        continue;
      }
      for (let minor = minor1; minor <= minor2; minor += 1) {
        const secID = `${major1}.${minor}`;
        if (registered.has(secID)) {
          errs.push(`docs/INVARIANTS.md:${idx + 1} duplicate routing table registration for §${secID} (already assigned to ${registered.get(secID)}, repeated in ${shardName})`);
          continue;
        }
        registered.set(secID, shardName);
      }
    }
  });
  if (rowCount === 0) {
    errs.push('docs/INVARIANTS.md routing table defines zero shard rows linking to invariants/*.md');
  }
  return { registered, errs };
}

function parseRetiredInvariantsTableNode(retiredText) {
  const lines = retiredText.replace(/\r\n/g, '\n').split('\n');
  const fenceOpenRe = /^\s*(```+|~~~+)/;
  const sepRe = /^\|[\s:|-]+\|$/;
  const strictSecRe = /^\d+\.\d+$/;
  const retired = new Map();
  const errs = [];
  let inFence = false;
  let fenceChar = '';
  let fenceLen = 0;
  let sawHeader = false;
  let sawSeparator = false;

  lines.forEach((line, idx) => {
    if (!inFence) {
      const fm = fenceOpenRe.exec(line);
      if (fm) {
        inFence = true;
        fenceChar = fm[1][0];
        fenceLen = fm[1].length;
        return;
      }
    } else {
      const trimmed = line.trim();
      if (trimmed.length >= fenceLen && [...trimmed].every((c) => c === fenceChar)) {
        inFence = false;
        fenceChar = '';
        fenceLen = 0;
      }
      return;
    }

    const trimmed = line.trim();
    if (!trimmed.startsWith('|')) return;
    if (sepRe.test(trimmed)) {
      if (sawHeader) sawSeparator = true;
      return;
    }
    const cols = splitMarkdownTableRowNode(trimmed);
    if (!sawHeader && cols.length >= 4 && cols[0].includes('退役节号')) {
      sawHeader = true;
      return;
    }
    if (!sawSeparator) return;
    if (cols.length < 4) {
      errs.push(`docs/INVARIANTS_RETIRED.md:${idx + 1} malformed retirement row (expected >= 4 columns): ${trimmed}`);
      return;
    }
    let rawID = cols[0].replace(/^`+|`+$/g, '').trim();
    if (rawID.startsWith('§')) rawID = rawID.slice(1);
    if (!strictSecRe.test(rawID)) {
      errs.push(`docs/INVARIANTS_RETIRED.md:${idx + 1} invalid retired section ID ${JSON.stringify(cols[0])} (expected §X.Y or X.Y)`);
      return;
    }
    if (retired.has(rawID)) {
      errs.push(`docs/INVARIANTS_RETIRED.md:${idx + 1} duplicate retired section tombstone §${rawID}`);
      return;
    }
    const reason = cols[3].replace(/^`+|`+$/g, '').trim();
    if (!reason) {
      errs.push(`docs/INVARIANTS_RETIRED.md:${idx + 1} retired section §${rawID} must provide a non-empty retirement reason in column 4`);
    }
    retired.set(rawID, reason);
  });

  if (!sawHeader || !sawSeparator) {
    errs.push('docs/INVARIANTS_RETIRED.md missing required retirement tombstone table header (| 退役节号 | 原简短标题 | 退役日期/版本 | 退役原因与替代方案 |)');
  }
  return { retired, errs };
}

function collectMalformedInvariantAnchorsNode(relPath, text, malformed) {
  if (!Array.isArray(malformed)) return;
  const fwIdx = text.indexOf('INVARIANT（');
  if (fwIdx >= 0) {
    malformed.push(`${relPath}: malformed fullwidth INVARIANT anchor (use ASCII parentheses INVARIANT(§X.Y)): ${text.slice(fwIdx, fwIdx + 80).trim()}`);
  }
  let searchFrom = 0;
  while (true) {
    const idx = text.indexOf('INVARIANT(', searchFrom);
    if (idx < 0) break;
    const match = RE_INVARIANT_ANCHOR_STRICT.exec(text.slice(idx));
    if (!match) {
      malformed.push(`${relPath}: malformed INVARIANT(...) anchor syntax (expected INVARIANT(§X.Y[, §A.B])): ${text.slice(idx, idx + 80).trim()}`);
      searchFrom = idx + 'INVARIANT('.length;
      continue;
    }
    searchFrom = idx + match[0].length;
  }
}

function countInvariantAnchorsInCommentTextNode(text, counts) {
  let searchFrom = 0;
  while (true) {
    const idx = text.indexOf('INVARIANT(', searchFrom);
    if (idx < 0) break;
    const match = RE_INVARIANT_ANCHOR_STRICT.exec(text.slice(idx));
    if (!match) {
      searchFrom = idx + 'INVARIANT('.length;
      continue;
    }
    for (const ref of match[0].matchAll(RE_INVARIANT_SECTION_REF)) {
      const secID = ref[1];
      counts.set(secID, (counts.get(secID) || 0) + 1);
    }
    searchFrom = idx + match[0].length;
  }
}

function countGoCommentInvariantAnchorsNode(src, counts) {
  const n = src.length;
  for (let i = 0; i < n; ) {
    const ch = src[i];
    const next = i + 1 < n ? src[i + 1] : '';
    if (ch === '/' && next === '/') {
      const start = i + 2;
      i += 2;
      while (i < n && src[i] !== '\n') i += 1;
      countInvariantAnchorsInCommentTextNode(src.slice(start, i), counts);
      continue;
    }
    if (ch === '/' && next === '*') {
      const start = i + 2;
      const end = src.indexOf('*/', start);
      const stop = end >= 0 ? end : n;
      countInvariantAnchorsInCommentTextNode(src.slice(start, stop), counts);
      i = end >= 0 ? end + 2 : n;
      continue;
    }
    if (ch === '`') {
      i += 1;
      while (i < n && src[i] !== '`') i += 1;
      if (i < n) i += 1;
      continue;
    }
    if (ch === '"' || ch === '\'') {
      const q = ch;
      i += 1;
      while (i < n && src[i] !== '\n') {
        if (src[i] === '\\' && i + 1 < n) {
          i += 2;
          continue;
        }
        if (src[i] === q) {
          i += 1;
          break;
        }
        i += 1;
      }
      continue;
    }
    i += 1;
  }
}

function countCLikeCommentInvariantAnchorsNode(src, ext, counts) {
  const isJSX = ext === '.tsx' || ext === '.jsx';
  const isJS = ext === '.js' || ext === '.ts' || isJSX;
  const isKT = ext === '.kt';
  const isJava = ext === '.java';
  const isCPP = ext === '.cpp' || ext === '.h';
  const regexPrefixKeywords = new Set([
    'return', 'throw', 'case', 'delete', 'void', 'typeof', 'yield', 'await',
    'in', 'instanceof', 'of', 'new', 'else', 'do',
  ]);
  const controlCondKeywords = new Set(['if', 'while', 'for', 'with']);
  const isIdentStart = (c) => (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || c === '_' || c === '$';
  const isIdentPart = (c) => isIdentStart(c) || (c >= '0' && c <= '9');
  const isHex = (c) => (c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F');

  const n = src.length;
  let i = 0;
  let regexAllowed = true;
  let prevWasDot = false;
  let pendingControlParen = false;
  let pendingForKeyword = false;
  const parenStack = [];
  const interpStack = [];

  const skipEscaped = () => {
    i += 1;
    if (i >= n) return;
    if (src[i] === '\r' && i + 1 < n && src[i + 1] === '\n') i += 2;
    else i += 1;
  };
  const scanQuoted = (quote) => {
    while (i < n) {
      if (src[i] === '\\') {
        skipEscaped();
        continue;
      }
      if (src[i] === quote || src[i] === '\n') {
        i += 1;
        return;
      }
      i += 1;
    }
  };
  const scanJSTemplate = () => {
    while (i < n) {
      if (src[i] === '\\') {
        skipEscaped();
        continue;
      }
      if (src[i] === '`') {
        i += 1;
        regexAllowed = false;
        prevWasDot = false;
        pendingControlParen = false;
        pendingForKeyword = false;
        return;
      }
      if (src[i] === '$' && i + 1 < n && src[i + 1] === '{') {
        i += 2;
        interpStack.push({ kind: '`', braceDepth: 1 });
        regexAllowed = true;
        prevWasDot = false;
        pendingControlParen = false;
        pendingForKeyword = false;
        return;
      }
      i += 1;
    }
  };
  const scanKotlinString = (triple) => {
    while (i < n) {
      if (!triple && src[i] === '\\') {
        skipEscaped();
        continue;
      }
      if (src[i] === '$' && i + 1 < n && src[i + 1] === '{') {
        i += 2;
        interpStack.push({ kind: triple ? 'T' : '"', braceDepth: 1 });
        return;
      }
      if (triple) {
        if (src[i] === '"' && i + 2 < n && src[i + 1] === '"' && src[i + 2] === '"') {
          while (i + 3 < n && src[i + 3] === '"') i += 1;
          i += 3;
          return;
        }
      } else if (src[i] === '"' || src[i] === '\n') {
        i += 1;
        return;
      }
      i += 1;
    }
  };
  const tryScanJSRegex = () => {
    let j = i + 1;
    let inClass = false;
    while (j < n) {
      const c = src[j];
      if (c === '\n' || c === '\r') return false;
      if (c === '\\') {
        if (j + 1 >= n || src[j + 1] === '\n' || src[j + 1] === '\r') return false;
        j += 2;
        continue;
      }
      if (c === '[') {
        inClass = true;
        j += 1;
        continue;
      }
      if (c === ']') {
        inClass = false;
        j += 1;
        continue;
      }
      if (c === '/' && !inClass) {
        j += 1;
        while (j < n && ((src[j] >= 'a' && src[j] <= 'z') || (src[j] >= 'A' && src[j] <= 'Z'))) j += 1;
        i = j;
        regexAllowed = false;
        prevWasDot = false;
        pendingControlParen = false;
        pendingForKeyword = false;
        return true;
      }
      j += 1;
    }
    return false;
  };
  const tryScanCPPRaw = (quotePos) => {
    let j = quotePos + 1;
    const delimStart = j;
    while (j < n && src[j] !== '(') {
      const c = src[j];
      if (c === ' ' || c === '\t' || c === '\n' || c === '\r' || c === ')' || c === '\\' || j - delimStart > 16) return false;
      j += 1;
    }
    if (j >= n || src[j] !== '(') return false;
    const closing = `)${src.slice(delimStart, j)}"`;
    const end = src.indexOf(closing, j + 1);
    i = end >= 0 ? end + closing.length : n;
    return true;
  };

  while (i < n) {
    const ch = src[i];
    const next = i + 1 < n ? src[i + 1] : '';
    if (ch === ' ' || ch === '\t' || ch === '\r' || ch === '\n' || ch === '\f' || ch === '\v') {
      i += 1;
      continue;
    }
    if (ch === '/' && next === '/') {
      const start = i + 2;
      i += 2;
      while (i < n && src[i] !== '\n') i += 1;
      countInvariantAnchorsInCommentTextNode(src.slice(start, i), counts);
      continue;
    }
    if (ch === '/' && next === '*') {
      const start = i + 2;
      const end = src.indexOf('*/', start);
      const stop = end >= 0 ? end : n;
      countInvariantAnchorsInCommentTextNode(src.slice(start, stop), counts);
      i = end >= 0 ? end + 2 : n;
      continue;
    }
    if (isJSX && ((ch === '<' && next === '/') || (ch === '/' && next === '>'))) {
      i += 2;
      regexAllowed = false;
      prevWasDot = false;
      pendingControlParen = false;
      pendingForKeyword = false;
      continue;
    }
    if (isJS && ch === '/' && regexAllowed) {
      pendingControlParen = false;
      pendingForKeyword = false;
      if (tryScanJSRegex()) continue;
      i += 1;
      regexAllowed = true;
      prevWasDot = false;
      continue;
    }
    if ((isKT || isJava) && ch === '"' && i + 2 < n && src[i + 1] === '"' && src[i + 2] === '"') {
      pendingControlParen = false;
      pendingForKeyword = false;
      i += 3;
      if (isKT) {
        scanKotlinString(true);
      } else {
        while (i < n) {
          if (src[i] === '\\') {
            skipEscaped();
            continue;
          }
          if (src[i] === '"' && i + 2 < n && src[i + 1] === '"' && src[i + 2] === '"') {
            i += 3;
            break;
          }
          i += 1;
        }
      }
      continue;
    }
    if (ch === '"') {
      pendingControlParen = false;
      pendingForKeyword = false;
      i += 1;
      if (isKT) scanKotlinString(false);
      else {
        scanQuoted('"');
        regexAllowed = false;
        prevWasDot = false;
      }
      continue;
    }
    if (ch === '\'') {
      pendingControlParen = false;
      pendingForKeyword = false;
      if (isCPP && i > 0 && i + 1 < n && isHex(src[i - 1]) && isHex(src[i + 1])) {
        let j = i - 1;
        while (j > 0 && (isIdentPart(src[j - 1]) || src[j - 1] === '\'')) j -= 1;
        if (src[j] >= '0' && src[j] <= '9') {
          i += 1;
          continue;
        }
      }
      i += 1;
      scanQuoted('\'');
      regexAllowed = false;
      prevWasDot = false;
      continue;
    }
    if (ch === '`') {
      pendingControlParen = false;
      pendingForKeyword = false;
      i += 1;
      if (isJS) scanJSTemplate();
      else if (isKT) {
        while (i < n && src[i] !== '`' && src[i] !== '\n') i += 1;
        if (i < n && src[i] === '`') i += 1;
      }
      continue;
    }
    if (ch === '{') {
      if (interpStack.length > 0) interpStack[interpStack.length - 1].braceDepth += 1;
      i += 1;
      regexAllowed = true;
      prevWasDot = false;
      pendingControlParen = false;
      pendingForKeyword = false;
      continue;
    }
    if (ch === '}') {
      i += 1;
      if (interpStack.length > 0) {
        const top = interpStack[interpStack.length - 1];
        top.braceDepth -= 1;
        if (top.braceDepth === 0) {
          interpStack.pop();
          if (top.kind === '`') scanJSTemplate();
          else if (top.kind === '"') scanKotlinString(false);
          else if (top.kind === 'T') scanKotlinString(true);
          continue;
        }
      }
      regexAllowed = true;
      prevWasDot = false;
      pendingControlParen = false;
      pendingForKeyword = false;
      continue;
    }
    if (isIdentStart(ch)) {
      const start = i;
      i += 1;
      while (i < n && isIdentPart(src[i])) i += 1;
      const word = src.slice(start, i);
      if (isCPP && i < n && src[i] === '"' && (word === 'R' || word === 'u8R' || word === 'uR' || word === 'UR' || word === 'LR')) {
        if (tryScanCPPRaw(i)) {
          regexAllowed = false;
          prevWasDot = false;
          pendingControlParen = false;
          pendingForKeyword = false;
          continue;
        }
      }
      if (!prevWasDot && controlCondKeywords.has(word)) {
        pendingControlParen = true;
        pendingForKeyword = word === 'for';
        regexAllowed = false;
      } else if (!prevWasDot && pendingForKeyword && word === 'await') {
        pendingControlParen = true;
        pendingForKeyword = false;
        regexAllowed = false;
      } else {
        pendingControlParen = false;
        pendingForKeyword = false;
        regexAllowed = !prevWasDot && regexPrefixKeywords.has(word);
      }
      prevWasDot = false;
      continue;
    }
    if (ch >= '0' && ch <= '9') {
      i += 1;
      while (i < n && (isIdentPart(src[i]) || (isCPP && src[i] === '\''))) i += 1;
      regexAllowed = false;
      prevWasDot = false;
      pendingControlParen = false;
      pendingForKeyword = false;
      continue;
    }
    if ((ch === '+' && next === '+') || (ch === '-' && next === '-')) {
      i += 2;
      regexAllowed = false;
      prevWasDot = false;
      pendingControlParen = false;
      pendingForKeyword = false;
      continue;
    }
    if (ch === '(') {
      if (isJS) parenStack.push(pendingControlParen);
      regexAllowed = true;
      prevWasDot = false;
      pendingControlParen = false;
      pendingForKeyword = false;
    } else if (ch === ')') {
      regexAllowed = isJS && parenStack.length > 0 ? parenStack.pop() : false;
      prevWasDot = false;
      pendingControlParen = false;
      pendingForKeyword = false;
    } else if (ch === ']') {
      regexAllowed = false;
      prevWasDot = false;
      pendingControlParen = false;
      pendingForKeyword = false;
    } else if (ch === '.') {
      regexAllowed = false;
      prevWasDot = true;
      pendingControlParen = false;
      pendingForKeyword = false;
    } else if ('[,;:?=!&|^~+-*/%<>'.includes(ch)) {
      regexAllowed = true;
      prevWasDot = false;
      pendingControlParen = false;
      pendingForKeyword = false;
    } else {
      prevWasDot = false;
      pendingControlParen = false;
      pendingForKeyword = false;
    }
    i += 1;
  }
}

function countScriptHashCommentInvariantAnchorsNode(relSlash, src, counts, malformed = null) {
  const text = src.replace(/\r\n/g, '\n');
  const n = text.length;
  const isPython = relSlash.toLowerCase().endsWith('.py');
  if (isPython) {
    for (let i = 0; i < n; ) {
      const ch = text[i];
      if (ch === '"' || ch === '\'') {
        if (i + 2 < n && text[i + 1] === ch && text[i + 2] === ch) {
          const q = ch;
          i += 3;
          while (i < n) {
            if (text[i] === '\\' && i + 1 < n) {
              i += 2;
              continue;
            }
            if (text[i] === q && i + 2 < n && text[i + 1] === q && text[i + 2] === q) {
              i += 3;
              break;
            }
            i += 1;
          }
          continue;
        }
        const q = ch;
        i += 1;
        while (i < n && text[i] !== '\n') {
          if (text[i] === '\\' && i + 1 < n) {
            i += 2;
            continue;
          }
          if (text[i] === q) {
            i += 1;
            break;
          }
          i += 1;
        }
        continue;
      }
      if (ch === '#') {
        const start = i + 1;
        while (i < n && text[i] !== '\n') i += 1;
        const commentText = text.slice(start, i);
        countInvariantAnchorsInCommentTextNode(commentText, counts);
        collectMalformedInvariantAnchorsNode(relSlash, commentText, malformed);
        continue;
      }
      i += 1;
    }
    return;
  }

  for (let i = 0; i < n; ) {
    const ch = text[i];
    if (ch === '\\' && i + 1 < n) {
      i += 2;
      continue;
    }
    if (ch === '\'') {
      i += 1;
      while (i < n && text[i] !== '\'') i += 1;
      if (i < n) i += 1;
      continue;
    }
    if (ch === '"') {
      i += 1;
      while (i < n) {
        if (text[i] === '\\' && i + 1 < n) {
          i += 2;
          continue;
        }
        if (text[i] === '"') {
          i += 1;
          break;
        }
        i += 1;
      }
      continue;
    }
    if (ch === '#') {
      const prev = i > 0 ? text[i - 1] : '\n';
      if ('\n\r \t;|&()'.includes(prev)) {
        const start = i + 1;
        while (i < n && text[i] !== '\n') i += 1;
        const commentText = text.slice(start, i);
        countInvariantAnchorsInCommentTextNode(commentText, counts);
        collectMalformedInvariantAnchorsNode(relSlash, commentText, malformed);
        continue;
      }
    }
    i += 1;
  }
}

function isInvariantAnchorProdFileNode(relSlash) {
  const norm = relSlash.replace(/\\/g, '/').replace(/^\.\//, '');
  if (!INVARIANT_ANCHOR_SCAN_ROOTS.some((root) => norm.startsWith(`${root}/`))) return false;
  const wrapped = `/${norm}/`;
  if (INVARIANT_ANCHOR_SKIP_SEGMENTS.some((seg) => wrapped.includes(seg))) return false;
  const base = path.posix.basename(norm);
  if (
    base.endsWith('_test.go') ||
    base.endsWith('.test.js') ||
    base.endsWith('.test.ts') ||
    base.endsWith('.test.cjs')
  ) {
    return false;
  }
  if (INVARIANT_ANCHOR_SKIP_EXACT.has(norm)) return false;
  return INVARIANT_ANCHOR_ALLOWED_EXTS.has(path.posix.extname(base).toLowerCase());
}

function isInvariantAnchorOpsScriptFileNode(relSlash) {
  const norm = relSlash.replace(/\\/g, '/').replace(/^\.\//, '');
  if (!norm.startsWith('scripts/')) return false;
  const wrapped = `/${norm}/`;
  if (['/testdata/', '/node_modules/', '/__pycache__/', '/build/'].some((seg) => wrapped.includes(seg))) return false;
  const base = path.posix.basename(norm).toLowerCase();
  if (base === 'conftest.py' || base.startsWith('test_') || base.includes('.test.') || base.includes('_test.')) {
    return false;
  }
  if (norm === 'scripts/git-hooks/pre-push') return true;
  const ext = path.posix.extname(base);
  return ext === '.py' || ext === '.sh';
}

function collectRepoInvariantRefCountsNode(repoRoot) {
  const counts = new Map();
  const malformed = [];
  const walkProd = (dirAbs) => {
    for (const entry of fs.readdirSync(dirAbs, { withFileTypes: true })) {
      const full = path.join(dirAbs, entry.name);
      const relSlash = path.relative(repoRoot, full).replace(/\\/g, '/');
      const wrapped = `/${relSlash}/`;
      if (INVARIANT_ANCHOR_SKIP_SEGMENTS.some((seg) => wrapped.includes(seg))) continue;
      if (entry.isDirectory()) {
        walkProd(full);
      } else if (entry.isFile() && isInvariantAnchorProdFileNode(relSlash)) {
        const src = fs.readFileSync(full, 'utf8');
        const ext = path.posix.extname(relSlash).toLowerCase();
        if (ext === '.go') countGoCommentInvariantAnchorsNode(src, counts);
        else countCLikeCommentInvariantAnchorsNode(src, ext, counts);
      }
    }
  };
  for (const rootRel of INVARIANT_ANCHOR_SCAN_ROOTS) {
    const absRoot = path.join(repoRoot, ...rootRel.split('/'));
    assert.equal(fs.existsSync(absRoot), true, `required scan root ${rootRel} does not exist`);
    walkProd(absRoot);
  }

  const scriptsDir = path.join(repoRoot, 'scripts');
  if (fs.existsSync(scriptsDir)) {
    const walkScripts = (dirAbs) => {
      for (const entry of fs.readdirSync(dirAbs, { withFileTypes: true })) {
        const full = path.join(dirAbs, entry.name);
        if (entry.isDirectory()) {
          if (['testdata', 'node_modules', '__pycache__', 'build'].includes(entry.name)) continue;
          walkScripts(full);
        } else if (entry.isFile()) {
          const relSlash = path.relative(repoRoot, full).replace(/\\/g, '/');
          if (!isInvariantAnchorOpsScriptFileNode(relSlash)) continue;
          const src = fs.readFileSync(full, 'utf8');
          countScriptHashCommentInvariantAnchorsNode(relSlash, src, counts, malformed);
        }
      }
    };
    walkScripts(scriptsDir);
  }
  return { counts, malformed };
}

function evaluateInvariantsLifecycleNode(overviewText, retiredText, shardSectionOwner, refCounts, baselineSections) {
  const errs = [];
  const { registered, errs: routingErrs } = parseOverviewRoutingTableSectionsNode(overviewText);
  errs.push(...routingErrs);
  const { retired, errs: retiredErrs } = parseRetiredInvariantsTableNode(retiredText);
  errs.push(...retiredErrs);

  // Rule A: Active bidirectional exact registration + shard ownership parity.
  for (const secID of [...shardSectionOwner.keys()].sort()) {
    const actualShard = shardSectionOwner.get(secID);
    if (!registered.has(secID)) {
      errs.push(`Rule A: shard ${actualShard} defines ### ${secID} which is not registered in docs/INVARIANTS.md routing table`);
      continue;
    }
    if (registered.get(secID) !== actualShard) {
      errs.push(`Rule A: section §${secID} belongs to docs/invariants/${actualShard} on disk, but docs/INVARIANTS.md routing table assigns it to ${registered.get(secID)}`);
    }
  }
  for (const secID of [...registered.keys()].sort()) {
    if (!shardSectionOwner.has(secID)) {
      errs.push(`Rule A: docs/INVARIANTS.md routing table declares §${secID} under ${registered.get(secID)}, but no ### ${secID} section exists in docs/invariants/*.md`);
    }
  }

  // Rule B: Tombstone disjointness & zero silent deletion of historical baseline sections.
  for (const secID of [...retired.keys()].sort()) {
    if (registered.has(secID)) {
      errs.push(`Rule B: section §${secID} collides between active routing table (${registered.get(secID)}) and docs/INVARIANTS_RETIRED.md (retired IDs are permanently sealed)`);
    } else if (shardSectionOwner.has(secID)) {
      errs.push(`Rule B: section §${secID} collides between active shard (${shardSectionOwner.get(secID)}) and docs/INVARIANTS_RETIRED.md (retired IDs are permanently sealed)`);
    }
  }
  const seenBaseline = new Set();
  for (const secID of baselineSections) {
    if (seenBaseline.has(secID)) {
      errs.push(`Rule B: duplicate section ${JSON.stringify(secID)} in HISTORICAL_BASELINE_SECTIONS`);
      continue;
    }
    seenBaseline.add(secID);
    if (!registered.has(secID) && !retired.has(secID)) {
      errs.push(`Rule B: historical baseline section §${secID} vanished without a tombstone; restore it or record its retirement in docs/INVARIANTS_RETIRED.md`);
    }
  }

  // Rule C: Live-code bidirectional ref_count GC.
  for (const secID of [...registered.keys()].sort()) {
    if ((refCounts.get(secID) || 0) < 1) {
      errs.push(`Rule C: active section §${secID} (${registered.get(secID)}) has live ref_count=0; either attach // INVARIANT(§${secID}) to active source/script code or retire this zombie section to docs/INVARIANTS_RETIRED.md`);
    }
  }
  for (const secID of [...retired.keys()].sort()) {
    const n = refCounts.get(secID) || 0;
    if (n > 0) {
      errs.push(`Rule C: retired section §${secID} still has live code ref_count=${n}; remove all remaining INVARIANT(§${secID}) references before retiring`);
    }
  }
  for (const secID of [...refCounts.keys()].sort()) {
    const n = refCounts.get(secID) || 0;
    if (n > 0 && !registered.has(secID) && !retired.has(secID)) {
      errs.push(`Rule C: unknown/dangling section §${secID} has live code ref_count=${n} but is neither registered in docs/INVARIANTS.md nor retired in docs/INVARIANTS_RETIRED.md`);
    }
  }
  return errs;
}

test('invariant: B-tree invariants ledger size, section & bullet density, lifecycle GC, bidirectional anti-orphan, heading discipline & AGENTS.md links (Go/Node dual gate)', () => {
  const overviewPath = path.join(REPO_ROOT, 'docs/INVARIANTS.md');
  const overviewBuf = fs.readFileSync(overviewPath);
  assert.ok(
    overviewBuf.length > 0 && overviewBuf.length <= 24000,
    `docs/INVARIANTS.md size is ${overviewBuf.length} bytes, must be in (0, 24000]`
  );
  const overviewText = overviewBuf.toString('utf8').replace(/\r\n/g, '\n');

  const overviewBullets = checkInvariantBulletLengthsNode('docs/INVARIANTS.md', overviewText);
  assert.deepEqual(
    overviewBullets.violations,
    [],
    `${INVARIANT_BULLET_LIMIT_GUIDANCE}: ${JSON.stringify(overviewBullets.violations)}`
  );

  const shardsDir = path.join(REPO_ROOT, 'docs/invariants');
  const shardNameRe = /^\d{2}[a-z]?-[a-z0-9-]+\.md$/;
  const diskEntries = fs.readdirSync(shardsDir, { withFileTypes: true });
  const gotShards = [];
  const diskShardSet = new Set();
  for (const entry of diskEntries) {
    if (entry.isDirectory()) {
      if (entry.name === 'seals') continue;
      assert.fail(`docs/invariants must not contain subdirectory ${entry.name}`);
    }
    if (entry.name === 'salt-ledger.json') continue;
    assert.equal(entry.name.endsWith('.md'), true, `docs/invariants must not contain non-.md file ${entry.name}`);
    assert.match(
      entry.name,
      shardNameRe,
      `docs/invariants/${entry.name} must match B-tree shard naming pattern ^\\d{2}[a-z]?-[a-z0-9-]+\\.md$`
    );
    gotShards.push(entry.name);
    diskShardSet.add(entry.name);
  }
  gotShards.sort();
  assert.ok(gotShards.length >= 7, `docs/invariants shard count = ${gotShards.length}, want >= 7`);

  // Bidirectional anti-orphan check between docs/INVARIANTS.md and docs/invariants/*.md.
  const linkRe = /invariants\/([A-Za-z0-9._-]+\.md)/g;
  const linkedShardSet = new Set();
  let linkMatch;
  while ((linkMatch = linkRe.exec(overviewText)) !== null) {
    const name = linkMatch[1];
    linkedShardSet.add(name);
    assert.equal(
      diskShardSet.has(name),
      true,
      `docs/INVARIANTS.md links to missing shard invariants/${name}`
    );
  }
  for (const name of gotShards) {
    assert.equal(
      linkedShardSet.has(name),
      true,
      `orphan shard docs/invariants/${name} is not linked from docs/INVARIANTS.md via invariants/${name}`
    );
  }

  // Heading version/wave tag ban and strict ### X.Y section enforcement.
  const sectionStartRe = /^###\s+(\d+\.\d+)\s+/;
  const anyH3Re = /^###(?:\s|$)/;
  const anyH2OrH3Re = /^###?\s+/;
  const headingForbiddenRe = /\bv\d+\.(?:\d+|x)\b|\b(?:Rev\d*(?:-[A-Za-z0-9]+)+|Pro-[A-Za-z]+-\d+|Wave-[0-9A-Za-z-]+|WP\d+)\b/i;

  overviewText.split('\n').forEach((line, idx) => {
    assert.equal(
      sectionStartRe.test(line),
      false,
      `docs/INVARIANTS.md:${idx + 1} must not embed numbered invariant section ${JSON.stringify(line)}`
    );
    if (anyH2OrH3Re.test(line)) {
      const m = headingForbiddenRe.exec(line);
      assert.equal(
        m,
        null,
        `docs/INVARIANTS.md:${idx + 1} heading must not embed version/wave token ${m ? m[0] : ''}: ${line}`
      );
    }
  });

  const sectionOwner = new Map();
  for (const name of gotShards) {
    const buf = fs.readFileSync(path.join(shardsDir, name));
    assert.ok(
      buf.length > 0 && buf.length <= 40000,
      `docs/invariants/${name} size is ${buf.length} bytes, must be in (0, 40000]`
    );
    const shardText = buf.toString('utf8').replace(/\r\n/g, '\n');
    const shardBullets = checkInvariantBulletLengthsNode(`docs/invariants/${name}`, shardText);
    assert.deepEqual(
      shardBullets.violations,
      [],
      `${INVARIANT_BULLET_LIMIT_GUIDANCE}: ${JSON.stringify(shardBullets.violations)}`
    );
    const lines = shardText.split('\n');
    let firstSecIdx = -1;
    lines.forEach((line, idx) => {
      if (anyH2OrH3Re.test(line)) {
        const m = headingForbiddenRe.exec(line);
        assert.equal(
          m,
          null,
          `docs/invariants/${name}:${idx + 1} heading must not embed version/wave token ${m ? m[0] : ''}: ${line}`
        );
      }
      if (anyH3Re.test(line)) {
        assert.equal(
          sectionStartRe.test(line),
          true,
          `docs/invariants/${name}:${idx + 1} non-standard ### heading must match ^### \\d+\\.\\d+ : ${line}`
        );
        if (firstSecIdx < 0) firstSecIdx = idx;
      }
    });
    assert.ok(firstSecIdx >= 0, `docs/invariants/${name} must define at least one ### X.Y section`);
    const preambleBytes = Buffer.byteLength(lines.slice(0, firstSecIdx).join('\n') + '\n', 'utf8');
    assert.ok(
      preambleBytes <= 8500,
      `docs/invariants/${name} preamble before first section is ${preambleBytes} bytes, limit is 8500`
    );

    for (let i = 0; i < lines.length; ) {
      if (/^##\s+/.test(lines[i])) {
        let j = i + 1;
        while (j < lines.length && !anyH2OrH3Re.test(lines[j])) j += 1;
        const h2Intro = lines.slice(i, j).join('\n') + (j < lines.length ? '\n' : '');
        const h2Bytes = Buffer.byteLength(h2Intro, 'utf8');
        assert.ok(
          h2Bytes <= 8500,
          `docs/invariants/${name} ## intro block at line ${i + 1} is ${h2Bytes} bytes, limit is 8500`
        );
        i = j;
        continue;
      }
      const m = sectionStartRe.exec(lines[i]);
      if (!m) {
        i += 1;
        continue;
      }
      const secID = m[1];
      let j = i + 1;
      while (j < lines.length && !anyH2OrH3Re.test(lines[j])) j += 1;
      const secText = lines.slice(i, j).join('\n') + (j < lines.length ? '\n' : '');
      const secBytes = Buffer.byteLength(secText, 'utf8');
      assert.ok(
        secBytes <= 8500,
        `docs/invariants/${name} section ### ${secID} size is ${secBytes} bytes, limit is 8500`
      );
      assert.equal(
        sectionOwner.has(secID),
        false,
        `duplicate invariant section ### ${secID} found in both ${sectionOwner.get(secID)} and ${name}`
      );
      sectionOwner.set(secID, name);
      i = j;
    }
  }

  const retiredPath = path.join(REPO_ROOT, 'docs/INVARIANTS_RETIRED.md');
  assert.equal(fs.existsSync(retiredPath), true, 'docs/INVARIANTS_RETIRED.md must exist');
  const retiredText = fs.readFileSync(retiredPath, 'utf8').replace(/\r\n/g, '\n');
  const { counts: refCounts, malformed: scriptMalformed } = collectRepoInvariantRefCountsNode(REPO_ROOT);
  assert.deepEqual(scriptMalformed, [], `malformed script INVARIANT anchors detected:\n${scriptMalformed.join('\n')}`);
  const lifecycleErrs = evaluateInvariantsLifecycleNode(
    overviewText,
    retiredText,
    sectionOwner,
    refCounts,
    HISTORICAL_BASELINE_SECTIONS
  );
  assert.deepEqual(lifecycleErrs, [], `invariants lifecycle GC gate failed:\n${lifecycleErrs.join('\n')}`);

  // Verify root AGENTS.md and all discovered subdirectory AGENTS.md shard links point to real shards on disk.
  const shardBareNameRe = /\b(\d{2}[a-z]?-[a-z0-9-]+\.md)\b/g;
  const skipWalkDirs = new Set(['.git', 'node_modules', 'build', 'vendor', 'reader_dist']);
  const agentsFiles = [];
  const walkAgents = (dir) => {
    for (const entry of fs.readdirSync(dir, { withFileTypes: true })) {
      const full = path.join(dir, entry.name);
      if (entry.isDirectory()) {
        if (!skipWalkDirs.has(entry.name)) walkAgents(full);
      } else if (entry.isFile() && entry.name === 'AGENTS.md') {
        agentsFiles.push(path.relative(REPO_ROOT, full).replace(/\\/g, '/'));
      }
    }
  };
  walkAgents(REPO_ROOT);
  assert.ok(agentsFiles.length >= 10, `expected at least 10 AGENTS.md files checked for shard links, got ${agentsFiles.length}`);
  for (const rel of agentsFiles.sort()) {
    const text = fs.readFileSync(path.join(REPO_ROOT, rel), 'utf8').replace(/\r\n/g, '\n');
    for (const re of [/invariants\/([A-Za-z0-9._-]+\.md)/g, shardBareNameRe]) {
      let m;
      while ((m = re.exec(text)) !== null) {
        assert.equal(
          diskShardSet.has(m[1]),
          true,
          `${rel} references missing invariants shard ${m[1]}`
        );
      }
    }
  }
});

test('invariant: lifecycle GC, retired tombstones & 1350B bullet limit self-test (Node gate)', () => {
  const baseOverview = [
    '| 活页分册 | 覆盖节号 | 核心故障域与契约范围 |',
    '| :--- | :--- | :--- |',
    '| [02-sqlite-tx-and-multi-db-schemas.md](invariants/02-sqlite-tx-and-multi-db-schemas.md) | `§2.1 ~ §2.9` | SQLite |',
    '| [03-union-archive-and-watch.md](invariants/03-union-archive-and-watch.md) | `§4.1 ~ §4.4` | Union |',
  ].join('\n');
  const emptyRetired = [
    '# Retired',
    '| 退役节号 | 原简短标题 | 退役日期/版本 | 退役原因与替代方案 |',
    '| :--- | :--- | :--- | :--- |',
  ].join('\n');
  const baseline = ['2.1', '2.2', '2.3', '2.4', '2.5', '2.6', '2.7', '2.8', '2.9', '4.1', '4.2', '4.3', '4.4'];
  const makeOwners = () => {
    const m = new Map();
    for (let i = 1; i <= 9; i += 1) m.set(`2.${i}`, '02-sqlite-tx-and-multi-db-schemas.md');
    for (let i = 1; i <= 4; i += 1) m.set(`4.${i}`, '03-union-archive-and-watch.md');
    return m;
  };
  const makeRefs = () => new Map(baseline.map((id) => [id, 2]));

  // 1. Bullet > 1350 B blocked; indented sub-bullets + ordered list neighbors pass.
  const docOver = [
    '- **契约红线**：',
    '  1. **主库**：',
    '     - short nested item A',
    '  2. **次库**：ordered item terminates previous bullet',
    `  - ${'a'.repeat(1347)}`,
    '```',
    `- ${'z'.repeat(1500)}`,
    '```',
  ].join('\n');
  const resOver = checkInvariantBulletLengthsNode('virtual/02.md', docOver);
  assert.equal(resOver.violations.length, 1);
  assert.equal(resOver.violations[0].line, 5);

  const docOk = [
    '- **契约红线**：',
    '  1. **主库**：',
    `     - ${'x'.repeat(900)}`,
    `     - ${'y'.repeat(900)}`,
    `  2. **次库**：${'w'.repeat(900)}`,
  ].join('\n');
  assert.deepEqual(checkInvariantBulletLengthsNode('virtual/ok.md', docOk).violations, []);

  // 2. Adding §2.10 passes without hardcode edits.
  const overview210 = baseOverview.replace('`§2.1 ~ §2.9`', '`§2.1 ~ §2.10`');
  const owners210 = makeOwners();
  owners210.set('2.10', '02-sqlite-tx-and-multi-db-schemas.md');
  const refs210 = makeRefs();
  refs210.set('2.10', 1);
  assert.deepEqual(evaluateInvariantsLifecycleNode(overview210, emptyRetired, owners210, refs210, baseline), []);

  // 3. Clean retirement of §4.3 passes.
  const overviewNo43 = baseOverview.replace('`§4.1 ~ §4.4`', '`§4.1 ~ §4.2`、`§4.4`');
  const ownersNo43 = makeOwners();
  ownersNo43.delete('4.3');
  const refsZero43 = makeRefs();
  refsZero43.set('4.3', 0);
  const retired43 = `${emptyRetired}\n| \`§4.3\` | 旧进度合并 | 2026-12-22 | 子系统已退役并替代 |\n`;
  assert.deepEqual(evaluateInvariantsLifecycleNode(overviewNo43, retired43, ownersNo43, refsZero43, baseline), []);

  // 4. Silent deletion, live-ref retirement, empty reason, collision, and zombie active section all blocked.
  assert.ok(evaluateInvariantsLifecycleNode(overviewNo43, emptyRetired, ownersNo43, refsZero43, baseline).length > 0);
  const refsLive43 = makeRefs();
  refsLive43.set('4.3', 1);
  assert.ok(evaluateInvariantsLifecycleNode(overviewNo43, retired43, ownersNo43, refsLive43, baseline).length > 0);
  const retiredEmptyReason = `${emptyRetired}\n| \`§4.3\` | 旧进度合并 | 2026-12-22 |   |\n`;
  assert.ok(evaluateInvariantsLifecycleNode(overviewNo43, retiredEmptyReason, ownersNo43, refsZero43, baseline).length > 0);
  assert.ok(evaluateInvariantsLifecycleNode(baseOverview, retired43, makeOwners(), makeRefs(), baseline).length > 0);
  assert.ok(evaluateInvariantsLifecycleNode(baseOverview, emptyRetired, makeOwners(), refsZero43, baseline).length > 0);

  // Unknown/dangling section §9.99 and malformed script anchors must be blocked.
  const refsUnknown = makeRefs();
  refsUnknown.set('9.99', 1);
  assert.ok(
    evaluateInvariantsLifecycleNode(baseOverview, emptyRetired, makeOwners(), refsUnknown, baseline).some((m) =>
      m.includes('unknown/dangling section §9.99')
    )
  );
  const badCounts = new Map();
  const badMalformed = [];
  countScriptHashCommentInvariantAnchorsNode('scripts/bad.sh', '# INVARIANT(6.13)\n# INVARIANT（§6.13）\n', badCounts, badMalformed);
  assert.equal(badMalformed.length, 2);
});

function stripJSCommentsPreserveLines(source) {
  let out = '';
  let i = 0;
  const n = source.length;
  let regexAllowed = true;
  let prevWasDot = false;
  let pendingControlParen = false;
  let pendingForKeyword = false;
  const parenStack = [];
  const templateStack = [];

  const regexPrefixKeywords = new Set([
    'return', 'throw', 'case', 'delete', 'void', 'typeof', 'yield', 'await',
    'in', 'instanceof', 'of', 'new', 'else', 'do',
  ]);
  const controlCondKeywords = new Set(['if', 'while', 'for', 'with']);
  const isIdentStart = (ch) => (ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z') || ch === '_' || ch === '$';
  const isIdentPart = (ch) => isIdentStart(ch) || (ch >= '0' && ch <= '9');

  const scanTemplateBody = () => {
    while (i < n) {
      const ch = source[i];
      if (ch === '\\') {
        const end = (i + 2 < n && source[i + 1] === '\r' && source[i + 2] === '\n')
          ? i + 3
          : Math.min(n, i + 2);
        out += source.slice(i, end);
        i = end;
        continue;
      }
      if (ch === '`') {
        out += '`';
        i += 1;
        regexAllowed = false;
        prevWasDot = false;
        pendingControlParen = false;
        pendingForKeyword = false;
        return;
      }
      if (ch === '$' && i + 1 < n && source[i + 1] === '{') {
        out += '${';
        i += 2;
        templateStack.push({ braceDepth: 1 });
        regexAllowed = true;
        prevWasDot = false;
        pendingControlParen = false;
        pendingForKeyword = false;
        return;
      }
      out += ch;
      i += 1;
    }
  };

  const scanQuotedString = (quote) => {
    out += quote;
    i += 1;
    while (i < n) {
      const ch = source[i];
      if (ch === '\\') {
        const end = (i + 2 < n && source[i + 1] === '\r' && source[i + 2] === '\n')
          ? i + 3
          : Math.min(n, i + 2);
        out += source.slice(i, end);
        i = end;
        continue;
      }
      out += ch;
      i += 1;
      if (ch === quote || ch === '\n') {
        return;
      }
    }
  };

  const tryScanRegex = () => {
    let j = i + 1;
    let inClass = false;
    while (j < n) {
      const ch = source[j];
      if (ch === '\n' || ch === '\r') return false;
      if (ch === '\\') {
        if (j + 1 >= n || source[j + 1] === '\n' || source[j + 1] === '\r') return false;
        j += 2;
        continue;
      }
      if (ch === '[') {
        inClass = true;
        j += 1;
        continue;
      }
      if (ch === ']') {
        inClass = false;
        j += 1;
        continue;
      }
      if (ch === '/' && !inClass) {
        j += 1;
        while (j < n && ((source[j] >= 'a' && source[j] <= 'z') || (source[j] >= 'A' && source[j] <= 'Z'))) {
          j += 1;
        }
        out += source.slice(i, j);
        i = j;
        regexAllowed = false;
        prevWasDot = false;
        pendingControlParen = false;
        pendingForKeyword = false;
        return true;
      }
      j += 1;
    }
    return false;
  };

  while (i < n) {
    const ch = source[i];
    const next = i + 1 < n ? source[i + 1] : '';

    if (ch === ' ' || ch === '\t' || ch === '\r' || ch === '\n' || ch === '\f' || ch === '\v') {
      out += ch;
      i += 1;
      continue;
    }

    // Line comment // ...
    if (ch === '/' && next === '/') {
      i += 2;
      while (i < n && source[i] !== '\n') i += 1;
      continue;
    }

    // Block comment /* ... */ (preserve line count; emit single space if single-line to avoid token pasting)
    if (ch === '/' && next === '*') {
      const end = source.indexOf('*/', i + 2);
      const stop = end >= 0 ? end + 2 : n;
      let sawNewline = false;
      for (let k = i; k < stop; k += 1) {
        if (source[k] === '\n') {
          out += '\n';
          sawNewline = true;
        }
      }
      if (!sawNewline) out += ' ';
      i = stop;
      continue;
    }

    // Regex literal /.../flags
    if (ch === '/' && regexAllowed) {
      pendingControlParen = false;
      pendingForKeyword = false;
      if (tryScanRegex()) continue;
      out += '/';
      i += 1;
      regexAllowed = true;
      prevWasDot = false;
      continue;
    }

    // Single- or double-quoted string literal (preserved verbatim so embedded // never strips code)
    if (ch === '\'' || ch === '"') {
      pendingControlParen = false;
      pendingForKeyword = false;
      scanQuotedString(ch);
      regexAllowed = false;
      prevWasDot = false;
      continue;
    }

    // Template literal `...` with nested ${...} interpolation support
    if (ch === '`') {
      pendingControlParen = false;
      pendingForKeyword = false;
      out += '`';
      i += 1;
      scanTemplateBody();
      continue;
    }

    if (ch === '{') {
      if (templateStack.length > 0) {
        templateStack[templateStack.length - 1].braceDepth += 1;
      }
      out += ch;
      i += 1;
      regexAllowed = true;
      prevWasDot = false;
      pendingControlParen = false;
      pendingForKeyword = false;
      continue;
    }

    if (ch === '}') {
      out += ch;
      i += 1;
      if (templateStack.length > 0) {
        const top = templateStack[templateStack.length - 1];
        top.braceDepth -= 1;
        if (top.braceDepth === 0) {
          templateStack.pop();
          scanTemplateBody();
          continue;
        }
      }
      regexAllowed = true;
      prevWasDot = false;
      pendingControlParen = false;
      pendingForKeyword = false;
      continue;
    }

    if (isIdentStart(ch)) {
      const start = i;
      i += 1;
      while (i < n && isIdentPart(source[i])) i += 1;
      const word = source.slice(start, i);
      out += word;
      if (!prevWasDot && controlCondKeywords.has(word)) {
        pendingControlParen = true;
        pendingForKeyword = word === 'for';
        regexAllowed = false;
      } else if (!prevWasDot && pendingForKeyword && word === 'await') {
        pendingControlParen = true;
        pendingForKeyword = false;
        regexAllowed = false;
      } else {
        pendingControlParen = false;
        pendingForKeyword = false;
        regexAllowed = !prevWasDot && regexPrefixKeywords.has(word);
      }
      prevWasDot = false;
      continue;
    }

    if (ch >= '0' && ch <= '9') {
      const start = i;
      i += 1;
      while (i < n && isIdentPart(source[i])) i += 1;
      out += source.slice(start, i);
      regexAllowed = false;
      prevWasDot = false;
      pendingControlParen = false;
      pendingForKeyword = false;
      continue;
    }

    if ((ch === '+' && next === '+') || (ch === '-' && next === '-')) {
      out += source.slice(i, i + 2);
      i += 2;
      regexAllowed = false;
      prevWasDot = false;
      pendingControlParen = false;
      pendingForKeyword = false;
      continue;
    }

    out += ch;
    switch (ch) {
      case '(':
        parenStack.push(pendingControlParen);
        regexAllowed = true;
        prevWasDot = false;
        pendingControlParen = false;
        pendingForKeyword = false;
        break;
      case ')':
        regexAllowed = parenStack.length > 0 ? parenStack.pop() : false;
        prevWasDot = false;
        pendingControlParen = false;
        pendingForKeyword = false;
        break;
      case ']':
        regexAllowed = false;
        prevWasDot = false;
        pendingControlParen = false;
        pendingForKeyword = false;
        break;
      case '.':
        regexAllowed = false;
        prevWasDot = true;
        pendingControlParen = false;
        pendingForKeyword = false;
        break;
      case '[':
      case ',':
      case ';':
      case ':':
      case '?':
      case '=':
      case '!':
      case '&':
      case '|':
      case '^':
      case '~':
      case '+':
      case '-':
      case '*':
      case '/':
      case '%':
      case '<':
      case '>':
        regexAllowed = true;
        prevWasDot = false;
        pendingControlParen = false;
        pendingForKeyword = false;
        break;
      default:
        prevWasDot = false;
        pendingControlParen = false;
        pendingForKeyword = false;
        break;
    }
    i += 1;
  }

  return out;
}

function findHardcodedVersionLiterals(source, version) {
  const bare = version.replace(/^v/i, '');
  const parts = bare.split('.').map((p) => p.replace(/[.*+?^${}()|[\]\\]/g, '\\$&'));
  const dotSep = '\\\\{0,2}\\.';
  const joined = parts.join(dotSep);
  const re = new RegExp(
    `(?:(?<![0-9A-Za-z_.])|(?<=\\\\[bBsnrtfv]))(?:[vV])?${joined}(?![0-9]|\\\\{0,2}\\.[0-9])`,
    'g'
  );
  const stripped = stripJSCommentsPreserveLines(source);
  const lines = stripped.split(/\r?\n/);
  const hits = [];
  for (let idx = 0; idx < lines.length; idx += 1) {
    re.lastIndex = 0;
    let m;
    while ((m = re.exec(lines[idx])) !== null) {
      hits.push({ line: idx + 1, match: m[0], text: lines[idx].trim() });
    }
  }
  return hits;
}

test('invariant: scripts/*.test.cjs forbids hardcoding current internal/buildinfo.Version literal', () => {
  const buildinfoPath = path.join(REPO_ROOT, 'internal/buildinfo/buildinfo.go');
  const buildinfoSrc = fs.readFileSync(buildinfoPath, 'utf8');
  const versionMatch = buildinfoSrc.match(/var\s+Version\s*=\s*"(v\d+\.\d+\.\d+)"/);
  assert.ok(versionMatch, 'internal/buildinfo/buildinfo.go must define var Version = "vX.Y.Z"');
  const currentVersion = versionMatch[1];

  // Built-in lexer & detector self-tests using synthetic versions so the gate never embeds currentVersion.
  const synthVer = 'v99.88.77';
  const synthBare = '99.88.77';
  const synthEsc = '99\\.88\\.77';
  const selfSample = [
    `// comment mentioning ${synthVer} and ${synthBare} must be ignored`,
    `/* block comment\n * mentioning ${synthVer} and /${synthEsc}/\n */`,
    `const s1 = '${synthVer}';`,
    `const s2 = "https://example.com//${synthVer}";`,
    `const s3 = \`outer \${fn(\`inner // ${synthVer}\`) /* comment ${synthVer} */} // ${synthVer}\`;`,
    `if (ok) /https?:\\/\\/example\\.com/i.test(u); const s4 = /*${synthVer}*/'${synthVer}';`,
    `const r1 = /v${synthEsc}/; const r2 = /\\bv${synthEsc}\\b/;`,
    `const b1 = '${synthBare}'; const r3 = /${synthEsc}/; const r4 = new RegExp('${synthBare.replace(/\./g, '\\\\.')}');`,
    `const ok1 = 'v1.0.0'; const ok2 = '${synthVer}0'; const ok3 = 'my${synthVer}';`,
    `const ok4 = '1${synthBare}'; const ok5 = '${synthBare}1'; const ok6 = '1.${synthBare}'; const ok7 = '${synthBare}.1'; const ok8 = /${synthEsc}\\.1/;`,
  ].join('\n');
  const selfHits = findHardcodedVersionLiterals(selfSample, synthVer);
  assert.deepEqual(
    selfHits.map((h) => h.line),
    [5, 6, 7, 7, 8, 9, 9, 10, 10, 10],
    `expected exact hardcoded version hits across strings/templates/regex-escaped/bare forms, got ${JSON.stringify(selfHits)}`
  );

  // Explicit single-digit major synthetic boundary check (e.g. 18.7.6 / 8.7.61 must not false-positive for v8.7.6).
  const singleSample = [
    "const hit1 = /v8\\.7\\.6/;",
    "const hit2 = '8.7.6';",
    "const hit3 = /8\\.7\\.6/;",
    "const hit4 = /\\b8\\.7\\.6\\b/;",
    "const safe1 = '18.7.6';",
    "const safe2 = '8.7.61';",
    "const safe3 = '1.8.7.6';",
    "const safe4 = '8.7.6.1';",
    "const safe5 = /18\\.7\\.6/;",
  ].join('\n');
  const singleHits = findHardcodedVersionLiterals(singleSample, 'v8.7.6');
  assert.deepEqual(
    singleHits.map((h) => h.line),
    [1, 2, 3, 4],
    `expected exact hits on lines 1..4 without boundary false positives, got ${JSON.stringify(singleHits)}`
  );

  const scriptsDir = path.join(REPO_ROOT, 'scripts');
  const testFiles = fs
    .readdirSync(scriptsDir)
    .filter((name) => name.endsWith('.test.cjs'))
    .sort();
  assert.ok(testFiles.length > 0, 'scripts/ must contain .test.cjs files');

  const violations = [];
  for (const name of testFiles) {
    const abs = path.join(scriptsDir, name);
    const src = fs.readFileSync(abs, 'utf8');
    const hits = findHardcodedVersionLiterals(src, currentVersion);
    for (const hit of hits) {
      violations.push(`scripts/${name}:${hit.line}: ${hit.text}`);
    }
  }
  assert.deepEqual(
    violations,
    [],
    `scripts/*.test.cjs must not hardcode current buildinfo.Version (${currentVersion}); read internal/buildinfo/buildinfo.go dynamically or use an obvious historical fixture (e.g. v1.0.0):\n${violations.join('\n')}`
  );
});


// ---------------------------------------------------------------------------
// Pass Fingerprint Seals Gate (docs/invariants/seals/*.json)
// ---------------------------------------------------------------------------

const PASS_SEAL_SCHEMA_VERSION = 1;
const PASS_SEAL_EXCLUDED_DIRS = new Set([
  'node_modules',
  '__pycache__',
  'testdata',
  'tests',
  'test',
  '__tests__',
  'androidTest',
  'updatertest',
  'reader_dist',
  'dist',
  'build',
]);
const PASS_SEAL_EXCLUDED_TEST_SUFFIXES_LOWER = [
  '_test.go',
  '.test.js',
  '.test.jsx',
  '.test.cjs',
  '.test.mjs',
  '.test.ts',
  '.test.tsx',
  '.spec.js',
  '.spec.jsx',
  '.spec.cjs',
  '.spec.mjs',
  '.spec.ts',
  '.spec.tsx',
  '.e2e.py',
  '.e2e.js',
  '.e2e.ts',
  'test.kt',
  'tests.kt',
  'test.java',
  'tests.java',
  '_test.cpp',
  '_test.cc',
  '_test.c',
  '_test.py',
  '_test.sh',
  '.pyc',
  '.pyo',
];

class PassSealPathError extends Error {
  constructor(code, message) {
    super(message);
    this.code = code;
  }
}
const PASS_SEAL_PERFUNCTORY_WORDS = new Set([
  'ok',
  'pass',
  'todo',
  'test',
  'none',
  'wip',
  'fixme',
  'n/a',
  'na',
  'skip',
  'ignore',
  'tbd',
  'placeholder',
  'lgtm',
  'good',
  'fine',
  'yes',
  'no',
  'temp',
  'tmp',
]);
const PASS_SEAL_STALE_GUIDANCE =
  '生产代码已变更导致 pass 铅封崩断：若新引入跨层契约请执行 unseal 并挂 // INVARIANT(§X.Y) 入册；若确认仍为自解释无暗坑代码请重跑 seal 刷新铅封';
const RE_PASS_SEAL_SHA256 = /^[0-9a-f]{64}$/;
const RE_PASS_SEAL_INVARIANT_ANCHOR = /INVARIANT\(§\d+\.\d+(?:,\s*§\d+\.\d+)*\)/;
const RE_PASS_SEAL_REASON_SPLIT = /[\s\-_.:,;!?/\\|()[\]{}'"]+/;

function compareUtf8Bytes(a, b) {
  return Buffer.compare(Buffer.from(a, 'utf8'), Buffer.from(b, 'utf8'));
}

function normalizePassSealRelPath(raw) {
  if (typeof raw !== 'string') return { ok: false, error: 'target path must be a string' };
  const trimmed = raw.trim();
  if (!trimmed) return { ok: false, error: 'target path must be a non-empty repo-relative path' };
  if (trimmed.startsWith('/') || trimmed.startsWith('\\') || /^[A-Za-z]:/.test(trimmed)) {
    return { ok: false, error: `target path must be repo-relative, got ${JSON.stringify(raw)}` };
  }
  let s = trimmed.replace(/\\/g, '/');
  while (s.startsWith('./')) s = s.slice(2);
  s = s.replace(/\/+$/, '');
  if (!s || s === '.') return { ok: false, error: 'target path must be a non-empty repo-relative path' };
  if (s.startsWith('/') || /^[A-Za-z]:/.test(s)) {
    return { ok: false, error: `target path must be repo-relative, got ${JSON.stringify(raw)}` };
  }
  const parts = s.split('/').filter(Boolean);
  if (parts.some((p) => p === '.' || p === '..')) {
    return { ok: false, error: `target path must not contain '.' or '..': ${JSON.stringify(raw)}` };
  }
  return { ok: true, value: parts.join('/') };
}

function passSealHasExcludedDirSegment(relPosix) {
  if (!relPosix) return false;
  const parts = relPosix.split('/');
  for (let i = 0; i < parts.length; i += 1) {
    const seg = parts[i];
    if (seg.startsWith('.')) return true;
    if (PASS_SEAL_EXCLUDED_DIRS.has(seg)) return true;
    if (i > 0 && parts[i - 1] === 'src' && (seg.startsWith('test') || seg.startsWith('androidTest'))) {
      return true;
    }
  }
  return false;
}

function passSealIsExcludedTestFilename(base) {
  if (base.startsWith('.')) return true;
  const lower = base.toLowerCase();
  if (lower === 'conftest.py') return true;
  if (lower.startsWith('test_') && lower.endsWith('.py')) return true;
  return PASS_SEAL_EXCLUDED_TEST_SUFFIXES_LOWER.some((suf) => lower.endsWith(suf));
}

function passSealIsProdFileRel(relPosix) {
  if (!relPosix) return false;
  const idx = relPosix.lastIndexOf('/');
  const base = idx >= 0 ? relPosix.slice(idx + 1) : relPosix;
  const parent = idx >= 0 ? relPosix.slice(0, idx) : '';
  if (passSealIsExcludedTestFilename(base)) return false;
  if (parent && passSealHasExcludedDirSegment(parent)) return false;
  return true;
}

function expectedPassSealShardName(targetRel, kind) {
  if (kind === 'dir') return `${targetRel.replace(/\//g, '__')}.json`;
  if (kind === 'file') {
    const idx = targetRel.lastIndexOf('/');
    if (idx < 0) return '_root.json';
    return `${targetRel.slice(0, idx).replace(/\//g, '__')}.json`;
  }
  throw new Error(`invalid seal kind: ${kind}`);
}

function validatePassSealReason(reason) {
  if (typeof reason !== 'string') return 'reason must be a string';
  const trimmed = reason.trim();
  const charLen = Array.from(trimmed).length;
  if (charLen < 8) return `reason must be at least 8 characters (got ${charLen})`;
  const lower = trimmed.toLowerCase();
  if (PASS_SEAL_PERFUNCTORY_WORDS.has(lower)) {
    return `reason must not be perfunctory placeholder ${JSON.stringify(trimmed)}`;
  }
  const tokens = lower.split(RE_PASS_SEAL_REASON_SPLIT).filter(Boolean);
  if (tokens.length === 0) return 'reason must contain meaningful text';
  if (tokens.every((tok) => PASS_SEAL_PERFUNCTORY_WORDS.has(tok))) {
    return `reason must not consist solely of perfunctory words: ${JSON.stringify(trimmed)}`;
  }
  return null;
}

function passSealTargetsOverlap(a, b) {
  if (a === b) return false;
  return a.startsWith(`${b}/`) || b.startsWith(`${a}/`);
}

function normalizeLfBuffer(buf) {
  let crlfCount = 0;
  for (let i = 0; i + 1 < buf.length; i += 1) {
    if (buf[i] === 0x0d && buf[i + 1] === 0x0a) crlfCount += 1;
  }
  if (crlfCount === 0) return buf;
  const out = Buffer.allocUnsafe(buf.length - crlfCount);
  let w = 0;
  for (let i = 0; i < buf.length; i += 1) {
    if (buf[i] === 0x0d && i + 1 < buf.length && buf[i + 1] === 0x0a) continue;
    out[w] = buf[i];
    w += 1;
  }
  return out;
}

function assertWithinRealRepoRoot(realRoot, absPath, label) {
  const realPath = fs.realpathSync(absPath);
  const rel = path.relative(realRoot, realPath);
  if (rel === '..' || rel.startsWith(`..${path.sep}`) || path.isAbsolute(rel)) {
    throw new PassSealPathError('INVALID_TARGET', `path ${JSON.stringify(label)} resolves outside repository root`);
  }
}

function validatePassSealTargetOnDisk(repoRoot, targetRel) {
  const realRoot = fs.realpathSync(repoRoot);
  const parts = targetRel.split('/');
  let cur = repoRoot;
  for (let i = 0; i < parts.length; i += 1) {
    cur = path.join(cur, parts[i]);
    let lstat;
    try {
      lstat = fs.lstatSync(cur);
    } catch (err) {
      if (err && err.code === 'ENOENT') {
        throw new PassSealPathError('MISSING_TARGET', `sealed target ${targetRel} does not exist`);
      }
      throw new PassSealPathError('IO_ERROR', err ? err.message : String(err));
    }
    if (lstat.isSymbolicLink()) {
      const relLink = parts.slice(0, i + 1).join('/');
      throw new PassSealPathError(
        'SYMLINK_FORBIDDEN',
        `symlink is forbidden in sealed target path: ${JSON.stringify(relLink)}`
      );
    }
    if (i === parts.length - 1) {
      assertWithinRealRepoRoot(realRoot, cur, targetRel);
      return { absTarget: cur, lstat, realRoot };
    }
  }
  throw new PassSealPathError('INVALID_TARGET', `empty target ${JSON.stringify(targetRel)}`);
}

function collectPassSealProdFilesInDir(repoRoot, dirRel) {
  if (passSealHasExcludedDirSegment(dirRel)) return [];
  const { absTarget: absDir, lstat, realRoot } = validatePassSealTargetOnDisk(repoRoot, dirRel);
  if (!lstat.isDirectory()) return [];
  const out = [];
  const walk = (curAbs, curRel) => {
    const entries = fs.readdirSync(curAbs, { withFileTypes: true });
    for (const entry of entries) {
      const childRel = curRel ? `${curRel}/${entry.name}` : entry.name;
      const childAbs = path.join(curAbs, entry.name);
      const childLstat = fs.lstatSync(childAbs);
      if (entry.isSymbolicLink() || childLstat.isSymbolicLink()) {
        throw new PassSealPathError(
          'SYMLINK_FORBIDDEN',
          `symlink is forbidden inside sealed directory ${JSON.stringify(dirRel)}: ${JSON.stringify(childRel)}`
        );
      }
      if (childLstat.isDirectory()) {
        if (passSealHasExcludedDirSegment(childRel)) {
          continue;
        }
        walk(childAbs, childRel);
      } else if (childLstat.isFile()) {
        assertWithinRealRepoRoot(realRoot, childAbs, childRel);
        if (passSealIsProdFileRel(childRel)) out.push(childRel);
      }
    }
  };
  walk(absDir, dirRel);
  out.sort(compareUtf8Bytes);
  return out;
}

function computePassSealTargetFingerprint(repoRoot, targetRel, kind) {
  const { absTarget, lstat } = validatePassSealTargetOnDisk(repoRoot, targetRel);
  if (kind === 'file') {
    if (!lstat.isFile()) {
      throw new Error(`target ${JSON.stringify(targetRel)} is not a regular file`);
    }
    if (!passSealIsProdFileRel(targetRel)) {
      throw new Error(`target ${JSON.stringify(targetRel)} is not a non-test production file`);
    }
    const norm = normalizeLfBuffer(fs.readFileSync(absTarget));
    const digest = crypto.createHash('sha256').update(norm).digest('hex');
    return { sha256: digest, fileCount: 1, prodFiles: [targetRel] };
  }
  if (kind === 'dir') {
    if (!lstat.isDirectory()) {
      throw new Error(`target ${JSON.stringify(targetRel)} is not a directory`);
    }
    if (passSealHasExcludedDirSegment(targetRel)) {
      throw new Error(`target directory ${JSON.stringify(targetRel)} is excluded`);
    }
    const files = collectPassSealProdFilesInDir(repoRoot, targetRel);
    if (files.length === 0) {
      throw new Error(`target directory ${JSON.stringify(targetRel)} contains zero non-test production files`);
    }
    const prefix = `${targetRel}/`;
    const pairs = files
      .map((relPosix) => ({ inDir: relPosix.slice(prefix.length), inRepo: relPosix }))
      .sort((a, b) => compareUtf8Bytes(a.inDir, b.inDir));
    const hash = crypto.createHash('sha256');
    const nul = Buffer.from([0x00]);
    for (const pair of pairs) {
      const norm = normalizeLfBuffer(fs.readFileSync(path.join(repoRoot, ...pair.inRepo.split('/'))));
      hash.update(Buffer.from(pair.inDir, 'utf8'));
      hash.update(nul);
      hash.update(norm);
      hash.update(nul);
    }
    return { sha256: hash.digest('hex'), fileCount: pairs.length, prodFiles: pairs.map((p) => p.inRepo) };
  }
  throw new Error(`unsupported seal kind ${JSON.stringify(kind)}`);
}

function verifyPassSealsNode(repoRoot) {
  const sealsDir = path.join(repoRoot, 'docs/invariants/seals');
  const errors = [];
  const validSeals = {};
  if (!fs.existsSync(sealsDir)) {
    return { ok: true, shardCount: 0, sealCount: 0, validSeals, errors };
  }

  const shardNames = fs
    .readdirSync(sealsDir, { withFileTypes: true })
    .filter((e) => e.isFile() && e.name.endsWith('.json'))
    .map((e) => e.name)
    .sort(compareUtf8Bytes);

  const addErr = (code, target, shard, message) => {
    errors.push({ code, target, shard, message });
  };

  const seenTargets = new Map();
  const loaded = [];
  for (const shardName of shardNames) {
    let data;
    try {
      data = JSON.parse(fs.readFileSync(path.join(sealsDir, shardName), 'utf8'));
    } catch (err) {
      addErr('INVALID_SCHEMA', '', shardName, `invalid JSON: ${err.message}`);
      continue;
    }
    if (!data || typeof data !== 'object' || Array.isArray(data)) {
      addErr('INVALID_SCHEMA', '', shardName, 'shard root must be a JSON object');
      continue;
    }
    if (data.schema_version !== PASS_SEAL_SCHEMA_VERSION) {
      addErr('INVALID_SCHEMA', '', shardName, `schema_version must be ${PASS_SEAL_SCHEMA_VERSION}`);
      continue;
    }
    if (!data.seals || typeof data.seals !== 'object' || Array.isArray(data.seals) || Object.keys(data.seals).length === 0) {
      addErr('INVALID_SCHEMA', '', shardName, 'seals must be a non-empty JSON object');
      continue;
    }
    for (const rawTarget of Object.keys(data.seals).sort(compareUtf8Bytes)) {
      const norm = normalizePassSealRelPath(rawTarget);
      if (!norm.ok) {
        addErr('INVALID_SCHEMA', rawTarget, shardName, norm.error);
        continue;
      }
      if (norm.value !== rawTarget) {
        addErr('INVALID_SCHEMA', rawTarget, shardName, `target key must be normalized POSIX path ${JSON.stringify(norm.value)}`);
        continue;
      }
      const entry = data.seals[rawTarget];
      if (!entry || typeof entry !== 'object' || Array.isArray(entry)) {
        addErr('INVALID_SCHEMA', norm.value, shardName, 'seal entry must be a JSON object');
        continue;
      }
      if (seenTargets.has(norm.value)) {
        addErr('DUPLICATE_TARGET', norm.value, shardName, `duplicate seal target already defined in ${seenTargets.get(norm.value)}`);
        continue;
      }
      seenTargets.set(norm.value, shardName);
      loaded.push({ shardName, target: norm.value, entry });
    }
  }

  const overlapped = new Set();
  const sortedTargets = [...seenTargets.keys()].sort(compareUtf8Bytes);
  for (let i = 0; i < sortedTargets.length; i += 1) {
    for (let j = i + 1; j < sortedTargets.length; j += 1) {
      if (passSealTargetsOverlap(sortedTargets[i], sortedTargets[j])) {
        overlapped.add(sortedTargets[i]);
        overlapped.add(sortedTargets[j]);
        addErr(
          'OVERLAPPING_SEALS',
          sortedTargets[j],
          seenTargets.get(sortedTargets[j]),
          `overlapping seal targets: ${sortedTargets[i]} and ${sortedTargets[j]}`
        );
      }
    }
  }

  for (const { shardName, target, entry } of loaded) {
    let entryOK = !overlapped.has(target);
    const { kind, prod_sha256: recordedSha, file_count: recordedCount, reason } = entry;
    if (kind !== 'dir' && kind !== 'file') {
      addErr('INVALID_SCHEMA', target, shardName, `kind must be 'dir' or 'file', got ${JSON.stringify(kind)}`);
      continue;
    }
    const wantShard = expectedPassSealShardName(target, kind);
    if (shardName !== wantShard) {
      entryOK = false;
      addErr('SHARD_MISMATCH', target, shardName, `target ${target} (${kind}) must live in shard ${wantShard}`);
    }
    const reasonErr = validatePassSealReason(reason);
    if (reasonErr) {
      entryOK = false;
      addErr('INVALID_REASON', target, shardName, reasonErr);
    }
    if (typeof recordedSha !== 'string' || !RE_PASS_SEAL_SHA256.test(recordedSha)) {
      addErr('INVALID_SCHEMA', target, shardName, `prod_sha256 must be 64 lowercase hex chars`);
      continue;
    }
    if (!Number.isInteger(recordedCount) || recordedCount <= 0 || (kind === 'file' && recordedCount !== 1)) {
      addErr('INVALID_SCHEMA', target, shardName, `invalid file_count ${JSON.stringify(recordedCount)} for kind ${kind}`);
      continue;
    }

    let diskInfo;
    try {
      diskInfo = validatePassSealTargetOnDisk(repoRoot, target);
    } catch (err) {
      const code = err instanceof PassSealPathError ? err.code : 'INVALID_TARGET';
      addErr(code, target, shardName, err.message);
      continue;
    }
    if (kind === 'dir' && !diskInfo.lstat.isDirectory()) {
      addErr('KIND_MISMATCH', target, shardName, `sealed target ${target} declared as dir but is not a directory`);
      continue;
    }
    if (kind === 'file' && !diskInfo.lstat.isFile()) {
      addErr('KIND_MISMATCH', target, shardName, `sealed target ${target} declared as file but is not a file`);
      continue;
    }

    let actual;
    try {
      actual = computePassSealTargetFingerprint(repoRoot, target, kind);
    } catch (err) {
      const code = err instanceof PassSealPathError ? err.code : 'NON_PROD_TARGET';
      addErr(code, target, shardName, err.message);
      continue;
    }

    const anchorHits = [];
    for (const relPosix of actual.prodFiles) {
      const text = fs.readFileSync(path.join(repoRoot, ...relPosix.split('/')), 'utf8');
      const m = RE_PASS_SEAL_INVARIANT_ANCHOR.exec(text);
      if (m) anchorHits.push(`${relPosix}: ${m[0]}`);
    }
    if (anchorHits.length > 0) {
      entryOK = false;
      addErr('MUTUAL_EXCLUSION', target, shardName, `pass 铅封与 INVARIANT(§X.Y) 互斥: ${anchorHits.join(', ')}`);
    }

    if (actual.sha256 !== recordedSha || actual.fileCount !== recordedCount) {
      entryOK = false;
      addErr(
        'STALE_SEAL',
        target,
        shardName,
        `${PASS_SEAL_STALE_GUIDANCE} (target=${target}, recorded=${recordedSha.slice(0, 12)}[${recordedCount}], actual=${actual.sha256.slice(0, 12)}[${actual.fileCount}])`
      );
      continue;
    }

    if (entryOK) {
      validSeals[target] = { kind, fileCount: actual.fileCount, prodSha256: actual.sha256, shardName };
    }
  }

  return {
    ok: errors.length === 0,
    shardCount: shardNames.length,
    sealCount: loaded.length,
    validSeals,
    errors,
  };
}

test('invariant: pass fingerprint seals under docs/invariants/seals/*.json verify cleanly and catch drift/mutual-exclusion (Node gate & self-test)', () => {
  // 1. Live repository seals must verify with zero errors.
  const repoResult = verifyPassSealsNode(REPO_ROOT);
  assert.deepEqual(
    repoResult.errors,
    [],
    `pass seals verification failed: ${JSON.stringify(repoResult.errors, null, 2)}`
  );

  // 2. Self-test in isolated temp directory cross-checking Python CLI <-> Node crypto sha256 parity.
  const tmpRoot = fs.mkdtempSync(path.join(os.tmpdir(), 'ma-pass-seals-'));
  const cliPath = path.join(REPO_ROOT, 'scripts/manage-invariant-seals.py');
  const writeTmp = (rel, content) => {
    const abs = path.join(tmpRoot, ...rel.split('/'));
    fs.mkdirSync(path.dirname(abs), { recursive: true });
    fs.writeFileSync(abs, content);
  };
  try {
    writeTmp('docs/invariants/seals/.gitkeep', '');
    writeTmp('cmd/sample/main.go', Buffer.from('package main\r\nfunc main() {}\r\n'));
    writeTmp('cmd/sample/util.go', Buffer.from('package main\nfunc util() int { return 1 }\n'));
    writeTmp('internal/leaf/pure.go', Buffer.from('package leaf\nconst N = 1\n'));

    execFileSync(
      'python3',
      [cliPath, 'seal', 'cmd/sample', '--reason', '离线工具目录，零跨层运行时隐藏假设', '--repo-root', tmpRoot],
      { encoding: 'utf8' }
    );
    execFileSync(
      'python3',
      [cliPath, 'seal', 'internal/leaf/pure.go', '--reason', '单文件纯常量模块，无跨层状态耦合', '--repo-root', tmpRoot],
      { encoding: 'utf8' }
    );

    const okRes = verifyPassSealsNode(tmpRoot);
    assert.equal(okRes.ok, true, `expected Node verifier to match Python CLI seals: ${JSON.stringify(okRes.errors)}`);
    assert.equal(okRes.sealCount, 2);

    // Adding unit tests and toggling CRLF/LF MUST NOT break seals.
    writeTmp('cmd/sample/main.go', Buffer.from('package main\nfunc main() {}\n'));
    writeTmp('cmd/sample/unit_test.go', Buffer.from('package main\n'));
    writeTmp('cmd/sample/extra.test.cjs', Buffer.from('// test\n'));
    writeTmp('cmd/sample/test_helper.py', Buffer.from('# test\n'));
    writeTmp('cmd/sample/conftest.py', Buffer.from('# test\n'));
    writeTmp('cmd/sample/helper_test.cpp', Buffer.from('// test\n'));
    writeTmp('cmd/sample/src/testEink/Bar.kt', Buffer.from('// test\n'));
    const afterTests = verifyPassSealsNode(tmpRoot);
    assert.equal(afterTests.ok, true, `modifying tests or CRLF/LF must not break seals: ${JSON.stringify(afterTests.errors)}`);

    // Modifying 1 byte of production code MUST trigger STALE_SEAL with Chinese guidance.
    writeTmp('internal/leaf/pure.go', Buffer.from('package leaf\nconst N = 2\n'));
    const broken = verifyPassSealsNode(tmpRoot);
    assert.equal(broken.ok, false);
    assert.equal(broken.errors.length, 1);
    assert.equal(broken.errors[0].code, 'STALE_SEAL');
    assert.equal(broken.errors[0].message.includes('生产代码已变更导致 pass 铅封崩断'), true);

    // Injecting INVARIANT(§2.9) into a sealed dir MUST trigger MUTUAL_EXCLUSION.
    writeTmp('cmd/sample/util.go', Buffer.from('package main\n// INVARIANT(§2.9)\nfunc util() int { return 1 }\n'));
    const mutual = verifyPassSealsNode(tmpRoot);
    assert.equal(
      mutual.errors.some((e) => e.code === 'MUTUAL_EXCLUSION' && e.target === 'cmd/sample'),
      true,
      `expected MUTUAL_EXCLUSION for cmd/sample, got ${JSON.stringify(mutual.errors)}`
    );

    // 3. Canonical Golden SHA-256 Vectors (identical across Python, Go, and Node).
    const goldenRoot = fs.mkdtempSync(path.join(os.tmpdir(), 'ma-pass-golden-'));
    try {
      const writeGolden = (rel, buf) => {
        const abs = path.join(goldenRoot, ...rel.split('/'));
        fs.mkdirSync(path.dirname(abs), { recursive: true });
        fs.writeFileSync(abs, buf);
      };
      writeGolden('a.go', Buffer.from('package p\r\nfunc F() {}\r\n'));
      writeGolden('pkg/a.go', Buffer.from('package p\r\n'));
      writeGolden('pkg/a_test.go', Buffer.from('ignored'));
      writeGolden('pkg/sub/b.ts', Buffer.from('export const x = 1\n'));
      writeGolden('pkg/sub/b.spec.tsx', Buffer.from('ignored'));
      writeGolden('pkg/src/testEink/Foo.kt', Buffer.from('ignored'));

      const fileVec = computePassSealTargetFingerprint(goldenRoot, 'a.go', 'file');
      assert.equal(fileVec.fileCount, 1);
      assert.equal(fileVec.sha256, '703d4913bc436d0cee32b02bf5ab6490f92095f2e6218fa462c4827b7e1452e1');

      const dirVec = computePassSealTargetFingerprint(goldenRoot, 'pkg', 'dir');
      assert.equal(dirVec.fileCount, 2);
      assert.equal(dirVec.sha256, '9b37783cdcd15fd2302bc89dd9c96db2a8e8b5b7ae981d5a2653250b080ae886');
    } finally {
      fs.rmSync(goldenRoot, { recursive: true, force: true });
    }

    // 4. Path traversal, absolute path, symlink target, and symlink inside sealed dir MUST fail closed.
    for (const bad of ['../outside.go', 'pkg/../pkg/a.go', '/etc/passwd', '\\windows\\path.go']) {
      assert.equal(normalizePassSealRelPath(bad).ok, false, `expected invalid target rejection for ${bad}`);
    }

    const symRoot = fs.mkdtempSync(path.join(os.tmpdir(), 'ma-pass-sym-'));
    const outsideRoot = fs.mkdtempSync(path.join(os.tmpdir(), 'ma-pass-outside-'));
    try {
      const outsideFile = path.join(outsideRoot, 'outside.go');
      fs.writeFileSync(outsideFile, Buffer.from('package outside\n'));
      const writeSym = (rel, content) => {
        const abs = path.join(symRoot, ...rel.split('/'));
        fs.mkdirSync(path.dirname(abs), { recursive: true });
        fs.writeFileSync(abs, content);
      };
      writeSym('docs/invariants/seals/.gitkeep', '');
      writeSym('pkg/real.go', Buffer.from('package pkg\n'));

      // Symlink target must be rejected.
      const linkTarget = path.join(symRoot, 'pkg', 'link.go');
      fs.symlinkSync(outsideFile, linkTarget);
      writeSym(
        'docs/invariants/seals/pkg.json',
        JSON.stringify({
          schema_version: 1,
          seals: {
            'pkg/link.go': {
              file_count: 1,
              kind: 'file',
              prod_sha256: '703d4913bc436d0cee32b02bf5ab6490f92095f2e6218fa462c4827b7e1452e1',
              reason: '符号链接目标越界伪造测试样本',
            },
          },
        })
      );
      const symTargetRes = verifyPassSealsNode(symRoot);
      assert.equal(symTargetRes.ok, false);
      assert.equal(symTargetRes.errors[0].code, 'SYMLINK_FORBIDDEN');
      fs.unlinkSync(linkTarget);
      fs.unlinkSync(path.join(symRoot, 'docs/invariants/seals/pkg.json'));

      // Symlink inside sealed directory (file symlink + dir symlink) must be rejected.
      execFileSync(
        'python3',
        [cliPath, 'seal', 'pkg', '--reason', '目录内符号链接拦截测试样本', '--repo-root', symRoot],
        { encoding: 'utf8' }
      );
      const innerFileLink = path.join(symRoot, 'pkg', 'inner_link.go');
      fs.symlinkSync(path.join(symRoot, 'pkg', 'real.go'), innerFileLink);
      const innerFileRes = verifyPassSealsNode(symRoot);
      assert.equal(innerFileRes.ok, false);
      assert.equal(innerFileRes.errors[0].code, 'SYMLINK_FORBIDDEN');
      fs.unlinkSync(innerFileLink);

      const innerDirLink = path.join(symRoot, 'pkg', 'sub_link');
      fs.symlinkSync(outsideRoot, innerDirLink);
      const innerDirRes = verifyPassSealsNode(symRoot);
      assert.equal(innerDirRes.ok, false);
      assert.equal(innerDirRes.errors[0].code, 'SYMLINK_FORBIDDEN');
      fs.unlinkSync(innerDirLink);

      // Forged traversal/absolute targets in shard JSON must fail with INVALID_SCHEMA.
      writeSym(
        'docs/invariants/seals/forged.json',
        JSON.stringify({
          schema_version: 1,
          seals: {
            '../outside.go': {
              file_count: 1,
              kind: 'file',
              prod_sha256: '703d4913bc436d0cee32b02bf5ab6490f92095f2e6218fa462c4827b7e1452e1',
              reason: '路径穿越伪造铅封测试样本',
            },
            '/etc/passwd': {
              file_count: 1,
              kind: 'file',
              prod_sha256: '703d4913bc436d0cee32b02bf5ab6490f92095f2e6218fa462c4827b7e1452e1',
              reason: '绝对路径伪造铅封测试样本',
            },
          },
        })
      );
      const forgedRes = verifyPassSealsNode(symRoot);
      assert.equal(forgedRes.ok, false);
      assert.ok(forgedRes.errors.filter((e) => e.code === 'INVALID_SCHEMA').length >= 2);
    } finally {
      fs.rmSync(symRoot, { recursive: true, force: true });
      fs.rmSync(outsideRoot, { recursive: true, force: true });
    }
  } finally {
    fs.rmSync(tmpRoot, { recursive: true, force: true });
  }
});

test('invariant: docs/DECISIONS.md dual-column structure, byte budget, link & Go source constant parity', () => {
  const legacyPath = path.join(REPO_ROOT, 'docs/AI_ARCHITECTURAL_TRADEOFFS.md');
  assert.equal(fs.existsSync(legacyPath), false, 'legacy docs/AI_ARCHITECTURAL_TRADEOFFS.md must be removed');

  const decisionsPath = path.join(REPO_ROOT, 'docs/DECISIONS.md');
  assert.equal(fs.existsSync(decisionsPath), true, 'docs/DECISIONS.md must exist');

  const rawBuf = fs.readFileSync(decisionsPath);
  assert.ok(
    rawBuf.length > 0 && rawBuf.length <= 24000,
    `docs/DECISIONS.md is ${rawBuf.length} UTF-8 bytes, limit is 24000`
  );
  const raw = rawBuf.toString('utf8').replace(/\r\n/g, '\n');

  for (let i = 1; i <= 8; i += 1) {
    const id = `UD-${String(i).padStart(2, '0')}`;
    assert.equal(raw.includes(id), true, `docs/DECISIONS.md must define ${id}`);
  }
  for (let i = 1; i <= 10; i += 1) {
    const id = `AT-${String(i).padStart(2, '0')}`;
    assert.equal(raw.includes(id), true, `docs/DECISIONS.md must define ${id}`);
  }

  const overview = fs.readFileSync(path.join(REPO_ROOT, 'docs/INVARIANTS.md'), 'utf8');
  assert.equal(
    overview.includes('DECISIONS.md'),
    true,
    'docs/INVARIANTS.md must link to DECISIONS.md'
  );
  assert.equal(
    overview.includes('AI_ARCHITECTURAL_TRADEOFFS.md'),
    false,
    'docs/INVARIANTS.md must not link to legacy AI_ARCHITECTURAL_TRADEOFFS.md'
  );

  const verifierOut = execFileSync(
    'python3',
    [path.join(REPO_ROOT, 'scripts/verify-decisions.py'), '--repo', REPO_ROOT, '--json'],
    { encoding: 'utf8' }
  );
  const verifierJson = JSON.parse(verifierOut);
  assert.equal(verifierJson.ok, true, `scripts/verify-decisions.py failed: ${JSON.stringify(verifierJson.errors)}`);
  assert.ok(verifierJson.ud >= 8, `expected >= 8 UD entries, got ${verifierJson.ud}`);
  assert.ok(verifierJson.at >= 10, `expected >= 10 AT entries, got ${verifierJson.at}`);
  assert.ok(verifierJson.bindings >= 33, `expected >= 33 constant bindings, got ${verifierJson.bindings}`);
  assert.ok(
    verifierJson.ud_section_bytes <= 4000,
    `expected ud_section_bytes <= 4000, got ${verifierJson.ud_section_bytes}`
  );
  assert.ok(verifierJson.size_bytes <= 24000, `expected size_bytes <= 24000, got ${verifierJson.size_bytes}`);

  const constantParityChecks = [
    {
      name: 'defaultSQLiteCacheSizeKB',
      docNeedle: 'internal/database/store.go: defaultSQLiteCacheSizeKB = -16384',
      file: 'internal/database/store.go',
      goRe: /\bdefaultSQLiteCacheSizeKB\s*=\s*-16384\b/,
    },
    {
      name: 'nonDeferForegroundBudget',
      docNeedle: 'internal/thumbnail/service.go: nonDeferForegroundBudget = 4 * time.Second',
      file: 'internal/thumbnail/service.go',
      goRe: /\bnonDeferForegroundBudget\s*=\s*4\s*\*\s*time\.Second\b/,
    },
    {
      name: 'queuedForegroundBudget',
      docNeedle: 'internal/thumbnail/service.go: queuedForegroundBudget = 60 * time.Millisecond',
      file: 'internal/thumbnail/service.go',
      goRe: /\bqueuedForegroundBudget\s*=\s*60\s*\*\s*time\.Millisecond\b/,
    },
    {
      name: 'defaultForegroundBudget',
      docNeedle: 'internal/thumbnail/service.go: defaultForegroundBudget = 1500 * time.Millisecond',
      file: 'internal/thumbnail/service.go',
      goRe: /\bdefaultForegroundBudget\s*=\s*1500\s*\*\s*time\.Millisecond\b/,
    },
    {
      name: 'groupedShelfMaxBytes',
      docNeedle: 'internal/database/shelf_cache.go: groupedShelfMaxBytes = 32 << 20',
      file: 'internal/database/shelf_cache.go',
      goRe: /\bgroupedShelfMaxBytes\s*=\s*32\s*<<\s*20\b/,
    },
    {
      name: 'maxResamplePixels',
      docNeedle: 'internal/httpserver/low_bandwidth.go: maxResamplePixels = 40_000_000',
      file: 'internal/httpserver/low_bandwidth.go',
      goRe: /\bmaxResamplePixels\s*=\s*40_000_000\b/,
    },
    {
      name: 'einkOffloadMaxEdge',
      docNeedle: 'internal/httpserver/eink_offload.go: einkOffloadMaxEdge = 3200',
      file: 'internal/httpserver/eink_offload.go',
      goRe: /\beinkOffloadMaxEdge\s*=\s*3200\b/,
    },
    {
      name: 'einkOffloadMaxScaledPixels',
      docNeedle: 'internal/httpserver/eink_offload.go: einkOffloadMaxScaledPixels = 24_000_000',
      file: 'internal/httpserver/eink_offload.go',
      goRe: /\beinkOffloadMaxScaledPixels\s*=\s*24_000_000\b/,
    },
    {
      name: 'einkOffloadQueueTimeout',
      docNeedle: 'internal/httpserver/eink_offload.go: einkOffloadQueueTimeout = 3 * time.Second',
      file: 'internal/httpserver/eink_offload.go',
      goRe: /\beinkOffloadQueueTimeout\s*=\s*3\s*\*\s*time\.Second\b/,
    },
    {
      name: 'maxStreamingScratchBytes',
      docNeedle: 'internal/einkimg/filters.go: maxStreamingScratchBytes = 900 * 1024',
      file: 'internal/einkimg/filters.go',
      goRe: /\bmaxStreamingScratchBytes\s*=\s*900\s*\*\s*1024\b/,
    },
    {
      name: 'pdfParseBudget',
      docNeedle: 'internal/archive/pdf_syntax.go: pdfParseBudget = 96 << 20',
      file: 'internal/archive/pdf_syntax.go',
      goRe: /\bpdfParseBudget\s*=\s*96\s*<<\s*20\b/,
    },
    {
      name: 'AutoPreconvertWindowSize',
      docNeedle: 'internal/kobo/service.go: AutoPreconvertWindowSize = 10',
      file: 'internal/kobo/service.go',
      goRe: /\bAutoPreconvertWindowSize\s*=\s*10\b/,
    },
    {
      name: 'failedCooldownDuration',
      docNeedle: 'internal/kobo/service.go: failedCooldownDuration = time.Hour',
      file: 'internal/kobo/service.go',
      goRe: /\bfailedCooldownDuration\s*=\s*time\.Hour\b/,
    },
    {
      name: 'DefaultConversionQPS',
      docNeedle: 'internal/kobo/queue.go: DefaultConversionQPS = 1.0',
      file: 'internal/kobo/queue.go',
      goRe: /\bDefaultConversionQPS\s*=\s*1\.0\b/,
    },
    {
      name: 'searchFTSSyncInlineLimit',
      docNeedle: 'internal/database/search_fts.go: searchFTSSyncInlineLimit = 500',
      file: 'internal/database/search_fts.go',
      goRe: /\bsearchFTSSyncInlineLimit\s*=\s*500\b/,
    },
  ];

  const fileCache = new Map();
  for (const check of constantParityChecks) {
    assert.equal(
      raw.includes(check.docNeedle),
      true,
      `docs/DECISIONS.md must accurately bind ${check.docNeedle}`
    );
    if (!fileCache.has(check.file)) {
      fileCache.set(check.file, fs.readFileSync(path.join(REPO_ROOT, check.file), 'utf8'));
    }
    assert.match(
      fileCache.get(check.file),
      check.goRe,
      `${check.file} declaration for ${check.name} drifted from docs/DECISIONS.md`
    );
  }
});

test('invariant: web/reader apply-host.py line budget, 4-module bridge split, filter hook gating & single ReaderDiagRegistry', () => {
  const applyHostLines = fs.readFileSync(APPLY_HOST_PATH, 'utf8').split(/\r?\n/).length;
  assert.ok(
    applyHostLines <= 450,
    `web/reader/apply-host.py must stay <= 450 lines (got ${applyHostLines})`,
  );
  const applyHost = fs.readFileSync(APPLY_HOST_PATH, 'utf8');
  assert.match(applyHost, /--verify-anchors-only/, 'apply-host.py must support --verify-anchors-only dry-run mode');
  assert.equal(
    applyHost.includes('navigateToReaderChapterPreserveSearch(ReactRouter.navigate,'),
    false,
    'apply-host.py must not pass unbound ReactRouter.navigate (detaches `this.navigateFn`)',
  );

  const splitBridgeFiles = [
    'KomgaHostBridge.ts',
    'ReaderProgressAndStorageSync.ts',
    'ReaderPageUrlPolicy.ts',
    'KomgaGraphqlShim.ts',
  ];
  for (const name of splitBridgeFiles) {
    const filePath = path.join(HOST_DIR, name);
    assert.equal(fs.existsSync(filePath), true, `web/reader/host/${name} must exist`);
    const lineCount = fs.readFileSync(filePath, 'utf8').split(/\r?\n/).length;
    assert.ok(
      lineCount <= 1350,
      `web/reader/host/${name} must stay <= 1350 lines (got ${lineCount})`,
    );
  }

  // CP-M2-P1 #1: ReaderPageHostHook must gate useReaderImageFilter on (display || shouldLoad).
  const pageHookSrc = fs.readFileSync(path.join(HOST_DIR, 'patches/ReaderPageHostHook.ts'), 'utf8');
  assert.match(
    pageHookSrc,
    /enabled:\s*Boolean\(\s*target\s*&&\s*\(\s*display\s*\|\|\s*shouldLoad\s*\)\s*\)/,
    'ReaderPageHostHook.ts must gate useReaderImageFilter with enabled: Boolean(target && (display || shouldLoad))',
  );

  // CP-M2-P1 #2: BubbleCoreWasm, ImageSingleflight & WebGLFilterRenderer must share ReaderDiagRegistry.
  assert.equal(fs.existsSync(path.join(HOST_DIR, 'ReaderDiagRegistry.ts')), true, 'ReaderDiagRegistry.ts must exist');
  assert.equal(fs.existsSync(path.join(HOST_DIR, 'reader-diag.d.ts')), true, 'reader-diag.d.ts must exist');
  for (const name of ['BubbleCoreWasm.ts', 'ImageSingleflight.ts', 'WebGLFilterRenderer.ts']) {
    const src = fs.readFileSync(path.join(HOST_DIR, name), 'utf8');
    assert.match(
      src,
      /from\s+['"]\.\/ReaderDiagRegistry\.ts['"]/,
      `${name} must import ensureReaderDiagProviders from ./ReaderDiagRegistry.ts`,
    );
    assert.equal(
      /\bfunction\s+ensureReaderDiagProviders\b/.test(src),
      false,
      `${name} must not duplicate ensureReaderDiagProviders inline`,
    );
  }
});

// ---------------------------------------------------------------------------
// Consolidated §6.1 app.css Layout, Dual-Theme & Cross-Language Static Gates
// ---------------------------------------------------------------------------

function stripCssComments(css) {
  return css.replace(/\/\*[\s\S]*?\*\//g, '');
}

function extractCssAtRuleBlocks(strippedCss, headerPrefix) {
  const blocks = [];
  let pos = 0;
  while (true) {
    const idx = strippedCss.indexOf(headerPrefix, pos);
    if (idx < 0) break;
    const openBrace = strippedCss.indexOf('{', idx + headerPrefix.length);
    if (openBrace < 0) break;
    const block = extractBalancedBlockFrom(strippedCss, openBrace);
    assert.ok(block, `unbalanced CSS at-rule block for ${headerPrefix}`);
    blocks.push(block);
    pos = openBrace + block.length;
  }
  return blocks;
}

function extractCssRuleBodies(strippedCss, exactSelector) {
  const norm = (s) => s.replace(/\s+/g, ' ').trim();
  const target = norm(exactSelector);
  const bodies = [];
  for (const m of strippedCss.matchAll(/([^{}@]+)\{([^{}]*)\}/g)) {
    const selectors = m[1].split(',').map(norm);
    if (selectors.includes(target)) {
      bodies.push(m[2]);
    }
  }
  return bodies;
}

function extractTopLevelCssRuleBodies(strippedCss, exactSelector) {
  const norm = (s) => s.replace(/\s+/g, ' ').trim();
  const target = norm(exactSelector);
  const bodies = [];
  let cursor = 0;
  while (cursor < strippedCss.length) {
    while (cursor < strippedCss.length && /\s/.test(strippedCss[cursor])) {
      cursor += 1;
    }
    if (cursor >= strippedCss.length) break;
    const nextBrace = strippedCss.indexOf('{', cursor);
    const nextSemi = strippedCss.indexOf(';', cursor);
    if (nextSemi >= 0 && (nextBrace < 0 || nextSemi < nextBrace)) {
      cursor = nextSemi + 1;
      continue;
    }
    if (nextBrace < 0) break;
    const header = strippedCss.slice(cursor, nextBrace).trim();
    const block = extractBalancedBlockFrom(strippedCss, nextBrace);
    assert.ok(block, `unbalanced top-level CSS block for ${header.slice(0, 60)}`);
    if (!header.startsWith('@')) {
      const selectors = header.split(',').map(norm);
      if (selectors.includes(target)) {
        bodies.push(block.slice(1, -1));
      }
    }
    cursor = nextBrace + block.length;
  }
  return bodies;
}

function computeCssSelectorSpecificity(sel) {
  let ids = 0;
  let classesAttrsPseudos = 0;
  let elements = 0;
  const unwrapped = sel.replace(/:not\(([^)]+)\)/g, ' $1 ');
  const tokens = unwrapped.match(/#[a-zA-Z0-9_-]+|\.[a-zA-Z0-9_-]+|\[[^\]]+\]|::?[a-zA-Z0-9_-]+|\b[a-zA-Z][a-zA-Z0-9-]*\b/g) || [];
  for (const tok of tokens) {
    if (tok.startsWith('#')) ids += 1;
    else if (tok.startsWith('::')) elements += 1;
    else if (tok.startsWith('.') || tok.startsWith('[') || tok.startsWith(':')) classesAttrsPseudos += 1;
    else elements += 1;
  }
  return [ids, classesAttrsPseudos, elements];
}

function assertNoHardcodedCssColor(fragment, label) {
  assert.equal(
    /#[0-9a-f]{3,8}\b|\b(?:rgba?|hsla?)\(/i.test(fragment),
    false,
    `${label} must use theme CSS variables without hardcoded color literals`,
  );
}

test('invariant: §6.1 app.css consolidated layout, responsive breakpoints, cover-fit & dual-theme variable gates', () => {
  const cssPath = path.join(REPO_ROOT, 'internal/httpserver/static/ui/app.css');
  const cssSource = fs.readFileSync(cssPath, 'utf8');
  const stripped = stripCssComments(cssSource);

  // 1. EPUB UI rules use theme CSS variables only.
  for (const selector of ['.epub-notice', '.epub-notice.is-drm', '.book-poster-badges']) {
    const bodies = extractCssRuleBodies(stripped, selector);
    assert.ok(bodies.length > 0, `missing CSS rule for ${selector}`);
    for (const body of bodies) {
      assertNoHardcodedCssColor(body, selector);
    }
  }

  // 2. Hidden poster/continue cards override display: flex to prevent empty grid slots.
  assert.match(
    stripped,
    /\.poster-card\[hidden\]\s*,\s*\.continue-card\[hidden\]\s*\{[^}]*display:\s*none\s*!important;/,
    'hidden poster/continue cards must declare display: none !important;',
  );

  // 3. Shelf mobile search input (16px prevents iOS zoom), 360px layout, inline merge toggle & 640px pagination grid.
  const searchInputBodies = extractCssRuleBodies(stripped, '.filter-search-box .filter-search-input');
  assert.ok(
    searchInputBodies.some((b) => /font-size:\s*16px/.test(b) && /padding-left:\s*34px/.test(b)),
    'mobile .filter-search-box .filter-search-input must pin font-size: 16px and padding-left: 34px',
  );

  const media780Blocks = extractCssAtRuleBlocks(stripped, '@media (max-width: 780px)');
  assert.ok(media780Blocks.length > 0, 'app.css must define @media (max-width: 780px)');
  const media780Joined = media780Blocks.join('\n');
  assert.match(media780Joined, /\.poster-grid\s*\{\s*grid-template-columns:\s*repeat\(auto-fill,\s*minmax\(132px,\s*1fr\)\)/);
  assert.match(media780Joined, /\.filter-grid\s*\{\s*grid-template-columns:\s*repeat\(2,\s*minmax\(0,\s*1fr\)\)/);

  const sectionHeadBodies = extractCssRuleBodies(stripped, '.section-head');
  assert.ok(
    sectionHeadBodies.some((b) => /display:\s*flex;/.test(b) && /flex-wrap:\s*wrap;/.test(b)),
    '.section-head must preserve display: flex and flex-wrap: wrap',
  );
  const paginationBodies = extractCssRuleBodies(stripped, '.pagination');
  assert.ok(
    paginationBodies.some((b) => /flex-wrap:\s*wrap;/.test(b)),
    '.pagination must preserve flex-wrap: wrap',
  );
  const chipBodies = extractCssRuleBodies(stripped, '.chip');
  assert.ok(
    chipBodies.some((b) => /max-width:\s*100%;/.test(b)),
    '.chip must preserve max-width: 100%',
  );

  const inlineMergeHoverBodies = extractCssRuleBodies(stripped, '.filter-panel .pref-toggle-inline:hover');
  assert.ok(inlineMergeHoverBodies.length > 0, 'missing .filter-panel .pref-toggle-inline:hover override');
  assert.match(inlineMergeHoverBodies[0], /background:\s*transparent/);
  assert.match(inlineMergeHoverBodies[0], /border-color:\s*transparent/);
  const genericPrefHoverBodies = extractCssRuleBodies(stripped, '.pref-toggle:hover');
  assert.ok(genericPrefHoverBodies.some((b) => /background:\s*var\(--bg-elevated\)/.test(b)));
  const posterSourceBodies = extractCssRuleBodies(stripped, '.poster-source');
  assert.ok(posterSourceBodies.length > 0);
  assert.equal(/margin-top/.test(posterSourceBodies[0]), false, '.poster-source must not declare margin-top');

  assert.match(
    stripped,
    /\.shelf-page-jump input\s*\{[^}]*height:\s*36px;[^}]*var\(--border-strong\)[^}]*var\(--radius-sm\)[^}]*font-size:\s*13\.5px;[^}]*tabular-nums/,
  );
  assert.match(stripped, /\.shelf-pager-top \.shelf-page-jump input\s*\{\s*height:\s*30px;/);
  const media640Blocks = extractCssAtRuleBlocks(stripped, '@media (max-width: 640px)');
  assert.ok(media640Blocks.length > 0, 'app.css must define @media (max-width: 640px)');
  const media640Joined = media640Blocks.join('\n');
  assert.match(
    media640Joined,
    /\.pagination\s*\{\s*display:\s*grid;\s*grid-template-columns:\s*repeat\(2,\s*minmax\(0,\s*1fr\)\);\s*grid-template-areas:\s*"prev next"\s*"jump jump";\s*gap:\s*10px;/,
  );
  assert.match(media640Joined, /\.pagination #pg-prev\s*\{\s*grid-area:\s*prev;/);
  assert.match(media640Joined, /\.pagination #pg-next\s*\{\s*grid-area:\s*next;/);
  assert.match(media640Joined, /\.pagination \.shelf-page-jump\s*\{\s*grid-area:\s*jump;\s*justify-content:\s*center;/);
  assert.match(media640Joined, /\.pagination \.shelf-page-jump input\s*,\s*\.pagination \.shelf-page-jump \.btn\s*\{\s*height:\s*32px;/);
  assert.equal(/flex:\s*1 1 120px/.test(media640Joined), false);
  assert.match(media640Joined, /\.shelf-toolbar\s*\{\s*flex-wrap:\s*nowrap;/);
  assert.match(media640Joined, /#shelf-count\s*\{\s*display:\s*block;\s*min-width:\s*0;\s*overflow:\s*hidden;\s*text-overflow:\s*ellipsis;/);
  assert.match(media640Joined, /\.shelf-pager-top \.shelf-page-jump\s*,\s*\.shelf-pager-top \.shelf-pager-label\s*\{\s*display:\s*none;/);
  assert.match(media640Joined, /\.shelf-pager-top \.shelf-pager-position\s*\{\s*display:\s*inline;/);

  // 4. Self-update theme tokens, aspect-ratio fallback, .field focus specificity, .app-root overflow-x: clip & feedback tokens.
  const updStart = cssSource.indexOf('.update-notice {');
  const updEnd = cssSource.indexOf('/* Reading History Timeline', updStart);
  assert.ok(updStart > 0 && updEnd > updStart, 'expected .update-notice section in app.css');
  assertNoHardcodedCssColor(stripCssComments(cssSource.slice(updStart, updEnd)), '.update-notice section');

  const arFallbackBlocks = extractCssAtRuleBlocks(stripped, '@supports not (aspect-ratio: 1 / 1)');
  assert.ok(arFallbackBlocks.length > 0, 'app.css must provide @supports not (aspect-ratio: 1 / 1) fallback');
  const arFallbackJoined = arFallbackBlocks.join('\n');
  assert.match(arFallbackJoined, /\.org-header-cover\s*\{\s*height:\s*168px;\s*\}/);
  assert.equal(/\.org-header-cover[^{]*\{[^}]*padding-top:\s*150%/.test(arFallbackJoined), false);

  const fieldBaseSel = '.field input:not([type="checkbox"]):not([type="radio"]):not([type="file"]):not([type="range"])';
  const fieldFocusSel = `${fieldBaseSel}:focus`;
  assert.match(
    stripped,
    /\.field input:not\(\[type="checkbox"\]\):not\(\[type="radio"\]\):not\(\[type="file"\]\):not\(\[type="range"\]\)\s*,\s*\.field select\s*,\s*\.field textarea\s*\{[^}]*border:\s*1px solid var\(--border-strong\)/,
  );
  assert.match(
    stripped,
    /\.field input:not\(\[type="checkbox"\]\):not\(\[type="radio"\]\):not\(\[type="file"\]\):not\(\[type="range"\]\):focus\s*,\s*\.field select:focus\s*,\s*\.field textarea:focus\s*\{[^}]*border-color:\s*var\(--accent\)/,
  );
  const baseSpec = computeCssSelectorSpecificity(fieldBaseSel);
  const focusSpec = computeCssSelectorSpecificity(fieldFocusSel);
  assert.deepEqual(baseSpec, [0, 5, 1]);
  assert.deepEqual(focusSpec, [0, 6, 1]);

  const appRootBodies = extractCssRuleBodies(stripped, '.app-root');
  assert.ok(appRootBodies.some((b) => /overflow-x:\s*clip\s*;/.test(b)), '.app-root must declare overflow-x: clip;');
  for (const body of appRootBodies) {
    assert.equal(/overflow-x:\s*hidden\b/.test(body), false, '.app-root must not declare overflow-x: hidden');
  }
  assert.match(
    stripped,
    /@supports\s+not\s*\(\s*overflow-x:\s*clip\s*\)\s*\{\s*body\s*\{[^}]*overflow-x:\s*hidden\s*;[^}]*\}\s*\}/,
  );

  const rootThemeBlocks = extractCssRuleBodies(stripped, ':root');
  const lightThemeBlocks = extractCssRuleBodies(stripped, '[data-theme="light"]');
  assert.ok(rootThemeBlocks.some((b) => b.includes('--fb-core-user-bg:')), ':root must define --fb-core-user-bg');
  assert.ok(lightThemeBlocks.some((b) => b.includes('--fb-core-user-bg:')), '[data-theme="light"] must define --fb-core-user-bg');
  assert.ok(extractCssRuleBodies(stripped, '.fb-badge-core-user').length > 0, 'missing .fb-badge-core-user rule');
  assert.ok(extractCssRuleBodies(stripped, '.fb-telemetry-box').length > 0, 'missing .fb-telemetry-box rule');
  assert.equal(extractCssRuleBodies(stripped, '.fb-topbar-identity').length, 0, 'deprecated .fb-topbar-identity must stay removed');

  // 5. Continue badges / history classes theme variables & 3-tier card size responsive grids.
  for (const sel of [
    '.continue-badges',
    '.acc-lib-filter-box',
    '.acc-lib-item',
    '.history-toolbar .history-merge-toggle',
    '.history-sub-meta',
    '.history-sub-source',
  ]) {
    const bodies = extractCssRuleBodies(stripped, sel);
    assert.ok(bodies.length > 0, `missing CSS rule for ${sel}`);
    for (const b of bodies) assertNoHardcodedCssColor(b, sel);
  }
  assert.match(stripped, /html\[data-card-size="compact"\] \.poster-grid\s*\{\s*grid-template-columns:\s*repeat\(auto-fill,\s*minmax\(132px,\s*1fr\)\);/);
  assert.match(stripped, /html\[data-card-size="large"\] \.poster-grid\s*\{\s*grid-template-columns:\s*repeat\(auto-fill,\s*minmax\(212px,\s*1fr\)\);/);
  assert.match(media780Joined, /html\[data-card-size="compact"\] \.poster-grid\s*\{\s*grid-template-columns:\s*repeat\(auto-fill,\s*minmax\(104px,\s*1fr\)\);/);
  assert.match(media780Joined, /html\[data-card-size="large"\] \.poster-grid\s*\{\s*grid-template-columns:\s*repeat\(auto-fill,\s*minmax\(164px,\s*1fr\)\);/);
  assert.match(stripped, /html\[data-card-size="compact"\] \.book-poster-actions\s*\{[^}]*flex-direction:\s*column;/);

  // 6. Mobile auth brand reset, deprecated button audit, detail-cta alignment & admin/filter layout rules.
  const brandIn780 = extractCssRuleBodies(media780Joined, '.brand');
  const authBrandIn780 = extractCssRuleBodies(media780Joined, '.auth-card .brand');
  assert.ok(brandIn780.some((b) => /order:\s*1;/.test(b)), '@media (max-width: 780px) .brand must declare order: 1;');
  assert.ok(
    authBrandIn780.some((b) => /order:\s*0;/.test(b) && /margin-right:\s*0;/.test(b)),
    '@media (max-width: 780px) .auth-card .brand must reset order: 0; margin-right: 0;',
  );
  assert.equal(/\.btn-bgm\b|\.btn-ghost\b/.test(stripped), false, 'app.css must not define deprecated .btn-bgm or .btn-ghost');
  const appSource = readAppJSSource();
  assert.equal(/\bbtn-bgm\b|\bbtn-ghost\b/.test(appSource), false, 'static/ui/src/*.js must not reference deprecated btn-bgm/btn-ghost');
  const dangerLines = appSource.split('\n').filter((line) => /\bbtn-danger\b/.test(line));
  assert.equal(dangerLines.length, 1, `expected btn-danger only inside confirmModal confirm-ok-btn, found ${dangerLines.length}`);
  assert.match(dangerLines[0], /id="confirm-ok-btn"/);

  assert.match(stripped, /\.detail-cta\s*\{[^}]*align-items:\s*center;/);
  assert.match(stripped, /\.filter-search-box\s*\{[^}]*max-width:\s*(?:260|270|280|290|296|300)px;/);
  assert.match(stripped, /\.stat-grid-4\s*\{\s*grid-template-columns:\s*repeat\(4,\s*minmax\(0,\s*1fr\)\);/);
  assert.match(stripped, /\.extmeta-chain-badges\s*\{[^}]*flex-wrap:\s*wrap;/);
  assert.match(stripped, /\.lib-batch-row\s*\{[^}]*justify-content:\s*space-between;/);
  assert.match(stripped, /\.lib-batch-bar \.series-books-batch-actions\s*\{[^}]*flex:\s*1 1 100%;/);
  assert.match(stripped, /\.lib-create-trigger\s*\{[^}]*margin-left:\s*0;/);
  const mediaMin769Blocks = extractCssAtRuleBlocks(stripped, '@media (min-width: 769px)');
  assert.ok(
    mediaMin769Blocks.some((blk) => /\.lib-create-trigger\s*\{[^}]*margin-left:\s*auto;/.test(blk)),
    '@media (min-width: 769px) .lib-create-trigger must set margin-left: auto;',
  );
  const themedRulePatterns = [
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
  for (const re of themedRulePatterns) {
    const matches = [...stripped.matchAll(re)];
    assert.ok(matches.length > 0, `expected CSS rule matching ${re}`);
    for (const m of matches) assertNoHardcodedCssColor(m[0], String(re));
  }

  // 7. Mobile bottom 5-Tab bar offset, keyboard collapse & bottom surface clearance.
  const topLevelRootBodies = extractTopLevelCssRuleBodies(stripped, ':root');
  assert.ok(topLevelRootBodies.length > 0, 'app.css must define a top-level :root rule block');
  const topLevelRootJoined = topLevelRootBodies.join('\n');
  assert.match(
    topLevelRootJoined,
    /(?:^|[;\s])--mobile-tabbar-h:\s*\d+px\s*;/,
    'top-level :root must define default --mobile-tabbar-h token',
  );
  assert.match(
    topLevelRootJoined,
    /(?:^|[;\s])--mobile-tabbar-offset:\s*0px\s*;/,
    'top-level :root must define default --mobile-tabbar-offset: 0px; (must not false-pass via html.kb-typing)',
  );
  assert.match(stripped, /\.mobile-tabbar\s*\{\s*display:\s*none;\s*\}/);
  assert.match(stripped, /\.mobile-search-btn\s*\{\s*display:\s*none;\s*\}/);
  const media767Blocks = extractCssAtRuleBlocks(stripped, '@media (max-width: 767px)');
  assert.ok(media767Blocks.length > 0, 'app.css must define @media (max-width: 767px)');
  const media767Joined = media767Blocks.join('\n');
  assert.match(media767Joined, /--mobile-tabbar-offset:\s*calc\(var\(--mobile-tabbar-h\)\s*\+\s*env\(safe-area-inset-bottom,\s*0px\)\)/);
  assert.match(media767Joined, /html\.kb-typing\s*\{\s*--mobile-tabbar-offset:\s*0px;\s*\}/);
  assert.match(media767Joined, /html\.kb-typing \.mobile-tabbar\s*\{\s*display:\s*none;\s*\}/);
  assert.match(media767Joined, /\.topnav\s*\{\s*display:\s*none;\s*\}/);
  assert.match(media767Joined, /\.toast-stack\s*\{[^}]*var\(--mobile-tabbar-offset\)/);
  assert.match(media767Joined, /\.pagination\s*\{[^}]*var\(--mobile-tabbar-offset\)/);
  assert.match(media767Joined, /\.series-books-batch-bar\s*\{[^}]*var\(--mobile-tabbar-offset\)/);
  assert.match(media767Joined, /\.page-shell\s*\{[^}]*var\(--mobile-tabbar-offset\)/);

  // 9. Theme variables for extmeta/warming skeleton/detail cover-fit & zero legacy #141821.
  const v34Idx = cssSource.indexOf('/* MangaAlpha v3.4.0');
  assert.ok(v34Idx >= 0, 'expected MangaAlpha v3.4.0 CSS section');
  const v34Slice = stripCssComments(cssSource.slice(v34Idx));
  assertNoHardcodedCssColor(v34Slice, 'app.css v3.4.0+ section');
  assert.equal(/\.book-vol-badge\s*\{/.test(v34Slice), false);
  assert.match(stripped, /\.poster-badge-top-left\s*\{[^}]*color:\s*var\(--warn\)[^}]*background:\s*var\(--overlay-strong\)/);
  assert.ok(
    lightThemeBlocks.some((b) => /--warn-text\s*:\s*#[0-9a-fA-F]{6}/.test(b)),
    '[data-theme="light"] must define --warn-text variable',
  );
  assert.match(stripped, /\.extmeta-warn-banner-body strong\s*\{[^}]*color:\s*var\(--warn-text\)/);
  assert.match(v34Slice, /\.extmeta-wal-warning\s*\{[^}]*color:\s*var\(--warn-text\)/);
  assert.match(v34Slice, /\.extmeta-local-wal-hint\s*\{[^}]*color:\s*var\(--warn-text\)/);

  const warmingIdx = cssSource.indexOf('.cover-warming-frame,');
  assert.ok(warmingIdx >= 0, 'expected .cover-warming-frame, rule in app.css');
  const warmingSlice = stripCssComments(cssSource.slice(warmingIdx));
  assertNoHardcodedCssColor(warmingSlice, '.cover-warming-frame skeleton');
  assert.match(warmingSlice, /var\(--bg-hover\)/);
  assert.match(warmingSlice, /var\(--bg-card\)/);
  assert.match(warmingSlice, /prefers-reduced-motion:\s*reduce/);

  assert.match(stripped, /\.detail-cover-frame\s*\{[^}]*background:\s*var\(--bg-input\)/);
  assert.match(stripped, /\.detail-cover-frame img\s*\{[^}]*object-fit:\s*contain;/);
  assert.equal(/#141821\b/.test(stripped), false, 'legacy #141821 cover background must stay replaced with var(--bg-input)');
  for (const sel of [
    'html[data-cover-fit="contain"] .poster-thumb img',
    'html[data-cover-fit="contain"] .bgm-candidate img',
    'html[data-cover-fit="contain"] .book-bangumi-candidate img',
    'html[data-cover-fit="contain"] .continue-card img',
    'html[data-cover-fit="contain"] .org-header-cover img',
    'html[data-cover-fit="contain"] .history-cover img',
  ]) {
    assert.equal(stripped.includes(sel), true, `app.css must define cover-fit selector ${sel}`);
  }
});

test('invariant: §5.6/§6.1/§6.6 cross-language static contracts (feedback categories, auto-webtoon wiring, client docs, admin shard budgets & ui-bundle fallback)', () => {
  // 1. Feedback categories 1:1 parity between 45-admin-settings-users.js and internal/feedback/service.go.
  const feedbackJS = fs.readFileSync(path.join(UI_SRC_DIR, '45-admin-settings-users.js'), 'utf8');
  const feedbackGo = fs.readFileSync(path.join(REPO_ROOT, 'internal/feedback/service.go'), 'utf8');
  const releaseNotes420 = fs.readFileSync(path.join(REPO_ROOT, 'docs/release-notes/v4.2.0.md'), 'utf8');

  const catDeclIdx = feedbackJS.indexOf('const FEEDBACK_CATEGORIES');
  assert.ok(catDeclIdx >= 0, '45-admin-settings-users.js must declare const FEEDBACK_CATEGORIES');
  const catArrayBlock = extractBalancedDelimited(feedbackJS, feedbackJS.indexOf('[', catDeclIdx), '[', ']');
  assert.ok(catArrayBlock, 'FEEDBACK_CATEGORIES array must have balanced brackets');
  const frontendKeys = Array.from(catArrayBlock.matchAll(/\[\s*'([^']+)'\s*,/g), (m) => m[1]);
  assert.ok(frontendKeys.length > 0, 'FEEDBACK_CATEGORIES must not be empty');
  assert.equal(frontendKeys.length, new Set(frontendKeys).size, 'FEEDBACK_CATEGORIES must not contain duplicate keys');

  const backendKeys = Array.from(
    feedbackGo.matchAll(/\bCategory[A-Za-z0-9_]+\s+Category\s*=\s*"([^"]+)"/g),
    (m) => m[1],
  );
  assert.ok(backendKeys.length > 0, 'internal/feedback/service.go must define Category* constants');
  assert.equal(backendKeys.length, new Set(backendKeys).size, 'backend Category* constants must not duplicate');
  assert.equal(frontendKeys.includes('feature'), false, 'FEEDBACK_CATEGORIES must not include deprecated feature');
  assert.equal(backendKeys.includes('feature'), false, 'backend Category* constants must not include feature');
  assert.deepEqual(
    [...frontendKeys].sort(),
    [...backendKeys].sort(),
    `frontend FEEDBACK_CATEGORIES (${frontendKeys.join(', ')}) must match backend Category* (${backendKeys.join(', ')})`,
  );
  const rnLine10 = releaseNotes420.split(/\r?\n/)[9] || '';
  assert.equal(rnLine10.includes('/ 功能建议'), false, 'docs/release-notes/v4.2.0.md line 10 must omit / 功能建议');

  // 2. Reader auto-webtoon wiring across apply-host.py, patches, and split bridge modules.
  const applyHostSource = fs.readFileSync(APPLY_HOST_PATH, 'utf8');
  assert.equal(applyHostSource.includes('shouldUseAutoWebtoonMode: false'), false);
  assert.equal(applyHostSource.includes('MangaConstantsPatch.ts'), true);

  const mangaConstantsPatch = fs.readFileSync(path.join(HOST_DIR, 'patches/MangaConstantsPatch.ts'), 'utf8');
  const viewerPatch = fs.readFileSync(path.join(HOST_DIR, 'patches/ReaderViewerHostPatch.tsx'), 'utf8');
  const allBridgeSources = [
    'KomgaHostBridge.ts',
    'ReaderProgressAndStorageSync.ts',
    'ReaderPageUrlPolicy.ts',
    'KomgaGraphqlShim.ts',
  ].map((name) => fs.readFileSync(path.join(HOST_DIR, name), 'utf8')).join('\n');

  const webtoonStart = mangaConstantsPatch.indexOf('[MangaType.WEBTOON]:');
  const webtoonEnd = mangaConstantsPatch.indexOf('};', webtoonStart);
  assert.ok(webtoonStart >= 0 && webtoonEnd > webtoonStart, 'MangaConstantsPatch.ts must define [MangaType.WEBTOON] tags');
  const tagsSection = mangaConstantsPatch.slice(webtoonStart, webtoonEnd);
  for (const forbidden of ["'韩漫'", "'国漫'", "'Manhwa'", "'Manhua'", "'만화'", "'漫画'"]) {
    assert.equal(tagsSection.includes(forbidden), false, `generic tag ${forbidden} must not force webtoon mode`);
  }
  for (const required of ["'条漫'", "'长图'", "'Long Strip'", "'Webtoon'", "'웹툰'", "'Vertical'"]) {
    assert.equal(tagsSection.includes(required), true, `explicit strip tag ${required} must remain in MangaConstantsPatch.ts`);
  }
  for (const bridgeTok of ['tags?: string[]', 'readingDirectionLock?: boolean', 'forceWebtoon', 'suppressAutoWebtoon', 'fk115_autoWebtoonDetected', 'items']) {
    assert.equal(allBridgeSources.includes(bridgeTok), true, `reader bridge modules must wire ${bridgeTok}`);
  }
  for (const viewerTok of ['markAutoWebtoonDetected', 'shouldRecordAutoWebtoonSample', 'isAutoWebtoonRatioTriggered']) {
    assert.equal(viewerPatch.includes(viewerTok), true, `ReaderViewerHostPatch.tsx must wire ${viewerTok}`);
  }

  // 3. Client ecosystem list parity across README.md and UI shards.
  const readme = fs.readFileSync(path.join(REPO_ROOT, 'README.md'), 'utf8');
  const appSource = readAppJSSource();
  for (const re of [/Koharia（Android）/, /Mihon（Android/, /KMReader（iOS \/ macOS）/]) {
    assert.match(readme, re, `README.md client ecosystem section must include ${re}`);
  }
  assertTokensInOrder(
    appSource,
    ['Koharia（Android）', 'Mihon（Android', 'KMReader（iOS / macOS）'],
    'static/ui/src client ecosystem list',
  );

  // 4. Admin storage/remote-mount shard line budgets & R3-1 zero push_progress residue.
  const countSourceLines = (text) => {
    const norm = text.replace(/\r\n/g, '\n');
    return norm.endsWith('\n') ? norm.slice(0, -1).split('\n').length : norm.split('\n').length;
  };
  const shardBudgets = [
    { name: '30-admin-libraries-sources.js', min: 1, max: 1800 },
    { name: '30b-admin-storage-modals.js', min: 51, max: 1800 },
    { name: '31-admin-remote-mounts.js', min: 51, max: 3000 },
  ];
  for (const { name, min, max } of shardBudgets) {
    const src = fs.readFileSync(path.join(UI_SRC_DIR, name), 'utf8');
    const lines = countSourceLines(src);
    assert.ok(lines >= min && lines <= max, `${name} line count ${lines} must stay in [${min}, ${max}]`);
    if (name === '31-admin-remote-mounts.js') {
      assert.equal(
        /push_?progress|rm-push-progress|回传进度/i.test(src),
        false,
        '31-admin-remote-mounts.js must keep zero push_progress UI or fields (R3-1)',
      );
    }
  }

  // 5. No detached new Image() cover preloads, legacy app.js removed, and ui-bundle fallback self-test.
  assert.equal(appSource.includes('new Image().src = coverThumbURL('), false, 'detached new Image() cover preloads are forbidden');
  const modules = listAppJSModules();
  assert.deepEqual(modules, [...modules].sort((a, b) => (a < b ? -1 : a > b ? 1 : 0)));
  assert.equal(fs.existsSync(LEGACY_APP_JS), false, 'legacy monolithic internal/httpserver/static/ui/app.js must not exist');
  const report = checkAppJSBundle();
  assert.equal(report.modules.length, modules.length);
  for (const mod of report.modules) {
    assert.ok(mod.lines > 0 && mod.lines <= MAX_MODULE_LINES);
  }
  const tmpDir = fs.mkdtempSync(path.join(os.tmpdir(), 'ma-ui-bundle-fallback-'));
  try {
    const legacyFixture = path.join(tmpDir, 'app.js');
    fs.writeFileSync(legacyFixture, '(() => { /* legacy fallback */ })();\n', 'utf8');
    const fallbackSrc = readAppJSSource({
      srcDir: path.join(tmpDir, 'nonexistent-src'),
      legacyPath: legacyFixture,
    });
    assert.match(fallbackSrc, /legacy fallback/);
  } finally {
    fs.rmSync(tmpDir, { recursive: true, force: true });
  }
});

// ---------------------------------------------------------------------------
// Genuine Runtime Behavioral Invariant Gates (VM / WebAssembly / Transpiled TS)
// ---------------------------------------------------------------------------

test('runtime invariant: §6.1 full 14-shard SPA boots and renders cleanly when Object.hasOwn, Object.groupBy, and AbortSignal.any are absent', async () => {
  const chrome80Object = new Proxy(Object, {
    get(target, prop, receiver) {
      if (prop === 'hasOwn' || prop === 'groupBy') return undefined;
      return Reflect.get(target, prop, receiver);
    },
    has(target, prop) {
      if (prop === 'hasOwn' || prop === 'groupBy') return false;
      return Reflect.has(target, prop);
    },
  });
  const chrome80AbortSignal = new Proxy(AbortSignal, {
    get(target, prop, receiver) {
      if (prop === 'any') return undefined;
      return Reflect.get(target, prop, receiver);
    },
    has(target, prop) {
      if (prop === 'any') return false;
      return Reflect.has(target, prop);
    },
  });

  const h = await bootSpaHarness({
    pathname: '/',
    extraGlobals: {
      Object: chrome80Object,
      AbortSignal: chrome80AbortSignal,
    },
    onApi(req) {
      if (req.pathname === '/api/v1/libraries') {
        return [{ id: 'lib-1', name: 'Sample Shelf', providerType: 'local', enabled: true }];
      }
      if (req.pathname === '/api/v1/series/updated' || req.pathname === '/api/v1/series/new' || req.pathname === '/api/v1/series') {
        return {
          content: [{ id: 's-c80', name: 'Chrome80 Series', libraryId: 'lib-1', booksCount: 3, booksUnreadCount: 3, booksReadCount: 0, metadata: { title: 'Chrome80 Series' } }],
          totalElements: 1,
          totalPages: 1,
          number: 0,
          empty: false,
          last: true,
        };
      }
      return undefined;
    },
  });
  try {
    // Prove the stripped Chrome 80 globals are actively enforced inside the VM realm.
    assert.equal(vm.runInContext('typeof Object.hasOwn', h.window), 'undefined');
    assert.equal(vm.runInContext('typeof Object.groupBy', h.window), 'undefined');
    assert.equal(vm.runInContext('typeof AbortSignal.any', h.window), 'undefined');
    const isVmTypeError = (err) => Boolean(err && err.name === 'TypeError');
    assert.throws(() => vm.runInContext('Object.hasOwn({}, "a")', h.window), isVmTypeError);
    assert.throws(() => vm.runInContext('Object.groupBy([], function(x) { return x; })', h.window), isVmTypeError);
    assert.throws(() => vm.runInContext('AbortSignal.any([])', h.window), isVmTypeError);

    // Home view booted and rendered real SPA DOM without relying on ES2022+/ES2024 APIs.
    h.assertNodePresent('.topbar', 'expected SPA topbar to render under stripped Chrome 80 globals');
    h.assertNodePresent('[data-series-id="s-c80"]', 'expected home series card to render under stripped Chrome 80 globals');
    assert.equal(typeof h.window.__mangaalphaOnReaderReturn, 'function');

    // Navigate to /libraries to exercise filter/chip rendering paths under the same stripped globals.
    await h.navigateTo('/libraries/lib-1');
    h.assertNodePresent('#library-cards [data-series-id="s-c80"]', 'expected library shelf card to render under stripped Chrome 80 globals');
  } finally {
    h.dispose();
  }
});

test('runtime invariant: §6.6 Android reader-return.js yields to live SPA window.__mangaalphaOnReaderReturn and runs ES5 fallback on standalone pages', async () => {
  const readerReturnSource = fs.readFileSync(READER_RETURN_JS, 'utf8');

  // 1. Live SPA window: reader-return.js yields immediately so reader-return never double-runs or reloads the page.
  let continueReadPage = 2;
  let seriesReadCount = 0;
  const h = await bootSpaHarness({
    pathname: '/',
    onApi(req) {
      if (req.pathname === '/api/v1/libraries') {
        return [{ id: 'lib-1', name: 'Return Test Lib', providerType: 'local', enabled: true }];
      }
      if (req.pathname === '/admin/api/bookshelf/continue-reading') {
        return {
          content: [{
            primary: {
              id: 'b-rr-1',
              seriesId: 's-rr-1',
              seriesTitle: 'Return Test Series',
              name: 'Vol 1',
              media: { pagesCount: 24 },
              readProgress: { page: continueReadPage, completed: false },
            },
          }],
        };
      }
      if (req.pathname === '/api/v1/series' || req.pathname === '/api/v1/series/updated' || req.pathname === '/api/v1/series/new') {
        return {
          content: [{
            id: 's-rr-1',
            name: 'Return Test Series',
            libraryId: 'lib-1',
            booksCount: 2,
            booksReadCount: seriesReadCount,
            booksUnreadCount: 2 - seriesReadCount,
            metadata: { title: 'Return Test Series' },
          }],
          totalElements: 1,
          totalPages: 1,
        };
      }
      if (req.pathname === '/api/v1/series/s-rr-1') {
        return {
          id: 's-rr-1',
          name: 'Return Test Series',
          libraryId: 'lib-1',
          booksCount: 2,
          booksReadCount: seriesReadCount,
          booksUnreadCount: 2 - seriesReadCount,
          metadata: { title: 'Return Test Series' },
        };
      }
      return undefined;
    },
  });
  try {
    assert.equal(typeof h.window.__mangaalphaOnReaderReturn, 'function');
    vm.runInContext(readerReturnSource, h.window, { filename: 'reader-return.js' });
    assert.equal(
      h.window.__mangaAlphaReaderReturn,
      undefined,
      'reader-return.js must yield immediately without activating when SPA registers window.__mangaalphaOnReaderReturn',
    );

    h.clearLogs();
    continueReadPage = 14;
    seriesReadCount = 1;
    h.window.dispatchEvent(new DomEvent('mangaalpha:reader-return', {
      bubbles: false,
      detail: {
        userId: 'u-admin',
        seriesId: 's-rr-1',
        bookId: 'b-rr-1',
        progress: [{ bookId: 'b-rr-1', page: 14, total: 24, completed: false }],
      },
    }));
    await h.settle();

    assert.equal(h.window.location.reloadCalls, 0, 'reader-return handoff must update in-place without reloading');
    const continueReqs = h.requests.filter((r) => r.pathname === '/admin/api/bookshelf/continue-reading');
    assert.equal(continueReqs.length, 1, 'yielding prevents duplicate continue-reading fetches from reader-return.js');
    assert.match(h.document.getElementById('home-continue').innerHTML, /14\s*\/\s*24/);
    const updatedCard = h.document.querySelector('[data-series-id="s-rr-1"]');
    assert.ok(updatedCard, 'expected updated series card on home shelf');
    assert.equal(updatedCard.querySelector('.poster-badge-top-right')?.textContent, '1');

    // Direct invocation of the SPA hook works identically without reload.
    h.clearLogs();
    continueReadPage = 19;
    await h.window.__mangaalphaOnReaderReturn({ userId: 'u-admin', seriesId: 's-rr-1', bookId: 'b-rr-1' });
    await h.settle();
    assert.equal(h.window.location.reloadCalls, 0);
    assert.match(h.document.getElementById('home-continue').innerHTML, /19\s*\/\s*24/);
  } finally {
    h.dispose();
  }

  // 2. Non-SPA standalone page (no window.__mangaalphaOnReaderReturn, legacy URL without searchParams):
  //    reader-return.js activates its ES5 fallback, updates visible rows, skips incognito links, and uses cover query params.
  const standaloneDoc = new DomDocument();
  standaloneDoc.body.innerHTML = [
    '<div id="home-continue"></div>',
    '<div data-book-row="b-es5">',
    '  <div class="volume-meta"><span class="badge">第 1 / 20 页</span></div>',
    '  <a id="norm-link" href="/reader/series/s-es5/book/b-es5?page=1">继续读</a>',
    '  <a id="incog-link" href="/reader/series/s-es5/book/b-es5?page=1&incognito=1">无痕</a>',
    '  <button type="button" data-book-read="b-es5">标为已读</button>',
    '</div>',
  ].join('');
  const standaloneStorage = createStorageMock({
    'fk115_cover_ver_u-es5': '7',
    'fk115_display.u-es5.homeContinueSize': '8',
  });
  const standaloneFetches = [];
  const listeners = new Map();
  const LegacyURL = function LegacyURL(raw) {
    const u = new URL(raw, 'http://127.0.0.1:25600/');
    this.pathname = u.pathname;
    this.search = u.search;
    this.hash = u.hash;
    this.searchParams = undefined;
  };
  const standaloneWin = {
    document: standaloneDoc,
    location: { pathname: '/', search: '', hash: '', origin: 'http://127.0.0.1:25600', reloadCalls: 0, reload() { this.reloadCalls += 1; } },
    localStorage: standaloneStorage,
    URL: LegacyURL,
    PopStateEvent: DomEvent,
    encodeURIComponent,
    decodeURIComponent,
    Array,
    Object,
    Boolean,
    Number,
    String,
    Math,
    RegExp,
    Error,
    Promise,
    addEventListener(type, fn) {
      if (!listeners.has(type)) listeners.set(type, []);
      listeners.get(type).push(fn);
    },
    dispatchEvent(ev) {
      for (const fn of listeners.get(ev.type) || []) fn(ev);
      return true;
    },
    fetch(url, opts) {
      standaloneFetches.push({ url, opts });
      return Promise.resolve({
        ok: true,
        status: 200,
        json: () => Promise.resolve({
          content: [{
            primary: {
              id: 'b-es5',
              seriesId: 's-es5',
              seriesTitle: 'ES5 Fallback Series',
              name: 'Vol 1',
              media: { pagesCount: 20 },
              readProgress: { page: 15, completed: false },
            },
          }],
        }),
      });
    },
  };
  standaloneWin.window = standaloneWin;
  standaloneWin.self = standaloneWin;
  standaloneDoc.defaultView = standaloneWin;

  const standaloneCtx = vm.createContext(standaloneWin);
  vm.runInContext(readerReturnSource, standaloneCtx, { filename: 'reader-return.js' });
  assert.equal(standaloneWin.__mangaAlphaReaderReturn, true, 'standalone page without SPA hook must activate ES5 reader-return fallback');

  standaloneWin.dispatchEvent(new DomEvent('mangaalpha:reader-return', {
    bubbles: false,
    detail: {
      userId: 'u-es5',
      progress: [{ bookId: 'b-es5', page: 15, total: 20, completed: false }],
    },
  }));
  await new Promise((resolve) => setImmediate(resolve));
  await new Promise((resolve) => setImmediate(resolve));

  assert.equal(standaloneWin.location.reloadCalls, 0);
  assert.equal(standaloneDoc.getElementById('norm-link').getAttribute('href'), '/reader/series/s-es5/book/b-es5?page=15');
  assert.equal(standaloneDoc.getElementById('incog-link').getAttribute('href'), '/reader/series/s-es5/book/b-es5?page=1&incognito=1');
  assert.equal(standaloneDoc.querySelector('[data-book-row="b-es5"] .volume-meta .badge').textContent, '第 15 / 20 页');
  assert.equal(standaloneFetches.length, 1);
  assert.equal(standaloneFetches[0].url, '/admin/api/bookshelf/continue-reading?size=8&merge_bangumi=0');
  assert.equal(standaloneFetches[0].opts.headers['X-FK115-User-Id'], 'u-es5');
  const fallbackImg = standaloneDoc.querySelector('#home-continue img');
  assert.ok(fallbackImg, 'ES5 fallback must render #home-continue cover card');
  assert.equal(
    fallbackImg.getAttribute('src'),
    '/api/v1/series/s-es5/thumbnail?u=u-es5&v=7&defer=1&placeholder=1',
  );
});

test('runtime invariant: §6.9/§6.15 bubble_core.wasm instantiates with zero imports, valid memory/ABI exports, heap balance, and golden IEEE CRC32', () => {
  const wasmPath = path.join(REPO_ROOT, 'web/reader/public/models/bubble_core.wasm');
  const wasmBytes = fs.readFileSync(wasmPath);
  const mod = new WebAssembly.Module(wasmBytes);

  // Zero host external imports allowed (fully self-contained standalone C++17 WASM module).
  assert.deepEqual(
    WebAssembly.Module.imports(mod),
    [],
    'bubble_core.wasm must declare zero host WebAssembly imports',
  );

  const exportMap = new Map(WebAssembly.Module.exports(mod).map((e) => [e.name, e.kind]));
  assert.equal(exportMap.get('memory'), 'memory', 'bubble_core.wasm must export linear memory');

  const requiredFnExports = [
    'ma_wasm_abi_version',
    'ma_wasm_malloc',
    'ma_wasm_free',
    'ma_wasm_heap_used_bytes',
    'ma_detect_bubbles_rgba',
    'ma_detect_bubbles_rgba_ex',
    'ma_detect_bubbles_rgba_with_context',
    'ma_detect_local_seed_rgba',
    'ma_detect_local_seed_rgba_ex',
    'ma_unet_model_load',
    'ma_unet_model_free',
    'ma_unet_model_input_size',
    'ma_unet_model_out_channels',
    'ma_unet_model_in_channels',
    'ma_unet_model_arch_id',
    'ma_unet_arena_free',
    'ma_unet_build_input_rgba',
    'ma_unet_build_input_rgba_v4',
    'ma_compute_corner_safe_geodesic_ch4',
    'ma_unet_forward_dual',
    'ma_unet_forward_v4',
    'ma_unet_extract_bounds_clipped',
    'ma_unet_extract_bounds_rect_clipped',
    'ma_stage3_extract_tight_bounds_v4',
    'ma_unet_apply_guided_cutout_dual_clipped',
    'ma_unet_refine_alpha_dual',
    'ma_unet_classic_fallback_mask_clipped',
    'ma_unet_guided_filter_snap',
    'ma_unet_crc32',
  ];
  for (const name of requiredFnExports) {
    assert.equal(exportMap.get(name), 'function', `bubble_core.wasm must export function ${name}`);
  }

  const inst = new WebAssembly.Instance(mod, {});
  const ex = inst.exports;
  assert.ok(ex.memory instanceof WebAssembly.Memory);
  const initialPages = ex.memory.buffer.byteLength / 65536;
  assert.ok(initialPages >= 256, `expected bubble_core.wasm initial memory >= 256 pages (16 MiB), got ${initialPages}`);

  const abiVer = ex.ma_wasm_abi_version();
  assert.ok(abiVer >= 1 && abiVer <= 2, `unexpected bubble_core.wasm ABI version: ${abiVer}`);

  // Heap allocator round-trip & golden IEEE-802.3 CRC32("123456789") == 0xcbf43926.
  assert.equal(ex.ma_wasm_heap_used_bytes(), 0, 'fresh WASM instance heap usage must start at 0');
  const ptr = ex.ma_wasm_malloc(9);
  assert.ok(ptr > 0, 'ma_wasm_malloc(9) must return non-zero pointer');
  assert.ok(ex.ma_wasm_heap_used_bytes() >= 9, 'heap_used_bytes must track allocated block');
  try {
    new Uint8Array(ex.memory.buffer, ptr, 9).set(Buffer.from('123456789', 'ascii'));
    const crc = ex.ma_unet_crc32(ptr, 9) >>> 0;
    assert.equal(crc, 0xcbf43926, `ma_unet_crc32("123456789") mismatch: 0x${crc.toString(16)}`);

    // Invalid model header must fail cleanly without leaking state.
    const loadRc = ex.ma_unet_model_load(ptr, 9);
    assert.notEqual(loadRc, 0, 'ma_unet_model_load must reject invalid header bytes');
    assert.equal(ex.ma_unet_model_arch_id(), 0);
  } finally {
    ex.ma_wasm_free(ptr);
  }
  assert.equal(ex.ma_wasm_heap_used_bytes(), 0, 'heap_used_bytes must return to 0 after ma_wasm_free');
});

test('runtime invariant: §6.2 MA.core.api() rejects with AbortError when signal aborts or user switches during slow resp.json() body read', async () => {
  const abortFetchEntered = createDeferred();
  const abortBodyDeferred = createDeferred();
  const unauthFetchEntered = createDeferred();
  const unauthBodyDeferred = createDeferred();
  const switchFetchEntered = createDeferred();
  const switchBodyDeferred = createDeferred();

  const h = await bootSpaHarness({
    pathname: '/libraries',
    auth: { userId: 'u-alice', username: 'alice', role: 'user', isAdmin: false },
    onApi(req) {
      if (req.pathname === '/api/v1/series' && req.searchParams.get('case') === 'abort-mid-body') {
        abortFetchEntered.resolve();
        return {
          ok: true,
          status: 200,
          headers: new MockHeaders({ 'content-type': 'application/json; charset=utf-8' }),
          json: () => abortBodyDeferred.promise,
          text: async () => '',
          clone() { return this; },
        };
      }
      if (req.pathname === '/api/v1/series' && req.searchParams.get('case') === 'abort-mid-401') {
        unauthFetchEntered.resolve();
        return {
          ok: false,
          status: 401,
          headers: new MockHeaders({ 'content-type': 'application/json; charset=utf-8' }),
          json: () => unauthBodyDeferred.promise,
          text: async () => '',
          clone() { return this; },
        };
      }
      if (req.pathname === '/api/v1/series' && req.searchParams.get('case') === 'switch-mid-body') {
        switchFetchEntered.resolve();
        return {
          ok: true,
          status: 200,
          headers: new MockHeaders({ 'content-type': 'application/json; charset=utf-8' }),
          json: () => switchBodyDeferred.promise,
          text: async () => '',
          clone() { return this; },
        };
      }
      return undefined;
    },
  });
  try {
    // 1. Signal aborted AFTER fetch resolved 200 and WHILE awaiting resp.json().
    const ctrl = new h.window.AbortController();
    const pAbort = h.MA.core.api('/api/v1/series?case=abort-mid-body', { signal: ctrl.signal });
    await abortFetchEntered.promise;
    await h.flushMicrotasks();
    ctrl.abort();
    abortBodyDeferred.resolve({ secret: 1, leaked: true });
    await assert.rejects(
      pAbort,
      (err) => Boolean(err && err.name === 'AbortError'),
      'MA.core.api() must throw AbortError when AbortSignal trips during resp.json()',
    );

    // 2. Signal aborted WHILE parsing a 401 JSON body must reject with AbortError without redirecting to /login.
    const ctrl401 = new h.window.AbortController();
    const p401 = h.MA.core.api('/api/v1/series?case=abort-mid-401', { signal: ctrl401.signal });
    await unauthFetchEntered.promise;
    await h.flushMicrotasks();
    ctrl401.abort();
    unauthBodyDeferred.resolve({ error: 'UNAUTHORIZED', message: 'expired' });
    await assert.rejects(
      p401,
      (err) => Boolean(err && err.name === 'AbortError'),
      'aborted 401 body parse must throw AbortError instead of triggering recoverUnauthorized',
    );
    assert.equal(h.window.location.pathname, '/libraries', 'aborted 401 must not hijack navigation to /login');

    // 3. Active user switches WHILE awaiting resp.json() -> must reject with AbortError and never leak prior user payload.
    const pSwitch = h.MA.core.api('/api/v1/series?case=switch-mid-body');
    await switchFetchEntered.promise;
    await h.flushMicrotasks();
    h.setAuth({ userId: 'u-bob', username: 'bob', role: 'user', isAdmin: false });
    switchBodyDeferred.resolve({ secret: 'alice-private-data' });
    await assert.rejects(
      pSwitch,
      (err) => Boolean(err && err.name === 'AbortError'),
      'MA.core.api() must throw AbortError when active userId changes during resp.json()',
    );
  } finally {
    h.dispose();
  }
});

test('runtime invariant: §6.7 web/reader/host/ReaderDiagRegistry.ts transpiles and executes idempotently as window.__MA_READER_DIAG__ singleton', () => {
  const tsSource = fs.readFileSync(path.join(HOST_DIR, 'ReaderDiagRegistry.ts'), 'utf8');
  const ts = loadTypeScriptAPI();
  let jsCode;
  if (ts) {
    const out = ts.transpileModule(tsSource, {
      fileName: 'ReaderDiagRegistry.ts',
      compilerOptions: {
        module: ts.ModuleKind.CommonJS,
        target: ts.ScriptTarget.ES2020,
        strict: true,
      },
    });
    assert.deepEqual(out.diagnostics || [], [], 'ReaderDiagRegistry.ts must transpile cleanly without diagnostics');
    jsCode = out.outputText;
  } else {
    const nodeModule = require('node:module');
    assert.equal(typeof nodeModule.stripTypeScriptTypes, 'function', 'TypeScript compiler API or Node stripTypeScriptTypes required');
    jsCode = nodeModule
      .stripTypeScriptTypes(tsSource, { mode: 'transform' })
      .replace(/export\s+function\s+ensureReaderDiagProviders\b/, 'exports.ensureReaderDiagProviders = function ensureReaderDiagProviders');
  }

  function loadRegistryInSandbox(winObj) {
    const exportsObj = {};
    const moduleObj = { exports: exportsObj };
    const sandbox = {
      exports: exportsObj,
      module: moduleObj,
      Symbol,
      Set,
      Object,
      Error,
    };
    if (winObj !== undefined) sandbox.window = winObj;
    const ctx = vm.createContext(sandbox);
    vm.runInContext(jsCode, ctx, { filename: 'ReaderDiagRegistry.js' });
    return moduleObj.exports;
  }

  // 1. Safe null return outside browser window scope.
  const headlessMod = loadRegistryInSandbox(undefined);
  assert.equal(headlessMod.ensureReaderDiagProviders(), null);

  // 2. Idempotent singleton installation and multi-provider aggregation in browser window scope.
  const mockWindow = {};
  const mod = loadRegistryInSandbox(mockWindow);
  const p1 = mod.ensureReaderDiagProviders();
  assert.ok(p1, 'ensureReaderDiagProviders must return provider registry when window exists');
  const diagRef = mockWindow.__MA_READER_DIAG__;
  assert.equal(typeof diagRef, 'function', 'window.__MA_READER_DIAG__ must be callable');
  assert.deepEqual({ ...diagRef() }, {
    activeTextures: 0,
    activeFramebuffers: 0,
    unclosedImageBitmaps: 0,
    pinnedBlobUrls: 0,
    cachedBlobUrls: 0,
    wasmMemoryBytes: 0,
  });

  // Register WebGL, Singleflight, and WASM providers + overlapping/throwing pinned collectors.
  p1.activeTextures = () => 3;
  p1.activeFramebuffers = () => 1;
  p1.unclosedImageBitmaps = () => 2;
  p1.cachedBlobUrls = () => 5;
  p1.wasmMemoryBytes = () => 16 * 1024 * 1024;
  p1.pinnedBlobCollectors.add(() => ['blob:a', 'blob:b', '']);
  p1.pinnedBlobCollectors.add(() => ['blob:b', 'blob:c']);
  p1.pinnedBlobCollectors.add(() => { throw new Error('isolated collector fault'); });

  // Calling ensureReaderDiagProviders again must return the exact same singleton without resetting providers.
  const p2 = mod.ensureReaderDiagProviders();
  assert.strictEqual(p2, p1, 'ensureReaderDiagProviders must be idempotent and return identical provider registry');
  assert.strictEqual(mockWindow.__MA_READER_DIAG__, diagRef, 'window.__MA_READER_DIAG__ singleton must not be overwritten');

  const expected = {
    activeTextures: 3,
    activeFramebuffers: 1,
    unclosedImageBitmaps: 2,
    pinnedBlobUrls: 3,
    cachedBlobUrls: 5,
    wasmMemoryBytes: 16 * 1024 * 1024,
  };
  assert.deepEqual({ ...diagRef() }, expected);
  assert.deepEqual({ ...diagRef.snapshot() }, expected);
  assert.equal(diagRef.activeTextures, 3);
  assert.equal(diagRef.activeFramebuffers, 1);
  assert.equal(diagRef.unclosedImageBitmaps, 2);
  assert.equal(diagRef.pinnedBlobUrls, 3);
  assert.equal(diagRef.cachedBlobUrls, 5);
  assert.equal(diagRef.wasmMemoryBytes, 16 * 1024 * 1024);
  assert.deepEqual(
    Object.keys(diagRef).sort(),
    ['activeFramebuffers', 'activeTextures', 'cachedBlobUrls', 'pinnedBlobUrls', 'snapshot', 'unclosedImageBitmaps', 'wasmMemoryBytes'],
  );
  const symDesc = Object.getOwnPropertyDescriptor(diagRef, Symbol.for('mangaalpha.readerDiagProviders'));
  assert.ok(symDesc && symDesc.enumerable === false, 'internal provider registry symbol must remain non-enumerable');
});

test('runtime invariant: web/reader/host/KomgaHostBridge.ts auto-webtoon page sampling helpers exclude covers/tiny/wide pages and trigger at >=2x(2.5) or >=1x(3.5)', () => {
  const bridgeTs = fs.readFileSync(path.join(HOST_DIR, 'KomgaHostBridge.ts'), 'utf8');
  const ts = loadTypeScriptAPI();
  assert.ok(ts, 'TypeScript compiler API must be available via ui-bundle.cjs loadTypeScriptAPI()');
  const out = ts.transpileModule(bridgeTs, {
    fileName: 'KomgaHostBridge.ts',
    compilerOptions: {
      module: ts.ModuleKind.CommonJS,
      target: ts.ScriptTarget.ES2020,
      strict: true,
    },
  });
  assert.deepEqual(out.diagnostics || [], [], 'KomgaHostBridge.ts must transpile cleanly without syntax diagnostics');

  const exportsObj = {};
  const moduleObj = { exports: exportsObj };
  const sessionStore = createStorageMock();
  const mockWin = {
    location: { pathname: '/reader/b1', search: '', hash: '', href: 'http://127.0.0.1:25600/reader/b1', origin: 'http://127.0.0.1:25600' },
    history: { state: null, replaceState() {}, back() {} },
    document: { referrer: '', addEventListener() {} },
    sessionStorage: sessionStore,
    addEventListener() {},
    setTimeout: () => 0,
    clearTimeout() {},
  };
  const stubRequire = (spec) => {
    if (spec === './ReaderProgressAndStorageSync.ts') {
      return {
        RawLocalStorage: createStorageMock(),
        ReaderProgressAndStorageSync: class {
          cleanupLegacySeriesMapStorage() {}
          hasUnconfirmedProgress() { return false; }
          flushAllProgress() {}
          async flushAllProgressAndWait() { return false; }
        },
      };
    }
    if (spec === './ReaderPageUrlPolicy.ts') {
      return {
        ReaderPageUrlPolicy: class {
          initLowBandwidth() {}
          clearWarmPage() {}
        },
      };
    }
    if (spec === './KomgaGraphqlShim.ts') {
      return { KomgaGraphqlShim: class {} };
    }
    throw new Error(`unexpected runtime import in KomgaHostBridge.ts: ${spec}`);
  };
  const ctx = vm.createContext({
    exports: exportsObj,
    module: moduleObj,
    require: stubRequire,
    window: mockWin,
    document: mockWin.document,
    sessionStorage: sessionStore,
    URL,
    Map,
    Set,
    Number,
    String,
    Boolean,
    Object,
    Array,
    JSON,
    Date,
    encodeURIComponent,
    setTimeout: mockWin.setTimeout,
    clearTimeout: mockWin.clearTimeout,
  });
  vm.runInContext(out.outputText, ctx, { filename: 'KomgaHostBridge.js' });

  const { shouldRecordAutoWebtoonSample, isAutoWebtoonRatioTriggered } = moduleObj.exports;
  assert.equal(typeof shouldRecordAutoWebtoonSample, 'function');
  assert.equal(typeof isAutoWebtoonRatioTriggered, 'function');

  // Cover page (index 0) with totalPages >= 4 and ratio < 2.2 is skipped
  assert.equal(shouldRecordAutoWebtoonSample({ pageIndex: 0, naturalWidth: 800, naturalHeight: 1400, totalPages: 20 }), null);
  // Short gallery (<4 pages) allows index 0
  assert.equal(shouldRecordAutoWebtoonSample({ pageIndex: 0, naturalWidth: 800, naturalHeight: 2100, totalPages: 3 }), 2.625);
  // Cover with extreme strip ratio >= 2.2 still counts
  assert.equal(shouldRecordAutoWebtoonSample({ pageIndex: 0, naturalWidth: 800, naturalHeight: 2800, totalPages: 20 }), 3.5);
  // Tiny decoration < 200px wide, wide spread (ratio < 1), negative index, or pageIndex >= 5 are skipped
  assert.equal(shouldRecordAutoWebtoonSample({ pageIndex: 1, naturalWidth: 150, naturalHeight: 900, totalPages: 20 }), null);
  assert.equal(shouldRecordAutoWebtoonSample({ pageIndex: 1, naturalWidth: 1600, naturalHeight: 1100, totalPages: 20 }), null);
  assert.equal(shouldRecordAutoWebtoonSample({ pageIndex: -1, naturalWidth: 800, naturalHeight: 3200, totalPages: 20 }), null);
  assert.equal(shouldRecordAutoWebtoonSample({ pageIndex: 5, naturalWidth: 800, naturalHeight: 3200, totalPages: 20 }), null);

  // Ratio trigger rules: >= 2 pages with ratio >= 2.5 OR >= 1 page with ratio >= 3.5
  assert.equal(isAutoWebtoonRatioTriggered(new Map([[1, 2.7]])), false);
  assert.equal(isAutoWebtoonRatioTriggered(new Map([[1, 2.49], [2, 2.8]])), false);
  assert.equal(isAutoWebtoonRatioTriggered(new Map([[1, 2.5], [2, 2.6]])), true);
  assert.equal(isAutoWebtoonRatioTriggered(new Map([[3, 3.5]])), true);
});

// ---------------------------------------------------------------------------
// Pure Frontend UI Tests Anti-Backslide Gate (Full-SPA Runtime Harness)
// ---------------------------------------------------------------------------

test('invariant: pure frontend UI tests on spa-test-harness.cjs forbid fs/slice cement backsliding', () => {
  const harnessPath = path.join(REPO_ROOT, 'scripts/lib/spa-test-harness.cjs');
  assert.equal(fs.existsSync(harnessPath), true, 'scripts/lib/spa-test-harness.cjs must exist');

  const PURE_FRONTEND_UI_TEST_FILES = [
    'admin-error-boundary.test.cjs',
    'epub-ui.test.cjs',
    'home-grid-upload.test.cjs',
    'kobo-dismissed-ui.test.cjs',
    'shelf-ui.test.cjs',
    'ui-admin-selfupdate-and-feedback.test.cjs',
    'ui-libraries-sweep-and-watch.test.cjs',
    'ui-mobile-shell-and-bridge.test.cjs',
    'ui-mobile-tabbar-and-cover-policy.test.cjs',
    'ui-remote-mounts.test.cjs',
    'ui-scrape-modals.test.cjs',
    'ui-series-and-covers.test.cjs',
  ];

  // All 12/12 pure frontend UI tests are permanently locked on spa-test-harness.cjs
  // against reintroducing fs/slice source-cement in any form.
  const forbiddenCementChecks = [
    { label: 'extractSlice', re: /\bextractSlice\b/ },
    { label: 'extractAppJSSlice', re: /\bextractAppJSSlice\b/ },
    { label: 'readAppJSSource', re: /\breadAppJSSource\b/ },
    { label: 'stripShardSeamsForSlice', re: /\bstripShardSeamsForSlice\b/ },
    { label: 'node:fs / fs require', re: /['"]node:fs['"]|require\(\s*['"]fs['"]\s*\)/ },
    { label: 'child_process require', re: /['"]node:child_process['"]|require\(\s*['"]child_process['"]\s*\)/ },
    { label: 'readFileSync', re: /\breadFileSync\b/ },
    { label: 'openSync', re: /\bopenSync\b/ },
    { label: 'readSync', re: /\breadSync\b/ },
    { label: 'promises.readFile', re: /\breadFile\b/ },
  ];

  const migrated = [];
  const violations = [];
  for (const name of PURE_FRONTEND_UI_TEST_FILES) {
    const absPath = path.join(REPO_ROOT, 'scripts', name);
    assert.equal(fs.existsSync(absPath), true, `expected pure frontend UI test file: scripts/${name}`);
    const raw = fs.readFileSync(absPath, 'utf8');
    const codeOnly = stripJSCommentsPreserveLines(raw);
    if (codeOnly.includes('spa-test-harness.cjs')) {
      migrated.push(name);
    } else {
      violations.push(`scripts/${name}: must import scripts/lib/spa-test-harness.cjs`);
    }
    for (const { label, re } of forbiddenCementChecks) {
      if (re.test(codeOnly)) {
        violations.push(`scripts/${name}: forbidden ${label} in pure frontend UI runtime test`);
      }
    }
  }

  assert.equal(
    migrated.length,
    PURE_FRONTEND_UI_TEST_FILES.length,
    `expected all ${PURE_FRONTEND_UI_TEST_FILES.length}/12 pure frontend UI tests on spa-test-harness.cjs, got ${migrated.length}`,
  );
  assert.deepEqual(
    violations,
    [],
    `Pure frontend UI tests must remain 100% free of fs/slice source-cement:\n${violations.join('\n')}`,
  );
});
