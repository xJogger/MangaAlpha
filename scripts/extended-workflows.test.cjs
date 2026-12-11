const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const os = require('node:os');
const path = require('node:path');
const { execFileSync, spawnSync } = require('node:child_process');

const repoRoot = path.resolve(__dirname, '..');

function readRepoFile(relPath) {
  return fs.readFileSync(path.join(repoRoot, relPath), 'utf8');
}

function assertBasicYamlStructure(relPath, content) {
  const lines = content.split(/\r?\n/);
  for (let i = 0; i < lines.length; i += 1) {
    assert.equal(
      /^\s*\t/.test(lines[i]),
      false,
      `${relPath}:${i + 1} must not use tabs for indentation`
    );
  }
  for (const key of ['name:', 'on:', 'permissions:', 'jobs:']) {
    assert.match(
      content,
      new RegExp(`^${key}`, 'm'),
      `${relPath} must define top-level ${key}`
    );
  }
}

function extractTopLevelSection(yaml, sectionName) {
  const re = new RegExp(`^${sectionName}:\\r?\\n([\\s\\S]*?)(?=^[A-Za-z0-9_-]+:|(?![\\s\\S]))`, 'm');
  const match = yaml.match(re);
  assert.ok(match, `missing top-level section ${sectionName}:`);
  return match[1];
}

function extractStepRunBlock(yaml, stepName) {
  const escaped = stepName.replace(/[.*+?^${}()|[\]\\]/g, '\\$&');
  const re = new RegExp(
    `- name:\\s*${escaped}\\r?\\n[\\s\\S]*?\\n([ ]+)run:\\s*\\|\\r?\\n([\\s\\S]*?)(?=\\n(?:[ ]{6}- |[ ]{2}[A-Za-z0-9_-]+:)|$)`
  );
  const match = yaml.match(re);
  assert.ok(match, `failed to extract run block for step "${stepName}"`);
  const indent = match[1].length + 2;
  return match[2]
    .split(/\r?\n/)
    .map(line => (line.startsWith(' '.repeat(indent)) ? line.slice(indent) : line))
    .join('\n');
}

function parseGithubOutput(text) {
  const result = {};
  for (const line of text.split(/\r?\n/)) {
    if (!line) continue;
    const eq = line.indexOf('=');
    assert.ok(eq > 0, `unexpected GITHUB_OUTPUT line: ${line}`);
    result[line.slice(0, eq)] = line.slice(eq + 1);
  }
  return result;
}

function assertReleaseTagAndDispatchTriggers(relPath, yaml, tagPattern) {
  const onSection = extractTopLevelSection(yaml, 'on');
  const escapedTag = tagPattern.replace(/[.*+?^${}()|[\]\\]/g, '\\$&');
  assert.match(
    onSection,
    new RegExp(`^\\s+push:\\r?\\n\\s+tags:\\r?\\n\\s+-\\s+["']${escapedTag}["']`, 'm'),
    `${relPath} must trigger on push tags ["${tagPattern}"]`
  );
  assert.match(onSection, /^\s+workflow_dispatch:/m, `${relPath} must keep workflow_dispatch`);
  assert.equal(
    /^\s+branches(?:-ignore)?:/m.test(onSection),
    false,
    `${relPath} must not trigger on branch pushes`
  );
  assert.equal(
    /^\s+pull_request(?:_target)?:/m.test(onSection),
    false,
    `${relPath} must not trigger on pull_request`
  );
}

function assertReleaseMinorTagAndDispatchTriggers(relPath, yaml) {
  assertReleaseTagAndDispatchTriggers(relPath, yaml, 'v*.*.0');
}

