'use strict';

const test = require('node:test');
const assert = require('node:assert/strict');
const {
  bootSpaHarness,
  createSpaHarness,
  DomElement,
  DomEvent,
  MockFile,
  MockFormData,
  mockResponse,
  createDeferred,
} = require('./lib/spa-test-harness.cjs');

// Standard HTMLFormControlsCollection named access (`form.elements.<name>`) for
// forms in 45-admin-settings-users.js and 50-account-collections-history-kobo.js.
const origFormElementsDesc = Object.getOwnPropertyDescriptor(DomElement.prototype, 'elements');
if (origFormElementsDesc && typeof origFormElementsDesc.get === 'function') {
  Object.defineProperty(DomElement.prototype, 'elements', {
    configurable: true,
    enumerable: false,
    get() {
      const list = origFormElementsDesc.get.call(this);
      if (Array.isArray(list)) {
        for (const el of list) {
          if (el.name && !(el.name in list)) list[el.name] = el;
          if (el.id && !(el.id in list)) list[el.id] = el;
        }
      }
      return list;
    },
  });
}

const BASE_CACHE = Object.freeze({
  entries: {},
  seriesThumbnails: {},
  bangumiCovers: {},
});

const EMPTY_RETAINED = Object.freeze({
  items: [],
  total: 0,
  page: 0,
  size: 20,
  matchedCount: 0,
});

const JOBS_LIST_ENDPOINTS = new Set([
  '/admin/api/pipelines',
  '/admin/api/scans',
  '/admin/api/bangumi/runs',
  '/admin/api/metadata/scrape-runs',
  '/admin/api/cover-jobs',
  '/admin/api/maintenance-jobs',
  '/admin/api/libraries',
  '/admin/api/ingest-logs',
]);

function createDefaultAdminApi(overrides = {}) {
  return (req) => {
    if (typeof overrides.custom === 'function') {
      const customRes = overrides.custom(req);
      if (customRes !== undefined) return customRes;
    }
    const { pathname, method } = req;
    if (pathname === '/admin/api/cache' && method === 'GET') {
      return typeof overrides.cache === 'function' ? overrides.cache(req) : (overrides.cache || BASE_CACHE);
    }
    if (pathname === '/admin/api/settings' && method === 'GET') {
      return typeof overrides.settings === 'function' ? overrides.settings(req) : (overrides.settings || { listenPort: '25600' });
    }
    if (pathname === '/admin/api/settings' && method === 'PUT') {
      return typeof overrides.putSettings === 'function' ? overrides.putSettings(req) : { ok: true };
    }
    if (pathname === '/admin/api/diagnostics' && method === 'GET') {
      return typeof overrides.diagnostics === 'function'
        ? overrides.diagnostics(req)
        : (overrides.diagnostics || { status: { eventsCount: 0, totalBytes: 0 }, events: [] });
    }
    if (pathname === '/admin/api/update/status' && method === 'GET') {
      return typeof overrides.updateStatus === 'function'
        ? overrides.updateStatus(req)
        : (overrides.updateStatus || { currentVersion: 'v4.5.0', hasUpdate: false });
    }
    if (pathname === '/admin/api/archive-passwords' && method === 'GET') {
      return typeof overrides.archivePasswords === 'function'
        ? overrides.archivePasswords(req)
        : (overrides.archivePasswords || { groups: [], totalPasswords: 0, totalBindings: 0 });
    }
    if (pathname === '/admin/api/retained-records' && method === 'GET') {
      return typeof overrides.retained === 'function' ? overrides.retained(req) : (overrides.retained || EMPTY_RETAINED);
    }
    if (pathname === '/admin/api/feedback/status' && method === 'GET') {
      return typeof overrides.feedbackStatus === 'function'
        ? overrides.feedbackStatus(req)
        : (overrides.feedbackStatus || { bound: false, portalUrl: 'https://malpha.cc/feedback' });
    }
    return undefined;
  };
}

async function confirmDialog(h) {
  const okBtn = h.assertNodePresent('#confirm-ok-btn', 'expected confirm modal OK button');
  await h.click(okBtn);
}

// ===========================================================================
// 1. Self-Update Banner, Settings Card, Confirm Modal, Busy State & Polling
// ===========================================================================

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

// ===========================================================================
// 2. Proxy Connectivity 3rd Probe & Stale routeSeq Protection
// ===========================================================================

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

// ===========================================================================
// 3. Admin Settings: Port Locking/Hot-Swap, Kobo, Burst, Low-Bandwidth & Vault
// ===========================================================================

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

// ===========================================================================
// 4. Official Feedback Center (Non-Blocking Paint, Bind/Unbind, Categories,
//    Leak Block, Idempotency Key, Identity Badges & Telemetry)
// ===========================================================================

