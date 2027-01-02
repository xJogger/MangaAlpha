'use strict';

const test = require('node:test');
const assert = require('node:assert/strict');
const {
  DomEvent,
  bootSpaHarness,
  mockResponse,
} = require('./lib/spa-test-harness.cjs');

const CJK_RE = /[\u3400-\u9fff\uf900-\ufaff]/;

function makeChapter(idx, { packID = 'PACK_1', seriesID = 'SER_PACK', read = false, page = 0, pages = 20, lastModified = '' } = {}) {
  const num = String(idx).padStart(3, '0');
  return {
    id: `VC_${num}`,
    seriesId: seriesID,
    libraryId: 'LIB_1',
    name: `Ch ${num}`,
    number: idx,
    media: { pagesCount: pages, status: 'READY', mediaType: 'application/zip' },
    metadata: { title: `Chapter ${num}`, number: String(idx), numberSort: idx },
    readProgress: read ? { completed: true, page: pages, lastModified } : (page > 0 ? { completed: false, page, lastModified } : null),
    virtualChapter: true,
    parentBookId: packID,
    parentBookName: 'MegaPack.cbz',
    packChapterIndex: idx,
    packChapterCount: 120,
  };
}

function makeSeriesDetail(seriesID, books, { oneshot = false, startTarget = null, lib = null } = {}) {
  const library = lib || { id: 'LIB_1', name: 'Local Shelf', providerType: 'local' };
  const readCount = books.filter((b) => b.readProgress && b.readProgress.completed).length;
  return {
    series: {
      id: seriesID,
      libraryId: library.id,
      name: 'Demo Series',
      booksCount: books.length,
      booksReadCount: readCount,
      booksUnreadCount: books.length - readCount,
      booksInProgressCount: 0,
      oneshot,
      metadata: { title: 'Demo Series', status: 'ONGOING', summary: '', genres: [], tags: [], authors: [], alternateTitles: [] },
      booksMetadata: { tags: [], authors: [] },
    },
    library,
    originalName: 'Demo Series',
    relativePath: 'Demo Series',
    totalSize: '120 MiB',
    rawMeta: { coverSource: 'auto' },
    books,
    bookExtras: {},
    booksTotal: books.length,
    booksOffset: 0,
    booksLimit: 60,
    hasMoreBooks: false,
    readBooksCount: readCount,
    startTarget,
    effectiveOneShot: oneshot,
    fileBackedOneShot: oneshot,
  };
}

async function bootVC(t, opts) {
  const h = await bootSpaHarness(Object.assign({
    auth: { userId: 'admin-1', username: 'admin', role: 'admin', isAdmin: true },
    onApi: (req) => {
      if (req.pathname === '/api/v1/client-settings/user/list') return {};
      if (req.pathname === '/api/v1/client-settings/global/list') return {};
      if (req.pathname === '/api/v1/collections' || req.pathname === '/api/v1/readlists') return { content: [] };
      if (req.pathname === '/admin/api/retained-records') return { items: [], total: 0 };
      if (req.pathname.startsWith('/admin/api/maintenance-jobs')) return [];
      if (req.pathname === '/admin/api/libraries') return [];
      if (req.pathname === '/api/v1/libraries') return [];
      return opts.onApi ? opts.onApi(req) : undefined;
    },
  }, opts, {
    onApi: (req) => {
      if (opts.onApi) {
        const res = opts.onApi(req);
        if (res !== undefined) return res;
      }
      if (req.pathname === '/api/v1/client-settings/user/list') return {};
      if (req.pathname === '/api/v1/client-settings/global/list') return {};
      if (req.pathname.includes('/collections') || req.pathname.includes('/readlists')) return { content: [] };
      if (req.pathname === '/admin/api/retained-records') return { items: [], total: 0 };
      if (req.pathname.startsWith('/admin/api/maintenance-jobs')) return [];
      return undefined;
    },
  }));
  t.after(() => h.dispose());
  return h;
}

