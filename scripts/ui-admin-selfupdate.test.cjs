'use strict';

const test = require('node:test');
const assert = require('node:assert/strict');
const {
  bootSpaHarness,
  createSpaHarness,
  mockResponse,
  createDeferred,
} = require('./lib/spa-test-harness.cjs');
const {
  JOBS_LIST_ENDPOINTS,
  createDefaultAdminApi,
  confirmDialog,
} = require('./helpers/ui-admin-test-helpers.cjs');

// ---------------------------------------------------------------------------
// 1. Self-Update Banner, Settings Card, Confirm Modal, Busy State & Polling
// ---------------------------------------------------------------------------

test('self-update settings card and top banner visibility matrix across standalone, docker, read-only, Android, and busy states', async (t) => {
  // 1. Supported standalone layout with update
  const hSupported = await bootSpaHarness({
    url: '/admin?tab=settings',
    onApi: createDefaultAdminApi({
      updateStatus: {
        currentVersion: 'v3.4.0',
        latestVersion: 'v3.5.0',
        hasUpdate: true,
        platform: 'linux/amd64',
        assetName: 'mangaalpha_v3.5.0_linux_amd64.tar.gz',
        assetUrl: 'https://github.com/xJogger/MangaAlpha/releases/download/v3.5.0/mangaalpha_v3.5.0_linux_amd64.tar.gz',
        assetSize: 20480000,
        releaseNotes: '## What is new\n- One-click self update',
        selfUpdateSupported: true,
        selfUpdateLayout: 'standalone',
        selfUpdateState: 'idle',
        dbSizeBytes: 1234567,
        backupFreeBytes: 9876543210,
        backupSpaceKnown: true,
      },
    }),
  });
  t.after(() => hSupported.dispose());

  hSupported.assertNodePresent('#upd-apply-btn', 'expected #upd-apply-btn when supported');
  hSupported.assertNodePresent('#upd-banner-apply', 'expected #upd-banner-apply in top banner');
  hSupported.assertNodeAbsent('#upd-self-update-reason', 'reason box must be absent when supported');
  const tabBody = hSupported.assertNodePresent('#admin-tab-body');
  assert.ok(
    tabBody.textContent.includes('手动下载 mangaalpha_v3.5.0_linux_amd64.tar.gz'),
    'manual download link must remain visible alongside one-click self-update',
  );
  const dlLink = hSupported.assertNodePresent('a[href="https://github.com/xJogger/MangaAlpha/releases/download/v3.5.0/mangaalpha_v3.5.0_linux_amd64.tar.gz"]');
  assert.ok(dlLink.textContent.includes('手动下载 mangaalpha_v3.5.0_linux_amd64.tar.gz'));

  // 2. Docker unsupported hides self-update button, shows clear reason + docker pull command + copy works
  const hDocker = await bootSpaHarness({
    url: '/admin?tab=settings',
    onApi: createDefaultAdminApi({
      updateStatus: {
        currentVersion: 'v3.4.0',
        latestVersion: 'v3.5.0',
        hasUpdate: true,
        platform: 'linux/amd64',
        inDocker: true,
        dockerCommand: 'docker pull blacktal/fake-komga-115:v3.5.0',
        selfUpdateSupported: false,
        selfUpdateLayout: 'docker',
        selfUpdateState: 'idle',
        selfUpdateReason: '当前运行在 Docker 容器中，请使用 docker pull 拉取新镜像升级',
      },
    }),
  });
  t.after(() => hDocker.dispose());

  hDocker.assertNodeAbsent('#upd-apply-btn');
  hDocker.assertNodeAbsent('#upd-banner-apply');
  const dockerReason = hDocker.assertNodePresent('#upd-self-update-reason');
  assert.match(dockerReason.textContent, /docker pull/);
  assert.match(hDocker.assertNodePresent('#admin-tab-body').textContent, /docker pull blacktal\/fake-komga-115:v3\.5\.0/);
  await hDocker.click('#upd-copy-docker');
  assert.deepEqual(hDocker.clipboardWrites, ['docker pull blacktal/fake-komga-115:v3.5.0']);

  // 3. Read-only directory unsupported hides self-update button and shows reason
  const hRO = await bootSpaHarness({
    url: '/admin?tab=settings',
    onApi: createDefaultAdminApi({
      updateStatus: {
        currentVersion: 'v3.4.0',
        latestVersion: 'v3.5.0',
        hasUpdate: true,
        platform: 'linux/amd64',
        assetName: 'mangaalpha_v3.5.0_linux_amd64.tar.gz',
        assetUrl: 'https://github.com/xJogger/MangaAlpha/releases/download/v3.5.0/mangaalpha_v3.5.0_linux_amd64.tar.gz',
        selfUpdateSupported: false,
        selfUpdateLayout: 'standalone',
        selfUpdateState: 'idle',
        selfUpdateReason: '目标安装目录或软链接目录无写权限（或处于只读文件系统），请调整目录权限或手动替换升级',
      },
    }),
  });
  t.after(() => hRO.dispose());

  hRO.assertNodeAbsent('#upd-apply-btn');
  hRO.assertNodeAbsent('#upd-banner-apply');
  assert.match(hRO.assertNodePresent('#upd-self-update-reason').textContent, /无写权限/);

  // 4. Android UA hides desktop self-update buttons and links to /__android/settings
  const hAndroid = await bootSpaHarness({
    url: '/admin?tab=settings',
    userAgent: 'Mozilla/5.0 FK115Android/4.5.0',
    onApi: createDefaultAdminApi({
      updateStatus: {
        currentVersion: 'v4.4.0',
        latestVersion: 'v4.5.0',
        hasUpdate: true,
        platform: 'android/arm64',
        selfUpdateSupported: true,
        selfUpdateLayout: 'android',
        selfUpdateState: 'idle',
      },
    }),
  });
  t.after(() => hAndroid.dispose());

  hAndroid.assertNodeAbsent('#upd-apply-btn');
  hAndroid.assertNodeAbsent('#upd-banner-apply');
  hAndroid.assertNodePresent('#admin-update-banner a[href="/__android/settings"]');
  hAndroid.assertNodePresent('#admin-tab-body a[href="/__android/settings"]');

  // 5. Busy self-update state disables action buttons and switches top banner to progress mode
  const hBusy = await bootSpaHarness({
    url: '/admin?tab=settings',
    onApi: createDefaultAdminApi({
      updateStatus: {
        currentVersion: 'v4.4.0',
        latestVersion: 'v4.5.0',
        hasUpdate: true,
        platform: 'linux/amd64',
        selfUpdateSupported: true,
        selfUpdateLayout: 'standalone',
        selfUpdateState: 'downloading',
        selfUpdateTargetVersion: 'v4.5.0',
        selfUpdateProgressBytes: 2048,
        selfUpdateTotalBytes: 8192,
        selfUpdateMessage: '正在下载 v4.5.0 更新包…',
      },
    }),
  });
  t.after(() => hBusy.dispose());

  assert.equal(hBusy.MA.admin.isSelfUpdateBusyState('downloading'), true);
  assert.equal(hBusy.MA.admin.isSelfUpdateBusyState('restarting'), true);
  assert.equal(hBusy.MA.admin.isSelfUpdateBusyState('idle'), false);
  const busyApplyBtn = hBusy.assertNodePresent('#upd-apply-btn');
  assert.equal(busyApplyBtn.disabled, true, 'apply button must be disabled while busy');
  assert.equal(busyApplyBtn.textContent, '升级进行中…');
  assert.equal(hBusy.assertNodePresent('#upd-check-now').disabled, true, 'check-now must be disabled while busy');
  hBusy.assertNodeAbsent('#upd-banner-apply');
  hBusy.assertNodeAbsent('#upd-banner-dismiss');
  const busyBanner = hBusy.assertNodePresent('#admin-update-banner');
  assert.match(busyBanner.textContent, /升级进行中/);
  hBusy.assertNodePresent('#upd-banner-detail');
  assert.match(hBusy.assertNodePresent('#upd-self-progress-box').textContent, /25%/);
});