test('v4.2 #11 & §5.6: Official Feedback Center is non-blocking, mounts above diagnostics, and handles bind/badges/validation/submit/unbind, offline ?refresh=1 retry, and stale routeSeq discard', async (t) => {
  const onlinePayload = {
    bound: true,
    online: true,
    tier: 'regular',
    tierLabel: '正式用户',
    nickname: 'xJogger',
    githubLogin: 'xJogger',
    codeTail: 'ABCD',
    portalUrl: 'https://malpha.cc/feedback',
    canSubmitNow: true,
    blockReason: '',
    imagesDisabled: false,
    limits: { maxPending: 5, maxPerDay: 5, maxPerHour: 3, maxImages: 2, maxImageBytes: 3145728, minDescChars: 10, maxDescChars: 4000 },
    quota: { dailyLimit: 5, maxImages: 2 },
    stats: { totalSubmitted: 2, openCount: 1, acceptedCount: 1 },
    badges: [
      { code: 'maintainer', name: 'Maintainer', label: 'Maintainer', description: 'MangaAlpha 核心维护者', icon: 'maintainer', tier: 4, isFeatured: true },
    ],
    recent: [
      {
        id: 'fb_001',
        category: 'bug',
        title: '电纸书封面刷新异常',
        status: 'accepted',
        statusLabel: '已采纳',
        maintainerReply: '已在下个版本修复',
        githubIssueUrl: 'https://github.com/xJogger/MangaAlpha/issues/99',
        webDetailUrl: 'https://malpha.cc/feedback#fb_001',
        createdAt: '2026-12-09T10:00:00Z',
      },
    ],
  };

  // 1. Pending /admin/api/feedback/status MUST NOT block first paint or #sys-settings-form interaction
  const initialFbGate = createDeferred();
  let feedbackState = null;

  const h = createSpaHarness({
    url: '/admin?tab=settings',
    onApi: createDefaultAdminApi({
      settings: { api_rate_per_second: '8', listenPort: '25600', portEditable: 'false', portManagedBy: 'docker' },
      diagnostics: { status: { level: 'concise', eventsCount: 3, totalBytes: 512 }, events: [] },
      feedbackStatus: () => (feedbackState ? feedbackState : initialFbGate.promise),
      custom: (req) => {
        if (req.pathname === '/admin/api/feedback/bind' && req.method === 'POST') {
          feedbackState = onlinePayload;
          return feedbackState;
        }
        if (req.pathname === '/admin/api/feedback/bind' && req.method === 'DELETE') {
          feedbackState = { bound: false, portalUrl: 'https://malpha.cc/feedback' };
          return feedbackState;
        }
        if (req.pathname === '/admin/api/feedback/submit' && req.method === 'POST') {
          return { id: 'fb_new_42', status: 'pending', webDetailUrl: 'https://malpha.cc/feedback#fb_new_42' };
        }
        return undefined;
      },
    }),
  });
  t.after(() => h.dispose());
  await h.settle();

  // Other cards and forms are immediately interactive while feedback status is still pending
  h.assertNodePresent('#admin-low-bandwidth-card');
  h.assertNodePresent('#admin-listen-port-form');
  h.assertNodePresent('#kobo-settings');
  const sysForm = h.assertNodePresent('#sys-settings-form');
  h.assertNodePresent('#admin-diagnostics-card');

  const tabHTML = h.assertNodePresent('#admin-tab-body').innerHTML;
  const fbPos = tabHTML.indexOf('id="admin-feedback-card"');
  const diagPos = tabHTML.indexOf('id="admin-diagnostics-card"');
  assert.ok(fbPos >= 0 && diagPos > fbPos, '#admin-feedback-card must render strictly above #admin-diagnostics-card');

  const card = h.assertNodePresent('#admin-feedback-card');
  assert.match(card.textContent, /正在连接官方反馈中心…/);
  assert.ok(
    h.requests.some((r) => r.pathname === '/admin/api/feedback/status' && r.method === 'GET'),
    'background /admin/api/feedback/status must be fired asynchronously',
  );

  // Submit main settings form while feedback status is STILL pending
  await h.change('#sys-settings-form input[name="volume_index_prefetch_enabled"]', true);
  await h.submit(sysForm);
  assert.ok(
    h.requests.some((r) => r.pathname === '/admin/api/settings' && r.method === 'PUT'),
    '#sys-settings-form submit must succeed while feedback status is pending',
  );

  // Resolve initial feedback status as unbound
  feedbackState = { bound: false, portalUrl: 'https://malpha.cc/feedback' };
  initialFbGate.resolve(feedbackState);
  await h.settle();

  const liveCard = h.assertNodePresent('#admin-feedback-card');
  h.assertNodePresent('#admin-feedback-card a[href="https://malpha.cc/feedback"]');
  assert.match(liveCard.textContent, /前往官网领取反馈码/);

  // Bind feedback code -> clears input immediately, never echoes plaintext code, renders Maintainer badge & recent items
  const secretCode = 'MAFB-TEST-FAKE-CODE-1234';
  const codeInput = h.assertNodePresent('#fb-bind-code');
  await h.input(codeInput, secretCode);
  await h.submit('#fb-bind-form');

  assert.equal(codeInput.value, '', 'bind input must be cleared immediately on submit');
  assert.equal(liveCard.innerHTML.includes(secretCode), false, 'plaintext feedback code must NEVER be echoed in DOM');
  assert.match(liveCard.textContent, /@xJogger/);
  const maintBadge = h.assertNodePresent('#admin-feedback-card .fb-badge-maintainer');
  assert.equal(maintBadge.querySelector('.fb-badge-mark').textContent, 'M');
  assert.match(maintBadge.textContent, /Maintainer/);
  assert.match(liveCard.textContent, /尾号 ····ABCD/);
  assert.match(liveCard.textContent, /累计提交 2/);
  assert.match(liveCard.textContent, /已采纳 1/);
  assert.match(liveCard.textContent, /排队中 1/);
  assert.match(liveCard.textContent, /电纸书封面刷新异常/);
  assert.match(liveCard.textContent, /维护者回复：已在下个版本修复/);
  h.assertNodePresent('#admin-feedback-card a[href="https://malpha.cc/feedback#fb_001"]');
  h.assertNodePresent('#admin-feedback-card a[href="https://github.com/xJogger/MangaAlpha/issues/99"]');

  // Validation 1: short description (< 10 chars) blocked before hitting network
  const submitCountBefore = h.requests.filter((r) => r.pathname === '/admin/api/feedback/submit').length;
  await h.input('#fb-description', '太短了');
  assert.match(h.assertNodePresent('#fb-desc-counter').textContent, /3 \/ 4000/);
  await h.submit('#fb-submit-form');
  assert.equal(h.requests.filter((r) => r.pathname === '/admin/api/feedback/submit').length, submitCountBefore);
  assert.equal(h.assertNodePresent('#fb-desc-warn').hidden, false);

  // Validation 2: description containing MAFB- is intercepted live and on submit
  await h.input('#fb-description', '这里误贴了反馈码 MAFB-XXXX-YYYY-ZZZZ 请拦截');
  const warnBox = h.assertNodePresent('#fb-desc-warn');
  assert.equal(warnBox.hidden, false);
  assert.match(warnBox.textContent, /MAFB-/);
  await h.submit('#fb-submit-form');
  assert.equal(h.requests.filter((r) => r.pathname === '/admin/api/feedback/submit').length, submitCountBefore);

  // Valid submission with category, title, description, includeDiagnostics, and PNG attachment
  await h.change('#fb-category', 'eink');
  await h.input('#fb-title', '翻页闪烁建议');
  await h.input('#fb-description', '在墨水屏连续翻页二十次后出现轻微残影，希望能支持自定义刷新间隔。');
  await h.change('#fb-include-diag', true);
  // Invalid GIF attachment is rejected before adding to selected list; valid PNG succeeds
  const imgInput = h.assertNodePresent('#fb-images-input');
  imgInput.files = [new MockFile(['GIF89a'], 'anim.gif', { type: 'image/gif', size: 512 })];
  imgInput.dispatchEvent(new DomEvent('change', { bubbles: true }));
  await h.settle();
  assert.equal(h.document.querySelectorAll('#fb-images-list .fb-image-chip').length, 0, 'GIF attachment must be rejected');
  assert.ok(h.toastHistory.some((x) => x.kind === 'error' && x.text.includes('PNG / JPEG / WebP')));

  imgInput.files = [new MockFile(['png-bytes'], 'screen.png', { type: 'image/png', size: 1024 })];
  imgInput.dispatchEvent(new DomEvent('change', { bubbles: true }));
  await h.settle();
  assert.equal(h.document.querySelectorAll('#fb-images-list .fb-image-chip').length, 1);
  await h.submit('#fb-submit-form');

  const submitCall = h.requests.find((r) => r.pathname === '/admin/api/feedback/submit' && r.method === 'POST');
  assert.ok(submitCall, 'valid feedback form must POST /admin/api/feedback/submit');
  assert.ok(submitCall.body instanceof MockFormData);
  assert.equal(submitCall.body.get('category'), 'eink');
  assert.equal(submitCall.body.get('title'), '翻页闪烁建议');
  assert.equal(submitCall.body.get('includeDiagnostics'), 'true');
  assert.equal(submitCall.body.getAll('images').length, 1);
  assert.match(liveCard.textContent, /fb_new_42/);
  h.assertNodePresent('#admin-feedback-card a[href="https://malpha.cc/feedback#fb_new_42"]');

  // Unbind via confirm modal returns to unbound state
  await h.click('#fb-unbind-btn');
  await confirmDialog(h);
  assert.ok(h.requests.some((r) => r.pathname === '/admin/api/feedback/bind' && r.method === 'DELETE'));
  assert.match(liveCard.textContent, /未绑定/);

  // 2. Contributor badge + canSubmitNow=false block reason & disabled submit button
  const hContrib = await bootSpaHarness({
    url: '/admin?tab=settings',
    onApi: createDefaultAdminApi({
      feedbackStatus: {
        ...onlinePayload,
        badges: [{ code: 'code_contributor', name: 'Contributor', label: 'Contributor', isFeatured: true }],
        canSubmitNow: false,
        blockReason: '今日提交次数已达上限',
      },
    }),
  });
  t.after(() => hContrib.dispose());

  const contribBadge = hContrib.assertNodePresent('#admin-feedback-card .fb-badge-contributor');
  assert.equal(contribBadge.querySelector('.fb-badge-mark').textContent, 'C');
  assert.match(contribBadge.textContent, /Contributor/);
  assert.match(hContrib.assertNodePresent('#fb-block-reason').textContent, /今日提交次数已达上限/);
  assert.equal(hContrib.assertNodePresent('#fb-submit-btn').disabled, true);

  // 3. Fallback tierLabel when badges array is empty
  const hTier = await bootSpaHarness({
    url: '/admin?tab=settings',
    onApi: createDefaultAdminApi({
      feedbackStatus: {
        ...onlinePayload,
        badges: [],
        tierLabel: '新手观察期',
      },
    }),
  });
  t.after(() => hTier.dispose());
  assert.match(hTier.assertNodePresent('#admin-feedback-card').textContent, /新手观察期/);

  // 4. Offline degraded state does not break diagnostics, and Retry button sends ?refresh=1
  const hOffline = await bootSpaHarness({
    url: '/admin?tab=settings',
    onApi: createDefaultAdminApi({
      feedbackStatus: (req) => {
        if (req.search === '?refresh=1') return onlinePayload;
        return { bound: true, online: false, error: '官方反馈服务暂时不可达', portalUrl: 'https://malpha.cc/feedback' };
      },
    }),
  });
  t.after(() => hOffline.dispose());

  hOffline.assertNodePresent('#admin-diagnostics-card', 'offline feedback must not block diagnostics card');
  const offCard = hOffline.assertNodePresent('#admin-feedback-card');
  assert.match(offCard.textContent, /暂不可达/);
  hOffline.assertNodePresent('#fb-unbind-btn');
  await hOffline.click('#fb-retry-btn');
  assert.ok(
    hOffline.requests.some((r) => r.pathname === '/admin/api/feedback/status' && r.search === '?refresh=1' && r.method === 'GET'),
    'Retry button must request /admin/api/feedback/status?refresh=1 to bypass backend negative cache',
  );
  assert.match(offCard.textContent, /@xJogger/);
  hOffline.assertNodePresent('#fb-submit-form');

  // 5. Route change while feedback status is pending discards late response
  const staleGate = createDeferred();
  const hStale = createSpaHarness({
    url: '/admin?tab=settings',
    onApi: createDefaultAdminApi({
      feedbackStatus: () => staleGate.promise,
    }),
  });
  t.after(() => hStale.dispose());
  await hStale.settle();
  const staleCard = hStale.assertNodePresent('#admin-feedback-card');
  assert.match(staleCard.textContent, /正在连接官方反馈中心…/);
  assert.ok(hStale.requests.some((r) => r.pathname === '/admin/api/feedback/status'), 'feedback status must be in-flight before nav');

  await hStale.navigateTo('/libraries');
  staleGate.resolve(onlinePayload);
  await hStale.settle();
  assert.equal(staleCard.textContent.includes('@xJogger'), false, 'late response must not mutate detached card');
  hStale.assertNodeAbsent('#admin-feedback-card', 'navigated page must stay clean');

  // 6. Rejected status fetch degrades to retryable error card and recovers via ?refresh=1
  const hRej = await bootSpaHarness({
    url: '/admin?tab=settings',
    onApi: createDefaultAdminApi({
      feedbackStatus: (req) => {
        if (req.search === '?refresh=1') return { bound: false, portalUrl: 'https://malpha.cc/feedback' };
        return mockResponse(502, { message: 'feedback backend unreachable' });
      },
    }),
  });
  t.after(() => hRej.dispose());

  const rejCard = hRej.assertNodePresent('#admin-feedback-card');
  assert.match(rejCard.textContent, /feedback backend unreachable/);
  await hRej.click('#fb-retry-btn');
  assert.ok(hRej.requests.some((r) => r.pathname === '/admin/api/feedback/status' && r.search === '?refresh=1'));
  assert.match(rejCard.textContent, /前往官网领取反馈码/);
});

