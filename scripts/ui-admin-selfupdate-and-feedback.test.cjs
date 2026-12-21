const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');
const { readAppJSSource } = require('./ui-bundle.cjs');

const ROOT = path.resolve(__dirname, '..');
const APP_CSS_PATH = path.join(ROOT, 'internal/httpserver/static/ui/app.css');

const appSource = readAppJSSource();
const cssSource = fs.readFileSync(APP_CSS_PATH, 'utf8');

function extractSlice(startMarker, endMarker, source = appSource) {
  const start = source.indexOf(startMarker);
  if (start < 0) throw new Error(`missing start marker: ${startMarker}`);
  const end = source.indexOf(endMarker, start + startMarker.length);
  if (end < 0) throw new Error(`missing end marker: ${endMarker}`);
  return source.slice(start, end);
}

function decodeHTML(str) {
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
    attrs[key] = decodeHTML(val);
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

function createFakeDOM() {
  const registry = new Map();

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
      value: attrMap.value !== undefined ? attrMap.value : '',
      name: attrMap.name || '',
      type: attrMap.type || '',
      textContent: '',
      href: attrMap.href || '',
      isConnected: true,
      _listeners: {},
      get id() { return attrMap.id || ''; },
      set id(v) { attrMap.id = String(v || ''); if (attrMap.id) registry.set(attrMap.id, el); },
      get innerHTML() { return html; },
      set innerHTML(val) {
        const disconnect = (nodes) => {
          for (const n of nodes) {
            n.isConnected = false;
            if (n.id && registry.get(n.id) === n) registry.delete(n.id);
            if (n._children) disconnect(n._children);
          }
        };
        disconnect(childNodes);
        html = String(val || '');
        childNodes = [];
        const voidTags = new Set(['input', 'img', 'br', 'hr', 'meta', 'link']);
        const stack = [{ el, tag: el.tagName.toLowerCase(), children: childNodes }];
        const tagRe = /<\/?([a-zA-Z0-9-]+)([^>]*)>/g;
        let m;
        while ((m = tagRe.exec(html)) !== null) {
          const full = m[0];
          const childTag = m[1].toLowerCase();
          if (full.startsWith('</')) {
            for (let i = stack.length - 1; i >= 1; i -= 1) {
              if (stack[i].tag === childTag) { stack.length = i; break; }
            }
            continue;
          }
          const childAttrs = parseTagAttrs(m[2] || '');
          const child = makeElement(childTag, childAttrs);
          stack[stack.length - 1].children.push(child);
          if (childAttrs.id) registry.set(childAttrs.id, child);
          if (!voidTags.has(childTag) && !/\/>\s*$/.test(full)) {
            const inner = extractTagInnerHTML(html, m.index + full.length, childTag);
            child._setParsedInnerHTML(inner);
            stack.push({ el: child, tag: childTag, children: child._children });
          }
        }
      },
      _setParsedInnerHTML(inner) {
        html = String(inner || '');
        el.textContent = decodeHTML(html.replace(/<[^>]*>/g, ''));
      },
      _children: childNodes,
      get children() { return childNodes; },
      getAttribute(k) { return attrMap[String(k).toLowerCase()] ?? null; },
      setAttribute(k, v) { attrMap[String(k).toLowerCase()] = String(v); },
      querySelectorAll() { return []; },
      querySelector() { return null; },
      addEventListener(type, fn) { (this._listeners[type] ||= []).push(fn); },
      dispatch(type, event = {}) {
        event.target = event.target || el;
        if (typeof el[`on${type}`] === 'function') return el[`on${type}`](event);
        for (const fn of (this._listeners[type] || [])) fn(event);
      },
    };
    return el;
  }

  const doc = {
    hidden: false,
    body: makeElement('body'),
    createElement: (tag) => makeElement(tag),
    getElementById: (id) => {
      const found = registry.get(String(id));
      return found && found.isConnected ? found : null;
    },
  };
  return { doc, makeElement };
}

