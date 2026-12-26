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

test('perf-bench.yml triggers on v*.*.* tags and workflow_dispatch, uses content-driven params, and auto-derives published baseline_ref', () => {
  const perfYml = readRepoFile('.github/workflows/perf-bench.yml');
  assertBasicYamlStructure('.github/workflows/perf-bench.yml', perfYml);
  assertReleaseTagAndDispatchTriggers('.github/workflows/perf-bench.yml', perfYml, 'v*.*.*');

  assert.equal(/secrets\./.test(perfYml), false, 'perf-bench.yml must remain zero-secrets');
  assert.equal(/^\s+schedule:|^\s+-\s+cron:/m.test(perfYml), false, 'perf-bench.yml must not define schedule/cron triggers');
  assert.match(perfYml, /timeout-minutes:\s*90/);
  assert.match(perfYml, /fetch-depth:\s*0/);
  assert.match(perfYml, /git fetch --tags --force origin \|\| true/);
  assert.match(perfYml, /id:\s*params/);
  assert.match(perfYml, /GITHUB_TOKEN:\s*\$\{\{\s*github\.token\s*\}\}/);

  const onSection = extractTopLevelSection(perfYml, 'on');
  for (const inputName of ['scale', 'http_rounds', 'run_e2e', 'profiles', 'e2e_rounds', 'baseline_ref']) {
    assert.match(
      onSection,
      new RegExp(`^\\s+${inputName}:`, 'm'),
      `perf-bench.yml must preserve workflow_dispatch input ${inputName}`
    );
  }

  // Push defaults, stable semver regex, published release resolver, and NUL-delimited content diff
  assert.match(perfYml, /\^v\(0\|\[1-9\]\[0-9\]\*\)\\\.\(0\|\[1-9\]\[0-9\]\*\)\\\.\(0\|\[1-9\]\[0-9\]\*\)\$/);
  assert.match(perfYml, /resolve_prev_published_tag\(\)/);
  assert.match(perfYml, /has_perf_relevant_changes\(\)/);
  assert.match(perfYml, /core\.quotePath=false/);
  assert.match(perfYml, /--no-renames/);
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
  assert.match(afterParamsSection, /--timing-regression-policy warn/);
  assert.match(afterParamsSection, /PYTHONUNBUFFERED=1 python3 scripts\/perf\/perf_bench\.py/);
  assert.match(afterParamsSection, /name:\s*perf-report-\$\{\{\s*steps\.params\.outputs\.scale\s*\}\}/);
});

