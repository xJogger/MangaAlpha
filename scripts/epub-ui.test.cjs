'use strict';

const test = require('node:test');
const assert = require('node:assert/strict');
const {
  bootSpaHarness,
  mockResponse,
} = require('./lib/spa-test-harness.cjs');

function createEpubDetailApi(handlers = {}) {
  return (req) => {
    if (typeof handlers.custom === 'function') {
      const customRes = handlers.custom(req);
      if (customRes !== undefined) return customRes;
    }
    const { pathname, method } = req;
    if (pathname.startsWith('/admin/api/books/') && pathname.endsWith('/detail') && method === 'GET') {
      const bookId = decodeURIComponent(pathname.slice('/admin/api/books/'.length, -'/detail'.length));
      if (handlers.books && handlers.books[bookId]) return handlers.books[bookId];
    }
    if (pathname.startsWith('/admin/api/series/') && pathname.endsWith('/detail') && method === 'GET') {
      const seriesId = decodeURIComponent(pathname.slice('/admin/api/series/'.length, -'/detail'.length));
      if (handlers.series && handlers.series[seriesId]) return handlers.series[seriesId];
    }
    if (pathname === '/admin/api/maintenance-jobs' && method === 'GET') return [];
    if (pathname === '/admin/api/metadata/sources' && method === 'GET') return [];
    if (pathname === '/admin/api/bangumi/search' && method === 'GET') return { items: [], parsed: {} };
    if (pathname.startsWith('/api/v1/series/') && pathname.endsWith('/collections') && method === 'GET') return [];
    if (pathname.startsWith('/api/v1/series/') && pathname.endsWith('/versions') && method === 'GET') return { versions: [] };
    if (pathname.startsWith('/api/v1/books/') && pathname.endsWith('/readlists') && method === 'GET') return [];
    if (pathname.startsWith('/admin/api/retained-records/') && method === 'GET') return { items: [], count: 0 };
    return undefined;
  };
}

test('A2: openBangumiMatchModal strips known archive suffixes while preserving non-extension dots and full title reference', async (t) => {
  const h = await bootSpaHarness({
    url: '/series/ser-a2',
    onApi: createEpubDetailApi({
      series: {
        'ser-a2': {
          series: { id: 'ser-a2', booksCount: 1, booksReadCount: 0, booksInProgressCount: 0, metadata: { title: '画集.EPUB' } },
          rawMeta: { coverSource: 'auto' },
          originalName: '画集.EPUB',
          relativePath: '画集.EPUB',
          totalSize: '12 MB',
          library: { id: 'lib-1', name: '本地库', providerType: 'local' },
          books: [{ id: 'b-a2', name: '画集.EPUB', size: '12 MB', number: 1, epubLayout: 'comic', fileDownloadUrl: '/api/v1/books/b-a2/file', media: { pagesCount: 10 } }],
          bookExtras: {},
        },
      },
    }),
  });
  t.after(() => h.dispose());

  // 1. Open modal via real DOM button on series detail page.
  await h.click('#btn-open-bgm');
  const initialInput = h.assertNodePresent('#bgm-search-q');
  assert.equal(initialInput.value, '画集');
  const initialTitle = h.assertNodePresent('.modal-head h3').textContent;
  assert.ok(initialTitle.includes('画集.EPUB'), 'modal title keeps original name for reference');
  await h.click('#modal-close-btn');

  // 2. Verify all archive suffix stripping and non-extension dot preservation cases through openBangumiMatchModal.
  const cases = [
    ['COMIC BAVEL 2020年7月号 [中国翻訳] [無修正] [DL版].zip', 'COMIC BAVEL 2020年7月号 [中国翻訳] [無修正] [DL版]'],
    ['My Novel.kepub.epub', 'My Novel'],
    ['My Novel.KEPUB.EPUB', 'My Novel'],
    ['Manga Vol.01.EPUB', 'Manga Vol.01'],
    ['Archive.cbz', 'Archive'],
    ['Archive.CBR', 'Archive'],
    ['Archive.cb7', 'Archive'],
    ['Archive.cbt', 'Archive'],
    ['Archive.rar', 'Archive'],
    ['Archive.7z', 'Archive'],
    ['Archive.tar', 'Archive'],
    ['Archive.pdf', 'Archive'],
    ['Archive.kepub', 'Archive'],
    ['Archive.mobi', 'Archive'],
    ['Archive.azw3', 'Archive'],
    ['Nested.epub.zip', 'Nested.epub'],
    ['D.Gray-man', 'D.Gray-man'],
    ['Vol.01', 'Vol.01'],
    ['.hack', '.hack'],
    ['.hack.zip', '.hack'],
    ['.epub', '.epub'],
    ['轻小说 Vol.01.kepub.epub', '轻小说 Vol.01'],
    ['画集.EPUB', '画集'],
  ];

  for (const [originalName, expectedInput] of cases) {
    h.MA.shelf.openBangumiMatchModal('ser-a2', {
      originalName,
      rawMeta: {},
      metadataSources: [],
    });
    await h.settle();
    const searchInput = h.assertNodePresent('#bgm-search-q', `missing #bgm-search-q for ${originalName}`);
    assert.equal(searchInput.value, expectedInput, `unexpected stripped query for ${originalName}`);
    const modalHeading = h.assertNodePresent('.modal-head h3').textContent;
    assert.ok(modalHeading.includes(originalName), `modal title must keep original name ${originalName}`);
    h.MA.core.closeModal();
  }
});