function createSelfUpdateHarness(options = {}) {
  const { doc } = createFakeDOM();
  const bannerSlot = doc.createElement('div');
  bannerSlot.id = 'admin-update-banner';
  const tabBody = doc.createElement('div');
  tabBody.id = 'admin-tab-body';
  const modalRoot = doc.createElement('div');
  modalRoot.id = 'modal-root';

  const toasts = [];
  const apiCalls = [];
  const fetchCalls = [];
  let scheduled = null;
  let stopCalls = 0;
  let reloadCalls = 0;

  const bannerSlice = extractSlice('  function paintAdminUpdateBanner(st) {', '  async function renderAdminOverview(body) {');
  const settingsSlice = extractSlice('  // --- Admin Cache & Settings Tab ---', '  // --- Admin Security & API Keys Tab ---');

  const ctx = {
    document: doc,
    URLSearchParams,
    Date: options.now ? { now: options.now } : Date,
    navigator: { userAgent: options.userAgent || 'Mozilla/5.0' },
    location: {
      pathname: '/admin',
      search: '?tab=settings',
      hash: '',
      reload: () => { reloadCalls += 1; },
    },
    history: { replaceState: () => {} },
    requestAnimationFrame: () => {},
    setTimeout: (fn) => { scheduled = { fn, ms: 0 }; return 1; },
    clearTimeout: () => {},
    state: {
      auth: { claimed: true, authenticated: true, userId: 'u-admin', isAdmin: true },
      adminTab: 'settings',
      updateStatus: null,
      selfUpdateTracker: null,
      taxonomies: { loaded: false },
    },
    esc: (v) => (v == null ? '' : String(v)
      .replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;')
      .replace(/"/g, '&quot;').replace(/'/g, '&#39;')),
    fmtBytes: (n) => `${Number(n || 0)} B`,
    fmtMiB: (n) => `${Math.round(Number(n || 0) / (1024 * 1024))} MiB`,
    fmtTime: (t) => String(t || '—'),
    bytesToMiBInput: (b) => String(Math.round(Number(b || 0) / (1024 * 1024))),
    mibInputToBytes: (v) => Number(v || 0) * 1024 * 1024,
    toast: (msg, kind = 'ok') => { toasts.push({ msg, kind }); },
    confirmModal: async () => true,
    navigate: () => {},
    openModal: ({ title, bodyHTML, footHTML, onMount }) => {
      modalRoot.innerHTML = `<div class="modal-backdrop"><h3>${ctx.esc(title)}</h3><div id="modal-body">${bodyHTML}</div><div class="modal-foot">${footHTML || ''}</div></div>`;
      if (onMount) onMount(doc.getElementById('modal-body'));
    },
    closeModal: () => { modalRoot.innerHTML = ''; },
    schedulePoll: (fn, ms) => { scheduled = { fn, ms }; },
    stopPolling: () => { scheduled = null; stopCalls += 1; },
    api: async (url, opts = {}) => {
      apiCalls.push({ url, method: (opts.method || 'GET').toUpperCase(), body: opts.body });
      if (options.apiHandler) return options.apiHandler(url, opts);
      return {};
    },
    fetch: async (url, opts = {}) => {
      fetchCalls.push({ url, opts });
      if (options.fetchHandler) return options.fetchHandler(url, opts);
      return { ok: true, json: async () => ({ status: 'ok' }) };
    },
  };

  vm.createContext(ctx);
  vm.runInContext(bannerSlice + '\n' + settingsSlice, ctx);

  return {
    ctx, doc, bannerSlot, tabBody, modalRoot,
    toasts, apiCalls, fetchCalls,
    getScheduled: () => scheduled,
    clearScheduled: () => { scheduled = null; },
    getStopCalls: () => stopCalls,
    getReloadCalls: () => reloadCalls,
  };
}

test('settings and banner show self-update button only when selfUpdateSupported && hasUpdate, and display clear reason when unsupported', async () => {
  const baseCache = { entries: {}, seriesThumbnails: {}, bangumiCovers: {} };

  // 1. Supported standalone layout with update
  const hSupported = createSelfUpdateHarness({
    apiHandler: async (url) => {
      if (url === '/admin/api/cache') return baseCache;
      if (url === '/admin/api/settings') return {};
      if (url === '/admin/api/update/status') {
        return {
          currentVersion: 'v3.4.0',
          latestVersion: 'v3.5.0',
          hasUpdate: true,
          platform: 'linux/amd64',
          assetName: 'mangaalpha_v3.5.0_linux_amd64.tar.gz',
          assetUrl: 'https://github.com/xJogger/MangaAlpha/releases/download/v3.5.0/mangaalpha_v3.5.0_linux_amd64.tar.gz',
          assetSize: 20480000,
          releaseNotes: '## What is new\n- One-click self update',
          selfUpdateSupported: true,
          selfUpdateLayout: 'standalone',
          selfUpdateState: 'idle',
          dbSizeBytes: 1234567,
          backupFreeBytes: 9876543210,
          backupSpaceKnown: true,
        };
      }
      return {};
    },
  });
  await hSupported.ctx.renderAdminSettings(hSupported.tabBody);
  assert.ok(hSupported.doc.getElementById('upd-apply-btn'), 'expected #upd-apply-btn when supported');
  assert.ok(hSupported.doc.getElementById('upd-banner-apply'), 'expected #upd-banner-apply in top banner');
  assert.ok(hSupported.tabBody.innerHTML.includes('手动下载 mangaalpha_v3.5.0_linux_amd64.tar.gz'), 'manual download link must remain');
  assert.equal(hSupported.doc.getElementById('upd-self-update-reason'), null);

  // 2. Docker unsupported hides self-update button and shows clear reason + docker pull command
  const hDocker = createSelfUpdateHarness({
    apiHandler: async (url) => {
      if (url === '/admin/api/cache') return baseCache;
      if (url === '/admin/api/settings') return {};
      if (url === '/admin/api/update/status') {
        return {
          currentVersion: 'v3.4.0',
          latestVersion: 'v3.5.0',
          hasUpdate: true,
          platform: 'linux/amd64',
          inDocker: true,
          dockerCommand: 'docker pull blacktal/fake-komga-115:v3.5.0',
          selfUpdateSupported: false,
          selfUpdateLayout: 'docker',
          selfUpdateState: 'idle',
          selfUpdateReason: '当前运行在 Docker 容器中，请使用 docker pull 拉取新镜像升级',
        };
      }
      return {};
    },
  });
  await hDocker.ctx.renderAdminSettings(hDocker.tabBody);
  assert.equal(hDocker.doc.getElementById('upd-apply-btn'), null);
  assert.equal(hDocker.doc.getElementById('upd-banner-apply'), null);
  assert.match(hDocker.doc.getElementById('upd-self-update-reason').innerHTML, /docker pull/);
  assert.match(hDocker.tabBody.innerHTML, /docker pull blacktal\/fake-komga-115:v3\.5\.0/);

  // 3. Read-only directory unsupported hides self-update button and shows reason
  const hRO = createSelfUpdateHarness({
    apiHandler: async (url) => {
      if (url === '/admin/api/cache') return baseCache;
      if (url === '/admin/api/settings') return {};
      if (url === '/admin/api/update/status') {
        return {
          currentVersion: 'v3.4.0',
          latestVersion: 'v3.5.0',
          hasUpdate: true,
          platform: 'linux/amd64',
          assetName: 'mangaalpha_v3.5.0_linux_amd64.tar.gz',
          assetUrl: 'https://github.com/xJogger/MangaAlpha/releases/download/v3.5.0/mangaalpha_v3.5.0_linux_amd64.tar.gz',
          selfUpdateSupported: false,
          selfUpdateLayout: 'standalone',
          selfUpdateState: 'idle',
          selfUpdateReason: '目标安装目录或软链接目录无写权限（或处于只读文件系统），请调整目录权限或手动替换升级',
        };
      }
      return {};
    },
  });
  await hRO.ctx.renderAdminSettings(hRO.tabBody);
  assert.equal(hRO.doc.getElementById('upd-apply-btn'), null);
  assert.match(hRO.doc.getElementById('upd-self-update-reason').innerHTML, /无写权限/);
});

test('self-update confirm modal defaults backupDb unchecked, shows disk/db metrics, polls through restart without error toast, and reloads on target version', async () => {
  let step = 0;
  let healthCalls = 0;
  const h = createSelfUpdateHarness({
    apiHandler: async (url, opts) => {
      if (url === '/admin/api/cache') return { entries: {}, seriesThumbnails: {}, bangumiCovers: {} };
      if (url === '/admin/api/settings') return {};
      if (url === '/admin/api/update/apply' && opts.method === 'POST') {
        return {
          currentVersion: 'v3.4.0',
          latestVersion: 'v3.5.0',
          hasUpdate: true,
          selfUpdateSupported: true,
          selfUpdateLayout: 'symlink_current',
          selfUpdateState: 'downloading',
          selfUpdateTargetVersion: 'v3.5.0',
          selfUpdateProgressBytes: 1024,
          selfUpdateTotalBytes: 4096,
          selfUpdateMessage: '正在下载 v3.5.0 更新包…',
        };
      }
      if (url === '/admin/api/update/status') {
        step += 1;
        if (step === 1) {
          return {
            currentVersion: 'v3.4.0',
            latestVersion: 'v3.5.0',
            hasUpdate: true,
            platform: 'linux/amd64',
            releaseNotes: 'Fix bugs\nAdd self-update',
            selfUpdateSupported: true,
            selfUpdateLayout: 'symlink_current',
            selfUpdateState: 'idle',
            dbSizeBytes: 512000,
            backupFreeBytes: 1000000000,
            backupSpaceKnown: true,
          };
        }
        if (step === 2) {
          return {
            currentVersion: 'v3.4.0',
            latestVersion: 'v3.5.0',
            selfUpdateState: 'restarting',
            selfUpdateTargetVersion: 'v3.5.0',
            selfUpdateMessage: '正在平滑重启并切换至 v3.5.0…',
          };
        }
        return {
          currentVersion: 'v3.5.0',
          latestVersion: 'v3.5.0',
          hasUpdate: false,
          selfUpdateSupported: true,
          selfUpdateLayout: 'symlink_current',
          selfUpdateState: 'idle',
        };
      }
      return {};
    },
    fetchHandler: async (url) => {
      assert.equal(url, '/health');
      healthCalls += 1;
      if (healthCalls === 1) {
        throw new Error('Failed to fetch');
      }
      return { ok: true, json: async () => ({ status: 'ok' }) };
    },
  });

  await h.ctx.renderAdminSettings(h.tabBody);
  await h.doc.getElementById('upd-apply-btn').dispatch('click');

  const cb = h.doc.getElementById('upd-backup-db-checkbox');
  assert.ok(cb, 'expected backupDb checkbox inside confirmation modal');
  assert.equal(cb.checked, false, 'backupDb checkbox must default to unchecked');
  assert.match(h.doc.getElementById('upd-backup-space-hint').innerHTML, /512000 B/);
  assert.match(h.doc.getElementById('upd-backup-space-hint').innerHTML, /1000000000 B/);

  await h.doc.getElementById('upd-confirm-submit').dispatch('click');
  const applyCall = h.apiCalls.find((c) => c.url === '/admin/api/update/apply');
  assert.ok(applyCall);
  assert.deepEqual(JSON.parse(JSON.stringify(applyCall.body)), { version: 'v3.5.0', backupDb: false });
  assert.equal(h.modalRoot.innerHTML, '', 'modal should close after apply accepted');

  // Tick 1: poll status -> receives 'restarting', switches to /health probe
  let tick = h.getScheduled();
  assert.ok(tick, 'expected poll scheduled after apply');
  h.clearScheduled();
  await tick.fn();

  // Tick 2: /health throws 'Failed to fetch' -> tolerated silently with NO error toast
  tick = h.getScheduled();
  assert.ok(tick, 'expected /health poll scheduled');
  h.clearScheduled();
  await tick.fn();
  assert.equal(h.toasts.some((x) => x.kind === 'error'), false, 'transient disconnect during restart must not show error toast');

  // Tick 3: /health returns 200 ok -> verifies /admin/api/update/status currentVersion === v3.5.0 -> toast & reload
  tick = h.getScheduled();
  assert.ok(tick, 'expected /health retry scheduled');
  h.clearScheduled();
  await tick.fn();

  assert.ok(h.toasts.some((x) => x.kind === 'ok' && x.msg.includes('已升级至 v3.5.0')));
  assert.ok(h.getStopCalls() > 0, 'polling must stop once upgrade completes');

  // Run scheduled reload timeout
  const reloadTick = h.getScheduled();
  assert.ok(reloadTick);
  reloadTick.fn();
  assert.equal(h.getReloadCalls(), 1);
});

test('restart timeout starts at restarting, even after prolonged download and backup', async () => {
  let now = 0;
  let status = 'downloading';
  let healthChecks = 0;
  const h = createSelfUpdateHarness({
    now: () => now,
    apiHandler: async (url) => {
      if (url === '/admin/api/update/status') {
        return { selfUpdateState: status, currentVersion: 'v3.4.0' };
      }
      return {};
    },
    fetchHandler: async () => {
      healthChecks += 1;
      return { ok: false };
    },
  });
  await h.ctx.renderAdminSettings(h.tabBody);
  h.ctx.startSelfUpdateTracking('v3.5.0', { selfUpdateState: status });
  for (const phase of ['downloading', 'verifying', 'extracting', 'backing_up', 'installing']) {
    now += 91_000;
    status = phase;
    await h.getScheduled().fn();
    assert.equal(h.ctx.state.selfUpdateTracker.active, true);
    assert.equal(h.ctx.state.selfUpdateTracker.restartStartedAt, null);
    assert.equal(healthChecks, 0);
  }

  status = 'restarting';
  await h.getScheduled().fn();
  assert.equal(h.ctx.state.selfUpdateTracker.restartStartedAt, now);
  await h.getScheduled().fn();
  assert.equal(healthChecks, 1);
  assert.equal(h.ctx.state.selfUpdateTracker.active, true);

  now += 91_000;
  await h.getScheduled().fn();
  assert.equal(h.ctx.state.selfUpdateTracker.active, false);
  assert.match(h.doc.getElementById('upd-self-progress').innerHTML, /等待服务重启超时/);
});

test('app.css self-update classes use theme CSS variables without hardcoded colors', () => {
  const start = cssSource.indexOf('.update-notice {');
  const end = cssSource.indexOf('/* Reading History Timeline', start);
  assert.ok(start > 0 && end > start);
  const slice = cssSource.slice(start, end);
  assert.equal(/#[0-9a-fA-F]{3,8}\b|rgb\(|rgba\(/.test(slice), false);
});

test('update card shows checksums-unavailable warning banner with release link and hides self-update button', async () => {
  const h = createSelfUpdateHarness({
    apiHandler: async (url) => {
      if (url === '/admin/api/cache') return { entries: {}, seriesThumbnails: {}, bangumiCovers: {} };
      if (url === '/admin/api/settings') return {};
      if (url === '/admin/api/update/status') {
        return {
          currentVersion: 'v4.4.0',
          latestVersion: 'v4.5.0',
          hasUpdate: true,
          platform: 'linux/amd64',
          releaseUrl: 'https://github.com/xJogger/MangaAlpha/releases/tag/v4.5.0',
          checksumsUnavailable: true,
          selfUpdateSupported: false,
          selfUpdateLayout: 'standalone',
          selfUpdateState: 'idle',
          lastError: '已发现新版本，但校验文件下载受阻（代理或远端网关返回错误）',
        };
      }
      return {};
    },
  });
  await h.ctx.renderAdminSettings(h.tabBody);
  assert.equal(h.doc.getElementById('upd-apply-btn'), null, 'self-update button must be hidden when checksumsUnavailable');
  const warnBanner = h.doc.getElementById('upd-checksums-unavailable-banner');
  assert.ok(warnBanner, 'expected #upd-checksums-unavailable-banner');
  assert.match(warnBanner.innerHTML, /v4\.5\.0/);
  assert.match(warnBanner.innerHTML, /SHA256SUMS/);
  assert.match(warnBanner.innerHTML, /https:\/\/github\.com\/xJogger\/MangaAlpha\/releases\/tag\/v4\.5\.0/);
  assert.equal(h.doc.getElementById('upd-self-update-reason'), null, 'should not duplicate generic reason box');
});

test('proxy connectivity test UI renders 3rd githubRelease probe result', () => {
  const bangumiSlice = extractSlice('  async function renderAdminBangumi(body) {', '  // --- Admin Jobs Tab');
  assert.match(bangumiSlice, /fmtItem\('GitHub 发布页',\s*rep\.githubRelease\)/, 'expected GitHub 发布页 3rd probe in proxy test UI');
});


// --- Update Banner Checksums Guard & Admin Polling / Port Hot-Swap / Kobo Settings (from v45-sweep & v40-w2b-ui) ---
test('R2-Nit-1: paintAdminUpdateBanner hides one-click self-update button when checksumsUnavailable is true', () => {
  const bannerSlice = extractSlice('  function paintAdminUpdateBanner(st) {', '  async function renderAdminOverview(body) {');
  const { doc } = createFakeDOM();
  const slot = doc.createElement('div');
  slot.id = 'admin-update-banner';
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


test('P1-C1: admin tabs, update banner, agent-auth, and self-update poller discard stale routeSeq responses without zombie polls or surprise reloads', async () => {
  const adminLibSlice = extractSlice('  function paintAdminUpdateBanner(st) {', '  async function renderAdminSources(body) {');
  const jobsSlice = extractSlice('  // --- Admin Jobs Tab (Adaptive Polling ONLY when active!) ---', '  // --- Admin Cache & Settings Tab ---');
  const settingsSlice = extractSlice('  // --- Admin Cache & Settings Tab ---', '  // --- Admin Security & API Keys Tab ---');
  const usersSlice = extractSlice('  // --- Admin Multi-User Management Tab ---', '  function openUserFormModal(');
  const agentSlice = extractSlice('  // --- AI Agent One-Click Authorization Page (/agent-auth/:requestID) ---', "  window.addEventListener('message'");

  const overviewGate = Promise.withResolvers();
  const jobsGate = Promise.withResolvers();
  const usersGate = Promise.withResolvers();
  const bannerGate = Promise.withResolvers();
  const agentGate = Promise.withResolvers();
  const updateGate = Promise.withResolvers();

  let pollScheduled = 0;
  let pollStopped = 0;
  let reloadCalls = 0;
  const body = { innerHTML: 'initial', isConnected: true, querySelector: () => null, querySelectorAll: () => [] };
  const bannerSlot = { innerHTML: '', isConnected: true };
  const pageContent = { innerHTML: 'initial-agent', isConnected: true };

  const ctx = vm.createContext({
    URLSearchParams,
    Date,
    navigator: { userAgent: 'Mozilla/5.0' },
    location: { pathname: '/admin', search: '?tab=jobs', origin: 'http://localhost', reload: () => { reloadCalls += 1; } },
    history: { replaceState() {} },
    localStorage: { getItem: () => '0', setItem() {} },
    document: {
      title: '',
      getElementById: (id) => {
        if (id === 'admin-update-banner') return bannerSlot;
        if (id === 'page-content') return pageContent;
        return null;
      },
    },
    routeSeq: 10,
    state: {
      routeSeq: 10,
      adminTab: 'jobs',
      auth: { authenticated: true, userId: 'u-admin', isAdmin: true, role: 'admin' },
      updateStatus: null,
      selfUpdateTracker: null,
    },
    currentUserId: () => 'u-admin',
    isAdminUser: () => true,
    isAndroidClient: () => false,
    esc: (v) => String(v ?? ''),
    fmtBytes: (n) => `${n}`,
    fmtTime: (t) => String(t || ''),
    providerLabel: (p) => String(p || ''),
    pipelineStageLabel: (s) => String(s || ''),
    renderMaintJobRows: () => '',
    bindMaintCancelButtons() {},
    bumpCoverVersion() {},
    renderShell: () => {},
    toast() {},
    navigate() {},
    schedulePoll: (_fn, _ms, expectedSeq) => {
      if (expectedSeq !== undefined && expectedSeq !== ctx.routeSeq) return;
      pollScheduled += 1;
    },
    stopPolling: (expectedSeq) => {
      if (expectedSeq !== undefined && expectedSeq !== ctx.routeSeq) return;
      pollStopped += 1;
    },
    setTimeout: (fn) => { fn(); return 1; },
    api: async (url) => {
      if (url === '/admin/api/status') return overviewGate.promise;
      if (url.startsWith('/admin/api/scans')) return jobsGate.promise;
      if (url === '/admin/api/users') return usersGate.promise;
      if (url === '/admin/api/update/status') return ctx.state.selfUpdateTracker ? updateGate.promise : bannerGate.promise;
      if (url.startsWith('/admin/api/agent/auth-requests/')) return agentGate.promise;
      return [];
    },
  });

  vm.runInContext([adminLibSlice, jobsSlice, usersSlice, agentSlice, settingsSlice].join('\n'), ctx);

  // Kick off async renders at routeSeq = 10
  const pBanner = ctx.refreshAdminUpdateBanner();
  const pOverview = ctx.renderAdminOverview(body);
  const pJobs = ctx.renderAdminJobs(body);
  const pUsers = ctx.renderAdminUsers(body);
  const pAgent = ctx.renderAgentAuthPage('req-1');

  // Start self-update tracking on settings at seq=10, then start a poll tick
  ctx.state.adminTab = 'settings';
  ctx.startSelfUpdateTracking('v4.0.0', { selfUpdateState: 'downloading' });
  pollScheduled = 0;
  const pSelfUpd = ctx.pollSelfUpdateProgress();

  // User navigates away -> routeSeq increments to 11
  ctx.routeSeq = 11;
  ctx.state.routeSeq = 11;
  ctx.location.pathname = '/libraries';

  // Now all stale seq=10 responses resolve late
  bannerGate.resolve({ hasUpdate: true, latestVersion: 'v9.9.9' });
  overviewGate.resolve({ libraries: 99 });
  jobsGate.resolve([{ id: 's1', status: 'running', libraryId: 'l1' }]);
  usersGate.resolve([{ id: 'u1', username: 'alice', role: 'user', enabled: true }]);
  agentGate.resolve({ status: 'pending', verificationCode: '1234', clientName: 'Codex' });
  updateGate.resolve({ selfUpdateState: 'idle', currentVersion: 'v4.0.0' });

  await Promise.all([pBanner, pOverview, pJobs, pUsers, pAgent, pSelfUpd]);

  assert.equal(body.innerHTML, 'initial', 'stale admin tab responses must not overwrite DOM');
  assert.equal(bannerSlot.innerHTML, '', 'stale update banner must not paint after navigation');
  assert.equal(pageContent.innerHTML, 'initial-agent', 'stale agent auth response must not overwrite DOM');
  assert.equal(pollScheduled, 0, 'stale jobs/self-update responses must not schedule zombie polls');
  assert.equal(pollStopped, 0, 'stale responses must not stop the new route poller');
  assert.equal(reloadCalls, 0, 'stale self-update completion must not reload unrelated page');
});


test('W2B #11 & #23: admin settings handles port locking, hot-swap direct redirect vs proxy notice, and Kobo offline compat + compat host', async () => {
  const settingsSlice = extractSlice('  // --- Admin Cache & Settings Tab ---', '  // --- Admin Security & API Keys Tab ---');

  function makeSettingsHarness({ settingsResp = {}, loc = { protocol: 'http:', hostname: '127.0.0.1', port: '25600', href: 'http://127.0.0.1:25600/admin?tab=settings' }, portPostHandler, fetchHandler } = {}) {
    const byId = new Map();
    const apiCalls = [];
    const toasts = [];
    const timers = [];
    const fetchCalls = [];
    const locationObj = { ...loc };

    function parseFormControls(formHTML) {
      const formElements = {};
      const bySel = new Map();
      for (const m of formHTML.matchAll(/<input\b([^>]*)>/gi)) {
        const attrs = m[1];
        const idMatch = attrs.match(/\bid="([^"]+)"/i);
        const nameMatch = attrs.match(/\bname="([^"]+)"/i);
        const valMatch = attrs.match(/\bvalue="([^"]*)"/i);
        const typeMatch = attrs.match(/\btype="([^"]+)"/i);
        const ctrl = {
          id: idMatch ? idMatch[1] : '',
          name: nameMatch ? nameMatch[1] : '',
          type: typeMatch ? typeMatch[1] : 'text',
          value: valMatch ? valMatch[1] : '',
          checked: /\bchecked\b/i.test(attrs),
          disabled: /\bdisabled\b/i.test(attrs),
        };
        if (ctrl.name) formElements[ctrl.name] = ctrl;
        if (ctrl.id) {
          byId.set(ctrl.id, ctrl);
          bySel.set(`#${ctrl.id}`, ctrl);
        }
      }
      for (const m of formHTML.matchAll(/<button\b([^>]*)>/gi)) {
        const attrs = m[1];
        const idMatch = attrs.match(/\bid="([^"]+)"/i);
        const btn = {
          id: idMatch ? idMatch[1] : '',
          disabled: /\bdisabled\b/i.test(attrs),
          type: /type="submit"/i.test(attrs) ? 'submit' : 'button',
        };
        if (btn.id) {
          byId.set(btn.id, btn);
          bySel.set(`#${btn.id}`, btn);
        }
        if (btn.type === 'submit' && !bySel.has('button[type="submit"]')) {
          bySel.set('button[type="submit"]', btn);
        }
      }
      return { formElements, bySel };
    }

    const body = {
      isConnected: true,
      _html: '',
      _forms: new Map(),
      get innerHTML() { return this._html; },
      set innerHTML(val) {
        this._html = String(val || '');
        this._forms.clear();
        byId.clear();
        for (const m of this._html.matchAll(/<form\b[^>]*\bid="([^"]+)"[^>]*>([\s\S]*?)<\/form>/gi)) {
          const fid = m[1];
          const { formElements, bySel } = parseFormControls(m[2]);
          const form = {
            id: fid,
            isConnected: true,
            elements: formElements,
            querySelector: (s) => bySel.get(s) || null,
            onsubmit: null,
          };
          this._forms.set(`#${fid}`, form);
          byId.set(fid, form);
        }
        for (const m of this._html.matchAll(/<div\b([^>]*?\sid="([^"]+)"[^>]*)>/gi)) {
          const el = { id: m[2], hidden: /\bhidden\b/i.test(m[1]), textContent: '' };
          byId.set(m[2], el);
        }
      },
      querySelector(sel) {
        if (this._forms.has(sel)) return this._forms.get(sel);
        if (sel.startsWith('#')) return byId.get(sel.slice(1)) || null;
        return null;
      },
      querySelectorAll: () => [],
    };

    class FakeFormData {
      constructor(form) {
        this._pairs = Object.entries(form.elements || {})
          .filter(([, el]) => el.type !== 'checkbox' || el.checked)
          .map(([k, el]) => [k, el.type === 'checkbox' ? 'on' : el.value]);
      }
      [Symbol.iterator]() { return this._pairs[Symbol.iterator](); }
      get(k) { const f = this._pairs.find(([n]) => n === k); return f ? f[1] : null; }
    }

    const pollCalls = [];
    const stopPollCalls = [];
    let activePollTimer = null;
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
      FormData: FakeFormData,
      navigator: { userAgent: 'Mozilla/5.0' },
      location: locationObj,
      document: {
        getElementById: (id) => byId.get(id) || null,
      },
      setTimeout: (fn, ms) => {
        const entry = { fn, ms, cleared: false };
        timers.push(entry);
        return entry;
      },
      clearTimeout: (entry) => { if (entry) entry.cleared = true; },
      schedulePoll: (fn, ms, expectedSeq = null) => {
        pollCalls.push({ fn, ms, expectedSeq });
        if (expectedSeq !== null && expectedSeq !== ctx.routeSeq) return;
        if (activePollTimer) activePollTimer.cleared = true;
        const entry = {
          fn: () => {
            if (entry.cleared) return;
            if (expectedSeq !== null && expectedSeq !== ctx.routeSeq) return;
            return fn();
          },
          ms,
          cleared: false,
          expectedSeq,
        };
        activePollTimer = entry;
        timers.push(entry);
      },
      stopPolling: (expectedSeq = null) => {
        stopPollCalls.push(expectedSeq);
        if (expectedSeq !== null && expectedSeq !== ctx.routeSeq) return;
        if (activePollTimer) {
          activePollTimer.cleared = true;
          activePollTimer = null;
        }
      },
      fetch: async (url, opts) => {
        fetchCalls.push({ url, opts });
        return fetchHandler ? fetchHandler(url, opts) : { ok: true };
      },
      routeSeq: 1,
      state: { auth: { userId: 'u-admin', isAdmin: true }, taxonomies: { loaded: true } },
      paintAdminUpdateBanner() {},
      selfUpdateLayoutLabel: (v) => v,
      selfUpdateProgressHTML: () => '',
      isSelfUpdateBusyState: () => false,
      bytesToMiBInput: (v, d) => String(v ? Number(v) / 1048576 : d),
      mibInputToBytes: (v) => String(Math.round(Number(v) * 1048576)),
      fmtMiB: () => '0 MiB',
      fmtBytes: () => '0 B',
      fmtTime: () => '-',
      jumpToSection() {},
      toast: (msg, kind = 'ok') => toasts.push({ msg, kind }),
      esc: (v) => String(v ?? '').replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;').replace(/"/g, '&quot;'),
      api: async (url, opts = {}) => {
        apiCalls.push({ url, method: (opts.method || 'GET').toUpperCase(), body: opts.body });
        if (url === '/admin/api/cache') return { entries: {}, seriesThumbnails: {}, bangumiCovers: {} };
        if (url === '/admin/api/settings' && !opts.method) return { ...settingsResp };
        if (url === '/admin/api/diagnostics?limit=80') return { status: {}, events: [] };
        if (url === '/admin/api/update/status') return { currentVersion: 'v4.1.0' };
        if (url === '/admin/api/archive-passwords') return { groups: [], totalBindings: 0 };
        if (url === '/admin/api/system/port' && opts.method === 'POST') {
          if (portPostHandler) return portPostHandler(opts.body);
          return { port: opts.body.port, previousPort: Number(settingsResp.listenPort || 25600), restarted: false };
        }
        return {};
      },
    });
    vm.runInContext(settingsSlice, ctx);
    return { ctx, body, byId, apiCalls, toasts, timers, pollCalls, stopPollCalls, fetchCalls, locationObj };
  }

  // 1. Managed modes (cli / env / docker / android) lock input & submit with tailored hints
  for (const [managedBy, expectPattern] of [
    ['cli', /--port/],
    ['env', /FK115_PORT/],
    ['docker', /Docker/],
    ['android', /手机端设置/],
  ]) {
    const h = makeSettingsHarness({
      settingsResp: { listenPort: '25600', portManagedBy: managedBy, portEditable: 'false' },
    });
    await h.ctx.renderAdminSettings(h.body);
    assert.equal(h.byId.get('admin-listen-port-input').disabled, true, `${managedBy} input must be disabled`);
    assert.equal(h.byId.get('admin-listen-port-submit').disabled, true, `${managedBy} submit must be disabled`);
    assert.match(h.body.innerHTML, expectPattern);
  }

  // 2. Editable mode: 409 PORT_IN_USE surfaces backend message and does NOT redirect
  const hConflict = makeSettingsHarness({
    settingsResp: { listenPort: '25600', portManagedBy: '', portEditable: 'true' },
    portPostHandler: async () => { throw new Error('端口 25601 已被占用，请更换其他端口。'); },
  });
  await hConflict.ctx.renderAdminSettings(hConflict.body);
  hConflict.byId.get('admin-listen-port-input').value = '25601';
  await hConflict.body.querySelector('#admin-listen-port-form').onsubmit({ preventDefault() {} });
  assert.equal(hConflict.toasts.at(-1).kind, 'error');
  assert.match(hConflict.toasts.at(-1).msg, /已被占用/);
  assert.equal(hConflict.locationObj.href, 'http://127.0.0.1:25600/admin?tab=settings');
  assert.equal(hConflict.byId.get('admin-listen-port-input').disabled, false);

  // 3. Editable direct mode: probes /health (no-cors) and redirects to new port /admin?tab=settings
  const hDirect = makeSettingsHarness({
    settingsResp: { listenPort: '25600', portManagedBy: '', portEditable: 'true' },
    loc: { protocol: 'http:', hostname: '127.0.0.1', port: '25600', href: 'http://127.0.0.1:25600/admin?tab=settings' },
  });
  await hDirect.ctx.renderAdminSettings(hDirect.body);
  hDirect.byId.get('admin-listen-port-input').value = '25688';
  await hDirect.body.querySelector('#admin-listen-port-form').onsubmit({ preventDefault() {} });
  const postCall = hDirect.apiCalls.find((c) => c.url === '/admin/api/system/port');
  assert.deepEqual(JSON.parse(JSON.stringify(postCall.body)), { port: 25688 });
  assert.equal(hDirect.byId.get('admin-listen-port-status').hidden, false);
  assert.match(hDirect.byId.get('admin-listen-port-status').textContent, /25688.*自动跳转/);
  const probeTimer = hDirect.timers.find((t) => t.ms === 600);
  assert.ok(probeTimer, 'expected 600ms delay before health probe');
  assert.equal(hDirect.pollCalls.length, 1, 'port probe must be scheduled via schedulePoll');
  assert.equal(hDirect.pollCalls[0].ms, 600);
  assert.equal(hDirect.pollCalls[0].expectedSeq, 1, 'port probe must bind current routeSeq');
  await probeTimer.fn();
  await new Promise((r) => setImmediate(r));
  assert.equal(hDirect.fetchCalls.length, 1);
  assert.equal(hDirect.fetchCalls[0].url, 'http://127.0.0.1:25688/health');
  assert.equal(hDirect.fetchCalls[0].opts.mode, 'no-cors');
  assert.equal(hDirect.locationObj.href, 'http://127.0.0.1:25688/admin?tab=settings');
  assert.ok(hDirect.stopPollCalls.includes(1), 'redirect must stop polling for bound routeSeq');

  // 3b. Navigating away (routeSeq change / stopPolling) cancels pending & in-flight port probes without hijacking location
  let resolveSlowFetch;
  const hNavAway = makeSettingsHarness({
    settingsResp: { listenPort: '25600', portManagedBy: '', portEditable: 'true' },
    loc: { protocol: 'http:', hostname: '127.0.0.1', port: '25600', href: 'http://127.0.0.1:25600/admin?tab=settings' },
    fetchHandler: () => new Promise((resolve) => { resolveSlowFetch = resolve; }),
  });
  await hNavAway.ctx.renderAdminSettings(hNavAway.body);
  hNavAway.byId.get('admin-listen-port-input').value = '25689';
  await hNavAway.body.querySelector('#admin-listen-port-form').onsubmit({ preventDefault() {} });
  assert.equal(hNavAway.pollCalls.length, 1);
  assert.equal(hNavAway.pollCalls[0].expectedSeq, 1);
  // Start in-flight health fetch, then simulate route navigation before fetch settles.
  const inflightPromise = hNavAway.timers[0].fn();
  hNavAway.ctx.routeSeq = 2;
  hNavAway.ctx.stopPolling();
  resolveSlowFetch({ ok: true });
  await inflightPromise;
  assert.equal(hNavAway.locationObj.href, 'http://127.0.0.1:25600/admin?tab=settings',
    'stale in-flight port probe must NOT redirect after routeSeq changes');
  assert.equal(hNavAway.pollCalls.length, 1, 'stale probe must NOT reschedule');

  // 3c. Fetch retry schedules 400ms via schedulePoll bound to routeSeq and stops cleanly if routeSeq advances
  const hRetry = makeSettingsHarness({
    settingsResp: { listenPort: '25600', portManagedBy: '', portEditable: 'true' },
    loc: { protocol: 'http:', hostname: '127.0.0.1', port: '25600', href: 'http://127.0.0.1:25600/admin?tab=settings' },
    fetchHandler: async () => { throw new Error('ECONNREFUSED'); },
  });
  await hRetry.ctx.renderAdminSettings(hRetry.body);
  hRetry.byId.get('admin-listen-port-input').value = '25690';
  await hRetry.body.querySelector('#admin-listen-port-form').onsubmit({ preventDefault() {} });
  await hRetry.timers[0].fn();
  assert.equal(hRetry.pollCalls.length, 2, 'failed health probe must reschedule via schedulePoll');
  assert.equal(hRetry.pollCalls[1].ms, 400);
  assert.equal(hRetry.pollCalls[1].expectedSeq, 1);
  // Simulate route change cancelling the scheduled 400ms retry.
  hRetry.ctx.stopPolling();
  hRetry.ctx.routeSeq = 2;
  await hRetry.timers[1].fn();
  assert.equal(hRetry.fetchCalls.length, 1, 'cancelled retry timer must NOT fire another fetch');
  assert.equal(hRetry.locationObj.href, 'http://127.0.0.1:25600/admin?tab=settings');

  // 4. Editable reverse-proxy mode (https default port 443 != 25600): shows proxy guidance, no redirect
  const hProxy = makeSettingsHarness({
    settingsResp: { listenPort: '25600', portManagedBy: '', portEditable: 'true' },
    loc: { protocol: 'https:', hostname: 'manga.example.com', port: '', href: 'https://manga.example.com/admin?tab=settings' },
  });
  await hProxy.ctx.renderAdminSettings(hProxy.body);
  hProxy.byId.get('admin-listen-port-input').value = '25688';
  await hProxy.body.querySelector('#admin-listen-port-form').onsubmit({ preventDefault() {} });
  assert.equal(hProxy.locationObj.href, 'https://manga.example.com/admin?tab=settings');
  assert.match(hProxy.byId.get('admin-listen-port-status').textContent, /25688.*反向代理/);
  assert.equal(hProxy.byId.get('admin-listen-port-input').disabled, false);

  // 5. #23 Kobo settings: offline compat defaults checked unless 'false', removes (实验), saves kobo_compat_host
  const hKoboDefault = makeSettingsHarness({
    settingsResp: { kobo_convert_qps: '1', kobo_cache_max_gib: '5', kobo_upload_max_book_mib: '200', kobo_upload_user_quota_gib: '5' },
  });
  await hKoboDefault.ctx.renderAdminSettings(hKoboDefault.body);
  const koboFormDef = hKoboDefault.body.querySelector('#kobo-settings');
  assert.equal(koboFormDef.elements.kobo_offline_compat_enabled.checked, true, 'offline compat must default checked when unset');
  assert.match(hKoboDefault.body.innerHTML, /启用 Kobo 离线兼容模式（默认开启，推荐）/);
  assert.doesNotMatch(hKoboDefault.body.innerHTML, /启用 Kobo 离线兼容（实验）/);
  assert.ok(koboFormDef.elements.kobo_compat_host, 'kobo_compat_host input must exist');

  koboFormDef.elements.kobo_compat_host.value = ' https://kb.malpha.cc ';
  koboFormDef.elements.kobo_offline_compat_enabled.checked = true;
  await koboFormDef.onsubmit({ preventDefault() {}, currentTarget: koboFormDef });
  const koboPut = hKoboDefault.apiCalls.find((c) => c.url === '/admin/api/settings' && c.method === 'PUT');
  assert.equal(koboPut.body.kobo_offline_compat_enabled, true);
  assert.equal(koboPut.body.kobo_compat_host, 'https://kb.malpha.cc');

  const hKoboFalse = makeSettingsHarness({
    settingsResp: { kobo_offline_compat_enabled: 'false', kobo_compat_host: 'https://kb.malpha.cc' },
  });
  await hKoboFalse.ctx.renderAdminSettings(hKoboFalse.body);
  const koboFormFalse = hKoboFalse.body.querySelector('#kobo-settings');
  assert.equal(koboFormFalse.elements.kobo_offline_compat_enabled.checked, false, 'explicit false must remain unchecked');
  assert.equal(koboFormFalse.elements.kobo_compat_host.value, 'https://kb.malpha.cc');
});


