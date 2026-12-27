'use strict';

const test = require('node:test');
const assert = require('node:assert/strict');
const {
  bootSpaHarness,
  mockResponse,
} = require('./lib/spa-test-harness.cjs');

// ---------------------------------------------------------------------------
// Shared Fixtures & Helpers
// ---------------------------------------------------------------------------

function defaultAdminApiFallback(req) {
  if (req.pathname === '/admin/api/update/status') return { currentVersion: 'v1.0.0', hasUpdate: false };
  if (req.pathname === '/admin/api/account') return { hasRefreshToken: false, hasAccessToken: false, updatedAt: '' };
  if (req.pathname === '/admin/api/webdav-accounts') return [];
  if (req.pathname === '/admin/api/gdrive-accounts') return [];
  if (req.pathname === '/admin/api/remote-accounts') return [];
  if (req.pathname === '/admin/api/cd2-watch') return null;
  if (req.pathname === '/admin/api/schedules') return { timezone: 'UTC', schedules: {} };
  if (req.pathname === '/admin/api/sweep-prefs') return { prefs: {} };
  if (req.pathname === '/admin/api/metadata/overview') return { repos: [], sources: [], syncs: [], libraryChains: {} };
  if (req.pathname === '/admin/api/bangumi/status') {
    return {
      totalSeries: 0, matchedCount: 0, pendingCount: 0, unmatchedCount: 0,
      showNsfw: true, proxyUrl: '',
      archive: { ready: true, state: 'idle' },
      archiveSource: { source: 'zh_cn', customUrl: '', metaUrl: '' },
      archiveSchedule: { enabled: false, frequency: 'weekly', dayOfWeek: 4, dayOfMonth: 1, timeOfDay: '06:00' },
    };
  }
  if (req.pathname === '/admin/api/bangumi/tracker') return {};
  if (req.pathname === '/admin/api/cache') return { entries: [] };
  if (req.pathname === '/admin/api/diagnostics') return { status: {}, events: [] };
  if (req.pathname === '/admin/api/archive-passwords') return { groups: [], totalPasswords: 0, totalBindings: 0 };
  return undefined;
}

function makeBaseSettings(extra = {}) {
  return {
    api_rate_per_second: '1',
    api_rate_burst: '1',
    downurl_ttl_seconds: '1200',
    page_prefetch_count: '2',
    volume_index_prefetch_remaining_pages: '10',
    range_block_size: String(1048576),
    range_cache_max_bytes: String(10485760),
    page_cache_max_bytes: String(10485760),
    max_page_size: String(104857600),
    default_cover_policy: 'metadata_first',
    eink_server_offload_enabled: 'true',
    kobo_convert_qps: '1',
    kobo_cache_max_gib: '4',
    kobo_base_url: '',
    kobo_upload_max_book_mib: '300',
    kobo_upload_user_quota_gib: '2',
    kobo_compat_host: '',
    kobo_offline_compat_enabled: 'true',
    ...extra,
  };
}

// ===========================================================================
// 1. Remote Mount Accounts Card & Modal (/admin?tab=sources)
// ===========================================================================

test('R3-1: remote mount accounts card renders list (zero pushProgress UI/payload), toggles all auth modes, tests connection, saves & deletes account', async (t) => {
  const accounts = [
    {
      id: 'rm_1',
      name: 'Main MA',
      kind: 'mangaalpha',
      baseUrl: 'http://10.0.0.2:25600',
      authMode: 'api_key',
      hasSecret: true,
      remoteInstanceId: 'aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee',
      ratePerSecond: 6,
    },
    {
      id: 'rm_2',
      name: 'Home SW',
      kind: 'suwayomi',
      baseUrl: 'http://10.0.0.3:4567',
      authMode: 'none',
      hasSecret: false,
      insecureTls: true,
      ratePerSecond: 4,
    },
  ];
  let sourceListFetches = 0;

  const h = await bootSpaHarness({
    url: '/admin?tab=sources',
    onApi: (req) => {
      if (req.pathname === '/admin/api/remote-accounts' && req.method === 'GET') {
        sourceListFetches += 1;
        return accounts;
      }
      if (req.pathname === '/admin/api/libraries') return [];
      if (req.pathname === '/admin/api/remote-accounts/test' && req.method === 'POST') {
        return { status: 'ok', kind: 'mangaalpha', instanceId: '11111111-2222-4333-8444-555555555555' };
      }
      if (req.pathname === '/admin/api/remote-accounts' && req.method === 'POST') {
        return { id: 'rm_new', ...req.body };
      }
      if (req.pathname === '/admin/api/remote-accounts/rm_2' && req.method === 'DELETE') {
        return mockResponse(204, null);
      }
      return defaultAdminApiFallback(req);
    },
  });
  t.after(() => h.dispose());

  // Card renders accounts cleanly without any push_progress badge
  const card = h.assertNodePresent('#admin-remote-accounts-card');
  assert.match(card.textContent, /Main MA/);
  assert.match(card.textContent, /同族 MangaAlpha/);
  assert.match(card.textContent, /已存密钥/);
  assert.match(card.textContent, /aaaaaaaa…/);
  assert.match(card.textContent, /Home SW/);
  assert.match(card.textContent, /GraphQL/);
  assert.match(card.textContent, /跳过 TLS/);
  assert.equal(card.textContent.includes('回传进度'), false, 'R3-1: card must not render 回传进度 badge');

  // Inline test button on row
  h.clearLogs();
  const fetchesBeforeRowTest = sourceListFetches;
  await h.click('button[data-rm-test="rm_1"]');
  const rowTestReq = h.requests.find((r) => r.pathname === '/admin/api/remote-accounts/test' && r.method === 'POST');
  assert.ok(rowTestReq, 'expected POST /admin/api/remote-accounts/test from row button');
  assert.deepEqual(rowTestReq.body, { id: 'rm_1' });
  assert.ok(sourceListFetches > fetchesBeforeRowTest, 'successful row test with instanceId must refresh sources');

  // Open Add Account modal -> verify zero #rm-push-progress & auth mode field toggling
  h.clearLogs();
  await h.click('#rm-add-btn');
  h.assertNodeAbsent('#rm-push-progress', 'R3-1: modal must not render #rm-push-progress');
  assert.equal(h.assertNodePresent('#modal-body').textContent.includes('回传进度'), false);

  const authSel = h.assertNodePresent('#rm-auth-mode');
  const userWrap = h.assertNodePresent('#rm-user-wrap');
  const secretWrap = h.assertNodePresent('#rm-secret-wrap');

  // Default mangaalpha + api_key: user hidden, secret visible
  assert.equal(authSel.value, 'api_key');
  assert.equal(userWrap.style.display, 'none');
  assert.equal(secretWrap.style.display, '');

  // basic -> user visible, secret visible
  await h.change('#rm-auth-mode', 'basic');
  assert.equal(userWrap.style.display, '');
  assert.equal(secretWrap.style.display, '');

  // bearer -> user hidden, secret visible
  await h.change('#rm-auth-mode', 'bearer');
  assert.equal(userWrap.style.display, 'none');
  assert.equal(secretWrap.style.display, '');

  // none -> both hidden
  await h.change('#rm-auth-mode', 'none');
  assert.equal(userWrap.style.display, 'none');
  assert.equal(secretWrap.style.display, 'none');

  // Back to api_key, fill form, test connection & save
  await h.change('#rm-auth-mode', 'api_key');
  await h.input('#rm-name', 'Branch MA');
  await h.input('#rm-url', 'http://10.0.0.9:25600');
  await h.input('#rm-secret', 'api-key-fixture');

  const fetchesBeforeSave = sourceListFetches;
  await h.click('#rm-modal-test');
  const testResultEl = h.assertNodePresent('#rm-test-result');
  assert.equal(testResultEl.style.display, '');
  assert.equal(testResultEl.style.color, 'var(--success)');
  assert.match(testResultEl.textContent, /11111111-2222-4333-8444-555555555555/);

  await h.click('#rm-modal-save');
  const testReq = h.requests.find((r) => r.pathname === '/admin/api/remote-accounts/test' && r.method === 'POST');
  const saveReq = h.requests.find((r) => r.pathname === '/admin/api/remote-accounts' && r.method === 'POST');
  assert.ok(testReq, 'expected POST /admin/api/remote-accounts/test');
  assert.ok(saveReq, 'expected POST /admin/api/remote-accounts');
  assert.equal(saveReq.body.name, 'Branch MA');
  assert.equal(saveReq.body.kind, 'mangaalpha');
  assert.equal(saveReq.body.authMode, 'api_key');
  assert.equal(saveReq.body.remoteInstanceId, '11111111-2222-4333-8444-555555555555');
  assert.equal(Object.prototype.hasOwnProperty.call(saveReq.body, 'pushProgress'), false, 'R3-1: POST payload must not contain pushProgress');
  assert.equal(Object.prototype.hasOwnProperty.call(saveReq.body, 'push_progress'), false, 'R3-1: POST payload must not contain push_progress');
  assert.ok(sourceListFetches > fetchesBeforeSave, 'saving account must refresh sources list');
  assert.equal(h.toastHistory.some((x) => x.kind === 'error'), false);
  h.assertNodeAbsent('#modal-backdrop');

  // Delete remote account goes through confirmModal
  h.clearLogs();
  await h.click('button[data-rm-del="rm_2"]');
  h.assertNodePresent('#confirm-backdrop');
  await h.click('#confirm-ok-btn');
  const delReq = h.requests.find((r) => r.pathname === '/admin/api/remote-accounts/rm_2' && r.method === 'DELETE');
  assert.ok(delReq, 'expected DELETE /admin/api/remote-accounts/rm_2 after confirm');
});