test('perf-bench.yml Resolve benchmark parameters script gates .0/.Z tags by changed files, backtracks draft releases, skips prereleases, and validates dispatch inputs', () => {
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

    const commitFiles = (relPaths, msg, tag) => {
      for (const rel of relPaths) {
        const full = path.join(tmpDir, rel);
        fs.mkdirSync(path.dirname(full), { recursive: true });
        fs.writeFileSync(full, `${msg}\n${Math.random()}\n`, 'utf8');
        git(['add', rel]);
      }
      git(['commit', '-q', '-m', msg]);
      if (tag) {
        git(['tag', tag]);
      }
    };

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
          GITHUB_TOKEN: '',
          GITHUB_REPOSITORY: '',
          GITHUB_API_URL: '',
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

    // Base tag v3.7.0 (first release: no older stable tag -> should_run=true, baseline_ref='')
    commitFiles(['README.md'], 'init v3.7.0', 'v3.7.0');
    const firstTag = runParams({ EVENT_NAME: 'push', REF_NAME: 'v3.7.0' });
    assert.equal(firstTag.status, 0, firstTag.stderr);
    assert.deepEqual(firstTag.outputs, {
      should_run: 'true',
      scale: 'c1',
      http_rounds: '3',
      run_e2e: 'true',
      profiles: 'lan,wan',
      e2e_rounds: '3',
      baseline_ref: '',
    });

    // Group 1a: .0 minor tag touching internal/ -> should_run=true (scale=c1, baseline=v3.7.0)
    commitFiles(['internal/database/catalog.go'], 'v3.8.0 backend change', 'v3.8.0');
    const minorBackend = runParams({ EVENT_NAME: 'push', REF_NAME: 'v3.8.0' });
    assert.equal(minorBackend.status, 0, minorBackend.stderr);
    assert.deepEqual(minorBackend.outputs, {
      should_run: 'true',
      scale: 'c1',
      http_rounds: '3',
      run_e2e: 'true',
      profiles: 'lan,wan',
      e2e_rounds: '3',
      baseline_ref: 'v3.7.0',
    });

    // Group 1b: .Z patch tag touching web/reader/ -> should_run=true (scale=c1, baseline=v3.8.0)
    commitFiles(['web/reader/host/KomgaHostBridge.ts'], 'v3.8.1 reader change', 'v3.8.1');
    const patchReader = runParams({ EVENT_NAME: 'push', REF_NAME: 'v3.8.1' });
    assert.equal(patchReader.status, 0, patchReader.stderr);
    assert.deepEqual(patchReader.outputs, {
      should_run: 'true',
      scale: 'c1',
      http_rounds: '3',
      run_e2e: 'true',
      profiles: 'lan,wan',
      e2e_rounds: '3',
      baseline_ref: 'v3.8.0',
    });

    // Group 2a: .Z patch tag touching only docs/, android/, buildinfo, test helpers, e2e scripts, and markdown -> should_run=false
    commitFiles(
      [
        'docs/guide.md',
        'android/app/src/main/java/Main.java',
        'internal/buildinfo/buildinfo.go',
        'internal/testutil/helper.go',
        'internal/testsqlplan/analyzer.go',
        'internal/httpserver/komga_test.go',
        'internal/httpserver/AGENTS.md',
        'web/reader/host/Bridge.test.ts',
        'web/reader/tests/fixture.ts',
        'web/reader/bubble.e2e.py',
        'web/reader/nested/swipe.e2e.py',
        'web/reader/e2e_harness.py',
        'scripts/perf/README.md',
        'scripts/perf/test_perf_bench.py',
      ],
      'v3.8.2 non-perf only',
      'v3.8.2'
    );
    const patchSkip = runParams({ EVENT_NAME: 'push', REF_NAME: 'v3.8.2' });
    assert.equal(patchSkip.status, 0, patchSkip.stderr);
    assert.equal(patchSkip.outputs.should_run, 'false');
    assert.equal(patchSkip.outputs.run_e2e, 'false');
    assert.equal(patchSkip.outputs.baseline_ref, 'v3.8.1');

    // Group 2b: .0 minor tag touching only docs/, android/, and internal/buildinfo/buildinfo.go -> should_run=false
    commitFiles(
      ['docs/changelog.md', 'android/app/build.gradle.kts', 'internal/buildinfo/buildinfo.go'],
      'v3.9.0 docs-android-buildinfo only',
      'v3.9.0'
    );
    const minorSkip = runParams({ EVENT_NAME: 'push', REF_NAME: 'v3.9.0' });
    assert.equal(minorSkip.status, 0, minorSkip.stderr);
    assert.equal(minorSkip.outputs.should_run, 'false');
    assert.equal(minorSkip.outputs.run_e2e, 'false');
    assert.equal(minorSkip.outputs.baseline_ref, 'v3.8.2');

    // Group 1c: .0 minor tag touching web/reader/ (non-test) -> should_run=true
    commitFiles(['web/reader/apply-host.py'], 'v3.10.0 reader host change', 'v3.10.0');
    const minorReader = runParams({ EVENT_NAME: 'push', REF_NAME: 'v3.10.0' });
    assert.equal(minorReader.status, 0, minorReader.stderr);
    assert.equal(minorReader.outputs.should_run, 'true');
    assert.equal(minorReader.outputs.scale, 'c1');
    assert.equal(minorReader.outputs.baseline_ref, 'v3.9.0');

    // Group 3: Draft / unpublished previous tag backtracking via MA_GITHUB_RELEASES_JSON & MA_GITHUB_RELEASES_FILE.
    // v3.10.1 modifies internal/httpserver/komga.go (but stays draft/unpublished);
    // v3.10.2 modifies only docs/ + internal/buildinfo/buildinfo.go.
    // Without release API, git tag diff v3.10.1..HEAD would skip; with published releases JSON,
    // baseline backtracks to v3.10.0 and detects internal/httpserver/komga.go -> should_run=true!
    commitFiles(['internal/httpserver/komga.go'], 'v3.10.1 backend change in draft', 'v3.10.1');
    commitFiles(['docs/notes.md', 'internal/buildinfo/buildinfo.go'], 'v3.10.2 docs and version bump', 'v3.10.2');
    git(['tag', 'v3.10.2-rc.1']);
    git(['tag', 'v3.11.0']);

    const withoutMock = runParams({ EVENT_NAME: 'push', REF_NAME: 'v3.10.2' });
    assert.equal(withoutMock.status, 0, withoutMock.stderr);
    assert.equal(withoutMock.outputs.baseline_ref, 'v3.10.1');
    assert.equal(withoutMock.outputs.should_run, 'false');

    const releasesJson = JSON.stringify([
      { tag_name: 'v3.11.0', draft: false, prerelease: false },
      { tag_name: 'v3.10.2-rc.1', draft: false, prerelease: true },
      { tag_name: 'v3.10.1', draft: true, prerelease: false },
      { tag_name: 'v3.10.0', draft: false, prerelease: false },
      { tag_name: 'v3.9.0', draft: false, prerelease: false },
    ]);
    const withMockJson = runParams({
      EVENT_NAME: 'push',
      REF_NAME: 'v3.10.2',
      MA_GITHUB_RELEASES_JSON: releasesJson,
    });
    assert.equal(withMockJson.status, 0, withMockJson.stderr);
    assert.deepEqual(withMockJson.outputs, {
      should_run: 'true',
      scale: 'c1',
      http_rounds: '3',
      run_e2e: 'true',
      profiles: 'lan,wan',
      e2e_rounds: '3',
      baseline_ref: 'v3.10.0',
    });

    const releasesFile = path.join(tmpDir, 'releases.json');
    fs.writeFileSync(releasesFile, releasesJson, 'utf8');
    const withMockFile = runParams({
      EVENT_NAME: 'push',
      REF_NAME: 'v3.10.2',
      MA_GITHUB_RELEASES_FILE: releasesFile,
    });
    assert.equal(withMockFile.status, 0, withMockFile.stderr);
    assert.equal(withMockFile.outputs.should_run, 'true');
    assert.equal(withMockFile.outputs.baseline_ref, 'v3.10.0');

    // Invalid JSON payload gracefully falls back to resolve_prev_stable_tag
    const withCorruptJson = runParams({
      EVENT_NAME: 'push',
      REF_NAME: 'v3.10.2',
      MA_GITHUB_RELEASES_JSON: '{not-a-list}',
    });
    assert.equal(withCorruptJson.status, 0, withCorruptJson.stderr);
    assert.equal(withCorruptJson.outputs.baseline_ref, 'v3.10.1');
    assert.equal(withCorruptJson.outputs.should_run, 'false');

    // Group 4: Pre-release and illegal leading-zero tags -> cleanly skipped with exit 0
    for (const skippedTag of ['v3.9.0-rc.1', 'v3.9-rc.0', 'v3.10.2-rc.1', 'v03.9.0', 'v3.09.0', 'v3.9.00']) {
      const skipped = runParams({ EVENT_NAME: 'push', REF_NAME: skippedTag });
      assert.equal(skipped.status, 0, `${skippedTag} should skip cleanly: ${skipped.stderr}`);
      assert.equal(skipped.outputs.should_run, 'false', `${skippedTag} should set should_run=false`);
      assert.equal(skipped.outputs.run_e2e, 'false');
    }

    // Direct check of resolve_prev_stable_tag on minor and patch tags
    const helperMatch = script.match(/resolve_prev_stable_tag\(\) \{[\s\S]*?\n\}/);
    assert.ok(helperMatch, 'resolve_prev_stable_tag function must exist in params step');
    const resolveTag = target =>
      execFileSync('bash', ['-c', `${helperMatch[0]}\nresolve_prev_stable_tag "$1"`, '--', target], {
        cwd: tmpDir,
        encoding: 'utf8',
      }).trim();
    assert.equal(resolveTag('v3.10.2'), 'v3.10.1');
    assert.equal(resolveTag('v3.10.0'), 'v3.9.0');
    assert.equal(resolveTag('v3.8.0'), 'v3.7.0');
    assert.equal(resolveTag('v3.7.0'), '');

    // Group 4b: non-test scripts/perf/perf_bench.py change MUST still trigger should_run=true
    commitFiles(['scripts/perf/perf_bench.py'], 'v3.11.1 perf bench runner change', 'v3.11.1');
    const perfRunnerChanged = runParams({ EVENT_NAME: 'push', REF_NAME: 'v3.11.1' });
    assert.equal(perfRunnerChanged.status, 0, perfRunnerChanged.stderr);
    assert.equal(perfRunnerChanged.outputs.should_run, 'true');
    assert.equal(perfRunnerChanged.outputs.baseline_ref, 'v3.11.0');

    // 5. workflow_dispatch preserves explicit inputs and rejects invalid values
    const dispatchOk = runParams({
      EVENT_NAME: 'workflow_dispatch',
      REF_NAME: 'main',
      INPUT_SCALE: 'medium',
      INPUT_HTTP_ROUNDS: '2',
      INPUT_RUN_E2E: 'false',
      INPUT_PROFILES: 'lan',
      INPUT_E2E_ROUNDS: '1',
      INPUT_BASELINE_REF: 'v3.8.1',
    });
    assert.equal(dispatchOk.status, 0, dispatchOk.stderr);
    assert.deepEqual(dispatchOk.outputs, {
      should_run: 'true',
      scale: 'medium',
      http_rounds: '2',
      run_e2e: 'false',
      profiles: 'lan',
      e2e_rounds: '1',
      baseline_ref: 'v3.8.1',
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
      INPUT_BASELINE_REF: 'v3.8.1; rm -rf /',
    });
    assert.notEqual(dispatchBadRef.status, 0);
  } finally {
    fs.rmSync(tmpDir, { recursive: true, force: true });
  }
});

