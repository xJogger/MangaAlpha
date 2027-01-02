'use strict';

const test = require('node:test');
const assert = require('node:assert/strict');
const {
  bootSpaHarness,
  mockResponse,
  createDeferred,
  DomEvent,
} = require('./lib/spa-test-harness.cjs');
const {
  findLastRequest,
  countRequests,
  findEditButtonForLibrary,
  defaultAdminBoilerplate,
} = require('./helpers/ui-libraries-test-helpers.cjs');

// ---------------------------------------------------------------------------
// 1. Realtime Local Watch Probe, Races, 3-State Badges & CloudDrive2 Card
// ---------------------------------------------------------------------------

test('v4.5.1 Watch UI: openSweepModal shows checkbox only when supported, saves watchEnabled without remember, and links guide when unsupported', async (t) => {
  const libraries = [
    { id: 'lib-local-ok', name: '本地EXT4库', providerType: 'local', rootPath: '/data/local-ok', enabled: true, watchEnabled: false, seriesCount: 5, bookCount: 10, comicBytes: 100 },
    { id: 'lib-local-smb', name: 'SMB挂载库', providerType: 'local', rootPath: '/mnt/smb-share', enabled: true, watchEnabled: false, seriesCount: 5, bookCount: 10, comicBytes: 100 },
    { id: 'lib-115', name: '115网盘库', providerType: '115', rootCid: '777', enabled: true, seriesCount: 8, bookCount: 20, comicBytes: 200 },
    {
      id: 'lib-union', name: '混合联合库', providerType: 'union', enabled: true, seriesCount: 12, bookCount: 30, comicBytes: 300,
      unionLayers: [
        { memberLibraryId: 'sub-local-ok', memberLibraryName: '本地子库', providerType: 'local' },
        { memberLibraryId: 'sub-115', memberLibraryName: '网盘子库', providerType: '115' },
      ],
    },
    { id: 'sub-local-ok', name: '本地子库', providerType: 'local', rootPath: '/data/sub-ok', enabled: true, watchEnabled: false, unionParentId: 'lib-union', unionPriority: 0 },
    { id: 'sub-115', name: '网盘子库', providerType: '115', rootCid: '888', enabled: true, unionParentId: 'lib-union', unionPriority: 1 },
  ];

  const h = await bootSpaHarness({
    url: '/admin?tab=libraries',
    onApi(req) {
      if (req.pathname === '/admin/api/libraries' && req.method === 'GET') return libraries.map((l) => ({ ...l }));
      if (req.pathname === '/admin/api/localfs/probe' && req.method === 'POST') {
        if (req.body.path === '/mnt/smb-share') {
          return { kind: 'network_smb', fsType: 'cifs', watchSupported: false, reason: '检测到 Linux SMB/CIFS 挂载，不支持本地 inotify 实时监听。' };
        }
        return { kind: 'local_native', fsType: 'ext4', watchSupported: true };
      }
      if (req.pathname.startsWith('/admin/api/libraries/') && req.method === 'PUT') {
        const lid = decodeURIComponent(req.pathname.split('/')[4]);
        const target = libraries.find((l) => l.id === lid);
        if (target && Object.prototype.hasOwnProperty.call(req.body || {}, 'watchEnabled')) {
          target.watchEnabled = Boolean(req.body.watchEnabled);
        }
        return target || { ok: true };
      }
      if (req.pathname === '/admin/api/libraries/sweep' && req.method === 'POST') {
        return { started: (req.body.libraryIds || []).length, alreadyQueued: 0, failed: 0, prefs: {} };
      }
      return defaultAdminBoilerplate(req);
    },
  });
  t.after(() => h.dispose());

  // 1. Supported local library sweep: renders checkbox, defaults unchecked, saves PUT watchEnabled=true WITHOUT remember
  h.clearLogs();
  await h.click('button[data-lib-sweep="lib-local-ok"]');
  const probe1 = findLastRequest(h, 'POST', '/admin/api/localfs/probe');
  assert.ok(probe1);
  assert.deepEqual(probe1.body, { path: '/data/local-ok' });

  const watchCb = h.assertNodePresent('#sweep-watch-enabled', 'supported local library sweep modal must render #sweep-watch-enabled');
  assert.equal(watchCb.checked, false);
  await h.change(watchCb, true);
  assert.equal(h.assertNodePresent('#sweep-remember').checked, false);

  h.clearLogs();
  await h.click('#sweep-start-btn');
  const putIdx = h.requests.findIndex((r) => r.pathname === '/admin/api/libraries/lib-local-ok' && r.method === 'PUT');
  const sweepIdx = h.requests.findIndex((r) => r.pathname === '/admin/api/libraries/sweep' && r.method === 'POST');
  assert.ok(putIdx >= 0 && sweepIdx > putIdx, 'PUT watchEnabled must run before POST sweep');
  assert.deepEqual(h.requests[putIdx].body, { watchEnabled: true });
  assert.equal(libraries[0].watchEnabled, true);

  // Re-opening sweep modal when already watchEnabled=true defaults checkbox checked
  await h.navigateTo('/admin?tab=libraries');
  await h.click('button[data-lib-sweep="lib-local-ok"]');
  assert.equal(h.assertNodePresent('#sweep-watch-enabled').checked, true);
  h.MA.core.closeModal();

  // 2. Union library sweep: probes local sub-library, displays 作用于本地书库 note, saves sub-library watchEnabled
  h.clearLogs();
  await h.click('button[data-lib-sweep="lib-union"]');
  const unionProbe = findLastRequest(h, 'POST', '/admin/api/localfs/probe');
  assert.ok(unionProbe);
  assert.deepEqual(unionProbe.body, { path: '/data/sub-ok' });
  h.assertNodePresent('#sweep-watch-enabled');
  assert.match(h.assertNodePresent('#sweep-watch-slot').textContent, /作用于本地书库/);
  await h.change('#sweep-watch-enabled', true);

  h.clearLogs();
  await h.click('#sweep-start-btn');
  const subPut = findLastRequest(h, 'PUT', '/admin/api/libraries/sub-local-ok');
  assert.ok(subPut);
  assert.deepEqual(subPut.body, { watchEnabled: true });
  assert.equal(libraries[4].watchEnabled, true);

  // 3. Unsupported SMB local library: NO checkbox rendered, renders hint with external guide link
  await h.navigateTo('/admin?tab=libraries');
  await h.click('button[data-lib-sweep="lib-local-smb"]');
  h.assertNodeAbsent('#sweep-watch-enabled', 'unsupported mount must NOT render watch checkbox');
  h.assertNodePresent('#sweep-watch-unsupported-hint', 'unsupported mount must render hint line');
  const watchSlot = h.assertNodePresent('#sweep-watch-slot');
  h.assertNodePresent('#sweep-watch-slot a[href="https://malpha.cc/guide/realtime-watch"]');
  assert.match(watchSlot.textContent, /跨机实时监控 \/ CD2 配置指南 ↗/);
  h.MA.core.closeModal();

  // 4. Pure 115 remote library: neither checkbox nor watch hint rendered, zero localfs/probe calls
  h.clearLogs();
  await h.click('button[data-lib-sweep="lib-115"]');
  assert.equal(countRequests(h, 'POST', '/admin/api/localfs/probe'), 0);
  h.assertNodeAbsent('#sweep-watch-enabled');
  h.assertNodeAbsent('#sweep-watch-unsupported-hint');
  h.MA.core.closeModal();
});