test('editing remote account clears probedInstanceID on baseUrl edit, blocks simple_login for mangaalpha, and renders pure CSS vars', async (t) => {
  let failTest = true;
  const accounts = [
    {
      id: 'rm_1',
      name: 'Main MA',
      kind: 'mangaalpha',
      baseUrl: 'http://10.0.0.2:25600',
      authMode: 'api_key',
      hasSecret: true,
      remoteInstanceId: 'aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee',
      ratePerSecond: 6,
    },
  ];

  const h = await bootSpaHarness({
    url: '/admin?tab=sources',
    clearBootLogs: true,
    onApi: (req) => {
      if (req.pathname === '/admin/api/remote-accounts' && req.method === 'GET') return accounts;
      if (req.pathname === '/admin/api/libraries') return [];
      if (req.pathname === '/admin/api/remote-accounts/test' && req.method === 'POST') {
        if (failTest) return mockResponse(502, { message: '上游不可达' });
        return { status: 'ok', kind: 'mangaalpha', instanceId: '99999999-2222-4333-8444-555555555555' };
      }
      if (req.pathname === '/admin/api/remote-accounts/rm_1' && req.method === 'PUT') {
        return { id: 'rm_1', ...req.body };
      }
      return defaultAdminApiFallback(req);
    },
  });
  t.after(() => h.dispose());

  // 1. Open edit modal for existing mangaalpha account
  await h.click('button[data-rm-edit="rm_1"]');
  h.assertNodeAbsent('#rm-push-progress');
  assert.equal(h.assertNodePresent('#rm-kind').disabled, true, 'kind selector must be disabled when editing');
  const authSel = h.assertNodePresent('#rm-auth-mode');
  const simpleOpt = authSel.querySelector('option[value="simple_login"]');
  assert.ok(simpleOpt, 'expected simple_login option in #rm-auth-mode');
  assert.equal(simpleOpt.hidden, true);
  assert.equal(simpleOpt.disabled, true);

  // Failed test renders pure var(--danger), then successful test renders pure var(--success)
  await h.click('#rm-modal-test');
  const testRes = h.assertNodePresent('#rm-test-result');
  assert.equal(testRes.style.display, '');
  assert.equal(testRes.style.color, 'var(--danger)');
  assert.match(testRes.textContent, /上游不可达/);

  failTest = false;
  await h.click('#rm-modal-test');
  assert.equal(testRes.style.color, 'var(--success)');

  // Editing #rm-url immediately clears probedInstanceID and hides #rm-test-result
  await h.input('#rm-url', 'http://10.0.0.99:25600');
  assert.equal(testRes.style.display, 'none');
  assert.equal(testRes.textContent, '');

  await h.input('#rm-secret', 'new-key');
  h.clearLogs();
  await h.click('#rm-modal-save');
  const putReq = h.requests.find((r) => r.pathname === '/admin/api/remote-accounts/rm_1' && r.method === 'PUT');
  assert.ok(putReq, 'expected PUT /admin/api/remote-accounts/rm_1');
  assert.equal(putReq.body.remoteInstanceId, '', 'editing baseUrl must clear probedInstanceID before save');
  assert.equal(Object.prototype.hasOwnProperty.call(putReq.body, 'pushProgress'), false);

  // 2. Switching new modal between mangaalpha & suwayomi enables/disables simple_login and resets authMode
  await h.click('#rm-add-btn');
  const kindSel2 = h.assertNodePresent('#rm-kind');
  const authSel2 = h.assertNodePresent('#rm-auth-mode');
  const simpleOpt2 = authSel2.querySelector('option[value="simple_login"]');
  assert.ok(simpleOpt2, 'expected simple_login option');
  assert.equal(simpleOpt2.disabled, true);
  assert.equal(simpleOpt2.hidden, true);

  await h.change(kindSel2, 'suwayomi');
  assert.equal(authSel2.value, 'none');
  assert.equal(simpleOpt2.disabled, false);
  assert.equal(simpleOpt2.hidden, false);

  await h.change(authSel2, 'simple_login');
  assert.equal(h.assertNodePresent('#rm-user-wrap').style.display, '');
  assert.equal(h.assertNodePresent('#rm-secret-wrap').style.display, '');

  await h.change(kindSel2, 'mangaalpha');
  assert.equal(authSel2.value, 'api_key', 'switching back to mangaalpha must reset simple_login -> api_key');
  assert.equal(simpleOpt2.disabled, true);
  assert.equal(simpleOpt2.hidden, true);
});

// ===========================================================================
// 2. Create / Edit Library Modal Linkage & Remote Target Loader (/admin?tab=libraries)
// ===========================================================================