test('v4.3 W1-B1 P1-1 runtime: feedback category dropdown omits dead feature option while historical feature item still renders 功能建议 badge', async (t) => {
  const h = await bootSpaHarness({
    url: '/admin?tab=settings',
    onApi: createDefaultAdminApi({
      feedbackStatus: {
        bound: true,
        online: true,
        nickname: 'tester',
        portalUrl: 'https://malpha.cc/feedback',
        recent: [
          { id: 'fb_hist_1', category: 'feature', title: '历史建议', status: 'adopted', statusLabel: '已采纳' },
        ],
      },
    }),
  });
  t.after(() => h.dispose());

  const selectEl = h.assertNodePresent('#fb-category');
  const optionValues = selectEl.options.map((opt) => opt.value);
  assert.deepEqual(optionValues, ['bug', 'eink', 'metadata', 'perf', 'other'], 'select must expose exactly the 5 active categories without feature');
  assert.equal(optionValues.includes('feature'), false, 'dead feature option must be absent');

  const card = h.assertNodePresent('#admin-feedback-card');
  const histBadge = card.querySelector('.fb-recent-item .badge');
  assert.ok(histBadge, 'historical recent item must render category badge');
  assert.equal(histBadge.textContent, '功能建议', 'historical category=feature must still render label 功能建议');
  h.assertNodePresent('#admin-feedback-card a[href*="feature_request.yml"]', 'feedback form should hint GitHub feature_request.yml template');
});

