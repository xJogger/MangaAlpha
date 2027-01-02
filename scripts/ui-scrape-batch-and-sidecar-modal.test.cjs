'use strict';

const test = require('node:test');
const assert = require('node:assert/strict');
const {
  bootSpaHarness,
  mockResponse,
  MockFile,
  MockBlob,
  MockFormData,
} = require('./lib/spa-test-harness.cjs');
const {
  makeSeriesDetail,
  makeBookDetail,
  withDefaults,
  confirmDialog,
  captureAnchorDownloads,
} = require('./helpers/ui-scrape-modals-test-helpers.cjs');

// ---------------------------------------------------------------------------
// 1. Metadata Center: Schema Badges, -wal Warnings, XHR Streaming Uploads & Auth Recovery
// ---------------------------------------------------------------------------

test('metadata center renders schemaFormat badges, -wal warnings, streams SQLite uploads via XHR + FormData with progress, and supports source add/edit/refresh-authors', async (t) => {
  const progressSnapshots = [];
  const overview = {
    recommendedRepoUrl: 'https://example.test/repo.json',
    repos: [],
    sources: [
      {
        id: 'src-komga',
        kind: 'offline_sqlite',
        schemaFormat: 'komga_sqlite_v1',
        name: 'Komga DB 挂载源',
        localPath: '/data/komga/database.sqlite',
        enabled: true,
        ready: true,
        entryCount: 1200,
        tagDictSourceId: 'dict-1',
        walWarning: true,
        walWarningBytes: 4 * 1024 * 1024,
        walWarningMessage: '检测到同目录存在未 Checkpoint 的 -wal 日志，可能缺少最新增量数据；请先停止 Komga 或执行 Checkpoint 后再同步',
      },
      {
        id: 'src-v2',
        kind: 'offline_sqlite',
        schemaFormat: 'mangaalpha_meta_v2',
        name: '开放包 v2',
        repoId: 'fixture-repo',
        tagDictSourceId: 'dict-1',
        enabled: true,
        ready: true,
        entryCount: 500,
      },
      {
        id: 'src-v1',
        kind: 'offline_sqlite',
        schemaFormat: 'mangaalpha_meta_v1',
        name: '开放包 v1',
        enabled: true,
        ready: true,
        entryCount: 300,
      },
      {
        id: 'src-gal',
        kind: 'offline_sqlite',
        schemaFormat: 'gallery_v1',
        name: '图库源',
        enabled: true,
        ready: true,
        entryCount: 900,
      },
    ],
    libraryChains: {},
    syncs: [],
    scrapeRuns: [],
  };

  const h = await bootSpaHarness({
    url: '/admin?tab=bangumi',
    onApi: withDefaults((req) => {
      if (req.pathname === '/admin/api/metadata/overview') return overview;
      if (req.pathname === '/admin/api/metadata/sources' && req.method === 'POST') {
        return { id: 'src-new-path', ...req.body };
      }
      if (/^\/admin\/api\/metadata\/sources\/[^/]+$/.test(req.pathname) && req.method === 'PUT') {
        return { ok: true };
      }
      if (req.pathname === '/admin/api/metadata/sources/src-gal/refresh-authors' && req.method === 'POST') {
        return { scanned: 25, updated: 18, skippedBangumi: 4, skippedHigherMatch: 1, skippedLockedOrManual: 2 };
      }
      return undefined;
    }),
    onXhr: (record, xhr) => {
      xhr.triggerUploadProgress(512 * 1024, 1024 * 1024);
      const stEl = h.document.getElementById('emas-upload-status') || h.document.getElementById('ems-upload-status');
      progressSnapshots.push(stEl ? stEl.textContent : '');
      xhr.triggerUploadProgress(1024 * 1024, 1024 * 1024);
      xhr.respond(201, {
        id: 'src-komga-up',
        name: 'Komga 导入库',
        kind: 'offline_sqlite',
        schemaFormat: 'komga_sqlite_v1',
        walWarning: false,
      });
    },
  });
  t.after(() => h.dispose());

  const body = h.assertNodePresent('#admin-tab-body');
  assert.match(body.innerHTML, />Komga DB</);
  assert.match(body.innerHTML, />开放规范 v2</);
  assert.match(body.innerHTML, />开放规范 v1</);
  assert.match(body.innerHTML, />图库 v1</);
  h.assertNodePresent('#admin-tab-body .extmeta-wal-warning');
  assert.match(body.textContent, /未 Checkpoint 的 -wal 日志/);

  // 1. Add source modal: path tab shows -wal hint; upload tab preserves kind toggle & streams metadata before file
  await h.click('#extmeta-source-add-btn');
  assert.match(h.assertNodePresent('#emas-pane-path').textContent, /请先停止 Komga 或执行 WAL Checkpoint，勿遗漏 -wal/);
  const emasImportCovers = h.assertNodePresent('#emas-import-covers');
  assert.equal(emasImportCovers.indeterminate, true);
  assert.doesNotMatch(h.assertNodePresent('#modal-root').textContent, /原图不压缩/);
  assert.doesNotMatch(h.assertNodePresent('#modal-root').textContent, /默认不选/);

  const kindSel = h.assertNodePresent('#emas-kind');
  await h.change('#emas-kind', 'tag_dictionary');
  await h.click('button[data-emas-tab="upload"]');
  await h.click('button[data-emas-tab="upload"]');
  assert.equal(kindSel.value, 'offline_sqlite');
  assert.equal(kindSel.disabled, true);
  await h.click('button[data-emas-tab="path"]');
  assert.equal(kindSel.value, 'tag_dictionary');
  assert.equal(kindSel.disabled, false);
  await h.click('button[data-emas-tab="upload"]');
  assert.match(h.assertNodePresent('#emas-pane-upload').textContent, /client_max_body_size/);

  const schemaSel = h.assertNodePresent('#emas-schema');
  assert.equal(schemaSel.disabled, false);
  await h.change('#emas-schema', 'komga_sqlite_v1');
  assert.equal(emasImportCovers.checked, true);
  await h.change('#emas-schema', 'gallery_v1');
  assert.equal(emasImportCovers.checked, false);
  await h.change('#emas-schema', 'komga_sqlite_v1');
  assert.equal(emasImportCovers.checked, true);
  await h.change('#emas-schema', '');
  assert.equal(emasImportCovers.indeterminate, true);

  await h.input('#emas-name', '我的 Komga DB');
  const fakeDbFile = new MockFile(['sqlite-header'], 'database.sqlite', { size: 1024 * 1024 });
  h.assertNodePresent('#emas-upload-file').files = [fakeDbFile];
  await h.click('#emas-upload-btn');

  assert.equal(h.xhrRequests.length, 1);
  const addXhr = h.xhrRequests[0];
  assert.equal(addXhr.method, 'POST');
  assert.equal(addXhr.pathname, '/admin/api/metadata/sources/upload');
  assert.equal(addXhr.withCredentials, true);
  assert.equal(addXhr.headers['X-FK115-User-Id'], 'u-admin');
  assert.equal(addXhr.headers['X-FK115-UI'], '1');
  const addEntries = Array.from(addXhr.body.entries());
  assert.equal(addEntries[0][0], 'name', 'metadata fields must precede file part for direct streaming');
  assert.equal(addXhr.body.get('importCovers'), null);
  assert.equal(addEntries[addEntries.length - 1][0], 'file');
  assert.equal(addEntries[addEntries.length - 1][1], fakeDbFile);
  assert.match(progressSnapshots[0], /50%/);

  // 2. Edit source modal (src-komga): shows walWarning & uploads with sourceId first
  await h.click('button[data-extmeta-src-edit="src-komga"]');
  assert.match(h.assertNodePresent('#modal-body').textContent, /未 Checkpoint 的 -wal 日志/);
  assert.match(h.assertNodePresent('#ems-pane-path').textContent, /请先停止 Komga 或执行 WAL Checkpoint/);
  assert.equal(h.assertNodePresent('#ems-import-covers').checked, false);

  await h.click('button[data-ems-tab="upload"]');
  const dictSel = h.assertNodePresent('#ems-tag-dict');
  assert.equal(dictSel.value, 'dict-1');
  await h.change('#ems-tag-dict', '');
  h.assertNodePresent('#ems-upload-file').files = [fakeDbFile];
  await h.click('#ems-upload-btn');

  assert.equal(h.xhrRequests.length, 2);
  const editEntries = Array.from(h.xhrRequests[1].body.entries());
  assert.deepEqual(editEntries[0], ['sourceId', 'src-komga']);
  assert.equal(editEntries[editEntries.length - 1][0], 'file');
  assert.equal(h.xhrRequests[1].body.get('tagDictSourceId'), '');
  assert.equal(h.xhrRequests[1].body.get('importCovers'), 'false');

  // 3. Repo-managed source (src-v2): upload tab locks managed fields and keeps tagDictSourceId
  await h.click('button[data-extmeta-src-edit="src-v2"]');
  await h.click('button[data-ems-tab="upload"]');
  assert.match(h.assertNodePresent('#ems-pane-upload').textContent, /仓库订阅管理.*关联标签词典/);
  for (const id of ['#ems-enabled', '#ems-tag-dict', '#ems-tag-mode', '#ems-auto-update']) {
    assert.equal(h.assertNodePresent(id).disabled, true, `${id} must be disabled on upload tab for repo source`);
  }
  h.assertNodePresent('#ems-upload-file').files = [fakeDbFile];
  await h.click('#ems-upload-btn');
  assert.equal(h.xhrRequests.length, 3);
  assert.equal(h.xhrRequests[2].body.get('tagDictSourceId'), 'dict-1');

  await h.click('button[data-extmeta-src-edit="src-v2"]');
  await h.click('button[data-ems-tab="upload"]');
  await h.click('button[data-ems-tab="path"]');
  assert.equal(h.assertNodePresent('#ems-tag-dict').disabled, false);
  h.MA.core.closeModal();

  // 4. Gallery source edit modal supports in-place refresh-authors & saving path-tab config (PUT)
  await h.click('button[data-extmeta-src-edit="src-gal"]');
  await h.click('#ems-refresh-authors');
  assert.ok(
    h.requests.some((r) => r.pathname === '/admin/api/metadata/sources/src-gal/refresh-authors' && r.method === 'POST'),
  );
  assert.match(h.assertNodePresent('#ems-refresh-authors-status').textContent, /已扫描 25 部：更新 18 部/);
  await h.change('#ems-tag-mode', 'bilingual');
  await h.change('#ems-auto-update', 'weekly');
  await h.click('#ems-save-btn');
  const putSrcReq = h.requests.find((r) => r.pathname === '/admin/api/metadata/sources/src-gal' && r.method === 'PUT');
  assert.ok(putSrcReq, 'expected PUT /admin/api/metadata/sources/src-gal');
  assert.equal(putSrcReq.body.tagDisplayMode, 'bilingual');
  assert.equal(putSrcReq.body.autoUpdate, 'weekly');
  assert.strictEqual(putSrcReq.body.enabled, true);

  // 5. Add source modal Path tab validates empty name and posts exact JSON body
  await h.click('#extmeta-source-add-btn');
  await h.click('#emas-create-btn');
  assert.equal(h.toastHistory.at(-1).kind, 'error');
  assert.match(h.toastHistory.at(-1).text, /请输入数据源名称/);
  assert.equal(h.requests.some((r) => r.pathname === '/admin/api/metadata/sources' && r.method === 'POST'), false);

  await h.input('#emas-name', '本机自定义库');
  await h.change('#emas-schema', 'mangaalpha_meta_v2');
  await h.input('#emas-local-path', '/data/custom.sqlite');
  await h.click('#emas-create-btn');
  const createSrcReq = h.requests.find((r) => r.pathname === '/admin/api/metadata/sources' && r.method === 'POST');
  assert.ok(createSrcReq, 'expected POST /admin/api/metadata/sources');
  assert.equal(createSrcReq.body.name, '本机自定义库');
  assert.equal(createSrcReq.body.kind, 'offline_sqlite');
  assert.equal(createSrcReq.body.schemaType, 'mangaalpha_meta_v2');
  assert.equal(createSrcReq.body.localPath, '/data/custom.sqlite');
  assert.strictEqual(createSrcReq.body.enabled, true);

  // 6. Toggle source enabled switch sends PUT
  await h.change('input[data-extmeta-src-toggle="src-v1"]', false);
  const toggleReq = h.requests.find((r) => r.pathname === '/admin/api/metadata/sources/src-v1' && r.method === 'PUT');
  assert.ok(toggleReq, 'expected PUT /admin/api/metadata/sources/src-v1 on toggle');
  assert.strictEqual(toggleReq.body.enabled, false);
});