test('create & edit library modals hide and clear Crypt, Watch (cancelling localfs/probe), OneShot, and suwayomi default all target when switching providers', async (t) => {
  const remoteAccounts = [
    { id: 'rm_ma_1', name: 'Main MA', kind: 'mangaalpha', baseUrl: 'http://10.0.0.2:25600', authMode: 'api_key', hasSecret: true, ratePerSecond: 6 },
    { id: 'rm_sw_1', name: 'Home Suwayomi', kind: 'suwayomi', baseUrl: 'http://10.0.0.3:4567', authMode: 'none', hasSecret: false, ratePerSecond: 6 },
  ];
  const existingLibs = [
    { id: 'lib-rma-existing', name: 'Existing RMA', providerType: 'remote_ma', enabled: true, remoteAccountId: 'rm_ma_1', remoteAccountName: 'Main MA', remoteTargetId: 'T1' },
  ];

  const h = await bootSpaHarness({
    url: '/admin?tab=libraries',
    clearBootLogs: true,
    onApi: (req) => {
      if (req.pathname === '/admin/api/libraries' && req.method === 'GET') return existingLibs;
      if (req.pathname === '/admin/api/libraries' && req.method === 'POST') return { id: 'lib-new', ...req.body };
      if (req.pathname === '/admin/api/remote-accounts') return remoteAccounts;
      if (req.pathname === '/admin/api/localfs/probe') return { supported: true, watchable: true };
      return defaultAdminApiFallback(req);
    },
  });
  t.after(() => h.dispose());

  // 1a. Typing a local path schedules debounced localfs/probe; switching to remote_ma cancels it
  await h.click('#lib-create-open-btn');
  const provSel = h.assertNodePresent('#nl-provider');
  await h.change(provSel, 'local');
  h.clearLogs();
  await h.input('#nl-local-path', '/data/comics');
  await h.change(provSel, 'remote_ma');
  await h.advanceTime(1000);
  assert.equal(
    h.requests.some((r) => r.pathname === '/admin/api/localfs/probe'),
    false,
    'switching away from local must cancel debounced localfs/probe',
  );

  // 1b. Populate local options (crypt + watch + oneshot), then switch to remote_ma -> must hide AND clear all!
  await h.change(provSel, 'local');
  await h.input('#nl-local-path', '');
  await h.change('#nl-crypt-enabled', true);
  await h.input('#nl-crypt-pw', 'my-secret');
  await h.input('#nl-crypt-pw2', 'my-salt');
  h.assertNodePresent('#nl-watch-enabled').checked = true;
  await h.change('#nl-oneshot', true);
  await h.input('#nl-oneshots-dir', '_oneshots');

  h.clearLogs();
  await h.change(provSel, 'remote_ma');

  assert.equal(h.assertNodePresent('#nl-remote-mount-box').style.display, '');
  assert.equal(h.assertNodePresent('#nl-crypt-wrap').style.display, 'none');
  assert.equal(h.assertNodePresent('#nl-oneshot-wrap').style.display, 'none');
  assert.equal(h.assertNodePresent('#nl-oneshots-dir-wrap').style.display, 'none');
  assert.equal(h.assertNodePresent('#nl-crypt-enabled').checked, false);
  assert.equal(h.assertNodePresent('#nl-crypt-pw').value, '');
  assert.equal(h.assertNodePresent('#nl-crypt-pw2').value, '');
  assert.equal(h.assertNodePresent('#nl-watch-enabled').checked, false);
  assert.equal(h.assertNodePresent('#nl-oneshot').checked, false);
  assert.equal(h.assertNodePresent('#nl-oneshots-dir').value, '');
  assert.equal(h.assertNodePresent('#nl-rm-account').value, 'rm_ma_1');

  // Submit remote_ma create -> payload includes remoteAccountId & remoteTargetId, excludes crypt & oneshotsDirectory
  await h.input('#nl-name', 'Mounted Main');
  await h.input('#nl-rm-target', 'pub-lib-99');
  await h.click('#nl-create-btn');

  const postReq = h.requests.find((r) => r.pathname === '/admin/api/libraries' && r.method === 'POST');
  assert.ok(postReq, 'expected POST /admin/api/libraries');
  assert.equal(postReq.body.providerType, 'remote_ma');
  assert.equal(postReq.body.remoteAccountId, 'rm_ma_1');
  assert.equal(postReq.body.remoteTargetId, 'pub-lib-99');
  assert.equal(postReq.body.oneShot, false);
  assert.equal(postReq.body.watchEnabled, false);
  assert.equal(Object.prototype.hasOwnProperty.call(postReq.body, 'crypt'), false);
  assert.equal(Object.prototype.hasOwnProperty.call(postReq.body, 'oneshotsDirectory'), false);

  // 2. Re-open modal: verify suwayomi default 'all' target clears when switching back to remote_ma, while custom target is preserved
  await h.click('#lib-create-open-btn');
  const provSel2 = h.assertNodePresent('#nl-provider');
  await h.change(provSel2, 'suwayomi');
  assert.equal(h.assertNodePresent('#nl-rm-account').value, 'rm_sw_1');
  assert.equal(h.assertNodePresent('#nl-rm-target').value, 'all');
  assert.equal(h.assertNodePresent('#nl-crypt-wrap').style.display, 'none');

  await h.change(provSel2, 'remote_ma');
  assert.equal(h.assertNodePresent('#nl-rm-target').value, '', 'switching suwayomi -> remote_ma must clear default all');

  await h.input('#nl-rm-target', 'custom-id');
  await h.change(provSel2, 'suwayomi');
  await h.change(provSel2, 'remote_ma');
  assert.equal(h.assertNodePresent('#nl-rm-target').value, 'custom-id', 'custom target must be preserved across switch');

  // Switch back to local -> restores Crypt & OneShot sections
  await h.change(provSel2, 'local');
  assert.equal(h.assertNodePresent('#nl-remote-mount-box').style.display, 'none');
  assert.equal(h.assertNodePresent('#nl-crypt-wrap').style.display, '');
  assert.equal(h.assertNodePresent('#nl-oneshot-wrap').style.display, '');
  assert.equal(h.assertNodePresent('#nl-oneshots-dir-wrap').style.display, '');
  h.MA.core.closeModal();

  // 3. Edit Library modal on existing remote_ma library omits Crypt, Watch, and OneShot controls
  await h.click('button[data-lib-edit]');
  h.assertNodePresent('#el-name');
  h.assertNodePresent('#el-cover-policy');
  h.assertNodeAbsent('#el-oneshot');
  h.assertNodeAbsent('#el-oneshots-dir');
  h.assertNodeAbsent('#el-crypt-details');
  h.assertNodeAbsent('#el-watch-enabled');
});

