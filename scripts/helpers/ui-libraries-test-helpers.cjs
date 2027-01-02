'use strict';

/**
 * Attaches HTML5 constraint validation helpers (`checkValidity`/`reportValidity`)
 * to form controls inside a modal root for modals that invoke native validity checks.
 */
function attachValidityStubs(root) {
  for (const el of root.querySelectorAll('input, select, textarea')) {
    el.checkValidity = () => {
      if (el.disabled) return true;
      if (el.required && !String(el.value || '').trim()) return false;
      if (el.type === 'number') {
        const n = Number(el.value);
        if (!Number.isFinite(n)) return false;
        const minAttr = el.getAttribute('min');
        const maxAttr = el.getAttribute('max');
        if (minAttr !== null && n < Number(minAttr)) return false;
        if (maxAttr !== null && n > Number(maxAttr)) return false;
      }
      return true;
    };
    el.reportValidity = () => el.checkValidity();
  }
}

function findLastRequest(h, method, predicate) {
  const upper = String(method || '').toUpperCase();
  const matches = h.requests.filter((r) => (
    (!upper || r.method === upper)
    && (typeof predicate === 'string' ? r.pathname === predicate : predicate(r))
  ));
  return matches.length > 0 ? matches[matches.length - 1] : null;
}

function countRequests(h, method, predicate) {
  const upper = String(method || '').toUpperCase();
  return h.requests.filter((r) => (
    (!upper || r.method === upper)
    && (typeof predicate === 'string' ? r.pathname === predicate : predicate(r))
  )).length;
}

function findEditButtonForLibrary(doc, libId) {
  return doc.querySelectorAll('button[data-lib-edit]').find((btn) => {
    try {
      return JSON.parse(btn.getAttribute('data-lib-edit') || '{}').id === libId;
    } catch (_) {
      return false;
    }
  }) || null;
}

function defaultAdminJobsResponse(req) {
  if (req.pathname === '/admin/api/pipelines') return [];
  if (req.pathname === '/admin/api/scans') return [];
  if (req.pathname === '/admin/api/bangumi/runs') return [];
  if (req.pathname === '/admin/api/metadata/scrape-runs') return [];
  if (req.pathname === '/admin/api/cover-jobs') return [];
  if (req.pathname === '/admin/api/maintenance-jobs') return [];
  if (req.pathname === '/admin/api/kobo/queue') return null;
  if (req.pathname === '/admin/api/ingest-logs') return [];
  return undefined;
}

function defaultAdminBoilerplate(req) {
  if (req.pathname === '/admin/api/update/status') return { supported: false, hasUpdate: false };
  if (req.pathname === '/admin/api/webdav-accounts') return [];
  if (req.pathname === '/admin/api/gdrive-accounts') return [];
  if (req.pathname === '/admin/api/remote-accounts') return [];
  if (req.pathname === '/admin/api/schedules') return { timezone: 'UTC', schedules: {} };
  if (req.pathname === '/admin/api/sweep-prefs') return { prefs: {} };
  if (req.pathname === '/admin/api/metadata/overview') return { sources: [], libraryChains: {} };
  return defaultAdminJobsResponse(req);
}

module.exports = {
  attachValidityStubs,
  findLastRequest,
  countRequests,
  findEditButtonForLibrary,
  defaultAdminJobsResponse,
  defaultAdminBoilerplate,
};