test('self-update confirm modal defaults backupDb unchecked, warns on low space, polls through restart without error toast, reloads on target version, and surfaces failed state', async (t) => {
  let phase = 'idle';
  let healthCalls = 0;

  const h = await bootSpaHarness({
    url: '/admin?tab=settings',
    onApi: createDefaultAdminApi({
      updateStatus: () => {
        if (phase === 'idle') {
          return {
            currentVersion: 'v3.4.0',
            latestVersion: 'v3.5.0',
            hasUpdate: true,
            platform: 'linux/amd64',
            releaseNotes: 'Fix bugs\nAdd self-update',
            selfUpdateSupported: true,
            selfUpdateLayout: 'symlink_current',
            selfUpdateState: 'idle',
            dbSizeBytes: 512000,
            backupFreeBytes: 1000000000,
            backupSpaceKnown: true,
          };
        }
        if (phase === 'restarting') {
          return {
            currentVersion: 'v3.4.0',
            latestVersion: 'v3.5.0',
            selfUpdateState: 'restarting',
            selfUpdateTargetVersion: 'v3.5.0',
            selfUpdateMessage: '正在平滑重启并切换至 v3.5.0…',
          };
        }
        return {
          currentVersion: 'v3.5.0',
          latestVersion: 'v3.5.0',
          hasUpdate: false,
          selfUpdateSupported: true,
          selfUpdateLayout: 'symlink_current',
          selfUpdateState: 'idle',
        };
      },
      custom: (req) => {
        if (req.pathname === '/admin/api/update/apply' && req.method === 'POST') {
          phase = 'restarting';
          return {
            currentVersion: 'v3.4.0',
            latestVersion: 'v3.5.0',
            hasUpdate: true,
            selfUpdateSupported: true,
            selfUpdateLayout: 'symlink_current',
            selfUpdateState: 'downloading',
            selfUpdateTargetVersion: 'v3.5.0',
            selfUpdateProgressBytes: 1024,
            selfUpdateTotalBytes: 4096,
            selfUpdateMessage: '正在下载 v3.5.0 更新包…',
          };
        }
        if (req.pathname === '/health' && req.method === 'GET') {
          healthCalls += 1;
          if (healthCalls === 1) {
            throw new Error('Failed to fetch');
          }
          phase = 'upgraded';
          return { status: 'ok' };
        }
        return undefined;
      },
    }),
  });
  t.after(() => h.dispose());

  await h.click('#upd-apply-btn');

  const cb = h.assertNodePresent('#upd-backup-db-checkbox', 'expected backupDb checkbox inside confirmation modal');
  assert.equal(cb.checked, false, 'backupDb checkbox must default to unchecked');
  const spaceHint = h.assertNodePresent('#upd-backup-space-hint');
  assert.match(spaceHint.textContent, /500\.0 KB/, 'must show formatted DB size');
  assert.match(spaceHint.textContent, /953\.7 MB/, 'must show formatted free space');
  h.assertNodeAbsent('#upd-backup-space-warn', 'sufficient disk space must not show low-space warning');

  await h.click('#upd-confirm-submit');

  const applyCall = h.requests.find((r) => r.pathname === '/admin/api/update/apply' && r.method === 'POST');
  assert.ok(applyCall, 'expected POST /admin/api/update/apply');
  assert.deepEqual(applyCall.body, { version: 'v3.5.0', backupDb: false });
  assert.equal(applyCall.getHeader('X-FK115-UI'), '1');
  assert.equal(applyCall.getHeader('X-FK115-User-Id'), 'u-admin');
  h.assertNodeAbsent('#modal-backdrop', 'confirm modal must close after apply accepted');
  assert.equal(h.assertNodePresent('#upd-apply-btn').disabled, true, 'apply button must disable once tracking starts');

  // Tick 1 (600ms): poll status -> receives 'restarting', switches to /health probe
  await h.advanceTime(600);
  assert.equal(h.MA.state.selfUpdateTracker.phase, 'restarting');
  assert.equal(healthCalls, 0);

  // Tick 2 (800ms): /health throws 'Failed to fetch' -> tolerated silently with NO error toast
  await h.advanceTime(800);
  assert.equal(healthCalls, 1);
  assert.equal(h.toastHistory.some((x) => x.kind === 'error'), false, 'transient disconnect during restart must not show error toast');

  // Tick 3 (800ms): /health returns 200 ok -> verifies currentVersion === v3.5.0 -> ok toast & stops polling
  await h.advanceTime(800);
  assert.equal(healthCalls, 2);
  assert.ok(h.toastHistory.some((x) => x.kind === 'ok' && x.text.includes('已升级至 v3.5.0')), 'must toast upgrade success');
  assert.equal(h.MA.state.selfUpdateTracker.active, false);
  assert.equal(h.MA.state.pollFn, null, 'polling must stop once upgrade completes');
  assert.equal(h.window.location.reloadCalls, 0, 'reload must wait for 700ms grace timer');

  // Tick 4 (700ms): scheduled reload fires
  await h.advanceTime(700);
  assert.equal(h.window.location.reloadCalls, 1, 'page must reload after upgrade completes');

  // Low-space warning + backupDb=true + failed self-update state
  let failedApplied = false;
  const hFail = await bootSpaHarness({
    url: '/admin?tab=settings',
    onApi: createDefaultAdminApi({
      updateStatus: () => (failedApplied
        ? {
          currentVersion: 'v3.4.0',
          latestVersion: 'v3.5.0',
          hasUpdate: true,
          selfUpdateSupported: true,
          selfUpdateLayout: 'standalone',
          selfUpdateState: 'failed',
          selfUpdateError: 'SHA-256 校验失败',
        }
        : {
          currentVersion: 'v3.4.0',
          latestVersion: 'v3.5.0',
          hasUpdate: true,
          platform: 'linux/amd64',
          selfUpdateSupported: true,
          selfUpdateLayout: 'standalone',
          selfUpdateState: 'idle',
          dbSizeBytes: 200 * 1024 * 1024,
          backupFreeBytes: 50 * 1024 * 1024,
          backupSpaceKnown: true,
        }),
      custom: (req) => {
        if (req.pathname === '/admin/api/update/apply' && req.method === 'POST') {
          failedApplied = true;
          return {
            currentVersion: 'v3.4.0',
            latestVersion: 'v3.5.0',
            hasUpdate: true,
            selfUpdateSupported: true,
            selfUpdateState: 'verifying',
            selfUpdateTargetVersion: 'v3.5.0',
          };
        }
        return undefined;
      },
    }),
  });
  t.after(() => hFail.dispose());

  await hFail.click('#upd-apply-btn');
  hFail.assertNodePresent('#upd-backup-space-warn', 'low disk space must render warning in confirm modal');
  await hFail.change('#upd-backup-db-checkbox', true);
  await hFail.click('#upd-confirm-submit');
  const failApplyCall = hFail.requests.find((r) => r.pathname === '/admin/api/update/apply' && r.method === 'POST');
  assert.ok(failApplyCall);
  assert.deepEqual(failApplyCall.body, { version: 'v3.5.0', backupDb: true });

  await hFail.advanceTime(600);
  assert.equal(hFail.MA.state.selfUpdateTracker.active, false);
  const dangerBox = hFail.assertNodePresent('#upd-self-progress-box.update-notice-danger');
  assert.match(dangerBox.textContent, /SHA-256 校验失败/);
  assert.ok(hFail.toastHistory.some((x) => x.kind === 'error' && x.text.includes('SHA-256 校验失败')));
});