test('remote mount target loader in create-library modal populates #nl-rm-target-select, syncs #nl-rm-target, handles account switch, Suwayomi categories, and errors', async (t) => {
  const remoteAccounts = [
    { id: 'rm_ma_1', name: '主站 MA', kind: 'mangaalpha', baseUrl: 'http://10.0.0.2:25600' },
    { id: 'rm_ma_2', name: '分站 MA', kind: 'mangaalpha', baseUrl: 'http://10.0.0.4:25600' },
    { id: 'rm_sw_1', name: '家用 Suwayomi', kind: 'suwayomi', baseUrl: 'http://10.0.0.3:4567' },
  ];
  let failNextTargets = false;

  const h = await bootSpaHarness({
    url: '/admin?tab=libraries',
    clearBootLogs: true,
    onApi: (req) => {
      if (req.pathname === '/admin/api/libraries') return [];
      if (req.pathname === '/admin/api/remote-accounts') return remoteAccounts;
      if (req.pathname.startsWith('/admin/api/remote-accounts/') && req.pathname.endsWith('/targets')) {
        if (failNextTargets) {
          failNextTargets = false;
          return mockResponse(500, { message: '上游检测到远端套娃挂载环路' });
        }
        if (req.pathname === '/admin/api/remote-accounts/rm_ma_1/targets') {
          return {
            targets: [
              { id: 'pub-lib-1', name: '我的漫画', kind: 'mangaalpha', seriesCount: 120, bookCount: 1500 },
              { id: 'pub-lib-2', name: '收藏合集', kind: 'mangaalpha', seriesCount: 12, bookCount: 80 },
            ],
          };
        }
        if (req.pathname === '/admin/api/remote-accounts/rm_ma_2/targets') {
          return {
            targets: [
              { id: 'pub-lib-9', name: '分站主库', kind: 'mangaalpha', seriesCount: 5, bookCount: 25 },
            ],
          };
        }
        if (req.pathname === '/admin/api/remote-accounts/rm_sw_1/targets') {
          return {
            targets: [
              { id: 'all', name: 'All Library', kind: 'suwayomi', seriesCount: 42, bookCount: 0 },
              { id: 'category:3', name: '连载追更', kind: 'suwayomi', seriesCount: 9, bookCount: 0 },
            ],
          };
        }
      }
      return defaultAdminApiFallback(req);
    },
  });
  t.after(() => h.dispose());

  await h.click('#lib-create-open-btn');
  await h.change('#nl-provider', 'remote_ma');

  const loadBtn = h.assertNodePresent('#nl-rm-load-targets-btn');
  const targetSel = h.assertNodePresent('#nl-rm-target-select');
  const targetInput = h.assertNodePresent('#nl-rm-target');
  const acctSel = h.assertNodePresent('#nl-rm-account');
  const statusEl = h.assertNodePresent('#nl-rm-targets-status');

  // 1. Load targets for rm_ma_1
  h.clearLogs();
  await h.click(loadBtn);
  assert.ok(h.requests.some((r) => r.pathname === '/admin/api/remote-accounts/rm_ma_1/targets'));
  assert.match(targetSel.textContent, /我的漫画 \(120 系列 \/ 1500 册\)/);
  assert.match(targetSel.textContent, /收藏合集 \(12 系列 \/ 80 册\)/);
  assert.equal(targetInput.value, 'pub-lib-1');
  assert.equal(statusEl.style.color, 'var(--success)');

  // 2. Picking another target option syncs #nl-rm-target
  await h.change(targetSel, 'pub-lib-2');
  assert.equal(targetInput.value, 'pub-lib-2');

  // 3. Manual override stays intact
  await h.input(targetInput, 'manual-target-id');
  assert.equal(targetInput.value, 'manual-target-id');

  // 4. Switching account auto-loads targets for rm_ma_2
  await h.change(acctSel, 'rm_ma_2');
  assert.ok(h.requests.some((r) => r.pathname === '/admin/api/remote-accounts/rm_ma_2/targets'));
  assert.match(targetSel.textContent, /分站主库 \(5 系列 \/ 25 册\)/);

  // 5. Suwayomi categories render cleanly and sync category:3 on select
  await h.change('#nl-provider', 'suwayomi');
  await h.click('#nl-rm-load-targets-btn');
  assert.match(targetSel.textContent, /连载追更 \(9 系列\)/);
  await h.change(targetSel, 'category:3');
  assert.equal(targetInput.value, 'category:3');

  // 6. Upstream error shows var(--danger) status and error toast
  failNextTargets = true;
  await h.click('#nl-rm-load-targets-btn');
  assert.equal(statusEl.style.color, 'var(--danger)');
  assert.match(statusEl.textContent, /套娃挂载环路/);
  assert.ok(h.toastHistory.some((x) => x.kind === 'error' && /套娃挂载环路/.test(x.text)));
});

// ===========================================================================
// 3. Library Cards, Schedule Modal, L3 Mount Summary, Union Filter & Export Cards
// ===========================================================================