test('v4.3 W1-B1 P1-3: feedback form blocks MAFB-, 28-char hyphenless, space/underscore/dot-separated variants in description & title without false positives', async (t) => {
  const h = await bootSpaHarness({
    url: '/admin?tab=settings',
    onApi: createDefaultAdminApi({
      feedbackStatus: {
        bound: true,
        online: true,
        nickname: 'tester',
        canSubmitNow: true,
        portalUrl: 'https://malpha.cc/feedback',
        limits: { maxImages: 3, maxImageBytes: 3145728, minDescChars: 10, maxDescChars: 4000 },
      },
      custom: (req) => {
        if (req.pathname === '/admin/api/feedback/submit') {
          return { id: 'fb_should_not_submit' };
        }
        return undefined;
      },
    }),
  });
  t.after(() => h.dispose());

  const leakDescriptions = [
    '附带反馈码 MAFB-234567-89ABCD-EFGHJK-MNPQRS 请查看',
    '小写前缀 mafb-test-1234 需要拦截',
    '无连字符规范码 MAFB23456789ABCDEFGHJKMNPQRS 误贴',
    '小写无连字符 mafb23456789abcdefghjkmnpqrs 误贴',
    '空格分隔 MAFB 234567 89ABCD EFGHJK MNPQRS 误贴',
    '小写空格分隔 mafb 234567 89abcd efghjk mnpqrs 误贴',
    '前缀空格 MAFB 23456789ABCDEFGHJKMNPQRS 误贴',
    '下划线分隔 MAFB_ABCDEF_ABCDEF_ABCDEF_ABCDEF 误贴',
    '小写下划线分隔 mafb_abcdef_abcdef_abcdef_abcdef 误贴',
    '点号分隔 MAFB.ABCDEF.ABCDEF.ABCDEF.ABCDEF 误贴',
    '小写点号分隔 mafb.abcdef.abcdef.abcdef.abcdef 误贴',
    '混合紧凑格式 MAFBABCDEF-ABCDEF-ABCDEF-ABCDEF 误贴',
  ];

  for (const sample of leakDescriptions) {
    await h.input('#fb-title', '普通标题');
    await h.input('#fb-description', sample);
    assert.equal(h.assertNodePresent('#fb-desc-warn').hidden, false, `expected live leak warning for desc: ${sample}`);
    await h.submit('#fb-submit-form');
    assert.equal(
      h.requests.filter((r) => r.pathname === '/admin/api/feedback/submit').length,
      0,
      `submit must be blocked for desc: ${sample}`,
    );
  }

  const leakTitles = [
    'MAFB-234567-89ABCD-EFGHJK-MNPQRS',
    'MAFB23456789ABCDEFGHJKMNPQRS',
    'MAFB 234567 89ABCD EFGHJK MNPQRS',
    'MAFB_ABCDEF_ABCDEF_ABCDEF_ABCDEF',
    'MAFB.ABCDEF.ABCDEF.ABCDEF.ABCDEF',
  ];
  for (const titleSample of leakTitles) {
    await h.input('#fb-title', titleSample);
    await h.input('#fb-description', '这是一个超过十个字的正常描述内容。');
    assert.equal(h.assertNodePresent('#fb-desc-warn').hidden, false, `expected live leak warning for title: ${titleSample}`);
    await h.submit('#fb-submit-form');
    assert.equal(
      h.requests.filter((r) => r.pathname === '/admin/api/feedback/submit').length,
      0,
      `submit must be blocked for title: ${titleSample}`,
    );
  }

  // Safe inputs must NOT trigger false-positive leak warnings
  const safeCases = [
    '',
    '在墨水屏连续翻页二十次后出现轻微残影，希望能支持自定义刷新间隔。',
    '仅提到 MAFB 缩写但没有反馈码的正常反馈内容。',
    '非法字符 MAFB 123456 ILOUXX EFGHJK MNPQRS 不是 Crockford Base32',
    '非法字符 MAFB_123456_ILOUXX_EFGHJK_MNPQRS 不是 Crockford Base32',
    '正常标识符 module MAFB_HANDLER_123 与 pkg.mafb.service.v1 不应误杀',
  ];
  await h.input('#fb-title', '普通标题');
  for (const safe of safeCases) {
    await h.input('#fb-description', safe);
    assert.equal(h.assertNodePresent('#fb-desc-warn').hidden, true, `unexpected leak warning for safe sample: ${safe}`);
  }
});