test('upload authentication failures close the modal and recover the current route', async (t) => {
  let activeAuthResponse = { claimed: true, authenticated: true, userId: 'u-admin', username: 'admin', role: 'admin', isAdmin: true };
  let pendingXhr = null;

  const h = await bootSpaHarness({
    url: '/admin?tab=bangumi',
    onApi: withDefaults((req) => {
      if (req.pathname === '/admin/api/auth/status') return activeAuthResponse;
      return undefined;
    }),
    onXhr: (_record, xhr) => {
      pendingXhr = xhr;
    },
  });
  t.after(() => h.dispose());

  const runUpload = async (status, code, changeUserMidFlight = false) => {
    pendingXhr = null;
    h.MA.core.openModal({ title: 'Upload', bodyHTML: '<input type="file">' });
    const promise = h.MA.core.xhrUploadFormData('/admin/api/metadata/sources/upload', new MockFormData());
    await h.flushMicrotasks();
    assert.ok(pendingXhr, 'expected MockXMLHttpRequest to be captured');
    if (changeUserMidFlight) h.MA.state.auth.userId = 'new-admin';
    pendingXhr.respond(status, code ? { error: code } : { ok: true });
    return promise;
  };

  // 1. 401 UNAUTHORIZED closes modal and redirects to /login?redirect=...
  activeAuthResponse = { claimed: true, authenticated: false, userId: '', username: '' };
  await assert.rejects(runUpload(401, 'UNAUTHORIZED'), { status: 401, code: 'UNAUTHORIZED' });
  await h.settle();
  h.assertNodeAbsent('#modal-backdrop');
  assert.equal(h.window.location.pathname, '/login');
  assert.equal(h.window.location.search, '?redirect=%2Fadmin%3Ftab%3Dbangumi');
  h.assertNodePresent('#login-form');

  // Restore admin session on /admin?tab=bangumi
  activeAuthResponse = { claimed: true, authenticated: true, userId: 'new-admin', username: 'admin', role: 'admin', isAdmin: true };
  h.setAuth({ userId: 'u-admin' });
  await h.navigateTo('/admin?tab=bangumi', { reuseAuth: true });

  // 2. 409 OTHER_CONFLICT keeps modal open
  await assert.rejects(runUpload(409, 'OTHER_CONFLICT'), { status: 409, code: 'OTHER_CONFLICT' });
  h.assertNodePresent('#modal-backdrop', 'non-user-mismatch 409 must keep modal open');

  // 3. 409 USER_CONTEXT_MISMATCH closes modal, recovers auth to new-admin, and re-renders /admin
  await assert.rejects(runUpload(409, 'USER_CONTEXT_MISMATCH'), { status: 409, code: 'USER_CONTEXT_MISMATCH' });
  await h.settle();
  h.assertNodeAbsent('#modal-backdrop');
  assert.equal(h.MA.state.auth.userId, 'new-admin');
  assert.equal(h.window.location.pathname, '/admin');

  // 4. 200 response after mid-flight account switch rejects USER_CONTEXT_MISMATCH and closes modal
  h.MA.state.auth.userId = 'old-admin';
  await assert.rejects(runUpload(200, '', true), { code: 'USER_CONTEXT_MISMATCH' });
  await h.settle();
  h.assertNodeAbsent('#modal-backdrop');

  // 5. route() closes an open modal when auth user changes
  h.MA.state.auth.userId = 'old-admin';
  h.MA.core.openModal({ title: 'Upload', bodyHTML: '<input type="file">' });
  h.assertNodePresent('#modal-backdrop');
  await h.MA.core.route();
  await h.settle();
  h.assertNodeAbsent('#modal-backdrop');
});

