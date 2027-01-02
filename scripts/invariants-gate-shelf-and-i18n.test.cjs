'use strict';

const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const os = require('node:os');
const path = require('node:path');
const vm = require('node:vm');
const {
  REPO_ROOT,
  READER_RETURN_JS,
  HOST_DIR,
  APPLY_HOST_PATH,
  UI_SRC_DIR,
  LEGACY_APP_JS,
  MAX_MODULE_LINES,
  listAppJSModules,
  readAppJSSource,
  readAppCSSSource,
  checkAppJSBundle,
  readAbsText,
  readRepoText,
  readHostText,
  readUiShardText,
  readUIModules,
  readInvariantsLedger,
  stripCLikeComments,
  stripFunctionBody,
  extractBalancedDelimited,
  extractBalancedBlockFrom,
  extractBalancedParensFrom,
  extractFunctionBlock,
  assertTokensInOrder,
  stripCommentsPreserveLines,
} = require('./helpers/invariants-gate-harness.cjs');
const {
  bootSpaHarness,
  createDeferred,
  DomDocument,
  DomEvent,
  MockHeaders,
  createStorageMock,
} = require('./lib/spa-test-harness.cjs');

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

  const readerReturn = readAbsText(READER_RETURN_JS);
  assert.match(
    readerReturn,
    /typeof\s+window\.__mangaalphaOnReaderReturn\s*===\s*['"]function['"]/,
    'android reader-return.js must detect window.__mangaalphaOnReaderReturn and yield'
  );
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
  const src = readAbsText(READER_RETURN_JS);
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
  const css = readAppCSSSource();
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

test('invariant: §5.14/§6.1 v4.5.1 1A cover placeholder=1, cover-empty zero-refetch, and realtime watch / CD2 UI boundaries', () => {
  const seriesMod = readUiShardText('20-detail-series.js');
  const coverThumbBlock = extractFunctionBlock(seriesMod, 'function coverThumbURL(', 'coverThumbURL');
  assert.match(coverThumbBlock, /&defer=1&placeholder=1/, 'coverThumbURL must append &defer=1&placeholder=1 (§5.14)');

  const css = readRepoText('internal/httpserver/static/ui/app.css');
  assert.match(css, /img\.cover-empty\s*\{\s*opacity:\s*0;\s*\}/, 'app.css must define img.cover-empty { opacity: 0; } (§5.14)');

  const initMod = readUiShardText('90-cover-loader-and-init.js');
  const fallbackBlock = extractFunctionBlock(initMod, 'function applyCoverFallback(', 'applyCoverFallback');
  assert.match(fallbackBlock, /cover-empty/, 'applyCoverFallback must apply cover-empty class (§5.14)');
  assert.equal(
    fallbackBlock.includes("delete('defer')") || fallbackBlock.includes('delete("defer")'),
    false,
    'applyCoverFallback must NOT strip defer to trigger a secondary refetch storm (§5.14)'
  );

  const pageUrlPolicySrc = readHostText('ReaderPageUrlPolicy.ts');
  const buildThumbBlock = extractFunctionBlock(pageUrlPolicySrc, 'public buildSeriesThumbnailUrl(', 'buildSeriesThumbnailUrl');
  assert.match(buildThumbBlock, /\?placeholder=1/, 'buildSeriesThumbnailUrl must append ?placeholder=1 when no query exists');
  assert.match(buildThumbBlock, /&placeholder=1/, 'buildSeriesThumbnailUrl must append &placeholder=1 when query exists');

  const readerReturn = readAbsText(READER_RETURN_JS);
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

  const sourcesMod = readUiShardText('30-admin-libraries-sources.js');
  assert.match(sourcesMod, /api\('\/admin\/api\/cd2-watch'\)\.catch\(/);
  assert.match(sourcesMod, /renderCD2WatchCardHTML/);

  const invariantsDoc = readInvariantsLedger();
  assert.match(invariantsDoc, /^###\s+5\.14\s+/m, 'docs/INVARIANTS.md must define §5.14');
});

test('invariant: §6.1/§6.2/§6.3/§6.9/§6.12 userscript hash pairing, SPA api abort guards, reader user/cache safety & e-ink/WebViewCompat boundaries', () => {
  // 1. Userscript pairing uses #fragment + history.replaceState and never reads ?key= query params.
  const userscriptCode = stripCommentsPreserveLines(
    readRepoText('internal/httpserver/static/mangaalpha-bangumi.user.js')
  );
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
  const coreUiCode = stripCommentsPreserveLines(readUiShardText('00-core.js'));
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
    const bridgeCode = stripCommentsPreserveLines(readHostText(bridgeFile));
    assert.equal(
      /(?:\|\||\?\?)\s*['"`]admin['"`]/.test(bridgeCode),
      false,
      `${bridgeFile} must never fall back to hardcoded 'admin' user ID`
    );
  }
  const workerCode = stripCommentsPreserveLines(readHostText('BubbleDetectorWorker.ts'));
  assert.equal(
    workerCode.includes('probCache.clear()'),
    true,
    'BubbleDetectorWorker.ts must clear probCache whenever a new neural model loads'
  );

  // 4. EinkBookshelfActivity must evict cover memory for reader, and WebViewCompat must keep Chrome/ UA extraction + null guard.
  const einkActCode = stripCommentsPreserveLines(
    readRepoText('android/app/src/main/java/io/github/xjogger/fakekomga115/EinkBookshelfActivity.kt')
  );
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

  const webViewCompatCode = stripCommentsPreserveLines(
    readRepoText('android/app/src/standard/java/io/github/xjogger/fakekomga115/shell/WebViewCompat.java')
  );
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
  const cssSource = readRepoText('internal/httpserver/static/ui/app.css');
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
  const feedbackJS = readUiShardText('45-admin-settings-users.js');
  const feedbackGo = readRepoText('internal/feedback/service.go');
  const releaseNotes420 = readRepoText('docs/release-notes/v4.2.0.md');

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
  const applyHostSource = readAbsText(APPLY_HOST_PATH);
  assert.equal(applyHostSource.includes('shouldUseAutoWebtoonMode: false'), false);
  assert.equal(applyHostSource.includes('MangaConstantsPatch.ts'), true);

  const mangaConstantsPatch = readHostText('patches/MangaConstantsPatch.ts');
  const viewerPatch = readHostText('patches/ReaderViewerHostPatch.tsx');
  const allBridgeSources = [
    'KomgaHostBridge.ts',
    'ReaderProgressAndStorageSync.ts',
    'ReaderPageUrlPolicy.ts',
    'KomgaGraphqlShim.ts',
  ].map((name) => readHostText(name)).join('\n');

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
  const readme = readRepoText('README.md');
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
    const src = readUiShardText(name);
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
// Genuine Runtime Behavioral Invariant Gates (SPA / reader-return / api abort)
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
  const readerReturnSource = readAbsText(READER_RETURN_JS);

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
