'use strict';

const test = require('node:test');
const assert = require('node:assert/strict');
const {
  bootSpaHarness,
  createSpaHarness,
  DomEvent,
  MockFile,
  MockFormData,
  mockResponse,
  createDeferred,
} = require('./lib/spa-test-harness.cjs');
const {
  createDefaultAdminApi,
  confirmDialog,
} = require('./helpers/ui-admin-test-helpers.cjs');

// ---------------------------------------------------------------------------
// 1. Official Feedback Center (Non-Blocking Paint, Bind/Unbind, Categories, Redaction, Idempotency & Telemetry)
// ---------------------------------------------------------------------------

test('v4.2 #11 & §5.6: Official Feedback Center is non-blocking, mounts above diagnostics, and handles bind/badges/validation/submit/unbind, offline ?refresh=1 retry, and stale routeSeq discard', async (t) => {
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

  // 1. Pending /admin/api/feedback/status MUST NOT block first paint or #sys-settings-form interaction
  const initialFbGate = createDeferred();
  let feedbackState = null;

  const h = createSpaHarness({
    url: '/admin?tab=settings',
    onApi: createDefaultAdminApi({
      settings: { api_rate_per_second: '8', listenPort: '25600', portEditable: 'false', portManagedBy: 'docker' },
      diagnostics: { status: { level: 'concise', eventsCount: 3, totalBytes: 512 }, events: [] },
      feedbackStatus: () => (feedbackState ? feedbackState : initialFbGate.promise),
      custom: (req) => {
        if (req.pathname === '/admin/api/feedback/bind' && req.method === 'POST') {
          feedbackState = onlinePayload;
          return feedbackState;
        }
        if (req.pathname === '/admin/api/feedback/bind' && req.method === 'DELETE') {
          feedbackState = { bound: false, portalUrl: 'https://malpha.cc/feedback' };
          return feedbackState;
        }
        if (req.pathname === '/admin/api/feedback/submit' && req.method === 'POST') {
          return { id: 'fb_new_42', status: 'pending', webDetailUrl: 'https://malpha.cc/feedback#fb_new_42' };
        }
        return undefined;
      },
    }),
  });
  t.after(() => h.dispose());
  await h.settle();

  // Other cards and forms are immediately interactive while feedback status is still pending
  h.assertNodePresent('#admin-low-bandwidth-card');
  h.assertNodePresent('#admin-listen-port-form');
  h.assertNodePresent('#kobo-settings');
  const sysForm = h.assertNodePresent('#sys-settings-form');
  h.assertNodePresent('#admin-diagnostics-card');

  const tabHTML = h.assertNodePresent('#admin-tab-body').innerHTML;
  const fbPos = tabHTML.indexOf('id="admin-feedback-card"');
  const diagPos = tabHTML.indexOf('id="admin-diagnostics-card"');
  assert.ok(fbPos >= 0 && diagPos > fbPos, '#admin-feedback-card must render strictly above #admin-diagnostics-card');

  const card = h.assertNodePresent('#admin-feedback-card');
  assert.match(card.textContent, /正在连接官方反馈中心…/);
  assert.ok(
    h.requests.some((r) => r.pathname === '/admin/api/feedback/status' && r.method === 'GET'),
    'background /admin/api/feedback/status must be fired asynchronously',
  );

  // Submit main settings form while feedback status is STILL pending
  await h.change('#sys-settings-form input[name="volume_index_prefetch_enabled"]', true);
  await h.submit(sysForm);
  assert.ok(
    h.requests.some((r) => r.pathname === '/admin/api/settings' && r.method === 'PUT'),
    '#sys-settings-form submit must succeed while feedback status is pending',
  );

  // Resolve initial feedback status as unbound
  feedbackState = { bound: false, portalUrl: 'https://malpha.cc/feedback' };
  initialFbGate.resolve(feedbackState);
  await h.settle();

  const liveCard = h.assertNodePresent('#admin-feedback-card');
  h.assertNodePresent('#admin-feedback-card a[href="https://malpha.cc/feedback"]');
  assert.match(liveCard.textContent, /前往官网领取反馈码/);

  // Bind feedback code -> clears input immediately, never echoes plaintext code, renders Maintainer badge & recent items
  const secretCode = 'MAFB-TEST-FAKE-CODE-1234';
  const codeInput = h.assertNodePresent('#fb-bind-code');
  await h.input(codeInput, secretCode);
  await h.submit('#fb-bind-form');

  assert.equal(codeInput.value, '', 'bind input must be cleared immediately on submit');
  assert.equal(liveCard.innerHTML.includes(secretCode), false, 'plaintext feedback code must NEVER be echoed in DOM');
  assert.match(liveCard.textContent, /@xJogger/);
  const maintBadge = h.assertNodePresent('#admin-feedback-card .fb-badge-maintainer');
  assert.equal(maintBadge.querySelector('.fb-badge-mark').textContent, 'M');
  assert.match(maintBadge.textContent, /Maintainer/);
  assert.match(liveCard.textContent, /尾号 ····ABCD/);
  assert.match(liveCard.textContent, /累计提交 2/);
  assert.match(liveCard.textContent, /已采纳 1/);
  assert.match(liveCard.textContent, /排队中 1/);
  assert.match(liveCard.textContent, /电纸书封面刷新异常/);
  assert.match(liveCard.textContent, /维护者回复：已在下个版本修复/);
  h.assertNodePresent('#admin-feedback-card a[href="https://malpha.cc/feedback#fb_001"]');
  h.assertNodePresent('#admin-feedback-card a[href="https://github.com/xJogger/MangaAlpha/issues/99"]');

  // Validation 1: short description (< 10 chars) blocked before hitting network
  const submitCountBefore = h.requests.filter((r) => r.pathname === '/admin/api/feedback/submit').length;
  await h.input('#fb-description', '太短了');
  assert.match(h.assertNodePresent('#fb-desc-counter').textContent, /3 \/ 4000/);
  await h.submit('#fb-submit-form');
  assert.equal(h.requests.filter((r) => r.pathname === '/admin/api/feedback/submit').length, submitCountBefore);
  assert.equal(h.assertNodePresent('#fb-desc-warn').hidden, false);

  // Validation 2: description containing MAFB- is intercepted live and on submit
  await h.input('#fb-description', '这里误贴了反馈码 MAFB-XXXX-YYYY-ZZZZ 请拦截');
  const warnBox = h.assertNodePresent('#fb-desc-warn');
  assert.equal(warnBox.hidden, false);
  assert.match(warnBox.textContent, /MAFB-/);
  await h.submit('#fb-submit-form');
  assert.equal(h.requests.filter((r) => r.pathname === '/admin/api/feedback/submit').length, submitCountBefore);

  // Valid submission with category, title, description, includeDiagnostics, and PNG attachment
  await h.change('#fb-category', 'eink');
  await h.input('#fb-title', '翻页闪烁建议');
  await h.input('#fb-description', '在墨水屏连续翻页二十次后出现轻微残影，希望能支持自定义刷新间隔。');
  await h.change('#fb-include-diag', true);
  // Invalid GIF attachment is rejected before adding to selected list; valid PNG succeeds
  const imgInput = h.assertNodePresent('#fb-images-input');
  imgInput.files = [new MockFile(['GIF89a'], 'anim.gif', { type: 'image/gif', size: 512 })];
  imgInput.dispatchEvent(new DomEvent('change', { bubbles: true }));
  await h.settle();
  assert.equal(h.document.querySelectorAll('#fb-images-list .fb-image-chip').length, 0, 'GIF attachment must be rejected');
  assert.ok(h.toastHistory.some((x) => x.kind === 'error' && x.text.includes('PNG / JPEG / WebP')));

  imgInput.files = [new MockFile(['png-bytes'], 'screen.png', { type: 'image/png', size: 1024 })];
  imgInput.dispatchEvent(new DomEvent('change', { bubbles: true }));
  await h.settle();
  assert.equal(h.document.querySelectorAll('#fb-images-list .fb-image-chip').length, 1);
  await h.submit('#fb-submit-form');

  const submitCall = h.requests.find((r) => r.pathname === '/admin/api/feedback/submit' && r.method === 'POST');
  assert.ok(submitCall, 'valid feedback form must POST /admin/api/feedback/submit');
  assert.ok(submitCall.body instanceof MockFormData);
  assert.equal(submitCall.body.get('category'), 'eink');
  assert.equal(submitCall.body.get('title'), '翻页闪烁建议');
  assert.equal(submitCall.body.get('includeDiagnostics'), 'true');
  assert.equal(submitCall.body.getAll('images').length, 1);
  assert.match(liveCard.textContent, /fb_new_42/);
  h.assertNodePresent('#admin-feedback-card a[href="https://malpha.cc/feedback#fb_new_42"]');

  // Unbind via confirm modal returns to unbound state
  await h.click('#fb-unbind-btn');
  await confirmDialog(h);
  assert.ok(h.requests.some((r) => r.pathname === '/admin/api/feedback/bind' && r.method === 'DELETE'));
  assert.match(liveCard.textContent, /未绑定/);

  // 2. Contributor badge + canSubmitNow=false block reason & disabled submit button
  const hContrib = await bootSpaHarness({
    url: '/admin?tab=settings',
    onApi: createDefaultAdminApi({
      feedbackStatus: {
        ...onlinePayload,
        badges: [{ code: 'code_contributor', name: 'Contributor', label: 'Contributor', isFeatured: true }],
        canSubmitNow: false,
        blockReason: '今日提交次数已达上限',
      },
    }),
  });
  t.after(() => hContrib.dispose());

  const contribBadge = hContrib.assertNodePresent('#admin-feedback-card .fb-badge-contributor');
  assert.equal(contribBadge.querySelector('.fb-badge-mark').textContent, 'C');
  assert.match(contribBadge.textContent, /Contributor/);
  assert.match(hContrib.assertNodePresent('#fb-block-reason').textContent, /今日提交次数已达上限/);
  assert.equal(hContrib.assertNodePresent('#fb-submit-btn').disabled, true);

  // 3. Fallback tierLabel when badges array is empty
  const hTier = await bootSpaHarness({
    url: '/admin?tab=settings',
    onApi: createDefaultAdminApi({
      feedbackStatus: {
        ...onlinePayload,
        badges: [],
        tierLabel: '新手观察期',
      },
    }),
  });
  t.after(() => hTier.dispose());
  assert.match(hTier.assertNodePresent('#admin-feedback-card').textContent, /新手观察期/);

  // 4. Offline degraded state does not break diagnostics, and Retry button sends ?refresh=1
  const hOffline = await bootSpaHarness({
    url: '/admin?tab=settings',
    onApi: createDefaultAdminApi({
      feedbackStatus: (req) => {
        if (req.search === '?refresh=1') return onlinePayload;
        return { bound: true, online: false, error: '官方反馈服务暂时不可达', portalUrl: 'https://malpha.cc/feedback' };
      },
    }),
  });
  t.after(() => hOffline.dispose());

  hOffline.assertNodePresent('#admin-diagnostics-card', 'offline feedback must not block diagnostics card');
  const offCard = hOffline.assertNodePresent('#admin-feedback-card');
  assert.match(offCard.textContent, /暂不可达/);
  hOffline.assertNodePresent('#fb-unbind-btn');
  await hOffline.click('#fb-retry-btn');
  assert.ok(
    hOffline.requests.some((r) => r.pathname === '/admin/api/feedback/status' && r.search === '?refresh=1' && r.method === 'GET'),
    'Retry button must request /admin/api/feedback/status?refresh=1 to bypass backend negative cache',
  );
  assert.match(offCard.textContent, /@xJogger/);
  hOffline.assertNodePresent('#fb-submit-form');

  // 5. Route change while feedback status is pending discards late response
  const staleGate = createDeferred();
  const hStale = createSpaHarness({
    url: '/admin?tab=settings',
    onApi: createDefaultAdminApi({
      feedbackStatus: () => staleGate.promise,
    }),
  });
  t.after(() => hStale.dispose());
  await hStale.settle();
  const staleCard = hStale.assertNodePresent('#admin-feedback-card');
  assert.match(staleCard.textContent, /正在连接官方反馈中心…/);
  assert.ok(hStale.requests.some((r) => r.pathname === '/admin/api/feedback/status'), 'feedback status must be in-flight before nav');

  await hStale.navigateTo('/libraries');
  staleGate.resolve(onlinePayload);
  await hStale.settle();
  assert.equal(staleCard.textContent.includes('@xJogger'), false, 'late response must not mutate detached card');
  hStale.assertNodeAbsent('#admin-feedback-card', 'navigated page must stay clean');

  // 6. Rejected status fetch degrades to retryable error card and recovers via ?refresh=1
  const hRej = await bootSpaHarness({
    url: '/admin?tab=settings',
    onApi: createDefaultAdminApi({
      feedbackStatus: (req) => {
        if (req.search === '?refresh=1') return { bound: false, portalUrl: 'https://malpha.cc/feedback' };
        return mockResponse(502, { message: 'feedback backend unreachable' });
      },
    }),
  });
  t.after(() => hRej.dispose());

  const rejCard = hRej.assertNodePresent('#admin-feedback-card');
  assert.match(rejCard.textContent, /feedback backend unreachable/);
  await hRej.click('#fb-retry-btn');
  assert.ok(hRej.requests.some((r) => r.pathname === '/admin/api/feedback/status' && r.search === '?refresh=1'));
  assert.match(rejCard.textContent, /前往官网领取反馈码/);
});

