'use strict';

const test = require('node:test');
const assert = require('node:assert/strict');
const {
  DEFAULT_AUTH,
  DomEvent,
  MockHeaders,
  MockBlob,
  createSpaHarness,
  bootSpaHarness,
  mockResponse,
  createDeferred,
} = require('./lib/spa-test-harness.cjs');
const {
  DISPLAY_PREF_KEYS,
  serializePrefValue,
  makeDisplayPrefsEnv,
  makeSeriesDetail,
  makeBookDetail,
  makeHistoryGroup,
  attachGridColumnMock,
  bootWithPrefs,
  createWithPrefs,
  dispatchPageshow,
  dispatchVisibilityChange,
} = require('./helpers/shelf-ui-test-helpers.cjs');

test('renderHome waits for libraries before rendering card sources', async (t) => {
  const libsDeferred = createDeferred();
  const h = createWithPrefs(t, {
    url: '/',
    onApi: (req) => {
      if (req.pathname === '/api/v1/libraries') return libsDeferred.promise;
      if (req.pathname === '/api/v1/series') {
        return { content: [{ id: 's1', libraryId: 'lib1', name: 'Series A' }] };
      }
      if (req.pathname === '/admin/api/bookshelf/continue-reading') return { content: [] };
      return undefined;
    },
  });

  await h.settle();
  // #home-updated has not overwritten skeleton yet because /api/v1/libraries is still pending.
  assert.match(h.assertNodePresent('#home-updated').innerHTML, /poster-card-skeleton/);

  libsDeferred.resolve([{ id: 'lib1', name: '主库', providerType: '115' }]);
  await h.settle();
  assert.equal(h.assertNodePresent('#home-libs').innerHTML, '');
  assert.doesNotMatch(h.assertNodePresent('#page-content').innerHTML, /browse-head|继续上次的阅读进度|正在读取书库|lib-strip|全部书库/);
  assert.match(h.assertNodePresent('#home-updated').innerHTML, /主库 · 115 网盘/);
  assert.match(h.assertNodePresent('#home-added').innerHTML, /主库 · 115 网盘/);
});

test('renderHome skips skeletons and API calls for sections set to 0 and renders fallback card when all three are 0', async (t) => {
  const hPartial = createWithPrefs(t, {
    url: '/',
    prefs: { homeContinueSize: 0, homeUpdatedSize: 0, homeAddedSize: 12 },
    onApi: (req) => {
      if (req.pathname === '/api/v1/libraries') return [{ id: 'lib1', name: '主库', providerType: '115' }];
      if (req.pathname === '/api/v1/series') return { content: [{ id: 's1', libraryId: 'lib1', name: 'Added Only' }] };
      return undefined;
    },
  });
  await hPartial.settle();
  assert.equal(hPartial.assertNodePresent('#home-updated').innerHTML, '');
  assert.doesNotMatch(hPartial.assertNodePresent('#page-content').innerHTML, /poster-card-skeleton|正在读取书库|browse-head/);
  const partialUrls = hPartial.requests.map((r) => r.url);
  assert.equal(partialUrls.some((u) => u.includes('/admin/api/bookshelf/continue-reading')), false);
  assert.equal(partialUrls.some((u) => u.includes('sort=lastModifiedDate,desc')), false);
  assert.deepEqual(
    partialUrls.filter((u) => u.startsWith('/api/v1/series')),
    ['/api/v1/series?sort=createdDate,desc&size=22'],
  );
  assert.equal(hPartial.assertNodePresent('#home-libs').innerHTML, '');
  assert.match(hPartial.assertNodePresent('#home-added').innerHTML, /Added Only/);
  assert.equal(hPartial.assertNodePresent('#home-empty').innerHTML, '');

  const hAllZero = await bootWithPrefs(t, {
    url: '/',
    prefs: { homeContinueSize: 0, homeUpdatedSize: 0, homeAddedSize: 0 },
    onApi: (req) => {
      if (req.pathname === '/api/v1/libraries') return [{ id: 'lib1', name: '主库', providerType: '115' }];
      return undefined;
    },
  });
  assert.equal(hAllZero.assertNodePresent('#home-updated').innerHTML, '');
  assert.deepEqual(
    hAllZero.requests.filter((r) => r.pathname.startsWith('/api/v1/series') || r.pathname.includes('continue-reading')),
    [],
  );
  assert.equal(hAllZero.assertNodePresent('#home-libs').innerHTML, '');
  const emptyHTML = hAllZero.assertNodePresent('#home-empty').innerHTML;
  assert.match(emptyHTML, /首页展示板块已全部关闭/);
  assert.match(emptyHTML, /href="\/libraries"[^>]*>浏览书库<\/a>/);
  assert.match(emptyHTML, /href="\/account"[^>]*>账号设置<\/a>/);

  // Zero-library state keeps recovery card instead of "all sections disabled" card.
  const hNoLibs = await bootWithPrefs(t, {
    url: '/',
    prefs: { homeContinueSize: 0, homeUpdatedSize: 0, homeAddedSize: 0 },
    onApi: (req) => {
      if (req.pathname === '/api/v1/libraries') return [];
      return undefined;
    },
  });
  assert.match(hNoLibs.assertNodePresent('#home-libs').innerHTML, /欢迎来到 MangaAlpha 书架/);
  assert.equal(hNoLibs.assertNodePresent('#home-empty').innerHTML, '');
});

test('SPA cover errors retry via clean fetch URLs without _r and fall back once', async (t) => {
  const h = await bootWithPrefs(t, {
    url: '/libraries/lib1',
    origin: 'https://fixture.example',
    auth: { userId: 'reader', showNsfw: true },
    localStorage: {
      fk115_cover_ver_reader: '17',
      fk115_cover_user_id: 'reader',
      fk115_cover_nsfw_reader: 'true',
    },
    onApi: (req) => {
      if (req.pathname === '/api/v1/libraries') return [{ id: 'lib1', name: '主库', providerType: '115' }];
      if (req.pathname === '/api/v1/series') {
        return { content: [{ id: 'volume', libraryId: 'lib1', name: 'Volume 1' }], totalElements: 1, totalPages: 1 };
      }
      if (req.pathname === '/api/v1/series/volume/thumbnail') {
        return mockResponse(503, null, { 'Retry-After': '1' });
      }
      return undefined;
    },
    clearBootLogs: true,
  });

  const img = h.assertNodePresent('#library-cards .poster-thumb img');
  const frame = img.parentElement;
  const cleanUrl = 'https://fixture.example/api/v1/series/volume/thumbnail?u=reader&v=17&defer=1&placeholder=1';
  assert.equal(img.src, cleanUrl);

  img.dispatchEvent(new DomEvent('error', { bubbles: false }));
  img.dispatchEvent(new DomEvent('error', { bubbles: false }));
  assert.equal(img.classList.contains('cover-warming'), true);
  assert.equal(frame.classList.contains('cover-warming-frame'), true);

  let expectedCount = 0;
  for (const delay of [600, 1000, 1600, 2500, 3500, 5000]) {
    await h.advanceTime(delay - 1);
    assert.equal(
      h.requests.filter((r) => r.pathname === '/api/v1/series/volume/thumbnail').length,
      expectedCount,
      `cover probe must not fire early before ${delay}ms`,
    );
    await h.advanceTime(1);
    expectedCount += 1;
    assert.equal(
      h.requests.filter((r) => r.pathname === '/api/v1/series/volume/thumbnail').length,
      expectedCount,
    );
  }

  const probeCalls = h.requests.filter((r) => r.pathname === '/api/v1/series/volume/thumbnail');
  assert.equal(probeCalls.length, 6);
  for (const call of probeCalls) {
    assert.equal(call.url, cleanUrl, 'fetch must always probe the clean URL without _r=');
    assert.equal(call.credentials, 'same-origin');
    assert.equal(call.url.includes('_r='), false);
  }
  assert.equal(img.src, cleanUrl);
  assert.equal(img.classList.contains('cover-empty'), true);
  assert.equal(img.classList.contains('cover-warming'), false);
  assert.equal(frame.classList.contains('cover-warming-frame'), false);

  // Subsequent error on already-fallback cover must not schedule another retry.
  img.dispatchEvent(new DomEvent('error', { bubbles: false }));
  await h.advanceTime(10000);
  assert.equal(h.requests.filter((r) => r.pathname === '/api/v1/series/volume/thumbnail').length, 6);
});

