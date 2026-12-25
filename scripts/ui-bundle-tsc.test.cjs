'use strict';

const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const os = require('node:os');
const path = require('node:path');
const { spawnSync } = require('node:child_process');

const {
  ROOT_DIR,
  TSCONFIG_UI_PATH,
  UI_GLOBALS_DTS_PATH,
  discoverTscBinary,
  loadTypeScriptAPI,
  checkAppJSTypeScript,
  checkStrictES5Source,
  checkStrictES5File,
  isBlockedTscCode,
} = require('./ui-bundle.cjs');

const UI_BUNDLE_SCRIPT = path.join(__dirname, 'ui-bundle.cjs');
const detectedTscInfo = discoverTscBinary({ rootDir: ROOT_DIR, env: process.env });
const tscRequiredSkip = !detectedTscInfo && !process.env.CI
  ? 'requires bash scripts/build-reader.sh or FK115_TSC_BIN'
  : false;

function runBundleCLI(args, extraEnv = {}) {
  return spawnSync(process.execPath, [UI_BUNDLE_SCRIPT, ...args], {
    cwd: ROOT_DIR,
    env: { ...process.env, ...extraEnv },
    encoding: 'utf8',
    maxBuffer: 16 * 1024 * 1024,
  });
}

function withTempDir(prefix, fn) {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), prefix));
  try {
    return fn(dir);
  } finally {
    fs.rmSync(dir, { recursive: true, force: true });
  }
}

test('real repository passes `ui-bundle.cjs --check --require-tsc` with 0 blocked errors and strict ES5 AST', { skip: tscRequiredSkip }, () => {
  const tscInfo = discoverTscBinary();
  assert.ok(tscInfo && tscInfo.tscBin, 'expected tsc binary to be discoverable in workspace cache or env');
  assert.ok(tscInfo.typescriptEntry, 'expected typescript compiler API to be discoverable alongside tsc');

  const res = runBundleCLI(['--check', '--require-tsc']);
  assert.equal(
    res.status,
    0,
    `ui-bundle.cjs --check --require-tsc failed:\nSTDOUT:\n${res.stdout}\nSTDERR:\n${res.stderr}`,
  );
  assert.doesNotMatch(res.stdout, /internal\/httpserver\/static\/eink\/eink\.js/);
  assert.match(res.stdout, /OK \[ES5\/ts-ast\]: android\/app\/src\/main\/assets\/reader-return\.js \(0 violations\)/);
  assert.match(res.stdout, /OK \[tsc\]: 0 blocked errors/);
});

test('CLI flags: --syntax-only skips tsc, missing tsc skips cleanly without --require-tsc, fails with --require-tsc', () => {
  const syntaxOnly = runBundleCLI(['--syntax-only'], { FK115_TSC_BIN: '/nonexistent/path/to/tsc' });
  assert.equal(syntaxOnly.status, 0, `expected --syntax-only to pass: ${syntaxOnly.stderr}`);
  assert.doesNotMatch(syntaxOnly.stdout, /\[tsc\]/);

  const softSkip = runBundleCLI(['--check'], { FK115_TSC_BIN: '/nonexistent/path/to/tsc' });
  assert.equal(softSkip.status, 0, `expected --check without --require-tsc to skip missing tsc: ${softSkip.stderr}`);
  assert.match(softSkip.stdout, /\[SKIP\] tsc not found/);

  const hardFail = runBundleCLI(['--check', '--require-tsc'], { FK115_TSC_BIN: '/nonexistent/path/to/tsc' });
  assert.notEqual(hardFail.status, 0, 'expected --check --require-tsc to fail when tsc is missing');
  assert.match(hardFail.stderr, /tsc binary not found \(--require-tsc active\)/);
});

