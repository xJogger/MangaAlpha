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

test('v4.5 3B UI: #f-scrape filter, filter chip label, and detail badge support ambiguous without banner', () => {
  assert.match(
    appSource,
    /key:\s*'scrape_status'[^}]*ambiguous:\s*'同名待确认'/,
    'FILTER_CHIP_DEFS must map scrape_status=ambiguous to 同名待确认',
  );
  assert.match(
    appSource,
    /<select id="f-scrape">[\s\S]*?<option value="ambiguous"[^>]*>同名待确认<\/option>[\s\S]*?<\/select>/,
    '#f-scrape must include ambiguous option',
  );
  assert.match(
    appSource,
    /rawMeta\.scrapeStatus === 'ambiguous' \? '同名待确认' : \(rawMeta\.scrapeStatus === 'unmatched' \? '元数据未命中' : '尚未匹配元数据'\)/,
    'detail view badge must display 同名待确认 without adding a prominent page banner',
  );
});

test('v4.5 3B modal: openBangumiMatchModal renders saved scrapeCandidates with zero search requests and supports bind + manual search', async () => {
  const modalSlice = extractSlice('  function openBangumiMatchModal(seriesID, detail) {', '  // --- Metadata Edit Modal ---');
  const stripSlice = extractSlice('  function stripArchiveExt(raw) {', '  function openBangumiMatchModal(seriesID, detail) {');

  const elements = new Map();
  const makeEl = (id, tag = 'DIV') => {
    const listeners = {};
    const el = {
      id,
      tagName: tag,
      value: '',
      placeholder: '',
      textContent: '',
      title: '',
      disabled: false,
      isConnected: true,
      style: {},
      _innerHTML: '',
      _bindButtons: [],
      get innerHTML() {
        return this._innerHTML;
      },
      set innerHTML(val) {
        this._innerHTML = String(val || '');
        this._bindButtons = [];
        for (const m of this._innerHTML.matchAll(/data-bind-bgm="(\d+)"/g)) {
          const subjectId = m[1];
          this._bindButtons.push({
            disabled: false,
            onclick: null,
            getAttribute(name) {
              return name === 'data-bind-bgm' ? subjectId : null;
            },
          });
        }
      },
      querySelectorAll(sel) {
        if (sel.includes('data-bind-bgm')) return this._bindButtons;
        return [];
      },
      addEventListener(ev, fn) {
        listeners[ev] = fn;
      },
      trigger(ev, payload) {
        if (listeners[ev]) listeners[ev](payload);
      },
    };
    elements.set(id, el);
    return el;
  };

  const apiCalls = [];
  const toasts = [];
  let modalClosed = false;
  let reRenderedSeries = null;
  let bumpedCover = false;

  const ctx = {
    routeSeq: 1,
    state: { taxonomies: { loaded: true }, extSourceNames: {} },
    esc: (v) => String(v == null ? '' : v),
    bgmScoreBreakdownHTML: () => '',
    bumpCoverVersion: () => { bumpedCover = true; },
    toast: (msg, kind) => toasts.push({ msg, kind: kind || 'info' }),
    closeModal: () => { modalClosed = true; },
    renderSeriesDetail: (sid) => { reRenderedSeries = sid; },
    confirmModal: async () => true,
    document: {
      getElementById: (id) => elements.get(id) || null,
    },
    api: async (url, opts) => {
      apiCalls.push({ url, opts: opts || {} });
      if (url.includes('/bangumi/candidates')) {
        return {
          parsed: { candidates: ['手动关键词'], authors: [] },
          candidates: [
            { id: 99999, name: 'ManualHit', nameCn: '手动检索命中', authors: [{ name: '检索作者' }], platformLabel: '漫画', confidence: 0.91 },
          ],
        };
      }
      return { ok: true };
    },
    openModal: (cfg) => {
      makeEl('bgm-search-q', 'INPUT').value = '星海奇谭';
      makeEl('bgm-candidates-box', 'DIV');
      makeEl('bgm-parsed-hint', 'DIV');
      makeEl('bgm-source-switcher-wrap', 'DIV');
      makeEl('bgm-source-select', 'SELECT').value = 'bangumi';
      makeEl('bgm-auto-btn', 'BUTTON');
      makeEl('bgm-search-btn', 'BUTTON');
      cfg.onMount();
    },
  };

  vm.runInNewContext(`${stripSlice}\n${modalSlice}\nthis.openBangumiMatchModal = openBangumiMatchModal;`, ctx);

  ctx.openBangumiMatchModal('s_amb_1', {
    originalName: '星海奇谭',
    metadataSources: [],
    rawMeta: {
      scrapeStatus: 'ambiguous',
      scrapeCandidates: [
        {
          subjectId: 55001,
          name: 'Hoshi A',
          nameCn: '星海奇谭A',
          authors: ['作者甲', '作者丙'],
          platformLabel: '漫画',
          totalVolumes: 10,
          rank: 4000,
          score: 8.1,
          confidence: 0.99,
          coverUrl: 'https://api.bgm.tv/v0/subjects/55001/image?type=common',
          reason: '同名候选 · 漫画 · 10卷 · 排名#4000',
        },
        {
          subjectId: 55002,
          name: 'Hoshi B',
          nameCn: '星海奇谭B',
          authors: ['作者乙'],
          platformLabel: '漫画',
          totalVolumes: 12,
          rank: 4200,
          score: 7.9,
          confidence: 0.98,
          coverUrl: 'https://api.bgm.tv/v0/subjects/55002/image?type=common',
          reason: '同名候选 · 漫画 · 12卷 · 排名#4200',
        },
      ],
    },
  });

  // 1. Zero network requests on modal mount!
  assert.equal(apiCalls.length, 0, `expected 0 network requests when rendering saved scrapeCandidates, got ${JSON.stringify(apiCalls)}`);

  const box = elements.get('bgm-candidates-box');
  assert.match(box.innerHTML, /以下为离线刮削发现的同名高优候选，可直接一键绑定，也可点击上方『搜索候选』手动检索：/);
  assert.match(box.innerHTML, /星海奇谭A/);
  assert.match(box.innerHTML, /星海奇谭B/);
  assert.match(box.innerHTML, /作者甲 \/ 作者丙/);
  assert.match(box.innerHTML, /#55001/);
  assert.match(box.innerHTML, /#55002/);
  assert.equal(box._bindButtons.length, 2);

  // 2. Clicking「搜索候选」triggers live /bangumi/candidates search
  const searchInput = elements.get('bgm-search-q');
  const searchBtn = elements.get('bgm-search-btn');
  searchInput.value = '手动关键词';
  await searchBtn.onclick();
  assert.equal(apiCalls.length, 1);
  assert.match(apiCalls[0].url, /\/admin\/api\/series\/s_amb_1\/bangumi\/candidates\?q=/);
  assert.match(box.innerHTML, /手动检索命中/);

  // 3. Reopen and verify one-click bind button calls POST /admin/api/series/s_amb_1/bangumi/bind
  apiCalls.length = 0;
  ctx.openBangumiMatchModal('s_amb_1', {
    originalName: '星海奇谭',
    metadataSources: [],
    rawMeta: {
      scrapeStatus: 'ambiguous',
      scrapeCandidates: [
        { subjectId: 55002, name: 'Hoshi B', nameCn: '星海奇谭B', authors: ['作者乙'], platformLabel: '漫画', confidence: 0.98 },
      ],
    },
  });
  assert.equal(apiCalls.length, 0);
  const bindBtn = elements.get('bgm-candidates-box')._bindButtons[0];
  await bindBtn.onclick();
  assert.equal(apiCalls.length, 1);
  assert.equal(apiCalls[0].url, '/admin/api/series/s_amb_1/bangumi/bind');
  assert.equal(apiCalls[0].opts.method, 'POST');
  assert.deepEqual(JSON.parse(JSON.stringify(apiCalls[0].opts.body)), { subjectId: 55002 });
  assert.equal(modalClosed, true);
  assert.equal(bumpedCover, true);
  assert.equal(reRenderedSeries, 's_amb_1');
  assert.ok(toasts.some((t) => t.msg.includes('55002')));
});

test('R2-P2: openBangumiMatchModal with savedAmbiguousCandidates renders synchronously, keeps bangumi selected on async overview, and guards fast #bgm-auto-btn race', async () => {
  const modalSlice = extractSlice('  function openBangumiMatchModal(seriesID, detail) {', '  // --- Metadata Edit Modal ---');
  const stripSlice = extractSlice('  function stripArchiveExt(raw) {', '  function openBangumiMatchModal(seriesID, detail) {');

  const buildHarness = (apiImpl) => {
    const elements = new Map();
    const makeEl = (id, tag = 'DIV') => {
      const listeners = {};
      const el = {
        id,
        tagName: tag,
        value: '',
        placeholder: '',
        textContent: '',
        title: '',
        disabled: false,
        isConnected: true,
        style: {},
        _innerHTML: '',
        get innerHTML() { return this._innerHTML; },
        set innerHTML(val) { this._innerHTML = String(val || ''); },
        querySelectorAll() { return []; },
        addEventListener(ev, fn) { listeners[ev] = fn; },
      };
      elements.set(id, el);
      return el;
    };
    const ctx = {
      routeSeq: 1,
      state: { taxonomies: { loaded: true }, extSourceNames: {} },
      esc: (v) => String(v == null ? '' : v),
      bgmScoreBreakdownHTML: () => '',
      bumpCoverVersion: () => {},
      toast: () => {},
      closeModal: () => {},
      renderSeriesDetail: () => {},
      confirmModal: async () => true,
      document: { getElementById: (id) => elements.get(id) || null },
      api: apiImpl,
      openModal: (cfg) => {
        makeEl('bgm-search-q', 'INPUT').value = '星海奇谭';
        makeEl('bgm-candidates-box', 'DIV');
        makeEl('bgm-parsed-hint', 'DIV');
        makeEl('bgm-source-switcher-wrap', 'DIV');
        makeEl('bgm-source-select', 'SELECT').value = 'bangumi';
        makeEl('bgm-auto-btn', 'BUTTON');
        makeEl('bgm-search-btn', 'BUTTON');
        cfg.onMount();
      },
    };
    vm.runInNewContext(`${stripSlice}\n${modalSlice}\nthis.openBangumiMatchModal = openBangumiMatchModal;`, ctx);
    return { ctx, elements };
  };

  // Case 1: savedAmbiguousCandidates renders synchronously BEFORE async overview resolves,
  // and late overview keeps bangumi selected even if library chain starts with ext-gallery.
  {
    let resolveOverview;
    const overviewPromise = new Promise((r) => { resolveOverview = r; });
    const apiCalls = [];
    const { ctx, elements } = buildHarness(async (url) => {
      apiCalls.push(url);
      if (url === '/admin/api/metadata/overview') return overviewPromise;
      if (url.includes('/metadata/candidates')) return { sourceId: 'ext-gallery', candidates: [{ sourceId: 'ext-gallery', entryId: '9', title: 'ExtHit' }] };
      return { candidates: [] };
    });

    ctx.openBangumiMatchModal('s_amb_async', {
      originalName: '星海奇谭',
      series: { id: 's_amb_async', libraryId: 'lib-ext-first' },
      rawMeta: {
        scrapeStatus: 'ambiguous',
        scrapeCandidates: [
          { subjectId: 77001, name: 'Ambig A', nameCn: '同名候选项甲', authors: ['甲'], platformLabel: '漫画', confidence: 0.99 },
        ],
      },
    });

    // Immediately synchronous on mount (before overview resolves!):
    const box = elements.get('bgm-candidates-box');
    assert.match(box.innerHTML, /同名候选项甲/, 'saved ambiguous candidates must render synchronously without waiting for overview');
    assert.deepEqual(apiCalls, ['/admin/api/metadata/overview']);

    // Resolve overview with ext-gallery as first source in library chain:
    resolveOverview({
      sources: [
        { id: 'ext-gallery', name: '离线图库', kind: 'offline_sqlite', schemaType: 'gallery_v1', enabled: true, ready: true },
      ],
      libraryChains: { 'lib-ext-first': ['ext-gallery', 'bangumi'] },
    });
    for (let i = 0; i < 6; i++) await Promise.resolve();

    const sel = elements.get('bgm-source-select');
    assert.equal(sel.value, 'bangumi', 'async overview must keep bangumi selected when savedAmbiguousCandidates exist');
    assert.match(sel.innerHTML, /<optgroup label="当前书库顺延链">[\s\S]*value="ext-gallery"/, 'optgroup must still be populated for manual switching');
    assert.deepEqual(apiCalls, ['/admin/api/metadata/overview'], 'async overview must not overwrite saved ambiguous candidates with an external search');
    assert.match(box.innerHTML, /同名候选项甲/);

    // User can still manually switch to ext-gallery and trigger external search:
    sel.value = 'ext-gallery';
    await sel.onchange();
    assert.ok(apiCalls.some((u) => u.includes('/metadata/candidates?sourceId=ext-gallery')));
  }

  // Case 2: Fast click on #bgm-auto-btn BEFORE async overview resolves must NOT be clobbered by late overview callback.
  {
    let resolveOverview;
    let resolveAuto;
    const overviewPromise = new Promise((r) => { resolveOverview = r; });
    const autoPromise = new Promise((r) => { resolveAuto = r; });
    const apiCalls = [];
    const { ctx, elements } = buildHarness(async (url) => {
      apiCalls.push(url);
      if (url === '/admin/api/metadata/overview') return overviewPromise;
      if (url.endsWith('/bangumi/auto')) return autoPromise;
      return { candidates: [] };
    });

    ctx.openBangumiMatchModal('s_race', {
      originalName: '竞态测试',
      series: { id: 's_race', libraryId: 'lib-ext-first' },
      rawMeta: {},
    });

    // User clicks #bgm-auto-btn immediately while overview is still pending!
    const autoClickPromise = elements.get('bgm-auto-btn').onclick();

    // Now overview resolves with ext-gallery first while /bangumi/auto is still in flight (mutating === true):
    resolveOverview({
      sources: [
        { id: 'ext-gallery', name: '离线图库', kind: 'offline_sqlite', schemaType: 'gallery_v1', enabled: true, ready: true },
      ],
      libraryChains: { 'lib-ext-first': ['ext-gallery'] },
    });
    for (let i = 0; i < 6; i++) await Promise.resolve();

    assert.equal(elements.get('bgm-source-select').value, 'bangumi', 'late overview must not flip source away from bangumi during auto-match');
    assert.equal(apiCalls.some((u) => u.includes('/candidates')), false, 'late overview must not fire runInitialSearch after fast autoBtn click');

    // Finish auto-match with candidate list and verify it stays rendered:
    resolveAuto({
      matched: false,
      threshold: 0.72,
      candidates: [{ id: 88001, name: 'AutoCand', nameCn: '自动匹配候选', authors: [], confidence: 0.68 }],
    });
    await autoClickPromise;
    assert.match(elements.get('bgm-candidates-box').innerHTML, /自动匹配候选/);
    assert.equal(apiCalls.some((u) => u.includes('/candidates')), false);
  }
});


// --- Default Metadata Source Ordering by Library Chain (from v45-sweep-and-default-source-ui) ---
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


// --- Metadata Center Uploads & Book Bangumi Modals (from v34-ui) ---
function decodeHTMLV34(str) {
  return String(str)
    .replace(/&quot;/g, '"')
    .replace(/&#39;/g, "'")
    .replace(/&lt;/g, '<')
    .replace(/&gt;/g, '>')
    .replace(/&amp;/g, '&');
}

function parseTagAttrs(raw) {
  const attrs = {};
  const attrRe = /([a-zA-Z_:][\w:.-]*)(?:\s*=\s*(?:"([^"]*)"|'([^']*)'|([^\s"'>/]+)))?/g;
  let m;
  while ((m = attrRe.exec(raw)) !== null) {
    const key = m[1].toLowerCase();
    const val = m[2] !== undefined ? m[2] : (m[3] !== undefined ? m[3] : (m[4] !== undefined ? m[4] : ''));
    attrs[key] = decodeHTMLV34(val);
  }
  return attrs;
}

function extractTagInnerHTML(html, openEndIndex, tagName) {
  const openTag = new RegExp(`<${tagName}\\b[^>]*>`, 'gi');
  const closeTag = new RegExp(`</${tagName}>`, 'gi');
  let depth = 1;
  let idx = openEndIndex;
  while (depth > 0 && idx < html.length) {
    openTag.lastIndex = idx;
    closeTag.lastIndex = idx;
    const nextOpen = openTag.exec(html);
    const nextClose = closeTag.exec(html);
    if (!nextClose) return html.slice(openEndIndex);
    if (nextOpen && nextOpen.index < nextClose.index) {
      depth += 1;
      idx = nextOpen.index + nextOpen[0].length;
    } else {
      depth -= 1;
      if (depth === 0) return html.slice(openEndIndex, nextClose.index);
      idx = nextClose.index + nextClose[0].length;
    }
  }
  return '';
}

function createV34FakeDOM() {
  const registry = new Map();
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
      value: attrMap.value !== undefined ? attrMap.value : (tag.toLowerCase() === 'input' && (attrMap.type || '').toLowerCase() === 'checkbox' ? 'on' : ''),
      name: attrMap.name || '',
      type: attrMap.type || '',
      textContent: '',
      title: attrMap.title || '',
      href: attrMap.href || '',
      src: attrMap.src || '',
      files: [],
      isConnected: true,
      _options: [],
      _hasSelectedOption: false,
      _listeners: {},
      _attrMap: attrMap,
      _instanceId: ++autoId,
      get id() {
        return attrMap.id || '';
      },
      set id(v) {
        attrMap.id = String(v || '');
        if (attrMap.id) registry.set(attrMap.id, el);
      },
      get innerHTML() {
        return html;
      },
      set innerHTML(val) {
        const markDisconnected = (nodes) => {
          for (const old of nodes) {
            old.isConnected = false;
            if (old.id && registry.get(old.id) === old) registry.delete(old.id);
            if (old.children && old.children.length > 0) markDisconnected(old.children);
          }
        };
        markDisconnected(childNodes);
        html = String(val || '');
        childNodes = [];
        const voidTags = new Set(['input', 'img', 'br', 'hr', 'meta', 'link']);
        const openStack = [{ el, tag: el.tagName.toLowerCase(), children: childNodes }];
        const tagRe = /<\/?([a-zA-Z0-9-]+)([^>]*)>/g;
        let m;
        while ((m = tagRe.exec(html)) !== null) {
          const full = m[0];
          const childTag = m[1].toLowerCase();
          const isClose = full.startsWith('</');
          if (isClose) {
            for (let i = openStack.length - 1; i >= 1; i -= 1) {
              if (openStack[i].tag === childTag) {
                const popped = openStack[i];
                openStack.length = i;
                if (childTag === 'select') {
                  const sel = popped.el;
                  if (sel._options.length > 0 && !sel._hasSelectedOption) {
                    sel.value = sel._options[0].value;
                  }
                }
                break;
              }
            }
            continue;
          }
          const childAttrs = parseTagAttrs(m[2] || '');
          if (childTag === 'option') {
            const optVal = Object.prototype.hasOwnProperty.call(childAttrs, 'value') ? childAttrs.value : '';
            const isSel = Object.prototype.hasOwnProperty.call(childAttrs, 'selected');
            for (let i = openStack.length - 1; i >= 1; i -= 1) {
              if (openStack[i].tag === 'select') {
                const sel = openStack[i].el;
                sel._options.push({ value: optVal, selected: isSel });
                if (isSel) {
                  sel.value = optVal;
                  sel._hasSelectedOption = true;
                }
                break;
              }
            }
            continue;
          }
          const child = makeElement(childTag, childAttrs);
          const parentEntry = openStack[openStack.length - 1];
          parentEntry.children.push(child);
          if (childAttrs.id) {
            registry.set(childAttrs.id, child);
          }
          const selfClosing = voidTags.has(childTag) || /\/>\s*$/.test(full);
          if (!selfClosing) {
            const inner = extractTagInnerHTML(html, m.index + full.length, childTag);
            child._setParsedInnerHTML(inner);
            if (childTag === 'textarea') {
              child.value = decodeHTMLV34(inner);
            }
            openStack.push({ el: child, tag: childTag, children: child._rawChildren() });
          }
        }
      },
      _rawChildren() {
        return childNodes;
      },
      _setParsedInnerHTML(inner) {
        html = String(inner || '');
        el.textContent = decodeHTMLV34(html.replace(/<[^>]*>/g, ''));
      },
      get children() {
        return childNodes;
      },
      get firstElementChild() {
        return childNodes[0] || null;
      },
      get classList() {
        return {
          add(...cls) {
            const cur = new Set(String(el.className || '').split(/\s+/).filter(Boolean));
            cls.forEach((c) => cur.add(c));
            el.className = Array.from(cur).join(' ');
          },
          remove(...cls) {
            const cur = new Set(String(el.className || '').split(/\s+/).filter(Boolean));
            cls.forEach((c) => cur.delete(c));
            el.className = Array.from(cur).join(' ');
          },
          contains(c) {
            return String(el.className || '').split(/\s+/).includes(c);
          },
          toggle(c, force) {
            if (force === undefined) {
              if (this.contains(c)) this.remove(c);
              else this.add(c);
              return this.contains(c);
            }
            if (force) this.add(c);
            else this.remove(c);
            return Boolean(force);
          },
        };
      },
      setAttribute(k, v) {
        const lk = String(k).toLowerCase();
        attrMap[lk] = String(v);
        if (lk === 'id') registry.set(String(v), el);
        if (lk === 'class') el.className = String(v);
        if (lk === 'src') el.src = String(v);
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
      addEventListener(type, fn) {
        if (!el._listeners[type]) el._listeners[type] = [];
        el._listeners[type].push(fn);
      },
      removeEventListener(type, fn) {
        if (!el._listeners[type]) return;
        el._listeners[type] = el._listeners[type].filter((f) => f !== fn);
      },
      async dispatch(type, ev = {}) {
        const eventObj = { target: el, currentTarget: el, preventDefault() {}, ...ev };
        const prop = el[`on${type}`];
        if (typeof prop === 'function') await prop.call(el, eventObj);
        for (const fn of (el._listeners[type] || []).slice()) {
          await fn.call(el, eventObj);
        }
      },
      querySelectorAll(selector) {
        return queryNodes(childNodes, selector);
      },
      querySelector(selector) {
        return this.querySelectorAll(selector)[0] || null;
      },
      closest() {
        return null;
      },
      contains() {
        return false;
      },
      scrollIntoView() {},
      focus() {},
      blur() {},
      remove() {
        el.isConnected = false;
      },
    };
    if (attrs.id) registry.set(attrs.id, el);
    return el;
  }

  function matchSingleSelector(el, rawSel) {
    const s = String(rawSel || '').trim();
    if (!s) return false;
    if (s.startsWith('#')) return el.getAttribute('id') === s.slice(1);
    if (s.startsWith('.')) return el.classList.contains(s.slice(1));
    const tagAttr = s.match(/^([a-zA-Z0-9-]+)?\[([^\]]+)\]$/);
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
    return el.tagName === s.toUpperCase();
  }

  function matchesSelector(el, selector) {
    return String(selector || '')
      .split(',')
      .map((part) => part.trim())
      .filter(Boolean)
      .some((part) => matchSingleSelector(el, part));
  }

  function collectSubtree(nodes, out = []) {
    for (const node of nodes) {
      out.push(node);
      if (node.children && node.children.length > 0) {
        collectSubtree(node.children, out);
      }
    }
    return out;
  }

  function queryNodes(roots, selector) {
    const out = [];
    const seen = new Set();
    for (const node of collectSubtree(roots)) {
      if (matchesSelector(node, selector) && !seen.has(node._instanceId)) {
        seen.add(node._instanceId);
        out.push(node);
      }
    }
    return out;
  }

  const appEl = makeElement('main', { id: 'app' });
  appEl.innerHTML = '<main class="page-shell" id="page-content"></main>';
  const modalRoot = makeElement('div', { id: 'modal-root' });
  const confirmRoot = makeElement('div', { id: 'confirm-root' });
  const doc = {
    body: makeElement('body'),
    activeElement: null,
    getElementById(id) {
      if (id === 'app') return appEl;
      if (id === 'modal-root') return modalRoot;
      if (id === 'confirm-root') return confirmRoot;
      return registry.get(id) || null;
    },
    querySelectorAll(selector) {
      return queryNodes([appEl, modalRoot, confirmRoot], selector);
    },
    querySelector(selector) {
      return this.querySelectorAll(selector)[0] || null;
    },
    createElement(tag) {
      return makeElement(tag);
    },
  };

  return { doc, appEl, modalRoot, confirmRoot, makeElement };
}

function makeStorage(initial = {}) {
  const map = new Map(Object.entries(initial));
  return {
    _map: map,
    getItem(k) {
      return map.has(k) ? String(map.get(k)) : null;
    },
    setItem(k, v) {
      map.set(String(k), String(v));
    },
    removeItem(k) {
      map.delete(String(k));
    },
    keys() {
      return Array.from(map.keys());
    },
  };
}

class FakeFormData {
  constructor() {
    this._entries = [];
  }
  append(k, v) {
    this._entries.push([String(k), v]);
  }
  get(k) {
    const hit = this._entries.find(([name]) => name === k);
    return hit ? hit[1] : null;
  }
  entries() {
    return this._entries.slice();
  }
}

function createV34Harness(options = {}) {
  const { doc, appEl, modalRoot } = createV34FakeDOM();
  const storage = makeStorage(options.storage || {});
  const apiCalls = [];
  const xhrCalls = [];
  const toasts = [];
  const navigated = [];
  const observers = [];
  let currentPath = options.pathname || '/';
  let currentSearch = options.search || '';
  let pollScheduled = null;
  let stopPollCalls = 0;

  class FakeIntersectionObserver {
    constructor(cb, opts) {
      this.cb = cb;
      this.opts = opts;
      this.observed = [];
      this.disconnected = false;
      observers.push(this);
    }
    observe(target) {
      this.observed.push(target);
    }
    unobserve(target) {
      this.observed = this.observed.filter((t) => t !== target);
    }
    disconnect() {
      this.disconnected = true;
    }
    trigger(entries) {
      if (!this.disconnected) this.cb(entries);
    }
  }

  class FakeXMLHttpRequest {
    constructor() {
      this.headers = {};
      this.withCredentials = false;
      this.status = 200;
      this.responseText = '';
      this.upload = {};
      xhrCalls.push(this);
    }
    open(method, url, asyncFlag = true) {
      this.method = method;
      this.url = url;
      this.asyncFlag = asyncFlag;
    }
    setRequestHeader(k, v) {
      this.headers[k] = v;
    }
    send(body) {
      this.body = body;
      if (options.xhrHandler) {
        options.xhrHandler(this);
      } else {
        this.status = 200;
        this.responseText = JSON.stringify({ id: 'src-uploaded', name: 'Uploaded Source', schemaFormat: 'komga_sqlite_v1' });
        if (typeof this.onload === 'function') this.onload();
      }
    }
  }

  const prefsSlice = extractSlice('  const DISPLAY_PREFS = {', '  async function copyTextSafeGlobal(');
  const recoverySlice = extractSlice('  function recoverUserContext()', '  let modalScroll = null;');
  const xhrSlice = extractSlice('  function xhrUploadFormData(', '  // --- Action Menus ---');
  const actionMenuSlice = extractSlice('  // --- Action Menus ---', '  // --- Navigation ---');
  const homeHelperSlice = options.includeHome ? extractSlice('  const mergedWorks =', '  // --- Setup & Login Views ---') : '';
  const homeSlice = options.includeHome ? extractSlice('  function renderHome(', '  // --- Libraries Browse View ---') : '';
  const accountSlice = extractSlice('  // --- Personal Account Settings Page (/account) ---', '  // --- AI Agent One-Click Authorization Page (/agent-auth/:requestID) ---');
  const seriesDetailSlice = extractSlice('  // --- Series Detail View (/series/:id) ---', '  // --- Metadata Edit Modal ---');
  const bookDetailSlice = extractSlice('  // --- Book Detail View (/book/:id & /books/:id) ---', '  // --- Admin Console (/admin) ---');
  const adminOverviewSlice = options.includeAdminOverview ? extractSlice('  async function renderAdminOverview(', '  let sourcesRenderSeq = 0;') : '';
  const adminLibsSlice = extractSlice('  // --- Admin Libraries Tab ---', '  async function browse115Drawer(');
  const scraperSlice = extractSlice('  // --- Admin Bangumi Scraper Center ---', '  // --- Admin Jobs Tab (Adaptive Polling ONLY when active!) ---');
  const adminJobsSlice = extractSlice('  // --- Admin Jobs Tab (Adaptive Polling ONLY when active!) ---', '  // --- Admin Cache & Settings Tab ---');
  const routerSlice = extractSlice('  // --- Router ---', '  route();\n})();');

  let currentRenderTarget = null;

  const ctx = {
    console,
    Date,
    Math,
    JSON,
    Number,
    String,
    Boolean,
    Array,
    Object,
    Map,
    Set,
    Promise,
    Error,
    AbortController,
    URLSearchParams,
    FormData: FakeFormData,
    XMLHttpRequest: options.disableXHR ? undefined : FakeXMLHttpRequest,
    IntersectionObserver: options.disableObserver ? undefined : FakeIntersectionObserver,
    navigator: { userAgent: 'Mozilla/5.0' },
    CSS: { escape: (s) => String(s).replace(/([^a-zA-Z0-9_-])/g, '\\$1') },
    THEME_MODE_KEY: 'fk115_theme_mode',
    WEEKDAY_NAMES: ['周日', '周一', '周二', '周三', '周四', '周五', '周六'],
    document: doc,
    localStorage: storage,
    setTimeout,
    clearTimeout,
    location: {
      get pathname() { return currentPath; },
      get search() { return currentSearch; },
      get origin() { return 'http://127.0.0.1:25600'; },
      get href() { return `http://127.0.0.1:25600${currentPath}${currentSearch}`; },
    },
    history: {
      replaceState(_s, _t, next) {
        const u = new URL(String(next), 'http://127.0.0.1:25600');
        currentPath = u.pathname;
        currentSearch = u.search;
      },
      pushState(_s, _t, next) {
        const u = new URL(String(next), 'http://127.0.0.1:25600');
        currentPath = u.pathname;
        currentSearch = u.search;
      },
    },
    window: {
      location: {
        get pathname() { return currentPath; },
        get search() { return currentSearch; },
        get origin() { return 'http://127.0.0.1:25600'; },
      },
      history: {
        replaceState(_s, _t, next) {
          const u = new URL(String(next), 'http://127.0.0.1:25600');
          currentPath = u.pathname;
          currentSearch = u.search;
        },
        pushState(_s, _t, next) {
          const u = new URL(String(next), 'http://127.0.0.1:25600');
          currentPath = u.pathname;
          currentSearch = u.search;
        },
      },
      scrollTo() {},
    },
    esc: (v) => (v == null ? '' : String(v)
      .replace(/&/g, '&amp;')
      .replace(/</g, '&lt;')
      .replace(/>/g, '&gt;')
      .replace(/"/g, '&quot;')
      .replace(/'/g, '&#39;')),
    fmtBytes: (n) => {
      const v = Number(n || 0);
      if (!v || v < 1024) return `${v || 0} B`;
      const units = ['KB', 'MB', 'GB', 'TB'];
      let size = v;
      for (const u of units) {
        size /= 1024;
        if (size < 1024 || u === 'TB') return `${size.toFixed(1)} ${u}`;
      }
      return `${v} B`;
    },
    fmtTime: (t) => String(t || '—'),
    fmtBgmCollectionType: () => '',
    renderSeriesTrackerBadge: () => '',
    providerLabel: (pt, acc) => (pt === 'webdav' && acc ? `WebDAV · ${acc}` : (pt === 'local' ? '本地 / SMB' : (pt === 'union' ? '联合库' : '115 网盘'))),
    pipelineStageLabel: (s) => String(s || ''),
    librarySourceText: (id) => {
      const lib = (ctx.state?.libraries || []).find((l) => l.id === id);
      return lib ? `${lib.name} · ${ctx.providerLabel(lib.providerType, lib.webdavAccountName)}` : '';
    },
    isAdminUser: () => Boolean(ctx.state?.auth?.isAdmin),
    formatScheduleSummary: () => '',
    safeRedirectTarget: (p) => (String(p || '').startsWith('/') ? String(p) : '/'),
    toast: (msg, kind = 'ok') => { toasts.push({ msg, kind }); },
    confirmModal: async () => (options.confirmResult !== undefined ? options.confirmResult : true),
    closeConfirmModal: () => {},
    openModal: ({ title, subheadHTML = '', bodyHTML = '', footHTML = '', onMount }) => {
      modalRoot.innerHTML = `<div class="modal-backdrop" id="modal-backdrop"><div class="modal-dialog"><div class="modal-head"><h3>${ctx.esc(title)}</h3></div>${subheadHTML ? `<div class="modal-subhead" id="modal-subhead">${subheadHTML}</div>` : ''}<div class="modal-body" id="modal-body">${bodyHTML}</div>${footHTML ? `<div class="modal-foot">${footHTML}</div>` : ''}</div></div>`;
      if (onMount) onMount(doc.getElementById('modal-body'));
    },
    closeModal: () => {
      modalRoot.innerHTML = '';
    },
    renderShell: (_active, html) => {
      appEl.innerHTML = `<main class="page-shell" id="page-content">${html}</main>`;
    },
    schedulePoll: (fn, ms) => { pollScheduled = { fn, ms }; ctx.state.pollFn = fn; },
    stopPolling: () => { pollScheduled = null; ctx.state.pollFn = null; stopPollCalls += 1; },
    updateFooterVersion: () => {},
    loadSeriesVersions: () => {},
    loadSeriesCollectionsBar: () => {},
    loadBookReadListsBar: () => {},
    renderMaintJobRows: () => '',
    bindMaintCancelButtons: () => {},
    openAddSeriesToCollectionModal: () => {},
    openAddBookToReadListModal: () => {},
    openMetadataEditModal: () => {},
    browse115Drawer: () => {},
    browseLocalDrawer: () => {},
    browseWebDAVDrawer: () => {},
    renderSetup: () => { currentRenderTarget = 'setup'; },
    renderLogin: () => { currentRenderTarget = 'login'; },
    renderHome: async () => { currentRenderTarget = 'home'; },
    renderLibraries: async (lid) => { currentRenderTarget = `libraries:${lid}`; },
    renderCollections: async () => { currentRenderTarget = 'collections'; },
    renderCollectionDetail: async (cid) => { currentRenderTarget = `collection:${cid}`; },
    renderReadLists: async () => { currentRenderTarget = 'readlists'; },
    renderReadListDetail: async (rid) => { currentRenderTarget = `readlist:${rid}`; },
    renderHistory: async () => { currentRenderTarget = 'history'; },
    renderAgentAuthPage: async () => { currentRenderTarget = 'agent-auth'; },
    renderAdmin: async () => { currentRenderTarget = 'admin'; },
    navigate: (target) => {
      navigated.push(String(target));
      const u = new URL(String(target), 'http://127.0.0.1:25600');
      currentPath = u.pathname;
      currentSearch = u.search;
    },
    routeSeq: 1,
    api: async (url, opts = {}) => {
      apiCalls.push({ url, method: (opts.method || 'GET').toUpperCase(), opts });
      if (options.apiHandler) {
        return options.apiHandler(url, opts, { ctx, apiCalls });
      }
      return {};
    },
  };
  if (options.disableObserver) delete ctx.IntersectionObserver;
  if (options.disableXHR) delete ctx.XMLHttpRequest;

  vm.createContext(ctx);
  vm.runInContext([prefsSlice, recoverySlice, xhrSlice, actionMenuSlice, 'this.state = state; this.DISPLAY_PREFS = DISPLAY_PREFS;'].join('\n'), ctx);

  if (options.auth) {
    Object.assign(ctx.state.auth, options.auth);
  } else {
    Object.assign(ctx.state.auth, {
      claimed: true,
      authenticated: true,
      userId: 'u-admin',
      username: 'admin',
      role: 'admin',
      isAdmin: true,
    });
  }

  if (options.includeAccount) vm.runInContext(accountSlice, ctx);
  if (options.includeHome) vm.runInContext(homeHelperSlice + '\n' + homeSlice, ctx);
  if (options.includeSeriesDetail) {
    const gridHelpers = options.includeHome ? '' : extractSlice('  function measureGridColumns(', '  function calcHomePosterVisibleCount(');
    vm.runInContext(gridHelpers + '\n' + seriesDetailSlice, ctx);
  }
  else vm.runInContext(extractSlice('  function currentUserId()', '  function isSeriesPath('), ctx);
  if (options.includeBookDetail) vm.runInContext(bookDetailSlice, ctx);
  if (options.includeAdminOverview) vm.runInContext(adminOverviewSlice, ctx);
  if (options.includeAdminLibraries) {
    const chainHelper = options.includeScraper ? '' : extractSlice('  function extNormalizeChain(', '  function extDeriveRepoPRURL(');
    vm.runInContext(chainHelper + '\n' + adminLibsSlice, ctx);
  }
  if (options.includeScraper) vm.runInContext(scraperSlice, ctx);
  if (options.includeAdminJobs) vm.runInContext(adminJobsSlice, ctx);
  if (options.includeRouter) {
    vm.runInContext(routerSlice.replace('  let routeSeq = 0;', '  var routeSeq = 0;'), ctx);
  }

  return {
    ctx,
    doc,
    appEl,
    modalRoot,
    state: ctx.state,
    storage,
    apiCalls,
    xhrCalls,
    toasts,
    navigated,
    observers,
    getPollScheduled: () => pollScheduled,
    getStopPollCalls: () => stopPollCalls,
    getCurrentRenderTarget: () => currentRenderTarget,
    getCurrentPath: () => currentPath,
    getCurrentSearch: () => currentSearch,
    setLocation: (p, s = '') => { currentPath = p; currentSearch = s; },
  };
}


test('metadata center renders schemaFormat badges, -wal warnings, and streams SQLite uploads via XHR + FormData with progress', async () => {
  let progressSnapshots = [];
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

  const bgmStatus = {
    totalSeries: 10,
    matchedCount: 5,
    pendingCount: 2,
    unmatchedCount: 3,
    archive: { ready: true, subjectCount: 100 },
  };

  const h = createV34Harness({
    includeScraper: true,
    pathname: '/admin',
    search: '?tab=bangumi',
    apiHandler: async (url) => {
      if (url === '/admin/api/bangumi/status') return bgmStatus;
      if (url.startsWith('/admin/api/bangumi/runs')) return [];
      if (url === '/admin/api/libraries') return [];
      if (url.startsWith('/admin/api/bangumi/tracker')) return {};
      if (url === '/admin/api/metadata/overview') return overview;
      if (url === '/admin/api/metadata/scrape-runs') return [];
      return {};
    },
    xhrHandler: (xhr) => {
      if (xhr.upload && typeof xhr.upload.onprogress === 'function') {
        xhr.upload.onprogress({ lengthComputable: true, loaded: 512 * 1024, total: 1024 * 1024 });
        progressSnapshots.push(h.doc.getElementById('emas-upload-status')?.textContent || h.doc.getElementById('ems-upload-status')?.textContent || '');
        xhr.upload.onprogress({ lengthComputable: true, loaded: 1024 * 1024, total: 1024 * 1024 });
      }
      xhr.status = 201;
      xhr.responseText = JSON.stringify({
        id: 'src-komga-up',
        name: 'Komga 导入库',
        kind: 'offline_sqlite',
        schemaFormat: 'komga_sqlite_v1',
        walWarning: false,
      });
      xhr.onload();
    },
  });

  const body = h.doc.createElement('div');
  body.id = 'admin-tab-body';

  h.ctx.paintAdminBangumi(body, bgmStatus, [], {}, overview);

  // Friendly schemaFormat badges & walWarning alert
  assert.match(body.innerHTML, />Komga DB</);
  assert.match(body.innerHTML, />开放规范 v2</);
  assert.match(body.innerHTML, />开放规范 v1</);
  assert.match(body.innerHTML, />图库 v1</);
  assert.match(body.innerHTML, /extmeta-wal-warning/);
  assert.match(body.innerHTML, /未 Checkpoint 的 -wal 日志/);

  // 1. Add source modal: path tab shows -wal hint; upload tab uses XHR + FormData with metadata fields before file
  h.doc.getElementById('extmeta-source-add-btn').onclick();
  assert.match(h.doc.getElementById('emas-pane-path').innerHTML, /请先停止 Komga 或执行 WAL Checkpoint，勿遗漏 -wal/);
  const emasImportCovers = h.doc.getElementById('emas-import-covers');
  assert.ok(emasImportCovers);
  assert.equal(emasImportCovers.indeterminate, true);
  assert.doesNotMatch(h.modalRoot.innerHTML, /原图不压缩/);
  assert.doesNotMatch(h.modalRoot.innerHTML, /默认不选/);

  const uploadTabBtn = h.modalRoot.querySelector('button[data-emas-tab="upload"]');
  const pathTabBtn = h.modalRoot.querySelector('button[data-emas-tab="path"]');
  const kindSel = h.doc.getElementById('emas-kind');
  kindSel.value = 'tag_dictionary';
  uploadTabBtn.onclick();
  uploadTabBtn.onclick();
  assert.equal(kindSel.value, 'offline_sqlite');
  pathTabBtn.onclick();
  assert.equal(kindSel.value, 'tag_dictionary');
  uploadTabBtn.onclick();
  assert.match(h.doc.getElementById('emas-pane-upload').innerHTML, /client_max_body_size/);

  const schema = h.doc.getElementById('emas-schema');
  assert.equal(schema.disabled, false);
  schema.value = 'komga_sqlite_v1';
  schema.onchange();
  assert.equal(emasImportCovers.checked, true);
  schema.value = 'gallery_v1';
  schema.onchange();
  assert.equal(emasImportCovers.checked, false);
  schema.value = 'komga_sqlite_v1';
  schema.onchange();
  assert.equal(emasImportCovers.checked, true);

  schema.value = '';
  schema.onchange();
  assert.equal(emasImportCovers.indeterminate, true);
  h.doc.getElementById('emas-name').value = '我的 Komga DB';
  const fakeDbFile = { name: 'database.sqlite', size: 1024 * 1024 };
  h.doc.getElementById('emas-upload-file').files = [fakeDbFile];
  await h.doc.getElementById('emas-upload-btn').onclick();
  await flushMicrotasks();

  assert.equal(h.xhrCalls.length, 1);
  const addXhr = h.xhrCalls[0];
  assert.equal(addXhr.method, 'POST');
  assert.equal(addXhr.url, '/admin/api/metadata/sources/upload');
  assert.equal(addXhr.withCredentials, true);
  assert.equal(addXhr.headers['X-FK115-User-Id'], 'u-admin');
  assert.equal(addXhr.headers['X-FK115-UI'], '1');
  const addEntries = addXhr.body.entries();
  assert.equal(addEntries[0][0], 'name', 'metadata fields must precede file part for direct streaming');
  assert.equal(addXhr.body.get('importCovers'), null);
  assert.equal(addEntries[addEntries.length - 1][0], 'file');
  assert.equal(addEntries[addEntries.length - 1][1], fakeDbFile);
  assert.match(progressSnapshots[0], /50%/);

  // 2. Edit source modal: shows walWarning & supports streaming upload replacement with sourceId before file
  body.querySelector('button[data-extmeta-src-edit="src-komga"]').onclick();
  assert.match(h.doc.getElementById('modal-body').innerHTML, /未 Checkpoint 的 -wal 日志/);
  assert.match(h.doc.getElementById('ems-pane-path').innerHTML, /请先停止 Komga 或执行 WAL Checkpoint/);
  assert.equal(h.doc.getElementById('ems-import-covers').checked, false);

  h.modalRoot.querySelector('button[data-ems-tab="upload"]').onclick();
  const dict = h.doc.getElementById('ems-tag-dict');
  assert.equal(dict.value, 'dict-1');
  dict.value = '';
  h.doc.getElementById('ems-upload-file').files = [fakeDbFile];
  await h.doc.getElementById('ems-upload-btn').onclick();
  await flushMicrotasks();

  assert.equal(h.xhrCalls.length, 2);
  const editEntries = h.xhrCalls[1].body.entries();
  assert.deepEqual(editEntries[0], ['sourceId', 'src-komga']);
  assert.equal(editEntries[editEntries.length - 1][0], 'file');
  assert.equal(h.xhrCalls[1].body.get('tagDictSourceId'), '');
  assert.equal(h.xhrCalls[1].body.get('importCovers'), 'false');

  body.querySelector('button[data-extmeta-src-edit="src-v2"]').onclick();
  h.modalRoot.querySelector('button[data-ems-tab="upload"]').onclick();
  assert.match(h.doc.getElementById('ems-pane-upload').innerHTML, /仓库订阅管理.*关联标签词典/);
  for (const id of ['ems-enabled', 'ems-tag-dict', 'ems-tag-mode', 'ems-auto-update']) {
    assert.equal(h.doc.getElementById(id).disabled, true);
  }
  h.doc.getElementById('ems-upload-file').files = [fakeDbFile];
  await h.doc.getElementById('ems-upload-btn').onclick();
  assert.equal(h.xhrCalls[2].body.get('tagDictSourceId'), 'dict-1');

  body.querySelector('button[data-extmeta-src-edit="src-v2"]').onclick();
  h.modalRoot.querySelector('button[data-ems-tab="upload"]').onclick();
  h.modalRoot.querySelector('button[data-ems-tab="path"]').onclick();
  assert.equal(h.doc.getElementById('ems-tag-dict').disabled, false);
});

test('upload authentication failures close the modal and recover the current route', async () => {
  const h = createV34Harness({
    includeRouter: true,
    pathname: '/admin',
    search: '?tab=bangumi',
    apiHandler: async (url) => {
      if (url === '/admin/api/auth/status') {
        return { claimed: true, authenticated: true, userId: 'new-admin', isAdmin: true };
      }
      return {};
    },
    xhrHandler: () => {},
  });
  const upload = (status, code, changeUser = false) => {
    h.ctx.openModal({ title: 'Upload', bodyHTML: '<input type="file">' });
    const pending = h.ctx.xhrUploadFormData('/admin/api/metadata/sources/upload', new FakeFormData());
    const xhr = h.xhrCalls.at(-1);
    if (changeUser) h.state.auth.userId = 'new-admin';
    xhr.status = status;
    xhr.responseText = JSON.stringify({ error: code });
    xhr.onload();
    return pending;
  };
  await assert.rejects(upload(401, 'UNAUTHORIZED'), { status: 401, code: 'UNAUTHORIZED' });
  assert.equal(h.modalRoot.innerHTML, '');
  assert.deepEqual(h.navigated, ['/login?redirect=%2Fadmin%3Ftab%3Dbangumi']);

  h.setLocation('/admin', '?tab=bangumi');
  await assert.rejects(upload(409, 'OTHER_CONFLICT'), { status: 409, code: 'OTHER_CONFLICT' });
  assert.ok(h.modalRoot.firstElementChild);
  await assert.rejects(upload(409, 'USER_CONTEXT_MISMATCH'), { status: 409, code: 'USER_CONTEXT_MISMATCH' });
  await flushMicrotasks();
  assert.equal(h.modalRoot.innerHTML, '');
  assert.equal(h.state.auth.userId, 'new-admin');
  assert.equal(h.getCurrentRenderTarget(), 'admin');

  h.state.auth.userId = 'old-admin';
  await assert.rejects(upload(200, '', true), { code: 'USER_CONTEXT_MISMATCH' });
  await flushMicrotasks();
  assert.equal(h.modalRoot.innerHTML, '');

  h.state.auth.userId = 'old-admin';
  h.ctx.openModal({ title: 'Upload', bodyHTML: '<input type="file">' });
  await h.ctx.route();
  assert.equal(h.modalRoot.innerHTML, '');
});


test('book Bangumi modal lists and filters relations, then refreshes metadata and the cover on bind and clear', async () => {
  const base = '/admin/api/books/fixture/bangumi';
  const detail = {
    seriesId: 'series',
    seriesTitle: 'Fixture series',
    book: { name: 'Volume.cbz', metadata: { title: 'Local title' } },
    rawBookMeta: { bgmSubjectId: 0 },
  };
  let failWrite = '';
  const candidates = [
    { subjectId: 101, group: 'tankobon', relationLabel: '单行本', name: 'Volume 1', date: '2020-01-01' },
    { subjectId: 102, group: 'related', relationLabel: '前传', nameCn: '第０卷', name: 'ゼロ巻', coverUrl: 'https://covers.example/prequel' },
    { subjectId: 103, group: 'related', relationLabel: '番外篇', name: 'Side story', isNsfw: true },
    { subjectId: 100, group: 'parent', relationLabel: '所属系列', name: 'Fixture series' },
  ];
  const h = createV34Harness({
    includeBookDetail: true,
    pathname: '/book/fixture',
    apiHandler: async (url, opts = {}) => {
      if (url === '/admin/api/books/fixture/detail') return detail;
      if (url.startsWith(base + '/candidates')) {
        return {
          seriesBound: detail.seriesBangumiBound,
          currentSubjectId: detail.rawBookMeta.bgmSubjectId,
          candidates,
        };
      }
      if (url.startsWith(base + '/binding')) {
        if (opts.method === failWrite) throw new Error('匹配操作失败');
        detail.rawBookMeta.bgmSubjectId = opts.method === 'PUT' ? opts.body.subjectId : 0;
        detail.book.metadata.title = opts.method === 'PUT' ? '新卷标题' : 'Local title';
        return {};
      }
      return [];
    },
  });
  const byID = (id) => h.doc.getElementById(id);
  const hasBookBindBtn = () => byID('page-content').querySelectorAll('button')
    .some((b) => /选择 Bangumi 单卷|绑定 Bangumi|单卷 Bangumi/.test(b.textContent));
  h.ctx.paintBookDetail('fixture', detail, []);
  assert.equal(byID('bk-bind-bangumi'), null);
  assert.equal(hasBookBindBtn(), false);

  detail.seriesBangumiBound = true;
  h.ctx.paintBookDetail('fixture', detail, []);
  assert.match(byID('bk-bind-bangumi').textContent, /选择 Bangumi 单卷/);
  assert.equal(byID('bkb-clear'), null);
  byID('bk-bind-bangumi').onclick();
  await flushMicrotasks();
  const list = byID('bkb-candidates');
  assert.match(list.innerHTML, /<h4>单行本<\/h4>/);
  assert.match(list.innerHTML, /番外 \/ 前传 \/ 画集 \/ 其他关联书籍/);
  assert.match(list.innerHTML, /2020-01-01/);
  assert.match(list.innerHTML, /https:\/\/covers\.example\/prequel/);
  assert.equal(byID('bkb-clear').hidden, true);
  assert.match(list.querySelector('button[data-bkb-subject="103"]').innerHTML, /badge-danger.*>NSFW<\/span>/);
  assert.doesNotMatch(list.querySelector('button[data-bkb-subject="101"]').innerHTML, />NSFW<\/span>/);
  const filter = byID('bkb-filter');
  for (const query of ['0', '前传', 'ゼロ巻']) {
    filter.value = query;
    filter.oninput();
    assert.ok(list.querySelector('button[data-bkb-subject="102"]'));
    assert.equal(list.querySelector('button[data-bkb-subject="101"]'), null);
    assert.equal(list.querySelector('button[data-bkb-subject="103"]'), null);
  }

  await byID('bkb-refresh').onclick();
  assert.ok(h.apiCalls.some(({ url }) => url === base + '/candidates?live=1'));
  const before = byID('book-cover-img').src;
  failWrite = 'PUT';
  await list.querySelector('button[data-bkb-subject="102"]').onclick();
  assert.equal(byID('bkb-status').textContent, '匹配操作失败');
  assert.deepEqual(h.toasts.at(-1), { msg: '匹配操作失败', kind: 'error' });
  assert.ok(byID('bkb-refresh'));
  failWrite = '';
  await list.querySelector('button[data-bkb-subject="102"]').onclick();
  const bind = h.apiCalls.find(({ method }) => method === 'PUT');
  assert.equal(bind.url, base + '/binding?live=1');
  assert.equal(bind.opts.body.subjectId, 102);
  assert.equal(bind.opts.headers['X-FK115-User-Id'], h.state.auth.userId);
  assert.equal(h.modalRoot.innerHTML, '');
  const page = byID('page-content');
  assert.equal(page.querySelector('.badge-bgm').href, 'https://bgm.tv/subject/102');
  assert.match(page.innerHTML, /新卷标题/);
  const boundCover = byID('book-cover-img').src;
  assert.notEqual(boundCover, before);

  byID('bk-bind-bangumi').onclick();
  await flushMicrotasks();
  assert.equal(byID('bkb-clear').hidden, false);
  assert.equal(byID('bkb-clear').className, 'book-bangumi-clear');
  assert.equal(byID('bkb-candidates').querySelector('button[data-bkb-subject="102"]').getAttribute('aria-pressed'), 'true');
  failWrite = 'DELETE';
  await byID('bkb-clear').onclick();
  assert.equal(byID('bkb-status').textContent, '匹配操作失败');
  assert.deepEqual(h.toasts.at(-1), { msg: '匹配操作失败', kind: 'error' });
  assert.equal(byID('bkb-clear').hidden, false);
  failWrite = '';
  await byID('bkb-clear').onclick();
  assert.ok(h.apiCalls.some(({ url, method }) => url === base + '/binding' && method === 'DELETE'));
  assert.equal(byID('page-content').querySelector('.badge-bgm'), null);
  assert.notEqual(byID('book-cover-img').src, boundCover);

  h.state.auth.isAdmin = false;
  h.ctx.paintBookDetail('fixture', detail, []);
  assert.equal(byID('bk-bind-bangumi'), null);
  assert.equal(hasBookBindBtn(), false);
});


test('book Bangumi modal navigates away when a newly NSFW series is hidden', async () => {
  const detail = {
    seriesId: 'fixture-series', seriesBangumiBound: true,
    book: { name: 'Volume.cbz', metadata: {} }, rawBookMeta: {},
  };
  let saved = false;
  const h = createV34Harness({
    includeBookDetail: true,
    pathname: '/book/fixture',
    apiHandler: async (url, opts) => {
      if (url.endsWith('/candidates')) return {
        seriesBound: true,
        candidates: [{ subjectId: 101, group: 'tankobon', name: 'Volume', isNsfw: true }],
      };
      if (url.endsWith('/binding') && opts.method === 'PUT') {
        saved = true;
        return { isNsfw: true };
      }
      if (url.endsWith('/detail') && saved) throw Object.assign(new Error('Book not found.'), { status: 404 });
      return [];
    },
  });
  h.state.auth.showNsfw = false;
  h.ctx.paintBookDetail('fixture', detail, []);
  h.doc.getElementById('bk-bind-bangumi').onclick();
  await flushMicrotasks();
  await h.doc.getElementById('bkb-candidates').querySelector('button[data-bkb-subject="101"]').onclick();
  assert.equal(h.modalRoot.innerHTML, '');
  assert.deepEqual(h.navigated, ['/libraries']);
  assert.match(h.toasts.at(-1).msg, /NSFW.*已隐藏/);
  assert.ok(!h.toasts.some((toast) => toast.kind === 'error'));
});

test('book details let admins clear a residual Bangumi binding after the series is unbound', async () => {
  const detail = {
    seriesId: 'fixture-series', seriesBangumiBound: false,
    book: { name: 'Volume.cbz', metadata: {} }, rawBookMeta: { bgmSubjectId: 101 },
  };
  const h = createV34Harness({
    includeBookDetail: true,
    pathname: '/book/fixture',
    apiHandler: async (url, opts) => {
      if (url.endsWith('/candidates')) return {
        seriesBound: false, currentSubjectId: detail.rawBookMeta.bgmSubjectId, candidates: [],
      };
      if (url.endsWith('/binding') && opts.method === 'DELETE') detail.rawBookMeta.bgmSubjectId = 0;
      if (url.endsWith('/detail')) return detail;
      return [];
    },
  });
  const byID = (id) => h.doc.getElementById(id);
  h.ctx.paintBookDetail('fixture', detail, []);
  assert.match(byID('bk-bind-bangumi').textContent, /管理单卷 Bangumi 匹配/);
  byID('bk-bind-bangumi').onclick();
  await flushMicrotasks();
  assert.match(byID('bkb-status').textContent, /所属系列未绑定 Bangumi，暂不支持重新选择关联书籍/);
  assert.equal(byID('bkb-refresh').hidden, true);
  assert.equal(byID('bkb-filter-field').hidden, true);
  assert.equal(byID('bkb-clear').hidden, false);
  assert.equal(byID('bkb-candidates').innerHTML, '');
  await byID('bkb-clear').onclick();
  assert.ok(h.apiCalls.some(({ method, url }) => method === 'DELETE' && url.endsWith('/bangumi/binding')));
  assert.equal(byID('bk-bind-bangumi'), null);
  assert.equal(byID('page-content').querySelector('.badge-bgm'), null);
});

test('openBangumiMatchModal anchors top, places source switcher below search input, and guards userEditedSearch against async overview', async () => {
  const modalSlice = extractSlice('  function openBangumiMatchModal(seriesID, detail) {', '  // --- Metadata Edit Modal ---');
  const stripSlice = extractSlice('  function stripArchiveExt(raw) {', '  function openBangumiMatchModal(seriesID, detail) {');

  const elements = new Map();
  const makeEl = (id, tag = 'DIV') => {
    const listeners = new Map();
    const el = {
      id,
      tagName: tag,
      value: '',
      placeholder: '',
      textContent: '',
      title: '',
      disabled: false,
      isConnected: true,
      style: {},
      innerHTML: '',
      querySelectorAll() { return []; },
      addEventListener(ev, fn) {
        if (!listeners.has(ev)) listeners.set(ev, []);
        listeners.get(ev).push(fn);
      },
      trigger(ev, payload = {}) {
        for (const fn of listeners.get(ev) || []) fn(payload);
      },
    };
    elements.set(id, el);
    return el;
  };

  let resolveOverview = null;
  let capturedModalCfg = null;
  const candidateCalls = [];
  const ctx = {
    routeSeq: 1,
    state: { taxonomies: { loaded: true }, extSourceNames: {} },
    esc: (v) => String(v == null ? '' : v),
    bgmScoreBreakdownHTML: () => '',
    bumpCoverVersion: () => {},
    toast: () => {},
    closeModal: () => {},
    renderSeriesDetail: () => {},
    confirmModal: async () => true,
    document: { getElementById: (id) => elements.get(id) || null },
    api: async (url) => {
      if (url === '/admin/api/metadata/overview') {
        return new Promise((resolve) => { resolveOverview = resolve; });
      }
      candidateCalls.push(url);
      return { candidates: [] };
    },
    openModal: (cfg) => {
      capturedModalCfg = cfg;
      makeEl('bgm-search-q', 'INPUT').value = '原始标题';
      makeEl('bgm-candidates-box', 'DIV').innerHTML = cfg.bodyHTML;
      makeEl('bgm-parsed-hint', 'DIV');
      makeEl('bgm-source-switcher-wrap', 'DIV');
      makeEl('bgm-source-select', 'SELECT').value = 'bangumi';
      makeEl('bgm-auto-btn', 'BUTTON');
      makeEl('bgm-search-btn', 'BUTTON');
      cfg.onMount();
    },
  };

  vm.runInNewContext(`${stripSlice}\n${modalSlice}\nthis.openBangumiMatchModal = openBangumiMatchModal;`, ctx);
  ctx.openBangumiMatchModal('SER1234567890', {
    originalName: '原始标题',
    libraryId: 'LIB1234567890',
    rawMeta: {},
  });

  assert.equal(capturedModalCfg.anchored, true, 'openBangumiMatchModal must use anchored top layout');
  assert.equal(capturedModalCfg.stable, true, 'openBangumiMatchModal must use stable dialog height');
  const searchPos = capturedModalCfg.subheadHTML.indexOf('id="bgm-search-q"');
  const switcherPos = capturedModalCfg.subheadHTML.indexOf('id="bgm-source-switcher-wrap"');
  assert.ok(searchPos >= 0 && switcherPos > searchPos, '#bgm-source-switcher-wrap must render below #bgm-search-q');
  assert.match(elements.get('bgm-candidates-box').innerHTML, /class="spinner"/, 'initial body renders loading spinner before overview resolves');

  // User starts typing before async /admin/api/metadata/overview returns
  const searchInput = elements.get('bgm-search-q');
  searchInput.value = '用户正在输入的词';
  searchInput.trigger('input');

  // Async overview resolves preferring an external source first in the library chain
  resolveOverview({
    sources: [{ id: 'ext-1', name: '离线扩展源', kind: 'offline_sqlite', ready: true, enabled: true }],
    libraryChains: { LIB1234567890: ['ext-1', 'bangumi'] },
  });
  await new Promise((r) => setImmediate(r));

  // Must populate source dropdown options WITHOUT clobbering searchInput.value or auto-running search,
  // and MUST replace the permanent loading spinner with an idle prompt to submit the edited query.
  assert.equal(searchInput.value, '用户正在输入的词');
  assert.equal(elements.get('bgm-source-select').value, 'bangumi', 'must keep active source while user is editing');
  assert.equal(candidateCalls.length, 0, 'must not auto-trigger search while user is editing');
  assert.doesNotMatch(elements.get('bgm-candidates-box').innerHTML, /class="spinner"/, 'must clear permanent loading spinner when user edited query without submitting');
  assert.match(elements.get('bgm-candidates-box').innerHTML, /已修改关键词，请按回车或点击「搜索候选」开始检索。/);
});

