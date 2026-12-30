'use strict';

const test = require('node:test');
const assert = require('node:assert/strict');
const {
  bootSpaHarness,
  mockResponse,
  DomEvent,
  MockBlob,
} = require('./lib/spa-test-harness.cjs');

const CJK_RE = /[\u4e00-\u9fff]/;

function findRequests(h, method, pathname) {
  const upper = String(method || '').toUpperCase();
  return h.requests.filter((r) => (!upper || r.method === upper) && r.pathname === pathname);
}

function defaultAdminApi(overrides = {}) {
  return (req) => {
    if (typeof overrides.onApi === 'function') {
      const custom = overrides.onApi(req);
      if (custom !== undefined) return custom;
    }
    const p = req.pathname;
    if (p === '/admin/api/settings' && req.method === 'GET') {
      return Object.assign({
        listenPort: '25600',
        portEditable: true,
        low_bandwidth_policy: 'off',
        default_cover_policy: 'metadata_first',
        cover_size_preset: 'hd',
        eink_server_offload_enabled: 'true',
      }, overrides.settings || {});
    }
    if (p === '/admin/api/settings' && req.method === 'PUT') return { ok: true };
    if (p === '/admin/api/cache' && req.method === 'GET') {
      return Object.assign({
        entries: [
          { type: 'range', files: 3, bytes: 2097152 },
          { type: 'page', files: 5, bytes: 3145728 },
        ],
        archiveIndexes: 7,
        derivedThumbnails: { files: 18, bytes: 4194304 },
        seriesThumbnails: { files: 12, bytes: 10485760 },
        bangumiCovers: { files: 9, bytes: 1572864 },
      }, overrides.cache || {});
    }
    if (p.startsWith('/admin/api/cache/') && req.method === 'DELETE') return mockResponse(204, null);
    if (p === '/admin/api/update/status') return { currentVersion: 'v4.12.0', hasUpdate: false };
    if (p === '/admin/api/diagnostics') return { status: {}, events: [] };
    if (p === '/admin/api/archive-passwords') return { groups: [], totalBindings: 0 };
    if (p === '/admin/api/retained-records') return { items: [], total: 0 };
    if (p === '/admin/api/feedback/status') return { bound: false };
    if (p === '/admin/api/server/info') return { features: ['admin_on_demand_pprof'] };
    if (p === '/admin/api/libraries' && req.method === 'GET') {
      return overrides.libraries || [
        { id: 'lib-local', name: '本地主库', providerType: 'local', rootPath: '/comics', enabled: true },
        { id: 'lib-115', name: '115 网盘库', providerType: '115', rootCid: '12345', enabled: true },
        { id: 'lib-remote', name: '远端挂载库', providerType: 'remote_ma', remoteTargetId: 'r1', enabled: true },
      ];
    }
    if (p === '/admin/api/webdav-accounts') return [];
    if (p === '/admin/api/gdrive-accounts') return [];
    if (p === '/admin/api/remote-accounts') return [];
    if (p === '/admin/api/schedules') return { timezone: 'UTC', schedules: {} };
    if (p === '/admin/api/sweep-prefs') return {};
    if (p === '/admin/api/bangumi/status') return { archive: { ready: true } };
    if (p === '/admin/api/bangumi/tracker') return {};
    if (p === '/admin/api/metadata/overview') return { repos: [], sources: [], libraryChains: {}, libraryChainStates: {} };
    if (p === '/admin/api/pipelines') return [];
    if (p === '/admin/api/scans') return [];
    if (p === '/admin/api/bangumi/runs') return [];
    if (p === '/admin/api/metadata/scrape-runs') return [];
    if (p === '/admin/api/cover-jobs' && req.method === 'GET') return [];
    if (p === '/admin/api/maintenance-jobs' && req.method === 'GET') return [];
    if (p === '/admin/api/kobo/queue') return null;
    if (p === '/admin/api/ingest-logs') return [];
    return undefined;
  };
}