test('restart 90s timeout starts at restarting even after prolonged download, verify, extract, backup, and install phases', async (t) => {
  let status = 'downloading';
  let healthChecks = 0;

  const h = await bootSpaHarness({
    url: '/admin?tab=settings',
    onApi: createDefaultAdminApi({
      updateStatus: () => ({
        currentVersion: 'v3.4.0',
        latestVersion: 'v3.5.0',
        hasUpdate: true,
        selfUpdateSupported: true,
        selfUpdateLayout: 'standalone',
        selfUpdateState: status,
        selfUpdateTargetVersion: 'v3.5.0',
      }),
      custom: (req) => {
        if (req.pathname === '/health') {
          healthChecks += 1;
          return mockResponse(503, { status: 'starting' });
        }
        return undefined;
      },
    }),
  });
  t.after(() => h.dispose());

  assert.equal(h.MA.state.selfUpdateTracker.active, true, 'booting into downloading state must start tracker');

  for (const phase of ['downloading', 'verifying', 'extracting', 'backing_up', 'installing']) {
    status = phase;
    await h.advanceTime(91_000);
    assert.equal(h.MA.state.selfUpdateTracker.active, true, `tracker must remain active during prolonged ${phase}`);
    assert.equal(h.MA.state.selfUpdateTracker.restartStartedAt, null, `restartStartedAt must stay null during ${phase}`);
    assert.equal(healthChecks, 0, `/health must not be probed during ${phase}`);
  }

  status = 'restarting';
  await h.advanceTime(700);
  const restartTs = h.MA.state.selfUpdateTracker.restartStartedAt;
  assert.equal(typeof restartTs, 'number', 'restartStartedAt must be stamped when entering restarting');
  assert.equal(h.MA.state.selfUpdateTracker.phase, 'restarting');

  await h.advanceTime(800);
  assert.equal(healthChecks, 1);
  assert.equal(h.MA.state.selfUpdateTracker.active, true);

  await h.advanceTime(91_000);
  assert.equal(h.MA.state.selfUpdateTracker.active, false, 'tracker must time out >90s after restarting began');
  assert.match(h.assertNodePresent('#upd-self-progress').textContent, /等待服务重启超时/);
});

test('update card and top banner hide one-click self-update when checksumsUnavailable is true and handle dismiss/undismiss', async (t) => {
  let dismissed = false;
  let checksumsUnavailable = true;

  const h = await bootSpaHarness({
    url: '/admin?tab=settings',
    onApi: createDefaultAdminApi({
      updateStatus: () => ({
        currentVersion: 'v4.4.0',
        latestVersion: 'v4.5.0',
        hasUpdate: true,
        dismissed,
        platform: 'linux/amd64',
        releaseUrl: 'https://github.com/xJogger/MangaAlpha/releases/tag/v4.5.0',
        checksumsUnavailable,
        selfUpdateSupported: true,
        selfUpdateLayout: 'standalone',
        selfUpdateState: 'idle',
        lastError: '已发现新版本，但校验文件下载受阻（代理或远端网关返回错误）',
      }),
      custom: (req) => {
        if (req.pathname === '/admin/api/update/config' && req.method === 'PUT') {
          dismissed = Boolean(req.body && req.body.dismissVersion);
          return {
            currentVersion: 'v4.4.0',
            latestVersion: 'v4.5.0',
            hasUpdate: true,
            dismissed,
            selfUpdateSupported: true,
            checksumsUnavailable,
          };
        }
        return undefined;
      },
    }),
  });
  t.after(() => h.dispose());

  // Both settings card AND top banner must hide one-click self-update when checksumsUnavailable is true
  h.assertNodeAbsent('#upd-apply-btn', 'settings card must hide self-update button when checksumsUnavailable');
  h.assertNodeAbsent('#upd-banner-apply', 'banner must hide one-click self-update button when checksumsUnavailable');
  h.assertNodePresent('#upd-banner-detail', 'banner must still show detail button');
  h.assertNodeAbsent('#upd-self-update-reason', 'should not duplicate generic reason box');

  const warnBanner = h.assertNodePresent('#upd-checksums-unavailable-banner');
  assert.match(warnBanner.textContent, /v4\.5\.0/);
  assert.match(warnBanner.textContent, /SHA256SUMS/);
  h.assertNodePresent('#upd-checksums-unavailable-banner a[href="https://github.com/xJogger/MangaAlpha/releases/tag/v4.5.0"]');

  // When checksums become available, banner renders #upd-banner-apply and dismiss/undismiss works
  checksumsUnavailable = false;
  h.MA.admin.paintAdminUpdateBanner({
    hasUpdate: true,
    latestVersion: 'v4.5.1',
    currentVersion: 'v4.5.0',
    selfUpdateSupported: true,
    checksumsUnavailable: false,
  });
  h.assertNodePresent('#upd-banner-apply', 'banner must show one-click self-update button when checksums are available');

  await h.click('#upd-banner-dismiss');
  const dismissCall = h.requests.find((r) => r.pathname === '/admin/api/update/config' && r.method === 'PUT');
  assert.ok(dismissCall, 'clicking banner dismiss must PUT /admin/api/update/config');
  assert.deepEqual(dismissCall.body, { dismissVersion: 'v4.5.1' });
  h.assertNodeAbsent('#upd-banner-apply', 'dismissed banner must clear');
});

// ---------------------------------------------------------------------------
// 2. Proxy Connectivity 3rd Probe & Stale routeSeq Protection
// ---------------------------------------------------------------------------