test('cross-shard tsc catches TS2304/TS2451/TS2554/TS2353/TS2349 with exact src/<module>:<line>:<col> mapping', { skip: tscRequiredSkip }, () => {
  const tscInfo = discoverTscBinary();
  assert.ok(tscInfo, 'tsc binary must be available for cross-shard regression test');

  withTempDir('ma-ui-tsc-neg-', (tmpRoot) => {
    const srcDir = path.join(tmpRoot, 'src');
    fs.mkdirSync(srcDir, { recursive: true });

    // Shard 00: opens outer IIFE and defines shared helpers
    fs.writeFileSync(
      path.join(srcDir, '00-open.js'),
      [
        '(() => {',
        "  'use strict';",
        '  const sharedToken = 42;',
        '  function greet(name, { loud = false } = {}) {',
        '    return loud ? String(name).toUpperCase() : String(name);',
        '  }',
        '  const notCallable = 123;',
      ].join('\n') + '\n',
      'utf8',
    );

    // Shard 10: injects TS2304 on line 3 and TS2554 on line 5
    fs.writeFileSync(
      path.join(srcDir, '10-mid.js'),
      [
        '  function middleCheck() {',
        '    const ok = greet("world", { loud: true });',
        '    const typo = unknownCrossShardVar + sharedToken;',
        '    void ok;',
        '    greet("a", { loud: false }, "extra-arg");',
        '    return typo;',
        '  }',
      ].join('\n') + '\n',
      'utf8',
    );

    // Shard 90: injects TS2451 (duplicate const) on line 2, TS2353 on line 3, TS2349 on line 4, closes IIFE
    fs.writeFileSync(
      path.join(srcDir, '90-close.js'),
      [
        '  // Closing shard',
        '  const sharedToken = 99;',
        '  greet("x", { unknownOpt: true });',
        '  notCallable();',
        '  middleCheck();',
        '})();',
      ].join('\n') + '\n',
      'utf8',
    );

    const report = checkAppJSTypeScript({ srcDir, tscInfo });
    assert.equal(report.skipped, false);
    const byCode = new Map();
    for (const err of report.errors) {
      if (!byCode.has(err.code)) byCode.set(err.code, []);
      byCode.get(err.code).push(err);
    }

    assert.ok(byCode.has('TS2304'), `expected TS2304 in ${JSON.stringify(report.errors)}`);
    assert.equal(byCode.get('TS2304')[0].file, 'src/10-mid.js');
    assert.equal(byCode.get('TS2304')[0].line, 3);

    assert.ok(byCode.has('TS2554'), `expected TS2554 in ${JSON.stringify(report.errors)}`);
    assert.equal(byCode.get('TS2554')[0].file, 'src/10-mid.js');
    assert.equal(byCode.get('TS2554')[0].line, 5);

    assert.ok(byCode.has('TS2451'), `expected TS2451 in ${JSON.stringify(report.errors)}`);
    assert.ok(
      byCode.get('TS2451').some((e) => e.file === 'src/90-close.js' && e.line === 2),
      `expected TS2451 mapped to src/90-close.js:2, got ${JSON.stringify(byCode.get('TS2451'))}`,
    );

    assert.ok(byCode.has('TS2353'), `expected TS2353 in ${JSON.stringify(report.errors)}`);
    assert.equal(byCode.get('TS2353')[0].file, 'src/90-close.js');
    assert.equal(byCode.get('TS2353')[0].line, 3);

    assert.ok(byCode.has('TS2349'), `expected TS2349 in ${JSON.stringify(report.errors)}`);
    assert.equal(byCode.get('TS2349')[0].file, 'src/90-close.js');
    assert.equal(byCode.get('TS2349')[0].line, 4);

    // Also verify CLI blocks (exit 1) and prints exact mapped paths on stderr
    // (even when vm.Script sees duplicate `const`, CLI delegates to tsc for shard-mapped diagnostics).
    const validES5 = path.join(tmpRoot, 'reader-return-valid.js');
    fs.writeFileSync(validES5, '(function () { var a = 1; return a; })();\n', 'utf8');
    const cli = runBundleCLI(['--check', '--require-tsc', '--src-dir', srcDir, '--es5-file', validES5]);
    assert.notEqual(cli.status, 0, 'CLI must exit non-zero on cross-shard TS errors');
    assert.match(cli.stderr, /src\/10-mid\.js:3:\d+ \[TS2304\]/);
    assert.match(cli.stderr, /src\/10-mid\.js:5:\d+ \[TS2554\]/);
    assert.match(cli.stderr, /src\/90-close\.js:2:\d+ \[TS2451\]/);
    assert.match(cli.stderr, /src\/90-close\.js:3:\d+ \[TS2353\]/);
    assert.match(cli.stderr, /src\/90-close\.js:4:\d+ \[TS2349\]/);
  });
});