test('P1-3 / R3-3 / R3-5 L3 / P2-B1: library menus, schedule modal, mountAccessSummary badges, union picker, and metadata export cards filter remote mount providers', async (t) => {
  const fixtureLibs = [
    { id: 'lib-loc', name: 'Local Dir', providerType: 'local', enabled: true, oneShot: false, oneshotsDirectory: '_oneshots', mountAccessSummary: { viewers: ['alice', 'bob'], mounters: ['alice'] } },
    { id: 'lib-loc-os', name: 'Local OneShot', providerType: 'local', enabled: true, oneShot: true, oneshotsDirectory: '' },
    { id: 'lib-rma', name: 'Remote MA', providerType: 'remote_ma', enabled: true, oneShot: false, oneshotsDirectory: '', remoteAccountName: 'Main MA', remoteTargetId: 'T1', mountAccessSummary: { viewers: ['admin'], mounters: ['admin'] } },
    { id: 'lib-sw', name: 'Suwayomi', providerType: 'suwayomi', enabled: true, oneShot: false, oneshotsDirectory: '', remoteAccountName: 'Home SW', remoteTargetId: 'all' },
    { id: 'lib-union', name: 'Union Shelf', providerType: 'union', enabled: true, oneShot: false, oneshotsDirectory: '_oneshots', unionLayers: [] },
  ];

  const h = await bootSpaHarness({
    url: '/admin?tab=libraries',
    onApi: (req) => {
      if (req.pathname === '/admin/api/libraries') return fixtureLibs;
      return defaultAdminApiFallback(req);
    },
  });
  t.after(() => h.dispose());

  // 1. [P1-3] Library card More menu hides physical extraction actions for remote_ma & suwayomi, keeps them for local
  h.assertNodePresent('button[data-lib-cover="lib-loc"]');
  h.assertNodePresent('button[data-lib-batch-covers="lib-loc"]');
  h.assertNodePresent('button[data-lib-batch-comicinfo="lib-loc"]');
  for (const rmID of ['lib-rma', 'lib-sw']) {
    h.assertNodeAbsent(`button[data-lib-cover="${rmID}"]`, `${rmID} must hide data-lib-cover`);
    h.assertNodeAbsent(`button[data-lib-batch-covers="${rmID}"]`, `${rmID} must hide data-lib-batch-covers`);
    h.assertNodeAbsent(`button[data-lib-batch-comicinfo="${rmID}"]`, `${rmID} must hide data-lib-batch-comicinfo`);
  }

  // 2. [P1-3] Schedule modal hides autoCoverLimit for remote_ma and keeps it for local
  await h.click('button[data-lib-schedule="lib-rma"]');
  h.assertNodeAbsent('#sch-cover-limit', 'remote_ma schedule modal must hide autoCoverLimit');
  h.MA.core.closeModal();

  await h.click('button[data-lib-schedule="lib-loc"]');
  h.assertNodePresent('#sch-cover-limit', 'local schedule modal must keep autoCoverLimit');
  h.MA.core.closeModal();

  // 3. [R3-5 L3] Physical library card renders read-only mountAccessSummary badge linking to /admin?tab=users (not on remote_ma)
  const locSummary = h.assertNodePresent('[data-lib-mount-summary="lib-loc"] a[href="/admin?tab=users"]');
  assert.match(locSummary.textContent, /可浏览：alice、bob · 可远端挂载：alice/);
  h.assertNodeAbsent('[data-lib-mount-summary="lib-rma"]', 'remote_ma must not render L3 physical mount summary');

  // 4. [R3-3] Create-Union picker & controller rules strictly exclude remote_ma & suwayomi (physical libraries only)
  await h.click('#lib-create-open-btn');
  await h.change('#nl-provider', 'union');
  const unionPickers = h.document.querySelectorAll('#nl-union-picker input[data-upick-id]');
  assert.deepEqual(
    unionPickers.map((el) => el.getAttribute('data-upick-id')),
    ['lib-loc', 'lib-loc-os'],
    'R3-3: union picker must include only physical libraries',
  );
  h.MA.core.closeModal();

  const ctl = h.MA.admin.createLibraryActionController({ allLibs: fixtureLibs });
  assert.deepEqual(ctl.eligibleForNewUnion.map((l) => l.id), ['lib-loc', 'lib-loc-os']);
  assert.equal(ctl.unionRulesCompatible(['lib-rma', 'lib-loc']), false, 'R3-3: remote_ma must be rejected from union');
  assert.equal(ctl.unionRulesCompatible(['lib-loc', 'lib-sw']), false, 'R3-3: suwayomi must be rejected from union');
  assert.equal(ctl.unionRulesCompatible(['lib-rma', 'lib-loc-os']), false);
  assert.equal(ctl.unionRulesCompatible(['lib-loc-os', 'lib-sw']), false);
  assert.equal(ctl.unionRulesCompatible(['lib-loc']), true);

  // 5. [P2-B1] Navigate to /admin?tab=bangumi -> export, duplicates & ComicInfo cards only include physical archive libraries
  await h.navigateTo('/admin?tab=bangumi');
  for (const cardSel of ['#extmeta-lib-export-card', '#extmeta-duplicates-card', '#extmeta-comicinfo-card']) {
    const card = h.assertNodePresent(cardSel);
    const libValues = card.querySelectorAll('input[type="checkbox"][value]').map((el) => el.value);
    assert.ok(libValues.includes('lib-loc'), `${cardSel} must include lib-loc`);
    assert.ok(libValues.includes('lib-loc-os'), `${cardSel} must include lib-loc-os`);
    assert.equal(libValues.includes('lib-rma'), false, `${cardSel} must exclude remote_ma`);
    assert.equal(libValues.includes('lib-sw'), false, `${cardSel} must exclude suwayomi`);
    assert.equal(libValues.includes('lib-union'), false, `${cardSel} must exclude union`);
  }
});

test('R3-3: editing legacy mixed & virtual-only union libraries strips stale remote_ma/suwayomi layer IDs', async (t) => {
  const legacyMixedUnion = {
    id: 'lib-u-legacy',
    name: 'Legacy Mixed Union',
    providerType: 'union',
    enabled: true,
    oneShot: false,
    oneshotsDirectory: '',
    unionLayers: [
      { memberLibraryId: 'lib-loc-1', memberLibraryName: 'Local One', providerType: 'local' },
      { memberLibraryId: 'lib-rma-1', memberLibraryName: 'Old Remote MA', providerType: 'remote_ma' },
      { memberLibraryId: 'lib-sw-1', memberLibraryName: 'Old Suwayomi', providerType: 'suwayomi' },
    ],
  };
  const legacyVirtualOnlyUnion = {
    id: 'lib-u-virtual-only',
    name: 'Legacy Virtual Only Union',
    providerType: 'union',
    enabled: true,
    oneShot: false,
    oneshotsDirectory: '',
    unionLayers: [
      { memberLibraryId: 'lib-rma-1', memberLibraryName: 'Old Remote MA', providerType: 'remote_ma' },
      { memberLibraryId: 'lib-sw-1', memberLibraryName: 'Old Suwayomi', providerType: 'suwayomi' },
    ],
  };
  const allLibs = [
    legacyMixedUnion,
    legacyVirtualOnlyUnion,
    { id: 'lib-loc-1', name: 'Local One', providerType: 'local', enabled: true, unionParentId: 'lib-u-legacy', oneShot: false, oneshotsDirectory: '' },
    { id: 'lib-loc-free', name: 'Local Free', providerType: 'local', enabled: true, unionParentId: '', oneShot: false, oneshotsDirectory: '' },
    { id: 'lib-rma-1', name: 'Old Remote MA', providerType: 'remote_ma', enabled: true, unionParentId: 'lib-u-legacy', oneShot: false, oneshotsDirectory: '' },
    { id: 'lib-sw-1', name: 'Old Suwayomi', providerType: 'suwayomi', enabled: true, unionParentId: 'lib-u-legacy', oneShot: false, oneshotsDirectory: '' },
  ];

  const h = await bootSpaHarness({
    url: '/admin?tab=libraries',
    clearBootLogs: true,
    onApi: (req) => {
      if (req.pathname === '/admin/api/libraries' && req.method === 'GET') return allLibs;
      if (req.pathname.startsWith('/admin/api/libraries/') && req.method === 'PUT') return { id: 'lib-u-legacy', ...req.body };
      return defaultAdminApiFallback(req);
    },
  });
  t.after(() => h.dispose());

  // 1. Legacy mixed union: old remote_ma/suwayomi IDs are dropped automatically; save sends only ['lib-loc-1']
  await h.click('button[data-lib-edit-union="lib-u-legacy"]');
  const pickerBoxes = h.document.querySelectorAll('#eu-picker input[data-upick-id]');
  assert.deepEqual(pickerBoxes.map((b) => b.getAttribute('data-upick-id')), ['lib-loc-1', 'lib-loc-free']);
  assert.equal(pickerBoxes[0].checked, true);
  assert.equal(pickerBoxes[1].checked, false);

  h.clearLogs();
  await h.click('#eu-save');
  const putMixed = h.requests.find((r) => r.pathname === '/admin/api/libraries/lib-u-legacy' && r.method === 'PUT');
  assert.ok(putMixed, 'expected PUT /admin/api/libraries/lib-u-legacy');
  assert.deepEqual(putMixed.body.memberLibraryIds, ['lib-loc-1'], 'legacy virtual member IDs must be stripped on save');

  // 2. Legacy virtual-only union: selected starts empty so save is blocked with error toast
  h.clearLogs();
  await h.click('button[data-lib-edit-union="lib-u-virtual-only"]');
  await h.click('#eu-save');
  assert.equal(
    h.requests.some((r) => r.method === 'PUT'),
    false,
    'saving with zero physical candidates selected must not submit stale virtual IDs',
  );
  assert.ok(h.toastHistory.some((x) => x.kind === 'error' && /至少需要保留一个物理子库/.test(x.text)));
});