test('perf-bench.yml triggers on v*.*.0 tags and workflow_dispatch, uses resolved params, and auto-derives baseline_ref', () => {
  const perfYml = readRepoFile('.github/workflows/perf-bench.yml');
  assertBasicYamlStructure('.github/workflows/perf-bench.yml', perfYml);
  assertReleaseMinorTagAndDispatchTriggers('.github/workflows/perf-bench.yml', perfYml);

  assert.equal(/secrets\./.test(perfYml), false, 'perf-bench.yml must remain zero-secrets');
  assert.match(perfYml, /timeout-minutes:\s*90/);
  assert.match(perfYml, /fetch-depth:\s*0/);
  assert.match(perfYml, /git fetch --tags --force origin \|\| true/);
  assert.match(perfYml, /id:\s*params/);

  const onSection = extractTopLevelSection(perfYml, 'on');
  for (const inputName of ['scale', 'http_rounds', 'run_e2e', 'profiles', 'e2e_rounds', 'baseline_ref']) {
    assert.match(
      onSection,
      new RegExp(`^\\s+${inputName}:`, 'm'),
      `perf-bench.yml must preserve workflow_dispatch input ${inputName}`
    );
  }

  // Push defaults & tag regex
  assert.match(perfYml, /\^v\(0\|\[1-9\]\[0-9\]\*\)\\\.\(0\|\[1-9\]\[0-9\]\*\)\\\.0\$/);
  assert.match(perfYml, /scale="c1"/);
  assert.match(perfYml, /http_rounds="3"/);
  assert.match(perfYml, /run_e2e="true"/);
  assert.match(perfYml, /profiles="lan,wan"/);
  assert.match(perfYml, /e2e_rounds="3"/);
  assert.match(perfYml, /git tag -l 'v\[0-9\]\*\.\[0-9\]\*\.\[0-9\]\*' --sort=-v:refname/);

  // Everything after "Resolve benchmark parameters" must consume steps.params.outputs.* and never raw inputs.*
  const paramsStepStart = perfYml.indexOf('- name: Resolve benchmark parameters');
  const afterParamsStart = perfYml.indexOf('- uses: actions/setup-go@', paramsStepStart);
  assert.ok(paramsStepStart > 0 && afterParamsStart > paramsStepStart);
  const afterParamsSection = perfYml.slice(afterParamsStart);
  assert.equal(
    /\binputs\./.test(afterParamsSection),
    false,
    'steps after Resolve benchmark parameters must not read raw inputs.* directly'
  );
  assert.match(afterParamsSection, /steps\.params\.outputs\.should_run == 'true'/);
  assert.match(afterParamsSection, /steps\.params\.outputs\.run_e2e == 'true'/);
  assert.match(afterParamsSection, /steps\.params\.outputs\.baseline_ref != ''/);
  assert.match(afterParamsSection, /name:\s*perf-report-\$\{\{\s*steps\.params\.outputs\.scale\s*\}\}/);
});

