// INVARIANT(§6.16)
/** @param {MangaAlphaInternal} MA */
(function (MA) {
  'use strict';

  const UI_LANG_KEY = 'fk115_ui_lang';
  const DEFAULT_LOCALE = 'zh-CN';
  const CJK_RE = /[\u3400-\u9fff\uf900-\ufaff]/;
  const UPPER_CODE_RE = /^[A-Z][A-Z0-9_]{1,63}$/;

  /** @type {MALocaleMeta[]} */
  const locales = [];
  /** @type {Record<string, MALocaleMeta>} */
  const byCode = {};
  /** @type {Record<string, Array<Record<string, string> | (() => Record<string, string>)>>} */
  const dictSources = {};
  /** @type {Record<string, Array<Record<string, any> | (() => Record<string, any>)>>} */
  const errorSources = {};
  /** @type {Record<string, Record<string, string>>} */
  const dictCache = {};
  /** @type {Record<string, Record<string, string>>} */
  const errorCache = {};

  let activeLocale = DEFAULT_LOCALE;
  let langMenuSeq = 0;
  /** @type {{ menu: HTMLElement | null, btn: HTMLElement, panel: HTMLElement, reparented: boolean } | null} */
  let activeLangMenu = null;
  let globalMenuListenersBound = false;

  /** @param {any} val @returns {string} */
  function escLocal(val) {
    if (MA && MA.core && typeof MA.core.esc === 'function') return MA.core.esc(val);
    if (val === null || val === undefined) return '';
    return String(val)
      .replace(/&/g, '&amp;')
      .replace(/</g, '&lt;')
      .replace(/>/g, '&gt;')
      .replace(/"/g, '&quot;')
      .replace(/'/g, '&#39;');
  }

  /** @param {any} code @returns {boolean} */
  function isSupported(code) {
    if (typeof code !== 'string') return false;
    const trimmed = code.trim();
    return Boolean(trimmed && Object.prototype.hasOwnProperty.call(byCode, trimmed));
  }

  /** @returns {MALocaleMeta[]} */
  function listLocales() {
    return locales.slice();
  }

  /** @param {string} [code] @returns {MALocaleMeta | null} */
  function getLocaleMeta(code) {
    const key = typeof code === 'string' && code.trim() ? code.trim() : activeLocale;
    if (Object.prototype.hasOwnProperty.call(byCode, key)) return byCode[key];
    return Object.prototype.hasOwnProperty.call(byCode, DEFAULT_LOCALE) ? byCode[DEFAULT_LOCALE] : null;
  }

  /**
   * @param {MALocaleMeta} meta
   * @param {Record<string, string> | (() => Record<string, string>)} [dictLoader]
   * @param {Record<string, any> | (() => Record<string, any>)} [errorDictLoader]
   * @returns {MALocaleMeta}
   */
  function registerLocale(meta, dictLoader, errorDictLoader) {
    const code = meta && typeof meta.code === 'string' ? meta.code.trim() : '';
    if (!code) {
      throw new Error('MA.i18n.registerLocale requires a non-empty meta.code');
    }
    /** @type {MALocaleMeta} */
    const normalized = {
      code,
      autonym: String(meta.autonym || code).trim() || code,
      shortBadge: String(meta.shortBadge || code).trim() || code,
      dateLocale: String(meta.dateLocale || code).trim() || code,
      readerLocale: String(meta.readerLocale || 'zh-Hans').trim() || 'zh-Hans',
      isSourceLocale: Boolean(meta.isSourceLocale),
    };
    if (Object.prototype.hasOwnProperty.call(byCode, code)) {
      const idx = locales.findIndex((item) => item.code === code);
      if (idx >= 0) locales[idx] = normalized;
      else locales.push(normalized);
    } else {
      locales.push(normalized);
    }
    byCode[code] = normalized;
    if (dictLoader) {
      if (!Object.prototype.hasOwnProperty.call(dictSources, code)) dictSources[code] = [];
      dictSources[code].push(dictLoader);
      delete dictCache[code];
    }
    if (errorDictLoader) {
      if (!Object.prototype.hasOwnProperty.call(errorSources, code)) errorSources[code] = [];
      errorSources[code].push(errorDictLoader);
      delete errorCache[code];
    }
    return normalized;
  }

  /**
   * @param {string} code
   * @param {Record<string, string> | (() => Record<string, string>)} [dictOrLoader]
   * @param {Record<string, any> | (() => Record<string, any>)} [errorDictOrLoader]
   */
  function extendLocale(code, dictOrLoader, errorDictOrLoader) {
    const key = typeof code === 'string' ? code.trim() : '';
    if (!key) return;
    if (dictOrLoader) {
      if (!Object.prototype.hasOwnProperty.call(dictSources, key)) dictSources[key] = [];
      dictSources[key].push(dictOrLoader);
      delete dictCache[key];
    }
    if (errorDictOrLoader) {
      if (!Object.prototype.hasOwnProperty.call(errorSources, key)) errorSources[key] = [];
      errorSources[key].push(errorDictOrLoader);
      delete errorCache[key];
    }
  }

  /** @param {string} code @returns {Record<string, string>} */
  function resolveDict(code) {
    if (Object.prototype.hasOwnProperty.call(dictCache, code)) return dictCache[code];
    /** @type {Record<string, string>} */
    const merged = {};
    const list = Object.prototype.hasOwnProperty.call(dictSources, code) ? dictSources[code] : [];
    for (let i = 0; i < list.length; i += 1) {
      const src = list[i];
      let obj = null;
      try {
        obj = typeof src === 'function' ? src() : src;
      } catch (_) {
        obj = null;
      }
      if (!obj || typeof obj !== 'object') continue;
      const keys = Object.keys(obj);
      for (let j = 0; j < keys.length; j += 1) {
        const k = keys[j];
        if (typeof obj[k] === 'string') merged[k] = obj[k];
      }
    }
    dictCache[code] = merged;
    return merged;
  }

  /** @param {string} code @returns {Record<string, string>} */
  function resolveErrorDict(code) {
    if (Object.prototype.hasOwnProperty.call(errorCache, code)) return errorCache[code];
    /** @type {Record<string, string>} */
    const merged = {};
    const list = Object.prototype.hasOwnProperty.call(errorSources, code) ? errorSources[code] : [];
    for (let i = 0; i < list.length; i += 1) {
      const src = list[i];
      let obj = null;
      try {
        obj = typeof src === 'function' ? src() : src;
      } catch (_) {
        obj = null;
      }
      if (!obj || typeof obj !== 'object') continue;
      // Support both flat { CODE: "msg" } and error_codes.json { CODE: { messages: { [code]: "msg" } } } / { CODE: { [code]: "msg" } }.
      const keys = Object.keys(obj);
      for (let j = 0; j < keys.length; j += 1) {
        const k = keys[j];
        const v = obj[k];
        if (typeof v === 'string' && v) {
          merged[k] = v;
        } else if (v && typeof v === 'object') {
          const nested = (v.messages && typeof v.messages === 'object') ? v.messages : v;
          if (typeof nested[code] === 'string' && nested[code]) {
            merged[k] = nested[code];
          }
        }
      }
    }
    errorCache[code] = merged;
    return merged;
  }

  /** @returns {string} */
  function readNativeUiLang() {
    if (typeof window === 'undefined') return '';
    try {
      if (window.MangaAlphaAndroid && typeof window.MangaAlphaAndroid.getUiLang === 'function') {
        const raw = window.MangaAlphaAndroid.getUiLang();
        if (isSupported(raw)) return String(raw).trim();
      }
    } catch (_) {}
    try {
      if (window.FK115AndroidBridge && typeof window.FK115AndroidBridge.getAppLanguage === 'function') {
        const raw = window.FK115AndroidBridge.getAppLanguage();
        if (isSupported(raw)) return String(raw).trim();
      }
    } catch (_) {}
    return '';
  }

  /** @param {string} code */
  function notifyNativeUiLang(code) {
    if (typeof window === 'undefined') return;
    try {
      if (window.MangaAlphaAndroid && typeof window.MangaAlphaAndroid.setUiLang === 'function') {
        window.MangaAlphaAndroid.setUiLang(code);
        return;
      }
    } catch (_) {}
    try {
      if (window.FK115AndroidBridge && typeof window.FK115AndroidBridge.setAppLanguage === 'function') {
        window.FK115AndroidBridge.setAppLanguage(code);
      }
    } catch (_) {}
  }

  /** @param {string} code */
  function syncDocumentLang(code) {
    try {
      if (typeof document !== 'undefined' && document.documentElement) {
        document.documentElement.lang = code;
      }
    } catch (_) {}
  }

  /** @param {string} code */
  function persistUiLang(code) {
    try {
      if (typeof localStorage !== 'undefined' && localStorage && typeof localStorage.setItem === 'function') {
        localStorage.setItem(UI_LANG_KEY, code);
      }
    } catch (_) {}
  }

  /** @returns {string} */
  function readStoredUiLang() {
    try {
      if (typeof localStorage !== 'undefined' && localStorage && typeof localStorage.getItem === 'function') {
        const raw = localStorage.getItem(UI_LANG_KEY);
        if (isSupported(raw)) return String(raw).trim();
      }
    } catch (_) {}
    return '';
  }

  // Deterministic default: always 'zh-CN' unless explicitly stored or provided by Android host bridge.
  // Never auto-switch based on navigator.language to prevent headless/CI locale drift.
  /** @returns {string} */
  function resolveInitialUiLang() {
    const nativeLang = readNativeUiLang();
    if (nativeLang) {
      persistUiLang(nativeLang);
      return nativeLang;
    }
    const stored = readStoredUiLang();
    if (stored) return stored;
    return DEFAULT_LOCALE;
  }

  /** @returns {string} */
  function getUiLang() {
    return activeLocale;
  }

  /** @param {string} str @returns {string} */
  function stripI18nContext(str) {
    const sep = str.indexOf('\u0004');
    return sep >= 0 ? str.slice(sep + 1) : str;
  }

  /**
   * @param {any} key
   * @param {Record<string, any>} [vars]
   * @returns {string}
   */
  function t(key, vars) {
    if (key === null || key === undefined) return '';
    const strKey = String(key);
    const dict = resolveDict(activeLocale);
    let out = Object.prototype.hasOwnProperty.call(dict, strKey) ? dict[strKey] : stripI18nContext(strKey);
    if (vars && typeof vars === 'object') {
      out = out.replace(/\{([a-zA-Z0-9_]+)\}/g, (match, name) => (
        Object.prototype.hasOwnProperty.call(vars, name) && vars[name] !== null && vars[name] !== undefined
          ? String(vars[name])
          : match
      ));
    }
    return out;
  }

  /**
   * Localizes server-originated postMessage payloads ({ code, message }) without leaking
   * untranslated source-locale CJK text in non-source locales.
   * @param {{ code?: any, message?: any } | null | undefined} data
   * @param {string} fallbackMsg
   * @returns {string}
   */
  function localizeCallbackMessage(data, fallbackMsg) {
    const rawMsg = data && typeof data.message === 'string' ? data.message.trim() : '';
    const errCode = data && typeof data.code === 'string' ? data.code.trim() : '';
    const meta = getLocaleMeta();
    if (!meta || meta.isSourceLocale) {
      return rawMsg || fallbackMsg;
    }
    if (errCode) {
      const errDict = resolveErrorDict(activeLocale);
      if (Object.prototype.hasOwnProperty.call(errDict, errCode) && errDict[errCode]) {
        return errDict[errCode];
      }
      const fromApi = translateApiError(errCode, '', undefined);
      if (fromApi && fromApi !== errCode && !CJK_RE.test(fromApi)) {
        return fromApi;
      }
    }
    if (rawMsg) {
      const dict = resolveDict(activeLocale);
      if (Object.prototype.hasOwnProperty.call(dict, rawMsg) && dict[rawMsg]) {
        return dict[rawMsg];
      }
      if (!CJK_RE.test(rawMsg) && !UPPER_CODE_RE.test(rawMsg)) {
        return rawMsg;
      }
    }
    return fallbackMsg;
  }

  /**
   * @param {any} code
   * @param {any} [fallbackMsg]
   * @param {number} [httpStatus]
   * @param {string} [defaultTemplate]
   * @returns {string}
   */
  function translateApiError(code, fallbackMsg, httpStatus, defaultTemplate) {
    const normCode = typeof code === 'string' ? code.trim() : '';
    const fallback = fallbackMsg === null || fallbackMsg === undefined ? '' : String(fallbackMsg);
    const statusTpl = typeof defaultTemplate === 'string' && defaultTemplate ? defaultTemplate : '请求失败 ({status})';
    const hasStatus = typeof httpStatus === 'number' && Number.isFinite(httpStatus);
    const meta = getLocaleMeta();
    const errDict = resolveErrorDict(activeLocale);
    if (normCode && Object.prototype.hasOwnProperty.call(errDict, normCode) && errDict[normCode]) {
      return errDict[normCode];
    }
    if (meta && meta.isSourceLocale) {
      if (fallback) return fallback;
      if (hasStatus) return t(statusTpl, { status: httpStatus });
      return normCode;
    }
    if (fallback) {
      const dict = resolveDict(activeLocale);
      if (Object.prototype.hasOwnProperty.call(dict, fallback)) return dict[fallback];
      if (!/^[A-Z][A-Z0-9_]{1,63}$/.test(fallback)) return fallback;
    }
    if (hasStatus) return t(statusTpl, { status: httpStatus });
    return fallback || normCode;
  }

  /**
   * @param {any} ts
   * @param {Intl.DateTimeFormatOptions} [opts]
   * @returns {string}
   */
  function formatDate(ts, opts) {
    if (ts === null || ts === undefined || ts === '') return '—';
    const d = ts instanceof Date ? ts : new Date(ts);
    if (Number.isNaN(d.getTime())) return String(ts);
    const meta = getLocaleMeta();
    const dateLocale = (meta && meta.dateLocale) || 'zh-CN';
    return d.toLocaleString(dateLocale, Object.assign({ hour12: false }, opts || {}));
  }

  /** @param {boolean} [restoreFocus] */
  function closeLangMenu(restoreFocus) {
    if (!activeLangMenu) return;
    const { menu, btn, panel, reparented } = activeLangMenu;
    activeLangMenu = null;
    panel.hidden = true;
    if (reparented) {
      if (menu && menu.isConnected !== false && typeof menu.appendChild === 'function') {
        try { menu.appendChild(panel); } catch (_) {}
      } else if (typeof panel.remove === 'function') {
        try { panel.remove(); } catch (_) {}
      } else if (panel.parentNode && typeof panel.parentNode.removeChild === 'function') {
        try { panel.parentNode.removeChild(panel); } catch (_) {}
      }
    }
    if (typeof btn.setAttribute === 'function') btn.setAttribute('aria-expanded', 'false');
    if (restoreFocus && btn.isConnected && typeof btn.focus === 'function') {
      try { btn.focus({ preventScroll: true }); } catch (_) { btn.focus(); }
    }
  }

  function positionLangMenu() {
    if (!activeLangMenu) return;
    const { btn, panel } = activeLangMenu;
    if (typeof btn.getBoundingClientRect !== 'function' || typeof document === 'undefined' || !document.documentElement) return;
    const width = Number(document.documentElement.clientWidth || 0);
    const height = Number(document.documentElement.clientHeight || 0);
    if (!(width > 0 && height > 0)) return;
    const rect = btn.getBoundingClientRect();
    if (btn.isConnected === false || rect.bottom <= 0 || rect.top >= height) {
      closeLangMenu(false);
      return;
    }
    const margin = 8;
    const gap = 6;
    const panelWidth = Number(panel.offsetWidth || 150);
    const alignRight = width < 600 || rect.left + panelWidth > width - margin;
    const left = Math.max(margin, Math.min(alignRight ? rect.right - panelWidth : rect.left, width - panelWidth - margin));
    if (panel.style) {
      panel.style.left = alignRight ? '' : `${left}px`;
      panel.style.right = alignRight ? `${Math.max(margin, width - left - panelWidth)}px` : '';
      const below = height - rect.bottom - gap - margin;
      const above = rect.top - gap - margin;
      const openAbove = Number(panel.scrollHeight || 0) > below && above > below;
      panel.style.maxHeight = `${Math.max(0, Math.min(320, openAbove ? above : below))}px`;
      panel.style.top = openAbove ? '' : `${rect.bottom + gap}px`;
      panel.style.bottom = openAbove ? `${height - rect.top + gap}px` : '';
    }
  }

  function ensureGlobalMenuListeners() {
    if (globalMenuListenersBound || typeof document === 'undefined' || typeof document.addEventListener !== 'function') return;
    globalMenuListenersBound = true;
    document.addEventListener('click', (ev) => {
      if (!activeLangMenu) return;
      const target = /** @type {Node | null} */ (ev && ev.target);
      if (target && (activeLangMenu.btn === target || (typeof activeLangMenu.btn.contains === 'function' && activeLangMenu.btn.contains(target)))) {
        return;
      }
      if (target && typeof activeLangMenu.panel.contains === 'function' && activeLangMenu.panel.contains(target)) {
        return;
      }
      closeLangMenu(false);
    });
    document.addEventListener('focusin', (ev) => {
      if (!activeLangMenu) return;
      const target = /** @type {Node | null} */ (ev && ev.target);
      if (target && (activeLangMenu.btn === target || (typeof activeLangMenu.btn.contains === 'function' && activeLangMenu.btn.contains(target)))) {
        return;
      }
      if (target && typeof activeLangMenu.panel.contains === 'function' && activeLangMenu.panel.contains(target)) {
        return;
      }
      closeLangMenu(false);
    });
    document.addEventListener('keydown', (ev) => {
      if (!activeLangMenu || !ev || ev.key !== 'Escape') return;
      if (typeof document.getElementById === 'function' && document.getElementById('confirm-backdrop')) return;
      if (typeof ev.preventDefault === 'function') ev.preventDefault();
      if (typeof ev.stopImmediatePropagation === 'function') ev.stopImmediatePropagation();
      if (typeof ev.stopPropagation === 'function') ev.stopPropagation();
      closeLangMenu(true);
    }, true);
    if (typeof window !== 'undefined' && typeof window.addEventListener === 'function') {
      window.addEventListener('resize', positionLangMenu);
      window.addEventListener('scroll', positionLangMenu, { capture: true, passive: true });
    }
  }

  /**
   * @param {HTMLElement | null} menu
   * @param {HTMLElement} btn
   * @param {HTMLElement} panel
   */
  function toggleLangMenu(menu, btn, panel) {
    if (activeLangMenu && activeLangMenu.btn === btn) {
      closeLangMenu(false);
      return;
    }
    if (MA && MA.core && typeof MA.core.closeActionMenu === 'function') {
      MA.core.closeActionMenu(false);
    }
    closeLangMenu(false);
    ensureGlobalMenuListeners();
    let reparented = false;
    if (typeof document !== 'undefined' && document.body && typeof document.body.appendChild === 'function' &&
        menu && typeof menu.appendChild === 'function') {
      try {
        document.body.appendChild(panel);
        reparented = true;
      } catch (_) {}
    }
    activeLangMenu = { menu, btn, panel, reparented };
    panel.hidden = false;
    if (typeof btn.setAttribute === 'function') btn.setAttribute('aria-expanded', 'true');
    positionLangMenu();
    if (activeLangMenu && typeof panel.querySelector === 'function') {
      const firstOpt = /** @type {HTMLElement | null} */ (panel.querySelector('[aria-checked="true"]') || panel.querySelector('[data-lang-option]'));
      if (firstOpt && typeof firstOpt.focus === 'function') {
        try { firstOpt.focus({ preventScroll: true }); } catch (_) { firstOpt.focus(); }
      }
    }
  }

  /**
   * @param {{ id?: string }} [opts]
   * @returns {string}
   */
  function renderLangControlHTML(opts) {
    const list = listLocales();
    if (list.length < 2) return '';
    const cur = getLocaleMeta() || list[0];
    const idAttr = opts && opts.id ? ` id="${escLocal(opts.id)}"` : '';
    if (list.length === 2) {
      const other = list.find((item) => item.code !== cur.code) || list[0];
      const title = `语言 / Language: ${other.autonym}`;
      const ariaLabel = `Switch language to ${other.autonym}`;
      return `<button type="button" class="btn btn-sm"${idAttr} data-lang-btn="1" data-lang-mode="toggle" data-lang-next="${escLocal(other.code)}" title="${escLocal(title)}" aria-label="${escLocal(ariaLabel)}">${escLocal(other.shortBadge)}</button>`;
    }
    const panelId = `lang-menu-panel-${++langMenuSeq}`;
    const title = `语言 / Language: ${cur.autonym}`;
    const ariaLabel = `Language: ${cur.autonym}`;
    const itemsHTML = list.map((item) => {
      const selected = item.code === cur.code;
      return `<button type="button" class="action-menu-item" role="menuitemradio" aria-checked="${selected ? 'true' : 'false'}" data-lang-option="${escLocal(item.code)}">${selected ? '✓ ' : ''}${escLocal(item.autonym)}</button>`;
    }).join('');
    return `<div class="action-menu" data-lang-control="1"><button type="button" class="btn btn-sm"${idAttr} data-lang-btn="1" data-lang-mode="menu" aria-haspopup="menu" aria-expanded="false" aria-controls="${escLocal(panelId)}" title="${escLocal(title)}" aria-label="${escLocal(ariaLabel)}">${escLocal(cur.shortBadge)} ▾</button><div class="action-menu-panel" id="${escLocal(panelId)}" data-lang-menu="1" role="menu" hidden>${itemsHTML}</div></div>`;
  }

  function syncBoundLangSelects() {
    if (typeof document === 'undefined' || typeof document.querySelectorAll !== 'function') return;
    document.querySelectorAll('[data-ui-lang-select]').forEach((el) => {
      if (el.value !== activeLocale) el.value = activeLocale;
    });
  }

  /** @param {any} [root] */
  function bindLangControls(root) {
    closeLangMenu(false);
    const scope = root && typeof root.querySelectorAll === 'function'
      ? root
      : (typeof document !== 'undefined' && typeof document.querySelectorAll === 'function' ? document : null);
    if (!scope) return;
    scope.querySelectorAll('[data-lang-btn]').forEach((btn) => {
      const mode = typeof btn.getAttribute === 'function' ? btn.getAttribute('data-lang-mode') : '';
      if (mode === 'toggle') {
        btn.onclick = () => {
          const next = btn.getAttribute('data-lang-next');
          if (next) setUiLang(next);
        };
        return;
      }
      if (mode === 'menu') {
        const panelId = typeof btn.getAttribute === 'function' ? btn.getAttribute('aria-controls') : '';
        const menu = typeof btn.closest === 'function' ? btn.closest('[data-lang-control]') : (btn.parentElement || null);
        const panel = (panelId && typeof document !== 'undefined' && typeof document.getElementById === 'function'
          ? document.getElementById(panelId)
          : null) || (menu && typeof menu.querySelector === 'function' ? menu.querySelector('[data-lang-menu]') : null);
        if (!panel) return;
        btn.onclick = () => {
          toggleLangMenu(menu, btn, panel);
        };
        if (typeof panel.querySelectorAll === 'function') {
          panel.querySelectorAll('[data-lang-option]').forEach((opt) => {
            opt.onclick = (ev) => {
              if (ev && typeof ev.stopPropagation === 'function') ev.stopPropagation();
              const next = typeof opt.getAttribute === 'function' ? opt.getAttribute('data-lang-option') : '';
              closeLangMenu(false);
              if (next) setUiLang(next);
            };
          });
        }
      }
    });
    scope.querySelectorAll('[data-ui-lang-select]').forEach((sel) => {
      if (sel.value !== activeLocale) sel.value = activeLocale;
      sel.onchange = () => {
        setUiLang(sel.value);
      };
    });
  }

  /**
   * @param {string} code
   * @param {{ fromNative?: boolean, persist?: boolean, rerender?: boolean, forceRerender?: boolean, notifyNative?: boolean }} [opts]
   * @returns {string}
   */
  function setUiLang(code, opts) {
    const options = opts && typeof opts === 'object' ? opts : {};
    const next = isSupported(code) ? String(code).trim() : DEFAULT_LOCALE;
    const changed = next !== activeLocale;
    activeLocale = next;
    if (options.persist !== false) {
      persistUiLang(next);
    }
    syncDocumentLang(next);
    if (!options.fromNative && (changed || options.notifyNative === true)) {
      notifyNativeUiLang(next);
    }
    closeLangMenu(false);
    if (options.rerender !== false && (changed || options.forceRerender === true)) {
      syncBoundLangSelects();
      if (MA && MA.core && typeof MA.core.route === 'function') {
        void MA.core.route({ reuseAuth: true });
      }
    }
    return activeLocale;
  }

  // 1. Register built-in source locale first.
  registerLocale({
    code: DEFAULT_LOCALE,
    autonym: '简体中文',
    shortBadge: '中',
    dateLocale: 'zh-CN',
    readerLocale: 'zh-Hans',
    isSourceLocale: true,
  });

  // 2. Drain pre-boot registrations/extensions queued before this shard loaded
  //    (process registrations before extensions so lexicographical shard order never matters).
  const queued = MA && MA.i18n && Array.isArray(MA.i18n._pending) ? MA.i18n._pending.splice(0) : [];
  for (let i = 0; i < queued.length; i += 1) {
    const op = queued[i];
    if (op && op.kind === 'register' && op.meta) {
      registerLocale(op.meta, op.dictLoader, op.errorDictLoader);
    }
  }
  for (let i = 0; i < queued.length; i += 1) {
    const op = queued[i];
    if (op && op.kind === 'extend' && op.code) {
      extendLocale(op.code, op.dictOrLoader, op.errorDictOrLoader);
    }
  }

  // 3. Resolve initial active locale and sync <html lang>.
  activeLocale = resolveInitialUiLang();
  syncDocumentLang(activeLocale);

  // 4. Bind cross-tab storage listener & Android native host callback.
  if (typeof window !== 'undefined') {
    window.__MA_SET_LANG__ = (code) => setUiLang(code, { fromNative: true });
    window.__fk115SetUiLangFromNative = window.__MA_SET_LANG__;
    if (typeof window.addEventListener === 'function') {
      window.addEventListener('storage', (ev) => {
        if (!ev || !ev.key || ev.key === UI_LANG_KEY) {
          const next = readStoredUiLang() || DEFAULT_LOCALE;
          if (next !== activeLocale) {
            setUiLang(next, { persist: false, fromNative: true, rerender: true });
          }
        }
      });
      window.addEventListener('pageshow', () => {
        const nativeLang = readNativeUiLang();
        if (nativeLang && readStoredUiLang() !== nativeLang) {
          persistUiLang(nativeLang);
        }
        const next = nativeLang || readStoredUiLang() || DEFAULT_LOCALE;
        if (next !== activeLocale) {
          setUiLang(next, { persist: false, fromNative: true, rerender: true });
        }
      });
    }
  }

  // <shard-exports>
  Object.assign(MA.i18n, {
    locales,
    byCode,
    registerLocale,
    extendLocale,
    listLocales,
    getLocaleMeta,
    isSupported,
    getUiLang,
    setUiLang,
    t,
    translateApiError,
    localizeCallbackMessage,
    formatDate,
    closeLangMenu,
    renderLangControlHTML,
    bindLangControls,
  });
  // </shard-exports>
})(window.__MA_INTERNAL__);
