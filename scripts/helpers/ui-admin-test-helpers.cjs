'use strict';

const BASE_CACHE = Object.freeze({
  entries: {},
  seriesThumbnails: {},
  bangumiCovers: {},
});

const EMPTY_RETAINED = Object.freeze({
  items: [],
  total: 0,
  page: 0,
  size: 20,
  matchedCount: 0,
});

const JOBS_LIST_ENDPOINTS = new Set([
  '/admin/api/pipelines',
  '/admin/api/scans',
  '/admin/api/bangumi/runs',
  '/admin/api/metadata/scrape-runs',
  '/admin/api/cover-jobs',
  '/admin/api/maintenance-jobs',
  '/admin/api/libraries',
  '/admin/api/ingest-logs',
]);

function createDefaultAdminApi(overrides = {}) {
  return (req) => {
    if (typeof overrides.custom === 'function') {
      const customRes = overrides.custom(req);
      if (customRes !== undefined) return customRes;
    }
    const { pathname, method } = req;
    if (pathname === '/admin/api/cache' && method === 'GET') {
      return typeof overrides.cache === 'function' ? overrides.cache(req) : (overrides.cache || BASE_CACHE);
    }
    if (pathname === '/admin/api/settings' && method === 'GET') {
      return typeof overrides.settings === 'function' ? overrides.settings(req) : (overrides.settings || { listenPort: '25600' });
    }
    if (pathname === '/admin/api/settings' && method === 'PUT') {
      return typeof overrides.putSettings === 'function' ? overrides.putSettings(req) : { ok: true };
    }
    if (pathname === '/admin/api/diagnostics' && method === 'GET') {
      return typeof overrides.diagnostics === 'function'
        ? overrides.diagnostics(req)
        : (overrides.diagnostics || { status: { eventsCount: 0, totalBytes: 0 }, events: [] });
    }
    if (pathname === '/admin/api/update/status' && method === 'GET') {
      return typeof overrides.updateStatus === 'function'
        ? overrides.updateStatus(req)
        : (overrides.updateStatus || { currentVersion: 'v4.5.0', hasUpdate: false });
    }
    if (pathname === '/admin/api/archive-passwords' && method === 'GET') {
      return typeof overrides.archivePasswords === 'function'
        ? overrides.archivePasswords(req)
        : (overrides.archivePasswords || { groups: [], totalPasswords: 0, totalBindings: 0 });
    }
    if (pathname === '/admin/api/retained-records' && method === 'GET') {
      return typeof overrides.retained === 'function' ? overrides.retained(req) : (overrides.retained || EMPTY_RETAINED);
    }
    if (pathname === '/admin/api/feedback/status' && method === 'GET') {
      return typeof overrides.feedbackStatus === 'function'
        ? overrides.feedbackStatus(req)
        : (overrides.feedbackStatus || { bound: false, portalUrl: 'https://malpha.cc/feedback' });
    }
    return undefined;
  };
}

async function confirmDialog(h) {
  const okBtn = h.assertNodePresent('#confirm-ok-btn', 'expected confirm modal OK button');
  await h.click(okBtn);
}

module.exports = {
  BASE_CACHE,
  EMPTY_RETAINED,
  JOBS_LIST_ENDPOINTS,
  createDefaultAdminApi,
  confirmDialog,
};