// ===========================================================================
// 4. R3-5 L1 Global Master Switch (/admin?tab=settings)
// ===========================================================================

test('R3-5 L1: /admin?tab=settings renders allow_downstream_mount master switch (default off), prompts confirm when enabling, and guards older backend compat', async (t) => {
  // --- Sub-case 1: Backend returns allow_downstream_mount: 'false' ---
  const h = await bootSpaHarness({
    url: '/admin?tab=settings',
    clearBootLogs: true,
    onApi: (req) => {
      if (req.pathname === '/admin/api/settings' && req.method === 'GET') {
        return makeBaseSettings({ allow_downstream_mount: 'false' });
      }
      if (req.pathname === '/admin/api/settings' && req.method === 'PUT') return { ok: true };
      return defaultAdminApiFallback(req);
    },
  });
  t.after(() => h.dispose());

  const allowCb = h.assertNodePresent('#sys-allow-downstream-mount');
  assert.equal(allowCb.checked, false, 'allow_downstream_mount defaults to unchecked');
  assert.match(h.assertNodePresent('#sys-settings-form').textContent, /整库目录元数据/);

  // Turning on & cancelling confirmModal aborts save and reverts checkbox
  await h.change(allowCb, true);
  await h.submit('#sys-settings-form');
  const confirmMsg = h.assertNodePresent('#confirm-backdrop .confirm-message');
  assert.match(confirmMsg.textContent, /整库目录元数据/);
  await h.click('#confirm-cancel-btn');
  assert.equal(allowCb.checked, false, 'cancelled confirm must revert checkbox');
  assert.equal(h.requests.some((r) => r.pathname === '/admin/api/settings' && r.method === 'PUT'), false);

  // Turning on & confirming submits allow_downstream_mount: 'true'
  await h.change(allowCb, true);
  await h.submit('#sys-settings-form');
  h.assertNodePresent('#confirm-backdrop');
  await h.click('#confirm-ok-btn');
  const putReq = h.requests.find((r) => r.pathname === '/admin/api/settings' && r.method === 'PUT');
  assert.ok(putReq, 'expected PUT /admin/api/settings');
  assert.equal(putReq.body.allow_downstream_mount, 'true');

  // --- Sub-case 2: Compat guard when older backend omits allow_downstream_mount ---
  const hCompat = await bootSpaHarness({
    url: '/admin?tab=settings',
    clearBootLogs: true,
    onApi: (req) => {
      if (req.pathname === '/admin/api/settings' && req.method === 'GET') {
        return makeBaseSettings(); // intentionally omits allow_downstream_mount
      }
      if (req.pathname === '/admin/api/settings' && req.method === 'PUT') return { ok: true };
      return defaultAdminApiFallback(req);
    },
  });
  t.after(() => hCompat.dispose());

  const allowCompat = hCompat.assertNodePresent('#sys-allow-downstream-mount');
  assert.equal(allowCompat.checked, false);

  // Unchanged false with key absent -> omits allow_downstream_mount from PUT payload
  await hCompat.submit('#sys-settings-form');
  const putUnchanged = hCompat.requests.find((r) => r.pathname === '/admin/api/settings' && r.method === 'PUT');
  assert.ok(putUnchanged, 'expected PUT /admin/api/settings');
  assert.equal(
    Object.prototype.hasOwnProperty.call(putUnchanged.body, 'allow_downstream_mount'),
    false,
    'unchanged absent allow_downstream_mount must be omitted',
  );

  // Explicitly toggling checkbox on & confirming -> includes allow_downstream_mount: 'true'
  hCompat.clearLogs();
  await hCompat.change('#sys-allow-downstream-mount', true);
  await hCompat.submit('#sys-settings-form');
  await hCompat.click('#confirm-ok-btn');
  const putChanged = hCompat.requests.find((r) => r.pathname === '/admin/api/settings' && r.method === 'PUT');
  assert.ok(putChanged, 'expected PUT /admin/api/settings after toggling on');
  assert.equal(putChanged.body.allow_downstream_mount, 'true');
});

// ===========================================================================
// 5. R3-4 Multi-User Permission Isolation (/admin?tab=users)
// ===========================================================================

test('R3-4: /admin?tab=users disables remote_ma (admin-only), keeps suwayomi grantable without can_mount, and gates physical can_mount', async (t) => {
  const topLibs = [
    { id: 'lib-local', name: 'Local', providerType: 'local', enabled: true },
    { id: 'lib-115', name: 'Cloud 115', providerType: '115', enabled: true },
    { id: 'lib-union', name: 'Union', providerType: 'union', enabled: true },
    { id: 'lib-rma', name: 'Remote MA', providerType: 'remote_ma', enabled: true },
    { id: 'lib-sw', name: 'Suwayomi', providerType: 'suwayomi', enabled: true },
  ];
  const users = [
    { id: 'u-admin', username: 'admin', role: 'admin', enabled: true, allLibraries: true, allowNsfw: true, showNsfw: true },
    {
      id: 'u1',
      username: 'alice',
      role: 'user',
      enabled: true,
      allLibraries: false,
      allowedLibraryIds: ['lib-local', 'lib-115', 'lib-rma'],
      mountableLibraryIds: ['lib-local'],
      allowNsfw: false,
    },
  ];

  const h = await bootSpaHarness({
    url: '/admin?tab=users',
    clearBootLogs: true,
    onApi: (req) => {
      if (req.pathname === '/admin/api/users' && req.method === 'GET') return users;
      if (req.pathname === '/admin/api/libraries') return topLibs;
      if (req.pathname === '/admin/api/users/u1' && req.method === 'PUT') return { id: 'u1', ...req.body };
      return defaultAdminApiFallback(req);
    },
  });
  t.after(() => h.dispose());

  await h.click('button[data-usr-edit="u1"]');
  const modalBody = h.assertNodePresent('#modal-body');
  assert.match(modalBody.textContent, /仅管理员自用，禁止二次分发/);

  // R3-4: remote_ma is disabled & uncheckable, excluded from name="usr-lib-id"
  const disabledRma = h.document.querySelectorAll('input[data-usr-lib-disabled="remote_ma"]');
  assert.deepEqual(disabledRma.map((b) => b.value), ['lib-rma']);
  assert.equal(disabledRma[0].disabled, true);
  assert.equal(disabledRma[0].checked, false);

  const accessBoxes = h.document.querySelectorAll('input[name="usr-lib-id"]');
  assert.equal(accessBoxes.some((b) => b.value === 'lib-rma'), false, 'remote_ma must NOT be selectable in usr-lib-id');
  const swAccess = accessBoxes.find((b) => b.value === 'lib-sw');
  assert.ok(swAccess && !swAccess.disabled, 'suwayomi must stay selectable for non-admin sub-accounts');
  await h.change(swAccess, true);

  // Only physical libraries (lib-local, lib-115) have usr-lib-mount checkboxes (never suwayomi/remote_ma/union)
  const mountBoxes = h.document.querySelectorAll('input[name="usr-lib-mount"]');
  assert.deepEqual(mountBoxes.map((b) => b.value), ['lib-local', 'lib-115']);
  assert.equal(mountBoxes[0].checked, true);
  assert.equal(mountBoxes[0].disabled, false);
  assert.equal(mountBoxes[1].checked, false);
  assert.equal(mountBoxes[1].disabled, false);

  // All-libraries mount wrap also only includes physical libraries
  const allMountBoxes = h.document.querySelectorAll('input[name="usr-all-mount"]');
  assert.deepEqual(allMountBoxes.map((b) => b.value), ['lib-local', 'lib-115']);

  // Unchecking view access for lib-local disables & unchecks its mount checkbox
  const localAccess = accessBoxes.find((b) => b.value === 'lib-local');
  assert.ok(localAccess, 'expected lib-local access checkbox');
  await h.change(localAccess, false);
  assert.equal(mountBoxes[0].disabled, true);
  assert.equal(mountBoxes[0].checked, false);

  // Check lib-115 mount and save
  await h.change(mountBoxes[1], true);
  h.clearLogs();
  await h.submit('#usr-form');

  const putUser = h.requests.find((r) => r.pathname === '/admin/api/users/u1' && r.method === 'PUT');
  assert.ok(putUser, 'expected PUT /admin/api/users/u1');
  assert.deepEqual(putUser.body.allowedLibraryIds, ['lib-115', 'lib-sw']);
  assert.deepEqual(putUser.body.mountableLibraryIds, ['lib-115']);
});

