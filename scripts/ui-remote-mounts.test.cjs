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