test('proxy connectivity test UI renders 3rd githubRelease probe result for both ok and failed states', async (t) => {
  let probeAttempt = 0;

  const h = await bootSpaHarness({
    url: '/admin?tab=bangumi',
    onApi: createDefaultAdminApi({
      custom: (req) => {
        if (req.pathname === '/admin/api/bangumi/status') {
          return { totalSeries: 10, matchedCount: 8, pendingCount: 1, unmatchedCount: 1, archive: { ready: true, subjectCount: 1000 } };
        }
        if (req.pathname === '/admin/api/libraries') return [];
        if (req.pathname === '/admin/api/bangumi/tracker') return {};
        if (req.pathname === '/admin/api/metadata/overview') return { repos: [], sources: [] };
        if (req.pathname === '/admin/api/bangumi/proxy/test' && req.method === 'POST') {
          probeAttempt += 1;
          if (probeAttempt === 1) {
            return {
              direct: true,
              api: { ok: true, latencyMs: 42 },
              archive: { ok: true, latencyMs: 88 },
              githubRelease: { ok: true, latencyMs: 123, detail: 'v4.5.0' },
            };
          }
          return {
            direct: false,
            proxyUrl: 'http://127.0.0.1:7890',
            api: { ok: true, latencyMs: 35 },
            archive: { ok: true, latencyMs: 65 },
            githubRelease: { ok: false, error: 'TLS handshake timeout' },
          };
        }
        return undefined;
      },
    }),
  });
  t.after(() => h.dispose());

  await h.click('#bgm-proxy-test');
  const probeBox = h.assertNodePresent('#bgm-proxy-probe-result');
  assert.match(probeBox.textContent, /api\.bgm\.tv.*42 ms/);
  assert.match(probeBox.textContent, /GitHub 离线库源.*88 ms/);
  assert.match(probeBox.textContent, /GitHub 发布页.*123 ms.*v4\.5\.0/);

  await h.input('#bgm-proxy-url', 'http://127.0.0.1:7890');
  await h.click('#bgm-proxy-test');
  const testCall = h.requests.filter((r) => r.pathname === '/admin/api/bangumi/proxy/test').at(-1);
  assert.ok(testCall);
  assert.deepEqual(testCall.body, { proxyUrl: 'http://127.0.0.1:7890' });
  assert.match(probeBox.textContent, /GitHub 发布页.*失败.*TLS handshake timeout/);
});

test('P1-C1: admin tabs, update banner, agent-auth, and self-update poller discard stale routeSeq responses without zombie polls or surprise reloads', async (t) => {
  // Case A: overview + update banner stale responses discarded after navigating to /libraries
  const overviewGate = createDeferred();
  const bannerGate = createDeferred();
  const hOverview = createSpaHarness({
    url: '/admin?tab=overview',
    onApi: createDefaultAdminApi({
      updateStatus: () => bannerGate.promise,
      custom: (req) => {
        if (req.pathname === '/admin/api/status') return overviewGate.promise;
        return undefined;
      },
    }),
  });
  t.after(() => hOverview.dispose());
  await hOverview.flushMicrotasks();
  assert.ok(hOverview.requests.some((r) => r.pathname === '/admin/api/status'), 'overview request must be in-flight before nav');
  assert.ok(hOverview.requests.some((r) => r.pathname === '/admin/api/update/status'), 'banner request must be in-flight before nav');

  await hOverview.navigateTo('/libraries');
  bannerGate.resolve({ hasUpdate: true, latestVersion: 'v9.9.9', currentVersion: 'v4.0.0', selfUpdateSupported: true });
  overviewGate.resolve({ libraries: 99, series: 100, books: 200, comicBytes: 4096, bgmMatched: 50, version: 'v4.0.0', dataDir: '/data' });
  await hOverview.settle();

  assert.equal(hOverview.window.location.pathname, '/libraries');
  hOverview.assertNodeAbsent('#admin-update-banner', 'navigated page must not have admin update banner painted');
  hOverview.assertNodeAbsent('#admin-overview-feedback-card', 'stale overview must not overwrite /libraries DOM');

  // Case B: jobs tab stale active scan response must NOT overwrite DOM or schedule zombie polls
  const jobsGate = createDeferred();
  const hJobs = createSpaHarness({
    url: '/admin?tab=jobs',
    onApi: createDefaultAdminApi({
      custom: (req) => {
        if (req.pathname === '/admin/api/scans') return jobsGate.promise;
        if (req.pathname === '/admin/api/kobo/queue') return { koboQueue: null };
        if (JOBS_LIST_ENDPOINTS.has(req.pathname)) return [];
        return undefined;
      },
    }),
  });
  t.after(() => hJobs.dispose());
  await hJobs.flushMicrotasks();
  assert.ok(hJobs.requests.some((r) => r.pathname === '/admin/api/scans'), 'jobs scans request must be in-flight before nav');

  await hJobs.navigateTo('/libraries');
  hJobs.clearLogs();
  jobsGate.resolve([{ id: 's1', status: 'running', libraryId: 'l1', libraryName: 'StaleLib' }]);
  await hJobs.settle();

  hJobs.assertNodeAbsent('#job-sec-scans', 'stale jobs response must not overwrite /libraries');
  assert.equal(hJobs.MA.state.pollFn, null, 'stale jobs response must not schedule zombie poll');
  await hJobs.advanceTime(10_000);
  assert.equal(hJobs.requests.some((r) => r.pathname === '/admin/api/scans'), false, 'no zombie scan polls may fire');

  // Case C: users tab stale response discarded after navigation
  const usersGate = createDeferred();
  const hUsers = createSpaHarness({
    url: '/admin?tab=users',
    onApi: createDefaultAdminApi({
      custom: (req) => {
        if (req.pathname === '/admin/api/users') return usersGate.promise;
        if (req.pathname === '/admin/api/libraries') return [];
        return undefined;
      },
    }),
  });
  t.after(() => hUsers.dispose());
  await hUsers.flushMicrotasks();
  assert.ok(hUsers.requests.some((r) => r.pathname === '/admin/api/users'), 'users request must be in-flight before nav');

  await hUsers.navigateTo('/libraries');
  usersGate.resolve([{ id: 'u1', username: 'stale-alice', role: 'user', enabled: true }]);
  await hUsers.settle();
  hUsers.assertNodeAbsent('#btn-create-user', 'stale users response must not overwrite /libraries');

  // Case D: /agent-auth/:id stale response discarded after navigation
  const agentGate = createDeferred();
  const hAgent = createSpaHarness({
    url: '/agent-auth/req-1',
    onApi: createDefaultAdminApi({
      custom: (req) => {
        if (req.pathname === '/admin/api/agent/auth-requests/req-1') return agentGate.promise;
        return undefined;
      },
    }),
  });
  t.after(() => hAgent.dispose());
  await hAgent.flushMicrotasks();
  assert.ok(hAgent.requests.some((r) => r.pathname === '/admin/api/agent/auth-requests/req-1'), 'agent auth request must be in-flight before nav');

  await hAgent.navigateTo('/libraries');
  agentGate.resolve({ status: 'pending', verificationCode: '1234', clientName: 'Codex', purpose: 'Match' });
  await hAgent.settle();
  hAgent.assertNodeAbsent('#agent-auth-approve', 'stale agent-auth response must not overwrite /libraries');

  // Case E: in-flight self-update poller response resolving after navigation must NOT trigger reload or zombie polls
  let applyStarted = false;
  const pollGate = createDeferred();
  const hUpd = await bootSpaHarness({
    url: '/admin?tab=settings',
    onApi: createDefaultAdminApi({
      updateStatus: () => {
        if (applyStarted) return pollGate.promise;
        return {
          currentVersion: 'v3.9.0',
          latestVersion: 'v4.0.0',
          hasUpdate: true,
          selfUpdateSupported: true,
          selfUpdateLayout: 'standalone',
          selfUpdateState: 'idle',
        };
      },
      custom: (req) => {
        if (req.pathname === '/admin/api/update/apply' && req.method === 'POST') {
          applyStarted = true;
          return {
            currentVersion: 'v3.9.0',
            latestVersion: 'v4.0.0',
            hasUpdate: true,
            selfUpdateSupported: true,
            selfUpdateState: 'downloading',
            selfUpdateTargetVersion: 'v4.0.0',
          };
        }
        return undefined;
      },
    }),
  });
  t.after(() => hUpd.dispose());

  await hUpd.click('#upd-apply-btn');
  await hUpd.click('#upd-confirm-submit');
  const statusCountBeforePoll = hUpd.requests.filter((r) => r.pathname === '/admin/api/update/status').length;
  // Advance 600ms so the poll tick fires and suspends on pollGate
  await hUpd.advanceTime(600);
  assert.equal(
    hUpd.requests.filter((r) => r.pathname === '/admin/api/update/status').length,
    statusCountBeforePoll + 1,
    'self-update status poll must be in-flight before nav',
  );
  // Navigate away while update poll is in-flight
  await hUpd.navigateTo('/libraries');
  hUpd.clearLogs();

  pollGate.resolve({ selfUpdateState: 'idle', currentVersion: 'v4.0.0', latestVersion: 'v4.0.0', hasUpdate: false });
  await hUpd.settle();
  await hUpd.advanceTime(2000);

  assert.equal(hUpd.window.location.reloadCalls, 0, 'stale self-update completion must not reload unrelated page');
  assert.equal(hUpd.toastHistory.length, 0, 'stale self-update completion must not fire toast on unrelated page');
  assert.equal(hUpd.requests.some((r) => r.pathname === '/admin/api/update/status'), false, 'stale self-update poller must not reschedule');
});