function createAndroidBridgeRecorder(overrides = {}) {
  const calls = {
    downloadGet: [],
    downloadPost: [],
    beginBlobDownload: [],
    appendBlobChunk: [],
    finishBlobDownload: [],
    abortBlobDownload: [],
  };
  let tokenSeq = 0;
  const bridge = {
    isApp: () => true,
    downloadGet(pathOrUrl, fallbackFilename) {
      calls.downloadGet.push({ pathOrUrl, fallbackFilename });
      return overrides.downloadGetResult !== undefined ? Boolean(overrides.downloadGetResult) : true;
    },
    downloadPost(path, jsonBody, fallbackFilename, userId) {
      calls.downloadPost.push({ path, jsonBody, fallbackFilename, userId });
      return overrides.downloadPostResult !== undefined ? Boolean(overrides.downloadPostResult) : true;
    },
    beginBlobDownload(filename, mimeType) {
      tokenSeq += 1;
      const token = overrides.beginToken !== undefined ? overrides.beginToken : `tok_${tokenSeq}`;
      calls.beginBlobDownload.push({ filename, mimeType, token });
      return token;
    },
    appendBlobChunk(token, base64Chunk) {
      calls.appendBlobChunk.push({ token, base64Chunk, length: String(base64Chunk).length });
      if (typeof overrides.onAppendChunk === 'function') {
        return Boolean(overrides.onAppendChunk(calls.appendBlobChunk.length, token, base64Chunk));
      }
      return true;
    },
    finishBlobDownload(token) {
      calls.finishBlobDownload.push({ token });
      return overrides.finishResult !== undefined ? Boolean(overrides.finishResult) : true;
    },
    abortBlobDownload(token) {
      calls.abortBlobDownload.push({ token });
    },
  };
  return { bridge, calls };
}

function dispatchAnchorClick(el) {
  const ev = new DomEvent('click', { bubbles: true, cancelable: true, button: 0 });
  el.dispatchEvent(ev);
  return ev;
}

// ---------------------------------------------------------------------------
// 1. Android WebView Download Bridge (`03-android-download-bridge.js`)
// ---------------------------------------------------------------------------