test('v4.5.1 Watch UI: create/edit library modals probe mount support, toggle/disable watchEnabled, and show 实时监控 card badge', async (t) => {
  const libraries = [
    { id: 'lib-loc-watched', name: '实时本地库', providerType: 'local', rootPath: '/mnt/ext4-ok', enabled: true, watchEnabled: true, seriesCount: 2, bookCount: 4, comicBytes: 50 },
    { id: 'lib-loc-smb', name: 'SMB库', providerType: 'local', rootPath: '/mnt/smb', enabled: true, watchEnabled: false, seriesCount: 1, bookCount: 2, comicBytes: 20 },
    {
      id: 'lib-u', name: '联合库', providerType: 'union', enabled: true, seriesCount: 2, bookCount: 4, comicBytes: 50,
      unionLayers: [{ memberLibraryId: 'sub-loc-watched', memberLibraryName: '本地监控子库', providerType: 'local' }],
    },
    { id: 'sub-loc-watched', name: '本地监控子库', providerType: 'local', rootPath: '/mnt/unraid', enabled: true, watchEnabled: true, unionParentId: 'lib-u', unionPriority: 0 },
  ];

  const h = await bootSpaHarness({
    url: '/admin?tab=libraries',
    onApi(req) {
      if (req.pathname === '/admin/api/libraries' && req.method === 'GET') return libraries.map((l) => ({ ...l }));
      if (req.pathname === '/admin/api/localfs/probe' && req.method === 'POST') {
        if (req.body.path === '/mnt/smb') {
          return { kind: 'network_smb', fsType: 'cifs', watchSupported: false, reason: 'Linux SMB 挂载不支持原生监听。' };
        }
        if (req.body.path === '/mnt/unraid') {
          return { kind: 'local_aggregate_fuse', fsType: 'fuse.shfs', watchSupported: true, watchCaveat: '检测到 Unraid fuse.shfs 聚合挂载，若变更延迟建议调大 max_user_watches。' };
        }
        return { kind: 'local_native', fsType: 'ext4', watchSupported: true };
      }
      if (req.pathname.startsWith('/admin/api/libraries') && (req.method === 'PUT' || req.method === 'POST')) return { ok: true };
      return defaultAdminBoilerplate(req);
    },
  });
  t.after(() => h.dispose());

  // 1. Both standalone local card and union local sub-library card render 实时监控 badge
  const tabBody = h.assertNodePresent('#admin-tab-body');
  const watchBadges = tabBody.querySelectorAll('.badge').filter((b) => b.textContent.trim() === '实时监控');
  assert.equal(watchBadges.length, 2);

  // 2. Edit supported local library: probes immediately, echoes watchEnabled=true, toggles off & saves watchEnabled=false
  const editWatched = findEditButtonForLibrary(h.document, 'lib-loc-watched');
  assert.ok(editWatched);
  await h.click(editWatched);
  const elWatch = h.assertNodePresent('#el-watch-enabled');
  assert.equal(elWatch.disabled, false);
  assert.equal(elWatch.checked, true);
  await h.change(elWatch, false);

  h.clearLogs();
  await h.click('#el-save');
  const putReq = findLastRequest(h, 'PUT', '/admin/api/libraries/lib-loc-watched');
  assert.ok(putReq);
  assert.equal(putReq.body.watchEnabled, false);

  // 3. Edit unsupported SMB library: disables & unchecks checkbox, displays reason + external guide link
  const editSMB = findEditButtonForLibrary(h.document, 'lib-loc-smb');
  assert.ok(editSMB);
  await h.click(editSMB);
  assert.equal(h.assertNodePresent('#el-watch-enabled').disabled, true);
  assert.equal(h.assertNodePresent('#el-watch-enabled').checked, false);
  const elWatchHint = h.assertNodePresent('#el-watch-hint');
  assert.match(elWatchHint.textContent, /Linux SMB 挂载不支持原生监听/);
  h.assertNodePresent('#el-watch-hint a[href="https://malpha.cc/guide/realtime-watch"]');
  h.MA.core.closeModal();

  // 4. Create library modal: debounced probe 400ms on input, shows watchCaveat, and posts watchEnabled=true
  await h.click('#lib-create-open-btn');
  await h.change('#nl-provider', 'local');
  await h.input('#nl-name', 'Unraid 本地库');
  h.clearLogs();
  await h.input('#nl-local-path', '/mnt/unraid');

  // Verify exact 400ms debounce window using deterministic virtual clock
  await h.advanceTime(399);
  assert.equal(countRequests(h, 'POST', '/admin/api/localfs/probe'), 0, 'probe must wait full 400ms debounce');
  await h.advanceTime(1);
  assert.equal(countRequests(h, 'POST', '/admin/api/localfs/probe'), 1, 'probe must fire at 400ms');

  const nlWatch = h.assertNodePresent('#nl-watch-enabled');
  assert.equal(nlWatch.disabled, false);
  assert.match(h.assertNodePresent('#nl-watch-hint').textContent, /fuse\.shfs/);
  await h.change(nlWatch, true);

  h.clearLogs();
  await h.click('#nl-create-btn');
  const postReq = findLastRequest(h, 'POST', '/admin/api/libraries');
  assert.ok(postReq);
  assert.equal(postReq.body.watchEnabled, true);
  assert.equal(/docker-compose|compose\.ya?ml/i.test(h.document.body.innerHTML), false);
});

