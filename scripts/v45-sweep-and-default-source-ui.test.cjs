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

async function flushMicrotasks(n = 6) {
  for (let i = 0; i < n; i++) await Promise.resolve();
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
    attrs.set(m[1].toLowerCase(), m[2] !== undefined ? decodeHTML(m[2]) : (m[3] !== undefined ? decodeHTML(m[3]) : (m[4] !== undefined ? decodeHTML(m[4]) : '')));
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
          for (let i = stack.length - 1; i >= 0; i--) {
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
        for (let i = stack.length - 1; i >= 0; i--) {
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
        textContent: '',
        placeholder: attrs.get('placeholder') || '',
        title: attrs.get('title') || '',
        _options: [],
        _hasSelectedOption: false,
        _listeners: new Map(),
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
        addEventListener(type, fn) {
          const list = this._listeners.get(type) || [];
          list.push(fn);
          this._listeners.set(type, list);
        },
        querySelectorAll(sel) { return queryOnList(elements, sel); },
        querySelector(sel) { return queryOnList(elements, sel)[0] || null; },
        contains() { return false; },
        closest() { return null; },
        classList: {
          contains(name) { return (attrs.get('class') || '').split(/\s+/).includes(name); },
          toggle(name, enabled) {
            const set = new Set((attrs.get('class') || '').split(/\s+/).filter(Boolean));
            if (enabled) set.add(name);
            else set.delete(name);
            attrs.set('class', Array.from(set).join(' '));
          },
        },
      };
      if (tag === 'select') stack.push(el);
      elements.push(el);
    }
    return elements;
  }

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
        for (const el of this._elements) {
          if (el.tagName === 'SELECT') {
            let selHTML = '';
            Object.defineProperty(el, 'innerHTML', {
              get() { return selHTML; },
              set(v) {
                selHTML = String(v || '');
                const parsed = parseElements(`<select>${selHTML}</select>`, this);
                const innerSel = parsed[0];
                if (innerSel) {
                  el._options = innerSel._options;
                  el._hasSelectedOption = innerSel._hasSelectedOption;
                  if (el._options.length > 0) {
                    el.value = innerSel._hasSelectedOption ? innerSel.value : el._options[0].value;
                  }
                }
              },
              configurable: true,
            });
          } else if (el.tagName === 'DIV') {
            let divHTML = '';
            Object.defineProperty(el, 'innerHTML', {
              get() { return divHTML; },
              set(v) {
                divHTML = String(v || '');
                const parsed = parseElements(divHTML, box);
                for (const old of el._subElements || []) old.isConnected = false;
                el._subElements = parsed;
                box._elements = box._elements.filter((x) => !x._subParent || x._subParent !== el);
                for (const p of parsed) {
                  p._subParent = el;
                  box._elements.push(p);
                }
              },
              configurable: true,
            });
            el.querySelectorAll = (sel) => queryOnList(el._subElements || [], sel);
            el.querySelector = (sel) => queryOnList(el._subElements || [], sel)[0] || null;
          }
        }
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
      for (let i = containers.length - 1; i >= 0; i--) {
        const c = containers[i];
        if (c.id === id) return c;
        for (let j = c._elements.length - 1; j >= 0; j--) {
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

test('F2: openBangumiMatchModal orders sources by library metadata chain, selects first ready source, and avoids wasted Bangumi search', async () => {
  const stripSlice = extractSlice('  function stripArchiveExt(raw) {', '  function openBangumiMatchModal(seriesID, detail) {');
  const modalSlice = extractSlice('  function openBangumiMatchModal(seriesID, detail) {', '  // --- Metadata Edit Modal ---');

  const runCase = async ({ detail, overview }) => {
    const { doc, makeContainer } = createFakeDOM();
    const modalHead = makeContainer('modal-subhead');
    const modalBody = makeContainer('modal-body');
    const requests = [];
    const ctx = vm.createContext({
      document: doc,
      routeSeq: 1,
      state: { taxonomies: { loaded: true }, extSourceNames: {} },
      esc: (v) => String(v == null ? '' : v).replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;').replace(/"/g, '&quot;'),
      bgmScoreBreakdownHTML: () => '',
      bumpCoverVersion: () => {},
      toast: () => {},
      closeModal: () => {},
      renderSeriesDetail: () => {},
      confirmModal: async () => true,
      openModal: (cfg) => {
        modalHead.innerHTML = cfg.subheadHTML || '';
        modalBody.innerHTML = cfg.bodyHTML || '';
        cfg.onMount(modalBody);
      },
      api: async (url) => {
        requests.push(url);
        if (url === '/admin/api/metadata/overview') return overview;
        if (url.includes('/metadata/candidates')) {
          return { sourceId: 'ext-gallery', candidates: [{ sourceId: 'ext-gallery', entryId: '42', title: 'External Match' }] };
        }
        if (url.includes('/bangumi/candidates')) {
          return { parsed: { candidates: [] }, candidates: [{ id: 100, name: 'BGM Match', nameCn: 'BGM 命中' }] };
        }
        return {};
      },
    });
    vm.runInNewContext(`${stripSlice}\n${modalSlice}\nthis.openBangumiMatchModal = openBangumiMatchModal;`, ctx);
    ctx.openBangumiMatchModal('ser-1', detail);
    await flushMicrotasks();
    return { doc, requests, modalBody };
  };

  const baseSources = [
    { id: 'ext-gallery', name: '社区离线图库', kind: 'offline_sqlite', schemaType: 'gallery_v1', enabled: true, ready: true },
    { id: 'ext-other', name: '备用离线库', kind: 'offline_sqlite', schemaType: 'mangaalpha_meta_v2', enabled: true, ready: true },
    { id: 'ext-unready', name: '未就绪源', kind: 'offline_sqlite', schemaType: 'gallery_v1', enabled: true, ready: false },
  ];

  // 1. Library chain binds ONLY ext-gallery (no bangumi): ext-gallery is first & selected; zero Bangumi requests!
  {
    const { doc, requests } = await runCase({
      detail: { originalName: '同人志测试.cbz', series: { id: 'ser-1', libraryId: 'lib-gallery' }, rawMeta: {} },
      overview: {
        sources: baseSources,
        libraryChains: { 'lib-gallery': [{ sourceId: 'ext-gallery', enabled: true }] },
      },
    });
    const sel = doc.getElementById('bgm-source-select');
    assert.equal(sel.value, 'ext-gallery');
    assert.deepEqual(sel._options.map((o) => o.value), ['ext-gallery', 'bangumi', 'ext-other']);
    assert.match(sel.innerHTML, /<optgroup label="当前书库顺延链">[\s\S]*value="ext-gallery"[\s\S]*<\/optgroup><optgroup label="其他可用源">[\s\S]*value="bangumi"[\s\S]*value="ext-other"[\s\S]*<\/optgroup>/);
    assert.equal(doc.getElementById('bgm-auto-btn').style.display, 'none');
    assert.equal(requests.some((u) => u.includes('/bangumi/candidates')), false, 'must not trigger Bangumi search when ext-gallery is default');
    assert.ok(requests.some((u) => u.includes('/metadata/candidates?sourceId=ext-gallery&q=')));
  }

  // 2. Multi-source chain [ext-other, bangumi]: ordered as chain, defaults to ext-other, ext-gallery under 其他可用源
  {
    const { doc, requests } = await runCase({
      detail: { originalName: '多源测试', series: { id: 'ser-1', libraryId: 'lib-multi' }, rawMeta: {} },
      overview: {
        sources: baseSources,
        libraryChains: { 'lib-multi': ['ext-unready', 'ext-other', 'bangumi'] },
      },
    });
    const sel = doc.getElementById('bgm-source-select');
    assert.equal(sel.value, 'ext-other');
    assert.deepEqual(sel._options.map((o) => o.value), ['ext-other', 'bangumi', 'ext-gallery']);
    assert.ok(requests.some((u) => u.includes('/metadata/candidates?sourceId=ext-other')));

    // Switching manually to bangumi restores auto button and searches bangumi
    requests.length = 0;
    sel.value = 'bangumi';
    await sel.onchange();
    assert.equal(doc.getElementById('bgm-auto-btn').style.display, '');
    assert.ok(requests.some((u) => u.includes('/bangumi/candidates')));
  }

  // 3. Default library (no custom chain) gracefully falls back to bangumi first & selected
  {
    const { doc, requests } = await runCase({
      detail: { originalName: '默认链测试', series: { id: 'ser-1', libraryId: 'lib-default' }, rawMeta: {} },
      overview: {
        sources: baseSources,
        libraryChains: {},
      },
    });
    const sel = doc.getElementById('bgm-source-select');
    assert.equal(sel.value, 'bangumi');
    assert.equal(sel._options[0].value, 'bangumi');
    assert.ok(requests.some((u) => u.includes('/bangumi/candidates')));
  }
});

test('F3: Admin Libraries sweep modal (1A/2A/3A/4A), remembered fast-path, batch sweep, edit sweep prefs, and pipeline trigger badge', async () => {
  const actionMenuSlice = extractSlice('  // --- Action Menus ---', '  // --- Navigation ---');
  const libSlice = extractSlice('  async function renderAdminLibraries(', '  async function browse115Drawer(');
  const jobsSlice = extractSlice('  function paintAdminJobs(', '  // --- Admin Cache & Settings Tab ---');

  const libraries = [
    { id: 'lib-local', name: '本地库', providerType: 'local', rootPath: '/local', enabled: true, seriesCount: 10, bookCount: 20, comicBytes: 1000 },
    { id: 'lib-remote', name: '115网盘库', providerType: '115', rootCid: '999', enabled: true, seriesCount: 30, bookCount: 50, comicBytes: 5000 },
    {
      id: 'lib-union-sched', name: '有定时联合库', providerType: 'union', enabled: true, seriesCount: 40, bookCount: 70, comicBytes: 6000,
      unionLayers: [
        { memberLibraryId: 'sub-loc-1', memberLibraryName: '本地层1', providerType: 'local' },
        { memberLibraryId: 'sub-115-1', memberLibraryName: '网盘层1', providerType: '115' },
      ],
    },
    { id: 'sub-loc-1', name: '本地层1', providerType: 'local', rootPath: '/u1', enabled: true, unionParentId: 'lib-union-sched', unionPriority: 0 },
    { id: 'sub-115-1', name: '网盘层1', providerType: '115', rootCid: '101', enabled: true, unionParentId: 'lib-union-sched', unionPriority: 1 },
    {
      id: 'lib-union-fresh', name: '无定时联合库', providerType: 'union', enabled: true, seriesCount: 12, bookCount: 24, comicBytes: 2000,
      unionLayers: [
        { memberLibraryId: 'sub-loc-2', memberLibraryName: '本地层2', providerType: 'local' },
        { memberLibraryId: 'sub-wd-2', memberLibraryName: 'WebDAV层2', providerType: 'webdav', webdavAccountName: 'NAS' },
      ],
    },
    { id: 'sub-loc-2', name: '本地层2', providerType: 'local', rootPath: '/u2', enabled: true, unionParentId: 'lib-union-fresh', unionPriority: 0 },
    { id: 'sub-wd-2', name: 'WebDAV层2', providerType: 'webdav', webdavAccountName: 'NAS', rootPath: '/wd', enabled: true, unionParentId: 'lib-union-fresh', unionPriority: 1 },
  ];

  const schedules = {
    'lib-union-sched': { libraryId: 'lib-union-sched', enabled: true, frequency: 'daily', timeOfDay: '03:00', scanMemberLibraryIds: ['sub-115-1'], autoBangumi: true, autoCoverLimit: 0 },
  };
  let sweepPrefs = {};
  const requests = [];
  const toasts = [];
  const navigated = [];
  const { doc, makeContainer } = createFakeDOM();
  const body = makeContainer('admin-body');
  const modalBody = makeContainer('modal-body');
  const modalFoot = makeContainer('modal-foot');
  let modalOpenCount = 0;
  let lastModalTitle = '';

  const ctx = vm.createContext({
    document: doc,
    window: { addEventListener() {}, removeEventListener() {}, matchMedia: () => ({ matches: false }) },
    navigator: { userAgent: 'Mozilla/5.0' },
    location: { pathname: '/admin', search: '?tab=libraries' },
    history: { replaceState() {} },
    localStorage: { getItem: () => null, setItem() {} },
    URLSearchParams,
    CSS: { escape: (v) => String(v) },
    routeSeq: 1,
    state: { routeSeq: 1, auth: { userId: 'u-admin', isAdmin: true }, libraries: [], extMetaBatchSubmitting: false, adminTab: 'libraries' },
    currentUserId: () => 'u-admin',
    esc: (v) => String(v == null ? '' : v).replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;').replace(/"/g, '&quot;'),
    fmtBytes: (n) => `${n || 0} B`,
    fmtTime: (t) => String(t || '-'),
    providerLabel: (p, w) => (p === 'local' ? '本地' : (p === 'webdav' ? `WebDAV (${w || ''})` : p)),
    formatScheduleSummary: () => '',
    pipelineStageLabel: (s) => s,
    extNormalizeChain: (v) => (Array.isArray(v) ? v : []),
    openLibraryChainModal: () => {},
    openBatchMaintModal: () => {},
    bumpCoverVersion: () => {},
    schedulePoll: () => {},
    stopPolling: () => {},
    jumpToSection: () => {},
    renderMaintJobRows: () => '',
    bindMaintCancelButtons: () => {},
    confirmModal: async () => true,
    toast: (msg, kind = 'ok') => toasts.push({ msg, kind }),
    navigate: (url) => navigated.push(url),
    closeModal: () => {},
    openModal: (cfg) => {
      modalOpenCount += 1;
      lastModalTitle = cfg.title || '';
      modalBody.innerHTML = cfg.bodyHTML || '';
      modalFoot.innerHTML = cfg.footHTML || '';
      if (cfg.onMount) cfg.onMount(modalBody);
    },
    api: async (url, opts = {}) => {
      const method = (opts.method || 'GET').toUpperCase();
      requests.push([url, method, opts.body ? JSON.parse(JSON.stringify(opts.body)) : null]);
      if (url === '/admin/api/libraries') return libraries;
      if (url === '/admin/api/webdav-accounts') return [];
      if (url === '/admin/api/schedules') return { timezone: 'Asia/Shanghai', schedules };
      if (url === '/admin/api/sweep-prefs') return { prefs: JSON.parse(JSON.stringify(sweepPrefs)) };
      if (url === '/admin/api/metadata/overview') return { sources: [], libraryChains: {} };
      if (url === '/admin/api/libraries/sweep' && method === 'POST') {
        const b = opts.body || {};
        if (b.remember) {
          for (const lid of b.libraryIds || []) {
            const ov = (b.overrides && b.overrides[lid]) || b.defaultOptions || {};
            sweepPrefs[lid] = {
              libraryId: lid,
              remembered: true,
              extractLocalCover: Boolean(ov.extractLocalCover),
              extractRemoteCover: Boolean(ov.extractRemoteCover),
              remoteCoverLimit: Number(ov.remoteCoverLimit) || 5,
              scanMemberLibraryIds: Array.isArray(ov.scanMemberLibraryIds) ? ov.scanMemberLibraryIds.slice() : [],
            };
          }
        }
        return { started: (b.libraryIds || []).length, alreadyQueued: 0, failed: 0, runIds: ['pl_1'], prefs: JSON.parse(JSON.stringify(sweepPrefs)) };
      }
      if (url.endsWith('/sweep-pref') && method === 'PUT') {
        const lid = decodeURIComponent(url.split('/')[4]);
        sweepPrefs[lid] = Object.assign({ libraryId: lid }, opts.body);
        return sweepPrefs[lid];
      }
      return {};
    },
  });

  vm.runInNewContext(`${actionMenuSlice}\n${libSlice}\n${jobsSlice}\nthis.renderAdminLibraries = renderAdminLibraries;\nthis.paintAdminJobs = paintAdminJobs;`, ctx);
  await ctx.renderAdminLibraries(body);

  // 1. Top batch bar has disabled 扫库 (0) and 单独操作 ▾ action-menu trigger initially
  const batchSweep = doc.getElementById('lib-batch-sweep');
  const standaloneBtn = doc.getElementById('lib-batch-standalone-btn');
  assert.equal(batchSweep.disabled, true);
  assert.equal(batchSweep.textContent, '扫库 (0)');
  assert.ok(standaloneBtn && standaloneBtn.classList.contains('action-menu-trigger'));
  assert.equal(standaloneBtn.disabled, true);
  assert.match(doc.getElementById('lib-batch-hint').textContent, /单独操作 ▾/);

  // 2. Pure local library sweep (4A): shows ONLY local cover option (no remote option), remember=true saves & skips modal next time!
  modalOpenCount = 0;
  body.querySelector('button[data-lib-sweep="lib-local"]').onclick();
  assert.equal(modalOpenCount, 1);
  assert.equal(lastModalTitle, '扫库选项 · 本地库');
  assert.ok(doc.getElementById('sweep-local'), 'local library must show local cover option');
  assert.equal(doc.getElementById('sweep-remote'), null, 'pure local library must NOT show remote cover option (4A)');
  doc.getElementById('sweep-local').checked = true;
  doc.getElementById('sweep-remember').checked = true;
  requests.length = 0;
  await doc.getElementById('sweep-start-btn').onclick();
  assert.deepEqual(requests[0], [
    '/admin/api/libraries/sweep', 'POST',
    {
      libraryIds: ['lib-local'],
      overrides: { 'lib-local': { scanMemberLibraryIds: [], extractLocalCover: true, extractRemoteCover: false, remoteCoverLimit: 5 } },
      defaultOptions: { scanMemberLibraryIds: [], extractLocalCover: true, extractRemoteCover: false, remoteCoverLimit: 5 },
      remember: true,
    },
  ]);
  assert.equal(navigated.at(-1), '/admin?tab=jobs&section=pipelines');

  // Second click on remembered local library bypasses modal directly!
  requests.length = 0;
  modalOpenCount = 0;
  await body.querySelector('button[data-lib-sweep="lib-local"]').onclick();
  assert.equal(modalOpenCount, 0, 'remembered library must not reopen sweep modal');
  assert.deepEqual(requests[0], ['/admin/api/libraries/sweep', 'POST', { libraryIds: ['lib-local'], useSaved: true }]);

  // 3. Pure remote library sweep (4A + 2A): shows ONLY remote option, limit hidden until checked, defaults to 5, unlimited -> -1
  modalOpenCount = 0;
  body.querySelector('button[data-lib-sweep="lib-remote"]').onclick();
  assert.equal(modalOpenCount, 1);
  assert.equal(doc.getElementById('sweep-local'), null, 'pure remote library must NOT show local cover option (4A)');
  const remCb = doc.getElementById('sweep-remote');
  const limWrap = doc.getElementById('sweep-remote-limit-wrap');
  const limInput = doc.getElementById('sweep-remote-limit');
  const unlimCb = doc.getElementById('sweep-remote-unlimited');
  assert.ok(remCb && limWrap && limInput && unlimCb);
  assert.equal(limWrap.style.display, 'none');
  assert.equal(limInput.value, '5');
  remCb.checked = true;
  remCb.onchange();
  assert.equal(limWrap.style.display, 'flex');
  unlimCb.checked = true;
  unlimCb.onchange();
  assert.equal(limInput.disabled, true);
  doc.getElementById('sweep-remember').checked = true;
  requests.length = 0;
  await doc.getElementById('sweep-start-btn').onclick();
  assert.equal(requests[0][2].overrides['lib-remote'].remoteCoverLimit, -1);
  assert.equal(requests[0][2].overrides['lib-remote'].extractRemoteCover, true);

  // 4. Union library with existing schedule borrows schedule scanMemberLibraryIds on first unremembered open (3A)
  body.querySelector('button[data-lib-sweep="lib-union-sched"]').onclick();
  assert.ok(doc.getElementById('sweep-local') && doc.getElementById('sweep-remote'), 'mixed union must show both local and remote cover options');
  const schedMembers = modalBody.querySelectorAll('.sweep-member-cb');
  assert.deepEqual(
    schedMembers.filter((cb) => cb.checked).map((cb) => cb.value),
    ['sub-115-1'],
    'unremembered union with schedule must borrow schedule scanMemberLibraryIds',
  );

  // 5. Union library without schedule defaults ONLY to local sub-library, never auto-checking WebDAV/115 (3A)
  body.querySelector('button[data-lib-sweep="lib-union-fresh"]').onclick();
  const freshMembers = modalBody.querySelectorAll('.sweep-member-cb');
  assert.deepEqual(
    freshMembers.filter((cb) => cb.checked).map((cb) => cb.value),
    ['sub-loc-2'],
    'unremembered union without schedule must default to local sub-libraries only',
  );

  // 6. Batch sweep: all selected remembered (lib-local + lib-remote) submits directly without modal!
  const selBox = (id, checked) => {
    const cb = body.querySelector(`input[data-lib-select="${id}"]`);
    cb.checked = checked;
    cb.onchange();
  };
  selBox('lib-local', true);
  selBox('lib-remote', true);
  assert.equal(batchSweep.disabled, false);
  assert.equal(batchSweep.textContent, '扫库 (2)');
  assert.equal(standaloneBtn.disabled, false);
  modalOpenCount = 0;
  requests.length = 0;
  await batchSweep.onclick();
  assert.equal(modalOpenCount, 0, 'batch sweep of all-remembered libraries must skip modal');
  assert.deepEqual(requests[0], ['/admin/api/libraries/sweep', 'POST', { libraryIds: ['lib-local', 'lib-remote'], useSaved: true }]);

  // Adding an unremembered union library opens the batch sweep modal
  selBox('lib-union-fresh', true);
  modalOpenCount = 0;
  batchSweep.onclick();
  assert.equal(modalOpenCount, 1, 'batch sweep with any unremembered top-level library must open modal');
  assert.match(lastModalTitle, /批量扫库选项（已选 3 个书库）/);

  // 7. Edit library modal exposes 手动扫库默认选项; unchecking remembered persists via PUT /sweep-pref so next 扫库 reopens modal!
  const localEditBtn = body.querySelectorAll('button[data-lib-edit]').find((b) => JSON.parse(b.getAttribute('data-lib-edit')).id === 'lib-local');
  localEditBtn.onclick();
  assert.ok(doc.getElementById('el-sweep-pref-section'));
  assert.equal(doc.getElementById('el-sweep-remember').checked, true);
  doc.getElementById('el-sweep-remember').checked = false;
  requests.length = 0;
  await doc.getElementById('el-save').onclick();
  assert.ok(requests.some(([u, m, b]) => u === '/admin/api/libraries/lib-local/sweep-pref' && m === 'PUT' && b.remembered === false));

  // Sub-library edit modal must NOT show sweep pref section
  const subEditBtn = body.querySelectorAll('button[data-lib-edit]').find((b) => JSON.parse(b.getAttribute('data-lib-edit')).id === 'sub-loc-1');
  subEditBtn.onclick();
  assert.equal(doc.getElementById('el-sweep-pref-section'), null);

  // 8. Jobs view renders '扫库' badge for triggerType='sweep'
  const jobsBody = makeContainer('jobs-body');
  ctx.paintAdminJobs(jobsBody, [
    { id: 'pl_sw', libraryId: 'lib-local', libraryName: '本地库', providerType: 'local', triggerType: 'sweep', stage: 'done', status: 'success', summary: '扫库完成' },
  ]);
  assert.match(jobsBody.innerHTML, />扫库<\/span>/);

  // 9. Nit-2: Selecting ONLY union sub-libraries (topTargets.length === 0) uses '已启动' toast prefix (not '已按记住的偏好启动')
  selBox('lib-local', false);
  selBox('lib-remote', false);
  selBox('lib-union-fresh', false);
  selBox('sub-loc-1', true);
  toasts.length = 0;
  requests.length = 0;
  await batchSweep.onclick();
  assert.equal(requests[0][0], '/admin/api/libraries/sweep');
  assert.deepEqual(requests[0][2].libraryIds, ['sub-loc-1']);
  assert.equal(toasts[0].msg, '已启动 1 个书库扫库', 'sub-library-only sweep must not claim saved top-level prefs');
});

test('R2-P1: 单独操作 ▾ action menu clamps within 360px viewport, handles Escape/outside/mutual-exclusion, keeps online checkbox open & remembers state', async () => {
  const actionMenuSlice = extractSlice('  // --- Action Menus ---', '  // --- Navigation ---');
  const libSlice = extractSlice('  async function renderAdminLibraries(', '  async function browse115Drawer(');

  // Part A: 360px viewport clamping, disabled trigger guard, click-outside, Escape, mutual exclusion, and non-item checkbox click staying open
  {
    const doc = {
      documentElement: { clientWidth: 360, clientHeight: 640 },
      body: { appendChild(panel) { panel.parentElement = this; } },
      activeElement: null,
    };
    const menuCtx = vm.createContext({ document: doc });
    vm.runInContext(actionMenuSlice, menuCtx);

    const makeMenu = (rect, { disabled = false, panelWidth = 260 } = {}) => {
      const menu = {
        parentElement: { getBoundingClientRect: () => ({ right: 348 }) },
        appendChild(panel) { panel.parentElement = this; },
        querySelector: () => panel,
      };
      const trigger = {
        isConnected: true,
        disabled,
        getBoundingClientRect: () => rect,
        closest: (sel) => (sel === '.action-menu-trigger' ? trigger : menu),
        setAttribute(_k, v) { trigger.expanded = v; },
        focus() { doc.activeElement = trigger; },
      };
      const item = {
        disabled: false,
        closest: (sel) => (sel === '.action-menu-item' ? item : null),
        focus() { doc.activeElement = item; },
      };
      const checkbox = {
        checked: false,
        closest: () => null,
      };
      const panel = {
        hidden: true,
        style: {},
        offsetWidth: panelWidth,
        scrollHeight: 220,
        contains: (el) => el === item || el === checkbox,
        querySelector: () => item,
      };
      return { menu, trigger, panel, item, checkbox };
    };

    const disabledBatch = makeMenu({ left: 16, right: 102, top: 80, bottom: 110 }, { disabled: true });
    const cardStandalone = makeMenu({ left: 250, right: 336, top: 120, bottom: 150 });
    const cardMore = makeMenu({ left: 20, right: 90, top: 560, bottom: 590 });
    const click = (target) => menuCtx.handleActionMenuClick({ target });

    // Disabled trigger must never open
    click(disabledBatch.trigger);
    assert.equal(disabledBatch.panel.hidden, true);

    // Open right-side 单独操作 ▾ at 360px viewport: clamped inside [8, 352]
    click(cardStandalone.trigger);
    assert.equal(cardStandalone.panel.hidden, false);
    assert.equal(cardStandalone.panel.parentElement, doc.body);
    const rightPx = parseFloat(cardStandalone.panel.style.right);
    const renderedRight = 360 - rightPx;
    const renderedLeft = renderedRight - cardStandalone.panel.offsetWidth;
    assert.ok(renderedLeft >= 8 && renderedRight <= 352, `panel [${renderedLeft}, ${renderedRight}] must clamp inside [8, 352]`);

    // Clicking the online-scrape checkbox inside panel must NOT close the menu!
    cardStandalone.checkbox.checked = true;
    click(cardStandalone.checkbox);
    assert.equal(cardStandalone.panel.hidden, false, 'clicking checkbox inside panel must keep menu open');

    // Opening another action menu (更多 ▾) closes 单独操作 ▾ (mutual exclusion) and clamps left-side trigger too
    click(cardMore.trigger);
    assert.equal(cardStandalone.panel.hidden, true);
    assert.equal(cardStandalone.panel.parentElement, cardStandalone.menu);
    assert.equal(cardMore.panel.hidden, false);
    const moreRightPx = parseFloat(cardMore.panel.style.right);
    const moreLeft = 360 - moreRightPx - cardMore.panel.offsetWidth;
    assert.ok(moreLeft >= 8 && (360 - moreRightPx) <= 352, `left-edge menu [${moreLeft}, ${360 - moreRightPx}] must clamp inside [8, 352]`);

    // Reopen 单独操作 ▾ -> checkbox state persisted! Escape closes and restores focus to trigger
    click(cardStandalone.trigger);
    assert.equal(cardStandalone.checkbox.checked, true);
    menuCtx.handleActionMenuKeydown({ key: 'Escape', preventDefault() {} });
    assert.equal(cardStandalone.panel.hidden, true);
    assert.equal(doc.activeElement, cardStandalone.trigger);

    // Click outside closes menu; clicking .action-menu-item closes menu
    click(cardStandalone.trigger);
    click({ closest: () => null });
    assert.equal(cardStandalone.panel.hidden, true);

    click(cardStandalone.trigger);
    click(cardStandalone.item);
    assert.equal(cardStandalone.panel.hidden, true);
  }

  // Part B: Card-level online checkbox inside 单独操作 ▾ passes allowOnline: true to POST /admin/api/metadata/scrape
  //         and Nit-3 clears state.libraries = [] immediately after PUT /admin/api/libraries/{id} even if PUT /sweep-pref fails
  {
    const libraries = [
      { id: 'lib-1', name: '独立库', providerType: 'local', rootPath: '/l1', enabled: true, seriesCount: 1, bookCount: 1, comicBytes: 10 },
      {
        id: 'lib-u', name: '联合库', providerType: 'union', enabled: true, seriesCount: 1, bookCount: 1, comicBytes: 10,
        unionLayers: [{ memberLibraryId: 'sub-1', memberLibraryName: '子库1', providerType: 'local' }],
      },
      { id: 'sub-1', name: '子库1', providerType: 'local', rootPath: '/s1', enabled: true, unionParentId: 'lib-u', unionPriority: 0 },
    ];
    const requests = [];
    const toasts = [];
    let failSweepPref = false;
    const { doc, makeContainer } = createFakeDOM();
    const body = makeContainer('admin-body');
    const modalBody = makeContainer('modal-body');
    const modalFoot = makeContainer('modal-foot');
    const state = { routeSeq: 1, auth: { userId: 'u-admin', isAdmin: true }, libraries: [{ id: 'stale' }], extMetaBatchSubmitting: false, adminTab: 'libraries' };

    const ctx = vm.createContext({
      document: doc,
      window: { addEventListener() {}, removeEventListener() {} },
      navigator: { userAgent: 'Mozilla/5.0' },
      location: { pathname: '/admin', search: '?tab=libraries' },
      routeSeq: 1,
      state,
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
      toast: (msg, kind = 'ok') => toasts.push({ msg, kind }),
      navigate: () => {},
      closeModal: () => {},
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
        if (url === '/admin/api/metadata/overview') return { hasOnlineCapable: true, sources: [], libraryChains: {} };
        if (url.endsWith('/sweep-pref') && method === 'PUT' && failSweepPref) {
          throw new Error('sweep-pref failed');
        }
        return {};
      },
    });
    vm.runInNewContext(`${actionMenuSlice}\n${libSlice}\nthis.renderAdminLibraries = renderAdminLibraries;`, ctx);
    await ctx.renderAdminLibraries(body);

    // Check online checkbox for lib-1 and click incremental scrape inside its action menu
    const cardOnline = body.querySelector('input[data-lib-scrape-online="lib-1"]');
    assert.ok(cardOnline, 'card 单独操作 ▾ menu must render online scrape checkbox when hasOnlineCapable');
    cardOnline.checked = true;
    requests.length = 0;
    const cardIncBtn = body.querySelectorAll('button[data-lib-scrape="lib-1"]').find((b) => b.getAttribute('data-scrape-mode') === 'incremental');
    await cardIncBtn.onclick();
    assert.deepEqual(requests[0], ['/admin/api/metadata/scrape', 'POST', { libraryIds: ['lib-1'], libraryId: 'lib-1', mode: 'incremental', allowOnline: true }]);

    // Nit-3: Standalone edit modal clears state.libraries = [] immediately after PUT /admin/api/libraries/{id} even when PUT /sweep-pref throws!
    failSweepPref = true;
    state.libraries = [{ id: 'stale-standalone' }];
    const editLib1 = body.querySelectorAll('button[data-lib-edit]').find((b) => JSON.parse(b.getAttribute('data-lib-edit')).id === 'lib-1');
    editLib1.onclick();
    doc.getElementById('el-sweep-remember').checked = true;
    await doc.getElementById('el-save').onclick();
    assert.deepEqual(Array.from(state.libraries), [], 'standalone edit modal must invalidate state.libraries before PUT /sweep-pref');

    // Nit-3: Union edit modal clears state.libraries = [] immediately after PUT /admin/api/libraries/{id} even when PUT /sweep-pref throws!
    state.libraries = [{ id: 'stale-union' }];
    const editUnion = body.querySelector('button[data-lib-edit-union="lib-u"]');
    editUnion.onclick();
    doc.getElementById('eu-sweep-remember').checked = true;
    await doc.getElementById('eu-save').onclick();
    assert.deepEqual(Array.from(state.libraries), [], 'union edit modal must invalidate state.libraries before PUT /sweep-pref');
  }
});

test('R2-Nit-1: paintAdminUpdateBanner hides one-click self-update button when checksumsUnavailable is true', () => {
  const bannerSlice = extractSlice('  function paintAdminUpdateBanner(st) {', '  async function renderAdminOverview(body) {');
  const { doc, makeContainer } = createFakeDOM();
  const slot = makeContainer('admin-update-banner');
  const ctx = vm.createContext({
    document: doc,
    navigator: { userAgent: 'Mozilla/5.0' },
    state: { adminTab: 'libraries', updateStatus: null },
    esc: (v) => String(v == null ? '' : v),
    isSelfUpdateBusyState: () => false,
    openSelfUpdateConfirmModal: () => {},
    navigate: () => {},
    api: async () => ({}),
    toast: () => {},
  });
  vm.runInNewContext(`${bannerSlice}\nthis.paintAdminUpdateBanner = paintAdminUpdateBanner;`, ctx);

  ctx.paintAdminUpdateBanner({
    hasUpdate: true,
    latestVersion: 'v4.5.1',
    currentVersion: 'v4.5.0',
    selfUpdateSupported: true,
    checksumsUnavailable: true,
  });
  assert.equal(doc.getElementById('upd-banner-apply'), null, 'banner must hide one-click self-update button when checksumsUnavailable is true');
  assert.ok(doc.getElementById('upd-banner-detail'), 'banner must still show detail button');

  ctx.paintAdminUpdateBanner({
    hasUpdate: true,
    latestVersion: 'v4.5.1',
    currentVersion: 'v4.5.0',
    selfUpdateSupported: true,
    checksumsUnavailable: false,
  });
  assert.ok(doc.getElementById('upd-banner-apply'), 'banner must show one-click self-update button when checksums are available');
});
