'use strict';

const test = require('node:test');
const assert = require('node:assert/strict');

const { bootSpaHarness, createDeferred } = require('./lib/spa-test-harness.cjs');

const CJK_RE = /[\u3400-\u9fff\uf900-\ufaff]/;

function makeFavoriteItem(overrides = {}) {
  return {
    id: '0HPF000000001',
    bookId: '0HBK000000001',
    seriesId: '0HSR000000001',
    pageNumber: 12,
    crop: [0, 0, 1, 1],
    seriesTitle: '星辰漫游记',
    bookTitle: '第01卷',
    bookNumberLabel: '1',
    bgmSubjectId: 12345,
    isNsfw: false,
    width: 1600,
    height: 2400,
    mimeType: 'image/jpeg',
    byteSize: 845120,
    sourceAvailable: true,
    thumbnailUrl: '/api/v1/page-favorites/0HPF000000001/thumbnail',
    imageUrl: '/api/v1/page-favorites/0HPF000000001/image',
    downloadUrl: '/api/v1/page-favorites/0HPF000000001/image?download=1',
    createdAt: '2026-12-28T01:30:00Z',
    ...overrides,
  };
}

test('booklist 3-tab switch connects collections, readlists, and page-favorites while highlighting mobile booklists tab', async (t) => {
  const seenUrls = [];
  const h = await bootSpaHarness({
    url: '/collections',
    auth: { userId: 'u1', username: 'alice', isAdmin: false, allowNsfw: false, showNsfw: false },
    onApi(req) {
      seenUrls.push(req.url);
      if (req.pathname === '/api/v1/collections') {
        return { content: [], totalElements: 0 };
      }
      if (req.pathname === '/api/v1/readlists') {
        return { content: [], totalElements: 0 };
      }
      if (req.pathname === '/api/v1/page-favorites') {
        return { content: [makeFavoriteItem()], totalElements: 1, totalPages: 1, number: 0, size: 48 };
      }
      return undefined;
    },
  });
  t.after(() => h.dispose());

  const colTabs = h.document.querySelectorAll('.org-booklist-tab');
  assert.deepEqual(
    colTabs.map((tab) => ({
      href: tab.getAttribute('href'),
      tab: tab.getAttribute('data-booklist-tab'),
      selected: tab.getAttribute('aria-selected'),
      active: tab.classList.contains('active'),
    })),
    [
      { href: '/collections', tab: 'collections', selected: 'true', active: true },
      { href: '/readlists', tab: 'readlists', selected: 'false', active: false },
      { href: '/page-favorites', tab: 'page-favorites', selected: 'false', active: false },
    ],
  );

  // Navigate to Page Favorites via the 3rd tab
  await h.click('a[data-booklist-tab="page-favorites"]');
  assert.equal(h.window.location.pathname, '/page-favorites');
  assert.equal(h.document.title, '单页收藏 · MangaAlpha');

  const pfTabs = h.document.querySelectorAll('.org-booklist-tab');
  assert.deepEqual(
    pfTabs.map((tab) => ({
      tab: tab.getAttribute('data-booklist-tab'),
      selected: tab.getAttribute('aria-selected'),
      active: tab.classList.contains('active'),
    })),
    [
      { tab: 'collections', selected: 'false', active: false },
      { tab: 'readlists', selected: 'false', active: false },
      { tab: 'page-favorites', selected: 'true', active: true },
    ],
  );

  // Mobile 5-Tab booklists anchor stays active
  const mobileBooklists = h.assertNodePresent('a[data-mobile-tab="booklists"]');
  assert.equal(mobileBooklists.classList.contains('active'), true);
  assert.equal(mobileBooklists.getAttribute('aria-current'), 'page');
  assert.ok(seenUrls.some((u) => u === '/api/v1/page-favorites?page=0&size=48'));

  // Switch to ReadLists tab and confirm 3rd tab remains rendered
  await h.click('a[data-booklist-tab="readlists"]');
  assert.equal(h.window.location.pathname, '/readlists');
  const rlTabs = h.document.querySelectorAll('.org-booklist-tab');
  assert.equal(rlTabs.length, 3);
  assert.equal(rlTabs[1].classList.contains('active'), true);
  assert.equal(rlTabs[2].getAttribute('href'), '/page-favorites');
});