test('v4.3 W1-B1 P1-1 runtime: feedback category dropdown omits dead feature option while historical feature item still renders 功能建议 badge', async (t) => {
  const h = await bootSpaHarness({
    url: '/admin?tab=settings',
    onApi: createDefaultAdminApi({
      feedbackStatus: {
        bound: true,
        online: true,
        nickname: 'tester',
        portalUrl: 'https://malpha.cc/feedback',
        recent: [
          { id: 'fb_hist_1', category: 'feature', title: '历史建议', status: 'adopted', statusLabel: '已采纳' },
        ],
      },
    }),
  });
  t.after(() => h.dispose());

  const selectEl = h.assertNodePresent('#fb-category');
  const optionValues = selectEl.options.map((opt) => opt.value);
  assert.deepEqual(optionValues, ['bug', 'eink', 'metadata', 'perf', 'other'], 'select must expose exactly the 5 active categories without feature');
  assert.equal(optionValues.includes('feature'), false, 'dead feature option must be absent');

  const card = h.assertNodePresent('#admin-feedback-card');
  const histBadge = card.querySelector('.fb-recent-item .badge');
  assert.ok(histBadge, 'historical recent item must render category badge');
  assert.equal(histBadge.textContent, '功能建议', 'historical category=feature must still render label 功能建议');
  h.assertNodePresent('#admin-feedback-card a[href*="feature_request.yml"]', 'feedback form should hint GitHub feature_request.yml template');
});

