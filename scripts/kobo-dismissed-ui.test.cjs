'use strict';

const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const test = require('node:test');
const vm = require('node:vm');
const { readAppJSSource, checkAppJSBundle } = require('./ui-bundle.cjs');

const appSource = readAppJSSource();
const koboModulePath = path.join(__dirname, '../internal/httpserver/static/ui/src/50-account-collections-history-kobo.js');
const koboModuleSource = fs.readFileSync(koboModulePath, 'utf8');

function extractSlice(startMarker, endMarker) {
  const from = appSource.indexOf(startMarker);
  assert.ok(from >= 0, `missing start marker: ${startMarker}`);
  const to = appSource.indexOf(endMarker, from + startMarker.length);
  assert.ok(to > from, `missing end marker: ${endMarker}`);
  return appSource.slice(from, to);
}

function escHTML(val) {
  return String(val == null ? '' : val)
    .replace(/&/g, '&amp;')
    .replace(/</g, '&lt;')
    .replace(/>/g, '&gt;')
    .replace(/"/g, '&quot;')
    .replace(/'/g, '&#39;');
}

function makeFakeModalEnv() {
  let modalOpen = false;
  let lastModalTitle = '';
  const elements = new Map();
  let restoreButtons = [];

  const listEl = {
    id: 'kobo-dismissed-list',
    isConnected: true,
    _html: '',
    get innerHTML() { return this._html; },
    set innerHTML(val) {
      this._html = String(val || '');
      restoreButtons = [];
      const re = /data-kobo-restore-type="([^"]*)"\s+data-kobo-restore-id="([^"]*)"/g;
      let m;
      while ((m = re.exec(this._html)) !== null) {
        restoreButtons.push({
          disabled: false,
          dataset: { koboRestoreType: m[1], koboRestoreId: m[2] },
          onclick: null,
        });
      }
    },
    querySelectorAll(sel) {
      if (sel === '[data-kobo-restore-id]') return restoreButtons;
      return [];
    },
  };
  const closeBtn = { id: 'kobo-dismissed-close', onclick: null };
  const restoreAllBtn = { id: 'kobo-dismissed-restore-all', hidden: true, disabled: false, onclick: null };
  elements.set('kobo-dismissed-list', listEl);
  elements.set('kobo-dismissed-close', closeBtn);
  elements.set('kobo-dismissed-restore-all', restoreAllBtn);

  return {
    get modalOpen() { return modalOpen; },
    get lastModalTitle() { return lastModalTitle; },
    listEl,
    closeBtn,
    restoreAllBtn,
    getRestoreButtons: () => restoreButtons,
    document: {
      getElementById: (id) => elements.get(id) || null,
    },
    openModal({ title, onMount }) {
      modalOpen = true;
      lastModalTitle = title;
      listEl.isConnected = true;
      restoreAllBtn.hidden = true;
      restoreAllBtn.disabled = false;
      if (onMount) onMount(listEl);
    },
    closeModal() {
      modalOpen = false;
      listEl.isConnected = false;
    },
  };
}

test('F6 UI: device card hides dismissed status when count is 0 and renders status + view button when > 0', async () => {
  const devices = [
    { id: 'dev-clean', name: 'Clean Kobo', tokenPreview: 'aaa111', dismissedCount: 0 },
    { id: 'dev-dirty', name: 'Dirty <Kobo>', tokenPreview: 'bbb222', dismissedCount: 2 },
  ];
  let renderedHTML = '';
  const deviceRows = [];
  const deviceList = {
    get innerHTML() { return renderedHTML; },
    set innerHTML(val) {
      renderedHTML = String(val || '');
      deviceRows.length = 0;
      for (const d of devices) {
        const hasViewBtn = Number(d.dismissedCount) > 0;
        const viewBtn = hasViewBtn ? { onclick: null } : null;
        deviceRows.push({
          dataset: { koboDevice: d.id },
          querySelector: (sel) => (sel === '[data-kobo-dismissed-view]' ? viewBtn : null),
          viewBtn,
        });
      }
    },
    querySelector: () => null,
    querySelectorAll: (sel) => (sel === '[data-kobo-device]' ? deviceRows : []),
  };

  const modalEnv = makeFakeModalEnv();
  const toasts = [];
  const apiCalls = [];
  let dismissedItems = [
    { itemType: 'comic', itemId: 'b1', title: 'Vol 1 <script>', seriesTitle: 'Series <b>A</b>', dismissedAt: 1700000000 },
    { itemType: 'upload', itemId: 'u1', title: 'Sidecar Novel', seriesTitle: '', dismissedAt: 1700000100 },
  ];

  const sandbox = vm.createContext({
    koboDeviceAPI: '/admin/api/me/kobo/devices',
    document: modalEnv.document,
    openModal: modalEnv.openModal,
    closeModal: modalEnv.closeModal,
    esc: escHTML,
    fmtTime: (ms) => `T:${ms}`,
    toast: (msg, kind) => toasts.push({ msg, kind }),
    confirmModal: async () => true,
    copyTextSafeGlobal: async () => true,
    api: async (url, opts = {}) => {
      apiCalls.push({ url, method: opts.method || 'GET', body: opts.body });
      if (url === '/admin/api/me/kobo/devices') {
        return {
          devices: devices.map((d) => ({
            ...d,
            dismissedCount: d.id === 'dev-dirty' ? dismissedItems.length : 0,
          })),
          models: [],
          koboBaseUrl: 'http://kobo.example.test',
        };
      }
      if (url === '/admin/api/me/kobo/devices/dev-dirty/dismissed') {
        return { items: dismissedItems.slice() };
      }
      if (url === '/admin/api/me/kobo/devices/dev-dirty/dismissed/restore') {
        if (opts.body && opts.body.all) {
          const n = dismissedItems.length;
          dismissedItems = [];
          return { restoredCount: n };
        }
        const target = opts.body.items[0];
        dismissedItems = dismissedItems.filter(
          (it) => !(it.itemType === target.itemType && it.itemId === target.itemId)
        );
        return { restoredCount: 1 };
      }
      throw new Error(`unexpected api call: ${url}`);
    },
  });

  vm.runInContext(extractSlice('  function koboDeviceFormHTML(', '  function koboListControls('), sandbox);

  const panel = { querySelector: (sel) => (sel === '[data-kobo-devices]' ? deviceList : null) };
  await sandbox.renderKoboDevices(panel, () => true, () => {});

  // 1. Clean device must NOT show dismissed status bar; dirty device MUST show count & button.
  assert.equal((renderedHTML.match(/data-kobo-dismissed-bar/g) || []).length, 1);
  assert.match(renderedHTML, /已在设备端移除 2 本/);
  assert.match(renderedHTML, /查看 \/ 恢复/);
  assert.match(renderedHTML, /Dirty &lt;Kobo&gt;/);
  assert.equal(renderedHTML.includes('Dirty <Kobo>'), false);

  // 2. Click "查看 / 恢复" -> opens modal, loads dismissed list, escapes HTML in title & seriesTitle.
  const dirtyRow = deviceRows.find((r) => r.dataset.koboDevice === 'dev-dirty');
  assert.ok(dirtyRow && dirtyRow.viewBtn && typeof dirtyRow.viewBtn.onclick === 'function');
  dirtyRow.viewBtn.onclick();
  await new Promise((r) => setImmediate(r));

  assert.equal(modalEnv.modalOpen, true);
  assert.equal(modalEnv.restoreAllBtn.hidden, false);
  assert.match(modalEnv.listEl.innerHTML, /Vol 1 &lt;script&gt;/);
  assert.match(modalEnv.listEl.innerHTML, /Series &lt;b&gt;A&lt;\/b&gt;/);
  assert.equal(modalEnv.listEl.innerHTML.includes('<script>'), false);
  assert.match(modalEnv.listEl.innerHTML, /Sidecar Novel/);
  assert.match(modalEnv.listEl.innerHTML, /已上传书籍/);
  assert.match(modalEnv.listEl.innerHTML, /移除于 T:1700000000000/);

  // 3. Click single-item restore -> sends item payload, shows toast, refreshes device count & modal list.
  const btns = modalEnv.getRestoreButtons();
  assert.equal(btns.length, 2);
  await btns[0].onclick();

  const singleRestoreCall = apiCalls.find((c) => c.url.endsWith('/dismissed/restore'));
  assert.ok(singleRestoreCall);
  assert.equal(singleRestoreCall.method, 'POST');
  assert.deepEqual(JSON.parse(JSON.stringify(singleRestoreCall.body)), {
    items: [{ itemType: 'comic', itemId: 'b1' }],
  });
  assert.equal(toasts.at(-1).msg, '已恢复，Kobo 下次同步时将重新推送');
  assert.match(renderedHTML, /已在设备端移除 1 本/);
  assert.equal(modalEnv.getRestoreButtons().length, 1);

  // 4. Click "全部恢复" -> sends { all: true }, shows toast, closes modal, clears dismissed bar.
  await modalEnv.restoreAllBtn.onclick();
  const allRestoreCall = apiCalls.filter((c) => c.url.endsWith('/dismissed/restore')).at(-1);
  assert.deepEqual(JSON.parse(JSON.stringify(allRestoreCall.body)), { all: true });
  assert.equal(toasts.at(-1).msg, '已恢复，Kobo 下次同步时将重新推送');
  assert.equal(modalEnv.modalOpen, false);
  assert.equal(renderedHTML.includes('data-kobo-dismissed-bar'), false);
});

test('F6 UI: 50-account-collections-history-kobo.js respects Chromium 80+ syntax and module line limits', () => {
  assert.equal(/(\?\?=|\|\|=|&&=)/.test(koboModuleSource), false, 'must not use ES2021 logical assignment operators');
  assert.equal(/\b(Object\.hasOwn|Object\.groupBy|AbortSignal\.any)\b/.test(koboModuleSource), false);
  const report = checkAppJSBundle();
  const mod = report.modules.find((m) => m.name === '50-account-collections-history-kobo.js');
  assert.ok(mod, '50-account-collections-history-kobo.js must exist in bundle');
  assert.ok(mod.lines >= 1200 && mod.lines <= 3000, `expected 1200..3000 lines, got ${mod.lines}`);
});