test('SPA cover retry renders 200 blob via ObjectURL and clears on load, disconnect or source replacement', async (t) => {
  const h = await bootWithPrefs(t, {
    url: '/libraries/lib1',
    origin: 'https://fixture.example',
    auth: { userId: 'reader' },
    onApi: (req) => {
      if (req.pathname === '/api/v1/books/volume/thumbnail') {
        return mockResponse(200, new MockBlob(['fake-image-bytes'], { type: 'image/png' }));
      }
      return undefined;
    },
    clearBootLogs: true,
  });

  const host = h.assertNodePresent('#page-content');
  const mountBookImg = () => {
    const frame = h.document.createElement('div');
    frame.className = 'poster-thumb';
    const img = h.document.createElement('img');
    img.src = h.MA.shelf.coverThumbURL('books', 'volume');
    frame.appendChild(img);
    host.appendChild(frame);
    return { frame, img };
  };

  // 1. 200 blob turns into ObjectURL and is revoked on load.
  const first = mountBookImg();
  first.img.dispatchEvent(new DomEvent('error', { bubbles: false }));
  await h.advanceTime(600);
  assert.match(first.img.src, /^blob:https:\/\/fixture\.example\//);
  const blobUrl = first.img.src;
  first.img.dispatchEvent(new DomEvent('load', { bubbles: false }));
  assert.equal(first.img.classList.contains('cover-warming'), false);
  assert.equal(first.frame.classList.contains('cover-warming-frame'), false);
  assert.ok(h.revokedObjectUrls.includes(blobUrl));

  // 2. Disconnecting or replacing src before timer fires cancels retry without overwriting src.
  for (const mutate of [
    (img) => { img.remove(); },
    (img) => { img.src = 'https://fixture.example/different.png'; },
  ]) {
    const beforeCount = h.requests.filter((r) => r.pathname === '/api/v1/books/volume/thumbnail').length;
    const sample = mountBookImg();
    sample.img.dispatchEvent(new DomEvent('error', { bubbles: false }));
    mutate(sample.img);
    const expectedSrc = sample.img.src;
    await h.advanceTime(600);
    assert.equal(sample.img.src, expectedSrc);
    assert.equal(sample.img.classList.contains('cover-warming'), false);
    assert.equal(
      h.requests.filter((r) => r.pathname === '/api/v1/books/volume/thumbnail').length,
      beforeCount,
      'disconnected or replaced image must not issue thumbnail probe',
    );
  }

  // 3. Cross-origin, non-eligible path, or missing defer=1 are ignored.
  const beforeIgnored = h.requests.length;
  for (const src of [
    'https://other.example/api/v1/books/volume/thumbnail?defer=1',
    'https://fixture.example/api/v1/libraries/lib1/thumbnail?defer=1',
    'https://fixture.example/api/v1/books/volume/thumbnail',
  ]) {
    const ignored = mountBookImg();
    ignored.img.src = src;
    ignored.img.dispatchEvent(new DomEvent('error', { bubbles: false }));
    assert.equal(ignored.img.classList.contains('cover-warming'), false);
  }
  await h.advanceTime(10000);
  assert.equal(h.requests.length, beforeIgnored);
});

test('SPA cover retry ignores malformed URLs and cancels requests scoped to the previous account', async (t) => {
  const h = await bootWithPrefs(t, {
    url: '/libraries/lib1',
    origin: 'https://fixture.example',
    auth: { userId: 'reader' },
    clearBootLogs: true,
  });

  const host = h.assertNodePresent('#page-content');
  const makeImg = (src) => {
    const frame = h.document.createElement('div');
    frame.className = 'poster-thumb';
    const img = h.document.createElement('img');
    img.setAttribute('src', src);
    frame.appendChild(img);
    host.appendChild(frame);
    return img;
  };

  // Malformed URL never throws or schedules retries.
  const invalid = makeImg('http://[');
  assert.doesNotThrow(() => invalid.dispatchEvent(new DomEvent('error', { bubbles: false })));
  await h.advanceTime(5000);
  assert.equal(h.requests.length, 0);

  // Account switch before second error or before timer fires cancels retry cleanly.
  for (const mode of ['second-error', 'timer']) {
    h.MA.state.auth.userId = 'reader';
    const img = makeImg(h.MA.shelf.coverThumbURL('series', 'volume'));
    const origSrc = img.src;
    img.dispatchEvent(new DomEvent('error', { bubbles: false }));
    assert.equal(img.classList.contains('cover-warming'), true);

    h.MA.state.auth.userId = 'another-reader';
    if (mode === 'second-error') {
      img.dispatchEvent(new DomEvent('error', { bubbles: false }));
    } else {
      await h.advanceTime(600);
    }
    assert.equal(img.src, origSrc);
    assert.equal(img.classList.contains('cover-warming'), false);
    assert.equal(h.requests.length, 0);

    // Further error after account switch remains ignored.
    img.dispatchEvent(new DomEvent('error', { bubbles: false }));
    await h.advanceTime(5000);
    assert.equal(h.requests.length, 0);
  }
});

test('single-library merged cards and legacy detail bookmarks request all visible editions', async (t) => {
  const versionRequests = [];
  const h = await bootWithPrefs(t, {
    url: '/libraries/legacy-lib',
    localStorage: { fk115_merge_bangumi: '1' },
    onApi: (req) => {
      if (req.pathname === '/api/v1/libraries') return [{ id: 'legacy-lib', name: 'Library A', providerType: '115' }];
      if (req.pathname === '/admin/api/bookshelf/series') {
        return {
          content: [{ id: 'group/a', libraryId: 'legacy-lib', name: 'Edition A', bgmSubjectId: 42, booksCount: 2 }],
          totalElements: 1,
          totalPages: 1,
        };
      }
      if (req.pathname === '/admin/api/series/group%2Fa/detail') {
        return makeSeriesDetail('group/a', { name: 'Edition A', bgmSubjectId: 42, libraryId: 'legacy-lib' });
      }
      if (req.pathname.startsWith('/admin/api/bookshelf/versions/')) {
        versionRequests.push(req.url);
        return {
          versions: [
            { id: 'group/a', name: 'Edition A', library: 'Library A', provider: '115', booksCount: 2 },
            { id: 'group/b', name: 'Edition B', library: 'Library B', provider: 'local', booksCount: 1 },
          ],
        };
      }
      return undefined;
    },
  });

  const card = h.assertNodePresent('#library-cards a.poster-card[data-series-id="group/a"]');
  assert.equal(card.getAttribute('href'), '/series/group%2Fa?versions=1');
  assert.equal(card.getAttribute('href').includes('library_id'), false);

  // Legacy bookmark URL with ?versions=1&library_id=legacy-lib must query all visible editions without library_id.
  await h.navigateTo('/series/group%2Fa?versions=1&library_id=legacy-lib');
  assert.deepEqual(versionRequests, ['/admin/api/bookshelf/versions/group%2Fa']);
  const versionsBox = h.assertNodePresent('#series-versions');
  assert.match(versionsBox.innerHTML, /href="\/series\/group%2Fb\?versions=1"/);
  assert.doesNotMatch(versionsBox.innerHTML, /library_id/);
});

test('MiB settings use defaults for empty values and preserve explicit zero', async (t) => {
  const h = await bootWithPrefs(t, { url: '/libraries' });
  for (const value of [null, undefined, '', '  ', -1, 'invalid']) {
    assert.equal(h.MA.core.bytesToMiBInput(value, 10240), '10240');
  }
  for (const value of [0, '0', ' 0 ']) {
    assert.equal(h.MA.core.bytesToMiBInput(value, 10240), '0');
  }
  assert.equal(h.MA.core.bytesToMiBInput(1572864, 1), '1.5');
});

test('reader return silently refreshes readlist and history views without resetting scroll', async (t) => {
  const h = await bootWithPrefs(t, {
    url: '/readlists/rl1',
    onApi: (req) => {
      if (req.pathname === '/api/v1/readlists/rl1') return { id: 'rl1', name: '我的阅读列表', ordered: false };
      if (req.pathname === '/api/v1/readlists/rl1/books') {
        return { content: [{ id: 'b1', seriesId: 's1', libraryId: 'lib1', name: 'Vol 1', media: { pagesCount: 20 }, readProgress: { page: 8, completed: false } }] };
      }
      if (req.pathname === '/admin/api/bookshelf/history') {
        return { content: [makeHistoryGroup('s1', 'b1')], totalBooks: 1, totalElements: 1, totalPages: 1 };
      }
      return undefined;
    },
    clearBootLogs: true,
  });

  h.window.scrollX = 4;
  h.window.scrollY = 180;
  await h.window.__mangaalphaOnReaderReturn({ seriesId: 's1' });
  await h.settle();
  assert.ok(h.requests.some((r) => r.pathname === '/api/v1/readlists/rl1'));
  assert.ok(h.requests.some((r) => r.pathname === '/api/v1/readlists/rl1/books'));
  assert.equal(h.window.scrollY, 180);
  assert.equal(h.window.scrollX, 4);

  await h.navigateTo('/history');
  h.clearLogs();
  h.window.scrollX = 0;
  h.window.scrollY = 240;
  await h.window.__mangaalphaOnReaderReturn({ seriesId: 's1' });
  await h.settle();
  assert.ok(h.requests.some((r) => r.pathname === '/admin/api/bookshelf/history'));
  assert.equal(h.window.scrollY, 240);
});

test('normal reader return keeps transient refresh failures non-disruptive', async (t) => {
  const cases = [
    { url: '/series/s1', failPath: '/admin/api/series/s1/detail', marker: '作品 S1' },
    { url: '/books/b1', failPath: '/admin/api/books/b1/detail', marker: 'Vol b1' },
    { url: '/readlists/rl1', failPath: '/api/v1/readlists/rl1', marker: '列表 RL1' },
    { url: '/history', failPath: '/admin/api/bookshelf/history', marker: '系列 s1' },
  ];

  for (const sc of cases) {
    let failNow = false;
    const h = await bootWithPrefs(t, {
      url: sc.url,
      onApi: (req) => {
        if (failNow && req.pathname === sc.failPath) return mockResponse(503, { message: 'service unavailable' });
        if (req.pathname === '/admin/api/series/s1/detail') return makeSeriesDetail('s1', { name: '作品 S1' });
        if (req.pathname === '/admin/api/books/b1/detail') return makeBookDetail('b1', 's1', { name: 'Vol b1' });
        if (req.pathname === '/api/v1/readlists/rl1') return { id: 'rl1', name: '列表 RL1', ordered: false };
        if (req.pathname === '/api/v1/readlists/rl1/books') return { content: [] };
        if (req.pathname === '/admin/api/bookshelf/history') {
          return { content: [makeHistoryGroup('s1', 'b1', { seriesTitle: '系列 s1' })], totalBooks: 1, totalElements: 1, totalPages: 1 };
        }
        return undefined;
      },
      clearBootLogs: true,
    });

    assert.match(h.assertNodePresent('#page-content').textContent, new RegExp(sc.marker), sc.url);
    failNow = true;
    await h.window.__mangaalphaOnReaderReturn({ seriesId: 's1' });
    await h.settle();

    assert.match(h.assertNodePresent('#page-content').textContent, new RegExp(sc.marker), `${sc.url}: existing content must remain intact`);
    h.assertNodeAbsent('#btn-bfcache-retry');
    assert.equal(h.toastHistory.length, 0, `${sc.url}: transient reader return must not show error toasts`);
  }
});

test('bfcache reader return surfaces revoked access across all 7 protected surfaces, scrubs DOM & title, and handles library changes', async (t) => {
  const revokedCases = [
    { url: '/series/s1', revokePath: '/admin/api/series/s1/detail', status: 403, secret: '机密系列S1' },
    { url: '/books/b1', revokePath: '/admin/api/books/b1/detail', status: 404, secret: '机密单卷B1' },
    { url: '/readlists/rl1', revokePath: '/api/v1/readlists/rl1', status: 403, secret: '机密列表RL1' },
    { url: '/history', revokePath: '/admin/api/bookshelf/history', status: 403, secret: '机密历史S1' },
    { url: '/libraries/lib1', revokePath: '/api/v1/libraries', status: 403, secret: '机密书库作品' },
    { url: '/collections/c1', revokePath: '/api/v1/collections/c1/series', status: 404, secret: '机密收藏夹C1' },
    { url: '/', revokePath: '/api/v1/libraries', status: 403, secret: '机密首页作品' },
  ];

  for (const sc of revokedCases) {
    let revoked = false;
    const h = await bootWithPrefs(t, {
      url: sc.url,
      onApi: (req) => {
        if (revoked && req.pathname === sc.revokePath) {
          return mockResponse(sc.status, { error: sc.status === 404 ? 'NOT_FOUND' : 'FORBIDDEN', message: 'access revoked' });
        }
        if (req.pathname === '/api/v1/libraries') return [{ id: 'lib1', name: '主库', providerType: '115' }];
        if (req.pathname === '/api/v1/series') {
          if (revoked) return mockResponse(sc.status, { error: sc.status === 404 ? 'NOT_FOUND' : 'FORBIDDEN', message: 'access revoked' });
          return { content: [{ id: 's1', libraryId: 'lib1', name: sc.secret }], totalElements: 1, totalPages: 1 };
        }
        if (req.pathname === '/admin/api/bookshelf/continue-reading') return { content: [] };
        if (req.pathname === '/admin/api/series/s1/detail') return makeSeriesDetail('s1', { name: sc.secret });
        if (req.pathname === '/admin/api/books/b1/detail') return makeBookDetail('b1', 's1', { name: sc.secret });
        if (req.pathname === '/api/v1/collections/c1') return { id: 'c1', name: sc.secret, ordered: false };
        if (req.pathname === '/api/v1/collections/c1/series') {
          return { content: [{ id: 's1', libraryId: 'lib1', name: sc.secret }] };
        }
        if (req.pathname === '/api/v1/readlists/rl1') return { id: 'rl1', name: sc.secret, ordered: false };
        if (req.pathname === '/api/v1/readlists/rl1/books') return { content: [] };
        if (req.pathname === '/admin/api/bookshelf/history') {
          return { content: [makeHistoryGroup('s1', 'b1', { seriesTitle: sc.secret })], totalBooks: 1, totalElements: 1, totalPages: 1 };
        }
        return undefined;
      },
      clearBootLogs: true,
    });

    assert.match(h.assertNodePresent('#page-content').textContent, new RegExp(sc.secret), sc.url);
    revoked = true;
    dispatchPageshow(h, true);
    await h.settle();

    const appEl = h.assertNodePresent('#app');
    assert.equal(appEl.textContent.includes(sc.secret), false, `${sc.url}: revoked secret must be scrubbed from DOM`);
    assert.equal(h.document.title.includes(sc.secret), false, `${sc.url}: revoked secret must be scrubbed from title`);
    assert.equal(appEl.style.visibility, '', sc.url);
    assert.equal(appEl.hasAttribute('inert'), false, sc.url);
  }

  // Home bfcache return re-renders when visible library set changes.
  let homeLibs = [{ id: 'lib1', name: '主库 1', providerType: '115' }];
  const hHome = await bootWithPrefs(t, {
    url: '/',
    onApi: (req) => {
      if (req.pathname === '/api/v1/libraries') return homeLibs;
      if (req.pathname === '/api/v1/series') {
        const lib = homeLibs[0];
        return { content: [{ id: 's1', libraryId: lib.id, name: `作品-${lib.id}` }], totalElements: 1, totalPages: 1 };
      }
      if (req.pathname === '/admin/api/bookshelf/continue-reading') return { content: [] };
      return undefined;
    },
    clearBootLogs: true,
  });
  assert.match(hHome.assertNodePresent('#home-updated').textContent, /主库 1/);
  homeLibs = [{ id: 'lib2', name: '新书库 2', providerType: '115' }];
  dispatchPageshow(hHome, true);
  await hHome.settle();
  assert.match(hHome.assertNodePresent('#home-updated').textContent, /新书库 2/);

  // Vanished library on /libraries/lib1 clears stale shelf and reroutes without rendering lib1.
  let libList = [{ id: 'lib1', name: '主库 1', providerType: '115' }];
  const hLib = await bootWithPrefs(t, {
    url: '/libraries/lib1',
    onApi: (req) => {
      if (req.pathname === '/api/v1/libraries') return libList;
      if (req.pathname === '/api/v1/series') {
        if (libList.every((l) => l.id !== 'lib1')) return { content: [], totalElements: 0, totalPages: 0 };
        return { content: [{ id: 's1', libraryId: 'lib1', name: '已撤权书库作品' }], totalElements: 1, totalPages: 1 };
      }
      return undefined;
    },
    clearBootLogs: true,
  });
  assert.match(hLib.assertNodePresent('#library-cards').textContent, /已撤权书库作品/);
  libList = [{ id: 'lib2', name: '仅剩书库 2', providerType: '115' }];
  dispatchPageshow(hLib, true);
  await hLib.settle();
  assert.equal(hLib.assertNodePresent('#app').textContent.includes('已撤权书库作品'), false);
});

test('bfcache visibility recheck fails closed on 5xx or network errors across protected surfaces', async (t) => {
  const cases = [
    { url: '/series/s1', failPath: '/admin/api/series/s1/detail', mode: 503, secret: '机密系列' },
    { url: '/books/b1', failPath: '/admin/api/books/b1/detail', mode: 503, secret: '机密单卷' },
    { url: '/readlists/rl1', failPath: '/api/v1/readlists/rl1', mode: 503, secret: '机密列表' },
    { url: '/history', failPath: '/admin/api/bookshelf/history', mode: 'net', secret: '机密历史' },
    { url: '/libraries/lib1', failPath: '/api/v1/libraries', mode: 503, secret: '机密书库' },
    { url: '/collections/c1', failPath: '/api/v1/collections/c1/series', mode: 'net', secret: '机密收藏' },
    { url: '/', failPath: '/api/v1/libraries', mode: 503, secret: '机密首页' },
  ];

  for (const sc of cases) {
    let failing = false;
    let callsAfterFail = 0;
    const h = await bootWithPrefs(t, {
      url: sc.url,
      onApi: (req) => {
        if (failing && req.pathname === sc.failPath) {
          callsAfterFail += 1;
          return sc.mode === 'net'
            ? Promise.reject(new TypeError('network down'))
            : mockResponse(503, { message: 'service unavailable' });
        }
        if (req.pathname === '/api/v1/libraries') return [{ id: 'lib1', name: '主库', providerType: '115' }];
        if (req.pathname === '/api/v1/series') {
          return { content: [{ id: 's1', libraryId: 'lib1', name: sc.secret }], totalElements: 1, totalPages: 1 };
        }
        if (req.pathname === '/admin/api/bookshelf/continue-reading') return { content: [] };
        if (req.pathname === '/admin/api/series/s1/detail') return makeSeriesDetail('s1', { name: sc.secret });
        if (req.pathname === '/admin/api/books/b1/detail') return makeBookDetail('b1', 's1', { name: sc.secret });
        if (req.pathname === '/api/v1/collections/c1') return { id: 'c1', name: sc.secret, ordered: false };
        if (req.pathname === '/api/v1/collections/c1/series') return { content: [{ id: 's1', libraryId: 'lib1', name: sc.secret }] };
        if (req.pathname === '/api/v1/readlists/rl1') return { id: 'rl1', name: sc.secret, ordered: false };
        if (req.pathname === '/api/v1/readlists/rl1/books') return { content: [] };
        if (req.pathname === '/admin/api/bookshelf/history') {
          return { content: [makeHistoryGroup('s1', 'b1', { seriesTitle: sc.secret })], totalBooks: 1, totalElements: 1, totalPages: 1 };
        }
        return undefined;
      },
      clearBootLogs: true,
    });

    h.sessionStorage.setItem('fk115_web_reader_return_v1', JSON.stringify({
      userId: 'u1', seriesId: 's1', syncPending: true, ts: h.nowMs,
    }));
    failing = true;
    dispatchPageshow(h, true);
    await h.settle();

    const appEl = h.assertNodePresent('#app');
    assert.equal(appEl.textContent.includes(sc.secret), false, sc.url);
    assert.match(appEl.innerHTML, /暂时无法验证当前页面的最新内容与访问权限/, sc.url);
    h.assertNodePresent('#btn-bfcache-retry');
    h.assertNodePresent('a[href="/"][data-nav]');
    assert.equal(h.document.title, 'MangaAlpha', `${sc.url}: must scrub revoked title`);
    assert.equal(appEl.style.visibility, '', sc.url);
    assert.equal(appEl.hasAttribute('inert'), false, sc.url);

    // No sync recheck timer may fire over the fail-closed error screen.
    const failCountSnapshot = callsAfterFail;
    await h.advanceTime(1000);
    assert.equal(callsAfterFail, failCountSnapshot, `${sc.url}: no progress recheck may run over fail-closed screen`);

    // Clicking retry re-renders the current URL cleanly once backend recovers.
    failing = false;
    await h.click('#btn-bfcache-retry');
    assert.match(h.assertNodePresent('#page-content').textContent, new RegExp(sc.secret), `${sc.url}: retry recovers page`);
  }
});

test('reader return performs one bounded recheck when progress was still syncing and cancels when route, user or visibility moved on', async (t) => {
  // 1. Performs exactly one recheck at 450ms.
  const h = await bootWithPrefs(t, {
    url: '/history',
    onApi: (req) => {
      if (req.pathname === '/admin/api/bookshelf/history') {
        return { content: [makeHistoryGroup('s1', 'b1')], totalBooks: 1, totalElements: 1, totalPages: 1 };
      }
      return undefined;
    },
    clearBootLogs: true,
  });

  await h.window.__mangaalphaOnReaderReturn({ seriesId: 's1', syncPending: true });
  await h.settle();
  assert.equal(h.requests.filter((r) => r.pathname === '/admin/api/bookshelf/history').length, 1);

  await h.advanceTime(449);
  assert.equal(h.requests.filter((r) => r.pathname === '/admin/api/bookshelf/history').length, 1);
  await h.advanceTime(1);
  assert.equal(h.requests.filter((r) => r.pathname === '/admin/api/bookshelf/history').length, 2);
  await h.advanceTime(3000);
  assert.equal(h.requests.filter((r) => r.pathname === '/admin/api/bookshelf/history').length, 2, 'one-shot only, never a polling loop');

  // 2. Cancels when route moved on before 450ms.
  h.clearLogs();
  await h.window.__mangaalphaOnReaderReturn({ seriesId: 's1', syncPending: true });
  await h.settle();
  assert.equal(h.requests.filter((r) => r.pathname === '/admin/api/bookshelf/history').length, 1);
  await h.navigateTo('/libraries');
  await h.advanceTime(1000);
  assert.equal(h.requests.filter((r) => r.pathname === '/admin/api/bookshelf/history').length, 1);

  // 3. Cancels when tab is hidden before 450ms.
  await h.navigateTo('/history');
  h.clearLogs();
  h.document.visibilityState = 'hidden';
  h.document.hidden = true;
  await h.window.__mangaalphaOnReaderReturn({ seriesId: 's1', syncPending: true });
  await h.settle();
  assert.equal(h.requests.filter((r) => r.pathname === '/admin/api/bookshelf/history').length, 1);
  await h.advanceTime(1000);
  assert.equal(h.requests.filter((r) => r.pathname === '/admin/api/bookshelf/history').length, 1, 'background tabs do not recheck');

  // 4. Cancels when user switches before 450ms.
  h.document.visibilityState = 'visible';
  h.document.hidden = false;
  h.clearLogs();
  await h.window.__mangaalphaOnReaderReturn({ seriesId: 's1', syncPending: true });
  await h.settle();
  assert.equal(h.requests.filter((r) => r.pathname === '/admin/api/bookshelf/history').length, 1);
  h.MA.state.auth.userId = 'u2';
  await h.advanceTime(1000);
  assert.equal(h.requests.filter((r) => r.pathname === '/admin/api/bookshelf/history').length, 1);
});

test('silent history refresh keeps loaded pages, expanded groups and scroll', async (t) => {
  const h = await bootWithPrefs(t, {
    url: '/history',
    onApi: (req) => {
      if (req.pathname === '/admin/api/bookshelf/history') {
        const p = Number(req.searchParams.get('page'));
        const content = p === 0
          ? [makeHistoryGroup('s0', 'b0', {
              groupKey: 'g1',
              dayKey: '2026-12-27',
              others: [
                { id: 'b0_2', seriesId: 's0', libraryId: 'lib1', name: 'Vol 2', media: { pagesCount: 20 }, readProgress: { page: 5, completed: false, readDate: '2026-12-27T02:00:00Z' } },
                { id: 'b0_3', seriesId: 's0', libraryId: 'lib1', name: 'Vol 3', media: { pagesCount: 20 }, readProgress: { page: 20, completed: true, readDate: '2026-12-27T01:00:00Z' } },
              ],
            })]
          : [makeHistoryGroup(`s${p}`, `b${p}`, { dayKey: `2026-12-2${7 - p}` })];
        return { content, totalBooks: 5, totalElements: 5, totalPages: 3 };
      }
      return undefined;
    },
  });

  // Load pages 1 and 2 via real "加载更多历史" button clicks -> 3 pages loaded.
  await h.click('#btn-history-more');
  await h.click('#btn-history-more');
  assert.equal(h.MA.state.historyView.pages, 3);

  // Expand group g1.
  const toggleBefore = h.assertNodePresent('button[data-hist-toggle="2026-12-27::g1"]');
  await h.click(toggleBefore);
  assert.equal(toggleBefore.getAttribute('aria-expanded'), 'true');
  assert.equal(h.assertNodePresent('[data-hist-children="2026-12-27::g1"]').hidden, false);

  h.clearLogs();
  h.window.scrollX = 0;
  h.window.scrollY = 240;
  await h.MA.shelf.renderHistory({ silent: true });
  await h.settle();

  const histReqs = h.requests.filter((r) => r.pathname === '/admin/api/bookshelf/history');
  assert.deepEqual(histReqs.map((r) => Number(r.searchParams.get('page'))), [0, 1, 2]);
  assert.equal(h.MA.state.historyView.pages, 3);
  const toggleAfter = h.assertNodePresent('button[data-hist-toggle="2026-12-27::g1"]');
  assert.equal(toggleAfter.getAttribute('aria-expanded'), 'true');
  assert.match(toggleAfter.textContent, /▾ 收起当天其余 2 卷/);
  assert.equal(h.assertNodePresent('[data-hist-children="2026-12-27::g1"]').hidden, false);
  assert.equal(h.window.scrollY, 240);
  assert.deepEqual(h.scrollCalls.at(-1), { left: 0, top: 240 });
});

test('silent history refresh never truncates more than ten loaded pages', async (t) => {
  const h = await bootWithPrefs(t, {
    url: '/history',
    onApi: (req) => {
      if (req.pathname === '/admin/api/bookshelf/history') {
        const p = Number(req.searchParams.get('page'));
        return {
          content: [makeHistoryGroup(`s${p}`, `b${p}`, { dayKey: `2026-12-${String(27 - p).padStart(2, '0')}` })],
          totalBooks: 12,
          totalElements: 12,
          totalPages: 12,
        };
      }
      return undefined;
    },
  });

  for (let i = 1; i < 12; i += 1) {
    await h.click('#btn-history-more');
  }
  assert.equal(h.MA.state.historyView.pages, 12);

  h.clearLogs();
  await h.MA.shelf.renderHistory({ silent: true });
  await h.settle();

  const pages = h.requests
    .filter((r) => r.pathname === '/admin/api/bookshelf/history')
    .map((r) => Number(r.searchParams.get('page')));
  assert.equal(pages.length, 12, 'all twelve loaded pages must be refreshed');
  assert.equal(pages[11], 11);
  assert.equal(h.MA.state.historyView.pages, 12);
});

test('a stale readlist render cannot overwrite a newer navigation', async (t) => {
  const staleGate = createDeferred();
  const h = createWithPrefs(t, {
    url: '/readlists/rl1',
    onApi: (req) => {
      if (req.pathname === '/api/v1/readlists/rl1') return staleGate.promise;
      if (req.pathname === '/api/v1/readlists/rl1/books') return { content: [] };
      if (req.pathname === '/api/v1/readlists/rl2') return { id: 'rl2', name: 'New List RL2', ordered: false };
      if (req.pathname === '/api/v1/readlists/rl2/books') return { content: [] };
      return undefined;
    },
  });

  await h.flushMicrotasks();
  await h.MA.core.navigate('/readlists/rl2');
  await h.settle();
  assert.match(h.assertNodePresent('#page-content').textContent, /New List RL2/);

  staleGate.resolve({ id: 'rl1', name: 'Stale List RL1', ordered: false });
  await h.settle();
  assert.match(h.assertNodePresent('#page-content').textContent, /New List RL2/);
  assert.equal(h.assertNodePresent('#page-content').textContent.includes('Stale List RL1'), false);
});

test('home bfcache return clears DOM and reroutes when target series access is revoked', async (t) => {
  let s1Revoked = false;
  const h = await bootWithPrefs(t, {
    url: '/',
    onApi: (req) => {
      if (req.pathname === '/api/v1/libraries') return [{ id: 'lib1', name: '主库', providerType: '115' }];
      if (req.pathname === '/api/v1/series') {
        return s1Revoked
          ? { content: [], totalElements: 0, totalPages: 0 }
          : { content: [{ id: 's1', libraryId: 'lib1', name: 'Revoked Home Series' }], totalElements: 1, totalPages: 1 };
      }
      if (req.pathname === '/admin/api/bookshelf/continue-reading') return { content: [] };
      if (req.pathname === '/api/v1/series/s1') {
        return mockResponse(403, { error: 'FORBIDDEN', message: 'revoked' });
      }
      return undefined;
    },
    clearBootLogs: true,
  });

  assert.match(h.assertNodePresent('#home-updated').textContent, /Revoked Home Series/);
  h.sessionStorage.setItem('fk115_web_reader_return_v1', JSON.stringify({
    userId: 'u1', seriesId: 's1', ts: h.nowMs,
  }));
  s1Revoked = true;
  dispatchPageshow(h, true);
  await h.settle();

  assert.equal(h.assertNodePresent('#app').textContent.includes('Revoked Home Series'), false);
});

test('collection bfcache return rerenders when partial library revocation hides rendered cards', async (t) => {
  let visibleSeries = [
    { id: 's1', libraryId: 'lib1', name: 'Still Visible' },
    { id: 's2', libraryId: 'lib2', name: 'Revoked Card' },
  ];
  const h = await bootWithPrefs(t, {
    url: '/collections/c1',
    onApi: (req) => {
      if (req.pathname === '/api/v1/libraries') return [{ id: 'lib1', name: '主库', providerType: '115' }];
      if (req.pathname === '/api/v1/collections/c1') return { id: 'c1', name: '收藏夹 1', ordered: false };
      if (req.pathname === '/api/v1/collections/c1/series') return { content: visibleSeries };
      return undefined;
    },
    clearBootLogs: true,
  });

  assert.equal(h.document.querySelectorAll('[data-series-id]').length, 2);
  h.window.scrollX = 3;
  h.window.scrollY = 40;

  visibleSeries = [{ id: 's1', libraryId: 'lib1', name: 'Still Visible' }];
  dispatchPageshow(h, true);
  await h.settle();

  assert.deepEqual(
    h.document.querySelectorAll('[data-series-id]').map((el) => el.getAttribute('data-series-id')),
    ['s1'],
  );
  assert.equal(h.window.scrollX, 3);
  assert.equal(h.window.scrollY, 40);
});

test('P3A main site merges per-user localStorage pending progress, replays idempotently after grace period, and clears on reset', async (t) => {
  const writerId = '0123456789abcdef0123456789abcdef';
  let progressStatus = 503;

  const h = await bootWithPrefs(t, {
    url: '/',
    auth: { userId: 'u1', showNsfw: false },
    onApi: (req) => {
      if (req.pathname === '/api/v1/libraries') return [{ id: 'lib1', name: 'Lib 1', providerType: '115' }];
      if (req.pathname === '/admin/api/bookshelf/continue-reading') {
        return {
          content: [{
            id: 'b1',
            seriesId: 's1',
            libraryId: 'lib1',
            name: 'Vol 1',
            seriesTitle: 'S1',
            media: { pagesCount: 30 },
            readProgress: { page: 2, completed: false },
          }],
          totalElements: 1,
        };
      }
      if (req.pathname === '/api/v1/series') {
        return {
          content: [{ id: 's1', libraryId: 'lib1', name: 'S1', booksCount: 1, booksUnreadCount: 1, booksReadCount: 0, oneshot: true }],
          totalElements: 1,
          totalPages: 1,
        };
      }
      if (req.pathname === '/admin/api/bookshelf/history') {
        return {
          content: [makeHistoryGroup('s1', 'b1', {
            seriesTitle: 'S1',
            bookName: 'Vol 1',
            pagesCount: 30,
            readProgress: { page: 2, completed: false, readDate: '2026-01-01T00:00:00Z' },
          })],
          totalBooks: 1,
          totalElements: 1,
          totalPages: 1,
        };
      }
      if (req.pathname.endsWith('/read-progress') && req.method === 'PATCH') {
        if (progressStatus === 503) return mockResponse(503, { message: 'busy' });
        if (progressStatus === 404) return mockResponse(404, { message: 'gone' });
        return mockResponse(204, null);
      }
      return undefined;
    },
    clearBootLogs: true,
  });

  // 1. Legacy sessionStorage item migrates into localStorage and preserves JSON writerId format.
  h.sessionStorage.setItem('fk115_reader_progress_writer_v1:u1', JSON.stringify({ id: writerId, sequence: 3 }));
  h.sessionStorage.setItem('fk115_reader_pending_progress_v1:u1:b_legacy', JSON.stringify({
    sequence: 3,
    updatedAt: h.nowMs - 2000,
    payload: { page: 5, completed: false },
  }));
  const mergedLegacy = h.MA.shelf.mergePendingBookProgress({ id: 'b_legacy', seriesId: '', readProgress: { page: 1, completed: false } }, 'u1');
  assert.equal(mergedLegacy.readProgress.page, 5);
  assert.equal(h.sessionStorage.getItem('fk115_reader_pending_progress_v1:u1:b_legacy'), null);
  const migratedJson = JSON.parse(h.localStorage.getItem('fk115_reader_pending_progress_v1:u1'));
  assert.equal(migratedJson.b_legacy.writerId, writerId);
  h.MA.shelf.clearPendingProgressForBook('u1', 'b_legacy');

  // 2. Seed isolated u1 and u2 pending progress records in localStorage.
  h.localStorage.setItem('fk115_reader_pending_progress_v1:u1', JSON.stringify({
    b1: {
      bookId: 'b1',
      seriesId: 's1',
      page: 14,
      totalPages: 30,
      completed: false,
      writerId,
      sequence: 7,
      updatedAt: h.nowMs,
    },
  }));
  h.localStorage.setItem('fk115_reader_pending_progress_v1:u2', JSON.stringify({
    b_other: {
      bookId: 'b_other',
      seriesId: 's_other',
      page: 22,
      totalPages: 25,
      completed: false,
      writerId,
      sequence: 9,
      updatedAt: h.nowMs,
    },
  }));

  // Merging ignores u2 completely.
  const otherBook = h.MA.shelf.mergePendingBookProgress({ id: 'b_other', seriesId: 's_other', readProgress: { page: 1, completed: false } });
  assert.equal(otherBook.readProgress.page, 1);
  assert.equal(Boolean(otherBook._pendingSync), false);

  // Overlays u1 pending progress and renders 待同步 on continue-reading, shelf card & history.
  await h.MA.shelf.renderHome();
  await h.settle();
  const contHtml = h.assertNodePresent('#home-continue').innerHTML;
  assert.match(contHtml, /第 14 \/ 30 页/);
  h.assertNodePresent('[data-pending-sync-book="b1"]');
  h.assertNodePresent('[data-pending-sync-series="s1"]');

  const cardHtml = h.MA.core.seriesCardHTML({ id: 's1', name: 'S1', booksCount: 1, booksUnreadCount: 1, booksReadCount: 0, oneshot: true });
  assert.match(cardHtml, /data-pending-sync-series="s1">待同步/);

  // Multi-book detail startTarget picks updated pending page.
  const mergedDetail = h.MA.shelf.mergePendingSeriesDetailTarget(
    's1',
    [h.MA.shelf.mergePendingBookProgress({ id: 'b1', name: 'Vol 1', media: { pagesCount: 30 }, readProgress: { page: 2, completed: false } })],
    [{ id: 'b1', name: 'Vol 1', media: { pagesCount: 30 }, readProgress: { page: 2, completed: false } }],
    { bookId: 'b1', bookName: 'Vol 1', page: 2, completed: false, inProgress: true },
    0,
    1,
    false,
  );
  assert.equal(mergedDetail.startTarget.page, 14);

  // Grace period defers immediate PATCH when updatedAt is fresh.
  h.clearLogs();
  await h.MA.shelf.replayPendingProgressQueue();
  assert.equal(h.requests.filter((r) => r.method === 'PATCH').length, 0, 'must wait 500ms grace period before replaying fresh pending write');

  // On 503 during replay (triggered after 500ms grace period): retain record & badges.
  progressStatus = 503;
  await h.advanceTime(500);
  const patchReqs = h.requests.filter((r) => r.method === 'PATCH' && r.pathname === '/api/v1/books/b1/read-progress');
  assert.equal(patchReqs.length, 1);
  assert.equal(patchReqs[0].getHeader('X-FK115-User-Id'), 'u1');
  assert.equal(patchReqs[0].getHeader('X-FK115-Progress-Order'), `${writerId}:7`);
  assert.deepEqual(patchReqs[0].body, { page: 14, completed: false });
  assert.ok(h.localStorage.getItem('fk115_reader_pending_progress_v1:u1'));
  h.assertNodePresent('[data-pending-sync-book="b1"]');
  h.assertNodePresent('[data-pending-sync-series="s1"]');

  // Verify history view also merges pending progress before sync completes.
  await h.navigateTo('/history');
  const histHtml = h.assertNodePresent('#page-content').innerHTML;
  assert.match(histHtml, /第 14 \/ 30 页/);
  h.assertNodePresent('[data-pending-sync-book="b1"]');

  // Go back home so both book and series badges exist in DOM, then replay with 204.
  await h.navigateTo('/');
  h.assertNodePresent('[data-pending-sync-book="b1"]');
  h.assertNodePresent('[data-pending-sync-series="s1"]');

  progressStatus = 204;
  await h.MA.shelf.replayPendingProgressQueue({ immediate: true, skipReturnRefresh: true });
  await h.settle();
  assert.equal(h.localStorage.getItem('fk115_reader_pending_progress_v1:u1'), null);
  assert.ok(h.localStorage.getItem('fk115_reader_pending_progress_v1:u2'), 'u2 pending progress must stay untouched');
  h.assertNodeAbsent('[data-pending-sync-book="b1"]');
  h.assertNodeAbsent('[data-pending-sync-series="s1"]');

  // 404 cleanup removes stale pending record.
  h.localStorage.setItem('fk115_reader_pending_progress_v1:u1', JSON.stringify({
    b404: { bookId: 'b404', seriesId: 's404', page: 3, totalPages: 10, completed: false, writerId, sequence: 1, updatedAt: h.nowMs - 2000 },
  }));
  progressStatus = 404;
  await h.MA.shelf.replayPendingProgressQueue({ immediate: true, skipReturnRefresh: true });
  assert.equal(h.localStorage.getItem('fk115_reader_pending_progress_v1:u1'), null, '404 book must clear stale pending record');

  // Manual reset clears series pending records.
  h.localStorage.setItem('fk115_reader_pending_progress_v1:u1', JSON.stringify({
    b_reset: { bookId: 'b_reset', seriesId: 's_reset', page: 9, totalPages: 20, completed: false, writerId, sequence: 2, updatedAt: h.nowMs },
  }));
  h.MA.shelf.clearPendingProgressForSeries('u1', 's_reset', ['b_reset']);
  assert.equal(h.localStorage.getItem('fk115_reader_pending_progress_v1:u1'), null);
});

test('shelf library pill context menu enforces admin-only desktop right-click/Shift+F10, 1A no-delete, touch ignore, and hide redirect', async (t) => {
  // 0. Non-admin user must never open shelf library context menu.
  const nonAdmin = await bootWithPrefs(t, {
    url: '/libraries/LIB000000000L',
    auth: { userId: 'u-regular', role: 'user', isAdmin: false },
    onApi: (req) => {
      if (req.pathname === '/api/v1/libraries') {
        return [{ id: 'LIB000000000L', name: '本地书库', providerType: 'local', enabled: true }];
      }
      return undefined;
    },
  });
  const nonAdminPill = nonAdmin.assertNodePresent('a.lib-pill[data-shelf-lib-id="LIB000000000L"]');
  nonAdminPill.dispatchEvent(new DomEvent('contextmenu', { bubbles: true, cancelable: true, pointerType: 'mouse', clientX: 80, clientY: 80 }));
  await nonAdmin.settle();
  nonAdmin.assertNodeAbsent('#shelf-lib-context-menu');

  // Admin bookshelf session.
  const libs = [
    { id: 'LIB000000000U', name: '联合主库', providerType: 'union', enabled: true },
    { id: 'LIB000000000L', name: '本地书库', providerType: 'local', enabled: true },
  ];
  const h = await bootWithPrefs(t, {
    url: '/libraries/LIB000000000L',
    auth: { userId: 'admin-1', isAdmin: true },
    onApi: (req) => {
      if (req.pathname === '/api/v1/libraries') return libs;
      if (req.pathname === '/admin/api/libraries/LIB000000000U/union-refresh' && req.method === 'POST') return { ok: true };
      if (req.pathname === '/admin/api/libraries/LIB000000000L' && req.method === 'PUT') return { ok: true };
      return undefined;
    },
    clearBootLogs: true,
  });

  const strip = h.assertNodePresent('.lib-strip');
  const allPill = strip.querySelector('a.lib-pill:not([data-shelf-lib-id])');
  assert.ok(allPill, 'expected All Libraries pill');
  const unionPill = h.assertNodePresent('a.lib-pill[data-shelf-lib-id="LIB000000000U"]');
  const localPill = h.assertNodePresent('a.lib-pill[data-shelf-lib-id="LIB000000000L"]');

  // 1. Right-click on "全部书库" pill MUST NOT open menu.
  allPill.dispatchEvent(new DomEvent('contextmenu', { bubbles: true, cancelable: true, clientX: 50, clientY: 50 }));
  await h.settle();
  h.assertNodeAbsent('#shelf-lib-context-menu');

  // 2. Touch long-press MUST NOT open menu.
  localPill.dispatchEvent(new DomEvent('pointerdown', { bubbles: true, pointerType: 'touch' }));
  localPill.dispatchEvent(new DomEvent('contextmenu', { bubbles: true, cancelable: true, pointerType: 'touch', clientX: 50, clientY: 50 }));
  await h.settle();
  h.assertNodeAbsent('#shelf-lib-context-menu');

  // 3. Desktop right-click on union pill opens menu with 7 items (incl. #25 parse-vc), union rebuild label, and ZERO delete item (1A).
  unionPill.dispatchEvent(new DomEvent('pointerdown', { bubbles: true, pointerType: 'mouse' }));
  unionPill.dispatchEvent(new DomEvent('contextmenu', { bubbles: true, cancelable: true, pointerType: 'mouse', clientX: 120, clientY: 120 }));
  await h.settle();
  const unionMenu = h.assertNodePresent('#shelf-lib-context-menu');
  const unionActs = unionMenu.querySelectorAll('button[data-shelf-ctx-act]').map((b) => b.getAttribute('data-shelf-ctx-act'));
  assert.deepEqual(unionActs, ['sweep', 'scan', 'scrape', 'cover', 'parse-vc', 'edit', 'hide']);
  assert.equal(h.assertNodePresent('#shelf-lib-context-menu button[data-shelf-ctx-act="scan"]').textContent, '重建联合书库');
  assert.equal(/删除/.test(unionMenu.innerHTML), false, '1A forbids destructive Delete option in shelf context menu');

  // Click scan on union pill -> POST union-refresh, stays on shelf without redirecting to /admin.
  await h.click('#shelf-lib-context-menu button[data-shelf-ctx-act="scan"]');
  const refreshReq = h.requests.find((r) => r.pathname === '/admin/api/libraries/LIB000000000U/union-refresh');
  assert.ok(refreshReq, 'expected POST /admin/api/libraries/LIB000000000U/union-refresh');
  assert.equal(refreshReq.method, 'POST');
  assert.equal(h.window.location.pathname, '/libraries/LIB000000000L', 'must stay on bookshelf without navigating to /admin');

  // 4. Shift+F10 on active local pill opens menu, hiding active library redirects to /libraries.
  const freshLocalPill = h.assertNodePresent('a.lib-pill[data-shelf-lib-id="LIB000000000L"]');
  freshLocalPill.dispatchEvent(new DomEvent('keydown', { bubbles: true, cancelable: true, key: 'F10', shiftKey: true }));
  await h.settle();
  assert.equal(h.assertNodePresent('#shelf-lib-context-menu button[data-shelf-ctx-act="scan"]').textContent, '扫描书库');

  await h.click('#shelf-lib-context-menu button[data-shelf-ctx-act="hide"]');
  const hideReq = h.requests.find((r) => r.pathname === '/admin/api/libraries/LIB000000000L' && r.method === 'PUT');
  assert.ok(hideReq, 'expected PUT /admin/api/libraries/LIB000000000L');
  assert.deepEqual(hideReq.body, { enabled: false });
  assert.equal(h.window.location.pathname, '/libraries', 'hiding active library must navigate back to All Libraries');
});

test('backdrop dismiss prevents drag-out accidental close and Escape stack unwinds confirmModal -> popover -> openModal', async (t) => {
  const h = await bootWithPrefs(t, {
    url: '/libraries',
    prefs: { shelfExpandAdvanced: true },
    onApi: (req) => {
      if (req.pathname === '/admin/api/bookshelf/tags') {
        return { items: [{ name: '科幻', count: 10 }], totalUnique: 1, truncated: false };
      }
      return undefined;
    },
  });

  // 1. Open modal and verify backdrop dismiss rejects drag-out, reverse-drag, and right-click.
  h.MA.core.openModal({ title: '底层弹窗', bodyHTML: '<input id="modal-inner-input">', anchored: true, stable: true });
  const bd = h.assertNodePresent('#modal-backdrop');
  const innerInput = h.assertNodePresent('#modal-inner-input');

  // Drag from inside input releasing onto backdrop -> MUST NOT dismiss.
  innerInput.dispatchEvent(new DomEvent('pointerdown', { bubbles: true, button: 0 }));
  innerInput.dispatchEvent(new DomEvent('mousedown', { bubbles: true, button: 0 }));
  bd.dispatchEvent(new DomEvent('pointerup', { bubbles: true, button: 0 }));
  bd.dispatchEvent(new DomEvent('mouseup', { bubbles: true, button: 0 }));
  bd.dispatchEvent(new DomEvent('click', { bubbles: true, button: 0 }));
  await h.settle();
  h.assertNodePresent('#modal-backdrop');

  // Press on backdrop, release inside dialog -> MUST NOT dismiss.
  bd.dispatchEvent(new DomEvent('pointerdown', { bubbles: true, button: 0 }));
  innerInput.dispatchEvent(new DomEvent('pointerup', { bubbles: true, button: 0 }));
  bd.dispatchEvent(new DomEvent('click', { bubbles: true, button: 0 }));
  await h.settle();
  h.assertNodePresent('#modal-backdrop');

  // Right-click on backdrop -> MUST NOT dismiss.
  bd.dispatchEvent(new DomEvent('pointerdown', { bubbles: true, button: 2 }));
  bd.dispatchEvent(new DomEvent('pointerup', { bubbles: true, button: 2 }));
  bd.dispatchEvent(new DomEvent('click', { bubbles: true, button: 2 }));
  await h.settle();
  h.assertNodePresent('#modal-backdrop');

  // 2. Escape stack: openModal + real mid-tier shelf popover + confirmModal unwinds strictly top-down.
  await h.click('#f-tag');
  h.assertNodePresent('.tax-picker-popover');

  const confirmPromise = h.MA.core.confirmModal('确认操作？');
  h.assertNodePresent('#confirm-backdrop');

  // 1st Escape closes ONLY confirmModal (real keydown dispatches on activeElement/body so capture runs before bubble on document).
  await h.keydown(h.document.activeElement || h.document.body, 'Escape');
  assert.equal(await confirmPromise, false);
  h.assertNodeAbsent('#confirm-backdrop');
  h.assertNodePresent('.tax-picker-popover');
  h.assertNodePresent('#modal-backdrop');

  // 2nd Escape closes ONLY mid-tier popover.
  await h.keydown(h.document.activeElement || h.document.body, 'Escape');
  h.assertNodeAbsent('.tax-picker-popover');
  h.assertNodePresent('#modal-backdrop');

  // 3rd Escape closes underlying openModal.
  await h.keydown(h.document.activeElement || h.document.body, 'Escape');
  h.assertNodeAbsent('#modal-backdrop');

  // 3. Clean primary click on backdrop DOES dismiss.
  h.MA.core.openModal({ title: '二次弹窗', bodyHTML: '<p>body</p>' });
  h.assertNodePresent('#modal-backdrop');
  await h.backdropClick('#modal-backdrop');
  h.assertNodeAbsent('#modal-backdrop');
});

test('X-FK115-Catalog-Revision header and auth status catalogRevision bump cover version monotonically', async (t) => {
  let seriesRev = '10';
  let authRev = 10;
  const h = await bootWithPrefs(t, {
    url: '/libraries',
    auth: { userId: 'u1', catalogRevision: 10 },
    onApi: (req) => {
      if (req.pathname === '/admin/api/auth/status') {
        return { ...DEFAULT_AUTH, userId: 'u1', catalogRevision: authRev };
      }
      if (req.pathname === '/api/v1/series') {
        return mockResponse(
          200,
          { content: [{ id: 's1', name: 'Work 1' }], totalElements: 1, totalPages: 1 },
          { 'X-FK115-Catalog-Revision': seriesRev },
        );
      }
      return undefined;
    },
    clearBootLogs: true,
  });

  assert.equal(h.MA.state.catalogRev, 10);
  assert.equal(h.localStorage.getItem('fk115_catalog_rev_u1'), '10');
  const initialCoverVer = h.MA.state.coverVer;

  // Same or lower catalog revision header must NOT bump coverVer.
  seriesRev = '10';
  await h.MA.core.api('/api/v1/series');
  assert.equal(h.MA.state.coverVer, initialCoverVer);
  seriesRev = '8';
  await h.MA.core.api('/api/v1/series');
  assert.equal(h.MA.state.coverVer, initialCoverVer);

  // Strictly higher X-FK115-Catalog-Revision bumps coverVer and persists to localStorage.
  seriesRev = '15';
  await h.MA.core.api('/api/v1/series');
  assert.equal(h.MA.state.catalogRev, 15);
  assert.equal(h.localStorage.getItem('fk115_catalog_rev_u1'), '15');
  assert.ok(h.MA.state.coverVer > initialCoverVer);

  // BFCache pageshow observing an even newer catalogRevision bumps coverVer and reroutes.
  const beforeBfcacheVer = h.MA.state.coverVer;
  const beforeBfcacheSeq = h.MA.state.routeSeq;
  authRev = 21;
  dispatchPageshow(h, true);
  await h.settle();
  assert.equal(h.MA.state.catalogRev, 21);
  assert.ok(h.MA.state.coverVer > beforeBfcacheVer);
  assert.ok(h.MA.state.routeSeq > beforeBfcacheSeq);
});