// ---------------------------------------------------------------------------
// 2. Library Metadata Chain Modal (`openLibraryChainModal`)
// ---------------------------------------------------------------------------

test('openLibraryChainModal toggles sources, reorders priorities with disabled edge buttons, saves sourceIds, and notifies needsRematch', async (t) => {
  let savedCallbackCount = 0;
  let needsRematch = true;

  const h = await bootSpaHarness({
    url: '/admin?tab=bangumi',
    clearBootLogs: true,
    onApi: withDefaults((req) => {
      if (req.pathname === '/admin/api/libraries/lib-chain-1/metadata-sources' && req.method === 'PUT') {
        return { chainState: { needsRematch } };
      }
      return undefined;
    }),
  });
  t.after(() => h.dispose());

  const lib = { id: 'lib-chain-1', name: '主力漫画库' };
  const candidates = [
    { id: 'bangumi', name: '内置 Bangumi 源', kind: 'bangumi_archive', ready: true, enabled: true },
    { id: 'ext-gal', name: '社区离线图库', kind: 'offline_sqlite', ready: true, enabled: true },
    { id: 'ext-v2', name: '开放规范 v2 源', kind: 'offline_sqlite', ready: false, enabled: false },
  ];

  h.MA.admin.openLibraryChainModal(lib, candidates, ['bangumi', 'ext-gal'], () => { savedCallbackCount += 1; });
  await h.settle();

  // Verify initial ordering & boundary disabled states
  assert.equal(h.assertNodePresent('button[data-mchain-move="bangumi"][data-dir="-1"]').disabled, true);
  assert.equal(h.assertNodePresent('button[data-mchain-move="bangumi"][data-dir="1"]').disabled, false);
  assert.equal(h.assertNodePresent('button[data-mchain-move="ext-gal"][data-dir="-1"]').disabled, false);
  assert.equal(h.assertNodePresent('button[data-mchain-move="ext-gal"][data-dir="1"]').disabled, true);
  h.assertNodeAbsent('button[data-mchain-move="ext-v2"]');
  assert.match(h.assertNodePresent('#mchain-picker').textContent, /未就绪/);
  assert.match(h.assertNodePresent('#mchain-picker').textContent, /已停用（不生效）/);

  // Check ext-v2, move it up twice to #1, and uncheck bangumi -> final order ['ext-v2', 'ext-gal']
  await h.change('input[data-mchain-id="ext-v2"]', true);
  await h.click('button[data-mchain-move="ext-v2"][data-dir="-1"]');
  await h.click('button[data-mchain-move="ext-v2"][data-dir="-1"]');
  await h.change('input[data-mchain-id="bangumi"]', false);

  await h.click('#mchain-save');
  const putReq = h.requests.find((r) => r.pathname === '/admin/api/libraries/lib-chain-1/metadata-sources' && r.method === 'PUT');
  assert.ok(putReq, 'expected PUT /admin/api/libraries/lib-chain-1/metadata-sources');
  assert.deepEqual(putReq.body, { sourceIds: ['ext-v2', 'ext-gal'] });
  assert.equal(savedCallbackCount, 1);
  h.assertNodeAbsent('#modal-backdrop');
  assert.ok(h.toastHistory.some((x) => x.text.includes('全量重匹配')));

  // Saving empty chain restores default Bangumi without needsRematch toast
  needsRematch = false;
  h.clearLogs();
  h.MA.admin.openLibraryChainModal(lib, candidates, ['ext-gal'], () => { savedCallbackCount += 1; });
  await h.settle();
  await h.change('input[data-mchain-id="ext-gal"]', false);
  await h.click('#mchain-save');

  const putEmpty = h.requests.find((r) => r.pathname === '/admin/api/libraries/lib-chain-1/metadata-sources' && r.method === 'PUT');
  assert.ok(putEmpty);
  assert.deepEqual(putEmpty.body, { sourceIds: [] });
  assert.equal(savedCallbackCount, 2);
  assert.ok(h.toastHistory.some((x) => x.text === '顺延链已保存'));
});