test('page-favorites gallery renders masonry cards with aspect-ratio, XSS escaping, protocol guard, search, and pagination', async (t) => {
  const apiRequests = [];
  const page1Items = [
    makeFavoriteItem({
      id: 'pf-1',
      seriesTitle: '<b>Safe</b> & "Quoted"',
      bookNumberLabel: '3',
      pageNumber: 15,
      width: 1200,
      height: 1800,
      sourceAvailable: true,
    }),
    makeFavoriteItem({
      id: 'pf-2',
      seriesTitle: '',
      bookTitle: '独立单册',
      bookNumberLabel: '',
      pageNumber: 7,
      width: 0,
      height: -10,
      sourceAvailable: false,
      thumbnailUrl: 'javascript:alert(1)',
      imageUrl: '//evil.example/hijack.jpg',
      downloadUrl: 'https://evil.example/hijack.jpg',
    }),
  ];
  const page2Items = [
    makeFavoriteItem({
      id: 'pf-3',
      seriesTitle: '第二页漫画',
      bookNumberLabel: '2',
      pageNumber: 22,
      width: 2400,
      height: 1600,
      thumbnailUrl: '/api/v1/page-favorites/pf-3/thumbnail',
      imageUrl: '/api/v1/page-favorites/pf-3/image',
    }),
  ];

  const h = await bootSpaHarness({
    url: '/page-favorites',
    onApi(req) {
      apiRequests.push(req.url);
      if (req.pathname === '/api/v1/page-favorites') {
        const sp = new URL(req.url, 'http://127.0.0.1').searchParams;
        const search = sp.get('search') || '';
        const page = Number(sp.get('page') || '0');
        if (search === 'nomatch') {
          return { items: [], totalElements: 0, totalPages: 0, number: 0, size: 48 };
        }
        if (page === 1) {
          return { items: page2Items, totalElements: 60, totalPages: 2, number: 1, size: 48 };
        }
        return { content: page1Items, totalElements: 60, totalPages: 2, number: 0, size: 48 };
      }
      return undefined;
    },
  });
  t.after(() => h.dispose());

  // Aspect ratios & zero-CLS containers
  const card1 = h.assertNodePresent('[data-pf-card="pf-1"]');
  const thumb1 = card1.querySelector('.pf-card-thumb');
  assert.ok(thumb1);
  assert.match(thumb1.getAttribute('style') || '', /aspect-ratio:\s*1200\s*\/\s*1800/);
  const img1 = thumb1.querySelector('img');
  assert.ok(img1);
  assert.equal(img1.getAttribute('src'), '/api/v1/page-favorites/0HPF000000001/thumbnail');
  assert.equal(img1.getAttribute('loading'), 'lazy');
  // XSS title rendered safely as escaped text, not a <b> tag
  assert.equal(card1.querySelector('b'), null);
  assert.equal(card1.querySelector('.pf-card-title').textContent, '<b>Safe</b> & "Quoted"');
  assert.equal(card1.querySelector('.pf-card-meta').textContent, '第 3 卷 · 第 15 页');

  // Fallback aspect ratio 2 / 3, offline badge, and malicious URL stripped
  const card2 = h.assertNodePresent('[data-pf-card="pf-2"]');
  const thumb2 = card2.querySelector('.pf-card-thumb');
  assert.match(thumb2.getAttribute('style') || '', /aspect-ratio:\s*2\s*\/\s*3/);
  assert.equal(thumb2.querySelector('img'), null, 'non-same-origin/javascript thumbnailUrl must be stripped');
  assert.equal(card2.querySelector('.pf-offline-badge').textContent, '原书离线');
  assert.equal(card2.querySelector('.pf-card-title').textContent, '独立单册');
  assert.equal(card2.querySelector('.pf-card-meta').textContent, '第 7 页');

  // Pagination: next page -> ?page=2 (backend page=1)
  const prevBtn = h.assertNodePresent('#pf-prev-page');
  assert.equal(prevBtn.disabled, true);
  await h.click('#pf-next-page');
  assert.equal(h.window.location.search, '?page=2');
  assert.ok(apiRequests.includes('/api/v1/page-favorites?page=1&size=48'));
  const card3 = h.assertNodePresent('[data-pf-card="pf-3"]');
  assert.match(card3.querySelector('.pf-card-thumb').getAttribute('style') || '', /aspect-ratio:\s*2400\s*\/\s*1600/);

  // Back to page 1
  await h.click('#pf-prev-page');
  assert.equal(h.window.location.search, '');

  // Search yielding empty state with clear filter button
  await h.input('#page-favorites-search-input', 'nomatch');
  await h.submit('#page-favorites-filter-form');
  assert.equal(h.window.location.search, '?search=nomatch');
  assert.ok(apiRequests.includes('/api/v1/page-favorites?page=0&size=48&search=nomatch'));
  const emptyBox = h.assertNodePresent('#pf-empty-box');
  assert.match(emptyBox.textContent, /没有找到匹配的单页收藏/);
  await h.click('#pf-clear-search');
  assert.equal(h.window.location.pathname, '/page-favorites');
  assert.equal(h.window.location.search, '');
});

