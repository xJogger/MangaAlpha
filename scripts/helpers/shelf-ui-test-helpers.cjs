'use strict';

const {
  DEFAULT_AUTH,
  DomEvent,
  createSpaHarness,
  bootSpaHarness,
} = require('../lib/spa-test-harness.cjs');

const DISPLAY_PREF_KEYS = {
  shelfPageSize: 'webui.shelf.pageSize',
  shelfInfiniteScroll: 'webui.shelf.infiniteScroll',
  shelfExpandAdvanced: 'webui.shelf.expandAdvanced',
  homeContinueSize: 'webui.home.continueSize',
  homeUpdatedSize: 'webui.home.updatedSize',
  homeAddedSize: 'webui.home.addedSize',
  seriesBooksView: 'webui.series.booksView',
  coverFit: 'webui.ui.coverFit',
};

function serializePrefValue(val) {
  if (typeof val === 'boolean') return val ? '1' : '0';
  return String(val);
}

function makeDisplayPrefsEnv(userId, prefs = {}) {
  const localStorage = {};
  const clientSettings = {};
  for (const [name, rawVal] of Object.entries(prefs)) {
    const remoteKey = DISPLAY_PREF_KEYS[name];
    if (!remoteKey) continue;
    const serialized = serializePrefValue(rawVal);
    if (userId) {
      localStorage[`fk115_display.${userId}.${name}`] = serialized;
    }
    clientSettings[remoteKey] = { value: serialized };
  }
  return { localStorage, clientSettings };
}

function makeSeriesDetail(seriesId, overrides = {}) {
  const name = overrides.name || `作品 ${seriesId}`;
  const libraryId = overrides.libraryId || 'lib1';
  const books = overrides.books || [{
    id: `${seriesId}_b1`,
    seriesId,
    libraryId,
    name: 'Vol 1',
    size: '12 MB',
    media: { pagesCount: 24, mediaType: 'application/zip' },
    readProgress: overrides.readProgress ?? null,
    metadata: { title: 'Vol 1' },
  }];
  return {
    series: {
      id: seriesId,
      libraryId,
      name,
      booksCount: books.length,
      booksReadCount: books.filter((b) => Boolean(b.readProgress && b.readProgress.completed)).length,
      booksUnreadCount: books.filter((b) => !(b.readProgress && b.readProgress.completed)).length,
      oneshot: Boolean(overrides.oneshot),
      bgmSubjectId: overrides.bgmSubjectId || 0,
      metadata: { title: overrides.title || name },
      booksMetadata: {},
      ...(overrides.series || {}),
    },
    originalName: name,
    rawMeta: { bgmSubjectId: overrides.bgmSubjectId || 0, ...(overrides.rawMeta || {}) },
    books,
    bookExtras: overrides.bookExtras || {},
    booksTotal: overrides.booksTotal ?? books.length,
    hasMoreBooks: Boolean(overrides.hasMoreBooks),
    readBooksCount: overrides.readBooksCount ?? books.filter((b) => Boolean(b.readProgress && b.readProgress.completed)).length,
    startTarget: overrides.startTarget || {
      bookId: books[0].id,
      bookName: books[0].name,
      page: (books[0].readProgress && books[0].readProgress.page) || 1,
      completed: Boolean(books[0].readProgress && books[0].readProgress.completed),
      inProgress: Boolean(books[0].readProgress && !books[0].readProgress.completed && books[0].readProgress.page > 0),
    },
    library: overrides.library || { id: libraryId, name: '主库', providerType: '115' },
  };
}

function makeBookDetail(bookId, seriesId = 's1', overrides = {}) {
  const name = overrides.name || `Vol ${bookId}`;
  const libraryId = overrides.libraryId || 'lib1';
  return {
    book: {
      id: bookId,
      seriesId,
      libraryId,
      name,
      seriesTitle: overrides.seriesTitle || `作品 ${seriesId}`,
      size: '14 MB',
      media: { pagesCount: 30, mediaType: 'application/zip' },
      readProgress: overrides.readProgress ?? { page: 5, completed: false },
      metadata: { title: name },
      ...(overrides.book || {}),
    },
    series: { id: seriesId, name: overrides.seriesTitle || `作品 ${seriesId}`, libraryId },
    library: { id: libraryId, name: '主库', providerType: '115' },
    rawBookMeta: overrides.rawBookMeta || {},
  };
}

