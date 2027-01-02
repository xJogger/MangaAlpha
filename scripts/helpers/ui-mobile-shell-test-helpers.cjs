'use strict';

const SETTINGS_LINK = 'a[href="/__android/settings"]';
const STOP_LINK = 'a[href="/__android/stop"]';

function makeAdminStatusFixture(overrides = {}) {
  return {
    libraries: 1,
    hiddenLibraries: 0,
    series: 5,
    books: 12,
    comicBytes: 512,
    bgmMatched: 2,
    configured115: false,
    webdavAccounts: 0,
    version: 'v4.0.0',
    dataDir: '/data',
    mihonAddresses: ['http://127.0.0.1:25600'],
    ...overrides,
  };
}

function makeAccountMeFixture({ isAdmin = true, username = 'reader', overrides = {} } = {}) {
  return {
    isAdmin,
    user: { username },
    preferences: {},
    visibleLibraries: [],
    authorizedLibraries: [],
    hiddenLibraryIds: [],
    clients: {
      komgaUrl: 'http://127.0.0.1:25600',
      koreaderOpdsUrl: 'http://127.0.0.1:25600/api/opds/v1.2',
      komgaOpdsUrl: 'http://127.0.0.1:25600/opds/v1.2/catalog',
    },
    ...overrides,
  };
}

function createBaseApi(overrides = {}) {
  return (req) => {
    if (typeof overrides.custom === 'function') {
      const customRes = overrides.custom(req);
      if (customRes !== undefined) return customRes;
    }
    const { pathname, method } = req;
    if (pathname === '/admin/api/update/status' && method === 'GET') {
      return overrides.updateStatus || { currentVersion: 'v4.0.0', hasUpdate: false };
    }
    if (pathname === '/admin/api/status' && method === 'GET') {
      return overrides.status || makeAdminStatusFixture();
    }
    if (pathname === '/admin/api/me' && method === 'GET') {
      return typeof overrides.me === 'function' ? overrides.me(req) : (overrides.me || makeAccountMeFixture());
    }
    if (pathname === '/admin/api/auth/api-keys' && method === 'GET') {
      return overrides.apiKeys || [];
    }
    if (pathname === '/admin/api/bangumi/tracker' && method === 'GET') {
      return typeof overrides.tracker === 'function' ? overrides.tracker(req) : (overrides.tracker || { records: [] });
    }
    if (pathname === '/admin/api/me/devices/register' && method === 'POST') {
      return overrides.registerDevice || { ok: true };
    }
    if (pathname === '/admin/api/me/devices' && method === 'GET') {
      return overrides.devices || [];
    }
    if (pathname === '/admin/api/auth/sessions' && method === 'GET') {
      return overrides.sessions || [];
    }
    if (pathname === '/admin/api/me/client-connections' && method === 'GET') {
      return overrides.clientConnections || [];
    }
    if (pathname === '/admin/api/libraries' && method === 'GET') {
      return typeof overrides.adminLibraries === 'function' ? overrides.adminLibraries(req) : (overrides.adminLibraries || []);
    }
    if (pathname === '/api/v1/libraries' && method === 'GET') {
      return typeof overrides.libraries === 'function' ? overrides.libraries(req) : (overrides.libraries || []);
    }
    if (pathname === '/admin/api/webdav-accounts' && method === 'GET') return [];
    if (pathname === '/admin/api/gdrive-accounts' && method === 'GET') return [];
    if (pathname === '/admin/api/remote-accounts' && method === 'GET') return [];
    if (pathname === '/admin/api/schedules' && method === 'GET') return { timezone: 'Asia/Shanghai', schedules: {} };
    if (pathname === '/admin/api/sweep-prefs' && method === 'GET') return { prefs: {} };
    if (pathname === '/admin/api/metadata/overview' && method === 'GET') {
      return overrides.metadataOverview || { repos: [], sources: [], libraryChains: {}, syncs: [] };
    }
    if (pathname === '/admin/api/bangumi/status' && method === 'GET') {
      return overrides.bangumiStatus || {
        totalSeries: 10,
        matchedCount: 8,
        pendingCount: 1,
        unmatchedCount: 1,
        archive: { ready: true, updating: false },
      };
    }
    if (pathname === '/admin/api/pipelines' && method === 'GET') return overrides.pipelines || [];
    if (pathname === '/admin/api/scans' && method === 'GET') return overrides.scans || [];
    if (pathname === '/admin/api/bangumi/runs' && method === 'GET') return overrides.bgmRuns || [];
    if (pathname === '/admin/api/metadata/scrape-runs' && method === 'GET') return overrides.extRuns || { runs: [] };
    if (pathname === '/admin/api/cover-jobs' && method === 'GET') return overrides.coverJobs || [];
    if (pathname === '/admin/api/maintenance-jobs' && method === 'GET') return overrides.maintJobs || [];
    if (pathname === '/admin/api/kobo/queue' && method === 'GET') return overrides.koboQueue || { koboQueue: null };
    if (pathname === '/admin/api/ingest-logs' && method === 'GET') return overrides.ingestLogs || [];
    if (pathname === '/admin/api/cache' && method === 'GET') {
      return { entries: {}, seriesThumbnails: {}, bangumiCovers: {} };
    }
    if (pathname === '/admin/api/settings' && method === 'GET') {
      return overrides.settings || { listenPort: '25600' };
    }
    if (pathname === '/admin/api/diagnostics' && method === 'GET') {
      return overrides.diagnostics || { status: { eventsCount: 2, totalBytes: 256, verbose: false }, events: [] };
    }
    if (pathname === '/admin/api/archive-passwords' && method === 'GET') {
      return { groups: [], totalPasswords: 0, totalBindings: 0 };
    }
    if (pathname === '/admin/api/retained-records' && method === 'GET') {
      return { items: [], total: 0, page: 0, size: 20, matchedCount: 0 };
    }
    if (pathname === '/admin/api/retained-records/match' && method === 'GET') {
      return { items: [] };
    }
    if (pathname === '/admin/api/feedback/status' && method === 'GET') {
      return { bound: false, portalUrl: 'https://malpha.cc/feedback' };
    }
    if (pathname === '/api/v1/client-settings/user/list' && method === 'GET') {
      return overrides.clientSettings || {};
    }
    if (/^\/admin\/api\/series\/[^/]+\/versions$/.test(pathname) && method === 'GET') return [];
    if (/^\/api\/v1\/series\/[^/]+\/collections$/.test(pathname) && method === 'GET') return [];
    if (/^\/api\/v1\/books\/[^/]+\/readlists$/.test(pathname) && method === 'GET') return [];
    return undefined;
  };
}