test('extended-verify.yml uses concurrency, smart path filtering, 3-browser Playwright matrix, and aligned Android unit tests with zero secrets', () => {
  const verifyYml = readRepoFile('.github/workflows/extended-verify.yml');
  const androidPkgYml = readRepoFile('.github/workflows/android-package.yml');

  assertBasicYamlStructure('.github/workflows/extended-verify.yml', verifyYml);

  assert.match(verifyYml, /^name:\s*Extended Verification$/m);
  assert.match(verifyYml, /^permissions:\r?\n\s+contents:\s*read$/m);
  assert.equal(/secrets\./.test(verifyYml), false, 'extended-verify.yml must not reference any secrets');

  // Triggers: push (main, chore/test-arch-*, v*.*.* tags), pull_request, workflow_dispatch
  const onSection = extractTopLevelSection(verifyYml, 'on');
  assert.match(onSection, /^\s+push:/m);
  assert.match(onSection, /^\s+branches:\r?\n[\s\S]*?- ["']main["']/m);
  assert.match(onSection, /^\s+branches:\r?\n[\s\S]*?- ["']chore\/test-arch-\*["']/m);
  assert.match(onSection, /^\s+tags:\r?\n\s+- ["']v\*\.\*\.\*["']/m);
  assert.match(onSection, /^\s+pull_request:/m);
  assert.match(onSection, /^\s+workflow_dispatch:/m);
  assert.match(onSection, /^\s+run_reader_e2e:/m);
  assert.match(onSection, /^\s+run_android_unit:/m);
  assert.match(onSection, /^\s+run_windows_unit:/m);

  // Concurrency group protects main and release tags from cancellation
  const concurrencySection = extractTopLevelSection(verifyYml, 'concurrency');
  assert.match(concurrencySection, /cancel-in-progress:\s*\$\{\{\s*github\.ref != 'refs\/heads\/main' && !startsWith\(github\.ref, 'refs\/tags\/v'\)\s*\}\}/);

  // Jobs topology: changes -> parallel (reader-e2e matrix, android-unit, windows-unit-smoke)
  const jobsSection = extractTopLevelSection(verifyYml, 'jobs');
  const extractJob = jobName => {
    const re = new RegExp(`^  ${jobName}:\\r?\\n([\\s\\S]*?)(?=^  [A-Za-z0-9_-]+:|(?![\\s\\S]))`, 'm');
    const match = jobsSection.match(re);
    assert.ok(match, `extended-verify.yml must define job "${jobName}"`);
    return match[1];
  };

  const changesJob = extractJob('changes');
  const readerJob = extractJob('reader-e2e');
  const androidJob = extractJob('android-unit');
  const windowsJob = extractJob('windows-unit-smoke');

  assert.match(changesJob, /fetch-depth:\s*0/);
  assert.match(changesJob, /should_run_reader:/);
  assert.match(changesJob, /should_run_android:/);
  assert.match(changesJob, /should_run_windows:/);
  assert.match(changesJob, /\^v\(0\|\[1-9\]\[0-9\]\*\)\\\.\(0\|\[1-9\]\[0-9\]\*\)\\\.\(0\|\[1-9\]\[0-9\]\*\)\$/);

  assert.match(readerJob, /^\s+needs:\s*\[changes\]/m);
  assert.match(readerJob, /if:\s*needs\.changes\.outputs\.should_run_reader == 'true'/);
  assert.match(androidJob, /^\s+needs:\s*\[changes\]/m);
  assert.match(androidJob, /if:\s*needs\.changes\.outputs\.should_run_android == 'true'/);
  assert.match(windowsJob, /^\s+name:\s*Windows Native Go Unit Smoke$/m);
  assert.match(windowsJob, /^\s+needs:\s*(?:\[changes\]|changes)\s*$/m);
  assert.match(windowsJob, /if:\s*needs\.changes\.outputs\.should_run_windows == 'true'/);
  assert.match(windowsJob, /^\s+runs-on:\s*windows-latest$/m);
  assert.match(windowsJob, /^\s+timeout-minutes:\s*10$/m);
  assert.match(windowsJob, /actions\/checkout@[0-9a-f]{40}\s+#\s*v5\b/);
  assert.match(windowsJob, /actions\/setup-go@[0-9a-f]{40}\s+#\s*v6\b/);
  assert.match(windowsJob, /go-version-file:\s*go\.mod/);
  assert.match(windowsJob, /cache:\s*true/);
  assert.match(windowsJob, /shell:\s*pwsh/);
  assert.match(windowsJob, /\$env:CGO_ENABLED\s*=\s*"0"/);
  assert.ok(
    windowsJob.includes(
      'go test -count=1 -timeout 6m ./internal/localfs ./internal/database ./internal/archive ./internal/updater ./internal/fswatch'
    ),
    'windows-unit-smoke must run the 5 targeted Go packages with -count=1 -timeout 6m'
  );

  // G1: reader-e2e 3-browser matrix requirements (all 4 cloud Playwright E2E suites)
  assert.match(readerJob, /timeout-minutes:\s*25/);
  assert.match(readerJob, /fail-fast:\s*false/);
  for (const browser of ['chromium', 'webkit', 'firefox']) {
    assert.match(readerJob, new RegExp(`^\\s+- ${browser}$`, 'm'), `reader-e2e matrix must include ${browser}`);
  }
  assert.match(readerJob, /bash scripts\/build-reader\.sh/);
  assert.match(readerJob, /CGO_ENABLED=0 go build -o \/tmp\/mangaalpha \.\/cmd\/server/);
  assert.match(readerJob, /python3 -m playwright install --with-deps "\$\{BROWSER_NAME\}"/);
  assert.match(readerJob, /FK115_E2E_BROWSER:\s*\$\{\{\s*matrix\.browser\s*\}\}/);
  assert.match(readerJob, /name:\s*reader-e2e-log-\$\{\{\s*matrix\.browser\s*\}\}/);
  for (const suite of [
    'web/reader/progress.e2e.py',
    'web/reader/series_detail.e2e.py',
    'web/reader/swipe.e2e.py',
    'web/reader/kobo.e2e.py',
  ]) {
    assert.ok(readerJob.includes(suite), `extended-verify.yml must run ${suite}`);
    const suiteSrc = readRepoFile(suite);
    assert.equal(
      /playwright\.chromium\.launch/.test(suiteSrc),
      false,
      `${suite} must use launch_e2e_browser instead of hardcoded playwright.chromium.launch`
    );
    assert.ok(
      suiteSrc.includes('launch_e2e_browser'),
      `${suite} must support FK115_E2E_BROWSER via launch_e2e_browser`
    );
  }
  assert.match(readerJob, /\/tmp\/reader-e2e\.log/);

  // G2: android-unit requirements aligned with android-package.yml
  assert.match(androidJob, /timeout-minutes:\s*45/);
  const ndkVersion = androidPkgYml.match(/NDK_VERSION:\s*(\S+)/)[1];
  const gomobileVersion = androidPkgYml.match(/GOMOBILE_VERSION:\s*(\S+)/)[1];
  const setupAndroidAction = androidPkgYml.match(/(android-actions\/setup-android@[0-9a-f]{40})/)[1];

  assert.ok(androidJob.includes(`NDK_VERSION: ${ndkVersion}`), 'android-unit must align NDK_VERSION with android-package.yml');
  assert.ok(
    androidJob.includes(`GOMOBILE_VERSION: ${gomobileVersion}`),
    'android-unit must align GOMOBILE_VERSION with android-package.yml'
  );
  assert.ok(
    androidJob.includes(setupAndroidAction),
    'android-unit must align pinned android-actions/setup-android commit with android-package.yml'
  );
  assert.match(androidJob, /sdkmanager "platforms;android-35" "build-tools;35\.0\.0" "ndk;\$\{NDK_VERSION\}"/);
  assert.match(androidJob, /gomobile bind -target=android\/arm64 -androidapi 26/);
  assert.match(androidJob, /-o android\/app\/libs\/fk115\.aar \.\/mobile/);
  assert.match(
    androidJob,
    /gradle -p android --no-daemon --stacktrace :app:testStandardDebugUnitTest :app:testEinkDebugUnitTest :app:lintEinkRelease/
  );
  assert.match(androidJob, /actions\/upload-artifact@(?:v7|[0-9a-f]{40}\s+#\s*v7)\b/);
  assert.match(androidJob, /android\/app\/build\/outputs\/roborazzi\//);
  assert.match(androidJob, /android\/app\/build\/test-results\/testStandardDebugUnitTest\//);
  assert.match(androidJob, /android\/app\/build\/test-results\/testEinkDebugUnitTest\//);
  assert.match(androidJob, /retention-days:\s*14/);
  assert.match(androidJob, /if:\s*always\(\)/);
  assert.match(androidJob, /GITHUB_STEP_SUMMARY/);
});

test('extended-verify.yml Classify changed paths script accurately filters reader/android/docs/tags/dispatch/shallow-clone', () => {
  const verifyYml = readRepoFile('.github/workflows/extended-verify.yml');
  const script = extractStepRunBlock(verifyYml, 'Classify changed paths');

  const tmpDir = fs.mkdtempSync(path.join(os.tmpdir(), 'ma-ext-changes-test-'));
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
    const writeAndCommit = (relPaths, msg) => {
      for (const rel of relPaths) {
        const full = path.join(tmpDir, rel);
        fs.mkdirSync(path.dirname(full), { recursive: true });
        fs.writeFileSync(full, `${msg}\n${Math.random()}\n`, 'utf8');
        git(['add', rel]);
      }
      git(['commit', '-q', '-m', msg]);
      return execFileSync('git', ['rev-parse', 'HEAD'], { cwd: tmpDir, encoding: 'utf8' }).trim();
    };

    const baseSha = writeAndCommit(['README.md'], 'initial');

    const runFilter = extraEnv => {
      const outputFile = path.join(tmpDir, `gh-out-${Math.random().toString(36).slice(2)}`);
      fs.writeFileSync(outputFile, '', 'utf8');
      const res = spawnSync('bash', ['-c', script], {
        cwd: tmpDir,
        env: {
          PATH: process.env.PATH,
          GITHUB_OUTPUT: outputFile,
          EVENT_NAME: '',
          REF_NAME: '',
          REF_TYPE: '',
          FULL_REF: '',
          PR_BASE_SHA: '',
          PUSH_BEFORE: '',
          INPUT_RUN_READER_E2E: '',
          INPUT_RUN_ANDROID_UNIT: '',
          INPUT_RUN_WINDOWS_UNIT: '',
          ...extraEnv,
        },
        encoding: 'utf8',
      });
      assert.equal(res.status, 0, `filter failed: ${res.stderr}`);
      return parseGithubOutput(fs.readFileSync(outputFile, 'utf8'));
    };

    // 1. Shallow clone / initial commit with no parent & no valid base -> conservative reader/android true, windows always false on branch push
    assert.deepEqual(
      runFilter({ EVENT_NAME: 'push', REF_NAME: 'main', REF_TYPE: 'branch', FULL_REF: 'refs/heads/main', PUSH_BEFORE: '0000000000000000000000000000000000000000' }),
      { should_run_reader: 'true', should_run_android: 'true', should_run_windows: 'false' }
    );

    // 2. workflow_dispatch respects inputs (including run_windows_unit)
    assert.deepEqual(
      runFilter({ EVENT_NAME: 'workflow_dispatch', INPUT_RUN_READER_E2E: 'true', INPUT_RUN_ANDROID_UNIT: 'false', INPUT_RUN_WINDOWS_UNIT: 'false' }),
      { should_run_reader: 'true', should_run_android: 'false', should_run_windows: 'false' }
    );
    assert.deepEqual(
      runFilter({ EVENT_NAME: 'workflow_dispatch', INPUT_RUN_READER_E2E: 'false', INPUT_RUN_ANDROID_UNIT: 'true', INPUT_RUN_WINDOWS_UNIT: 'false' }),
      { should_run_reader: 'false', should_run_android: 'true', should_run_windows: 'false' }
    );
    assert.deepEqual(
      runFilter({ EVENT_NAME: 'workflow_dispatch', INPUT_RUN_READER_E2E: 'false', INPUT_RUN_ANDROID_UNIT: 'false', INPUT_RUN_WINDOWS_UNIT: 'true' }),
      { should_run_reader: 'false', should_run_android: 'false', should_run_windows: 'true' }
    );

    // 3. Stable tag runs all three (reader + android + windows); non-stable tags skip all three
    assert.deepEqual(
      runFilter({ EVENT_NAME: 'push', REF_NAME: 'v4.3.0', REF_TYPE: 'tag', FULL_REF: 'refs/tags/v4.3.0' }),
      { should_run_reader: 'true', should_run_android: 'true', should_run_windows: 'true' }
    );
    assert.deepEqual(
      runFilter({ EVENT_NAME: 'push', REF_NAME: 'v4.3.0-rc.1', REF_TYPE: 'tag', FULL_REF: 'refs/tags/v4.3.0-rc.1' }),
      { should_run_reader: 'false', should_run_android: 'false', should_run_windows: 'false' }
    );
    assert.deepEqual(
      runFilter({ EVENT_NAME: 'push', REF_NAME: 'v04.3.0', REF_TYPE: 'tag', FULL_REF: 'refs/tags/v04.3.0' }),
      { should_run_reader: 'false', should_run_android: 'false', should_run_windows: 'false' }
    );

    // 4. Docs / script tests only -> all false
    const docsSha = writeAndCommit(['docs/INVARIANTS.md', 'README.md', 'scripts/extended-workflows.test.cjs'], 'docs');
    assert.deepEqual(
      runFilter({ EVENT_NAME: 'pull_request', PR_BASE_SHA: baseSha }),
      { should_run_reader: 'false', should_run_android: 'false', should_run_windows: 'false' }
    );

    // 5. Reader-only change -> reader=true, android=false, windows=false
    const readerSha = writeAndCommit(['web/reader/progress.e2e.py'], 'reader');
    assert.deepEqual(
      runFilter({ EVENT_NAME: 'pull_request', PR_BASE_SHA: docsSha }),
      { should_run_reader: 'true', should_run_android: 'false', should_run_windows: 'false' }
    );

    // 6. Android-only change -> reader=false, android=true, windows=false
    const androidSha = writeAndCommit(['android/app/src/main/java/Test.java'], 'android');
    assert.deepEqual(
      runFilter({ EVENT_NAME: 'pull_request', PR_BASE_SHA: readerSha }),
      { should_run_reader: 'false', should_run_android: 'true', should_run_windows: 'false' }
    );

    // 7. internal/httpserver change on push main -> reader=true, android=true, windows=false
    const httpSha = writeAndCommit(['internal/httpserver/komga.go'], 'http');
    assert.deepEqual(
      runFilter({ EVENT_NAME: 'push', REF_NAME: 'main', REF_TYPE: 'branch', FULL_REF: 'refs/heads/main', PUSH_BEFORE: androidSha }),
      { should_run_reader: 'true', should_run_android: 'true', should_run_windows: 'false' }
    );

    // 8. internal/database change -> reader=false, android=true, windows=false
    const dbSha = writeAndCommit(['internal/database/catalog.go'], 'db');
    assert.deepEqual(
      runFilter({ EVENT_NAME: 'pull_request', PR_BASE_SHA: httpSha }),
      { should_run_reader: 'false', should_run_android: 'true', should_run_windows: 'false' }
    );

    // 9. Workflow file change itself on PR -> reader=true, android=true, windows=false
    const wfSha = writeAndCommit(['.github/workflows/extended-verify.yml'], 'workflow');
    assert.deepEqual(
      runFilter({ EVENT_NAME: 'pull_request', PR_BASE_SHA: dbSha }),
      { should_run_reader: 'true', should_run_android: 'true', should_run_windows: 'false' }
    );

    // 10. Empty diff (identical base and HEAD) -> all false with clean exit
    assert.deepEqual(
      runFilter({ EVENT_NAME: 'pull_request', PR_BASE_SHA: wfSha }),
      { should_run_reader: 'false', should_run_android: 'false', should_run_windows: 'false' }
    );

    // 11. git diff failure on PR -> conservative fail-open enables reader/android, windows stays false
    const fakeBin = path.join(tmpDir, 'fake-bin');
    fs.mkdirSync(fakeBin, { recursive: true });
    const realGit = execFileSync('which', ['git'], { encoding: 'utf8' }).trim();
    const fakeGit = path.join(fakeBin, 'git');
    fs.writeFileSync(
      fakeGit,
      `#!/usr/bin/env bash\nif [[ "\${1:-}" == "diff" ]]; then exit 1; fi\nexec "${realGit}" "$@"\n`,
      { mode: 0o755 }
    );
    assert.deepEqual(
      runFilter({
        PATH: `${fakeBin}:${process.env.PATH}`,
        EVENT_NAME: 'pull_request',
        PR_BASE_SHA: dbSha,
      }),
      { should_run_reader: 'true', should_run_android: 'true', should_run_windows: 'false' }
    );
  } finally {
    fs.rmSync(tmpDir, { recursive: true, force: true });
  }
});

test('test.yml defines concurrency, fast-gates (with C++17 ASan/UBSan + perfbench), 5 disjoint/complete go-race shards, and required test aggregator job', () => {
  const testYml = readRepoFile('.github/workflows/test.yml');
  assertBasicYamlStructure('.github/workflows/test.yml', testYml);

  // Concurrency group protects main and release tags
  const concurrencySection = extractTopLevelSection(testYml, 'concurrency');
  assert.match(concurrencySection, /cancel-in-progress:\s*\$\{\{\s*github\.ref != 'refs\/heads\/main' && !startsWith\(github\.ref, 'refs\/tags\/v'\)\s*\}\}/);

  const jobsSection = extractTopLevelSection(testYml, 'jobs');
  const extractJob = jobName => {
    const re = new RegExp(`^  ${jobName}:\\r?\\n([\\s\\S]*?)(?=^  [A-Za-z0-9_-]+:|(?![\\s\\S]))`, 'm');
    const match = jobsSection.match(re);
    assert.ok(match, `test.yml must define job "${jobName}"`);
    return match[1];
  };

  const fastGates = extractJob('fast-gates');
  const goRace = extractJob('go-race');
  const aggTest = extractJob('test');

  // fast-gates & go-race run in parallel
  assert.equal(/^\s+needs:/m.test(fastGates), false, 'fast-gates must not depend on another job');
  assert.equal(/^\s+needs:/m.test(goRace), false, 'go-race must not depend on another job');

  // fast-gates checks
  for (const required of [
    'node scripts/ui-bundle.cjs --syntax-only && node --check android/app/src/main/assets/reader-return.js',
    'python3 scripts/verify-decisions.py',
    'node scripts/ui-bundle.cjs --check --require-tsc',
    'node --test scripts/*.test.cjs',
    'python3 scripts/verify-cross-lang-parity.py',
    "python3 -m unittest discover -s scripts/perf -p 'test_*.py' -v",
    'scripts/heavy-verify',
    'bash scripts/build-reader.sh',
    'gofmt -l cmd internal',
    'go vet ./...',
    'GOOS=windows GOARCH=amd64 go vet ./...',
    'CGO_ENABLED=0 go build -o /tmp/mangaalpha ./cmd/server',
    'CGO_ENABLED=0 go build -o /tmp/perfseed ./cmd/perfseed',
    'CGO_ENABLED=0 go build ./mobile/...',
    'GOLANGCI_LINT_VERSION="v2.16.0"',
    '9bb2f6f4a1d527a30f4dbf185efcb6435e86578f3bef62eb0a476467ca15e758',
    'golangci-lint" run --timeout=5m',
    'go install golang.org/x/vuln/cmd/govulncheck@v1.1.4',
    'govulncheck" ./...',
    'go test -count=1 ./internal/perfbench',
    '-fsanitize=address,undefined',
    'host_bubble_detector_test.cpp',
    'host_filter_golden_test.cpp',
    'fuzz_*.cpp',
    '-fsanitize=fuzzer,address,undefined',
    '-runs=32',
  ]) {
    assert.ok(fastGates.includes(required), `fast-gates must include "${required}"`);
  }
  assert.ok(
    fastGates.indexOf('bash scripts/build-reader.sh') <
      fastGates.indexOf('node scripts/ui-bundle.cjs --check --require-tsc'),
    'fast-gates must run `ui-bundle.cjs --check --require-tsc` after `build-reader.sh`'
  );
  assert.ok(
    fastGates.indexOf('bash scripts/build-reader.sh') <
      fastGates.indexOf('node --test scripts/*.test.cjs'),
    'fast-gates must run `scripts/*.test.cjs` (including ui-bundle-tsc.test.cjs) after `build-reader.sh`'
  );

  // go-race 5 shards (database split cleanly into complementary A-P / ^A-P regex halves) must
  // partition (go list ./... \ {internal/perfbench}) completely with zero overlap, and checkout
  // full git history (fetch-depth: 0) so diff-based invariant gates resolve merge-base in CI.
  assert.match(goRace, /fetch-depth:\s*0/);
  const shards = ['database-a', 'database-b', 'httpserver', 'archive-extmeta', 'core-rest'];
  for (const shard of shards) {
    assert.match(goRace, new RegExp(`^\\s+- ${shard}$`, 'm'), `go-race matrix must include shard "${shard}"`);
  }
  assert.match(goRace, /test_args=\(-run '\^Test\[A-P\]'\)/);
  assert.match(goRace, /test_args=\(-run '\^Test\[\^A-P\]'\)/);
  assert.match(goRace, /go test -count=1 -race -timeout 15m/);

  // Verify database-a and database-b regexes partition 100% of internal/database Test* functions cleanly.
  const dbDir = path.join(repoRoot, 'internal', 'database');
  const dbTestNames = [];
  for (const name of fs.readdirSync(dbDir)) {
    if (!name.endsWith('_test.go')) continue;
    const src = fs.readFileSync(path.join(dbDir, name), 'utf8');
    for (const m of src.matchAll(/^func (Test[A-Za-z0-9_]+)\s*\(/gm)) {
      dbTestNames.push(m[1]);
    }
  }
  assert.ok(dbTestNames.length > 0, 'internal/database must contain Test* functions');
  let dbACount = 0;
  let dbBCount = 0;
  for (const fn of dbTestNames) {
    const inA = /^Test[A-P]/.test(fn);
    const inB = /^Test[^A-P]/.test(fn);
    assert.equal(inA !== inB, true, `database test ${fn} must match exactly one of database-a / database-b`);
    if (inA) dbACount += 1;
    if (inB) dbBCount += 1;
  }
  assert.ok(dbACount >= 50 && dbBCount >= 50, `database shards must stay balanced (got ${dbACount} vs ${dbBCount})`);

  const allRepoPkgs = execFileSync('go', ['list', './...'], { cwd: repoRoot, encoding: 'utf8' })
    .trim()
    .split(/\r?\n/)
    .filter(Boolean);
  const nonPerfPkgs = allRepoPkgs.filter(p => !p.endsWith('/internal/perfbench'));
  const shardScript = extractStepRunBlock(testYml, 'Run Go race shard')
    .replace(/go test .*$/m, 'printf "%s\\n" "${pkgs[@]}"');

  const covered = [];
  const seen = new Set();
  for (const shard of shards) {
    const out = execFileSync('bash', ['-c', shardScript], {
      cwd: repoRoot,
      env: { ...process.env, SHARD: shard },
      encoding: 'utf8',
    })
      .trim()
      .split(/\r?\n/)
      .filter(line => !line.startsWith('Running go-race'))
      .filter(Boolean);
    const expanded = execFileSync('go', ['list', ...out], { cwd: repoRoot, encoding: 'utf8' })
      .trim()
      .split(/\r?\n/)
      .filter(Boolean);
    assert.ok(expanded.length > 0, `shard "${shard}" must resolve to at least 1 package`);
    for (const pkg of expanded) {
      assert.equal(pkg.endsWith('/internal/perfbench'), false, `shard "${shard}" must exclude internal/perfbench`);
      if (shard === 'database-b' && pkg.endsWith('/internal/database')) {
        assert.equal(seen.has(pkg), true, 'database-b must share internal/database with database-a via disjoint -run');
        continue;
      }
      assert.equal(seen.has(pkg), false, `package ${pkg} duplicated across go-race shards`);
      seen.add(pkg);
      covered.push(pkg);
    }
  }
  assert.deepEqual(
    [...covered].sort(),
    [...nonPerfPkgs].sort(),
    'go-race shards must cover every non-perfbench package with zero gaps'
  );

  // Final required aggregator job `test` matching GitHub Ruleset require-main-ci
  assert.match(aggTest, /^\s+name:\s*test$/m);
  assert.match(aggTest, /^\s+needs:\s*\[fast-gates,\s*go-race\]$/m);
  assert.match(aggTest, /^\s+if:\s*always\(\)$/m);
  assert.match(aggTest, /FAST_GATES_RESULT:\s*\$\{\{\s*needs\.fast-gates\.result\s*\}\}/);
  assert.match(aggTest, /GO_RACE_RESULT:\s*\$\{\{\s*needs\.go-race\.result\s*\}\}/);
  assert.match(aggTest, /FAST_GATES_RESULT.*!=.*"success".*GO_RACE_RESULT.*!=.*"success"/);

  // scripts/go-test-race.sh exists and is executable
  const raceScriptPath = path.join(repoRoot, 'scripts/go-test-race.sh');
  assert.equal(fs.existsSync(raceScriptPath), true, 'scripts/go-test-race.sh must exist');
  assert.ok((fs.statSync(raceScriptPath).mode & 0o111) !== 0, 'scripts/go-test-race.sh must be executable');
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

  // release.yml checksums both standard and e-ink APKs and signs + self-verifies SHA256SUMS.sig via Ed25519
  assert.match(releaseYml, /sha256sum mangaalpha_\* mangaalpha-arm64\.apk mangaalpha-eink\.apk > SHA256SUMS/);
  const checksumsIdx = releaseYml.indexOf('Generate SHA256 checksums');
  const signStepIdx = releaseYml.indexOf('Sign SHA256SUMS manifest (Ed25519)');
  const createDraftIdx = releaseYml.indexOf('Create Draft GitHub Release');
  assert.ok(
    checksumsIdx > 0 && signStepIdx > checksumsIdx && createDraftIdx > signStepIdx,
    'release.yml must sign SHA256SUMS.sig after Generate SHA256 checksums and before Create Draft GitHub Release'
  );
  const signSlice = releaseYml.slice(signStepIdx, createDraftIdx);
  assert.match(
    signSlice,
    /MA_RELEASE_SIGNING_ED25519_KEY:\s*\$\{\{\s*secrets\.MA_RELEASE_SIGNING_ED25519_KEY\s*\}\}/,
    'release.yml must pass secrets.MA_RELEASE_SIGNING_ED25519_KEY via env:'
  );
  assert.equal(
    signSlice.includes('FK115_'),
    false,
    'release.yml signing step must use MA_RELEASE_SIGNING_ED25519_KEY (never FK115_* prefix)'
  );
  assert.match(
    signSlice,
    /go run \.\/cmd\/releasesign sign[\s\S]*--out dist\/SHA256SUMS\.sig[\s\S]*--key-env MA_RELEASE_SIGNING_ED25519_KEY/,
    'release.yml must sign dist/SHA256SUMS into dist/SHA256SUMS.sig via cmd/releasesign'
  );
  assert.match(
    signSlice,
    /go run \.\/cmd\/releasesign verify[\s\S]*--sums dist\/SHA256SUMS[\s\S]*--sig dist\/SHA256SUMS\.sig/,
    'release.yml must self-verify dist/SHA256SUMS.sig against built-in production keyring'
  );
  const runBlockIdx = signSlice.indexOf('run: |');
  assert.ok(runBlockIdx > 0 && !signSlice.slice(runBlockIdx).includes('secrets.'), 'release.yml must never interpolate ${{ secrets.* }} inside run: script');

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

test('android-package.yml and extended-verify.yml lock GOMOBILE_VERSION and wrap go install/get/mod download in 3-attempt exponential-backoff retry with GODEBUG=http2client=0', () => {
  const goMod = readRepoFile('go.mod');
  const mobileLines = goMod
    .split(/\r?\n/)
    .map((line) => line.trim())
    .filter((line) => /^(?:require\s+)?golang\.org\/x\/mobile\s+/.test(line));
  for (const line of mobileLines) {
    assert.match(
      line,
      /\/\/\s*indirect\b/,
      `main go.mod must not require golang.org/x/mobile directly: ${line}`
    );
  }

  const workflowPaths = [
    '.github/workflows/android-package.yml',
    '.github/workflows/extended-verify.yml',
  ];
  const pinnedVersions = new Set();

  for (const wfPath of workflowPaths) {
    const wfYml = readRepoFile(wfPath);

    // 1. GOMOBILE_VERSION must be pinned to an immutable version (no floating @latest/@main).
    const gomobileMatch = wfYml.match(/^\s+GOMOBILE_VERSION:\s*(\S+)$/m);
    assert.ok(gomobileMatch, `${wfPath} must pin GOMOBILE_VERSION`);
    const gomobileVersion = gomobileMatch[1];
    assert.match(
      gomobileVersion,
      /^v0\.0\.0-\d{14}-[0-9a-f]{12}$|^v\d+\.\d+\.\d+(?:[-+][0-9A-Za-z.-]+)?$/,
      `${wfPath} GOMOBILE_VERSION must be pinned to a concrete version, got ${gomobileVersion}`
    );
    pinnedVersions.add(gomobileVersion);
    for (const line of mobileLines) {
      const m = line.match(/golang\.org\/x\/mobile\s+(\S+)/);
      assert.ok(m, `unable to parse golang.org/x/mobile version from: ${line}`);
      assert.equal(
        m[1],
        gomobileVersion,
        `indirect golang.org/x/mobile (${m[1]}) in go.mod must strictly match ${wfPath} GOMOBILE_VERSION (${gomobileVersion})`
      );
    }

    // 2. Bind Go runtime step must define go_retry with 3 attempts, exponential backoff,
    //    GODEBUG=http2client=0 on retries, and wrap go install / go get / go mod download.
    const bindScript = extractStepRunBlock(wfYml, 'Bind Go runtime');
    assert.match(bindScript, /go_retry\(\)\s*\{/, `${wfPath} Bind Go runtime must define go_retry()`);
    assert.match(bindScript, /max_attempts=3/, `${wfPath} go_retry must use max_attempts=3`);
    assert.match(bindScript, /backoff=\$\(\(backoff \* 2\)\)/, `${wfPath} go_retry must double backoff`);
    assert.match(
      bindScript,
      /GODEBUG="http2client=0\$\{GODEBUG:\+,\$\{GODEBUG\}\}"/,
      `${wfPath} go_retry must enable GODEBUG=http2client=0 on retries`
    );
    assert.match(bindScript, /go_retry go mod download/, `${wfPath} must wrap go mod download in go_retry`);
    assert.match(
      bindScript,
      /go_retry go install "golang\.org\/x\/mobile\/cmd\/gomobile@\$\{GOMOBILE_VERSION\}"/,
      `${wfPath} must wrap gomobile install in go_retry`
    );
    assert.match(
      bindScript,
      /go_retry go install "golang\.org\/x\/mobile\/cmd\/gobind@\$\{GOMOBILE_VERSION\}"/,
      `${wfPath} must wrap gobind install in go_retry`
    );
    assert.match(
      bindScript,
      /go_retry go get "golang\.org\/x\/mobile\/bind@\$\{GOMOBILE_VERSION\}"/,
      `${wfPath} must wrap x/mobile/bind go get in go_retry`
    );

    // 3. Execute extracted go_retry function with mocked sleep and command to verify
    //    attempt 1 has no http2client=0, attempts 2-3 set GODEBUG=http2client=0, and backoff doubles.
    const fnMatch = bindScript.match(/go_retry\(\) \{[\s\S]*?\n\}/);
    assert.ok(fnMatch, `${wfPath} go_retry helper definition must be extractable from Bind Go runtime`);
    const tmpDir = fs.mkdtempSync(path.join(os.tmpdir(), 'ma-go-retry-test-'));
    try {
      const fakeBin = path.join(tmpDir, 'bin');
      fs.mkdirSync(fakeBin, { recursive: true });
      const sleepLog = path.join(tmpDir, 'sleep.log');
      const attemptLog = path.join(tmpDir, 'attempts.log');
      const countFile = path.join(tmpDir, 'count.txt');

      fs.writeFileSync(
        path.join(fakeBin, 'sleep'),
        `#!/usr/bin/env bash\nprintf '%s\\n' "$1" >> "${sleepLog}"\n`,
        { mode: 0o755 }
      );
      fs.writeFileSync(
        path.join(fakeBin, 'flaky'),
        `#!/usr/bin/env bash
n=0
if [[ -f "${countFile}" ]]; then n=$(cat "${countFile}"); fi
n=$((n + 1))
printf '%s' "$n" > "${countFile}"
printf '%s:%s\\n' "$n" "\${GODEBUG:-}" >> "${attemptLog}"
if [[ "$n" -lt "\${PASS_ON:-99}" ]]; then
  exit 42
fi
exit 0
`,
        { mode: 0o755 }
      );

      const runRetry = passOn => {
        for (const f of [sleepLog, attemptLog, countFile]) {
          if (fs.existsSync(f)) fs.unlinkSync(f);
        }
        const res = spawnSync('bash', ['-euo', 'pipefail', '-c', `${fnMatch[0]}\ngo_retry flaky`], {
          env: {
            PATH: `${fakeBin}:${process.env.PATH}`,
            PASS_ON: String(passOn),
          },
          encoding: 'utf8',
        });
        const sleeps = fs.existsSync(sleepLog)
          ? fs.readFileSync(sleepLog, 'utf8').trim().split(/\r?\n/).filter(Boolean)
          : [];
        const attempts = fs.existsSync(attemptLog)
          ? fs.readFileSync(attemptLog, 'utf8').trim().split(/\r?\n/).filter(Boolean)
          : [];
        return { status: res.status, stderr: res.stderr, sleeps, attempts };
      };

      // Pass on attempt 3 -> sleeps [5, 10], attempt 1 without http2client=0, attempts 2 & 3 with http2client=0.
      const okOnThird = runRetry(3);
      assert.equal(okOnThird.status, 0, `${wfPath}: ${okOnThird.stderr}`);
      assert.deepEqual(okOnThird.sleeps, ['5', '10']);
      assert.deepEqual(okOnThird.attempts, [
        '1:',
        '2:http2client=0',
        '3:http2client=0',
      ]);

      // Exhaust all 3 attempts -> returns original exit code 42 after 2 sleeps.
      const exhausted = runRetry(99);
      assert.equal(exhausted.status, 42, `${wfPath}: ${exhausted.stderr}`);
      assert.deepEqual(exhausted.sleeps, ['5', '10']);
      assert.equal(exhausted.attempts.length, 3);
    } finally {
      fs.rmSync(tmpDir, { recursive: true, force: true });
    }
  }
  assert.equal(pinnedVersions.size, 1, 'android-package.yml and extended-verify.yml must pin identical GOMOBILE_VERSION');
});