test('perf-bench.yml Resolve benchmark parameters script resolves push tags, skips pre-releases/patches, and validates dispatch inputs', () => {
  const perfYml = readRepoFile('.github/workflows/perf-bench.yml');
  const script = extractStepRunBlock(perfYml, 'Resolve benchmark parameters');

  const tmpDir = fs.mkdtempSync(path.join(os.tmpdir(), 'ma-perf-params-test-'));
  try {
    const git = args =>
      execFileSync('git', args, {
        cwd: tmpDir,
        env: {
          ...process.env,
          GIT_AUTHOR_NAME: 'Test',
          GIT_AUTHOR_EMAIL: 'test@example.com',
          GIT_COMMITTER_NAME: 'Test',
          GIT_COMMITTER_EMAIL: 'test@example.com',
        },
        stdio: 'pipe',
      });
    git(['init', '-q']);
    fs.writeFileSync(path.join(tmpDir, 'README.md'), 'test\n', 'utf8');
    git(['add', 'README.md']);
    git(['commit', '-q', '-m', 'init']);

    for (const tag of ['v3.7.0', 'v3.8.0', 'v3.8.3', 'v3.8.4', 'v3.9.0-rc.1', 'v3.10.0', 'v3.10.0-beta.0']) {
      git(['tag', tag]);
    }

    const runParams = extraEnv => {
      const outputFile = path.join(tmpDir, `github-output-${Math.random().toString(36).slice(2)}`);
      fs.writeFileSync(outputFile, '', 'utf8');
      const res = spawnSync('bash', ['-c', script], {
        cwd: tmpDir,
        env: {
          PATH: process.env.PATH,
          GITHUB_OUTPUT: outputFile,
          EVENT_NAME: '',
          REF_NAME: '',
          INPUT_SCALE: '',
          INPUT_HTTP_ROUNDS: '',
          INPUT_RUN_E2E: '',
          INPUT_PROFILES: '',
          INPUT_E2E_ROUNDS: '',
          INPUT_BASELINE_REF: '',
          ...extraEnv,
        },
        encoding: 'utf8',
      });
      const outputs = parseGithubOutput(fs.readFileSync(outputFile, 'utf8'));
      return { ...res, outputs };
    };

    // 1. Push stable v3.9.0 -> full c1 + lan,wan + 3 rounds + baseline v3.8.4 (ignoring v3.10.0 and v3.9.0-rc.1)
    const v390 = runParams({ EVENT_NAME: 'push', REF_NAME: 'v3.9.0' });
    assert.equal(v390.status, 0, v390.stderr);
    assert.deepEqual(v390.outputs, {
      should_run: 'true',
      scale: 'c1',
      http_rounds: '3',
      run_e2e: 'true',
      profiles: 'lan,wan',
      e2e_rounds: '3',
      baseline_ref: 'v3.8.4',
    });

    // 2. Push stable v3.10.0 (already present in tags) -> baseline v3.8.4 (not itself, not v3.10.0-beta.0)
    const v3100 = runParams({ EVENT_NAME: 'push', REF_NAME: 'v3.10.0' });
    assert.equal(v3100.status, 0, v3100.stderr);
    assert.equal(v3100.outputs.should_run, 'true');
    assert.equal(v3100.outputs.baseline_ref, 'v3.8.4');

    // 3. Push v1.0.0 with no older stable tag -> empty baseline_ref
    const v100 = runParams({ EVENT_NAME: 'push', REF_NAME: 'v1.0.0' });
    assert.equal(v100.status, 0, v100.stderr);
    assert.equal(v100.outputs.should_run, 'true');
    assert.equal(v100.outputs.baseline_ref, '');

    // 4. Push pre-release or non-.0 patch tags -> cleanly skipped with exit 0
    for (const skippedTag of ['v3.9.0-rc.1', 'v3.9-rc.0', 'v3.8.4', 'v03.9.0']) {
      const skipped = runParams({ EVENT_NAME: 'push', REF_NAME: skippedTag });
      assert.equal(skipped.status, 0, `${skippedTag} should skip cleanly: ${skipped.stderr}`);
      assert.equal(skipped.outputs.should_run, 'false', `${skippedTag} should set should_run=false`);
      assert.equal(skipped.outputs.run_e2e, 'false');
    }

    // 4b. Direct check of resolve_prev_stable_tag on patch and minor tags
    const helperMatch = script.match(/resolve_prev_stable_tag\(\) \{[\s\S]*?\n\}/);
    assert.ok(helperMatch, 'resolve_prev_stable_tag function must exist in params step');
    const resolveTag = target =>
      execFileSync('bash', ['-c', `${helperMatch[0]}\nresolve_prev_stable_tag "$1"`, '--', target], {
        cwd: tmpDir,
        encoding: 'utf8',
      }).trim();
    assert.equal(resolveTag('v3.9.0'), 'v3.8.4');
    assert.equal(resolveTag('v3.8.4'), 'v3.8.3');
    assert.equal(resolveTag('v3.8.0'), 'v3.7.0');
    assert.equal(resolveTag('v3.7.0'), '');

    // 5. workflow_dispatch preserves explicit inputs and rejects invalid values
    const dispatchOk = runParams({
      EVENT_NAME: 'workflow_dispatch',
      REF_NAME: 'main',
      INPUT_SCALE: 'medium',
      INPUT_HTTP_ROUNDS: '2',
      INPUT_RUN_E2E: 'false',
      INPUT_PROFILES: 'lan',
      INPUT_E2E_ROUNDS: '1',
      INPUT_BASELINE_REF: 'v3.8.4',
    });
    assert.equal(dispatchOk.status, 0, dispatchOk.stderr);
    assert.deepEqual(dispatchOk.outputs, {
      should_run: 'true',
      scale: 'medium',
      http_rounds: '2',
      run_e2e: 'false',
      profiles: 'lan',
      e2e_rounds: '1',
      baseline_ref: 'v3.8.4',
    });

    const dispatchBadRounds = runParams({
      EVENT_NAME: 'workflow_dispatch',
      REF_NAME: 'main',
      INPUT_SCALE: 'smoke',
      INPUT_HTTP_ROUNDS: '0',
      INPUT_RUN_E2E: 'true',
      INPUT_PROFILES: 'lan',
      INPUT_E2E_ROUNDS: '1',
      INPUT_BASELINE_REF: '',
    });
    assert.notEqual(dispatchBadRounds.status, 0);

    const dispatchBadRef = runParams({
      EVENT_NAME: 'workflow_dispatch',
      REF_NAME: 'main',
      INPUT_SCALE: 'smoke',
      INPUT_HTTP_ROUNDS: '1',
      INPUT_RUN_E2E: 'true',
      INPUT_PROFILES: 'lan',
      INPUT_E2E_ROUNDS: '1',
      INPUT_BASELINE_REF: 'v3.8.4; rm -rf /',
    });
    assert.notEqual(dispatchBadRef.status, 0);
  } finally {
    fs.rmSync(tmpDir, { recursive: true, force: true });
  }
});

