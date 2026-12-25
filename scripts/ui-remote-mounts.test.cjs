'use strict';

const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');
const { readAppJSSource } = require('./ui-bundle.cjs');

const ROOT = path.resolve(__dirname, '..');
const UI_SRC_DIR = path.join(ROOT, 'internal/httpserver/static/ui/src');
const SHARD_30 = path.join(UI_SRC_DIR, '30-admin-libraries-sources.js');
const SHARD_31 = path.join(UI_SRC_DIR, '31-admin-remote-mounts.js');

const appSource = readAppJSSource();

function extractSlice(startMarker, endMarker, source = appSource) {
  const start = source.indexOf(startMarker);
  if (start < 0) throw new Error(`missing start marker: ${startMarker}`);
  const end = endMarker ? source.indexOf(endMarker, start + startMarker.length) : source.length;
  if (end < 0) throw new Error(`missing end marker: ${endMarker}`);
  return source.slice(start, end);
}

function countLines(text) {
  const norm = text.replace(/\r\n/g, '\n');
  return norm.endsWith('\n') ? norm.slice(0, -1).split('\n').length : norm.split('\n').length;
}

function parseTagAttrs(raw) {
  const attrs = {};
  const attrRe = /([a-zA-Z_:][\w:.-]*)(?:\s*=\s*(?:"([^"]*)"|'([^']*)'|([^\s"'>/]+)))?/g;
  let m;
  while ((m = attrRe.exec(raw)) !== null) {
    const key = m[1].toLowerCase();
    attrs[key] = m[2] !== undefined ? m[2] : (m[3] !== undefined ? m[3] : (m[4] !== undefined ? m[4] : ''));
  }
  return attrs;
}