test('v4.5.1 Sources Tab CD2 Card: collapsed default, status badges, test connection mount points, mapping CRUD excluding non-eligible libs, and save', async (t) => {
  const initialCD2 = {
    enabled: true,
    baseUrl: 'http://127.0.0.1:19798',
    insecureTls: false,
    hasToken: true,
    mappings: [{ cd2Prefix: '/115open/漫画', libraryId: 'lib-115' }],
    status: {
      state: 'connected',
      enabled: true,
      connected: true,
      eventsReceived: 42,
      lastError: '上次短时重连已恢复',
    },
  };
  const libs = [
    { id: 'lib-115', name: '115主库', providerType: '115', enabled: true },
    { id: 'lib-local', name: 'CD2挂载库', providerType: 'local', rootPath: '/CloudNAS/115', enabled: true, unionParentName: '总联合库' },
    { id: 'lib-union', name: '总联合库', providerType: 'union', enabled: true },
    { id: 'lib-crypt', name: '加密库', providerType: 'local', rootPath: '/enc', enabled: true, cryptEnabled: true },
    { id: 'lib-gd', name: 'GDrive库', providerType: 'gdrive', enabled: true },
  ];

  const h = await bootSpaHarness({
    url: '/admin?tab=sources',
    onApi(req) {
      if (req.pathname === '/admin/api/account') return { hasRefreshToken: true, hasAccessToken: true, updatedAt: '2026-12-16T12:00:00Z' };
      if (req.pathname === '/admin/api/cd2-watch' && req.method === 'GET') return initialCD2;
      if (req.pathname === '/admin/api/libraries') return libs;
      if (req.pathname === '/admin/api/cd2-watch/test' && req.method === 'POST') {
        return {
          status: 'ok',
          systemInfo: { isLogin: true, userName: 'cd2-tester', systemReady: true },
          mountPoints: [
            { sourceDir: '/115open/漫画', mountPoint: '/CloudNAS/115/漫画', isMounted: true, name: '115' },
            { sourceDir: '/115open/杂志', mountPoint: '/CloudNAS/115/杂志', isMounted: true, name: '115-mag' },
          ],
        };
      }
      if (req.pathname === '/admin/api/cd2-watch' && req.method === 'PUT') {
        return {
          enabled: Boolean(req.body.enabled),
          baseUrl: req.body.baseUrl,
          insecureTls: Boolean(req.body.insecureTls),
          hasToken: !req.body.clearToken,
          mappings: req.body.mappings,
          status: { state: 'connecting', enabled: Boolean(req.body.enabled), connected: false, eventsReceived: 42, lastError: '' },
        };
      }
      return defaultAdminBoilerplate(req);
    },
  });
  t.after(() => h.dispose());

  // 1. Collapsed <details class="card"> by default even when enabled=true, with status badge + events count + guide link
  const card = h.assertNodePresent('#admin-cd2-watch-card');
  assert.equal(card.tagName, 'DETAILS');
  assert.equal(card.open, false, 'CD2 card must stay collapsed by default');
  assert.equal(h.assertNodePresent('#cd2-status-badge').textContent, '已连接');
  assert.match(h.assertNodePresent('#cd2-events-badge').textContent, /42/);
  h.assertNodePresent('#admin-cd2-watch-card a[href="https://malpha.cc/guide/realtime-watch#clouddrive2"]');
  assert.equal(/docker-compose|compose\.ya?ml/i.test(card.innerHTML), false);
  assert.equal(h.assertNodePresent('#cd2-token').value, '', 'plaintext token must NEVER be echoed');
  assert.match(h.assertNodePresent('#cd2-token').placeholder, /已保存，留空保留现有/);
  assert.equal(h.assertNodePresent('#cd2-last-error').hidden, false);

  // 2. Physical library dropdown excludes union, crypt, and gdrive libraries
  const libSelects = h.document.querySelectorAll('#cd2-mappings-list .cd2-map-library');
  assert.equal(libSelects.length, 1);
  const optValues = libSelects[0].options.map((o) => o.value);
  assert.ok(optValues.includes('lib-115') && optValues.includes('lib-local'));
  assert.equal(optValues.includes('lib-union'), false, 'union library must be filtered out of CD2 mapping dropdown');
  assert.equal(optValues.includes('lib-crypt'), false, 'crypt library must be filtered out of CD2 mapping dropdown');
  assert.equal(optValues.includes('lib-gd'), false, 'gdrive library must be filtered out of CD2 mapping dropdown');

  // 3. Test Connection displays CD2 user + mount points (sourceDir -> mountPoint) and quick-fills prefix
  await h.click('#cd2-test-btn');
  const testCall = findLastRequest(h, 'POST', '/admin/api/cd2-watch/test');
  assert.ok(testCall);
  const testRes = h.assertNodePresent('#cd2-test-result');
  assert.equal(testRes.hidden, false);
  assert.match(testRes.textContent, /cd2-tester/);
  assert.match(testRes.textContent, /\/115open\/漫画/);
  assert.match(testRes.textContent, /\/CloudNAS\/115\/漫画/);

  // 4. Add mapping row, quick-fill second mount point, validate incomplete mapping rejects save without PUT
  await h.click('#cd2-add-mapping-btn');
  assert.equal(h.document.querySelectorAll('#cd2-mappings-list .cd2-map-prefix').length, 2);
  const fillBtns = testRes.querySelectorAll('button[data-cd2-fill-prefix]');
  assert.equal(fillBtns.length, 2);
  await h.click(fillBtns[1]); // fills /115open/杂志 into empty second row
  const prefixesAfterFill = h.document.querySelectorAll('#cd2-mappings-list .cd2-map-prefix');
  const libsAfterFill = h.document.querySelectorAll('#cd2-mappings-list .cd2-map-library');
  assert.equal(prefixesAfterFill[1].value, '/115open/杂志');

  // Saving while row 2 has prefix but no target library must toast error and NOT issue PUT
  h.clearLogs();
  await h.click('#cd2-save-btn');
  assert.equal(countRequests(h, 'PUT', '/admin/api/cd2-watch'), 0);
  assert.ok(h.toastHistory.some((item) => item.kind === 'error' && item.text.includes('每条映射必须同时填写')));

  // Select target library for row 2, delete row 1, then save with new token
  await h.change(libsAfterFill[1], 'lib-local');
  const delBtns = h.document.querySelectorAll('#cd2-mappings-list .cd2-map-del');
  await h.click(delBtns[0]);
  assert.equal(h.document.querySelectorAll('#cd2-mappings-list .cd2-map-prefix').length, 1);
  assert.equal(h.document.querySelectorAll('#cd2-mappings-list .cd2-map-prefix')[0].value, '/115open/杂志');

  await h.input('#cd2-token', 'new-secret-tok');
  h.clearLogs();
  await h.click('#cd2-save-btn');
  const putCall = findLastRequest(h, 'PUT', '/admin/api/cd2-watch');
  assert.ok(putCall);
  assert.deepEqual(putCall.body, {
    enabled: true,
    baseUrl: 'http://127.0.0.1:19798',
    insecureTls: false,
    clearToken: false,
    token: 'new-secret-tok',
    mappings: [{ cd2Prefix: '/115open/杂志', libraryId: 'lib-local' }],
  });
  assert.equal(h.assertNodePresent('#cd2-token').value, '', 'token input must be cleared immediately after save');
  assert.equal(h.assertNodePresent('#cd2-status-badge').textContent, '连接中');
  assert.equal(h.assertNodePresent('#cd2-last-error').hidden, true);
});