test('Book detail (7A + 8A): reflow/drm/comic EPUB vs CBZ download buttons, badges, and admin epub-mode toggle', async (t) => {
  const books = {
    'b-reflow': {
      seriesId: 's1',
      seriesTitle: '轻小说系列',
      libraryName: '本地库',
      providerType: 'local',
      archiveType: 'EPUB',
      epubLayout: 'reflow',
      epubModeOverride: 'auto',
      fileDownloadUrl: '/api/v1/books/b-reflow/file',
      book: {
        id: 'b-reflow',
        name: 'Vol 01.epub',
        size: '1.2 MB',
        epubLayout: 'reflow',
        epubModeOverride: 'auto',
        fileDownloadUrl: '/api/v1/books/b-reflow/file',
        media: { mediaType: 'application/epub+zip', pagesCount: 0 },
        metadata: { title: '第一卷（文字版）' },
      },
      rawBookMeta: {},
    },
    'b-comic-epub': {
      seriesId: 's1',
      seriesTitle: '画集系列',
      libraryName: '本地库',
      providerType: 'local',
      archiveType: 'EPUB',
      epubLayout: 'comic',
      epubModeOverride: 'force_images',
      fileDownloadUrl: '/api/v1/books/b-comic-epub/file',
      book: {
        id: 'b-comic-epub',
        name: 'Artbook.epub',
        size: '42 MB',
        epubLayout: 'comic',
        epubModeOverride: 'force_images',
        fileDownloadUrl: '/api/v1/books/b-comic-epub/file',
        media: { mediaType: 'application/epub+zip', pagesCount: 12 },
        metadata: { title: '画集' },
      },
      rawBookMeta: {},
    },
    'b-drm': {
      seriesId: 's1',
      seriesTitle: '加密系列',
      libraryName: '本地库',
      providerType: 'local',
      archiveType: 'EPUB',
      epubLayout: 'drm',
      epubModeOverride: 'auto',
      fileDownloadUrl: '/api/v1/books/b-drm/file',
      book: {
        id: 'b-drm',
        name: 'Protected.epub',
        size: '2 MB',
        epubLayout: 'drm',
        fileDownloadUrl: '/api/v1/books/b-drm/file',
        media: { pagesCount: 0 },
        metadata: { title: '受保护卷' },
      },
      rawBookMeta: {},
    },
    'b-cbz': {
      seriesId: 's1',
      seriesTitle: '漫画系列',
      libraryName: '本地库',
      providerType: 'local',
      archiveType: 'CBZ 漫画归档',
      epubLayout: '',
      fileDownloadUrl: '',
      book: {
        id: 'b-cbz',
        name: 'Vol 01.cbz',
        size: '18 MB',
        epubLayout: '',
        fileDownloadUrl: '',
        media: { pagesCount: 28 },
        metadata: { title: '第一卷' },
      },
      rawBookMeta: {},
    },
  };

  let failEpubMode = false;
  const h = await bootSpaHarness({
    url: '/books/b-reflow',
    // Keep role='admin' with isAdmin=undefined to verify paintBookDetail admin fallback.
    auth: { isAdmin: undefined, role: 'admin', userId: 'u-admin' },
    onApi: createEpubDetailApi({
      books,
      custom: (req) => {
        if (req.pathname.endsWith('/epub-mode') && req.method === 'POST') {
          if (failEpubMode) {
            return mockResponse(500, { message: 'epub mode switch failed' });
          }
          return {
            ok: true,
            epubModeOverride: req.body.mode,
            epubLayout: req.body.mode === 'force_images' ? 'comic' : 'reflow',
            pageCount: req.body.mode === 'force_images' ? 12 : 0,
          };
        }
        return undefined;
      },
    }),
  });
  t.after(() => h.dispose());

  // 1. Reflow EPUB: EPUB · 文本 badge, notice, primary Download EPUB, no reader link, admin "按图片页提取"
  const pageContent = h.assertNodePresent('#page-content');
  assert.match(pageContent.innerHTML, /EPUB · 文本/);
  h.assertNodePresent('[data-epub-badge="reflow"]');
  assert.doesNotMatch(pageContent.innerHTML, /\b0 页/);
  const notice = h.assertNodePresent('#book-epub-notice');
  assert.match(notice.textContent, /文字排版型 EPUB/);
  assert.equal(notice.classList.contains('is-drm'), false);

  const dlBtn = h.assertNodePresent('#bk-download-epub');
  assert.equal(dlBtn.getAttribute('href'), '/api/v1/books/b-reflow/file');
  assert.equal(dlBtn.hasAttribute('download'), true);
  assert.equal(dlBtn.classList.contains('btn-primary'), true);
  assert.equal(dlBtn.textContent.trim(), '下载 EPUB');
  h.assertNodeAbsent('#page-content a[href^="/reader/"]');

  const coverVerBefore = h.MA.state.coverVer;
  const toggleBtn = h.assertNodePresent('#bk-epub-mode-toggle');
  assert.equal(toggleBtn.textContent.trim(), '按图片页提取');
  h.clearLogs();
  await h.click(toggleBtn);

  const postToggleReq = h.requests.find((r) => r.pathname === '/admin/api/books/b-reflow/epub-mode' && r.method === 'POST');
  assert.ok(postToggleReq, 'clicking #bk-epub-mode-toggle must POST /admin/api/books/b-reflow/epub-mode');
  assert.equal(postToggleReq.getHeader('X-FK115-User-Id'), 'u-admin');
  assert.deepEqual(postToggleReq.body, { mode: 'force_images' });
  assert.ok(
    h.requests.some((r) => r.pathname === '/admin/api/books/b-reflow/detail' && r.method === 'GET'),
    'epub-mode switch must re-render book detail',
  );
  assert.ok(h.MA.state.coverVer > coverVerBefore, 'cover version must bump after epub-mode change');
  assert.ok(h.toastHistory.some((item) => item.kind === 'ok' && /已切换为按图片页提取（共 12 页）/.test(item.text)));

  // Error recovery when POST /epub-mode fails: restores button label & enabled state and emits error toast.
  failEpubMode = true;
  h.clearLogs();
  const retryToggleBtn = h.assertNodePresent('#bk-epub-mode-toggle');
  await h.click(retryToggleBtn);
  assert.equal(retryToggleBtn.disabled, false, 'failed epub-mode toggle must re-enable button');
  assert.equal(retryToggleBtn.textContent.trim(), '按图片页提取', 'failed epub-mode toggle must restore label');
  assert.ok(h.toastHistory.some((item) => item.kind === 'error' && /epub mode switch failed/.test(item.text)));
  failEpubMode = false;

  // 2. Comic EPUB with force_images override: keeps reader link + secondary Download EPUB + "恢复自动判定"
  await h.navigateTo('/books/b-comic-epub');
  assert.equal(h.document.querySelectorAll('#page-content a[href^="/reader/"]').length, 1);
  const comicDlBtn = h.assertNodePresent('#bk-download-epub');
  assert.equal(comicDlBtn.classList.contains('btn-primary'), false);
  h.assertNodePresent('[data-epub-mode-badge="force_images"]');
  assert.match(h.assertNodePresent('#page-content').innerHTML, /强制按图片页提取/);
  const restoreBtn = h.assertNodePresent('#bk-epub-mode-toggle');
  assert.equal(restoreBtn.textContent.trim(), '恢复自动判定');
  h.clearLogs();
  await h.click(restoreBtn);
  const restoreReq = h.requests.find((r) => r.pathname === '/admin/api/books/b-comic-epub/epub-mode' && r.method === 'POST');
  assert.ok(restoreReq, 'clicking restore toggle must POST /admin/api/books/b-comic-epub/epub-mode');
  assert.equal(restoreReq.getHeader('X-FK115-User-Id'), 'u-admin');
  assert.deepEqual(restoreReq.body, { mode: 'auto' });
  assert.ok(h.toastHistory.some((item) => item.kind === 'ok' && /已恢复自动判定/.test(item.text)));

  // 3. DRM EPUB: EPUB · DRM badge, primary Download EPUB, NO reader link, NO epub-mode toggle
  await h.navigateTo('/books/b-drm');
  h.assertNodePresent('[data-epub-badge="drm"]');
  assert.match(h.assertNodePresent('#page-content').innerHTML, /EPUB · DRM/);
  const drmNotice = h.assertNodePresent('#book-epub-notice');
  assert.equal(drmNotice.classList.contains('is-drm'), true);
  assert.match(drmNotice.textContent, /DRM/);
  assert.equal(h.assertNodePresent('#bk-download-epub').classList.contains('btn-primary'), true);
  h.assertNodeAbsent('#page-content a[href^="/reader/"]');
  h.assertNodeAbsent('#bk-epub-mode-toggle');

  // 4. Ordinary CBZ: NO download button, NO epub-mode toggle, keeps reader link
  await h.navigateTo('/books/b-cbz');
  h.assertNodeAbsent('#bk-download-epub');
  h.assertNodeAbsent('#bk-epub-mode-toggle');
  h.assertNodeAbsent('#book-epub-notice');
  assert.equal(h.document.querySelectorAll('#page-content a[href^="/reader/"]').length, 1);

  // 5. Non-admin user cannot see epub-mode toggle even on reflow EPUB
  const hReader = await bootSpaHarness({
    url: '/books/b-reflow',
    auth: { isAdmin: false, role: 'user', userId: 'u-reader', username: 'reader' },
    onApi: createEpubDetailApi({ books }),
  });
  t.after(() => hReader.dispose());
  hReader.assertNodePresent('#bk-download-epub');
  hReader.assertNodeAbsent('#bk-epub-mode-toggle');
});

