const test = require('node:test');
const assert = require('node:assert/strict');
const vm = require('node:vm');
const { readAppJSSource } = require('./ui-bundle.cjs');

const source = readAppJSSource();

test('policy options and account preference controls use the settings contract', async () => {
  const options = source.match(/<select id="low-bandwidth-policy"[\s\S]*?<\/select>/)[0];
  assert.deepEqual([...options.matchAll(/<option value="([^"]+)"/g)].map(match => match[1]),
    ['off', 'default_on', 'force_on']);
  const settings = source.slice(source.indexOf('  async function renderAdminSettings('));
  assert.match(settings, /body.innerHTML = `\s*<div class="card" id="admin-low-bandwidth-card">/);
  assert.match(settings, /最大宽度 1280px · JPEG 75% · 保留 \/raw 原图出口/);
  assert.match(source, /isAdmin \? '<a href="\/admin\?tab=settings&section=low-bandwidth" data-nav class="btn btn-sm">全服省流设置 →<\/a>'/);


  const controls = {
    'acc-low-bandwidth': {},
    'acc-low-bandwidth-hint': {},
    'acc-low-bandwidth-reset': {},
    'acc-low-bandwidth-policy': {},
  };
  const state = { auth: { userId: 'reader' }, routeSeq: 1 };
  const calls = [];
  let next = { lowBandwidthPolicy: 'force_on', lowBandwidthMode: false, lowBandwidthEffective: true };
  const context = vm.createContext({
    document: { getElementById: id => controls[id] },
    state, uid: 'reader', routeSeq: 1, seq: 1,
    preferences: { lowBandwidthPolicy: 'default_on', lowBandwidthMode: null, lowBandwidthEffective: true },
    api: async (url, opts) => {
      calls.push([url, opts.method, JSON.parse(JSON.stringify(opts.body))]);
      return { preferences: next };
    },
  });
  const start = source.indexOf('      const bandwidthToggle =');
  const end = source.indexOf('      const nsfwToggle =', start);
  const labelStart = source.indexOf('  function lowBandwidthPolicyLabel(');
  const labelEnd = source.indexOf('  async function renderAccountPage(', labelStart);
  vm.runInContext(source.slice(labelStart, labelEnd) + source.slice(start, end), context);
  const badge = controls['acc-low-bandwidth-policy'];

  const toggle = controls['acc-low-bandwidth'];
  const hint = controls['acc-low-bandwidth-hint'];
  const reset = controls['acc-low-bandwidth-reset'];
  assert.equal(toggle.checked, true);
  assert.equal(toggle.disabled, false);
  assert.equal(reset.hidden, true);
  assert.equal(badge.textContent, '全服策略：默认开启');

  toggle.checked = false;
  await toggle.onchange();
  assert.deepEqual(calls, [['/admin/api/me/preferences', 'PUT', { lowBandwidthMode: false }]]);
  assert.equal(toggle.checked, true);
  assert.equal(toggle.disabled, true);
  assert.equal(hint.hidden, false);
  assert.equal(badge.textContent, '全服策略：强制开启');

  context.preferences = { lowBandwidthPolicy: 'off', lowBandwidthMode: true, lowBandwidthEffective: true };
  vm.runInContext('syncBandwidth()', context);
  assert.equal(reset.hidden, false);
  next = { lowBandwidthPolicy: 'off', lowBandwidthMode: null, lowBandwidthEffective: false };
  await reset.onclick();
  assert.deepEqual(calls[1][2], { clearLowBandwidthMode: true });
  assert.equal(toggle.checked, false);
  assert.equal(badge.textContent, '全服策略：默认关闭');
});

test('cellular download retries once only after user confirmation', async () => {
  const start = source.indexOf('  async function startOfflineDownload(');
  const end = source.indexOf('  function recoverUserContext(', start);
  const error = Object.assign(new Error('当前处于移动蜂窝网络，下载离线数据可能消耗较多流量'), {
    status: 409, code: 'CELLULAR_CONFIRM_REQUIRED',
  });
  assert.match(source, /err\.code = data && \(data\.code \|\| data\.error\)/);
  for (const [confirm, switchUser, attempts] of [[true, false, 2], [false, false, 1], [true, true, 1]]) {
    const requests = [];
    const state = { auth: { userId: 'owner' } };
    const context = {
      state,
      api: async (url, opts) => {
        requests.push([url, JSON.parse(JSON.stringify(opts.body))]);
        if (requests.length === 1) throw error;
      },
      confirmModal: async message => {
        assert.equal(message, error.message);
        if (switchUser) state.auth.userId = 'another';
        return confirm;
      },
    };
    const download = vm.runInNewContext(source.slice(start, end) + '\nstartOfflineDownload', context);
    const url = '/admin/api/bangumi/archive/update';
    assert.equal(await download(url, { force: true }), attempts === 2);
    assert.equal(requests.length, attempts);
    assert.deepEqual(requests[0], [url, { force: true }]);
    if (attempts === 2) assert.deepEqual(requests[1], [url, { force: true, allowCellular: true }]);
  }
});

test('the global settings card jumps once and saves only the low-bandwidth policy', async () => {
  const calls = [];
  const flashes = new Set();
  const scrolls = [];
  const timers = [];
  const card = {
    scrollIntoView: (options) => scrolls.push(options),
    classList: { add: (name) => flashes.add(name), remove: (name) => flashes.delete(name) },
  };
  const save = {};
  const field = { value: 'force_on' };
  const form = { isConnected: true, elements: { low_bandwidth_policy: field }, querySelector: () => save };
  const body = { querySelector: (selector) => selector === '#admin-low-bandwidth-form' ? form : card };
  const context = vm.createContext({
    body, location: { search: '?tab=settings&section=low-bandwidth' }, URLSearchParams,
    window: {}, clearTimeout() {},
    setTimeout: (fn, ms) => { timers.push({ fn, ms }); },
    toast() {},
    api: async (url, opts) => calls.push([url, opts.method, JSON.parse(JSON.stringify(opts.body))]),
  });
  const jumpSource = source.slice(source.indexOf('  const sectionFlashTimers'), source.indexOf('  async function renderAdminJobs'));
  const bindings = source.slice(source.indexOf("    const bandwidthForm = body.querySelector"),
    source.indexOf('    const koboSettingsForm ='));
  vm.runInContext(jumpSource + '\nfunction bind() {\n' + bindings + '\n}\nbind(); bind();', context);
  assert.equal(scrolls.length, 1);
  assert.equal(scrolls[0].behavior, 'smooth');
  assert.equal(flashes.has('section-jump-flash'), true);
  assert.equal(timers[0].ms, 1800);
  timers[0].fn();
  assert.equal(flashes.has('section-jump-flash'), false);
  await form.onsubmit({ preventDefault() {} });
  assert.deepEqual(calls, [['/admin/api/settings', 'PUT', { low_bandwidth_policy: 'force_on' }]]);
  assert.equal(save.disabled, false);
});