// ---------------------------------------------------------------------------
// 3. Admin Settings: Port Locking/Hot-Swap, Kobo, Burst, Low-Bandwidth & Vault
// ---------------------------------------------------------------------------

test('W2B #11: admin settings handles port locking across managed modes, 409 conflict, direct hot-swap probe & routeSeq cancellation, and reverse-proxy guidance', async (t) => {
  // 1. Managed modes lock input & submit with tailored hints
  for (const [managedBy, expectPattern] of [
    ['cli', /--port/],
    ['env', /FK115_PORT/],
    ['docker', /Docker/],
    ['android', /手机端设置/],
  ]) {
    const h = await bootSpaHarness({
      url: '/admin?tab=settings',
      onApi: createDefaultAdminApi({
        settings: { listenPort: '25600', portManagedBy: managedBy, portEditable: 'false' },
      }),
    });
    t.after(() => h.dispose());

    assert.equal(h.assertNodePresent('#admin-listen-port-input').disabled, true, `${managedBy} input must be disabled`);
    assert.equal(h.assertNodePresent('#admin-listen-port-submit').disabled, true, `${managedBy} submit must be disabled`);
    assert.match(h.assertNodePresent('#admin-listen-port-card').textContent, expectPattern);
  }

  // 2. Editable mode: 409 PORT_IN_USE surfaces backend message and does NOT redirect
  const hConflict = await bootSpaHarness({
    origin: 'http://127.0.0.1:25600',
    url: '/admin?tab=settings',
    onApi: createDefaultAdminApi({
      settings: { listenPort: '25600', portManagedBy: '', portEditable: 'true' },
      custom: (req) => {
        if (req.pathname === '/admin/api/system/port' && req.method === 'POST') {
          return mockResponse(409, { code: 'PORT_IN_USE', message: '端口 25601 已被占用，请更换其他端口。' });
        }
        return undefined;
      },
    }),
  });
  t.after(() => hConflict.dispose());

  await hConflict.input('#admin-listen-port-input', '25601');
  await hConflict.submit('#admin-listen-port-form');
  const errToast = hConflict.toastHistory.at(-1);
  assert.ok(errToast);
  assert.equal(errToast.kind, 'error');
  assert.match(errToast.text, /已被占用/);
  assert.equal(hConflict.window.location.href, 'http://127.0.0.1:25600/admin?tab=settings');
  assert.equal(hConflict.assertNodePresent('#admin-listen-port-input').disabled, false);

  // 3. Editable direct mode: waits 600ms via schedulePoll, probes /health (mode: no-cors, cache: no-store), redirects & stops polling
  const directRawFetchOpts = [];
  const hDirect = await bootSpaHarness({
    origin: 'http://127.0.0.1:25600',
    url: '/admin?tab=settings',
    onApi: createDefaultAdminApi({
      settings: { listenPort: '25600', portManagedBy: '', portEditable: 'true' },
      custom: (req) => {
        if (req.pathname === '/admin/api/system/port' && req.method === 'POST') {
          return { port: req.body.port, previousPort: 25600, restarted: false };
        }
        if (req.href === 'http://127.0.0.1:25688/health') {
          return { status: 'ok' };
        }
        return undefined;
      },
    }),
  });
  t.after(() => hDirect.dispose());

  const origDirectFetch = hDirect.window.fetch;
  hDirect.window.fetch = (url, init) => {
    directRawFetchOpts.push({ url: String(url), init: init || {} });
    return origDirectFetch(url, init);
  };

  await hDirect.input('#admin-listen-port-input', '25688');
  await hDirect.submit('#admin-listen-port-form');
  const postCall = hDirect.requests.find((r) => r.pathname === '/admin/api/system/port' && r.method === 'POST');
  assert.ok(postCall);
  assert.deepEqual(postCall.body, { port: 25688 });
  const statusEl = hDirect.assertNodePresent('#admin-listen-port-status');
  assert.equal(statusEl.hidden, false);
  assert.match(statusEl.textContent, /25688.*自动跳转/);
  assert.equal(hDirect.MA.state.pollSeq, hDirect.MA.state.routeSeq, 'port probe must be bound to current routeSeq');

  await hDirect.advanceTime(500);
  assert.equal(directRawFetchOpts.filter((f) => f.url.endsWith('/health')).length, 0, 'probe must wait full 600ms');

  await hDirect.advanceTime(100);
  const healthCalls = directRawFetchOpts.filter((f) => f.url === 'http://127.0.0.1:25688/health');
  assert.equal(healthCalls.length, 1);
  assert.equal(healthCalls[0].init.mode, 'no-cors');
  assert.equal(healthCalls[0].init.cache, 'no-store');
  assert.equal(hDirect.window.location.href, 'http://127.0.0.1:25688/admin?tab=settings');
  assert.equal(hDirect.MA.state.pollFn, null, 'redirect must stop polling for bound routeSeq');

  // 3b. Navigating away while /health probe is in-flight cancels redirect cleanly
  const slowHealth = createDeferred();
  const hNavAway = await bootSpaHarness({
    origin: 'http://127.0.0.1:25600',
    url: '/admin?tab=settings',
    onApi: createDefaultAdminApi({
      settings: { listenPort: '25600', portManagedBy: '', portEditable: 'true' },
      custom: (req) => {
        if (req.pathname === '/admin/api/system/port' && req.method === 'POST') {
          return { port: req.body.port, previousPort: 25600, restarted: false };
        }
        if (req.href === 'http://127.0.0.1:25689/health') {
          return slowHealth.promise;
        }
        return undefined;
      },
    }),
  });
  t.after(() => hNavAway.dispose());

  await hNavAway.input('#admin-listen-port-input', '25689');
  await hNavAway.submit('#admin-listen-port-form');
  await hNavAway.advanceTime(600);
  assert.equal(hNavAway.requests.filter((r) => r.href === 'http://127.0.0.1:25689/health').length, 1);

  await hNavAway.navigateTo('/libraries');
  slowHealth.resolve({ status: 'ok' });
  await hNavAway.settle();
  await hNavAway.advanceTime(1500);
  assert.equal(hNavAway.window.location.href, 'http://127.0.0.1:25600/libraries', 'stale in-flight port probe must NOT hijack location');
  assert.equal(hNavAway.requests.filter((r) => r.href === 'http://127.0.0.1:25689/health').length, 1, 'stale probe must NOT reschedule');

  // 3c. Failed /health probe retries after 400ms via schedulePoll, and stops cleanly if routeSeq advances
  const hRetry = await bootSpaHarness({
    origin: 'http://127.0.0.1:25600',
    url: '/admin?tab=settings',
    onApi: createDefaultAdminApi({
      settings: { listenPort: '25600', portManagedBy: '', portEditable: 'true' },
      custom: (req) => {
        if (req.pathname === '/admin/api/system/port' && req.method === 'POST') {
          return { port: req.body.port, previousPort: 25600, restarted: false };
        }
        if (req.href === 'http://127.0.0.1:25690/health') {
          throw new Error('ECONNREFUSED');
        }
        return undefined;
      },
    }),
  });
  t.after(() => hRetry.dispose());

  await hRetry.input('#admin-listen-port-input', '25690');
  await hRetry.submit('#admin-listen-port-form');
  await hRetry.advanceTime(600);
  assert.equal(hRetry.requests.filter((r) => r.href === 'http://127.0.0.1:25690/health').length, 1);

  // Advance 400ms -> 2nd probe fires
  await hRetry.advanceTime(400);
  assert.equal(hRetry.requests.filter((r) => r.href === 'http://127.0.0.1:25690/health').length, 2, 'failed probe must retry after 400ms');

  // Navigate away before next 400ms retry -> cancelled cleanly
  await hRetry.navigateTo('/libraries');
  await hRetry.advanceTime(2000);
  assert.equal(hRetry.requests.filter((r) => r.href === 'http://127.0.0.1:25690/health').length, 2, 'cancelled retry timer must NOT fire another fetch');
  assert.equal(hRetry.window.location.href, 'http://127.0.0.1:25600/libraries');

  // 4. Editable reverse-proxy mode (https default port 443 != 25600): shows proxy guidance, no redirect
  const hProxy = await bootSpaHarness({
    origin: 'https://manga.example.com',
    url: '/admin?tab=settings',
    onApi: createDefaultAdminApi({
      settings: { listenPort: '25600', portManagedBy: '', portEditable: 'true' },
      custom: (req) => {
        if (req.pathname === '/admin/api/system/port' && req.method === 'POST') {
          return { port: req.body.port, previousPort: 25600, restarted: false };
        }
        return undefined;
      },
    }),
  });
  t.after(() => hProxy.dispose());

  await hProxy.input('#admin-listen-port-input', '25688');
  await hProxy.submit('#admin-listen-port-form');
  assert.equal(hProxy.window.location.href, 'https://manga.example.com/admin?tab=settings');
  assert.match(hProxy.assertNodePresent('#admin-listen-port-status').textContent, /25688.*反向代理/);
  assert.equal(hProxy.assertNodePresent('#admin-listen-port-input').disabled, false);
});

