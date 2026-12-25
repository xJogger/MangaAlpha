'use strict';

const assert = require('node:assert/strict');
const { test } = require('node:test');
const vm = require('node:vm');
const { readAppJSSource } = require('./ui-bundle.cjs');

const appSource = readAppJSSource();

function makeMiniDOM() {
  const byId = new Map();
  function createEl(id = '', tag = 'div', attrs = {}) {
    return {
      id,
      tagName: tag.toUpperCase(),
      value: attrs.value || '',
      checked: Boolean(attrs.checked),
      disabled: Boolean(attrs.disabled),
      textContent: attrs.textContent || '',
      innerHTML: '',
      isConnected: true,
      style: {},
      files: [],
      attributes: new Map(Object.entries(attrs)),
      getAttribute(k) { return this.attributes.get(k) ?? null; },
      setAttribute(k, v) { this.attributes.set(k, String(v)); },
      querySelectorAll() { return []; },
    };
  }
  function parseIdsFromHTML(html) {
    byId.clear();
    const re = /<(button|div|input|select|label|details)([^>]*)>([^<]*)/gi;
    let m;
    while ((m = re.exec(String(html || ''))) !== null) {
      const tag = m[1];
      const attrStr = m[2] || '';
      const text = (m[3] || '').trim();
      const idMatch = attrStr.match(/\bid="([^"]+)"/i);
      if (!idMatch) continue;
      const disabled = /\bdisabled\b/i.test(attrStr);
      const checked = /\bchecked\b/i.test(attrStr);
      const valMatch = attrStr.match(/\bvalue="([^"]*)"/i);
      byId.set(idMatch[1], createEl(idMatch[1], tag, {
        disabled,
        checked,
        value: valMatch ? valMatch[1] : '',
        textContent: text,
      }));
    }
  }
  return {
    byId,
    parseIdsFromHTML,
    doc: {
      getElementById(id) { return byId.get(id) || null; },
      querySelectorAll() { return []; },
    },
  };
}

function loadEditExtSourceModal({ apiImpl } = {}) {
  const dom = makeMiniDOM();
  const toasts = [];
  let lastModal = null;
  const start = appSource.indexOf('  function extSourceKindMeta(');
  const end = appSource.indexOf('  function extReadPhysLibDraft(');
  assert.ok(start >= 0 && end > start, 'could not locate openEditExtSourceModal slice');
  const slice = appSource.slice(start, end);

  const ctx = vm.createContext({
    document: dom.doc,
    encodeURIComponent,
    Number,
    Boolean,
    String,
    Array,
    Object,
    FormData: class FormData { append() {} },
    esc: (v) => String(v ?? ''),
    fmtTime: (v) => String(v || ''),
    toast: (msg, type) => toasts.push({ msg: String(msg), type: type || 'info' }),
    api: apiImpl || (async () => ({})),
    startOfflineDownload: async () => true,
    closeModal: () => {},
    bindExtUploadPane: () => {},
    extUploadPaneHTML: () => '',
    extOnlineApiDetailsHTML: () => '',
    EXT_LOCAL_WAL_HINT: '',
    openModal(cfg) {
      lastModal = cfg;
      dom.parseIdsFromHTML((cfg.bodyHTML || '') + '\n' + (cfg.footHTML || ''));
      if (typeof cfg.onMount === 'function') cfg.onMount();
    },
  });
  vm.runInContext(`${slice}\nthis.openExtMetaSourceModal = openExtMetaSourceModal;`, ctx);
  return {
    openEditExtSourceModal: ctx.openExtMetaSourceModal,
    dom,
    toasts,
    getLastModal: () => lastModal,
  };
}

test('gallery edit modal renders #ems-refresh-authors, guards re-entrancy, and displays stats', async () => {
  const calls = [];
  let resolveAPI;
  const h = loadEditExtSourceModal({
    apiImpl: (url, opts) => {
      calls.push({ url, opts });
      return new Promise((resolve) => { resolveAPI = resolve; });
    },
  });

  const gallerySrc = {
    id: 'src-gal-1',
    kind: 'offline_sqlite',
    schemaType: 'gallery_v1',
    name: '社区离线图库',
    titleMode: 'zh_clean',
    tagDictSourceId: 'dict-1',
    tagDisplayMode: 'zh',
    ready: true,
    enabled: true,
  };
  const dicts = [{ id: 'dict-1', name: 'EH 中文标签词典', ready: true, entryCount: 12000 }];
  let savedCount = 0;

  h.openEditExtSourceModal(gallerySrc, dicts, () => { savedCount++; });

  const btn = h.dom.doc.getElementById('ems-refresh-authors');
  const status = h.dom.doc.getElementById('ems-refresh-authors-status');
  assert.ok(btn, 'gallery modal must render #ems-refresh-authors');
  assert.ok(status, 'gallery modal must render #ems-refresh-authors-status');
  assert.equal(btn.disabled, false);

  // Trigger first click and verify re-entrancy blocks a second concurrent click.
  const pending = btn.onclick();
  assert.equal(btn.disabled, true);
  assert.equal(calls.length, 1);
  assert.equal(calls[0].url, '/admin/api/metadata/sources/src-gal-1/refresh-authors');
  assert.equal(calls[0].opts.method, 'POST');

  await btn.onclick();
  assert.equal(calls.length, 1, 're-entrant click while running must be ignored');

  resolveAPI({
    scanned: 12,
    updated: 5,
    skippedBangumi: 3,
    skippedHigherMatch: 1,
    skippedLockedOrManual: 2,
    dryRun: false,
  });
  await pending;

  assert.equal(btn.disabled, false);
  assert.equal(savedCount, 1);
  assert.match(status.textContent, /已扫描 12 部：更新 5 部，跳过 Bangumi 3 部 \/ 更高优先级源 1 部 \/ 手动锁定 2 部/);
  assert.equal(h.toasts.length, 1);
  assert.match(h.toasts[0].msg, /跳过 Bangumi 3 部/);
});

test('non-gallery source modal hides #ems-refresh-authors and unready gallery disables button', () => {
  const h = loadEditExtSourceModal();

  h.openEditExtSourceModal({
    id: 'src-komga-1',
    kind: 'offline_sqlite',
    schemaType: 'komga_sqlite_v1',
    name: 'Komga 源',
    ready: true,
    enabled: true,
  }, [], () => {});
  assert.equal(h.dom.doc.getElementById('ems-refresh-authors'), null, 'non-gallery source must not show #ems-refresh-authors');

  h.openEditExtSourceModal({
    id: 'src-gal-unready',
    kind: 'offline_sqlite',
    schemaType: 'gallery_v1',
    name: '未就绪图库',
    titleMode: 'zh_clean',
    ready: false,
    enabled: true,
  }, [], () => {});
  const unreadyBtn = h.dom.doc.getElementById('ems-refresh-authors');
  assert.ok(unreadyBtn);
  assert.equal(unreadyBtn.disabled, true, 'unready gallery source must disable #ems-refresh-authors');
});
