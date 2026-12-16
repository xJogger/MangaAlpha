'use strict';

const assert = require('node:assert/strict');
const { test } = require('node:test');
const vm = require('node:vm');
const { readAppJSSource } = require('./ui-bundle.cjs');

const appSource = readAppJSSource();

function extractSlice(startMarker, endMarker, source = appSource) {
  const start = source.indexOf(startMarker);
  assert.ok(start >= 0, `missing start marker: ${startMarker}`);
  const end = endMarker ? source.indexOf(endMarker, start + startMarker.length) : source.length;
  assert.ok(end > start, `missing end marker: ${endMarker}`);
  return source.slice(start, end);
}

async function flushMicrotasks(n = 10) {
  for (let i = 0; i < n; i += 1) await Promise.resolve();
}

function decodeHTML(str) {
  return String(str || '')
    .replace(/&quot;/g, '"')
    .replace(/&#39;/g, "'")
    .replace(/&lt;/g, '<')
    .replace(/&gt;/g, '>')
    .replace(/&amp;/g, '&');
}

function parseAttrs(raw) {
  const attrs = new Map();
  const re = /([a-zA-Z0-9_:-]+)(?:\s*=\s*(?:"([^"]*)"|'([^']*)'|([^\s"'=<>`]+)))?/g;
  let m;
  while ((m = re.exec(raw || '')) !== null) {
    attrs.set(
      m[1].toLowerCase(),
      m[2] !== undefined ? decodeHTML(m[2]) : (m[3] !== undefined ? decodeHTML(m[3]) : (m[4] !== undefined ? decodeHTML(m[4]) : '')),
    );
  }
  return attrs;
}

function parseStyle(raw) {
  const out = {};
  for (const part of String(raw || '').split(';')) {
    const idx = part.indexOf(':');
    if (idx < 0) continue;
    const k = part.slice(0, idx).trim().replace(/-([a-z])/g, (_, c) => c.toUpperCase());
    const v = part.slice(idx + 1).trim();
    if (k) out[k] = v;
  }
  return out;
}

function createFakeDOM() {
  const containers = [];

  function matchesSel(el, singleSel) {
    const s = singleSel.trim();
    if (!s) return false;
    if (s.startsWith('#')) return el.id === s.slice(1);
    if (s.startsWith('.')) return (el.getAttribute('class') || '').split(/\s+/).includes(s.slice(1));
    const tagAttr = s.match(/^([a-zA-Z0-9-]+)?\[([a-zA-Z0-9_-]+)(?:="([^"]*)")?\]$/);
    if (tagAttr) {
      const [, t, attr, expectedVal] = tagAttr;
      if (t && el.tagName !== t.toUpperCase()) return false;
      if (!el.attrs.has(attr.toLowerCase())) return false;
      if (expectedVal !== undefined && el.attrs.get(attr.toLowerCase()) !== expectedVal) return false;
      return true;
    }
    if (/^[a-zA-Z0-9-]+$/.test(s)) return el.tagName === s.toUpperCase();
    return false;
  }

  function queryOnList(list, selector) {
    const parts = String(selector).split(',').map((p) => p.trim()).filter(Boolean);
    return list.filter((el) => parts.some((p) => matchesSel(el, p)));
  }

  function parseElements(html, owner) {
    const elements = [];
    const stack = [];
    const tagRe = /<\/?([a-zA-Z0-9-]+)([^>]*)>/g;
    let m;
    while ((m = tagRe.exec(html)) !== null) {
      const full = m[0];
      const tag = m[1].toLowerCase();
      if (full.startsWith('</')) {
        if (tag === 'select') {
          for (let i = stack.length - 1; i >= 0; i -= 1) {
            if (stack[i].tagName === 'SELECT') {
              const sel = stack[i];
              stack.splice(i, 1);
              if (sel._options.length > 0 && !sel._hasSelectedOption) sel.value = sel._options[0].value;
              break;
            }
          }
        }
        continue;
      }
      const attrs = parseAttrs(m[2] || '');
      if (tag === 'option') {
        const optVal = attrs.has('value') ? attrs.get('value') : '';
        const isSel = attrs.has('selected');
        for (let i = stack.length - 1; i >= 0; i -= 1) {
          if (stack[i].tagName === 'SELECT') {
            stack[i]._options.push({ value: optVal, selected: isSel });
            if (isSel) {
              stack[i].value = optVal;
              stack[i]._hasSelectedOption = true;
            }
            break;
          }
        }
        continue;
      }
      let innerText = '';
      if (tag === 'button' || tag === 'span' || tag === 'div' || tag === 'a') {
        const closeIdx = html.indexOf(`</${tag}>`, m.index + full.length);
        if (closeIdx > m.index) {
          innerText = decodeHTML(html.slice(m.index + full.length, closeIdx).replace(/<[^>]+>/g, '')).trim();
        }
      }
      const el = {
        tagName: tag.toUpperCase(),
        id: attrs.get('id') || '',
        attrs,
        style: parseStyle(attrs.get('style') || ''),
        isConnected: true,
        disabled: attrs.has('disabled'),
        checked: attrs.has('checked'),
        open: attrs.has('open'),
        hidden: attrs.has('hidden'),
        value: attrs.has('value') ? attrs.get('value') : '',
        textContent: innerText,
        placeholder: attrs.get('placeholder') || '',
        title: attrs.get('title') || '',
        className: attrs.get('class') || '',
        _options: [],
        _hasSelectedOption: false,
        _owner: owner,
        reportValidity() { return true; },
        getAttribute(name) {
          const k = String(name).toLowerCase();
          return this.attrs.has(k) ? this.attrs.get(k) : null;
        },
        setAttribute(name, val) {
          this.attrs.set(String(name).toLowerCase(), String(val));
        },
        removeAttribute(name) {
          this.attrs.delete(String(name).toLowerCase());
        },
        hasAttribute(name) {
          return this.attrs.has(String(name).toLowerCase());
        },
        querySelectorAll(sel) {
          if (this._subElements) return queryOnList(this._subElements, sel);
          return queryOnList(owner ? owner._elements : elements, sel);
        },
        querySelector(sel) {
          return this.querySelectorAll(sel)[0] || null;
        },
        contains() { return false; },
        closest() { return null; },
        classList: {
          contains(name) { return (attrs.get('class') || '').split(/\s+/).includes(name); },
          add(name) {
            const set = new Set((attrs.get('class') || '').split(/\s+/).filter(Boolean));
            set.add(name);
            attrs.set('class', Array.from(set).join(' '));
            el.className = attrs.get('class');
          },
          remove(name) {
            const set = new Set((attrs.get('class') || '').split(/\s+/).filter(Boolean));
            set.delete(name);
            attrs.set('class', Array.from(set).join(' '));
            el.className = attrs.get('class');
          },
        },
      };
      if (tag === 'div' || tag === 'details') {
        let subHTML = '';
        Object.defineProperty(el, 'innerHTML', {
          get() { return subHTML; },
          set(v) {
            subHTML = String(v || '');
            const parsed = parseElements(subHTML, owner);
            for (const old of el._subElements || []) old.isConnected = false;
            el._subElements = parsed;
            if (owner) {
              owner._elements = owner._elements.filter((x) => x._subParent !== el);
              for (const p of parsed) {
                p._subParent = el;
                owner._elements.push(p);
              }
            }
          },
          configurable: true,
        });
      }
      if (tag === 'select') stack.push(el);
      elements.push(el);
    }
    return elements;
  }

  function makeContainer(id = '') {
    const box = {
      id,
      isConnected: true,
      style: {},
      _html: '',
      _elements: [],
      get innerHTML() { return this._html; },
      set innerHTML(val) {
        for (const old of this._elements) old.isConnected = false;
        this._html = String(val || '');
        this._elements = parseElements(this._html, this);
      },
      querySelectorAll(sel) { return queryOnList(this._elements, sel); },
      querySelector(sel) { return queryOnList(this._elements, sel)[0] || null; },
      contains() { return false; },
    };
    containers.push(box);
    return box;
  }

  const doc = {
    getElementById(id) {
      for (let i = containers.length - 1; i >= 0; i -= 1) {
        const c = containers[i];
        if (c.id === id) return c;
        for (let j = c._elements.length - 1; j >= 0; j -= 1) {
          if (c._elements[j].id === id) return c._elements[j];
        }
      }
      return null;
    },
    addEventListener() {},
    removeEventListener() {},
  };

  return { doc, makeContainer };
}

test('v4.5.1 1A: coverThumbURL includes placeholder=1 and 404/exhausted cover adds cover-empty with zero secondary refetch', async () => {
  const origin = 'https://fixture.example';
  const listeners = new Map();
  const timers = new Set();
  const fetchCalls = [];
  let fetchResponder = async () => ({ status: 404, headers: { get: () => null } });

  const ctx = vm.createContext({
    URL,
    AbortController,
    location: { origin },
    state: { coverVer: 99 },
    currentUserId: () => 'u-reader',
    document: { addEventListener: (type, fn) => listeners.set(type, fn) },
    fetch: async (url, opts) => {
      fetchCalls.push({ url, opts });
      return fetchResponder(url, opts);
    },
    setTimeout(run, delay) {
      const t = { run, delay };
      timers.add(t);
      return t;
    },
    clearTimeout(t) { timers.delete(t); },
  });

  vm.runInContext([
    extractSlice('  function coverThumbURL(', '  function isSeriesPath('),
    extractSlice('  const coverRetryDelays', '  // --- Reader Return Silent Refresh ---'),
    'globalThis.coverRetries = coverRetries;',
  ].join('\n'), ctx);

  for (const type of ['series', 'books', 'collections', 'readlists']) {
    assert.equal(
      ctx.coverThumbURL(type, 'item-1'),
      `/api/v1/${type}/item-1/thumbnail?u=u-reader&v=99&defer=1&placeholder=1`,
    );
  }

  const makeImg = (src) => {
    const classes = new Set();
    const frameClasses = new Set();
    const frame = {
      classes: frameClasses,
      classList: { add: (c) => frameClasses.add(c), remove: (c) => frameClasses.delete(c) },
    };
    return {
      tagName: 'IMG',
      src,
      isConnected: true,
      classes,
      frame,
      parentElement: frame,
      closest: () => frame,
      classList: { add: (c) => classes.add(c), remove: (c) => classes.delete(c) },
    };
  };

  // 1. 404 permanent missing cover -> single probe, adds cover-empty, does NOT strip defer or mutate img.src
  const origSrc = origin + ctx.coverThumbURL('series', 'missing-1');
  const img404 = makeImg(origSrc);
  listeners.get('error')({ type: 'error', target: img404 });
  assert.equal(timers.size, 1);
  const [t1] = timers;
  timers.delete(t1);
  t1.run();
  await flushMicrotasks();

  assert.equal(fetchCalls.length, 1);
  assert.equal(img404.src, origSrc, '404 fallback must NOT strip defer or rewrite img.src');
  assert.equal(img404.classes.has('cover-empty'), true, '404 fallback must mark img.cover-empty');
  assert.equal(img404.classes.has('cover-warming'), false);
  assert.equal(ctx.coverRetries.has(img404), false);

  // Duplicate error on same failed src schedules zero timers and zero fetches
  listeners.get('error')({ type: 'error', target: img404 });
  assert.equal(timers.size, 0);
  assert.equal(fetchCalls.length, 1);

  // Subsequent successful load removes cover-empty
  listeners.get('load')({ type: 'load', target: img404 });
  assert.equal(img404.classes.has('cover-empty'), false);
});

test('v4.5.1 Watch UI: openSweepModal shows checkbox only when supported, saves watchEnabled without remember, and links guide when unsupported', async () => {
  const actionMenuSlice = extractSlice('  // --- Action Menus ---', '  // --- Navigation ---');
  const watchHelpersSlice = extractSlice('  // --- Realtime Watch & CloudDrive2 Helpers ---', '  // --- Home View (/) ---');
  const libSlice = extractSlice('  async function renderAdminLibraries(', '  async function browse115Drawer(');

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

  const requests = [];
  const toasts = [];
  const { doc, makeContainer } = createFakeDOM();
  const body = makeContainer('admin-body');
  const modalBody = makeContainer('modal-body');
  const modalFoot = makeContainer('modal-foot');

  const ctx = vm.createContext({
    document: doc,
    window: { addEventListener() {}, removeEventListener() {} },
    navigator: { userAgent: 'Mozilla/5.0' },
    location: { pathname: '/admin', search: '?tab=libraries' },
    CSS: { escape: (v) => String(v) },
    routeSeq: 1,
    state: { routeSeq: 1, auth: { userId: 'u-admin', isAdmin: true }, libraries: [], extMetaBatchSubmitting: false, adminTab: 'libraries' },
    currentUserId: () => 'u-admin',
    esc: (v) => String(v == null ? '' : v).replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;').replace(/"/g, '&quot;'),
    fmtBytes: (n) => `${n || 0} B`,
    fmtTime: () => '-',
    providerLabel: (p) => (p === 'local' ? '本地' : p),
    formatScheduleSummary: () => '',
    extNormalizeChain: () => [],
    openLibraryChainModal: () => {},
    openBatchMaintModal: () => {},
    confirmModal: async () => true,
    toast: (msg, kind = 'ok') => toasts.push({ msg, kind }),
    navigate: () => {},
    closeModal: () => {},
    setTimeout,
    clearTimeout,
    openModal: (cfg) => {
      modalBody.innerHTML = cfg.bodyHTML || '';
      modalFoot.innerHTML = cfg.footHTML || '';
      if (cfg.onMount) cfg.onMount(modalBody);
    },
    api: async (url, opts = {}) => {
      const method = (opts.method || 'GET').toUpperCase();
      requests.push([url, method, opts.body ? JSON.parse(JSON.stringify(opts.body)) : null]);
      if (url === '/admin/api/libraries') return libraries;
      if (url === '/admin/api/webdav-accounts') return [];
      if (url === '/admin/api/schedules') return { timezone: 'UTC', schedules: {} };
      if (url === '/admin/api/sweep-prefs') return { prefs: {} };
      if (url === '/admin/api/metadata/overview') return { sources: [], libraryChains: {} };
      if (url === '/admin/api/localfs/probe' && method === 'POST') {
        if (opts.body.path === '/mnt/smb-share') {
          return { kind: 'network_smb', fsType: 'cifs', watchSupported: false, reason: '检测到 Linux SMB/CIFS 挂载，不支持本地 inotify 实时监听。' };
        }
        return { kind: 'local_native', fsType: 'ext4', watchSupported: true };
      }
      if (url === '/admin/api/libraries/sweep' && method === 'POST') {
        return { started: (opts.body.libraryIds || []).length, alreadyQueued: 0, failed: 0, prefs: {} };
      }
      return {};
    },
  });

  vm.runInNewContext(`${actionMenuSlice}\n${watchHelpersSlice}\n${libSlice}\nthis.renderAdminLibraries = renderAdminLibraries;`, ctx);
  await ctx.renderAdminLibraries(body);

  // 1. Supported local library sweep: renders checkbox, defaults unchecked, saves PUT watchEnabled=true EVEN WITHOUT remember!
  requests.length = 0;
  body.querySelector('button[data-lib-sweep="lib-local-ok"]').onclick();
  await flushMicrotasks();
  assert.ok(requests.some(([u, m, b]) => u === '/admin/api/localfs/probe' && m === 'POST' && b.path === '/data/local-ok'));
  const watchCb = doc.getElementById('sweep-watch-enabled');
  assert.ok(watchCb, 'supported local library sweep modal must render #sweep-watch-enabled');
  assert.equal(watchCb.checked, false);
  watchCb.checked = true;
  if (watchCb.onchange) watchCb.onchange();
  assert.equal(doc.getElementById('sweep-remember').checked, false);

  requests.length = 0;
  await doc.getElementById('sweep-start-btn').onclick();
  assert.deepEqual(requests[0], ['/admin/api/libraries/lib-local-ok', 'PUT', { watchEnabled: true }]);
  assert.equal(requests[1][0], '/admin/api/libraries/sweep');
  assert.equal(libraries[0].watchEnabled, true, 'in-memory lib.watchEnabled must be synced immediately');

  // Re-opening sweep modal when already watchEnabled=true defaults checkbox checked
  body.querySelector('button[data-lib-sweep="lib-local-ok"]').onclick();
  await flushMicrotasks();
  assert.equal(doc.getElementById('sweep-watch-enabled').checked, true);

  // 2. Union library sweep: probes local sub-library, displays 作用于本地书库 note, saves sub-library watchEnabled
  requests.length = 0;
  body.querySelector('button[data-lib-sweep="lib-union"]').onclick();
  await flushMicrotasks();
  assert.ok(requests.some(([u, m, b]) => u === '/admin/api/localfs/probe' && m === 'POST' && b.path === '/data/sub-ok'));
  assert.ok(doc.getElementById('sweep-watch-enabled'));
  assert.match(doc.getElementById('sweep-watch-slot').innerHTML, /作用于本地书库/);
  doc.getElementById('sweep-watch-enabled').checked = true;
  requests.length = 0;
  await doc.getElementById('sweep-start-btn').onclick();
  assert.deepEqual(requests[0], ['/admin/api/libraries/sub-local-ok', 'PUT', { watchEnabled: true }]);
  assert.equal(libraries[4].watchEnabled, true);

  // 3. Unsupported SMB local library: NO checkbox rendered, renders light hint with external guide link
  body.querySelector('button[data-lib-sweep="lib-local-smb"]').onclick();
  await flushMicrotasks();
  assert.equal(doc.getElementById('sweep-watch-enabled'), null, 'unsupported mount must NOT render watch checkbox');
  const unsupHint = doc.getElementById('sweep-watch-unsupported-hint');
  assert.ok(unsupHint, 'unsupported mount must render hint line');
  assert.match(doc.getElementById('sweep-watch-slot').innerHTML, /https:\/\/malpha\.cc\/guide\/realtime-watch/);
  assert.match(doc.getElementById('sweep-watch-slot').innerHTML, /跨机实时监控 \/ CD2 配置指南 ↗/);

  // 4. Pure 115 remote library: neither checkbox nor watch hint rendered, zero localfs/probe calls
  requests.length = 0;
  body.querySelector('button[data-lib-sweep="lib-115"]').onclick();
  await flushMicrotasks();
  assert.equal(requests.some(([u]) => u === '/admin/api/localfs/probe'), false);
  assert.equal(doc.getElementById('sweep-watch-enabled'), null);
  assert.equal(doc.getElementById('sweep-watch-unsupported-hint'), null);
});

test('v4.5.1 Watch UI: create/edit library modals probe mount support, toggle/disable watchEnabled, and show 实时监控 card badge', async () => {
  const actionMenuSlice = extractSlice('  // --- Action Menus ---', '  // --- Navigation ---');
  const watchHelpersSlice = extractSlice('  // --- Realtime Watch & CloudDrive2 Helpers ---', '  // --- Home View (/) ---');
  const libSlice = extractSlice('  async function renderAdminLibraries(', '  async function browse115Drawer(');

  const libraries = [
    { id: 'lib-loc-watched', name: '实时本地库', providerType: 'local', rootPath: '/mnt/ext4-ok', enabled: true, watchEnabled: true, seriesCount: 2, bookCount: 4, comicBytes: 50 },
    { id: 'lib-loc-smb', name: 'SMB库', providerType: 'local', rootPath: '/mnt/smb', enabled: true, watchEnabled: false, seriesCount: 1, bookCount: 2, comicBytes: 20 },
    {
      id: 'lib-u', name: '联合库', providerType: 'union', enabled: true, seriesCount: 2, bookCount: 4, comicBytes: 50,
      unionLayers: [{ memberLibraryId: 'sub-loc-watched', memberLibraryName: '本地监控子库', providerType: 'local' }],
    },
    { id: 'sub-loc-watched', name: '本地监控子库', providerType: 'local', rootPath: '/mnt/unraid', enabled: true, watchEnabled: true, unionParentId: 'lib-u', unionPriority: 0 },
  ];

  const requests = [];
  const scheduled = [];
  const { doc, makeContainer } = createFakeDOM();
  const body = makeContainer('admin-body');
  const modalBody = makeContainer('modal-body');
  const modalFoot = makeContainer('modal-foot');

  const ctx = vm.createContext({
    document: doc,
    window: { addEventListener() {}, removeEventListener() {} },
    navigator: { userAgent: 'Mozilla/5.0' },
    location: { pathname: '/admin', search: '?tab=libraries' },
    CSS: { escape: (v) => String(v) },
    routeSeq: 1,
    state: { routeSeq: 1, auth: { userId: 'u-admin', isAdmin: true }, libraries: [], extMetaBatchSubmitting: false, adminTab: 'libraries' },
    currentUserId: () => 'u-admin',
    esc: (v) => String(v == null ? '' : v).replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;').replace(/"/g, '&quot;'),
    fmtBytes: () => '0 B',
    fmtTime: () => '-',
    providerLabel: (p) => p,
    formatScheduleSummary: () => '',
    extNormalizeChain: () => [],
    openLibraryChainModal: () => {},
    openBatchMaintModal: () => {},
    confirmModal: async () => true,
    toast: () => {},
    navigate: () => {},
    closeModal: () => {},
    setTimeout: (fn, ms) => {
      const t = { fn, ms, cleared: false };
      scheduled.push(t);
      return t;
    },
    clearTimeout: (t) => { if (t) t.cleared = true; },
    openModal: (cfg) => {
      modalBody.innerHTML = cfg.bodyHTML || '';
      modalFoot.innerHTML = cfg.footHTML || '';
      if (cfg.onMount) cfg.onMount(modalBody);
    },
    api: async (url, opts = {}) => {
      const method = (opts.method || 'GET').toUpperCase();
      requests.push([url, method, opts.body ? JSON.parse(JSON.stringify(opts.body)) : null]);
      if (url === '/admin/api/libraries') return libraries;
      if (url === '/admin/api/webdav-accounts') return [];
      if (url === '/admin/api/schedules') return { timezone: 'UTC', schedules: {} };
      if (url === '/admin/api/sweep-prefs') return { prefs: {} };
      if (url === '/admin/api/metadata/overview') return { sources: [], libraryChains: {} };
      if (url === '/admin/api/localfs/probe' && method === 'POST') {
        if (opts.body.path === '/mnt/smb') {
          return { kind: 'network_smb', fsType: 'cifs', watchSupported: false, reason: 'Linux SMB 挂载不支持原生监听。' };
        }
        if (opts.body.path === '/mnt/unraid') {
          return { kind: 'local_aggregate_fuse', fsType: 'fuse.shfs', watchSupported: true, watchCaveat: '检测到 Unraid fuse.shfs 聚合挂载，若变更延迟建议调大 max_user_watches。' };
        }
        return { kind: 'local_native', fsType: 'ext4', watchSupported: true };
      }
      return {};
    },
  });

  vm.runInNewContext(`${actionMenuSlice}\n${watchHelpersSlice}\n${libSlice}\nthis.renderAdminLibraries = renderAdminLibraries;`, ctx);
  await ctx.renderAdminLibraries(body);

  // 1. Both standalone local card and expanded union local sub-library card render 实时监控 badge
  assert.equal((body.innerHTML.match(/>实时监控<\/span>/g) || []).length, 2);

  // 2. Edit supported local library: probes immediately, echoes watchEnabled=true, toggles off & saves watchEnabled=false
  const editWatched = body.querySelectorAll('button[data-lib-edit]').find((b) => JSON.parse(b.getAttribute('data-lib-edit')).id === 'lib-loc-watched');
  editWatched.onclick();
  await flushMicrotasks();
  const elWatch = doc.getElementById('el-watch-enabled');
  assert.ok(elWatch);
  assert.equal(elWatch.disabled, false);
  assert.equal(elWatch.checked, true);
  elWatch.checked = false;
  requests.length = 0;
  await doc.getElementById('el-save').onclick();
  const putReq = requests.find(([u, m]) => u === '/admin/api/libraries/lib-loc-watched' && m === 'PUT');
  assert.ok(putReq);
  assert.equal(putReq[2].watchEnabled, false);

  // 3. Edit unsupported SMB library: disables & unchecks checkbox, displays reason + external guide link
  const editSMB = body.querySelectorAll('button[data-lib-edit]').find((b) => JSON.parse(b.getAttribute('data-lib-edit')).id === 'lib-loc-smb');
  editSMB.onclick();
  await flushMicrotasks();
  assert.equal(doc.getElementById('el-watch-enabled').disabled, true);
  assert.equal(doc.getElementById('el-watch-enabled').checked, false);
  assert.match(doc.getElementById('el-watch-hint').innerHTML, /Linux SMB 挂载不支持原生监听/);
  assert.match(doc.getElementById('el-watch-hint').innerHTML, /https:\/\/malpha\.cc\/guide\/realtime-watch/);

  // 4. Create library modal: debounced probe 400ms on input, shows watchCaveat, and posts watchEnabled=true
  doc.getElementById('lib-create-open-btn').onclick();
  const provSel = doc.getElementById('nl-provider');
  provSel.value = 'local';
  provSel.onchange();
  doc.getElementById('nl-name').value = 'Unraid 本地库';
  const nlPath = doc.getElementById('nl-local-path');
  nlPath.value = '/mnt/unraid';
  scheduled.length = 0;
  nlPath.oninput();
  assert.equal(scheduled.length, 1);
  assert.equal(scheduled[0].ms, 400);
  scheduled[0].fn();
  await flushMicrotasks();
  assert.equal(doc.getElementById('nl-watch-enabled').disabled, false);
  assert.match(doc.getElementById('nl-watch-hint').innerHTML, /fuse\.shfs/);
  doc.getElementById('nl-watch-enabled').checked = true;
  requests.length = 0;
  await doc.getElementById('nl-create-btn').onclick({ currentTarget: doc.getElementById('nl-create-btn') });
  const postReq = requests.find(([u, m]) => u === '/admin/api/libraries' && m === 'POST');
  assert.ok(postReq);
  assert.equal(postReq[2].watchEnabled, true);
  assert.equal(/docker-compose|compose\.ya?ml/i.test(body.innerHTML + modalBody.innerHTML), false);
});

test('v4.5.1 Sources Tab CD2 Card: collapsed default, status badges, test connection mount points, mapping CRUD excluding union, and save', async () => {
  const watchHelpersSlice = extractSlice('  // --- Realtime Watch & CloudDrive2 Helpers ---', '  // --- Home View (/) ---');
  const sourcesSlice = extractSlice('  let sourcesRenderSeq = 0;', '  function openWebDAVModal(');

  const requests = [];
  const toasts = [];
  const { doc, makeContainer } = createFakeDOM();
  const body = makeContainer('admin-tab-body');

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
  ];

  const ctx = vm.createContext({
    document: doc,
    routeSeq: 1,
    state: { routeSeq: 1, adminTab: 'sources', auth: { authenticated: true, userId: 'u-admin', isAdmin: true } },
    currentUserId: () => 'u-admin',
    esc: (v) => String(v == null ? '' : v).replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;').replace(/"/g, '&quot;'),
    fmtTime: () => '2026-12-16 12:00',
    providerLabel: (p) => (p === 'local' ? '本地' : p),
    confirmModal: async () => true,
    openWebDAVModal: () => {},
    runAdminSubRender: async (_tab, _b, fn) => fn(),
    toast: (msg, kind = 'ok') => toasts.push({ msg, kind }),
    api: async (url, opts = {}) => {
      const method = (opts.method || 'GET').toUpperCase();
      requests.push([url, method, opts.body ? JSON.parse(JSON.stringify(opts.body)) : null]);
      if (url === '/admin/api/account') return { hasRefreshToken: true, hasAccessToken: true, updatedAt: '2026-12-16T12:00:00Z' };
      if (url === '/admin/api/webdav-accounts') return [];
      if (url === '/admin/api/cd2-watch' && method === 'GET') return initialCD2;
      if (url === '/admin/api/libraries') return libs;
      if (url === '/admin/api/cd2-watch/test' && method === 'POST') {
        return {
          status: 'ok',
          systemInfo: { isLogin: true, userName: 'cd2-tester', systemReady: true },
          mountPoints: [
            { sourceDir: '/115open/漫画', mountPoint: '/CloudNAS/115/漫画', isMounted: true, name: '115' },
            { sourceDir: '/115open/杂志', mountPoint: '/CloudNAS/115/杂志', isMounted: true, name: '115-mag' },
          ],
        };
      }
      if (url === '/admin/api/cd2-watch' && method === 'PUT') {
        return {
          enabled: Boolean(opts.body.enabled),
          baseUrl: opts.body.baseUrl,
          insecureTls: Boolean(opts.body.insecureTls),
          hasToken: !opts.body.clearToken,
          mappings: opts.body.mappings,
          status: { state: 'connecting', enabled: Boolean(opts.body.enabled), connected: false, eventsReceived: 42, lastError: '' },
        };
      }
      return {};
    },
  });

  vm.runInNewContext(`${watchHelpersSlice}\n${sourcesSlice}\nthis.renderAdminSources = renderAdminSources;`, ctx);
  await ctx.renderAdminSources(body);

  // 1. Collapsed <details class="card"> by default even when enabled=true, with status badge + events count + guide link
  const card = doc.getElementById('admin-cd2-watch-card');
  assert.ok(card && card.tagName === 'DETAILS');
  assert.equal(card.open, false, 'CD2 card must stay collapsed by default');
  assert.equal(doc.getElementById('cd2-status-badge').textContent, '已连接');
  assert.match(doc.getElementById('cd2-events-badge').textContent, /42/);
  assert.match(body.innerHTML, /https:\/\/malpha\.cc\/guide\/realtime-watch#clouddrive2/);
  assert.equal(/docker-compose|compose\.ya?ml/i.test(body.innerHTML), false);
  assert.equal(doc.getElementById('cd2-token').value, '', 'plaintext token must NEVER be echoed');
  assert.match(doc.getElementById('cd2-token').placeholder, /已保存，留空保留现有/);
  assert.equal(doc.getElementById('cd2-last-error').hidden, false);

  // 2. Physical library dropdown excludes union libraries
  const libSelects = doc.getElementById('cd2-mappings-list').querySelectorAll('.cd2-map-library');
  assert.equal(libSelects.length, 1);
  const optValues = libSelects[0]._options.map((o) => o.value);
  assert.ok(optValues.includes('lib-115') && optValues.includes('lib-local'));
  assert.equal(optValues.includes('lib-union'), false, 'union library must be filtered out of CD2 mapping dropdown');

  // 3. Test Connection displays CD2 user + mount points (sourceDir -> mountPoint) and quick-fills prefix
  await doc.getElementById('cd2-test-btn').onclick();
  const testCall = requests.find(([u, m]) => u === '/admin/api/cd2-watch/test' && m === 'POST');
  assert.ok(testCall);
  const testRes = doc.getElementById('cd2-test-result');
  assert.equal(testRes.hidden, false);
  assert.match(testRes.innerHTML, /cd2-tester/);
  assert.match(testRes.innerHTML, /\/115open\/漫画/);
  assert.match(testRes.innerHTML, /\/CloudNAS\/115\/漫画/);

  // 4. Add mapping row, fill second mount point, delete first row, and save via PUT /admin/api/cd2-watch
  doc.getElementById('cd2-add-mapping-btn').onclick();
  assert.equal(doc.getElementById('cd2-mappings-list').querySelectorAll('.cd2-map-prefix').length, 2);
  const fillBtns = testRes.querySelectorAll('button[data-cd2-fill-prefix]');
  fillBtns[1].onclick(); // fills /115open/杂志 into empty second row
  const prefixesAfterFill = doc.getElementById('cd2-mappings-list').querySelectorAll('.cd2-map-prefix');
  const libsAfterFill = doc.getElementById('cd2-mappings-list').querySelectorAll('.cd2-map-library');
  assert.equal(prefixesAfterFill[1].value, '/115open/杂志');
  libsAfterFill[1].value = 'lib-local';

  // Delete first row
  doc.getElementById('cd2-mappings-list').querySelectorAll('.cd2-map-del')[0].onclick();
  assert.equal(doc.getElementById('cd2-mappings-list').querySelectorAll('.cd2-map-prefix').length, 1);
  assert.equal(doc.getElementById('cd2-mappings-list').querySelectorAll('.cd2-map-prefix')[0].value, '/115open/杂志');

  // Save & Apply
  doc.getElementById('cd2-token').value = 'new-secret-tok';
  requests.length = 0;
  await doc.getElementById('cd2-save-btn').onclick();
  const putCall = requests.find(([u, m]) => u === '/admin/api/cd2-watch' && m === 'PUT');
  assert.ok(putCall);
  assert.deepEqual(putCall[2], {
    enabled: true,
    baseUrl: 'http://127.0.0.1:19798',
    insecureTls: false,
    clearToken: false,
    token: 'new-secret-tok',
    mappings: [{ cd2Prefix: '/115open/杂志', libraryId: 'lib-local' }],
  });
  assert.equal(doc.getElementById('cd2-token').value, '', 'token input must be cleared immediately after save');
  assert.equal(doc.getElementById('cd2-status-badge').textContent, '连接中');
  assert.equal(doc.getElementById('cd2-last-error').hidden, true);
});

test('v4.5.1 R2-P1-1: bindLocalWatchField flushes in-flight/debounced probe before create/edit submit and restores button on error', async () => {
  const actionMenuSlice = extractSlice('  // --- Action Menus ---', '  // --- Navigation ---');
  const watchHelpersSlice = extractSlice('  // --- Realtime Watch & CloudDrive2 Helpers ---', '  // --- Home View (/) ---');
  const libSlice = extractSlice('  async function renderAdminLibraries(', '  async function browse115Drawer(');

  const libraries = [
    { id: 'lib-edit-race', name: '编辑竞态库', providerType: 'local', rootPath: '/data/ext4-live', enabled: true, watchEnabled: true, seriesCount: 1, bookCount: 2, comicBytes: 10 },
  ];

  const requests = [];
  const scheduled = [];
  let pendingProbeResolve = null;
  let failNextPost = false;
  const { doc, makeContainer } = createFakeDOM();
  const body = makeContainer('admin-body');
  const modalBody = makeContainer('modal-body');
  const modalFoot = makeContainer('modal-foot');

  const ctx = vm.createContext({
    document: doc,
    window: { addEventListener() {}, removeEventListener() {} },
    navigator: { userAgent: 'Mozilla/5.0' },
    location: { pathname: '/admin', search: '?tab=libraries' },
    CSS: { escape: (v) => String(v) },
    routeSeq: 1,
    state: { routeSeq: 1, auth: { userId: 'u-admin', isAdmin: true }, libraries: [], extMetaBatchSubmitting: false, adminTab: 'libraries' },
    currentUserId: () => 'u-admin',
    esc: (v) => String(v == null ? '' : v).replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;').replace(/"/g, '&quot;'),
    fmtBytes: () => '0 B',
    fmtTime: () => '-',
    providerLabel: (p) => p,
    formatScheduleSummary: () => '',
    extNormalizeChain: () => [],
    openLibraryChainModal: () => {},
    openBatchMaintModal: () => {},
    confirmModal: async () => true,
    toast: () => {},
    navigate: () => {},
    closeModal: () => {},
    setTimeout: (fn, ms) => {
      const t = { fn, ms, cleared: false };
      scheduled.push(t);
      return t;
    },
    clearTimeout: (t) => { if (t) t.cleared = true; },
    openModal: (cfg) => {
      modalBody.innerHTML = cfg.bodyHTML || '';
      modalFoot.innerHTML = cfg.footHTML || '';
      if (cfg.onMount) cfg.onMount(modalBody);
    },
    api: async (url, opts = {}) => {
      const method = (opts.method || 'GET').toUpperCase();
      requests.push([url, method, opts.body ? JSON.parse(JSON.stringify(opts.body)) : null]);
      if (url === '/admin/api/libraries' && method === 'GET') return libraries;
      if (url === '/admin/api/webdav-accounts') return [];
      if (url === '/admin/api/schedules') return { timezone: 'UTC', schedules: {} };
      if (url === '/admin/api/sweep-prefs') return { prefs: {} };
      if (url === '/admin/api/metadata/overview') return { sources: [], libraryChains: {} };
      if (url === '/admin/api/localfs/probe' && method === 'POST') {
        if (opts.body.path === '/data/ext4-live') {
          return new Promise((resolve) => { pendingProbeResolve = resolve; });
        }
        if (opts.body.path === '/mnt/smb-unsup') {
          return { kind: 'network_smb', fsType: 'cifs', watchSupported: false, reason: 'SMB 不支持本地监听' };
        }
        return { kind: 'local_native', fsType: 'ext4', watchSupported: true };
      }
      if (url === '/admin/api/libraries' && method === 'POST' && failNextPost) {
        failNextPost = false;
        throw new Error('模拟创建失败');
      }
      return {};
    },
  });

  vm.runInNewContext(`${actionMenuSlice}\n${watchHelpersSlice}\n${libSlice}\nthis.renderAdminLibraries = renderAdminLibraries;`, ctx);
  await ctx.renderAdminLibraries(body);

  // 1. Edit modal: clicking #el-save while immediate probe is still in-flight MUST await flush() and preserve watchEnabled=true
  requests.length = 0;
  body.querySelector('button[data-lib-edit]').onclick();
  assert.equal(doc.getElementById('el-watch-enabled').disabled, true, 'checkbox must stay disabled while probe is in-flight');
  assert.ok(pendingProbeResolve, 'expected immediate probe in-flight');
  const saveBtn = doc.getElementById('el-save');
  const savePromise = saveBtn.onclick();
  await flushMicrotasks();
  assert.equal(saveBtn.disabled, true);
  assert.equal(requests.some(([u, m]) => u.startsWith('/admin/api/libraries/') && m === 'PUT'), false, 'PUT must wait for in-flight probe flush()');

  pendingProbeResolve({ kind: 'local_native', fsType: 'ext4', watchSupported: true });
  pendingProbeResolve = null;
  await savePromise;
  const editPut = requests.find(([u, m]) => u === '/admin/api/libraries/lib-edit-race' && m === 'PUT');
  assert.ok(editPut);
  assert.equal(editPut[2].watchEnabled, true, 'edit save must flush in-flight probe so watchEnabled=true is not clobbered to false');

  // 2. Create modal: user checks watchEnabled=true on supported path, switches path to unsupported SMB,
  //    and clicks Create WITHIN 400ms debounce window -> checkbox disables immediately, flush() cancels timer & probes SMB, submits watchEnabled=false.
  doc.getElementById('lib-create-open-btn').onclick();
  const provSel = doc.getElementById('nl-provider');
  provSel.value = 'local';
  provSel.onchange();
  doc.getElementById('nl-name').value = '竞态新库';
  const nlPath = doc.getElementById('nl-local-path');
  nlPath.value = '/data/ext4-ok';
  await nlPath.onchange();
  assert.equal(doc.getElementById('nl-watch-enabled').disabled, false);
  doc.getElementById('nl-watch-enabled').checked = true;
  doc.getElementById('nl-watch-enabled').onchange();

  // Switch path to unsupported SMB and trigger 400ms debounced oninput WITHOUT running the timer
  scheduled.length = 0;
  requests.length = 0;
  nlPath.value = '/mnt/smb-unsup';
  nlPath.oninput();
  assert.equal(doc.getElementById('nl-watch-enabled').disabled, true, 'trigger() must immediately disable checkbox during 400ms debounce');
  assert.equal(scheduled.length, 1);
  assert.equal(scheduled[0].ms, 400);

  // First test error recovery: POST fails -> button re-enables with original text
  failNextPost = true;
  const createBtn = doc.getElementById('nl-create-btn');
  await createBtn.onclick({ currentTarget: createBtn });
  assert.equal(scheduled[0].cleared, true, 'flush() must cancel pending 400ms debounce timer');
  assert.equal(createBtn.disabled, false, 'finally must restore createBtn.disabled on error');
  assert.equal(createBtn.textContent, '创建书库', 'finally must restore createBtn.textContent on error');
  const failedPost = requests.find(([u, m]) => u === '/admin/api/libraries' && m === 'POST');
  assert.ok(failedPost);
  assert.equal(failedPost[2].watchEnabled, false, 'flushed probe on /mnt/smb-unsup must force watchEnabled=false');
});

test('v4.5.1 R2-P2-1: openSweepModal refreshes cards after partial watch failure or failed sweep, and data-lib-edit reads live libByID', async () => {
  const actionMenuSlice = extractSlice('  // --- Action Menus ---', '  // --- Navigation ---');
  const watchHelpersSlice = extractSlice('  // --- Realtime Watch & CloudDrive2 Helpers ---', '  // --- Home View (/) ---');
  const libSlice = extractSlice('  async function renderAdminLibraries(', '  async function browse115Drawer(');

  const libraries = [
    { id: 'lib-a', name: '本地库A', providerType: 'local', rootPath: '/data/a', enabled: true, watchEnabled: false, seriesCount: 1, bookCount: 1, comicBytes: 10 },
    { id: 'lib-b', name: '本地库B', providerType: 'local', rootPath: '/data/b', enabled: true, watchEnabled: false, seriesCount: 1, bookCount: 1, comicBytes: 10 },
  ];

  const requests = [];
  let sweepShouldFail = true;
  let failPutLibB = false;
  let librariesGetCount = 0;
  let deferNextLibrariesGet = false;
  let resolveDeferredGet = null;
  const { doc, makeContainer } = createFakeDOM();
  const body = makeContainer('admin-body');
  const modalBody = makeContainer('modal-body');
  const modalFoot = makeContainer('modal-foot');

  const ctx = vm.createContext({
    document: doc,
    window: { addEventListener() {}, removeEventListener() {} },
    navigator: { userAgent: 'Mozilla/5.0' },
    location: { pathname: '/admin', search: '?tab=libraries' },
    CSS: { escape: (v) => String(v) },
    routeSeq: 1,
    state: { routeSeq: 1, auth: { userId: 'u-admin', isAdmin: true }, libraries: [{ id: 'stale' }], extMetaBatchSubmitting: false, adminTab: 'libraries' },
    currentUserId: () => 'u-admin',
    esc: (v) => String(v == null ? '' : v).replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;').replace(/"/g, '&quot;'),
    fmtBytes: () => '0 B',
    fmtTime: () => '-',
    providerLabel: (p) => p,
    formatScheduleSummary: () => '',
    extNormalizeChain: () => [],
    openLibraryChainModal: () => {},
    openBatchMaintModal: () => {},
    confirmModal: async () => true,
    toast: () => {},
    navigate: () => {},
    closeModal: () => {},
    setTimeout,
    clearTimeout,
    openModal: (cfg) => {
      modalBody.innerHTML = cfg.bodyHTML || '';
      modalFoot.innerHTML = cfg.footHTML || '';
      if (cfg.onMount) cfg.onMount(modalBody);
    },
    api: async (url, opts = {}) => {
      const method = (opts.method || 'GET').toUpperCase();
      requests.push([url, method, opts.body ? JSON.parse(JSON.stringify(opts.body)) : null]);
      if (url === '/admin/api/libraries' && method === 'GET') {
        librariesGetCount += 1;
        if (deferNextLibrariesGet) {
          deferNextLibrariesGet = false;
          return new Promise((resolve) => { resolveDeferredGet = () => resolve(libraries.map((x) => ({ ...x }))); });
        }
        return libraries.map((x) => ({ ...x }));
      }
      if (url === '/admin/api/webdav-accounts') return [];
      if (url === '/admin/api/schedules') return { timezone: 'UTC', schedules: {} };
      if (url === '/admin/api/sweep-prefs') return { prefs: {} };
      if (url === '/admin/api/metadata/overview') return { sources: [], libraryChains: {} };
      if (url === '/admin/api/localfs/probe' && method === 'POST') {
        return { kind: 'local_native', fsType: 'ext4', watchSupported: true };
      }
      if (url === '/admin/api/libraries/lib-a' && method === 'PUT') {
        libraries[0].watchEnabled = Boolean(opts.body.watchEnabled);
        return libraries[0];
      }
      if (url === '/admin/api/libraries/lib-b' && method === 'PUT') {
        if (failPutLibB) throw new Error('lib-b 保存失败');
        libraries[1].watchEnabled = Boolean(opts.body.watchEnabled);
        return libraries[1];
      }
      if (url === '/admin/api/libraries/sweep' && method === 'POST') {
        if (sweepShouldFail) return { started: 0, alreadyQueued: 0, failed: 1, prefs: {} };
        return { started: 1, alreadyQueued: 0, failed: 0, prefs: {} };
      }
      return {};
    },
  });

  vm.runInNewContext(`${actionMenuSlice}\n${watchHelpersSlice}\n${libSlice}\nthis.renderAdminLibraries = renderAdminLibraries;`, ctx);
  await ctx.renderAdminLibraries(body);
  assert.equal(librariesGetCount, 1);

  // 1. Single sweep: watchEnabled PUT succeeds, then submitSweep returns false ->
  //    state.libraries cleared, refreshLibraries triggered, and pre-repaint data-lib-edit reads live libByID!
  deferNextLibrariesGet = true;
  body.querySelector('button[data-lib-sweep="lib-a"]').onclick();
  await flushMicrotasks();
  const sweepCb = doc.getElementById('sweep-watch-enabled');
  sweepCb.checked = true;
  sweepCb.onchange();
  await doc.getElementById('sweep-start-btn').onclick();
  assert.equal(ctx.state.libraries.length, 0, 'state.libraries must be cleared when watchEnabled persisted');
  assert.equal(librariesGetCount, 2, 'refreshLibraries must be triggered when sweep fails after watchEnabled update');

  // Before the deferred refresh completes, clicking the old data-lib-edit button (whose attribute JSON still has watchEnabled:false)
  // MUST read the live libByID snapshot (watchEnabled:true)!
  const oldEditA = body.querySelectorAll('button[data-lib-edit]').find((b) => JSON.parse(b.getAttribute('data-lib-edit')).id === 'lib-a');
  assert.equal(JSON.parse(oldEditA.getAttribute('data-lib-edit')).watchEnabled, false, 'DOM attribute snapshot is stale');
  oldEditA.onclick();
  await flushMicrotasks();
  assert.equal(doc.getElementById('el-watch-enabled').checked, true, 'data-lib-edit must read live libByID entry rather than stale attribute JSON');

  // Finish deferred refresh and verify 实时监控 badge now appears on card A
  resolveDeferredGet();
  await flushMicrotasks(20);
  assert.equal((body.innerHTML.match(/>实时监控<\/span>/g) || []).length, 1);

  // 2. Batch sweep partial watchEnabled failure: lib-a updates (true->false), lib-b fails ->
  //    err.updatedCount=1 triggers state.libraries=[] and refreshLibraries(), sweep is NOT called.
  ctx.state.libraries = [{ id: 'stale-again' }];
  libraries[0].watchEnabled = false;
  libraries[1].watchEnabled = false;
  await ctx.renderAdminLibraries(body);
  const getsBeforeBatch = librariesGetCount;

  // Select both lib-a and lib-b
  body.querySelectorAll('input[data-lib-select]').forEach((box) => {
    box.checked = true;
    box.onchange();
  });
  failPutLibB = true;
  requests.length = 0;
  doc.getElementById('lib-batch-sweep').onclick();
  await flushMicrotasks();
  const batchCb = doc.getElementById('sweep-watch-enabled');
  batchCb.checked = true;
  batchCb.onchange();
  await doc.getElementById('sweep-start-btn').onclick();
  await flushMicrotasks(20);

  assert.equal(ctx.state.libraries.length, 0, 'finally must clear state.libraries after partial watchEnabled update');
  assert.equal(librariesGetCount, getsBeforeBatch + 1, 'partial applySweepWatchChanges failure with updatedCount>0 must call refreshLibraries');
  assert.equal(requests.some(([u]) => u === '/admin/api/libraries/sweep'), false, 'sweep must not submit after watchEnabled error');
});

test('v4.5.1 R2-P2-2 & R2-Nit-1: CD2 token/clearToken mutual exclusion and load-failure disables save button', async () => {
  const watchHelpersSlice = extractSlice('  // --- Realtime Watch & CloudDrive2 Helpers ---', '  // --- Home View (/) ---');
  const sourcesSlice = extractSlice('  let sourcesRenderSeq = 0;', '  function openWebDAVModal(');

  const requests = [];
  const { doc, makeContainer } = createFakeDOM();
  const body = makeContainer('admin-tab-body');

  let failCD2Get = false;
  const ctx = vm.createContext({
    document: doc,
    routeSeq: 1,
    state: { routeSeq: 1, adminTab: 'sources', auth: { authenticated: true, userId: 'u-admin', isAdmin: true } },
    currentUserId: () => 'u-admin',
    esc: (v) => String(v == null ? '' : v).replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;').replace(/"/g, '&quot;'),
    fmtTime: () => '2026-12-16 12:00',
    providerLabel: (p) => p,
    confirmModal: async () => true,
    openWebDAVModal: () => {},
    runAdminSubRender: async (_tab, _b, fn) => fn(),
    toast: () => {},
    api: async (url, opts = {}) => {
      const method = (opts.method || 'GET').toUpperCase();
      requests.push([url, method, opts.body ? JSON.parse(JSON.stringify(opts.body)) : null]);
      if (url === '/admin/api/account') return { hasRefreshToken: true, hasAccessToken: true, updatedAt: '2026-12-16T12:00:00Z' };
      if (url === '/admin/api/webdav-accounts') return [];
      if (url === '/admin/api/libraries') return [{ id: 'lib-115', name: '115主库', providerType: '115', enabled: true }];
      if (url === '/admin/api/cd2-watch' && method === 'GET') {
        if (failCD2Get) throw new Error('500 internal error');
        return {
          enabled: false,
          baseUrl: 'http://127.0.0.1:19798',
          insecureTls: false,
          hasToken: true,
          mappings: [],
          status: { state: 'disabled', eventsReceived: 0 },
        };
      }
      if (url === '/admin/api/cd2-watch' && method === 'PUT') {
        return {
          enabled: Boolean(opts.body.enabled),
          baseUrl: opts.body.baseUrl,
          insecureTls: Boolean(opts.body.insecureTls),
          hasToken: !opts.body.clearToken && Boolean(opts.body.token || true),
          mappings: opts.body.mappings,
          status: { state: 'disabled', eventsReceived: 0 },
        };
      }
      return {};
    },
  });

  vm.runInNewContext(`${watchHelpersSlice}\n${sourcesSlice}\nthis.renderAdminSources = renderAdminSources;`, ctx);

  // 1. R2-P2-2: #cd2-token and #cd2-clear-token mutual exclusion & save override
  await ctx.renderAdminSources(body);
  const tokInput = doc.getElementById('cd2-token');
  const clearCb = doc.getElementById('cd2-clear-token');
  const saveBtn = doc.getElementById('cd2-save-btn');
  assert.equal(saveBtn.disabled, false);

  // Typing non-empty token unchecks clearCb
  clearCb.checked = true;
  tokInput.value = 'typed-token';
  tokInput.oninput();
  assert.equal(clearCb.checked, false, 'non-empty token input must uncheck #cd2-clear-token');

  // Checking clearCb clears token input
  clearCb.checked = true;
  clearCb.onchange();
  assert.equal(tokInput.value, '', 'checking #cd2-clear-token must clear #cd2-token');

  // Even if both are set programmatically without events, saveBtn forces clearToken=false and sends token
  tokInput.value = 'override-token';
  clearCb.checked = true;
  requests.length = 0;
  await saveBtn.onclick();
  const putCall = requests.find(([u, m]) => u === '/admin/api/cd2-watch' && m === 'PUT');
  assert.ok(putCall);
  assert.equal(putCall[2].clearToken, false, 'non-empty rawToken must force clearToken=false on save');
  assert.equal(putCall[2].token, 'override-token', 'non-empty rawToken must be sent in payload.token');

  // 2. R2-Nit-1: GET /admin/api/cd2-watch failure (cd2Cfg === null) displays error and disables #cd2-save-btn
  failCD2Get = true;
  requests.length = 0;
  await ctx.renderAdminSources(body);
  const errBox = doc.getElementById('cd2-last-error');
  const disabledSave = doc.getElementById('cd2-save-btn');
  assert.equal(errBox.hidden, false, 'load failure must unhide #cd2-last-error');
  assert.match(errBox.textContent, /读取 CloudDrive2 配置失败，请刷新页面后重试/);
  assert.equal(disabledSave.disabled, true, 'load failure must disable #cd2-save-btn to prevent overwriting saved config');
  requests.length = 0;
  await disabledSave.onclick();
  assert.equal(requests.some(([u, m]) => u === '/admin/api/cd2-watch' && m === 'PUT'), false, 'disabled save button must not issue PUT');
});