// --- Official Feedback Center, External Ingest Logs & CSS Compatibility (from v42-ui) ---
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
        if (this.id === 'admin-feedback-card' || this.id === 'root-body' || this.id === 'fb-images-list') {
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


test('v4.2 #7 & #8: /account#kobo replaces kobopatch wizard with official tutorial guide card and app.css uses fixed height fallback for .org-header-cover', async () => {
  const accountSlice = appSource.slice(appSource.indexOf('  async function renderAccountPage()'));
  assert.doesNotMatch(accountSlice, /id="kobo-wizard"/);
  assert.doesNotMatch(accountSlice, /id="kobo-patch-result"/);
  assert.doesNotMatch(appSource, /\/admin\/api\/me\/kobo\/kobopatch/);
  assert.doesNotMatch(accountSlice, /id="kobo-offline-patch-card"/, '#kobo-offline-patch-card must no longer be rendered bare outside renderKoboDevices <details>');

  // Verify renderKoboDevices works cleanly without #kobo-wizard and collapses #kobo-offline-patch-card inside add-device <details>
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
  const detailsMatch = deviceList.innerHTML.match(/<details><summary>新增 Kobo 设备<\/summary>([\s\S]*?)<\/details>/);
  assert.ok(detailsMatch, 'renderKoboDevices must render collapsed add-device <details>');
  assert.match(detailsMatch[1], /id="kobo-offline-patch-card"/);
  assert.match(detailsMatch[1], /Kobo 离线检测补丁（可选进阶）/);
  assert.match(detailsMatch[1], /https:\/\/malpha\.cc\/manual\/account\/kobo-offline-patch/);
  assert.doesNotMatch(
    deviceList.innerHTML.replace(detailsMatch[0], ''),
    /id="kobo-offline-patch-card"/,
    '#kobo-offline-patch-card must only exist inside the add-device <details>'
  );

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

test('v4.3 W1-B1 P1-1: frontend FEEDBACK_CATEGORIES matches backend Category* constants 1:1 without dead feature option', () => {
  const feedbackJSPath = path.join(__dirname, '../internal/httpserver/static/ui/src/90-cover-loader-and-init.js');
  const feedbackGoPath = path.join(__dirname, '../internal/feedback/service.go');
  const releaseNotesPath = path.join(__dirname, '../docs/release-notes/v4.2.0.md');
  const feedbackJS = fs.readFileSync(feedbackJSPath, 'utf8');
  const feedbackGo = fs.readFileSync(feedbackGoPath, 'utf8');
  const releaseNotes = fs.readFileSync(releaseNotesPath, 'utf8');

  const catBlockMatch = feedbackJS.match(/const\s+FEEDBACK_CATEGORIES\s*=\s*\[([\s\S]*?)\];/);
  assert.ok(catBlockMatch, 'FEEDBACK_CATEGORIES array must exist in 90-cover-loader-and-init.js');
  const frontendKeys = Array.from(catBlockMatch[1].matchAll(/\[\s*'([^']+)'\s*,/g), (m) => m[1]);
  assert.ok(frontendKeys.length > 0, 'FEEDBACK_CATEGORIES must not be empty');
  assert.equal(frontendKeys.length, new Set(frontendKeys).size, 'FEEDBACK_CATEGORIES must not contain duplicate keys');

  const backendKeys = Array.from(feedbackGo.matchAll(/\bCategory[A-Za-z0-9_]+\s+Category\s*=\s*"([^"]+)"/g), (m) => m[1]);
  assert.ok(backendKeys.length > 0, 'backend Category* constants must exist in internal/feedback/service.go');
  assert.equal(backendKeys.length, new Set(backendKeys).size, 'backend Category* constants must not contain duplicates');

  assert.equal(frontendKeys.includes('feature'), false, 'FEEDBACK_CATEGORIES must not contain dead feature option');
  assert.equal(backendKeys.includes('feature'), false, 'backend Category* constants must not contain feature');
  assert.deepEqual(
    [...frontendKeys].sort(),
    [...backendKeys].sort(),
    `frontend FEEDBACK_CATEGORIES (${frontendKeys.join(', ')}) must strictly match backend Category* (${backendKeys.join(', ')})`
  );

  // Historical/remote display label for feature stays intact, and rendered select omits feature option.
  const feedbackSlice = extractSlice('  // --- Admin Official Feedback Center Card ---', '  const coverRetryDelays');
  const ctx = vm.createContext({
    Object,
    Array,
    Map,
    Set,
    Number,
    String,
    Boolean,
    Math,
    esc: (v) => String(v ?? '').replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;').replace(/"/g, '&quot;'),
    fmtTime: (t) => String(t || '-'),
  });
  vm.runInContext(feedbackSlice, ctx);
  const html = ctx.renderAdminFeedbackCardHTML({
    bound: true,
    online: true,
    nickname: 'tester',
    portalUrl: 'https://malpha.cc/feedback',
    recent: [{ id: 'fb_hist_1', category: 'feature', title: '历史建议', status: 'adopted', statusLabel: '已采纳' }],
  });
  assert.doesNotMatch(html, /<option\s+value="feature"/, 'feedback form select must not render feature option');
  assert.match(html, /<span class="badge">功能建议<\/span>/, 'historical recent item with category=feature must still render label 功能建议');
  assert.match(html, /feature_request\.yml/, 'feedback form should hint GitHub Issue template for feature requests');

  // Release notes line 10 must not mention dead / 功能建议 category.
  const line10 = releaseNotes.split(/\r?\n/)[9] || '';
  assert.equal(line10.includes('/ 功能建议'), false, 'docs/release-notes/v4.2.0.md line 10 must not list / 功能建议');
});

test('v4.3 W1-B1 P1-3: containsFeedbackCodeLeak and feedback form block MAFB-, 28-char hyphenless, and space-separated variants', async () => {
  const feedbackSlice = extractSlice('  // --- Admin Official Feedback Center Card ---', '  const coverRetryDelays');
  const dom = createInteractiveContainer();
  const toasts = [];
  const submitCalls = [];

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
    FormData: MockFormData,
    document: { getElementById: (id) => dom.byId.get(id) || null },
    confirmModal: async () => true,
    toast: (msg, kind = 'ok') => toasts.push({ msg, kind }),
    esc: (v) => String(v ?? '').replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;').replace(/"/g, '&quot;'),
    fmtBytes: (n) => `${n} B`,
    fmtTime: (t) => String(t || '-'),
    api: async (url, opts = {}) => {
      if (url === '/admin/api/feedback/submit') submitCalls.push({ url, opts });
      return { id: 'fb_should_not_submit' };
    },
  });
  vm.runInContext(feedbackSlice, ctx);

  // Direct helper unit assertions
  const leakCases = [
    '附带反馈码 MAFB-234567-89ABCD-EFGHJK-MNPQRS 请查看',
    '小写前缀 mafb-test-1234',
    '无连字符规范码 MAFB23456789ABCDEFGHJKMNPQRS 误贴',
    '小写无连字符 mafb23456789abcdefghjkmnpqrs 误贴',
    '空格分隔 MAFB 234567 89ABCD EFGHJK MNPQRS 误贴',
    '小写空格分隔 mafb 234567 89abcd efghjk mnpqrs 误贴',
    '前缀空格 MAFB 23456789ABCDEFGHJKMNPQRS 误贴',
    '下划线分隔 MAFB_ABCDEF_ABCDEF_ABCDEF_ABCDEF 误贴',
    '小写下划线分隔 mafb_abcdef_abcdef_abcdef_abcdef 误贴',
    '点号分隔 MAFB.ABCDEF.ABCDEF.ABCDEF.ABCDEF 误贴',
    '小写点号分隔 mafb.abcdef.abcdef.abcdef.abcdef 误贴',
    '混合紧凑格式 MAFBABCDEF-ABCDEF-ABCDEF-ABCDEF 误贴',
  ];
  for (const sample of leakCases) {
    assert.equal(ctx.containsFeedbackCodeLeak(sample), true, `expected leak match for: ${sample}`);
  }
  const safeCases = [
    '',
    '在墨水屏连续翻页二十次后出现轻微残影，希望能支持自定义刷新间隔。',
    '仅提到 MAFB 缩写但没有反馈码',
    '非法字符 MAFB 123456 ILOUXX EFGHJK MNPQRS 不是 Crockford Base32',
    '非法字符 MAFB_123456_ILOUXX_EFGHJK_MNPQRS 不是 Crockford Base32',
    '正常标识符 module MAFB_HANDLER_123 与 pkg.mafb.service.v1 不应误杀',
  ];
  for (const sample of safeCases) {
    assert.equal(ctx.containsFeedbackCodeLeak(sample), false, `unexpected leak match for: ${sample}`);
  }

  // Integrated form real-time warning & submit block (both description and title)
  const onlineStatus = {
    bound: true,
    online: true,
    nickname: 'tester',
    canSubmitNow: true,
    portalUrl: 'https://malpha.cc/feedback',
    limits: { maxImages: 3, maxImageBytes: 3145728, minDescChars: 10, maxDescChars: 4000 },
  };
  dom.root.innerHTML = ctx.renderAdminFeedbackCardHTML(onlineStatus);
  ctx.bindAdminFeedbackCard(dom.root, onlineStatus, () => true);

  const card = dom.byId.get('admin-feedback-card');
  const titleEl = card.querySelector('#fb-title');
  const descEl = card.querySelector('#fb-description');
  const warnEl = card.querySelector('#fb-desc-warn');
  const formEl = card.querySelector('#fb-submit-form');

  const formLeakSamples = [
    { label: 'MAFB- in desc', title: '普通标题', desc: '问题描述包含 MAFB-234567-89ABCD-EFGHJK-MNPQRS 需要拦截' },
    { label: 'hyphenless 28-char in desc', title: '普通标题', desc: '问题描述包含 MAFB23456789ABCDEFGHJKMNPQRS 需要拦截' },
    { label: 'space-separated in desc', title: '普通标题', desc: '问题描述包含 MAFB 234567 89ABCD EFGHJK MNPQRS 需要拦截' },
    { label: 'underscore-separated in desc', title: '普通标题', desc: '问题描述包含 MAFB_ABCDEF_ABCDEF_ABCDEF_ABCDEF 需要拦截' },
    { label: 'dot-separated in desc', title: '普通标题', desc: '问题描述包含 MAFB.ABCDEF.ABCDEF.ABCDEF.ABCDEF 需要拦截' },
    { label: 'hyphenless 28-char in title', title: 'MAFB23456789ABCDEFGHJKMNPQRS', desc: '这是一个超过十个字的正常描述内容。' },
    { label: 'space-separated in title', title: 'MAFB 234567 89ABCD EFGHJK MNPQRS', desc: '这是一个超过十个字的正常描述内容。' },
    { label: 'underscore-separated in title', title: 'MAFB_ABCDEF_ABCDEF_ABCDEF_ABCDEF', desc: '这是一个超过十个字的正常描述内容。' },
    { label: 'dot-separated in title', title: 'MAFB.ABCDEF.ABCDEF.ABCDEF.ABCDEF', desc: '这是一个超过十个字的正常描述内容。' },
  ];
  for (const tc of formLeakSamples) {
    titleEl.value = tc.title;
    descEl.value = tc.desc;
    descEl.oninput();
    assert.equal(warnEl.hidden, false, `${tc.label}: real-time warning must be visible`);
    await formEl.onsubmit({ preventDefault() {} });
    assert.equal(submitCalls.length, 0, `${tc.label}: submit must be blocked before calling API`);
  }
});

test('v4.3 W1-B1 P2-3: feedback submit sends draft idempotencyKey, reuses on retry after failure, and rotates on content/attachment changes or success', async () => {
  const feedbackSlice = extractSlice('  // --- Admin Official Feedback Center Card ---', '  const coverRetryDelays');

  // 1. Verify genFeedbackIdempotencyKey across Chrome 92+ (randomUUID), Chrome 80+ (getRandomValues), and Math.random fallback
  const idKeyRe = /^[0-9a-zA-Z-]{32,36}$/;
  const cryptoModes = [
    {
      name: 'crypto.randomUUID',
      crypto: {
        _n: 0,
        randomUUID() {
          this._n += 1;
          return `11111111-2222-4333-8444-55555555550${this._n}`;
        },
      },
    },
    {
      name: 'crypto.getRandomValues',
      crypto: {
        _seed: 1,
        getRandomValues(arr) {
          for (let i = 0; i < arr.length; i += 1) {
            arr[i] = (this._seed * 31 + i * 17) & 0xff;
          }
          this._seed += 1;
          return arr;
        },
      },
    },
    {
      name: 'Math.random fallback',
      crypto: undefined,
    },
  ];
  for (const mode of cryptoModes) {
    const keyCtx = vm.createContext({
      Object,
      Array,
      Map,
      Set,
      Number,
      String,
      Boolean,
      Math,
      crypto: mode.crypto,
    });
    vm.runInContext(feedbackSlice, keyCtx);
    const a = keyCtx.genFeedbackIdempotencyKey();
    const b = keyCtx.genFeedbackIdempotencyKey();
    assert.match(a, idKeyRe, `${mode.name}: key must be 32..36 ASCII chars, got ${a}`);
    assert.match(b, idKeyRe, `${mode.name}: second key must be 32..36 ASCII chars, got ${b}`);
    assert.notEqual(a, b, `${mode.name}: consecutive keys must be distinct`);
  }

  // 2. Integrated form retry / edit / attachment / success rotation behavior
  const dom = createInteractiveContainer();
  const submitKeys = [];
  let shouldFailSubmit = true;
  const onlineStatus = {
    bound: true,
    online: true,
    nickname: 'tester',
    canSubmitNow: true,
    portalUrl: 'https://malpha.cc/feedback',
    limits: { maxImages: 3, maxImageBytes: 3145728, minDescChars: 10, maxDescChars: 4000 },
  };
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
    FormData: MockFormData,
    document: { getElementById: (id) => dom.byId.get(id) || null },
    confirmModal: async () => true,
    toast() {},
    esc: (v) => String(v ?? '').replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;').replace(/"/g, '&quot;'),
    fmtBytes: (n) => `${n} B`,
    fmtTime: (t) => String(t || '-'),
    api: async (url, opts = {}) => {
      if (url === '/admin/api/feedback/submit') {
        submitKeys.push(opts.body.get('idempotencyKey'));
        if (shouldFailSubmit) throw new Error('network timeout');
        return { id: `fb_ok_${submitKeys.length}`, status: 'pending', webDetailUrl: 'https://malpha.cc/feedback#ok' };
      }
      if (url === '/admin/api/feedback/status') return onlineStatus;
      return {};
    },
  });
  vm.runInContext(feedbackSlice, ctx);

  dom.root.innerHTML = ctx.renderAdminFeedbackCardHTML(onlineStatus);
  ctx.bindAdminFeedbackCard(dom.root, onlineStatus, () => true);

  const card = dom.byId.get('admin-feedback-card');
  const getControls = () => ({
    catEl: card.querySelector('#fb-category'),
    titleEl: card.querySelector('#fb-title'),
    descEl: card.querySelector('#fb-description'),
    diagEl: card.querySelector('#fb-include-diag'),
    imgInput: card.querySelector('#fb-images-input'),
    imgListEl: card.querySelector('#fb-images-list'),
    formEl: card.querySelector('#fb-submit-form'),
  });

  let c = getControls();
  c.descEl.value = '第一次提交时遭遇弱网超时的详细描述内容。';
  c.descEl.oninput();

  // Attempt 1 fails -> records k1
  await c.formEl.onsubmit({ preventDefault() {} });
  assert.equal(submitKeys.length, 1);
  assert.match(submitKeys[0], idKeyRe);
  const k1 = submitKeys[0];

  // Attempt 2 retries unchanged draft -> MUST reuse exact same idempotencyKey
  await c.formEl.onsubmit({ preventDefault() {} });
  assert.equal(submitKeys.length, 2);
  assert.equal(submitKeys[1], k1, 'retry after failed submission must reuse identical idempotencyKey');

  // Modify description -> MUST rotate to a new idempotencyKey
  c.descEl.value = '补充了复现步骤后的第二次草稿描述内容。';
  c.descEl.oninput();
  await c.formEl.onsubmit({ preventDefault() {} });
  assert.equal(submitKeys.length, 3);
  const k2 = submitKeys[2];
  assert.match(k2, idKeyRe);
  assert.notEqual(k2, k1, 'modifying description must rotate idempotencyKey');

  // Retry unchanged modified draft -> MUST reuse k2
  await c.formEl.onsubmit({ preventDefault() {} });
  assert.equal(submitKeys[3], k2, 'retrying modified draft without further edits must reuse k2');

  // Add PNG attachment -> MUST rotate to k3
  c.imgInput.files = [{ name: 'shot1.png', type: 'image/png', size: 2048 }];
  c.imgInput.onchange();
  await c.formEl.onsubmit({ preventDefault() {} });
  const k3 = submitKeys[4];
  assert.match(k3, idKeyRe);
  assert.notEqual(k3, k2, 'adding screenshot attachment must rotate idempotencyKey');

  // Remove PNG attachment -> MUST rotate to k4
  const removeBtn = c.imgListEl.querySelector('button[data-fb-remove-img="0"]');
  assert.ok(removeBtn, 'added screenshot must render remove button');
  removeBtn.onclick();
  await c.formEl.onsubmit({ preventDefault() {} });
  const k4 = submitKeys[5];
  assert.match(k4, idKeyRe);
  assert.notEqual(k4, k3, 'removing screenshot attachment must rotate idempotencyKey');

  // Change category -> MUST rotate to k5
  c.catEl.value = 'perf';
  c.catEl.onchange();
  await c.formEl.onsubmit({ preventDefault() {} });
  const k5 = submitKeys[6];
  assert.notEqual(k5, k4, 'changing category must rotate idempotencyKey');

  // Toggle includeDiagnostics -> MUST rotate to k6
  c.diagEl.checked = false;
  c.diagEl.onchange();
  await c.formEl.onsubmit({ preventDefault() {} });
  const k6 = submitKeys[7];
  assert.notEqual(k6, k5, 'toggling includeDiagnostics must rotate idempotencyKey');

  // Succeed with k6, then submit a new draft after repaint -> MUST rotate to k7
  shouldFailSubmit = false;
  await c.formEl.onsubmit({ preventDefault() {} });
  assert.equal(submitKeys[8], k6, 'final retry before success must still reuse k6');

  c = getControls();
  c.descEl.value = '上一条成功提交后发起的一条全新反馈内容。';
  c.descEl.oninput();
  await c.formEl.onsubmit({ preventDefault() {} });
  const k7 = submitKeys[9];
  assert.match(k7, idKeyRe);
  assert.notEqual(k7, k6, 'successful submission must rotate idempotencyKey for subsequent drafts');
});