test('TS2339 weak DOM property noise is exempted while host bridge globals & catch(err) pass cleanly', { skip: tscRequiredSkip }, () => {
  const tscInfo = discoverTscBinary();
  assert.ok(tscInfo, 'tsc binary must be available');
  assert.equal(isBlockedTscCode('TS2339'), false);
  assert.equal(isBlockedTscCode('TS2304'), true);
  assert.equal(isBlockedTscCode('TS1005'), true);

  withTempDir('ma-ui-tsc-dom-', (tmpRoot) => {
    const srcDir = path.join(tmpRoot, 'src');
    fs.mkdirSync(srcDir, { recursive: true });

    fs.writeFileSync(
      path.join(srcDir, '00-start.js'),
      [
        '(() => {',
        "  'use strict';",
        '  function readForm() {',
        "    const el = document.getElementById('field');",
        '    const val = el.value;',
        '    const checked = el.checked;',
        '    el.disabled = true;',
        '    if (window.MangaAlphaAndroid && window.MangaAlphaAndroid.isApp()) {',
        "      window.FK115AndroidBridge?.setSystemBarTheme?.('#0f1117', false);",
        '    }',
        '    window.__mangaalphaOnReaderReturn = (detail) => detail;',
        "    window.addEventListener('fk115-folder', (ev) => { void ev.detail; });",
        '    try {',
        '      return { val, checked };',
        '    } catch (err) {',
        '      return err.message;',
        '    }',
        '  }',
        '  readForm();',
        '})();',
      ].join('\n') + '\n',
      'utf8',
    );

    const report = checkAppJSTypeScript({
      srcDir,
      tsconfigPath: TSCONFIG_UI_PATH,
      globalsDtsPath: UI_GLOBALS_DTS_PATH,
      tscInfo,
    });
    assert.equal(report.skipped, false);
    assert.deepEqual(report.errors, [], `expected 0 blocked errors, got: ${JSON.stringify(report.errors)}`);
    assert.ok(report.exemptCount >= 3, `expected >= 3 exempted TS2339 DOM property diagnostics, got ${report.exemptCount}`);
  });
});

test('strict ES5 AST lock rejects ES6+ syntax in reader-return.js / --es5-file with exact line numbers and allows valid ES5', { skip: tscRequiredSkip }, () => {
  const tsAPI = loadTypeScriptAPI();
  assert.ok(tsAPI, 'typescript compiler API must be loadable');

  // Valid ES5 with ES6-looking tokens inside comments, strings, regexes, and ES5 getters/setters
  const validES5 = [
    '(function () {',
    "  'use strict';",
    '  // const fake = () => `template`; let x = a?.b ?? 1;',
    '  /* class NotReal { foo() {} } */',
    '  var str1 = "const x = () => 1; `template`";',
    "  var str2 = 'let y = a?.b ?? 2;';",
    '  var re = /const|let|=>/gi;',
    '  var obj = {',
    '    get value() { return 1; },',
    '    set value(v) { void v; }',
    '  };',
    '  try {',
    '    if (re.test(str1)) return obj.value + str2.length;',
    '  } catch (err) {',
    '    return 0;',
    '  }',
    '})();',
  ].join('\n') + '\n';

  const okRes = checkStrictES5Source(validES5, 'reader-return-valid.js', tsAPI);
  assert.equal(okRes.mode, 'ts-ast');
  assert.deepEqual(okRes.errors, [], `valid ES5 should produce 0 violations: ${JSON.stringify(okRes.errors)}`);

  // Inject diverse ES6+ constructs on exact known lines
  const badES5 = [
    '(function () {',
    "  'use strict';",
    '  var ok = 1;',
    '  const x = () => 1;',               // line 4: const + arrow
    '  let y = `hello ${ok}`;',           // line 5: let + template
    '  function f(a = 1, ...rest) {}',    // line 6: default param + rest param
    '  var { p } = { p: 1 };',            // line 7: destructuring binding
    '  var arr = [...[1, 2]];',           // line 8: spread
    '  var sh = { ok, m() {} };',         // line 9: shorthand property + method shorthand
    '  for (var v of arr) { void v; }',   // line 10: for..of
    '  class Box {}',                     // line 11: class
    '  var q = sh?.ok ?? 0;',             // line 12: optional chaining + nullish coalescing
    '  try { f(); } catch {}',            // line 13: optional catch binding
    '  var bin = 0b1010 + 1_000;',        // line 14: binary literal + numeric separator
    '  var uRe = /abc/u;',                // line 15: ES6 regex flag u
    '  async function g() { await 1; }',  // line 16: async + await
    '  void [x, y, p, q, Box, bin, uRe, g];',
    '})();',
  ].join('\n') + '\n';

  const badRes = checkStrictES5Source(badES5, 'reader-return-bad.js', tsAPI);
  assert.equal(badRes.mode, 'ts-ast');
  const linesHit = new Set(badRes.errors.map((e) => e.line));
  for (let expectedLine = 4; expectedLine <= 16; expectedLine += 1) {
    assert.ok(
      linesHit.has(expectedLine),
      `expected ES5 AST gate to flag line ${expectedLine}, hits=${JSON.stringify([...linesHit])}`,
    );
  }

  // Verify CLI rejects temp reader-return.js containing `const x = () => 1;` and template literal
  withTempDir('ma-reader-return-es5-', (tmpRoot) => {
    const tmpTarget = path.join(tmpRoot, 'reader-return.js');
    fs.writeFileSync(
      tmpTarget,
      [
        '(function () {',
        '  var a = 1;',
        '  const x = () => `v=${a}`;',
        '  return x();',
        '})();',
      ].join('\n') + '\n',
      'utf8',
    );
    const cli = runBundleCLI(['--check', '--require-tsc', '--es5-file', tmpTarget]);
    assert.notEqual(cli.status, 0, 'CLI must fail when ES5 target contains ES6 syntax');
    assert.match(cli.stderr, /reader-return\.js:3:\d+ \[ES5\]/);
  });
});