test('03-android-download-bridge intercepts same-origin <a download> in Android shell and leaves plain browser untouched', async (t) => {
  const favItem = {
    id: '0HPF000000001',
    bookId: '0HBK000000001',
    seriesId: '0HSR000000001',
    pageNumber: 5,
    seriesTitle: '测试连载',
    bookTitle: '第01卷',
    sourceAvailable: true,
    thumbnailUrl: '/api/v1/page-favorites/0HPF000000001/thumbnail',
    imageUrl: '/api/v1/page-favorites/0HPF000000001/image',
    downloadUrl: '/api/v1/page-favorites/0HPF000000001/image?download=1',
    createdAt: '2026-12-30T10:00:00Z',
  };

  // A. With Android bridge present: intercepts page-favorites, EPUB, and diagnostics download links.
  const rec = createAndroidBridgeRecorder();
  const hAndroid = await bootSpaHarness({
    url: '/page-favorites',
    androidBridge: rec.bridge,
    onApi: defaultAdminApi({
      onApi(req) {
        if (req.pathname === '/api/v1/page-favorites') {
          return { content: [favItem], totalElements: 1, totalPages: 1, number: 0, size: 48 };
        }
        if (req.pathname === '/admin/api/books/0HBK000000001/detail') {
          return {
            book: {
              id: '0HBK000000001',
              seriesId: '0HSR000000001',
              seriesTitle: '测试连载',
              name: '01.epub',
              fileDownloadUrl: '/api/v1/books/0HBK000000001/file',
              metadata: { title: '第01卷' },
              media: { status: 'READY', pagesCount: 12, epubDivinaCompatible: true },
            },
            fileDownloadUrl: '/api/v1/books/0HBK000000001/file',
            series: { id: '0HSR000000001', name: '测试连载', libraryId: 'lib-local' },
          };
        }
        return undefined;
      },
    }),
  });
  t.after(() => hAndroid.dispose());

  // 1) Page Favorites lightbox download button
  await hAndroid.click('[data-pf-card="0HPF000000001"]');
  const pfDl = hAndroid.assertNodePresent('#pf-lightbox-download-btn');
  const pfEv = dispatchAnchorClick(pfDl);
  assert.equal(pfEv.defaultPrevented, true, 'Android shell must preventDefault on page-favorite download link');
  assert.deepEqual(rec.calls.downloadGet.at(-1), {
    pathOrUrl: '/api/v1/page-favorites/0HPF000000001/image?download=1',
    fallbackFilename: '',
  });

  // 2) EPUB download link on book detail page
  await hAndroid.navigateTo('/book/0HBK000000001');
  const epubDl = hAndroid.assertNodePresent('#bk-download-epub');
  const epubEv = dispatchAnchorClick(epubDl);
  assert.equal(epubEv.defaultPrevented, true, 'Android shell must preventDefault on EPUB download link');
  assert.deepEqual(rec.calls.downloadGet.at(-1), {
    pathOrUrl: '/api/v1/books/0HBK000000001/file',
    fallbackFilename: '',
  });

  // 3) Diagnostics report download link on Admin Settings
  await hAndroid.navigateTo('/admin?tab=settings');
  const diagDl = hAndroid.assertNodePresent('a[href="/admin/api/diagnostics/export"][download]');
  const diagEv = dispatchAnchorClick(diagDl);
  assert.equal(diagEv.defaultPrevented, true, 'Android shell must preventDefault on diagnostics export link');
  assert.deepEqual(rec.calls.downloadGet.at(-1), {
    pathOrUrl: '/admin/api/diagnostics/export',
    fallbackFilename: '',
  });

  // 4) Cross-origin & blob: links must NEVER be routed to downloadGet
  const countBeforeUnsafe = rec.calls.downloadGet.length;
  const crossAnchor = hAndroid.document.createElement('a');
  crossAnchor.setAttribute('href', 'https://evil.example/payload.zip');
  crossAnchor.setAttribute('download', 'payload.zip');
  hAndroid.document.body.appendChild(crossAnchor);
  assert.equal(dispatchAnchorClick(crossAnchor).defaultPrevented, false);

  const blobAnchor = hAndroid.document.createElement('a');
  blobAnchor.setAttribute('href', 'blob:http://127.0.0.1:25600/abc-123');
  blobAnchor.setAttribute('download', 'local.txt');
  hAndroid.document.body.appendChild(blobAnchor);
  assert.equal(dispatchAnchorClick(blobAnchor).defaultPrevented, false);
  assert.equal(rec.calls.downloadGet.length, countBeforeUnsafe);

  // B. Plain browser (no MangaAlphaAndroid): zero interception
  const hBrowser = await bootSpaHarness({
    url: '/page-favorites',
    onApi: defaultAdminApi({
      onApi(req) {
        if (req.pathname === '/api/v1/page-favorites') {
          return { content: [favItem], totalElements: 1, totalPages: 1, number: 0, size: 48 };
        }
        return undefined;
      },
    }),
  });
  t.after(() => hBrowser.dispose());

  assert.equal(hBrowser.MA.androidDownload.isAvailable(), false);
  await hBrowser.click('[data-pf-card="0HPF000000001"]');
  const browserPfDl = hBrowser.assertNodePresent('#pf-lightbox-download-btn');
  assert.equal(dispatchAnchorClick(browserPfDl).defaultPrevented, false, 'plain browser must keep native <a download>');
});