test('zero implicit unpacking on series detail open + explicit single-book parse (single & parsed transitions)', async (t) => {
  let parseState = 'unparsed';
  let parseReply = 'single';
  const unparsedBook = {
    id: 'BK_U1', seriesId: 'SER_U', libraryId: 'LIB_1', name: 'Arc01.cbz', size: '50 MiB',
    media: { pagesCount: 0 }, metadata: { title: 'Arc 01', number: '1', numberSort: 1 }, readProgress: null,
    virtualPackParseState: 'unparsed', isVirtualPack: false,
  };
  const epubBook = {
    id: 'BK_EPUB', seriesId: 'SER_U', libraryId: 'LIB_1', name: 'Novel.epub', size: '3 MiB',
    media: { pagesCount: 0 }, metadata: { title: 'Novel', number: '2', numberSort: 2 }, readProgress: null,
    virtualPackParseState: 'unparsed', isVirtualPack: false,
  };
  const chapters = [makeChapter(1, { packID: 'BK_U1', seriesID: 'SER_U' }), makeChapter(2, { packID: 'BK_U1', seriesID: 'SER_U' })];

  const h = await bootVC(t, {
    url: '/series/SER_U',
    onApi: (req) => {
      if (req.pathname === '/admin/api/series/SER_U/detail') {
        if (parseState === 'parsed') {
          const pack = Object.assign({}, unparsedBook, {
            virtualPackParseState: 'parsed', isVirtualPack: true,
            virtualChapterCount: 2, virtualChaptersReadCount: 0,
            virtualResumeChapterId: 'VC_001', virtualResumeChapterTitle: 'Chapter 001',
          });
          return makeSeriesDetail('SER_U', [pack]);
        }
        return makeSeriesDetail('SER_U', [Object.assign({}, unparsedBook, { virtualPackParseState: parseState }), epubBook]);
      }
      if (req.pathname === '/api/v1/books/BK_U1/virtual-chapters/parse' && req.method === 'POST') {
        if (parseReply === 'single') {
          parseState = 'single';
          return { bookId: 'BK_U1', state: 'single', chapterCount: 0, chapters: [] };
        }
        parseState = 'parsed';
        return { bookId: 'BK_U1', state: 'parsed', chapterCount: 2, chapters };
      }
      if (req.pathname === '/api/v1/books/BK_U1/virtual-chapters' && req.method === 'GET') return chapters;
      return undefined;
    },
  });

  // Zero implicit parse requests on page open (UD-01 / 4.2A).
  assert.equal(h.requests.filter((r) => r.pathname.includes('/virtual-chapters/parse')).length, 0);
  h.assertNodePresent('button[data-book-parse-vc="BK_U1"]');
  h.assertNodeAbsent('button[data-book-parse-vc="BK_EPUB"]', 'EPUB must never show parse-chapters button');

  // 1. Click parse -> backend returns single -> friendly toast & button removed.
  await h.click('button[data-book-parse-vc="BK_U1"]');
  const singlePost = h.requests.find((r) => r.pathname === '/api/v1/books/BK_U1/virtual-chapters/parse' && r.method === 'POST');
  assert.ok(singlePost, 'expected POST /virtual-chapters/parse on explicit click');
  assert.match(h.document.getElementById('toast-root').textContent, /未检测到多话子文件夹，保持单卷显示/);
  h.assertNodeAbsent('button[data-book-parse-vc="BK_U1"]', 'single book must hide parse button after detection');

  // 2. Re-open unparsed and parse -> backend returns parsed -> auto-switches to Case 1 flattened view.
  parseState = 'unparsed';
  parseReply = 'parsed';
  await h.navigateTo('/series/SER_U');
  await h.click('button[data-book-parse-vc="BK_U1"]');
  h.assertNodePresent('[data-vc-single-pack="BK_U1"]');
  assert.equal(h.document.querySelectorAll('[data-vc-chapter-row]').length, 2);
});

