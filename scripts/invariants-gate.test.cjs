'use strict';

const test = require('node:test');
const assert = require('node:assert/strict');
const crypto = require('node:crypto');
const fs = require('node:fs');
const os = require('node:os');
const path = require('node:path');
const { execFileSync } = require('node:child_process');
const {
  REPO_ROOT,
  readAbsText,
  readAbsBytes,
  readRepoText,
  readRepoBytes,
  repoFileExists,
  listInvariantsGateFiles,
  extractBalancedParensFrom,
  listSourceFilesRecursive,
  stripCommentsPreserveLines,
  stripJSCommentsPreserveLines,
} = require('./helpers/invariants-gate-harness.cjs');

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

function listScriptHelperFiles() {
  return listSourceFilesRecursive(path.join(REPO_ROOT, 'scripts/helpers'), ['.cjs', '.js', '.mjs']);
}

test('invariant: WP3 tests forbid wide-span cross-line source regexes (>= 300 chars) across scripts/*.test.cjs, scripts/helpers/*.cjs and Android Kotlin/Java tests', () => {
  // Strict non-increasing ratchet ceiling for legacy split suites (sum remains 4);
  // all other scripts/*.test.cjs (including all invariants-gate*.test.cjs), ALL scripts/helpers/*.cjs,
  // and ALL Android Kotlin/Java tests must stay at 0.
  const LEGACY_WIDE_SPAN_CEILING = {
    'scripts/bubble-detector-magnifier-ui.test.cjs': 3,
    'scripts/bubble-detector-unet-v4.test.cjs': 1,
  };

  const scriptTests = fs
    .readdirSync(path.join(REPO_ROOT, 'scripts'))
    .filter((f) => f.endsWith('.test.cjs'))
    .sort()
    .map((f) => path.join(REPO_ROOT, 'scripts', f));
  const scriptHelpers = listScriptHelperFiles();
  assert.ok(scriptHelpers.length > 0, 'expected scripts/helpers/*.cjs files to scan');

  const androidTestDirs = [
    path.join(REPO_ROOT, 'android/app/src/test'),
    path.join(REPO_ROOT, 'android/app/src/testStandard'),
    path.join(REPO_ROOT, 'android/app/src/testEink'),
  ];
  const androidTests = androidTestDirs.flatMap((dir) => listSourceFilesRecursive(dir, ['.kt', '.java']));
  assert.ok(androidTests.some((f) => f.endsWith('.kt')), 'expected Android Kotlin unit tests to scan');
  assert.ok(androidTests.some((f) => f.endsWith('.java')), 'expected Android Java unit tests to scan');

  const violations = [];
  for (const absPath of [...scriptTests, ...scriptHelpers, ...androidTests]) {
    const rel = path.relative(REPO_ROOT, absPath).replace(/\\/g, '/');
    const hits = findWideSpanCrossLineRegexViolations(readAbsText(absPath));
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

  // Also ensure all scripts/invariants-gate*.test.cjs shards, scripts/helpers/*.cjs, and AndroidInvariantsGateTest.kt
  // never introduce unbounded multi-line source regexes (scanned on comment-stripped code; exempts ONLY the exact C-block-comment strip idiom).
  const gateFiles = [
    ...listInvariantsGateFiles(),
    ...scriptHelpers,
    path.join(REPO_ROOT, 'android/app/src/test/java/io/github/xjogger/fakekomga115/reader/AndroidInvariantsGateTest.kt'),
  ];
  assert.ok(
    gateFiles.length >= 16,
    `expected all invariants-gate*.test.cjs shards, scripts/helpers/*.cjs, and AndroidInvariantsGateTest.kt, got ${gateFiles.length}`
  );
  const unboundedViolations = [];
  for (const absPath of gateFiles) {
    const rel = path.relative(REPO_ROOT, absPath).replace(/\\/g, '/');
    unboundedViolations.push(...findUnboundedCrossLineRegexViolations(readAbsText(absPath), rel));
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

test('invariant: scripts/*.test.cjs and scripts/helpers/*.cjs forbid hardcoding current internal/buildinfo.Version literal', () => {
  const buildinfoSrc = readRepoText('internal/buildinfo/buildinfo.go');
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
    .sort()
    .map((name) => path.join(scriptsDir, name));
  const helperFiles = listScriptHelperFiles();
  assert.ok(testFiles.length > 0, 'scripts/ must contain .test.cjs files');
  assert.ok(helperFiles.length > 0, 'scripts/helpers/ must contain .cjs helper files');

  const violations = [];
  for (const abs of [...testFiles, ...helperFiles]) {
    const rel = path.relative(REPO_ROOT, abs).replace(/\\/g, '/');
    const src = readAbsText(abs);
    const hits = findHardcodedVersionLiterals(src, currentVersion);
    for (const hit of hits) {
      violations.push(`${rel}:${hit.line}: ${hit.text}`);
    }
  }
  assert.deepEqual(
    violations,
    [],
    `scripts/*.test.cjs and scripts/helpers/*.cjs must not hardcode current buildinfo.Version (${currentVersion}); read internal/buildinfo/buildinfo.go dynamically or use an obvious historical fixture (e.g. v1.0.0):\n${violations.join('\n')}`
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
    if (i > 0 && parts[i - 1] === 'scripts' && seg === 'helpers') {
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
    const norm = normalizeLfBuffer(readAbsBytes(absTarget));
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
      const norm = normalizeLfBuffer(readAbsBytes(path.join(repoRoot, ...pair.inRepo.split('/'))));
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
      data = JSON.parse(readAbsText(path.join(sealsDir, shardName)));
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
      const text = readAbsText(path.join(repoRoot, ...relPosix.split('/')));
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
      writeGolden('pkg/scripts/helpers/harness.cjs', Buffer.from('ignored'));
      assert.equal(passSealIsProdFileRel('scripts/helpers/gate_test_fixtures.py'), false);
      assert.equal(passSealIsProdFileRel('scripts/helpers/invariants-gate-harness.cjs'), false);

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
  assert.equal(repoFileExists('docs/AI_ARCHITECTURAL_TRADEOFFS.md'), false, 'legacy docs/AI_ARCHITECTURAL_TRADEOFFS.md must be removed');
  assert.equal(repoFileExists('docs/DECISIONS.md'), true, 'docs/DECISIONS.md must exist');

  const rawBuf = readRepoBytes('docs/DECISIONS.md');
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

  const overview = readRepoText('docs/INVARIANTS.md');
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
      fileCache.set(check.file, readRepoText(check.file));
    }
    assert.match(
      fileCache.get(check.file),
      check.goRe,
      `${check.file} declaration for ${check.name} drifted from docs/DECISIONS.md`
    );
  }
});

// ---------------------------------------------------------------------------
// Pure Frontend UI Tests Anti-Backslide Gate (Full-SPA Runtime Harness)
// ---------------------------------------------------------------------------

test('invariant: pure frontend UI tests on spa-test-harness.cjs forbid fs/slice cement backsliding', () => {
  assert.equal(repoFileExists('scripts/lib/spa-test-harness.cjs'), true, 'scripts/lib/spa-test-harness.cjs must exist');

  const PURE_FRONTEND_UI_TEST_FILES = [
    'admin-error-boundary.test.cjs',
    'epub-ui.test.cjs',
    'home-grid-upload.test.cjs',
    'kobo-dismissed-ui.test.cjs',
    'shelf-ui-collections-and-actions.test.cjs',
    'shelf-ui-grid-and-filters.test.cjs',
    'shelf-ui-navigation-and-routing.test.cjs',
    'ui-admin-feedback-center.test.cjs',
    'ui-admin-selfupdate.test.cjs',
    'ui-cover-loader-and-policy.test.cjs',
    'ui-libraries-realtime-watch.test.cjs',
    'ui-libraries-sweep-pipeline.test.cjs',
    'ui-mobile-android-bridge.test.cjs',
    'ui-mobile-bottom-tabs.test.cjs',
    'ui-mobile-tabbar-and-cover-policy.test.cjs',
    'ui-remote-mounts.test.cjs',
    'ui-scrape-batch-and-sidecar-modal.test.cjs',
    'ui-scrape-manual-search-modal.test.cjs',
    'ui-series-detail-view.test.cjs',
  ];

  // All 19/19 pure frontend UI tests (and every helper they transitively import under scripts/helpers/)
  // are permanently locked on spa-test-harness.cjs against reintroducing fs/slice source-cement in any form.
  const forbiddenCementChecks = [
    { label: 'extractSlice', re: /\bextractSlice\b/ },
    { label: 'extractAppJSSlice', re: /\bextractAppJSSlice\b/ },
    { label: 'readAppJSSource', re: /\breadAppJSSource\b/ },
    { label: 'stripShardSeamsForSlice', re: /\bstripShardSeamsForSlice\b/ },
    { label: 'ui-bundle.cjs require', re: /\bui-bundle\.cjs\b/ },
    { label: 'node:fs / fs require', re: /['"]node:fs['"]|require\(\s*['"]fs['"]\s*\)/ },
    { label: 'child_process require', re: /['"]node:child_process['"]|require\(\s*['"]child_process['"]\s*\)/ },
    { label: 'readFileSync', re: /\breadFileSync\b/ },
    { label: 'openSync', re: /\bopenSync\b/ },
    { label: 'readSync', re: /\breadSync\b/ },
    { label: 'promises.readFile', re: /\breadFile\b/ },
  ];

  const migrated = [];
  const violations = [];

  // Lock 1: Import allowlist — ONLY scripts/invariants-gate*.test.cjs may import helpers/invariants-gate-harness.cjs.
  const harnessNeedle = 'invariants-gate-harness';
  const allScriptTestsAndHelpers = [
    ...fs
      .readdirSync(path.join(REPO_ROOT, 'scripts'))
      .filter((f) => f.endsWith('.test.cjs') || f.endsWith('.test.js') || f.endsWith('.test.mjs'))
      .sort()
      .map((f) => path.join(REPO_ROOT, 'scripts', f)),
    ...listScriptHelperFiles(),
  ];
  assert.ok(
    allScriptTestsAndHelpers.length >= 40,
    `expected scripts test files and scripts/helpers files for import allowlist lock, got ${allScriptTestsAndHelpers.length}`,
  );
  for (const absPath of allScriptTestsAndHelpers) {
    const rel = path.relative(REPO_ROOT, absPath).replace(/\\/g, '/');
    const isAllowedGateShard = /^scripts\/invariants-gate(?:-[a-z0-9-]+)?\.test\.cjs$/.test(rel);
    if (isAllowedGateShard || rel === 'scripts/helpers/invariants-gate-harness.cjs') continue;
    const codeOnly = stripJSCommentsPreserveLines(readAbsText(absPath));
    if (codeOnly.includes(harnessNeedle)) {
      violations.push(`${rel}: only scripts/invariants-gate*.test.cjs may import helpers/invariants-gate-harness.cjs`);
    }
  }

  // Lock 2: Transitive zero-cement lock for every helper imported by PURE_FRONTEND_UI_TEST_FILES.
  const helpersRootAbs = path.join(REPO_ROOT, 'scripts', 'helpers');
  const helperQueue = [];
  const visitedHelperAbs = new Set();
  const enqueueHelperRequires = (fromAbsPath, codeOnly) => {
    const dir = path.dirname(fromAbsPath);
    const reqRe = /(?:require\s*\(\s*|import\s+[^'"\n]*\s+from\s+|import\s*\(\s*)['"](\.\.?\/[^'"]+)['"]/g;
    let m;
    while ((m = reqRe.exec(codeOnly)) !== null) {
      let resolved = path.resolve(dir, m[1]);
      if (!fs.existsSync(resolved)) {
        for (const ext of ['.cjs', '.js', '.mjs']) {
          if (fs.existsSync(resolved + ext)) {
            resolved += ext;
            break;
          }
        }
      }
      const relToHelpers = path.relative(helpersRootAbs, resolved);
      if (
        relToHelpers &&
        !relToHelpers.startsWith('..') &&
        !path.isAbsolute(relToHelpers) &&
        fs.existsSync(resolved) &&
        fs.statSync(resolved).isFile() &&
        !visitedHelperAbs.has(resolved)
      ) {
        visitedHelperAbs.add(resolved);
        helperQueue.push(resolved);
      }
    }
  };

  for (const name of PURE_FRONTEND_UI_TEST_FILES) {
    const absPath = path.join(REPO_ROOT, 'scripts', name);
    assert.equal(fs.existsSync(absPath), true, `expected pure frontend UI test file: scripts/${name}`);
    const raw = readAbsText(absPath);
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
    enqueueHelperRequires(absPath, codeOnly);
  }

  while (helperQueue.length > 0) {
    const helperAbs = helperQueue.shift();
    const helperRel = path.relative(REPO_ROOT, helperAbs).replace(/\\/g, '/');
    const helperCodeOnly = stripJSCommentsPreserveLines(readAbsText(helperAbs));
    enqueueHelperRequires(helperAbs, helperCodeOnly);
    for (const { label, re } of forbiddenCementChecks) {
      if (re.test(helperCodeOnly)) {
        violations.push(`${helperRel}: forbidden ${label} in helper imported by pure frontend UI runtime test`);
      }
    }
  }
  assert.ok(
    visitedHelperAbs.size >= 6,
    `expected transitive pure UI helper lock to inspect >= 6 helpers, got ${visitedHelperAbs.size}`,
  );

  assert.equal(
    migrated.length,
    PURE_FRONTEND_UI_TEST_FILES.length,
    `expected all ${PURE_FRONTEND_UI_TEST_FILES.length}/${PURE_FRONTEND_UI_TEST_FILES.length} pure frontend UI tests on spa-test-harness.cjs, got ${migrated.length}`,
  );
  assert.deepEqual(
    violations,
    [],
    `Pure frontend UI tests and their helpers must remain 100% free of fs/slice source-cement and unauthorized harness imports:\n${violations.join('\n')}`,
  );
});
