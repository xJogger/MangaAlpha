'use strict';

const assert = require('node:assert/strict');
const test = require('node:test');
const {
  bootSpaHarness,
  mockResponse,
  createDeferred,
} = require('./lib/spa-test-harness.cjs');

function createAccountKoboApi(handlers = {}) {
  return (req) => {
    if (typeof handlers.custom === 'function') {
      const customRes = handlers.custom(req);
      if (customRes !== undefined) return customRes;
    }
    const { pathname, method } = req;
    if (pathname === '/admin/api/me' && method === 'GET') {
      return {
        user: { id: 'u-admin', username: 'admin', allowNsfw: true, showNsfw: true },
        isAdmin: true,
        visibleLibraries: [],
        authorizedLibraries: [],
        hiddenLibraryIds: [],
        preferences: {},
        clients: {},
      };
    }
    if (pathname === '/admin/api/auth/api-keys' && method === 'GET') return [];
    if (pathname === '/admin/api/bangumi/tracker' && method === 'GET') return null;
    if (pathname === '/admin/api/me/devices/register' && method === 'POST') return {};
    if (pathname === '/admin/api/me/devices' && method === 'GET') return { devices: [] };
    if (pathname === '/admin/api/me/client-connections' && method === 'GET') return { connections: [] };
    if (pathname === '/admin/api/auth/sessions' && method === 'GET') return [];
    return undefined;
  };
}

