'use strict';

const assert = require('node:assert/strict');
const fs = require('node:fs');
const { stripTypeScriptTypes } = require('node:module');
const path = require('node:path');
const vm = require('node:vm');

const repo = path.join(__dirname, '../..');
const bridgeFiles = [
  'ReaderPageUrlPolicy.ts',
  'ReaderProgressAndStorageSync.ts',
  'KomgaGraphqlShim.ts',
  'KomgaHostBridge.ts',
];
function stripBridgeModuleSyntax(ts) {
  const lines = ts.split(/\r?\n/);
  const out = [];
  let inImport = false;
  let inExportBlock = false;
  for (const line of lines) {
    if (inImport) {
      if (/\bfrom\s+['"][^'"]+['"];?\s*$/.test(line)) inImport = false;
      continue;
    }
    if (inExportBlock) {
      if (/\}(?:\s+from\s+['"][^'"]+['"])?;?\s*$/.test(line)) inExportBlock = false;
      continue;
    }
    if (/^import\b/.test(line)) {
      if (!/\bfrom\s+['"][^'"]+['"];?\s*$/.test(line)) inImport = true;
      continue;
    }
    if (/^export\s+(?:type\s+)?\{/.test(line)) {
      if (!/\}(?:\s+from\s+['"][^'"]+['"])?;?\s*$/.test(line)) inExportBlock = true;
      continue;
    }
    out.push(line.replace(/^export\s+(?=(?:const|let|var|function|class|interface|type|enum|async)\b)/, ''));
  }
  return out.join('\n');
}
const source = bridgeFiles
  .map((name) => stripBridgeModuleSyntax(fs.readFileSync(path.join(repo, 'web/reader/host', name), 'utf8')))
  .join('\n');
const bridgeScript = new vm.Script(
  stripTypeScriptTypes(source) + '\nglobalThis.bridge = KomgaHostBridge;\nglobalThis.RawLocalStorage = RawLocalStorage;',
);
const globalSetting = 'webui.reader.globalMeta';
const seriesSetting = 'webui.reader.series.example';
const pendingKey = 'fk115_reader_pending_meta_v1:u:reader';

function readerBrowser() {
  const storage = new Map();
  const localStorage = {
    getItem: (key) => storage.get(key) ?? null,
    setItem: (key, value) => storage.set(key, value),
    key: (index) => Array.from(storage.keys())[index] ?? null,
    get length() { return storage.size; },
  };
  const server = {
    remote: {},
    seriesMetadata: {},
    rejectPatches: false,
    requests: [],
    async fetch(url, init) {
      this.requests.push({ url, method: init.method });
      const expectedUser = init.headers.get('X-FK115-User-Id');
      const boot = init.headers.get('X-FK115-Reader-Boot') === '1';
      const headers = boot ? { 'X-FK115-User-Id': 'reader' } : {};
      const json = (body) => Response.json(body, { headers });
      const book = { id: 'book', seriesId: 'example' };
      if (url === '/api/v2/users/me') return json({ id: 'reader' });
      if (url === '/api/v1/series/example') return json({ id: 'example', booksCount: 1, metadata: this.seriesMetadata });
      if (url.startsWith('/api/v1/series/example/books?')) return json({ content: [book] });
      if (url === '/api/v1/books/book') return json(book);
      if (url === '/api/v1/books/book/pages') return json([{ number: 1 }]);
      if (/^\/api\/v1\/books\/book\/(previous|next)$/.test(url)) return new Response(null, { status: 404, headers });
      if (url.endsWith('/list')) {
        assert.ok(boot || expectedUser === 'reader');
        return json(Object.fromEntries(Object.entries(this.remote)
          .map(([key, meta]) => [key, { value: JSON.stringify(meta) }])));
      }
      assert.equal(expectedUser, 'reader');
      assert.equal(url, '/api/v1/client-settings/user');
      assert.equal(init.method, 'PATCH');
      if (this.rejectPatches) return new Response(null, { status: 503 });
      for (const [key, { changes }] of Object.entries(JSON.parse(init.body))) {
        const meta = this.remote[key] ??= {};
        for (const [field, value] of Object.entries(changes)) {
          if (value === null) delete meta[field];
          else meta[field] = value;
        }
      }
      return new Response(null, { status: 204 });
    },
  };
  function openReader() {
    const window = new EventTarget();
    const document = new EventTarget();
    const context = vm.createContext({
      window, document, localStorage, sessionStorage: {}, crypto: globalThis.crypto,
      Headers, URLSearchParams, fetch: server.fetch.bind(server),
    });
    bridgeScript.runInContext(context);
    const { bridge } = context;
    const resumable = (target, event) => new Promise((resolve) => {
      bridge.onReaderMetadataRefreshed = resolve;
      target.dispatchEvent(new Event(event));
    });
    return {
      bridge,
      document,
      reconnect: () => bridge.refreshReaderMetadata(),
      foreground: () => resumable(document, 'visibilitychange'),
    };
  }
  return { openReader, server, storage };
}