test('v4.3 W1-B1 P2-4: app.css keeps overflow-x: clip on .app-root without overflow-x: hidden and falls back on body via @supports not (overflow-x: clip)', () => {
  const stripped = cssSource.replace(/\/\*[\s\S]*?\*\//g, '');
  const appRootMatches = [...stripped.matchAll(/\.app-root\s*\{([^}]*)\}/g)];
  assert.ok(appRootMatches.length > 0, '.app-root rule must exist in app.css');
  let hasClip = false;
  for (const m of appRootMatches) {
    if (/overflow-x:\s*clip\s*;/.test(m[1])) hasClip = true;
    assert.doesNotMatch(
      m[1],
      /overflow-x:\s*hidden\b/,
      '.app-root must NOT declare overflow-x: hidden (breaks position: sticky in Chromium 80-89)'
    );
  }
  assert.equal(hasClip, true, '.app-root must declare overflow-x: clip;');
  assert.match(
    stripped,
    /@supports\s+not\s*\(\s*overflow-x:\s*clip\s*\)\s*\{\s*body\s*\{[^}]*overflow-x:\s*hidden\s*;[^}]*\}\s*\}/,
    'app.css must protect Chromium 80-89 against horizontal overflow via @supports not (overflow-x: clip) { body { overflow-x: hidden; } }'
  );
});