// ---------------------------------------------------------------------------
// 3. Retained Records Vault Card & Detail Restore Banner
// ---------------------------------------------------------------------------

test('admin RetainedRecords card supports search, reset, pagination, single restore, batch restore matched, single delete, and clear all', async (t) => {
  let retainedData = {
    total: 45,
    page: 0,
    size: 20,
    matchedCount: 2,
    items: [
      {
        id: 'rec-1',
        recordKind: 'series',
        origName: '海贼王典藏版',
        origLibraryName: '本地主库',
        hasProgress: true,
        progressUserCount: 2,
        hasManualMeta: true,
        hasCustomCover: true,
        collectionCount: 1,
        readListCount: 2,
        matchedSeriesId: 's-new-1',
        matchedLibraryName: '新书库',
        matchedTarget: { seriesId: 's-new-1', name: '海贼王', libraryName: '新书库' },
        deletedAt: '2026-12-20T10:00:00Z',
      },
      {
        id: 'rec-2',
        recordKind: 'book',
        origName: '孤儿单卷',
        origFileName: 'orphan-v1.cbz',
        origLibraryName: '旧库',
        hasProgress: true,
        progressUserCount: 1,
        deletedAt: '2026-12-21T10:00:00Z',
      },
    ],
  };

  const h = await bootSpaHarness({
    url: '/admin?tab=settings',
    onApi: withDefaults((req) => {
      if (req.pathname === '/admin/api/retained-records' && req.method === 'GET') {
        const q = req.searchParams.get('q') || '';
        const page = Number(req.searchParams.get('page') || 0);
        const filtered = q
          ? retainedData.items.filter((it) => (it.origName || '').includes(q))
          : retainedData.items;
        return {
          ...retainedData,
          page,
          total: q ? filtered.length : retainedData.total,
          items: filtered,
        };
      }
      if (req.pathname === '/admin/api/retained-records/rec-1/restore' && req.method === 'POST') {
        return { ok: true };
      }
      if (req.pathname === '/admin/api/retained-records/restore-matched' && req.method === 'POST') {
        return { restoredCount: 2 };
      }
      if (req.pathname === '/admin/api/retained-records/rec-2' && req.method === 'DELETE') {
        return { ok: true };
      }
      if (req.pathname === '/admin/api/retained-records' && req.method === 'DELETE') {
        retainedData = { total: 0, page: 0, size: 20, matchedCount: 0, items: [] };
        return { ok: true };
      }
      return undefined;
    }),
  });
  t.after(() => h.dispose());

  const card = h.assertNodePresent('#admin-retained-records-card');
  assert.match(card.textContent, /共 45 条/);
  assert.match(card.textContent, /可恢复 2 条/);
  assert.match(card.textContent, /阅读进度 2 账号/);
  assert.match(card.textContent, /手工元数据/);
  assert.match(card.textContent, /自定义封面/);
  assert.match(card.textContent, /收藏夹 1/);
  assert.match(card.textContent, /阅读列表 2/);
  assert.equal(h.assertNodePresent('button[data-retained-restore="rec-1"]').disabled, false);
  assert.equal(h.assertNodePresent('button[data-retained-restore="rec-2"]').disabled, true, 'unmatched record restore button must be disabled');

  // Pagination: prev disabled on page 0, next requests page=1
  assert.equal(h.assertNodePresent('#retained-page-prev').disabled, true);
  await h.click('#retained-page-next');
  const page1Req = h.requests.filter((r) => r.pathname === '/admin/api/retained-records' && r.method === 'GET').at(-1);
  assert.equal(page1Req.searchParams.get('page'), '1');
  assert.equal(page1Req.searchParams.get('size'), '20');

  // Search & reset
  await h.input('#retained-search-input', '海贼');
  await h.submit('#retained-search-form');
  const searchReq = h.requests.filter((r) => r.pathname === '/admin/api/retained-records' && r.method === 'GET').at(-1);
  assert.equal(searchReq.searchParams.get('q'), '海贼');
  assert.equal(searchReq.searchParams.get('page'), '0');
  h.assertNodePresent('#retained-search-clear');
  await h.click('#retained-search-clear');
  const resetReq = h.requests.filter((r) => r.pathname === '/admin/api/retained-records' && r.method === 'GET').at(-1);
  assert.equal(resetReq.searchParams.get('q'), null);

  // Single restore bumps cover version and posts to /restore
  const coverVerBefore = h.MA.state.coverVer;
  await h.click('button[data-retained-restore="rec-1"]');
  assert.ok(h.requests.some((r) => r.pathname === '/admin/api/retained-records/rec-1/restore' && r.method === 'POST'));
  assert.ok(h.MA.state.coverVer > coverVerBefore);
  assert.ok(h.toastHistory.some((x) => x.text === '历史记录已恢复'));

  // Batch restore all matched (requires confirm)
  await h.click('#retained-restore-all-matched');
  await confirmDialog(h);
  assert.ok(h.requests.some((r) => r.pathname === '/admin/api/retained-records/restore-matched' && r.method === 'POST'));
  assert.ok(h.toastHistory.some((x) => x.text.includes('已恢复 2 条历史记录')));

  // Single delete (requires confirm)
  await h.click('button[data-retained-del="rec-2"]');
  await confirmDialog(h);
  assert.ok(h.requests.some((r) => r.pathname === '/admin/api/retained-records/rec-2' && r.method === 'DELETE'));
  assert.ok(h.toastHistory.some((x) => x.text === '已彻底删除该条历史记录'));

  // Clear all (requires confirm)
  await h.click('#retained-clear-all');
  await confirmDialog(h);
  assert.ok(h.requests.some((r) => r.pathname === '/admin/api/retained-records' && r.method === 'DELETE'));
  assert.match(h.assertNodePresent('#admin-retained-records-card').textContent, /暂无已移除的用户历史记录/);
});