test('v4.3 W1-B1 P2-3: feedback submit generates valid idempotencyKey across all crypto fallbacks, reuses on failure retry, and rotates on edits/attachments/success', async (t) => {
  const idKeyRe = /^[0-9a-zA-Z-]{32,36}$/;
  const onlineStatus = {
    bound: true,
    online: true,
    nickname: 'tester',
    canSubmitNow: true,
    portalUrl: 'https://malpha.cc/feedback',
    limits: { maxImages: 3, maxImageBytes: 3145728, minDescChars: 10, maxDescChars: 4000 },
  };

  // 1. Verify key format & uniqueness across Chrome 92+ (randomUUID), Chrome 80+ (getRandomValues), and Math.random fallback
  const cryptoModes = [
    {
      name: 'crypto.randomUUID',
      crypto: {
        _n: 0,
        randomUUID() {
          this._n += 1;
          return `11111111-2222-4333-8444-55555555550${this._n}`;
        },
      },
    },
    {
      name: 'crypto.getRandomValues',
      crypto: {
        _seed: 1,
        getRandomValues(arr) {
          for (let i = 0; i < arr.length; i += 1) {
            arr[i] = (this._seed * 31 + i * 17) & 0xff;
          }
          this._seed += 1;
          return arr;
        },
      },
    },
    {
      name: 'Math.random fallback',
      crypto: undefined,
    },
  ];

  for (const mode of cryptoModes) {
    const keys = [];
    const hm = await bootSpaHarness({
      url: '/admin?tab=settings',
      extraGlobals: { crypto: mode.crypto },
      onApi: createDefaultAdminApi({
        feedbackStatus: onlineStatus,
        custom: (req) => {
          if (req.pathname === '/admin/api/feedback/submit' && req.method === 'POST') {
            keys.push(req.body.get('idempotencyKey'));
            return { id: `fb_${keys.length}`, status: 'pending', webDetailUrl: 'https://malpha.cc/feedback#ok' };
          }
          return undefined;
        },
      }),
    });
    t.after(() => hm.dispose());

    await hm.input('#fb-description', '第一条测试草稿内容用于验证幂等键格式。');
    await hm.submit('#fb-submit-form');
    await hm.input('#fb-description', '第二条测试草稿内容用于验证幂等键轮换。');
    await hm.submit('#fb-submit-form');

    assert.equal(keys.length, 2, `${mode.name}: expected 2 submitted keys`);
    assert.match(keys[0], idKeyRe, `${mode.name}: key[0] must be 32..36 ASCII chars`);
    assert.match(keys[1], idKeyRe, `${mode.name}: key[1] must be 32..36 ASCII chars`);
    assert.notEqual(keys[0], keys[1], `${mode.name}: consecutive keys must be distinct`);
  }

  // 2. Integrated form retry / edit / attachment / category / diagnostics / success rotation behavior
  const submitKeys = [];
  let shouldFailSubmit = true;
  const h = await bootSpaHarness({
    url: '/admin?tab=settings',
    onApi: createDefaultAdminApi({
      feedbackStatus: onlineStatus,
      custom: (req) => {
        if (req.pathname === '/admin/api/feedback/submit' && req.method === 'POST') {
          submitKeys.push(req.body.get('idempotencyKey'));
          if (shouldFailSubmit) return mockResponse(504, { message: 'network timeout' });
          return { id: `fb_ok_${submitKeys.length}`, status: 'pending', webDetailUrl: 'https://malpha.cc/feedback#ok' };
        }
        return undefined;
      },
    }),
  });
  t.after(() => h.dispose());

  // Attempt 1 fails -> records k1
  await h.input('#fb-description', '第一次提交时遭遇弱网超时的详细描述内容。');
  await h.submit('#fb-submit-form');
  assert.equal(submitKeys.length, 1);
  const k1 = submitKeys[0];
  assert.match(k1, idKeyRe);

  // Attempt 2 retries unchanged draft -> MUST reuse exact same idempotencyKey
  await h.submit('#fb-submit-form');
  assert.equal(submitKeys.length, 2);
  assert.equal(submitKeys[1], k1, 'retry after failed submission must reuse identical idempotencyKey');

  // Modify description -> MUST rotate to k2
  await h.input('#fb-description', '补充了复现步骤后的第二次草稿描述内容。');
  await h.submit('#fb-submit-form');
  const k2 = submitKeys[2];
  assert.match(k2, idKeyRe);
  assert.notEqual(k2, k1, 'modifying description must rotate idempotencyKey');

  // Retry unchanged modified draft -> MUST reuse k2
  await h.submit('#fb-submit-form');
  assert.equal(submitKeys[3], k2, 'retrying modified draft without edits must reuse k2');

  // Add PNG attachment -> MUST rotate to k3
  const imgInput = h.assertNodePresent('#fb-images-input');
  imgInput.files = [new MockFile(['shot'], 'shot1.png', { type: 'image/png', size: 2048 })];
  imgInput.dispatchEvent(new DomEvent('change', { bubbles: true }));
  await h.settle();
  await h.submit('#fb-submit-form');
  const k3 = submitKeys[4];
  assert.match(k3, idKeyRe);
  assert.notEqual(k3, k2, 'adding screenshot attachment must rotate idempotencyKey');

  // Remove PNG attachment -> MUST rotate to k4
  await h.click('button[data-fb-remove-img="0"]');
  await h.submit('#fb-submit-form');
  const k4 = submitKeys[5];
  assert.match(k4, idKeyRe);
  assert.notEqual(k4, k3, 'removing screenshot attachment must rotate idempotencyKey');

  // Change category -> MUST rotate to k5
  await h.change('#fb-category', 'perf');
  await h.submit('#fb-submit-form');
  const k5 = submitKeys[6];
  assert.notEqual(k5, k4, 'changing category must rotate idempotencyKey');

  // Toggle includeDiagnostics -> MUST rotate to k6
  await h.change('#fb-include-diag', false);
  await h.submit('#fb-submit-form');
  const k6 = submitKeys[7];
  assert.notEqual(k6, k5, 'toggling includeDiagnostics must rotate idempotencyKey');

  // Succeed with k6, then submit a new draft after repaint -> MUST rotate to k7
  shouldFailSubmit = false;
  await h.submit('#fb-submit-form');
  assert.equal(submitKeys[8], k6, 'final retry before success must still reuse k6');

  await h.input('#fb-description', '上一条成功提交后发起的一条全新反馈内容。');
  await h.submit('#fb-submit-form');
  const k7 = submitKeys[9];
  assert.match(k7, idKeyRe);
  assert.notEqual(k7, k6, 'successful submission must rotate idempotencyKey for subsequent drafts');
});

test('feedback identity displays custom displayName without forced @ and ★ core_user badge ONLY in settings feedback card (omitted from overview and topbar)', async (t) => {
  const coreUserStatus = {
    bound: true,
    online: true,
    displayName: '核心测试官',
    nickname: '核心测试官',
    githubLogin: '',
    codeTail: '9Z8Y',
    tier: 'regular',
    tierLabel: '正式用户',
    canSubmitNow: true,
    portalUrl: 'https://malpha.cc/feedback',
    badges: [
      { code: 'core_user', label: '核心用户', icon: 'star', tier: 3, isFeatured: true },
    ],
    telemetry: {
      autoUploadDefault: true,
      serverAllowed: true,
      localPreference: '',
      effectiveEnabled: true,
    },
  };

  // 1. Overview tab & topbar must NOT render feedback identity badges or call /admin/api/feedback/*
  const h = await bootSpaHarness({
    url: '/admin?tab=overview',
    onApi: createDefaultAdminApi({
      feedbackStatus: coreUserStatus,
      custom: (req) => {
        if (req.pathname === '/admin/api/status') {
          return {
            libraries: 2,
            series: 10,
            books: 50,
            comicBytes: 1024,
            bgmMatched: 8,
            configured115: false,
            webdavAccounts: 0,
            version: 'v0.0.0-test',
            dataDir: '/data',
          };
        }
        return undefined;
      },
    }),
  });
  t.after(() => h.dispose());

  h.assertNodeAbsent('#admin-feedback-topbar-slot', 'admin topbar must not render feedback identity slot');
  h.assertNodeAbsent('#admin-feedback-topbar-badge', 'admin topbar must not render feedback identity badge');
  h.assertNodeAbsent('#admin-overview-feedback-identity', 'overview card must not render feedback identity row');
  assert.equal(
    h.requests.some((r) => r.pathname.startsWith('/admin/api/feedback/')),
    false,
    'overview tab must not call /admin/api/feedback/status',
  );

  // 2. Settings tab feedback card shows displayName (without forced @) & ★ 核心用户 badge
  await h.navigateTo('/admin?tab=settings');
  const handleEl = h.assertNodePresent('#admin-feedback-card .fb-handle');
  assert.equal(handleEl.textContent, '核心测试官');
  assert.equal(h.assertNodePresent('#admin-feedback-card').textContent.includes('@核心测试官'), false, 'displayName must not get forced @ prefix');
  const coreBadge = h.assertNodePresent('#admin-feedback-card .fb-badge.fb-badge-core-user');
  assert.equal(coreBadge.querySelector('.fb-badge-mark').textContent, '★');
  assert.match(coreBadge.textContent, /核心用户/);
  h.assertNodeAbsent('#admin-feedback-topbar-slot');
  h.assertNodeAbsent('#admin-feedback-topbar-badge');
});

