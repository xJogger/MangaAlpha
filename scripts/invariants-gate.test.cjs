'use strict';

const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const { execFileSync } = require('node:child_process');
const { UI_SRC_DIR, listAppJSModules } = require('./ui-bundle.cjs');

const REPO_ROOT = path.resolve(__dirname, '..');
const EINK_JS = path.join(REPO_ROOT, 'internal/httpserver/static/eink/eink.js');
const READER_RETURN_JS = path.join(REPO_ROOT, 'android/app/src/main/assets/reader-return.js');

function readUIModules() {
  const names = listAppJSModules(UI_SRC_DIR);
  assert.ok(names.length > 0, 'static/ui/src must contain modular JS files');
  return names.map((name) => ({
    name,
    content: fs.readFileSync(path.join(UI_SRC_DIR, name), 'utf8'),
  }));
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

test('invariant: no raw /api/v1/(series|books|collections|readlists)/.../thumbnail URL assembly outside coverThumbURL / coverFrame', () => {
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

  // Verify eink.js also has no raw /api/v1/(series|books)/.../thumbnail outside coverFrame().
  const einkContent = fs.readFileSync(EINK_JS, 'utf8');
  const einkStripped = stripFunctionBody(einkContent, 'coverFrame');
  assert.equal(einkStripped.found, true, 'eink.js must define coverFrame()');
  for (const pattern of rawThumbURLPatterns) {
    const hits = einkStripped.stripped.match(pattern) || [];
    assert.deepEqual(
      hits,
      [],
      `eink.js must only construct thumbnail URLs inside coverFrame(), found: ${hits.join(', ')}`
    );
  }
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

  const einkContent = fs.readFileSync(EINK_JS, 'utf8');
  for (const re of forbiddenRetryPatterns) {
    assert.equal(
      re.test(einkContent),
      false,
      `eink.js must not pollute cover cache keys with _r query parameter (${re})`
    );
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
  const filterService = fs.readFileSync(
    path.join(REPO_ROOT, 'web/reader/host/ReaderImageFilterService.ts'),
    'utf8'
  );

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

test('invariant: SPA and e-ink sources forbid unpolyfilled Object.hasOwn, Object.groupBy, and AbortSignal.any', () => {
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
  const einkContent = fs.readFileSync(EINK_JS, 'utf8');
  for (const pattern of forbiddenPatterns) {
    assert.equal(
      pattern.test(einkContent),
      false,
      `eink.js must not call unpolyfilled ${pattern}`
    );
  }
});

test('invariant: §6.8 Android updater FileProvider path, non-wiping APK cleanup, ZipFile probe, and §6.2 port-switch schedulePoll', () => {
  const filePathsXml = fs.readFileSync(
    path.join(REPO_ROOT, 'android/app/src/main/res/xml/file_paths.xml'),
    'utf8'
  );
  assert.match(
    filePathsXml,
    /<cache-path\s+name="updates"\s+path="updates\/"\s*\/>/,
    'file_paths.xml must retain updates/ cache-path for FileProvider APK installs'
  );

  for (const rel of [
    'android/app/src/main/java/io/github/xjogger/fakekomga115/updater/GitHubApkUpdater.java',
    'android/app/src/standard/java/io/github/xjogger/fakekomga115/ReaderService.java',
  ]) {
    const src = fs.readFileSync(path.join(REPO_ROOT, rel), 'utf8');
    assert.equal(
      /cleanupStaleApks\([^;]*,\s*0L\s*\)/.test(src),
      false,
      `${rel} must NOT wipe cache/updates with maxAge=0L before download`
    );
  }

  const probeSrc = fs.readFileSync(
    path.join(REPO_ROOT, 'android/app/src/main/java/io/github/xjogger/fakekomga115/shell/EinkDeviceProbe.kt'),
    'utf8'
  );
  assert.match(probeSrc, /\bZipFile\s*\(/, 'EinkDeviceProbe.kt must use ZipFile random access for APK/JAR scanning');
  assert.equal(/\bZipInputStream\b/.test(probeSrc), false, 'EinkDeviceProbe.kt must not use sequential ZipInputStream');
  assert.match(
    probeSrc,
    /SystemClock\.elapsedRealtime\(\)\s*>=\s*deadlineMs/,
    'EinkDeviceProbe.kt collectServiceGetters must check SystemClock.elapsedRealtime() >= deadlineMs'
  );

  const settingsModule = fs.readFileSync(
    path.join(UI_SRC_DIR, '40-admin-scrape-jobs-settings-users.js'),
    'utf8'
  );
  assert.equal(
    /const\s+fallbackTimer\s*=\s*setTimeout\(/.test(settingsModule),
    false,
    '40-admin-scrape-jobs-settings-users.js must route port-switch probe through schedulePoll/routeSeq without bare fallbackTimer'
  );
  assert.match(
    settingsModule,
    /schedulePoll\(fn,\s*ms,\s*probeRouteSeq\)/,
    '40-admin-scrape-jobs-settings-users.js port-switch probe must bind routeSeq via schedulePoll'
  );
});

test('invariant: §6.1 static/ui/src module count (6..8), line balance (1200..3000), and zero ES2021 logical assignments', () => {
  const modules = readUIModules();
  assert.ok(modules.length >= 6 && modules.length <= 8, `expected 6..8 UI modules, got ${modules.length}`);
  const logicalAssignRe = /\?\?=|\|\|=|&&=/;
  for (const mod of modules) {
    const normalized = mod.content.replace(/\r\n/g, '\n');
    const lines = normalized.endsWith('\n')
      ? normalized.slice(0, -1).split('\n').length
      : normalized.split('\n').length;
    assert.ok(
      lines >= 1200 && lines <= 3000,
      `${mod.name} has ${lines} lines (must stay strictly within 1200..3000)`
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
  const codeOnly = src
    .replace(/\/\*[\s\S]*?\*\//g, '')
    .replace(/\/\/[^\n]*/g, '')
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
  const stripped = css.replace(/\/\*[\s\S]*?\*\//g, '');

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

test('invariant: §5.6 renderAdminSettings loads /admin/api/feedback/status asynchronously outside Promise.all and Retry uses ?refresh=1', () => {
  const settingsModule = fs.readFileSync(
    path.join(UI_SRC_DIR, '40-admin-scrape-jobs-settings-users.js'),
    'utf8'
  );
  const fnStart = settingsModule.indexOf('async function renderAdminSettings(');
  assert.ok(fnStart >= 0, 'renderAdminSettings must exist in 40-admin-scrape-jobs-settings-users.js');
  const promiseAllStart = settingsModule.indexOf('await Promise.all([', fnStart);
  assert.ok(promiseAllStart > fnStart, 'renderAdminSettings must issue initial Promise.all');
  const promiseAllEnd = settingsModule.indexOf(']);', promiseAllStart);
  assert.ok(promiseAllEnd > promiseAllStart, 'renderAdminSettings Promise.all closing bracket must exist');
  const promiseAllBlock = settingsModule.slice(promiseAllStart, promiseAllEnd);
  assert.equal(
    promiseAllBlock.includes('/admin/api/feedback/status'),
    false,
    'renderAdminSettings must NOT block initial Promise.all on /admin/api/feedback/status'
  );

  const feedbackModule = fs.readFileSync(
    path.join(UI_SRC_DIR, '90-cover-loader-and-init.js'),
    'utf8'
  );
  assert.match(
    feedbackModule,
    /\/admin\/api\/feedback\/status\?refresh=1/,
    '90-cover-loader-and-init.js offline retry button must call /admin/api/feedback/status?refresh=1'
  );
});

test('invariant: speech-bubble magnifier reuses displayed page pixels with no second image fetch', () => {
  const hostDir = path.join(REPO_ROOT, 'web/reader/host');
  const applyHostPath = path.join(REPO_ROOT, 'web/reader/apply-host.py');
  const applyHost = fs.readFileSync(applyHostPath, 'utf8');

  // Retired duplicate TS algorithm cores MUST NOT exist (single-source C++17 -> bubble_core.wasm).
  for (const retired of ['BubbleDetectorCore.ts', 'BubbleMicroUnetCore.ts']) {
    assert.equal(
      fs.existsSync(path.join(hostDir, retired)),
      false,
      `${retired} must remain retired (replaced by single-source bubble_core.wasm)`
    );
  }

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

  // Static model & WASM asset packaging + dynamic header/CRC32/magic verification gates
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
  // Nit-2: Android.mk must exclude bubble_wasm_exports.cpp (WASM export glue is Web-only).
  const androidMk = fs.readFileSync(path.join(REPO_ROOT, 'android/app/src/main/jni/Android.mk'), 'utf8');
  assert.equal(
    androidMk.includes('bubble_wasm_exports.cpp'),
    false,
    'android/app/src/main/jni/Android.mk must never include bubble_wasm_exports.cpp'
  );
  const buildReaderSh = fs.readFileSync(path.join(REPO_ROOT, 'scripts/build-reader.sh'), 'utf8');
  assert.match(
    buildReaderSh,
    /bubble_micro_unet_v2\.mabm[\s\S]{0,600}?arch_id\s+not\s+in\s+\(2,\s*3,\s*4\)[\s\S]{0,5000}?zlib\.crc32/,
    'scripts/build-reader.sh must dynamically validate arch=2/3/4 MABM header & CRC32'
  );
  assert.match(
    buildReaderSh,
    /bubble_core\.wasm[\s\S]{0,2000}?\\x00asm/,
    'scripts/build-reader.sh must verify bubble_core.wasm exists with \\x00asm header'
  );

  for (const name of bubbleModules) {
    assert.equal(
      applyHost.includes(`shutil.copy2(host_dir / "host" / "${name}"`),
      true,
      `${name} must be copied by apply-host.py step 1`
    );

    const source = fs.readFileSync(path.join(hostDir, name), 'utf8');
    const codeOnly = stripCLikeComments(source);

    // Main-thread / bubble sticker rendering must NEVER use CSS drop-shadow (WASM 3-pass box shadow only).
    assert.equal(
      /drop-shadow/i.test(codeOnly),
      false,
      `${name} must not use CSS drop-shadow; contour shadow must be pre-composited in bubble_core.wasm`
    );

    if (name === 'BubbleModelAssetLoader.ts') {
      // Strictly allowlisted static constant fetch for './models/bubble_micro_unet_v2.mabm' & './models/bubble_core.wasm' only.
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
      const loaderForbidden = [
        'XMLHttpRequest',
        'requestManager.requestImage',
        'useReaderPageURL',
        'URL.createObjectURL',
        '/api/',
      ];
      for (const token of loaderForbidden) {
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
      assert.match(
        codeOnly,
        /ma_detect_bubbles_rgba_with_context[\s\S]{0,600}?ma_detect_local_seed_rgba_ex/,
        'BubbleCoreWasm.ts must bind context-aware WASM detection exports for referencePageArea & physicalEdgeMask'
      );
      for (const v2Export of [
        'ma_unet_model_in_channels',
        'ma_unet_build_input_rgba_v4',
        'ma_compute_corner_safe_geodesic_ch4',
        'ma_unet_forward_v4',
        'ma_stage3_extract_tight_bounds_v4',
      ]) {
        assert.equal(
          codeOnly.includes(v2Export),
          true,
          `BubbleCoreWasm.ts must bind ABI v2 export ${v2Export}`
        );
      }
      const wasmForbidden = [
        'XMLHttpRequest',
        'requestManager.requestImage',
        'useReaderPageURL',
        'URL.createObjectURL',
        '/api/',
      ];
      for (const token of wasmForbidden) {
        assert.equal(
          codeOnly.includes(token),
          false,
          `BubbleCoreWasm.ts must never access pages or APIs (${token})`
        );
      }
      continue;
    }

    const forbidden = [
      'fetch(',
      'XMLHttpRequest',
      'requestManager.requestImage',
      'useReaderPageURL',
      'URL.createObjectURL',
    ];
    for (const token of forbidden) {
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

  const service = fs.readFileSync(path.join(hostDir, 'BubbleDetectionService.ts'), 'utf8');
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

  // Worker must transfer pre-composited sticker RGBA buffer with zero-copy transferable list.
  const workerSrc = fs.readFileSync(path.join(hostDir, 'BubbleDetectorWorker.ts'), 'utf8');
  assert.match(
    workerSrc,
    /workerScope\.postMessage\([\s\S]{0,900}?,\s*\[rgbaBuffer\],?\s*\)/,
    'BubbleDetectorWorker must transfer pre-composited sticker RGBA buffer via [rgbaBuffer]'
  );

  // 1A deterministic close, Rev44-P1-2 overrideSrc decoupling, Rev44-P2-5 numerical hardening, Rev-P2-5 & Pro-Test-3 gates
  const magnifierSrcForGate = fs.readFileSync(path.join(hostDir, 'ReaderBubbleMagnifier.tsx'), 'utf8');
  assert.equal(
    magnifierSrcForGate.includes('trySwitchToBubbleAt'),
    false,
    'ReaderBubbleMagnifier must remove trySwitchToBubbleAt for 1A deterministic single-click close'
  );
  assert.match(
    magnifierSrcForGate,
    /const\s+handleBackdropClick\s*=\s*\(\s*\)\s*=>\s*\{\s*if\s*\(!popup\)\s*return;\s*close\(\);\s*\};/,
    'ReaderBubbleMagnifier handleBackdropClick must unconditionally call close() (1A)'
  );
  assert.match(
    magnifierSrcForGate,
    /dataset\.readerHasInvert\s*===\s*['"]true['"]/,
    'ReaderBubbleMagnifier must detect baked invert filter via data-reader-has-invert (Rev44-P1-2)'
  );
  assert.match(
    magnifierSrcForGate,
    /activeCanvas\.style\.filter\s*=\s*['"]['"]/,
    'ReaderBubbleMagnifier must keep natural sticker canvas CSS filter empty so shadow is never inverted (Rev44-P1-2)'
  );
  assert.match(
    service,
    /__mangaalphaUnfilteredPageSources/,
    'BubbleDetectionService must maintain the shared WeakMap registry for unfiltered page sources (Rev44-P1-2)'
  );
  assert.match(
    service,
    /MAX_UNFILTERED_DECODE_CACHE\s*=\s*8\b/,
    'BubbleDetectionService must cap offscreen unfiltered decode LRU via MAX_UNFILTERED_DECODE_CACHE = 8 (§6.9 / 3B-P2-6)'
  );
  assert.match(
    service,
    /while\s*\(\s*unfilteredDecodeCache\.size\s*>\s*MAX_UNFILTERED_DECODE_CACHE\s*\)/,
    'BubbleDetectionService must evict oldest entries when unfilteredDecodeCache exceeds MAX_UNFILTERED_DECODE_CACHE'
  );
  assert.match(
    service,
    /export\s+function\s+setBubbleMagnifierEnabled\s*\([\s\S]{0,400}?unfilteredDecodeCache\.clear\s*\(\s*\)/,
    'BubbleDetectionService.setBubbleMagnifierEnabled(false) must clear unfilteredDecodeCache and notify listeners (3B-P1-1)'
  );
  assert.match(
    applyHost,
    /data-reader-has-invert/,
    'apply-host.py SpinnerImage patch must expose data-reader-has-invert attribute (Rev44-P1-2)'
  );
  assert.match(
    applyHost,
    /registerUnfilteredPageSource\s*\(/,
    'apply-host.py SpinnerImage patch must register in-memory unfiltered blob URLs (Rev44-P1-2)'
  );
  assert.match(
    applyHost,
    /const\s+bubbleEnabled\s*=\s*useReaderSettingsStore\(\s*\(state\)\s*=>\s*Boolean\(\s*state\.bubbleMagnifier\?\.value\?\.enabled\s*\)\s*\)/,
    'apply-host.py ReaderPage patch must read bubbleSettings.enabled from ReaderSettingsStore (3B-P1-1)'
  );
  assert.match(
    applyHost,
    /dataBubbleEnabled=\{bubbleEnabled\}/,
    'apply-host.py ReaderPage patch must pass dataBubbleEnabled={bubbleEnabled} to SpinnerImage (3B-P1-1)'
  );
  assert.match(
    applyHost,
    /const\s+releaseUnfilteredBitmap\s*=\s*useCallback\s*\([\s\S]{0,300}?current\.bitmap\.close\s*\(\s*\)/,
    'apply-host.py SpinnerImage patch must release captured ImageBitmap via releaseUnfilteredBitmap (.close()) (3B-P1-1 / 3B-P2-6)'
  );
  assert.match(
    applyHost,
    /const\s+captureUnfilteredBitmap\s*=\s*useCallback\s*\([\s\S]{0,350}?!bubbleEnabled\s*\|\|\s*!bubbleEnabledRef\.current[\s\S]{0,900}?if\s*\(\s*!bubbleEnabledRef\.current[\s\S]{0,250}?bmp\.close\s*\(\s*\)/,
    'apply-host.py SpinnerImage captureUnfilteredBitmap must gate ImageBitmap capture on bubbleSettings.enabled and .close() late bitmaps after disable (3B-P1-1)'
  );
  assert.match(
    applyHost,
    /subscribeBubbleMagnifierEnabled\s*\(\s*\(enabled\)\s*=>\s*\{[\s\S]{0,300}?if\s*\(\s*!enabled\s*\)\s*\{[\s\S]{0,250}?releaseUnfilteredBitmap\s*\(\s*\)/,
    'apply-host.py SpinnerImage must subscribe to bubbleSettings.enabled disable broadcasts and immediately call releaseUnfilteredBitmap() (3B-P1-1)'
  );
  assert.match(
    magnifierSrcForGate,
    /setBubbleMagnifierEnabled\s*\(\s*settings\.enabled\s*\)/,
    'ReaderBubbleMagnifier must broadcast settings.enabled to SpinnerImage via setBubbleMagnifierEnabled (3B-P1-1)'
  );
  assert.match(
    magnifierSrcForGate,
    /const\s+nextPopup\s*=\s*resolveLazyStepPopupState\s*\([\s\S]{0,800}?if\s*\(\s*!nextPopup\s*\)\s*return;\s*clearSingleClickCloseTimer\s*\(\s*\);\s*setStickerZoomOverride\s*\(\s*null\s*\)/,
    'ReaderBubbleMagnifier stepBubble lazy scan must verify open/matching session with no pending single-click close before clearing timer (3B-P2-1)'
  );
  // v4.5.0-rc single-source WASM, hardware admission, R6 2-hop breakers, R8-c 0.34 interior rescue, and Rev441-P1-3 static gates
  const serviceCodeOnly = stripCLikeComments(service);
  assert.equal(
    /\ballowSilent\s*:\s*true\b/.test(serviceCodeOnly),
    false,
    'BubbleDetectionService.ts must not hardcode allowSilent: true in detectLocalForImage or detectClickCandidateSync'
  );
  assert.match(
    serviceCodeOnly,
    /SINGLE_TAP_TIER2_RESCUE_MIN_SCORE\s*=\s*0\.34\b/,
    'BubbleDetectionService.ts must lock v4.5.0-rc R8-c SINGLE_TAP_TIER2_RESCUE_MIN_SCORE = 0.34'
  );
  assert.match(
    serviceCodeOnly,
    /export\s+function\s+evaluateSingleTapTier2RescueCandidate[\s\S]{0,600}?findBubbleAt\(\s*\[\s*candidate\s*\]\s*,\s*tapX\s*,\s*tapY\s*,\s*0\s*\)/,
    'evaluateSingleTapTier2RescueCandidate must strictly require interior hit (findBubbleAt([candidate], tapX, tapY, 0))'
  );
  // 4A long-press / right-click blank pass-through & strict > 0.20 sync probe gate
  assert.match(
    serviceCodeOnly,
    /LONG_PRESS_LOCAL_CANDIDATE_MIN_SCORE\s*=\s*0\.20\b/,
    'BubbleDetectionService.ts must lock 4A LONG_PRESS_LOCAL_CANDIDATE_MIN_SCORE = 0.20'
  );
  assert.match(
    serviceCodeOnly,
    /export\s+function\s+evaluateLongPressLocalCandidate[\s\S]{0,500}?candidate\.score\s*>\s*LONG_PRESS_LOCAL_CANDIDATE_MIN_SCORE[\s\S]{0,200}?findBubbleAt\(\s*\[\s*candidate\s*\]\s*,\s*tapX\s*,\s*tapY\s*,\s*toleranceNatural\s*\)/,
    'evaluateLongPressLocalCandidate must strictly require score > 0.20 and findBubbleAt hit within toleranceNatural (4A)'
  );
  const probeSyncIdx = serviceCodeOnly.indexOf('export function probeLocalBubbleCandidateSync(');
  assert.ok(probeSyncIdx >= 0, 'BubbleDetectionService.ts must export probeLocalBubbleCandidateSync (4A)');
  const probeSyncBlock = extractBalancedBlockFrom(serviceCodeOnly, serviceCodeOnly.indexOf('{', probeSyncIdx));
  assert.ok(probeSyncBlock, 'probeLocalBubbleCandidateSync must have balanced braces');
  assert.match(
    probeSyncBlock,
    /allowFallback:\s*false/,
    'probeLocalBubbleCandidateSync must call detectLocalSeedRgba with allowFallback: false (4A)'
  );
  assert.match(
    probeSyncBlock,
    /evaluateLongPressLocalCandidate\s*\(/,
    'probeLocalBubbleCandidateSync must gate local seed results through evaluateLongPressLocalCandidate (4A)'
  );
  assert.match(
    serviceCodeOnly,
    /R6_SECOND_HOP_MIN_ASPECT\s*=\s*2\.2\b/,
    'BubbleDetectionService.ts must lock R6_SECOND_HOP_MIN_ASPECT = 2.2'
  );
  assert.match(
    serviceCodeOnly,
    /R6_MAX_AREA_GROWTH_RATIO\s*=\s*2\.35\b/,
    'BubbleDetectionService.ts must lock R6_MAX_AREA_GROWTH_RATIO = 2.35'
  );
  assert.match(
    serviceCodeOnly,
    /R6_PANEL_SWALLOW_MAX_W_RATIO\s*=\s*0\.62\b[\s\S]{0,120}?R6_PANEL_SWALLOW_MAX_H_RATIO\s*=\s*0\.42\b/,
    'BubbleDetectionService.ts must lock R6 half-panel swallow ratios 0.62 x 0.42'
  );
  assert.match(
    serviceCodeOnly,
    /export\s+function\s+canAttemptSecondR6Hop\s*\([\s\S]{0,600}?export\s+function\s+shouldAcceptR6ExpandedHop\s*\(/,
    'BubbleDetectionService.ts must export R6 hard breaker predicates canAttemptSecondR6Hop & shouldAcceptR6ExpandedHop'
  );
  assert.match(
    workerSrc,
    /stage3EffArea:\s*rendered\.stage3EffArea[\s\S]{0,120}?stage3Aspect:\s*rendered\.stage3Aspect[\s\S]{0,120}?tightNaturalRect:\s*rendered\.tightNaturalRect/,
    'BubbleDetectorWorker.ts must forward stage3EffArea, stage3Aspect, and tightNaturalRect to main thread'
  );
  assert.match(
    serviceCodeOnly,
    /MAX_CONSECUTIVE_STICKER_TIMEOUTS\s*=\s*2\b/,
    'BubbleDetectionService.ts must trip session circuit breaker after 2 consecutive sticker timeouts'
  );
  assert.match(
    serviceCodeOnly,
    /STICKER_WORKER_TIMEOUT_MS\s*=\s*6000\b/,
    'BubbleDetectionService.ts must enforce 6000ms sticker worker timeout'
  );
  // v4.4.2 R1 FastROI expansion (280 / 720 / 0.65)
  assert.match(
    serviceCodeOnly,
    /export\s+function\s+computeLocalRegionBounds\([\s\S]{0,220}?ratio\s*=\s*0\.65\b/,
    'BubbleDetectionService.computeLocalRegionBounds must default ratio to 0.65 (R1)'
  );
  const localRoiExpandedCalls = serviceCodeOnly.match(/computeLocalRegionBounds\([\s\S]{0,180}?,\s*280,\s*720,\s*0\.65,?\s*\)/g) || [];
  assert.ok(
    localRoiExpandedCalls.length >= 2,
    `BubbleDetectionService must use (280, 720, 0.65) in both detectLocalForImage and detectClickCandidateSync (found ${localRoiExpandedCalls.length})`
  );
  assert.equal(
    /computeLocalRegionBounds\([\s\S]{0,180}?,\s*(?:240|256),\s*480,\s*0\.5\b/.test(serviceCodeOnly),
    false,
    'BubbleDetectionService must not leave residual 240/256/480/0.5 local ROI calls'
  );
  const toWorkerIdx = serviceCodeOnly.indexOf('export function toWorkerDetectorOptions(');
  assert.ok(toWorkerIdx >= 0, 'BubbleDetectionService.ts must export toWorkerDetectorOptions');
  const toWorkerBlock = extractBalancedBlockFrom(serviceCodeOnly, serviceCodeOnly.indexOf('{', toWorkerIdx));
  assert.ok(toWorkerBlock, 'toWorkerDetectorOptions must have balanced braces');
  assert.match(
    toWorkerBlock,
    /options\.referencePageArea\s*!==\s*undefined/,
    'toWorkerDetectorOptions must explicitly forward referencePageArea'
  );
  assert.match(
    toWorkerBlock,
    /options\.physicalEdgeMask\s*!==\s*undefined/,
    'toWorkerDetectorOptions must explicitly forward physicalEdgeMask'
  );

  // Wave v4-2BF P0 gate: BubbleDetectionService must support 384/320/256 grids (forbid hardcoding only 320/256).
  assert.match(
    serviceCodeOnly,
    /function\s+normalizeModelGridSize\s*\([^)]*\)[^{]*\{[\s\S]{0,160}?===\s*384\s*\?\s*384\s*:[\s\S]{0,80}?===\s*320\s*\?\s*320\s*:\s*MABM_INPUT_SIZE/,
    'BubbleDetectionService.ts must define normalizeModelGridSize supporting 384, 320, and 256 (MABM_INPUT_SIZE)'
  );
  const readSquareRoiIdx = serviceCodeOnly.indexOf('function readSquareModelRoi(');
  assert.ok(readSquareRoiIdx >= 0, 'BubbleDetectionService.ts must define readSquareModelRoi');
  const readSquareRoiBlock = extractBalancedBlockFrom(serviceCodeOnly, serviceCodeOnly.indexOf('{', readSquareRoiIdx));
  assert.ok(readSquareRoiBlock, 'readSquareModelRoi must have balanced braces');
  assert.match(
    readSquareRoiBlock,
    /\bnormalizeModelGridSize\s*\(\s*modelSize\s*\)/,
    'readSquareModelRoi must resolve grid size via normalizeModelGridSize(modelSize) to support 384/320/256'
  );
  assert.equal(
    /modelSize\s*===\s*320\s*\?\s*320\s*:\s*MABM_INPUT_SIZE/.test(readSquareRoiBlock),
    false,
    'readSquareModelRoi must not hardcode only 320/256 (drops arch=4 384x384)'
  );
  const renderStickerIdx = serviceCodeOnly.indexOf('function renderNaturalStickerForImage(');
  assert.ok(renderStickerIdx >= 0, 'BubbleDetectionService.ts must export renderNaturalStickerForImage');
  const renderStickerBlock = extractBalancedBlockFrom(serviceCodeOnly, serviceCodeOnly.indexOf('{', renderStickerIdx));
  assert.ok(renderStickerBlock, 'renderNaturalStickerForImage must have balanced braces');
  assert.match(
    renderStickerBlock,
    /const\s+gridSize\s*=\s*normalizeModelGridSize\s*\(\s*roi\.modelSize\s*\)/,
    'renderNaturalStickerForImage executePass must derive gridSize via normalizeModelGridSize(roi.modelSize) for 384/320/256'
  );
  assert.equal(
    /roi\.modelSize\s*===\s*320\s*\?\s*320\s*:\s*MABM_INPUT_SIZE/.test(renderStickerBlock),
    false,
    'renderNaturalStickerForImage must not hardcode only 320/256 for gridSize'
  );

  // NaturalBubbleStickerEngine must stay slimmed (zero duplicate TS BFS/EDT/Stage-3/GuidedFilter/box-blur).
  const stickerEngineRaw = fs.readFileSync(path.join(hostDir, 'NaturalBubbleStickerEngine.ts'), 'utf8');
  const stickerEngineLines = stickerEngineRaw.split(/\r?\n/).length;
  assert.ok(
    stickerEngineLines < 1150,
    `NaturalBubbleStickerEngine.ts must stay a thin geometric coordinator (< 1150 lines, got ${stickerEngineLines})`
  );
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
    assert.equal(
      stickerEngineSrc.includes(retiredFn),
      false,
      `NaturalBubbleStickerEngine.ts must delegate pixel algorithms to bubble_core.wasm (found retired ${retiredFn})`
    );
  }
  assert.match(
    stickerEngineSrc,
    /MAX_WALL_HIT_EXPANSION_HOPS\s*=\s*2\b/,
    'NaturalBubbleStickerEngine must lock R6 MAX_WALL_HIT_EXPANSION_HOPS = 2'
  );
  assert.match(
    stickerEngineSrc,
    /candLongSide\s*>\s*0\.72\s*\*\s*pageMinSide\s*\|\|\s*candArea\s*>\s*0\.28\s*\*\s*pageArea/,
    'computeNaturalStickerRoi must enforce R3 giant candidate thresholds (0.72 / 0.28)'
  );
  assert.match(
    stickerEngineSrc,
    /if\s*\(\s*nearBubble\s*&&\s*tapPoint\s*\)\s*\{[\s\S]{0,160}?0\.45\s*\+\s*tapPoint\.x\s*\*\s*0\.55/,
    'computeNaturalStickerRoi must gate giant-box tap center pull with nearBubble (Rev441-P1-3)'
  );
  assert.match(
    stickerEngineSrc,
    /0\.70\s*\*\s*tapPoint\.x\s*\+\s*0\.30\s*\*\s*bubbleCenterX/,
    'computeNaturalStickerRoi must apply R2-hardening 0.70/0.30 gentle inward seed pull'
  );
  assert.match(
    stickerEngineSrc,
    /wallMargin\s*=\s*Math\.floor\(\(\s*3\s*\*\s*gridSize\s*\)\s*\/\s*256\s*\+\s*0\.5\)/,
    'detectInnerWallHit must tighten wallMargin to floor(3 * gridSize / 256 + 0.5) (3@256, 4@320, 5@384)'
  );
  assert.match(
    stickerEngineSrc,
    /dualX\s*\|\|\s*dualY\s*\?\s*1\.52\s*:\s*1\.42/,
    'computeExpandedNaturalStickerRoi must expand 1.52x on dual-wall hit and 1.42x on single-wall hit (v4.5.0-rc R6)'
  );
  assert.equal(
    /\?\s*1\.72\s*:\s*1\.60/.test(stickerEngineSrc),
    false,
    'computeExpandedNaturalStickerRoi must not retain legacy 1.72/1.60 R6 expansion multipliers'
  );
  assert.match(
    stickerEngineSrc,
    /stage3EffArea\s*=\s*stage3\.area\s*\*\s*scale\s*\*\s*scale[\s\S]{0,120}?stage3Aspect\s*=/,
    'renderNaturalBubbleSticker must compute stage3EffArea & stage3Aspect for R6 circuit breakers'
  );
  assert.match(
    stickerEngineSrc,
    /0\.14\s*\*\s*oldSpan/,
    'computeExpandedNaturalStickerRoi must anchor non-hit mask edge at ±0.14*oldSpan (R6)'
  );
  assert.match(
    stickerEngineSrc,
    /0\.60\s*\*\s*roiCx\s*\+\s*0\.40\s*\*\s*clamp\(/,
    'computeExpandedNaturalStickerRoi must pull dual-wall center 40% toward bubbleCenter (R6)'
  );
  assert.match(
    stickerEngineSrc,
    /wasm\.extractTightBoundsV4\s*\([\s\S]{0,600}?wasm\.extractTightBubbleBoundsClipped\s*\([\s\S]{0,6000}?wasm\.applyGuidedStickerCutoutDualClipped\s*\(/,
    'renderNaturalBubbleSticker must delegate Stage-3 (v4/v3) & Stage-4 to BubbleCoreWasm'
  );
  assert.match(
    stickerEngineSrc,
    /wasm\.buildMicroUNetInputRgbaV4\s*\([\s\S]{0,400}?wasm\.forwardV4\s*\(/,
    'renderNaturalBubbleSticker must route inChannels=5 / arch=4 models through buildMicroUNetInputRgbaV4 + forwardV4'
  );
  const manualCapsuleIdx = stickerEngineSrc.indexOf('function renderManualRoundedCapsuleSticker(');
  assert.ok(manualCapsuleIdx >= 0, 'NaturalBubbleStickerEngine.ts must define renderManualRoundedCapsuleSticker');
  const manualCapsuleBraceIdx = stickerEngineSrc.indexOf('{', manualCapsuleIdx);
  const manualCapsuleSig = stickerEngineSrc.slice(manualCapsuleIdx, manualCapsuleBraceIdx);
  const manualCapsuleBlock = extractBalancedBlockFrom(stickerEngineSrc, manualCapsuleBraceIdx);
  assert.ok(manualCapsuleBlock, 'renderManualRoundedCapsuleSticker must have balanced braces');
  assert.match(
    manualCapsuleSig,
    /\bprobNeckWall\b/,
    'renderManualRoundedCapsuleSticker must accept probNeckWall parameter'
  );
  assert.match(
    manualCapsuleBlock,
    /return\s*\{[\s\S]*?\bprobNeckWall\b[\s\S]*?\}/,
    'renderManualRoundedCapsuleSticker must preserve probNeckWall in its return payload so Worker probCache never overwrites it with null'
  );

  // Hardware/WASM SIMD admission gate in Types + QuickControl + Settings + Magnifier + SpinnerImage
  const typesCodeOnly = stripCLikeComments(fs.readFileSync(path.join(hostDir, 'BubbleDetectorTypes.ts'), 'utf8'));
  assert.match(typesCodeOnly, /MABM_ARCH_V4_ID\s*=\s*4\b/, 'BubbleDetectorTypes.ts must define MABM_ARCH_V4_ID = 4');
  assert.match(
    typesCodeOnly,
    /MABM_MAX_INPUT_SIZE\s*=\s*384\b/,
    'BubbleDetectorTypes.ts must define MABM_MAX_INPUT_SIZE = 384'
  );
  assert.match(
    typesCodeOnly,
    /export\s+function\s+computeArch4MabmParamCounts\s*\(/,
    'BubbleDetectorTypes.ts must export computeArch4MabmParamCounts'
  );
  assert.match(
    typesCodeOnly,
    /0,\s*97,\s*115,\s*109,\s*1,\s*0,\s*0,\s*0,\s*1,\s*5,\s*1,\s*96,\s*0,\s*1,\s*123,\s*3,\s*2,\s*1,\s*0,\s*10,\s*10,\s*1,\s*8,\s*0,\s*65,\s*0,\s*253,\s*15,\s*253,\s*98,\s*11/,
    'BubbleDetectorTypes.ts must embed the exact 31-byte standard wasm-feature-detect WASM SIMD128 probe'
  );
  assert.match(
    typesCodeOnly,
    /MIN_BUBBLE_DEVICE_MEMORY_GB\s*=\s*2\b/,
    'BubbleDetectorTypes.ts must require navigator.deviceMemory >= 2 when exposed'
  );
  const quickControlSrc = stripCLikeComments(fs.readFileSync(path.join(hostDir, 'ReaderBubbleQuickControl.tsx'), 'utf8'));
  assert.match(
    quickControlSrc,
    /if\s*\(\s*!isBubbleZoomHardwareSupported\s*\(\s*\)\s*\)\s*\{\s*return\s+null;\s*\}/,
    'ReaderBubbleQuickControl must return null when !isBubbleZoomHardwareSupported()'
  );
  const settingsPanelSrc = stripCLikeComments(fs.readFileSync(path.join(hostDir, 'ReaderBubbleSettings.tsx'), 'utf8'));
  assert.match(
    settingsPanelSrc,
    /isBubbleZoomHardwareSupported\s*\(\s*\)[\s\S]{0,1800}?BUBBLE_HARDWARE_UNSUPPORTED_MESSAGE/,
    'ReaderBubbleSettings must check isBubbleZoomHardwareSupported() and show Chinese unsupported notice'
  );
  assert.match(
    applyHost,
    /canUseBubbleMagnifier\s*\(\s*\)\s*&&\s*!bubbleBusForcedOff\s*&&\s*Boolean\(\s*dataBubbleEnabled/,
    'apply-host.py SpinnerImage must gate bubbleEnabled dynamically with canUseBubbleMagnifier() and bus disable override'
  );
  assert.match(
    serviceCodeOnly,
    /export\s+function\s+tripBubbleSessionCircuitBreaker[\s\S]{0,500}?freeArena\s*\(\s*\)[\s\S]{0,120}?freeModel\s*\(\s*\)[\s\S]{0,200}?mainThreadWasm\s*=\s*null[\s\S]{0,120}?setBubbleMagnifierEnabled\s*\(\s*false\s*\)/,
    'tripBubbleSessionCircuitBreaker must release mainThreadWasm and broadcast setBubbleMagnifierEnabled(false)'
  );
  const magnifierCodeOnly = stripCLikeComments(magnifierSrcForGate);
  const magnifierComponentIdx = magnifierCodeOnly.indexOf('export const ReaderBubbleMagnifier =');
  assert.ok(magnifierComponentIdx >= 0, 'ReaderBubbleMagnifier.tsx must export ReaderBubbleMagnifier component');
  const magnifierComponentBody = magnifierCodeOnly.slice(magnifierComponentIdx);
  assert.equal(
    /\bexport\s+function\s+(?:isNaturalStickerSessionVisible|resolveStage3RejectionAction|remapLastValidBubbleIndex)\b/.test(
      magnifierComponentBody
    ),
    false,
    'ReaderBubbleMagnifier component body slice must exclude helper export function definitions'
  );
  assert.match(
    magnifierComponentBody,
    /const\s+\[committedToken,\s*setCommittedToken\]\s*=\s*useState<string>\(\s*''\s*\)/,
    'ReaderBubbleMagnifier must gate first-click natural sticker visibility with session-level committedToken'
  );
  assert.match(
    magnifierComponentBody,
    /const\s+isStickerSessionCommitted\s*=\s*isNaturalStickerSessionVisible\s*\(/,
    'ReaderBubbleMagnifier component body must invoke isNaturalStickerSessionVisible() to derive isStickerSessionCommitted'
  );
  assert.match(
    magnifierComponentBody,
    /=\s*resolveStage3RejectionAction\s*\(/,
    'ReaderBubbleMagnifier component body must invoke resolveStage3RejectionAction() for Stage-3 stepping rejections'
  );
  assert.match(
    magnifierComponentBody,
    /const\s+lastValidBubbleRef\s*=\s*useRef<BubbleCandidate\s*\|\s*null>\(\s*null\s*\)/,
    'ReaderBubbleMagnifier component body must retain lastValidBubbleRef alongside lastValidIndexRef'
  );
  assert.match(
    magnifierComponentBody,
    /=\s*remapLastValidBubbleIndex\s*\(/,
    'ReaderBubbleMagnifier component body must remap lastValidIndexRef via remapLastValidBubbleIndex() on list swap'
  );
  const backdropIdx = magnifierComponentBody.indexOf('data-reader-bubble-backdrop="true"');
  assert.ok(backdropIdx >= 0, 'ReaderBubbleMagnifier must render data-reader-bubble-backdrop="true"');
  const backdropSxIdx = magnifierComponentBody.indexOf('sx={{', backdropIdx);
  const backdropSx = extractBalancedBlockFrom(magnifierComponentBody, backdropSxIdx + 4);
  assert.ok(backdropSx, 'ReaderBubbleMagnifier backdrop sx block must have balanced braces');
  assert.match(
    backdropSx,
    /opacity:\s*isStickerSessionCommitted\s*\?\s*1\s*:\s*0/,
    'ReaderBubbleMagnifier backdrop sx must bind opacity to isStickerSessionCommitted'
  );
  assert.match(
    backdropSx,
    /pointerEvents:\s*isStickerSessionCommitted\s*\?\s*'auto'\s*:\s*'none'/,
    'ReaderBubbleMagnifier backdrop sx must bind pointerEvents to isStickerSessionCommitted'
  );
  const sourceBoxIdx = magnifierComponentBody.indexOf('data-reader-bubble-source="true"');
  assert.ok(sourceBoxIdx >= 0, 'ReaderBubbleMagnifier must render data-reader-bubble-source="true"');
  const sourceBoxSxIdx = magnifierComponentBody.indexOf('sx={{', sourceBoxIdx);
  const sourceBoxSx = extractBalancedBlockFrom(magnifierComponentBody, sourceBoxSxIdx + 4);
  assert.ok(sourceBoxSx, 'ReaderBubbleMagnifier source highlight sx block must have balanced braces');
  assert.match(
    sourceBoxSx,
    /opacity:\s*isStickerSessionCommitted\s*\?/,
    'ReaderBubbleMagnifier source highlight sx must bind opacity to isStickerSessionCommitted'
  );
  const capsuleRadiusIdx = magnifierComponentBody.indexOf("borderRadius: '999px'");
  assert.ok(capsuleRadiusIdx >= 0, 'ReaderBubbleMagnifier must render natural sticker bottom capsule bar');
  const capsuleSxIdx = magnifierComponentBody.lastIndexOf('sx={{', capsuleRadiusIdx);
  assert.ok(capsuleSxIdx >= 0 && capsuleSxIdx < capsuleRadiusIdx, 'ReaderBubbleMagnifier capsule sx must wrap borderRadius: 999px');
  const capsuleSx = extractBalancedBlockFrom(magnifierComponentBody, capsuleSxIdx + 4);
  assert.ok(capsuleSx, 'ReaderBubbleMagnifier bottom capsule sx block must have balanced braces');
  assert.match(
    capsuleSx,
    /opacity:\s*isStickerSessionCommitted\s*\?\s*0\.92\s*:\s*0/,
    'ReaderBubbleMagnifier bottom capsule sx must bind opacity to isStickerSessionCommitted'
  );
  assert.match(
    capsuleSx,
    /pointerEvents:\s*isStickerSessionCommitted\s*\?\s*'auto'\s*:\s*'none'/,
    'ReaderBubbleMagnifier bottom capsule sx must bind pointerEvents to isStickerSessionCommitted'
  );
  const rejectionFnIdx = magnifierComponentBody.indexOf('const handleStage3NullRejection =');
  assert.ok(rejectionFnIdx >= 0, 'ReaderBubbleMagnifier must define handleStage3NullRejection');
  const rejectionFnBody = extractBalancedBlockFrom(
    magnifierComponentBody,
    magnifierComponentBody.indexOf('{', rejectionFnIdx)
  );
  assert.ok(rejectionFnBody, 'handleStage3NullRejection must have balanced braces');
  assert.match(
    rejectionFnBody,
    /syncLastValidAnchorToList\s*\(/,
    'handleStage3NullRejection must defensively remap lastValidIndexRef when bubbles list changed'
  );
  assert.match(
    rejectionFnBody,
    /=\s*resolveStage3RejectionAction\s*\(/,
    'handleStage3NullRejection must invoke resolveStage3RejectionAction()'
  );
  assert.equal(
    rejectionFnBody.includes('clearSingleClickCloseTimer('),
    false,
    'handleStage3NullRejection must never cancel a pending 1A 220ms single-click close timer'
  );
  assert.match(
    magnifierComponentBody,
    /=\s*resolveDisplayedNaturalStickerState\s*\(/,
    'ReaderBubbleMagnifier must anchor stepping display state via resolveDisplayedNaturalStickerState (Rev441-P1-3)'
  );
  assert.match(
    magnifierComponentBody,
    /bubbleCenterPoint\s*\(/,
    'ReaderBubbleMagnifier must reset popup.point to bubbleCenterPoint on bubble stepping (Rev441-P1-3)'
  );
  assert.match(
    magnifierSrcForGate,
    /\blocalReqSeqRef\b/,
    'ReaderBubbleMagnifier must guard async openLocalAt with localReqSeqRef (Rev-P2-5)'
  );
  // 4A long-press / right-click blank pass-through & default allowFallback: false gates
  const openLocalIdx = magnifierComponentBody.indexOf('const openLocalAt = useCallback(');
  assert.ok(openLocalIdx >= 0, 'ReaderBubbleMagnifier must define openLocalAt');
  const openLocalArrowIdx = magnifierComponentBody.indexOf('=>', openLocalIdx);
  const openLocalBlock = extractBalancedBlockFrom(
    magnifierComponentBody,
    magnifierComponentBody.indexOf('{', openLocalArrowIdx)
  );
  assert.ok(openLocalBlock, 'openLocalAt must have balanced braces');
  assert.match(
    openLocalBlock,
    /const\s+allowFallback\s*=\s*options\?\.allowFallback\s*===\s*true\s*;/,
    'openLocalAt must default allowFallback to false (4A)'
  );
  assert.match(
    openLocalBlock,
    /bubble\.score\s*<=\s*LONG_PRESS_LOCAL_CANDIDATE_MIN_SCORE/,
    'openLocalAt must reject score <= LONG_PRESS_LOCAL_CANDIDATE_MIN_SCORE when !allowFallback (4A)'
  );
  assert.equal(
    /allowFallback\s*:\s*true\b/.test(openLocalBlock),
    false,
    'openLocalAt must never hardcode allowFallback: true (4A)'
  );
  const toggleCenterIdx = magnifierComponentBody.indexOf('const toggleAtViewportCenter = useCallback(');
  assert.ok(toggleCenterIdx >= 0, 'ReaderBubbleMagnifier must define toggleAtViewportCenter');
  const toggleCenterBlock = extractBalancedBlockFrom(
    magnifierComponentBody,
    magnifierComponentBody.indexOf('{', toggleCenterIdx)
  );
  assert.ok(toggleCenterBlock, 'toggleAtViewportCenter must have balanced braces');
  assert.match(
    toggleCenterBlock,
    /openLocalAt\([\s\S]{0,80}?allowFallback:\s*true/,
    'toggleAtViewportCenter (q hotkey) must explicitly pass allowFallback: true (4A)'
  );
  assert.equal(
    (magnifierComponentBody.match(/allowFallback\s*:\s*true\b/g) || []).length,
    1,
    'ReaderBubbleMagnifier must allow allowFallback: true ONLY in toggleAtViewportCenter (4A)'
  );
  const ctxMenuIdx = magnifierComponentBody.indexOf('const handleContextMenu =');
  assert.ok(ctxMenuIdx >= 0, 'ReaderBubbleMagnifier must define handleContextMenu');
  const ctxMenuBlock = extractBalancedBlockFrom(
    magnifierComponentBody,
    magnifierComponentBody.indexOf('{', ctxMenuIdx)
  );
  assert.ok(ctxMenuBlock, 'handleContextMenu must have balanced braces');
  assert.match(
    ctxMenuBlock,
    /probeLocalBubbleCandidateSync\s*\(/,
    'handleContextMenu must synchronously probe via probeLocalBubbleCandidateSync (4A)'
  );
  const notHitPos = ctxMenuBlock.search(/if\s*\(\s*!hit\s*\)\s*return;/);
  const preventPos = ctxMenuBlock.indexOf('event.preventDefault()');
  assert.ok(
    notHitPos >= 0 && preventPos > notHitPos,
    'handleContextMenu must return on !hit before calling event.preventDefault() (4A)'
  );
  const touchEndIdx = magnifierComponentBody.indexOf('const handleTouchEnd =');
  assert.ok(touchEndIdx >= 0, 'ReaderBubbleMagnifier must define handleTouchEnd');
  const touchEndBlock = extractBalancedBlockFrom(
    magnifierComponentBody,
    magnifierComponentBody.indexOf('{', touchEndIdx)
  );
  assert.ok(touchEndBlock, 'handleTouchEnd must have balanced braces');
  assert.match(
    touchEndBlock,
    /suppressBubbleClickFor\(\s*800\s*\)[\s\S]{0,80}?suppressBubbleSwipeFor\(\s*900\s*\)/,
    'handleTouchEnd must keep both suppressBubbleClickFor and suppressBubbleSwipeFor when wasFired (4A)'
  );
  assert.match(
    magnifierSrcForGate,
    /putImageData\s*\(/,
    'ReaderBubbleMagnifier must paint Worker-transferred sticker pixels via single putImageData()'
  );
  assert.match(
    magnifierSrcForGate,
    /activeCanvas\.dataset\.readerBubbleTightRect\s*=[\s\S]{0,200}?activeCanvas\.dataset\.readerBubblePads\s*=/,
    'ReaderBubbleMagnifier must expose readonly readerBubbleTightRect and readerBubblePads dataset attributes on committed sticker canvas (FP1)'
  );
  assert.match(
    magnifierSrcForGate,
    /export\s+function\s+createHoverToZoomController\b/,
    'ReaderBubbleMagnifier must export createHoverToZoomController for hoverToZoom'
  );
  assert.match(
    magnifierSrcForGate,
    /\[data-reader-bubble-backdrop="true"\],\s*\[data-reader-bubble-popup="true"\]/,
    'hoverToZoom handleHoverLeave must ignore pointerleave targeting bubble Portal backdrop/popup'
  );

  const bridgeSrc = fs.readFileSync(path.join(hostDir, 'KomgaHostBridge.ts'), 'utf8');
  assert.match(
    bridgeSrc,
    /navigator\.sendBeacon\s*\(/,
    'KomgaHostBridge must use navigator.sendBeacon on pagehide (Pro-Test-3)'
  );
  assert.match(
    bridgeSrc,
    /\/read-progress\/beacon\?u=/,
    'KomgaHostBridge beacon URL must target /read-progress/beacon?u=<uid>'
  );
  const trySendBeaconIdx = bridgeSrc.indexOf('private trySendProgressBeacon(');
  const flushAllIdx = bridgeSrc.indexOf('public flushAllProgress(', trySendBeaconIdx);
  assert.ok(trySendBeaconIdx >= 0 && flushAllIdx > trySendBeaconIdx, 'KomgaHostBridge must define trySendProgressBeacon');
  const trySendBeaconBody = bridgeSrc.slice(trySendBeaconIdx, flushAllIdx);
  assert.match(
    trySendBeaconBody,
    /markLocalPendingProgressBeaconQueued\s*\(/,
    'trySendProgressBeacon must mark localStorage draft with beaconQueuedAt instead of deleting it immediately (Road-2 / Rev44-P1-4)'
  );
  assert.equal(
    trySendBeaconBody.includes('removeLocalPendingProgress('),
    false,
    'trySendProgressBeacon must NOT delete localStorage draft immediately when sendBeacon returns true'
  );
  assert.match(
    trySendBeaconBody,
    /clearLegacySessionPendingProgress\s*\(/,
    'trySendProgressBeacon must continue cleaning legacy sessionStorage pending progress'
  );
  assert.match(
    bridgeSrc,
    /beaconQueuedAt:\s*now/,
    'KomgaHostBridge must stamp beaconQueuedAt on queued beacon drafts'
  );
  assert.match(
    bridgeSrc,
    /X-FK115-Progress-Baseline-Updated-At/,
    'KomgaHostBridge must send X-FK115-Progress-Baseline-Updated-At when replaying stored progress with a server baseline'
  );
  assert.match(
    bridgeSrc,
    /X-FK115-Progress-Client-Updated-At/,
    'KomgaHostBridge must send X-FK115-Progress-Client-Updated-At when replaying stored progress'
  );
  assert.match(
    bridgeSrc,
    /reconcileLocalPendingProgressWithBook\s*\(/,
    'KomgaHostBridge must reconcile localStorage pending progress against server book.readProgress'
  );
  assert.match(
    bridgeSrc,
    /rp\?\.lastModified\s*\|\|\s*rp\?\.readDate/,
    'KomgaHostBridge reconciliation must parse server lastModified || readDate timestamp'
  );
  assert.match(
    bridgeSrc,
    /if\s*\(\s*this\.trySendProgressBeacon\s*\(\s*bookId\s*,\s*latest\s*\)\s*\)\s*\{[\s\S]{0,600}?superseded\.entry\.sequence\s*<\s*latest\.sequence[\s\S]{0,200}?superseded\.controller\.abort\s*\(\s*\)[\s\S]{0,200}?this\.notifyProgressDrained\s*\(\s*write\s*\)/,
    'flushAllProgress beacon handoff must clear write.inFlight, abort older superseded PATCH, and notifyProgressDrained'
  );

  const initUiSrc = fs.readFileSync(
    path.join(REPO_ROOT, 'internal/httpserver/static/ui/src/90-cover-loader-and-init.js'),
    'utf8'
  );
  assert.match(
    initUiSrc,
    /PENDING_BEACON_BADGE_GRACE_MS\s*=\s*1500/,
    '90-cover-loader-and-init.js must suppress _pendingSync badge during 1500ms beaconQueuedAt grace window'
  );
  assert.match(
    initUiSrc,
    /PENDING_SERVER_BASELINE_TOLERANCE_MS\s*=\s*1000/,
    '90-cover-loader-and-init.js must prioritize server baseline CAS comparison (+1000ms) under clock skew'
  );
  assert.match(
    initUiSrc,
    /PENDING_SERVER_NEWER_TOLERANCE_MS\s*=\s*2000/,
    '90-cover-loader-and-init.js must discard stale local pending when server timestamp > updatedAt + 2000'
  );
  assert.match(
    initUiSrc,
    /X-FK115-Progress-Baseline-Updated-At/,
    'replayPendingProgressQueue must attach X-FK115-Progress-Baseline-Updated-At when baseline exists'
  );
  assert.match(
    initUiSrc,
    /X-FK115-Progress-Client-Updated-At/,
    'replayPendingProgressQueue must attach X-FK115-Progress-Client-Updated-At header'
  );
  assert.match(
    initUiSrc,
    /function\s+mergePendingBookProgress[\s\S]{0,600}?removePendingIfUnchanged\s*\(/,
    'mergePendingBookProgress must silently clear matched or superseded pending progress from localStorage'
  );

  const invariantsLedger = fs.readFileSync(path.join(REPO_ROOT, 'docs/INVARIANTS.md'), 'utf8');
  assert.equal(
    invariantsLedger.includes('komgaBeaconBookReadProgress'),
    false,
    'docs/INVARIANTS.md must use exact handler name postKomgaBookReadProgressBeacon'
  );
  assert.match(invariantsLedger, /\bpostKomgaBookReadProgressBeacon\b/);
  assert.match(invariantsLedger, /\bNaturalBubbleStickerOverlay\b/);
  assert.match(invariantsLedger, /\bAndroidInvariantsGateTest\b/);
  assert.match(invariantsLedger, /\bEinkBookshelfLifecycleTest\b/);

  // P2-3: Slice §6.9 and §6.11 independently (up to the next `\n### ` heading) before matching
  // so no regex can accidentally bleed across sections to EOF.
  const section69 = extractMarkdownSection(invariantsLedger, '6.9');
  const section611 = extractMarkdownSection(invariantsLedger, '6.11');
  assert.equal(
    /\n###\s+/.test(section69),
    false,
    'extracted §6.9 section must terminate strictly before the next ### heading'
  );
  assert.equal(
    /\n###\s+/.test(section611),
    false,
    'extracted §6.11 section must terminate strictly before the next ### heading'
  );
  assert.equal(
    /^###\s+6\.(?:10|11)\b/m.test(section69),
    false,
    'extracted §6.9 section must not contain §6.10 or §6.11 headings'
  );
  assert.equal(
    /^###\s+6\.12\b/m.test(section611),
    false,
    'extracted §6.11 section must not contain §6.12 heading'
  );

  assert.match(
    section69,
    /bubble_core\.wasm[\s\S]*?BubbleCoreWasm\.ts[\s\S]*?isBubbleZoomHardwareSupported[\s\S]*?WASM SIMD[\s\S]*?deviceMemory/,
    'docs/INVARIANTS.md §6.9 must document single-source bubble_core.wasm, BubbleCoreWasm.ts, and WASM SIMD / deviceMemory gate'
  );
  assert.match(
    section69,
    /arch=3[\s\S]*?R8-c[\s\S]*?0\.34[\s\S]*?R6[\s\S]*?1\.42x[\s\S]*?1\.52x[\s\S]*?2\.35[\s\S]*?Rev441-P1-3/,
    'docs/INVARIANTS.md §6.9 must document dynamic arch=3, v4.5.0-rc R8-c 0.34 interior rescue, R6 1.42x/1.52x & 2.35x breakers, and Rev441-P1-3'
  );
  assert.match(
    section69,
    /isPanelWideCavityLeak[\s\S]*?analyzeBubbleContourMode[\s\S]*?RADIAL_BRISTLE[\s\S]*?bristleGate[\s\S]*?fillBoundedBubbleHolesSq[\s\S]*?0\.75[\s\S]*?outCleanedRimOrNull[\s\S]*?maxRimBase[\s\S]*?0\.65/,
    'docs/INVARIANTS.md §6.9 must document v4.5.0-rc anti-overcorrection core surgeries A-D'
  );
  assert.match(
    section69,
    /Gate-SmoothDarkOverhangVsSpikyRecall[\s\S]*?Gate-BrokenBubbleNoPanelSwallow[\s\S]*?Gate-FramelessNoForeignBarAndInteriorRescue/,
    'docs/INVARIANTS.md §6.9 must register all 3 v4.5.0-rc adversarial hard gates'
  );
  assert.match(
    section69,
    /bubbleSettings\.enabled[\s\S]*?releaseUnfilteredBitmap[\s\S]*?\.close\(\)[\s\S]*?MAX_UNFILTERED_DECODE_CACHE\s*=\s*8/,
    'docs/INVARIANTS.md §6.9 must document bubbleSettings.enabled ImageBitmap gating, releaseUnfilteredBitmap (.close()), and MAX_UNFILTERED_DECODE_CACHE = 8 (3B-P2-6)'
  );
  assert.match(
    section69,
    /physBt\s*!=\s*0[\s\S]*?physBt\s*==\s*0\s*&&\s*innerRoiBt\s*!=\s*0[\s\S]*?!silent\s*&&\s*detached\.total\s*>=\s*2\s*&&\s*text\.score\s*>=\s*0\.18/,
    'docs/INVARIANTS.md §6.9 must document R1 mixed-edge precedence (physBt != 0 vs physBt == 0 && innerRoiBt != 0)'
  );
  assert.match(
    section69,
    /computeStickerSeed[\s\S]*?0\.70\*tap\s*\+\s*0\.30\*center[\s\S]*?0\.72\/0\.28[\s\S]*?margin\s*=\s*max\(16,\s*min\(w,\s*h\)\*0\.2\)[\s\S]*?bubble\.center/,
    'docs/INVARIANTS.md §6.9 must document unified R2-hardening computeStickerSeed 4-branch contract'
  );
  assert.match(
    section69,
    /arch=4[\s\S]*?BUBBLE_MABM_MAX_INPUT_SIZE\s*=\s*384[\s\S]*?bubbleComputeCornerSafeGeodesicCh4[\s\S]*?Tiny 4-Head MHSA[\s\S]*?W8A32[\s\S]*?probNeckWall[\s\S]*?384 -> 256/,
    'docs/INVARIANTS.md §6.9 must document v4.5.0 arch=4, BUBBLE_MABM_MAX_INPUT_SIZE=384, ch4 geodesic, Tiny 4-Head MHSA, W8A32, probNeckWall, and 384->256 fallback'
  );

  assert.match(
    section611,
    /gMicroUNetCancelGen[\s\S]*?onPageChanged[\s\S]*?onDestroy[\s\S]*?onTrimMemory[\s\S]*?tripCircuitBreaker/,
    'docs/INVARIANTS.md §6.11 must document gMicroUNetCancelGen lock-before-sampling order and onPageChanged/onDestroy/onTrimMemory/tripCircuitBreaker release points (3B-P2-6)'
  );
  assert.match(
    section611,
    /3686 MiB[\s\S]*?4 GiB/,
    'docs/INVARIANTS.md §6.11 must document Android standard-edition 4 GiB (3686 MiB) RAM admission gate'
  );
  assert.match(
    section611,
    /arch=3[\s\S]*?isPanelWideCavityLeak[\s\S]*?analyzeBubbleContourMode[\s\S]*?fillBoundedBubbleHolesSq[\s\S]*?maxRimBase[\s\S]*?R6[\s\S]*?1\.42x[\s\S]*?1\.52x[\s\S]*?2\.2x[\s\S]*?2\.35x[\s\S]*?R8-a\/c[\s\S]*?0\.34[\s\S]*?Rev441-P1-4/,
    'docs/INVARIANTS.md §6.11 must document dynamic arch=3, v4.5.0-rc anti-overcorrection surgeries A-D, R6 1.42x/1.52x/2.2x/2.35x breakers, R8-a/c 0.34 interior rescue, and Rev441-P1-4'
  );
  assert.match(
    section611,
    /Gate-SmoothDarkOverhangVsSpikyRecall[\s\S]*?Gate-BrokenBubbleNoPanelSwallow[\s\S]*?Gate-FramelessNoForeignBarAndInteriorRescue/,
    'docs/INVARIANTS.md §6.11 must register all 3 v4.5.0-rc adversarial hard gates'
  );
  assert.match(
    section611,
    /arch=4[\s\S]*?BUBBLE_MABM_MAX_INPUT_SIZE\s*=\s*384[\s\S]*?Tiny 4-Head MHSA[\s\S]*?bubbleComputeCornerSafeGeodesicCh4[\s\S]*?probNeckWall[\s\S]*?W8A32[\s\S]*?384 -> 256/,
    'docs/INVARIANTS.md §6.11 must document v4.5.0 arch=4, BUBBLE_MABM_MAX_INPUT_SIZE=384, Tiny 4-Head MHSA, ch4 geodesic, probNeckWall, W8A32, and 384->256 fallback'
  );
  assert.match(
    section611,
    /bubble_micro_unet_core\.cpp[\s\S]*?#pragma clang fp contract\(off\)/,
    'docs/INVARIANTS.md §6.11 must document #pragma clang fp contract(off) in bubble_micro_unet_core.cpp'
  );
  assert.match(
    section611,
    /physBt\s*!=\s*0[\s\S]*?physBt\s*==\s*0\s*&&\s*innerRoiBt\s*!=\s*0[\s\S]*?!silent\s*&&\s*detached\.total\s*>=\s*2\s*&&\s*text\.score\s*>=\s*0\.18/,
    'docs/INVARIANTS.md §6.11 must document R1 mixed-edge precedence (physBt != 0 vs physBt == 0 && innerRoiBt != 0)'
  );
  assert.match(
    section611,
    /computeStickerSeed[\s\S]*?0\.70\*tap\s*\+\s*0\.30\*center[\s\S]*?0\.72\/0\.28[\s\S]*?margin\s*=\s*max\(16,\s*min\(w,\s*h\)\*0\.2\)[\s\S]*?bubble\.center/,
    'docs/INVARIANTS.md §6.11 must document unified R2-hardening computeStickerSeed 4-branch contract'
  );

  const progressE2E = fs.readFileSync(path.join(REPO_ROOT, 'web/reader/progress.e2e.py'), 'utf8');
  assert.equal(
    progressE2E.includes('SKIP (webkit Linux engine cancels non-beacon PATCH keepalive'),
    false,
    'web/reader/progress.e2e.py must not keep the legacy WebKit pagehide SKIP bypass (Pro-Test-3)'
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

  assert.match(applyHost, /APP_METADATA/, 'apply-host.py must register the APP_METADATA bubbleMagnifier entry');
  assert.match(
    applyHost,
    /bubbleMagnifier:\s*\{[\s\S]{0,900}?sanitizeBubbleSettings/,
    'APP_METADATA.bubbleMagnifier must sanitize converted metadata'
  );
  assert.match(
    applyHost,
    /convertSettingsToMetadata/,
    'apply-host.py must keep convertSettingsToMetadata in sync'
  );
  assert.match(
    applyHost,
    /bubbleMagnifier:\s*JSON\.stringify\(\s*settings\.bubbleMagnifier/,
    'convertSettingsToMetadata must persist bubbleMagnifier'
  );
  assert.match(applyHost, /consumeBubbleClick/, 'apply-host.py must route clicks through consumeBubbleClick');
  assert.match(
    applyHost,
    /data-reader-page-image/,
    'apply-host.py must mark page images with data-reader-page-image'
  );

  // Narrowed gate (P3-1): allow future genuinely-global reader settings to patch
  // GLOBAL_READER_SETTING_OBJECT, while guaranteeing bubbleMagnifier is never added to it.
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
  assert.match(
    applyHost,
    /bubbleMagnifier:\s*DEFAULT_BUBBLE_SETTINGS/,
    'DEFAULT_READER_SETTINGS must seed bubbleMagnifier from DEFAULT_BUBBLE_SETTINGS'
  );
  const types = fs.readFileSync(path.join(hostDir, 'BubbleDetectorTypes.ts'), 'utf8');
  assert.match(
    types,
    /DEFAULT_BUBBLE_SETTINGS[\s\S]{0,160}?enabled:\s*false/,
    'DEFAULT_BUBBLE_SETTINGS must keep the bubble magnifier disabled by default'
  );

  const swipe = fs.readFileSync(path.join(hostDir, 'ReaderSwipeGesture.ts'), 'utf8');
  assert.match(
    swipe,
    /export\s+function\s+suppressReaderSwipeFor\s*\(/,
    'ReaderSwipeGesture must expose the suppressReaderSwipeFor hook used by long-press bubbles'
  );

  const magnifier = fs.readFileSync(path.join(hostDir, 'ReaderBubbleMagnifier.tsx'), 'utf8');
  for (const key of ["'Escape'", "'ArrowLeft'", "'ArrowRight'"]) {
    assert.equal(
      magnifier.includes(key),
      true,
      `ReaderBubbleMagnifier must handle ${key} without leaking to reader hotkeys`
    );
  }
  assert.match(
    magnifier,
    /stopPropagation\s*\(/,
    'ReaderBubbleMagnifier must stop propagation for popup keyboard/click events'
  );

  assert.match(
    applyHost,
    /\.glob\(\s*["']\*\.po["']\s*\)/,
    'apply-host.py must register bubble catalog entries for every .po locale'
  );
  assert.equal(
    applyHost.includes('("Bubble", "气泡")') && applyHost.includes('("Magnify bubble", "气泡放大")'),
    true,
    'zh-Hans must translate the bubble tab and hotkey labels'
  );
  assert.equal(
    applyHost.includes('("Bubble", "氣泡")') && applyHost.includes('("Magnify bubble", "氣泡放大")'),
    true,
    'zh-Hant must translate the bubble tab and hotkey labels'
  );
  assert.equal(
    applyHost.includes('translations.get(msgid, msgid)'),
    true,
    'en.po and untranslated locales must fall back to the msgid instead of a Lingui hash'
  );
});

function stripCLikeComments(source) {
  return source
    .replace(/\/\*[\s\S]*?\*\//g, '')
    .replace(/\/\/[^\n]*/g, '');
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

function extractBalancedBlockFrom(source, openBraceIndex) {
  let depth = 0;
  for (let i = openBraceIndex; i < source.length; i += 1) {
    const ch = source[i];
    if (ch === '{') depth += 1;
    else if (ch === '}') {
      depth -= 1;
      if (depth === 0) {
        return source.slice(openBraceIndex, i + 1);
      }
    }
  }
  return null;
}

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

  const shaderMatch = /const\s+val\s+AGSL_SOURCE\s*:\s*String\s*=\s*"""([\s\S]*?)"""/.exec(src);
  assert.ok(shaderMatch, 'MangaAgslColorEffect.kt must define AGSL_SOURCE triple-quoted shader string');
  const shaderCode = stripCLikeComments(shaderMatch[1]);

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
  const openCachedSig = /suspend\s+fun\s+openCachedOnly\s*\([\s\S]*?\)\s*:\s*InputStream\?\s*=\s*withContext\s*\([^)]*\)\s*\{/.exec(
    storeSrc
  );
  assert.ok(openCachedSig, 'ReaderPageStore.kt must define openCachedOnly');
  const braceStart = openCachedSig.index + openCachedSig[0].lastIndexOf('{');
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
  const servicePath = path.join(REPO_ROOT, 'web/reader/host/BubbleDetectionService.ts');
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

  const invariantsDoc = fs.readFileSync(path.join(REPO_ROOT, 'docs/INVARIANTS.md'), 'utf8');
  assert.match(invariantsDoc, /^###\s+6\.10\s+/m, 'docs/INVARIANTS.md must define §6.10 section heading');
  assert.match(invariantsDoc, /^###\s+6\.11\s+/m, 'docs/INVARIANTS.md must define §6.11 section heading');
});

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

test('invariant: §6.12 Android dual-flavor physical isolation, minSdk 23 TLS/NDK boundaries, B&W icons, and VeraDroid refresh order', () => {
  // 1. Recursively scan all .java/.kt files under main/java and eink/java for forbidden APIs & WebView/Go leaks.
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

  // 2. GitHubApkUpdater binds flavor asset via BuildConfig.UPDATER_APK_ASSET and uses publicHttpsClient()
  const updaterPath = path.join(
    REPO_ROOT,
    'android/app/src/main/java/io/github/xjogger/fakekomga115/updater/GitHubApkUpdater.java'
  );
  const updaterCode = stripCLikeComments(fs.readFileSync(updaterPath, 'utf8'));
  assert.equal(
    updaterCode.includes('"mangaalpha-arm64.apk"'),
    false,
    'GitHubApkUpdater.java must not hardcode "mangaalpha-arm64.apk"'
  );
  assert.match(
    updaterCode,
    /\bBuildConfig\.UPDATER_APK_ASSET\b/,
    'GitHubApkUpdater.java must reference BuildConfig.UPDATER_APK_ASSET'
  );
  assert.match(
    updaterCode,
    /\bServerHttp\.publicHttpsClient\s*\(\s*\)/,
    'GitHubApkUpdater.java must route public HTTPS requests through ServerHttp.publicHttpsClient()'
  );

  // 3. NDK Application.mk & Android.mk minSdk 23 + Cortex-A9 safety + 16KB 64-bit alignment
  const appMk = fs
    .readFileSync(path.join(REPO_ROOT, 'android/app/src/main/jni/Application.mk'), 'utf8')
    .replace(/#[^\n]*/g, '');
  assert.match(appMk, /^\s*APP_PLATFORM\s*:=\s*android-23\s*$/m, 'Application.mk must lock APP_PLATFORM := android-23');
  assert.match(appMk, /^\s*APP_STL\s*:=\s*none\s*$/m, 'Application.mk must lock APP_STL := none');

  const androidMk = fs
    .readFileSync(path.join(REPO_ROOT, 'android/app/src/main/jni/Android.mk'), 'utf8')
    .replace(/#[^\n]*/g, '');
  assert.equal(
    androidMk.includes('-mcpu=cortex-a53'),
    false,
    'Android.mk must never set -mcpu=cortex-a53 (prevents ARMv7 Cortex-A9 SIGILL instructions)'
  );
  assert.match(androidMk, /16384/, 'Android.mk must retain 16384 (16KB) page alignment for 64-bit ABIs');

  // 4. All 5 e-ink legacy bitmap launcher icons exist with valid PNG signatures & exact density dimensions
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
    assert.ok(buf.length >= 26, `mipmap-${density}/ic_launcher.png is truncated`);
    assert.equal(buf.subarray(0, 8).equals(pngMagic), true, `mipmap-${density}/ic_launcher.png must have valid PNG signature`);
    assert.equal(buf.subarray(12, 16).toString('ascii'), 'IHDR', `mipmap-${density}/ic_launcher.png must start with IHDR chunk`);
    const width = buf.readUInt32BE(16);
    const height = buf.readUInt32BE(20);
    assert.equal(width, size, `mipmap-${density}/ic_launcher.png width must be ${size}, got ${width}`);
    assert.equal(height, size, `mipmap-${density}/ic_launcher.png height must be ${size}, got ${height}`);
  }

  // 5. Bundled Let's Encrypt ISRG Root X1 & X2 PEM certificates exist
  for (const pemName of ['isrg_root_x1.pem', 'isrg_root_x2.pem']) {
    const pemPath = path.join(
      REPO_ROOT,
      'android/app/src/main/resources/io/github/xjogger/fakekomga115/shell',
      pemName
    );
    assert.equal(fs.existsSync(pemPath), true, `missing bundled CA resource: ${pemName}`);
    const pem = fs.readFileSync(pemPath, 'utf8');
    assert.match(pem, /-----BEGIN CERTIFICATE-----/, `${pemName} must contain PEM header`);
    assert.match(pem, /-----END CERTIFICATE-----/, `${pemName} must contain PEM footer`);
  }

  // 6. EinkRefreshHelper registers veradroidEpdHintRefresh (0x12) strictly after onyxFrameworkRefresh and before onyxRegionRefresh
  const refreshSrc = stripCLikeComments(
    fs.readFileSync(
      path.join(REPO_ROOT, 'android/app/src/main/java/io/github/xjogger/fakekomga115/reader/ui/EinkRefreshHelper.kt'),
      'utf8'
    )
  );
  assert.match(refreshSrc, /\bVERADROID_FULL_REFRESH_HINT\s*=\s*0x12\b/, 'EinkRefreshHelper must define VERADROID_FULL_REFRESH_HINT = 0x12');
  const probesStart = refreshSrc.indexOf('fun vendorProbes(');
  assert.ok(probesStart >= 0, 'EinkRefreshHelper must define vendorProbes()');
  const probesSection = refreshSrc.slice(probesStart, probesStart + 1600);
  const idxOnyxFramework = probesSection.indexOf('onyxFrameworkRefresh(');
  const idxVeradroid = probesSection.indexOf('veradroidEpdHintRefresh(');
  const idxOnyxRegion = probesSection.indexOf('onyxRegionRefresh(');
  assert.ok(idxOnyxFramework >= 0 && idxVeradroid >= 0 && idxOnyxRegion >= 0, 'vendorProbes must register onyxFrameworkRefresh, veradroidEpdHintRefresh, and onyxRegionRefresh');
  assert.ok(
    idxOnyxFramework < idxVeradroid && idxVeradroid < idxOnyxRegion,
    'veradroidEpdHintRefresh must be registered immediately after onyxFrameworkRefresh and strictly before onyxRegionRefresh'
  );

  // 7. docs/INVARIANTS.md documents §6.12
  const invariantsDoc = fs.readFileSync(path.join(REPO_ROOT, 'docs/INVARIANTS.md'), 'utf8');
  assert.match(invariantsDoc, /^###\s+6\.12\s+/m, 'docs/INVARIANTS.md must define §6.12 section heading');
});

test('invariant: §2.7/§6.1 renderAdmin wraps tab switch in try/catch with #admin-tab-retry-btn, route() has top-level catch, and INVARIANTS.md documents §2.7', () => {
  const adminMod = fs.readFileSync(
    path.join(UI_SRC_DIR, '30-admin-libraries-sources.js'),
    'utf8'
  );
  const sigMatch = /async\s+function\s+renderAdmin\s*\(\s*\)\s*\{/.exec(adminMod);
  assert.ok(sigMatch, '30-admin-libraries-sources.js must define async function renderAdmin()');
  const braceIdx = sigMatch.index + sigMatch[0].lastIndexOf('{');
  const renderAdminBody = extractBalancedBlockFrom(adminMod, braceIdx);
  assert.ok(renderAdminBody, 'renderAdmin body must have balanced braces');

  const switchIdx = renderAdminBody.indexOf('switch (tab)');
  assert.ok(switchIdx >= 0, 'renderAdmin must contain switch (tab)');
  const tryIdx = renderAdminBody.lastIndexOf('try {', switchIdx);
  const catchIdx = renderAdminBody.indexOf('} catch (', switchIdx);
  assert.ok(
    tryIdx >= 0 && switchIdx > tryIdx && catchIdx > switchIdx,
    'renderAdmin must wrap switch (tab) inside try { ... } catch (...) { ... }'
  );
  const catchBlock = renderAdminBody.slice(catchIdx);
  assert.match(
    catchBlock,
    /AbortError/,
    'renderAdmin catch block must silently return on AbortError'
  );
  assert.match(
    catchBlock,
    /curSeq\s*!==\s*renderSeq/,
    'renderAdmin catch block must guard against stale routeSeq (curSeq !== renderSeq)'
  );
  assert.match(
    catchBlock,
    /!body\.isConnected/,
    'renderAdmin catch block must guard against detached body (!body.isConnected)'
  );
  assert.match(
    catchBlock,
    /state\.adminTab\s*!==\s*tab/,
    'renderAdmin catch block must guard against tab switches (state.adminTab !== tab)'
  );
  assert.match(
    catchBlock,
    /id="admin-tab-retry-btn"/,
    'renderAdmin catch block must render retry button #admin-tab-retry-btn'
  );
  assert.equal(
    /#[0-9a-fA-F]{3,8}\b|\brgba?\s*\(/.test(catchBlock),
    false,
    'renderAdmin catch fallback HTML must only use dual-theme CSS variables (no hardcoded #hex/rgb/rgba)'
  );

  const initMod = fs.readFileSync(
    path.join(UI_SRC_DIR, '90-cover-loader-and-init.js'),
    'utf8'
  );
  const routeSig = /async\s+function\s+route\s*\([^)]*\)\s*\{/.exec(initMod);
  assert.ok(routeSig, '90-cover-loader-and-init.js must define async function route()');
  const routeBody = extractBalancedBlockFrom(initMod, routeSig.index + routeSig[0].lastIndexOf('{'));
  assert.ok(routeBody, 'route() body must have balanced braces');
  const adminDispatchIdx = routeBody.indexOf('await renderAdmin()');
  assert.ok(adminDispatchIdx >= 0, 'route() must dispatch await renderAdmin()');
  const afterDispatch = routeBody.slice(adminDispatchIdx);
  assert.match(
    afterDispatch,
    /\}\s*catch\s*\(/,
    'route() must wrap top-level page dispatch in try / catch to prevent unhandled Promise rejections'
  );

  const invariantsDoc = fs.readFileSync(path.join(REPO_ROOT, 'docs/INVARIANTS.md'), 'utf8');
  assert.match(invariantsDoc, /^###\s+2\.7\s+/m, 'docs/INVARIANTS.md must define §2.7 section heading');
});

test('invariant: §6.9 real-manga bubble visual & conflict test scripts keep public repo zero-pollution and gitignore guards', () => {
  const gitignore = fs.readFileSync(path.join(REPO_ROOT, '.gitignore'), 'utf8');
  assert.match(gitignore, /^\.real-bubble-corpus\/$/m, '.gitignore must ignore .real-bubble-corpus/');
  assert.match(gitignore, /^real-bubble-report\*\/$/m, '.gitignore must ignore real-bubble-report*/');

  const suiteFiles = [
    'scripts/bubble-corpus-annotator.py',
    'scripts/verify-real-bubble-suite.sh',
    'scripts/verify-android-real-bubble.sh',
    'web/reader/real_bubble_visual.e2e.py',
    'web/reader/progress.e2e.py',
    'docs/INVARIANTS.md',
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
      assert.equal(
        re.test(content),
        false,
        `${rel} must not contain ${label}`
      );
    }
  }
});

test('invariant: §5.14/§6.1 v4.5.1 1A cover placeholder=1, cover-empty zero-refetch, and realtime watch / CD2 UI boundaries', () => {
  // 1. 20-detail-series.js coverThumbURL appends placeholder=1
  const seriesMod = fs.readFileSync(path.join(UI_SRC_DIR, '20-detail-series.js'), 'utf8');
  const coverThumbIdx = seriesMod.indexOf('function coverThumbURL(');
  assert.ok(coverThumbIdx >= 0, '20-detail-series.js must define coverThumbURL');
  const coverThumbBlock = extractBalancedBlockFrom(seriesMod, seriesMod.indexOf('{', coverThumbIdx));
  assert.match(coverThumbBlock, /&defer=1&placeholder=1/, 'coverThumbURL must append &defer=1&placeholder=1 (§5.14)');

  // 2. app.css defines img.cover-empty { opacity: 0; }
  const css = fs.readFileSync(path.join(REPO_ROOT, 'internal/httpserver/static/ui/app.css'), 'utf8');
  assert.match(css, /img\.cover-empty\s*\{\s*opacity:\s*0;\s*\}/, 'app.css must define img.cover-empty { opacity: 0; } (§5.14)');

  // 3. 90-cover-loader-and-init.js applyCoverFallback hides via cover-empty and NEVER strips defer to re-fetch
  const initMod = fs.readFileSync(path.join(UI_SRC_DIR, '90-cover-loader-and-init.js'), 'utf8');
  const fallbackIdx = initMod.indexOf('function applyCoverFallback(');
  assert.ok(fallbackIdx >= 0, '90-cover-loader-and-init.js must define applyCoverFallback');
  const fallbackBlock = extractBalancedBlockFrom(initMod, initMod.indexOf('{', fallbackIdx));
  assert.match(fallbackBlock, /cover-empty/, 'applyCoverFallback must apply cover-empty class (§5.14)');
  assert.equal(
    fallbackBlock.includes("delete('defer')") || fallbackBlock.includes('delete("defer")'),
    false,
    'applyCoverFallback must NOT strip defer to trigger a secondary refetch storm (§5.14)'
  );

  // 4. KomgaHostBridge.ts buildSeriesThumbnailUrl appends placeholder=1
  const bridgeSrc = fs.readFileSync(path.join(REPO_ROOT, 'web/reader/host/KomgaHostBridge.ts'), 'utf8');
  const buildThumbIdx = bridgeSrc.indexOf('private buildSeriesThumbnailUrl(');
  assert.ok(buildThumbIdx >= 0, 'KomgaHostBridge.ts must define buildSeriesThumbnailUrl');
  const buildThumbBlock = extractBalancedBlockFrom(bridgeSrc, bridgeSrc.indexOf('{', buildThumbIdx));
  assert.match(buildThumbBlock, /\?placeholder=1/, 'buildSeriesThumbnailUrl must append ?placeholder=1 when no query exists');
  assert.match(buildThumbBlock, /&placeholder=1/, 'buildSeriesThumbnailUrl must append &placeholder=1 when query exists');

  // 5. Android reader-return.js appends ?placeholder=1 (and stays ES5, already enforced by ES5 test above)
  const readerReturn = fs.readFileSync(READER_RETURN_JS, 'utf8');
  assert.match(
    readerReturn,
    /\/api\/v1\/series\/'\s*\+\s*seriesId\s*\+\s*'\/thumbnail\?placeholder=1'/,
    'android reader-return.js must request /thumbnail?placeholder=1 (§5.14)'
  );

  // 6. Realtime watch & CD2 UI: external guide URL present, zero Docker Compose generator, zero plaintext CD2 token echo
  const modules = readUIModules();
  const combined = modules.map((m) => m.content).join('\n');
  assert.match(
    combined,
    /https:\/\/malpha\.cc\/guide\/realtime-watch/,
    'SPA must link cross-machine watch-agent / CD2 guides to https://malpha.cc/guide/realtime-watch (§6.1)'
  );
  assert.match(
    combined,
    /https:\/\/malpha\.cc\/guide\/realtime-watch#clouddrive2/,
    'SPA CD2 card must link to https://malpha.cc/guide/realtime-watch#clouddrive2 (§6.1)'
  );
  assert.equal(
    /docker-compose\.ya?ml|compose\.ya?ml/i.test(combined),
    false,
    'SPA must NOT include any Docker Compose generator in admin UI (§6.1)'
  );
  const sourcesMod = fs.readFileSync(path.join(UI_SRC_DIR, '30-admin-libraries-sources.js'), 'utf8');
  assert.match(
    sourcesMod,
    /api\('\/admin\/api\/cd2-watch'\)\.catch\(/,
    'renderAdminSources must load /admin/api/cd2-watch non-blockingly with fault tolerance (§6.1)'
  );
  assert.match(
    sourcesMod,
    /renderCD2WatchCardHTML/,
    'renderAdminSources must render the collapsible CloudDrive2 card (§6.1)'
  );

  // 7. docs/INVARIANTS.md documents §5.14 and §6.1 realtime watch / CD2 boundaries
  const invariantsDoc = fs.readFileSync(path.join(REPO_ROOT, 'docs/INVARIANTS.md'), 'utf8');
  assert.match(invariantsDoc, /^###\s+5\.14\s+/m, 'docs/INVARIANTS.md must define §5.14');
  assert.match(invariantsDoc, /https:\/\/malpha\.cc\/guide\/realtime-watch/, 'docs/INVARIANTS.md must document realtime-watch guide link');
});