test('03-android-download-bridge routes SQLite POST via downloadPost, ComicInfo via downloadGet, and chunks Blobs <= 512 KiB with abort on failure', async (t) => {
  const rec = createAndroidBridgeRecorder();
  const largePprof = Buffer.alloc(900 * 1024); // 900 KiB -> 3 chunks (384 KiB + 384 KiB + 132 KiB)
  for (let i = 0; i < largePprof.length; i += 1) largePprof[i] = i % 251;

  const h = await bootSpaHarness({
    url: '/admin?tab=bangumi',
    androidBridge: rec.bridge,
    onApi: defaultAdminApi({
      onApi(req) {
        if (req.pathname === '/admin/api/metadata/export-comicinfo-zip' && req.method === 'HEAD') {
          return mockResponse(200, null, { 'Content-Disposition': 'attachment; filename="comicinfo-batch.zip"' });
        }
        if (req.pathname === '/admin/api/diagnostics/pprof' && req.method === 'GET') {
          return mockResponse(
            200,
            new MockBlob([largePprof], { type: 'application/octet-stream' }),
            { 'Content-Disposition': 'attachment; filename="mangaalpha-heap.pprof"' },
          );
        }
        return undefined;
      },
    }),
  });
  t.after(() => h.dispose());

  // 1. SQLite export uses downloadPost and skips fetch/resp.blob() completely
  await h.change('#ext-lib-export-cover-quality', 'original');
  await h.click('#extmeta-libexp-download-btn');
  assert.equal(findRequests(h, 'POST', '/admin/api/metadata/export-library-source').length, 0, 'Android downloadPost must bypass JS fetch/blob');
  assert.equal(rec.calls.downloadPost.length, 1);
  assert.equal(rec.calls.downloadPost[0].path, '/admin/api/metadata/export-library-source');
  assert.equal(rec.calls.downloadPost[0].fallbackFilename, 'mangaalpha-library-meta.sqlite');
  assert.equal(rec.calls.downloadPost[0].userId, 'u-admin');
  const parsedPost = JSON.parse(rec.calls.downloadPost[0].jsonBody);
  assert.equal(parsedPost.coverMode, 'all_covers');
  assert.equal(parsedPost.coverQuality, 'original');

  // 1b. downloadPost rejects non-export paths (strict export path allowlist)
  assert.equal(h.MA.androidDownload.downloadPost('/admin/api/users', {}, 'bad.json', 'u-admin'), false);
  assert.equal(rec.calls.downloadPost.length, 1);

  // 2. ComicInfo.xml export runs HEAD preflight then routes to downloadGet
  await h.click('#extmeta-ci-export-btn');
  assert.equal(findRequests(h, 'HEAD', '/admin/api/metadata/export-comicinfo-zip').length, 1);
  assert.deepEqual(rec.calls.downloadGet.at(-1), {
    pathOrUrl: '/admin/api/metadata/export-comicinfo-zip?scope=edited_only',
    fallbackFilename: 'comicinfo-batch.zip',
  });

  // 3. Large 900 KiB pprof Blob transfer chunks strictly <= 512 KiB Base64 and reconstructs exact bytes
  const pprofOk = await h.MA.admin.downloadAdminPprofSnapshot('heap');
  assert.equal(pprofOk, true);
  assert.equal(rec.calls.beginBlobDownload.length, 1);
  assert.equal(rec.calls.beginBlobDownload[0].filename, 'mangaalpha-heap.pprof');
  assert.equal(rec.calls.appendBlobChunk.length, 3, '900 KiB raw payload must split into 3 chunks of <= 384 KiB');
  for (const chunk of rec.calls.appendBlobChunk) {
    assert.ok(chunk.length > 0 && chunk.length <= 512 * 1024, `base64 chunk length ${chunk.length} must be <= 512 KiB`);
  }
  const reconstructed = Buffer.concat(rec.calls.appendBlobChunk.map((c) => Buffer.from(c.base64Chunk, 'base64')));
  assert.equal(reconstructed.equals(largePprof), true, 'decoded base64 chunks must match original bytes bit-for-bit');
  assert.equal(rec.calls.finishBlobDownload.length, 1);
  assert.equal(rec.calls.abortBlobDownload.length, 0);

  // 4. Mid-transfer failure on chunk #2 immediately invokes abortBlobDownload and skips finishBlobDownload
  const failRec = createAndroidBridgeRecorder({
    onAppendChunk(chunkNum) { return chunkNum < 2; },
  });
  h.window.MangaAlphaAndroid = failRec.bridge;
  const failOk = await h.MA.androidDownload.downloadBlob(
    new MockBlob([largePprof], { type: 'application/octet-stream' }),
    'broken.bin',
    'application/octet-stream',
  );
  assert.equal(failOk, false);
  assert.equal(failRec.calls.appendBlobChunk.length, 2);
  assert.equal(failRec.calls.finishBlobDownload.length, 0);
  assert.deepEqual(failRec.calls.abortBlobDownload, [{ token: 'tok_1' }]);
});