test('§5.6 behavioral contract: renderAdminSettings renders interactive settings immediately while /admin/api/feedback/status stays pending, and offline retry sends ?refresh=1', async () => {
  const feedbackSlice = extractSlice('  // --- Admin Official Feedback Center Card ---', '  const coverRetryDelays');
  const settingsSlice = extractSlice('  // --- Admin Cache & Settings Tab ---', '  // --- Admin Security & API Keys Tab ---');

  function createSettingsFeedbackSandbox(feedbackStatusResponder) {
    const dom = createInteractiveContainer();
    const apiCalls = [];
    const toasts = [];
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
      location: {
        protocol: 'http:',
        hostname: '127.0.0.1',
        port: '25600',
        pathname: '/admin',
        search: '?tab=settings',
        hash: '',
        href: 'http://127.0.0.1:25600/admin?tab=settings',
      },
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
      esc: (v) => String(v ?? '').replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;').replace(/"/g, '&quot;'),
      toast: (msg, kind = 'ok') => toasts.push({ msg, kind }),
      confirmModal: async () => true,
      jumpToSection() {},
      api: async (url, opts = {}) => {
        apiCalls.push({ url, method: (opts.method || 'GET').toUpperCase(), body: opts.body });
        if (url === '/admin/api/cache') return { entries: [], seriesThumbnails: {}, bangumiCovers: {} };
        if (url === '/admin/api/settings' && !opts.method) return { api_rate_per_second: '8', listenPort: '25600' };
        if (url === '/admin/api/settings' && opts.method === 'PUT') return { ok: true };
        if (url === '/admin/api/diagnostics?limit=80') return { status: { level: 'concise', eventsCount: 0, totalBytes: 0, maxTotalBytes: 2097152 }, events: [] };
        if (url === '/admin/api/update/status') return { currentVersion: 'v4.5.1', hasUpdate: false };
        if (url === '/admin/api/archive-passwords') return { groups: [], totalPasswords: 0, totalBindings: 0 };
        if (url.startsWith('/admin/api/feedback/status')) {
          return feedbackStatusResponder(url, opts);
        }
        return {};
      },
    });
    vm.runInContext(feedbackSlice + '\n' + settingsSlice, ctx);
    return { ctx, dom, apiCalls, toasts };
  }

  // 1. Pending never-resolving /admin/api/feedback/status MUST NOT block renderAdminSettings()
  //    or interaction with #sys-settings-form; and stale routeSeq drops late resolution cleanly.
  let resolvePendingFeedback;
  const neverSettlingPromise = new Promise((resolve) => { resolvePendingFeedback = resolve; });
  const hPending = createSettingsFeedbackSandbox(() => neverSettlingPromise);

  let settled = false;
  const renderPromise = hPending.ctx.renderAdminSettings(hPending.dom.root).then(() => { settled = true; });
  await Promise.race([
    renderPromise,
    new Promise((_, rej) => setTimeout(() => rej(new Error('renderAdminSettings blocked on pending /admin/api/feedback/status')), 500)),
  ]);
  assert.equal(settled, true, 'renderAdminSettings must resolve immediately while feedback status is pending');

  const sysForm = hPending.dom.byId.get('sys-settings-form');
  assert.ok(sysForm && typeof sysForm.onsubmit === 'function', 'main #sys-settings-form must be rendered and interactive immediately');
  assert.ok(hPending.dom.byId.get('admin-listen-port-form'), 'listen port form must be rendered immediately');
  assert.ok(hPending.dom.byId.get('kobo-settings'), 'Kobo settings form must be rendered immediately');
  const feedbackCard = hPending.dom.byId.get('admin-feedback-card');
  assert.ok(feedbackCard, '#admin-feedback-card placeholder must be mounted');
  assert.match(feedbackCard.innerHTML, /正在连接官方反馈中心/);
  assert.equal(
    hPending.apiCalls.filter((c) => c.url === '/admin/api/feedback/status').length,
    1,
    'background /admin/api/feedback/status request must fire asynchronously after initial render'
  );

  // Main settings form is immediately submittable even while feedback status remains unresolved.
  const fakeEvent = {
    preventDefault() {},
    target: {
      elements: { volume_index_prefetch_enabled: { checked: true } },
    },
  };
  await sysForm.onsubmit(fakeEvent);
  assert.ok(
    hPending.apiCalls.some((c) => c.url === '/admin/api/settings' && c.method === 'PUT'),
    '#sys-settings-form submit must succeed while feedback status is still pending'
  );

  // Navigating away (routeSeq bump) discards any late feedback status resolution without mutating DOM.
  const htmlBeforeLateResolve = feedbackCard.innerHTML;
  hPending.ctx.routeSeq = 2;
  resolvePendingFeedback({ bound: true, online: true, canSubmitNow: true, stats: { openCount: 0 }, limits: { maxOpen: 3, dailyLimit: 3 } });
  await new Promise((r) => setTimeout(r, 10));
  assert.equal(feedbackCard.innerHTML, htmlBeforeLateResolve, 'stale routeSeq must discard late feedback status response');

  // 2. Offline degraded state renders #fb-retry-btn and clicking it explicitly sends /admin/api/feedback/status?refresh=1.
  let statusAttempt = 0;
  const hOffline = createSettingsFeedbackSandbox(async (url) => {
    statusAttempt += 1;
    if (statusAttempt === 1) {
      assert.equal(url, '/admin/api/feedback/status');
      return {
        bound: true,
        online: false,
        error: 'dial tcp timeout',
        portalUrl: 'https://malpha.cc/feedback',
      };
    }
    return {
      bound: true,
      online: true,
      canSubmitNow: true,
      stats: { openCount: 1, submittedToday: 1 },
      limits: { maxOpen: 3, dailyLimit: 3, maxImages: 3 },
      portalUrl: 'https://malpha.cc/feedback',
    };
  });

  await hOffline.ctx.renderAdminSettings(hOffline.dom.root);
  await new Promise((r) => setTimeout(r, 15));

  const offlineCard = hOffline.dom.byId.get('admin-feedback-card');
  const retryBtn = offlineCard.querySelector('#fb-retry-btn');
  assert.ok(retryBtn && typeof retryBtn.onclick === 'function', 'offline degraded feedback card must render interactive #fb-retry-btn');

  await retryBtn.onclick();
  assert.ok(
    hOffline.apiCalls.some((c) => c.url === '/admin/api/feedback/status?refresh=1'),
    'clicking #fb-retry-btn must request /admin/api/feedback/status?refresh=1'
  );
  assert.ok(offlineCard.querySelector('#fb-submit-form'), 'successful ?refresh=1 retry must transition feedback card to online form');
});