function makeHistoryGroup(seriesId, bookId, overrides = {}) {
  const readDate = overrides.readDate || '2026-12-27T03:00:00.000Z';
  const dayKey = overrides.dayKey || '2026-12-27';
  return {
    dayKey,
    groupKey: overrides.groupKey || seriesId,
    seriesTitle: overrides.seriesTitle || `系列 ${seriesId}`,
    mergedByBangumi: Boolean(overrides.mergedByBangumi),
    bgmSubjectId: overrides.bgmSubjectId || 0,
    primary: {
      id: bookId,
      seriesId,
      libraryId: overrides.libraryId || 'lib1',
      name: overrides.bookName || 'Vol 1',
      seriesTitle: overrides.seriesTitle || `系列 ${seriesId}`,
      media: { pagesCount: overrides.pagesCount || 30 },
      readProgress: overrides.readProgress || { page: 10, completed: false, readDate },
    },
    others: overrides.others || [],
  };
}

function attachGridColumnMock(h, getCols) {
  const origGetCS = h.window.getComputedStyle.bind(h.window);
  h.window.getComputedStyle = (el) => {
    if (el && (
      el.classList?.contains('poster-grid') ||
      el.id === 'library-cards' ||
      el.id === 'library-skeleton' ||
      el.id === 'library-updating' ||
      el.id === 'series-books-body' ||
      el.id === 'series-books-measure'
    )) {
      const cols = Number(getCols(el) || 0);
      if (cols > 0) {
        return {
          gridTemplateColumns: Array.from({ length: cols }, () => '170px').join(' '),
          getPropertyValue: (p) => (p === 'grid-template-columns' ? Array.from({ length: cols }, () => '170px').join(' ') : ''),
        };
      }
      return { gridTemplateColumns: 'none', getPropertyValue: () => '' };
    }
    return origGetCS(el);
  };
}

async function bootWithPrefs(t, opts = {}) {
  const auth = opts.auth === null ? null : { ...DEFAULT_AUTH, userId: 'u1', ...(opts.auth || {}) };
  const uid = auth && auth.authenticated ? auth.userId : '';
  const { localStorage: prefLocal, clientSettings } = makeDisplayPrefsEnv(uid, opts.prefs || {});
  const userOnApi = opts.onApi;
  const h = await bootSpaHarness({
    ...opts,
    auth,
    localStorage: { ...prefLocal, ...(opts.localStorage || {}) },
    onApi: async (req) => {
      if (userOnApi) {
        const res = await userOnApi(req);
        if (res !== undefined) return res;
      }
      if (req.pathname === '/api/v1/client-settings/user/list') return clientSettings;
      return undefined;
    },
  });
  t.after(() => h.dispose());
  return h;
}

function createWithPrefs(t, opts = {}) {
  const auth = opts.auth === null ? null : { ...DEFAULT_AUTH, userId: 'u1', ...(opts.auth || {}) };
  const uid = auth && auth.authenticated ? auth.userId : '';
  const { localStorage: prefLocal, clientSettings } = makeDisplayPrefsEnv(uid, opts.prefs || {});
  const userOnApi = opts.onApi;
  const h = createSpaHarness({
    ...opts,
    auth,
    localStorage: { ...prefLocal, ...(opts.localStorage || {}) },
    onApi: async (req) => {
      if (userOnApi) {
        const res = await userOnApi(req);
        if (res !== undefined) return res;
      }
      if (req.pathname === '/api/v1/client-settings/user/list') return clientSettings;
      return undefined;
    },
  });
  t.after(() => h.dispose());
  return h;
}

function dispatchPageshow(h, persisted = true) {
  h.window.dispatchEvent(new DomEvent('pageshow', { bubbles: false, persisted }));
}

function dispatchVisibilityChange(h, state = 'visible') {
  h.document.visibilityState = state;
  h.document.hidden = state !== 'visible';
  h.document.dispatchEvent(new DomEvent('visibilitychange', { bubbles: false }));
}


module.exports = {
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
};
