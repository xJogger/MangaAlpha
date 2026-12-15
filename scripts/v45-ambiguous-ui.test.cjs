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
