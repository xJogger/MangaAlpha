'use strict';

function makeSeriesFixture(seriesId, count, overrides = {}) {
  const books = Array.from({ length: count }, (_, i) => ({
    id: `${seriesId}-b${i + 1}`,
    name: `Volume ${i + 1}`,
    size: '10 MB',
    number: i + 1,
    media: { pagesCount: 20 },
    metadata: { title: `Volume ${i + 1}`, number: String(i + 1) },
  }));
  return {
    series: {
      id: seriesId,
      libraryId: 'lib-1',
      oneshot: false,
      booksCount: count,
      booksReadCount: 0,
      booksInProgressCount: 0,
      metadata: {
        title: seriesId,
        status: 'ONGOING',
        genres: [],
        tags: [],
        alternateTitles: [],
      },
    },
    rawMeta: { coverSource: 'auto', authors: [] },
    originalName: seriesId,
    relativePath: seriesId,
    totalSize: `${count * 10} MB`,
    library: { id: 'lib-1', name: '主库', providerType: 'local', oneshotsDirectory: '' },
    books,
    bookExtras: {},
    ...overrides,
  };
}

function makeBookDetailFixture(bookId, seriesId, overrides = {}) {
  return {
    book: {
      id: bookId,
      name: 'Vol.01.cbz',
      size: '10 MB',
      media: { pagesCount: 20 },
      metadata: {
        title: '第 1 卷',
        number: '1',
        numberSort: 1,
        authors: [],
        tags: [],
        links: [],
      },
    },
    rawBookMeta: { coverSource: 'auto', comicInfoStatus: '' },
    seriesId,
    seriesTitle: `系列 ${seriesId}`,
    originalSeries: `系列 ${seriesId}`,
    libraryId: 'lib-1',
    libraryName: '主库',
    providerType: '115',
    archiveType: 'CBZ',
    relativePath: `系列 ${seriesId}/Vol.01.cbz`,
    indexStatus: '20 页（已建索引）',
    downloadSpeed: '—',
    ...overrides,
  };
}

function withApiDefaults(customHandler) {
  return async (req) => {
    if (customHandler) {
      const res = await customHandler(req);
      if (res !== undefined) return res;
    }
    const p = req.pathname;
    if (p === '/admin/api/maintenance-jobs') return [];
    if (/^\/api\/v1\/series\/[^/]+\/collections$/.test(p)) return [];
    if (/^\/api\/v1\/books\/[^/]+\/readlists$/.test(p)) return [];
    if (/^\/api\/v1\/(?:series|books)\/[^/]+\/retained-matches$/.test(p)) {
      return { isAdmin: false, canRestore: false, canRestoreOwnProgress: false, records: [] };
    }
    if (p.startsWith('/admin/api/bookshelf/versions/')) return { versions: [], lastRead: null };
    if (p === '/admin/api/auth/api-keys' || p === '/admin/api/auth/sessions') return [];
    if (p === '/admin/api/devices' || p === '/admin/api/kobo/devices') return { devices: [] };
    if (p === '/admin/api/bangumi/tracker') return null;
    if (p === '/admin/api/update/status') return { hasUpdate: false };
    if (p === '/admin/api/webdav-accounts' || p === '/admin/api/gdrive-accounts' || p === '/admin/api/remote-accounts') return [];
    if (p === '/admin/api/schedules') return { timezone: 'Asia/Shanghai', schedules: {} };
    if (p === '/admin/api/metadata/overview') return { sources: [], defaultChain: ['bangumi'], libraryChains: {} };
    if (p === '/admin/api/sweep-prefs') return { prefs: {} };
    if (
      p === '/admin/api/pipelines' ||
      p === '/admin/api/scans' ||
      p === '/admin/api/bangumi/runs' ||
      p === '/admin/api/metadata/scrape-runs' ||
      p === '/admin/api/cover-jobs' ||
      p === '/admin/api/ingest-logs'
    ) {
      return [];
    }
    if (p === '/admin/api/kobo/queue') return null;
    if (p === '/admin/api/localfs/probe' && req.method === 'POST') return { watchSupported: true, fsType: 'ext4' };
    return undefined;
  };
}

function makeAccountMePayload(overrides = {}) {
  return {
    user: { id: 'u-1', username: 'alice', role: 'user', allowNsfw: false, showNsfw: false },
    isAdmin: false,
    authorizedLibraries: [],
    hiddenLibraryIds: [],
    visibleLibraries: [],
    preferences: { lowBandwidthPolicy: 'default_off', lowBandwidthMode: null, lowBandwidthEffective: false },
    ...overrides,
  };
}

function cloneJson(val) {
  return JSON.parse(JSON.stringify(val));
}


module.exports = {
  makeSeriesFixture,
  makeBookDetailFixture,
  withApiDefaults,
  makeAccountMePayload,
  cloneJson,
};