// ===========================================================================
// 6. R3-6 Kobo Remote Traffic Confirmation & "Don't Ask Again" Memory
// ===========================================================================

test('R3-6: Kobo sync toggle & adding to Kobo-synced collection/readlist prompts for non-local providers and mixed unions, persists ack, and skips pure local/SMB', async (t) => {
  const libs = [
    { id: 'lib-local', name: '本地书库', providerType: 'local' },
    { id: 'lib-115', name: '115 云盘', providerType: '115' },
    { id: 'lib-wd', name: 'WebDAV 仓库', providerType: 'webdav' },
    { id: 'lib-gd', name: 'Google Drive', providerType: 'gdrive' },
    { id: 'lib-rma', name: '远端 MA', providerType: 'remote_ma' },
    { id: 'lib-sw', name: 'Suwayomi 追更', providerType: 'suwayomi' },
    {
      id: 'lib-u-local',
      name: '纯本地联合库',
      providerType: 'union',
      unionLayers: [{ memberLibraryId: 'lib-local', providerType: 'local' }],
    },
    {
      id: 'lib-u-mixed',
      name: '混合联合库',
      providerType: 'union',
      unionLayers: [
        { memberLibraryId: 'lib-local', providerType: 'local' },
        { memberLibraryId: 'lib-115', providerType: '115' },
      ],
    },
  ];

  const h = await bootSpaHarness({
    url: '/collections/col-local',
    onApi: (req) => {
      if (req.pathname === '/api/v1/libraries') return libs;
      if (req.pathname === '/api/v1/collections/col-local' && req.method === 'GET') {
        return { id: 'col-local', name: '纯本地收藏夹', ordered: false, koboSync: false, seriesIds: ['s-loc', 's-uloc'] };
      }
      if (req.pathname === '/api/v1/collections/col-local/series') {
        return {
          content: [
            { id: 's-loc', libraryId: 'lib-local', name: 'Local Manga', booksCount: 3 },
            { id: 's-uloc', libraryId: 'lib-u-local', name: 'Local Union Manga', booksCount: 2 },
          ],
        };
      }
      if (req.pathname === '/api/v1/collections/col-remote' && req.method === 'GET') {
        return { id: 'col-remote', name: '远端收藏夹', ordered: false, koboSync: false, seriesIds: ['s-rma'] };
      }
      if (req.pathname === '/api/v1/collections/col-remote/series') {
        return {
          content: [
            { id: 's-rma', libraryId: 'lib-rma', name: 'Remote Manga', booksCount: 5 },
          ],
        };
      }
      if (req.pathname === '/api/v1/collections' && req.method === 'GET') {
        return {
          content: [
            { id: 'col-kobo', name: '已同步 Kobo 收藏夹', ordered: false, koboSync: true, seriesIds: [] },
          ],
        };
      }
      if (req.pathname === '/api/v1/readlists' && req.method === 'GET') {
        return {
          content: [
            { id: 'rl-kobo', name: '已同步 Kobo 阅读列表', ordered: true, koboSync: true, bookIds: [] },
          ],
        };
      }
      if (req.method === 'PATCH') return { ok: true };
      return undefined;
    },
  });
  t.after(() => h.dispose());

  // 1. Pure local + local-only union collection -> toggling Kobo sync NEVER shows confirmModal
  h.clearLogs();
  await h.change('#kobo-list-sync', true);
  h.assertNodeAbsent('#confirm-backdrop', 'pure local/SMB collection must NOT prompt remote traffic confirm');
  const patchLocal = h.requests.find((r) => r.pathname === '/api/v1/collections/col-local' && r.method === 'PATCH');
  assert.ok(patchLocal, 'expected immediate PATCH for pure local collection');
  assert.equal(patchLocal.body.koboSync, true);

  // 2. Remote collection -> toggling Kobo sync prompts confirmModal with #kobo-remote-traffic-ack; cancel reverts & sends no PATCH
  await h.navigateTo('/collections/col-remote');
  h.clearLogs();
  await h.change('#kobo-list-sync', true);
  const confirmDlg = h.assertNodePresent('#confirm-backdrop');
  assert.match(confirmDlg.textContent, /远端 MA/);
  assert.match(confirmDlg.textContent, /以后不再提示/);
  h.assertNodePresent('#kobo-remote-traffic-ack');

  await h.click('#confirm-cancel-btn');
  assert.equal(h.assertNodePresent('#kobo-list-sync').checked, false, 'cancel must revert #kobo-list-sync');
  assert.equal(h.requests.some((r) => r.method === 'PATCH'), false);
  assert.equal(h.localStorage.getItem('fk115_kobo_remote_traffic_ack'), null);

  // 3. Every non-local provider (115, webdav, gdrive, remote_ma, suwayomi) & mixed union triggers prompt
  for (const libId of ['lib-115', 'lib-wd', 'lib-gd', 'lib-rma', 'lib-sw', 'lib-u-mixed']) {
    const p = h.MA.shelf.confirmRemoteTrafficForKoboIfNeeded({ libraryIds: [libId] });
    await h.settle();
    h.assertNodePresent('#confirm-backdrop', `${libId} must trigger remote traffic confirmation`);
    await h.click('#confirm-cancel-btn');
    assert.equal(await p, false, `cancelling confirm for ${libId} must resolve false`);
  }

  // 4. Adding a remote series to a Kobo-synced collection prompts; checking "以后不再提示" + confirming persists ack & saves PATCH
  h.clearLogs();
  await h.MA.shelf.openAddSeriesToCollectionModal('s-remote-1', 'Remote Title', null, { libraryId: 'lib-115' });
  await h.settle();
  await h.change('input[data-pick-col="col-kobo"]', true);
  await h.click('#org-col-pick-save');

  h.assertNodePresent('#confirm-backdrop');
  await h.change('#kobo-remote-traffic-ack', true);
  await h.click('#confirm-ok-btn');

  assert.equal(h.localStorage.getItem('fk115_kobo_remote_traffic_ack'), '1', 'confirming with ack checkbox must persist preference');
  const patchCol = h.requests.find((r) => r.pathname === '/api/v1/collections/col-kobo' && r.method === 'PATCH');
  assert.ok(patchCol, 'expected PATCH /api/v1/collections/col-kobo after confirm');
  assert.deepEqual(patchCol.body.seriesIds, ['s-remote-1']);

  // 5. After ack is persisted, adding a remote book to a Kobo-synced readlist skips confirmModal completely
  h.clearLogs();
  await h.MA.shelf.openAddBookToReadListModal('b-sw-1', 'Vol 1', null, { libraryId: 'lib-sw' });
  await h.settle();
  await h.change('input[data-pick-rl="rl-kobo"]', true);
  await h.click('#org-rl-pick-save');

  h.assertNodeAbsent('#confirm-backdrop', 'persisted ack must suppress subsequent remote traffic prompts');
  const patchRl = h.requests.find((r) => r.pathname === '/api/v1/readlists/rl-kobo' && r.method === 'PATCH');
  assert.ok(patchRl, 'expected immediate PATCH /api/v1/readlists/rl-kobo');
  assert.deepEqual(patchRl.body.bookIds, ['b-sw-1']);
});