function makeOneShotDetailFixture(overrides = {}) {
  const baseBook = {
    id: 'b-os',
    name: 'Look Back.cbz',
    size: '18 MB',
    sizeBytes: 18874368,
    oneshot: true,
    media: { status: 'READY', mediaType: 'application/zip', pagesCount: 42 },
    metadata: {
      title: 'Look Back.cbz',
      number: 'S-1',
      numberSort: 1,
      releaseDate: '2024-05-01',
      isbn: '978-4-08-882822-0',
      authors: [{ name: '藤本树', role: 'writer' }],
      tags: ['卷级标签'],
      links: [{ label: '官方页', url: 'https://example.test/look-back' }],
      summary: '单卷精彩简介',
    },
    readProgress: { completed: false, page: 12 },
  };
  const base = {
    series: {
      id: 's-os',
      oneshot: true,
      booksCount: 1,
      booksReadCount: 0,
      booksInProgressCount: 1,
      metadata: { title: '蓦然回首', status: 'ENDED', summary: '', genres: ['剧情'], tags: ['短篇'] },
      booksMetadata: { summary: '单卷精彩简介', summaryNumber: 'S-1', tags: ['短篇', '卷级标签'] },
    },
    rawMeta: {
      title: '蓦然回首',
      titleLock: true,
      status: 'ENDED',
      readingDirection: 'RIGHT_TO_LEFT',
      coverSource: 'auto',
      bgmSubjectId: 900,
      isNsfw: false,
      authors: [{ name: '藤本树', role: 'writer' }],
      genres: ['剧情'],
      tags: ['短篇'],
      summary: '',
    },
    oneShotOverride: true,
    fileBackedOneShot: false,
    effectiveOneShot: true,
    canToggleOneShot: true,
    originalName: 'Look Back',
    relativePath: '_oneshots/Look Back.cbz',
    totalSize: '18 MB',
    library: { id: 'lib-u', name: '联合单篇库', providerType: 'union' },
    books: [structuredClone(baseBook)],
    bookExtras: {},
    oneShotBookDetail: {
      book: structuredClone(baseBook),
      rawBookMeta: {
        title: '',
        summary: '单卷精彩简介',
        number: 'S-1',
        numberSort: 1,
        releaseDate: '2024-05-01',
        isbn: '978-4-08-882822-0',
        authors: [],
        tags: ['卷级标签'],
        links: [{ label: '官方页', url: 'https://example.test/look-back' }],
        summaryLock: false,
        comicInfoStatus: 'parsed',
        coverSource: 'auto',
      },
      seriesBangumiBound: true,
      relativePath: '_oneshots/Look Back.cbz',
      archiveType: 'CBZ',
      encrypted: true,
      unlocked: false,
      bgmVolume: { subjectId: 901, seriesSubjectId: 900, isNsfw: false },
      extSource: { sourceId: 'catalog', entryId: 'entry-7', sourceName: '扩展图库' },
      unionSources: [
        { sourceLibraryName: '优先层', providerType: 'local', sourceSize: 18874368, active: true },
        { sourceLibraryName: '备用层', providerType: 'local', sourceSize: 18000000, active: false },
      ],
      indexStatus: '42 页（已建索引）',
      downloadSpeed: '12 MB/s',
    },
  };
  return { ...base, ...overrides };
}

function makeBookDetailFixture(overrides = {}) {
  return {
    seriesId: 's1',
    seriesTitle: '测试系列',
    libraryName: '本地库',
    providerType: 'local',
    archiveType: 'CBZ',
    relativePath: '测试系列/Vol 1.cbz',
    indexStatus: '40 页',
    downloadSpeed: '10 MB/s',
    previousBookId: 'b0',
    nextBookId: 'b2',
    book: {
      id: 'b1',
      name: 'Vol 1.cbz',
      size: '5 MB',
      media: { pagesCount: 40 },
      metadata: { title: '第一卷' },
      readProgress: { page: 8, completed: false },
    },
    rawBookMeta: {},
    ...overrides,
  };
}

async function confirmDialog(h) {
  const okBtn = h.assertNodePresent('#confirm-ok-btn', 'expected confirm modal OK button');
  await h.click(okBtn);
}

module.exports = {
  SETTINGS_LINK,
  STOP_LINK,
  makeAdminStatusFixture,
  makeAccountMeFixture,
  createBaseApi,
  makeOneShotDetailFixture,
  makeBookDetailFixture,
  confirmDialog,
};