test('v4.5.1 R2-P1-1: bindLocalWatchField flushes in-flight/debounced probe before create/edit submit and restores button on error', async (t) => {
  const libraries = [
    { id: 'lib-edit-race', name: '编辑竞态库', providerType: 'local', rootPath: '/data/ext4-live', enabled: true, watchEnabled: true, seriesCount: 1, bookCount: 2, comicBytes: 10 },
  ];

  let pendingProbeDeferred = null;
  let failNextPost = false;

  const h = await bootSpaHarness({
    url: '/admin?tab=libraries',
    onApi(req) {
      if (req.pathname === '/admin/api/libraries' && req.method === 'GET') return libraries.map((l) => ({ ...l }));
      if (req.pathname === '/admin/api/localfs/probe' && req.method === 'POST') {
        if (req.body.path === '/data/ext4-live') {
          pendingProbeDeferred = createDeferred();
          return pendingProbeDeferred.promise;
        }
        if (req.body.path === '/mnt/smb-unsup') {
          return { kind: 'network_smb', fsType: 'cifs', watchSupported: false, reason: 'SMB 不支持本地监听' };
        }
        return { kind: 'local_native', fsType: 'ext4', watchSupported: true };
      }
      if (req.pathname === '/admin/api/libraries' && req.method === 'POST' && failNextPost) {
        failNextPost = false;
        return mockResponse(500, { message: '模拟创建失败' });
      }
      if (req.pathname.startsWith('/admin/api/libraries/') && req.method === 'PUT') return { ok: true };
      return defaultAdminBoilerplate(req);
    },
  });
  t.after(() => h.dispose());

  // 1. Edit modal: clicking #el-save while immediate probe is still in-flight MUST await flush() and preserve watchEnabled=true
  h.clearLogs();
  const editBtn = findEditButtonForLibrary(h.document, 'lib-edit-race');
  assert.ok(editBtn);
  await h.click(editBtn);
  assert.equal(h.assertNodePresent('#el-watch-enabled').disabled, true, 'checkbox must stay disabled while probe is in-flight');
  assert.ok(pendingProbeDeferred, 'expected immediate probe in-flight');

  const saveBtn = h.assertNodePresent('#el-save');
  await h.click(saveBtn);
  assert.equal(saveBtn.disabled, true);
  assert.equal(countRequests(h, 'PUT', '/admin/api/libraries/lib-edit-race'), 0, 'PUT must wait for in-flight probe flush()');

  pendingProbeDeferred.resolve({ kind: 'local_native', fsType: 'ext4', watchSupported: true });
  pendingProbeDeferred = null;
  await h.settle();

  const editPut = findLastRequest(h, 'PUT', '/admin/api/libraries/lib-edit-race');
  assert.ok(editPut);
  assert.equal(editPut.body.watchEnabled, true, 'edit save must flush in-flight probe so watchEnabled=true is not clobbered');

  // 2. Create modal: user checks watchEnabled=true on supported path, switches path to unsupported SMB,
  //    and clicks Create WITHIN 400ms debounce window -> checkbox disables immediately, flush() cancels timer & probes SMB, submits watchEnabled=false.
  await h.click('#lib-create-open-btn');
  await h.change('#nl-provider', 'local');
  await h.input('#nl-name', '竞态新库');
  await h.change('#nl-local-path', '/data/ext4-ok');
  assert.equal(h.assertNodePresent('#nl-watch-enabled').disabled, false);
  await h.change('#nl-watch-enabled', true);

  // Switch path to unsupported SMB via input (starts 400ms debounce timer) WITHOUT advancing clock
  h.clearLogs();
  await h.input('#nl-local-path', '/mnt/smb-unsup');
  assert.equal(h.assertNodePresent('#nl-watch-enabled').disabled, true, 'trigger() must immediately disable checkbox during 400ms debounce');
  assert.equal(countRequests(h, 'POST', '/admin/api/localfs/probe'), 0);

  // Test error recovery: POST fails -> button re-enables with original text, debounce timer was cancelled
  failNextPost = true;
  const createBtn = h.assertNodePresent('#nl-create-btn');
  await h.click(createBtn);
  assert.equal(createBtn.disabled, false, 'finally must restore createBtn.disabled on error');
  assert.equal(createBtn.textContent, '创建书库', 'finally must restore createBtn.textContent on error');
  const failedPost = findLastRequest(h, 'POST', '/admin/api/libraries');
  assert.ok(failedPost);
  assert.equal(failedPost.body.watchEnabled, false, 'flushed probe on /mnt/smb-unsup must force watchEnabled=false');

  // Advancing past the original 400ms debounce window must NOT trigger a redundant probe
  const probeCountAfterFlush = countRequests(h, 'POST', '/admin/api/localfs/probe');
  await h.advanceTime(500);
  assert.equal(countRequests(h, 'POST', '/admin/api/localfs/probe'), probeCountAfterFlush, 'flush() must cancel pending 400ms debounce timer');
});