// ===========================================================================
// 7. Google Drive Proxy Checkbox (#gd-use-proxy) & Proxy/Direct Badges
// ===========================================================================

test('GDRIVE-PROXY: /admin?tab=sources renders 代理/直连 badges, defaults #gd-use-proxy checked, shows proxy status, and sends useProxy across POST/PUT/test/oauth-start', async (t) => {
  const gdrives = [
    {
      id: 'gd-proxy',
      name: 'GD Proxy',
      authMode: 'oauth',
      clientId: 'cid-1',
      email: 'proxy@example.com',
      hasToken: true,
      hasClientSecret: true,
      ratePerSecond: 8,
      useProxy: true,
    },
    {
      id: 'gd-direct',
      name: 'GD Direct',
      authMode: 'token_json',
      clientId: '',
      email: 'direct@example.com',
      hasToken: true,
      hasClientSecret: false,
      ratePerSecond: 6,
      useProxy: false,
    },
  ];

  const h = await bootSpaHarness({
    url: '/admin?tab=sources',
    onApi: (req) => {
      if (req.pathname === '/admin/api/gdrive-accounts' && req.method === 'GET') return gdrives;
      if (req.pathname === '/admin/api/libraries') return [];
      if (req.pathname === '/admin/api/bangumi/status') return { proxyUrl: 'http://127.0.0.1:7890' };
      if (req.pathname === '/admin/api/gdrive-accounts/oauth/start' && req.method === 'POST') {
        return { authorizeUrl: 'https://accounts.google.com/o/oauth2/auth?fixture=1' };
      }
      if (req.pathname === '/admin/api/gdrive-accounts/test' && req.method === 'POST') {
        return { email: 'probe@example.com' };
      }
      if (req.pathname === '/admin/api/gdrive-accounts' && req.method === 'POST') {
        return { id: 'gd-new', ...req.body };
      }
      if (req.pathname === '/admin/api/gdrive-accounts/gd-direct' && req.method === 'PUT') {
        return { id: 'gd-direct', ...req.body };
      }
      return defaultAdminApiFallback(req);
    },
  });
  t.after(() => h.dispose());

  // 1. Table renders 代理 / 直连 badges
  assert.equal(h.assertNodePresent('[data-gd-proxy-badge="proxy"]').textContent, '代理');
  assert.equal(h.assertNodePresent('[data-gd-proxy-badge="direct"]').textContent, '直连');

  // 2. Create modal defaults #gd-use-proxy checked, has zero second proxy URL input, shows non-blocking status hint
  h.clearLogs();
  await h.click('#gd-add-btn');
  const useProxyCreate = h.assertNodePresent('#gd-use-proxy');
  assert.equal(useProxyCreate.checked, true, 'create mode must default #gd-use-proxy checked');
  const proxyInputs = h.document.querySelectorAll('#modal-body input[id*="proxy"]');
  assert.deepEqual(proxyInputs.map((el) => el.id), ['gd-use-proxy'], 'must NOT introduce a duplicate proxy URL input');
  const statusHint = h.assertNodePresent('#gd-proxy-status-hint');
  assert.equal(statusHint.style.display, '');
  assert.match(statusHint.textContent, /当前刮削代理：已配置（http:\/\/127\.0\.0\.1:7890）/);

  await h.input('#gd-name', 'My GD');
  await h.input('#gd-client-id', 'my-client-id');

  // OAuth start carries useProxy: true
  await h.click('#gd-modal-oauth');
  const oauthReq = h.requests.find((r) => r.pathname === '/admin/api/gdrive-accounts/oauth/start' && r.method === 'POST');
  assert.ok(oauthReq, 'expected POST /admin/api/gdrive-accounts/oauth/start');
  assert.equal(oauthReq.body.useProxy, true);
  assert.equal(h.openedWindows.length, 1);

  // Test connection carries useProxy: true
  await h.click('#gd-modal-test');
  const testReq = h.requests.find((r) => r.pathname === '/admin/api/gdrive-accounts/test' && r.method === 'POST');
  assert.ok(testReq, 'expected POST /admin/api/gdrive-accounts/test');
  assert.equal(testReq.body.useProxy, true);

  // Unchecking #gd-use-proxy and saving sends useProxy: false
  await h.change(useProxyCreate, false);
  await h.click('#gd-modal-save');
  const postReq = h.requests.find((r) => r.pathname === '/admin/api/gdrive-accounts' && r.method === 'POST');
  assert.ok(postReq, 'expected POST /admin/api/gdrive-accounts');
  assert.equal(postReq.body.useProxy, false);
  h.assertNodeAbsent('#modal-backdrop');

  // 3. Edit modal on gd-direct (useProxy: false) starts unchecked, and checking saves useProxy: true
  const editDirectBtn = h.document.querySelectorAll('button[data-gd-edit]').find((btn) => {
    try { return JSON.parse(btn.getAttribute('data-gd-edit') || '{}').id === 'gd-direct'; } catch (_) { return false; }
  });
  assert.ok(editDirectBtn, 'expected edit button for gd-direct');
  await h.click(editDirectBtn);

  const useProxyEdit = h.assertNodePresent('#gd-use-proxy');
  assert.equal(useProxyEdit.checked, false, 'edit mode with useProxy:false must uncheck #gd-use-proxy');

  h.clearLogs();
  await h.change(useProxyEdit, true);
  await h.click('#gd-modal-save');
  const putReq = h.requests.find((r) => r.pathname === '/admin/api/gdrive-accounts/gd-direct' && r.method === 'PUT');
  assert.ok(putReq, 'expected PUT /admin/api/gdrive-accounts/gd-direct');
  assert.equal(putReq.body.useProxy, true);
});