test('lightbox supports online jump link, deferred seriesId lookup, offline read-only state, and busy-guarded delete', async (t) => {
  const assignedUrls = [];
  const deleteCalls = [];
  const deleteGate = createDeferred();
  let useDeferredDelete = true;

  const items = [
    makeFavoriteItem({
      id: 'pf-online',
      seriesId: 'SER_1',
      bookId: 'BOOK_1',
      pageNumber: 18,
      width: 1600,
      height: 2400,
      byteSize: 2 * 1024 * 1024,
      sourceAvailable: true,
      imageUrl: '/api/v1/page-favorites/pf-online/image',
      downloadUrl: '',
    }),
    makeFavoriteItem({
      id: 'pf-noseries',
      seriesId: '',
      bookId: 'BOOK_2',
      pageNumber: 5,
      sourceAvailable: true,
      imageUrl: '/api/v1/page-favorites/pf-noseries/image',
      downloadUrl: '/api/v1/page-favorites/pf-noseries/image?download=1',
    }),
    makeFavoriteItem({
      id: 'pf-offline',
      seriesId: null,
      bookId: null,
      pageNumber: 9,
      sourceAvailable: false,
      imageUrl: '/api/v1/page-favorites/pf-offline/image',
      downloadUrl: '/api/v1/page-favorites/pf-offline/image?download=1',
    }),
  ];

  const h = await bootSpaHarness({
    url: '/page-favorites',
    onApi(req) {
      if (req.pathname === '/api/v1/page-favorites' && req.method === 'GET') {
        return { content: items, totalElements: items.length, totalPages: 1, number: 0, size: 48 };
      }
      if (req.pathname === '/api/v1/books/BOOK_2' && req.method === 'GET') {
        return { id: 'BOOK_2', seriesId: 'SER_RESOLVED' };
      }
      if (req.pathname === '/api/v1/page-favorites/pf-online' && req.method === 'DELETE') {
        deleteCalls.push(req.url);
        if (useDeferredDelete) {
          return deleteGate.promise.then(() => ({ status: 204, body: '' }));
        }
        return { status: 204, body: '' };
      }
      return undefined;
    },
  });
  t.after(() => h.dispose());

  h.window.location.assign = (url) => { assignedUrls.push(String(url)); };

  // 1. Online card with direct seriesId -> anchor link without data-nav + fallback ?download=1
  await h.click('[data-pf-card="pf-online"]');
  h.assertNodePresent('#pf-lightbox');
  const img = h.assertNodePresent('#pf-lightbox-img');
  assert.equal(img.getAttribute('src'), '/api/v1/page-favorites/pf-online/image');
  const jumpLink = h.assertNodePresent('#pf-lightbox-jump-btn');
  assert.equal(jumpLink.tagName, 'A');
  assert.equal(jumpLink.getAttribute('href'), '/reader/series/SER_1/book/BOOK_1?page=18');
  assert.equal(jumpLink.hasAttribute('data-nav'), false);
  const dlLink = h.assertNodePresent('#pf-lightbox-download-btn');
  assert.equal(dlLink.getAttribute('href'), '/api/v1/page-favorites/pf-online/image?download=1');
  assert.equal(dlLink.hasAttribute('download'), true);
  assert.match(h.document.getElementById('pf-lightbox').textContent, /1600 × 2400/);

  // Delete with rapid double-click guard: only 1 DELETE fires
  const delBtn = h.assertNodePresent('#pf-lightbox-delete-btn');
  const clickPromise1 = h.click(delBtn);
  const clickPromise2 = h.click(delBtn);
  assert.equal(deleteCalls.length, 1, 'busy lock must prevent duplicate DELETE on double-click');
  deleteGate.resolve();
  await Promise.all([clickPromise1, clickPromise2]);
  await h.settle();

  h.assertNodeAbsent('#pf-lightbox', 'lightbox should close after delete');
  h.assertNodeAbsent('[data-pf-card="pf-online"]', 'deleted card must be removed from gallery');
  assert.equal(h.document.getElementById('pf-heading').textContent, '单页收藏（2）');
  assert.ok(h.document.getElementById('toast-root').textContent.includes('已取消单页收藏'));

  // 2. Online card without seriesId -> resolves book -> location.assign to reader
  useDeferredDelete = false;
  await h.click('[data-pf-card="pf-noseries"]');
  const resolveBtn = h.assertNodePresent('#pf-lightbox-jump-btn');
  assert.equal(resolveBtn.tagName, 'BUTTON');
  assert.equal(resolveBtn.disabled, false);
  await h.click(resolveBtn);
  assert.deepEqual(assignedUrls, ['/reader/series/SER_RESOLVED/book/BOOK_2?page=5']);
  await h.keydown(h.document, 'Escape');
  h.assertNodeAbsent('#pf-lightbox', 'Escape key must close lightbox');

  // 3. Offline card -> disabled jump button + friendly offline notice + standalone image & download intact
  await h.click('[data-pf-card="pf-offline"]');
  const offlineJump = h.assertNodePresent('#pf-lightbox-jump-btn');
  assert.equal(offlineJump.disabled, true);
  assert.equal(offlineJump.getAttribute('aria-disabled'), 'true');
  const offlineNote = h.assertNodePresent('#pf-lightbox-offline-note');
  assert.match(offlineNote.textContent, /原漫画当前不在库，独立收藏原图仍永久可用/);
  assert.equal(h.assertNodePresent('#pf-lightbox-img').getAttribute('src'), '/api/v1/page-favorites/pf-offline/image');
  assert.equal(
    h.assertNodePresent('#pf-lightbox-download-btn').getAttribute('href'),
    '/api/v1/page-favorites/pf-offline/image?download=1',
  );
  assert.match(
    h.assertNodePresent('[data-pf-card="pf-offline"] .pf-card-thumb').getAttribute('style') || '',
    /--pf-ar-pad:\s*150\.00%/,
    'thumb must carry --pf-ar-pad fallback variable for Chrome 80-87',
  );

  // 4. Deleting the last item on page 2 navigates back to page 1 instead of rendering false empty state
  let page2Deleted = false;
  const hPaged = await bootSpaHarness({
    url: '/page-favorites?page=2',
    onApi(req) {
      if (req.pathname === '/api/v1/page-favorites' && req.method === 'GET') {
        const pg = req.searchParams.get('page');
        if (pg === '1' && !page2Deleted) {
          return { content: [makeFavoriteItem({ id: 'pf-p2-last' })], totalElements: 49, totalPages: 2, number: 1, size: 48 };
        }
        return { content: [makeFavoriteItem({ id: 'pf-p1-head' })], totalElements: 48, totalPages: 1, number: 0, size: 48 };
      }
      if (req.pathname === '/api/v1/page-favorites/pf-p2-last' && req.method === 'DELETE') {
        page2Deleted = true;
        return { status: 204, body: '' };
      }
      return undefined;
    },
  });
  t.after(() => hPaged.dispose());

  await hPaged.click('[data-pf-card="pf-p2-last"]');
  await hPaged.click('#pf-lightbox-delete-btn');
  await hPaged.settle();
  assert.equal(hPaged.window.location.pathname, '/page-favorites');
  assert.equal(hPaged.window.location.search, '', 'emptying page 2 must return to page 1');
  hPaged.assertNodePresent('[data-pf-card="pf-p1-head"]');
  assert.equal(hPaged.document.getElementById('pf-heading').textContent, '单页收藏（48）');
});