test('Series detail list/cover views and One-shot detail adapt EPUB reflow/drm/comic vs CBZ correctly', async (t) => {
  const mixedDetail = {
    series: { id: 's-mix', booksCount: 4, booksReadCount: 0, booksInProgressCount: 0, metadata: { title: '混合系列' } },
    rawMeta: { coverSource: 'auto' },
    originalName: '混合系列',
    relativePath: '混合系列',
    totalSize: '80 MB',
    library: { id: 'lib-1', name: '本地库', providerType: 'local' },
    books: [
      { id: 'b-cbz', name: 'Vol 01.cbz', size: '20 MB', number: 1, epubLayout: '', fileDownloadUrl: '', media: { pagesCount: 24 } },
      { id: 'b-reflow', name: 'Vol 02 特典小说.epub', size: '1.5 MB', number: 2, epubLayout: 'reflow', fileDownloadUrl: '/api/v1/books/b-reflow/file', media: { pagesCount: 0 } },
      { id: 'b-comic-epub', name: 'Vol 03.epub', size: '55 MB', number: 3, epubLayout: 'comic', fileDownloadUrl: '/api/v1/books/b-comic-epub/file', media: { pagesCount: 40 } },
      { id: 'b-drm', name: 'Vol 04.epub', size: '3 MB', number: 4, epubLayout: 'drm', fileDownloadUrl: '/api/v1/books/b-drm/file', media: { pagesCount: 0 } },
    ],
    bookExtras: {},
  };

  const reflowFirstSeries = {
    ...mixedDetail,
    series: { id: 's-reflow-first', booksCount: 1, booksReadCount: 0, booksInProgressCount: 0, metadata: { title: '轻小说文库' } },
    books: [
      { id: 'b-reflow-only', name: 'Vol 01.epub', size: '1.4 MB', number: 1, epubLayout: 'reflow', fileDownloadUrl: '/api/v1/books/b-reflow-only/file', media: { pagesCount: 0 } },
    ],
  };

  const oneShotReflow = {
    series: { id: 's-os', oneshot: true, booksCount: 1, booksReadCount: 0, booksInProgressCount: 0, metadata: { title: '单篇轻小说' } },
    effectiveOneShot: true,
    fileBackedOneShot: true,
    rawMeta: { coverSource: 'auto' },
    originalName: '单篇轻小说.epub',
    relativePath: '单篇轻小说.epub',
    totalSize: '2.1 MB',
    library: { id: 'lib-1', name: '单篇库', providerType: 'local' },
    books: [{
      id: 'b-os',
      name: '单篇轻小说.epub',
      size: '2.1 MB',
      epubLayout: 'reflow',
      epubModeOverride: 'auto',
      fileDownloadUrl: '/api/v1/books/b-os/file',
      media: { mediaType: 'application/epub+zip', pagesCount: 0 },
      metadata: { title: '单篇轻小说' },
    }],
    oneShotBookDetail: {
      archiveType: 'EPUB',
      epubLayout: 'reflow',
      epubModeOverride: 'auto',
      fileDownloadUrl: '/api/v1/books/b-os/file',
      book: {
        id: 'b-os',
        name: '单篇轻小说.epub',
        size: '2.1 MB',
        epubLayout: 'reflow',
        epubModeOverride: 'auto',
        fileDownloadUrl: '/api/v1/books/b-os/file',
        media: { mediaType: 'application/epub+zip', pagesCount: 0 },
        metadata: { title: '单篇轻小说' },
      },
      rawBookMeta: {},
    },
    bookExtras: {},
  };

  const oneShotCbz = {
    ...oneShotReflow,
    series: { ...oneShotReflow.series, id: 's-os-cbz' },
    books: [{ id: 'b-os-cbz', name: 'Oneshot.cbz', size: '9 MB', epubLayout: '', fileDownloadUrl: '', media: { pagesCount: 32 } }],
    oneShotBookDetail: {
      archiveType: 'CBZ 漫画归档',
      epubLayout: '',
      fileDownloadUrl: '',
      book: { id: 'b-os-cbz', name: 'Oneshot.cbz', size: '9 MB', epubLayout: '', fileDownloadUrl: '', media: { pagesCount: 32 } },
      rawBookMeta: {},
    },
  };

  const oneShotDrm = {
    ...oneShotReflow,
    series: { ...oneShotReflow.series, id: 's-os-drm' },
    books: [{
      id: 'b-os-drm',
      name: 'Protected.epub',
      size: '3 MB',
      epubLayout: 'drm',
      epubModeOverride: 'auto',
      fileDownloadUrl: '/api/v1/books/b-os-drm/file',
      media: { mediaType: 'application/epub+zip', pagesCount: 0 },
      metadata: { title: '加密单篇' },
    }],
    oneShotBookDetail: {
      archiveType: 'EPUB',
      epubLayout: 'drm',
      epubModeOverride: 'auto',
      fileDownloadUrl: '/api/v1/books/b-os-drm/file',
      book: {
        id: 'b-os-drm',
        name: 'Protected.epub',
        size: '3 MB',
        epubLayout: 'drm',
        epubModeOverride: 'auto',
        fileDownloadUrl: '/api/v1/books/b-os-drm/file',
        media: { mediaType: 'application/epub+zip', pagesCount: 0 },
        metadata: { title: '加密单篇' },
      },
      rawBookMeta: {},
    },
  };

  const seriesMap = {
    's-mix': mixedDetail,
    's-reflow-first': reflowFirstSeries,
    's-os': oneShotReflow,
    's-os-drm': oneShotDrm,
    's-os-cbz': oneShotCbz,
  };

  const h = await bootSpaHarness({
    url: '/series/s-mix',
    onApi: createEpubDetailApi({
      series: seriesMap,
      custom: (req) => {
        if (req.pathname.endsWith('/epub-mode') && req.method === 'POST') {
          return { ok: true, pageCount: 16, epubLayout: 'comic', epubModeOverride: 'force_images' };
        }
        return undefined;
      },
    }),
  });
  t.after(() => h.dispose());

  // 1. Mixed series list view
  const row = (id) => h.assertNodePresent(`#series-books-body [data-book-row="${id}"]`);

  assert.equal(Boolean(row('b-cbz').querySelector('[data-book-download-epub]')), false);
  assert.ok(row('b-cbz').querySelector('a[href^="/reader/"]'));

  assert.match(row('b-reflow').textContent, /EPUB · 文本/);
  assert.match(row('b-reflow').textContent, /文本排版/);
  assert.doesNotMatch(row('b-reflow').textContent, /未建页数索引|\b0 页/);
  const reflowDl = row('b-reflow').querySelector('[data-book-download-epub="b-reflow"]');
  assert.ok(reflowDl, 'reflow row must render [data-book-download-epub="b-reflow"]');
  assert.equal(reflowDl.classList.contains('btn-primary'), true);
  assert.equal(Boolean(row('b-reflow').querySelector('a[href^="/reader/"]')), false);

  const comicEpubDl = row('b-comic-epub').querySelector('[data-book-download-epub="b-comic-epub"]');
  assert.ok(comicEpubDl, 'comic EPUB row must render secondary download button');
  assert.equal(comicEpubDl.classList.contains('btn-primary'), false);
  assert.ok(row('b-comic-epub').querySelector('a[href^="/reader/"]'));

  assert.match(row('b-drm').textContent, /EPUB · DRM/);
  const drmDl = row('b-drm').querySelector('[data-book-download-epub="b-drm"]');
  assert.ok(drmDl, 'DRM EPUB row must render primary download button');
  assert.equal(drmDl.classList.contains('btn-primary'), true);
  assert.equal(Boolean(row('b-drm').querySelector('a[href^="/reader/"]')), false);

  // 2. Switch to cover view and verify the same behavior
  await h.click('button[data-books-view="cover"]');
  const card = (id) => h.assertNodePresent(`#series-books-body [data-book-card="${id}"]`);
  assert.equal(Boolean(card('b-cbz').querySelector('[data-book-download-epub]')), false);
  assert.match(card('b-reflow').textContent, /EPUB · 文本/);
  assert.match(card('b-reflow').textContent, /文本排版/);
  const cardReflowDl = card('b-reflow').querySelector('[data-book-download-epub="b-reflow"]');
  assert.ok(cardReflowDl);
  assert.equal(cardReflowDl.classList.contains('btn-primary'), true);
  assert.equal(Boolean(card('b-reflow').querySelector('a[href^="/reader/"]')), false);
  assert.ok(card('b-comic-epub').querySelector('[data-book-download-epub="b-comic-epub"]'));
  assert.ok(card('b-comic-epub').querySelector('a[href^="/reader/"]'));

  // 3. Multi-volume series whose start target is a reflow EPUB shows primary #btn-series-download-epub CTA
  await h.navigateTo('/series/s-reflow-first');
  const seriesDlBtn = h.assertNodePresent('#btn-series-download-epub');
  assert.equal(seriesDlBtn.classList.contains('btn-primary'), true);
  assert.equal(seriesDlBtn.getAttribute('href'), '/api/v1/books/b-reflow-only/file');
  h.assertNodeAbsent('#page-content .btn-cta-read');

  // 4. One-shot reflow EPUB detail + admin 8A toggle
  await h.navigateTo('/series/s-os');
  const osContent = h.assertNodePresent('#page-content');
  assert.match(osContent.innerHTML, /EPUB · 文本/);
  assert.match(osContent.innerHTML, /文本排版/);
  assert.doesNotMatch(osContent.innerHTML, /未建页数索引|\b0 页/);
  h.assertNodePresent('#oneshot-epub-notice');
  const osDl = h.assertNodePresent('#btn-oneshot-download-epub');
  assert.equal(osDl.classList.contains('btn-primary'), true);
  assert.equal(osDl.getAttribute('href'), '/api/v1/books/b-os/file');
  h.assertNodeAbsent('[data-oneshot-read-link]');

  const osToggle = h.assertNodePresent('#btn-oneshot-epub-mode-toggle');
  assert.equal(osToggle.textContent.trim(), '按图片页提取');
  const osCoverVerBefore = h.MA.state.coverVer;
  h.clearLogs();
  await h.click(osToggle);

  const osModeReq = h.requests.find((r) => r.pathname === '/admin/api/books/b-os/epub-mode' && r.method === 'POST');
  assert.ok(osModeReq, 'one-shot epub-mode button must POST /admin/api/books/b-os/epub-mode');
  assert.equal(osModeReq.getHeader('X-FK115-User-Id'), 'u-admin');
  assert.deepEqual(osModeReq.body, { mode: 'force_images' });
  assert.ok(
    h.requests.some((r) => r.pathname === '/admin/api/series/s-os/detail' && r.method === 'GET'),
    'one-shot epub-mode switch must re-render series detail',
  );
  assert.ok(h.MA.state.coverVer > osCoverVerBefore, 'cover version must bump after one-shot epub-mode change');

  // 5. One-shot DRM EPUB shows EPUB · DRM badge, DRM notice, primary download button, NO read link, NO epub-mode toggle
  await h.navigateTo('/series/s-os-drm');
  assert.match(h.assertNodePresent('#page-content').innerHTML, /EPUB · DRM/);
  const osDrmNotice = h.assertNodePresent('#oneshot-epub-notice');
  assert.equal(osDrmNotice.classList.contains('is-drm'), true);
  assert.equal(h.assertNodePresent('#btn-oneshot-download-epub').classList.contains('btn-primary'), true);
  h.assertNodeAbsent('[data-oneshot-read-link]');
  h.assertNodeAbsent('#btn-oneshot-epub-mode-toggle');

  // 6. One-shot CBZ has NO download button and NO epub-mode toggle, keeps read link
  await h.navigateTo('/series/s-os-cbz');
  h.assertNodeAbsent('#btn-oneshot-download-epub');
  h.assertNodeAbsent('#btn-oneshot-epub-mode-toggle');
  h.assertNodePresent('[data-oneshot-read-link]');

  // 7. Non-admin user on one-shot reflow EPUB sees download button but NOT epub-mode toggle
  const hReaderOs = await bootSpaHarness({
    url: '/series/s-os',
    auth: { isAdmin: false, role: 'user', userId: 'u-reader', username: 'reader' },
    onApi: createEpubDetailApi({ series: seriesMap }),
  });
  t.after(() => hReaderOs.dispose());
  hReaderOs.assertNodePresent('#btn-oneshot-download-epub');
  hReaderOs.assertNodeAbsent('#btn-oneshot-epub-mode-toggle');
});
