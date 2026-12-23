const assert = require('node:assert/strict');
const { readFileSync } = require('node:fs');
const test = require('node:test');
const vm = require('node:vm');
const { readAppJSSource } = require('./ui-bundle.cjs');

const app = readAppJSSource();

function load(start, end, bindings = {}) {
  const from = app.indexOf(start);
  const to = app.indexOf(end, from + start.length);
  assert.ok(from >= 0 && to > from);
  const sandbox = vm.createContext(bindings);
  vm.runInContext(app.slice(from, to), sandbox);
  return sandbox;
}

test('Kobo send is linked from account settings and uses its navigation highlight', async () => {
  const topnav = app.match(/<nav class="topnav">([\s\S]*?)<\/nav>/)[1];
  assert.doesNotMatch(topnav, /href="\/kobo-send"/);
  assert.doesNotMatch(topnav, /<button\b|kobo|发送到\s*Kobo/i);
  const topnavLinks = [...topnav.matchAll(/<a\s+href="([^"]+)"[^>]*>([^<]+)<\/a>/g)]
    .map(([, href, label]) => [href, label.trim()]);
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
