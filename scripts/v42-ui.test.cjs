'use strict';

const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const { test } = require('node:test');
const vm = require('node:vm');
const { readAppJSSource } = require('./ui-bundle.cjs');

const appSource = readAppJSSource();
const cssSource = fs.readFileSync(path.join(__dirname, '../internal/httpserver/static/ui/app.css'), 'utf8');

function extractSlice(startMarker, endMarker, source = appSource) {
  const start = source.indexOf(startMarker);
  assert.ok(start >= 0, `missing start marker: ${startMarker}`);
  const end = endMarker ? source.indexOf(endMarker, start + startMarker.length) : source.length;
  assert.ok(end > start, `missing end marker: ${endMarker}`);
  return source.slice(start, end);
}

// Lightweight DOM container parser supporting nested card updates, querySelector, querySelectorAll, form/input/select/textarea/button controls.
function createInteractiveContainer() {
  const byId = new Map();
  let controls = [];

  function parseAttrs(raw) {
    const map = new Map();
    for (const m of String(raw || '').matchAll(/([a-zA-Z0-9_-]+)(?:=(?:"([^"]*)"|'([^']*)'))?/g)) {
      map.set(m[1], m[2] !== undefined ? m[2] : (m[3] !== undefined ? m[3] : ''));
    }
    return map;
  }

  function makeNode(tag, attrsRaw = '', innerText = '') {
    const attrs = parseAttrs(attrsRaw);
    let html = '';
    const node = {
      tagName: tag.toUpperCase(),
      id: attrs.get('id') || '',
      name: attrs.get('name') || '',
      type: attrs.get('type') || (tag.toLowerCase() === 'button' ? 'button' : ''),
      value: attrs.get('value') || '',
      checked: attrs.has('checked'),
      disabled: attrs.has('disabled'),
      hidden: attrs.has('hidden'),
      isConnected: true,
      files: [],
      textContent: innerText.replace(/<[^>]+>/g, '').trim(),
      classList: {
        _set: new Set((attrs.get('class') || '').split(/\s+/).filter(Boolean)),
        add(c) { this._set.add(c); },
        remove(c) { this._set.delete(c); },
        contains(c) { return this._set.has(c); },
        toggle(c, force) {
          if (force === undefined) {
            if (this._set.has(c)) this._set.delete(c);
            else this._set.add(c);
          } else if (force) this._set.add(c);
          else this._set.delete(c);
        },
      },
      getAttribute(k) { return attrs.has(k) ? attrs.get(k) : null; },
      setAttribute(k, v) { attrs.set(k, String(v)); },
      removeAttribute(k) { attrs.delete(k); },
      hasAttribute(k) { return attrs.has(k); },
      get innerHTML() { return html; },
      set innerHTML(val) {
        html = String(val || '');
        if (this.id === 'admin-feedback-card' || this.id === 'root-body') {
          indexTree(this, html);
        }
      },
      querySelector(sel) { return queryOne(this, sel); },
      querySelectorAll(sel) { return queryAll(this, sel); },
      closest() { return null; },
    };
    if (node.id) byId.set(node.id, node);
    return node;
  }

  function indexTree(scopeNode, html) {
    const prevNodes = scopeNode._descendants || [];
    for (const prev of prevNodes) {
      if (prev.id && byId.get(prev.id) === prev && prev !== scopeNode) byId.delete(prev.id);
    }
    const found = [];
    const register = (tag, attrsRaw, inner = '') => {
      const n = makeNode(tag, attrsRaw, inner);
      found.push(n);
      return n;
    };

    for (const m of html.matchAll(/<(div|section|nav|form|button|input|select|textarea|span|a|details)\b([^>]*)>/gi)) {
      const tag = m[1].toLowerCase();
      const attrsRaw = m[2];
      if (tag === 'div' && /\bid="admin-feedback-card"/.test(attrsRaw) && scopeNode.id !== 'admin-feedback-card') {
        const cardStart = m.index + m[0].length;
        const diagIdx = html.indexOf('<div class="card" id="admin-diagnostics-card">', cardStart);
        const cardHTML = diagIdx > cardStart ? html.slice(cardStart, diagIdx) : html.slice(cardStart);
        const cardNode = register('div', attrsRaw);
        cardNode._rawHTML = cardHTML;
        cardNode.innerHTML = cardHTML;
        continue;
      }
      if (tag === 'select') {
        const closeIdx = html.indexOf('</select>', m.index);
        const body = closeIdx > m.index ? html.slice(m.index + m[0].length, closeIdx) : '';
        const node = register(tag, attrsRaw, body);
        const firstOpt = body.match(/<option\b[^>]*value="([^"]*)"/i);
        const selOpt = body.match(/<option\b[^>]*value="([^"]*)"[^>]*selected/i);
        node.value = selOpt ? selOpt[1] : (firstOpt ? firstOpt[1] : '');
        continue;
      }
      if (tag === 'button' || tag === 'a') {
        const closeIdx = html.indexOf(`</${tag}>`, m.index);
        const inner = closeIdx > m.index ? html.slice(m.index + m[0].length, closeIdx) : '';
        register(tag, attrsRaw, inner);
        continue;
      }
      register(tag, attrsRaw);
    }
    scopeNode._descendants = found;
    if (scopeNode.id === 'root-body') controls = found;
  }

  function matchSel(node, sel) {
    if (!node) return false;
    if (sel.startsWith('#')) return node.id === sel.slice(1);
    const attrEq = sel.match(/^([a-z0-9-]*)?\[([a-zA-Z0-9_-]+)(?:="([^"]*)")?\]$/);
    if (attrEq) {
      if (attrEq[1] && node.tagName.toLowerCase() !== attrEq[1].toLowerCase()) return false;
      if (attrEq[3] !== undefined) return node.getAttribute(attrEq[2]) === attrEq[3];
      return node.hasAttribute(attrEq[2]);
    }
    return false;
  }

  function queryAll(scopeNode, sel) {
    const list = scopeNode._descendants || controls;
    const out = [];
    for (const n of list) {
      if (matchSel(n, sel)) out.push(n);
      if (n._descendants && n !== scopeNode) {
        for (const sub of n._descendants) {
          if (matchSel(sub, sel)) out.push(sub);
        }
      }
    }
    return out;
  }

  function queryOne(scopeNode, sel) {
    if (sel.startsWith('#')) {
      const list = scopeNode._descendants || controls;
      for (const n of list) {
        if (n.id === sel.slice(1)) return n;
        if (n._descendants && n !== scopeNode) {
          const hit = n._descendants.find((sub) => sub.id === sel.slice(1));
          if (hit) return hit;
        }
      }
      return byId.get(sel.slice(1)) || null;
    }
    return queryAll(scopeNode, sel)[0] || null;
  }

  const root = makeNode('div', 'id="root-body"');
  return { root, byId };
}