test('lightbox and view state clean up on route navigation, clearProtectedDom, and stale request races', async (t) => {
  const slowPageFav = createDeferred();
  let useSlow = false;

  const h = await bootSpaHarness({
    url: '/page-favorites',
    onApi(req) {
      if (req.pathname === '/api/v1/page-favorites') {
        if (useSlow) return slowPageFav.promise;
        return { content: [makeFavoriteItem({ id: 'pf-a' })], totalElements: 1, totalPages: 1, number: 0, size: 48 };
      }
      if (req.pathname === '/api/v1/collections') {
        return { content: [], totalElements: 0 };
      }
      return undefined;
    },
  });
  t.after(() => h.dispose());

  assert.ok(h.MA.state.pageFavoritesView);
  await h.click('[data-pf-card="pf-a"]');
  h.assertNodePresent('#pf-lightbox');

  // Navigating away closes lightbox automatically
  await h.click('a[data-booklist-tab="collections"]');
  assert.equal(h.window.location.pathname, '/collections');
  h.assertNodeAbsent('#pf-lightbox', 'lightbox must close on route navigation');

  // clearProtectedDom clears pageFavoritesView and closes open lightbox
  await h.navigateTo('/page-favorites');
  await h.click('[data-pf-card="pf-a"]');
  h.assertNodePresent('#pf-lightbox');
  h.MA.core.clearProtectedDom();
  assert.equal(h.MA.state.pageFavoritesView, null);
  h.assertNodeAbsent('#pf-lightbox', 'clearProtectedDom must close lightbox');

  // Stale response after leaving /page-favorites must not clobber /collections
  useSlow = true;
  const navPromise = h.navigateTo('/page-favorites');
  await h.flushMicrotasks();
  await h.navigateTo('/collections');
  slowPageFav.resolve({ content: [makeFavoriteItem({ id: 'pf-stale' })], totalElements: 1, totalPages: 1, number: 0, size: 48 });
  await navPromise;
  await h.settle();
  assert.equal(h.window.location.pathname, '/collections');
  h.assertNodeAbsent('[data-pf-card="pf-stale"]', 'stale page-favorites response must not overwrite new route');
});

