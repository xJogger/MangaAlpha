const assert = require('node:assert/strict');
const { readFileSync } = require('node:fs');
const test = require('node:test');
const vm = require('node:vm');
const { readAppJSSource, extractAppJSSlice } = require('./ui-bundle.cjs');

const app = readAppJSSource();

function load(start, end, bindings = {}) {
  const slice = extractAppJSSlice(start, end, app);
  const sandbox = vm.createContext(bindings);
  vm.runInContext(slice, sandbox);
  return sandbox;
}

test('Kobo send is linked from account settings and uses its navigation highlight', async () => {
  const topnav = app.match(/<nav class="topnav">([\s\S]*?)<\/nav>/)[1];
  assert.doesNotMatch(topnav, /href="\/kobo-send"/);
  assert.doesNotMatch(topnav, /<button\b|kobo|发送到\s*Kobo/i);
  const unwrapLabel = (raw) => {
    const t = raw.trim();
    const m = /^\$\{esc\(_t\('([^']+)'\)\)\}$/.exec(t);
    return m ? m[1] : t;
  };
  const topnavLinks = [...topnav.matchAll(/<a\s+href="([^"]+)"[^>]*>([^<]+)<\/a>/g)]
    .map(([, href, label]) => [href, unwrapLabel(label)]);
  assert.deepEqual(topnavLinks, [
    ['/', '书架'],
    ['/libraries', '浏览书库'],
    ['/collections', '收藏夹'],
    ['/readlists', '阅读列表'],
    ['/history', '历史'],
    ['/admin', '管理后台'],
    ['/account', '账号设置'],
  ]);

  const account = app.slice(app.indexOf('  async function renderAccountPage()'));
  const devicesCard = account.match(/<section class="card" id="devices">([\s\S]*?)<\/section>/)[1];
  const sendLink = /<a href="\/kobo-send" data-nav class="btn btn-sm">发送到 Kobo<\/a>/;
  assert.match(devicesCard, /我的设备与连接/);
  assert.match(devicesCard, sendLink);
  assert.match(devicesCard, /<div id="kobo" class="account-kobo">/);
  assert.doesNotMatch(devicesCard, /id="kobo-offline-patch-card"/);
  assert.doesNotMatch(devicesCard, /id="kobo-wizard"/);

  const panel = {};
  let shell;
  const { renderKoboSend } = load('  async function renderKoboSend', '  function koboDeviceFormHTML', {
    routeSeq: 1,
    document: { getElementById: () => panel },
    renderShell: (...args) => { shell = args; },
    koboSendAPI: '/admin/api/kobo-send',
    api: async () => { throw new Error('network unavailable'); },
  });
  await renderKoboSend();
  assert.equal(shell[0], 'account');
  assert.match(shell[1], /<a href="\/account" data-nav class="btn btn-sm">← 返回账号设置<\/a>/);
  assert.match(shell[1], /<a href="\/account#kobo" data-nav class="btn btn-sm">管理 Kobo 设备<\/a>/);
});

test('Kobo upload badges give completion precedence and round in-progress percentages', () => {
  const { koboProgressBadge } = load('  function koboProgressBadge', '  async function renderKoboSend');
  assert.match(koboProgressBadge({ completed: true, progressPercent: 44 }), /已读/);
  assert.match(koboProgressBadge({ progressPercent: 44.7 }), /在读 45%/);
  assert.match(koboProgressBadge({ progressPercent: 0 }), /未读/);
});

test('Kobo device forms preserve the empty default model and send typed preferences', () => {
  const { koboDevicePayload } = load('  function koboDevicePayload', '  async function renderKoboDevices');
  const elements = {
    name: { value: ' Fixture ' }, modelId: { value: '' }, readingDirection: { value: 'RTL' }, spreadMode: { value: 'split' },
    customWidth: { value: '' }, customHeight: { value: '' }, gamma: { value: '1.2' },
    isColor: { checked: false }, cropMargins: { checked: true }, antiRainbow: { checked: false }, unreadOnly: { checked: true },
    descreen: { value: '35' }, ditherMode: { value: 'floyd16' },
  };
  assert.deepEqual(JSON.parse(JSON.stringify(koboDevicePayload(elements))), {
    name: 'Fixture', modelId: '', readingDirection: 'RTL', spreadMode: 'split',
    customWidth: 0, customHeight: 0, gamma: 1.2, isColor: false, cropMargins: true, antiRainbow: false, unreadOnly: true,
    descreen: 35, ditherMode: 'floyd16',
  });
  const defaultsOnly = {
    name: { value: 'Default' }, modelId: { value: '' }, readingDirection: { value: 'RTL' }, spreadMode: { value: 'split' },
    customWidth: { value: '' }, customHeight: { value: '' }, gamma: { value: '1' },
    isColor: { checked: false }, cropMargins: { checked: true }, antiRainbow: { checked: false }, unreadOnly: { checked: false },
  };
  const parsedDefault = JSON.parse(JSON.stringify(koboDevicePayload(defaultsOnly)));
  assert.equal(parsedDefault.descreen, 0);
  assert.equal(parsedDefault.ditherMode, 'none');
});

test('Kobo opt-in restores the checkbox after a failed write and preconverts the current list', async () => {
  const toggle = { checked: true };
  const convert = { hidden: true };
  const calls = [];
  const panel = { querySelector: key => key === '#kobo-list-sync' ? toggle : convert };
  let fail = true;
  const { bindKoboListControls } = load('  function bindKoboListControls', '  function friendlyUALabel', {
    api: async (url, { method, body }) => {
      calls.push({ url, method, body: JSON.parse(JSON.stringify(body)) });
      if (fail) throw new Error('write failed');
      return { queuedCount: 1 };
    },
    toast() {},
  });
  bindKoboListControls(panel, 'readlists', 'fixture', () => true);
  await toggle.onchange();
  assert.equal(toggle.checked, false);
  assert.equal(toggle.disabled, false);
  assert.equal(convert.hidden, true);
  fail = false;
  toggle.checked = true;
  await toggle.onchange();
  assert.equal(convert.hidden, false);
  await convert.onclick();
  assert.deepEqual(calls.at(-1), {
    url: '/admin/api/me/kobo/preconvert', method: 'POST', body: { readListId: 'fixture' },
  });
});

test('new Kobo device form starts collapsed for empty and populated device lists', async () => {
  const css = readFileSync('internal/httpserver/static/ui/app.css', 'utf8');
  assert.match(css, /\.field input:not\(\[type="checkbox"\]\):not\(\[type="radio"\]\):not\(\[type="file"\]\):not\(\[type="range"\]\)/);
  assert.match(css, /\.inline-action-bar input:not\(\[type="checkbox"\]\):not\(\[type="radio"\]\)\s*\{[\s\S]*?height: 34px;/);
  for (const devices of [[], [{ id: 'k1', name: 'Kobo', tokenPreview: 'fixture' }]]) {
    const deviceList = { querySelector: () => null, querySelectorAll: () => [] };
    const expected = {
      '[data-kobo-devices]': deviceList,
      '#kobo-wizard': {},
      '[name="apiEndpoint"]': {},
    };
    const { renderKoboDevices } = load('  function koboDeviceFormHTML(', '  function koboListControls(', {
      koboDeviceAPI: '/admin/api/me/kobo/devices',
      api: async () => ({ devices }),
      esc: (value) => String(value || ''),
    });
    const counts = [];
    await renderKoboDevices({ querySelector: (selector) => expected[selector] }, () => true, (count) => counts.push(count));
    assert.match(deviceList.innerHTML, /<details><summary>新增 Kobo 设备<\/summary><form class="kobo-form"/);
    const addDetailsMatch = deviceList.innerHTML.match(/<details><summary>新增 Kobo 设备<\/summary>([\s\S]*?)<\/details>/);
    assert.ok(addDetailsMatch, 'renderKoboDevices must render collapsed add-device <details>');
    assert.match(addDetailsMatch[1], /id="kobo-offline-patch-card"/);
    assert.match(addDetailsMatch[1], /Kobo 离线检测补丁（可选进阶）/);
    assert.match(addDetailsMatch[1], /https:\/\/malpha\.cc\/manual\/account\/kobo-offline-patch/);
    const outsideAddDetails = deviceList.innerHTML.replace(addDetailsMatch[0], '');
    assert.doesNotMatch(outsideAddDetails, /id="kobo-offline-patch-card"/, '#kobo-offline-patch-card must NOT appear outside add-device <details>');
    assert.doesNotMatch(deviceList.innerHTML, /<details[^>]*\bopen\b/);
    assert.equal(deviceList.innerHTML.includes('尚未配置 Kobo 同步设备'), devices.length === 0);
    assert.deepEqual(counts, [devices.length]);
  }
});

test('R3-6: confirmRemoteTrafficForKoboIfNeeded skips local/SMB, prompts for all remote providers & mixed unions, and persists ack', async () => {
  const koboSlice = extractAppJSSlice('  function koboListControls(', '  function isAndroidClient(', app);
  const addModalsSlice = extractAppJSSlice('  async function openAddSeriesToCollectionModal(', '  async function renderCollections(', app);

  const libsFixture = [
    { id: 'lib-local', name: '本地库', providerType: 'local' },
    { id: 'lib-115', name: '115 网盘', providerType: '115' },
    { id: 'lib-wd', name: 'WebDAV', providerType: 'webdav' },
    { id: 'lib-gd', name: 'Google Drive', providerType: 'gdrive' },
    { id: 'lib-rma', name: '同族远端', providerType: 'remote_ma' },
    { id: 'lib-sw', name: 'Suwayomi', providerType: 'suwayomi' },
    { id: 'lib-union-local', name: '纯本地联合库', providerType: 'union', unionLayers: [{ providerType: 'local' }] },
    { id: 'lib-union-mixed', name: '混合远端联合库', providerType: 'union', unionLayers: [{ providerType: 'local' }, { providerType: '115' }] },
  ];

  const storage = new Map();
  const confirmCalls = [];
  let nextConfirmOk = true;
  let nextRememberChecked = false;
  const apiCalls = [];
  const elements = new Map();

  const ctx = vm.createContext({
    Array, Set, Map, Object, String, Boolean, Promise, encodeURIComponent,
    localStorage: {
      getItem: (k) => (storage.has(k) ? storage.get(k) : null),
      setItem: (k, v) => storage.set(k, String(v)),
      removeItem: (k) => storage.delete(k),
    },
    state: { libraries: libsFixture, routeSeq: 1 },
    esc: (v) => String(v == null ? '' : v),
    toast: () => {},
    closeModal: () => {},
    document: { getElementById: (id) => elements.get(id) || null },
    openModal: ({ onMount }) => {
      const cancelBtn = { onclick: null };
      const quickForm = { onsubmit: null };
      const saveBtn = { disabled: false, onclick: null };
      elements.set('org-col-pick-cancel', cancelBtn);
      elements.set('org-col-quick-create', quickForm);
      elements.set('org-col-pick-save', saveBtn);
      elements.set('org-rl-pick-cancel', cancelBtn);
      elements.set('org-rl-quick-create', quickForm);
      elements.set('org-rl-pick-save', saveBtn);
      const modalBody = {
        querySelectorAll: (sel) => (sel.includes('data-pick-col')
          ? [{ checked: true, getAttribute: () => 'col-kobo' }]
          : [{ checked: true, getAttribute: () => 'rl-kobo' }]),
      };
      onMount(modalBody);
    },
    confirmModal: async (msg, opts) => {
      confirmCalls.push({ msg, opts });
      if (nextConfirmOk && opts && typeof opts.onRemember === 'function') {
        opts.onRemember(nextRememberChecked);
      }
      return nextConfirmOk;
    },
    api: async (url, opts = {}) => {
      apiCalls.push({ url, method: opts.method || 'GET', body: opts.body });
      if (url.startsWith('/api/v1/collections?')) {
        return { content: [{ id: 'col-kobo', name: 'Kobo 收藏夹', koboSync: true, seriesIds: [] }] };
      }
      if (url.startsWith('/api/v1/readlists?')) {
        return { content: [{ id: 'rl-kobo', name: 'Kobo 列表', koboSync: true, bookIds: [] }] };
      }
      return {};
    },
  });

  vm.runInContext(addModalsSlice + '\n' + koboSlice, ctx);

  // 1. Pure local & pure-local union never prompt
  assert.equal(await ctx.confirmRemoteTrafficForKoboIfNeeded({ libraryIds: ['lib-local'] }), true);
  assert.equal(await ctx.confirmRemoteTrafficForKoboIfNeeded({ libraryIds: ['lib-union-local'] }), true);
  assert.equal(confirmCalls.length, 0, 'pure local/SMB libraries must never prompt');

  // 2. Every non-local provider and mixed remote union prompts
  for (const libID of ['lib-115', 'lib-wd', 'lib-gd', 'lib-rma', 'lib-sw', 'lib-union-mixed']) {
    const before = confirmCalls.length;
    nextConfirmOk = true;
    nextRememberChecked = false;
    assert.equal(await ctx.confirmRemoteTrafficForKoboIfNeeded({ libraryIds: [libID] }), true);
    assert.equal(confirmCalls.length, before + 1, `${libID} must trigger remote traffic prompt`);
    assert.equal(confirmCalls.at(-1).opts.checkboxLabel, '以后不再提示');
  }

  // 3. Entry point A (#kobo-list-sync): cancelling aborts PATCH and restores checkbox
  const toggle = { checked: true, disabled: false };
  const convert = { hidden: true };
  const panel = { querySelector: (sel) => (sel === '#kobo-list-sync' ? toggle : convert) };
  ctx.bindKoboListControls(panel, 'collections', 'col-1', () => true, { libraryIds: ['lib-115'] });
  nextConfirmOk = false;
  apiCalls.length = 0;
  await toggle.onchange();
  assert.equal(toggle.checked, false, 'cancelling remote traffic confirm must uncheck #kobo-list-sync');
  assert.equal(apiCalls.length, 0, 'cancelling must not PATCH koboSync');

  // 4. Entry point B (openAddSeriesToCollectionModal / openAddBookToReadListModal):
  //    adding remote series/book into koboSync=true list prompts; cancel blocks PATCH
  nextConfirmOk = false;
  await ctx.openAddSeriesToCollectionModal('ser-1', 'Remote Series', null, { libraryId: 'lib-sw' });
  apiCalls.length = 0;
  await elements.get('org-col-pick-save').onclick();
  assert.equal(apiCalls.length, 0, 'cancelling confirm must abort collection PATCH');

  // 5. Checking "以后不再提示" writes fk115_kobo_remote_traffic_ack=1 and silences future prompts
  nextConfirmOk = true;
  nextRememberChecked = true;
  await ctx.openAddBookToReadListModal('book-1', 'Remote Book', null, { libraryId: 'lib-rma' });
  const beforeAckPrompts = confirmCalls.length;
  await elements.get('org-rl-pick-save').onclick();
  assert.equal(confirmCalls.length, beforeAckPrompts + 1);
  assert.equal(storage.get('fk115_kobo_remote_traffic_ack'), '1');
  assert.equal(apiCalls.some((c) => c.url === '/api/v1/readlists/rl-kobo' && c.method === 'PATCH'), true);

  // Subsequent remote Kobo toggle proceeds silently with 0 prompts
  const afterAckPrompts = confirmCalls.length;
  toggle.checked = true;
  await toggle.onchange();
  assert.equal(confirmCalls.length, afterAckPrompts, 'acked user must not be prompted again');
  assert.equal(apiCalls.some((c) => c.url === '/api/v1/collections/col-1' && c.method === 'PATCH'), true);
});

test('R3-6: non-admin union library with pruned unionLayers=[] prompts via requiresRemoteTrafficPrompt flag', async () => {
  const koboSlice = extractAppJSSlice('  function koboListControls(', '  function isAndroidClient(', app);
  const confirmCalls = [];
  const subAccountLibs = [
    { id: 'lib-u-remote-empty', name: '子账号混合联合库', providerType: 'union', unionLayers: [], requiresRemoteTrafficPrompt: true },
    { id: 'lib-u-remote-omitted', name: '子账号裁剪联合库', providerType: 'union', requiresRemoteTrafficPrompt: true },
    { id: 'lib-u-local-empty', name: '子账号纯本地联合库', providerType: 'union', unionLayers: [], requiresRemoteTrafficPrompt: false },
  ];

  const ctx = vm.createContext({
    Array, Set, Map, Object, String, Boolean, Promise, encodeURIComponent,
    localStorage: { getItem: () => null, setItem: () => {}, removeItem: () => {} },
    state: { libraries: subAccountLibs, routeSeq: 1 },
    esc: (v) => String(v == null ? '' : v),
    toast: () => {},
    confirmModal: async (msg, opts) => {
      confirmCalls.push({ msg, opts });
      return true;
    },
  });

  vm.runInContext(koboSlice, ctx);

  // Non-admin sees unionLayers: [] + requiresRemoteTrafficPrompt: false -> must NOT prompt.
  assert.equal(await ctx.confirmRemoteTrafficForKoboIfNeeded({ libraryIds: ['lib-u-local-empty'] }), true);
  assert.equal(confirmCalls.length, 0, 'pure-local pruned union must not prompt');

  // Non-admin sees unionLayers: [] + requiresRemoteTrafficPrompt: true -> MUST prompt.
  assert.equal(await ctx.confirmRemoteTrafficForKoboIfNeeded({ libraryIds: ['lib-u-remote-empty'] }), true);
  assert.equal(confirmCalls.length, 1, 'mixed remote union with pruned unionLayers=[] must prompt via requiresRemoteTrafficPrompt');
  assert.match(confirmCalls[0].msg, /子账号混合联合库/);

  // Non-admin sees omitted unionLayers + requiresRemoteTrafficPrompt: true -> MUST prompt.
  assert.equal(await ctx.confirmRemoteTrafficForKoboIfNeeded({ libraryIds: ['lib-u-remote-omitted'] }), true);
  assert.equal(confirmCalls.length, 2, 'mixed remote union with omitted unionLayers must prompt via requiresRemoteTrafficPrompt');
  assert.match(confirmCalls[1].msg, /子账号裁剪联合库/);
});