test('Case 1 single virtual pack auto-flattens with >50 segment jump pills, resume CTA, cover view, read toggle, and re-parse', async (t) => {
  const chapters = Array.from({ length: 120 }, (_, i) => {
    const idx = i + 1;
    return makeChapter(idx, {
      packID: 'PACK_1', seriesID: 'SER_PACK',
      read: idx <= 55,
      page: idx === 56 ? 7 : 0,
      lastModified: idx === 56 ? '2026-12-20T10:00:00Z' : '',
    });
  });
  const packBook = {
    id: 'PACK_1', seriesId: 'SER_PACK', libraryId: 'LIB_1', name: 'FullSeries.cbz', size: '480 MiB',
    media: { pagesCount: 2400 }, metadata: { title: 'Full Series', number: '1', numberSort: 1 },
    readProgress: { page: 1107, completed: false },
    virtualPackParseState: 'parsed', isVirtualPack: true,
    virtualChapterCount: 120, virtualChaptersReadCount: 55,
    virtualResumeChapterId: 'VC_056', virtualResumeChapterTitle: 'Chapter 056',
  };

  const h = await bootVC(t, {
    url: '/series/SER_PACK',
    onApi: (req) => {
      if (req.pathname === '/admin/api/series/SER_PACK/detail') {
        return makeSeriesDetail('SER_PACK', [packBook], {
          startTarget: {
            bookId: 'PACK_1', bookName: 'FullSeries.cbz', bookTitle: 'Full Series',
            page: 1107, pagesCount: 2400, inProgress: true, completed: false, allRead: false,
            virtualResumeChapterId: 'VC_056', virtualResumeChapterTitle: 'Chapter 056',
          },
        });
      }
      if (req.pathname === '/api/v1/books/PACK_1/virtual-chapters' && req.method === 'GET') return chapters;
      if (req.pathname === '/api/v1/books/VC_056/read-progress' && req.method === 'PATCH') return {};
      if (req.pathname === '/api/v1/books/PACK_1/virtual-chapters/parse' && req.method === 'POST') {
        return { bookId: 'PACK_1', state: 'parsed', chapterCount: 120, chapters };
      }
      return undefined;
    },
  });

  // Pure DB read only: zero POST /parse on load.
  assert.equal(h.requests.filter((r) => r.pathname.includes('/parse')).length, 0);
  // Hero CTA links directly to virtual resume chapter without parent absolute page query.
  const cta = h.assertNodePresent('#series-actions a.btn-cta-read');
  assert.equal(cta.getAttribute('href'), '/reader/series/SER_PACK/book/VC_056');

  // Top banner + count + parent archive download link.
  const banner = h.assertNodePresent('[data-vc-single-pack="PACK_1"]');
  assert.match(banner.textContent, /单包多话合集 · 共 120 话/);
  assert.match(banner.textContent, /已读 55\/120 话/);
  assert.equal(h.assertNodePresent('#btn-vc-single-download').getAttribute('href'), '/api/v1/books/PACK_1/file');

  // Default active segment contains resume chapter 56 (segment 1: 51-100话).
  assert.equal(h.document.querySelectorAll('[data-vc-chapter-row]').length, 50);
  const resLink = h.assertNodePresent('[data-vc-chapter-row="VC_056"] a');
  assert.equal(resLink.getAttribute('href'), '/reader/series/SER_PACK/book/VC_056?page=7');
  assert.equal(h.document.querySelectorAll('button[data-vc-seg]').length, 4, 'expected All + 3 segments of 50');

  // Click segment 0 (1-50话) -> displays Ch 001..050.
  await h.click('button[data-vc-seg="0"]');
  h.assertNodePresent('[data-vc-chapter-row="VC_001"]');
  h.assertNodeAbsent('[data-vc-chapter-row="VC_056"]');

  // Click Jump to Resume -> switches back to segment containing VC_056.
  await h.click('button[data-vc-jump-resume="1"]');
  h.assertNodePresent('[data-vc-chapter-row="VC_056"]');

  // Click All -> displays all 120 chapters.
  await h.click('button[data-vc-seg="all"]');
  assert.equal(h.document.querySelectorAll('[data-vc-chapter-row]').length, 120);

  // Toggle chapter read progress -> PATCH /api/v1/books/VC_056/read-progress.
  await h.click('button[data-vc-read-toggle="VC_056"]');
  const patchReq = h.requests.find((r) => r.pathname === '/api/v1/books/VC_056/read-progress' && r.method === 'PATCH');
  assert.ok(patchReq, 'expected PATCH read-progress on virtual chapter');

  // Switch to cover view -> renders virtual chapter poster cards.
  await h.click('button[data-books-view="cover"]');
  assert.equal(h.document.querySelectorAll('[data-vc-chapter-card]').length, 50);

  // Re-parse button issues POST with force: true.
  await h.click('#btn-vc-single-reparse');
  const reparseReq = h.requests.find((r) => r.pathname === '/api/v1/books/PACK_1/virtual-chapters/parse' && r.method === 'POST');
  assert.ok(reparseReq && reparseReq.body && reparseReq.body.force === true);
});