test('1A feedback telemetry toggle defaults by code type, calls PUT /admin/api/feedback/telemetry, preserves badge, and opens plaintext preview modal', async (t) => {
  const maintainerStatus = {
    bound: true,
    online: true,
    displayName: '核心测试官',
    nickname: '核心测试官',
    githubLogin: '',
    tier: 'regular',
    canSubmitNow: true,
    portalUrl: 'https://malpha.cc/feedback',
    badges: [{ code: 'core_user', label: '核心用户', icon: 'star', tier: 3, isFeatured: true }],
    telemetry: {
      autoUploadDefault: true,
      serverAllowed: true,
      localPreference: '',
      effectiveEnabled: true,
    },
  };
  const ordinaryStatus = {
    bound: true,
    online: true,
    displayName: '',
    nickname: 'plain_user',
    githubLogin: 'plain_user',
    tier: 'regular',
    canSubmitNow: true,
    portalUrl: 'https://malpha.cc/feedback',
    badges: [],
    telemetry: {
      autoUploadDefault: false,
      serverAllowed: true,
      localPreference: '',
      effectiveEnabled: false,
    },
  };
  const disallowedStatus = {
    ...ordinaryStatus,
    telemetry: {
      autoUploadDefault: false,
      serverAllowed: false,
      localPreference: '',
      effectiveEnabled: false,
    },
  };

  // 1. Ordinary code: toggle unchecked by default
  const hOrd = await bootSpaHarness({
    url: '/admin?tab=settings',
    onApi: createDefaultAdminApi({ feedbackStatus: ordinaryStatus }),
  });
  t.after(() => hOrd.dispose());
  assert.equal(hOrd.assertNodePresent('#fb-telemetry-toggle').checked, false, 'ordinary code telemetry toggle must default unchecked');

  // 2. Disallowed code: hides telemetry box completely
  const hDis = await bootSpaHarness({
    url: '/admin?tab=settings',
    onApi: createDefaultAdminApi({ feedbackStatus: disallowedStatus }),
  });
  t.after(() => hDis.dispose());
  hDis.assertNodeAbsent('#fb-telemetry-box', 'disallowed code must hide telemetry box');

  // 3. Maintainer code: defaults checked, toggling calls PUT, keeps badge & submit form, preview opens modal
  const hMaint = await bootSpaHarness({
    url: '/admin?tab=settings',
    onApi: createDefaultAdminApi({
      feedbackStatus: maintainerStatus,
      custom: (req) => {
        if (req.pathname === '/admin/api/feedback/telemetry' && req.method === 'PUT') {
          const nextEnabled = Boolean(req.body && req.body.enabled);
          return {
            ...maintainerStatus,
            telemetry: {
              ...maintainerStatus.telemetry,
              localPreference: nextEnabled ? '1' : '0',
              effectiveEnabled: nextEnabled,
            },
          };
        }
        if (req.pathname === '/admin/api/feedback/telemetry/preview' && req.method === 'GET') {
          return {
            summary: {
              schemaVersion: 1,
              appVersion: 'v0.0.0-test',
              libraryScale: { librariesCount: 2, seriesBucket: '1-100', booksBucket: '101-1k' },
            },
            summaryBytes: 128,
            diagnosticsText: '# MangaAlpha Diagnostic Report\n## Core Events (0)\n',
            diagnosticsBytes: 52,
            policy: maintainerStatus.telemetry,
          };
        }
        return undefined;
      },
    }),
  });
  t.after(() => hMaint.dispose());

  const toggle = hMaint.assertNodePresent('#fb-telemetry-toggle');
  assert.equal(toggle.checked, true, 'maintainer code telemetry toggle must default checked');

  await hMaint.change(toggle, false);
  const putCall = hMaint.requests.find((r) => r.pathname === '/admin/api/feedback/telemetry' && r.method === 'PUT');
  assert.ok(putCall, 'toggling checkbox must call PUT /admin/api/feedback/telemetry');
  assert.deepEqual(putCall.body, { enabled: false });

  const card = hMaint.assertNodePresent('#admin-feedback-card');
  assert.match(card.textContent, /核心测试官/);
  hMaint.assertNodePresent('#admin-feedback-card .fb-badge-core-user');
  hMaint.assertNodePresent('#fb-submit-form', 'manual feedback form must remain intact after disabling telemetry');
  assert.equal(hMaint.assertNodePresent('#fb-telemetry-toggle').checked, false);

  await hMaint.click('#fb-telemetry-preview-btn');
  assert.ok(hMaint.requests.some((r) => r.pathname === '/admin/api/feedback/telemetry/preview' && r.method === 'GET'));
  const modalBackdrop = hMaint.assertNodePresent('#modal-backdrop');
  assert.match(modalBackdrop.textContent, /遥测内容预览/);
  assert.match(hMaint.assertNodePresent('#fb-telemetry-preview-summary').textContent, /101-1k/);
  assert.match(hMaint.assertNodePresent('#fb-telemetry-preview-diag').textContent, /MangaAlpha Diagnostic Report/);

  await hMaint.click('#fb-telemetry-preview-close');
  hMaint.assertNodeAbsent('#modal-backdrop');
});

// ===========================================================================
// 5. Admin Jobs Tab (Adaptive Polling, Conditional Ingest, Jump & Cancel)
// ===========================================================================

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

// ===========================================================================
// 6. Admin Multi-User Management Tab (/admin?tab=users)
// ===========================================================================