test('admin settings renders 115 api_rate_burst input and retained records vault card right below archive passwords card', async () => {
  const settingsSlice = extractSlice('  async function renderAdminSettings(body) {', '  // --- Admin Security & API Keys Tab ---');
  const retainedSlice = extractSlice('  // --- Retained User Records Vault Card & Detail Restore Banner ---', '  // --- Admin Console (/admin) ---');
  const fmtMiBSlice = extractSlice('  function fmtMiB(n) {', '  function bytesToMiBInput(');
  const mibHelperSlice = extractSlice('  function bytesToMiBInput(', '  function fmtTime(');

  const apiCalls = [];
  const toasts = [];
  const byId = new Map();

  function makeEl(tag, attrs = {}) {
    const el = {
      tagName: tag.toUpperCase(),
      id: attrs.id || '',
      value: attrs.value || '',
      checked: Boolean(attrs.checked),
      disabled: false,
      isConnected: true,
      textContent: '',
      _html: '',
      _attrs: { ...attrs },
      _children: [],
      elements: {},
      getAttribute(k) { return this._attrs[k] ?? null; },
      setAttribute(k, v) { this._attrs[k] = String(v); },
      querySelector(sel) { return this.querySelectorAll(sel)[0] || null; },
      querySelectorAll(sel) {
        const res = [];
        const walk = (node) => {
          for (const ch of node._children || []) {
            if (sel.startsWith('#') && ch.id === sel.slice(1)) res.push(ch);
            else if (sel === 'button[data-retained-restore]' && ch.getAttribute('data-retained-restore') !== null) res.push(ch);
            else if (sel === 'button[data-retained-del]' && ch.getAttribute('data-retained-del') !== null) res.push(ch);
            else if (sel === 'button[data-apw-toggle]' && ch.getAttribute('data-apw-toggle') !== null) res.push(ch);
            else if (sel === 'button[data-apw-del-group]' && ch.getAttribute('data-apw-del-group') !== null) res.push(ch);
            else if (sel === 'button[data-apw-del-binding]' && ch.getAttribute('data-apw-del-binding') !== null) res.push(ch);
            else if (sel === 'button[data-clear-cache]' && ch.getAttribute('data-clear-cache') !== null) res.push(ch);
            walk(ch);
          }
        };
        walk(this);
        return res;
      },
      get innerHTML() { return this._html; },
      set innerHTML(html) {
        this._html = String(html);
        this._children = [];
        const tagRe = /<(form|div|button|input)\b([^>]*)>/gi;
        let m;
        while ((m = tagRe.exec(this._html)) !== null) {
          const t = m[1].toLowerCase();
          const attrText = m[2];
          const a = {};
          const attrRe = /([a-zA-Z0-9_-]+)(?:="([^"]*)")?/g;
          let am;
          while ((am = attrRe.exec(attrText)) !== null) {
            a[am[1]] = am[2] !== undefined ? am[2] : '';
          }
          const child = makeEl(t, a);
          this._children.push(child);
          if (child.id) byId.set(child.id, child);
        }
      },
    };
    return el;
  }

  const root = makeEl('div', { id: 'admin-settings-body' });
  const retainedPayload = {
    items: [
      {
        id: 'ret_1',
        recordKind: 'series',
        origName: '银河英雄传说',
        origLibraryName: '旧本地库',
        hasProgress: false,
        hasManualMeta: true,
        hasCustomCover: true,
        hasCollections: true,
        progressUserCount: 0,
        collectionCount: 1,
        readListCount: 0,
        matchedSeriesId: '0000000000S99',
        matchedLibraryName: '新主库',
        deletedAt: '2026-04-02T10:00:00Z',
      },
      {
        id: 'ret_2',
        recordKind: 'book',
        origName: '第一卷',
        origFileName: 'Vol01.cbz',
        origLibraryName: '旧本地库',
        hasProgress: true,
        hasManualMeta: false,
        hasCustomCover: false,
        hasCollections: false,
        progressUserCount: 2,
        collectionCount: 0,
        readListCount: 0,
        matchedSeriesId: '0000000000S99',
        matchedBookId: '0000000000B99',
        matchedLibraryName: '新主库',
        deletedAt: '2026-04-02T10:01:00Z',
      },
    ],
    total: 2,
    page: 0,
    size: 20,
    matchedCount: 2,
  };

  const ctx = vm.createContext({
    URLSearchParams,
    Map,
    Set,
    FormData: class {
      constructor() {
        this._vals = {
          api_rate_per_second: '2',
          api_rate_burst: '3',
          downurl_ttl_seconds: '1200',
          page_prefetch_count: '2',
          volume_index_prefetch_remaining_pages: '10',
          range_block_size_mib: '1',
          range_cache_max_mib: '10240',
          page_cache_max_mib: '5120',
          max_page_size_mib: '100',
        };
      }
      get(k) { return this._vals[k] ?? ''; }
    },
    document: {
      getElementById: (id) => byId.get(id) || null,
    },
    navigator: { userAgent: 'Mozilla/5.0' },
    location: { pathname: '/admin', search: '?tab=settings', hash: '' },
    CSS: { escape: (v) => String(v) },
    routeSeq: 1,
    state: {
      routeSeq: 1,
      auth: { userId: 'u-admin', isAdmin: true },
      taxonomies: { loaded: true },
    },
    esc: (v) => String(v == null ? '' : v).replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;').replace(/"/g, '&quot;'),
    fmtBytes: (n) => `${n} B`,
    fmtTime: (t) => String(t || '-'),
    selfUpdateLayoutLabel: (v) => String(v || ''),
    selfUpdateProgressHTML: () => '',
    isSelfUpdateBusyState: () => false,
    paintAdminUpdateBanner: () => {},
    jumpToSection: () => {},
    bumpCoverVersion: () => {},
    confirmModal: async () => true,
    toast: (msg, type) => toasts.push({ msg, type }),
    renderAdminFeedbackCardHTML: () => '<div class="card" id="admin-feedback-card">fb</div>',
    bindAdminFeedbackCard: () => {},
    api: async (url, opts = {}) => {
      const method = (opts.method || 'GET').toUpperCase();
      apiCalls.push({ url, method, body: opts.body });
      if (url === '/admin/api/cache') return { entries: {}, seriesThumbnails: {}, bangumiCovers: {} };
      if (url === '/admin/api/settings' && method === 'GET') {
        return { api_rate_per_second: '2', api_rate_burst: '3', listenPort: '25600' };
      }
      if (url.startsWith('/admin/api/diagnostics')) return { status: {}, events: [] };
      if (url === '/admin/api/update/status') return { currentVersion: 'v0.0.0-test' };
      if (url === '/admin/api/archive-passwords') return { groups: [], totalPasswords: 0, totalBindings: 0 };
      if (url.startsWith('/admin/api/retained-records') && method === 'GET') return retainedPayload;
      if (url === '/admin/api/retained-records/restore-matched' && method === 'POST') return { restoredCount: 2 };
      return {};
    },
  });

  vm.runInNewContext(`${fmtMiBSlice}\n${mibHelperSlice}\n${retainedSlice}\n${settingsSlice}\nthis.renderAdminSettings = renderAdminSettings;`, ctx);
  await ctx.renderAdminSettings(root);
  await new Promise((r) => setTimeout(r, 15));

  // 1. 115 api_rate_burst input rendered alongside api_rate_per_second and submitted on save
  assert.ok(root.innerHTML.includes('name="api_rate_burst"'), 'settings form must include api_rate_burst input');
  assert.ok(root.innerHTML.includes('115 突发请求上限 (Burst)'), 'settings form must display 115 burst label');
  const sysForm = byId.get('sys-settings-form');
  assert.ok(sysForm && typeof sysForm.onsubmit === 'function');
  await sysForm.onsubmit({ preventDefault() {}, target: { elements: { volume_index_prefetch_enabled: { checked: false } } } });
  await new Promise((r) => setTimeout(r, 20));
  const putSettings = apiCalls.find((c) => c.url === '/admin/api/settings' && c.method === 'PUT');
  assert.ok(putSettings && putSettings.body.api_rate_burst === '3', 'PUT /admin/api/settings must submit api_rate_burst');

  // 2. Vault card sits directly below archive passwords card and above feedback card
  const apwIdx = root.innerHTML.indexOf('已记住的压缩包密码');
  const retIdx = root.innerHTML.indexOf('id="admin-retained-records-card"');
  const fbIdx = root.innerHTML.indexOf('id="admin-feedback-card"');
  assert.ok(apwIdx > 0 && retIdx > apwIdx && fbIdx > retIdx, 'retained vault card must mount strictly below archive passwords card and above feedback card');

  // 3. Vault card renders badges, green matched links, and wires batch restore / single restore / delete / clear
  const card = byId.get('admin-retained-records-card');
  assert.ok(card.innerHTML.includes('已移除作品与单卷的用户历史记录'));
  assert.ok(card.innerHTML.includes('阅读进度 2 账号'));
  assert.ok(card.innerHTML.includes('手工元数据'));
  assert.ok(card.innerHTML.includes('自定义封面'));
  assert.ok(card.innerHTML.includes('收藏夹 1'));
  assert.ok(card.innerHTML.includes('class="retained-match-link"'));
  assert.ok(card.innerHTML.includes('/series/0000000000S99'));
  assert.ok(card.innerHTML.includes('/book/0000000000B99'));

  const restoreAllBtn = byId.get('retained-restore-all-matched');
  assert.ok(restoreAllBtn && typeof restoreAllBtn.onclick === 'function');
  await restoreAllBtn.onclick();
  assert.ok(apiCalls.some((c) => c.url === '/admin/api/retained-records/restore-matched' && c.method === 'POST'));

  const singleRestoreBtn = card.querySelectorAll('button[data-retained-restore]')[0];
  await singleRestoreBtn.onclick();
  assert.ok(apiCalls.some((c) => c.url === '/admin/api/retained-records/ret_1/restore' && c.method === 'POST'));

  const singleDelBtn = card.querySelectorAll('button[data-retained-del]')[0];
  await singleDelBtn.onclick();
  assert.ok(apiCalls.some((c) => c.url === '/admin/api/retained-records/ret_1' && c.method === 'DELETE'));

  const clearBtn = byId.get('retained-clear-all');
  await clearBtn.onclick();
  assert.ok(apiCalls.some((c) => c.url === '/admin/api/retained-records' && c.method === 'DELETE'));
});

