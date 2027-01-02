const assert = require('node:assert/strict');
const { readFileSync } = require('node:fs');
const { test } = require('node:test');
const vm = require('node:vm');
const { readAppJSSource, extractAppJSSlice, createHtmlHelpers } = require('./ui-bundle.cjs');

const appSource = readAppJSSource();
const cssSource = readFileSync('internal/httpserver/static/ui/app.css', 'utf8');
const htmlSource = readFileSync('internal/httpserver/static/ui/app.html', 'utf8');
const actionMenuSource = extractAppJSSlice('  // --- Action Menus ---', '  // --- Navigation ---', appSource);
const coverReextractSource = extractAppJSSlice('  // --- Library Cover Re-extract & Batch Cover Modals ---', '  // --- Admin Remote Mount Accounts', appSource);
const librariesSource = extractAppJSSlice('  async function renderAdminLibraries(', '  async function browse115Drawer(', appSource);
const chainSource = extractAppJSSlice('  function extNormalizeChain(', '  function extDeriveRepoPRURL(', appSource);

function decodeHTML(str) {
  return String(str)
    .replace(/&quot;/g, '"')
    .replace(/&#39;/g, "'")
    .replace(/&lt;/g, '<')
    .replace(/&gt;/g, '>')
    .replace(/&amp;/g, '&');
}

function parseAttrs(raw) {
  const attrs = new Map();
  const re = /([a-zA-Z0-9_:-]+)(?:\s*=\s*(?:"([^"]*)"|'([^']*)'|([^\s"'>/]+)))?/g;
  let m;
  while ((m = re.exec(raw)) !== null) {
    const key = m[1].toLowerCase();
    const val = m[2] ?? m[3] ?? m[4] ?? '';
    attrs.set(key, decodeHTML(val));
  }
  return attrs;
}

function parseStyle(raw) {
  const style = {};
  for (const part of String(raw || '').split(';')) {
    const idx = part.indexOf(':');
    if (idx <= 0) continue;
    const k = part.slice(0, idx).trim();
    const v = part.slice(idx + 1).trim();
    style[k] = v;
  }
  return style;
}

const VOID_TAGS = new Set([
  'area', 'base', 'br', 'col', 'embed', 'hr', 'img', 'input', 'link', 'meta', 'param', 'source', 'track', 'wbr',
]);

function parseRenderedHTML(html) {
  const makeNode = (tag, attrs = new Map()) => ({
    tag,
    attrs,
    children: [],
    text: '',
    hasClass(cls) {
      return (this.attrs.get('class') || '').split(/\s+/).filter(Boolean).includes(cls);
    },
    get textContent() {
      if (this.tag === '#text') return this.text;
      return this.children.map((c) => c.textContent).join('');
    },
    findAll(pred) {
      const out = [];
      const walk = (node) => {
        for (const child of node.children) {
          if (child.tag !== '#text') {
            if (pred(child)) out.push(child);
            walk(child);
          }
        }
      };
      walk(this);
      return out;
    },
    find(pred) {
      return this.findAll(pred)[0] || null;
    },
  });

  const root = makeNode('#root');
  const stack = [root];
  const src = String(html || '');
  const tokenRe = /<!--[\s\S]*?-->|<\/?([a-zA-Z0-9-]+)((?:[^>"']|"[^"]*"|'[^']*')*)>/g;
  let lastIndex = 0;
  let m;
  while ((m = tokenRe.exec(src)) !== null) {
    if (m.index > lastIndex) {
      const textNode = makeNode('#text');
      textNode.text = decodeHTML(src.slice(lastIndex, m.index));
      stack[stack.length - 1].children.push(textNode);
    }
    lastIndex = tokenRe.lastIndex;
    const full = m[0];
    if (full.startsWith('<!--')) continue;
    const tag = m[1].toLowerCase();
    if (full.startsWith('</')) {
      for (let i = stack.length - 1; i > 0; i--) {
        if (stack[i].tag === tag) {
          stack.length = i;
          break;
        }
      }
      continue;
    }
    const rawAttrs = m[2] || '';
    const selfClosing = /\/\s*$/.test(rawAttrs) || VOID_TAGS.has(tag);
    const node = makeNode(tag, parseAttrs(rawAttrs));
    stack[stack.length - 1].children.push(node);
    if (!selfClosing) stack.push(node);
  }
  if (lastIndex < src.length) {
    const textNode = makeNode('#text');
    textNode.text = decodeHTML(src.slice(lastIndex));
    stack[stack.length - 1].children.push(textNode);
  }
  return root;
}

function normText(str) {
  return String(str || '').replace(/\s+/g, ' ').trim();
}

function findLibraryCardNode(root, libId) {
  return root.find((node) => node.hasClass('lib-card') && node.find(
    (child) => child.tag === 'input' && child.attrs.get('data-lib-select') === libId,
  ));
}

function getLibraryCardActions(card) {
  const row = card.find((node) => node.hasClass('lib-card-row'));
  assert.ok(row, 'library card must contain .lib-card-row');
  const actionDiv = row.children.find((child) => child.tag === 'div' && !child.hasClass('lib-card-info'));
  assert.ok(actionDiv, 'library card row must contain action area');
  return actionDiv;
}

function getTopLevelActionLabels(actionsNode) {
  const labels = [];
  for (const child of actionsNode.children) {
    if (child.tag === 'button') {
      labels.push(normText(child.textContent));
    } else if (child.tag === 'details') {
      const summary = child.children.find((c) => c.tag === 'summary');
      if (summary) labels.push(normText(summary.textContent));
    } else if (child.tag === 'div' && child.hasClass('action-menu')) {
      const trigger = child.children.find((c) => c.tag === 'button');
      if (trigger) labels.push(normText(trigger.textContent));
    }
  }
  return labels;
}

function createFakeDOM() {
  const containers = new Set();

  function parseElementsFromHTML(html, owner) {
    const elements = [];
    const stack = [];
    const tagRe = /<\/?([a-zA-Z0-9-]+)([^>]*)>/g;
    let m;
    while ((m = tagRe.exec(html)) !== null) {
      const full = m[0];
      const tag = m[1].toLowerCase();
      const isClose = full.startsWith('</');
      if (isClose) {
        if (tag === 'select') {
          for (let i = stack.length - 1; i >= 0; i--) {
            if (stack[i].tagName === 'SELECT') {
              const sel = stack[i];
              stack.splice(i, 1);
              if (sel._options.length > 0 && !sel._hasSelectedOption) {
                sel.value = sel._options[0].value;
              }
              break;
            }
          }
        }
        continue;
      }

      const attrs = parseAttrs(m[2] || '');
      if (tag === 'option') {
        const optVal = attrs.has('value') ? attrs.get('value') : '';
        const isSel = attrs.has('selected');
        for (let i = stack.length - 1; i >= 0; i--) {
          if (stack[i].tagName === 'SELECT') {
            const sel = stack[i];
            sel._options.push({ value: optVal, selected: isSel });
            if (isSel) {
              sel.value = optVal;
              sel._hasSelectedOption = true;
            }
            break;
          }
        }
        continue;
      }

      const el = {
        tagName: tag.toUpperCase(),
        id: attrs.get('id') || '',
        attrs,
        style: parseStyle(attrs.get('style') || ''),
        isConnected: true,
        disabled: attrs.has('disabled'),
        checked: attrs.has('checked'),
        open: attrs.has('open'),
        value: attrs.has('value') ? attrs.get('value') : (tag === 'input' && (attrs.get('type') || '').toLowerCase() === 'checkbox' ? 'on' : ''),
        textContent: '',
        reportValidity() { return true; },
        _options: [],
        _hasSelectedOption: false,
        _listeners: new Map(),
        _owner: owner,
        getAttribute(name) {
          const k = String(name).toLowerCase();
          return this.attrs.has(k) ? this.attrs.get(k) : null;
        },
        setAttribute(name, val) {
          this.attrs.set(String(name).toLowerCase(), String(val));
        },
        addEventListener(type, fn) {
          const list = this._listeners.get(type) || [];
          list.push(fn);
          this._listeners.set(type, list);
        },
        querySelectorAll(sel) {
          return queryOnList(elements, sel);
        },
        querySelector(sel) {
          return queryOnList(elements, sel)[0] || null;
        },
        contains() {
          return false;
        },
        focus() {},
        removeAttribute(name) { this.attrs.delete(name); },
        scrollIntoView(options) { this.scrolls = [...(this.scrolls || []), options]; },
        classList: {
          contains(name) { return (attrs.get('class') || '').split(/\s+/).includes(name); },
          toggle(name, enabled) {
            const classes = new Set((attrs.get('class') || '').split(/\s+/).filter(Boolean));
            if (enabled) classes.add(name);
            else classes.delete(name);
            attrs.set('class', [...classes].join(' '));
          },
          add(name) { this.toggle(name, true); },
          remove(name) { this.toggle(name, false); },
        },
        setSelectionRange() {},
        remove() {},
      };
      if (tag === 'select') {
        stack.push(el);
      }
      elements.push(el);
    }

    // Populate innerHTML / textContent for non-void tags cleanly enough for assertions
    for (const el of elements) {
      if (el.tagName === 'TEXTAREA' && el.id) {
        const taRe = new RegExp(`<textarea[^>]*id="${el.id}"[^>]*>([\\s\\S]*?)<\\/textarea>`, 'i');
        const tm = taRe.exec(html);
        if (tm) el.value = decodeHTML(tm[1]);
      }
    }
    return elements;
  }

  function matchesSelector(el, singleSel) {
    const s = singleSel.trim();
    if (!s) return false;
    if (s.startsWith('#')) {
      return el.id === s.slice(1);
    }
    if (s.startsWith('.')) {
      return (el.getAttribute('class') || '').split(/\s+/).includes(s.slice(1));
    }
    const tagAttr = s.match(/^([a-zA-Z0-9-]+)?\[([a-zA-Z0-9_-]+)(?:="([^"]*)")?\]$/);
    if (tagAttr) {
      const [, t, attr, expectedVal] = tagAttr;
      if (t && el.tagName !== t.toUpperCase()) return false;
      if (!el.attrs.has(attr.toLowerCase())) return false;
      if (expectedVal !== undefined && el.attrs.get(attr.toLowerCase()) !== expectedVal) return false;
      return true;
    }
    if (/^[a-zA-Z0-9-]+$/.test(s)) {
      return el.tagName === s.toUpperCase();
    }
    return false;
  }

  function queryOnList(list, selector) {
    const parts = String(selector).split(',').map((p) => p.trim()).filter(Boolean);
    return list.filter((el) => parts.some((p) => matchesSelector(el, p)));
  }

  function makeContainer(id = '') {
    const box = {
      id,
      isConnected: true,
      style: {},
      _html: '',
      _elements: [],
      get innerHTML() {
        return this._html;
      },
      set innerHTML(val) {
        for (const old of this._elements) old.isConnected = false;
        this._html = String(val || '');
        this._elements = parseElementsFromHTML(this._html, this);
        // Handle dynamic select innerHTML updates like #bgm-source-select
        for (const el of this._elements) {
          if (el.tagName === 'SELECT') {
            let selHTML = '';
            Object.defineProperty(el, 'innerHTML', {
              get() { return selHTML; },
              set(v) {
                selHTML = String(v || '');
                const parsed = parseElementsFromHTML(`<select>${selHTML}</select>`, this);
                const innerSel = parsed[0];
                if (innerSel) {
                  el._options = innerSel._options;
                  el._hasSelectedOption = innerSel._hasSelectedOption;
                  if (el._options.length > 0) {
                    el.value = innerSel._hasSelectedOption ? innerSel.value : el._options[0].value;
                  }
                }
              },
              configurable: true,
            });
          } else if (el.tagName === 'DIV') {
            let divHTML = '';
            Object.defineProperty(el, 'innerHTML', {
              get() { return divHTML; },
              set(v) {
                divHTML = String(v || '');
                const parsed = parseElementsFromHTML(divHTML, box);
                for (const old of el._subElements || []) old.isConnected = false;
                el._subElements = parsed;
                // Replace inside box._elements
                box._elements = box._elements.filter((x) => !x._subParent || x._subParent !== el);
                for (const p of parsed) {
                  p._subParent = el;
                  box._elements.push(p);
                }
              },
              configurable: true,
            });
            el.querySelectorAll = (sel) => queryOnList(el._subElements || [], sel);
            el.querySelector = (sel) => queryOnList(el._subElements || [], sel)[0] || null;
          }
        }
      },
      querySelectorAll(sel) {
        return queryOnList(this._elements, sel);
      },
      querySelector(sel) {
        return queryOnList(this._elements, sel)[0] || null;
      },
    };
    containers.add(box);
    return box;
  }

  const createdAnchors = [];
  const doc = {
    activeElement: null,
    body: {
      appendChild() {},
    },
    createElement(tag) {
      const el = { tagName: String(tag).toUpperCase(), style: {}, click() { if (el.tagName === 'A') createdAnchors.push(el); }, remove() {} };
      return el;
    },
    getElementById(id) {
      for (const c of containers) {
        if (c.id === id) return c;
        for (const el of c._elements) {
          if (el.id === id) return el;
        }
      }
      return null;
    },
    querySelectorAll(sel) {
      const out = [];
      for (const c of containers) out.push(...queryOnList(c._elements, sel));
      return out;
    },
    querySelector(sel) {
      return doc.querySelectorAll(sel)[0] || null;
    },
  };

  return { doc, makeContainer, createdAnchors };
}

function flushMicrotasks() {
  return new Promise((resolve) => setTimeout(resolve, 0));
}

function loadAdminScraperContext({ apiImpl, fetchImpl, confirmResult = true, stateInit = {}, search = '?tab=bangumi' } = {}) {
  const start = appSource.indexOf('  // --- Admin Bangumi Scraper Center ---');
  const end = appSource.indexOf('  // --- Admin Cache & Settings Tab ---', start);
  assert.ok(start >= 0 && end > start, 'expected Admin Bangumi Scraper Center + Jobs boundaries');

  const { doc, makeContainer, createdAnchors } = createFakeDOM();
  const body = makeContainer('admin-tab-body');
  const modalSubhead = makeContainer('modal-subhead');
  const modalBody = makeContainer('modal-body');
  const modalFoot = makeContainer('modal-foot');

  const pollCalls = [];
  let stopPollCalls = 0;
  let lastModal = null;
  const toasts = [];
  const confirmCalls = [];
  const blobDownloads = [];
  const navigated = [];

  class FakeBlob {
    constructor(parts, opts) {
      this.parts = parts;
      this.opts = opts;
    }
  }

  const ctx = vm.createContext({
    currentUserId: () => ctx.state.auth.userId,
    localStorage: { getItem: () => null, setItem: () => {} },
    document: doc,
    location: { origin: 'http://127.0.0.1:25600', pathname: '/admin', search },
    URLSearchParams,
    window: {},
    history: { replaceState: (_state, _title, url) => { ctx.location.search = url.slice(url.indexOf('?')); } },
    formatScheduleSummary: () => '',
    state: Object.assign({
      auth: { userId: 'admin', isAdmin: true },
      adminTab: 'bangumi',
      bgmProxyProbeHTML: '',
      bgmAgentIncludeNsfw: false,
      taxonomies: { loaded: true },
      extSourceNames: {},
      extMetaGuideOpen: false,
      extMetaRepoDraft: null,
      extMetaBatchSubmitting: false,
      extMetaExportDraft: null,
    }, stateInit),
    esc: (v) => (v == null ? '' : String(v)
      .replace(/&/g, '&amp;')
      .replace(/</g, '&lt;')
      .replace(/>/g, '&gt;')
      .replace(/"/g, '&quot;')
      .replace(/'/g, '&#39;')),
    fmtBytes: (n) => `${Number(n || 0)} B`,
    fmtTime: (t) => t || '—',
    providerLabel: (p, wd = '') => (p === 'webdav' && wd ? `WebDAV · ${wd}` : (p === 'local' ? '本地 / SMB' : (p === 'union' ? '联合库' : (p === '115' ? '115 网盘' : (p || 'local'))))),
    pipelineStageLabel: (s) => String(s || ''),
    renderMaintJobRows: () => '',
    bindMaintCancelButtons: () => {},
    toast: (msg, kind = 'ok') => toasts.push({ msg, kind }),
    navigate: (path) => navigated.push(path),
    confirmModal: async (msg, opts) => {
      confirmCalls.push({ msg, opts });
      return typeof confirmResult === 'function' ? confirmResult() : confirmResult;
    },
    openModal: (opts) => {
      lastModal = opts;
      modalSubhead.innerHTML = opts.subheadHTML || '';
      modalBody.innerHTML = opts.bodyHTML || '';
      modalFoot.innerHTML = opts.footHTML || '';
      if (opts.onMount) opts.onMount(modalBody);
    },
    closeModal: () => {
      modalSubhead.innerHTML = '';
      modalBody.innerHTML = '';
      modalFoot.innerHTML = '';
    },
    schedulePoll: (fn, ms) => pollCalls.push({ fn, ms }),
    stopPolling: () => { stopPollCalls += 1; },
    api: apiImpl,
    fetch: fetchImpl,
    Blob: FakeBlob,
    URL: {
      createObjectURL: (b) => {
        blobDownloads.push(b);
        return 'blob:fake-url';
      },
      revokeObjectURL: () => {},
    },
    setTimeout: (fn, ms) => setTimeout(fn, ms).unref(),
    clearTimeout,
  });

  const dataToolsSource = extractAppJSSlice('  // --- Admin Metadata Data Tools Cards', '  // --- Admin Console (/admin) ---', appSource);
  const downloadSource = extractAppJSSlice('  async function startOfflineDownload(', '  function recoverUserContext(', appSource);
  const bangumiJobsSource = extractAppJSSlice('  // --- Admin Bangumi Scraper Center ---', '  // --- Admin Cache & Settings Tab ---', appSource);
  const exports = vm.runInContext(
    actionMenuSource + coverReextractSource + librariesSource + dataToolsSource + downloadSource + bangumiJobsSource + '\n({ renderAdminLibraries, renderAdminBangumi, paintAdminBangumi, renderAdminJobs, paintAdminJobs, openExtMetaSourceModal, openExtMetaAddSourceModal, openLibraryChainModal, openMappingExportPreviewModal });',
    ctx,
  );
  return {
    ...exports,
    ctx,
    doc,
    body,
    modalBody,
    modalFoot,
    pollCalls,
    getStopPollCalls: () => stopPollCalls,
    getLastModal: () => lastModal,
    toasts,
    confirmCalls,
    blobDownloads,
    createdAnchors,
    navigated,
  };
}

function sampleBangumiStatus() {
  return {
    totalSeries: 100,
    matchedCount: 80,
    pendingCount: 10,
    unmatchedCount: 10,
    nsfwCount: 4,
    showNsfw: false,
    proxyUrl: '',
    archive: { ready: true, subjectCount: 50000, updating: false },
    archiveSource: { source: 'zh_cn', customUrl: '' },
    archiveSchedule: { enabled: false, frequency: 'weekly', dayOfWeek: 4, timeOfDay: '06:00' },
  };
}

function sampleOverview(overrides = {}) {
  return Object.assign({
    recommendedRepoUrl: 'https://raw.githubusercontent.com/BlackMuseCode/mangaalpha-metadata-repo/main/repo.json',
    repos: [
      {
        id: 'repo-1',
        name: 'Community Open Metadata',
        url: 'https://raw.githubusercontent.com/BlackMuseCode/mangaalpha-metadata-repo/main/repo.json',
        repoVersion: 'v1.0',
        description: 'Open metadata sources',
        homepage: 'https://github.com/BlackMuseCode/mangaalpha-metadata-repo',
        enabled: true,
        lastSyncedAt: '2026-11-25T09:00:00Z',
        lastError: '',
      },
    ],
    sources: [
      {
        id: 'src-dict',
        repoId: 'repo-1',
        sourceKey: 'zh-tags',
        kind: 'tag_dictionary',
        schemaType: 'tag_translation_text_v1',
        name: '中文标签词典',
        downloadUrl: 'https://example.test/db.text.json.gz',
        enabled: true,
        ready: true,
        entryCount: 12000,
        fileSize: 1024000,
        autoUpdate: 'weekly',
        tagDisplayMode: 'zh',
        lastUpdatedAt: '2026-11-25T09:05:00Z',
        lastError: '',
      },
      {
        id: 'src-sqlite-1',
        repoId: 'repo-1',
        sourceKey: 'open-gallery',
        kind: 'offline_sqlite',
        schemaType: 'gallery_v1',
        name: '通用离线图库 A',
        downloadUrl: 'https://example.test/gallery.sqlite.zst',
        localPath: '/data/metadata/gallery.sqlite',
        tagDictSourceId: 'src-dict',
        tagDisplayMode: 'zh',
        autoUpdate: 'manual',
        onlineApiUrl: '',
        onlineEnabled: false,
        enabled: true,
        ready: true,
        entryCount: 450000,
        fileSize: 52428800,
        lastUpdatedAt: '2026-11-25T09:10:00Z',
        lastError: '',
      },
      {
        id: 'src-bgm-zh',
        repoId: 'repo-1',
        sourceKey: 'bgm-zh',
        kind: 'bangumi_archive',
        schemaType: 'bangumi_archive',
        name: 'Bangumi 中文增强库',
        enabled: true,
        ready: true,
        entryCount: 50000,
        autoUpdate: 'weekly',
        tagDisplayMode: 'zh',
      },
    ],
    libraryChains: {
      'lib-1': ['src-sqlite-1'],
    },
    activeSyncs: [],
    onlineEnrichStatus: {
      running: false,
      circuitOpen: false,
      cooldownUntil: '',
      processed: 0,
      matched: 0,
      failed: 0,
      lastError: '',
    },
  }, overrides);
}

const sampleLibraries = [
  { id: 'lib-1', name: '本地漫画库', providerType: 'local', enabled: true },
  { id: 'lib-2', name: 'WebDAV 书库', providerType: 'webdav', enabled: true },
  { id: 'lib-union', name: '联合书库', providerType: 'union', enabled: true },
  { id: 'lib-member', name: '联合子库', providerType: 'local', unionParentId: 'lib-union', enabled: false },
  { id: 'lib-hidden', name: '已隐藏独立库', providerType: 'local', enabled: false },
];

test('recommended repo pre-fill populates input without auto-submitting, then subscribes on confirm', async () => {
  const requests = [];
  const h = loadAdminScraperContext({
    apiImpl: async (url, opts = {}) => {
      requests.push([url, opts.method || 'GET', opts.body ? JSON.parse(JSON.stringify(opts.body)) : null]);
      if (url === '/admin/api/bangumi/status') return sampleBangumiStatus();
      if (url.startsWith('/admin/api/bangumi/runs')) return [];
      if (url === '/admin/api/libraries') return sampleLibraries;
      if (url.startsWith('/admin/api/bangumi/tracker')) return {};
      if (url === '/admin/api/metadata/overview') return sampleOverview({ repos: [] });
      if (url.startsWith('/admin/api/pipelines')) return [];
      if (url.startsWith('/admin/api/scans')) return [];
      if (url.startsWith('/admin/api/cover-jobs')) return [];
      if (url.startsWith('/admin/api/maintenance-jobs')) return [];
      if (url === '/admin/api/metadata/scrape-runs') return [];
      return {};
    },
  });

  h.paintAdminBangumi(h.body, sampleBangumiStatus(), sampleLibraries, {}, sampleOverview({ repos: [] }));
  assert.equal(h.pollCalls.length, 0, 'idle page must not schedule polling');
  assert.ok(h.getStopPollCalls() >= 1, 'idle page must call stopPolling');

  const repoInput = h.doc.getElementById('extmeta-repo-url');
  const fillBtn = h.doc.getElementById('extmeta-repo-fill-rec');
  const subBtn = h.doc.getElementById('extmeta-repo-subscribe-btn');

  assert.equal(repoInput.value, '');
  fillBtn.onclick();
  assert.equal(
    repoInput.value,
    'https://raw.githubusercontent.com/BlackMuseCode/mangaalpha-metadata-repo/main/repo.json',
  );
  assert.equal(requests.length, 0, 'filling recommended URL must NOT auto-submit');

  await subBtn.onclick();
  assert.deepEqual(requests[0], [
    '/admin/api/metadata/repos',
    'POST',
    { url: 'https://raw.githubusercontent.com/BlackMuseCode/mangaalpha-metadata-repo/main/repo.json' },
  ]);
});

test('source config modal, custom source creation, and sync invoke exact API contracts', async () => {
  const requests = [];
  const h = loadAdminScraperContext({
    apiImpl: async (url, opts = {}) => {
      requests.push([url, opts.method || 'GET', opts.body ? JSON.parse(JSON.stringify(opts.body)) : null]);
      if (url === '/admin/api/bangumi/status') return sampleBangumiStatus();
      if (url.startsWith('/admin/api/bangumi/runs')) return [];
      if (url === '/admin/api/libraries') return sampleLibraries;
      if (url.startsWith('/admin/api/bangumi/tracker')) return {};
      if (url === '/admin/api/metadata/overview') return sampleOverview();
      if (url.startsWith('/admin/api/pipelines')) return [];
      if (url.startsWith('/admin/api/scans')) return [];
      if (url.startsWith('/admin/api/cover-jobs')) return [];
      if (url.startsWith('/admin/api/maintenance-jobs')) return [];
      if (url === '/admin/api/metadata/scrape-runs') return [];
      return {};
    },
  });

  h.paintAdminBangumi(h.body, sampleBangumiStatus(), sampleLibraries, {}, sampleOverview());

  // 1. Edit existing source config
  const editBtns = h.body.querySelectorAll('button[data-extmeta-src-edit="src-sqlite-1"]');
  assert.equal(editBtns.length, 1);
  editBtns[0].onclick();

  const emsImportCovers = h.doc.getElementById('ems-import-covers');
  assert.ok(emsImportCovers, 'offline_sqlite edit modal must show #ems-import-covers');
  assert.equal(emsImportCovers.checked, false, 'importCovers defaults to false when unset');
  assert.match(h.modalBody.innerHTML, /匹配时同时导入内嵌封面到本地/);
  assert.match(h.modalBody.innerHTML, /开启后将命中作品的内嵌封面复制到本地缓存，后续删除或替换源库不影响已导入封面。/);
  assert.doesNotMatch(h.modalBody.innerHTML, /原图不压缩/);
  assert.doesNotMatch(h.modalBody.innerHTML, /默认不选/);

  h.doc.getElementById('ems-enabled').checked = false;
  h.doc.getElementById('ems-tag-dict').value = 'src-dict';
  h.doc.getElementById('ems-tag-mode').value = 'bilingual';
  h.doc.getElementById('ems-auto-update').value = 'weekly';
  h.doc.getElementById('ems-local-path').value = '/data/metadata/custom.sqlite';
  h.doc.getElementById('ems-download-url').value = 'https://example.test/v2.sqlite.zst';
  h.doc.getElementById('ems-online-url').value = 'https://api.example.test/lookup';
  h.doc.getElementById('ems-online-enabled').checked = true;
  emsImportCovers.checked = true;
  await h.doc.getElementById('ems-save-btn').onclick();

  assert.deepEqual(requests[0], [
    '/admin/api/metadata/sources/src-sqlite-1',
    'PUT',
    {
      enabled: false,
      tagDictSourceId: 'src-dict',
      tagDisplayMode: 'bilingual',
      autoUpdate: 'weekly',
      localPath: '/data/metadata/custom.sqlite',
      downloadUrl: 'https://example.test/v2.sqlite.zst',
      onlineApiUrl: 'https://api.example.test/lookup',
      onlineEnabled: true,
      importCovers: true,
    },
  ]);

  // 2. Add custom source
  requests.length = 0;
  h.doc.getElementById('extmeta-source-add-btn').onclick();
  const emasImportCovers = h.doc.getElementById('emas-import-covers');
  assert.ok(emasImportCovers, 'add source modal must show #emas-import-covers for offline_sqlite');
  assert.equal(emasImportCovers.checked, true);
  assert.equal(emasImportCovers.indeterminate, true, 'cover import is decided by the detected schema');
  assert.match(h.modalBody.innerHTML, /匹配时同时导入内嵌封面到本地/);
  assert.doesNotMatch(h.modalBody.innerHTML, /原图不压缩/);
  assert.doesNotMatch(h.modalBody.innerHTML, /默认不选/);

  const schema = h.doc.getElementById('emas-schema');
  schema.value = 'komga_sqlite_v1';
  schema.onchange();
  assert.equal(emasImportCovers.checked, true);
  assert.equal(emasImportCovers.indeterminate, false);
  emasImportCovers.checked = false;
  emasImportCovers.onchange();
  schema.value = 'gallery_v1';
  schema.onchange();
  schema.value = 'komga_sqlite_v1';
  schema.onchange();
  assert.equal(emasImportCovers.checked, false);

  h.doc.getElementById('emas-name').value = '本地单表源';
  h.doc.getElementById('emas-kind').value = 'offline_sqlite';
  h.doc.getElementById('emas-schema').value = 'mangaalpha_meta_v1';
  h.doc.getElementById('emas-download-url').value = 'https://example.test/meta.sqlite.zst';
  h.doc.getElementById('emas-local-path').value = '/data/meta.sqlite';
  h.doc.getElementById('emas-online-url').value = '';
  h.doc.getElementById('emas-tag-dict').value = 'src-dict';
  h.doc.getElementById('emas-tag-mode').value = 'zh';
  h.doc.getElementById('emas-auto-update').value = 'monthly';
  h.doc.getElementById('emas-enabled').checked = true;
  await h.doc.getElementById('emas-create-btn').onclick();

  assert.deepEqual(requests[0], [
    '/admin/api/metadata/sources',
    'POST',
    {
      name: '本地单表源',
      kind: 'offline_sqlite',
      schemaType: 'mangaalpha_meta_v1',
      downloadUrl: 'https://example.test/meta.sqlite.zst',
      localPath: '/data/meta.sqlite',
      onlineApiUrl: '',
      tagDictSourceId: 'src-dict',
      tagDisplayMode: 'zh',
      autoUpdate: 'monthly',
      enabled: true,
      importCovers: false,
    },
  ]);

  // 3. Force sync
  requests.length = 0;
  const syncBtns = h.body.querySelectorAll('button[data-extmeta-src-sync="src-sqlite-1"]');
  const forceBtn = syncBtns.find((b) => b.getAttribute('data-force') === 'true');
  assert.ok(forceBtn);
  await forceBtn.onclick();
  assert.deepEqual(requests[0], [
    '/admin/api/metadata/sources/src-sqlite-1/sync',
    'POST',
    { force: true },
  ]);

  const autoOverview = sampleOverview();
  const autoSource = autoOverview.sources.find((source) => source.id === 'src-sqlite-1');
  Object.assign(autoSource, { schemaType: 'auto', importCoversAuto: true });
  const paintAuto = () => h.paintAdminBangumi(h.body, sampleBangumiStatus(), sampleLibraries, {}, autoOverview);
  const editAuto = () => h.body.querySelector('button[data-extmeta-src-edit="src-sqlite-1"]').onclick();
  paintAuto();
  editAuto();
  assert.equal(h.doc.getElementById('ems-import-covers').indeterminate, true);
  requests.length = 0;
  await h.doc.getElementById('ems-save-btn').onclick();
  assert.equal(Object.hasOwn(requests[0][2], 'importCovers'), false);

  paintAuto();
  editAuto();
  const autoCovers = h.doc.getElementById('ems-import-covers');
  autoCovers.checked = false;
  autoCovers.onchange();
  requests.length = 0;
  await h.doc.getElementById('ems-save-btn').onclick();
  assert.equal(requests[0][2].importCovers, false);

  paintAuto();
  const autoEnabled = h.body.querySelector('input[data-extmeta-src-toggle="src-sqlite-1"]');
  autoEnabled.checked = false;
  requests.length = 0;
  await autoEnabled.onchange();
  assert.equal(Object.hasOwn(requests[0][2], 'importCovers'), false);
});

test('library priority chain modal reorders sources and saves ordered sourceIds', async () => {
  const requests = [];
  const h = loadAdminScraperContext({
    apiImpl: async (url, opts = {}) => {
      requests.push([url, opts.method || 'GET', opts.body ? JSON.parse(JSON.stringify(opts.body)) : null]);
      if (url === '/admin/api/bangumi/status') return sampleBangumiStatus();
      if (url.startsWith('/admin/api/bangumi/runs')) return [];
      if (url === '/admin/api/libraries') return sampleLibraries;
      if (url.startsWith('/admin/api/bangumi/tracker')) return {};
      if (url === '/admin/api/metadata/overview') return sampleOverview();
      if (url.startsWith('/admin/api/pipelines')) return [];
      if (url.startsWith('/admin/api/scans')) return [];
      if (url.startsWith('/admin/api/cover-jobs')) return [];
      if (url.startsWith('/admin/api/maintenance-jobs')) return [];
      if (url === '/admin/api/metadata/scrape-runs') return [];
      return {};
    },
  });

  h.paintAdminBangumi(h.body, sampleBangumiStatus(), sampleLibraries, {}, sampleOverview());

  assert.equal(h.body.querySelectorAll('input[data-extmeta-export-lib="lib-union"]').length, 1);
  assert.equal(h.body.querySelectorAll('input[data-extmeta-export-lib="lib-member"]').length, 0);
  assert.match(h.body.innerHTML, /已隐藏独立库[\s\S]*已隐藏/);

  await h.renderAdminLibraries(h.body);
  assert.equal(h.body.querySelectorAll('button[data-lib-chain-edit="lib-union"]').length, 1);
  assert.equal(h.body.querySelectorAll('button[data-lib-chain-edit="lib-member"]').length, 0);

  requests.length = 0;
  const editUnionBtn = h.body.querySelector('button[data-lib-chain-edit="lib-union"]');
  assert.ok(editUnionBtn);
  editUnionBtn.onclick();
  const unionSrcCb = h.modalBody.querySelector('input[data-mchain-id="src-sqlite-1"]');
  assert.ok(unionSrcCb);
  unionSrcCb.checked = true;
  unionSrcCb.onchange();
  await h.doc.getElementById('mchain-save').onclick();
  assert.deepEqual(requests[0], [
    '/admin/api/libraries/lib-union/metadata-sources',
    'PUT',
    { sourceIds: ['src-sqlite-1'] },
  ]);

  await flushMicrotasks();
  requests.length = 0;
  const editChainBtn = h.body.querySelector('button[data-lib-chain-edit="lib-1"]');
  assert.ok(editChainBtn);
  editChainBtn.onclick();

  // Currently selected: ['src-sqlite-1']. Check 'bangumi' then move it up to #1.
  // Duplicate bangumi_archive market sources like 'src-bgm-zh' must NOT appear in the chain modal.
  assert.equal(h.modalBody.querySelector('input[data-mchain-id="src-bgm-zh"]'), null);
  const bgmCb = h.modalBody.querySelector('input[data-mchain-id="bangumi"]');
  assert.ok(bgmCb);
  bgmCb.checked = true;
  bgmCb.onchange();

  const moveUpBtn = h.modalBody.querySelectorAll('button[data-mchain-move="bangumi"]')
    .find((b) => b.getAttribute('data-dir') === '-1');
  assert.ok(moveUpBtn);
  moveUpBtn.onclick();

  await h.doc.getElementById('mchain-save').onclick();
  assert.deepEqual(requests[0], [
    '/admin/api/libraries/lib-1/metadata-sources',
    'PUT',
    { sourceIds: ['bangumi', 'src-sqlite-1'] },
  ]);
});

test('source sync progress polls while running and stops when idle', async () => {
  const requests = [];
  const h = loadAdminScraperContext({
    apiImpl: async (url, opts = {}) => {
      requests.push([url, opts.method || 'GET', opts.body ? JSON.parse(JSON.stringify(opts.body)) : null]);
      if (url === '/admin/api/bangumi/status') return sampleBangumiStatus();
      if (url.startsWith('/admin/api/bangumi/runs')) return [];
      if (url === '/admin/api/libraries') return sampleLibraries;
      if (url.startsWith('/admin/api/bangumi/tracker')) return {};
      if (url === '/admin/api/metadata/overview') return sampleOverview();
      if (url.startsWith('/admin/api/pipelines')) return [];
      if (url.startsWith('/admin/api/scans')) return [];
      if (url.startsWith('/admin/api/cover-jobs')) return [];
      if (url.startsWith('/admin/api/maintenance-jobs')) return [];
      if (url === '/admin/api/metadata/scrape-runs') return [];
      return {};
    },
  });

  // Active sync triggers polling & displays progress bar
  const runningOverview = sampleOverview({
    activeSyncs: [{
      jobId: 'sync-1',
      sourceId: 'src-sqlite-1',
      status: 'running',
      phase: 'building_sidecar',
      downloadedBytes: 512,
      totalBytes: 1024,
      indexedEntries: 1200,
      error: '',
    }],
  });
  h.paintAdminBangumi(h.body, sampleBangumiStatus(), sampleLibraries, {}, runningOverview);
  assert.equal(h.pollCalls.length, 1, 'active sync must schedule polling');
  assert.match(h.body.innerHTML, /building_sidecar/);
  assert.match(h.body.innerHTML, /50%/);

  const stopBefore = h.getStopPollCalls();
  h.paintAdminBangumi(h.body, sampleBangumiStatus(), sampleLibraries, {}, sampleOverview());
  assert.equal(h.pollCalls.length, 1, 'idle repaint must not add new poll timer');
  assert.ok(h.getStopPollCalls() > stopBefore, 'idle repaint must stop polling');
});

test('paintAdminBangumi aligns with backend ov.syncs, indexed, ov.onlineEnrich cooldown, and scrapeRuns target names', async () => {
  const h = loadAdminScraperContext({
    apiImpl: async () => ({}),
  });

  // 1. Backend canonical ov.syncs (with `indexed`) + ov.onlineEnrich (status: 'cooldown', circuitOpen: true, cooldownUntil)
  const cooldownOverview = sampleOverview({
    activeSyncs: undefined,
    onlineEnrichStatus: undefined,
    syncs: [{
      id: 'sync-canonical-1',
      sourceId: 'src-sqlite-1',
      status: 'running',
      phase: 'indexing',
      downloadedBytes: 512,
      totalBytes: 1024,
      indexed: 4321,
    }],
    onlineEnrich: {
      runId: 'scrape-1',
      status: 'cooldown',
      circuitOpen: true,
      total: 12,
      processed: 4,
      matched: 3,
      failed: 1,
      httpStatus: 429,
      cooldownUntil: '2026-11-25T10:30:00Z',
      lastError: 'HTTP 429 Too Many Requests',
    },
  });
  const runsPayload = {
    runs: [{
      id: 'run-union-1',
      libraryId: 'lib-union',
      mode: 'incremental',
      status: 'completed',
      totalSeries: 10,
      processedSeries: 10,
      matchedCount: 9,
      unmatchedCount: 1,
      skippedCount: 0,
      startedAt: '2026-11-25T10:00:00Z',
    }],
  };
  h.paintAdminBangumi(h.body, sampleBangumiStatus(), sampleLibraries, {}, cooldownOverview);
  assert.equal(h.pollCalls.length, 1, 'canonical syncs & onlineEnrich cooldown must trigger polling');
  assert.equal(h.pollCalls[0].ms, 2200);
  assert.match(h.body.innerHTML, /建索引中/);
  assert.match(h.body.innerHTML, /50%/);
  assert.match(h.body.innerHTML, /已建索引 4,321 条/);
  assert.match(h.body.innerHTML, /在线补全已熔断保护/);
  assert.match(h.body.innerHTML, /已处理 4 \/ 12 · 命中 3 · 失败 1/);
  assert.match(h.body.innerHTML, /HTTP 429/);
  assert.match(h.body.innerHTML, /冷却至：2026-11-25T10:30:00Z/);
  assert.match(h.body.innerHTML, /HTTP 429 Too Many Requests/);
  assert.equal(h.doc.getElementById('extmeta-runs-card'), null, 'scrape runs card moved to background jobs tab');
  const bangumiDOM = parseRenderedHTML(h.body.innerHTML);
  assert.equal(
    bangumiDOM.findAll((el) => (el.tag === 'h3' || el.tag === 'summary') && /刮削(?:任务|记录|历史)/.test(normText(el.textContent))).length,
    0,
    'metadata scraper page must not render any scrape runs section regardless of element id',
  );
  assert.doesNotMatch(h.body.innerHTML, /run-1/);

  // Scrape run target names and union_refresh scan badge render on paintAdminJobs
  h.paintAdminJobs(
    h.body,
    [],
    [{
      id: 'scan-union-1',
      libraryId: 'lib-union',
      libraryName: '联合书库',
      providerType: 'union',
      triggerType: 'union_refresh',
      status: 'completed',
      seriesSeen: 20,
      booksSeen: 50,
    }],
    [],
    [],
    [],
    runsPayload,
    sampleLibraries,
  );
  assert.match(h.body.innerHTML, /<strong>联合书库<\/strong>\s*<span class="badge">联合库<\/span>/);
  const jobsDOM = parseRenderedHTML(h.body.innerHTML);
  const scansCard = jobsDOM.find((el) => el.attrs.get('id') === 'job-sec-scans');
  assert.ok(scansCard, 'background jobs must render #job-sec-scans');
  const unionRefreshBadges = scansCard.findAll(
    (el) => el.tag === 'span' && el.hasClass('badge') && normText(el.textContent) === '合并刷新',
  );
  assert.equal(unionRefreshBadges.length, 1, 'union_refresh scan job must keep its 合并刷新 badge');
  assert.match(normText(scansCard.textContent), /合并系列 20 · 单册 50/);

  // 2. Pure backend OnlineStatus cooldown (only status === 'cooldown', no circuitOpen/running/matched/failed) + syncing without phase
  const pureBackendCooldown = sampleOverview({
    activeSyncs: undefined,
    onlineEnrichStatus: undefined,
    syncs: [{
      id: 'sync-canonical-2',
      sourceId: 'src-sqlite-1',
      status: 'running',
      downloadedBytes: 256,
      totalBytes: 1024,
      indexed: 100,
    }],
    onlineEnrich: {
      status: 'cooldown',
      total: 8,
      processed: 2,
      httpStatus: 429,
      cooldownUntil: '2026-11-25T10:35:00Z',
    },
  });
  h.paintAdminBangumi(h.body, sampleBangumiStatus(), sampleLibraries, {}, pureBackendCooldown);
  assert.equal(h.pollCalls.length, 2, 'pure backend onlineEnrich cooldown must trigger polling');
  assert.match(h.body.innerHTML, /同步状态：同步中/);
  assert.match(h.body.innerHTML, /在线补全已熔断保护/);
  assert.match(h.body.innerHTML, /已处理 2 \/ 8/);

  // 3. Pure idle backend overview must not render enrich banner or poll
  const stopBefore = h.getStopPollCalls();
  h.paintAdminBangumi(h.body, sampleBangumiStatus(), sampleLibraries, {}, sampleOverview({
    activeSyncs: undefined,
    onlineEnrichStatus: undefined,
    syncs: [],
    onlineEnrich: { status: 'idle', total: 0, processed: 0 },
  }));
  assert.equal(h.pollCalls.length, 2, 'idle canonical overview must not schedule polling');
  assert.ok(h.getStopPollCalls() > stopBefore, 'idle canonical overview must stop polling');
  assert.doesNotMatch(h.body.innerHTML, /extmeta-enrich-banner/);
  const idleDOM = parseRenderedHTML(h.body.innerHTML);
  assert.doesNotMatch(normText(idleDOM.textContent), /在线补全已熔断保护|在线补全进行中|冷却至：/);
});

test('sanitized mapping export defaults includeNsfw=false and invokes preview:true before download', async () => {
  const requests = [];
  const previewPayload = {
    count: 2,
    excludedNsfw: 5,
    skippedPrivacy: 1,
    sample: [
      {
        schema: 'mangaalpha_mapping_v1',
        key: '水星领航员',
        rawKey: 'ARIA',
        author: '天野梢',
        targetSource: 'bangumi',
        targetId: '539',
        isNsfw: false,
        origin: 'manual',
      },
      {
        schema: 'mangaalpha_mapping_v1',
        key: '魔法少女',
        rawKey: 'Mahou Shoujo',
        author: '作者A',
        targetSource: 'mangaalpha_meta_v1',
        targetId: 'm-1',
        isNsfw: false,
        origin: 'agent',
      },
    ],
    ndjson: '{"schema":"mangaalpha_mapping_v1","key":"水星领航员","targetSource":"bangumi","targetId":"539"}\n',
  };

  const h = loadAdminScraperContext({
    apiImpl: async (url, opts = {}) => {
      requests.push([url, opts.method || 'GET', opts.body ? JSON.parse(JSON.stringify(opts.body)) : null]);
      if (url === '/admin/api/metadata/mappings/export') return previewPayload;
      return {};
    },
  });

  h.paintAdminBangumi(h.body, sampleBangumiStatus(), sampleLibraries, {}, sampleOverview());

  const includeNsfwCb = h.doc.getElementById('extmeta-export-include-nsfw');
  assert.equal(includeNsfwCb.checked, false, 'includeNsfw must default to unchecked');

  const originCbs = h.body.querySelectorAll('input[data-extmeta-export-origin]');
  const checkedOrigins = originCbs.filter((c) => c.checked).map((c) => c.value);
  assert.deepEqual(checkedOrigins, ['manual', 'agent']);

  await h.doc.getElementById('extmeta-export-preview-btn').onclick();
  assert.deepEqual(requests[0], [
    '/admin/api/metadata/mappings/export',
    'POST',
    {
      libraryIds: [],
      origins: ['manual', 'agent'],
      includeNsfw: false,
      preview: true,
    },
  ]);

  assert.match(h.modalBody.innerHTML, /可导出脱敏条数：2/);
  assert.match(h.modalBody.innerHTML, /已排除 NSFW：5/);
  assert.match(h.modalBody.innerHTML, /水星领航员/);

  await h.doc.getElementById('extmeta-export-download-btn').onclick();
  assert.equal(h.blobDownloads.length, 1);
  assert.equal(h.createdAnchors.length, 1);
  assert.equal(h.createdAnchors[0].download, 'mangaalpha-mappings.ndjson');
});

test('series match modal switches to ready external source, queries candidates, binds, and unbinds', async () => {
  const modalStart = appSource.indexOf('  // --- Bangumi Match Modal ---');
  const modalEnd = appSource.indexOf('  // --- Metadata Edit Modal ---', modalStart);
  const detailStart = appSource.indexOf('  // --- Series Detail View (/series/:id) ---');
  assert.ok(detailStart >= 0 && modalStart > detailStart && modalEnd > modalStart);

  const requests = [];
  const { doc, makeContainer } = createFakeDOM();
  const pageContent = makeContainer('page-content');
  const modalSubhead = makeContainer('modal-subhead');
  const modalBody = makeContainer('modal-body');
  const modalFoot = makeContainer('modal-foot');
  let detailRenders = 0;

  const ctx = vm.createContext({
    document: doc,
    location: { origin: 'http://127.0.0.1:25600', pathname: '/series/ser-1', search: '' },
    routeSeq: 1,
    state: {
      auth: { userId: 'admin', isAdmin: true },
      coverVer: 1,
      taxonomies: { loaded: true },
      extSourceNames: {},
    },
    isAdminUser: () => true,
    renderShell: () => { detailRenders += 1; },
    providerLabel: (p) => p || 'local',
    renderSeriesTrackerBadge: () => '',
    renderMaintJobRows: () => '',
    loadSeriesVersions: () => {},
    loadSeriesCollectionsBar: () => {},
    bindMaintCancelButtons: () => {},
    openMetadataEditModal: () => {},
    openAddSeriesToCollectionModal: () => {},
    openAddBookToReadListModal: () => {},
    schedulePoll: () => {},
    stopPolling: () => {},
    fmtBytes: (n) => `${n} B`,
    esc: (v) => (v == null ? '' : String(v)
      .replace(/&/g, '&amp;')
      .replace(/</g, '&lt;')
      .replace(/>/g, '&gt;')
      .replace(/"/g, '&quot;')
      .replace(/'/g, '&#39;')),
    toast: () => {},
    confirmModal: async () => true,
    openModal: (opts) => {
      modalSubhead.innerHTML = opts.subheadHTML || '';
      modalBody.innerHTML = opts.bodyHTML || '';
      modalFoot.innerHTML = opts.footHTML || '';
      const coverStart = doc.getElementById('cover-start');
      if (coverStart && !coverStart.classList) coverStart.classList = { toggle() {} };
      if (opts.onMount) opts.onMount(modalBody);
    },
    closeModal: () => {},
    api: async (url, opts = {}) => {
      requests.push([url, opts.method || 'GET', opts.body ? JSON.parse(JSON.stringify(opts.body)) : null]);
      if (url === '/admin/api/metadata/overview') {
        return sampleOverview();
      }
      if (url.split('?')[0] === '/admin/api/series/ser-1/detail') {
        return detail;
      }
      if (url.startsWith('/admin/api/maintenance-jobs')) {
        return [];
      }
      if (url.startsWith('/admin/api/series/ser-1/bangumi/candidates')) {
        return { parsed: { candidates: ['测试作品'] }, candidates: [] };
      }
      if (url.startsWith('/admin/api/series/ser-1/metadata/candidates')) {
        return {
          sourceId: 'src-sqlite-1',
          query: 'https://gallery.example.test/g/12345/abc/',
          candidates: [
            {
              sourceId: 'src-sqlite-1',
              entryId: '12345',
              title: '测试外部条目',
              titleAlt: 'Test External Work',
              authors: ['画师甲'],
              category: 'Non-H',
              tags: ['中文译名标签', '全彩'],
              summary: '外部条目的简介内容',
              coverUrl: 'https://cdn.example.test/thumb/12345.jpg',
              rating: 4.7,
              isNsfw: false,
              score: 0.96,
              matchReason: 'exact_id',
            },
          ],
        };
      }
      return {};
    },
  });

  const { paintSeriesDetail, openBangumiMatchModal } = vm.runInContext(
    actionMenuSource + extractAppJSSlice('  // --- Series Detail View (/series/:id) ---', '  // --- Metadata Edit Modal ---', appSource) + '\n({ paintSeriesDetail, openBangumiMatchModal });',
    ctx,
  );

  const detail = {
    series: { id: 'ser-1', oneshot: false, booksCount: 2, booksReadCount: 0, booksInProgressCount: 0, metadata: { title: '测试作品', status: 'ONGOING', genres: [], tags: [], alternateTitles: [] } },
    rawMeta: { bgmSubjectId: 0, extSourceId: 'src-sqlite-1', extEntryId: '12345', matchOrigin: 'manual', authors: [] },
    originalName: '测试作品',
    relativePath: '测试作品',
    totalSize: '12 MB',
    library: { id: 'lib-1', name: '本地漫画库', providerType: 'local' },
    books: [],
    bookExtras: {},
  };

  // 1. Series detail shows the external source badge, and unbinding is available in the modal.
  paintSeriesDetail('ser-1', detail, []);
  assert.match(pageContent.innerHTML, /扩展源：/);
  assert.doesNotMatch(pageContent.innerHTML, /btn-clear-ext-meta/);
  const detailDOM = parseRenderedHTML(pageContent.innerHTML);
  const detailButtonLabels = detailDOM.findAll((el) => el.tag === 'button').map((el) => normText(el.textContent));
  assert.equal(
    detailButtonLabels.some((label) => /清除扩展|解除.*绑定|取消扩展/.test(label)),
    false,
    `series detail must not render an inline unbind button (found: ${JSON.stringify(detailButtonLabels)})`,
  );

  // 2. Match modal follows lib-1's chain (['src-sqlite-1']) by default, queries candidates, binds, and unbinds
  openBangumiMatchModal('ser-1', detail);
  await flushMicrotasks();

  const sourceWrap = doc.getElementById('bgm-source-switcher-wrap');
  const sourceSel = doc.getElementById('bgm-source-select');
  assert.equal(sourceWrap.style.display, '');
  assert.equal(sourceSel.value, 'src-sqlite-1');

  requests.length = 0;
  sourceSel.value = 'src-sqlite-1';
  doc.getElementById('bgm-search-q').value = 'https://gallery.example.test/g/12345/abc/';
  sourceSel.onchange();
  await flushMicrotasks();

  assert.equal(
    requests[0][0],
    '/admin/api/series/ser-1/metadata/candidates?sourceId=src-sqlite-1&q=https%3A%2F%2Fgallery.example.test%2Fg%2F12345%2Fabc%2F',
  );
  const candidatesHTML = doc.getElementById('bgm-candidates-box').innerHTML;
  const candImg = modalBody.querySelector('img');
  assert.ok(candImg, 'candidate cover img should exist');
  assert.equal(candImg.getAttribute('src'), '/admin/api/metadata/sources/src-sqlite-1/entries/12345/cover');
  assert.doesNotMatch(candidatesHTML, /\?u=/);
  assert.match(candidatesHTML, /中文译名标签/);
  assert.match(candidatesHTML, /匹配度 96%/);

  const bindBtn = modalBody.querySelector('button[data-bind-ext-entry="12345"]');
  assert.ok(bindBtn);
  await bindBtn.onclick();
  assert.deepEqual(requests[1], [
    '/admin/api/series/ser-1/metadata/bind',
    'POST',
    { sourceId: 'src-sqlite-1', entryId: '12345' },
  ]);
  assert.equal('origin' in requests[1][2], false, 'bind payload must not include origin');

  // 3. Modal unbind button in fresh open modal calls DELETE /metadata/bind
  openBangumiMatchModal('ser-1', detail);
  await flushMicrotasks();
  requests.length = 0;
  const clearModalBtn = doc.getElementById('extmeta-clear-btn');
  assert.ok(clearModalBtn);
  await clearModalBtn.onclick();
  assert.deepEqual(requests[0], ['/admin/api/series/ser-1/metadata/bind', 'DELETE', null]);
  assert.ok(detailRenders >= 2);
});

test('switching a 65-volume series to seven-column covers fills eight rows', async () => {
  const { doc, makeContainer } = createFakeDOM();
  const content = makeContainer('page-content');
  const books = Array.from({ length: 65 }, (_, i) => ({ id: `book-${i + 1}`, name: `卷 ${i + 1}` }));
  const bookRequests = [];
  const ctx = vm.createContext({
    document: doc,
    window: { innerWidth: 1440 },
    location: { pathname: '/series/wide' },
    routeSeq: 1,
    state: { auth: { userId: 'reader' }, coverVer: 1 },
    currentUserId: () => 'reader',
    isAdminUser: () => false,
    esc: (value) => String(value ?? ''),
    providerLabel: (value) => value,
    loadSeriesVersions: () => {},
    loadSeriesCollectionsBar: () => {},
    api: async (url) => {
      const params = new URLSearchParams(url.split('?')[1]);
      const offset = Number(params.get('booksOffset'));
      const limit = Number(params.get('booksLimit'));
      bookRequests.push([offset, limit]);
      return { books: books.slice(offset, offset + limit), hasMoreBooks: false };
    },
  });
  const gridSource = extractAppJSSlice('  function measureGridColumns(', '  function calcHomePosterVisibleCount(', appSource);
  const detailSource = extractAppJSSlice('  // --- Series Detail View (/series/:id) ---', '  // --- Bangumi Match Modal ---', appSource);
  vm.runInContext(actionMenuSource + gridSource + detailSource, ctx);
  ctx.paintSeriesDetail('wide', {
    series: { id: 'wide', booksCount: books.length, metadata: { title: '长篇' } },
    books: books.slice(0, 60), booksTotal: books.length, hasMoreBooks: true,
  }, []);
  const body = doc.getElementById('series-books-body');
  body.clientWidth = 1250;
  assert.equal(body.querySelectorAll('.volume-row').length, 60);
  assert.equal(body.querySelector('.series-books-cover-grid'), null);

  const switchTo = (mode) => content.querySelector(`button[data-books-view="${mode}"]`).onclick();
  switchTo('cover');
  assert.equal(body.querySelectorAll('.book-poster-card').length, 56);
  assert.deepEqual(bookRequests, []);
  switchTo('list');
  assert.equal(body.querySelectorAll('.volume-row').length, 60);
  switchTo('cover');
  await doc.getElementById('btn-books-load-more').onclick();
  assert.deepEqual(bookRequests, [[60, 5]]);
  assert.equal(body.querySelectorAll('.book-poster-card').length, 65);
  switchTo('list');
  switchTo('cover');
  assert.equal(body.querySelectorAll('.book-poster-card').length, 65);
});

test('app.css external metadata classes use theme variables without hardcoded colors', () => {
  const idx = cssSource.indexOf('/* External Metadata & Multi-Source Scraper UI */');
  assert.ok(idx >= 0, 'expected new CSS section in app.css');
  const addedCSS = cssSource.slice(idx);
  assert.doesNotMatch(addedCSS, /#[0-9a-fA-F]{3,8}\b|rgb\(|rgba\(/);

  const rootMatch = cssSource.match(/:root\s*\{([^}]*)\}/);
  const lightMatch = cssSource.match(/\[data-theme="light"\]\s*\{([^}]*)\}/);
  assert.ok(rootMatch && lightMatch, 'expected :root and [data-theme="light"] blocks');
  assert.match(rootMatch[1], /--warn-text\s*:/);
  const lightWarnMatch = lightMatch[1].match(/--warn-text\s*:\s*#([0-9a-fA-F]{6})\b/);
  assert.ok(lightWarnMatch, 'expected [data-theme="light"] to define high-contrast --warn-text hex');

  // Verify WCAG AA contrast (>= 4.5:1) of light-theme --warn-text on white #ffffff card background
  const hex = lightWarnMatch[1];
  const lin = (c) => {
    const s = parseInt(c, 16) / 255;
    return s <= 0.03928 ? s / 12.92 : ((s + 0.055) / 1.055) ** 2.4;
  };
  const lum = 0.2126 * lin(hex.slice(0, 2)) + 0.7152 * lin(hex.slice(2, 4)) + 0.0722 * lin(hex.slice(4, 6));
  const contrastOnWhite = 1.05 / (lum + 0.05);
  assert.ok(contrastOnWhite >= 4.5, `expected light --warn-text contrast >= 4.5 on #fff, got ${contrastOnWhite.toFixed(2)}`);

  for (const sel of ['.extmeta-warn-banner-body strong', '.extmeta-wal-warning', '.extmeta-local-wal-hint']) {
    const pos = cssSource.indexOf(sel);
    assert.ok(pos >= 0, `expected ${sel} rule`);
    const block = cssSource.slice(pos, cssSource.indexOf('}', pos) + 1);
    assert.match(block, /color:\s*var\(--warn-text\)/, `${sel} must use var(--warn-text)`);
  }
});

test('footer separator renders pure CSS circle using currentColor without middle-dot glyph', () => {
  assert.match(
    htmlSource,
    /<span id="site-footer-sep" class="site-footer-sep" hidden aria-hidden="true"><\/span>/,
  );
  assert.doesNotMatch(htmlSource, /id="site-footer-sep"[^>]*>·</);

  const sepRuleMatch = cssSource.match(/\.site-footer-sep\s*\{([^}]*)\}/);
  assert.ok(sepRuleMatch, 'expected .site-footer-sep rule in app.css');
  const ruleBody = sepRuleMatch[1];
  assert.match(ruleBody, /width:\s*3px/);
  assert.match(ruleBody, /height:\s*3px/);
  assert.match(ruleBody, /border-radius:\s*50%/);
  assert.match(ruleBody, /background:\s*currentColor/);
  assert.match(ruleBody, /opacity:\s*0\.72/);
});

test('copy unification removes engine-one and Mihon-style phrasing and orders scraper cards properly', () => {
  const h = loadAdminScraperContext({
    apiImpl: async () => ({}),
  });

  h.paintAdminBangumi(h.body, sampleBangumiStatus(), sampleLibraries, {}, sampleOverview());
  const html = h.body.innerHTML;

  // Forbidden legacy strings
  assert.doesNotMatch(html, /引擎一：/);
  assert.doesNotMatch(html, /Mihon\s*风格/);
  assert.doesNotMatch(appSource, /引擎一：/);
  assert.doesNotMatch(appSource, /Mihon\s*风格/);

  // Stat cards & filter dropdown unification
  assert.match(html, /<div class="k">已匹配<\/div>/);
  assert.match(html, /<div class="k">未匹配<\/div>/);
  assert.doesNotMatch(html, /<div class="k">已匹配 Bangumi<\/div>/);
  assert.doesNotMatch(html, /<div class="k">自动未命中<\/div>/);
  assert.match(appSource, /<option value="matched"[^>]*>已匹配<\/option>/);
  assert.match(appSource, /<option value="unmatched"[^>]*>未匹配<\/option>/);
  assert.match(appSource, /<div class="k">元数据已匹配<\/div><div class="v">/);

  // Docs retain Mihon client links while removing Mihon-style market phrasing
  for (const docPath of ['README.md', 'docs/ARCHITECTURE.md', 'docs/METADATA_SOURCES.md']) {
    const docText = readFileSync(docPath, 'utf8');
    assert.doesNotMatch(docText, /Mihon\s*风格/, `${docPath} must not contain Mihon 风格`);
  }
  const readmeText = readFileSync('README.md', 'utf8');
  assert.match(readmeText, /https:\/\/mihon\.app\//);

  const orderedMarkers = [
    'class="stat-grid stat-grid-4"', 'id="extmeta-guide-details"', 'id="extmeta-agent-card"',
    'id="bgm-nsfw-info-card"', '网络代理设置', '<h3>Bangumi 离线索引库</h3>',
    'id="extmeta-market-card"', 'id="extmeta-lib-export-card"', 'id="extmeta-duplicates-card"', 'id="extmeta-comicinfo-card"', 'id="extmeta-export-card"', 'id="bgm-oauth-app-box"',
  ];
  const positions = orderedMarkers.map((marker) => html.indexOf(marker));
  assert.ok(positions.every((pos, index) => pos >= 0 && (!index || pos > positions[index - 1])));
  assert.match(html, /<\/details>\s*<div class="card" id="extmeta-agent-card">/);
  assert.match(html, /<div class="grid-2" style="align-items:start">\s*<div class="card" id="bgm-nsfw-info-card">[\s\S]*?网络代理设置[\s\S]*?<\/div>\s*<\/div>\s*<div class="card">\s*<h3>Bangumi 离线索引库/);
  assert.match(html, /<a href="\/admin\?tab=libraries" data-nav[^>]+>前往书库管理 →<\/a>/);
  assert.match(html, /<details class="card" id="extmeta-export-card">\s*<summary>[\s\S]*?社区脱敏映射包导出[\s\S]*?<\/summary>[\s\S]*?前往社区仓库提 PR/);
  assert.equal(h.doc.getElementById('extmeta-export-card').open, false);
  assert.doesNotMatch(html, /启动批量自动刮削|书库多源顺延优先级链|extmeta-batch-card|extmeta-chains-card|extmeta-runs-card/);
  const scraperDOM = parseRenderedHTML(html);
  const scraperHeadings = scraperDOM
    .findAll((el) => el.tag === 'h3')
    .map((el) => normText(el.textContent));
  assert.deepEqual(scraperHeadings, [
    '使用 AI Agent 协助匹配未命中作品',
    'NSFW 分级识别与按账号隔离',
    '网络代理设置（Bangumi 与扩展元数据通用）',
    'Bangumi 离线索引库',
    '元数据市场与源管理',
    '书库刮削成果导出 / 转为离线源',
    '导出重复漫画排查日志 (.txt)',
    '批量打包导出 ComicInfo.xml (.zip)',
    'Bangumi 进度追踪器（全局 OAuth 应用配置）',
  ]);
  assert.equal(
    scraperDOM
      .findAll((el) => el.tag === 'button')
      .some((el) => /启动批量|全量重匹配|按新.*重匹配/.test(normText(el.textContent))),
    false,
    'scraper page must not expose moved batch scrape or rematch trigger buttons',
  );
  assert.ok(html.includes('/admin?tab=users') && html.includes('/account'));
  assert.equal(h.doc.getElementById('bgm-show-nsfw'), null);
  const nsfwInfoCard = scraperDOM.find((el) => el.attrs.get('id') === 'bgm-nsfw-info-card');
  assert.ok(nsfwInfoCard);
  assert.equal(
    nsfwInfoCard.findAll((el) => el.tag === 'input' && el.attrs.get('type') === 'checkbox').length,
    0,
    'NSFW info card must remain read-only without global toggle checkboxes',
  );
  assert.doesNotMatch(html, /原图不压缩|默认不选/);
});

test('market hides duplicate bangumi_archive sources and chain modal collapses Bangumi into single option', async () => {
  const h = loadAdminScraperContext({
    apiImpl: async (url) => url.endsWith('/libraries') ? sampleLibraries
      : url.endsWith('/metadata/overview') ? twoBgmOverview : {},
  });

  const twoBgmOverview = sampleOverview({
    sources: [
      ...sampleOverview().sources,
      {
        id: 'src-bgm-official',
        repoId: 'repo-1',
        sourceKey: 'bgm-official',
        kind: 'bangumi_archive',
        schemaType: 'bangumi_archive',
        name: 'Bangumi 官方归档源',
        enabled: true,
        ready: true,
        entryCount: 50000,
      },
    ],
  });

  h.paintAdminBangumi(h.body, sampleBangumiStatus(), sampleLibraries, {}, twoBgmOverview);

  const marketCardHTML = h.doc.getElementById('extmeta-market-card')
    ? h.body.innerHTML.slice(
      h.body.innerHTML.indexOf('id="extmeta-market-card"'),
      h.body.innerHTML.indexOf('id="extmeta-export-card"'),
    )
    : '';
  assert.match(marketCardHTML, /已配置扩展数据源（2）/);
  assert.match(marketCardHTML, /2 个已就绪/);
  assert.doesNotMatch(marketCardHTML, /Bangumi 中文增强库/);
  assert.doesNotMatch(marketCardHTML, /Bangumi 官方归档源/);
  assert.match(marketCardHTML, /中文标签词典/);
  assert.match(marketCardHTML, /通用离线图库 A/);

  // Priority chain edit modal only shows single 'bangumi' + offline_sqlite sources
  await h.renderAdminLibraries(h.body);
  const editChainBtn = h.body.querySelector('button[data-lib-chain-edit="lib-1"]');
  assert.ok(editChainBtn);
  editChainBtn.onclick();

  const chainCheckboxes = h.modalBody.querySelectorAll('input[data-mchain-id]');
  assert.deepEqual(
    chainCheckboxes.map((c) => c.getAttribute('data-mchain-id')),
    ['src-sqlite-1', 'bangumi'],
  );
  assert.match(h.modalBody.innerHTML, /内置 Bangumi 源/);
  assert.doesNotMatch(h.modalBody.innerHTML, /Bangumi 中文增强库/);
  assert.doesNotMatch(h.modalBody.innerHTML, /Bangumi 官方归档源/);
});

test('unified scrape runs table merges, deduplicates, sorts descending, and cancels both engines', async () => {
  const requests = [];
  const h = loadAdminScraperContext({
    apiImpl: async (url, opts = {}) => {
      requests.push([url, opts.method || 'GET']);
      if (url === '/admin/api/bangumi/status') return sampleBangumiStatus();
      if (url.startsWith('/admin/api/bangumi/runs')) return [];
      if (url === '/admin/api/libraries') return sampleLibraries;
      if (url.startsWith('/admin/api/bangumi/tracker')) return {};
      if (url === '/admin/api/metadata/overview') return sampleOverview();
      if (url.startsWith('/admin/api/pipelines')) return [];
      if (url.startsWith('/admin/api/scans')) return [];
      if (url.startsWith('/admin/api/cover-jobs')) return [];
      if (url.startsWith('/admin/api/maintenance-jobs')) return [];
      if (url === '/admin/api/metadata/scrape-runs') return [];
      return {};
    },
  });

  const extRuns = [
    {
      id: 'ext-run-online',
      libraryId: 'lib-1',
      mode: 'retry_unmatched',
      allowOnline: true,
      status: 'running',
      totalSeries: 20,
      processedSeries: 5,
      matchedCount: 4,
      unmatchedCount: 1,
      skippedCount: 0,
      currentSeries: '正在刮削作品 A',
      startedAt: '2026-11-25T11:00:00Z',
    },
    {
      id: 'dup-run-id',
      libraryId: 'lib-2',
      mode: 'incremental',
      allowOnline: false,
      status: 'success',
      totalSeries: 10,
      processedSeries: 10,
      matchedCount: 8,
      unmatchedCount: 2,
      skippedCount: 0,
      startedAt: '2026-11-25T09:00:00Z',
    },
  ];
  const bgmRuns = [
    {
      id: 'bgm-run-active',
      libraryId: '',
      libraryName: '',
      mode: 'incremental',
      status: 'running',
      totalSeries: 40,
      processedSeries: 10,
      matchedCount: 9,
      unmatchedCount: 1,
      skippedCount: 0,
      currentSeries: '历史 Bangumi 作品 B',
      startedAt: '2026-11-25T10:00:00Z',
    },
    {
      id: 'dup-run-id',
      libraryId: 'lib-2',
      mode: 'force',
      status: 'failed',
      totalSeries: 10,
      processedSeries: 1,
      matchedCount: 0,
      unmatchedCount: 0,
      skippedCount: 0,
      startedAt: '2026-11-25T09:00:00Z',
    },
    {
      id: 'bgm-run-queued',
      libraryId: 'lib-1',
      mode: 'incremental',
      status: 'completed',
      totalSeries: 5,
      processedSeries: 5,
      matchedCount: 5,
      unmatchedCount: 0,
      skippedCount: 0,
      startedAt: null,
      createdAt: '2026-11-25T08:00:00Z',
    },
  ];

  h.paintAdminJobs(h.body, [], [], [], [], bgmRuns, extRuns, sampleLibraries);

  const posPipelines = h.body.innerHTML.indexOf('id="job-sec-pipelines"');
  const posScans = h.body.innerHTML.indexOf('id="job-sec-scans"');
  const posScrapes = h.body.innerHTML.indexOf('id="job-sec-scrapes"');
  const posCovers = h.body.innerHTML.indexOf('id="job-sec-covers"');
  const posMaints = h.body.innerHTML.indexOf('id="job-sec-maint"');
  assert.ok(
    posPipelines >= 0 && posScans > posPipelines && posScrapes > posScans && posCovers > posScrapes && posMaints > posCovers,
    'background jobs cards must follow strict 5-card order with metadata scrape runs in 3rd position',
  );

  const runsHTML = h.body.innerHTML.slice(posScrapes, posCovers);

  // Deduplicated by id (4 unique runs total, extmeta wins on dup-run-id)
  assert.equal((runsHTML.match(/<tr>/g) || []).length, 5); // 1 header + 4 rows
  assert.doesNotMatch(runsHTML, /badge-danger">failed</);
  assert.doesNotMatch(runsHTML, /btn-danger/, 'cancel buttons in jobs table must be neutral');

  // Sorted descending by startedAt || createdAt:
  // ext-run-online (11:00) -> bgm-run-active (10:00) -> dup-run-id (09:00) -> bgm-run-queued (08:00)
  const p1 = runsHTML.indexOf('正在刮削作品 A');
  const p2 = runsHTML.indexOf('历史 Bangumi 作品 B');
  const p3 = runsHTML.indexOf('WebDAV 书库');
  const p4 = runsHTML.indexOf('2026-11-25T08:00:00Z');
  assert.ok(p1 > 0 && p2 > p1 && p3 > p2 && p4 > p3, 'runs must be sorted newest first');

  // Engine badges
  assert.match(runsHTML, /多源 · 含在线补全/);
  assert.match(runsHTML, /多源 · 纯离线/);
  assert.match(runsHTML, /<span class="badge badge-bgm">Bangumi<\/span>/);

  // Active scrape runs schedule 2400ms live poll on Background Jobs tab
  assert.equal(h.pollCalls.length, 1);
  assert.equal(h.pollCalls[0].ms, 2400);

  // Cancel buttons trigger corresponding endpoints
  const extCancelBtn = h.body.querySelector('button[data-cancel-extmeta-run="ext-run-online"]');
  const bgmCancelBtn = h.body.querySelector('button[data-cancel-bgm-run="bgm-run-active"]');
  assert.ok(extCancelBtn);
  assert.ok(bgmCancelBtn);

  await extCancelBtn.onclick();
  assert.deepEqual(requests[0], ['/admin/api/metadata/scrape-runs/ext-run-online/cancel', 'POST']);

  requests.length = 0;
  await bgmCancelBtn.onclick();
  assert.deepEqual(requests[0], ['/admin/api/bangumi/runs/bgm-run-active/cancel', 'POST']);
});

test('library cards group batch actions, offer metadata scraping, and run from the schedule modal', async () => {
  const libStart = appSource.indexOf('  async function renderAdminLibraries(');
  const libEnd = appSource.indexOf('  async function browse115Drawer(', libStart);
  assert.ok(libStart >= 0 && libEnd > libStart, 'expected renderAdminLibraries boundaries');

  const { doc, makeContainer } = createFakeDOM();
  const body = makeContainer('admin-tab-body');
  const modalSubhead = makeContainer('modal-subhead');
  const modalBody = makeContainer('modal-body');
  const modalFoot = makeContainer('modal-foot');
  const requests = [];
  const toasts = [];
  const navigated = [];
  let scheduleError = false;
  let modalTitle = '';

  const libsFixture = [
    { id: 'lib-normal', name: '普通本地库', providerType: 'local', rootPath: '/manga', enabled: true, seriesCount: 12, bookCount: 34, comicBytes: 1024, metadataChainNeedsRematch: true },
    { id: 'lib-union', name: '漫画联合库', providerType: 'union', enabled: true, seriesCount: 20, bookCount: 50, comicBytes: 2048, unionLayers: [{ memberLibraryId: 'lib-sub', memberLibraryName: '子库', providerType: 'local' }] },
    { id: 'lib-sub', name: '子库', providerType: 'local', enabled: true, unionParentId: 'lib-union' },
    { id: 'lib-hidden', name: '隐藏库', providerType: 'local', enabled: false },
  ];

  const ctx = vm.createContext({
    document: doc,
    navigator: { userAgent: 'Mozilla/5.0' },
    CSS: { escape: (v) => String(v) },
    WEEKDAY_NAMES: ['周日', '周一', '周二', '周三', '周四', '周五', '周六'],
    state: { auth: { userId: 'admin', isAdmin: true }, libraries: [] },
    esc: (v) => (v == null ? '' : String(v)
      .replace(/&/g, '&amp;')
      .replace(/</g, '&lt;')
      .replace(/>/g, '&gt;')
      .replace(/"/g, '&quot;')
      .replace(/'/g, '&#39;')),
    fmtBytes: (n) => `${Number(n || 0)} B`,
    fmtTime: (t) => t || '—',
    providerLabel: (p) => p || 'local',
    hasCloudArchiveCoverSource: (lib, opts = {}) => ['115', 'webdav', 'gdrive'].includes(
      String((opts && opts.providerOverride) || (lib && lib.providerType) || '').trim().toLowerCase(),
    ),
    formatScheduleSummary: () => '',
    toast: (msg, kind = 'ok') => toasts.push({ msg, kind }),
    confirmModal: async () => true,
    openModal: (opts) => {
      modalTitle = opts.title;
      modalSubhead.innerHTML = opts.subheadHTML || '';
      modalBody.innerHTML = opts.bodyHTML || '';
      modalFoot.innerHTML = opts.footHTML || '';
      const coverStart = doc.getElementById('cover-start');
      if (coverStart && !coverStart.classList) coverStart.classList = { toggle() {} };
      if (opts.onMount) opts.onMount(modalBody);
    },
    closeModal: () => {},
    navigate: (path) => navigated.push(path),
    browse115Drawer: () => {},
    browseLocalDrawer: () => {},
    browseWebDAVDrawer: () => {},
    api: async (url, opts = {}) => {
      requests.push([url, opts.method || 'GET', opts.body ? JSON.parse(JSON.stringify(opts.body)) : null]);
      if (url === '/admin/api/libraries') return libsFixture;
      if (url === '/admin/api/webdav-accounts') return [];
      if (url === '/admin/api/schedules') return { timezone: 'Asia/Shanghai', schedules: {} };
      if (opts.method === 'PUT' && url.endsWith('/schedule')) {
        if (scheduleError) throw new Error('保存失败');
        return opts.body;
      }
      return {};
    },
  });

  const renderAdminLibraries = vm.runInContext(
    actionMenuSource + chainSource + coverReextractSource + extractAppJSSlice('  async function renderAdminLibraries(', '  async function browse115Drawer(', appSource) + '\nrenderAdminLibraries;',
    ctx,
  );
  await renderAdminLibraries(body);

  const libsDOM = parseRenderedHTML(body.innerHTML);
  const normalCard = findLibraryCardNode(libsDOM, 'lib-normal');
  const unionCard = findLibraryCardNode(libsDOM, 'lib-union');
  const subTree = libsDOM.find((el) => el.hasClass('lib-sub-tree') && el.attrs.get('data-union-children') === 'lib-union');
  const subCard = subTree && findLibraryCardNode(subTree, 'lib-sub');
  const hiddenCard = findLibraryCardNode(libsDOM, 'lib-hidden');
  assert.ok(normalCard && unionCard && subCard && hiddenCard, 'expected rendered cards for normal, union, sub, and hidden libraries');

  const warnBanner = libsDOM.find((el) => el.hasClass('extmeta-warn-banner'));
  assert.ok(warnBanner, 'expected chain change warning banner');
  const warnBannerButtons = warnBanner.findAll((el) => el.tag === 'button');
  assert.equal(
    warnBannerButtons.some((btn) => /重匹配/.test(normText(btn.textContent))),
    false,
    'chain change banner must not render a standalone rematch button',
  );
  assert.ok(
    warnBannerButtons.some((btn) => btn.attrs.get('id') === 'lib-chain-dismiss-all'),
    'chain change banner must render dismiss-all button',
  );

  const normalActions = getLibraryCardActions(normalCard);
  const unionActions = getLibraryCardActions(unionCard);
  const subActions = getLibraryCardActions(subCard);
  const hiddenActions = getLibraryCardActions(hiddenCard);

  assert.deepEqual(getTopLevelActionLabels(normalActions), ['扫库', '单独操作 ▾', '顺延链', '定时任务', '更多 ▾']);
  const normalScanNode = normalActions.find((el) => el.tag === 'button' && el.attrs.get('data-lib-scan') === 'lib-normal');
  assert.ok(normalScanNode && normText(normalScanNode.textContent) === '扫描');
  const normalRematchBtns = normalActions
    .findAll((el) => el.tag === 'button' && /重匹配/.test(normText(el.textContent)));
  assert.equal(normalRematchBtns.length, 1, 'rematch must only exist inside standalone actions dropdown');
  assert.equal(normalRematchBtns[0].attrs.get('data-scrape-mode'), 'force');
  assert.match(normText(normalRematchBtns[0].textContent), /^全量重匹配/);

  // Union library main row must never render an inline 合并刷新 / 扫描 button or data-lib-scan pointing to it
  assert.deepEqual(getTopLevelActionLabels(unionActions), ['扫库', '单独操作 ▾', '顺延链', '定时任务', '更多 ▾']);
  const unionActionLabels = unionActions
    .findAll((el) => el.tag === 'button' || el.tag === 'summary')
    .map((el) => normText(el.textContent));
  assert.equal(
    unionActionLabels.some((label) => label === '合并刷新' || label === '扫描' || label === '独立扫描' || /合并刷新|立即运行|流水线|按新.*重匹配/.test(label)),
    false,
    `union library main row must not render inline refresh/scan/pipeline/rematch actions (found: ${JSON.stringify(unionActionLabels)})`,
  );
  assert.equal(unionCard.findAll((el) => el.attrs.has('data-lib-scan')).length, 0, 'union main card must not contain any data-lib-scan button');
  assert.equal(body.querySelector('button[data-lib-scan="lib-union"]'), null);
  assert.deepEqual(
    unionActions.findAll((el) => el.tag === 'button' && el.attrs.has('data-lib-scrape')).map((el) => normText(el.textContent)),
    ['增量匹配（推荐）', '重试未命中', '全量重匹配 顺延链变更时使用，大库耗时较长'],
  );
  const unionMenus = unionActions.children.filter((el) => el.tag === 'div' && el.hasClass('action-menu'));
  assert.equal(unionMenus.length, 2, 'union library card must render both 单独操作 ▾ and 更多 ▾ as action-menu widgets');
  assert.deepEqual(
    unionMenus[0].findAll((el) => el.hasClass('action-menu-item')).map((el) => normText(el.textContent)),
    ['增量匹配（推荐）', '重试未命中', '全量重匹配 顺延链变更时使用，大库耗时较长'],
  );
  assert.deepEqual(
    unionMenus[1].findAll((el) => el.hasClass('action-menu-item')).map((el) => normText(el.textContent)),
    ['提取首卷作为系列封面…', '提取归档卷封面', '批量读取 ComicInfo', '批量解析合集包章节', '编辑层级', '隐藏', '删除'],
  );

  // Union expanded physical member keeps 独立扫描 and omits top-level scrape/chain/more controls
  assert.deepEqual(getTopLevelActionLabels(subActions), ['独立扫描', '定时任务', '编辑', '删除']);
  const subScanNode = subActions.find((el) => el.tag === 'button' && el.attrs.get('data-lib-scan') === 'lib-sub');
  assert.ok(subScanNode && normText(subScanNode.textContent) === '独立扫描');
  assert.equal(
    subActions.findAll((el) => el.tag === 'button' || el.tag === 'summary').some((el) => /刮削|顺延链|更多|合并刷新/.test(normText(el.textContent))),
    false,
  );

  // Hidden library exposes only disabled sweep/standalone triggers, chain edit, unhide, edit, delete
  assert.deepEqual(getTopLevelActionLabels(hiddenActions), ['扫库', '单独操作 ▾', '顺延链', '取消隐藏', '编辑', '删除']);
  assert.equal(
    hiddenActions.findAll((el) => el.tag === 'button').some((el) => /扫描|合并刷新|定时任务/.test(normText(el.textContent))),
    false,
  );

  assert.match(body.innerHTML, /data-lib-scrape="lib-normal" data-scrape-mode="retry_unmatched"/);
  assert.match(body.innerHTML, /data-lib-scrape="lib-union" data-scrape-mode="retry_unmatched"/);
  assert.match(body.innerHTML, /顺延链已变更 · 需全量重匹配/);
  assert.doesNotMatch(body.innerHTML, /data-lib-rematch|按新顺延链重匹配|按新链重匹配/);
  assert.match(body.innerHTML, /action-menu-panel"[^>]* hidden>[\s\S]*action-menu-group-label">批处理/);
  assert.match(body.innerHTML, /action-menu-item-danger" data-lib-del="lib-union">删除/);
  assert.doesNotMatch(body.innerHTML, /data-lib-union-refresh|data-lib-pipeline/);
  assert.match(body.innerHTML, /data-lib-scan="lib-sub"\s*>独立扫描/);
  assert.match(body.innerHTML, /data-lib-toggle-hide="lib-hidden"[^>]*>取消隐藏/);
  assert.doesNotMatch(body.innerHTML, /data-lib-(scrape|schedule)="lib-hidden"|data-lib-scrape="lib-sub"/);
  assert.match(body.innerHTML, /data-lib-cover="lib-normal"[^>]*>提取首卷作为系列封面…<\/button>/);
  assert.match(body.innerHTML, /data-lib-cover="lib-union"[^>]*>提取首卷作为系列封面…<\/button>/);
  assert.match(body.innerHTML, /data-lib-batch-covers="lib-normal"[^>]*>提取归档卷封面<\/button>/);
  assert.match(body.innerHTML, /data-lib-batch-covers="lib-union"[^>]*>提取归档卷封面<\/button>/);
  assert.match(body.innerHTML, /批量读取 ComicInfo/);
  assert.doesNotMatch(body.innerHTML, /刮削 Bangumi/);

  // Inline scan buttons work for ordinary physical library and union physical member
  for (const scanLibId of ['lib-normal', 'lib-sub']) {
    requests.length = 0;
    toasts.length = 0;
    navigated.length = 0;
    const scanBtn = body.querySelector(`button[data-lib-scan="${scanLibId}"]`);
    assert.ok(scanBtn, `expected inline scan button for ${scanLibId}`);
    await scanBtn.onclick();
    assert.deepEqual(requests, [['/admin/api/scans', 'POST', { libraryId: scanLibId }]]);
    assert.deepEqual(toasts, [{ msg: '扫描任务已启动', kind: 'ok' }]);
    assert.deepEqual(navigated, ['/admin?tab=jobs&section=scans']);
  }
  toasts.length = 0;
  navigated.length = 0;

  requests.length = 0;
  for (const libId of ['lib-normal', 'lib-union']) {
    const btn = body.querySelectorAll(`button[data-lib-scrape="${libId}"]`)
      .find((button) => button.getAttribute('data-scrape-mode') === 'retry_unmatched');
    assert.ok(btn, `expected scrape button for ${libId}`);
    await btn.onclick();
  }

  assert.deepEqual(requests, [
    ['/admin/api/metadata/scrape', 'POST', { libraryIds: ['lib-normal'], libraryId: 'lib-normal', mode: 'retry_unmatched', allowOnline: false }],
    ['/admin/api/metadata/scrape', 'POST', { libraryIds: ['lib-union'], libraryId: 'lib-union', mode: 'retry_unmatched', allowOnline: false }],
  ]);
  assert.deepEqual(toasts, [
    { msg: '已启动 1 个书库的元数据刮削', kind: 'ok' },
    { msg: '已启动 1 个书库的元数据刮削', kind: 'ok' },
  ]);
  assert.deepEqual(navigated, ['/admin?tab=jobs&section=scrapes', '/admin?tab=jobs&section=scrapes']);

  // The library menu offers the same force mode as batch actions.
  requests.length = 0;
  await body.querySelectorAll('button[data-lib-scrape="lib-normal"]')
    .find((button) => button.getAttribute('data-scrape-mode') === 'force').onclick();
  assert.deepEqual(requests[0], [
    '/admin/api/metadata/scrape',
    'POST',
    { libraryIds: ['lib-normal'], libraryId: 'lib-normal', mode: 'force', allowOnline: false },
  ]);

  // Schedule & batch cover modals use neutral multi-source copy while preserving ids/payload keys
  const openSchedule = (id) => body.querySelector(`button[data-lib-schedule="${id}"]`).onclick();
  openSchedule('lib-normal');
  assert.equal(modalTitle, '定时任务 · 普通本地库');
  assert.match(modalBody.innerHTML, /若未准备可用的离线元数据索引库，将自动跳过元数据刮削；任一扫库失败则中止后续步骤。/);
  assert.match(modalBody.innerHTML, /扫库成功后自动执行元数据刮削（增量匹配新作品）/);
  assert.ok(doc.getElementById('sch-bgm'));
  requests.length = 0;
  await doc.getElementById('sch-run').onclick();
  assert.deepEqual(requests, [['/admin/api/pipelines', 'POST', { libraryId: 'lib-normal' }]]);
  assert.equal(navigated.at(-1), '/admin?tab=jobs&section=pipelines');

  openSchedule('lib-union');
  const member = modalBody.querySelector('.sch-member-cb');
  assert.equal(member.checked, false);
  member.checked = true;
  const run = doc.getElementById('sch-run');
  scheduleError = true;
  requests.length = 0;
  await run.onclick();
  assert.deepEqual(requests.map(([url, method]) => [url, method]), [['/admin/api/libraries/lib-union/schedule', 'PUT']]);
  assert.equal(run.disabled, false);
  assert.deepEqual(toasts.at(-1), { msg: '保存失败', kind: 'error' });

  scheduleError = false;
  requests.length = 0;
  await run.onclick();
  assert.deepEqual(requests, [
    ['/admin/api/libraries/lib-union/schedule', 'PUT', {
      enabled: false, frequency: 'daily', weekday: 0, timeOfDay: '03:00',
      scanMemberLibraryIds: ['lib-sub'], autoBangumi: true, autoCoverLimit: 0,
    }],
    ['/admin/api/pipelines', 'POST', { libraryId: 'lib-union' }],
  ]);
  assert.deepEqual(toasts.at(-2), { msg: '定时任务配置已保存', kind: 'ok' });

  openSchedule('lib-sub');
  assert.equal(doc.getElementById('sch-run'), null);
  assert.ok(doc.getElementById('sch-save'));

  const coverBtn = body.querySelector('button[data-lib-cover="lib-normal"]');
  coverBtn.dataset = { provider: coverBtn.getAttribute('data-provider'), libCover: 'lib-normal' };
  coverBtn.onclick();
  assert.match(modalBody.innerHTML, /显式读取系列首卷归档第 1 页生成系列缩略图，默认跳过已有数据库封面或缓存的系列/);
  assert.match(modalBody.innerHTML, /仅提取未匹配元数据且缺有效封面的系列/);
  assert.ok(doc.getElementById('cover-unbound'));

  // Selecting union library checkbox and triggering top batch scan still calls POST /union-refresh
  requests.length = 0;
  const unionSelectBox = body.querySelector('input[data-lib-select="lib-union"]');
  assert.ok(unionSelectBox);
  unionSelectBox.checked = true;
  unionSelectBox.onchange();
  await doc.getElementById('lib-batch-scan').onclick();
  assert.equal(
    requests.some(([url, method]) => url === '/admin/api/libraries/lib-union/union-refresh' && method === 'POST'),
    true,
    'top batch scan must still trigger POST /admin/api/libraries/{id}/union-refresh for selected union libraries',
  );
});

test('source modals wrap online API fields in collapsible details with neutral hint', () => {
  const h = loadAdminScraperContext({ apiImpl: async () => ({}) });
  const expectedHint = '高级可选：仅用于接入自建或第三方兼容 GET ?q= 协议的查询服务；日常离线图库刮削与封面加载无需填写。';

  // 1. Edit modal without onlineApiUrl/onlineEnabled: collapsed by default
  h.openExtMetaSourceModal({
    id: 'src-1',
    name: '离线源 A',
    kind: 'offline_sqlite',
    enabled: true,
    ready: true,
    onlineApiUrl: '',
    onlineEnabled: false,
  }, [], () => {});
  let detailsEl = h.doc.getElementById('ems-online-details');
  assert.ok(detailsEl && detailsEl.tagName === 'DETAILS');
  assert.equal(detailsEl.open, false);
  let detailsSlice = h.modalBody.innerHTML.slice(
    h.modalBody.innerHTML.indexOf('<details id="ems-online-details"'),
    h.modalBody.innerHTML.indexOf('</details>'),
  );
  assert.match(detailsSlice, /高级选项（可选：自定义在线 API）/);
  assert.ok(detailsSlice.includes(expectedHint));
  assert.match(detailsSlice, /id="ems-online-url"/);
  assert.match(detailsSlice, /id="ems-online-enabled"/);

  // 2. Edit modal with onlineApiUrl set: auto-open
  h.openExtMetaSourceModal({
    id: 'src-2',
    name: '在线源 B',
    kind: 'offline_sqlite',
    enabled: true,
    ready: true,
    onlineApiUrl: 'https://api.example.test/search',
    onlineEnabled: false,
  }, [], () => {});
  detailsEl = h.doc.getElementById('ems-online-details');
  assert.equal(detailsEl.open, true);

  // 3. Edit modal with onlineEnabled set: auto-open
  h.openExtMetaSourceModal({
    id: 'src-3',
    name: '在线源 C',
    kind: 'offline_sqlite',
    enabled: true,
    ready: true,
    onlineApiUrl: '',
    onlineEnabled: true,
  }, [], () => {});
  assert.equal(h.doc.getElementById('ems-online-details').open, true);

  // 4. Add custom source modal: collapsed by default and contains emas-online-url inside details
  h.openExtMetaAddSourceModal([], () => {});
  const addDetails = h.doc.getElementById('emas-online-details');
  assert.ok(addDetails && addDetails.tagName === 'DETAILS');
  assert.equal(addDetails.open, false);
  detailsSlice = h.modalBody.innerHTML.slice(
    h.modalBody.innerHTML.indexOf('<details id="emas-online-details"'),
    h.modalBody.innerHTML.indexOf('</details>'),
  );
  assert.match(detailsSlice, /高级选项（可选：自定义在线 API）/);
  assert.ok(detailsSlice.includes(expectedHint));
  assert.match(detailsSlice, /id="emas-online-url"/);
});

test('library chain card and modal display a warning badge for disabled sources', async () => {
  const h = loadAdminScraperContext({
    apiImpl: async (url) => url.endsWith('/libraries') ? sampleLibraries
      : url.endsWith('/metadata/overview') ? ov : {},
  });
  const ov = sampleOverview({
    sources: [
      {
        id: 'src-disabled',
        kind: 'offline_sqlite',
        name: '已停用离线源',
        enabled: false,
        ready: true,
      },
      {
        id: 'src-enabled',
        kind: 'offline_sqlite',
        name: '已启用离线源',
        enabled: true,
        ready: true,
      },
    ],
    libraryChains: {
      'lib-1': ['src-disabled', 'bangumi'],
      'lib-2': ['src-enabled'],
    },
  });

  await h.renderAdminLibraries(h.body);
  assert.match(h.body.innerHTML, /#1 已停用离线源<\/span>\s*<span class="badge badge-warn">已停用<\/span>[\s\S]*?#2 内置 Bangumi 源/);
  assert.doesNotMatch(h.body.innerHTML, /#1 已启用离线源<\/span>\s*<span class="badge badge-warn">已停用<\/span>/);
  assert.match(h.body.innerHTML, /顺延链：默认（内置 Bangumi）/);

  h.body.querySelector('button[data-lib-chain-edit="lib-1"]').onclick();
  const pickerHTML = h.doc.getElementById('mchain-picker').innerHTML;
  const itemBlocks = pickerHTML.split('<div class="union-layer-item">').slice(1);
  const disabledBlock = itemBlocks.find((blk) => blk.includes('已停用离线源'));
  const enabledBlock = itemBlocks.find((blk) => blk.includes('已启用离线源'));
  assert.ok(disabledBlock && enabledBlock);
  assert.match(disabledBlock, /<span class="badge badge-warn">已停用（不生效）<\/span>/);
  assert.doesNotMatch(enabledBlock, /已停用（不生效）/);
});

test('legacy Bangumi scrape labels are unified to neutral metadata wording across UI and jump page', () => {
  const stageStart = appSource.indexOf('  function pipelineStageLabel(');
  const stageEnd = appSource.indexOf('  function toast(', stageStart);
  assert.ok(stageStart >= 0 && stageEnd > stageStart);
  const pipelineStageLabel = vm.runInContext(
    appSource.slice(stageStart, stageEnd) + '\npipelineStageLabel;',
    vm.createContext({}),
  );
  assert.equal(pipelineStageLabel('bangumi'), '元数据刮削');

  assert.doesNotMatch(appSource, /刮削 Bangumi/);
  assert.doesNotMatch(appSource, /Bangumi 刮削/);
  assert.doesNotMatch(appSource, /Bangumi 增量刮削/);
  assert.doesNotMatch(appSource, /不改变 Bangumi 绑定/);
  assert.doesNotMatch(appSource, /仅补未绑定 Bangumi/);
  assert.match(appSource, /请在「书库管理」的「定时任务」中配置定时扫库、元数据刮削与自动补封面。/);

  const jumpSource = readFileSync('internal/httpserver/bangumi_jump.go', 'utf8');
  assert.match(jumpSource, /backLabel := "返回元数据刮削中心"/);
  assert.doesNotMatch(jumpSource, /返回 Bangumi 刮削中心/);
});

test('chain change warning, Bangumi tankobon reimport and importCovers work end-to-end', async () => {
  const requests = [];
  const bgmStatus = sampleBangumiStatus();
  bgmStatus.archive.needsTankobonReimport = true;

  const ov = sampleOverview({
    sources: sampleOverview().sources.map((s) => (s.id === 'src-sqlite-1' ? { ...s, importCovers: true } : s)),
    libraryChainStates: {
      'lib-1': { chainVersion: 'v2', appliedChainVersion: 'v1', needsRematch: true },
      'lib-2': { chainVersion: 'v1', appliedChainVersion: 'v1', needsRematch: false },
    },
  });

  let nextChainSaveResp = { sources: [], chainState: { needsRematch: true } };
  const h = loadAdminScraperContext({
    apiImpl: async (url, opts = {}) => {
      requests.push([url, opts.method || 'GET', opts.body ? JSON.parse(JSON.stringify(opts.body)) : null]);
      if (url === '/admin/api/bangumi/archive/sync') {
        throw new Error('unregistered /admin/api/bangumi/archive/sync must never be called');
      }
      if (url.endsWith('/metadata-sources') && opts.method === 'PUT') return nextChainSaveResp;
      if (url === '/admin/api/bangumi/status') return bgmStatus;
      if (url.startsWith('/admin/api/bangumi/runs')) return [];
      if (url === '/admin/api/libraries') return sampleLibraries.map((lib) => ({ ...lib, metadataChainNeedsRematch: lib.id === 'lib-1' }));
      if (url.startsWith('/admin/api/bangumi/tracker')) return {};
      if (url.endsWith('/metadata/overview') || url.endsWith('/ext-meta/overview')) return ov;
      if (url.startsWith('/admin/api/pipelines')) return [];
      if (url.startsWith('/admin/api/scans')) return [];
      if (url.startsWith('/admin/api/cover-jobs')) return [];
      if (url.startsWith('/admin/api/maintenance-jobs')) return [];
      if (url === '/admin/api/metadata/scrape-runs') return [];
      return {};
    },
  });

  h.paintAdminBangumi(h.body, bgmStatus, sampleLibraries, {}, ov);

  const html = h.body.innerHTML;
  assert.doesNotMatch(html, /原图不压缩/);
  assert.doesNotMatch(html, /默认不选/);
  assert.doesNotMatch(appSource, /原图不压缩/);
  assert.doesNotMatch(appSource, /默认不选/);
  assert.doesNotMatch(appSource, /\/admin\/api\/bangumi\/archive\/sync/);

  // Market list displays importCovers badge
  assert.match(html, /匹配时导入内嵌封面/);

  // Bangumi tankobon reimport banner + POST /admin/api/bangumi/archive/update { force: true }
  const reimportBanner = h.doc.getElementById('bgm-arch-tankobon-banner');
  const reimportBtn = h.doc.getElementById('bgm-arch-reimport-tankobon-btn');
  assert.ok(reimportBanner && reimportBtn);
  assert.match(html, /当前 Bangumi 离线库版本早于 v6。重新导入后即可使用完整书籍关联，并自动补匹配番外、画集和第 0 卷。/);
  await reimportBtn.onclick();
  assert.deepEqual(requests[0], ['/admin/api/bangumi/archive/update', 'POST', { force: true }]);
  assert.equal(requests.some((r) => r[0].includes('/archive/sync')), false);

  await h.renderAdminLibraries(h.body);
  assert.match(h.body.innerHTML, /有 1 个书库的顺延链已变更/);
  assert.match(h.body.innerHTML, /顺延链已变更 · 需全量重匹配/);
  assert.doesNotMatch(h.body.innerHTML, /按新顺延链重匹配|按新链重匹配/);
  const rematchDOM = parseRenderedHTML(h.body.innerHTML);
  const rematchBanner = rematchDOM.find((el) => el.hasClass('extmeta-warn-banner'));
  assert.ok(rematchBanner);
  const rematchBannerButtons = rematchBanner.findAll((el) => el.tag === 'button');
  assert.equal(rematchBannerButtons.some((btn) => /重匹配/.test(normText(btn.textContent))), false);
  assert.ok(rematchBannerButtons.some((btn) => btn.attrs.get('id') === 'lib-chain-dismiss-all'));
  const lib1Actions = getLibraryCardActions(findLibraryCardNode(rematchDOM, 'lib-1'));
  assert.equal(
    getTopLevelActionLabels(lib1Actions).some((label) => /重匹配/.test(label)),
    false,
    'library card row must not expose a top-level rematch button outside the scrape dropdown',
  );

  // Chain modal save checks response.chainState.needsRematch for toast copy
  requests.length = 0;
  nextChainSaveResp = { sources: [], chainState: { needsRematch: true } };
  h.body.querySelector('button[data-lib-chain-edit="lib-1"]').onclick();
  await h.doc.getElementById('mchain-save').onclick();
  assert.equal(
    h.toasts.at(-1).msg,
    '顺延链已保存，请通过「单独操作 ▾ → 全量重匹配」应用新优先级',
  );

  nextChainSaveResp = { sources: [], chainState: { needsRematch: false } };
  h.body.querySelector('button[data-lib-chain-edit="lib-2"]').onclick();
  await h.doc.getElementById('mchain-save').onclick();
  assert.equal(h.toasts.at(-1).msg, '顺延链已保存');

  nextChainSaveResp = {};
  h.body.querySelector('button[data-lib-chain-edit="lib-2"]').onclick();
  await h.doc.getElementById('mchain-save').onclick();
  assert.equal(h.toasts.at(-1).msg, '顺延链已保存');

  await flushMicrotasks();
  h.paintAdminBangumi(h.body, bgmStatus, sampleLibraries, {}, ov);

  // Add source modal preserves prevKind across repeated clicks on upload tab
  h.doc.getElementById('extmeta-source-add-btn').onclick();
  const kindSel = h.doc.getElementById('emas-kind');
  const wrap = h.doc.getElementById('emas-import-covers-wrap');
  assert.equal(wrap.style.display, '');
  kindSel.value = 'tag_dictionary';
  kindSel.onchange();
  assert.equal(wrap.style.display, 'none');

  // Clicking upload tab once or repeatedly forces offline_sqlite while keeping original prevKind='tag_dictionary'
  const pathTabBtn = h.modalBody.querySelector('button[data-emas-tab="path"]');
  const uploadTabBtn = h.modalBody.querySelector('button[data-emas-tab="upload"]');
  uploadTabBtn.onclick();
  assert.equal(kindSel.value, 'offline_sqlite');
  assert.equal(kindSel.disabled, true);
  assert.equal(wrap.style.display, '');
  uploadTabBtn.onclick();
  assert.equal(kindSel.value, 'offline_sqlite');
  pathTabBtn.onclick();
  assert.equal(kindSel.disabled, false);
  assert.equal(kindSel.value, 'tag_dictionary');
  assert.equal(wrap.style.display, 'none');

  // Quick-toggle in market list preserves src.importCovers
  await flushMicrotasks();
  requests.length = 0;
  const toggleCb = h.body.querySelector('input[data-extmeta-src-toggle="src-sqlite-1"]');
  assert.ok(toggleCb);
  toggleCb.checked = false;
  await toggleCb.onchange();
  const putReq = requests.find((r) => r[0] === '/admin/api/metadata/sources/src-sqlite-1' && r[1] === 'PUT');
  assert.ok(putReq);
  assert.equal(putReq[2].importCovers, true);
});


test('library batch scrape accepts enabled top-level libraries and locks while confirming and submitting', async () => {
  let releaseRequest;
  const pending = new Promise((resolve) => { releaseRequest = resolve; });
  let shouldConfirm = false;
  const submissions = [];
  const h = loadAdminScraperContext({
    confirmResult: () => shouldConfirm,
    apiImpl: async (url, opts = {}) => {
      if (url.endsWith('/libraries')) return sampleLibraries.map((lib) => lib.id === 'lib-member' ? { ...lib, enabled: true } : lib);
      if (url.endsWith('/metadata/overview')) {
        return sampleOverview({ sources: [{ id: 'online', kind: 'offline_sqlite', enabled: true, onlineEnabled: true }] });
      }
      if (url.endsWith('/metadata/scrape')) {
        submissions.push(JSON.parse(JSON.stringify(opts.body)));
        return pending;
      }
      return {};
    },
  });
  const batch = (mode) => h.body.querySelector(`button[data-lib-batch-scrape="${mode}"]`);
  const allModes = () => h.body.querySelectorAll('button[data-lib-batch-scrape]');
  const select = (id) => {
    const input = h.body.querySelector(`input[data-lib-select="${id}"]`);
    input.checked = true;
    input.onchange();
  };
  await h.renderAdminLibraries(h.body);
  assert.equal(allModes().length, 3);
  assert.ok(allModes().every((button) => button.disabled));
  select('lib-member');
  assert.ok(allModes().every((button) => button.disabled));
  select('lib-union');
  assert.ok(allModes().every((button) => !button.disabled));
  await batch('force').onclick();
  assert.equal(h.confirmCalls.length, 1);
  assert.deepEqual(submissions, []);
  shouldConfirm = true;
  h.doc.getElementById('lib-batch-scrape-online').checked = true;
  const submit = batch('force').onclick();
  await flushMicrotasks();
  assert.deepEqual(submissions, [{ libraryIds: ['lib-union'], mode: 'force', allowOnline: true }]);
  assert.ok(allModes().every((button) => button.disabled));
  await h.renderAdminLibraries(h.body);
  assert.ok(allModes().every((button) => button.disabled));
  await batch('incremental').onclick();
  assert.equal(submissions.length, 1);
  releaseRequest();
  await submit;
  assert.ok(allModes().every((button) => !button.disabled));
  assert.deepEqual(h.navigated, ['/admin?tab=jobs&section=scrapes']);
});

test('library metadata overview requests the canonical endpoint without hitting the legacy route', async () => {
  const requested = [];
  const h = loadAdminScraperContext({
    apiImpl: async (url) => {
      requested.push(url);
      if (url.endsWith('/libraries')) return sampleLibraries;
      if (url.endsWith('/ext-meta/overview')) throw Object.assign(new Error('missing'), { status: 404 });
      if (url.endsWith('/metadata/overview')) {
        return sampleOverview({ sources: [{ id: 'offline', kind: 'offline_sqlite', enabled: false, onlineEnabled: true }] });
      }
      return {};
    },
  });
  await h.renderAdminLibraries(h.body);
  assert.deepEqual(requested.filter((url) => url.endsWith('/overview')), ['/admin/api/metadata/overview']);
  assert.equal(h.doc.getElementById('lib-batch-scrape-online'), null);
});

test('library metadata overview falls back to the legacy route on a 404', async () => {
  const requested = [];
  const h = loadAdminScraperContext({
    apiImpl: async (url) => {
      requested.push(url);
      if (url.endsWith('/libraries')) return sampleLibraries;
      if (url.endsWith('/metadata/overview')) throw Object.assign(new Error('missing'), { status: 404 });
      if (url.endsWith('/ext-meta/overview')) {
        return sampleOverview({ sources: [{ id: 'online', kind: 'offline_sqlite', enabled: true, onlineEnabled: true }] });
      }
      return {};
    },
  });
  await h.renderAdminLibraries(h.body);
  assert.deepEqual(requested.filter((url) => url.endsWith('/overview')), [
    '/admin/api/metadata/overview', '/admin/api/ext-meta/overview',
  ]);
  assert.ok(h.doc.getElementById('lib-batch-scrape-online'));
});

test('batch scan refreshes union-only selections in place and reports physical scans separately', async () => {
  for (const includePhysical of [false, true]) {
    const writes = [];
    let libraryReads = 0;
    const h = loadAdminScraperContext({
      apiImpl: async (url, opts = {}) => {
        if (url === '/admin/api/libraries') {
          libraryReads += 1;
          return sampleLibraries;
        }
        if (opts.method === 'POST') writes.push(url);
        if (url === '/admin/api/scans') return { started: 1 };
        return {};
      },
    });
    await h.renderAdminLibraries(h.body);
    const batchLibsDOM = parseRenderedHTML(h.body.innerHTML);
    const unionCardNode = findLibraryCardNode(batchLibsDOM, 'lib-union');
    assert.ok(unionCardNode, 'expected rendered union library card');
    assert.equal(unionCardNode.findAll((el) => el.attrs.has('data-lib-scan')).length, 0);
    assert.equal(
      getLibraryCardActions(unionCardNode)
        .findAll((el) => el.tag === 'button' || el.tag === 'summary')
        .some((el) => /合并刷新|^扫描$/.test(normText(el.textContent))),
      false,
    );
    for (const id of includePhysical ? ['lib-1', 'lib-union'] : ['lib-union']) {
      const box = h.body.querySelector(`input[data-lib-select="${id}"]`);
      box.checked = true;
      box.onchange();
    }
    await h.doc.getElementById('lib-batch-scan').onclick();
    const refreshURL = '/admin/api/libraries/lib-union/union-refresh';
    if (includePhysical) {
      assert.deepEqual(writes, ['/admin/api/scans', refreshURL]);
      assert.deepEqual(h.navigated, ['/admin?tab=jobs&section=scans']);
      assert.match(h.toasts.at(-1).msg, /已提交 1 个书库扫描.*已刷新 1 个联合库合并视图/);
      assert.equal(libraryReads, 1);
    } else {
      assert.deepEqual(writes, [refreshURL]);
      assert.deepEqual(h.navigated, []);
      assert.equal(h.toasts.at(-1).msg, '已刷新 1 个联合库合并视图');
      assert.equal(libraryReads, 2);
    }
  }
});

test('job navigation scrolls and highlights the chosen card once on entry, with live pills on refresh', async () => {
  const keys = ['kobo', 'pipelines', 'scans', 'scrapes', 'covers', 'maint'];
  for (const key of keys) {
    const h = loadAdminScraperContext({
      search: `?tab=jobs&section=${key}`,
      stateInit: { adminTab: 'jobs' },
      apiImpl: async (url) => url.startsWith('/admin/api/scans') ? [{ id: 'scan-1', status: 'running' }] : [],
    });
    await h.renderAdminJobs(h.body);
    assert.match(h.body.innerHTML, /^\s*<nav class="jobs-subnav"/);
    assert.deepEqual(h.body.querySelectorAll('button[data-job-jump]').map((pill) => pill.getAttribute('data-job-jump')), keys);
    assert.match(h.body.innerHTML, /data-job-jump="scans"[^>]*>\s*书库扫描 <span class="badge badge-accent">运行中 1/);
    const card = h.doc.getElementById(`job-sec-${key}`);
    assert.equal(card.getAttribute('data-job-section'), key);
    assert.equal(card.classList.contains('section-jump-flash'), true);
    assert.equal(card.scrolls.length, 1);
    assert.equal(card.scrolls[0].behavior, 'smooth');

    await h.pollCalls[0].fn();
    assert.equal(h.doc.getElementById(`job-sec-${key}`).scrolls, undefined);
    const maintPill = h.body.querySelector('button[data-job-jump="maint"]');
    maintPill.onclick();
    assert.equal(h.ctx.location.search, '?tab=jobs&section=maint');
    assert.equal(maintPill.getAttribute('aria-current'), 'location');
    assert.equal(maintPill.classList.contains('active'), true);
    const maintCard = h.doc.getElementById('job-sec-maint');
    assert.equal(maintCard.classList.contains('section-jump-flash'), true);
    assert.equal(maintCard.scrolls.length, 1);
  }
  assert.match(cssSource, /\[data-job-section\][^{]*\{\s*scroll-margin-top: 84px/);
  assert.match(cssSource, /\.section-jump-flash\s*\{[^}]*1\.8s/);
});

test('library source export card excludes union libraries, defaults to all_covers + no progress + pinToTop, and submits exact payloads', async () => {
  const apiCalls = [];
  const fetchCalls = [];
  const libsWithUnion = [
    { id: 'lib-local-1', name: '本地主库', providerType: 'local', enabled: true },
    { id: 'lib-115-2', name: '网盘归档库', providerType: '115', enabled: true, unionParentId: 'lib-union-9' },
    { id: 'lib-union-9', name: '联合汇总库', providerType: 'union', enabled: true },
  ];

  const h = loadAdminScraperContext({
    apiImpl: async (url, opts = {}) => {
      apiCalls.push({ url, opts });
      if (url === '/admin/api/metadata/convert-library-source') {
        return {
          sourceId: 'msrc_test1',
          sourceName: opts.body.sourceName || '默认离线源',
          seriesCount: 42,
          bookCount: 180,
          coverCount: 150,
          progressCount: opts.body.includeReadingProgress ? 12 : 0,
          pinnedToTop: Boolean(opts.body.pinToTop),
        };
      }
      if (url === '/admin/api/libraries') return libsWithUnion;
      if (url === '/admin/api/bangumi/status') return sampleBangumiStatus();
      if (url === '/admin/api/metadata/overview') return sampleOverview();
      return {};
    },
    fetchImpl: async (url, opts) => {
      fetchCalls.push({ url, opts });
      return {
        ok: true,
        status: 200,
        headers: { get: (k) => (String(k).toLowerCase() === 'content-disposition' ? 'attachment; filename="mangaalpha-library-meta-test.sqlite"' : '') },
        blob: async () => new h.ctx.Blob(['SQLite format 3\0'], { type: 'application/vnd.sqlite3' }),
      };
    },
  });

  h.paintAdminBangumi(h.body, sampleBangumiStatus(), libsWithUnion, {}, sampleOverview());

  // Verify physical library checkboxes exclude virtual union library.
  const libCbs = h.body.querySelectorAll('input[data-extmeta-libexp-lib]');
  assert.deepEqual(libCbs.map((cb) => cb.value), ['lib-local-1', 'lib-115-2']);

  // Verify default control states (allLibs=true, coverMode=all_covers, includeReadingProgress=false, pinToTop=true).
  const allCb = h.doc.getElementById('extmeta-libexp-all-libs');
  const coverSel = h.doc.getElementById('extmeta-libexp-cover-mode');
  const progCb = h.doc.getElementById('extmeta-libexp-progress');
  const pinCb = h.doc.getElementById('extmeta-libexp-pin');
  const nameInput = h.doc.getElementById('extmeta-libexp-name');
  assert.equal(allCb.checked, true);
  assert.equal(coverSel.value, 'all_covers');
  assert.equal(progCb.checked, false);
  assert.equal(pinCb.checked, true);

  // Select a single physical library, opt into progress, set custom name, and trigger one-click convert.
  libCbs[0].checked = true;
  libCbs[0].onchange();
  assert.equal(allCb.checked, false);
  progCb.checked = true;
  progCb.onchange();
  nameInput.value = '迁移备份源';
  nameInput.oninput();

  await h.doc.getElementById('extmeta-libexp-convert-btn').onclick();
  await flushMicrotasks();

  const convertCall = apiCalls.find((c) => c.url === '/admin/api/metadata/convert-library-source');
  assert.ok(convertCall, 'convert-library-source should be called');
  assert.equal(convertCall.opts.method, 'POST');
  assert.deepEqual(JSON.parse(JSON.stringify(convertCall.opts.body)), {
    libraryIds: ['lib-local-1'],
    coverMode: 'all_covers',
    includeReadingProgress: true,
    pinToTop: true,
    sourceName: '迁移备份源',
  });
  assert.ok(h.toasts.some((t) => /迁移备份源/.test(t.msg) && /已置顶第 1 优先级/.test(t.msg)));

  // Switch back to share mode (no progress, series_only covers) and test .sqlite Blob download.
  const progCb2 = h.doc.getElementById('extmeta-libexp-progress');
  const coverSel2 = h.doc.getElementById('extmeta-libexp-cover-mode');
  progCb2.checked = false;
  progCb2.onchange();
  coverSel2.value = 'series_only';
  coverSel2.onchange();

  await h.doc.getElementById('extmeta-libexp-download-btn').onclick();
  await flushMicrotasks();

  assert.equal(fetchCalls.length, 1);
  assert.equal(fetchCalls[0].url, '/admin/api/metadata/export-library-source');
  assert.equal(fetchCalls[0].opts.method, 'POST');
  assert.equal(fetchCalls[0].opts.headers['X-FK115-UI'], '1');
  assert.equal(fetchCalls[0].opts.headers['X-FK115-User-Id'], 'admin');
  assert.deepEqual(JSON.parse(fetchCalls[0].opts.body), {
    libraryIds: ['lib-local-1'],
    coverMode: 'series_only',
    includeReadingProgress: false,
    sourceName: '迁移备份源',
  });
  assert.equal(h.createdAnchors.at(-1).download, 'mangaalpha-library-meta-test.sqlite');
});

test('metadata data tools cards exclude union libraries, default ComicInfo to edited_only, and trigger native GET streaming downloads without resp.blob()', async () => {
  const fetchCalls = [];
  let blobCalled = false;
  let busyMode = false;
  const libsWithUnion = [
    { id: 'lib-local-1', name: '本地主库', providerType: 'local', enabled: true },
    { id: 'lib-115-2', name: '网盘归档库', providerType: '115', enabled: true, unionParentId: 'lib-union-9' },
    { id: 'lib-union-9', name: '联合汇总库', providerType: 'union', enabled: true },
  ];

  const h = loadAdminScraperContext({
    apiImpl: async () => ({}),
    fetchImpl: async (url, opts) => {
      fetchCalls.push({ url, opts });
      if (busyMode) {
        return { ok: false, status: 429, headers: { get: () => '' } };
      }
      if (url.startsWith('/admin/api/metadata/export-duplicates-log')) {
        return {
          ok: true,
          status: 200,
          headers: { get: (k) => (String(k).toLowerCase() === 'content-disposition' ? 'attachment; filename="mangaalpha-duplicates-20250115.txt"' : '') },
          blob: async () => { blobCalled = true; throw new Error('must not buffer large download into JS Blob'); },
        };
      }
      if (url.startsWith('/admin/api/metadata/export-comicinfo-zip')) {
        return {
          ok: true,
          status: 200,
          headers: { get: (k) => (String(k).toLowerCase() === 'content-disposition' ? 'attachment; filename="mangaalpha-comicinfo-20250115.zip"' : '') },
          blob: async () => { blobCalled = true; throw new Error('must not buffer large download into JS Blob'); },
        };
      }
      throw new Error(`unexpected fetch url: ${url}`);
    },
  });

  h.paintAdminBangumi(h.body, sampleBangumiStatus(), libsWithUnion, {}, sampleOverview());

  // Both cards must exist and strictly exclude virtual union library from physical checkboxes.
  assert.ok(h.doc.getElementById('extmeta-duplicates-card'), 'expected duplicates audit log card');
  assert.ok(h.doc.getElementById('extmeta-comicinfo-card'), 'expected ComicInfo.xml batch export card');
  const dupLibCbs = h.body.querySelectorAll('input[data-extmeta-dup-lib]');
  const ciLibCbs = h.body.querySelectorAll('input[data-extmeta-ci-lib]');
  assert.deepEqual(dupLibCbs.map((cb) => cb.value), ['lib-local-1', 'lib-115-2']);
  assert.deepEqual(ciLibCbs.map((cb) => cb.value), ['lib-local-1', 'lib-115-2']);

  // Verify default options: all physical libraries checked; ComicInfo defaults to edited_only.
  const dupAll = h.doc.getElementById('extmeta-dup-all-libs');
  const ciAll = h.doc.getElementById('extmeta-ci-all-libs');
  const ciEdited = h.doc.getElementById('extmeta-ci-scope-edited');
  const ciAllScraped = h.doc.getElementById('extmeta-ci-scope-all');
  assert.equal(dupAll.checked, true);
  assert.equal(ciAll.checked, true);
  assert.equal(ciEdited.checked, true);
  assert.equal(ciAllScraped.checked, false);

  // 1. Export duplicates log with default all physical libraries: HEAD preflight + native <a href download>.
  await h.doc.getElementById('extmeta-dup-export-btn').onclick();
  await flushMicrotasks();
  assert.equal(fetchCalls.length, 1);
  assert.equal(fetchCalls[0].url, '/admin/api/metadata/export-duplicates-log');
  assert.equal(fetchCalls[0].opts.method, 'HEAD');
  assert.equal(fetchCalls[0].opts.headers['X-FK115-UI'], '1');
  assert.equal(fetchCalls[0].opts.headers['X-FK115-User-Id'], 'admin');
  assert.equal(h.createdAnchors.at(-1).href, '/admin/api/metadata/export-duplicates-log');
  assert.equal(h.createdAnchors.at(-1).download, 'mangaalpha-duplicates-20250115.txt');

  // 2. Export ComicInfo.xml with default edited_only scope and all physical libraries.
  await h.doc.getElementById('extmeta-ci-export-btn').onclick();
  await flushMicrotasks();
  assert.equal(fetchCalls.length, 2);
  assert.equal(fetchCalls[1].url, '/admin/api/metadata/export-comicinfo-zip?scope=edited_only');
  assert.equal(fetchCalls[1].opts.method, 'HEAD');
  assert.equal(h.createdAnchors.at(-1).href, '/admin/api/metadata/export-comicinfo-zip?scope=edited_only');
  assert.equal(h.createdAnchors.at(-1).download, 'mangaalpha-comicinfo-20250115.zip');

  // 3. Switch ComicInfo scope to all_scraped and select a specific physical library; verify draft survives repaint.
  ciAllScraped.checked = true;
  ciAllScraped.onchange();
  assert.equal(ciEdited.checked, false);
  ciLibCbs[0].checked = true;
  ciLibCbs[0].onchange();
  assert.equal(ciAll.checked, false);

  h.paintAdminBangumi(h.body, sampleBangumiStatus(), libsWithUnion, {}, sampleOverview());
  assert.equal(h.doc.getElementById('extmeta-ci-scope-all').checked, true);
  assert.equal(h.doc.getElementById('extmeta-ci-all-libs').checked, false);

  await h.doc.getElementById('extmeta-ci-export-btn').onclick();
  await flushMicrotasks();
  assert.equal(fetchCalls.length, 3);
  assert.equal(fetchCalls[2].url, '/admin/api/metadata/export-comicinfo-zip?scope=all_scraped&libraryIds=lib-local-1');
  assert.equal(fetchCalls[2].opts.method, 'HEAD');
  assert.equal(h.createdAnchors.at(-1).href, '/admin/api/metadata/export-comicinfo-zip?scope=all_scraped&libraryIds=lib-local-1');

  // 4. Busy server (429 EXPORT_IN_PROGRESS) shows error toast and does NOT trigger anchor navigation.
  const anchorsBefore429 = h.createdAnchors.length;
  busyMode = true;
  await h.doc.getElementById('extmeta-ci-export-btn').onclick();
  await flushMicrotasks();
  assert.equal(h.createdAnchors.length, anchorsBefore429);
  assert.ok(h.toasts.some((t) => t.kind === 'error' && /正在进行/.test(t.msg)));

  // Confirm zero JS Blob buffering occurred across all streaming exports.
  assert.equal(blobCalled, false);
  assert.equal(h.blobDownloads.length, 0);
});