test('Case 2 mixed multi-book series renders stacked pack card/row and opens pack chapters drawer with pinned resume CTA', async (t) => {
  const drawerChapters = Array.from({ length: 60 }, (_, i) => {
    const idx = i + 1;
    return makeChapter(idx, {
      packID: 'PACK_MIX', seriesID: 'SER_MIX',
      read: idx <= 12,
      page: idx === 13 ? 4 : 0,
      lastModified: idx === 13 ? '2026-12-21T08:00:00Z' : '',
    });
  });
  const books = [
    {
      id: 'BK_199', seriesId: 'SER_MIX', libraryId: 'LIB_1', name: 'Vol199.cbz', size: '18 MiB',
      media: { pagesCount: 24 }, metadata: { title: 'Vol 199', number: '199', numberSort: 199 },
      readProgress: { completed: true, page: 24 }, virtualPackParseState: 'single', isVirtualPack: false,
    },
    {
      id: 'PACK_MIX', seriesId: 'SER_MIX', libraryId: 'LIB_1', name: 'Vol200-259.cbz', size: '310 MiB',
      media: { pagesCount: 1200 }, metadata: { title: 'Vol 200-259 Pack', number: '200', numberSort: 200 },
      readProgress: { completed: false, page: 244 }, virtualPackParseState: 'parsed', isVirtualPack: true,
      virtualChapterCount: 60, virtualChaptersReadCount: 12,
      virtualResumeChapterId: 'VC_013', virtualResumeChapterTitle: 'Chapter 013',
    },
    {
      id: 'BK_260', seriesId: 'SER_MIX', libraryId: 'LIB_1', name: 'Vol260.cbz', size: '19 MiB',
      media: { pagesCount: 22 }, metadata: { title: 'Vol 260', number: '260', numberSort: 260 },
      readProgress: null, virtualPackParseState: 'unparsed', isVirtualPack: false,
    },
  ];

  const h = await bootVC(t, {
    url: '/series/SER_MIX',
    onApi: (req) => {
      if (req.pathname === '/admin/api/series/SER_MIX/detail') return makeSeriesDetail('SER_MIX', books);
      if (req.pathname === '/api/v1/books/PACK_MIX/virtual-chapters' && req.method === 'GET') return drawerChapters;
      return undefined;
    },
  });

  // Zero implicit parse and zero eager virtual-chapters fetch on mixed series open.
  assert.equal(h.requests.filter((r) => r.pathname.includes('/virtual-chapters')).length, 0);
  const packRow = h.assertNodePresent('.vc-pack-row[data-vc-pack="PACK_MIX"]');
  assert.match(packRow.textContent, /合集包 · 60 话 · 已读 12\/60/);
  h.assertNodePresent('button[data-book-parse-vc="BK_260"]');

  // Cover view renders stacked pack card.
  await h.click('button[data-books-view="cover"]');
  h.assertNodePresent('.vc-pack-card[data-vc-pack="PACK_MIX"]');

  // Click expand -> fetches chapters and opens pack drawer.
  await h.click('button[data-vc-open-pack="PACK_MIX"]');
  const resumeBtn = h.assertNodePresent('#vc-drawer-resume-btn');
  assert.match(resumeBtn.textContent, /继续阅读：Chapter 013/);
  assert.equal(resumeBtn.getAttribute('href'), '/reader/series/SER_MIX/book/VC_013?page=4');
  assert.equal(h.document.querySelectorAll('[data-vc-drawer-chapter]').length, 50, 'default segment shows 50 chapters');
  await h.click('#vc-drawer-range-slot button[data-vc-seg="1"]');
  assert.equal(h.document.querySelectorAll('[data-vc-drawer-chapter]').length, 10, 'second segment shows chapters 51-60');
  assert.equal(h.assertNodePresent('#vc-drawer-download').getAttribute('href'), '/api/v1/books/PACK_MIX/file');
  await h.click('#vc-drawer-close');
  h.assertNodeAbsent('#vc-drawer-resume-btn');
});