test('3A feedback identity displays custom displayName without forced @ and ★ core_user badge across settings, overview, and admin topbar while staying invisible to non-admins', async () => {
  const feedbackSlice = extractSlice('  // --- Admin Official Feedback Center Card ---', '  const coverRetryDelays');
  const helperSlice = extractSlice('  // --- Feedback Identity Badges & Telemetry Helpers ---', '  // --- Bangumi Match Modal ---');
  const shellSlice = extractSlice('  function renderShell(activeNav, innerHTML, searchVal = \'\') {', '  const mergedWorks =');
  const overviewSlice = extractSlice('  async function renderAdminOverview(body) {', '  let sourcesRenderSeq = 0;');

  const maintainerStatus = {
    bound: true,
    online: true,
    displayName: '核心测试官',
    nickname: '核心测试官',
    githubLogin: '',
    codeTail: '9Z8Y',
    tier: 'regular',
    tierLabel: '正式用户',
    canSubmitNow: true,
    portalUrl: 'https://malpha.cc/feedback',
    badges: [
      { code: 'core_user', label: '核心用户', icon: 'star', tier: 3, isFeatured: true },
    ],
    telemetry: {
      autoUploadDefault: true,
      serverAllowed: true,
      localPreference: '',
      effectiveEnabled: true,
    },
  };

  function make3AHarness({ isAdmin = true, pathname = '/admin', statusResp = maintainerStatus } = {}) {
    const dom = createInteractiveContainer();
    const overviewBody = createInteractiveContainer();
    const apiCalls = [];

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
      location: { pathname, search: '?tab=overview', hash: '', origin: 'http://localhost' },
      document: {
        getElementById: (id) => (id === 'app' ? dom.root : (dom.byId.get(id) || overviewBody.byId.get(id) || null)),
      },
      routeSeq: 1,
      state: {
        routeSeq: 1,
        theme: 'dark',
        themeMode: 'dark',
        auth: {
          claimed: true,
          authenticated: true,
          userId: isAdmin ? 'u-admin' : 'u-user',
          username: isAdmin ? 'owner' : 'reader',
          role: isAdmin ? 'admin' : 'user',
          isAdmin,
        },
        feedbackStatus: null,
        feedbackStatusUserId: '',
      },
      isAdminUser: () => Boolean(ctx.state.auth && ctx.state.auth.isAdmin),
      isAndroidClient: () => false,
      isAndroidLocalClient: () => false,
      brandIconURL: () => '/ui/mangaalpha-icon.png',
      themeButtonTitle: () => '切换主题',
      themeButtonLabel: () => '深色',
      nextThemeMode: () => 'light',
      setThemeMode() {},
      bumpCoverVersion() {},
      resetDisplayPrefs() {},
      navigate() {},
      toast() {},
      esc: (v) => String(v == null ? '' : v)
        .replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;').replace(/"/g, '&quot;'),
      fmtBytes: (n) => `${Number(n || 0)} B`,
      fmtTime: (t) => String(t || '-'),
      api: async (url, opts = {}) => {
        apiCalls.push({ url, method: (opts.method || 'GET').toUpperCase(), body: opts.body });
        if (url === '/admin/api/status') {
          return {
            libraries: 2,
            series: 10,
            books: 50,
            comicBytes: 1024,
            bgmMatched: 8,
            configured115: false,
            webdavAccounts: 0,
            version: 'v0.0.0-test',
            dataDir: '/data',
          };
        }
        if (url === '/admin/api/feedback/status') return statusResp;
        return {};
      },
    });
    vm.runInContext([feedbackSlice, helperSlice, shellSlice, overviewSlice].join('\n'), ctx);
    return { ctx, dom, overviewBody, apiCalls };
  }

  // 1. Admin settings card + admin topbar + admin overview card all show displayName (no @) & ★ 核心用户
  const hAdmin = make3AHarness({ isAdmin: true, pathname: '/admin' });

  // Place 1: Settings feedback card
  const settingsHTML = hAdmin.ctx.renderAdminFeedbackCardHTML(maintainerStatus);
  assert.match(settingsHTML, /<span class="fb-handle">核心测试官<\/span>/);
  assert.equal(settingsHTML.includes('@核心测试官'), false, 'displayName must not get a forced @ prefix');
  assert.match(settingsHTML, /class="fb-badge fb-badge-core-user"/);
  assert.match(settingsHTML, /<span class="fb-badge-mark">★<\/span><span>核心用户<\/span>/);

  // Place 3: Admin Console topbar (rendered in renderShell('admin', ...)) + Place 2: Admin Overview card
  hAdmin.ctx.renderShell('admin', '<div id="admin-tab-body"></div>');
  assert.ok(hAdmin.dom.byId.get('admin-feedback-topbar-slot'), 'admin shell must mount topbar feedback identity slot');
  await hAdmin.ctx.renderAdminOverview(hAdmin.overviewBody.root);
  await new Promise((r) => setTimeout(r, 15));

  const overviewIdentity = hAdmin.overviewBody.byId.get('admin-overview-feedback-identity');
  assert.ok(overviewIdentity, 'overview card must render #admin-overview-feedback-identity');
  assert.equal(overviewIdentity.hidden, false);
  assert.match(overviewIdentity.innerHTML, /核心测试官/);
  assert.equal(overviewIdentity.innerHTML.includes('@核心测试官'), false);
  assert.match(overviewIdentity.innerHTML, /fb-badge-core-user/);
  assert.match(overviewIdentity.innerHTML, /每日自动回传已开启/);

  const topbarSlot = hAdmin.dom.byId.get('admin-feedback-topbar-slot');
  assert.match(topbarSlot.innerHTML, /id="admin-feedback-topbar-badge"/);
  assert.match(topbarSlot.innerHTML, /href="\/admin\?tab=settings#diagnostics"/);
  assert.match(topbarSlot.innerHTML, /核心测试官/);
  assert.match(topbarSlot.innerHTML, /fb-badge-core-user/);

  // 2. Non-admin route (home / account) must NOT render topbar badge slot even for admin
  hAdmin.ctx.renderShell('home', '<div>shelf</div>');
  assert.equal(hAdmin.ctx.document.getElementById('admin-feedback-topbar-slot'), null, 'non-admin bookshelf topbar must not render feedback identity slot');
  assert.equal(hAdmin.ctx.document.getElementById('admin-feedback-topbar-badge'), null, 'non-admin bookshelf topbar must not render feedback identity badge');

  // 3. Non-admin user must NEVER render topbar badge or fetch /admin/api/feedback/status
  const hUser = make3AHarness({ isAdmin: false, pathname: '/account' });
  hUser.ctx.state.feedbackStatus = maintainerStatus;
  hUser.ctx.renderShell('admin', '<div>blocked</div>');
  assert.equal(hUser.ctx.document.getElementById('admin-feedback-topbar-slot'), null, 'non-admin must never render feedback topbar slot');
  assert.equal(hUser.ctx.document.getElementById('admin-feedback-topbar-badge'), null, 'non-admin must never render feedback topbar badge');
  await hUser.ctx.refreshAdminFeedbackIdentity();
  await hUser.ctx.hydrateAdminOverviewFeedbackCard(hUser.overviewBody.root, 1, 'u-user');
  assert.equal(
    hUser.apiCalls.some((c) => c.url.includes('/admin/api/feedback/')),
    false,
    'non-admin must never request /admin/api/feedback/status'
  );
});