test('F6 UI: device card hides dismissed status when count is 0, escapes names, lists dismissed books, and restores single item or all', async (t) => {
  const baseDevices = [
    { id: 'dev-clean', name: 'Clean Kobo', tokenPreview: 'aaa111', dismissedCount: 0 },
    { id: 'dev-dirty', name: 'Dirty <Kobo>', tokenPreview: 'bbb222', dismissedCount: 2 },
  ];
  let dismissedItems = [
    { itemType: 'comic', itemId: 'b1', title: 'Vol 1 <script>', seriesTitle: 'Series <b>A</b>', dismissedAt: 1700000000 },
    { itemType: 'upload', itemId: 'u1', title: 'Sidecar Novel', seriesTitle: '', dismissedAt: 1700000100 },
  ];

  const h = await bootSpaHarness({
    url: '/account',
    onApi: createAccountKoboApi({
      custom: (req) => {
        if (req.pathname === '/admin/api/me/kobo/devices' && req.method === 'GET') {
          return {
            devices: baseDevices.map((d) => ({
              ...d,
              dismissedCount: d.id === 'dev-dirty' ? dismissedItems.length : 0,
            })),
            models: [],
            koboBaseUrl: 'http://kobo.example.test',
          };
        }
        if (req.pathname === '/admin/api/me/kobo/devices/dev-dirty/dismissed' && req.method === 'GET') {
          return { items: dismissedItems.slice() };
        }
        if (req.pathname === '/admin/api/me/kobo/devices/dev-dirty/dismissed/restore' && req.method === 'POST') {
          if (req.body && req.body.all) {
            const n = dismissedItems.length;
            dismissedItems = [];
            return { restoredCount: n };
          }
          const target = req.body.items[0];
          dismissedItems = dismissedItems.filter(
            (it) => !(it.itemType === target.itemType && it.itemId === target.itemId),
          );
          return { restoredCount: 1 };
        }
        return undefined;
      },
    }),
  });
  t.after(() => h.dispose());

  // 1. Clean device must NOT show dismissed status bar; dirty device MUST show count, button, and escaped name.
  const koboList = h.assertNodePresent('[data-kobo-devices]');
  h.assertNodePresent('[data-kobo-device="dev-clean"]');
  h.assertNodeAbsent('[data-kobo-device="dev-clean"] [data-kobo-dismissed-bar]');
  const dirtyRow = h.assertNodePresent('[data-kobo-device="dev-dirty"]');
  assert.equal(koboList.querySelectorAll('[data-kobo-dismissed-bar]').length, 1);
  assert.match(dirtyRow.textContent, /已在设备端移除 2 本/);
  const viewBtn = h.assertNodePresent('[data-kobo-device="dev-dirty"] [data-kobo-dismissed-view]');
  assert.equal(viewBtn.textContent.trim(), '查看 / 恢复');
  assert.match(dirtyRow.innerHTML, /Dirty &lt;Kobo&gt;/);
  assert.equal(dirtyRow.innerHTML.includes('Dirty <Kobo>'), false);

  // 2. Click "查看 / 恢复" -> opens modal, loads dismissed list, escapes HTML in title & seriesTitle.
  h.clearLogs();
  await h.click(viewBtn);

  h.assertNodePresent('#modal-backdrop');
  const modalTitle = h.assertNodePresent('.modal-head h3').textContent;
  assert.match(modalTitle, /Dirty <Kobo> · 已在设备端移除/);
  const restoreAllBtn = h.assertNodePresent('#kobo-dismissed-restore-all');
  assert.equal(restoreAllBtn.hidden, false, 'restore-all button must be visible when dismissed items exist');

  const listEl = h.assertNodePresent('#kobo-dismissed-list');
  assert.equal(listEl.querySelectorAll('[data-kobo-dismissed-row]').length, 2);
  assert.match(listEl.innerHTML, /Vol 1 &lt;script&gt;/);
  assert.match(listEl.innerHTML, /Series &lt;b&gt;A&lt;\/b&gt;/);
  assert.equal(listEl.innerHTML.includes('<script>'), false, 'title must be HTML-escaped');
  h.assertNodeAbsent('#kobo-dismissed-list script');
  h.assertNodeAbsent('#kobo-dismissed-list b');
  assert.match(listEl.textContent, /Sidecar Novel/);
  assert.match(listEl.textContent, /已上传书籍/);
  assert.match(listEl.textContent, /移除于 /);
  const expectedFmt = h.MA.core.fmtTime(1700000000 * 1000);
  assert.ok(listEl.textContent.includes(`移除于 ${expectedFmt}`), `expected formatted dismissal timestamp 移除于 ${expectedFmt}`);

  // 3. Click single-item restore -> sends item payload, shows toast, refreshes device count & modal list.
  const firstRestoreBtn = h.assertNodePresent('#kobo-dismissed-list [data-kobo-restore-type="comic"][data-kobo-restore-id="b1"]');
  await h.click(firstRestoreBtn);

  const singleRestoreReq = h.requests.find(
    (r) => r.pathname === '/admin/api/me/kobo/devices/dev-dirty/dismissed/restore' && r.method === 'POST',
  );
  assert.ok(singleRestoreReq, 'single restore must POST /admin/api/me/kobo/devices/dev-dirty/dismissed/restore');
  assert.deepEqual(singleRestoreReq.body, {
    items: [{ itemType: 'comic', itemId: 'b1' }],
  });
  assert.equal(h.toastHistory.at(-1).text, '已恢复，Kobo 下次同步时将重新推送');
  assert.match(h.assertNodePresent('[data-kobo-device="dev-dirty"]').textContent, /已在设备端移除 1 本/);
  const remainingBtns = h.document.querySelectorAll('#kobo-dismissed-list [data-kobo-restore-id]');
  assert.equal(remainingBtns.length, 1);
  assert.equal(remainingBtns[0].dataset.koboRestoreId, 'u1');

  // 4. Click "全部恢复" -> sends { all: true }, shows toast, closes modal, clears dismissed bar.
  await h.click('#kobo-dismissed-restore-all');
  const restoreReqs = h.requests.filter(
    (r) => r.pathname === '/admin/api/me/kobo/devices/dev-dirty/dismissed/restore' && r.method === 'POST',
  );
  assert.equal(restoreReqs.length, 2);
  assert.deepEqual(restoreReqs[1].body, { all: true });
  assert.equal(h.toastHistory.at(-1).text, '已恢复，Kobo 下次同步时将重新推送');
  h.assertNodeAbsent('#modal-backdrop', 'restore-all must close modal');
  h.assertNodeAbsent('[data-kobo-dismissed-bar]', 'clearing all dismissed items must remove dismissed status bar');
});