test('extended-verify.yml runs parallel G1 reader Playwright E2E (all 5 suites) and G2 Android unit/Roborazzi tests on v*.*.* tags with zero secrets', () => {
  const verifyYml = readRepoFile('.github/workflows/extended-verify.yml');
  const androidPkgYml = readRepoFile('.github/workflows/android-package.yml');

  assertBasicYamlStructure('.github/workflows/extended-verify.yml', verifyYml);
  assertReleaseTagAndDispatchTriggers('.github/workflows/extended-verify.yml', verifyYml, 'v*.*.*');

  assert.match(verifyYml, /^name:\s*Extended Verification$/m);
  assert.match(verifyYml, /^permissions:\r?\n\s+contents:\s*read$/m);
  assert.equal(/secrets\./.test(verifyYml), false, 'extended-verify.yml must not reference any secrets');
  assert.equal(
    (verifyYml.match(/\^v\(0\|\[1-9\]\[0-9\]\*\)\\\.\(0\|\[1-9\]\[0-9\]\*\)\\\.\(0\|\[1-9\]\[0-9\]\*\)\$/g) || []).length >= 2,
    true,
    'extended-verify.yml gate checks must accept all stable v*.*.* release tags'
  );

  const onSection = extractTopLevelSection(verifyYml, 'on');
  assert.match(onSection, /^\s+run_reader_e2e:/m);
  assert.match(onSection, /^\s+run_android_unit:/m);

  // Two parallel jobs with no cross-job needs
  const jobsSection = extractTopLevelSection(verifyYml, 'jobs');
  assert.match(jobsSection, /^  reader-e2e:/m);
  assert.match(jobsSection, /^  android-unit:/m);
  assert.equal(/^\s+needs:/m.test(jobsSection), false, 'reader-e2e and android-unit must run in parallel without needs');

  // G1: reader-e2e requirements (all 5 Playwright E2E suites)
  assert.match(verifyYml, /timeout-minutes:\s*25/);
  assert.match(verifyYml, /bash scripts\/build-reader\.sh/);
  assert.match(verifyYml, /CGO_ENABLED=0 go build -o \/tmp\/mangaalpha \.\/cmd\/server/);
  assert.match(verifyYml, /python3 -m playwright install --with-deps chromium/);
  for (const suite of [
    'web/reader/progress.e2e.py',
    'web/reader/series_detail.e2e.py',
    'web/reader/eink.e2e.py',
    'web/reader/swipe.e2e.py',
    'web/reader/kobo.e2e.py',
  ]) {
    assert.ok(verifyYml.includes(suite), `extended-verify.yml must run ${suite}`);
  }
  assert.match(verifyYml, /\/tmp\/reader-e2e\.log/);

  // G2: android-unit requirements aligned with android-package.yml
  assert.match(verifyYml, /timeout-minutes:\s*35/);
  const ndkVersion = androidPkgYml.match(/NDK_VERSION:\s*(\S+)/)[1];
  const gomobileVersion = androidPkgYml.match(/GOMOBILE_VERSION:\s*(\S+)/)[1];
  const setupAndroidAction = androidPkgYml.match(/(android-actions\/setup-android@[0-9a-f]{40})/)[1];

  assert.ok(verifyYml.includes(`NDK_VERSION: ${ndkVersion}`), 'android-unit must align NDK_VERSION with android-package.yml');
  assert.ok(
    verifyYml.includes(`GOMOBILE_VERSION: ${gomobileVersion}`),
    'android-unit must align GOMOBILE_VERSION with android-package.yml'
  );
  assert.ok(
    verifyYml.includes(setupAndroidAction),
    'android-unit must align pinned android-actions/setup-android commit with android-package.yml'
  );
  assert.match(verifyYml, /sdkmanager "platforms;android-35" "build-tools;35\.0\.0" "ndk;\$\{NDK_VERSION\}"/);
  assert.match(verifyYml, /gomobile bind -target=android\/arm64 -androidapi 26/);
  assert.match(verifyYml, /-o android\/app\/libs\/fk115\.aar \.\/mobile/);
  assert.match(
    verifyYml,
    /gradle -p android --no-daemon --stacktrace :app:testStandardDebugUnitTest :app:testEinkDebugUnitTest :app:lintEinkRelease/
  );
  assert.match(verifyYml, /actions\/upload-artifact@v7/);
  assert.match(verifyYml, /android\/app\/build\/outputs\/roborazzi\//);
  assert.match(verifyYml, /android\/app\/build\/test-results\/testStandardDebugUnitTest\//);
  assert.match(verifyYml, /android\/app\/build\/test-results\/testEinkDebugUnitTest\//);
  assert.match(verifyYml, /retention-days:\s*14/);
  assert.match(verifyYml, /if:\s*always\(\)/);
  assert.match(verifyYml, /GITHUB_STEP_SUMMARY/);
});

test('android-package.yml builds standard and zero-Go/Node e-ink APKs in parallel, verifies e-ink APK, signs both, and release.yml checksums both', () => {
  const pkgYml = readRepoFile('.github/workflows/android-package.yml');
  const releaseYml = readRepoFile('.github/workflows/release.yml');
  assertBasicYamlStructure('.github/workflows/android-package.yml', pkgYml);

  const jobsSection = extractTopLevelSection(pkgYml, 'jobs');
  const extractJob = jobName => {
    const re = new RegExp(`^  ${jobName}:\\r?\\n([\\s\\S]*?)(?=^  [A-Za-z0-9_-]+:|(?![\\s\\S]))`, 'm');
    const match = jobsSection.match(re);
    assert.ok(match, `android-package.yml must define job "${jobName}"`);
    return match[1];
  };

  const buildStandard = extractJob('build-standard');
  const buildEink = extractJob('build-eink');
  const signAndroid = extractJob('sign-android');

  // build-standard and build-eink run in parallel with no needs
  assert.equal(/^\s+needs:/m.test(buildStandard), false, 'build-standard must not depend on another job');
  assert.equal(/^\s+needs:/m.test(buildEink), false, 'build-eink must not depend on another job');

  // build-standard assembles standard release and uploads arm64 unsigned APK
  assert.match(buildStandard, /gradle -p android --no-daemon --stacktrace :app:assembleStandardRelease/);
  assert.match(buildStandard, /mangaalpha-arm64-unsigned\.apk/);

  // build-eink requires zero Node, zero Go, zero gomobile, zero reader-dist
  for (const forbidden of [
    'actions/setup-node',
    'actions/setup-go',
    'gomobile',
    'build-reader.sh',
    'reader-dist',
    'fk115.aar',
  ]) {
    assert.equal(
      buildEink.includes(forbidden),
      false,
      `build-eink must remain zero-Go/Node and not reference "${forbidden}"`
    );
  }
  assert.match(buildEink, /gradle -p android --no-daemon --stacktrace :app:lintEinkRelease :app:assembleEinkRelease/);
  assert.match(buildEink, /bash scripts\/verify-android-eink-apk\.sh/);
  assert.match(buildEink, /zipalign" -P 16 -f 4/);
  assert.match(buildEink, /mangaalpha-eink-unsigned\.apk/);

  // sign-android depends on both build jobs, signs & verifies both packages, and uploads both in mangaalpha-android-signed
  assert.match(signAndroid, /needs:\s*\[build-standard,\s*build-eink\]/);
  assert.match(signAndroid, /--out signed\/mangaalpha-arm64\.apk unsigned\/mangaalpha-arm64-unsigned\.apk/);
  assert.match(signAndroid, /--out signed\/mangaalpha-eink\.apk unsigned\/mangaalpha-eink-unsigned\.apk/);
  assert.match(signAndroid, /io\.github\.xjogger\.mangaalpha\s+26/);
  assert.match(signAndroid, /io\.github\.xjogger\.mangaalpha\.eink\s+23/);
  assert.match(signAndroid, /name:\s*mangaalpha-android-signed/);
  assert.match(signAndroid, /signed\/mangaalpha-arm64\.apk/);
  assert.match(signAndroid, /signed\/mangaalpha-eink\.apk/);

  // release.yml checksums both standard and e-ink APKs
  assert.match(releaseYml, /sha256sum mangaalpha_\* mangaalpha-arm64\.apk mangaalpha-eink\.apk > SHA256SUMS/);

  // verify-android-eink-apk.sh exists, is executable, and enforces all 4 hard gates
  const verifyScriptPath = path.join(repoRoot, 'scripts/verify-android-eink-apk.sh');
  assert.equal(fs.existsSync(verifyScriptPath), true, 'scripts/verify-android-eink-apk.sh must exist');
  const stat = fs.statSync(verifyScriptPath);
  assert.ok((stat.mode & 0o111) !== 0, 'scripts/verify-android-eink-apk.sh must be executable');
  const verifyScript = fs.readFileSync(verifyScriptPath, 'utf8');
  for (const token of [
    'libgojni',
    'libmangaresample.so',
    'libimagedecoder.so',
    'sdiv|udiv|vfma',
    'Landroid/webkit/',
    'Lmobile/',
    'io.github.xjogger.mangaalpha.eink',
    "sdkVersion:'23'",
  ]) {
    assert.ok(verifyScript.includes(token), `verify-android-eink-apk.sh must enforce "${token}"`);
  }
});

test('release.yml, docker.yml, and test.yml remain completely decoupled from perf-bench.yml and extended-verify.yml', () => {
  for (const relPath of [
    '.github/workflows/release.yml',
    '.github/workflows/docker.yml',
    '.github/workflows/test.yml',
  ]) {
    const content = readRepoFile(relPath);
    for (const forbidden of [
      'perf-bench.yml',
      'extended-verify.yml',
      'Performance Benchmark',
      'Extended Verification',
      'workflow_run',
    ]) {
      assert.equal(
        content.includes(forbidden),
        false,
        `${relPath} must not depend on or reference "${forbidden}"`
      );
    }
  }
});