test('admin multi-user management supports create, edit, library & mount scope (excluding remote_ma), reset password, disable/enable, kick, and delete', async (t) => {
  const libs = [
    { id: 'lib-local', name: '本地主库', providerType: 'local', enabled: true },
    { id: 'lib-union', name: '联合书库', providerType: 'union', enabled: true },
    { id: 'lib-rma', name: '远端挂载库', providerType: 'remote_ma', enabled: true, remoteAccountName: 'NAS-B' },
  ];
  let users = [
    {
      id: 'u-admin',
      username: 'admin',
      role: 'admin',
      enabled: true,
      allLibraries: true,
      allowNsfw: true,
      showNsfw: true,
      sessionCount: 1,
      apiKeyCount: 2,
      createdAt: '2026-01-01T00:00:00Z',
    },
    {
      id: 'u-alice',
      username: 'alice',
      role: 'user',
      enabled: true,
      allLibraries: false,
      allowedLibraryIds: ['lib-local', 'lib-union'],
      mountableLibraryIds: ['lib-local'],
      allowNsfw: false,
      showNsfw: false,
      sessionCount: 3,
      apiKeyCount: 1,
      createdAt: '2026-02-01T00:00:00Z',
    },
  ];

  const h = await bootSpaHarness({
    url: '/admin?tab=users',
    onApi: createDefaultAdminApi({
      custom: (req) => {
        if (req.pathname === '/admin/api/users' && req.method === 'GET') return users;
        if (req.pathname === '/admin/api/libraries' && req.method === 'GET') return libs;
        if (req.pathname === '/admin/api/users' && req.method === 'POST') {
          const created = {
            id: 'u-bob',
            role: 'user',
            enabled: true,
            sessionCount: 0,
            apiKeyCount: 0,
            createdAt: '2026-12-27T00:00:00Z',
            ...req.body,
          };
          users = [...users, created];
          return created;
        }
        if (req.pathname === '/admin/api/users/u-alice' && req.method === 'PUT') {
          users = users.map((u) => (u.id === 'u-alice' ? { ...u, ...req.body } : u));
          return users.find((u) => u.id === 'u-alice');
        }
        if (req.pathname === '/admin/api/users/u-alice/reset-password' && req.method === 'POST') {
          return { ok: true };
        }
        if (req.pathname === '/admin/api/users/u-alice/kick' && req.method === 'POST') {
          return { kickedSessions: 3 };
        }
        if (req.pathname === '/admin/api/users/u-alice' && req.method === 'DELETE') {
          users = users.filter((u) => u.id !== 'u-alice');
          return { ok: true };
        }
        return undefined;
      },
    }),
  });
  t.after(() => h.dispose());

  const tabBody = h.assertNodePresent('#admin-tab-body');
  assert.match(tabBody.textContent, /alice/);
  assert.match(tabBody.textContent, /可远端挂载 1 库/);

  // 1. Create ordinary user: validates password length/match, toggles custom scope, remote_ma disabled & excluded
  await h.click('#btn-create-user');
  await h.input('#usr-f-name', 'bob');
  await h.input('#usr-f-pw', 'short');
  await h.input('#usr-f-pw2', 'short');
  await h.submit('#usr-form');
  assert.equal(h.requests.filter((r) => r.pathname === '/admin/api/users' && r.method === 'POST').length, 0, 'short password must be rejected');

  await h.input('#usr-f-pw', 'pass12345');
  await h.input('#usr-f-pw2', 'mismatch1');
  await h.submit('#usr-form');
  assert.equal(h.requests.filter((r) => r.pathname === '/admin/api/users' && r.method === 'POST').length, 0, 'mismatched password must be rejected');

  // Switch to custom library scope
  await h.change('input[name="usr-lib-mode"][value="custom"]', true);
  assert.equal(h.assertNodePresent('#usr-lib-picker').style.display, '');
  const rmaCheckbox = h.assertNodePresent('input[data-usr-lib-disabled="remote_ma"]');
  assert.equal(rmaCheckbox.disabled, true, 'remote_ma library must be disabled for ordinary users');
  assert.match(h.assertNodePresent('#usr-lib-picker').textContent, /仅管理员自用，禁止二次分发/);

  // Physical library mount checkbox starts disabled until library is checked; union library has no mount option
  const mountLocal = h.assertNodePresent('input[data-usr-mount-for="lib-local"]');
  assert.equal(mountLocal.disabled, true);
  h.assertNodeAbsent('input[data-usr-mount-for="lib-union"]', 'union library must not have mountable checkbox');

  await h.change('input[name="usr-lib-id"][value="lib-local"]', true);
  assert.equal(mountLocal.disabled, false, 'checking physical library must enable its mount checkbox');
  await h.change(mountLocal, true);
  await h.change('#usr-f-nsfw', true);
  await h.input('#usr-f-pw', 'bob-secret-99 ');
  await h.input('#usr-f-pw2', 'bob-secret-99 ');
  await h.submit('#usr-form');

  const createCall = h.requests.find((r) => r.pathname === '/admin/api/users' && r.method === 'POST');
  assert.ok(createCall, 'expected POST /admin/api/users');
  assert.deepEqual(createCall.body, {
    username: 'bob',
    password: 'bob-secret-99 ',
    allLibraries: false,
    allowedLibraryIds: ['lib-local'],
    mountableLibraryIds: ['lib-local'],
    allowNsfw: true,
  });
  h.assertNodeAbsent('#modal-backdrop');

  // 2. Edit user: unchecking physical library automatically clears & disables its mount checkbox
  await h.click('button[data-usr-edit="u-alice"]');
  const editMountLocal = h.assertNodePresent('input[data-usr-mount-for="lib-local"]');
  assert.equal(editMountLocal.checked, true);
  await h.change('input[name="usr-lib-id"][value="lib-local"]', false);
  assert.equal(editMountLocal.disabled, true);
  assert.equal(editMountLocal.checked, false);
  await h.submit('#usr-form');

  const editCall = h.requests.find((r) => r.pathname === '/admin/api/users/u-alice' && r.method === 'PUT');
  assert.ok(editCall, 'expected PUT /admin/api/users/u-alice');
  assert.deepEqual(editCall.body, {
    username: 'alice',
    allLibraries: false,
    allowedLibraryIds: ['lib-union'],
    mountableLibraryIds: [],
    allowNsfw: false,
  });

  // 3. Reset password (preserves trailing whitespace)
  await h.click('button[data-usr-reset="u-alice"]');
  await h.input('#usr-reset-pw', 'new-pass-88 ');
  await h.input('#usr-reset-pw2', 'new-pass-88 ');
  await h.submit('#usr-reset-form');
  const resetCall = h.requests.find((r) => r.pathname === '/admin/api/users/u-alice/reset-password' && r.method === 'POST');
  assert.ok(resetCall, 'expected POST reset-password');
  assert.deepEqual(resetCall.body, { password: 'new-pass-88 ' });

  // 4. Disable (with confirm modal) then re-enable (direct)
  await h.click('button[data-usr-toggle="u-alice"]');
  await confirmDialog(h);
  const disableCall = h.requests.filter((r) => r.pathname === '/admin/api/users/u-alice' && r.method === 'PUT').at(-1);
  assert.ok(disableCall);
  assert.deepEqual(disableCall.body, { enabled: false });

  await h.click('button[data-usr-toggle="u-alice"]');
  const enableCall = h.requests.filter((r) => r.pathname === '/admin/api/users/u-alice' && r.method === 'PUT').at(-1);
  assert.ok(enableCall);
  assert.deepEqual(enableCall.body, { enabled: true });

  // 5. Kick sessions (with confirm modal)
  await h.click('button[data-usr-kick="u-alice"]');
  await confirmDialog(h);
  assert.ok(h.requests.some((r) => r.pathname === '/admin/api/users/u-alice/kick' && r.method === 'POST'));
  assert.ok(h.toastHistory.some((x) => x.text.includes('已下线 3 个会话')));

  // 6. Delete user (with confirm modal)
  await h.click('button[data-usr-del="u-alice"]');
  await confirmDialog(h);
  assert.ok(h.requests.some((r) => r.pathname === '/admin/api/users/u-alice' && r.method === 'DELETE'));
  h.assertNodeAbsent('button[data-usr-del="u-alice"]');
});

// ===========================================================================
// 7. AI Agent One-Click Authorization Page (/agent-auth/:requestID)
// ===========================================================================