test('W2B #23 & 115 burst: Kobo settings offline compat default/explicit-false, trimmed kobo_compat_host, low-bandwidth policy, and api_rate_burst submission', async (t) => {
  // 1. Default Kobo offline compat checked unless 'false', no (实验) suffix, trims kobo_compat_host
  const hDef = await bootSpaHarness({
    url: '/admin?tab=settings',
    onApi: createDefaultAdminApi({
      settings: {
        listenPort: '25600',
        api_rate_per_second: '2',
        api_rate_burst: '3',
        kobo_convert_qps: '1',
        kobo_cache_max_gib: '5',
        kobo_upload_max_book_mib: '200',
        kobo_upload_user_quota_gib: '5',
      },
    }),
  });
  t.after(() => hDef.dispose());

  const koboForm = hDef.assertNodePresent('#kobo-settings');
  assert.equal(koboForm.elements.kobo_offline_compat_enabled.checked, true, 'offline compat must default checked when unset');
  assert.match(koboForm.textContent, /启用 Kobo 离线兼容模式（默认开启，推荐）/);
  assert.doesNotMatch(koboForm.textContent, /启用 Kobo 离线兼容（实验）/);
  const compatHostInput = hDef.assertNodePresent('#kobo-settings input[name="kobo_compat_host"]');
  await hDef.input(compatHostInput, ' https://kb.malpha.cc ');
  await hDef.submit(koboForm);

  const koboPut = hDef.requests.find((r) => r.pathname === '/admin/api/settings' && r.method === 'PUT');
  assert.ok(koboPut, 'expected PUT /admin/api/settings for Kobo form');
  assert.equal(koboPut.body.kobo_offline_compat_enabled, true);
  assert.equal(koboPut.body.kobo_compat_host, 'https://kb.malpha.cc');

  // 2. Low-bandwidth policy form submission
  hDef.clearLogs();
  await hDef.change('#low-bandwidth-policy', 'force_on');
  await hDef.submit('#admin-low-bandwidth-form');
  const bwPut = hDef.requests.find((r) => r.pathname === '/admin/api/settings' && r.method === 'PUT');
  assert.ok(bwPut, 'expected PUT /admin/api/settings for low-bandwidth policy');
  assert.deepEqual(bwPut.body, { low_bandwidth_policy: 'force_on' });

  // 3. 115 api_rate_burst input rendered alongside api_rate_per_second and submitted
  hDef.clearLogs();
  const sysForm = hDef.assertNodePresent('#sys-settings-form');
  assert.ok(sysForm.textContent.includes('115 突发请求上限 (Burst)'), 'settings form must display 115 burst label');
  const burstInput = hDef.assertNodePresent('#sys-settings-form input[name="api_rate_burst"]');
  assert.equal(burstInput.value, '3');
  await hDef.submit(sysForm);
  const sysPut = hDef.requests.find((r) => r.pathname === '/admin/api/settings' && r.method === 'PUT');
  assert.ok(sysPut, 'expected PUT /admin/api/settings for system settings');
  assert.equal(sysPut.body.api_rate_burst, '3');

  // 4. Explicit kobo_offline_compat_enabled='false' remains unchecked
  const hFalse = await bootSpaHarness({
    url: '/admin?tab=settings',
    onApi: createDefaultAdminApi({
      settings: {
        listenPort: '25600',
        kobo_offline_compat_enabled: 'false',
        kobo_compat_host: 'https://kb.malpha.cc',
      },
    }),
  });
  t.after(() => hFalse.dispose());

  const koboFormFalse = hFalse.assertNodePresent('#kobo-settings');
  assert.equal(koboFormFalse.elements.kobo_offline_compat_enabled.checked, false, 'explicit false must remain unchecked');
  assert.equal(koboFormFalse.elements.kobo_compat_host.value, 'https://kb.malpha.cc');
});