test('v4.5.1 R2-P2-1: openSweepModal refreshes cards after partial watch failure or failed sweep, and data-lib-edit reads live libByID', async (t) => {
  const libraries = [
    { id: 'lib-a', name: '本地库A', providerType: 'local', rootPath: '/data/a', enabled: true, watchEnabled: false, seriesCount: 1, bookCount: 1, comicBytes: 10 },
    { id: 'lib-b', name: '本地库B', providerType: 'local', rootPath: '/data/b', enabled: true, watchEnabled: false, seriesCount: 1, bookCount: 1, comicBytes: 10 },
  ];

  const sweepShouldFail = true;
  let failPutLibB = false;
  let librariesGetCount = 0;
  let deferNextLibrariesGet = false;
  let deferredLibsGet = null;

  const h = await bootSpaHarness({
    url: '/admin?tab=libraries',
    onApi(req) {
      if (req.pathname === '/admin/api/libraries' && req.method === 'GET') {
        librariesGetCount += 1;
        if (deferNextLibrariesGet) {
          deferNextLibrariesGet = false;
          deferredLibsGet = createDeferred();
          return deferredLibsGet.promise;
        }
        return libraries.map((x) => ({ ...x }));
      }
      if (req.pathname === '/admin/api/localfs/probe' && req.method === 'POST') {
        return { kind: 'local_native', fsType: 'ext4', watchSupported: true };
      }
      if (req.pathname === '/admin/api/libraries/lib-a' && req.method === 'PUT') {
        libraries[0].watchEnabled = Boolean(req.body.watchEnabled);
        return { ...libraries[0] };
      }
      if (req.pathname === '/admin/api/libraries/lib-b' && req.method === 'PUT') {
        if (failPutLibB) return mockResponse(500, { message: 'lib-b 保存失败' });
        libraries[1].watchEnabled = Boolean(req.body.watchEnabled);
        return { ...libraries[1] };
      }
      if (req.pathname === '/admin/api/libraries/sweep' && req.method === 'POST') {
        return sweepShouldFail
          ? { started: 0, alreadyQueued: 0, failed: 1, prefs: {} }
          : { started: 1, alreadyQueued: 0, failed: 0, prefs: {} };
      }
      return defaultAdminBoilerplate(req);
    },
  });
  t.after(() => h.dispose());

  assert.equal(librariesGetCount, 1);

  // 1. Single sweep: watchEnabled PUT succeeds, then submitSweep returns failed=1 ->
  //    state.libraries cleared, refreshLibraries triggered, and pre-repaint data-lib-edit reads live libByID!
  h.MA.state.libraries = [{ id: 'stale' }];
  deferNextLibrariesGet = true;
  await h.click('button[data-lib-sweep="lib-a"]');
  await h.change('#sweep-watch-enabled', true);
  await h.click('#sweep-start-btn');

  assert.equal(h.MA.state.libraries.length, 0, 'state.libraries must be cleared when watchEnabled persisted');
  assert.equal(librariesGetCount, 2, 'refreshLibraries must be triggered when sweep fails after watchEnabled update');

  // Before the deferred refresh completes, clicking the old data-lib-edit button (whose attribute JSON still has watchEnabled:false)
  // MUST read the live libByID snapshot (watchEnabled:true)!
  const oldEditA = findEditButtonForLibrary(h.document, 'lib-a');
  assert.ok(oldEditA);
  assert.equal(JSON.parse(oldEditA.getAttribute('data-lib-edit')).watchEnabled, false, 'DOM attribute snapshot is stale');
  await h.click(oldEditA);
  assert.equal(h.assertNodePresent('#el-watch-enabled').checked, true, 'data-lib-edit must read live libByID entry rather than stale attribute JSON');
  h.MA.core.closeModal();

  // Finish deferred refresh and verify 实时监控 badge now appears on card A
  assert.ok(deferredLibsGet);
  deferredLibsGet.resolve(libraries.map((x) => ({ ...x })));
  deferredLibsGet = null;
  await h.settle();
  const watchBadges = h.document.querySelectorAll('#admin-tab-body .badge').filter((b) => b.textContent.trim() === '实时监控');
  assert.equal(watchBadges.length, 1);

  // 2. Batch sweep partial watchEnabled failure: lib-a updates, lib-b fails ->
  //    err.updatedCount=1 triggers state.libraries=[] and refreshLibraries(), sweep is NOT called.
  h.MA.state.libraries = [{ id: 'stale-again' }];
  libraries[0].watchEnabled = false;
  libraries[1].watchEnabled = false;
  await h.navigateTo('/admin?tab=libraries');
  const getsBeforeBatch = librariesGetCount;

  for (const box of h.document.querySelectorAll('input[data-lib-select]')) {
    await h.change(box, true);
  }
  failPutLibB = true;
  h.clearLogs();
  await h.click('#lib-batch-sweep');
  await h.change('#sweep-watch-enabled', true);
  await h.click('#sweep-start-btn');

  assert.equal(h.MA.state.libraries.length, 0, 'finally must clear state.libraries after partial watchEnabled update');
  assert.equal(librariesGetCount, getsBeforeBatch + 1, 'partial applySweepWatchChanges failure with updatedCount>0 must call refreshLibraries');
  assert.equal(countRequests(h, 'POST', '/admin/api/libraries/sweep'), 0, 'sweep must not submit after watchEnabled error');
});