test('AI Agent one-click authorization page blocks non-admin and handles admin approve/copy-key, reject, and 404 states', async (t) => {
  // 1. Non-admin is intercepted without calling admin API
  const hUser = await bootSpaHarness({
    url: '/agent-auth/req-nonadmin',
    auth: { isAdmin: false, role: 'user', userId: 'u-sub', username: 'sub' },
  });
  t.after(() => hUser.dispose());

  assert.match(hUser.assertNodePresent('#page-content').textContent, /需要管理员权限/);
  assert.equal(
    hUser.requests.some((r) => r.pathname.startsWith('/admin/api/agent/auth-requests/')),
    false,
    'non-admin must not fetch agent auth request',
  );

  // 2. Admin approves pending request, edits keyName, receives revealed key and copies it
  const hApprove = await bootSpaHarness({
    url: '/agent-auth/req-ok',
    onApi: createDefaultAdminApi({
      custom: (req) => {
        if (req.pathname === '/admin/api/agent/auth-requests/req-ok' && req.method === 'GET') {
          return {
            status: 'pending',
            verificationCode: '7391-ABCD',
            clientName: 'Codex CLI',
            purpose: 'Metadata matching',
            clientIp: '127.0.0.1',
            expiresAt: '2026-12-27T05:00:00Z',
          };
        }
        if (req.pathname === '/admin/api/agent/auth-requests/req-ok/approve' && req.method === 'POST') {
          return { key: 'ma_live_test_secret_key_123456' };
        }
        return undefined;
      },
    }),
  });
  t.after(() => hApprove.dispose());

  const approveContent = hApprove.assertNodePresent('#page-content');
  assert.match(approveContent.textContent, /7391-ABCD/);
  assert.match(approveContent.textContent, /Codex CLI/);
  assert.equal(hApprove.assertNodePresent('#agent-auth-key-name').value, 'AI Agent · Codex CLI');

  await hApprove.input('#agent-auth-key-name', 'My Custom Agent Key');
  await hApprove.click('#agent-auth-approve');

  const approveCall = hApprove.requests.find((r) => r.pathname === '/admin/api/agent/auth-requests/req-ok/approve' && r.method === 'POST');
  assert.ok(approveCall);
  assert.deepEqual(approveCall.body, { keyName: 'My Custom Agent Key' });
  assert.match(hApprove.assertNodePresent('#agent-auth-status-badge').textContent, /已批准（等待 Agent 领取）/);
  assert.match(hApprove.assertNodePresent('#agent-auth-result').textContent, /ma_live_test_secret_key_123456/);

  await hApprove.click('#agent-auth-copy-key');
  assert.deepEqual(hApprove.clipboardWrites, ['ma_live_test_secret_key_123456']);

  // 3. Admin rejects pending request -> refreshes to rejected badge without action buttons
  let reqStatus = 'pending';
  const hReject = await bootSpaHarness({
    url: '/agent-auth/req-rej',
    onApi: createDefaultAdminApi({
      custom: (req) => {
        if (req.pathname === '/admin/api/agent/auth-requests/req-rej' && req.method === 'GET') {
          return {
            status: reqStatus,
            verificationCode: '9988-WXYZ',
            clientName: 'Unknown Bot',
            purpose: 'Test',
            clientIp: '127.0.0.1',
            expiresAt: '2026-12-27T05:00:00Z',
          };
        }
        if (req.pathname === '/admin/api/agent/auth-requests/req-rej/reject' && req.method === 'POST') {
          reqStatus = 'rejected';
          return { ok: true };
        }
        return undefined;
      },
    }),
  });
  t.after(() => hReject.dispose());

  await hReject.click('#agent-auth-reject');
  assert.ok(hReject.requests.some((r) => r.pathname === '/admin/api/agent/auth-requests/req-rej/reject' && r.method === 'POST'));
  assert.match(hReject.assertNodePresent('#agent-auth-status-badge').textContent, /已拒绝/);
  hReject.assertNodeAbsent('#agent-auth-approve');
  hReject.assertNodeAbsent('#agent-auth-reject');

  // 4. Expired / 404 request renders graceful unavailable card
  const hNotFound = await bootSpaHarness({
    url: '/agent-auth/req-expired',
    onApi: createDefaultAdminApi({
      custom: (req) => {
        if (req.pathname === '/admin/api/agent/auth-requests/req-expired') {
          return mockResponse(404, { message: '授权请求已过期' });
        }
        return undefined;
      },
    }),
  });
  t.after(() => hNotFound.dispose());

  assert.match(hNotFound.assertNodePresent('#page-content').textContent, /授权请求不可用/);
  assert.match(hNotFound.assertNodePresent('#page-content').textContent, /授权请求已过期/);
});

// ===========================================================================
// 8. /account#kobo Official Tutorial Guide Card (No Legacy #kobo-wizard)
// ===========================================================================

test('v4.2 #7: /account#kobo renders Kobo devices and collapses official offline patch guide inside add-device <details> without legacy #kobo-wizard', async (t) => {
  const h = await bootSpaHarness({
    url: '/account#kobo',
    onApi: (req) => {
      if (req.pathname === '/admin/api/me') {
        return {
          isAdmin: true,
          user: { id: 'u-admin', username: 'admin', allowNsfw: true, showNsfw: true },
          preferences: { lowBandwidthPolicy: 'off', lowBandwidthEffective: false, lowBandwidthMode: null },
          visibleLibraries: [],
          authorizedLibraries: [],
          hiddenLibraryIds: [],
          clients: {},
          currentDevice: null,
        };
      }
      if (req.pathname === '/admin/api/auth/api-keys') return [];
      if (req.pathname === '/admin/api/bangumi/tracker') return null;
      if (req.pathname === '/admin/api/me/devices') return { devices: [] };
      if (req.pathname === '/admin/api/me/kobo/devices') {
        return {
          devices: [{ id: 'k1', name: 'Libra 2', tokenPreview: 'abcd' }],
          models: [],
          koboBaseUrl: 'http://127.0.0.1:25600/kobo',
        };
      }
      return undefined;
    },
  });
  t.after(() => h.dispose());

  h.assertNodeAbsent('#kobo-wizard', 'legacy #kobo-wizard must not exist');
  h.assertNodeAbsent('#kobo-patch-result', 'legacy #kobo-patch-result must not exist');
  assert.equal(
    h.requests.some((r) => r.pathname.includes('/kobopatch')),
    false,
    'must never call removed kobopatch endpoint',
  );

  const koboList = h.assertNodePresent('#kobo [data-kobo-devices]');
  assert.match(koboList.textContent, /Libra 2/);
  assert.match(h.assertNodePresent('#acc-connections-count').textContent, /1 个连接/);

  // #kobo-offline-patch-card must exist ONLY inside the collapsed <details><summary>新增 Kobo 设备</summary>
  const allPatchCards = h.document.querySelectorAll('#kobo-offline-patch-card');
  assert.equal(allPatchCards.length, 1, 'exactly one #kobo-offline-patch-card must exist');
  const patchCard = allPatchCards[0];
  const enclosingDetails = patchCard.closest('details');
  assert.ok(enclosingDetails, '#kobo-offline-patch-card must be enclosed inside <details>');
  assert.equal(enclosingDetails.open, false, 'add-device <details> must default collapsed');
  assert.equal(enclosingDetails.querySelector('summary').textContent, '新增 Kobo 设备');
  assert.match(patchCard.textContent, /Kobo 离线检测补丁（可选进阶）/);
  const guideLink = h.assertNodePresent('#kobo-offline-patch-link');
  assert.equal(guideLink.getAttribute('href'), 'https://malpha.cc/manual/account/kobo-offline-patch');
});
