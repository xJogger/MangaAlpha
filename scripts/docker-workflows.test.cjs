const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const http = require('node:http');
const net = require('node:net');
const os = require('node:os');
const path = require('node:path');
const { spawn } = require('node:child_process');

const repoRoot = path.resolve(__dirname, '..');

function readRepoFile(relPath) {
  return fs.readFileSync(path.join(repoRoot, relPath), 'utf8');
}

function runSyncScript(args, extraEnv = {}) {
  return new Promise((resolve, reject) => {
    const child = spawn(
      'python3',
      ['-B', path.join(repoRoot, 'scripts/sync-dockerhub-readme.py'), ...args],
      {
        cwd: repoRoot,
        env: {
          ...process.env,
          PYTHONDONTWRITEBYTECODE: '1',
          ...extraEnv,
        },
        stdio: ['ignore', 'pipe', 'pipe'],
      }
    );
    let stdout = '';
    let stderr = '';
    child.stdout.on('data', chunk => {
      stdout += chunk.toString('utf8');
    });
    child.stderr.on('data', chunk => {
      stderr += chunk.toString('utf8');
    });
    child.on('error', reject);
    child.on('close', (code, signal) => {
      resolve({ code, signal, stdout, stderr });
    });
  });
}

function assertBasicYamlStructure(relPath, content) {
  const lines = content.split(/\r?\n/);
  for (let i = 0; i < lines.length; i += 1) {
    const line = lines[i];
    assert.equal(
      /^\s*\t/.test(line),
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

test('Docker Hub READMEs satisfy size, absolute image URL, and migration requirements', () => {
  const primary = readRepoFile('docker/DOCKERHUB_README.md');
  const legacy = readRepoFile('docker/DOCKERHUB_LEGACY_README.md');

  const primaryBytes = Buffer.byteLength(primary, 'utf8');
  const legacyBytes = Buffer.byteLength(legacy, 'utf8');
  assert.ok(primaryBytes > 500 && primaryBytes <= 15000, `unexpected primary README bytes: ${primaryBytes}`);
  assert.ok(legacyBytes > 100 && legacyBytes < 4000, `unexpected legacy README bytes: ${legacyBytes}`);
  assert.ok(primaryBytes < 25000 && legacyBytes < 25000);

  for (const [name, content] of [
    ['docker/DOCKERHUB_README.md', primary],
    ['docker/DOCKERHUB_LEGACY_README.md', legacy],
  ]) {
    assert.equal(
      /(?:^|[(\s"'])docs\/images\//.test(content),
      false,
      `${name} must not contain relative docs/images/ paths`
    );
    for (const match of content.matchAll(/!\[[^\]]*\]\(([^)]+)\)/g)) {
      assert.match(
        match[1],
        /^https:\/\/raw\.githubusercontent\.com\/xJogger\/MangaAlpha\/main\/docs\/images\//,
        `${name} image URL must use absolute GitHub raw HTTPS URL: ${match[1]}`
      );
    }
    for (const match of content.matchAll(/<img[^>]+src=["']([^"']+)["']/gi)) {
      assert.match(match[1], /^https:\/\//, `${name} <img> src must use https://: ${match[1]}`);
    }
  }

  for (const required of [
    'https://malpha.cc',
    'https://github.com/xJogger/MangaAlpha',
    'xjogger/mangaalpha',
    'blacktal/fake-komga-115',
    'docker run',
    'docker-compose.yml',
    'mangaalpha-data:/data',
    'FK115_',
    'default,cloudflare',
  ]) {
    assert.ok(primary.includes(required), `docker/DOCKERHUB_README.md missing ${required}`);
  }

  for (const required of [
    'https://hub.docker.com/r/xjogger/mangaalpha',
    'https://github.com/xJogger/MangaAlpha',
    'https://malpha.cc',
    'xjogger/mangaalpha',
    '/data',
  ]) {
    assert.ok(legacy.includes(required), `docker/DOCKERHUB_LEGACY_README.md missing ${required}`);
  }
  assert.equal(
    legacy.includes('docker-compose.yml'),
    false,
    'docker/DOCKERHUB_LEGACY_README.md must stay minimalist without full tutorials'
  );
});

test('sync-dockerhub-readme.py dry-run validates real files and rejects invalid inputs', async () => {
  const promoteYaml = readRepoFile('.github/workflows/docker-promote.yml');
  const primarySummary = promoteYaml.match(/PRIMARY_SUMMARY:\s*(.+)/)[1].trim();
  const legacySummary = promoteYaml.match(/LEGACY_SUMMARY:\s*(.+)/)[1].trim();

  assert.ok(primarySummary.length > 0 && primarySummary.length <= 100);
  assert.ok(legacySummary.length > 0 && legacySummary.length <= 100);

  const primaryDryRun = await runSyncScript([
    '--repo', 'xjogger/mangaalpha',
    '--readme', 'docker/DOCKERHUB_README.md',
    '--summary', primarySummary,
    '--dry-run',
  ]);
  assert.equal(primaryDryRun.code, 0, primaryDryRun.stderr);
  assert.match(primaryDryRun.stdout, /Dry-run OK: repo=xjogger\/mangaalpha/);

  const aliasDryRun = await runSyncScript([
    '--repo', 'xjogger/mangaalpha',
    '--readme-file', 'docker/DOCKERHUB_README.md',
    '--short-description', primarySummary,
    '--dry-run',
  ]);
  assert.equal(aliasDryRun.code, 0, aliasDryRun.stderr);
  assert.match(aliasDryRun.stdout, /Dry-run OK: repo=xjogger\/mangaalpha/);

  const legacyDryRun = await runSyncScript([
    '--repo', 'blacktal/fake-komga-115',
    '--readme', 'docker/DOCKERHUB_LEGACY_README.md',
    '--summary', legacySummary,
    '--dry-run',
  ]);
  assert.equal(legacyDryRun.code, 0, legacyDryRun.stderr);
  assert.match(legacyDryRun.stdout, /Dry-run OK: repo=blacktal\/fake-komga-115/);

  const invalidRepo = await runSyncScript([
    '--repo', '../bad',
    '--readme', 'docker/DOCKERHUB_LEGACY_README.md',
    '--dry-run',
  ]);
  assert.notEqual(invalidRepo.code, 0);

  const tooLongSummary = await runSyncScript([
    '--repo', 'xjogger/mangaalpha',
    '--readme', 'docker/DOCKERHUB_LEGACY_README.md',
    '--summary', 'x'.repeat(101),
    '--dry-run',
  ]);
  assert.notEqual(tooLongSummary.code, 0);
  assert.match(tooLongSummary.stderr, /100/);

  const tmpDir = fs.mkdtempSync(path.join(os.tmpdir(), 'ma-dockerhub-test-'));
  try {
    const oversizedPath = path.join(tmpDir, 'oversized.md');
    fs.writeFileSync(oversizedPath, 'a'.repeat(25001), 'utf8');
    const oversizedResult = await runSyncScript([
      '--repo', 'xjogger/mangaalpha',
      '--readme', oversizedPath,
      '--dry-run',
    ]);
    assert.notEqual(oversizedResult.code, 0);
    assert.match(oversizedResult.stderr, /25000/);
  } finally {
    fs.rmSync(tmpDir, { recursive: true, force: true });
  }

  const missingCreds = await runSyncScript(
    [
      '--repo', 'xjogger/mangaalpha',
      '--readme', 'docker/DOCKERHUB_LEGACY_README.md',
    ],
    { DOCKERHUB_USER: '', DOCKERHUB_PASS: '' }
  );
  assert.notEqual(missingCreds.code, 0);
  assert.match(missingCreds.stderr, /DOCKERHUB_USER/);
});

test('sync-dockerhub-readme.py sends login + PATCH payloads and never leaks secrets on failure', async () => {
  const requests = [];
  let failPatch = false;
  const secretPass = 'super-secret-pat-value-999';
  const mockJwt = 'mock-jwt-secret-token-abc';

  const server = http.createServer((req, res) => {
    const chunks = [];
    req.on('data', chunk => chunks.push(chunk));
    req.on('end', () => {
      const bodyText = Buffer.concat(chunks).toString('utf8');
      requests.push({
        method: req.method,
        url: req.url,
        headers: req.headers,
        body: bodyText ? JSON.parse(bodyText) : null,
      });

      if (req.method === 'POST' && req.url === '/v2/users/login/') {
        res.writeHead(200, { 'Content-Type': 'application/json' });
        res.end(JSON.stringify({ token: mockJwt }));
        return;
      }
      if (req.method === 'PATCH' && req.url === '/v2/repositories/xjogger/mangaalpha/') {
        if (failPatch) {
          res.writeHead(403, { 'Content-Type': 'application/json' });
          res.end(JSON.stringify({ detail: `forbidden token=${mockJwt} pass=${secretPass}` }));
          return;
        }
        res.writeHead(200, { 'Content-Type': 'application/json' });
        res.end(JSON.stringify({ name: 'mangaalpha', namespace: 'xjogger' }));
        return;
      }
      res.writeHead(404, { 'Content-Type': 'application/json' });
      res.end(JSON.stringify({ detail: 'not found' }));
    });
  });

  await new Promise(resolve => server.listen(0, '127.0.0.1', resolve));
  const { port } = server.address();
  const apiBase = `http://127.0.0.1:${port}`;

  try {
    const summary = 'MangaAlpha test summary';
    const ok = await runSyncScript(
      [
        '--repo', 'xjogger/mangaalpha',
        '--readme', 'docker/DOCKERHUB_README.md',
        '--summary', summary,
        '--api-base', apiBase,
      ],
      {
        DOCKERHUB_USER: 'xjogger',
        DOCKERHUB_PASS: secretPass,
      }
    );
    assert.equal(ok.code, 0, ok.stderr);
    assert.equal(requests.length, 2);

    assert.equal(requests[0].method, 'POST');
    assert.equal(requests[0].url, '/v2/users/login/');
    assert.deepEqual(requests[0].body, {
      username: 'xjogger',
      password: secretPass,
    });

    assert.equal(requests[1].method, 'PATCH');
    assert.equal(requests[1].url, '/v2/repositories/xjogger/mangaalpha/');
    assert.equal(requests[1].headers.authorization, `Bearer ${mockJwt}`);
    assert.match(requests[1].headers['content-type'], /application\/json/);
    assert.deepEqual(requests[1].body, {
      description: summary,
      full_description: readRepoFile('docker/DOCKERHUB_README.md'),
    });

    assert.equal(ok.stdout.includes(secretPass), false);
    assert.equal(ok.stdout.includes(mockJwt), false);

    failPatch = true;
    const errRes = await runSyncScript(
      [
        '--repo', 'xjogger/mangaalpha',
        '--readme', 'docker/DOCKERHUB_LEGACY_README.md',
        '--summary', summary,
        '--api-base', apiBase,
      ],
      {
        DOCKERHUB_USER: 'xjogger',
        DOCKERHUB_PASS: secretPass,
      }
    );
    assert.notEqual(errRes.code, 0);
    const combined = `${errRes.stdout}\n${errRes.stderr}`;
    assert.equal(combined.includes(secretPass), false, 'stderr/stdout leaked password');
    assert.equal(combined.includes(mockJwt), false, 'stderr/stdout leaked JWT token');
    assert.match(combined, /HTTP 403/);
  } finally {
    await new Promise(resolve => server.close(resolve));
  }
});

test('sync-dockerhub-readme.py catches invalid JSON, HTTP disconnect, and timeouts cleanly without traceback or secret leak', async () => {
  const secretPass = 'secret-pass-json-timeout-777';
  const mockJwt = 'jwt-token-secret-888';

  // 1. Invalid JSON body from login endpoint
  const badJsonServer = http.createServer((_req, res) => {
    res.writeHead(200, { 'Content-Type': 'text/html' });
    res.end(`<html>gateway error pass=${secretPass}</html>`);
  });
  await new Promise(resolve => badJsonServer.listen(0, '127.0.0.1', resolve));
  const badJsonBase = `http://127.0.0.1:${badJsonServer.address().port}`;
  try {
    const res = await runSyncScript(
      [
        '--repo', 'xjogger/mangaalpha',
        '--readme', 'docker/DOCKERHUB_LEGACY_README.md',
        '--api-base', badJsonBase,
      ],
      { DOCKERHUB_USER: 'xjogger', DOCKERHUB_PASS: secretPass }
    );
    assert.equal(res.code, 1);
    const out = `${res.stdout}\n${res.stderr}`;
    assert.equal(out.includes('Traceback'), false, 'must not emit raw Python traceback');
    assert.equal(out.includes(secretPass), false, 'must not leak password');
    assert.match(out, /request error/);
  } finally {
    await new Promise(resolve => badJsonServer.close(resolve));
  }

  // 2. Remote disconnect / malformed HTTP response (http.client.HTTPException)
  const dropServer = net.createServer(socket => {
    socket.once('data', () => {
      socket.end('NOT_VALID_HTTP\r\n\r\n');
    });
  });
  await new Promise(resolve => dropServer.listen(0, '127.0.0.1', resolve));
  const dropBase = `http://127.0.0.1:${dropServer.address().port}`;
  try {
    const res = await runSyncScript(
      [
        '--repo', 'xjogger/mangaalpha',
        '--readme', 'docker/DOCKERHUB_LEGACY_README.md',
        '--api-base', dropBase,
      ],
      { DOCKERHUB_USER: 'xjogger', DOCKERHUB_PASS: secretPass }
    );
    assert.equal(res.code, 1);
    const out = `${res.stdout}\n${res.stderr}`;
    assert.equal(out.includes('Traceback'), false, 'must not emit raw Python traceback on HTTPException');
    assert.equal(out.includes(secretPass), false, 'must not leak password');
    assert.match(out, /(request|network) error/);
  } finally {
    await new Promise(resolve => dropServer.close(resolve));
  }

  // 3. Socket read timeout (TimeoutError) during PATCH after successful login
  const slowServer = http.createServer((req, res) => {
    if (req.url === '/v2/users/login/') {
      res.writeHead(200, { 'Content-Type': 'application/json' });
      res.end(JSON.stringify({ token: mockJwt }));
      return;
    }
    // Intentionally stall PATCH response beyond timeout
  });
  await new Promise(resolve => slowServer.listen(0, '127.0.0.1', resolve));
  const slowBase = `http://127.0.0.1:${slowServer.address().port}`;
  try {
    const res = await runSyncScript(
      [
        '--repo', 'xjogger/mangaalpha',
        '--readme', 'docker/DOCKERHUB_LEGACY_README.md',
        '--api-base', slowBase,
        '--timeout', '0.2',
      ],
      { DOCKERHUB_USER: 'xjogger', DOCKERHUB_PASS: secretPass }
    );
    assert.equal(res.code, 1);
    const out = `${res.stdout}\n${res.stderr}`;
    assert.equal(out.includes('Traceback'), false, 'must not emit raw Python traceback on timeout');
    assert.equal(out.includes(secretPass), false, 'must not leak password on timeout');
    assert.equal(out.includes(mockJwt), false, 'must not leak JWT on timeout');
    assert.match(out, /(request|network) error/);
  } finally {
    slowServer.closeAllConnections?.();
    await new Promise(resolve => slowServer.close(resolve));
  }
});

test('GitHub Release and Docker workflows enforce CI pre-check, draft release, exact tags, and atomic 3-floating-tag promotion', () => {
  const releaseYml = readRepoFile('.github/workflows/release.yml');
  const dockerYml = readRepoFile('.github/workflows/docker.yml');
  const promoteYml = readRepoFile('.github/workflows/docker-promote.yml');

  assertBasicYamlStructure('.github/workflows/release.yml', releaseYml);
  assertBasicYamlStructure('.github/workflows/docker.yml', dockerYml);
  assertBasicYamlStructure('.github/workflows/docker-promote.yml', promoteYml);

  // Zero schedule/cron triggers in release & docker workflows
  for (const [relPath, yml] of [
    ['.github/workflows/release.yml', releaseYml],
    ['.github/workflows/docker.yml', dockerYml],
    ['.github/workflows/docker-promote.yml', promoteYml],
  ]) {
    assert.equal(/^\s*schedule\s*:/m.test(yml), false, `${relPath} must not define schedule triggers`);
    assert.equal(/^\s*-?\s*cron\s*:/m.test(yml), false, `${relPath} must not define cron triggers`);
  }

  // release.yml: CI pre-check before build + --draft on gh release create
  assert.match(releaseYml, /^\s+actions:\s*read\b/m);
  assert.match(releaseYml, /-\s*name:\s*Verify commit passed CI/);
  assert.ok(
    releaseYml.includes('/actions/runs?head_sha=${GITHUB_SHA}&per_page=100'),
    'release.yml must query GitHub Actions runs API for exact GITHUB_SHA with per_page=100'
  );
  assert.ok(
    releaseYml.includes('.github/workflows/test.yml'),
    'release.yml CI pre-check must verify .github/workflows/test.yml'
  );
  assert.ok(
    releaseYml.includes('.head_branch == "main"') &&
      releaseYml.includes('(length > 0) and all(') &&
      releaseYml.includes('.status == "completed"') &&
      releaseYml.includes('.conclusion == "success"') &&
      releaseYml.includes('.run_attempt == 1'),
    'release.yml CI pre-check must require non-empty main-branch runs and all completed + success + run_attempt == 1'
  );
  const releaseVerifyIdx = releaseYml.indexOf('Verify commit passed CI');
  const releaseBuildReaderIdx = releaseYml.indexOf('bash scripts/build-reader.sh');
  assert.ok(
    releaseVerifyIdx > 0 && releaseBuildReaderIdx > releaseVerifyIdx,
    'release.yml must verify CI before building reader/binaries'
  );
  const ghReleaseIdx = releaseYml.indexOf('gh release create "${GITHUB_REF_NAME}"');
  assert.ok(ghReleaseIdx > 0, 'release.yml must run gh release create');
  const ghReleaseSlice = releaseYml.slice(ghReleaseIdx);
  assert.match(ghReleaseSlice, /--draft\b/, 'release.yml must create a --draft GitHub Release');
  assert.match(ghReleaseSlice, /--verify-tag\b/, 'release.yml must keep --verify-tag');
  assert.match(
    releaseYml,
    /MA_RELEASE_SIGNING_ED25519_KEY:\s*\$\{\{\s*secrets\.MA_RELEASE_SIGNING_ED25519_KEY\s*\}\}/,
    'release.yml must wire MA_RELEASE_SIGNING_ED25519_KEY for Ed25519 SHA256SUMS.sig signing'
  );
  assert.match(
    releaseYml,
    /go run \.\/cmd\/releasesign sign[\s\S]*go run \.\/cmd\/releasesign verify/,
    'release.yml must sign and self-verify SHA256SUMS.sig before creating the draft release'
  );

  // docker.yml: CI pre-check before build, exact version tags only (no {{major}}.{{minor}}), single build
  assert.match(dockerYml, /-\s*name:\s*Verify commit passed CI/);
  assert.ok(
    dockerYml.includes('/actions/runs?head_sha=${GITHUB_SHA}&per_page=100'),
    'docker.yml must query GitHub Actions runs API for exact GITHUB_SHA with per_page=100'
  );
  assert.ok(
    dockerYml.includes('.github/workflows/test.yml'),
    'docker.yml CI pre-check must verify .github/workflows/test.yml'
  );
  assert.ok(
    dockerYml.includes('.head_branch == "main"') &&
      dockerYml.includes('(length > 0) and all(') &&
      dockerYml.includes('.status == "completed"') &&
      dockerYml.includes('.conclusion == "success"') &&
      dockerYml.includes('.run_attempt == 1'),
    'docker.yml CI pre-check must require non-empty main-branch runs and all completed + success + run_attempt == 1'
  );
  const dockerVerifyIdx = dockerYml.indexOf('Verify commit passed CI');
  const dockerBuildIdx = dockerYml.indexOf('docker/build-push-action@');
  assert.ok(
    dockerVerifyIdx > 0 && dockerBuildIdx > dockerVerifyIdx,
    'docker.yml must verify CI before building Docker images'
  );
  assert.equal(
    dockerYml.includes('{{major}}.{{minor}}'),
    false,
    'docker.yml must NOT push floating {{major}}.{{minor}} tags on tag build'
  );
  const exactTagMatches = dockerYml.match(/type=semver,pattern=\{\{version\}\}/g) || [];
  assert.equal(exactTagMatches.length, 2, 'docker.yml must keep exact {{version}} tags for both repos');

  // Single build only in docker.yml
  const buildActions = dockerYml.match(/docker\/build-push-action@/g) || [];
  assert.equal(buildActions.length, 1, 'docker.yml must build only once');
  assert.match(dockerYml, /id:\s*build/);
  assert.match(dockerYml, /platforms:\s*linux\/amd64,linux\/arm64/);
  assert.match(dockerYml, /push:\s*true/);
  assert.match(dockerYml, /secrets\.DOCKERHUB_XJOGGER_USERNAME/);
  assert.match(dockerYml, /secrets\.DOCKERHUB_XJOGGER_TOKEN/);
  assert.match(dockerYml, /images:\s*xjogger\/mangaalpha/);
  assert.match(dockerYml, /org\.opencontainers\.image\.url=https:\/\/malpha\.cc/);
  assert.match(dockerYml, /id:\s*legacy_meta/);
  assert.match(dockerYml, /images:\s*blacktal\/fake-komga-115/);
  assert.match(dockerYml, /secrets\.DOCKERHUB_USERNAME/);
  assert.match(dockerYml, /secrets\.DOCKERHUB_TOKEN/);
  assert.match(dockerYml, /docker buildx imagetools create/);
  assert.match(dockerYml, /xjogger\/mangaalpha@\$\{PRIMARY_DIGEST\}/);
  assert.equal(
    /imagetools inspect "[^"]*\$\{GITHUB_REF_NAME\}"/.test(dockerYml),
    false,
    'docker.yml must not inspect raw un-normalized GITHUB_REF_NAME'
  );
  assert.match(dockerYml, /primary_verify_ref=.*\$PRIMARY_TAGS/);
  assert.match(dockerYml, /legacy_verify_ref=.*\$LEGACY_TAGS/);
  assert.match(dockerYml, /docker buildx imagetools inspect "\$primary_verify_ref" --raw/);
  assert.match(dockerYml, /docker buildx imagetools inspect "\$legacy_verify_ref" --raw/);
  assert.match(dockerYml, /GITHUB_STEP_SUMMARY/);

  // Dual atomic 3-floating-tag promote + README sync in docker-promote.yml
  assert.match(promoteYml, /workflow_dispatch:/);
  assert.match(promoteYml, /^\s+version:/m);
  assert.match(promoteYml, /^\s+digest:/m);
  assert.match(promoteYml, /gh release view "\$RELEASE_TAG"/);
  assert.ok(
    promoteYml.includes('(.isDraft == false)') && promoteYml.includes('(.isPrerelease == false)'),
    'docker-promote.yml must keep (.isDraft == false) and (.isPrerelease == false) release gate'
  );
  assert.ok(promoteYml.includes('MAJOR_MINOR='), 'docker-promote.yml must extract MAJOR_MINOR');
  assert.ok(promoteYml.includes('MAJOR='), 'docker-promote.yml must extract MAJOR');
  assert.match(promoteYml, /actions\/checkout@(?:v5|[0-9a-f]{40}\s+#\s*v5)\b/);
  assert.match(promoteYml, /PRIMARY_IMAGE:\s*xjogger\/mangaalpha/);
  assert.match(promoteYml, /LEGACY_IMAGE:\s*blacktal\/fake-komga-115/);
  assert.match(promoteYml, /secrets\.DOCKERHUB_XJOGGER_USERNAME/);
  assert.match(promoteYml, /secrets\.DOCKERHUB_XJOGGER_TOKEN/);
  assert.match(promoteYml, /secrets\.DOCKERHUB_USERNAME/);
  assert.match(promoteYml, /secrets\.DOCKERHUB_TOKEN/);
  assert.match(promoteYml, /scripts\/sync-dockerhub-readme\.py/);
  assert.match(promoteYml, /docker\/DOCKERHUB_README\.md/);
  assert.match(promoteYml, /docker\/DOCKERHUB_LEGACY_README\.md/);

  // Atomic 3-floating-tag binding (:latest, :MAJOR_MINOR, :MAJOR) for both repos
  for (const tagExpr of [
    '--tag "${PRIMARY_IMAGE}:latest"',
    '--tag "${PRIMARY_IMAGE}:${MAJOR_MINOR}"',
    '--tag "${PRIMARY_IMAGE}:${MAJOR}"',
    '--tag "${LEGACY_IMAGE}:latest"',
    '--tag "${LEGACY_IMAGE}:${MAJOR_MINOR}"',
    '--tag "${LEGACY_IMAGE}:${MAJOR}"',
  ]) {
    assert.ok(promoteYml.includes(tagExpr), `docker-promote.yml missing floating tag binding ${tagExpr}`);
  }
  assert.ok(
    promoteYml.includes('for floating_tag in latest "${MAJOR_MINOR}" "${MAJOR}"; do'),
    'docker-promote.yml must inspect and cmp -s all three floating tags'
  );
  assert.ok(
    promoteYml.includes('cmp -s primary-release-index.json "${out}"'),
    'docker-promote.yml must cmp -s primary floating tags against release index'
  );
  assert.ok(
    promoteYml.includes('cmp -s legacy-release-index.json "${out}"'),
    'docker-promote.yml must cmp -s legacy floating tags against release index'
  );

  // All 6 floating tag promotions + cmp -s must complete BEFORE live Docker Hub README syncs
  const primaryPromoteIdx = promoteYml.indexOf('--tag "${PRIMARY_IMAGE}:latest"');
  const legacyPromoteIdx = promoteYml.indexOf('--tag "${LEGACY_IMAGE}:latest"');
  const dualCmpIdx = promoteYml.indexOf('cmp -s "primary-${floating_tag}-index.json" "${out}"');
  const primarySyncIdx = promoteYml.indexOf('Sync Docker Hub README (xjogger/mangaalpha)');
  const legacySyncIdx = promoteYml.indexOf('Sync Docker Hub README (blacktal/fake-komga-115)');
  assert.ok(primaryPromoteIdx > 0 && legacyPromoteIdx > primaryPromoteIdx, 'primary floating tags must promote before legacy floating tags');
  assert.ok(dualCmpIdx > legacyPromoteIdx, 'must verify primary and legacy floating tag indexes match');
  assert.ok(primarySyncIdx > dualCmpIdx, 'primary README sync must run after all floating tags are promoted and verified');
  assert.ok(legacySyncIdx > primarySyncIdx, 'legacy README sync must run after primary README sync');
  assert.match(promoteYml, /::warning::Failed to sync primary Docker Hub README/);
  assert.match(promoteYml, /::warning::Failed to sync legacy Docker Hub README/);
});

test('Dockerfile, README.md, and docs/RELEASING.md preserve runtime compatibility and document dual repos', () => {
  const dockerfile = readRepoFile('Dockerfile');
  assert.match(dockerfile, /org\.opencontainers\.image\.url="https:\/\/malpha\.cc"/);
  assert.match(dockerfile, /\/usr\/local\/bin\/fake-komga-115/);
  assert.match(dockerfile, /ENTRYPOINT \["fake-komga-115"\]/);
  assert.match(dockerfile, /FK115_DATA_DIR=\/data/);
  assert.match(dockerfile, /VOLUME \["\/data"\]/);
  // reader-build compiles bubble_core.wasm via clang/lld before build-reader.sh; runtime alpine stage stays zero-bloat
  const readerBuildStage = dockerfile.split(/^FROM\s+/m)[1] || '';
  const runtimeStage = dockerfile.split(/^FROM\s+alpine:/m)[1] || '';
  assert.match(readerBuildStage, /\bclang\b[\s\S]*\blld\b/);
  assert.match(readerBuildStage, /bash scripts\/build-bubble-wasm\.sh[\s\S]*bash scripts\/build-reader\.sh/);
  assert.equal(/\bclang\b|\blld\b/.test(runtimeStage), false, 'runtime alpine stage must not install clang/lld');

  const buildinfo = readRepoFile('internal/buildinfo/buildinfo.go');
  const versionMatch = buildinfo.match(/var\s+Version\s*=\s*"(v\d+\.\d+\.\d+)"/);
  assert.ok(versionMatch, 'internal/buildinfo/buildinfo.go must declare semver Version');
  const escapedVersion = versionMatch[1].replace(/[.*+?^${}()|[\]\\]/g, '\\$&');

  const readme = readRepoFile('README.md');
  assert.match(readme, /--name mangaalpha/);
  assert.match(readme, /-v mangaalpha-data:\/data/);
  assert.match(readme, new RegExp(`xjogger\\/mangaalpha:${escapedVersion}`));
  assert.match(readme, /v3\.8\.0/);
  assert.match(readme, /blacktal\/fake-komga-115/);

  const releasing = readRepoFile('docs/RELEASING.md');
  assert.match(releasing, /xjogger\/mangaalpha/);
  assert.match(releasing, /blacktal\/fake-komga-115/);
  assert.match(releasing, /docker\/DOCKERHUB_README\.md/);
  assert.match(releasing, /docker\/DOCKERHUB_LEGACY_README\.md/);
  assert.match(releasing, /public/);
});

test('OpenSSF supply-chain gates: zero top-level write permissions, 100% 40-char SHA action pins, exact node-version, and @sha256 Dockerfile FROM pins', () => {
  const workflowsDir = path.join(repoRoot, '.github/workflows');
  const workflowFiles = fs
    .readdirSync(workflowsDir)
    .filter(name => /\.(?:yml|yaml)$/.test(name))
    .sort();
  assert.ok(workflowFiles.length >= 8, `expected at least 8 workflow files, found ${workflowFiles.length}`);

  const topLevelWriteViolations = [];
  const unpinnedActionViolations = [];
  const floatingNodeViolations = [];
  let totalExternalUses = 0;

  for (const fileName of workflowFiles) {
    const relPath = `.github/workflows/${fileName}`;
    const content = readRepoFile(relPath);
    const lines = content.split(/\r?\n/);

    // 1. Top-level permissions: block must exist and must never grant any ": write" or "write-all".
    let foundTopPermissions = false;
    let inTopPermissions = false;
    for (let i = 0; i < lines.length; i += 1) {
      const line = lines[i];
      if (/^permissions\s*:/.test(line)) {
        foundTopPermissions = true;
        const inlineVal = line.replace(/^permissions\s*:/, '').replace(/#.*$/, '').trim();
        if (inlineVal) {
          if (/\bwrite\b/i.test(inlineVal)) {
            topLevelWriteViolations.push(`${relPath}:${i + 1}: ${line.trim()}`);
          }
          inTopPermissions = false;
        } else {
          inTopPermissions = true;
        }
        continue;
      }
      if (inTopPermissions) {
        if (/^\s*$/.test(line) || /^\s*#/.test(line)) {
          continue;
        }
        if (!/^[ \t]+/.test(line)) {
          inTopPermissions = false;
        } else {
          const uncommented = line.replace(/#.*$/, '');
          if (/:\s*write\b/i.test(uncommented)) {
            topLevelWriteViolations.push(`${relPath}:${i + 1}: ${line.trim()}`);
          }
        }
      }
    }
    assert.equal(foundTopPermissions, true, `${relPath} must define top-level permissions:`);

    // 2. Every external uses: (excluding local ./) must pin a 40-char lowercase hex SHA + version comment.
    for (let i = 0; i < lines.length; i += 1) {
      const line = lines[i];
      if (/^\s*#/.test(line)) continue;
      const usesMatch = line.match(/^\s*(?:-\s*)?uses:\s*(.+)$/);
      if (usesMatch) {
        const rawSpec = usesMatch[1].trim();
        if (/^["']?\.\//.test(rawSpec)) {
          continue;
        }
        totalExternalUses += 1;
        if (!/^[A-Za-z0-9_.-]+\/[A-Za-z0-9_./-]+@[0-9a-f]{40}\s+#\s*\S+/.test(rawSpec)) {
          unpinnedActionViolations.push(`${relPath}:${i + 1}: ${rawSpec}`);
        }
      }

      const nodeMatch = line.match(/^\s*node-version:\s*["']?([^"'\s#]+)["']?/);
      if (nodeMatch && !/^\d+\.\d+\.\d+$/.test(nodeMatch[1])) {
        floatingNodeViolations.push(`${relPath}:${i + 1}: node-version=${nodeMatch[1]}`);
      }
    }
  }

  assert.deepEqual(
    topLevelWriteViolations,
    [],
    `top-level permissions must not contain ": write":\n${topLevelWriteViolations.join('\n')}`
  );
  assert.ok(totalExternalUses >= 40, `expected at least 40 external uses: entries, got ${totalExternalUses}`);
  assert.deepEqual(
    unpinnedActionViolations,
    [],
    `all external workflow actions must pin 40-char lowercase SHA + version comment:\n${unpinnedActionViolations.join('\n')}`
  );
  assert.deepEqual(
    floatingNodeViolations,
    [],
    `all workflow node-version entries must pin exact X.Y.Z semver:\n${floatingNodeViolations.join('\n')}`
  );

  // Explicitly ensure docker.yml downgraded top-level actions: write -> actions: read
  const dockerYml = readRepoFile('.github/workflows/docker.yml');
  assert.match(dockerYml, /^permissions:\r?\n\s+contents:\s*read\r?\n\s+actions:\s*read\b/m);

  // 3. All Dockerfile FROM lines must pin @sha256:<64hex> and forbid ${...} interpolation.
  const dockerfile = readRepoFile('Dockerfile');
  const fromViolations = [];
  let fromCount = 0;
  for (const [idx, rawLine] of dockerfile.split(/\r?\n/).entries()) {
    const trimmed = rawLine.trim();
    if (!/^FROM\s+/i.test(trimmed)) continue;
    fromCount += 1;
    if (/\$\{[^}]+\}/.test(trimmed)) {
      fromViolations.push(`Dockerfile:${idx + 1}: forbidden \${...} interpolation in "${trimmed}"`);
      continue;
    }
    const tokens = trimmed.split(/\s+/).slice(1);
    let imageRef = '';
    for (const token of tokens) {
      if (token.startsWith('--')) continue;
      imageRef = token;
      break;
    }
    if (!/^[a-z0-9./_-]+:[A-Za-z0-9._-]+@sha256:[0-9a-f]{64}$/.test(imageRef)) {
      fromViolations.push(`Dockerfile:${idx + 1}: unpinned FROM image "${imageRef}" in "${trimmed}"`);
    }
  }
  assert.equal(fromCount, 3, `expected 3 FROM stages in Dockerfile, got ${fromCount}`);
  assert.deepEqual(
    fromViolations,
    [],
    `all Dockerfile FROM lines must pin tag@sha256:<64hex> without \${...}:\n${fromViolations.join('\n')}`
  );
});