test('v4.5.1 R2-P2-2 & R2-Nit-1: CD2 token/clearToken mutual exclusion, blank retain vs clearToken, and load-failure disables save button', async (t) => {
  let failCD2Get = false;

  const h = await bootSpaHarness({
    url: '/admin?tab=sources',
    onApi(req) {
      if (req.pathname === '/admin/api/account') return { hasRefreshToken: true, hasAccessToken: true, updatedAt: '2026-12-16T12:00:00Z' };
      if (req.pathname === '/admin/api/libraries') return [{ id: 'lib-115', name: '115主库', providerType: '115', enabled: true }];
      if (req.pathname === '/admin/api/cd2-watch' && req.method === 'GET') {
        if (failCD2Get) return mockResponse(500, { message: '500 internal error' });
        return {
          enabled: false,
          baseUrl: 'http://127.0.0.1:19798',
          insecureTls: false,
          hasToken: true,
          mappings: [],
          status: { state: 'disabled', eventsReceived: 0 },
        };
      }
      if (req.pathname === '/admin/api/cd2-watch' && req.method === 'PUT') {
        return {
          enabled: Boolean(req.body.enabled),
          baseUrl: req.body.baseUrl,
          insecureTls: Boolean(req.body.insecureTls),
          hasToken: !req.body.clearToken,
          mappings: req.body.mappings,
          status: { state: 'disabled', eventsReceived: 0 },
        };
      }
      return defaultAdminBoilerplate(req);
    },
  });
  t.after(() => h.dispose());

  // 1. Blank token + unchecked clearToken retains saved token (omits token, clearToken: false)
  const tokInput = h.assertNodePresent('#cd2-token');
  const clearCb = h.assertNodePresent('#cd2-clear-token');
  const saveBtn = h.assertNodePresent('#cd2-save-btn');
  assert.equal(saveBtn.disabled, false);

  h.clearLogs();
  await h.click(saveBtn);
  const retainPut = findLastRequest(h, 'PUT', '/admin/api/cd2-watch');
  assert.ok(retainPut);
  assert.equal(retainPut.body.clearToken, false);
  assert.equal(Object.prototype.hasOwnProperty.call(retainPut.body, 'token'), false, 'blank token must omit payload.token to retain existing secret');

  // 2. Typing non-empty token unchecks clearCb; checking clearCb clears token input
  await h.change(clearCb, true);
  assert.equal(clearCb.checked, true);
  await h.input(tokInput, 'typed-token');
  assert.equal(clearCb.checked, false, 'non-empty token input must uncheck #cd2-clear-token');

  await h.change(clearCb, true);
  assert.equal(tokInput.value, '', 'checking #cd2-clear-token must clear #cd2-token');

  // Saving with clearToken=true & empty token sends clearToken=true and omits token
  h.clearLogs();
  await h.click(saveBtn);
  const clearPut = findLastRequest(h, 'PUT', '/admin/api/cd2-watch');
  assert.ok(clearPut);
  assert.equal(clearPut.body.clearToken, true);
  assert.equal(Object.prototype.hasOwnProperty.call(clearPut.body, 'token'), false);

  // 3. Even if both are set programmatically without events, saveBtn forces clearToken=false and sends token
  tokInput.value = 'override-token';
  clearCb.checked = true;
  h.clearLogs();
  await h.click(saveBtn);
  const overridePut = findLastRequest(h, 'PUT', '/admin/api/cd2-watch');
  assert.ok(overridePut);
  assert.equal(overridePut.body.clearToken, false, 'non-empty rawToken must force clearToken=false on save');
  assert.equal(overridePut.body.token, 'override-token', 'non-empty rawToken must be sent in payload.token');

  // 4. R2-Nit-1: GET /admin/api/cd2-watch failure displays error and disables #cd2-save-btn
  failCD2Get = true;
  await h.navigateTo('/admin?tab=sources');
  const errBox = h.assertNodePresent('#cd2-last-error');
  const disabledSave = h.assertNodePresent('#cd2-save-btn');
  assert.equal(errBox.hidden, false, 'load failure must unhide #cd2-last-error');
  assert.match(errBox.textContent, /读取 CloudDrive2 配置失败，请刷新页面后重试/);
  assert.equal(disabledSave.disabled, true, 'load failure must disable #cd2-save-btn to prevent overwriting saved config');
  h.clearLogs();
  await h.click(disabledSave);
  assert.equal(countRequests(h, 'PUT', '/admin/api/cd2-watch'), 0, 'disabled save button must not issue PUT');
});