class MockFormData {
  constructor() { this.entries = []; }
  append(k, v, name) { this.entries.push([k, v, name]); }
  get(k) { const hit = this.entries.find(([key]) => key === k); return hit ? hit[1] : null; }
  getAll(k) { return this.entries.filter(([key]) => key === k).map(([, v]) => v); }
}

test('v4.2 #11: Official Feedback Center renders above #admin-diagnostics-card and handles unbound, online (badges/validation/MAFB- block/submit/unbind), and offline degraded states', async () => {
  const feedbackSlice = extractSlice('  // --- Admin Official Feedback Center Card ---', '  const coverRetryDelays');
  const settingsSlice = extractSlice('  // --- Admin Cache & Settings Tab ---', '  // --- Admin Security & API Keys Tab ---');

  function makeFeedbackHarness(apiImpl) {
    const dom = createInteractiveContainer();
    const toasts = [];
    const apiCalls = [];
    let confirmAnswer = true;
    const ctx = vm.createContext({
      Object,
      Array,
      Map,
      Set,
      Number,
      String,
      Boolean,
      Math,
      Promise,
      URLSearchParams,
      FormData: MockFormData,
      navigator: { userAgent: 'Mozilla/5.0' },
      location: { protocol: 'http:', hostname: '127.0.0.1', port: '25600', pathname: '/admin', search: '?tab=settings', hash: '', href: 'http://127.0.0.1:25600/admin?tab=settings' },
      history: { replaceState() {} },
      requestAnimationFrame: (fn) => fn(),
      document: {
        getElementById: (id) => dom.byId.get(id) || null,
      },
      setTimeout,
      clearTimeout,
      schedulePoll() {},
      stopPolling() {},
      routeSeq: 1,
      state: { auth: { userId: 'u-admin', isAdmin: true }, taxonomies: { loaded: true } },
      paintAdminUpdateBanner() {},
      selfUpdateLayoutLabel: (v) => v,
      selfUpdateProgressHTML: () => '',
      isSelfUpdateBusyState: () => false,
      bytesToMiBInput: (v, d) => String(v ? Number(v) / 1048576 : d),
      mibInputToBytes: (v) => String(Math.round(Number(v) * 1048576)),
      fmtMiB: () => '0 MiB',
      fmtBytes: (n) => `${n} B`,
      fmtTime: (t) => String(t || '-'),
      jumpToSection() {},
      confirmModal: async () => confirmAnswer,
      toast: (msg, kind = 'ok') => toasts.push({ msg, kind }),
      esc: (v) => String(v ?? '').replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;').replace(/"/g, '&quot;'),
      api: async (url, opts = {}) => {
        apiCalls.push({ url, method: (opts.method || 'GET').toUpperCase(), body: opts.body });
        if (url === '/admin/api/cache') return { entries: {}, seriesThumbnails: {}, bangumiCovers: {} };
        if (url === '/admin/api/settings') return { listenPort: '25600', portEditable: 'false', portManagedBy: 'docker' };
        if (url === '/admin/api/diagnostics?limit=80') return { status: { eventsCount: 3, totalBytes: 512 }, events: [] };
        if (url === '/admin/api/update/status') return { currentVersion: 'v4.2.0' };
        if (url === '/admin/api/archive-passwords') return { groups: [], totalBindings: 0 };
        return apiImpl(url, opts);
      },
    });
    vm.runInContext(feedbackSlice + '\n' + settingsSlice, ctx);
    return { ctx, dom, toasts, apiCalls, setConfirm: (v) => { confirmAnswer = v; } };
  }

  // 1. Unbound -> bind clears input immediately, never echoes plaintext code, transitions to online with M Maintainer badge
  let feedbackState = { bound: false, portalUrl: 'https://malpha.cc/feedback' };
  const onlinePayload = {
    bound: true,
    online: true,
    tier: 'regular',
    tierLabel: '正式用户',
    nickname: 'xJogger',
    githubLogin: 'xJogger',
    codeTail: 'ABCD',
    portalUrl: 'https://malpha.cc/feedback',
    canSubmitNow: true,
    blockReason: '',
    imagesDisabled: false,
    limits: { maxPending: 5, maxPerDay: 5, maxPerHour: 3, maxImages: 2, maxImageBytes: 3145728, minDescChars: 10, maxDescChars: 4000 },
    quota: { dailyLimit: 5, maxImages: 2 },
    stats: { totalSubmitted: 2, openCount: 1, acceptedCount: 1 },
    badges: [
      { code: 'maintainer', name: 'Maintainer', label: 'Maintainer', description: 'MangaAlpha 核心维护者', icon: 'maintainer', tier: 4, isFeatured: true },
    ],
    recent: [
      {
        id: 'fb_001',
        category: 'bug',
        title: '电纸书封面刷新异常',
        status: 'accepted',
        statusLabel: '已采纳',
        maintainerReply: '已在下个版本修复',
        githubIssueUrl: 'https://github.com/xJogger/MangaAlpha/issues/99',
        webDetailUrl: 'https://malpha.cc/feedback#fb_001',
        createdAt: '2026-12-09T10:00:00Z',
      },
    ],
  };

  const h = makeFeedbackHarness(async (url, opts) => {
    if (url === '/admin/api/feedback/status') return feedbackState;
    if (url === '/admin/api/feedback/bind' && opts.method === 'POST') {
      feedbackState = onlinePayload;
      return feedbackState;
    }
    if (url === '/admin/api/feedback/bind' && opts.method === 'DELETE') {
      feedbackState = { bound: false, portalUrl: 'https://malpha.cc/feedback' };
      return feedbackState;
    }
    if (url === '/admin/api/feedback/submit' && opts.method === 'POST') {
      return { id: 'fb_new_42', status: 'pending', webDetailUrl: 'https://malpha.cc/feedback#fb_new_42' };
    }
    return {};
  });

  const flushAsync = () => new Promise((resolve) => setTimeout(resolve, 0));

  await h.ctx.renderAdminSettings(h.dom.root);
  const fullHTML = h.dom.root.innerHTML;
  const fbPos = fullHTML.indexOf('id="admin-feedback-card"');
  const diagPos = fullHTML.indexOf('id="admin-diagnostics-card"');
  assert.ok(fbPos >= 0 && diagPos > fbPos, '#admin-feedback-card must render right above #admin-diagnostics-card');

  const card = h.dom.byId.get('admin-feedback-card');
  assert.match(card.innerHTML, /正在连接官方反馈中心…/);
  await flushAsync();
  assert.match(card.innerHTML, /https:\/\/malpha\.cc\/feedback/);
  assert.match(card.innerHTML, /前往官网领取反馈码/);

  // Bind a feedback code -> input is cleared immediately & plaintext code never appears in DOM
  const secretCode = 'MAFB-TEST-FAKE-CODE-1234';
  const codeInput = card.querySelector('#fb-bind-code');
  codeInput.value = secretCode;
  await card.querySelector('#fb-bind-form').onsubmit({ preventDefault() {} });
  assert.equal(codeInput.value, '', 'bind input must be cleared immediately on submit');
  assert.equal(card.innerHTML.includes(secretCode), false, 'plaintext feedback code must NEVER be echoed in DOM');
  assert.match(card.innerHTML, /@xJogger/);
  assert.match(card.innerHTML, /fb-badge-maintainer/);
  assert.match(card.innerHTML, /<span class="fb-badge-mark">M<\/span><span>Maintainer<\/span>/);
  assert.match(card.innerHTML, /尾号 ····ABCD/);
  assert.match(card.innerHTML, /累计提交 <strong>2<\/strong>/);
  assert.match(card.innerHTML, /已采纳 <strong>1<\/strong>/);
  assert.match(card.innerHTML, /排队中 <strong>1<\/strong>/);
  assert.match(card.innerHTML, /电纸书封面刷新异常/);
  assert.match(card.innerHTML, /维护者回复：已在下个版本修复/);
  assert.match(card.innerHTML, /https:\/\/malpha\.cc\/feedback#fb_001/);

  // Validation 1: short description (< 10 chars) blocked before hitting network
  const submitCountBefore = h.apiCalls.filter((c) => c.url === '/admin/api/feedback/submit').length;
  card.querySelector('#fb-description').value = '太短了';
  await card.querySelector('#fb-submit-form').onsubmit({ preventDefault() {} });
  assert.equal(h.apiCalls.filter((c) => c.url === '/admin/api/feedback/submit').length, submitCountBefore);
  assert.equal(card.querySelector('#fb-desc-warn').hidden, false);

  // Validation 2: description containing MAFB- is intercepted and never sent
  card.querySelector('#fb-description').value = '这里误贴了反馈码 MAFB-XXXX-YYYY-ZZZZ 请拦截';
  card.querySelector('#fb-description').oninput();
  assert.equal(card.querySelector('#fb-desc-warn').hidden, false);
  assert.match(card.querySelector('#fb-desc-warn').textContent, /MAFB-/);
  await card.querySelector('#fb-submit-form').onsubmit({ preventDefault() {} });
  assert.equal(h.apiCalls.filter((c) => c.url === '/admin/api/feedback/submit').length, submitCountBefore);

  // Valid submission with category, title, description, includeDiagnostics, and PNG attachment
  card.querySelector('#fb-category').value = 'eink';
  card.querySelector('#fb-title').value = '翻页闪烁建议';
  card.querySelector('#fb-description').value = '在墨水屏连续翻页二十次后出现轻微残影，希望能支持自定义刷新间隔。';
  card.querySelector('#fb-include-diag').checked = true;
  const imgInput = card.querySelector('#fb-images-input');
  imgInput.files = [{ name: 'screen.png', type: 'image/png', size: 1024 }];
  imgInput.onchange();
  await card.querySelector('#fb-submit-form').onsubmit({ preventDefault() {} });

  const submitCall = h.apiCalls.find((c) => c.url === '/admin/api/feedback/submit' && c.method === 'POST');
  assert.ok(submitCall, 'valid feedback form must POST /admin/api/feedback/submit');
  assert.equal(submitCall.body.get('category'), 'eink');
  assert.equal(submitCall.body.get('title'), '翻页闪烁建议');
  assert.equal(submitCall.body.get('includeDiagnostics'), 'true');
  assert.equal(submitCall.body.getAll('images').length, 1);
  assert.match(card.innerHTML, /fb_new_42/);
  assert.match(card.innerHTML, /https:\/\/malpha\.cc\/feedback#fb_new_42/);

  // Unbind returns to unbound state
  await card.querySelector('#fb-unbind-btn').onclick();
  assert.ok(h.apiCalls.some((c) => c.url === '/admin/api/feedback/bind' && c.method === 'DELETE'));
  assert.match(card.innerHTML, /未绑定/);

  // 2. Contributor badge & fallback tierLabel & canSubmitNow=false
  const contribHTML = h.ctx.renderAdminFeedbackCardHTML({
    ...onlinePayload,
    badges: [{ code: 'code_contributor', name: 'Contributor', label: 'Contributor', isFeatured: true }],
    canSubmitNow: false,
    blockReason: '今日提交次数已达上限',
  });
  assert.match(contribHTML, /fb-badge-contributor/);
  assert.match(contribHTML, /<span class="fb-badge-mark">C<\/span><span>Contributor<\/span>/);
  assert.match(contribHTML, /今日提交次数已达上限/);
  assert.match(contribHTML, /id="fb-submit-btn" disabled/);

  const noBadgeHTML = h.ctx.renderAdminFeedbackCardHTML({
    ...onlinePayload,
    badges: [],
    tierLabel: '新手观察期',
  });
  assert.match(noBadgeHTML, /新手观察期/);

  // 3. Offline degraded state must NOT break renderAdminSettings and Retry button bypasses negative cache via ?refresh=1
  const hOffline = makeFeedbackHarness(async (url) => {
    if (url === '/admin/api/feedback/status') {
      return { bound: true, online: false, error: '官方反馈服务暂时不可达', portalUrl: 'https://malpha.cc/feedback' };
    }
    if (url === '/admin/api/feedback/status?refresh=1') {
      return onlinePayload;
    }
    return {};
  });
  await hOffline.ctx.renderAdminSettings(hOffline.dom.root);
  await flushAsync();
  assert.match(hOffline.dom.root.innerHTML, /id="admin-diagnostics-card"/, 'offline feedback must not block diagnostics card');
  const offCard = hOffline.dom.byId.get('admin-feedback-card');
  assert.match(offCard.innerHTML, /暂不可达/);
  const retryBtn = offCard.querySelector('#fb-retry-btn');
  assert.ok(retryBtn, 'offline state must provide Retry button');
  assert.ok(offCard.querySelector('#fb-unbind-btn'), 'offline state must provide Unbind button');
  await retryBtn.onclick();
  assert.ok(
    hOffline.apiCalls.some((c) => c.url === '/admin/api/feedback/status?refresh=1' && c.method === 'GET'),
    'Retry button must request /admin/api/feedback/status?refresh=1 to bypass 60s backend negative cache'
  );
  assert.match(offCard.innerHTML, /@xJogger/, 'successful refresh retry must hydrate online feedback card');

  // 4. Slow/hanging /admin/api/feedback/status must NEVER block renderAdminSettings first paint,
  // hydrates in place on arrival, and discards stale responses after routeSeq changes.
  let resolveSlowStatus;
  const hSlow = makeFeedbackHarness((url) => {
    if (url === '/admin/api/feedback/status') {
      return new Promise((resolve) => {
        resolveSlowStatus = resolve;
      });
    }
    return Promise.resolve({});
  });
  await hSlow.ctx.renderAdminSettings(hSlow.dom.root);
  assert.equal(typeof resolveSlowStatus, 'function', 'feedback status request must be fired asynchronously');
  const slowHTML = hSlow.dom.root.innerHTML;
  assert.match(slowHTML, /id="admin-low-bandwidth-card"/, 'other settings cards must render immediately while feedback status is pending');
  assert.match(slowHTML, /id="sys-settings-form"/, 'system settings form must render immediately while feedback status is pending');
  assert.match(slowHTML, /id="admin-diagnostics-card"/, '#admin-diagnostics-card must render immediately while feedback status is pending');
  const slowFbPos = slowHTML.indexOf('id="admin-feedback-card"');
  const slowDiagPos = slowHTML.indexOf('id="admin-diagnostics-card"');
  assert.ok(slowFbPos >= 0 && slowDiagPos > slowFbPos, 'placeholder #admin-feedback-card must appear above #admin-diagnostics-card');
  const slowCard = hSlow.dom.byId.get('admin-feedback-card');
  assert.match(slowCard.innerHTML, /正在连接官方反馈中心…/, 'first paint must render lightweight connecting placeholder');

  resolveSlowStatus(onlinePayload);
  await flushAsync();
  assert.match(slowCard.innerHTML, /@xJogger/, 'resolved async status must populate feedback card in place');
  assert.ok(slowCard.querySelector('#fb-submit-form'), 'hydrated feedback card must bind submit form');
  assert.ok(slowCard.querySelector('#fb-unbind-btn'), 'hydrated feedback card must bind unbind button');

  // Route change while feedback status is pending -> late response must be discarded.
  let resolveStaleStatus;
  const hStale = makeFeedbackHarness((url) => {
    if (url === '/admin/api/feedback/status') {
      return new Promise((resolve) => {
        resolveStaleStatus = resolve;
      });
    }
    return Promise.resolve({});
  });
  await hStale.ctx.renderAdminSettings(hStale.dom.root);
  const staleCard = hStale.dom.byId.get('admin-feedback-card');
  assert.match(staleCard.innerHTML, /正在连接官方反馈中心…/);
  hStale.ctx.routeSeq += 1;
  resolveStaleStatus(onlinePayload);
  await flushAsync();
  assert.match(staleCard.innerHTML, /正在连接官方反馈中心…/, 'late feedback response after route change must be discarded');
  assert.equal(staleCard.innerHTML.includes('@xJogger'), false, 'late response must not overwrite DOM after routeSeq change');

  // Network/HTTP error on async status fetch degrades to retryable card whose Retry uses ?refresh=1.
  const hRejected = makeFeedbackHarness(async (url) => {
    if (url === '/admin/api/feedback/status') {
      throw new Error('feedback backend unreachable');
    }
    if (url === '/admin/api/feedback/status?refresh=1') {
      return { bound: false, portalUrl: 'https://malpha.cc/feedback' };
    }
    return {};
  });
  await hRejected.ctx.renderAdminSettings(hRejected.dom.root);
  await flushAsync();
  const rejCard = hRejected.dom.byId.get('admin-feedback-card');
  assert.match(rejCard.innerHTML, /feedback backend unreachable/);
  assert.ok(rejCard.querySelector('#fb-retry-btn'), 'rejected status fetch must offer Retry button');
  await rejCard.querySelector('#fb-retry-btn').onclick();
  assert.match(rejCard.innerHTML, /前往官网领取反馈码/);
});

test('v4.2 #12: renderAdminJobs conditionally hides #job-sec-ingest when empty and shows 7th pill + table when non-empty', async () => {
  const jobsSlice = extractSlice('  // --- Admin Jobs Tab (Adaptive Polling ONLY when active!) ---', '  // --- Admin Cache & Settings Tab ---');

  async function runJobsCase(ingestLogs) {
    const dom = createInteractiveContainer();
    const pollCalls = [];
    const ctx = vm.createContext({
      Object,
      Array,
      Map,
      Set,
      Number,
      String,
      Boolean,
      Math,
      Date,
      URLSearchParams,
      location: { pathname: '/admin', search: '?tab=jobs' },
      history: { state: null, replaceState() {} },
      localStorage: { getItem: () => '0', setItem() {} },
      document: {
        getElementById: (id) => dom.byId.get(id) || null,
      },
      window: { matchMedia: () => ({ matches: true }) },
      routeSeq: 1,
      state: { routeSeq: 1, adminTab: 'jobs', auth: { userId: 'u-admin', isAdmin: true } },
      currentUserId: () => 'u-admin',
      esc: (v) => String(v ?? '').replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;').replace(/"/g, '&quot;'),
      fmtTime: (t) => String(t || '-'),
      providerLabel: (p) => String(p || ''),
      pipelineStageLabel: (s) => String(s || ''),
      renderMaintJobRows: () => '',
      bindMaintCancelButtons() {},
      bumpCoverVersion() {},
      toast() {},
      schedulePoll: (fn, ms, seq) => pollCalls.push({ fn, ms, seq }),
      stopPolling() {},
      api: async (url) => {
        if (url.startsWith('/admin/api/ingest-logs')) return ingestLogs;
        return [];
      },
    });
    vm.runInContext(jobsSlice, ctx);
    await ctx.renderAdminJobs(dom.root);
    return { html: dom.root.innerHTML, pills: dom.root.querySelectorAll('button[data-job-jump]'), pollCalls };
  }

  // Empty ingest logs -> strictly 6 pills, no #job-sec-ingest
  const emptyRes = await runJobsCase([]);
  assert.deepEqual(
    emptyRes.pills.map((p) => p.getAttribute('data-job-jump')),
    ['kobo', 'pipelines', 'scans', 'scrapes', 'covers', 'maint']
  );
  assert.equal(emptyRes.html.includes('id="job-sec-ingest"'), false);
  assert.equal(emptyRes.pollCalls.length, 0);

  // Non-empty ingest logs (including running item) -> 7th pill + #job-sec-ingest + active polling
  const nonEmptyRes = await runJobsCase([
    {
      seq: 12,
      ingestId: 'ing_12',
      source: 'rclone-hook',
      libraryId: 'lib-1',
      libraryName: '本地主库',
      providerType: 'local',
      action: 'refresh',
      pathsSummary: 'SeriesA/Vol01.cbz',
      status: 'success',
      seriesAdded: 1,
      booksAdded: 2,
      booksRemoved: 1,
      scrapeTriggered: true,
      error: '',
      createdAt: '2026-12-10T10:00:00Z',
      completedAt: '2026-12-10T10:00:04Z',
    },
    {
      seq: 13,
      ingestId: 'ing_13',
      source: 'cd2-sync',
      libraryId: 'lib-2',
      libraryName: 'WebDAV 书库',
      providerType: 'webdav',
      action: 'refresh',
      pathsSummary: 'SeriesB/Vol03.cbz',
      status: 'waiting_scan',
      seriesAdded: 0,
      booksAdded: 0,
      booksRemoved: 0,
      scrapeTriggered: false,
      error: '',
      createdAt: '2026-12-10T10:01:00Z',
    },
  ]);
  assert.deepEqual(
    nonEmptyRes.pills.map((p) => p.getAttribute('data-job-jump')),
    ['kobo', 'pipelines', 'scans', 'scrapes', 'covers', 'maint', 'ingest']
  );
  assert.match(nonEmptyRes.html, /data-job-jump="ingest"[^>]*>[\s\S]*外部入库/);
  assert.match(nonEmptyRes.html, /id="job-sec-ingest" data-job-section="ingest"/);
  assert.match(nonEmptyRes.html, /rclone-hook/);
  assert.match(nonEmptyRes.html, /SeriesA\/Vol01\.cbz/);
  assert.match(nonEmptyRes.html, /\+系列 1 · \+单册 2 · -单册 1/);
  assert.match(nonEmptyRes.html, /已触发离线刮削/);
  assert.match(nonEmptyRes.html, /等待全量扫描/);
  assert.equal(nonEmptyRes.pollCalls.length, 1, 'active waiting_scan ingest log must schedule adaptive poll');
});

test('v4.2 Item 10 & 11: hidden libraries are excluded from chain rematch alerts, dismiss buttons call POST /admin/api/metadata/chain-reminder/dismiss, and overview/agent copy promote Official Feedback Center', async () => {
  const overviewSlice = extractSlice('  async function renderAdminOverview(body) {', '  let sourcesRenderSeq = 0;');
  const libsSlice = extractSlice('  // --- Admin Libraries Tab ---', '  async function browse115Drawer(');
  const actionMenuSlice = extractSlice('  // --- Action Menus ---', '  // --- Navigation ---');

  const dom = createInteractiveContainer();
  const apiCalls = [];
  const toasts = [];
  let libsPayload = [
    { id: 'lib-visible', name: '可见书库', providerType: 'local', rootPath: '/manga', enabled: true, metadataChainNeedsRematch: true },
    { id: 'lib-hidden', name: '隐藏书库', providerType: 'local', rootPath: '/hidden', enabled: false, metadataChainNeedsRematch: true },
  ];

  const ctx = vm.createContext({
    Object,
    Array,
    Map,
    Set,
    Number,
    String,
    Boolean,
    Math,
    URLSearchParams,
    CSS: { escape: (v) => String(v) },
    navigator: { userAgent: 'Mozilla/5.0' },
    location: { origin: 'http://localhost:25600', pathname: '/admin', search: '?tab=libraries' },
    document: {
      getElementById: (id) => dom.byId.get(id) || null,
      addEventListener() {},
      removeEventListener() {},
    },
    window: { addEventListener() {}, removeEventListener() {} },
    routeSeq: 1,
    state: { routeSeq: 1, auth: { userId: 'u-admin', isAdmin: true }, libraries: [], extMetaBatchSubmitting: false },
    isAndroidClient: () => false,
    esc: (v) => String(v ?? '').replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;').replace(/"/g, '&quot;'),
    fmtBytes: (n) => `${n || 0} B`,
    fmtTime: (t) => String(t || '-'),
    providerLabel: (p) => String(p || ''),
    formatScheduleSummary: () => '',
    extNormalizeChain: (v) => (Array.isArray(v) ? v : []),
    openLibraryChainModal() {},
    openModal() {},
    closeModal() {},
    confirmModal: async () => true,
    navigate() {},
    toast: (msg, kind = 'ok') => toasts.push({ msg, kind }),
    api: async (url, opts = {}) => {
      apiCalls.push({ url, method: (opts.method || 'GET').toUpperCase(), body: opts.body });
      if (url === '/admin/api/status') {
        return { version: 'v4.2.0', dataDir: '/data', libraries: 2, series: 10, books: 50, addresses: ['http://127.0.0.1:25600'] };
      }
      if (url === '/admin/api/libraries') return libsPayload;
      if (url === '/admin/api/webdav-accounts') return [];
      if (url === '/admin/api/schedules') return { schedules: [], serverTimezone: 'UTC' };
      if (url === '/admin/api/metadata/overview') return { sources: [], libraryChains: {}, chainCandidates: [] };
      if (url === '/admin/api/metadata/chain-reminder/dismiss' && opts.method === 'POST') {
        const lid = opts.body && opts.body.libraryId;
        libsPayload = libsPayload.map((l) => (!lid || l.id === lid ? { ...l, metadataChainNeedsRematch: false } : l));
        return { dismissed: true, libraryId: lid || '' };
      }
      return {};
    },
  });
  vm.runInContext(actionMenuSlice + '\n' + overviewSlice + '\n' + libsSlice, ctx);

  // 1. Overview feedback card upgrades primary CTA to built-in one-click feedback & official portal
  await ctx.renderAdminOverview(dom.root);
  assert.match(dom.root.innerHTML, /href="\/admin\?tab=settings#diagnostics"[^>]*>一键反馈 Bug（附脱敏日志与截图）/);
  assert.match(dom.root.innerHTML, /href="https:\/\/malpha\.cc\/feedback"[^>]*>官方反馈中心 ↗/);
  assert.match(dom.root.innerHTML, /提交功能需求（GitHub）↗/);

  // 2. Libraries view excludes hidden lib from rematchLibsCount & badge
  await ctx.renderAdminLibraries(dom.root);
  assert.match(dom.root.innerHTML, /有 1 个书库的顺延链已变更/, 'hidden library must NOT be counted in rematchLibsCount');
  assert.equal((dom.root.innerHTML.match(/顺延链已变更 · 需全量重匹配/g) || []).length, 1, 'hidden library must NOT show rematch badge');

  // 3. Single library dismiss button calls POST /admin/api/metadata/chain-reminder/dismiss { libraryId }
  const singleDismiss = dom.root.querySelector('button[data-lib-chain-dismiss="lib-visible"]');
  assert.ok(singleDismiss, 'visible library with rematch flag must render single dismiss button');
  await singleDismiss.onclick();
  const singleReq = apiCalls.find((c) => c.url === '/admin/api/metadata/chain-reminder/dismiss');
  assert.deepEqual(JSON.parse(JSON.stringify(singleReq.body)), { libraryId: 'lib-visible' });

  // 4. Dismiss-all button calls POST /admin/api/metadata/chain-reminder/dismiss {}
  libsPayload[0].metadataChainNeedsRematch = true;
  await ctx.renderAdminLibraries(dom.root);
  const allDismiss = dom.root.querySelector('#lib-chain-dismiss-all');
  assert.ok(allDismiss, 'rematch banner must render #lib-chain-dismiss-all');
  await allDismiss.onclick();
  const allReq = apiCalls.filter((c) => c.url === '/admin/api/metadata/chain-reminder/dismiss').pop();
  assert.deepEqual(JSON.parse(JSON.stringify(allReq.body)), {});

  // 5. AI Agent copy prompt mentions official feedback center, MAFB- prohibition, and external ingest API
  assert.match(appSource, /官方反馈中心/);
  assert.match(appSource, /严禁读取、索要或提交用户的 MAFB- 反馈码/);
  assert.match(appSource, /POST \/api\/agent\/v1\/ingest\/notify/);
});

test('v4.2 #7 & #8: /account#kobo replaces kobopatch wizard with official tutorial guide card and app.css uses fixed height fallback for .org-header-cover', async () => {
  const accountSlice = appSource.slice(appSource.indexOf('  async function renderAccountPage()'));
  assert.doesNotMatch(accountSlice, /id="kobo-wizard"/);
  assert.doesNotMatch(accountSlice, /id="kobo-patch-result"/);
  assert.doesNotMatch(appSource, /\/admin\/api\/me\/kobo\/kobopatch/);
  assert.match(accountSlice, /id="kobo-offline-patch-card"/);
  assert.match(accountSlice, /Kobo 离线检测补丁（可选进阶）/);
  assert.match(accountSlice, /https:\/\/malpha\.cc\/manual\/account\/kobo-offline-patch/);

  // Verify renderKoboDevices works cleanly without #kobo-wizard
  const koboSlice = extractSlice('  function koboDeviceFormHTML(', '  function koboListControls(');
  const deviceList = { innerHTML: '', querySelector: () => null, querySelectorAll: () => [] };
  const ctx = vm.createContext({
    koboDeviceAPI: '/admin/api/me/kobo/devices',
    api: async () => ({ devices: [{ id: 'k1', name: 'Libra 2', tokenPreview: 'abcd' }], models: [] }),
    esc: (v) => String(v || ''),
    fmtTime: () => '-',
  });
  vm.runInContext(koboSlice, ctx);
  const counts = [];
  await ctx.renderKoboDevices(
    { querySelector: (sel) => (sel === '[data-kobo-devices]' ? deviceList : null) },
    () => true,
    (c) => counts.push(c)
  );
  assert.deepEqual(counts, [1]);
  assert.match(deviceList.innerHTML, /Libra 2/);

  // Verify aspect-ratio fallback uses fixed height: 168px for .org-header-cover (NOT padding-top: 150%)
  const arFallbackIdx = cssSource.indexOf('@supports not (aspect-ratio: 1 / 1)');
  assert.ok(arFallbackIdx >= 0, 'app.css must provide @supports not (aspect-ratio: 1 / 1) fallback');
  const arBlock = cssSource.slice(arFallbackIdx, cssSource.indexOf('/* Official Feedback Center', arFallbackIdx));
  assert.match(arBlock, /\.org-header-cover\s*\{\s*height:\s*168px;\s*\}/);
  assert.doesNotMatch(arBlock, /\.org-header-cover[^{]*\{[^}]*padding-top:\s*150%/);
});

test('v4.2 R2 P1-1: .field text input focus border rule matches or exceeds base rule specificity', () => {
  const stripped = cssSource.replace(/\/\*[\s\S]*?\*\//g, '');
  const baseSelector = '.field input:not([type="checkbox"]):not([type="radio"]):not([type="file"]):not([type="range"])';
  const focusSelector = `${baseSelector}:focus`;

  function computeSelectorSpecificity(sel) {
    let ids = 0;
    let classesAttrsPseudos = 0;
    let elements = 0;
    // Strip :not(...) wrapper tokens while keeping their argument contents counted per CSS Selectors Level 3/4.
    const unwrapped = sel.replace(/:not\(([^)]+)\)/g, ' $1 ');
    const tokens = unwrapped.match(/#[a-zA-Z0-9_-]+|\.[a-zA-Z0-9_-]+|\[[^\]]+\]|::?[a-zA-Z0-9_-]+|\b[a-zA-Z][a-zA-Z0-9-]*\b/g) || [];
    for (const tok of tokens) {
      if (tok.startsWith('#')) ids += 1;
      else if (tok.startsWith('::')) elements += 1;
      else if (tok.startsWith('.') || tok.startsWith('[') || tok.startsWith(':')) classesAttrsPseudos += 1;
      else elements += 1;
    }
    return [ids, classesAttrsPseudos, elements];
  }

  function compareSpecificity(a, b) {
    for (let i = 0; i < 3; i += 1) {
      if (a[i] !== b[i]) return a[i] - b[i];
    }
    return 0;
  }

  const baseRuleRe = /\.field input:not\(\[type="checkbox"\]\):not\(\[type="radio"\]\):not\(\[type="file"\]\):not\(\[type="range"\]\)\s*,\s*\.field select\s*,\s*\.field textarea\s*\{[^}]*border:\s*1px solid var\(--border-strong\)/;
  const focusRuleRe = /\.field input:not\(\[type="checkbox"\]\):not\(\[type="radio"\]\):not\(\[type="file"\]\):not\(\[type="range"\]\):focus\s*,\s*\.field select:focus\s*,\s*\.field textarea:focus\s*\{[^}]*border-color:\s*var\(--accent\)/;

  assert.match(stripped, baseRuleRe, 'expected base .field input/select/textarea rule in app.css');
  assert.match(stripped, focusRuleRe, 'expected high-specificity .field input:not(...):focus rule with border-color: var(--accent) in app.css');

  const baseSpec = computeSelectorSpecificity(baseSelector);
  const focusSpec = computeSelectorSpecificity(focusSelector);
  assert.deepEqual(baseSpec, [0, 5, 1]);
  assert.deepEqual(focusSpec, [0, 6, 1]);
  assert.ok(
    compareSpecificity(focusSpec, baseSpec) >= 0,
    `focus selector specificity ${focusSpec} must not be lower than base specificity ${baseSpec}`
  );
});