test('detail retained-records banner isolates admin full restore from non-admin self-progress restore', async (t) => {
  // 1. Admin on /series/s-ret-1
  {
    let adminRestored = false;
    const detail = makeSeriesDetail('s-ret-1');
    const h = await bootSpaHarness({
      url: '/series/s-ret-1',
      onApi: withDefaults((req) => {
        if (req.pathname === '/admin/api/series/s-ret-1/detail') return detail;
        if (req.pathname === '/api/v1/series/s-ret-1/retained-matches') {
          if (adminRestored) {
            return { isAdmin: true, canRestore: false, records: [] };
          }
          return {
            isAdmin: true,
            canRestore: true,
            hasManualMeta: true,
            hasCustomCover: true,
            progressUserCount: 2,
            collectionCount: 1,
            readListCount: 1,
            records: [{ id: 'r1' }, { id: 'r2' }],
          };
        }
        if (req.pathname === '/api/v1/series/s-ret-1/retained-restore' && req.method === 'POST') {
          adminRestored = true;
          return { restoredCount: 2 };
        }
        return undefined;
      }),
    });
    t.after(() => h.dispose());

    const banner = h.assertNodePresent('#series-retained-banner .retained-restore-banner');
    assert.match(banner.textContent, /手工元数据/);
    assert.match(banner.textContent, /自定义封面/);
    assert.match(banner.textContent, /2 个账号阅读进度/);
    assert.equal(h.assertNodePresent('#detail-retained-restore-btn').textContent.trim(), '恢复数据记录');

    const coverVerBefore = h.MA.state.coverVer;
    await h.click('#detail-retained-restore-btn');
    const restoreReq = h.requests.find((r) => r.pathname === '/api/v1/series/s-ret-1/retained-restore' && r.method === 'POST');
    assert.ok(restoreReq);
    assert.equal(restoreReq.getHeader('X-FK115-User-Id'), 'u-admin');
    assert.ok(h.MA.state.coverVer > coverVerBefore);
    h.assertNodeAbsent('#series-retained-banner .retained-restore-banner');
    assert.ok(h.toastHistory.some((x) => x.text.includes('已恢复 2 条历史数据记录')));
  }

  // 2. Non-admin on /book/b-ret-1 only sees own reading progress restore
  {
    let selfRestored = false;
    const detail = makeBookDetail('b-ret-1', 's-ret-1');
    const h = await bootSpaHarness({
      url: '/book/b-ret-1',
      auth: { isAdmin: false, role: 'user', userId: 'u-sub', username: 'reader' },
      onApi: withDefaults((req) => {
        if (req.pathname === '/admin/api/books/b-ret-1/detail') return detail;
        if (req.pathname === '/api/v1/books/b-ret-1/retained-matches') {
          if (selfRestored) {
            return { isAdmin: false, canRestore: false, canRestoreOwnProgress: false, records: [] };
          }
          return {
            isAdmin: false,
            canRestore: false,
            canRestoreOwnProgress: true,
            records: [{ id: 'r-self', targetBookName: 'Vol 1', page: 12, completed: false }],
          };
        }
        if (req.pathname === '/api/v1/books/b-ret-1/retained-restore' && req.method === 'POST') {
          selfRestored = true;
          return { restoredCount: 1 };
        }
        return undefined;
      }),
    });
    t.after(() => h.dispose());

    const banner = h.assertNodePresent('#book-retained-banner .retained-restore-banner');
    assert.match(banner.textContent, /Vol 1（第 12 页）/);
    assert.equal(h.assertNodePresent('#detail-retained-restore-btn').textContent.trim(), '恢复我的阅读进度');

    const coverVerBefore = h.MA.state.coverVer;
    await h.click('#detail-retained-restore-btn');
    const restoreReq = h.requests.find((r) => r.pathname === '/api/v1/books/b-ret-1/retained-restore' && r.method === 'POST');
    assert.ok(restoreReq);
    assert.equal(restoreReq.getHeader('X-FK115-User-Id'), 'u-sub');
    assert.equal(h.MA.state.coverVer, coverVerBefore, 'non-admin self-progress restore must not bump cover version');
    h.assertNodeAbsent('#book-retained-banner .retained-restore-banner');
    assert.ok(h.toastHistory.some((x) => x.text === '已恢复您的历史阅读进度'));
  }
});