test('v4.3 W1-B1 P1-3: feedback form blocks MAFB-, 28-char hyphenless, space/underscore/dot-separated variants in description & title without false positives', async (t) => {
  const h = await bootSpaHarness({
    url: '/admin?tab=settings',
    onApi: createDefaultAdminApi({
      feedbackStatus: {
        bound: true,
        online: true,
        nickname: 'tester',
        canSubmitNow: true,
        portalUrl: 'https://malpha.cc/feedback',
        limits: { maxImages: 3, maxImageBytes: 3145728, minDescChars: 10, maxDescChars: 4000 },
      },
      custom: (req) => {
        if (req.pathname === '/admin/api/feedback/submit') {
          return { id: 'fb_should_not_submit' };
        }
        return undefined;
      },
    }),
  });
  t.after(() => h.dispose());

  const leakDescriptions = [
    '附带反馈码 MAFB-234567-89ABCD-EFGHJK-MNPQRS 请查看',
    '小写前缀 mafb-test-1234 需要拦截',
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

  for (const sample of leakDescriptions) {
    await h.input('#fb-title', '普通标题');
    await h.input('#fb-description', sample);
    assert.equal(h.assertNodePresent('#fb-desc-warn').hidden, false, `expected live leak warning for desc: ${sample}`);
    await h.submit('#fb-submit-form');
    assert.equal(
      h.requests.filter((r) => r.pathname === '/admin/api/feedback/submit').length,
      0,
      `submit must be blocked for desc: ${sample}`,
    );
  }

  const leakTitles = [
    'MAFB-234567-89ABCD-EFGHJK-MNPQRS',
    'MAFB23456789ABCDEFGHJKMNPQRS',
    'MAFB 234567 89ABCD EFGHJK MNPQRS',
    'MAFB_ABCDEF_ABCDEF_ABCDEF_ABCDEF',
    'MAFB.ABCDEF.ABCDEF.ABCDEF.ABCDEF',
  ];
  for (const titleSample of leakTitles) {
    await h.input('#fb-title', titleSample);
    await h.input('#fb-description', '这是一个超过十个字的正常描述内容。');
    assert.equal(h.assertNodePresent('#fb-desc-warn').hidden, false, `expected live leak warning for title: ${titleSample}`);
    await h.submit('#fb-submit-form');
    assert.equal(
      h.requests.filter((r) => r.pathname === '/admin/api/feedback/submit').length,
      0,
      `submit must be blocked for title: ${titleSample}`,
    );
  }

  // Safe inputs must NOT trigger false-positive leak warnings
  const safeCases = [
    '',
    '在墨水屏连续翻页二十次后出现轻微残影，希望能支持自定义刷新间隔。',
    '仅提到 MAFB 缩写但没有反馈码的正常反馈内容。',
    '非法字符 MAFB 123456 ILOUXX EFGHJK MNPQRS 不是 Crockford Base32',
    '非法字符 MAFB_123456_ILOUXX_EFGHJK_MNPQRS 不是 Crockford Base32',
    '正常标识符 module MAFB_HANDLER_123 与 pkg.mafb.service.v1 不应误杀',
  ];
  await h.input('#fb-title', '普通标题');
  for (const safe of safeCases) {
    await h.input('#fb-description', safe);
    assert.equal(h.assertNodePresent('#fb-desc-warn').hidden, true, `unexpected leak warning for safe sample: ${safe}`);
  }
});

test('v4.3 W1-B1 P2-3: feedback submit generates valid idempotencyKey across all crypto fallbacks, reuses on failure retry, and rotates on edits/attachments/success', async (t) => {
  const idKeyRe = /^[0-9a-zA-Z-]{32,36}$/;
  const onlineStatus = {
    bound: true,
    online: true,
    nickname: 'tester',
    canSubmitNow: true,
    portalUrl: 'https://malpha.cc/feedback',
    limits: { maxImages: 3, maxImageBytes: 3145728, minDescChars: 10, maxDescChars: 4000 },
  };

  // 1. Verify key format & uniqueness across Chrome 92+ (randomUUID), Chrome 80+ (getRandomValues), and Math.random fallback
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
    const keys = [];
    const hm = await bootSpaHarness({
      url: '/admin?tab=settings',
      extraGlobals: { crypto: mode.crypto },
      onApi: createDefaultAdminApi({
        feedbackStatus: onlineStatus,
        custom: (req) => {
          if (req.pathname === '/admin/api/feedback/submit' && req.method === 'POST') {
            keys.push(req.body.get('idempotencyKey'));
            return { id: `fb_${keys.length}`, status: 'pending', webDetailUrl: 'https://malpha.cc/feedback#ok' };
          }
          return undefined;
        },
      }),
    });
    t.after(() => hm.dispose());

    await hm.input('#fb-description', '第一条测试草稿内容用于验证幂等键格式。');
    await hm.submit('#fb-submit-form');
    await hm.input('#fb-description', '第二条测试草稿内容用于验证幂等键轮换。');
    await hm.submit('#fb-submit-form');

    assert.equal(keys.length, 2, `${mode.name}: expected 2 submitted keys`);
    assert.match(keys[0], idKeyRe, `${mode.name}: key[0] must be 32..36 ASCII chars`);
    assert.match(keys[1], idKeyRe, `${mode.name}: key[1] must be 32..36 ASCII chars`);
    assert.notEqual(keys[0], keys[1], `${mode.name}: consecutive keys must be distinct`);
  }

  // 2. Integrated form retry / edit / attachment / category / diagnostics / success rotation behavior
  const submitKeys = [];
  let shouldFailSubmit = true;
  const h = await bootSpaHarness({
    url: '/admin?tab=settings',
    onApi: createDefaultAdminApi({
      feedbackStatus: onlineStatus,
      custom: (req) => {
        if (req.pathname === '/admin/api/feedback/submit' && req.method === 'POST') {
          submitKeys.push(req.body.get('idempotencyKey'));
          if (shouldFailSubmit) return mockResponse(504, { message: 'network timeout' });
          return { id: `fb_ok_${submitKeys.length}`, status: 'pending', webDetailUrl: 'https://malpha.cc/feedback#ok' };
        }
        return undefined;
      },
    }),
  });
  t.after(() => h.dispose());

  // Attempt 1 fails -> records k1
  await h.input('#fb-description', '第一次提交时遭遇弱网超时的详细描述内容。');
  await h.submit('#fb-submit-form');
  assert.equal(submitKeys.length, 1);
  const k1 = submitKeys[0];
  assert.match(k1, idKeyRe);

  // Attempt 2 retries unchanged draft -> MUST reuse exact same idempotencyKey
  await h.submit('#fb-submit-form');
  assert.equal(submitKeys.length, 2);
  assert.equal(submitKeys[1], k1, 'retry after failed submission must reuse identical idempotencyKey');

  // Modify description -> MUST rotate to k2
  await h.input('#fb-description', '补充了复现步骤后的第二次草稿描述内容。');
  await h.submit('#fb-submit-form');
  const k2 = submitKeys[2];
  assert.match(k2, idKeyRe);
  assert.notEqual(k2, k1, 'modifying description must rotate idempotencyKey');

  // Retry unchanged modified draft -> MUST reuse k2
  await h.submit('#fb-submit-form');
  assert.equal(submitKeys[3], k2, 'retrying modified draft without edits must reuse k2');

  // Add PNG attachment -> MUST rotate to k3
  const imgInput = h.assertNodePresent('#fb-images-input');
  imgInput.files = [new MockFile(['shot'], 'shot1.png', { type: 'image/png', size: 2048 })];
  imgInput.dispatchEvent(new DomEvent('change', { bubbles: true }));
  await h.settle();
  await h.submit('#fb-submit-form');
  const k3 = submitKeys[4];
  assert.match(k3, idKeyRe);
  assert.notEqual(k3, k2, 'adding screenshot attachment must rotate idempotencyKey');

  // Remove PNG attachment -> MUST rotate to k4
  await h.click('button[data-fb-remove-img="0"]');
  await h.submit('#fb-submit-form');
  const k4 = submitKeys[5];
  assert.match(k4, idKeyRe);
  assert.notEqual(k4, k3, 'removing screenshot attachment must rotate idempotencyKey');

  // Change category -> MUST rotate to k5
  await h.change('#fb-category', 'perf');
  await h.submit('#fb-submit-form');
  const k5 = submitKeys[6];
  assert.notEqual(k5, k4, 'changing category must rotate idempotencyKey');

  // Toggle includeDiagnostics -> MUST rotate to k6
  await h.change('#fb-include-diag', false);
  await h.submit('#fb-submit-form');
  const k6 = submitKeys[7];
  assert.notEqual(k6, k5, 'toggling includeDiagnostics must rotate idempotencyKey');

  // Succeed with k6, then submit a new draft after repaint -> MUST rotate to k7
  shouldFailSubmit = false;
  await h.submit('#fb-submit-form');
  assert.equal(submitKeys[8], k6, 'final retry before success must still reuse k6');

  await h.input('#fb-description', '上一条成功提交后发起的一条全新反馈内容。');
  await h.submit('#fb-submit-form');
  const k7 = submitKeys[9];
  assert.match(k7, idKeyRe);
  assert.notEqual(k7, k6, 'successful submission must rotate idempotencyKey for subsequent drafts');
});