test('page-favorites gallery and offline/online lightboxes render zero CJK in EN locale', async (t) => {
  const items = [
    makeFavoriteItem({
      id: 'pf-en-1',
      seriesTitle: 'Starlight Odyssey',
      bookTitle: 'Volume 1',
      bookNumberLabel: '1',
      pageNumber: 4,
      sourceAvailable: true,
    }),
    makeFavoriteItem({
      id: 'pf-en-2',
      seriesTitle: 'Lost Chronicle',
      bookTitle: 'Volume 2',
      bookNumberLabel: '',
      pageNumber: 9,
      sourceAvailable: false,
    }),
  ];

  const h = await bootSpaHarness({
    url: '/page-favorites',
    onApi(req) {
      if (req.pathname === '/api/v1/page-favorites') {
        return { content: items, totalElements: 2, totalPages: 1, number: 0, size: 48 };
      }
      return undefined;
    },
  });
  t.after(() => h.dispose());

  h.MA.i18n.setUiLang('en', { rerender: false });
  await h.MA.shelf.renderPageFavorites();
  await h.settle();

  assert.equal(CJK_RE.test(h.document.title), false, `document.title leaked CJK: ${h.document.title}`);
  const sectionText = h.document.getElementById('page-content').textContent;
  assert.equal(CJK_RE.test(sectionText), false, `page-favorites gallery leaked CJK: ${sectionText}`);
  assert.match(sectionText, /Page Favorites \(2\)/);
  assert.match(sectionText, /Source Offline/);

  await h.click('[data-pf-card="pf-en-2"]');
  const modalText = h.document.getElementById('modal-root').textContent;
  assert.equal(CJK_RE.test(modalText), false, `offline lightbox leaked CJK: ${modalText}`);
  assert.match(modalText, /permanently available/i);
  assert.match(modalText, /Download Original/);
  assert.match(modalText, /Remove Favorite/);
});
