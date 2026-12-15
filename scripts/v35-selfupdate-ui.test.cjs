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