test('1A feedback telemetry toggle defaults by code type, calls PUT /admin/api/feedback/telemetry, preserves badge, and opens plaintext preview modal', async () => {
  const feedbackSlice = extractSlice('  // --- Admin Official Feedback Center Card ---', '  const coverRetryDelays');
  const helperSlice = extractSlice('  // --- Feedback Identity Badges & Telemetry Helpers ---', '  // --- Bangumi Match Modal ---');

  const maintainerStatus = {
    bound: true,
    online: true,
    displayName: '核心测试官',
    nickname: '核心测试官',
    githubLogin: '',
    tier: 'regular',
    canSubmitNow: true,
    portalUrl: 'https://malpha.cc/feedback',
    badges: [{ code: 'core_user', label: '核心用户', icon: 'star', tier: 3, isFeatured: true }],
    telemetry: {
      autoUploadDefault: true,
      serverAllowed: true,
      localPreference: '',
      effectiveEnabled: true,
    },
  };
  const ordinaryStatus = {
    bound: true,
    online: true,
    displayName: '',
    nickname: 'plain_user',
    githubLogin: 'plain_user',
    tier: 'regular',
    canSubmitNow: true,
    portalUrl: 'https://malpha.cc/feedback',
    badges: [],
    telemetry: {
      autoUploadDefault: false,
      serverAllowed: true,
      localPreference: '',
      effectiveEnabled: false,
    },
  };
  const disallowedStatus = {
    ...ordinaryStatus,
    telemetry: {
      autoUploadDefault: false,
      serverAllowed: false,
      localPreference: '',
      effectiveEnabled: false,
    },
  };

  const dom = createInteractiveContainer();
  const apiCalls = [];
  const toasts = [];
  let openedModal = null;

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
    FormData: MockFormData,
    document: { getElementById: (id) => dom.byId.get(id) || null },
    state: {
      auth: { userId: 'u-admin', isAdmin: true },
      feedbackStatus: null,
      feedbackStatusUserId: '',
    },
    isAdminUser: () => true,
    confirmModal: async () => true,
    toast: (msg, kind = 'ok') => toasts.push({ msg, kind }),
    openModal: (opts) => { openedModal = opts; },
    closeModal: () => { openedModal = null; },
    esc: (v) => String(v == null ? '' : v)
      .replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;').replace(/"/g, '&quot;'),
    fmtBytes: (n) => `${Number(n || 0)} B`,
    fmtTime: (t) => String(t || '-'),
    api: async (url, opts = {}) => {
      apiCalls.push({ url, method: (opts.method || 'GET').toUpperCase(), body: opts.body });
      if (url === '/admin/api/feedback/telemetry' && opts.method === 'PUT') {
        const nextEnabled = Boolean(opts.body && opts.body.enabled);
        return {
          ...maintainerStatus,
          telemetry: {
            ...maintainerStatus.telemetry,
            localPreference: nextEnabled ? '1' : '0',
            effectiveEnabled: nextEnabled,
          },
        };
      }
      if (url === '/admin/api/feedback/telemetry/preview') {
        return {
          summary: {
            schemaVersion: 1,
            appVersion: 'v0.0.0-test',
            libraryScale: { librariesCount: 2, seriesBucket: '1-100', booksBucket: '101-1k' },
          },
          summaryBytes: 128,
          diagnosticsText: '# MangaAlpha Diagnostic Report\n## Core Events (0)\n',
          diagnosticsBytes: 52,
          policy: maintainerStatus.telemetry,
        };
      }
      return maintainerStatus;
    },
  });
  vm.runInContext(feedbackSlice + '\n' + helperSlice, ctx);

  // 1. Ordinary code: toggle unchecked by default; disallowed code: hides telemetry box
  const ordHTML = ctx.renderAdminFeedbackCardHTML(ordinaryStatus);
  assert.match(ordHTML, /id="fb-telemetry-toggle"/);
  assert.doesNotMatch(ordHTML, /id="fb-telemetry-toggle"\s+checked/);
  assert.doesNotMatch(ctx.renderAdminFeedbackCardHTML(disallowedStatus), /id="fb-telemetry-box"/);

  // 2. Maintainer code: toggle checked by default
  dom.root.innerHTML = ctx.renderAdminFeedbackCardHTML(maintainerStatus);
  ctx.bindAdminFeedbackCard(dom.root, maintainerStatus, () => true);

  let card = dom.byId.get('admin-feedback-card');
  let toggle = card.querySelector('#fb-telemetry-toggle');
  assert.ok(toggle, 'maintainer code must render #fb-telemetry-toggle');
  assert.equal(toggle.checked, true, 'maintainer code telemetry toggle must default to checked');

  // Uncheck -> calls PUT /admin/api/feedback/telemetry {enabled:false}, keeps displayName & core_user badge & manual submit form
  toggle.checked = false;
  await toggle.onchange();
  const putCall = apiCalls.find((c) => c.url === '/admin/api/feedback/telemetry' && c.method === 'PUT');
  assert.ok(putCall, 'toggling checkbox must call PUT /admin/api/feedback/telemetry');
  assert.deepEqual(JSON.parse(JSON.stringify(putCall.body)), { enabled: false });

  card = dom.byId.get('admin-feedback-card');
  assert.match(card.innerHTML, /核心测试官/);
  assert.match(card.innerHTML, /fb-badge-core-user/);
  assert.ok(card.querySelector('#fb-submit-form'), 'manual feedback form must remain intact after disabling telemetry');
  assert.equal(card.querySelector('#fb-telemetry-toggle').checked, false);

  // 3. Click "预览待上传内容" -> calls GET /admin/api/feedback/telemetry/preview and opens plaintext preview modal
  const previewBtn = card.querySelector('#fb-telemetry-preview-btn');
  assert.ok(previewBtn, 'expected #fb-telemetry-preview-btn');
  await previewBtn.onclick();
  assert.ok(apiCalls.some((c) => c.url === '/admin/api/feedback/telemetry/preview' && c.method === 'GET'));
  assert.ok(openedModal, 'preview button must open modal');
  assert.match(openedModal.title, /遥测内容预览/);
  assert.match(openedModal.bodyHTML, /id="fb-telemetry-preview-summary"/);
  assert.match(openedModal.bodyHTML, /id="fb-telemetry-preview-diag"/);
  assert.match(openedModal.bodyHTML, /101-1k/);
  assert.match(openedModal.bodyHTML, /MangaAlpha Diagnostic Report/);

  // 4. CSS dual-theme core_user tokens present in both dark (:root) and light ([data-theme="light"])
  assert.match(cssSource, /--fb-core-user-bg:/);
  assert.match(cssSource, /\.fb-badge-core-user\s*\{/);
  assert.match(cssSource, /\.fb-telemetry-box\s*\{/);
  assert.match(cssSource, /\.fb-topbar-identity\s*\{/);
});



