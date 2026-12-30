'use strict';

/**
 * Deterministic Full-SPA Runtime Test Harness for MangaAlpha Web UI (`scripts/*.test.cjs`).
 *
 * Design principles ("Pin contracts, not internals"):
 * 1. Boots all 14 real `internal/httpserver/static/ui/src/*.js` shards inside an isolated
 *    Node `vm` context (precompiled `vm.Script` cached once per process for <10ms boot).
 *    Supports `process.env.MA_TEST_UI_SRC_DIR` for zero-worktree-touch `/tmp` mutant checks.
 * 2. Real tree-structured HTML5 fragment parser + 3-phase W3C event dispatch (capture,
 *    target, bubble, `stopImmediatePropagation`, `AbortSignal` listener cleanup) + full
 *    compound CSS selector engine (`#id`, `.cls`, `[attr*=val]`, `:checked`, `:not(...)`,
 *    descendant/child/sibling combinators).
 * 3. Zero timer/RAF race conditions: `requestAnimationFrame` NEVER uses `setTimeout(0)`;
 *    both RAF frames and virtual `setTimeout`/`setInterval` clocks advance deterministically
 *    via `stepRaf()`, `flushRaf()`, `advanceTime(ms)`, `flushMicrotasks()`, and `settle()`.
 * 4. Circular-reference-safe assertions: every DOM node implements `[util.inspect.custom]`
 *    and `assertNodeAbsent`/`assertNodePresent` avoid dumping recursive parent/child graphs.
 */

const assert = require('node:assert/strict');
const path = require('node:path');
const util = require('node:util');
const vm = require('node:vm');
const { UI_SRC_DIR, readAppJSSource } = require('../ui-bundle.cjs');

// ---------------------------------------------------------------------------
// 1. Precompiled SPA `vm.Script` Cache (supports `MA_TEST_UI_SRC_DIR` mutants)
// ---------------------------------------------------------------------------

const compiledScriptCache = new Map();

function resolveUiSrcDir(explicitDir) {
  if (explicitDir) return path.resolve(explicitDir);
  if (process.env.MA_TEST_UI_SRC_DIR) return path.resolve(process.env.MA_TEST_UI_SRC_DIR);
  return UI_SRC_DIR;
}

function getCompiledSpaScript(opts = {}) {
  const srcDir = resolveUiSrcDir(opts.uiSrcDir);
  const stripGlobalsKey = Array.isArray(opts.stripSourcePatterns) ? JSON.stringify(opts.stripSourcePatterns) : '';
  const cacheKey = `${srcDir}::${stripGlobalsKey}`;
  let entry = compiledScriptCache.get(cacheKey);
  if (!entry) {
    const source = readAppJSSource({ srcDir });
    const script = new vm.Script(source, { filename: 'app.js' });
    entry = { source, script, srcDir };
    compiledScriptCache.set(cacheKey, entry);
  }
  return entry;
}

// ---------------------------------------------------------------------------
// 2. HTML Entities & HTML5 Fragment Parser
// ---------------------------------------------------------------------------

const VOID_TAGS = new Set([
  'AREA', 'BASE', 'BR', 'COL', 'EMBED', 'HR', 'IMG', 'INPUT',
  'LINK', 'META', 'PARAM', 'SOURCE', 'TRACK', 'WBR',
]);

const RAW_TEXT_TAGS = new Set(['SCRIPT', 'STYLE', 'TEXTAREA', 'TITLE']);

const BOOLEAN_ATTRS = new Set([
  'disabled', 'checked', 'hidden', 'readonly', 'required',
  'multiple', 'selected', 'open', 'inert', 'autofocus', 'novalidate',
]);

const NAMED_ENTITIES = {
  amp: '&',
  lt: '<',
  gt: '>',
  quot: '"',
  apos: "'",
  nbsp: '\u00A0',
  mdash: '\u2014',
  ndash: '\u2013',
  hellip: '\u2026',
  middot: '\u00B7',
  bull: '\u2022',
  rarr: '\u2192',
  larr: '\u2190',
  times: '\u00D7',
  copy: '\u00A9',
};

function decodeHtmlEntities(raw) {
  const str = String(raw ?? '');
  if (!str.includes('&')) return str;
  return str.replace(/&(?:#(\d+)|#x([0-9a-fA-F]+)|([a-zA-Z0-9]+));/g, (full, dec, hex, named) => {
    if (dec !== undefined) {
      const cp = Number.parseInt(dec, 10);
      return Number.isFinite(cp) && cp >= 0 && cp <= 0x10FFFF ? String.fromCodePoint(cp) : full;
    }
    if (hex !== undefined) {
      const cp = Number.parseInt(hex, 16);
      return Number.isFinite(cp) && cp >= 0 && cp <= 0x10FFFF ? String.fromCodePoint(cp) : full;
    }
    if (named && Object.prototype.hasOwnProperty.call(NAMED_ENTITIES, named)) {
      return NAMED_ENTITIES[named];
    }
    return full;
  });
}

function escapeHtmlText(raw) {
  return String(raw ?? '')
    .replace(/&/g, '&amp;')
    .replace(/</g, '&lt;')
    .replace(/>/g, '&gt;');
}