test('retained records vault card mounts below archive passwords and above feedback card, and wires batch/single restore, delete, and clear', async (t) => {
  const retainedPayload = {
    items: [
      {
        id: 'ret_1',
        recordKind: 'series',
        origName: '银河英雄传说',
        origLibraryName: '旧本地库',
        hasProgress: false,
        hasManualMeta: true,
        hasCustomCover: true,
        hasCollections: true,
        progressUserCount: 0,
        collectionCount: 1,
        readListCount: 0,
        matchedSeriesId: '0000000000S99',
        matchedLibraryName: '新主库',
        deletedAt: '2026-04-02T10:00:00Z',
      },
      {
        id: 'ret_2',
        recordKind: 'book',
        origName: '第一卷',
        origFileName: 'Vol01.cbz',
        origLibraryName: '旧本地库',
        hasProgress: true,
        hasManualMeta: false,
        hasCustomCover: false,
        hasCollections: false,
        progressUserCount: 2,
        collectionCount: 0,
        readListCount: 0,
        matchedSeriesId: '0000000000S99',
        matchedBookId: '0000000000B99',
        matchedLibraryName: '新主库',
        deletedAt: '2026-04-02T10:01:00Z',
      },
    ],
    total: 2,
    page: 0,
    size: 20,
    matchedCount: 2,
  };

  const h = await bootSpaHarness({
    url: '/admin?tab=settings',
    onApi: createDefaultAdminApi({
      retained: retainedPayload,
      custom: (req) => {
        if (req.pathname === '/admin/api/retained-records/restore-matched' && req.method === 'POST') {
          return { restoredCount: 2 };
        }
        if (req.pathname === '/admin/api/retained-records/ret_1/restore' && req.method === 'POST') {
          return { ok: true };
        }
        if (req.pathname === '/admin/api/retained-records/ret_1' && req.method === 'DELETE') {
          return { ok: true };
        }
        if (req.pathname === '/admin/api/retained-records' && req.method === 'DELETE') {
          return { ok: true };
        }
        return undefined;
      },
    }),
  });
  t.after(() => h.dispose());

  // 1. Vault card sits strictly below archive passwords card and above feedback card
  const tabHTML = h.assertNodePresent('#admin-tab-body').innerHTML;
  const apwIdx = tabHTML.indexOf('已记住的压缩包密码');
  const retIdx = tabHTML.indexOf('id="admin-retained-records-card"');
  const fbIdx = tabHTML.indexOf('id="admin-feedback-card"');
  assert.ok(apwIdx > 0 && retIdx > apwIdx && fbIdx > retIdx, 'retained vault card must mount below archive passwords card and above feedback card');

  // 2. Renders badges & green matched links
  const card = h.assertNodePresent('#admin-retained-records-card');
  assert.ok(card.textContent.includes('已移除作品与单卷的用户历史记录'));
  assert.ok(card.textContent.includes('阅读进度 2 账号'));
  assert.ok(card.textContent.includes('手工元数据'));
  assert.ok(card.textContent.includes('自定义封面'));
  assert.ok(card.textContent.includes('收藏夹 1'));
  h.assertNodePresent('#admin-retained-records-card a.retained-match-link[href="/series/0000000000S99"]');
  h.assertNodePresent('#admin-retained-records-card a.retained-match-link[href="/book/0000000000B99"]');

  // 3. Batch restore all matched (via confirm modal)
  await h.click('#retained-restore-all-matched');
  await confirmDialog(h);
  assert.ok(
    h.requests.some((r) => r.pathname === '/admin/api/retained-records/restore-matched' && r.method === 'POST'),
    'must POST /admin/api/retained-records/restore-matched',
  );

  // 4. Single restore
  await h.click('button[data-retained-restore="ret_1"]');
  assert.ok(
    h.requests.some((r) => r.pathname === '/admin/api/retained-records/ret_1/restore' && r.method === 'POST'),
    'must POST /admin/api/retained-records/ret_1/restore',
  );

  // 5. Single delete (via confirm modal)
  await h.click('button[data-retained-del="ret_1"]');
  await confirmDialog(h);
  assert.ok(
    h.requests.some((r) => r.pathname === '/admin/api/retained-records/ret_1' && r.method === 'DELETE'),
    'must DELETE /admin/api/retained-records/ret_1',
  );

  // 6. Clear all (via confirm modal)
  await h.click('#retained-clear-all');
  await confirmDialog(h);
  assert.ok(
    h.requests.some((r) => r.pathname === '/admin/api/retained-records' && r.method === 'DELETE'),
    'must DELETE /admin/api/retained-records',
  );
});

// ---------------------------------------------------------------------------
// 4. Admin Jobs Tab (Adaptive Polling, Conditional Ingest, Jump & Cancel)
// ---------------------------------------------------------------------------

