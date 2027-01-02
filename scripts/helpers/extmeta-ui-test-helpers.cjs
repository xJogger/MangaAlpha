'use strict';

const assert = require('node:assert/strict');
const vm = require('node:vm');
const { readAppJSSource, extractAppJSSlice } = require('../ui-bundle.cjs');

const appSource = readAppJSSource();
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
  const tokenRe = /<!--|<\/?([a-zA-Z0-9-]+)((?:[^>"']|"[^"]*"|'[^']*')*)>/g;
  let lastIndex = 0;
  let m;
  while ((m = tokenRe.exec(src)) !== null) {
    const full = m[0];
    if (full === '<!--') {
      const closeIdx = src.indexOf('-->', tokenRe.lastIndex);
      if (closeIdx < 0) continue;
      if (m.index > lastIndex) {
        const textNode = makeNode('#text');
        textNode.text = decodeHTML(src.slice(lastIndex, m.index));
        stack[stack.length - 1].children.push(textNode);
      }
      lastIndex = closeIdx + 3;
      tokenRe.lastIndex = lastIndex;
      continue;
    }
    if (m.index > lastIndex) {
      const textNode = makeNode('#text');
      textNode.text = decodeHTML(src.slice(lastIndex, m.index));
      stack[stack.length - 1].children.push(textNode);
    }
    lastIndex = tokenRe.lastIndex;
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


module.exports = {
  appSource,
  actionMenuSource,
  coverReextractSource,
  librariesSource,
  chainSource,
  decodeHTML,
  parseAttrs,
  parseStyle,
  VOID_TAGS,
  parseRenderedHTML,
  normText,
  findLibraryCardNode,
  getLibraryCardActions,
  getTopLevelActionLabels,
  createFakeDOM,
  flushMicrotasks,
  loadAdminScraperContext,
  sampleBangumiStatus,
  sampleOverview,
  sampleLibraries,
};