// ---------------------------------------------------------------------------
// 4. Metadata Data Tools: Library SQLite Export, Duplicates Log, ComicInfo ZIP & Mapping Preview
// ---------------------------------------------------------------------------

test('metadata import/export tools exclude virtual libraries, convert/export sqlite source, run HEAD-preflight native downloads, and preview/download desensitized mappings', async (t) => {
  const libs = [
    { id: 'lib-local', name: '本地书库', providerType: 'local', enabled: true },
    { id: 'lib-115', name: '115 书库', providerType: '115', enabled: true },
    { id: 'lib-union', name: '虚拟联合库', providerType: 'union', enabled: true },
    { id: 'lib-remote', name: '远端挂载库', providerType: 'remote_ma', enabled: true },
  ];
  let dupHeadBusy = true;

  const h = await bootSpaHarness({
    url: '/admin?tab=bangumi',
    onApi: withDefaults((req) => {
      if (req.pathname === '/admin/api/libraries') return libs;
      if (req.pathname === '/admin/api/metadata/convert-library-source' && req.method === 'POST') {
        return { sourceName: req.body.sourceName || '书库源', seriesCount: 42, coverCount: 80, progressCount: 15, pinnedToTop: req.body.pinToTop };
      }
      if (req.pathname === '/admin/api/metadata/export-library-source' && req.method === 'POST') {
        return mockResponse(
          200,
          new MockBlob(['SQLite format 3'], { type: 'application/octet-stream' }),
          { 'Content-Disposition': 'attachment; filename="custom-lib-export.sqlite"' },
        );
      }
      if (req.pathname === '/admin/api/metadata/export-duplicates-log' && req.method === 'HEAD') {
        if (dupHeadBusy) return mockResponse(429, null);
        return mockResponse(200, null, { 'Content-Disposition': 'attachment; filename="dup-report.txt"' });
      }
      if (req.pathname === '/admin/api/metadata/export-comicinfo-zip' && req.method === 'HEAD') {
        return mockResponse(200, null, { 'Content-Disposition': 'attachment; filename="comicinfo-batch.zip"' });
      }
      if (req.pathname === '/admin/api/metadata/mappings/export' && req.method === 'POST') {
        return {
          count: 2,
          excludedNsfw: 1,
          skippedPrivacy: 0,
          sample: [
            { key: 'title-a', rawKey: 'Title A', author: '作者甲', targetSource: 'bangumi', targetId: '1001', origin: 'manual', isNsfw: false },
          ],
          ndjson: '{"key":"title-a","targetSource":"bangumi","targetId":"1001"}\n',
        };
      }
      return undefined;
    }),
  });
  t.after(() => h.dispose());

  const dlSpy = captureAnchorDownloads(h);
  t.after(() => dlSpy.stop());

  // 1. Virtual libraries (union & remote_ma) must be excluded from physical export cards
  for (const pfx of ['libexp', 'dup', 'ci']) {
    const checkboxes = h.document.querySelectorAll(`input[data-extmeta-${pfx}-lib]`);
    assert.deepEqual(checkboxes.map((c) => c.value), ['lib-local', 'lib-115'], `${pfx} must only list physical libraries`);
  }

  // 2. Convert physical library to local offline source
  await h.change('input[data-extmeta-libexp-lib="lib-local"]', true);
  assert.equal(h.assertNodePresent('#extmeta-libexp-all-libs').checked, false);
  await h.change('#extmeta-libexp-cover-mode', 'series_only');
  await h.change('#extmeta-libexp-progress', true);
  await h.change('#extmeta-libexp-pin', false);
  await h.input('#extmeta-libexp-name', '自用迁移源');
  await h.click('#extmeta-libexp-convert-btn');

  const convReq = h.requests.find((r) => r.pathname === '/admin/api/metadata/convert-library-source' && r.method === 'POST');
  assert.ok(convReq);
  assert.deepEqual(convReq.body, {
    libraryIds: ['lib-local'],
    coverMode: 'series_only',
    includeReadingProgress: true,
    pinToTop: false,
    sourceName: '自用迁移源',
  });
  assert.ok(h.toastHistory.some((x) => x.text.includes('自用迁移源') && x.text.includes('42')));

  // 3. Export library SQLite blob download + ObjectURL revocation via virtual clock
  await h.click('#extmeta-libexp-download-btn');
  const expSqliteReq = h.requests.find((r) => r.pathname === '/admin/api/metadata/export-library-source' && r.method === 'POST');
  assert.ok(expSqliteReq);
  assert.equal(expSqliteReq.getHeader('X-FK115-User-Id'), 'u-admin');
  assert.equal(dlSpy.downloads.at(-1).download, 'custom-lib-export.sqlite');
  assert.match(dlSpy.downloads.at(-1).href, /^blob:/);
  const blobUrl = dlSpy.downloads.at(-1).href;
  await h.advanceTime(1600);
  assert.ok(h.revokedObjectUrls.includes(blobUrl), 'temporary export blob URL must be revoked after delay');

  // 4. Duplicates log HEAD preflight: 429 rate-limit error, then 200 native download
  await h.click('#extmeta-dup-export-btn');
  assert.equal(h.toastHistory.at(-1).kind, 'error');
  assert.match(h.toastHistory.at(-1).text, /已有元数据导出任务正在进行/);

  dupHeadBusy = false;
  await h.click('#extmeta-dup-export-btn');
  const dupHead = h.requests.filter((r) => r.pathname === '/admin/api/metadata/export-duplicates-log' && r.method === 'HEAD').at(-1);
  assert.ok(dupHead);
  assert.equal(dupHead.getHeader('X-FK115-UI'), '1');
  assert.equal(dupHead.getHeader('X-FK115-User-Id'), 'u-admin');
  assert.equal(dlSpy.downloads.at(-1).download, 'dup-report.txt');
  assert.equal(dlSpy.downloads.at(-1).href, '/admin/api/metadata/export-duplicates-log');

  // 5. ComicInfo.xml batch export with scope=all_scraped & filtered libraryIds
  await h.change('#extmeta-ci-scope-all', true);
  await h.change('input[data-extmeta-ci-lib="lib-115"]', true);
  await h.click('#extmeta-ci-export-btn');
  const ciHead = h.requests.find((r) => r.pathname === '/admin/api/metadata/export-comicinfo-zip' && r.method === 'HEAD');
  assert.ok(ciHead);
  assert.equal(ciHead.searchParams.get('scope'), 'all_scraped');
  assert.deepEqual(ciHead.searchParams.getAll('libraryIds'), ['lib-115']);
  assert.equal(dlSpy.downloads.at(-1).download, 'comicinfo-batch.zip');
  assert.equal(dlSpy.downloads.at(-1).href, '/admin/api/metadata/export-comicinfo-zip?scope=all_scraped&libraryIds=lib-115');

  // 6. Community desensitized mapping export: blocks empty origins, previews & downloads .ndjson
  await h.change('input[data-extmeta-export-origin="manual"]', false);
  await h.change('input[data-extmeta-export-origin="agent"]', false);
  await h.click('#extmeta-export-preview-btn');
  assert.equal(h.toastHistory.at(-1).kind, 'error');
  assert.match(h.toastHistory.at(-1).text, /请至少勾选一种绑定来源/);
  assert.equal(h.requests.some((r) => r.pathname === '/admin/api/metadata/mappings/export'), false);

  await h.change('input[data-extmeta-export-origin="manual"]', true);
  await h.change('input[data-extmeta-export-origin="agent"]', true);
  await h.change('#extmeta-export-include-nsfw', true);
  await h.click('#extmeta-export-preview-btn');

  const mapReq = h.requests.find((r) => r.pathname === '/admin/api/metadata/mappings/export' && r.method === 'POST');
  assert.ok(mapReq);
  assert.deepEqual(mapReq.body, {
    libraryIds: [],
    origins: ['manual', 'agent'],
    includeNsfw: true,
    preview: true,
  });
  const modalBody = h.assertNodePresent('#modal-body');
  assert.match(modalBody.textContent, /可导出脱敏条数：2/);
  assert.match(modalBody.textContent, /已排除 NSFW：1/);
  assert.match(modalBody.textContent, /title-a/);

  await h.click('#extmeta-export-download-btn');
  assert.equal(dlSpy.downloads.at(-1).download, 'mangaalpha-mappings.ndjson');
  const ndjsonBlobUrl = dlSpy.downloads.at(-1).href;
  assert.match(ndjsonBlobUrl, /^blob:/);
  await h.advanceTime(1600);
  assert.ok(h.revokedObjectUrls.includes(ndjsonBlobUrl));
});