test('discoverTscBinary honors FK115_TSC_BIN and FK115_READER_CACHE_DIR priorities', () => {
  withTempDir('ma-tsc-disc-', (tmpRoot) => {
    const fakeRoot = path.join(tmpRoot, 'repo');
    const fakeCache = path.join(tmpRoot, 'reader-cache');
    const fakeBinDir = path.join(fakeCache, 'work-abc123', 'node_modules', '.bin');
    const fakeTsLib = path.join(fakeCache, 'work-abc123', 'node_modules', 'typescript', 'lib');
    fs.mkdirSync(fakeRoot, { recursive: true });
    fs.mkdirSync(fakeBinDir, { recursive: true });
    fs.mkdirSync(fakeTsLib, { recursive: true });

    const fakeTsc = path.join(fakeBinDir, process.platform === 'win32' ? 'tsc.cmd' : 'tsc');
    fs.writeFileSync(fakeTsc, '#!/bin/sh\nexit 0\n', { mode: 0o755 });
    fs.writeFileSync(path.join(fakeTsLib, 'typescript.js'), 'module.exports = {};\n', 'utf8');

    const viaCache = discoverTscBinary({
      rootDir: fakeRoot,
      env: { FK115_READER_CACHE_DIR: fakeCache, PATH: '' },
    });
    assert.ok(viaCache, 'expected discovery via FK115_READER_CACHE_DIR');
    assert.equal(fs.realpathSync(viaCache.tscBin), fs.realpathSync(fakeTsc));
    assert.equal(viaCache.source, 'env:FK115_READER_CACHE_DIR');
    assert.ok(viaCache.typescriptEntry && viaCache.typescriptEntry.endsWith('typescript.js'));

    const explicitTsc = path.join(tmpRoot, process.platform === 'win32' ? 'custom-tsc.cmd' : 'custom-tsc');
    fs.writeFileSync(explicitTsc, '#!/bin/sh\nexit 0\n', { mode: 0o755 });
    const viaEnv = discoverTscBinary({
      rootDir: fakeRoot,
      env: { FK115_TSC_BIN: explicitTsc, FK115_READER_CACHE_DIR: fakeCache, PATH: '' },
    });
    assert.ok(viaEnv, 'expected discovery via FK115_TSC_BIN');
    assert.equal(viaEnv.source, 'env:FK115_TSC_BIN');
    assert.equal(fs.realpathSync(viaEnv.tscBin), fs.realpathSync(explicitTsc));
  });
});