function readerNavHarness(options = {}) {
  const storage = new Map();
  const storageSets = [];
  if (options.storedEntry !== undefined) {
    storage.set('fk115_reader_entry_origin_v1', JSON.stringify(options.storedEntry));
  }
  const historyCalls = [];
  const assigned = [];
  const replaced = [];
  const location = {
    origin: 'https://alpha.test',
    pathname: options.pathname || '/reader/series/S1/book/B1',
    search: options.search || '',
    hash: options.hash || '',
    assign: (url) => assigned.push(url),
    replace: (url) => replaced.push(url),
  };
  const history = {
    state: options.historyState === undefined ? null : options.historyState,
    length: options.historyLength === undefined ? 2 : options.historyLength,
    go: (delta) => historyCalls.push(delta),
    replaceState: (state) => { history.state = state; },
  };
  const window = new EventTarget();
  window.location = location;
  window.history = history;
  if (options.navigation) window.navigation = options.navigation;
  const document = new EventTarget();
  document.referrer = options.referrer || '';
  const sessionStorage = {
    getItem: (key) => (storage.has(key) ? storage.get(key) : null),
    setItem: (key, value) => {
      storageSets.push(key);
      storage.set(key, String(value));
    },
    removeItem: (key) => storage.delete(key),
  };
  const navigationEntries = options.navType ? [{ type: options.navType }] : [];
  const performance = { getEntriesByType: (type) => (type === 'navigation' ? navigationEntries : []) };
  const fetchUrls = [];
  const fetchRequests = [];
  const fetchImpl = options.fetch || (async (url, init) => {
    fetchUrls.push(url);
    fetchRequests.push({ url, init });
    return new Response(null, { status: 503 });
  });
  const wrappedFetch = async (url, init) => {
    fetchUrls.push(url);
    fetchRequests.push({ url, init });
    return options.fetch ? options.fetch(url, init) : new Response(null, { status: 503 });
  };
  const localStorageStore = new Map(options.localStorageEntries || []);
  const localStorage = {
    getItem: (key) => (localStorageStore.has(key) ? localStorageStore.get(key) : null),
    setItem: (key, value) => localStorageStore.set(key, String(value)),
    removeItem: (key) => localStorageStore.delete(key),
    key: (index) => Array.from(localStorageStore.keys())[index] ?? null,
    get length() {
      return localStorageStore.size;
    },
  };
  const context = vm.createContext({
    window,
    document,
    sessionStorage,
    localStorage,
    performance,
    crypto: globalThis.crypto,
    Headers,
    URL,
    URLSearchParams,
    Response,
    Blob,
    ...(options.navigator ? { navigator: options.navigator } : {}),
    fetch: wrappedFetch,
    Promise,
    Date,
    Number,
    String,
    Boolean,
    Math,
    JSON,
    Object,
    Array,
    Map,
    Set,
    AbortController,
    setTimeout,
    clearTimeout,
    crypto,
    console,
  });
  bridgeScript.runInContext(context);
  return {
    bridge: context.bridge,
    assigned,
    replaced,
    historyCalls,
    storage,
    storageSets,
    localStorageStore,
    history,
    window,
    document,
    fetchUrls,
    fetchRequests,
  };
}

function readerWithActiveBook(options = {}) {
  const harness = readerNavHarness(options);
  harness.bridge.currentUserId = 'reader';
  harness.bridge.activeSeriesId = 'S1';
  harness.bridge.activeBookId = 'B1';
  harness.bridge.chaptersById.set(7, {
    chapterId: 7,
    mangaId: 1,
    seriesId: 'S1',
    bookId: 'B1',
    sourceOrder: 1,
    chapterNumber: 1,
    name: 'Vol 1',
    uploadDate: '0',
    pageCount: 10,
    sizeBytes: 1024,
    isRead: false,
    lastPageRead: 0,
    isBookmarked: false,
  });
  harness.bridge.activeChapterId = 7;
  return harness;
}

module.exports = {
  repo,
  bridgeScript,
  globalSetting,
  seriesSetting,
  pendingKey,
  readerBrowser,
  readerNavHarness,
  readerWithActiveBook,
};