// ---------------------------------------------------------------------------
// 2. Library Cover Re-extract & Batch Cover Modal (`30c-library-cover-reextract.js`)
// ---------------------------------------------------------------------------

test('30c-library-cover-reextract locks force re-extract controls and dispatches batch multi-library cover jobs with remote confirmation', async (t) => {
  const h = await bootSpaHarness({
    url: '/admin?tab=libraries',
    onApi: defaultAdminApi({
      onApi(req) {
        if (req.pathname === '/admin/api/cover-jobs' && req.method === 'POST') {
          return { id: `cj-${req.body.libraryId}`, status: 'queued' };
        }
        return undefined;
      },
    }),
  });
  t.after(() => h.dispose());

  // 1. Single-library modal: toggling #cover-job-force locks/unlocks #cover-unbound, #cover-all, #cover-limit
  await h.click('button[data-lib-cover="lib-local"]');
  const forceCb = h.assertNodePresent('#cover-job-force');
  const unboundCb = h.assertNodePresent('#cover-unbound');
  const allCb = h.assertNodePresent('#cover-all');
  const limitInput = h.assertNodePresent('#cover-limit');

  assert.equal(forceCb.checked, false);
  assert.equal(unboundCb.checked, true);
  assert.equal(unboundCb.disabled, false);
  assert.equal(allCb.checked, true);
  assert.equal(limitInput.disabled, true);

  // Check force -> unchecks & disables #cover-unbound, checks & disables #cover-all, disables #cover-limit
  await h.change(forceCb, true);
  assert.equal(unboundCb.checked, false);
  assert.equal(unboundCb.disabled, true);
  assert.equal(allCb.checked, true);
  assert.equal(allCb.disabled, true);
  assert.equal(limitInput.disabled, true);

  // Uncheck force -> restores previous editable state
  await h.change(forceCb, false);
  assert.equal(unboundCb.checked, true);
  assert.equal(unboundCb.disabled, false);
  assert.equal(allCb.checked, true);
  assert.equal(allCb.disabled, false);

  // Re-check force and submit -> POST /admin/api/cover-jobs carries force: true
  await h.change(forceCb, true);
  await h.click('#cover-start');
  const singlePosts = findRequests(h, 'POST', '/admin/api/cover-jobs');
  assert.equal(singlePosts.length, 1);
  assert.deepEqual(singlePosts[0].body, {
    libraryId: 'lib-local',
    force: true,
    missingUnbound: false,
    includeMatched: true,
    all: true,
    limit: 0,
  });

  // 2. Top batch standalone menu -> "批量提取首卷封面 (2)…" (excludes virtual remote_ma library)
  await h.navigateTo('/admin?tab=libraries');
  const batchCoverBtn = h.assertNodePresent('#lib-batch-cover');
  assert.equal(batchCoverBtn.disabled, true);

  await h.change('input[data-lib-select="lib-local"]', true);
  await h.change('input[data-lib-select="lib-115"]', true);
  await h.change('input[data-lib-select="lib-remote"]', true);
  assert.equal(batchCoverBtn.disabled, false);
  assert.equal(batchCoverBtn.textContent.trim(), '批量提取首卷封面 (2)…');

  await h.click('#lib-batch-standalone-btn');
  await h.click('#lib-batch-cover');
  h.assertNodePresent('#cover-batch-summary');
  const batchForce = h.assertNodePresent('#cover-job-force');
  await h.change(batchForce, true);

  // Submitting batch with a 115 library MUST pop remote confirmation first
  const beforeBatch = findRequests(h, 'POST', '/admin/api/cover-jobs').length;
  await h.click('#cover-start');
  const confirmDialog = h.assertNodePresent('#confirm-backdrop');
  assert.match(confirmDialog.textContent, /网盘库/);

  // Canceling confirmation submits 0 jobs
  await h.click('#confirm-cancel-btn');
  assert.equal(findRequests(h, 'POST', '/admin/api/cover-jobs').length, beforeBatch);

  // Confirming dispatches POST /admin/api/cover-jobs for both eligible libraries with force: true
  await h.click('#cover-start');
  await h.click('#confirm-ok-btn');
  const batchPosts = findRequests(h, 'POST', '/admin/api/cover-jobs').slice(beforeBatch);
  assert.equal(batchPosts.length, 2);
  assert.deepEqual(
    batchPosts.map((r) => ({ libraryId: r.body.libraryId, force: r.body.force, all: r.body.all })),
    [
      { libraryId: 'lib-local', force: true, all: true },
      { libraryId: 'lib-115', force: true, all: true },
    ],
  );
});

