'use strict';

function makeSeriesDetail(seriesId, overrides = {}) {
  const books = overrides.books || [
    {
      id: `${seriesId}-b1`,
      name: 'Vol.01.cbz',
      size: '12 MB',
      sizeBytes: 12 * 1024 * 1024,
      number: 1,
      media: { pagesCount: 24, mediaType: 'application/zip' },
      metadata: { title: '第 1 卷', number: '1', numberSort: 1, authors: [], tags: [], links: [] },
    },
  ];
  return {
    series: {
      id: seriesId,
      libraryId: 'lib-1',
      oneshot: false,
      booksCount: books.length,
      booksReadCount: 0,
      booksInProgressCount: 0,
      metadata: {
        title: `作品 ${seriesId}`,
        status: 'ONGOING',
        publisher: '',
        genres: [],
        tags: [],
        summary: '',
        alternateTitles: [],
      },
      ...(overrides.series || {}),
    },
    rawMeta: {
      coverSource: 'auto',
      bgmSubjectId: 0,
      extSourceId: '',
      extEntryId: '',
      scrapeStatus: '',
      authors: [],
      genres: [],
      tags: [],
      ...(overrides.rawMeta || {}),
    },
    originalName: overrides.originalName || `作品 ${seriesId}`,
    relativePath: overrides.relativePath || `作品 ${seriesId}`,
    totalSize: overrides.totalSize || '12 MB',
    library: {
      id: 'lib-1',
      name: '主书库',
      providerType: 'local',
      oneshotsDirectory: '',
      ...(overrides.library || {}),
    },
    books,
    bookExtras: overrides.bookExtras || {},
    ...overrides,
  };
}

function makeBookDetail(bookId, seriesId, overrides = {}) {
  return {
    book: {
      id: bookId,
      name: 'Volume.cbz',
      size: '10 MB',
      media: { pagesCount: 20, mediaType: 'application/zip' },
      metadata: {
        title: 'Local title',
        number: '1',
        numberSort: 1,
        releaseDate: '',
        isbn: '',
        summary: '',
        authors: [],
        tags: [],
        links: [],
      },
      ...(overrides.book || {}),
    },
    rawBookMeta: {
      coverSource: 'auto',
      bgmSubjectId: 0,
      comicInfoStatus: '',
      ...(overrides.rawBookMeta || {}),
    },
    seriesId,
    seriesTitle: 'Fixture series',
    originalSeries: 'Fixture series',
    seriesBangumiBound: false,
    libraryId: 'lib-1',
    libraryName: '主书库',
    providerType: 'local',
    archiveType: 'CBZ',
    relativePath: 'Fixture series/Volume.cbz',
    indexStatus: '20 页（已建索引）',
    downloadSpeed: '—',
    encrypted: false,
    unlocked: false,
    ...overrides,
  };
}

function withDefaults(customHandler) {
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
    if (p === '/admin/api/bangumi/status') {
      return { totalSeries: 10, matchedCount: 5, pendingCount: 2, unmatchedCount: 3, archive: { ready: true, subjectCount: 100 } };
    }
    if (p === '/admin/api/bangumi/tracker') return {};
    if (p === '/admin/api/bangumi/runs' || p === '/admin/api/metadata/scrape-runs') return [];
    if (p === '/admin/api/metadata/overview') {
      return { recommendedRepoUrl: 'https://example.test/repo.json', repos: [], sources: [], libraryChains: {}, syncs: [], scrapeRuns: [] };
    }
    if (p === '/admin/api/libraries') return [];
    if (p === '/admin/api/update/status') return { currentVersion: 'v4.0.0', hasUpdate: false };
    if (p === '/admin/api/cache') return { entries: {}, seriesThumbnails: {}, bangumiCovers: {} };
    if (p === '/admin/api/settings') return { listenPort: '25600' };
    if (p === '/admin/api/diagnostics') return { status: { eventsCount: 0, totalBytes: 0 }, events: [] };
    if (p === '/admin/api/archive-passwords') return { groups: [], totalPasswords: 0, totalBindings: 0 };
    if (p === '/admin/api/retained-records') return { items: [], total: 0, page: 0, size: 20, matchedCount: 0 };
    if (p === '/admin/api/feedback/status') return { bound: false, portalUrl: 'https://malpha.cc/feedback' };
    return undefined;
  };
}

async function confirmDialog(h) {
  const okBtn = h.assertNodePresent('#confirm-ok-btn', 'expected confirm dialog OK button');
  await h.click(okBtn);
}

function captureAnchorDownloads(h) {
  const downloads = [];
  const onClick = (ev) => {
    const t = ev.target;
    const dlName = t && (t.download || t.getAttribute?.('download') || '');
    if (t && t.tagName === 'A' && dlName) {
      downloads.push({
        href: t.getAttribute('href') || t.href || '',
        download: String(dlName),
      });
    }
  };
  h.document.body.addEventListener('click', onClick);
  return {
    downloads,
    stop: () => h.document.body.removeEventListener('click', onClick),
  };
}

module.exports = {
  makeSeriesDetail,
  makeBookDetail,
  withDefaults,
  confirmDialog,
  captureAnchorDownloads,
};