function escapeHtmlAttr(raw) {
  return escapeHtmlText(raw).replace(/"/g, '&quot;');
}

function camelToDataAttr(prop) {
  return 'data-' + String(prop).replace(/[A-Z]/g, (ch) => `-${ch.toLowerCase()}`);
}

function dataAttrToCamel(attr) {
  return String(attr)
    .slice(5)
    .replace(/-([a-z0-9])/gi, (_, ch) => ch.toUpperCase());
}

// ---------------------------------------------------------------------------
// 3. W3C 3-Phase DOM Event Implementation
// ---------------------------------------------------------------------------

const NON_BUBBLING_EVENTS = new Set([
  'focus', 'blur', 'load', 'error', 'mouseenter', 'mouseleave', 'scroll', 'abort', 'progress', 'loadend',
]);

class DomEvent {
  constructor(type, init = {}) {
    this.type = String(type);
    this.bubbles = init.bubbles !== undefined ? Boolean(init.bubbles) : !NON_BUBBLING_EVENTS.has(this.type);
    this.cancelable = init.cancelable !== undefined ? Boolean(init.cancelable) : true;
    this.composed = Boolean(init.composed);
    this.detail = init.detail !== undefined ? init.detail : null;
    this.key = init.key === null ? null : (init.key !== undefined ? String(init.key) : '');
    this.code = init.code !== undefined ? String(init.code) : '';
    this.keyCode = init.keyCode !== undefined ? Number(init.keyCode) : 0;
    this.button = init.button !== undefined ? Number(init.button) : 0;
    this.buttons = init.buttons !== undefined ? Number(init.buttons) : 0;
    this.clientX = init.clientX !== undefined ? Number(init.clientX) : 0;
    this.clientY = init.clientY !== undefined ? Number(init.clientY) : 0;
    this.ctrlKey = Boolean(init.ctrlKey);
    this.metaKey = Boolean(init.metaKey);
    this.shiftKey = Boolean(init.shiftKey);
    this.altKey = Boolean(init.altKey);
    this.isComposing = Boolean(init.isComposing);
    this.dataTransfer = init.dataTransfer || null;
    this.clipboardData = init.clipboardData || null;
    this.origin = init.origin !== undefined ? String(init.origin) : '';
    this.data = init.data !== undefined ? init.data : undefined;
    this.persisted = Boolean(init.persisted);
    this.state = init.state !== undefined ? init.state : null;
    this.relatedTarget = init.relatedTarget || null;
    this.target = null;
    this.currentTarget = null;
    this.eventPhase = 0;
    this.defaultPrevented = false;
    this._propagationStopped = false;
    this._immediateStopped = false;
    this.timeStamp = Date.now();
    for (const [k, v] of Object.entries(init)) {
      if (!(k in this)) this[k] = v;
    }
  }

  preventDefault() {
    if (this.cancelable) this.defaultPrevented = true;
  }

  stopPropagation() {
    this._propagationStopped = true;
  }

  stopImmediatePropagation() {
    this._immediateStopped = true;
    this._propagationStopped = true;
  }

  [util.inspect.custom]() {
    return `[DomEvent ${this.type}${this.key ? ` key=${this.key}` : ''}]`;
  }
}

class DomCustomEvent extends DomEvent {
  constructor(type, init = {}) {
    super(type, init);
  }
}

class EventTargetMixin {
  constructor() {
    this._listeners = new Map();
  }

  addEventListener(type, listener, options = false) {
    if (typeof listener !== 'function') return;
    const t = String(type);
    const capture = typeof options === 'boolean' ? options : Boolean(options && options.capture);
    const once = typeof options === 'object' && options !== null ? Boolean(options.once) : false;
    const signal = typeof options === 'object' && options !== null ? options.signal : null;
    if (signal && signal.aborted) return;

    let list = this._listeners.get(t);
    if (!list) {
      list = [];
      this._listeners.set(t, list);
    }
    if (list.some((item) => item.listener === listener && item.capture === capture)) {
      return;
    }
    const record = { listener, capture, once, removed: false };
    list.push(record);
    if (signal && typeof signal.addEventListener === 'function') {
      signal.addEventListener('abort', () => {
        this.removeEventListener(t, listener, capture);
      }, { once: true });
    }
  }

  removeEventListener(type, listener, options = false) {
    const t = String(type);
    const capture = typeof options === 'boolean' ? options : Boolean(options && options.capture);
    const list = this._listeners.get(t);
    if (!list) return;
    const idx = list.findIndex((item) => item.listener === listener && item.capture === capture);
    if (idx >= 0) {
      list[idx].removed = true;
      list.splice(idx, 1);
    }
  }

  _invokeListeners(event, phase) {
    const list = this._listeners.get(event.type);
    const snapshot = list ? list.slice() : [];
    event.currentTarget = this;
    event.eventPhase = phase;

    for (const rec of snapshot) {
      if (rec.removed) continue;
      if (phase === 1 && !rec.capture) continue;
      if (phase === 3 && rec.capture) continue;
      if (rec.once) {
        this.removeEventListener(event.type, rec.listener, rec.capture);
      }
      rec.listener.call(this, event);
      if (event._immediateStopped) return;
    }

    // Inline `on<type>` IDL handler runs at Target (2) or Bubble (3) phase.
    if (phase === 2 || phase === 3) {
      const prop = `on${event.type}`;
      const inlineFn = this[prop];
      if (typeof inlineFn === 'function') {
        const ret = inlineFn.call(this, event);
        if (ret === false) event.preventDefault();
      }
    }
  }

  dispatchEvent(rawEvent) {
    const event = rawEvent instanceof DomEvent
      ? rawEvent
      : Object.assign(new DomEvent(rawEvent?.type || 'unknown', rawEvent || {}), rawEvent || {});
    if (!event.target) event.target = this;

    // Build propagation path from root down to `this`.
    const ancestors = [];
    let cur = this.parentElement || null;
    while (cur) {
      ancestors.push(cur);
      cur = cur.parentElement || null;
    }
    const doc = this._ownerDocument || (this.nodeType === 9 ? this : null);
    if (doc && this !== doc && !ancestors.includes(doc)) {
      // Only propagate through document/window if connected or targeting document directly
      if (this.isConnected || this === doc.documentElement || this === doc.body) {
        ancestors.push(doc);
        if (doc.defaultView && event.type !== 'load') {
          ancestors.push(doc.defaultView);
        }
      }
    } else if (this === doc && doc.defaultView && event.type !== 'load') {
      ancestors.push(doc.defaultView);
    }

    const capturePath = ancestors.slice().reverse();

    // Phase 1: Capture
    for (const node of capturePath) {
      if (event._propagationStopped) break;
      node._invokeListeners(event, 1);
    }

    // Phase 2: Target
    if (!event._propagationStopped) {
      this._invokeListeners(event, 2);
    }

    // Phase 3: Bubble
    if (event.bubbles && !event._propagationStopped) {
      for (const node of ancestors) {
        if (event._propagationStopped) break;
        node._invokeListeners(event, 3);
      }
    }

    event.currentTarget = null;
    event.eventPhase = 0;
    return !event.defaultPrevented;
  }
}

// ---------------------------------------------------------------------------
// 4. DOM Nodes (`DomText`, `DomElement`, `DomDocument`) & CSS Selector Engine
// ---------------------------------------------------------------------------

class DomText {
  constructor(text, ownerDocument) {
    this.nodeType = 3;
    this.nodeName = '#text';
    this.data = String(text ?? '');
    this.parentElement = null;
    this._ownerDocument = ownerDocument || null;
  }

  get parentNode() { return this.parentElement; }
  get textContent() { return this.data; }
  set textContent(val) { this.data = String(val ?? ''); }
  get isConnected() { return Boolean(this.parentElement && this.parentElement.isConnected); }

  remove() {
    if (this.parentElement) this.parentElement.removeChild(this);
  }

  cloneNode() {
    return new DomText(this.data, this._ownerDocument);
  }

  [util.inspect.custom]() {
    const preview = this.data.length > 40 ? `${this.data.slice(0, 40)}…` : this.data;
    return `[DomText ${JSON.stringify(preview)}]`;
  }
}

function createStyleProxy(element) {
  const store = new Map();

  const syncFromCssText = (raw) => {
    store.clear();
    const text = String(raw ?? '');
    for (const part of text.split(';')) {
      const colon = part.indexOf(':');
      if (colon <= 0) continue;
      const k = part.slice(0, colon).trim();
      const v = part.slice(colon + 1).trim();
      if (k) store.set(k.startsWith('--') ? k : k.toLowerCase(), v);
    }
  };

  const toCssText = () => {
    const chunks = [];
    for (const [k, v] of store.entries()) {
      if (v !== '' && v != null) chunks.push(`${k}:${v}`);
    }
    return chunks.join(';');
  };

  const normalizeProp = (prop) => {
    const s = String(prop);
    if (s.startsWith('--')) return s;
    return s.replace(/[A-Z]/g, (m) => `-${m.toLowerCase()}`).toLowerCase();
  };

  const api = {
    setProperty(name, val) {
      const key = normalizeProp(name);
      if (val == null || val === '') store.delete(key);
      else store.set(key, String(val));
      element._syncStyleAttr(toCssText());
    },
    getPropertyValue(name) {
      const key = normalizeProp(name);
      return store.get(key) || '';
    },
    removeProperty(name) {
      const key = normalizeProp(name);
      const prev = store.get(key) || '';
      store.delete(key);
      element._syncStyleAttr(toCssText());
      return prev;
    },
    _syncFromAttr: syncFromCssText,
  };

  return new Proxy(api, {
    get(target, prop, receiver) {
      if (typeof prop === 'symbol' || prop in target) return Reflect.get(target, prop, receiver);
      if (prop === 'cssText') return toCssText();
      return store.get(normalizeProp(prop)) || '';
    },
    set(target, prop, val) {
      if (typeof prop === 'symbol' || prop in target) {
        target[prop] = val;
        return true;
      }
      if (prop === 'cssText') {
        syncFromCssText(val);
        element._syncStyleAttr(toCssText());
        return true;
      }
      api.setProperty(prop, val);
      return true;
    },
  });
}

function createClassList(element) {
  const readTokens = () => {
    const raw = element._attrs.get('class') || '';
    return raw.split(/\s+/).filter(Boolean);
  };
  const writeTokens = (tokens) => {
    const next = tokens.join(' ');
    if (next) element._attrs.set('class', next);
    else element._attrs.delete('class');
  };

  return {
    get value() { return element._attrs.get('class') || ''; },
    set value(v) { element.className = v; },
    get length() { return readTokens().length; },
    item(i) { return readTokens()[i] ?? null; },
    contains(token) { return readTokens().includes(String(token)); },
    add(...tokens) {
      const set = new Set(readTokens());
      for (const t of tokens) {
        const s = String(t).trim();
        if (s) set.add(s);
      }
      writeTokens(Array.from(set));
    },
    remove(...tokens) {
      const drop = new Set(tokens.map((t) => String(t).trim()));
      writeTokens(readTokens().filter((t) => !drop.has(t)));
    },
    toggle(token, force) {
      const t = String(token).trim();
      const has = this.contains(t);
      if (force === true) {
        if (!has) this.add(t);
        return true;
      }
      if (force === false) {
        if (has) this.remove(t);
        return false;
      }
      if (has) {
        this.remove(t);
        return false;
      }
      this.add(t);
      return true;
    },
    replace(oldToken, newToken) {
      const list = readTokens();
      const idx = list.indexOf(String(oldToken));
      if (idx < 0) return false;
      list[idx] = String(newToken);
      writeTokens(Array.from(new Set(list)));
      return true;
    },
    [Symbol.iterator]() {
      return readTokens()[Symbol.iterator]();
    },
  };
}

function createDatasetProxy(element) {
  return new Proxy({}, {
    get(_t, prop) {
      if (typeof prop !== 'string') return undefined;
      const attr = camelToDataAttr(prop);
      return element._attrs.has(attr) ? element._attrs.get(attr) : undefined;
    },
    set(_t, prop, val) {
      if (typeof prop === 'string') {
        element.setAttribute(camelToDataAttr(prop), String(val));
      }
      return true;
    },
    deleteProperty(_t, prop) {
      if (typeof prop === 'string') {
        element.removeAttribute(camelToDataAttr(prop));
      }
      return true;
    },
    has(_t, prop) {
      return typeof prop === 'string' && element._attrs.has(camelToDataAttr(prop));
    },
    ownKeys() {
      const keys = [];
      for (const k of element._attrs.keys()) {
        if (k.startsWith('data-') && k.length > 5) keys.push(dataAttrToCamel(k));
      }
      return keys;
    },
    getOwnPropertyDescriptor(_t, prop) {
      if (typeof prop === 'string' && element._attrs.has(camelToDataAttr(prop))) {
        return {
          configurable: true,
          enumerable: true,
          writable: true,
          value: element._attrs.get(camelToDataAttr(prop)),
        };
      }
      return undefined;
    },
  });
}

class DomElement extends EventTargetMixin {
  constructor(tagName, ownerDocument) {
    super();
    this.nodeType = 1;
    this.tagName = String(tagName || 'DIV').toUpperCase();
    this.nodeName = this.tagName;
    this._ownerDocument = ownerDocument || null;
    this.parentElement = null;
    this.childNodes = [];
    this._attrs = new Map();
    this._SyncingStyle = false;
    this.style = createStyleProxy(this);
    this.classList = createClassList(this);
    this.dataset = createDatasetProxy(this);

    // Stateful form/media fields
    this._value = '';
    this._dirtyValue = false;
    this._checked = false;
    this._dirtyChecked = false;
    this.indeterminate = false;
    this.files = [];
    this.complete = true;
    this.naturalWidth = 300;
    this.naturalHeight = 420;
    this.scrollTop = 0;
    this.scrollLeft = 0;
    this.scrollWidth = 360;
    this.scrollHeight = 600;
    this.clientWidth = this.tagName === 'HTML' ? 1280 : 320;
    this.clientHeight = this.tagName === 'HTML' ? 800 : 120;
    this.offsetWidth = 160;
    this.offsetHeight = 40;
    this.offsetTop = 0;
    this.offsetLeft = 0;
    this._rect = null;
    this._isConnectedOverride = undefined;
  }

  get ownerDocument() { return this._ownerDocument; }
  get parentNode() { return this.parentElement; }

  get isConnected() {
    if (this._isConnectedOverride !== undefined) return Boolean(this._isConnectedOverride);
    if (!this._ownerDocument) return false;
    let cur = this;
    while (cur) {
      if (cur === this._ownerDocument.documentElement) return true;
      cur = cur.parentElement;
    }
    return false;
  }

  set isConnected(val) {
    this._isConnectedOverride = Boolean(val);
  }

  get children() {
    return this.childNodes.filter((n) => n.nodeType === 1);
  }

  get firstChild() { return this.childNodes[0] || null; }
  get lastChild() { return this.childNodes[this.childNodes.length - 1] || null; }
  get firstElementChild() { return this.children[0] || null; }
  get lastElementChild() {
    const els = this.children;
    return els[els.length - 1] || null;
  }

  get previousSibling() {
    if (!this.parentElement) return null;
    const idx = this.parentElement.childNodes.indexOf(this);
    return idx > 0 ? this.parentElement.childNodes[idx - 1] : null;
  }

  get nextSibling() {
    if (!this.parentElement) return null;
    const idx = this.parentElement.childNodes.indexOf(this);
    return idx >= 0 && idx < this.parentElement.childNodes.length - 1
      ? this.parentElement.childNodes[idx + 1]
      : null;
  }

  get previousElementSibling() {
    if (!this.parentElement) return null;
    const els = this.parentElement.children;
    const idx = els.indexOf(this);
    return idx > 0 ? els[idx - 1] : null;
  }

  get nextElementSibling() {
    if (!this.parentElement) return null;
    const els = this.parentElement.children;
    const idx = els.indexOf(this);
    return idx >= 0 && idx < els.length - 1 ? els[idx + 1] : null;
  }

  // --- Standard Attribute & Property Reflection ---

  _syncStyleAttr(cssText) {
    if (this._SyncingStyle) return;
    this._SyncingStyle = true;
    try {
      if (cssText) this._attrs.set('style', cssText);
      else this._attrs.delete('style');
    } finally {
      this._SyncingStyle = false;
    }
  }

  get id() { return this._attrs.get('id') || ''; }
  set id(v) {
    const s = String(v ?? '');
    if (s) this.setAttribute('id', s);
    else this.removeAttribute('id');
  }

  get className() { return this._attrs.get('class') || ''; }
  set className(v) {
    const s = String(v ?? '');
    if (s) this.setAttribute('class', s);
    else this.removeAttribute('class');
  }

  get lang() { return this._attrs.get('lang') || ''; }
  set lang(v) { this.setAttribute('lang', String(v ?? '')); }

  get title() { return this._attrs.get('title') || ''; }
  set title(v) { this.setAttribute('title', String(v ?? '')); }

  get name() { return this._attrs.get('name') || ''; }
  set name(v) { this.setAttribute('name', String(v ?? '')); }

  get placeholder() { return this._attrs.get('placeholder') || ''; }
  set placeholder(v) { this.setAttribute('placeholder', String(v ?? '')); }

  get role() { return this._attrs.get('role') || ''; }
  set role(v) { this.setAttribute('role', String(v ?? '')); }

  get type() {
    const raw = this._attrs.get('type');
    if (raw != null && raw !== '') return raw.toLowerCase();
    if (this.tagName === 'BUTTON') return 'submit';
    if (this.tagName === 'INPUT') return 'text';
    return '';
  }
  set type(v) { this.setAttribute('type', String(v ?? '')); }

  get disabled() { return this._attrs.has('disabled'); }
  set disabled(v) { this.toggleAttribute('disabled', Boolean(v)); }

  get hidden() { return this._attrs.has('hidden'); }
  set hidden(v) { this.toggleAttribute('hidden', Boolean(v)); }

  get readOnly() { return this._attrs.has('readonly'); }
  set readOnly(v) { this.toggleAttribute('readonly', Boolean(v)); }

  get required() { return this._attrs.has('required'); }
  set required(v) { this.toggleAttribute('required', Boolean(v)); }

  get multiple() { return this._attrs.has('multiple'); }
  set multiple(v) { this.toggleAttribute('multiple', Boolean(v)); }

  get open() { return this._attrs.has('open'); }
  set open(v) { this.toggleAttribute('open', Boolean(v)); }

  get selected() { return this._dirtyChecked ? this._checked : this._attrs.has('selected'); }
  set selected(v) {
    this._dirtyChecked = true;
    this._checked = Boolean(v);
  }

  get checked() { return this._dirtyChecked ? this._checked : this._attrs.has('checked'); }
  set checked(v) {
    this._dirtyChecked = true;
    this._checked = Boolean(v);
  }

  get src() {
    const raw = this._attrs.get('src');
    if (raw == null || raw === '') return '';
    return this._resolveUrl(raw);
  }
  set src(v) {
    this.setAttribute('src', String(v ?? ''));
  }

  get href() {
    const raw = this._attrs.get('href');
    if (raw == null || raw === '') return '';
    return this._resolveUrl(raw);
  }
  set href(v) {
    this.setAttribute('href', String(v ?? ''));
  }

  _resolveUrl(raw) {
    const s = String(raw ?? '');
    if (!s) return '';
    if (/^(?:https?:|blob:|data:|mailto:|javascript:)/i.test(s)) return s;
    const base = this._ownerDocument?._getBaseHref?.() || 'http://127.0.0.1:25600/';
    try {
      return new URL(s, base).href;
    } catch (_) {
      return s;
    }
  }

  get options() {
    if (this.tagName !== 'SELECT') return [];
    return this.querySelectorAll('option');
  }

  get selectedOptions() {
    if (this.tagName !== 'SELECT') return [];
    const opts = this.options;
    if (this.multiple) return opts.filter((o) => o.selected);
    const curVal = this.value;
    const match = opts.find((o) => o.value === curVal);
    return match ? [match] : [];
  }

  get selectedIndex() {
    if (this.tagName !== 'SELECT') return -1;
    const opts = this.options;
    const curVal = this.value;
    return opts.findIndex((o) => o.value === curVal);
  }

  set selectedIndex(idx) {
    if (this.tagName !== 'SELECT') return;
    const opts = this.options;
    const target = opts[Number(idx)];
    this.value = target ? target.value : '';
  }

  get value() {
    if (this.tagName === 'OPTION') {
      return this._attrs.has('value') ? this._attrs.get('value') : this.textContent.trim();
    }
    if (this.tagName === 'SELECT') {
      const opts = this.options;
      if (this._dirtyValue) {
        if (this._value === '' || opts.some((o) => o.value === this._value)) return this._value;
      }
      const explicit = opts.find((o) => o.selected);
      if (explicit) return explicit.value;
      return opts.length > 0 ? opts[0].value : '';
    }
    if (this.tagName === 'TEXTAREA') {
      return this._dirtyValue ? this._value : this.textContent;
    }
    if (this._dirtyValue) return this._value;
    return this._attrs.get('value') ?? '';
  }

  set value(val) {
    const str = String(val ?? '');
    this._dirtyValue = true;
    this._value = str;
    if (this.tagName === 'SELECT') {
      const opts = this.options;
      let matched = false;
      for (const opt of opts) {
        const isMatch = !matched && opt.value === str;
        opt._dirtyChecked = true;
        opt._checked = isMatch;
        if (isMatch) matched = true;
      }
      if (!matched) this._value = '';
    }
  }

  get form() {
    let cur = this.parentElement;
    while (cur) {
      if (cur.tagName === 'FORM') return cur;
      cur = cur.parentElement;
    }
    return null;
  }

  get elements() {
    if (this.tagName !== 'FORM') return [];
    const controls = this.querySelectorAll('input, select, textarea, button');
    return new Proxy(controls, {
      get(target, prop, receiver) {
        if (typeof prop === 'symbol' || prop in target || /^(?:0|[1-9]\d*)$/.test(String(prop))) {
          return Reflect.get(target, prop, receiver);
        }
        const key = String(prop);
        const matches = target.filter((el) => el.name === key || el.id === key);
        if (matches.length === 0) return undefined;
        if (matches.length === 1) return matches[0];
        // RadioNodeList-compatible multi-control collection with `.value` getter/setter
        return Object.defineProperty(matches, 'value', {
          configurable: true,
          get() {
            const checkedRadio = matches.find((el) => el.type === 'radio' && el.checked);
            return checkedRadio ? checkedRadio.value : (matches[0]?.value ?? '');
          },
          set(nextVal) {
            const s = String(nextVal ?? '');
            for (const el of matches) {
              if (el.type === 'radio') el.checked = (el.value === s);
            }
          },
        });
      },
    });
  }

  setAttribute(name, value) {
    const k = String(name).toLowerCase();
    const v = String(value ?? '');
    this._attrs.set(k, v);
    if (k === 'style' && !this._SyncingStyle) {
      this.style._syncFromAttr(v);
    }
    if (k === 'value' && !this._dirtyValue) {
      this._value = v;
    }
    if (k === 'checked' && !this._dirtyChecked) {
      this._checked = true;
    }
  }

  getAttribute(name) {
    const k = String(name).toLowerCase();
    return this._attrs.has(k) ? this._attrs.get(k) : null;
  }

  hasAttribute(name) {
    return this._attrs.has(String(name).toLowerCase());
  }

  removeAttribute(name) {
    const k = String(name).toLowerCase();
    this._attrs.delete(k);
    if (k === 'style' && !this._SyncingStyle) {
      this.style._syncFromAttr('');
    }
    if (k === 'checked' && !this._dirtyChecked) {
      this._checked = false;
    }
  }

  toggleAttribute(name, force) {
    const k = String(name).toLowerCase();
    const has = this._attrs.has(k);
    const shouldHave = force !== undefined ? Boolean(force) : !has;
    if (shouldHave) {
      if (!has) this.setAttribute(k, '');
      return true;
    }
    if (has) this.removeAttribute(k);
    return false;
  }

  // --- Tree Manipulation ---

  _detachSubtree() {
    this.parentElement = null;
  }

  appendChild(child) {
    if (!child) return child;
    if (child.nodeType === 11 && Array.isArray(child.childNodes)) {
      for (const c of child.childNodes.slice()) this.appendChild(c);
      return child;
    }
    if (child.parentElement) {
      child.parentElement.removeChild(child);
    }
    child.parentElement = this;
    child._ownerDocument = this._ownerDocument;
    this.childNodes.push(child);
    return child;
  }

  insertBefore(newNode, refNode) {
    if (!refNode) return this.appendChild(newNode);
    const idx = this.childNodes.indexOf(refNode);
    if (idx < 0) return this.appendChild(newNode);
    if (newNode.parentElement) newNode.parentElement.removeChild(newNode);
    newNode.parentElement = this;
    newNode._ownerDocument = this._ownerDocument;
    this.childNodes.splice(idx, 0, newNode);
    return newNode;
  }

  removeChild(child) {
    const idx = this.childNodes.indexOf(child);
    if (idx >= 0) {
      this.childNodes.splice(idx, 1);
      child._detachSubtree?.();
      child.parentElement = null;
    }
    return child;
  }

  replaceChild(newChild, oldChild) {
    const idx = this.childNodes.indexOf(oldChild);
    if (idx < 0) return this.appendChild(newChild);
    if (newChild.parentElement) newChild.parentElement.removeChild(newChild);
    oldChild.parentElement = null;
    newChild.parentElement = this;
    newChild._ownerDocument = this._ownerDocument;
    this.childNodes[idx] = newChild;
    return oldChild;
  }

  _coerceNodes(items) {
    return items.map((item) => (typeof item === 'object' && item !== null && item.nodeType
      ? item
      : new DomText(String(item ?? ''), this._ownerDocument)));
  }

  append(...items) {
    for (const n of this._coerceNodes(items)) this.appendChild(n);
  }

  prepend(...items) {
    const first = this.firstChild;
    for (const n of this._coerceNodes(items)) this.insertBefore(n, first);
  }

  replaceChildren(...items) {
    for (const c of this.childNodes) c.parentElement = null;
    this.childNodes = [];
    if (this.tagName === 'SELECT') {
      this._dirtyValue = false;
      this._value = '';
    }
    this.append(...items);
  }

  remove() {
    if (this.parentElement) this.parentElement.removeChild(this);
  }

  replaceWith(...items) {
    const parent = this.parentElement;
    if (!parent) return;
    const next = this.nextSibling;
    parent.removeChild(this);
    for (const n of this._coerceNodes(items)) {
      parent.insertBefore(n, next);
    }
  }

  before(...items) {
    const parent = this.parentElement;
    if (!parent) return;
    for (const n of this._coerceNodes(items)) parent.insertBefore(n, this);
  }

  after(...items) {
    const parent = this.parentElement;
    if (!parent) return;
    const next = this.nextSibling;
    for (const n of this._coerceNodes(items)) parent.insertBefore(n, next);
  }

  contains(other) {
    if (!other) return false;
    let cur = other;
    while (cur) {
      if (cur === this) return true;
      cur = cur.parentElement || null;
    }
    return false;
  }

  cloneNode(deep = false) {
    const copy = new DomElement(this.tagName, this._ownerDocument);
    for (const [k, v] of this._attrs.entries()) copy.setAttribute(k, v);
    if (this._dirtyValue) {
      copy._dirtyValue = true;
      copy._value = this._value;
    }
    if (this._dirtyChecked) {
      copy._dirtyChecked = true;
      copy._checked = this._checked;
    }
    if (deep) {
      for (const c of this.childNodes) copy.appendChild(c.cloneNode(true));
    }
    return copy;
  }

  // --- HTML Serialization & Parsing ---

  get textContent() {
    let out = '';
    for (const c of this.childNodes) out += c.textContent;
    return out;
  }

  set textContent(val) {
    for (const c of this.childNodes) c.parentElement = null;
    this.childNodes = [];
    const str = String(val ?? '');
    if (str !== '') {
      this.appendChild(new DomText(str, this._ownerDocument));
    }
    if (this.tagName === 'TEXTAREA' && !this._dirtyValue) {
      this._value = str;
    }
  }

  get innerText() { return this.textContent; }
  set innerText(val) { this.textContent = val; }

  get innerHTML() {
    return this.childNodes.map((n) => serializeNode(n)).join('');
  }

  set innerHTML(rawHtml) {
    for (const c of this.childNodes) c.parentElement = null;
    this.childNodes = [];
    if (this.tagName === 'SELECT') {
      this._dirtyValue = false;
      this._value = '';
    }
    const str = String(rawHtml ?? '');
    if (!str) return;
    if (RAW_TEXT_TAGS.has(this.tagName)) {
      const decoded = this.tagName === 'TEXTAREA' || this.tagName === 'TITLE'
        ? decodeHtmlEntities(str)
        : str;
      this.appendChild(new DomText(decoded, this._ownerDocument));
      if (this.tagName === 'TEXTAREA' && !this._dirtyValue) this._value = decoded;
      return;
    }
    const nodes = parseHtmlFragment(str, this._ownerDocument);
    for (const n of nodes) this.appendChild(n);
  }

  get outerHTML() {
    return serializeNode(this);
  }

  insertAdjacentHTML(position, rawHtml) {
    const pos = String(position || '').toLowerCase();
    const nodes = parseHtmlFragment(String(rawHtml ?? ''), this._ownerDocument);
    if (pos === 'beforeend') {
      for (const n of nodes) this.appendChild(n);
    } else if (pos === 'afterbegin') {
      const first = this.firstChild;
      for (const n of nodes) this.insertBefore(n, first);
    } else if (pos === 'beforebegin') {
      if (!this.parentElement) return;
      for (const n of nodes) this.parentElement.insertBefore(n, this);
    } else if (pos === 'afterend') {
      if (!this.parentElement) return;
      const next = this.nextSibling;
      for (const n of nodes) this.parentElement.insertBefore(n, next);
    }
  }

  insertAdjacentElement(position, el) {
    if (!el) return null;
    const pos = String(position || '').toLowerCase();
    if (pos === 'beforeend') this.appendChild(el);
    else if (pos === 'afterbegin') this.insertBefore(el, this.firstChild);
    else if (pos === 'beforebegin' && this.parentElement) this.parentElement.insertBefore(el, this);
    else if (pos === 'afterend' && this.parentElement) this.parentElement.insertBefore(el, this.nextSibling);
    return el;
  }

  // --- Geometry, Focus & User Interactions ---

  setBoundingRect(rect) {
    const top = Number(rect.top ?? 0);
    const left = Number(rect.left ?? 0);
    const width = Number(rect.width ?? (rect.right !== undefined ? rect.right - left : 160));
    const height = Number(rect.height ?? (rect.bottom !== undefined ? rect.bottom - top : 40));
    this._rect = {
      top,
      left,
      width,
      height,
      right: rect.right !== undefined ? Number(rect.right) : left + width,
      bottom: rect.bottom !== undefined ? Number(rect.bottom) : top + height,
      x: left,
      y: top,
    };
  }

  getBoundingClientRect() {
    if (typeof this._rect === 'function') return this._rect(this);
    if (this._rect) return { ...this._rect };
    return {
      top: this.offsetTop,
      left: this.offsetLeft,
      width: this.offsetWidth,
      height: this.offsetHeight,
      right: this.offsetLeft + this.offsetWidth,
      bottom: this.offsetTop + this.offsetHeight,
      x: this.offsetLeft,
      y: this.offsetTop,
    };
  }

  getClientRects() {
    return [this.getBoundingClientRect()];
  }

  scrollIntoView(opts) {
    this._lastScrollIntoView = opts ?? true;
  }

  scrollTo(xOrOpts, y) {
    if (typeof xOrOpts === 'object' && xOrOpts !== null) {
      if (typeof xOrOpts.left === 'number') this.scrollLeft = xOrOpts.left;
      if (typeof xOrOpts.top === 'number') this.scrollTop = xOrOpts.top;
    } else {
      if (typeof xOrOpts === 'number') this.scrollLeft = xOrOpts;
      if (typeof y === 'number') this.scrollTop = y;
    }
  }

  focus() {
    if (this.disabled) return;
    if (this._ownerDocument) {
      this._ownerDocument.activeElement = this;
    }
    this.dispatchEvent(new DomEvent('focus', { bubbles: false }));
  }

  blur() {
    if (this._ownerDocument && this._ownerDocument.activeElement === this) {
      this._ownerDocument.activeElement = this._ownerDocument.body || null;
    }
    this.dispatchEvent(new DomEvent('blur', { bubbles: false }));
  }

  select() {
    this._selected = true;
  }

  setSelectionRange(start, end) {
    this.selectionStart = start;
    this.selectionEnd = end;
  }

  showModal() {
    this.open = true;
  }

  close(returnValue) {
    this.open = false;
    if (returnValue !== undefined) this.returnValue = String(returnValue);
    this.dispatchEvent(new DomEvent('close', { bubbles: false }));
  }

  decode() {
    return Promise.resolve();
  }

  click() {
    if (this.disabled && (this.tagName === 'BUTTON' || this.tagName === 'INPUT' || this.tagName === 'SELECT' || this.tagName === 'TEXTAREA')) {
      return;
    }

    // Label click forwards to associated control if clicking label directly
    if (this.tagName === 'LABEL') {
      const ev = new DomEvent('click', { bubbles: true, cancelable: true, button: 0 });
      const notCancelled = this.dispatchEvent(ev);
      if (notCancelled) {
        const forId = this.getAttribute('for');
        const control = forId
          ? this._ownerDocument?.getElementById(forId)
          : this.querySelector('input, button, select, textarea');
        if (control && control !== this) control.click();
      }
      return;
    }

    let toggleKind = '';
    let prevChecked = this.checked;
    if (this.tagName === 'INPUT') {
      const t = this.type;
      if (t === 'checkbox') {
        toggleKind = 'checkbox';
        this.checked = !prevChecked;
      } else if (t === 'radio') {
        toggleKind = 'radio';
        if (!prevChecked) {
          this._uncheckRadioPeers();
          this.checked = true;
        }
      }
    }

    const clickEv = new DomEvent('click', { bubbles: true, cancelable: true, button: 0 });
    const allowed = this.dispatchEvent(clickEv);

    if (!allowed && toggleKind === 'checkbox') {
      this.checked = prevChecked;
      return;
    }

    if (allowed && (toggleKind === 'checkbox' || (toggleKind === 'radio' && !prevChecked))) {
      this.dispatchEvent(new DomEvent('input', { bubbles: true, cancelable: false }));
      this.dispatchEvent(new DomEvent('change', { bubbles: true, cancelable: false }));
    }

    // Native <button type="submit"> or <input type="submit"> submits enclosing <form>
    if (allowed && ((this.tagName === 'BUTTON' && this.type === 'submit') || (this.tagName === 'INPUT' && this.type === 'submit'))) {
      const form = this.form;
      if (form && form.isConnected) {
        form.requestSubmit(this);
      }
    }

    // Native <details><summary> toggle
    if (allowed && this.tagName === 'SUMMARY' && this.parentElement && this.parentElement.tagName === 'DETAILS') {
      this.parentElement.open = !this.parentElement.open;
      this.parentElement.dispatchEvent(new DomEvent('toggle', { bubbles: false }));
    }
  }

  _uncheckRadioPeers() {
    const nm = this.name;
    if (!nm || !this._ownerDocument) return;
    const scope = this.form || this._ownerDocument;
    for (const peer of scope.querySelectorAll('input[type="radio"]')) {
      if (peer !== this && peer.name === nm) {
        peer.checked = false;
      }
    }
  }

  requestSubmit(submitter = null) {
    if (this.tagName !== 'FORM') return;
    const ev = new DomEvent('submit', { bubbles: true, cancelable: true, submitter });
    this.dispatchEvent(ev);
  }

  submit() {
    if (this.tagName !== 'FORM') return;
    const ev = new DomEvent('submit', { bubbles: true, cancelable: true });
    this.dispatchEvent(ev);
  }

  reset() {
    if (this.tagName !== 'FORM') return;
    for (const el of this.elements) {
      el._dirtyValue = false;
      el._value = el._attrs.get('value') ?? '';
      el._dirtyChecked = false;
      el._checked = el._attrs.has('checked');
    }
    this.dispatchEvent(new DomEvent('reset', { bubbles: true }));
  }

  // --- CSS Selector Matching & Querying ---

  matches(selector) {
    return matchesSelectorList(this, selector);
  }

  closest(selector) {
    let cur = this;
    while (cur && cur.nodeType === 1) {
      if (matchesSelectorList(cur, selector)) return cur;
      cur = cur.parentElement;
    }
    return null;
  }

  querySelector(selector) {
    const parsed = parseSelectorGroup(selector);
    if (parsed.length === 0) return null;
    const walk = (root) => {
      for (const child of root.childNodes) {
        if (child.nodeType !== 1) continue;
        if (matchesParsedGroup(child, parsed)) return child;
        const found = walk(child);
        if (found) return found;
      }
      return null;
    };
    return walk(this);
  }

  querySelectorAll(selector) {
    const parsed = parseSelectorGroup(selector);
    if (parsed.length === 0) return [];
    const results = [];
    const walk = (root) => {
      for (const child of root.childNodes) {
        if (child.nodeType !== 1) continue;
        if (matchesParsedGroup(child, parsed)) results.push(child);
        walk(child);
      }
    };
    walk(this);
    return results;
  }

  [util.inspect.custom]() {
    return describeNode(this);
  }
}

class DomDocument extends EventTargetMixin {
  constructor() {
    super();
    this.nodeType = 9;
    this.nodeName = '#document';
    this.defaultView = null;
    this.hidden = false;
    this.visibilityState = 'visible';
    this.cookie = '';
    this.documentElement = new DomElement('HTML', this);
    this.documentElement.setAttribute('lang', 'zh-CN');
    this.head = new DomElement('HEAD', this);
    this.body = new DomElement('BODY', this);
    this.documentElement.appendChild(this.head);
    this.documentElement.appendChild(this.body);
    this.activeElement = this.body;
    this._execCommands = [];
  }

  _getBaseHref() {
    return this.defaultView?.location?.href || 'http://127.0.0.1:25600/';
  }

  get title() {
    const titleEl = this.head.querySelector('title');
    return titleEl ? titleEl.textContent : '';
  }

  set title(val) {
    let titleEl = this.head.querySelector('title');
    if (!titleEl) {
      titleEl = this.createElement('title');
      this.head.appendChild(titleEl);
    }
    titleEl.textContent = String(val ?? '');
  }

  createElement(tagName) {
    return new DomElement(tagName, this);
  }

  createTextNode(text) {
    return new DomText(text, this);
  }

  createDocumentFragment() {
    const frag = {
      nodeType: 11,
      nodeName: '#document-fragment',
      _ownerDocument: this,
      childNodes: [],
      get children() { return this.childNodes.filter((n) => n.nodeType === 1); },
      appendChild(child) {
        if (child.parentElement) child.parentElement.removeChild(child);
        child.parentElement = null;
        child._ownerDocument = this._ownerDocument;
        this.childNodes.push(child);
        return child;
      },
      append(...items) {
        for (const it of items) {
          this.appendChild(typeof it === 'object' && it !== null && it.nodeType ? it : new DomText(String(it ?? ''), this._ownerDocument));
        }
      },
    };
    return frag;
  }

  getElementById(id) {
    const target = String(id ?? '');
    if (!target) return null;
    const walk = (root) => {
      for (const child of root.childNodes) {
        if (child.nodeType !== 1) continue;
        if (child._attrs.get('id') === target) return child;
        const found = walk(child);
        if (found) return found;
      }
      return null;
    };
    return walk(this.documentElement);
  }

  querySelector(selector) {
    if (matchesSelectorList(this.documentElement, selector)) return this.documentElement;
    return this.documentElement.querySelector(selector);
  }

  querySelectorAll(selector) {
    const out = [];
    if (matchesSelectorList(this.documentElement, selector)) out.push(this.documentElement);
    out.push(...this.documentElement.querySelectorAll(selector));
    return out;
  }

  execCommand(cmd, _ui, val) {
    this._execCommands.push({ cmd, val });
    return true;
  }

  [util.inspect.custom]() {
    return `[DomDocument title=${JSON.stringify(this.title)}]`;
  }
}

function serializeNode(node) {
  if (node.nodeType === 3) return escapeHtmlText(node.data);
  if (node.nodeType !== 1) return '';
  const tag = node.tagName.toLowerCase();
  const attrs = [];
  for (const [k, v] of node._attrs.entries()) {
    if (v === '' && BOOLEAN_ATTRS.has(k)) attrs.push(k);
    else attrs.push(`${k}="${escapeHtmlAttr(v)}"`);
  }
  const open = attrs.length > 0 ? `<${tag} ${attrs.join(' ')}>` : `<${tag}>`;
  if (VOID_TAGS.has(node.tagName)) return open;
  if (RAW_TEXT_TAGS.has(node.tagName)) {
    const raw = node.childNodes.map((c) => (c.nodeType === 3 ? c.data : '')).join('');
    const content = node.tagName === 'TEXTAREA' || node.tagName === 'TITLE' ? escapeHtmlText(raw) : raw;
    return `${open}${content}</${tag}>`;
  }
  return `${open}${node.innerHTML}</${tag}>`;
}

function parseTagAttributes(attrStr, element) {
  let i = 0;
  const len = attrStr.length;
  while (i < len) {
    while (i < len && /\s/.test(attrStr[i])) i += 1;
    if (i >= len || attrStr[i] === '/') {
      i += 1;
      continue;
    }
    const nameStart = i;
    while (i < len && !/[\s=/>"']/.test(attrStr[i])) i += 1;
    if (i === nameStart) {
      i += 1;
      continue;
    }
    const attrName = attrStr.slice(nameStart, i).toLowerCase();
    while (i < len && /\s/.test(attrStr[i])) i += 1;
    let attrVal = '';
    if (i < len && attrStr[i] === '=') {
      i += 1;
      while (i < len && /\s/.test(attrStr[i])) i += 1;
      if (i < len && (attrStr[i] === '"' || attrStr[i] === "'")) {
        const quote = attrStr[i];
        i += 1;
        const valStart = i;
        while (i < len && attrStr[i] !== quote) i += 1;
        attrVal = decodeHtmlEntities(attrStr.slice(valStart, i));
        if (i < len && attrStr[i] === quote) i += 1;
      } else {
        const valStart = i;
        while (i < len && !/[\s>]/.test(attrStr[i])) i += 1;
        attrVal = decodeHtmlEntities(attrStr.slice(valStart, i));
      }
    }
    element.setAttribute(attrName, attrVal);
  }
}

function findTagEnd(html, startAfterLt) {
  let quote = '';
  for (let i = startAfterLt; i < html.length; i += 1) {
    const ch = html[i];
    if (quote) {
      if (ch === quote) quote = '';
    } else if (ch === '"' || ch === "'") {
      quote = ch;
    } else if (ch === '>') {
      return i;
    }
  }
  return -1;
}

// Implicit auto-closing rules so unclosed `<option>`, `<li>`, `<p>`, `<td>`, `<tr>` nest accurately
function shouldImplicitlyClose(currentTag, nextOpenTag) {
  if (currentTag === 'OPTION' && (nextOpenTag === 'OPTION' || nextOpenTag === 'OPTGROUP')) return true;
  if (currentTag === 'OPTGROUP' && nextOpenTag === 'OPTGROUP') return true;
  if (currentTag === 'LI' && nextOpenTag === 'LI') return true;
  if ((currentTag === 'TD' || currentTag === 'TH') && (nextOpenTag === 'TD' || nextOpenTag === 'TH' || nextOpenTag === 'TR')) return true;
  if (currentTag === 'TR' && (nextOpenTag === 'TR' || nextOpenTag === 'TBODY' || nextOpenTag === 'THEAD' || nextOpenTag === 'TFOOT')) return true;
  return false;
}

function parseHtmlFragment(html, ownerDocument) {
  const root = { childNodes: [], appendChild(n) { n.parentElement = null; this.childNodes.push(n); } };
  const stack = [root];
  let cursor = 0;
  const len = html.length;

  while (cursor < len) {
    const lt = html.indexOf('<', cursor);
    if (lt < 0) {
      const tail = html.slice(cursor);
      if (tail) stack[stack.length - 1].appendChild(new DomText(decodeHtmlEntities(tail), ownerDocument));
      break;
    }
    if (lt > cursor) {
      const txt = html.slice(cursor, lt);
      stack[stack.length - 1].appendChild(new DomText(decodeHtmlEntities(txt), ownerDocument));
    }

    // HTML comment `<!-- ... -->`
    if (html.startsWith('<!--', lt)) {
      const endComment = html.indexOf('-->', lt + 4);
      cursor = endComment >= 0 ? endComment + 3 : len;
      continue;
    }

    // DOCTYPE / declaration `<!...>`
    if (html.startsWith('<!', lt) || html.startsWith('<?', lt)) {
      const gt = html.indexOf('>', lt + 2);
      cursor = gt >= 0 ? gt + 1 : len;
      continue;
    }

    // Closing tag `</tag>`
    if (html[lt + 1] === '/') {
      const gt = html.indexOf('>', lt + 2);
      if (gt < 0) break;
      const closeName = html.slice(lt + 2, gt).trim().toUpperCase();
      for (let s = stack.length - 1; s >= 1; s -= 1) {
        if (stack[s].tagName === closeName) {
          stack.length = s;
          break;
        }
      }
      cursor = gt + 1;
      continue;
    }

    // Opening tag `<tag ...>`
    const tagMatch = /^<([a-zA-Z][a-zA-Z0-9:-]*)/.exec(html.slice(lt));
    if (!tagMatch) {
      // Stray `<` in text
      stack[stack.length - 1].appendChild(new DomText('<', ownerDocument));
      cursor = lt + 1;
      continue;
    }

    const gt = findTagEnd(html, lt + 1 + tagMatch[1].length);
    if (gt < 0) {
      stack[stack.length - 1].appendChild(new DomText(decodeHtmlEntities(html.slice(lt)), ownerDocument));
      break;
    }

    const rawTagName = tagMatch[1].toUpperCase();
    const rawAttrs = html.slice(lt + 1 + tagMatch[1].length, gt);
    const selfClosing = /\/\s*$/.test(rawAttrs) || VOID_TAGS.has(rawTagName);

    while (stack.length > 1 && shouldImplicitlyClose(stack[stack.length - 1].tagName, rawTagName)) {
      stack.pop();
    }

    const el = new DomElement(rawTagName, ownerDocument);
    parseTagAttributes(rawAttrs, el);
    stack[stack.length - 1].appendChild(el);
    cursor = gt + 1;

    if (RAW_TEXT_TAGS.has(rawTagName) && !selfClosing) {
      const closeRe = new RegExp(`</${tagMatch[1]}\\s*>`, 'ig');
      closeRe.lastIndex = cursor;
      const closeMatch = closeRe.exec(html);
      const rawEnd = closeMatch ? closeMatch.index : len;
      const innerRaw = html.slice(cursor, rawEnd);
      if (innerRaw) {
        const decoded = rawTagName === 'TEXTAREA' || rawTagName === 'TITLE'
          ? decodeHtmlEntities(innerRaw)
          : innerRaw;
        el.appendChild(new DomText(decoded, ownerDocument));
        if (rawTagName === 'TEXTAREA' && !el._dirtyValue) el._value = decoded;
      }
      cursor = closeMatch ? closeMatch.index + closeMatch[0].length : len;
      continue;
    }

    if (!selfClosing) {
      stack.push(el);
    }
  }

  return root.childNodes;
}

// ---------------------------------------------------------------------------
// 5. Compound CSS Selector Engine
// ---------------------------------------------------------------------------

const selectorCache = new Map();

function splitTopLevel(input, delimiter) {
  const parts = [];
  let start = 0;
  let parenDepth = 0;
  let bracketDepth = 0;
  let quote = '';
  for (let i = 0; i < input.length; i += 1) {
    const ch = input[i];
    if (ch === '\\' && i + 1 < input.length) {
      i += 1;
      continue;
    }
    if (quote) {
      if (ch === quote) quote = '';
      continue;
    }
    if (ch === '"' || ch === "'") {
      quote = ch;
    } else if (ch === '(') {
      parenDepth += 1;
    } else if (ch === ')') {
      parenDepth = Math.max(0, parenDepth - 1);
    } else if (ch === '[') {
      bracketDepth += 1;
    } else if (ch === ']') {
      bracketDepth = Math.max(0, bracketDepth - 1);
    } else if (ch === delimiter && parenDepth === 0 && bracketDepth === 0) {
      parts.push(input.slice(start, i));
      start = i + 1;
    }
  }
  parts.push(input.slice(start));
  return parts;
}

function unescapeCssIdent(str) {
  return String(str).replace(/\\(.)/g, '$1');
}

function tokenizeComplexSelector(sel) {
  const s = sel.trim();
  if (!s) return [];
  const chain = []; // Alternating: compoundStr, combinator (' ' | '>' | '+' | '~'), compoundStr...
  let buf = '';
  let parenDepth = 0;
  let bracketDepth = 0;
  let quote = '';

  const flushCompound = () => {
    const t = buf.trim();
    if (t) chain.push({ type: 'compound', value: parseCompoundSelector(t) });
    buf = '';
  };

  for (let i = 0; i < s.length; i += 1) {
    const ch = s[i];
    if (ch === '\\' && i + 1 < s.length) {
      buf += ch + s[i + 1];
      i += 1;
      continue;
    }
    if (quote) {
      buf += ch;
      if (ch === quote) quote = '';
      continue;
    }
    if (ch === '"' || ch === "'") {
      quote = ch;
      buf += ch;
      continue;
    }
    if (ch === '(') { parenDepth += 1; buf += ch; continue; }
    if (ch === ')') { parenDepth = Math.max(0, parenDepth - 1); buf += ch; continue; }
    if (ch === '[') { bracketDepth += 1; buf += ch; continue; }
    if (ch === ']') { bracketDepth = Math.max(0, bracketDepth - 1); buf += ch; continue; }

    if (parenDepth === 0 && bracketDepth === 0) {
      if (ch === '>' || ch === '+' || ch === '~') {
        flushCompound();
        if (chain.length > 0 && chain[chain.length - 1].type === 'combinator') {
          chain[chain.length - 1].op = ch;
        } else {
          chain.push({ type: 'combinator', op: ch });
        }
        continue;
      }
      if (/\s/.test(ch)) {
        if (buf.trim()) {
          flushCompound();
          chain.push({ type: 'combinator', op: ' ' });
        }
        continue;
      }
    }
    buf += ch;
  }
  flushCompound();
  if (chain.length > 0 && chain[chain.length - 1].type === 'combinator') chain.pop();
  return chain;
}

function parseCompoundSelector(raw) {
  const conds = {
    tag: null,
    id: null,
    classes: [],
    attrs: [],
    pseudos: [],
  };
  let i = 0;
  const len = raw.length;

  const readIdent = () => {
    let out = '';
    while (i < len) {
      const ch = raw[i];
      if (ch === '\\' && i + 1 < len) {
        out += raw[i + 1];
        i += 2;
        continue;
      }
      if (/[a-zA-Z0-9_-]/.test(ch) || ch.charCodeAt(0) >= 0x80) {
        out += ch;
        i += 1;
      } else {
        break;
      }
    }
    return out;
  };

  while (i < len) {
    const ch = raw[i];
    if (ch === '*') {
      conds.tag = '*';
      i += 1;
    } else if (ch === '#') {
      i += 1;
      conds.id = readIdent();
    } else if (ch === '.') {
      i += 1;
      const cls = readIdent();
      if (cls) conds.classes.push(cls);
    } else if (ch === '[') {
      let end = i + 1;
      let quote = '';
      while (end < len) {
        const c = raw[end];
        if (c === '\\' && end + 1 < len) { end += 2; continue; }
        if (quote) { if (c === quote) quote = ''; }
        else if (c === '"' || c === "'") quote = c;
        else if (c === ']') break;
        end += 1;
      }
      const inside = raw.slice(i + 1, end).trim();
      i = end + 1;
      const m = /^([a-zA-Z0-9_:-]+)\s*(?:([~|^$*]?=)\s*(?:"((?:\\.|[^"])*)"|'((?:\\.|[^'])*)'|([^\s\]]+))(?:\s+([iIsS]))?)?$/.exec(inside);
      if (m) {
        const rawVal = m[3] !== undefined ? m[3] : (m[4] !== undefined ? m[4] : (m[5] !== undefined ? m[5] : ''));
        conds.attrs.push({
          name: m[1].toLowerCase(),
          op: m[2] || null,
          val: unescapeCssIdent(rawVal),
          caseInsensitive: Boolean(m[6] && m[6].toLowerCase() === 'i'),
        });
      }
    } else if (ch === ':') {
      i += 1;
      if (raw[i] === ':') i += 1;
      const name = readIdent().toLowerCase();
      let arg = '';
      if (raw[i] === '(') {
        let depth = 1;
        let end = i + 1;
        let quote = '';
        while (end < len && depth > 0) {
          const c = raw[end];
          if (c === '\\' && end + 1 < len) { end += 2; continue; }
          if (quote) { if (c === quote) quote = ''; }
          else if (c === '"' || c === "'") quote = c;
          else if (c === '(') depth += 1;
          else if (c === ')') depth -= 1;
          if (depth > 0) end += 1;
        }
        arg = raw.slice(i + 1, end);
        i = end + 1;
      }
      conds.pseudos.push({
        name,
        arg,
        parsedNot: name === 'not' ? parseSelectorGroup(arg) : null,
      });
    } else {
      const tag = readIdent();
      if (tag) conds.tag = tag.toUpperCase();
      else i += 1;
    }
  }

  return conds;
}

function parseSelectorGroup(selector) {
  const key = String(selector ?? '').trim();
  if (!key) return [];
  let cached = selectorCache.get(key);
  if (!cached) {
    cached = splitTopLevel(key, ',')
      .map((s) => tokenizeComplexSelector(s))
      .filter((chain) => chain.length > 0);
    selectorCache.set(key, cached);
  }
  return cached;
}

function matchesCompound(el, conds) {
  if (!el || el.nodeType !== 1) return false;
  if (conds.tag && conds.tag !== '*' && el.tagName !== conds.tag) return false;
  if (conds.id !== null && el.id !== conds.id) return false;
  for (const cls of conds.classes) {
    if (!el.classList.contains(cls)) return false;
  }
  for (const attr of conds.attrs) {
    const actual = el.getAttribute(attr.name);
    if (actual === null) return false;
    if (!attr.op) continue;
    const a = attr.caseInsensitive ? actual.toLowerCase() : actual;
    const b = attr.caseInsensitive ? attr.val.toLowerCase() : attr.val;
    if (attr.op === '=' && a !== b) return false;
    if (attr.op === '^=' && (!b || !a.startsWith(b))) return false;
    if (attr.op === '$=' && (!b || !a.endsWith(b))) return false;
    if (attr.op === '*=' && (!b || !a.includes(b))) return false;
    if (attr.op === '~=' && (!b || !a.split(/\s+/).includes(b))) return false;
    if (attr.op === '|=' && a !== b && !a.startsWith(`${b}-`)) return false;
  }
  for (const p of conds.pseudos) {
    if (p.name === 'checked') {
      const isChk = el.tagName === 'OPTION' ? el.selected : Boolean(el.checked);
      if (!isChk) return false;
    } else if (p.name === 'disabled') {
      if (!el.disabled) return false;
    } else if (p.name === 'enabled') {
      if (el.disabled) return false;
    } else if (p.name === 'focus') {
      if (!el._ownerDocument || el._ownerDocument.activeElement !== el) return false;
    } else if (p.name === 'empty') {
      if (el.childNodes.some((n) => n.nodeType === 1 || (n.nodeType === 3 && n.data.length > 0))) return false;
    } else if (p.name === 'first-child') {
      if (!el.parentElement || el.parentElement.firstElementChild !== el) return false;
    } else if (p.name === 'last-child') {
      if (!el.parentElement || el.parentElement.lastElementChild !== el) return false;
    } else if (p.name === 'nth-child') {
      if (!el.parentElement) return false;
      const idx = el.parentElement.children.indexOf(el) + 1;
      const n = Number.parseInt(p.arg.trim(), 10);
      if (Number.isFinite(n) && idx !== n) return false;
    } else if (p.name === 'not') {
      if (p.parsedNot && matchesParsedGroup(el, p.parsedNot)) return false;
    }
  }
  return true;
}

function matchesChainAt(el, chain, idx) {
  const step = chain[idx];
  if (!step || step.type !== 'compound' || !matchesCompound(el, step.value)) return false;
  if (idx === 0) return true;
  const comb = chain[idx - 1];
  const prevIdx = idx - 2;
  if (!comb || comb.type !== 'combinator' || prevIdx < 0) return false;

  if (comb.op === '>') {
    return Boolean(el.parentElement && matchesChainAt(el.parentElement, chain, prevIdx));
  }
  if (comb.op === ' ') {
    let anc = el.parentElement;
    while (anc) {
      if (matchesChainAt(anc, chain, prevIdx)) return true;
      anc = anc.parentElement;
    }
    return false;
  }
  if (comb.op === '+') {
    const prev = el.previousElementSibling;
    return Boolean(prev && matchesChainAt(prev, chain, prevIdx));
  }
  if (comb.op === '~') {
    let prev = el.previousElementSibling;
    while (prev) {
      if (matchesChainAt(prev, chain, prevIdx)) return true;
      prev = prev.previousElementSibling;
    }
    return false;
  }
  return false;
}

function matchesParsedGroup(el, group) {
  for (const chain of group) {
    if (matchesChainAt(el, chain, chain.length - 1)) return true;
  }
  return false;
}

function matchesSelectorList(el, selector) {
  const group = parseSelectorGroup(selector);
  return group.length > 0 && matchesParsedGroup(el, group);
}

// ---------------------------------------------------------------------------
// 6. Browser Globals: Storage, Headers, Response, FormData, XHR, Observers
// ---------------------------------------------------------------------------

function createStorageMock(initial = {}) {
  const store = new Map();
  for (const [k, v] of Object.entries(initial || {})) {
    if (v !== undefined && v !== null) store.set(String(k), String(v));
  }
  const target = {
    get length() { return store.size; },
    key(index) { return Array.from(store.keys())[Number(index)] ?? null; },
    getItem(key) {
      const k = String(key);
      return store.has(k) ? store.get(k) : null;
    },
    setItem(key, val) { store.set(String(key), String(val)); },
    removeItem(key) { store.delete(String(key)); },
    clear() { store.clear(); },
    snapshot() { return Object.fromEntries(store.entries()); },
    _map: store,
  };
  return new Proxy(target, {
    get(obj, prop, receiver) {
      if (typeof prop === 'symbol' || prop in obj) return Reflect.get(obj, prop, receiver);
      return store.has(String(prop)) ? store.get(String(prop)) : undefined;
    },
    set(obj, prop, val) {
      if (typeof prop === 'symbol' || prop in obj) {
        obj[prop] = val;
        return true;
      }
      store.set(String(prop), String(val));
      return true;
    },
    deleteProperty(obj, prop) {
      if (typeof prop === 'string' && !(prop in obj)) {
        store.delete(prop);
        return true;
      }
      return false;
    },
    ownKeys() {
      return Array.from(store.keys());
    },
    getOwnPropertyDescriptor(obj, prop) {
      if (typeof prop === 'string' && !(prop in obj) && store.has(prop)) {
        return { configurable: true, enumerable: true, writable: true, value: store.get(prop) };
      }
      return Object.getOwnPropertyDescriptor(obj, prop);
    },
  });
}

class MockHeaders {
  constructor(init = {}) {
    this._map = new Map();
    if (init instanceof MockHeaders) {
      for (const [k, v] of init._map.entries()) this._map.set(k, v);
    } else if (Array.isArray(init)) {
      for (const [k, v] of init) this.set(k, v);
    } else if (init && typeof init === 'object') {
      for (const [k, v] of Object.entries(init)) {
        if (v !== undefined && v !== null) this.set(k, v);
      }
    }
  }
  get(name) { return this._map.get(String(name).toLowerCase()) ?? null; }
  set(name, val) { this._map.set(String(name).toLowerCase(), String(val)); }
  has(name) { return this._map.has(String(name).toLowerCase()); }
  delete(name) { this._map.delete(String(name).toLowerCase()); }
  entries() { return this._map.entries(); }
  forEach(cb) { for (const [k, v] of this._map.entries()) cb(v, k, this); }
  [Symbol.iterator]() { return this._map.entries(); }
}

class MockFormData {
  constructor(formEl = null) {
    this._entries = [];
    if (formEl && typeof formEl.querySelectorAll === 'function') {
      for (const el of formEl.querySelectorAll('input, select, textarea')) {
        if (!el.name || el.disabled) continue;
        if (el.tagName === 'INPUT' && (el.type === 'checkbox' || el.type === 'radio') && !el.checked) continue;
        this.append(el.name, el.value);
      }
    }
  }
  append(name, value, filename) {
    this._entries.push([String(name), value, filename]);
  }
  set(name, value, filename) {
    const k = String(name);
    this._entries = this._entries.filter(([ek]) => ek !== k);
    this._entries.push([k, value, filename]);
  }
  get(name) {
    const hit = this._entries.find(([k]) => k === String(name));
    return hit ? hit[1] : null;
  }
  getAll(name) {
    return this._entries.filter(([k]) => k === String(name)).map(([, v]) => v);
  }
  has(name) {
    return this._entries.some(([k]) => k === String(name));
  }
  delete(name) {
    this._entries = this._entries.filter(([k]) => k !== String(name));
  }
  entries() {
    return this._entries.map(([k, v]) => [k, v])[Symbol.iterator]();
  }
  [Symbol.iterator]() {
    return this.entries();
  }
}

class MockBlob {
  constructor(parts = [], options = {}) {
    this._parts = Array.isArray(parts) ? parts : [parts];
    this.type = String(options.type || '');
    let total = 0;
    for (const p of this._parts) {
      if (typeof p === 'string') total += Buffer.byteLength(p, 'utf8');
      else if (p && typeof p.byteLength === 'number') total += p.byteLength;
      else if (p && typeof p.size === 'number') total += p.size;
    }
    this.size = options.size !== undefined ? Number(options.size) : total;
  }
  _toBuffer() {
    const chunks = [];
    for (const p of this._parts) {
      if (typeof p === 'string') chunks.push(Buffer.from(p, 'utf8'));
      else if (Buffer.isBuffer(p)) chunks.push(p);
      else if (ArrayBuffer.isView(p)) chunks.push(Buffer.from(p.buffer, p.byteOffset, p.byteLength));
      else if (p instanceof ArrayBuffer) chunks.push(Buffer.from(p));
      else if (p instanceof MockBlob) chunks.push(p._toBuffer());
    }
    return Buffer.concat(chunks);
  }
  slice(start = 0, end = this.size, contentType = '') {
    const s = Math.max(0, Math.min(this.size, Number(start) || 0));
    const e = Math.max(s, Math.min(this.size, Number(end ?? this.size)));
    if (this._parts.length === 0) {
      return new MockBlob([], { type: contentType || this.type, size: e - s });
    }
    const buf = this._toBuffer();
    const sliced = buf.subarray(Math.min(s, buf.length), Math.min(e, buf.length));
    return new MockBlob([sliced], { type: contentType || this.type, size: e - s });
  }
  async text() {
    return this._toBuffer().toString('utf8');
  }
  async arrayBuffer() {
    const buf = this._toBuffer();
    return buf.buffer.slice(buf.byteOffset, buf.byteOffset + buf.byteLength);
  }
}

class MockFile extends MockBlob {
  constructor(parts = [], name = 'file.bin', options = {}) {
    super(parts, options);
    this.name = String(name);
    this.lastModified = Number(options.lastModified ?? Date.now());
  }
}

function buildFetchResponse(spec) {
  if (spec && typeof spec.json === 'function' && typeof spec.headers?.get === 'function') {
    return spec;
  }
  const isCustomResp = Boolean(
    spec && typeof spec === 'object' && !Array.isArray(spec) &&
    Object.prototype.hasOwnProperty.call(spec, '__isMockResponse')
  );
  const status = isCustomResp ? Number(spec.status ?? 200) : 200;
  const ok = isCustomResp && spec.ok !== undefined ? Boolean(spec.ok) : (status >= 200 && status < 300);
  const rawPayload = isCustomResp ? spec.body : spec;
  const isText = typeof rawPayload === 'string' && (!isCustomResp || spec.rawText === true);
  const defaultCt = status === 204
    ? ''
    : (rawPayload instanceof MockBlob ? (rawPayload.type || 'application/octet-stream') : (isText ? 'text/plain; charset=utf-8' : 'application/json; charset=utf-8'));
  const headers = new MockHeaders(Object.assign(defaultCt ? { 'content-type': defaultCt } : {}, isCustomResp ? (spec.headers || {}) : {}));

  const serializeText = () => {
    if (rawPayload === undefined || rawPayload === null) return '';
    if (typeof rawPayload === 'string') return rawPayload;
    return JSON.stringify(rawPayload);
  };

  const makeResp = () => ({
    ok,
    status,
    statusText: isCustomResp && spec.statusText ? String(spec.statusText) : (ok ? 'OK' : 'Error'),
    headers,
    async json() {
      if (typeof rawPayload === 'string') return JSON.parse(rawPayload);
      return rawPayload === undefined ? null : structuredCloneSafe(rawPayload);
    },
    async text() {
      return serializeText();
    },
    async blob() {
      if (rawPayload instanceof MockBlob) return rawPayload;
      return new MockBlob([serializeText()], { type: headers.get('content-type') || 'application/octet-stream' });
    },
    clone() {
      return makeResp();
    },
  });
  return makeResp();
}

function mockResponse(status, body = null, headers = {}, extra = {}) {
  return {
    __isMockResponse: true,
    status,
    body,
    headers,
    ...extra,
  };
}

function structuredCloneSafe(val) {
  if (val === null || typeof val !== 'object') return val;
  try {
    return JSON.parse(JSON.stringify(val));
  } catch (_) {
    return val;
  }
}

function makeAbortError(message = 'The operation was aborted.') {
  const err = new Error(message);
  err.name = 'AbortError';
  err.code = 20;
  return err;
}

// ---------------------------------------------------------------------------
// 7. Circular-Safe Node Formatting & Assertion Helpers
// ---------------------------------------------------------------------------

function describeNode(node) {
  if (!node) return String(node);
  if (node.nodeType === 3) return `#text(${JSON.stringify(node.data.slice(0, 32))})`;
  if (node.nodeType === 9) return '#document';
  if (node.nodeType !== 1) return `[Node type=${node.nodeType}]`;
  const tag = String(node.tagName || 'UNKNOWN').toLowerCase();
  const idPart = node.id ? `#${node.id}` : '';
  const cls = String(node.className || '').trim().split(/\s+/).filter(Boolean);
  const clsPart = cls.length > 0 ? `.${cls.slice(0, 3).join('.')}` : '';
  return `<${tag}${idPart}${clsPart}>`;
}

function assertNodeAbsent(rootOrDoc, selectorOrNode, message) {
  const found = typeof selectorOrNode === 'string'
    ? rootOrDoc.querySelector(selectorOrNode)
    : selectorOrNode;
  if (found != null) {
    const label = typeof selectorOrNode === 'string' ? selectorOrNode : describeNode(found);
    assert.fail(message || `Expected DOM node ${label} to be absent, but found ${describeNode(found)}`);
  }
}

function assertNodePresent(rootOrDoc, selectorOrNode, message) {
  const found = typeof selectorOrNode === 'string'
    ? rootOrDoc.querySelector(selectorOrNode)
    : selectorOrNode;
  if (found == null) {
    assert.fail(message || `Expected DOM node ${String(selectorOrNode)} to be present, got ${String(found)}`);
  }
  return found;
}

function createDeferred() {
  let resolve;
  let reject;
  const promise = new Promise((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
}

// ---------------------------------------------------------------------------
// 8. Main SPA Harness Factory (`createSpaHarness` & `bootSpaHarness`)
// ---------------------------------------------------------------------------

const DEFAULT_AUTH = Object.freeze({
  claimed: true,
  authenticated: true,
  userId: 'u-admin',
  username: 'admin',
  role: 'admin',
  isAdmin: true,
  allowNsfw: true,
  showNsfw: true,
  allLibraries: true,
  authorizedLibrariesCount: 0,
  hasHiddenLibraries: false,
  version: 'v4.0.0',
  codename: '誓言',
  codenameQuote: '',
});

const APP_HTML_BODY = `
  <div id="app" class="app-root">
    <div class="boot-splash">
      <div class="spinner"></div>
      <p id="boot-splash-text">正在加载书架…</p>
    </div>
  </div>
  <footer class="site-footer">
    <a class="site-footer-brand" href="https://github.com/xJogger/MangaAlpha" target="_blank" rel="noopener noreferrer">MangaAlpha</a>
    <span id="site-footer-sep" class="site-footer-sep" hidden aria-hidden="true"></span>
    <a id="site-footer-version" class="site-footer-version" hidden target="_blank" rel="noopener noreferrer"></a>
  </footer>
  <div id="modal-root"></div>
  <div id="confirm-root"></div>
  <div id="toast-root" class="toast-stack" aria-live="polite"></div>
`;

function createSpaHarness(opts = {}) {
  const origin = opts.origin || 'http://127.0.0.1:25600';
  const initialUrl = new URL(opts.url || `${opts.pathname || '/'}${opts.search || ''}${opts.hash || ''}`, origin);

  const doc = new DomDocument();
  doc.head.innerHTML = `<title>MangaAlpha</title><link id="app-favicon" rel="icon" type="image/png" href="/ui/mangaalpha-icon.png">`;
  doc.body.innerHTML = APP_HTML_BODY;
  if (opts.lang) doc.documentElement.setAttribute('lang', opts.lang);
  if (opts.clientWidth) doc.documentElement.clientWidth = opts.clientWidth;
  if (opts.clientHeight) doc.documentElement.clientHeight = opts.clientHeight;

  const localStorage = createStorageMock(opts.localStorage || {});
  const sessionStorage = createStorageMock(opts.sessionStorage || {});

  // --- Deterministic Virtual Clock, Timers & RAF Queue ---
  let nowMs = opts.nowMs !== undefined ? Number(opts.nowMs) : Date.parse('2026-12-27T04:00:00.000Z');
  const startNowMs = nowMs;
  let nextTimerId = 1;
  const timers = new Map(); // id -> { id, fn, args, dueAt, interval, seq }
  let timerSeq = 0;

  let nextRafId = 1;
  const rafQueue = new Map(); // id -> fn

  function scheduleTimer(fn, delay = 0, interval = null, args = []) {
    if (typeof fn !== 'function') return 0;
    const id = nextTimerId++;
    const ms = Math.max(0, Number(delay) || 0);
    timers.set(id, {
      id,
      fn,
      args,
      dueAt: nowMs + ms,
      interval,
      seq: ++timerSeq,
    });
    return id;
  }

  function clearScheduledTimer(id) {
    timers.delete(Number(id));
  }

  function FakeDate(...args) {
    if (!(this instanceof FakeDate)) {
      return new Date(nowMs).toString();
    }
    if (args.length === 0) return new Date(nowMs);
    return new Date(...args);
  }
  FakeDate.now = () => nowMs;
  FakeDate.parse = Date.parse;
  FakeDate.UTC = Date.UTC;
  FakeDate.prototype = Date.prototype;

  // --- Observers, Blobs, Clipboard, Media Queries, VisualViewport ---
  const intersectionObservers = [];
  class MockIntersectionObserver {
    constructor(callback, options = {}) {
      this.callback = callback;
      this.options = options;
      this.observed = [];
      this.unobserved = [];
      this.disconnected = false;
      intersectionObservers.push(this);
    }
    observe(target) {
      if (!this.disconnected && target && !this.observed.includes(target)) {
        this.observed.push(target);
      }
    }
    unobserve(target) {
      this.observed = this.observed.filter((t) => t !== target);
      this.unobserved.push(target);
    }
    disconnect() {
      this.disconnected = true;
      this.observed = [];
    }
    trigger(entriesOrIntersecting = true, targetOverride = null) {
      if (this.disconnected) return;
      if (Array.isArray(entriesOrIntersecting)) {
        this.callback(entriesOrIntersecting, this);
        return;
      }
      const targets = targetOverride ? [targetOverride] : (this.observed.length ? this.observed.slice() : [null]);
      const entries = targets.map((target) => ({
        isIntersecting: Boolean(entriesOrIntersecting),
        intersectionRatio: entriesOrIntersecting ? 1 : 0,
        target,
        boundingClientRect: target?.getBoundingClientRect?.() || { top: 0, bottom: 0, left: 0, right: 0, width: 0, height: 0 },
      }));
      this.callback(entries, this);
    }
  }

  const resizeObservers = [];
  class MockResizeObserver {
    constructor(callback) {
      this.callback = callback;
      this.observed = [];
      this.disconnected = false;
      resizeObservers.push(this);
    }
    observe(target) {
      if (!this.disconnected && target && !this.observed.includes(target)) {
        this.observed.push(target);
      }
    }
    unobserve(target) {
      this.observed = this.observed.filter((t) => t !== target);
    }
    disconnect() {
      this.disconnected = true;
      this.observed = [];
    }
    trigger(entries) {
      if (this.disconnected) return;
      const payload = entries || this.observed.map((target) => ({
        target,
        contentRect: target.getBoundingClientRect(),
      }));
      this.callback(payload, this);
    }
  }

  const objectUrls = new Map();
  const revokedObjectUrls = [];
  let blobSeq = 0;
  class CustomURL extends URL {
    static createObjectURL(blob) {
      const u = `blob:${origin}/mock-blob-${++blobSeq}`;
      objectUrls.set(u, blob);
      return u;
    }
    static revokeObjectURL(u) {
      revokedObjectUrls.push(String(u));
      objectUrls.delete(String(u));
    }
  }

  const mediaQueries = new Map();
  let prefersDark = Boolean(opts.prefersDark);
  function matchMedia(query) {
    const q = String(query);
    let mql = mediaQueries.get(q);
    if (!mql) {
      const listeners = new Set();
      const evaluate = () => {
        if (opts.matchMedia && typeof opts.matchMedia === 'function') {
          const custom = opts.matchMedia(q);
          if (typeof custom === 'boolean') return custom;
        }
        if (q.includes('prefers-color-scheme: dark')) return prefersDark;
        const maxW = /max-width:\s*(\d+)px/.exec(q);
        if (maxW) return win.innerWidth <= Number(maxW[1]);
        const minW = /min-width:\s*(\d+)px/.exec(q);
        if (minW) return win.innerWidth >= Number(minW[1]);
        if (q.includes('hover: hover')) return !opts.isTouchDevice;
        if (q.includes('pointer: coarse')) return Boolean(opts.isTouchDevice);
        return false;
      };
      mql = {
        media: q,
        get matches() { return evaluate(); },
        onchange: null,
        addEventListener(_t, fn) { if (typeof fn === 'function') listeners.add(fn); },
        removeEventListener(_t, fn) { listeners.delete(fn); },
        addListener(fn) { if (typeof fn === 'function') listeners.add(fn); },
        removeListener(fn) { listeners.delete(fn); },
        _notify() {
          const ev = { matches: evaluate(), media: q };
          for (const fn of Array.from(listeners)) fn(ev);
          if (typeof mql.onchange === 'function') mql.onchange(ev);
        },
      };
      mediaQueries.set(q, mql);
    }
    return mql;
  }

  const visualViewportTarget = new EventTargetMixin();
  const visualViewport = Object.assign(visualViewportTarget, {
    width: opts.innerWidth ?? 1280,
    height: opts.innerHeight ?? 800,
    offsetTop: 0,
    offsetLeft: 0,
    pageTop: 0,
    pageLeft: 0,
    scale: 1,
  });

  const clipboardWrites = [];
  const clipboard = {
    async writeText(txt) {
      if (opts.clipboardFail) throw new Error('Clipboard write denied');
      clipboardWrites.push(String(txt));
    },
    async readText() {
      return clipboardWrites[clipboardWrites.length - 1] || '';
    },
  };

  // --- Network: Fetch & XMLHttpRequest & EventSource ---
  const requests = [];
  const xhrRequests = [];
  const eventSources = [];
  let currentAuth = opts.auth === null
    ? { claimed: true, authenticated: false, userId: '', username: '' }
    : { ...DEFAULT_AUTH, ...(opts.auth || {}) };
  let activeApiHandler = opts.onApi || opts.apiHandler || null;
  let activeXhrHandler = opts.onXhr || opts.xhrHandler || null;

  function defaultApiFallback(req) {
    const p = req.pathname;
    if (p === '/admin/api/auth/status') return currentAuth;
    if (p === '/api/v1/client-settings/user/list') return {};
    if (p === '/api/v1/libraries') return [];
    if (p === '/api/v1/series' || p.endsWith('/series') || p === '/api/v1/series/new' || p === '/api/v1/series/updated') {
      return { content: [], totalElements: 0, totalPages: 0, number: 0, empty: true, last: true };
    }
    if (p === '/api/v1/books/ondeck' || p === '/api/v1/books') {
      return { content: [], totalElements: 0, totalPages: 0, number: 0, empty: true, last: true };
    }
    if (p === '/api/v1/collections' || p === '/api/v1/readlists') {
      return { content: [], totalElements: 0, totalPages: 0, number: 0, empty: true, last: true };
    }
    if (p === '/api/v1/genres' || p === '/api/v1/tags' || p === '/api/v1/publishers') return [];
    if (p === '/api/v1/history') return { items: [], hasMore: false };
    if (p === '/admin/api/status') {
      return {
        libraries: 0, hiddenLibraries: 0, series: 0, books: 0, comicBytes: 0,
        bgmMatched: 0, configured115: false, webdavAccounts: 0, version: currentAuth.version || 'v4.0.0',
      };
    }
    if (p === '/admin/api/self-update/status') return { supported: true, state: 'idle' };
    return {};
  }

  async function mockFetch(rawUrl, init = {}) {
    const resolved = new URL(String(rawUrl), win.location.href);
    const method = String(init.method || 'GET').toUpperCase();
    const hdrs = {};
    if (init.headers) {
      if (init.headers instanceof MockHeaders) {
        init.headers.forEach((v, k) => { hdrs[k] = v; });
      } else {
        for (const [k, v] of Object.entries(init.headers)) hdrs[k] = String(v);
      }
    }
    let parsedBody = undefined;
    if (init.body instanceof MockFormData) {
      parsedBody = init.body;
    } else if (typeof init.body === 'string') {
      try { parsedBody = JSON.parse(init.body); } catch (_) { parsedBody = init.body; }
    } else if (init.body !== undefined) {
      parsedBody = init.body;
    }

    const reqRecord = {
      url: String(rawUrl),
      href: resolved.href,
      pathname: resolved.pathname,
      search: resolved.search,
      searchParams: resolved.searchParams,
      method,
      headers: hdrs,
      getHeader(name) {
        const lk = String(name).toLowerCase();
        for (const [hk, hv] of Object.entries(hdrs)) {
          if (hk.toLowerCase() === lk) return hv;
        }
        return null;
      },
      rawHeaders: init.headers ? { ...init.headers } : {},
      rawBody: init.body,
      body: parsedBody,
      credentials: init.credentials,
      signal: init.signal || null,
      aborted: Boolean(init.signal && init.signal.aborted),
    };
    requests.push(reqRecord);

    if (init.signal && init.signal.aborted) {
      throw makeAbortError();
    }

    const invoke = async () => {
      if (activeApiHandler) {
        const res = await activeApiHandler(reqRecord);
        if (res !== undefined) return buildFetchResponse(res);
      }
      return buildFetchResponse(defaultApiFallback(reqRecord));
    };

    if (init.signal && typeof init.signal.addEventListener === 'function') {
      return new Promise((resolve, reject) => {
        const onAbort = () => {
          reqRecord.aborted = true;
          reject(makeAbortError());
        };
        init.signal.addEventListener('abort', onAbort, { once: true });
        invoke().then(
          (resp) => {
            init.signal.removeEventListener?.('abort', onAbort);
            if (init.signal.aborted) reject(makeAbortError());
            else resolve(resp);
          },
          (err) => {
            init.signal.removeEventListener?.('abort', onAbort);
            reject(err);
          },
        );
      });
    }

    return invoke();
  }

  class MockXMLHttpRequest {
    constructor() {
      this.method = 'GET';
      this.url = '';
      this.async = true;
      this.withCredentials = false;
      this.requestHeaders = {};
      this.responseHeaders = {};
      this.status = 0;
      this.responseText = '';
      this.aborted = false;
      this.upload = { onprogress: null };
      this.onload = null;
      this.onerror = null;
      this.onabort = null;
      this.ontimeout = null;
    }
    open(method, url, isAsync = true) {
      this.method = String(method || 'GET').toUpperCase();
      this.url = String(url || '');
      this.async = Boolean(isAsync);
    }
    setRequestHeader(k, v) {
      this.requestHeaders[String(k)] = String(v);
    }
    getResponseHeader(k) {
      const lk = String(k).toLowerCase();
      for (const [hk, hv] of Object.entries(this.responseHeaders)) {
        if (hk.toLowerCase() === lk) return hv;
      }
      return null;
    }
    triggerUploadProgress(loaded, total, lengthComputable = true) {
      if (this.aborted) return;
      if (this.upload && typeof this.upload.onprogress === 'function') {
        this.upload.onprogress({ loaded, total, lengthComputable });
      }
    }
    respond(status = 200, body = {}, headers = {}) {
      if (this.aborted) return;
      this.status = Number(status);
      this.responseHeaders = { ...headers };
      this.responseText = typeof body === 'string' ? body : JSON.stringify(body ?? {});
      if (typeof this.onload === 'function') this.onload();
    }
    failNetwork() {
      if (this.aborted) return;
      this.status = 0;
      if (typeof this.onerror === 'function') this.onerror(new Error('Network error'));
    }
    failTimeout() {
      if (this.aborted) return;
      this.status = 0;
      if (typeof this.ontimeout === 'function') this.ontimeout(new Error('Timeout'));
    }
    abort() {
      if (this.aborted) return;
      this.aborted = true;
      if (this._record) this._record.aborted = true;
      if (typeof this.onabort === 'function') this.onabort();
    }
    send(body) {
      const resolved = new URL(this.url, win.location.href);
      const record = {
        method: this.method,
        url: this.url,
        pathname: resolved.pathname,
        search: resolved.search,
        headers: { ...this.requestHeaders },
        withCredentials: this.withCredentials,
        body,
        aborted: false,
        xhr: this,
      };
      this._record = record;
      xhrRequests.push(record);

      Promise.resolve().then(async () => {
        if (this.aborted) return;
        if (activeXhrHandler) {
          const out = await activeXhrHandler(record, this);
          if (out !== undefined && this.status === 0 && !this.aborted) {
            if (out && typeof out === 'object' && Object.prototype.hasOwnProperty.call(out, '__isMockResponse')) {
              this.respond(out.status, out.body, out.headers);
            } else {
              this.respond(200, out);
            }
          }
        } else if (this.status === 0 && !this.aborted) {
          this.respond(200, { ok: true });
        }
      });
    }
  }

  class MockEventSource extends EventTargetMixin {
    constructor(url, esOpts = {}) {
      super();
      this.url = String(url);
      this.withCredentials = Boolean(esOpts.withCredentials);
      this.readyState = 1;
      this.onmessage = null;
      this.onerror = null;
      this.onopen = null;
      eventSources.push(this);
    }
    emit(type, data, lastEventId = '') {
      if (this.readyState === 2) return;
      const payload = typeof data === 'string' ? data : JSON.stringify(data);
      const ev = new DomEvent(type, { bubbles: false, data: payload, lastEventId });
      this.dispatchEvent(ev);
    }
    close() {
      this.readyState = 2;
    }
  }

  class MockImage extends DomElement {
    constructor() {
      super('IMG', doc);
    }
  }

  // --- Window & History & Location ---
  const winTarget = new EventTargetMixin();
  const scrollCalls = [];
  const openedWindows = [];
  const historyEntries = [{ state: null, url: initialUrl.pathname + initialUrl.search + initialUrl.hash }];

  function applyLocationUrl(nextUrl, nextState = null, push = false) {
    if (nextUrl !== undefined && nextUrl !== null && String(nextUrl) !== '') {
      const parsed = new URL(String(nextUrl), origin);
      locationObj.pathname = parsed.pathname;
      locationObj.search = parsed.search;
      locationObj.hash = parsed.hash;
      locationObj.href = parsed.href;
      locationObj.origin = parsed.origin;
      locationObj.host = parsed.host;
      locationObj.hostname = parsed.hostname;
      locationObj.port = parsed.port;
    }
    historyObj.state = nextState;
    const rel = locationObj.pathname + locationObj.search + locationObj.hash;
    if (push) historyEntries.push({ state: nextState, url: rel });
    else historyEntries[historyEntries.length - 1] = { state: nextState, url: rel };
  }

  const locationObj = {
    origin: initialUrl.origin,
    protocol: initialUrl.protocol,
    host: initialUrl.host,
    hostname: initialUrl.hostname,
    port: initialUrl.port,
    pathname: initialUrl.pathname,
    search: initialUrl.search,
    hash: initialUrl.hash,
    href: initialUrl.href,
    reloadCalls: 0,
    assignedUrls: [],
    replacedUrls: [],
    reload() { this.reloadCalls += 1; },
    assign(u) { this.assignedUrls.push(String(u)); applyLocationUrl(u, null, true); },
    replace(u) { this.replacedUrls.push(String(u)); applyLocationUrl(u, null, false); },
    toString() { return this.href; },
  };

  const historyObj = {
    state: null,
    get length() { return historyEntries.length; },
    pushCalls: [],
    replaceCalls: [],
    pushState(st, _title, url) {
      this.pushCalls.push({ state: st, url });
      applyLocationUrl(url, st, true);
    },
    replaceState(st, _title, url) {
      this.replaceCalls.push({ state: st, url });
      applyLocationUrl(url, st, false);
    },
    back() {
      if (historyEntries.length > 1) {
        historyEntries.pop();
        const prev = historyEntries[historyEntries.length - 1];
        applyLocationUrl(prev.url, prev.state, false);
        win.dispatchEvent(new DomEvent('popstate', { bubbles: false, state: prev.state }));
      }
    },
  };

  const win = Object.assign(winTarget, {
    document: doc,
    location: locationObj,
    history: historyObj,
    localStorage,
    sessionStorage,
    navigator: {
      userAgent: opts.userAgent || 'Mozilla/5.0 (X11; Linux x86_64) MangaAlphaTest/1.0',
      language: opts.navigatorLanguage || 'zh-CN',
      languages: opts.navigatorLanguages || [opts.navigatorLanguage || 'zh-CN'],
      clipboard,
      maxTouchPoints: opts.isTouchDevice ? 5 : 0,
      connection: opts.networkConnection || undefined,
      serviceWorker: opts.serviceWorker || undefined,
      sendBeacon: opts.sendBeacon || null,
    },
    isSecureContext: opts.isSecureContext !== undefined ? Boolean(opts.isSecureContext) : true,
    innerWidth: opts.innerWidth ?? 1280,
    innerHeight: opts.innerHeight ?? 800,
    devicePixelRatio: opts.devicePixelRatio ?? 1,
    scrollX: 0,
    scrollY: 0,
    pageXOffset: 0,
    pageYOffset: 0,
    scrollTo(xOrOpts, y) {
      scrollCalls.push(y !== undefined ? { left: xOrOpts, top: y } : xOrOpts);
      if (typeof xOrOpts === 'object' && xOrOpts !== null) {
        if (typeof xOrOpts.left === 'number') win.scrollX = xOrOpts.left;
        if (typeof xOrOpts.top === 'number') win.scrollY = xOrOpts.top;
      } else {
        if (typeof xOrOpts === 'number') win.scrollX = xOrOpts;
        if (typeof y === 'number') win.scrollY = y;
      }
      win.pageXOffset = win.scrollX;
      win.pageYOffset = win.scrollY;
    },
    open(u, target, features) {
      const handle = { url: String(u || ''), target, features, closed: false, focus() {}, close() { this.closed = true; } };
      openedWindows.push(handle);
      return opts.popupBlocked ? null : handle;
    },
    matchMedia,
    visualViewport,
    getComputedStyle(el) {
      return el && el.style ? el.style : { getPropertyValue: () => '' };
    },
    CSS: {
      escape: (s) => String(s ?? '').replace(/([^\w-])/g, '\\$1'),
      supports: opts.cssSupports || (() => true),
    },
    performance: {
      now: () => nowMs - startNowMs,
    },
    requestAnimationFrame(cb) {
      if (typeof cb !== 'function') return 0;
      const id = nextRafId++;
      rafQueue.set(id, cb);
      return id;
    },
    cancelAnimationFrame(id) {
      rafQueue.delete(Number(id));
    },
    setTimeout: (fn, delay = 0, ...args) => scheduleTimer(fn, delay, null, args),
    clearTimeout: (id) => clearScheduledTimer(id),
    setInterval: (fn, delay = 0, ...args) => scheduleTimer(fn, Math.max(1, Number(delay) || 1), Math.max(1, Number(delay) || 1), args),
    clearInterval: (id) => clearScheduledTimer(id),
    queueMicrotask,
    fetch: mockFetch,
    XMLHttpRequest: MockXMLHttpRequest,
    EventSource: MockEventSource,
    IntersectionObserver: opts.disableIntersectionObserver ? undefined : MockIntersectionObserver,
    ResizeObserver: opts.disableResizeObserver ? undefined : MockResizeObserver,
    FormData: MockFormData,
    Blob: MockBlob,
    File: MockFile,
    Headers: MockHeaders,
    Image: MockImage,
    Event: DomEvent,
    CustomEvent: DomCustomEvent,
    MouseEvent: DomEvent,
    KeyboardEvent: DomEvent,
    URL: CustomURL,
    URLSearchParams,
    AbortController,
    AbortSignal,
    Date: FakeDate,
    Object,
    Array,
    Map,
    Set,
    WeakMap,
    WeakSet,
    Promise,
    Symbol,
    RegExp,
    Error,
    TypeError,
    RangeError,
    SyntaxError,
    URIError,
    Number,
    String,
    Boolean,
    Math,
    JSON,
    Intl,
    Uint8Array,
    ArrayBuffer,
    TextEncoder,
    TextDecoder,
    parseInt,
    parseFloat,
    isNaN,
    isFinite,
    encodeURIComponent,
    decodeURIComponent,
    encodeURI,
    decodeURI,
    atob: (b64) => Buffer.from(String(b64), 'base64').toString('binary'),
    btoa: (bin) => Buffer.from(String(bin), 'binary').toString('base64'),
    console,
  });

  if (opts.androidBridge) win.MangaAlphaAndroid = opts.androidBridge;
  if (opts.fk115AndroidBridge) win.FK115AndroidBridge = opts.fk115AndroidBridge;
  if (opts.extraGlobals && typeof opts.extraGlobals === 'object') {
    Object.assign(win, opts.extraGlobals);
  }

  doc.defaultView = win;
  win.window = win;
  win.self = win;
  win.globalThis = win;

  // Capture `MA` cleanly while allowing shard 90's `delete window.__MA_INTERNAL__` to succeed!
  let internalSlot = undefined;
  let capturedMA = null;
  Object.defineProperty(win, '__MA_INTERNAL__', {
    configurable: true,
    enumerable: true,
    get() { return internalSlot; },
    set(val) {
      internalSlot = val;
      if (val && typeof val === 'object') capturedMA = val;
    },
  });

  // Allow tests to deliberately strip modern globals (e.g., Chrome 80 compatibility check)
  if (Array.isArray(opts.deleteWindowGlobals)) {
    for (const g of opts.deleteWindowGlobals) {
      delete win[g];
    }
  }

  const vmCtx = vm.createContext(win);
  const { script } = getCompiledSpaScript({ uiSrcDir: opts.uiSrcDir });
  script.runInContext(vmCtx);

  if (opts.exposeWindowMA !== false && capturedMA) {
    win.MA = capturedMA;
  }

  // Wrap `MA.core.toast` is frozen, so observe `#toast-root` history cleanly via toast log helper
  const toastHistory = [];
  const toastRoot = doc.getElementById('toast-root');
  if (toastRoot) {
    const origAppend = toastRoot.appendChild.bind(toastRoot);
    toastRoot.appendChild = (child) => {
      const res = origAppend(child);
      if (child && child.nodeType === 1) {
        const isErr = child.classList.contains('toast-error') || child.className.includes('error');
        toastHistory.push({
          text: child.textContent,
          className: child.className,
          kind: isErr ? 'error' : 'ok',
        });
      }
      return res;
    };
  }

  // --- Deterministic Async / RAF / Clock Control Methods ---

  async function flushMicrotasks(turns = 14) {
    for (let i = 0; i < turns; i += 1) {
      await Promise.resolve();
    }
    await new Promise((resolve) => setImmediate(resolve));
    for (let i = 0; i < turns; i += 1) {
      await Promise.resolve();
    }
  }

  async function stepRaf(dtMs = 16) {
    if (rafQueue.size === 0) {
      await flushMicrotasks(6);
      return 0;
    }
    nowMs += Math.max(0, Number(dtMs) || 0);
    const frameEntries = Array.from(rafQueue.entries());
    rafQueue.clear();
    const ts = win.performance.now();
    for (const [, cb] of frameEntries) {
      cb(ts);
    }
    await flushMicrotasks(8);
    return frameEntries.length;
  }

  async function flushRaf({ maxFrames = 16, dtMs = 16 } = {}) {
    let total = 0;
    for (let i = 0; i < maxFrames && rafQueue.size > 0; i += 1) {
      total += await stepRaf(dtMs);
    }
    return total;
  }

  async function settle({ raf = true, maxRounds = 10 } = {}) {
    await flushMicrotasks();
    if (raf) {
      for (let i = 0; i < maxRounds; i += 1) {
        if (rafQueue.size === 0) break;
        await stepRaf(0);
      }
    }
    await flushMicrotasks(8);
  }

  function pickNextDueTimer(limitMs) {
    let best = null;
    for (const t of timers.values()) {
      if (t.dueAt <= limitMs) {
        if (!best || t.dueAt < best.dueAt || (t.dueAt === best.dueAt && t.seq < best.seq)) {
          best = t;
        }
      }
    }
    return best;
  }

  async function advanceTime(deltaMs, { maxSteps = 500, settleRaf = false } = {}) {
    const targetMs = nowMs + Math.max(0, Number(deltaMs) || 0);
    let steps = 0;
    await flushMicrotasks(6);
    while (steps < maxSteps) {
      const next = pickNextDueTimer(targetMs);
      if (!next) break;
      steps += 1;
      nowMs = next.dueAt;
      if (next.interval !== null) {
        next.dueAt = nowMs + next.interval;
        next.seq = ++timerSeq;
      } else {
        timers.delete(next.id);
      }
      next.fn(...next.args);
      await flushMicrotasks(8);
      if (settleRaf && rafQueue.size > 0) {
        await stepRaf(0);
      }
    }
    nowMs = targetMs;
    await flushMicrotasks(8);
    if (settleRaf && rafQueue.size > 0) {
      await flushRaf();
    }
    return steps;
  }

  async function runNextTimer() {
    let earliest = null;
    for (const t of timers.values()) {
      if (!earliest || t.dueAt < earliest.dueAt || (t.dueAt === earliest.dueAt && t.seq < earliest.seq)) {
        earliest = t;
      }
    }
    if (!earliest) return false;
    await advanceTime(Math.max(0, earliest.dueAt - nowMs));
    return true;
  }

  function resolveTarget(targetOrSelector, root = doc) {
    if (typeof targetOrSelector === 'string') {
      const el = root.querySelector(targetOrSelector);
      assertNodePresent(root, el, `Selector not found: ${targetOrSelector}`);
      return el;
    }
    assertNodePresent(root, targetOrSelector, 'Target DOM element is null/undefined');
    return targetOrSelector;
  }

  async function click(targetOrSelector, { settleAfter = true, raf = true } = {}) {
    const el = resolveTarget(targetOrSelector);
    el.click();
    if (settleAfter) await settle({ raf });
    return el;
  }

  async function backdropClick(targetOrSelector, { settleAfter = true } = {}) {
    const el = resolveTarget(targetOrSelector);
    for (const type of ['pointerdown', 'mousedown', 'pointerup', 'mouseup', 'click']) {
      el.dispatchEvent(new DomEvent(type, { bubbles: true, cancelable: true, button: 0 }));
    }
    if (settleAfter) await settle();
    return el;
  }

  async function input(targetOrSelector, value, { settleAfter = true } = {}) {
    const el = resolveTarget(targetOrSelector);
    el.value = value;
    el.dispatchEvent(new DomEvent('input', { bubbles: true, cancelable: false }));
    if (settleAfter) await settle();
    return el;
  }

  async function change(targetOrSelector, valueOrChecked, { settleAfter = true } = {}) {
    const el = resolveTarget(targetOrSelector);
    if (el.tagName === 'INPUT' && (el.type === 'checkbox' || el.type === 'radio') && typeof valueOrChecked === 'boolean') {
      if (el.type === 'radio' && valueOrChecked) el._uncheckRadioPeers();
      el.checked = valueOrChecked;
    } else if (valueOrChecked !== undefined) {
      el.value = valueOrChecked;
    }
    el.dispatchEvent(new DomEvent('input', { bubbles: true, cancelable: false }));
    el.dispatchEvent(new DomEvent('change', { bubbles: true, cancelable: false }));
    if (settleAfter) await settle();
    return el;
  }

  async function submit(formOrSelector, { settleAfter = true } = {}) {
    const form = resolveTarget(formOrSelector);
    form.requestSubmit();
    if (settleAfter) await settle();
    return form;
  }

  async function keydown(targetOrSelectorOrDoc, key, extra = {}, { settleAfter = true } = {}) {
    const target = targetOrSelectorOrDoc === doc || targetOrSelectorOrDoc === win
      ? targetOrSelectorOrDoc
      : resolveTarget(targetOrSelectorOrDoc);
    const ev = new DomEvent('keydown', { key, bubbles: true, cancelable: true, ...extra });
    target.dispatchEvent(ev);
    if (settleAfter) await settle();
    return ev;
  }

  async function navigateTo(url, { replace = false, reuseAuth = true, settleAfter = true } = {}) {
    applyLocationUrl(url, null, !replace);
    if (capturedMA && capturedMA.core && typeof capturedMA.core.route === 'function') {
      const p = capturedMA.core.route({ reuseAuth });
      if (settleAfter) {
        await p;
        await settle();
      }
      return p;
    }
    return undefined;
  }

  function setAuth(nextAuth) {
    currentAuth = nextAuth === null
      ? { claimed: true, authenticated: false, userId: '', username: '' }
      : { ...DEFAULT_AUTH, ...nextAuth };
    if (capturedMA && capturedMA.state) {
      capturedMA.state.auth = { ...currentAuth };
      capturedMA.state.authCheckedAt = nowMs;
    }
    return currentAuth;
  }

  function setApiHandler(fn) {
    activeApiHandler = fn;
  }

  function setXhrHandler(fn) {
    activeXhrHandler = fn;
  }

  function setPrefersDark(dark) {
    prefersDark = Boolean(dark);
    const mql = mediaQueries.get('(prefers-color-scheme: dark)');
    if (mql) mql._notify();
  }

  function clearLogs() {
    requests.length = 0;
    xhrRequests.length = 0;
    toastHistory.length = 0;
    scrollCalls.length = 0;
  }

  function dispose() {
    try { capturedMA?.core?.stopPolling?.(); } catch (_) {}
    try { capturedMA?.core?.teardownShelfObserver?.(); } catch (_) {}
    try { capturedMA?.shelf?.teardownHomeGridObserver?.(); } catch (_) {}
    try { capturedMA?.core?.closeConfirmModal?.(false); } catch (_) {}
    try { capturedMA?.core?.closeModal?.(); } catch (_) {}
    try { capturedMA?.core?.resetRouteAbortController?.(); } catch (_) {}
    for (const es of eventSources) es.close();
    for (const io of intersectionObservers) io.disconnect();
    for (const ro of resizeObservers) ro.disconnect();
    timers.clear();
    rafQueue.clear();
  }

  return {
    MA: capturedMA,
    window: win,
    document: doc,
    localStorage,
    sessionStorage,
    requests,
    xhrRequests,
    eventSources,
    intersectionObservers,
    resizeObservers,
    toastHistory,
    scrollCalls,
    openedWindows,
    clipboardWrites,
    objectUrls,
    revokedObjectUrls,
    get nowMs() { return nowMs; },
    get pendingTimerCount() { return timers.size; },
    get pendingRafCount() { return rafQueue.size; },
    flushMicrotasks,
    stepRaf,
    flushRaf,
    settle,
    advanceTime,
    runNextTimer,
    click,
    backdropClick,
    input,
    change,
    submit,
    keydown,
    navigateTo,
    setAuth,
    setApiHandler,
    setXhrHandler,
    setPrefersDark,
    clearLogs,
    dispose,
    assertNodeAbsent: (selOrNode, msg) => assertNodeAbsent(doc, selOrNode, msg),
    assertNodePresent: (selOrNode, msg) => assertNodePresent(doc, selOrNode, msg),
  };
}

async function bootSpaHarness(opts = {}) {
  const harness = createSpaHarness(opts);
  await harness.settle({ raf: opts.settleRaf !== false });
  if (opts.clearBootLogs) {
    harness.clearLogs();
  }
  return harness;
}

module.exports = {
  DEFAULT_AUTH,
  DomEvent,
  DomCustomEvent,
  DomElement,
  DomDocument,
  MockHeaders,
  MockFormData,
  MockBlob,
  MockFile,
  createSpaHarness,
  bootSpaHarness,
  mockResponse,
  createDeferred,
  createStorageMock,
  parseHtmlFragment,
  describeNode,
  assertNodeAbsent,
  assertNodePresent,
  makeAbortError,
};