test('30c-library-cover-reextract treats non-queued 409 errors as real failures and keeps modal open with error toast', async (t) => {
  const h = await bootSpaHarness({
    url: '/admin?tab=libraries',
    onApi: defaultAdminApi({
      libraries: [
        { id: 'lib-a', name: '本地库A', providerType: 'local', rootPath: '/comics/a', enabled: true },
        { id: 'lib-b', name: '本地库B', providerType: 'local', rootPath: '/comics/b', enabled: true },
      ],
      onApi(req) {
        if (req.pathname === '/admin/api/cover-jobs' && req.method === 'POST') {
          if (req.body && req.body.libraryId === 'lib-a') {
            return mockResponse(409, { code: 'COVER_JOB_START_FAILED', message: 'library is hidden' });
          }
          return mockResponse(409, { code: 'COVER_JOB_START_FAILED', message: 'database disk is full' });
        }
        return undefined;
      },
    }),
  });
  t.after(() => h.dispose());

  await h.change('input[data-lib-select="lib-a"]', true);
  await h.change('input[data-lib-select="lib-b"]', true);
  await h.click('#lib-batch-standalone-btn');
  await h.click('#lib-batch-cover');

  const startBtn = h.assertNodePresent('#cover-start');
  await h.click(startBtn);

  // Modal must remain open, start button re-enabled, and error toast must report real failures (not "already queued").
  h.assertNodePresent('#modal-backdrop');
  assert.equal(startBtn.disabled, false);
  const lastToast = h.toastHistory.at(-1);
  assert.ok(lastToast, 'expected error toast on batch 409 failures');
  assert.equal(lastToast.kind, 'error');
  assert.match(lastToast.text, /批量启动首卷封面提取失败（2 个）/);
  assert.match(lastToast.text, /library is hidden/);
  assert.doesNotMatch(lastToast.text, /已在队列或运行中/);

  // Explicit queued 409 (COVER_JOB_ALREADY_QUEUED or queued message) still counts as alreadyQueued.
  const hQueued = await bootSpaHarness({
    url: '/admin?tab=libraries',
    onApi: defaultAdminApi({
      libraries: [
        { id: 'lib-q1', name: '队列库1', providerType: 'local', rootPath: '/comics/q1', enabled: true },
        { id: 'lib-q2', name: '队列库2', providerType: 'local', rootPath: '/comics/q2', enabled: true },
      ],
      onApi(req) {
        if (req.pathname === '/admin/api/cover-jobs' && req.method === 'POST') {
          if (req.body && req.body.libraryId === 'lib-q1') {
            return mockResponse(409, { code: 'COVER_JOB_ALREADY_QUEUED', message: 'busy' });
          }
          return mockResponse(409, { code: 'COVER_JOB_START_FAILED', message: 'thumbnail job is already queued or running for this library' });
        }
        return undefined;
      },
    }),
  });
  t.after(() => hQueued.dispose());
  await hQueued.change('input[data-lib-select="lib-q1"]', true);
  await hQueued.change('input[data-lib-select="lib-q2"]', true);
  await hQueued.click('#lib-batch-standalone-btn');
  await hQueued.click('#lib-batch-cover');
  await hQueued.click('#cover-start');
  const qToast = hQueued.toastHistory.at(-1);
  assert.ok(qToast);
  assert.match(qToast.text, /所选 2 个书库的首卷封面提取任务已在队列或运行中/);
});