test('feedback identity displays custom displayName without forced @ and ★ core_user badge ONLY in settings feedback card (omitted from overview and topbar)', async (t) => {
  const coreUserStatus = {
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

  // 1. Overview tab & topbar must NOT render feedback identity badges or call /admin/api/feedback/*
  const h = await bootSpaHarness({
    url: '/admin?tab=overview',
    onApi: createDefaultAdminApi({
      feedbackStatus: coreUserStatus,
      custom: (req) => {
        if (req.pathname === '/admin/api/status') {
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
        return undefined;
      },
    }),
  });
  t.after(() => h.dispose());

  h.assertNodeAbsent('#admin-feedback-topbar-slot', 'admin topbar must not render feedback identity slot');
  h.assertNodeAbsent('#admin-feedback-topbar-badge', 'admin topbar must not render feedback identity badge');
  h.assertNodeAbsent('#admin-overview-feedback-identity', 'overview card must not render feedback identity row');
  assert.equal(
    h.requests.some((r) => r.pathname.startsWith('/admin/api/feedback/')),
    false,
    'overview tab must not call /admin/api/feedback/status',
  );

  // 2. Settings tab feedback card shows displayName (without forced @) & ★ 核心用户 badge
  await h.navigateTo('/admin?tab=settings');
  const handleEl = h.assertNodePresent('#admin-feedback-card .fb-handle');
  assert.equal(handleEl.textContent, '核心测试官');
  assert.equal(h.assertNodePresent('#admin-feedback-card').textContent.includes('@核心测试官'), false, 'displayName must not get forced @ prefix');
  const coreBadge = h.assertNodePresent('#admin-feedback-card .fb-badge.fb-badge-core-user');
  assert.equal(coreBadge.querySelector('.fb-badge-mark').textContent, '★');
  assert.match(coreBadge.textContent, /核心用户/);
  h.assertNodeAbsent('#admin-feedback-topbar-slot');
  h.assertNodeAbsent('#admin-feedback-topbar-badge');
});

test('1A feedback telemetry toggle defaults by code type, calls PUT /admin/api/feedback/telemetry, preserves badge, and opens plaintext preview modal', async (t) => {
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

  // 1. Ordinary code: toggle unchecked by default
  const hOrd = await bootSpaHarness({
    url: '/admin?tab=settings',
    onApi: createDefaultAdminApi({ feedbackStatus: ordinaryStatus }),
  });
  t.after(() => hOrd.dispose());
  assert.equal(hOrd.assertNodePresent('#fb-telemetry-toggle').checked, false, 'ordinary code telemetry toggle must default unchecked');

  // 2. Disallowed code: hides telemetry box completely
  const hDis = await bootSpaHarness({
    url: '/admin?tab=settings',
    onApi: createDefaultAdminApi({ feedbackStatus: disallowedStatus }),
  });
  t.after(() => hDis.dispose());
  hDis.assertNodeAbsent('#fb-telemetry-box', 'disallowed code must hide telemetry box');

  // 3. Maintainer code: defaults checked, toggling calls PUT, keeps badge & submit form, preview opens modal
  const hMaint = await bootSpaHarness({
    url: '/admin?tab=settings',
    onApi: createDefaultAdminApi({
      feedbackStatus: maintainerStatus,
      custom: (req) => {
        if (req.pathname === '/admin/api/feedback/telemetry' && req.method === 'PUT') {
          const nextEnabled = Boolean(req.body && req.body.enabled);
          return {
            ...maintainerStatus,
            telemetry: {
              ...maintainerStatus.telemetry,
              localPreference: nextEnabled ? '1' : '0',
              effectiveEnabled: nextEnabled,
            },
          };
        }
        if (req.pathname === '/admin/api/feedback/telemetry/preview' && req.method === 'GET') {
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
        return undefined;
      },
    }),
  });
  t.after(() => hMaint.dispose());

  const toggle = hMaint.assertNodePresent('#fb-telemetry-toggle');
  assert.equal(toggle.checked, true, 'maintainer code telemetry toggle must default checked');

  await hMaint.change(toggle, false);
  const putCall = hMaint.requests.find((r) => r.pathname === '/admin/api/feedback/telemetry' && r.method === 'PUT');
  assert.ok(putCall, 'toggling checkbox must call PUT /admin/api/feedback/telemetry');
  assert.deepEqual(putCall.body, { enabled: false });

  const card = hMaint.assertNodePresent('#admin-feedback-card');
  assert.match(card.textContent, /核心测试官/);
  hMaint.assertNodePresent('#admin-feedback-card .fb-badge-core-user');
  hMaint.assertNodePresent('#fb-submit-form', 'manual feedback form must remain intact after disabling telemetry');
  assert.equal(hMaint.assertNodePresent('#fb-telemetry-toggle').checked, false);

  await hMaint.click('#fb-telemetry-preview-btn');
  assert.ok(hMaint.requests.some((r) => r.pathname === '/admin/api/feedback/telemetry/preview' && r.method === 'GET'));
  const modalBackdrop = hMaint.assertNodePresent('#modal-backdrop');
  assert.match(modalBackdrop.textContent, /遥测内容预览/);
  assert.match(hMaint.assertNodePresent('#fb-telemetry-preview-summary').textContent, /101-1k/);
  assert.match(hMaint.assertNodePresent('#fb-telemetry-preview-diag').textContent, /MangaAlpha Diagnostic Report/);

  await hMaint.click('#fb-telemetry-preview-close');
  hMaint.assertNodeAbsent('#modal-backdrop');
});

// ---------------------------------------------------------------------------
// 2. Admin Multi-User Management Tab (/admin?tab=users)
// ---------------------------------------------------------------------------

test('admin multi-user management supports create, edit, library & mount scope (excluding remote_ma), reset password, disable/enable, kick, and delete', async (t) => {
  const libs = [
    { id: 'lib-local', name: '本地主库', providerType: 'local', enabled: true },
    { id: 'lib-union', name: '联合书库', providerType: 'union', enabled: true },
    { id: 'lib-rma', name: '远端挂载库', providerType: 'remote_ma', enabled: true, remoteAccountName: 'NAS-B' },
  ];
  let users = [
    {
      id: 'u-admin',
      username: 'admin',
      role: 'admin',
      enabled: true,
      allLibraries: true,
      allowNsfw: true,
      showNsfw: true,
      sessionCount: 1,
      apiKeyCount: 2,
      createdAt: '2026-01-01T00:00:00Z',
    },
    {
      id: 'u-alice',
      username: 'alice',
      role: 'user',
      enabled: true,
      allLibraries: false,
      allowedLibraryIds: ['lib-local', 'lib-union'],
      mountableLibraryIds: ['lib-local'],
      allowNsfw: false,
      showNsfw: false,
      sessionCount: 3,
      apiKeyCount: 1,
      createdAt: '2026-02-01T00:00:00Z',
    },
  ];

  const h = await bootSpaHarness({
    url: '/admin?tab=users',
    onApi: createDefaultAdminApi({
      custom: (req) => {
        if (req.pathname === '/admin/api/users' && req.method === 'GET') return users;
        if (req.pathname === '/admin/api/libraries' && req.method === 'GET') return libs;
        if (req.pathname === '/admin/api/users' && req.method === 'POST') {
          const created = {
            id: 'u-bob',
            role: 'user',
            enabled: true,
            sessionCount: 0,
            apiKeyCount: 0,
            createdAt: '2026-12-27T00:00:00Z',
            ...req.body,
          };
          users = [...users, created];
          return created;
        }
        if (req.pathname === '/admin/api/users/u-alice' && req.method === 'PUT') {
          users = users.map((u) => (u.id === 'u-alice' ? { ...u, ...req.body } : u));
          return users.find((u) => u.id === 'u-alice');
        }
        if (req.pathname === '/admin/api/users/u-alice/reset-password' && req.method === 'POST') {
          return { ok: true };
        }
        if (req.pathname === '/admin/api/users/u-alice/kick' && req.method === 'POST') {
          return { kickedSessions: 3 };
        }
        if (req.pathname === '/admin/api/users/u-alice' && req.method === 'DELETE') {
          users = users.filter((u) => u.id !== 'u-alice');
          return { ok: true };
        }
        return undefined;
      },
    }),
  });
  t.after(() => h.dispose());

  const tabBody = h.assertNodePresent('#admin-tab-body');
  assert.match(tabBody.textContent, /alice/);
  assert.match(tabBody.textContent, /可远端挂载 1 库/);

  // 1. Create ordinary user: validates password length/match, toggles custom scope, remote_ma disabled & excluded
  await h.click('#btn-create-user');
  await h.input('#usr-f-name', 'bob');
  await h.input('#usr-f-pw', 'short');
  await h.input('#usr-f-pw2', 'short');
  await h.submit('#usr-form');
  assert.equal(h.requests.filter((r) => r.pathname === '/admin/api/users' && r.method === 'POST').length, 0, 'short password must be rejected');

  await h.input('#usr-f-pw', 'pass12345');
  await h.input('#usr-f-pw2', 'mismatch1');
  await h.submit('#usr-form');
  assert.equal(h.requests.filter((r) => r.pathname === '/admin/api/users' && r.method === 'POST').length, 0, 'mismatched password must be rejected');

  // Switch to custom library scope
  await h.change('input[name="usr-lib-mode"][value="custom"]', true);
  assert.equal(h.assertNodePresent('#usr-lib-picker').style.display, '');
  const rmaCheckbox = h.assertNodePresent('input[data-usr-lib-disabled="remote_ma"]');
  assert.equal(rmaCheckbox.disabled, true, 'remote_ma library must be disabled for ordinary users');
  assert.match(h.assertNodePresent('#usr-lib-picker').textContent, /仅管理员自用，禁止二次分发/);

  // Physical library mount checkbox starts disabled until library is checked; union library has no mount option
  const mountLocal = h.assertNodePresent('input[data-usr-mount-for="lib-local"]');
  assert.equal(mountLocal.disabled, true);
  h.assertNodeAbsent('input[data-usr-mount-for="lib-union"]', 'union library must not have mountable checkbox');

  await h.change('input[name="usr-lib-id"][value="lib-local"]', true);
  assert.equal(mountLocal.disabled, false, 'checking physical library must enable its mount checkbox');
  await h.change(mountLocal, true);
  await h.change('#usr-f-nsfw', true);
  await h.input('#usr-f-pw', 'bob-secret-99 ');
  await h.input('#usr-f-pw2', 'bob-secret-99 ');
  await h.submit('#usr-form');

  const createCall = h.requests.find((r) => r.pathname === '/admin/api/users' && r.method === 'POST');
  assert.ok(createCall, 'expected POST /admin/api/users');
  assert.deepEqual(createCall.body, {
    username: 'bob',
    password: 'bob-secret-99 ',
    allLibraries: false,
    allowedLibraryIds: ['lib-local'],
    mountableLibraryIds: ['lib-local'],
    allowNsfw: true,
  });
  h.assertNodeAbsent('#modal-backdrop');

  // 2. Edit user: unchecking physical library automatically clears & disables its mount checkbox
  await h.click('button[data-usr-edit="u-alice"]');
  const editMountLocal = h.assertNodePresent('input[data-usr-mount-for="lib-local"]');
  assert.equal(editMountLocal.checked, true);
  await h.change('input[name="usr-lib-id"][value="lib-local"]', false);
  assert.equal(editMountLocal.disabled, true);
  assert.equal(editMountLocal.checked, false);
  await h.submit('#usr-form');

  const editCall = h.requests.find((r) => r.pathname === '/admin/api/users/u-alice' && r.method === 'PUT');
  assert.ok(editCall, 'expected PUT /admin/api/users/u-alice');
  assert.deepEqual(editCall.body, {
    username: 'alice',
    allLibraries: false,
    allowedLibraryIds: ['lib-union'],
    mountableLibraryIds: [],
    allowNsfw: false,
  });

  // 3. Reset password (preserves trailing whitespace)
  await h.click('button[data-usr-reset="u-alice"]');
  await h.input('#usr-reset-pw', 'new-pass-88 ');
  await h.input('#usr-reset-pw2', 'new-pass-88 ');
  await h.submit('#usr-reset-form');
  const resetCall = h.requests.find((r) => r.pathname === '/admin/api/users/u-alice/reset-password' && r.method === 'POST');
  assert.ok(resetCall, 'expected POST reset-password');
  assert.deepEqual(resetCall.body, { password: 'new-pass-88 ' });

  // 4. Disable (with confirm modal) then re-enable (direct)
  await h.click('button[data-usr-toggle="u-alice"]');
  await confirmDialog(h);
  const disableCall = h.requests.filter((r) => r.pathname === '/admin/api/users/u-alice' && r.method === 'PUT').at(-1);
  assert.ok(disableCall);
  assert.deepEqual(disableCall.body, { enabled: false });

  await h.click('button[data-usr-toggle="u-alice"]');
  const enableCall = h.requests.filter((r) => r.pathname === '/admin/api/users/u-alice' && r.method === 'PUT').at(-1);
  assert.ok(enableCall);
  assert.deepEqual(enableCall.body, { enabled: true });

  // 5. Kick sessions (with confirm modal)
  await h.click('button[data-usr-kick="u-alice"]');
  await confirmDialog(h);
  assert.ok(h.requests.some((r) => r.pathname === '/admin/api/users/u-alice/kick' && r.method === 'POST'));
  assert.ok(h.toastHistory.some((x) => x.text.includes('已下线 3 个会话')));

  // 6. Delete user (with confirm modal)
  await h.click('button[data-usr-del="u-alice"]');
  await confirmDialog(h);
  assert.ok(h.requests.some((r) => r.pathname === '/admin/api/users/u-alice' && r.method === 'DELETE'));
  h.assertNodeAbsent('button[data-usr-del="u-alice"]');
});

// ---------------------------------------------------------------------------
// 3. AI Agent One-Click Authorization Page (/agent-auth/:requestID)
// ---------------------------------------------------------------------------

test('AI Agent one-click authorization page blocks non-admin and handles admin approve/copy-key, reject, and 404 states', async (t) => {
  // 1. Non-admin is intercepted without calling admin API
  const hUser = await bootSpaHarness({
    url: '/agent-auth/req-nonadmin',
    auth: { isAdmin: false, role: 'user', userId: 'u-sub', username: 'sub' },
  });
  t.after(() => hUser.dispose());

  assert.match(hUser.assertNodePresent('#page-content').textContent, /需要管理员权限/);
  assert.equal(
    hUser.requests.some((r) => r.pathname.startsWith('/admin/api/agent/auth-requests/')),
    false,
    'non-admin must not fetch agent auth request',
  );

  // 2. Admin approves pending request, edits keyName, receives revealed key and copies it
  const hApprove = await bootSpaHarness({
    url: '/agent-auth/req-ok',
    onApi: createDefaultAdminApi({
      custom: (req) => {
        if (req.pathname === '/admin/api/agent/auth-requests/req-ok' && req.method === 'GET') {
          return {
            status: 'pending',
            verificationCode: '7391-ABCD',
            clientName: 'Codex CLI',
            purpose: 'Metadata matching',
            clientIp: '127.0.0.1',
            expiresAt: '2026-12-27T05:00:00Z',
          };
        }
        if (req.pathname === '/admin/api/agent/auth-requests/req-ok/approve' && req.method === 'POST') {
          return { key: 'ma_live_test_secret_key_123456' };
        }
        return undefined;
      },
    }),
  });
  t.after(() => hApprove.dispose());

  const approveContent = hApprove.assertNodePresent('#page-content');
  assert.match(approveContent.textContent, /7391-ABCD/);
  assert.match(approveContent.textContent, /Codex CLI/);
  assert.equal(hApprove.assertNodePresent('#agent-auth-key-name').value, 'AI Agent · Codex CLI');

  await hApprove.input('#agent-auth-key-name', 'My Custom Agent Key');
  await hApprove.click('#agent-auth-approve');

  const approveCall = hApprove.requests.find((r) => r.pathname === '/admin/api/agent/auth-requests/req-ok/approve' && r.method === 'POST');
  assert.ok(approveCall);
  assert.deepEqual(approveCall.body, { keyName: 'My Custom Agent Key' });
  assert.match(hApprove.assertNodePresent('#agent-auth-status-badge').textContent, /已批准（等待 Agent 领取）/);
  assert.match(hApprove.assertNodePresent('#agent-auth-result').textContent, /ma_live_test_secret_key_123456/);

  await hApprove.click('#agent-auth-copy-key');
  assert.deepEqual(hApprove.clipboardWrites, ['ma_live_test_secret_key_123456']);

  // 3. Admin rejects pending request -> refreshes to rejected badge without action buttons
  let reqStatus = 'pending';
  const hReject = await bootSpaHarness({
    url: '/agent-auth/req-rej',
    onApi: createDefaultAdminApi({
      custom: (req) => {
        if (req.pathname === '/admin/api/agent/auth-requests/req-rej' && req.method === 'GET') {
          return {
            status: reqStatus,
            verificationCode: '9988-WXYZ',
            clientName: 'Unknown Bot',
            purpose: 'Test',
            clientIp: '127.0.0.1',
            expiresAt: '2026-12-27T05:00:00Z',
          };
        }
        if (req.pathname === '/admin/api/agent/auth-requests/req-rej/reject' && req.method === 'POST') {
          reqStatus = 'rejected';
          return { ok: true };
        }
        return undefined;
      },
    }),
  });
  t.after(() => hReject.dispose());

  await hReject.click('#agent-auth-reject');
  assert.ok(hReject.requests.some((r) => r.pathname === '/admin/api/agent/auth-requests/req-rej/reject' && r.method === 'POST'));
  assert.match(hReject.assertNodePresent('#agent-auth-status-badge').textContent, /已拒绝/);
  hReject.assertNodeAbsent('#agent-auth-approve');
  hReject.assertNodeAbsent('#agent-auth-reject');

  // 4. Expired / 404 request renders graceful unavailable card
  const hNotFound = await bootSpaHarness({
    url: '/agent-auth/req-expired',
    onApi: createDefaultAdminApi({
      custom: (req) => {
        if (req.pathname === '/admin/api/agent/auth-requests/req-expired') {
          return mockResponse(404, { message: '授权请求已过期' });
        }
        return undefined;
      },
    }),
  });
  t.after(() => hNotFound.dispose());

  assert.match(hNotFound.assertNodePresent('#page-content').textContent, /授权请求不可用/);
  assert.match(hNotFound.assertNodePresent('#page-content').textContent, /授权请求已过期/);
});

// ---------------------------------------------------------------------------
// 4. /account#kobo Official Tutorial Guide Card (No Legacy #kobo-wizard)
// ---------------------------------------------------------------------------

test('v4.2 #7: /account#kobo renders Kobo devices and collapses official offline patch guide inside add-device <details> without legacy #kobo-wizard', async (t) => {
  const h = await bootSpaHarness({
    url: '/account#kobo',
    onApi: (req) => {
      if (req.pathname === '/admin/api/me') {
        return {
          isAdmin: true,
          user: { id: 'u-admin', username: 'admin', allowNsfw: true, showNsfw: true },
          preferences: { lowBandwidthPolicy: 'off', lowBandwidthEffective: false, lowBandwidthMode: null },
          visibleLibraries: [],
          authorizedLibraries: [],
          hiddenLibraryIds: [],
          clients: {},
          currentDevice: null,
        };
      }
      if (req.pathname === '/admin/api/auth/api-keys') return [];
      if (req.pathname === '/admin/api/bangumi/tracker') return null;
      if (req.pathname === '/admin/api/me/devices') return { devices: [] };
      if (req.pathname === '/admin/api/me/kobo/devices') {
        return {
          devices: [{ id: 'k1', name: 'Libra 2', tokenPreview: 'abcd' }],
          models: [],
          koboBaseUrl: 'http://127.0.0.1:25600/kobo',
        };
      }
      return undefined;
    },
  });
  t.after(() => h.dispose());

  h.assertNodeAbsent('#kobo-wizard', 'legacy #kobo-wizard must not exist');
  h.assertNodeAbsent('#kobo-patch-result', 'legacy #kobo-patch-result must not exist');
  assert.equal(
    h.requests.some((r) => r.pathname.includes('/kobopatch')),
    false,
    'must never call removed kobopatch endpoint',
  );

  const koboList = h.assertNodePresent('#kobo [data-kobo-devices]');
  assert.match(koboList.textContent, /Libra 2/);
  assert.match(h.assertNodePresent('#acc-connections-count').textContent, /1 个连接/);

  // #kobo-offline-patch-card must exist ONLY inside the collapsed <details><summary>新增 Kobo 设备</summary>
  const allPatchCards = h.document.querySelectorAll('#kobo-offline-patch-card');
  assert.equal(allPatchCards.length, 1, 'exactly one #kobo-offline-patch-card must exist');
  const patchCard = allPatchCards[0];
  const enclosingDetails = patchCard.closest('details');
  assert.ok(enclosingDetails, '#kobo-offline-patch-card must be enclosed inside <details>');
  assert.equal(enclosingDetails.open, false, 'add-device <details> must default collapsed');
  assert.equal(enclosingDetails.querySelector('summary').textContent, '新增 Kobo 设备');
  assert.match(patchCard.textContent, /Kobo 离线检测补丁（可选进阶）/);
  const guideLink = h.assertNodePresent('#kobo-offline-patch-link');
  assert.equal(guideLink.getAttribute('href'), 'https://malpha.cc/manual/account/kobo-offline-patch');
});
