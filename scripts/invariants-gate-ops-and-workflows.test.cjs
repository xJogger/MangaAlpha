'use strict';

const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const {
  REPO_ROOT,
  readAbsText,
  readAbsBytes,
  readRepoText,
  readRepoBytes,
  repoFileExists,
  readInvariantsLedger,
  stripCLikeComments,
  extractBalancedDelimited,
  extractBalancedBlockFrom,
  listSourceFilesRecursive,
} = require('./helpers/invariants-gate-harness.cjs');

test('invariant: §6.8 Android updater FileProvider path, §6.4 download chunk limits, ZipFile probe, and §6.2 port-switch schedulePoll', () => {
  const filePathsXml = readRepoText('android/app/src/main/res/xml/file_paths.xml');
  assert.match(filePathsXml, /<cache-path\s+name="updates"\s+path="updates\/"\s*\/>/, 'file_paths.xml must retain updates/ cache-path for FileProvider APK installs');
  assert.match(filePathsXml, /<external-path\s+name="public_downloads"\s+path="Download\/MangaAlpha\/"\s*\/>/, 'file_paths.xml must retain public_downloads external-path for API 23-28 FileProvider download URIs');
  for (const rel of ['android/app/src/main/java/io/github/xjogger/fakekomga115/updater/GitHubApkUpdater.java', 'android/app/src/standard/java/io/github/xjogger/fakekomga115/ReaderService.java']) {
    assert.equal(/cleanupStaleApks\([^;]*,\s*0L\s*\)/.test(readRepoText(rel)), false, `${rel} must NOT wipe cache/updates with maxAge=0L before download`);
  }
  const probeSrc = readRepoText('android/app/src/main/java/io/github/xjogger/fakekomga115/shell/EinkDeviceProbe.kt');
  assert.match(probeSrc, /\bZipFile\s*\(/, 'EinkDeviceProbe.kt must use ZipFile random access for APK/JAR scanning');
  assert.equal(/\bZipInputStream\b/.test(probeSrc), false, 'EinkDeviceProbe.kt must not use sequential ZipInputStream');
  assert.match(probeSrc, /SystemClock\.elapsedRealtime\(\)\s*>=\s*deadlineMs/, 'EinkDeviceProbe.kt collectServiceGetters must check SystemClock.elapsedRealtime() >= deadlineMs');
  const settingsModule = readRepoText('internal/httpserver/static/ui/src/45-admin-settings-users.js');
  assert.equal(/const\s+fallbackTimer\s*=\s*setTimeout\(/.test(settingsModule), false, '45-admin-settings-users.js must route port-switch probe through schedulePoll/routeSeq without bare fallbackTimer');
  assert.match(settingsModule, /schedulePoll\(fn,\s*ms,\s*probeRouteSeq\)/, '45-admin-settings-users.js port-switch probe must bind routeSeq via schedulePoll');
  const parseMulInt = (m, label) => { assert.ok(m, `missing ${label}`); return m[1].replace(/_/g, '').split('*').reduce((a, p) => a * Number(p.trim()), 1); };
  const jsBridge = readRepoText('internal/httpserver/static/ui/src/03-android-download-bridge.js');
  const ktBridge = readRepoText('android/app/src/standard/java/io/github/xjogger/fakekomga115/shell/WebViewDownloadBridge.kt');
  const jsRawChunk = parseMulInt(jsBridge.match(/\bBLOB_RAW_CHUNK_BYTES\s*=\s*([0-9_*\s]+);/), 'BLOB_RAW_CHUNK_BYTES');
  const ktMaxChunk = parseMulInt(ktBridge.match(/\bMAX_BLOB_CHUNK_BYTES\s*=\s*([0-9_*\s]+)/), 'MAX_BLOB_CHUNK_BYTES');
  const ktMaxB64 = parseMulInt(ktBridge.match(/\bMAX_BASE64_CHUNK_CHARS\s*=\s*([0-9_*\s]+)/), 'MAX_BASE64_CHUNK_CHARS');
  const jsB64Len = Math.ceil(jsRawChunk / 3) * 4;
  assert.ok(jsRawChunk > 0 && jsRawChunk % 3 === 0 && jsB64Len <= ktMaxChunk && jsB64Len <= ktMaxB64, `§6.4 JS chunk ${jsRawChunk} (base64=${jsB64Len}) must fit within Android MAX_BLOB_CHUNK_BYTES=${ktMaxChunk} and MAX_BASE64_CHUNK_CHARS=${ktMaxB64}`);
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
    const codeOnly = stripCLikeComments(readAbsText(filePath));
    for (const { name, re } of forbiddenSourcePatterns) {
      assert.equal(
        re.test(codeOnly),
        false,
        `${rel} violates §6.12 minSdk 23 / zero-WebView / monochrome gate (found forbidden ${name})`
      );
    }
  }

  const updaterRaw = readRepoText(
    'android/app/src/main/java/io/github/xjogger/fakekomga115/updater/GitHubApkUpdater.java'
  );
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
  const verifierRel = 'android/app/src/main/java/io/github/xjogger/fakekomga115/updater/Ed25519Verifier.java';
  assert.equal(repoFileExists(verifierRel), true, 'Ed25519Verifier.java must exist under android updater package');
  const verifierCode = stripCLikeComments(readRepoText(verifierRel));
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
    readRepoText('tests/contracts/release_signing/ed25519_verification_vectors.golden.json')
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

  const appMk = readRepoText('android/app/src/main/jni/Application.mk').replace(/#[^\n]*/g, '');
  assert.match(appMk, /^\s*APP_PLATFORM\s*:=\s*android-23\s*$/m);
  assert.match(appMk, /^\s*APP_STL\s*:=\s*none\s*$/m);

  const androidMk = readRepoText('android/app/src/main/jni/Android.mk').replace(/#[^\n]*/g, '');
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
    const iconRel = `android/app/src/eink/res/mipmap-${density}/ic_launcher.png`;
    assert.equal(repoFileExists(iconRel), true, `missing e-ink launcher icon: mipmap-${density}/ic_launcher.png`);
    const buf = readRepoBytes(iconRel);
    assert.ok(buf.length >= 26);
    assert.equal(buf.subarray(0, 8).equals(pngMagic), true);
    assert.equal(buf.subarray(12, 16).toString('ascii'), 'IHDR');
    assert.equal(buf.readUInt32BE(16), size);
    assert.equal(buf.readUInt32BE(20), size);
  }

  for (const pemName of ['isrg_root_x1.pem', 'isrg_root_x2.pem', 'gts_root_r1.pem', 'gts_root_r4.pem']) {
    const pemRel = path.join('android/app/src/main/resources/io/github/xjogger/fakekomga115/shell', pemName);
    assert.equal(repoFileExists(pemRel), true, `missing bundled CA resource: ${pemName}`);
    const pem = readRepoText(pemRel);
    assert.match(pem, /-----BEGIN CERTIFICATE-----/);
    assert.match(pem, /-----END CERTIFICATE-----/);
  }

  const refreshSrc = stripCLikeComments(
    readRepoText('android/app/src/main/java/io/github/xjogger/fakekomga115/reader/ui/EinkRefreshHelper.kt')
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
  const gitignore = readRepoText('.gitignore');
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
    assert.ok(repoFileExists(rel), `real-bubble suite file must exist: ${rel}`);
    const content = readRepoText(rel);
    for (const { re, label } of privateChecks) {
      assert.equal(re.test(content), false, `${rel} must not contain ${label}`);
    }
  }
});

test('invariant: §6.13/§6.14 WP4 dual-layer pre-push/receipts & WP5 5A zero-tolerance ratchet contracts and section headings', () => {
  const invariantsDoc = readInvariantsLedger();
  assert.match(invariantsDoc, /^###\s+6\.13\s+/m, 'docs/invariants/ must define §6.13 section heading');
  assert.match(invariantsDoc, /^###\s+6\.14\s+/m, 'docs/invariants/ must define §6.14 section heading');

  const testYml = readRepoText('.github/workflows/test.yml');
  assert.match(testYml, /python3 scripts\/privacy-history-scan\.py --working-tree/);
  assert.equal(/^\s*schedule\s*:/m.test(testYml), false, 'test.yml must not declare schedule/cron triggers');

  const gatesPy = readRepoText('scripts/compute-required-gates.py');
  assert.match(gatesPy, /python3 scripts\/privacy-history-scan\.py --working-tree/);
  assert.match(gatesPy, /"--no-renames",\s*"-z",\s*"--name-only"/);
  assert.equal(
    /add_argument\(\s*["']--record-receipt["']/.test(gatesPy),
    false,
    'compute-required-gates.py must NOT reintroduce --record-receipt CLI backdoor'
  );

  const attestPy = readRepoText('scripts/lib/gate_attestation.py');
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

  const privacyPy = readRepoText('scripts/privacy-history-scan.py');
  assert.match(privacyPy, /"-c",\s*"core\.quotePath=false"/);
  assert.match(privacyPy, /def decode_bytes_for_scan\(/);
  const binExtStart = privacyPy.indexOf('BINARY_EXTENSIONS');
  assert.ok(binExtStart >= 0);
  const binExtBlock = extractBalancedDelimited(privacyPy, privacyPy.indexOf('{', binExtStart), '{', '}');
  assert.ok(binExtBlock, 'BINARY_EXTENSIONS set block must be balanced');
  assert.equal(/"\.db"|"\.sqlite"|"\.sqlite3"/.test(binExtBlock), false, 'SQLite DB extensions must NOT be skipped in BINARY_EXTENSIONS');

  const prePush = readRepoText('scripts/git-hooks/pre-push');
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
    const runnerSrc = readRepoText(runnerRel);
    assert.ok(runnerSrc.includes('START_HEAD_SHA='), `${runnerRel} must capture START_HEAD_SHA before execution`);
    assert.ok(runnerSrc.includes('END_HEAD_SHA='), `${runnerRel} must verify END_HEAD_SHA before attesting`);
    assert.ok(runnerSrc.includes('--commit "${START_HEAD_SHA}"'), `${runnerRel} must pass --commit "\${START_HEAD_SHA}" explicitly`);
  }

  const goRaceSh = readRepoText('scripts/go-test-race.sh');
  assert.match(goRaceSh, /status --porcelain --untracked-files=normal/);

  const suiteSh = readRepoText('scripts/verify-real-bubble-suite.sh');
  assert.match(suiteSh, /validate_record_receipt_preconditions/);
  assert.match(suiteSh, /status --porcelain --untracked-files=normal/);

  const ratchetPy = readRepoText('scripts/lib/real_bubble_ratchet.py');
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

// ---------------------------------------------------------------------------
// B-Tree Invariants Ledger, Anchor Ref-Count GC & Tombstone Lifecycle Gate
// ---------------------------------------------------------------------------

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
  if (!norm.startsWith('scripts/') || norm.startsWith('scripts/helpers/')) return false;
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
        const src = readAbsText(full);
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
          const dirRel = path.relative(repoRoot, full).replace(/\\/g, '/');
          if (dirRel === 'scripts/helpers' || ['testdata', 'node_modules', '__pycache__', 'build'].includes(entry.name)) continue;
          walkScripts(full);
        } else if (entry.isFile()) {
          const relSlash = path.relative(repoRoot, full).replace(/\\/g, '/');
          if (!isInvariantAnchorOpsScriptFileNode(relSlash)) continue;
          const src = readAbsText(full);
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
  const overviewBuf = readRepoBytes('docs/INVARIANTS.md');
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
    const buf = readAbsBytes(path.join(shardsDir, name));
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

  assert.equal(repoFileExists('docs/INVARIANTS_RETIRED.md'), true, 'docs/INVARIANTS_RETIRED.md must exist');
  const retiredText = readRepoText('docs/INVARIANTS_RETIRED.md').replace(/\r\n/g, '\n');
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
    const text = readRepoText(rel).replace(/\r\n/g, '\n');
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