// ---------------------------------------------------------------------------
// 3. Cover Size Preset, Split Cache Card & SQLite Export Cover Quality (`45b`)
// ---------------------------------------------------------------------------

test('45b-admin-cover-and-cache reads/saves cover_size_preset and splits derived/master/bangumi/all cache clear flows', async (t) => {
  const h = await bootSpaHarness({
    url: '/admin?tab=settings',
    onApi: defaultAdminApi({
      settings: { cover_size_preset: 'uhd' },
      cache: {
        entries: [
          { type: 'range', files: 2, bytes: 1048576 },
          { type: 'page', files: 4, bytes: 2097152 },
        ],
        archiveIndexes: 15,
        derivedThumbnails: { files: 30, bytes: 5242880 },
        seriesThumbnails: { files: 20, bytes: 12582912 },
        bangumiCovers: { files: 11, bytes: 3145728 },
      },
    }),
  });
  t.after(() => h.dispose());

  // 1. Cover preset dropdown reflects server value ("uhd") and submits updated value ("compact")
  const presetSel = h.assertNodePresent('#set-cover-size-preset');
  assert.equal(presetSel.value, 'uhd');
  await h.change(presetSel, 'compact');
  await h.submit('#sys-settings-form');

  const putSettings = findRequests(h, 'PUT', '/admin/api/settings').at(-1);
  assert.ok(putSettings);
  assert.equal(putSettings.body.cover_size_preset, 'compact');

  // 2. Cache stats card splits derivedThumbnails, seriesThumbnails, and bangumiCovers cleanly
  const bodyText = h.assertNodePresent('#admin-tab-body').textContent;
  assert.match(bodyText, /派生缩略图缓存/);
  assert.match(bodyText, /5\.0 MiB · 30 张/);
  assert.match(bodyText, /本地归档封面母本/);
  assert.match(bodyText, /12\.0 MiB · 20 张/);
  assert.match(bodyText, /Bangumi 封面缓存/);
  assert.match(bodyText, /3\.0 MiB · 11 张/);

  // 3. thumbnail_derived clears directly without nagging confirm modal
  await h.click('button[data-clear-cache="thumbnail_derived"]');
  h.assertNodeAbsent('#confirm-backdrop');
  assert.equal(findRequests(h, 'DELETE', '/admin/api/cache/thumbnail_derived').length, 1);

  // 4. thumbnail (local archive masters) requires double-confirm mentioning re-extract & protected assets
  await h.click('button[data-clear-cache="thumbnail"]');
  const thumbConfirm = h.assertNodePresent('#confirm-backdrop');
  assert.match(thumbConfirm.textContent, /提取首卷作为系列封面/);
  assert.match(thumbConfirm.textContent, /单页收藏/);
  await h.click('#confirm-cancel-btn');
  assert.equal(findRequests(h, 'DELETE', '/admin/api/cache/thumbnail').length, 0);

  await h.click('button[data-clear-cache="thumbnail"]');
  await h.click('#confirm-ok-btn');
  assert.equal(findRequests(h, 'DELETE', '/admin/api/cache/thumbnail').length, 1);

  // 5. bangumi requires normal confirm modal before DELETE /admin/api/cache/bangumi
  await h.click('button[data-clear-cache="bangumi"]');
  const bgmConfirm = h.assertNodePresent('#confirm-backdrop');
  assert.match(bgmConfirm.textContent, /bangumi/);
  await h.click('#confirm-cancel-btn');
  assert.equal(findRequests(h, 'DELETE', '/admin/api/cache/bangumi').length, 0);

  await h.click('button[data-clear-cache="bangumi"]');
  await h.click('#confirm-ok-btn');
  assert.equal(findRequests(h, 'DELETE', '/admin/api/cache/bangumi').length, 1);

  // 6. all requires double-confirm protecting custom covers & page favorites
  await h.click('button[data-clear-cache="all"]');
  const allConfirm = h.assertNodePresent('#confirm-backdrop');
  assert.match(allConfirm.textContent, /单页收藏/);
  assert.match(allConfirm.textContent, /自定义封面/);
  await h.click('#confirm-ok-btn');
  assert.equal(findRequests(h, 'DELETE', '/admin/api/cache/all').length, 1);
});