test('/file 409 VIRTUAL_CHAPTER_FILE_UNAVAILABLE opens parent archive download guidance modal', async (t) => {
  const h = await bootVC(t, {
    url: '/libraries',
    onApi: (req) => {
      if (req.pathname === '/api/v1/books/VC_013/file') {
        return mockResponse(409, {
          code: 'VIRTUAL_CHAPTER_FILE_UNAVAILABLE',
          parentBookId: 'PACK_MIX',
          parentBookName: 'Vol200-259.cbz',
          parentFileUrl: '/api/v1/books/PACK_MIX/file',
        });
      }
      if (req.pathname === '/api/v1/series') return { content: [], totalElements: 0, totalPages: 0 };
      if (req.pathname === '/api/v1/libraries') return [];
      return undefined;
    },
  });

  const ok = await h.MA.shelf.downloadBookFileOrGuideParent('VC_013');
  assert.equal(ok, false);
  await h.settle();
  const dlLink = h.assertNodePresent('#vc-parent-file-dl');
  assert.equal(dlLink.getAttribute('href'), '/api/v1/books/PACK_MIX/file');
  assert.match(h.document.getElementById('modal-root').textContent, /Vol200-259\.cbz/);
  await h.click('#vc-parent-file-close');
  h.assertNodeAbsent('#vc-parent-file-dl');
});