test('F6 UI: dismissed modal handles empty list, GET/restore failures, close button, and stale close during in-flight load', async (t) => {
  let dismissedMode = 'empty';
  let restoreShouldFail = false;
  let dismissedDeferred = null;

  const h = await bootSpaHarness({
    url: '/account',
    onApi: createAccountKoboApi({
      custom: (req) => {
        if (req.pathname === '/admin/api/me/kobo/devices' && req.method === 'GET') {
          return {
            devices: [{ id: 'dev-1', name: 'Libra', tokenPreview: 'ccc333', dismissedCount: 1 }],
            models: [],
            koboBaseUrl: 'http://kobo.example.test',
          };
        }
        if (req.pathname === '/admin/api/me/kobo/devices/dev-1/dismissed' && req.method === 'GET') {
          if (dismissedMode === 'empty') return { items: [] };
          if (dismissedMode === 'error') return mockResponse(500, { message: 'dismissed list load failed' });
          if (dismissedMode === 'deferred') {
            dismissedDeferred = createDeferred();
            return dismissedDeferred.promise;
          }
          return {
            items: [{ itemType: 'comic', itemId: 'b9', title: 'Test Volume', seriesTitle: 'Test Series', dismissedAt: 1700000200 }],
          };
        }
        if (req.pathname === '/admin/api/me/kobo/devices/dev-1/dismissed/restore' && req.method === 'POST') {
          if (restoreShouldFail) return mockResponse(500, { message: 'restore endpoint failed' });
          return { restoredCount: 1 };
        }
        return undefined;
      },
    }),
    clearBootLogs: true,
  });
  t.after(() => h.dispose());

  // 1. Empty dismissed list hides #kobo-dismissed-restore-all and displays empty hint.
  await h.click('[data-kobo-device="dev-1"] [data-kobo-dismissed-view]');
  assert.equal(h.assertNodePresent('#kobo-dismissed-restore-all').hidden, true);
  assert.match(h.assertNodePresent('#kobo-dismissed-list').textContent, /当前没有在设备端移除的书籍/);
  await h.click('#kobo-dismissed-close');
  h.assertNodeAbsent('#modal-backdrop', 'close button must dismiss modal');

  // 2. GET /dismissed error renders inline warning and keeps restore-all hidden.
  dismissedMode = 'error';
  await h.click('[data-kobo-device="dev-1"] [data-kobo-dismissed-view]');
  assert.equal(h.assertNodePresent('#kobo-dismissed-restore-all').hidden, true);
  const warning = h.assertNodePresent('#kobo-dismissed-list .kobo-warning');
  assert.match(warning.textContent, /dismissed list load failed/);
  await h.click('#kobo-dismissed-close');

  // 3. Single-item restore failure and restore-all failure toast error and re-enable controls.
  dismissedMode = 'one';
  restoreShouldFail = true;
  await h.click('[data-kobo-device="dev-1"] [data-kobo-dismissed-view]');
  h.clearLogs();
  const singleBtn = h.assertNodePresent('#kobo-dismissed-list [data-kobo-restore-id="b9"]');
  await h.click(singleBtn);
  assert.equal(singleBtn.disabled, false, 'failed single restore must re-enable button');
  assert.ok(h.toastHistory.some((item) => item.kind === 'error' && /restore endpoint failed/.test(item.text)));

  h.clearLogs();
  const restoreAllBtn = h.assertNodePresent('#kobo-dismissed-restore-all');
  await h.click(restoreAllBtn);
  assert.equal(restoreAllBtn.disabled, false, 'failed restore-all must re-enable button');
  h.assertNodePresent('#modal-backdrop', 'failed restore-all must keep modal open');
  assert.ok(h.toastHistory.some((item) => item.kind === 'error' && /restore endpoint failed/.test(item.text)));
  await h.click('#kobo-dismissed-close');

  // 4. Closing modal while GET /dismissed is in-flight silently discards late failure without toasting.
  h.clearLogs();
  dismissedMode = 'deferred';
  await h.click('[data-kobo-device="dev-1"] [data-kobo-dismissed-view]', { settleAfter: false });
  await h.flushMicrotasks();
  assert.ok(dismissedDeferred, 'expected deferred GET /dismissed');
  await h.click('#kobo-dismissed-close');
  h.assertNodeAbsent('#modal-backdrop');
  dismissedDeferred.resolve(mockResponse(500, { message: 'late error after close' }));
  await h.settle();
  assert.equal(h.toastHistory.length, 0, 'late failure after modal close must be silently ignored');
});