test('SQLite export card binds coverQuality default/toggle/disable-on-none and renders cleanly in English locale', async (t) => {
  const h = await bootSpaHarness({
    url: '/admin?tab=bangumi',
    onApi: defaultAdminApi({
      onApi(req) {
        if (req.pathname === '/admin/api/metadata/export-library-source' && req.method === 'POST') {
          return mockResponse(
            200,
            new MockBlob(['SQLite format 3'], { type: 'application/vnd.sqlite3' }),
            { 'Content-Disposition': 'attachment; filename="export.sqlite"' },
          );
        }
        return undefined;
      },
    }),
  });
  t.after(() => h.dispose());

  const modeSel = h.assertNodePresent('#extmeta-libexp-cover-mode');
  const qualitySel = h.assertNodePresent('#ext-lib-export-cover-quality');

  assert.equal(modeSel.value, 'all_covers');
  assert.equal(qualitySel.value, 'derived');
  assert.equal(qualitySel.disabled, false);

  // Default export sends coverQuality: "derived"
  await h.click('#extmeta-libexp-download-btn');
  const firstExport = findRequests(h, 'POST', '/admin/api/metadata/export-library-source').at(-1);
  assert.ok(firstExport);
  assert.equal(firstExport.body.coverQuality, 'derived');

  // coverMode === 'none' disables coverQuality dropdown
  await h.change(modeSel, 'none');
  assert.equal(qualitySel.disabled, true);

  // Switching back to 'series_only' re-enables coverQuality and allows choosing 'original'
  await h.change(modeSel, 'series_only');
  assert.equal(qualitySel.disabled, false);
  await h.change(qualitySel, 'original');
  await h.click('#extmeta-libexp-download-btn');
  const secondExport = findRequests(h, 'POST', '/admin/api/metadata/export-library-source').at(-1);
  assert.equal(secondExport.body.coverMode, 'series_only');
  assert.equal(secondExport.body.coverQuality, 'original');

  // Verify EN locale renders all new UI controls without CJK leaks
  h.MA.i18n.setUiLang('en', { persist: false, rerender: false });
  await h.navigateTo('/admin?tab=settings');
  const enPresetText = h.assertNodePresent('#set-cover-size-preset').textContent;
  assert.equal(CJK_RE.test(enPresetText), false, `EN cover preset options leaked CJK: ${enPresetText}`);
  const enDerivedBtn = h.assertNodePresent('button[data-clear-cache="thumbnail_derived"]').textContent;
  assert.equal(CJK_RE.test(enDerivedBtn), false, `EN derived cache button leaked CJK: ${enDerivedBtn}`);
});