test('admin batch parse from libraries More menu & shelf pill context menu handles 409 remote confirm, SSE progress, and cancel', async (t) => {
  let parseStatus = { running: false, libraryId: 'LIB_CLOUD', total: 0, done: 0, parsedPacks: 0, singleBooks: 0, failed: 0 };
  const adminLibs = [
    { id: 'LIB_CLOUD', name: '115 Cloud', providerType: '115', enabled: true, rootCid: '100', seriesCount: 5, bookCount: 10 },
    { id: 'LIB_RM', name: 'Remote MA', providerType: 'remote_ma', enabled: true, remoteTargetId: 'r1', seriesCount: 1, bookCount: 1 },
  ];

  const h = await bootVC(t, {
    url: '/admin?tab=libraries',
    onApi: (req) => {
      if (req.pathname === '/admin/api/libraries') return adminLibs;
      if (req.pathname === '/admin/api/webdav-accounts' || req.pathname === '/admin/api/gdrive-accounts' || req.pathname === '/admin/api/remote-accounts') return [];
      if (req.pathname === '/admin/api/schedules') return { timezone: 'UTC', schedules: {} };
      if (req.pathname === '/admin/api/metadata/overview') return { sources: [], defaultChain: [] };
      if (req.pathname === '/admin/api/sweep-prefs') return { prefs: {} };
      if (req.pathname === '/admin/api/update/status') return { hasUpdate: false };
      if (req.pathname === '/api/v1/libraries/LIB_CLOUD/virtual-chapters/parse-status') return parseStatus;
      if (req.pathname === '/api/v1/libraries/LIB_CLOUD/virtual-chapters/parse' && req.method === 'POST') {
        if (!req.body || !req.body.confirmRemoteTraffic) {
          return mockResponse(409, { code: 'REMOTE_TRAFFIC_CONFIRM_REQUIRED', message: 'confirm required' });
        }
        parseStatus = { running: true, libraryId: 'LIB_CLOUD', total: 10, done: 0, parsedPacks: 0, singleBooks: 0, failed: 0, currentBookName: 'pack1.cbz' };
        return mockResponse(202, parseStatus);
      }
      if (req.pathname === '/api/v1/libraries/LIB_CLOUD/virtual-chapters/parse' && req.method === 'DELETE') {
        parseStatus = Object.assign({}, parseStatus, { running: false, canceled: true });
        return { canceled: true, status: parseStatus };
      }
      return undefined;
    },
  });

  // Entrypoint 1: Admin libraries card "更多 ▾ -> 批处理 -> 批量解析合集包章节" (excluded on remote_ma).
  h.assertNodePresent('button[data-lib-parse-vc="LIB_CLOUD"]');
  h.assertNodeAbsent('button[data-lib-parse-vc="LIB_RM"]');

  await h.click('button[data-lib-parse-vc="LIB_CLOUD"]');
  h.assertNodePresent('#vc-batch-start');
  await h.click('#vc-batch-start');

  // 409 REMOTE_TRAFFIC_CONFIRM_REQUIRED triggers confirmModal -> confirm retries with confirmRemoteTraffic: true.
  const confirmOk = h.assertNodePresent('#confirm-ok-btn');
  assert.match(h.document.getElementById('confirm-backdrop').textContent, /确认远程流量/);
  await h.click(confirmOk);

  const posts = h.requests.filter((r) => r.pathname === '/api/v1/libraries/LIB_CLOUD/virtual-chapters/parse' && r.method === 'POST');
  assert.equal(posts.length, 2);
  assert.equal(posts[0].body.confirmRemoteTraffic, undefined);
  assert.equal(posts[1].body.confirmRemoteTraffic, true);

  // SSE live progress updates counters.
  const es = h.eventSources.find((e) => e.url === '/sse/v1/events');
  assert.ok(es, 'expected EventSource subscribed to /sse/v1/events');
  es.emit('VirtualChaptersParseProgress', {
    running: true, libraryId: 'LIB_CLOUD', total: 10, done: 4, parsedPacks: 2, singleBooks: 1, failed: 0, currentBookName: 'pack4.cbz',
  });
  await h.settle();
  const boxText = h.assertNodePresent('#vc-batch-progress').textContent;
  assert.match(boxText, /4\/10 \(40%\)/);
  assert.match(boxText, /多话合集：2/);
  assert.match(boxText, /单卷：1/);
  assert.match(boxText, /跳过：1/);
  assert.match(boxText, /pack4\.cbz/);

  // Cancel sends DELETE, closes EventSource, and updates state to canceled.
  await h.click('#vc-batch-cancel');
  assert.ok(h.requests.some((r) => r.pathname === '/api/v1/libraries/LIB_CLOUD/virtual-chapters/parse' && r.method === 'DELETE'));
  assert.equal(es.readyState, 2, 'EventSource must be closed after cancel');
  assert.equal(h.assertNodePresent('[data-vc-batch-state]').getAttribute('data-vc-batch-state'), 'canceled');
  await h.click('#vc-batch-close');

  // Entrypoint 2: Desktop bookshelf library pill right-click context menu.
  const hShelf = await bootVC(t, {
    url: '/libraries/LIB_LOC',
    onApi: (req) => {
      if (req.pathname === '/api/v1/libraries') return [{ id: 'LIB_LOC', name: 'Local Shelf', providerType: 'local', enabled: true }];
      if (req.pathname === '/api/v1/series') return { content: [], totalElements: 0, totalPages: 0 };
      if (req.pathname === '/api/v1/libraries/LIB_LOC/virtual-chapters/parse-status') {
        return { running: false, libraryId: 'LIB_LOC', total: 0, done: 0, parsedPacks: 0, singleBooks: 0, failed: 0 };
      }
      return undefined;
    },
  });
  const pill = hShelf.assertNodePresent('a.lib-pill[data-shelf-lib-id="LIB_LOC"]');
  pill.dispatchEvent(new DomEvent('pointerdown', { bubbles: true, pointerType: 'mouse' }));
  pill.dispatchEvent(new DomEvent('contextmenu', { bubbles: true, cancelable: true, pointerType: 'mouse', clientX: 90, clientY: 90 }));
  await hShelf.settle();
  const ctxItem = hShelf.assertNodePresent('#shelf-lib-context-menu button[data-shelf-ctx-act="parse-vc"]');
  assert.equal(ctxItem.textContent, '批量解析合集包章节');
  await hShelf.click(ctxItem);
  hShelf.assertNodePresent('#vc-batch-start');
  await hShelf.click('#vc-batch-close');
});