test('v4.2 #12: Admin Jobs tab hides #job-sec-ingest when empty with zero idle polling, shows 7th pill + adaptive polling + jump + cancel when active', async (t) => {
  // 1. Idle & empty ingest logs -> strictly 6 pills, no #job-sec-ingest, zero polling
  const hEmpty = await bootSpaHarness({
    url: '/admin?tab=jobs',
    onApi: createDefaultAdminApi({
      custom: (req) => {
        if (req.pathname === '/admin/api/kobo/queue') return { koboQueue: null };
        if (JOBS_LIST_ENDPOINTS.has(req.pathname)) return [];
        return undefined;
      },
    }),
  });
  t.after(() => hEmpty.dispose());

  const emptyPills = hEmpty.document.querySelectorAll('button[data-job-jump]');
  assert.deepEqual(
    emptyPills.map((p) => p.getAttribute('data-job-jump')),
    ['kobo', 'pipelines', 'scans', 'scrapes', 'covers', 'maint'],
  );
  hEmpty.assertNodeAbsent('#job-sec-ingest');
  assert.equal(hEmpty.MA.state.pollFn, null, 'idle jobs tab must not schedule polling');

  // 2. Non-empty ingest logs + active jobs -> 7th pill, #job-sec-ingest, adaptive 2400ms poll, section jump & cancel buttons
  let ingestFetchCount = 0;
  const hActive = await bootSpaHarness({
    url: '/admin?tab=jobs',
    onApi: createDefaultAdminApi({
      custom: (req) => {
        if (req.pathname === '/admin/api/pipelines' && req.method === 'GET') {
          return [{ id: 'pipe-1', libraryId: 'lib-1', libraryName: '本地主库', triggerType: 'manual', stage: 'scan', status: 'running', createdAt: '2026-12-10T10:00:00Z' }];
        }
        if (req.pathname === '/admin/api/scans' && req.method === 'GET') {
          return [{ id: 'scan-1', libraryId: 'lib-1', libraryName: '本地主库', status: 'running', directoriesSeen: 3, seriesSeen: 12, booksSeen: 40, startedAt: '2026-12-10T10:00:01Z' }];
        }
        if (req.pathname === '/admin/api/bangumi/runs' && req.method === 'GET') {
          return [{ id: 'bgm-1', libraryId: 'lib-1', libraryName: '本地主库', mode: 'incremental', status: 'running', totalSeries: 10, processedSeries: 4, startedAt: '2026-12-10T10:00:02Z' }];
        }
        if (req.pathname === '/admin/api/metadata/scrape-runs' && req.method === 'GET') {
          return { runs: [{ id: 'ext-1', libraryId: 'lib-1', libraryName: '本地主库', mode: 'full', allowOnline: false, status: 'running', totalSeries: 20, processedSeries: 5, startedAt: '2026-12-10T10:00:03Z' }] };
        }
        if (req.pathname === '/admin/api/cover-jobs' && req.method === 'GET') {
          return [{ id: 'cov-1', libraryId: 'lib-1', libraryName: '本地主库', status: 'running', totalSeries: 8, processedSeries: 2, generatedCount: 2, skippedCount: 0, failedCount: 0, startedAt: '2026-12-10T10:00:04Z' }];
        }
        if (req.pathname === '/admin/api/ingest-logs' && req.method === 'GET') {
          ingestFetchCount += 1;
          return [
            {
              seq: 12,
              ingestId: 'ing_12',
              source: 'rclone-hook',
              libraryId: 'lib-1',
              libraryName: '本地主库',
              providerType: 'local',
              action: 'refresh',
              pathsSummary: 'SeriesA/Vol01.cbz',
              status: 'success',
              seriesAdded: 1,
              booksAdded: 2,
              booksRemoved: 1,
              scrapeTriggered: true,
              error: '',
              createdAt: '2026-12-10T10:00:00Z',
              completedAt: '2026-12-10T10:00:04Z',
            },
            {
              seq: 13,
              ingestId: 'ing_13',
              source: 'cd2-sync',
              libraryId: 'lib-2',
              libraryName: 'WebDAV 书库',
              providerType: 'webdav',
              action: 'refresh',
              pathsSummary: 'SeriesB/Vol03.cbz',
              status: 'waiting_scan',
              seriesAdded: 0,
              booksAdded: 0,
              booksRemoved: 0,
              scrapeTriggered: false,
              error: '',
              createdAt: '2026-12-10T10:01:00Z',
            },
          ];
        }
        if (req.pathname === '/admin/api/kobo/queue') return { koboQueue: null };
        if (req.pathname === '/admin/api/pipelines/pipe-1/cancel' && req.method === 'POST') return { ok: true };
        if (req.pathname === '/admin/api/scans/scan-1/cancel' && req.method === 'POST') return { ok: true };
        if (req.pathname === '/admin/api/bangumi/runs/bgm-1/cancel' && req.method === 'POST') return { ok: true };
        if (req.pathname === '/admin/api/metadata/scrape-runs/ext-1/cancel' && req.method === 'POST') return { ok: true };
        if (req.pathname === '/admin/api/cover-jobs/cov-1/cancel' && req.method === 'POST') return { ok: true };
        if (JOBS_LIST_ENDPOINTS.has(req.pathname)) return [];
        return undefined;
      },
    }),
  });
  t.after(() => hActive.dispose());

  const pills = hActive.document.querySelectorAll('button[data-job-jump]');
  assert.deepEqual(
    pills.map((p) => p.getAttribute('data-job-jump')),
    ['kobo', 'pipelines', 'scans', 'scrapes', 'covers', 'maint', 'ingest'],
  );
  const ingestPill = hActive.assertNodePresent('button[data-job-jump="ingest"]');
  assert.match(ingestPill.textContent, /外部入库/);

  const ingestSec = hActive.assertNodePresent('#job-sec-ingest[data-job-section="ingest"]');
  assert.match(ingestSec.textContent, /rclone-hook/);
  assert.match(ingestSec.textContent, /SeriesA\/Vol01\.cbz/);
  assert.match(ingestSec.textContent, /\+系列 1 · \+单册 2 · -单册 1/);
  assert.match(ingestSec.textContent, /已触发离线刮削/);
  assert.match(ingestSec.textContent, /等待全量扫描/);

  // Adaptive polling fires at 2400ms when active
  const beforePoll = ingestFetchCount;
  await hActive.advanceTime(2400);
  assert.equal(ingestFetchCount, beforePoll + 1, 'active jobs must trigger adaptive poll after 2400ms');

  // Section jump updates URL query, toggles active/aria-current, scrolls & flashes card
  await hActive.click('button[data-job-jump="ingest"]');
  assert.equal(hActive.window.location.search, '?tab=jobs&section=ingest');
  const activeIngestPill = hActive.assertNodePresent('button[data-job-jump="ingest"]');
  assert.equal(activeIngestPill.classList.contains('active'), true);
  assert.equal(activeIngestPill.getAttribute('aria-current'), 'location');
  const flashedCard = hActive.assertNodePresent('#job-sec-ingest');
  assert.equal(flashedCard.classList.contains('section-jump-flash'), true);
  assert.ok(flashedCard._lastScrollIntoView, 'section jump must scroll target into view');
  await hActive.advanceTime(1800);
  assert.equal(flashedCard.classList.contains('section-jump-flash'), false, 'flash class must clear after 1800ms');

  // Cancel active pipeline, scan, scrape runs (bangumi + extmeta), and cover job
  await hActive.click('button[data-cancel-pipeline="pipe-1"]');
  assert.ok(hActive.requests.some((r) => r.pathname === '/admin/api/pipelines/pipe-1/cancel' && r.method === 'POST'));
  await hActive.click('button[data-cancel-scan="scan-1"]');
  assert.ok(hActive.requests.some((r) => r.pathname === '/admin/api/scans/scan-1/cancel' && r.method === 'POST'));
  await hActive.click('button[data-cancel-bgm-run="bgm-1"]');
  assert.ok(hActive.requests.some((r) => r.pathname === '/admin/api/bangumi/runs/bgm-1/cancel' && r.method === 'POST'));
  await hActive.click('button[data-cancel-extmeta-run="ext-1"]');
  assert.ok(hActive.requests.some((r) => r.pathname === '/admin/api/metadata/scrape-runs/ext-1/cancel' && r.method === 'POST'));
  await hActive.click('button[data-cancel-cover="cov-1"]');
  assert.ok(hActive.requests.some((r) => r.pathname === '/admin/api/cover-jobs/cov-1/cancel' && r.method === 'POST'));
});