function createFakeDOM() {
  const registry = new Map();
  const allNodes = [];
  let autoId = 0;

  function makeElement(tag = 'div', attrs = {}) {
    let html = '';
    let childNodes = [];
    const attrMap = { ...attrs };
    const el = {
      tagName: tag.toUpperCase(),
      style: {},
      dataset: {},
      className: attrMap.class || '',
      disabled: Object.prototype.hasOwnProperty.call(attrMap, 'disabled'),
      checked: Object.prototype.hasOwnProperty.call(attrMap, 'checked'),
      hidden: Object.prototype.hasOwnProperty.call(attrMap, 'hidden'),
      open: Object.prototype.hasOwnProperty.call(attrMap, 'open'),
      value: attrMap.value !== undefined ? attrMap.value : '',
      name: attrMap.name || '',
      type: attrMap.type || '',
      placeholder: attrMap.placeholder || '',
      textContent: '',
      isConnected: true,
      _attrMap: attrMap,
      _instanceId: ++autoId,
      get innerHTML() { return html; },
      set innerHTML(val) {
        html = String(val || '');
        childNodes = [];
        const tagRe = /<(div|span|a|button|form|input|select|textarea|label|section|details|summary|h[1-4]|p|option|table|thead|tbody|tr|th|td|code)\b([^>]*)>/gi;
        let m;
        while ((m = tagRe.exec(html)) !== null) {
          const childAttrs = parseTagAttrs(m[2] || '');
          const child = makeElement(m[1], childAttrs);
          childNodes.push(child);
          if (childAttrs.id) registry.set(childAttrs.id, child);
        }
        // Populate default select value from first option (or selected option).
        for (let i = 0; i < childNodes.length; i += 1) {
          const node = childNodes[i];
          if (node.tagName === 'SELECT') {
            let firstOpt = null;
            let selectedOpt = null;
            for (let j = i + 1; j < childNodes.length; j += 1) {
              if (childNodes[j].tagName === 'SELECT') break;
              if (childNodes[j].tagName === 'OPTION') {
                if (firstOpt === null) firstOpt = childNodes[j].value;
                if (Object.prototype.hasOwnProperty.call(childNodes[j]._attrMap, 'selected')) {
                  selectedOpt = childNodes[j].value;
                }
              }
            }
            if (!node.value) {
              node.value = selectedOpt !== null ? selectedOpt : (firstOpt !== null ? firstOpt : '');
            }
          }
        }
      },
      get children() { return childNodes; },
      setAttribute(k, v) {
        const lk = String(k).toLowerCase();
        attrMap[lk] = String(v);
        if (lk === 'id') registry.set(String(v), el);
      },
      getAttribute(k) {
        const lk = String(k).toLowerCase();
        return Object.prototype.hasOwnProperty.call(attrMap, lk) ? attrMap[lk] : null;
      },
      hasAttribute(k) {
        return Object.prototype.hasOwnProperty.call(attrMap, String(k).toLowerCase());
      },
      removeAttribute(k) {
        const lk = String(k).toLowerCase();
        delete attrMap[lk];
        if (lk === 'disabled') el.disabled = false;
      },
      querySelectorAll(selector) {
        const pool = childNodes.length ? childNodes : allNodes;
        return pool.filter((n) => matchesSelector(n, selector));
      },
      querySelector(selector) {
        return this.querySelectorAll(selector)[0] || null;
      },
      contains() { return false; },
    };
    if (attrs.id) registry.set(attrs.id, el);
    allNodes.push(el);
    return el;
  }

  function matchesSelector(el, selector) {
    const s = String(selector || '').trim();
    if (!s) return false;
    if (s.startsWith('#')) return el.getAttribute('id') === s.slice(1);
    const checkedSuffix = s.endsWith(':checked');
    const base = checkedSuffix ? s.slice(0, -':checked'.length) : s;
    if (checkedSuffix && !el.checked) return false;
    const tagAttr = base.match(/^([a-zA-Z]+)?\[([^\]]+)\]$/);
    if (tagAttr) {
      const wantTag = tagAttr[1] ? tagAttr[1].toUpperCase() : '';
      if (wantTag && el.tagName !== wantTag) return false;
      const inner = tagAttr[2];
      const eq = inner.indexOf('=');
      if (eq < 0) return el.getAttribute(inner) !== null;
      const attrName = inner.slice(0, eq).trim();
      const attrVal = inner.slice(eq + 1).trim().replace(/^["']|["']$/g, '');
      return el.getAttribute(attrName) === attrVal;
    }
    return el.tagName === base.toUpperCase();
  }

  return {
    makeElement,
    document: {
      getElementById: (id) => registry.get(id) || null,
      querySelectorAll: (sel) => allNodes.filter((n) => matchesSelector(n, sel)),
      querySelector: (sel) => allNodes.find((n) => matchesSelector(n, sel)) || null,
    },
  };
}

test('30-admin-libraries-sources.js and 31-admin-remote-mounts.js enforce <=3000 line budget and zero ES2021 logical assignments', () => {
  const src30 = fs.readFileSync(SHARD_30, 'utf8');
  const src31 = fs.readFileSync(SHARD_31, 'utf8');
  const lines30 = countLines(src30);
  const lines31 = countLines(src31);
  assert.ok(lines30 <= 3000, `30-admin-libraries-sources.js has ${lines30} lines (> 3000)`);
  assert.ok(lines31 > 50 && lines31 <= 3000, `31-admin-remote-mounts.js has ${lines31} lines`);
  const logicalAssignRe = /\?\?=|\|\|=|&&=/;
  assert.equal(logicalAssignRe.test(src30), false, '30-admin-libraries-sources.js must not use ES2021 logical assignment');
  assert.equal(logicalAssignRe.test(src31), false, '31-admin-remote-mounts.js must not use ES2021 logical assignment');
});

test('create library modal hides and clears Crypt, Watch, and OneShot when switching to remote_ma / suwayomi', async () => {
  const dom = createFakeDOM();
  const body = dom.makeElement('div');
  const modalBox = dom.makeElement('div');
  const modalFoot = dom.makeElement('div');
  const requests = [];
  const toasts = [];
  let watchCancelled = 0;

  const coreProviders = extractSlice('  function isRemoteMountProvider(', '  async function ensureLibrariesLoaded(');
  const cryptSlice = extractSlice('  function renderLibraryCryptSectionHTML(', '  function openWebDAVModal(');
  const libsSlice = extractSlice('  // --- Admin Libraries Tab ---', '  async function browse115Drawer(');
  const remoteMountSrc = fs.readFileSync(SHARD_31, 'utf8');

  const ctx = vm.createContext({
    Object, Array, Map, Set, Number, String, Boolean, Promise, Error, JSON, encodeURIComponent, parseFloat,
    navigator: { userAgent: 'Mozilla/5.0' },
    CSS: { escape: (s) => String(s) },
    routeSeq: 1,
    activeActionMenu: null,
    WEEKDAY_NAMES: ['周日', '周一', '周二', '周三', '周四', '周五', '周六'],
    state: { auth: { authenticated: true, userId: 'admin', isAdmin: true }, libraries: [], routeSeq: 1 },
    document: dom.document,
    esc: (v) => String(v == null ? '' : v),
    fmtTime: () => '-',
    fmtBytes: () => '0 B',
    formatScheduleSummary: () => '',
    extNormalizeChain: () => [],
    renderActionMenu: () => '',
    actionMenuItem: () => '',
    closeActionMenu: () => {},
    toast: (msg, kind = 'ok') => toasts.push({ msg, kind }),
    confirmModal: async () => true,
    closeModal: () => {},
    navigate: () => {},
    renderLocalWatchFieldHTML: (prefix, checked) => `<input type="checkbox" id="${prefix}-watch-enabled" ${checked ? 'checked' : ''}>`,
    bindLocalWatchField: ({ prefix }) => ({
      trigger() {},
      cancel() { watchCancelled += 1; },
      flush: async () => {},
      read() { return Boolean(dom.document.getElementById(`${prefix}-watch-enabled`)?.checked); },
      setCryptBlocked() {},
    }),
    openModal: ({ bodyHTML, footHTML, onMount }) => {
      modalBox.innerHTML = bodyHTML || '';
      modalFoot.innerHTML = footHTML || '';
      if (onMount) onMount();
    },
    api: async (url, opts = {}) => {
      requests.push({ url, method: opts.method || 'GET', body: opts.body });
      if (url === '/admin/api/libraries' && !opts.method) return [];
      if (url === '/admin/api/webdav-accounts') return [];
      if (url === '/admin/api/gdrive-accounts') return [];
      if (url === '/admin/api/remote-accounts') {
        return [
          { id: 'rm_ma_1', name: 'Main MA', kind: 'mangaalpha', baseUrl: 'http://10.0.0.2:25600', authMode: 'api_key', hasSecret: true, ratePerSecond: 6 },
          { id: 'rm_sw_1', name: 'Home Suwayomi', kind: 'suwayomi', baseUrl: 'http://10.0.0.3:4567', authMode: 'none', hasSecret: false, ratePerSecond: 6 },
        ];
      }
      if (url === '/admin/api/schedules') return { timezone: 'UTC', schedules: {} };
      if (url === '/admin/api/metadata/overview') return {};
      if (url === '/admin/api/sweep-prefs') return { prefs: {} };
      if (url === '/admin/api/libraries' && opts.method === 'POST') return { id: 'lib-new', ...opts.body };
      return {};
    },
  });

  vm.runInContext(coreProviders + '\n' + cryptSlice + '\n' + libsSlice + '\n' + remoteMountSrc, ctx);
  await ctx.renderAdminLibraries(body);

  // Open create library modal
  dom.document.getElementById('lib-create-open-btn').onclick();
  const provSel = dom.document.getElementById('nl-provider');
  assert.ok(provSel, 'expected #nl-provider select');

  // Populate physical options first (local + crypt + watch + oneshot)
  provSel.value = 'local';
  provSel.onchange();
  dom.document.getElementById('nl-crypt-enabled').checked = true;
  dom.document.getElementById('nl-crypt-pw').value = 'my-secret';
  dom.document.getElementById('nl-crypt-pw2').value = 'my-salt';
  dom.document.getElementById('nl-watch-enabled').checked = true;
  dom.document.getElementById('nl-oneshot').checked = true;
  dom.document.getElementById('nl-oneshots-dir').value = '_oneshots';

  // Switch to remote_ma -> must hide AND clear Crypt, Watch, OneShot!
  provSel.value = 'remote_ma';
  provSel.onchange();

  assert.equal(dom.document.getElementById('nl-remote-mount-box').style.display, '');
  assert.equal(dom.document.getElementById('nl-crypt-wrap').style.display, 'none');
  assert.equal(dom.document.getElementById('nl-oneshot-wrap').style.display, 'none');
  assert.equal(dom.document.getElementById('nl-oneshots-dir-wrap').style.display, 'none');
  assert.equal(dom.document.getElementById('nl-crypt-enabled').checked, false);
  assert.equal(dom.document.getElementById('nl-crypt-pw').value, '');
  assert.equal(dom.document.getElementById('nl-crypt-pw2').value, '');
  assert.equal(dom.document.getElementById('nl-watch-enabled').checked, false);
  assert.equal(dom.document.getElementById('nl-oneshot').checked, false);
  assert.equal(dom.document.getElementById('nl-oneshots-dir').value, '');
  assert.ok(watchCancelled >= 1, 'switching away from local must cancel watch probe');
  assert.equal(dom.document.getElementById('nl-rm-account').value, 'rm_ma_1');

  // Submit remote_ma create -> payload includes remoteAccountId & remoteTargetId, no crypt/watch/oneShot!
  dom.document.getElementById('nl-name').value = 'Mounted Main';
  dom.document.getElementById('nl-rm-target').value = 'pub-lib-99';
  await dom.document.getElementById('nl-create-btn').onclick();

  const postReq = requests.find((r) => r.url === '/admin/api/libraries' && r.method === 'POST');
  assert.ok(postReq, 'expected POST /admin/api/libraries');
  assert.equal(postReq.body.providerType, 'remote_ma');
  assert.equal(postReq.body.remoteAccountId, 'rm_ma_1');
  assert.equal(postReq.body.remoteTargetId, 'pub-lib-99');
  assert.equal(postReq.body.oneShot, false);
  assert.equal(postReq.body.watchEnabled, false);
  assert.equal(Object.prototype.hasOwnProperty.call(postReq.body, 'crypt'), false);
  assert.equal(Object.prototype.hasOwnProperty.call(postReq.body, 'oneshotsDirectory'), false);

  // Switch to suwayomi -> switches account list to suwayomi & keeps crypt/watch/oneshot hidden.
  provSel.value = 'suwayomi';
  provSel.onchange();
  assert.equal(dom.document.getElementById('nl-rm-account').value, 'rm_sw_1');
  assert.equal(dom.document.getElementById('nl-crypt-wrap').style.display, 'none');

  // Switch back to local -> restores Crypt & OneShot sections.
  provSel.value = 'local';
  provSel.onchange();
  assert.equal(dom.document.getElementById('nl-remote-mount-box').style.display, 'none');
  assert.equal(dom.document.getElementById('nl-crypt-wrap').style.display, '');
  assert.equal(dom.document.getElementById('nl-oneshot-wrap').style.display, '');
});

test('openUserFormModal renders can_mount only for physical libraries, links access checkbox, and submits mountableLibraryIds', async () => {
  const dom = createFakeDOM();
  const modalBox = dom.makeElement('div');
  const requests = [];

  const coreProviders = extractSlice('  function isRemoteMountProvider(', '  async function ensureLibrariesLoaded(');
  const userModalSlice = extractSlice('  function openUserFormModal(', '  // --- Admin Official Feedback Center Card ---');

  const ctx = vm.createContext({
    Object, Array, Map, Set, Number, String, Boolean, Promise, Error, encodeURIComponent,
    document: dom.document,
    esc: (v) => String(v == null ? '' : v),
    toast: () => {},
    closeModal: () => {},
    openModal: ({ bodyHTML, onMount }) => {
      modalBox.innerHTML = bodyHTML || '';
      if (onMount) onMount();
    },
    api: async (url, opts = {}) => {
      requests.push({ url, method: opts.method || 'GET', body: opts.body });
      return {};
    },
  });

  vm.runInContext(coreProviders + '\n' + userModalSlice, ctx);

  const topLibs = [
    { id: 'lib-local', name: 'Local', providerType: 'local', enabled: true },
    { id: 'lib-115', name: 'Cloud 115', providerType: '115', enabled: true },
    { id: 'lib-union', name: 'Union', providerType: 'union', enabled: true },
    { id: 'lib-rma', name: 'Remote MA', providerType: 'remote_ma', enabled: true },
    { id: 'lib-sw', name: 'Suwayomi', providerType: 'suwayomi', enabled: true },
  ];

  // Open edit modal for restricted user with lib-local allowed & mountable
  ctx.openUserFormModal(
    { id: 'u1', username: 'alice', allLibraries: false, allowedLibraryIds: ['lib-local', 'lib-115'], mountableLibraryIds: ['lib-local'], allowNsfw: false },
    topLibs,
    () => {},
  );

  // Only physical libraries (lib-local, lib-115) should have usr-lib-mount checkboxes!
  const mountBoxes = dom.document.querySelectorAll('input[name="usr-lib-mount"]');
  assert.deepEqual(mountBoxes.map((b) => b.value), ['lib-local', 'lib-115']);
  assert.equal(mountBoxes[0].checked, true);
  assert.equal(mountBoxes[0].disabled, false);
  assert.equal(mountBoxes[1].checked, false);
  assert.equal(mountBoxes[1].disabled, false);

  // Unchecking access for lib-local disables & unchecks its mount checkbox; checking lib-115 mount selects it.
  const accessBoxes = dom.document.querySelectorAll('input[name="usr-lib-id"]');
  const localAccess = accessBoxes.find((b) => b.value === 'lib-local');
  localAccess.checked = false;
  localAccess.onchange();
  assert.equal(mountBoxes[0].disabled, true);
  assert.equal(mountBoxes[0].checked, false);

  mountBoxes[1].checked = true;
  await dom.document.getElementById('usr-form').onsubmit({ preventDefault() {} });

  assert.equal(requests.length, 1);
  assert.equal(requests[0].url, '/admin/api/users/u1');
  assert.equal(requests[0].method, 'PUT');
  assert.deepEqual(requests[0].body.allowedLibraryIds, ['lib-115']);
  assert.deepEqual(requests[0].body.mountableLibraryIds, ['lib-115']);
});

test('remote mount accounts card renders list, tests connection, and saves new account via modal', async () => {
  const dom = createFakeDOM();
  const body = dom.makeElement('div');
  const modalBox = dom.makeElement('div');
  const modalFoot = dom.makeElement('div');
  const requests = [];
  const toasts = [];
  let refreshed = 0;

  const remoteMountSrc = fs.readFileSync(SHARD_31, 'utf8');
  const ctx = vm.createContext({
    Object, Array, Map, Set, Number, String, Boolean, Promise, Error, JSON, encodeURIComponent, parseFloat,
    document: dom.document,
    esc: (v) => String(v == null ? '' : v),
    toast: (msg, kind = 'ok') => toasts.push({ msg, kind }),
    confirmModal: async () => true,
    closeModal: () => {},
    openModal: ({ bodyHTML, footHTML, onMount }) => {
      modalBox.innerHTML = bodyHTML || '';
      modalFoot.innerHTML = footHTML || '';
      if (onMount) onMount();
    },
    api: async (url, opts = {}) => {
      requests.push({ url, method: opts.method || 'GET', body: opts.body });
      if (url === '/admin/api/remote-accounts/test') {
        return { status: 'ok', kind: 'mangaalpha', instanceId: '11111111-2222-4333-8444-555555555555' };
      }
      return { id: 'rm_new' };
    },
  });

  vm.runInContext(remoteMountSrc, ctx);
  const accounts = [
    { id: 'rm_1', name: 'Main MA', kind: 'mangaalpha', baseUrl: 'http://10.0.0.2:25600', authMode: 'api_key', hasSecret: true, remoteInstanceId: 'aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee', ratePerSecond: 6, pushProgress: false },
  ];
  body.innerHTML = ctx.renderRemoteAccountsCardHTML(accounts);
  assert.match(body.innerHTML, /admin-remote-accounts-card/);
  assert.match(body.innerHTML, /Main MA/);
  ctx.bindRemoteAccountsCard(body, accounts, () => { refreshed += 1; });

  // Open add modal, fill form, run test connection & save
  dom.document.getElementById('rm-add-btn').onclick();
  dom.document.getElementById('rm-name').value = 'Branch MA';
  dom.document.getElementById('rm-url').value = 'http://10.0.0.9:25600';
  dom.document.getElementById('rm-secret').value = 'api-key-fixture';
  await dom.document.getElementById('rm-modal-test').onclick();
  await dom.document.getElementById('rm-modal-save').onclick();

  assert.equal(requests.length, 2);
  assert.equal(requests[0].url, '/admin/api/remote-accounts/test');
  assert.equal(requests[1].url, '/admin/api/remote-accounts');
  assert.equal(requests[1].method, 'POST');
  assert.equal(requests[1].body.remoteInstanceId, '11111111-2222-4333-8444-555555555555');
  assert.equal(refreshed, 1);
  assert.equal(toasts.some((t) => t.kind === 'error'), false);
});

test('editing remote account clears probedInstanceID on baseUrl edit, blocks simple_login for mangaalpha, and uses pure CSS vars', async () => {
  const src31 = fs.readFileSync(SHARD_31, 'utf8');
  assert.equal(/var\(--(?:success|danger)\s*,/.test(src31), false, '31-admin-remote-mounts.js must use pure var(--success)/var(--danger)');

  const dom = createFakeDOM();
  const modalBox = dom.makeElement('div');
  const modalFoot = dom.makeElement('div');
  const requests = [];
  const toasts = [];
  const ctx = vm.createContext({
    Object, Array, Map, Set, Number, String, Boolean, Promise, Error, JSON, encodeURIComponent, parseFloat,
    document: dom.document,
    esc: (v) => String(v == null ? '' : v),
    toast: (msg, kind = 'ok') => toasts.push({ msg, kind }),
    confirmModal: async () => true,
    closeModal: () => {},
    openModal: ({ bodyHTML, footHTML, onMount }) => {
      modalBox.innerHTML = bodyHTML || '';
      modalFoot.innerHTML = footHTML || '';
      if (onMount) onMount();
    },
    api: async (url, opts = {}) => {
      requests.push({ url, method: opts.method || 'GET', body: opts.body });
      return { id: 'rm_1' };
    },
  });

  vm.runInContext(src31, ctx);

  // 1. Editing existing mangaalpha account disables simple_login option & resets if baseUrl changes.
  ctx.openRemoteAccountModal({
    id: 'rm_1',
    name: 'Main MA',
    kind: 'mangaalpha',
    baseUrl: 'http://10.0.0.2:25600',
    authMode: 'api_key',
    hasSecret: true,
    remoteInstanceId: 'aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee',
    ratePerSecond: 6,
  }, () => {});

  const authSel = dom.document.getElementById('rm-auth-mode');
  const simpleOpt = authSel.querySelector('option[value="simple_login"]');
  assert.ok(simpleOpt, 'expected simple_login option in #rm-auth-mode');
  assert.equal(simpleOpt.hidden, true);
  assert.equal(simpleOpt.disabled, true);

  // Simulate visible test result, then edit #rm-url -> must clear probedInstanceID and hide #rm-test-result!
  const testRes = dom.document.getElementById('rm-test-result');
  testRes.style.display = '';
  testRes.textContent = 'old ok';
  const urlInput = dom.document.getElementById('rm-url');
  urlInput.value = 'http://10.0.0.99:25600';
  urlInput.oninput();
  assert.equal(testRes.style.display, 'none');
  assert.equal(testRes.textContent, '');

  dom.document.getElementById('rm-secret').value = 'new-key';
  await dom.document.getElementById('rm-modal-save').onclick();
  assert.equal(requests.length, 1);
  assert.equal(requests[0].method, 'PUT');
  assert.equal(requests[0].body.remoteInstanceId, '');

  // 2. Switching new modal to suwayomi re-enables simple_login; switching back to mangaalpha resets simple_login -> api_key.
  ctx.openRemoteAccountModal(null, () => {});
  const kindSel = dom.document.getElementById('rm-kind');
  const authSel2 = dom.document.getElementById('rm-auth-mode');
  const simpleOpt2 = authSel2.querySelector('option[value="simple_login"]');
  assert.equal(simpleOpt2.disabled, true);
  kindSel.value = 'suwayomi';
  kindSel.onchange();
  assert.equal(simpleOpt2.disabled, false);
  assert.equal(simpleOpt2.hidden, false);
  authSel2.value = 'simple_login';
  kindSel.value = 'mangaalpha';
  kindSel.onchange();
  assert.equal(authSel2.value, 'api_key');
  assert.equal(simpleOpt2.disabled, true);
});

test('switching create-library modal from suwayomi back to remote_ma clears default all target', () => {
  const dom = createFakeDOM();
  const box = dom.makeElement('div');
  const src31 = fs.readFileSync(SHARD_31, 'utf8');
  const ctx = vm.createContext({
    Object, Array, Map, Set, Number, String, Boolean,
    document: dom.document,
    esc: (v) => String(v == null ? '' : v),
  });
  vm.runInContext(src31, ctx);
  const accounts = [
    { id: 'rm_ma', name: 'MA', kind: 'mangaalpha', baseUrl: 'http://10.0.0.2:25600' },
    { id: 'rm_sw', name: 'SW', kind: 'suwayomi', baseUrl: 'http://10.0.0.3:4567' },
  ];
  box.innerHTML = ctx.renderCreateLibraryRemoteMountBoxHTML(accounts);

  ctx.syncCreateLibraryRemoteMountUI('suwayomi', accounts);
  assert.equal(dom.document.getElementById('nl-rm-target').value, 'all');

  ctx.syncCreateLibraryRemoteMountUI('remote_ma', accounts);
  assert.equal(dom.document.getElementById('nl-rm-target').value, '');

  // Custom target on suwayomi (not 'all') is preserved when switching.
  dom.document.getElementById('nl-rm-target').value = 'custom-id';
  ctx.syncCreateLibraryRemoteMountUI('remote_ma', accounts);
  assert.equal(dom.document.getElementById('nl-rm-target').value, 'custom-id');
});

test('library card menu, schedule modal, mixed union rules, and metadata export cards filter remote mount providers', async () => {
  const dom = createFakeDOM();
  const body = dom.makeElement('div');
  const modalBox = dom.makeElement('div');
  const modalFoot = dom.makeElement('div');
  const requests = [];
  const toasts = [];

  const coreProviders = extractSlice('  function isRemoteMountProvider(', '  async function ensureLibrariesLoaded(');
  const cryptSlice = extractSlice('  function renderLibraryCryptSectionHTML(', '  function openWebDAVModal(');
  const libsSlice = extractSlice('  // --- Admin Libraries Tab ---', '  async function browse115Drawer(');
  const remoteMountSrc = fs.readFileSync(SHARD_31, 'utf8');
  const exportHelpers = extractSlice('  function extReadPhysLibDraft(', '  async function extPostBlobDownload(');
  const libSourceExportSlice = extractSlice('  function renderLibrarySourceExportCardHTML(', '  function openExtMetaAddSourceModal(');
  const dataToolsSlice = extractSlice('  function renderMetadataDataToolsCardsHTML(', '  function extBuildNativeExportURL(');

  const fixtureLibs = [
    { id: 'lib-loc', name: 'Local Dir', providerType: 'local', enabled: true, oneShot: false, oneshotsDirectory: '_oneshots' },
    { id: 'lib-loc-os', name: 'Local OneShot', providerType: 'local', enabled: true, oneShot: true, oneshotsDirectory: '' },
    { id: 'lib-rma', name: 'Remote MA', providerType: 'remote_ma', enabled: true, oneShot: false, oneshotsDirectory: '', remoteAccountName: 'Main MA', remoteTargetId: 'T1' },
    { id: 'lib-sw', name: 'Suwayomi', providerType: 'suwayomi', enabled: true, oneShot: false, oneshotsDirectory: '', remoteAccountName: 'Home SW', remoteTargetId: 'all' },
    { id: 'lib-union', name: 'Union Shelf', providerType: 'union', enabled: true, oneShot: false, oneshotsDirectory: '_oneshots', unionLayers: [] },
  ];

  const ctx = vm.createContext({
    Object, Array, Map, Set, Number, String, Boolean, Promise, Error, JSON, RegExp, encodeURIComponent, parseFloat,
    navigator: { userAgent: 'Mozilla/5.0' },
    CSS: { escape: (s) => String(s) },
    routeSeq: 1,
    activeActionMenu: null,
    WEEKDAY_NAMES: ['周日', '周一', '周二', '周三', '周四', '周五', '周六'],
    state: { auth: { authenticated: true, userId: 'admin', isAdmin: true }, libraries: [], routeSeq: 1 },
    document: dom.document,
    esc: (v) => String(v == null ? '' : v),
    fmtTime: () => '-',
    fmtBytes: () => '0 B',
    formatScheduleSummary: () => '',
    extNormalizeChain: () => [],
    renderActionMenu: (_label, itemsHTML) => `<div class="action-menu">${itemsHTML}</div>`,
    actionMenuItem: (label, attrs) => `<button type="button" ${attrs}>${label}</button>`,
    closeActionMenu: () => {},
    toast: (msg, kind = 'ok') => toasts.push({ msg, kind }),
    confirmModal: async () => true,
    closeModal: () => {},
    navigate: () => {},
    renderLocalWatchFieldHTML: (prefix, checked) => `<input type="checkbox" id="${prefix}-watch-enabled" ${checked ? 'checked' : ''}>`,
    bindLocalWatchField: ({ prefix }) => ({
      trigger() {}, cancel() {}, flush: async () => {},
      read() { return Boolean(dom.document.getElementById(`${prefix}-watch-enabled`)?.checked); },
      setCryptBlocked() {},
    }),
    openModal: ({ bodyHTML, footHTML, onMount }) => {
      modalBox.innerHTML = bodyHTML || '';
      modalFoot.innerHTML = footHTML || '';
      if (onMount) onMount(modalBox);
    },
    api: async (url, opts = {}) => {
      requests.push({ url, method: opts.method || 'GET', body: opts.body });
      if (url === '/admin/api/libraries' && !opts.method) return fixtureLibs;
      if (url === '/admin/api/webdav-accounts') return [];
      if (url === '/admin/api/gdrive-accounts') return [];
      if (url === '/admin/api/remote-accounts') return [];
      if (url === '/admin/api/schedules') return { timezone: 'UTC', schedules: {} };
      if (url === '/admin/api/metadata/overview') return {};
      if (url === '/admin/api/sweep-prefs') return { prefs: {} };
      return {};
    },
  });

  vm.runInContext(
    coreProviders + '\n' + cryptSlice + '\n' + libsSlice + '\n' + remoteMountSrc + '\n' +
    exportHelpers + '\n' + libSourceExportSlice + '\n' + dataToolsSlice,
    ctx,
  );
  await ctx.renderAdminLibraries(body);

  // 1. [P1-3] Library card More menu hides physical extraction actions for remote_ma & suwayomi, keeps them for local.
  assert.equal(body.innerHTML.includes('data-lib-cover="lib-loc"'), true);
  assert.equal(body.innerHTML.includes('data-lib-batch-covers="lib-loc"'), true);
  assert.equal(body.innerHTML.includes('data-lib-batch-comicinfo="lib-loc"'), true);
  for (const rmID of ['lib-rma', 'lib-sw']) {
    assert.equal(body.innerHTML.includes(`data-lib-cover="${rmID}"`), false, `${rmID} must hide data-lib-cover`);
    assert.equal(body.innerHTML.includes(`data-lib-batch-covers="${rmID}"`), false, `${rmID} must hide data-lib-batch-covers`);
    assert.equal(body.innerHTML.includes(`data-lib-batch-comicinfo="${rmID}"`), false, `${rmID} must hide data-lib-batch-comicinfo`);
  }

  // 2. [P1-3] Schedule modal hides autoCoverLimit for remote_ma and keeps it for local.
  const rmSchedBtn = body.querySelector('button[data-lib-schedule="lib-rma"]');
  assert.ok(rmSchedBtn);
  rmSchedBtn.onclick();
  assert.equal(modalBox.innerHTML.includes('id="sch-cover-limit"'), false, 'remote_ma schedule modal must hide autoCoverLimit');
  const locSchedBtn = body.querySelector('button[data-lib-schedule="lib-loc"]');
  assert.ok(locSchedBtn);
  locSchedBtn.onclick();
  assert.equal(modalBox.innerHTML.includes('id="sch-cover-limit"'), true, 'local schedule modal must keep autoCoverLimit');

  // 3. [P2-A2] Mixed union [remote_ma, local(_oneshots)] is compatible & inherits _oneshots;
  //            [remote_ma, local(oneShot:true)] is incompatible!
  const ctl = ctx.createLibraryActionController({ allLibs: fixtureLibs });
  assert.equal(ctl.unionRulesCompatible(['lib-rma', 'lib-loc']), true);
  assert.equal(ctl.unionRulesCompatible(['lib-loc', 'lib-sw']), true);
  assert.equal(ctl.unionRulesCompatible(['lib-rma', 'lib-loc-os']), false);
  assert.equal(ctl.unionRulesCompatible(['lib-loc-os', 'lib-sw']), false);
  assert.equal(ctl.firstUnionPhysical(['lib-rma', 'lib-loc']).id, 'lib-loc');

  // 4. [P2-B1] Metadata export / duplicates / ComicInfo export cards only include physical archive libraries.
  const srcExpHTML = ctx.renderLibrarySourceExportCardHTML(fixtureLibs);
  const toolsHTML = ctx.renderMetadataDataToolsCardsHTML(fixtureLibs);
  for (const html of [srcExpHTML, toolsHTML]) {
    assert.equal(html.includes('value="lib-loc"'), true);
    assert.equal(html.includes('value="lib-loc-os"'), true);
    assert.equal(html.includes('value="lib-rma"'), false, 'export card must exclude remote_ma');
    assert.equal(html.includes('value="lib-sw"'), false, 'export card must exclude suwayomi');
    assert.equal(html.includes('value="lib-union"'), false, 'export card must exclude union');
  }
});

test('remote mount target loader populates #nl-rm-target-select, syncs #nl-rm-target, handles account switch and errors', async () => {
  const dom = createFakeDOM();
  const box = dom.makeElement('div');
  const requests = [];
  const toasts = [];
  let failNext = false;
  const src31 = fs.readFileSync(SHARD_31, 'utf8');

  const ctx = vm.createContext({
    Object, Array, Map, Set, Number, String, Boolean, Promise, Error, encodeURIComponent,
    document: dom.document,
    esc: (v) => String(v == null ? '' : v),
    toast: (msg, kind = 'ok') => toasts.push({ msg, kind }),
    api: async (url) => {
      requests.push(url);
      if (failNext) {
        failNext = false;
        throw new Error('上游检测到远端套娃挂载环路');
      }
      if (url === '/admin/api/remote-accounts/rm_ma_1/targets') {
        return {
          targets: [
            { id: 'pub-lib-1', name: '我的漫画', kind: 'mangaalpha', seriesCount: 120, bookCount: 1500 },
            { id: 'pub-lib-2', name: '收藏合集', kind: 'mangaalpha', seriesCount: 12, bookCount: 80 },
          ],
        };
      }
      if (url === '/admin/api/remote-accounts/rm_ma_2/targets') {
        return {
          targets: [
            { id: 'pub-lib-9', name: '分站主库', kind: 'mangaalpha', seriesCount: 5, bookCount: 25 },
          ],
        };
      }
      if (url === '/admin/api/remote-accounts/rm_sw_1/targets') {
        return {
          targets: [
            { id: 'all', name: 'All Library', kind: 'suwayomi', seriesCount: 42, bookCount: 0 },
            { id: 'category:3', name: '连载追更', kind: 'suwayomi', seriesCount: 9, bookCount: 0 },
          ],
        };
      }
      return { targets: [] };
    },
  });

  vm.runInContext(src31, ctx);
  const accounts = [
    { id: 'rm_ma_1', name: '主站 MA', kind: 'mangaalpha', baseUrl: 'http://10.0.0.2:25600' },
    { id: 'rm_ma_2', name: '分站 MA', kind: 'mangaalpha', baseUrl: 'http://10.0.0.4:25600' },
    { id: 'rm_sw_1', name: '家用 Suwayomi', kind: 'suwayomi', baseUrl: 'http://10.0.0.3:4567' },
  ];
  box.innerHTML = ctx.renderCreateLibraryRemoteMountBoxHTML(accounts);

  // 1. Switch to remote_ma and click "加载上游书库/分类"
  ctx.syncCreateLibraryRemoteMountUI('remote_ma', accounts);
  const loadBtn = dom.document.getElementById('nl-rm-load-targets-btn');
  const targetSel = dom.document.getElementById('nl-rm-target-select');
  const targetInput = dom.document.getElementById('nl-rm-target');
  const acctSel = dom.document.getElementById('nl-rm-account');
  const statusEl = dom.document.getElementById('nl-rm-targets-status');
  assert.ok(loadBtn && targetSel && targetInput && acctSel && statusEl);

  await ctx.loadRemoteMountTargets({ explicit: true });
  assert.equal(requests[0], '/admin/api/remote-accounts/rm_ma_1/targets');
  assert.match(targetSel.innerHTML, /我的漫画 \(120 系列 \/ 1500 册\)/);
  assert.match(targetSel.innerHTML, /收藏合集 \(12 系列 \/ 80 册\)/);
  assert.equal(targetInput.value, 'pub-lib-1');
  assert.equal(statusEl.style.color, 'var(--success)');

  // 2. Selecting another target option automatically updates #nl-rm-target
  targetSel.value = 'pub-lib-2';
  targetSel.onchange();
  assert.equal(targetInput.value, 'pub-lib-2');

  // 3. Manual override stays intact
  targetInput.value = 'manual-target-id';
  assert.equal(targetInput.value, 'manual-target-id');

  // 4. Switching account triggers on-demand target fetch for new account
  acctSel.value = 'rm_ma_2';
  acctSel.onchange();
  await new Promise((r) => setImmediate(r));
  assert.equal(requests.includes('/admin/api/remote-accounts/rm_ma_2/targets'), true);
  assert.match(targetSel.innerHTML, /分站主库 \(5 系列 \/ 25 册\)/);

  // 5. Suwayomi categories render cleanly and sync category:3 on select
  ctx.syncCreateLibraryRemoteMountUI('suwayomi', accounts);
  await ctx.loadRemoteMountTargets({ explicit: true });
  assert.match(targetSel.innerHTML, /连载追更 \(9 系列\)/);
  targetSel.value = 'category:3';
  targetSel.onchange();
  assert.equal(targetInput.value, 'category:3');

  // 6. Upstream error shows danger status and error toast
  failNext = true;
  await ctx.loadRemoteMountTargets({ explicit: true });
  assert.equal(statusEl.style.color, 'var(--danger)');
  assert.match(statusEl.textContent, /套娃挂载环路/);
  assert.equal(toasts.some((t) => t.kind === 'error' && /套娃挂载环路/.test(t.msg)), true);
});