test('EN locale renders Case 1, Case 2 drawer, 409 notice, and admin batch modal with zero CJK leaks', async (t) => {
  const chapters = Array.from({ length: 60 }, (_, i) => makeChapter(i + 1, { packID: 'PACK_EN', seriesID: 'SER_EN', read: i < 2 }));
  const packBook = {
    id: 'PACK_EN', seriesId: 'SER_EN', libraryId: 'LIB_1', name: 'Pack.cbz', size: '99 MiB',
    media: { pagesCount: 1200 }, metadata: { title: 'English Pack', number: '1', numberSort: 1 },
    readProgress: null, virtualPackParseState: 'parsed', isVirtualPack: true,
    virtualChapterCount: 60, virtualChaptersReadCount: 2,
    virtualResumeChapterId: 'VC_003', virtualResumeChapterTitle: 'Chapter 003',
  };

  const h = await bootVC(t, {
    url: '/series/SER_EN',
    localStorage: { fk115_ui_lang: 'en' },
    onApi: (req) => {
      if (req.pathname === '/admin/api/series/SER_EN/detail') return makeSeriesDetail('SER_EN', [packBook]);
      if (req.pathname === '/api/v1/books/PACK_EN/virtual-chapters') return chapters;
      if (req.pathname === '/api/v1/libraries/LIB_1/virtual-chapters/parse-status') return { running: false, libraryId: 'LIB_1', total: 0, done: 0, parsedPacks: 0, singleBooks: 0, failed: 0 };
      return undefined;
    },
  });

  assert.equal(h.MA.i18n.getUiLang(), 'en');
  const singlePackText = h.assertNodePresent('#series-books-body').textContent;
  assert.match(singlePackText, /Single-Archive Multi-Chapter/);
  assert.equal(CJK_RE.test(singlePackText), false, `CJK leaked in EN Case 1 view: ${singlePackText.slice(0, 120)}`);

  h.MA.shelf.openVirtualPackDrawer({ seriesID: 'SER_EN', pack: packBook });
  await h.settle();
  const drawerText = h.document.getElementById('modal-root').textContent;
  assert.match(drawerText, /Continue: Chapter 003/);
  assert.equal(CJK_RE.test(drawerText), false, `CJK leaked in EN pack drawer: ${drawerText.slice(0, 120)}`);
  h.MA.core.closeModal();

  h.MA.shelf.openVirtualChapterFileNotice({ parentBookId: 'PACK_EN', parentBookName: 'Pack.cbz' });
  await h.settle();
  const noticeText = h.document.getElementById('modal-root').textContent;
  assert.equal(CJK_RE.test(noticeText), false, `CJK leaked in EN file notice: ${noticeText}`);
  h.MA.core.closeModal();

  h.MA.admin.openLibraryVirtualChaptersParseModal({ lib: { id: 'LIB_1', name: 'Local Shelf', providerType: 'local' } });
  await h.settle();
  const batchText = h.document.getElementById('modal-root').textContent;
  assert.match(batchText, /Batch Parse Pack Chapters/);
  assert.equal(CJK_RE.test(batchText), false, `CJK leaked in EN batch modal: ${batchText}`);
  h.MA.core.closeModal();
});
