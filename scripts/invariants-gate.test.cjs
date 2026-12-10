'use strict';

const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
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
    'android/app/src/main/java/io/github/xjogger/fakekomga115/ReaderService.java',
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

  const bubbleModules = [
    'BubbleDetectorTypes.ts',
    'BubbleDetectorCore.ts',
    'BubbleDetectorWorker.ts',
    'BubbleDetectionService.ts',
    'BubbleGeometry.ts',
    'BubbleInteraction.ts',
    'ReaderBubbleMagnifier.tsx',
    'ReaderBubbleSettings.tsx',
    'ReaderBubbleQuickControl.tsx',
  ];

  for (const name of bubbleModules) {
    assert.equal(
      applyHost.includes(`shutil.copy2(host_dir / "host" / "${name}"`),
      true,
      `${name} must be copied by apply-host.py step 1`
    );

    const source = fs.readFileSync(path.join(hostDir, name), 'utf8');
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

  const globalMentions = applyHost.match(/GLOBAL_READER_SETTING_OBJECT/g) || [];
  assert.equal(
    globalMentions.length,
    0,
    'bubbleMagnifier is per-series only and must not be added to GLOBAL_READER_SETTING_OBJECT'
  );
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
