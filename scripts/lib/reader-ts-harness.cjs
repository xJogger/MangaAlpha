'use strict';

const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

const { ROOT_DIR, loadTypeScriptAPI } = require('../ui-bundle.cjs');

const HOST_DIR = path.join(ROOT_DIR, 'web/reader/host');

/** Clones VM-realm values into host-realm plain objects/arrays for strict deepEqual. */
function plain(value) {
  return JSON.parse(JSON.stringify(value));
}

/**
 * Compiles and executes real TypeScript modules under web/reader/host/ using
 * the TypeScript compiler API with real CommonJS module resolution (no slice
 * extraction or regex matching).
 */
function createReaderModuleLoader(sandboxOverrides = {}) {
  const ts = loadTypeScriptAPI();
  assert.ok(ts, 'TypeScript compiler API must be available');

  const moduleCache = new Map();
  const storageMap = new Map();
  const sessionMap = new Map();

  const makeStorage = (map) => ({
    get length() { return map.size; },
    key: (i) => Array.from(map.keys())[i] ?? null,
    getItem: (k) => (map.has(String(k)) ? map.get(String(k)) : null),
    setItem: (k, v) => { map.set(String(k), String(v)); },
    removeItem: (k) => { map.delete(String(k)); },
  });

  const localStorage = sandboxOverrides.localStorage || makeStorage(storageMap);
  const sessionStorage = sandboxOverrides.sessionStorage || makeStorage(sessionMap);

  const win = {
    location: {
      origin: 'http://127.0.0.1:25600',
      pathname: '/reader/series/S1/book/B1',
      search: '',
      hash: '',
      href: 'http://127.0.0.1:25600/reader/series/S1/book/B1',
      assign() {},
      replace() {},
      reload() {},
    },
    history: {
      length: 1,
      state: null,
      replaceState() {},
      pushState() {},
      go() {},
    },
    navigator: { onLine: true, sendBeacon: () => true },
    localStorage,
    sessionStorage,
    addEventListener() {},
    removeEventListener() {},
    dispatchEvent() { return true; },
    ...(sandboxOverrides.window || {}),
  };

  const doc = {
    hidden: false,
    referrer: '',
    title: '阅读器 · MangaAlpha',
    documentElement: { lang: 'zh-CN', dataset: {} },
    addEventListener() {},
    removeEventListener() {},
    ...(sandboxOverrides.document || {}),
  };

  const sandbox = {
    window: win,
    self: win,
    document: doc,
    localStorage,
    sessionStorage,
    navigator: win.navigator,
    fetch: sandboxOverrides.fetch || (async () => { throw new Error('unexpected fetch'); }),
    Headers,
    Response,
    Request,
    URL,
    URLSearchParams,
    Blob,
    AbortController,
    AbortSignal,
    DOMException,
    Event,
    crypto: globalThis.crypto,
    console,
    setTimeout: (fn, ms, ...args) => {
      const h = setTimeout(fn, ms, ...args);
      if (h && typeof h.unref === 'function') h.unref();
      return h;
    },
    clearTimeout,
    Date,
    Math,
    JSON,
    Map,
    Set,
    WeakMap,
    Promise,
    Error,
    Object,
    Array,
    Number,
    String,
    Boolean,
    RegExp,
    Symbol,
    Uint8Array,
    encodeURIComponent,
    decodeURIComponent,
    ...(sandboxOverrides.globals || {}),
  };
  const ctx = vm.createContext(sandbox);

  function loadModule(absPath) {
    const resolved = path.resolve(absPath);
    if (moduleCache.has(resolved)) return moduleCache.get(resolved).exports;

    const mod = { exports: {} };
    moduleCache.set(resolved, mod);

    const src = fs.readFileSync(resolved, 'utf8');
    const transpiled = ts.transpileModule(src, {
      fileName: path.basename(resolved),
      compilerOptions: {
        module: ts.ModuleKind.CommonJS,
        target: ts.ScriptTarget.ES2020,
        jsx: ts.JsxEmit.React,
        esModuleInterop: true,
      },
    }).outputText;

    const localRequire = (spec) => {
      if (sandboxOverrides.moduleMocks && Object.prototype.hasOwnProperty.call(sandboxOverrides.moduleMocks, spec)) {
        const mockVal = sandboxOverrides.moduleMocks[spec];
        return typeof mockVal === 'function' ? mockVal({ loadModule, HOST_DIR }) : mockVal;
      }
      if (spec === '@apollo/client') {
        return {
          ApolloLink: class ApolloLink {
            constructor(fn) { this.fn = fn; }
          },
        };
      }
      if (spec === 'rxjs') {
        return { from: (p) => p };
      }
      if (spec.startsWith('./') || spec.startsWith('../')) {
        return loadModule(path.resolve(path.dirname(resolved), spec));
      }
      if (spec.startsWith('@/host/')) {
        return loadModule(path.join(HOST_DIR, spec.slice('@/host/'.length)));
      }
      throw new Error(`Unsupported import ${spec} from ${resolved}`);
    };

    const wrapper = vm.runInContext(
      `(function(exports, require, module) {\n${transpiled}\n})`,
      ctx,
      { filename: path.relative(ROOT_DIR, resolved) },
    );
    wrapper(mod.exports, localRequire, mod);
    return mod.exports;
  }

  return {
    loadHost: (rel) => loadModule(path.join(HOST_DIR, rel)),
    storageMap,
    sessionMap,
    sandbox,
    win,
  };
}

module.exports = {
  HOST_DIR,
  plain,
  createReaderModuleLoader,
};