test('v4.5.2 2-P2-1 & 2-P2-3: library cards render 3-state watchStatus and edit modal preserves watchEnabled on transient probe error', async (t) => {
  const libraries = [
    {
      id: 'lib-w-ok', name: '正常监控库', providerType: 'local', rootPath: '/data/ok', enabled: true, watchEnabled: true,
      watchStatus: { libraryId: 'lib-w-ok', active: true, initializing: false, degraded: false, watchCount: 128, watchLimit: 524288 },
      seriesCount: 10, bookCount: 20, comicBytes: 100,
    },
    {
      id: 'lib-w-init', name: '初始化监控库', providerType: 'local', rootPath: '/data/init', enabled: true, watchEnabled: true,
      watchStatus: { libraryId: 'lib-w-init', active: true, initializing: true, degraded: false, watchCount: 12 },
      seriesCount: 5, bookCount: 10, comicBytes: 50,
    },
    {
      id: 'lib-w-deg', name: '异常监控库', providerType: 'local', rootPath: '/data/deg', enabled: true, watchEnabled: true,
      watchStatus: { libraryId: 'lib-w-deg', active: false, initializing: false, degraded: true, lastError: 'inotify max_user_watches limit reached (ENOSPC)' },
      seriesCount: 8, bookCount: 16, comicBytes: 80,
    },
  ];
  let probeMode = 'error504';

  const h = await bootSpaHarness({
    url: '/admin?tab=libraries',
    onApi(req) {
      if (req.pathname === '/admin/api/libraries' && req.method === 'GET') return libraries.map((l) => ({ ...l }));
      if (req.pathname === '/admin/api/localfs/probe' && req.method === 'POST') {
        if (probeMode === 'error504') {
          return mockResponse(504, { message: 'gateway timeout 504' });
        }
        return { kind: 'network_smb', fsType: 'cifs', watchSupported: false, reason: 'SMB 挂载不支持本地监听' };
      }
      if (req.pathname.startsWith('/admin/api/libraries/') && req.method === 'PUT') return { ok: true };
      return defaultAdminBoilerplate(req);
    },
  });
  t.after(() => h.dispose());

  // 1. 3-state watchStatus badges + degraded lastError detail line (zero hardcoded colors)
  const tabBody = h.assertNodePresent('#admin-tab-body');
  const okBadge = tabBody.querySelector('.badge-success[title="监听中 · 128 个目录 / 上限 524288"]');
  assert.ok(okBadge && okBadge.textContent.trim() === '实时监控');
  const initBadge = tabBody.querySelectorAll('.badge-accent').find((b) => b.textContent.trim() === '监控初始化中…');
  assert.ok(initBadge, 'expected initializing badge');
  const degBadge = tabBody.querySelectorAll('.badge-danger').find((b) => b.textContent.trim() === '实时监控异常');
  assert.ok(degBadge, 'expected degraded badge');
  assert.match(tabBody.textContent, /实时监控异常：inotify max_user_watches limit reached \(ENOSPC\)/);
  assert.equal(/#[0-9a-fA-F]{3,8}\b|\brgba?\s*\(/.test(tabBody.innerHTML), false, 'watchStatus rendering must not hardcode colors');

  // 2. Transient probe error (504) during edit preserves cb.checked=true, displays preservation hint,
  //    and OMITS watchEnabled from PUT payload so backend *bool keeps existing value
  const editOkBtn = findEditButtonForLibrary(h.document, 'lib-w-ok');
  assert.ok(editOkBtn);
  probeMode = 'error504';
  await h.click(editOkBtn);

  const cb = h.assertNodePresent('#el-watch-enabled');
  const hint = h.assertNodePresent('#el-watch-hint');
  assert.equal(cb.disabled, true, 'transient probe error must disable checkbox');
  assert.equal(cb.checked, true, 'transient probe error must NOT clobber existing cb.checked=true');
  assert.match(hint.textContent, /检测目录挂载类型失败，本次保存将保留原有实时监控设置/);

  h.clearLogs();
  await h.click('#el-save');
  const putOnErr = findLastRequest(h, 'PUT', '/admin/api/libraries/lib-w-ok');
  assert.ok(putOnErr, 'expected PUT /admin/api/libraries/lib-w-ok');
  assert.equal(Object.prototype.hasOwnProperty.call(putOnErr.body, 'watchEnabled'), false, 'transient probe error must omit watchEnabled from PUT body');

  // 3. Explicit server watchSupported=false DOES uncheck and send watchEnabled=false
  probeMode = 'unsupported';
  const editOkBtn2 = findEditButtonForLibrary(h.document, 'lib-w-ok');
  assert.ok(editOkBtn2);
  await h.click(editOkBtn2);
  assert.equal(h.assertNodePresent('#el-watch-enabled').disabled, true);
  assert.equal(h.assertNodePresent('#el-watch-enabled').checked, false);

  h.clearLogs();
  await h.click('#el-save');
  const putUnsup = findLastRequest(h, 'PUT', '/admin/api/libraries/lib-w-ok');
  assert.ok(putUnsup);
  assert.equal(putUnsup.body.watchEnabled, false, 'explicit watchSupported=false must send watchEnabled=false');
});

// ---------------------------------------------------------------------------
// 2. Delete Library Retention, Crypt Watch Mutual Exclusion & GDrive OAuth Modal
// ---------------------------------------------------------------------------

test('delete library modal defaults retain_user_records checked and passes ?retain_user_records=0 when unchecked', async (t) => {
  const libraries = [
    { id: 'lib-phys', name: '本地主库', providerType: 'local', rootPath: '/comics', enabled: true, seriesCount: 3, bookCount: 10, comicBytes: 512 },
  ];

  const h = await bootSpaHarness({
    url: '/admin?tab=libraries',
    onApi(req) {
      if (req.pathname === '/admin/api/libraries' && req.method === 'GET') return libraries.map((l) => ({ ...l }));
      if (req.pathname === '/admin/api/libraries/lib-phys' && req.method === 'DELETE') return { ok: true };
      return defaultAdminBoilerplate(req);
    },
  });
  t.after(() => h.dispose());

  // 1. Clicking delete opens modal with default-checked retention checkbox and sends DELETE without ?retain_user_records=0
  await h.click('button[data-lib-del="lib-phys"]');
  const retainBox = h.assertNodePresent('#lib-del-retain-records', 'delete library modal must render #lib-del-retain-records checkbox');
  assert.equal(retainBox.checked, true, 'retention checkbox must be checked by default');
  assert.match(h.assertNodePresent('#modal-root').textContent, /保留该书库内的阅读记录与人工修改过的元数据/);

  h.clearLogs();
  await h.click('#lib-del-confirm');
  const delDefault = findLastRequest(h, 'DELETE', '/admin/api/libraries/lib-phys');
  assert.ok(delDefault, 'default checked confirmation must call DELETE /admin/api/libraries/lib-phys');
  assert.equal(delDefault.search, '');

  // 2. Unchecking the retention checkbox sends ?retain_user_records=0
  await h.click('button[data-lib-del="lib-phys"]');
  await h.change('#lib-del-retain-records', false);
  h.clearLogs();
  await h.click('#lib-del-confirm');
  const delDrop = findLastRequest(h, 'DELETE', '/admin/api/libraries/lib-phys');
  assert.ok(delDrop, 'unchecked confirmation must call DELETE /admin/api/libraries/lib-phys?retain_user_records=0');
  assert.equal(delDrop.search, '?retain_user_records=0');
});

test('P0-1 / P2-2 / P2-4 UI: crypt disables local watch, edit exposes clearPassword2, and openGDriveModal cleans up message listener & updates Client ID label', async (t) => {
  const libraries = [
    {
      id: 'lib-crypt-local',
      name: '加密本地库',
      providerType: 'local',
      rootPath: '/data/crypt',
      enabled: true,
      watchEnabled: false,
      cryptEnabled: true,
      hasCryptPassword: true,
      hasCryptPassword2: true,
      cryptFilenameEncryption: 'standard',
      cryptDirectoryNameEncryption: true,
      cryptFilenameEncoding: 'base64',
      cryptEncryptedSuffix: '.bin',
      seriesCount: 1,
      bookCount: 2,
      comicBytes: 100,
    },
  ];

  const h = await bootSpaHarness({
    url: '/admin?tab=libraries',
    onApi(req) {
      if (req.pathname === '/admin/api/libraries' && req.method === 'GET') return libraries.map((l) => ({ ...l }));
      if (req.pathname === '/admin/api/localfs/probe' && req.method === 'POST') {
        return { kind: 'local_native', fsType: 'ext4', watchSupported: true };
      }
      if (req.pathname === '/admin/api/bangumi/status') return { proxyUrl: '' };
      if (req.pathname.startsWith('/admin/api/libraries/') && req.method === 'PUT') return { ok: true };
      return defaultAdminBoilerplate(req);
    },
  });
  t.after(() => h.dispose());

  // 1. Create modal: enabling Crypt automatically unchecks & disables local watch with hint
  await h.click('#lib-create-open-btn');
  await h.change('#nl-provider', 'local');
  await h.change('#nl-local-path', '/data/ext4');
  assert.equal(h.assertNodePresent('#nl-watch-enabled').disabled, false);
  await h.change('#nl-watch-enabled', true);

  await h.change('#nl-crypt-enabled', true);
  assert.equal(h.assertNodePresent('#nl-watch-enabled').disabled, true);
  assert.equal(h.assertNodePresent('#nl-watch-enabled').checked, false);
  assert.match(h.assertNodePresent('#nl-watch-hint').textContent, /加密书库不支持实时单目录监听/);
  h.MA.core.closeModal();

  // 2. Edit encrypted library with hasCryptPassword2=true: watch disabled without probing, clearPassword2 checkbox works
  h.clearLogs();
  const editCryptBtn = findEditButtonForLibrary(h.document, 'lib-crypt-local');
  assert.ok(editCryptBtn);
  await h.click(editCryptBtn);
  assert.equal(countRequests(h, 'POST', '/admin/api/localfs/probe'), 0, 'encrypted local edit must not probe watch');
  assert.equal(h.assertNodePresent('#el-watch-enabled').disabled, true);
  assert.match(h.assertNodePresent('#el-watch-hint').textContent, /加密书库不支持实时单目录监听/);
  const clearPw2 = h.assertNodePresent('#el-crypt-clear-pw2', 'expected #el-crypt-clear-pw2 checkbox when hasCryptPassword2 is true');
  await h.change(clearPw2, true);

  h.clearLogs();
  await h.click('#el-save');
  const putCrypt = findLastRequest(h, 'PUT', '/admin/api/libraries/lib-crypt-local');
  assert.ok(putCrypt);
  assert.equal(putCrypt.body.watchEnabled, false);
  assert.equal(putCrypt.body.crypt.clearPassword2, true);

  // 3. openGDriveModal: syncMode updates Client ID label, singleton message listener cleans up on reopen, ignores cross-origin, and cleans up on close
  let savedCount = 0;
  h.MA.admin.openGDriveModal(null, () => { savedCount += 1; });
  await h.settle();

  const gdLabel = h.assertNodePresent('#modal-root label[for="gd-client-id"]');
  await h.change('#gd-mode', 'token_json');
  assert.match(gdLabel.textContent, /可选/, 'syncMode(token_json) must update Client ID label');
  await h.change('#gd-mode', 'oauth');
  assert.equal(gdLabel.textContent, 'Client ID');

  // Reopening replaces previous listener without leaking (single OAuth message fires onSaved exactly once)
  h.MA.admin.openGDriveModal(null, () => { savedCount += 1; });
  await h.settle();

  // Cross-origin message must be ignored
  h.clearLogs();
  h.window.dispatchEvent(new DomEvent('message', {
    bubbles: false,
    origin: 'https://evil.example',
    data: { type: 'mangaalpha-gdrive-oauth', ok: true },
  }));
  await h.settle();
  assert.equal(savedCount, 0);
  h.assertNodePresent('#gd-mode', 'cross-origin message must not close modal');

  // Same-origin OAuth success message triggers exactly once and closes modal
  h.window.dispatchEvent(new DomEvent('message', {
    bubbles: false,
    origin: 'http://127.0.0.1:25600',
    data: { type: 'mangaalpha-gdrive-oauth', ok: true },
  }));
  await h.settle();
  assert.equal(savedCount, 1, 'reopening openGDriveModal must not leak duplicate window message listeners');
  h.assertNodeAbsent('#gd-mode');

  // Reopen then close modal -> subsequent OAuth message must be ignored (0 callbacks, 0 toasts)
  h.MA.admin.openGDriveModal(null, () => { savedCount += 1; });
  await h.settle();
  h.MA.core.closeModal();
  h.clearLogs();
  h.window.dispatchEvent(new DomEvent('message', {
    bubbles: false,
    origin: 'http://127.0.0.1:25600',
    data: { type: 'mangaalpha-gdrive-oauth', ok: true },
  }));
  await h.settle();
  assert.equal(savedCount, 1, 'closed modal must clean up window message listener');
  assert.equal(h.toastHistory.length, 0);
});
