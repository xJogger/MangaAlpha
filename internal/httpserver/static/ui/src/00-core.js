// INVARIANT(§6.1, §6.2)

(function () {
  'use strict';

  /** @type {MAI18nPendingOp[]} */
  const pendingI18nOps = [];
  /** @type {MangaAlphaInternal} */
  const MA = (window.__MA_INTERNAL__ = {
    state: /** @type {any} */ (null), core: /** @type {any} */ ({}), shelf: /** @type {any} */ ({}), admin: /** @type {any} */ ({}),
    i18n: /** @type {any} */ ({
      locales: [], byCode: {}, _pending: pendingI18nOps,
      registerLocale: (meta, dictLoader, errorDictLoader) => { pendingI18nOps.push({ kind: 'register', meta, dictLoader, errorDictLoader }); },
      extendLocale: (code, dictOrLoader, errorDictOrLoader) => { pendingI18nOps.push({ kind: 'extend', code, dictOrLoader, errorDictOrLoader }); },
      t: (k, v) => (k == null ? '' : String(k).replace(/^[^\u0004]*\u0004/, '').replace(/\{([a-zA-Z0-9_]+)\}/g, (m, n) => (v && Object.prototype.hasOwnProperty.call(v, n) && v[n] != null ? String(v[n]) : m))),
    }),
  });

  // <shard-imports>
  // Lazy forward-reference bridges to later self-contained shards (resolved at call time).
  /** @type {MAShelfNamespace['alignHomeGridElement']} */
  const alignHomeGridElement = (...args) => MA.shelf.alignHomeGridElement(...args);
  /** @type {MAShelfNamespace['recordShelfAnchor']} */
  const recordShelfAnchor = (...args) => MA.shelf.recordShelfAnchor(...args);
  /** @type {MAShelfNamespace['bumpCoverVersion']} */
  const bumpCoverVersion = (...args) => MA.shelf.bumpCoverVersion(...args);
  /** @type {MAShelfNamespace['coverThumbURL']} */
  const coverThumbURL = (...args) => MA.shelf.coverThumbURL(...args);
  /** @type {MAShelfNamespace['currentUserId']} */
  const currentUserId = (...args) => MA.shelf.currentUserId(...args);
  /** @type {MAShelfNamespace['syncCatalogRevision']} */
  const syncCatalogRevision = (...args) => MA.shelf.syncCatalogRevision(...args);
  /** @type {MACoreNamespace['androidSettingsLink']} */
  const androidSettingsLink = (...args) => MA.core.androidSettingsLink(...args);
  /** @type {MACoreNamespace['isAndroidClient']} */
  const isAndroidClient = (...args) => MA.core.isAndroidClient(...args);
  /** @type {MACoreNamespace['isAndroidLocalClient']} */
  const isAndroidLocalClient = (...args) => MA.core.isAndroidLocalClient(...args);
  /** @type {MACoreNamespace['clearProtectedDom']} */
  const clearProtectedDom = (...args) => MA.core.clearProtectedDom(...args);
  /** @type {MACoreNamespace['handleVisibilityAuthCheck']} */
  const handleVisibilityAuthCheck = (...args) => MA.core.handleVisibilityAuthCheck(...args);
  /** @type {MAShelfNamespace['pendingSeriesCardOverlay']} */
  const pendingSeriesCardOverlay = (...args) => MA.shelf.pendingSeriesCardOverlay(...args);
  /** @type {MAShelfNamespace['replayPendingProgressQueue']} */
  const replayPendingProgressQueue = (...args) => MA.shelf.replayPendingProgressQueue(...args);
  /** @type {MACoreNamespace['resolveAuthTimeoutMs']} */
  const resolveAuthTimeoutMs = (...args) => MA.core.resolveAuthTimeoutMs(...args);
  /** @type {MACoreNamespace['route']} */
  const route = (...args) => MA.core.route(...args);
  /** @type {MAShelfNamespace['syncPendingProgressBadgesInDom']} */
  const syncPendingProgressBadgesInDom = (...args) => MA.shelf.syncPendingProgressBadgesInDom(...args);
  /** @type {MACoreNamespace['unmaskApp']} */
  const unmaskApp = (...args) => MA.core.unmaskApp(...args);
  /** @type {MACoreNamespace['withRequestTimeout']} */
  const withRequestTimeout = (...args) => MA.core.withRequestTimeout(...args);
  // </shard-imports>

  if (typeof navigator !== 'undefined' && navigator.serviceWorker && typeof navigator.serviceWorker.getRegistrations === 'function') {
    navigator.serviceWorker.getRegistrations().then((regs) => {
      regs.forEach((r) => {
        const update = typeof r.update === 'function' ? r.update() : Promise.reject();
        Promise.resolve(update).catch(() => r.unregister().catch(() => {}));
      });
    }).catch(() => {});
  }

  const THEME_MODE_KEY = 'fk115_theme_mode';
  const darkMediaQuery = window.matchMedia ? window.matchMedia('(prefers-color-scheme: dark)') : null;

  // Per-user web UI display preferences, stored in Komga client settings under
  // the existing webui.* namespace so they travel across devices.
  // `type: 'int'` entries are bounded counts; `type: 'bool'` entries are toggles
  // stored as "0"/"1"; `type: 'enum'` entries validate against `values`.
  const DISPLAY_PREFS = {
    shelfPageSize: { key: 'webui.shelf.pageSize', type: 'int', def: 36, min: 12, max: 120 },
    shelfInfiniteScroll: { key: 'webui.shelf.infiniteScroll', type: 'bool', def: false, toastOn: '已开启无限滚动浏览', toastOff: '已切换为分页浏览' },
    shelfExpandAdvanced: { key: 'webui.shelf.expandAdvanced', type: 'bool', def: false, toastOn: '已开启宽屏默认展开书架高级筛选', toastOff: '已关闭宽屏默认展开书架高级筛选' },
    homeContinueSize: { key: 'webui.home.continueSize', type: 'int', def: 8, min: 4, max: 24, allowZero: true },
    homeUpdatedSize: { key: 'webui.home.updatedSize', type: 'int', def: 18, min: 4, max: 36, allowZero: true },
    homeAddedSize: { key: 'webui.home.addedSize', type: 'int', def: 12, min: 4, max: 36, allowZero: true },
    seriesBooksView: { key: 'webui.series.booksView', type: 'enum', values: ['list', 'cover'], def: 'list' },
    coverFit: { key: 'webui.ui.coverFit', type: 'enum', values: ['cover', 'contain'], def: 'cover' },
  };
  const CARD_SIZE_KEY = 'fk115_card_size';
  const CARD_SIZE_VALUES = ['compact', 'standard', 'large'];
  const CARD_SIZE_LABELS = { compact: '紧凑', standard: '标准', large: '宽松' };
  function normalizeCardSize(raw) {
    const text = String(raw == null ? '' : raw).trim().toLowerCase();
    return CARD_SIZE_VALUES.includes(text) ? text : 'standard';
  }
  function readStoredCardSize() {
    try { return normalizeCardSize(localStorage.getItem(CARD_SIZE_KEY)); } catch (_) { return 'standard'; }
  }
  function applyCoverFit(mode) {
    const effective = mode === 'contain' ? 'contain' : 'cover';
    const root = typeof document !== 'undefined' ? document.documentElement : null;
    if (!root) return effective;
    if (effective === 'contain') {
      if (root.dataset) root.dataset.coverFit = 'contain';
      else if (typeof root.setAttribute === 'function') root.setAttribute('data-cover-fit', 'contain');
    } else if (root.dataset) delete root.dataset.coverFit;
    else if (typeof root.removeAttribute === 'function') root.removeAttribute('data-cover-fit');
    return effective;
  }
  function normalizeDisplayPref(spec, raw) {
    if (spec.type === 'bool') {
      if (raw === true || raw === 1) return true;
      const text = String(raw == null ? '' : raw).trim().toLowerCase();
      return text === '1' || text === 'true' || text === 'on' || text === 'yes';
    }
    if (spec.type === 'enum') {
      const text = String(raw == null ? '' : raw).trim().toLowerCase();
      return Array.isArray(spec.values) && spec.values.includes(text) ? text : spec.def;
    }
    const n = Number.parseInt(raw, 10);
    if (!Number.isFinite(n)) return spec.def;
    if (spec.type === 'int' && spec.allowZero && n === 0) return 0;
    return Math.min(spec.max, Math.max(spec.min, n));
  }
  function serializeDisplayPref(spec, value) { return spec.type === 'bool' ? (value ? '1' : '0') : String(value); }
  function defaultDisplayPrefs() {
    const out = {};
    for (const [name, spec] of Object.entries(DISPLAY_PREFS)) out[name] = spec.def;
    return out;
  }
  function displayPrefStorageKey(userId, name) { return `fk115_display.${userId}.${name}`; }
  function readLocalDisplayPrefs(userId) {
    const out = defaultDisplayPrefs();
    if (!userId) return out;
    for (const [name, spec] of Object.entries(DISPLAY_PREFS)) {
      try {
        const raw = localStorage.getItem(displayPrefStorageKey(userId, name));
        if (raw != null && raw !== '') out[name] = normalizeDisplayPref(spec, raw);
      } catch (_) {}
    }
    return out;
  }

  /** @type {MAState} */
  const state = {
    auth: {
      claimed: true, authenticated: false, userId: '', username: '', role: '', isAdmin: false,
      allowNsfw: false, showNsfw: false, allLibraries: false, authorizedLibrariesCount: 0,
      hasHiddenLibraries: false, version: '', codename: '', codenameQuote: '',
    },
    themeMode: localStorage.getItem(THEME_MODE_KEY) || 'auto',
    theme: 'dark',
    cardSize: readStoredCardSize(),
    displayPrefs: defaultDisplayPrefs(),
    displayPrefsUserId: '',
    seriesBooksViewOverride: { seriesId: '', mode: '' },
    seriesBooks: null,
    bookCoverObserver: null,
    libraries: [],
    librariesScopeKey: '',
    taxonomies: { loaded: false, key: '', genres: [], tags: [], publishers: [] },
    routeSeq: 0,
    pollTimer: null,
    pollFn: null,
    pollRun: null,
    pollSeq: null,
    pollToken: 0,
    pollInFlight: false,
    pollInFlightToken: 0,
    coverVer: 0,
    coverVerUserId: '',
    catalogRev: null,
    catalogRevUserId: '',
    authCheckedAt: 0,
    adminTab: 'overview',
    bgmProxyProbeHTML: '',
    updateStatus: null,
    selfUpdateTracker: null,
    extSourceNames: {},
    extMetaGuideOpen: false,
    extMetaRepoDraft: null,
    extMetaBatchSubmitting: false,
    extMetaExportDraft: null,
    shelfObserver: null,
    shelfResizeCleanup: null,
    shelfAbort: null,
    activeActionMenu: null,
  };
  if (typeof MA === 'object' && MA) MA.state = state;

  function isAdminUser() {
    return Boolean(state.auth && (state.auth.isAdmin === true || (state.auth.isAdmin === undefined && state.auth.role === 'admin')));
  }

  function resetDisplayPrefs() {
    state.displayPrefs = defaultDisplayPrefs();
    state.displayPrefsUserId = '';
    state.seriesBooksViewOverride = { seriesId: '', mode: '' };
    applyCoverFit('cover');
  }

  function getCardSize() {
    return normalizeCardSize(state && state.cardSize ? state.cardSize : readStoredCardSize());
  }

  function applyCardSize(size = getCardSize()) {
    const next = normalizeCardSize(size);
    if (state) state.cardSize = next;
    const root = typeof document !== 'undefined' ? document.documentElement : null;
    if (root) {
      if (next === 'standard') {
        if (root.dataset) delete root.dataset.cardSize;
        else if (typeof root.removeAttribute === 'function') root.removeAttribute('data-card-size');
      } else if (root.dataset) {
        root.dataset.cardSize = next;
      } else if (typeof root.setAttribute === 'function') {
        root.setAttribute('data-card-size', next);
      }
    }
    return next;
  }

  function syncCardSizeControls() {
    if (typeof document === 'undefined' || typeof document.querySelectorAll !== 'function') return;
    const current = getCardSize();
    document.querySelectorAll('[data-card-size-select]').forEach((el) => {
      if (el.value !== current) el.value = current;
    });
  }

  function setCardSize(raw, { persist = true, silent = false } = {}) {
    const _t = (k, v = undefined) => (typeof MA === 'object' && MA && MA.i18n && typeof MA.i18n.t === 'function' ? MA.i18n.t(k, v) : (k == null ? '' : String(k)).replace(/\{(\w+)\}/g, (m, n) => (v && Object.prototype.hasOwnProperty.call(v, n) && v[n] != null ? String(v[n]) : m)));
    const next = applyCardSize(raw);
    if (persist) {
      try { localStorage.setItem(CARD_SIZE_KEY, next); } catch (_) {}
    }
    syncCardSizeControls();
    if (typeof document !== 'undefined' && typeof document.querySelectorAll === 'function' && typeof alignHomeGridElement === 'function') {
      document.querySelectorAll('[data-home-grid="poster"]').forEach((grid) => alignHomeGridElement(grid));
    }
    if (!silent && typeof toast === 'function') {
      toast(_t('封面卡片大小已切换为：{size}', { size: CARD_SIZE_LABELS[next] ? _t(CARD_SIZE_LABELS[next]) : next }));
    }
    return next;
  }

  // Tear down both the infinite-scroll observer and any in-flight shelf request.
  // Called on every route change so a stale page response can never render over
  // the new view (and can never trigger a global 401 redirect after navigation).
  function teardownShelfObserver() {
    state.shelfOverlayCleanup?.();
    state.shelfOverlayCleanup = null;
    state.shelfResizeCleanup?.();
    state.shelfResizeCleanup = null;
    if (state.shelfObserver) {
      try { state.shelfObserver.disconnect(); } catch (_) {}
      state.shelfObserver = null;
    }
    if (state.bookCoverObserver) {
      try { state.bookCoverObserver.disconnect(); } catch (_) {}
      state.bookCoverObserver = null;
    }
    if (state.shelfAbort) {
      try { state.shelfAbort.abort(); } catch (_) {}
      state.shelfAbort = null;
    }
    state.shelfRefreshAbort?.abort();
    state.shelfRefreshAbort = null;
    state.shelfView = null;
  }

  // AbortController errors are expected control flow (route/filter changed), not
  // user-facing failures, so callers must swallow them instead of rendering a
  // "load failed" banner over the view that replaced them.
  function isAbortError(err) {
    return Boolean(err && (err.name === 'AbortError' || err.code === 20));
  }

  function displayPref(name) {
    const spec = DISPLAY_PREFS[name];
    if (spec.type === 'bool') return Boolean(state.displayPrefs[name]);
    if (spec.type === 'enum') return normalizeDisplayPref(spec, state.displayPrefs[name]);
    const raw = state.displayPrefs[name];
    const n = Number.isFinite(raw) ? raw : spec.def;
    return normalizeDisplayPref(spec, n);
  }

  async function ensureDisplayPrefs() {
    const uid = (state.auth && state.auth.userId) || '';
    if (!uid) {
      resetDisplayPrefs();
      return;
    }
    if (state.displayPrefsUserId === uid) return;
    const local = readLocalDisplayPrefs(uid);
    const initial = { ...local };
    state.displayPrefs = local;
    state.displayPrefsUserId = uid;
    applyCoverFit(displayPref('coverFit'));
    try {
      const res = await api('/api/v1/client-settings/user/list', {
        headers: { 'X-FK115-User-Id': uid },
      });
      if (((state.auth && state.auth.userId) || '') !== uid || state.displayPrefs !== local) return;
      const next = defaultDisplayPrefs();
      for (const [name, spec] of Object.entries(DISPLAY_PREFS)) {
        if (local[name] !== initial[name]) {
          next[name] = local[name];
          continue;
        }
        const item = res && res[spec.key];
        const storageKey = displayPrefStorageKey(uid, name);
        if (item && item.value != null && item.value !== '') {
          const value = normalizeDisplayPref(spec, item.value);
          next[name] = value;
          try { localStorage.setItem(storageKey, serializeDisplayPref(spec, value)); } catch (_) {}
        } else {
          try { localStorage.removeItem(storageKey); } catch (_) {}
        }
      }
      state.displayPrefs = next;
      const changed = (name) => next[name] !== local[name];
      if (changed('coverFit')) applyCoverFit(next.coverFit);
      if (changed('seriesBooksView')) state.seriesBooks?.refreshDisplayPrefs?.();
      const path = location.pathname;
      if ((path === '/' && ['homeContinueSize', 'homeUpdatedSize', 'homeAddedSize'].some(changed)) ||
          ((path === '/libraries' || path.startsWith('/libraries/')) && ['shelfPageSize', 'shelfInfiniteScroll', 'shelfExpandAdvanced'].some(changed))) {
        void route({ reuseAuth: true });
      }
      if (path === '/account' || path === '/account/') {
        document.querySelectorAll('[data-display-pref]').forEach((input) => {
          const name = input.getAttribute('data-display-pref');
          if (!changed(name)) return;
          if (DISPLAY_PREFS[name].type === 'bool') input.checked = next[name];
          else input.value = String(next[name]);
        });
      }
    } catch (_) {
      // A failed read must not block the shelf; per-user cached or default values stay in use.
    }
  }

  async function saveDisplayPref(name, raw) {
    const uid = (state.auth && state.auth.userId) || '';
    const spec = DISPLAY_PREFS[name];
    const value = normalizeDisplayPref(spec, raw);
    await api('/api/v1/client-settings/user', {
      method: 'PATCH',
      body: { [spec.key]: { value: serializeDisplayPref(spec, value) } },
    });
    if (((state.auth && state.auth.userId) || '') === uid) {
      state.displayPrefs[name] = value;
      if (name === 'coverFit') applyCoverFit(value);
      if (uid) {
        try { localStorage.setItem(displayPrefStorageKey(uid, name), serializeDisplayPref(spec, value)); } catch (_) {}
      }
    }
    return value;
  }

  const DISPLAY_PREF_ENUM_LABELS = {
    seriesBooksView: { list: '列表模式', cover: '封面模式' },
    coverFit: { cover: '裁剪铺满', contain: '完整显示不裁切' },
  };

  function displayPrefSelectHTML(name, label, values, unit = '') {
    const _t = (k, v = undefined) => (typeof MA === 'object' && MA && MA.i18n && typeof MA.i18n.t === 'function' ? MA.i18n.t(k, v) : (k == null ? '' : String(k)).replace(/\{(\w+)\}/g, (m, n) => (v && Object.prototype.hasOwnProperty.call(v, n) && v[n] != null ? String(v[n]) : m)));
    const spec = DISPLAY_PREFS[name];
    const current = displayPref(name);
    const id = `disp-pref-${name}`;
    if (spec && spec.type === 'enum') {
      const labelsMap = DISPLAY_PREF_ENUM_LABELS[name] || {};
      const entries = Array.isArray(values) && values.length > 0 ? values : (spec.values || []);
      return `<div class="pref-field">
        <label for="${esc(id)}">${esc(label)}</label>
        <select id="${esc(id)}" data-display-pref="${esc(name)}">
          ${entries.map((entry) => {
            const val = (entry && typeof entry === 'object') ? entry.value : entry;
            const rawText = (entry && typeof entry === 'object') ? entry.label : (labelsMap[val] || String(val));
            const text = (entry && typeof entry === 'object') || labelsMap[val] ? _t(rawText) : rawText;
            return `<option value="${esc(val)}" ${val === current ? 'selected' : ''}>${esc(text)}</option>`;
          }).join('')}
        </select>
      </div>`;
    }
    const options = values.slice();
    if (!options.includes(current)) options.push(current);
    options.sort((a, b) => a - b);
    return `<div class="pref-field">
      <label for="${esc(id)}">${esc(label)}</label>
      <select id="${esc(id)}" data-display-pref="${esc(name)}">
        ${options.map((value) => {
          const text = (spec && spec.allowZero && value === 0)
            ? _t('关闭')
            : (!unit ? _t('{n} 项', { n: value }) : `${value} ${_t(unit)}`);
          return `<option value="${value}" ${value === current ? 'selected' : ''}>${esc(text)}</option>`;
        }).join('')}
      </select>
    </div>`;
  }

  function displayPrefSwitchHTML(name, label, hint) {
    const id = `disp-pref-${name}`;
    return `<label class="pref-toggle" for="${esc(id)}">
      <span class="pref-toggle-text">
        <strong>${esc(label)}</strong>
        <span>${esc(hint)}</span>
      </span>
      <span class="switch">
        <input type="checkbox" id="${esc(id)}" data-display-pref="${esc(name)}" ${displayPref(name) ? 'checked' : ''}>
        <span class="switch-track" aria-hidden="true"></span>
      </span>
    </label>`;
  }

  function bindDisplayPrefControls(root) {
    const _t = (k, v = undefined) => (typeof MA === 'object' && MA && MA.i18n && typeof MA.i18n.t === 'function' ? MA.i18n.t(k, v) : (k == null ? '' : String(k)).replace(/\{(\w+)\}/g, (m, n) => (v && Object.prototype.hasOwnProperty.call(v, n) && v[n] != null ? String(v[n]) : m)));
    root.querySelectorAll('[data-display-pref]').forEach((control) => {
      control.onchange = async () => {
        const name = control.getAttribute('data-display-pref');
        const spec = DISPLAY_PREFS[name];
        const previous = displayPref(name);
        const raw = control.type === 'checkbox' ? (control.checked ? '1' : '0') : control.value;
        control.disabled = true;
        try {
          const saved = await saveDisplayPref(name, raw);
          if (spec.type === 'bool') {
            toast(saved ? (spec.toastOn ? _t(spec.toastOn) : _t('已开启该显示偏好')) : (spec.toastOff ? _t(spec.toastOff) : _t('已关闭该显示偏好')));
          } else if (spec.type === 'enum') {
            const labelsMap = DISPLAY_PREF_ENUM_LABELS[name] || {};
            toast(_t('已保存显示偏好：{val}', { val: labelsMap[saved] ? _t(labelsMap[saved]) : String(saved) }));
          } else if (spec.type === 'int' && spec.allowZero && saved === 0) {
            toast(_t('已保存显示偏好：关闭'));
          } else {
            toast(_t('已保存显示偏好：{n} 项', { n: saved }));
          }
        } catch (err) {
          if (control.type === 'checkbox') control.checked = Boolean(previous);
          else control.value = String(previous);
          toast(err.message, 'error');
        } finally {
          control.disabled = false;
        }
      };
    });
    root.querySelectorAll('[data-card-size-select]').forEach((control) => {
      control.onchange = () => {
        setCardSize(control.value);
      };
    });
  }

  function displayPrefCardHTML() {
    const _t = (k, v = undefined) => (typeof MA === 'object' && MA && MA.i18n && typeof MA.i18n.t === 'function' ? MA.i18n.t(k, v) : (k == null ? '' : String(k)).replace(/\{(\w+)\}/g, (m, n) => (v && Object.prototype.hasOwnProperty.call(v, n) && v[n] != null ? String(v[n]) : m)));
    const currentCardSize = getCardSize();
    const prefCardHint = esc(_t('这些偏好会保存到当前账号（Komga client settings 的 {ns} 命名空间），换设备登录同样生效；浏览器只保留一份本地缓存用于首屏加速。', { ns: '__NS__' }))
      .replace('__NS__', '<code>webui.*</code>');
    return `<div class="card">
      <h3>${esc(_t('网页显示偏好（仅当前账号）'))}</h3>
      <p class="card-hint" style="margin-top:0">${prefCardHint}</p>
      <div class="pref-grid">
        ${displayPrefSelectHTML('shelfPageSize', _t('书架每页数量'), [24, 36, 48, 60, 96])}
        ${displayPrefSelectHTML('homeContinueSize', _t('首页「继续阅读」'), [0, 4, 8, 12, 18, 24])}
        ${displayPrefSelectHTML('homeUpdatedSize', _t('首页「最近更新」'), [0, 8, 12, 18, 24, 36])}
        ${displayPrefSelectHTML('homeAddedSize', _t('首页「最新入库」'), [0, 8, 12, 18, 24, 36])}
        ${displayPrefSelectHTML('seriesBooksView', _t('系列默认卷视图'), [
          { value: 'list', label: _t('列表模式') },
          { value: 'cover', label: _t('封面模式') },
        ])}
        ${displayPrefSelectHTML('coverFit', _t('书架封面显示'), [
          { value: 'cover', label: _t('裁剪铺满') },
          { value: 'contain', label: _t('完整显示不裁切') },
        ])}
        <div class="pref-field">
          <label for="disp-pref-cardSize">${esc(_t('封面卡片大小（仅当前浏览器）'))}</label>
          <select id="disp-pref-cardSize" data-card-size-select>
            ${CARD_SIZE_VALUES.map((val) => `<option value="${esc(val)}" ${val === currentCardSize ? 'selected' : ''}>${esc(_t(CARD_SIZE_LABELS[val]))}</option>`).join('')}
          </select>
        </div>
      </div>
      ${displayPrefSwitchHTML('shelfInfiniteScroll', _t('书架无限滚动'), _t('不显示分页按钮，滚动到列表底部时自动加载下一页；仅影响网页端的书架与浏览书库。'))}
      ${displayPrefSwitchHTML('shelfExpandAdvanced', _t('宽屏默认展开书架高级筛选'), _t('桌面/平板宽屏（> 780px）默认展开书架高级筛选面板，手机竖屏仍自动折叠。'))}
    </div>`;
  }

  async function copyTextSafeGlobal(txt) {
    if (navigator.clipboard && window.isSecureContext) {
      try { await navigator.clipboard.writeText(txt); return true; } catch (_) {}
    }
    const ta = document.createElement('textarea');
    ta.value = txt;
    ta.setAttribute('readonly', '');
    ta.style.position = 'fixed';
    ta.style.left = '-9999px';
    document.body.appendChild(ta);
    ta.select();
    let ok = false;
    try { ok = document.execCommand('copy'); } catch (_) {}
    document.body.removeChild(ta);
    return ok;
  }

  function resolveEffectiveTheme(mode) {
    if (mode === 'light' || mode === 'dark') return mode;
    return darkMediaQuery && darkMediaQuery.matches ? 'dark' : 'light';
  }

  function themeButtonLabel(mode) {
    const _t = typeof MA === 'object' && MA && MA.i18n && typeof MA.i18n.t === 'function' ? MA.i18n.t : (k) => String(k);
    if (mode === 'light') return _t('☀ 日间');
    if (mode === 'dark') return _t('☾ 夜间');
    return _t('◐ 自动');
  }

  function themeButtonTitle(mode) {
    const _t = typeof MA === 'object' && MA && MA.i18n && typeof MA.i18n.t === 'function' ? MA.i18n.t : (k) => String(k);
    if (mode === 'light') return _t('当前：固定日间模式（点击切换为夜间）');
    if (mode === 'dark') return _t('当前：固定夜间模式（点击切换为自动跟随系统）');
    return _t('当前：自动跟随系统日夜模式（点击切换为日间）');
  }

  function nextThemeMode(mode) {
    if (mode === 'auto') return 'light';
    if (mode === 'light') return 'dark';
    return 'auto';
  }

  function brandIconURL(theme) {
    return theme === 'dark' ? '/ui/mangaalpha-icon-dark.png' : '/ui/mangaalpha-icon.png';
  }

  function syncBrandIcons() {
    const src = brandIconURL(state.theme);
    const fav = document.getElementById('app-favicon') || document.querySelector('link[rel="icon"]');
    if (fav && fav.getAttribute('href') !== src) {
      fav.setAttribute('href', src);
    }
    document.querySelectorAll('img.brand-mark').forEach((img) => {
      if (img.getAttribute('src') !== src) img.setAttribute('src', src);
    });
  }

  function syncThemeButtons() {
    document.querySelectorAll('[data-theme-btn]').forEach((btn) => {
      btn.textContent = themeButtonLabel(state.themeMode);
      btn.title = themeButtonTitle(state.themeMode);
    });
  }

  function syncAndroidSystemBars() {
    try {
      if (window.FK115AndroidBridge && typeof window.FK115AndroidBridge.setSystemBarTheme === 'function') {
        const isLight = state.theme === 'light';
        window.FK115AndroidBridge.setSystemBarTheme(isLight ? '#f4f6fa' : '#0f1117', isLight);
      }
    } catch (_) {}
  }

  function setThemeMode(mode) {
    state.themeMode = (mode === 'light' || mode === 'dark') ? mode : 'auto';
    state.theme = resolveEffectiveTheme(state.themeMode);
    document.documentElement.setAttribute('data-theme', state.theme);
    localStorage.setItem(THEME_MODE_KEY, state.themeMode);
    syncThemeButtons();
    syncBrandIcons();
    syncAndroidSystemBars();
  }

  if (darkMediaQuery) {
    const onSysChange = () => {
      if (state.themeMode === 'auto') {
        state.theme = resolveEffectiveTheme('auto');
        document.documentElement.setAttribute('data-theme', state.theme);
        syncBrandIcons();
        syncAndroidSystemBars();
      }
    };
    if (typeof darkMediaQuery.addEventListener === 'function') {
      darkMediaQuery.addEventListener('change', onSysChange);
    } else if (typeof darkMediaQuery.addListener === 'function') {
      darkMediaQuery.addListener(onSysChange);
    }
  }
  window.addEventListener('storage', (ev) => {
    if (!ev.key || ev.key === THEME_MODE_KEY) {
      const m = localStorage.getItem(THEME_MODE_KEY) || 'auto';
      state.themeMode = (m === 'light' || m === 'dark') ? m : 'auto';
      state.theme = resolveEffectiveTheme(state.themeMode);
      document.documentElement.setAttribute('data-theme', state.theme);
      syncThemeButtons();
      syncBrandIcons();
      syncAndroidSystemBars();
    }
    if (!ev.key || ev.key === CARD_SIZE_KEY) {
      applyCardSize(readStoredCardSize());
      syncCardSizeControls();
      if (typeof document !== 'undefined' && typeof document.querySelectorAll === 'function' && typeof alignHomeGridElement === 'function') {
        document.querySelectorAll('[data-home-grid="poster"]').forEach((grid) => alignHomeGridElement(grid));
      }
    }
    if (!ev.key || ev.key.startsWith('fk115_reader_pending_progress_v1:')) {
      if (typeof syncPendingProgressBadgesInDom === 'function') syncPendingProgressBadgesInDom();
      if (typeof replayPendingProgressQueue === 'function') void replayPendingProgressQueue();
    }
    const uidForCover = state.auth && state.auth.authenticated ? (state.auth.userId || '') : '';
    const coverVerKey = uidForCover ? `fk115_cover_ver_${uidForCover}` : '';
    if (coverVerKey && (!ev.key || ev.key === coverVerKey)) {
      const nextVer = Number(localStorage.getItem(coverVerKey)) || 0;
      if (nextVer > (state.coverVer || 0)) {
        state.coverVer = nextVer;
        state.coverVerUserId = uidForCover;
      }
    }
  });
  window.addEventListener('online', () => {
    if (typeof replayPendingProgressQueue === 'function') void replayPendingProgressQueue();
  });
  setThemeMode(state.themeMode);
  applyCardSize(state.cardSize);

  // Sync visualViewport height into --vvh and track mobile keyboard focus to prevent
  // Android WebView (e.g. Mihon) vertical layout oscillations while typing.
  function isEditableInput(el) {
    if (!el || !el.tagName) return false;
    if (el.tagName === 'TEXTAREA') return !el.readOnly && !el.disabled;
    if (el.tagName === 'INPUT') {
      const t = (el.type || 'text').toLowerCase();
      if (['button', 'checkbox', 'radio', 'submit', 'reset', 'file', 'hidden', 'range', 'color'].includes(t)) return false;
      return !el.readOnly && !el.disabled;
    }
    return !!el.isContentEditable;
  }

  function focusIfDesktop(el) {
    if (!el) return;
    if (window.matchMedia && window.matchMedia('(pointer: fine)').matches) {
      el.focus();
    }
  }

  (() => {
    let lastVVH = 0;
    let vvRaf = 0;
    const syncVVH = () => {
      vvRaf = 0;
      const h = Math.round((window.visualViewport ? window.visualViewport.height : window.innerHeight) || 0);
      if (h > 0 && Math.abs(h - lastVVH) >= 1) {
        lastVVH = h;
        document.documentElement.style.setProperty('--vvh', `${h}px`);
      }
    };
    const scheduleVVH = () => {
      if (!vvRaf) vvRaf = window.requestAnimationFrame(syncVVH);
    };
    syncVVH();
    if (window.visualViewport) {
      window.visualViewport.addEventListener('resize', scheduleVVH, { passive: true });
    }
    window.addEventListener('resize', scheduleVVH, { passive: true });

    let blurTimer = null;
    document.addEventListener('focusin', (e) => {
      if (blurTimer) {
        clearTimeout(blurTimer);
        blurTimer = null;
      }
      if (isEditableInput(e.target)) {
        document.documentElement.classList.add('kb-typing');
        scheduleVVH();
      } else {
        document.documentElement.classList.remove('kb-typing');
      }
    });
    document.addEventListener('focusout', () => {
      if (blurTimer) clearTimeout(blurTimer);
      blurTimer = setTimeout(() => {
        blurTimer = null;
        if (!isEditableInput(document.activeElement)) {
          document.documentElement.classList.remove('kb-typing');
        }
        scheduleVVH();
      }, 120);
    });
  })();

  function esc(val) {
    if (val === null || val === undefined) return '';
    return String(val)
      .replace(/&/g, '&amp;')
      .replace(/</g, '&lt;')
      .replace(/>/g, '&gt;')
      .replace(/"/g, '&quot;')
      .replace(/'/g, '&#39;');
  }

  const RAW_HTML_SYM = Symbol('MA.rawHtml');

  /** @param {any} trustedStr @returns {MARawHtml} */
  function rawHtml(trustedStr) {
    const value = String(trustedStr == null ? '' : trustedStr);
    return { [RAW_HTML_SYM]: true, value, toString() { return value; } };
  }

  function renderHtmlValue(val) {
    if (val == null || val === false) return '';
    if (typeof val === 'object' && val[RAW_HTML_SYM] === true) return val.value;
    if (Array.isArray(val)) {
      let out = '';
      for (let i = 0; i < val.length; i += 1) {
        out += renderHtmlValue(val[i]);
      }
      return out;
    }
    return esc(val);
  }

  /** @param {TemplateStringsArray} strings @param {...any} values @returns {string} */
  function html(strings, ...values) {
    let out = strings[0] || '';
    for (let i = 0; i < values.length; i += 1) {
      out += renderHtmlValue(values[i]) + (strings[i + 1] || '');
    }
    return out;
  }

  /** @type {AbortController | null} */
  let routeAbortController = null;
  /** @type {AbortController | null} */
  let modalAbortController = null;

  function getRouteSignal() {
    if (typeof AbortController !== 'function') return undefined;
    if (!routeAbortController || routeAbortController.signal.aborted) {
      routeAbortController = new AbortController();
    }
    return routeAbortController.signal;
  }

  function resetRouteAbortController() {
    if (routeAbortController) {
      try { routeAbortController.abort(); } catch (_) {}
    }
    routeAbortController = typeof AbortController === 'function' ? new AbortController() : null;
    return routeAbortController ? routeAbortController.signal : undefined;
  }

  function getModalSignal() {
    if (typeof AbortController !== 'function') return undefined;
    if (!modalAbortController || modalAbortController.signal.aborted) {
      modalAbortController = new AbortController();
    }
    return modalAbortController.signal;
  }

  function resetModalAbortController() {
    if (modalAbortController) { try { modalAbortController.abort(); } catch (_) {} }
    modalAbortController = typeof AbortController === 'function' ? new AbortController() : null;
    return modalAbortController ? modalAbortController.signal : undefined;
  }
  function safeRedirectTarget(raw) {
    const val = String(raw || '').trim();
    if (!val || !val.startsWith('/') || val.startsWith('//') || val.includes('\\') || /[\x00-\x1f\x7f]/.test(val)) return '/';
    return (val.startsWith('/login') || val.startsWith('/setup')) ? '/' : val;
  }
  function fmtBytes(n) {
    const v = Number(n || 0);
    if (!v || v < 1024) return `${v || 0} B`;
    let size = v;
    for (const u of ['KB', 'MB', 'GB', 'TB']) {
      size /= 1024;
      if (size < 1024 || u === 'TB') return `${size.toFixed(1)} ${u}`;
    }
    return `${v} B`;
  }
  function fmtMiB(n) {
    const mib = Number(n || 0) / (1024 * 1024);
    if (!mib) return '0.0 MiB';
    return mib < 1 ? `${mib.toFixed(2)} MiB` : `${mib.toFixed(1)} MiB`;
  }
  function bytesToMiBInput(rawBytes, fallbackMiB) {
    if (rawBytes == null || (typeof rawBytes === 'string' && !rawBytes.trim())) return String(fallbackMiB);
    const n = Number(rawBytes);
    if (!Number.isFinite(n) || n < 0) return String(fallbackMiB);
    return String(Math.round((n / (1024 * 1024)) * 100) / 100);
  }
  function mibInputToBytes(rawVal) {
    const num = parseFloat(String(rawVal || '').trim());
    return Number.isFinite(num) && num >= 0 ? String(Math.round(num * 1024 * 1024)) : null;
  }
  function fmtTime(iso) {
    if (typeof MA === 'object' && MA && MA.i18n && typeof MA.i18n.formatDate === 'function') return MA.i18n.formatDate(iso);
    if (!iso) return '—';
    const d = new Date(iso);
    return Number.isNaN(d.getTime()) ? String(iso) : d.toLocaleString('zh-CN', { hour12: false });
  }

  function fmtBgmCollectionType(t) {
    const _t = (k, v = undefined) => (typeof MA === 'object' && MA && MA.i18n && typeof MA.i18n.t === 'function' ? MA.i18n.t(k, v) : (k == null ? '' : String(k)).replace(/\{(\w+)\}/g, (m, n) => (v && Object.prototype.hasOwnProperty.call(v, n) && v[n] != null ? String(v[n]) : m)));
    switch (Number(t)) {
      case 1: return _t('想读');
      case 2: return _t('读过');
      case 3: return _t('在读');
      case 4: return _t('搁置');
      case 5: return _t('抛弃');
      default: return '';
    }
  }

  function renderSeriesTrackerBadge(tr) {
    const _t = (k, v = undefined) => (typeof MA === 'object' && MA && MA.i18n && typeof MA.i18n.t === 'function' ? MA.i18n.t(k, v) : (k == null ? '' : String(k)).replace(/\{(\w+)\}/g, (m, n) => (v && Object.prototype.hasOwnProperty.call(v, n) && v[n] != null ? String(v[n]) : m)));
    if (!tr || !tr.status || tr.status === 'idle') return '';
    if (tr.status === 'synced') {
      const parts = [];
      const typeLabel = fmtBgmCollectionType(tr.remoteType);
      if (typeLabel) parts.push(typeLabel);
      if (Number(tr.remoteVolStatus) > 0) parts.push(_t('第 {n} 卷', { n: Number(tr.remoteVolStatus) }));
      if (Number(tr.remoteEpStatus) > 0) parts.push(_t('第 {n} 话', { n: Number(tr.remoteEpStatus) }));
      if (tr.remotePrivate) parts.push(_t('私密'));
      const summary = parts.length ? parts.join(' · ') : _t('已同步');
      const tip = tr.lastSyncedAt ? _t('最近同步：{time}', { time: fmtTime(tr.lastSyncedAt) }) : _t('已单向同步至 Bangumi');
      return `<span class="badge badge-success" title="${esc(tip)}">${esc(_t('BGM 追踪：{summary}', { summary }))}</span>`;
    }
    if (tr.status === 'skipped') {
      return `<span class="badge" title="${esc(tr.lastError || _t('已按设置跳过'))}">${esc(_t('BGM 追踪：已跳过 (NSFW)'))}</span>`;
    }
    if (tr.status === 'failed') {
      return `<span class="badge badge-danger" title="${esc(tr.lastError || _t('同步失败'))}">${esc(_t('BGM 追踪失败'))}</span>`;
    }
    return '';
  }

  const PROVIDER_CAPABILITIES = Object.freeze({
    local: Object.freeze({ isPhysicalArchive: true, isRemoteMount: false, requiresCloudArchiveTrafficPrompt: false, requiresRemoteSyncTrafficPrompt: false }),
    '115': Object.freeze({ isPhysicalArchive: true, isRemoteMount: false, requiresCloudArchiveTrafficPrompt: true, requiresRemoteSyncTrafficPrompt: true }),
    webdav: Object.freeze({ isPhysicalArchive: true, isRemoteMount: false, requiresCloudArchiveTrafficPrompt: true, requiresRemoteSyncTrafficPrompt: true }),
    gdrive: Object.freeze({ isPhysicalArchive: true, isRemoteMount: false, requiresCloudArchiveTrafficPrompt: true, requiresRemoteSyncTrafficPrompt: true }),
    remote_ma: Object.freeze({ isPhysicalArchive: false, isRemoteMount: true, requiresCloudArchiveTrafficPrompt: false, requiresRemoteSyncTrafficPrompt: true }),
    suwayomi: Object.freeze({ isPhysicalArchive: false, isRemoteMount: true, requiresCloudArchiveTrafficPrompt: false, requiresRemoteSyncTrafficPrompt: true }),
    union: Object.freeze({ isPhysicalArchive: false, isRemoteMount: false, requiresCloudArchiveTrafficPrompt: false, requiresRemoteSyncTrafficPrompt: false }),
  });
  const UNKNOWN_PROVIDER_CAPABILITIES = Object.freeze({ isPhysicalArchive: false, isRemoteMount: false, requiresCloudArchiveTrafficPrompt: false, requiresRemoteSyncTrafficPrompt: false });

  /** @param {any} p */
  function getProviderCapabilities(p) {
    const v = String(p || '').trim().toLowerCase();
    return v && Object.prototype.hasOwnProperty.call(PROVIDER_CAPABILITIES, v) ? PROVIDER_CAPABILITIES[v] : UNKNOWN_PROVIDER_CAPABILITIES;
  }
  function isRemoteMountProvider(p) { return getProviderCapabilities(p).isRemoteMount; }
  function isPhysicalArchiveProvider(p) {
    const v = String(p || '').trim().toLowerCase();
    return v === '' || getProviderCapabilities(v).isPhysicalArchive;
  }
  function isCloudArchiveTrafficProvider(p) { return getProviderCapabilities(p).requiresCloudArchiveTrafficPrompt; }
  /**
   * @param {any} lib
   * @param {{ providerOverride?: string, unionSources?: any[] | null, libByID?: Map<string, any> | null }} [opts]
   */
  function hasCloudArchiveCoverSource(lib, opts = {}) {
    const providerOverride = opts && opts.providerOverride ? opts.providerOverride : '';
    const pt = String(providerOverride || (lib && lib.providerType) || '').trim().toLowerCase();
    if (isCloudArchiveTrafficProvider(pt)) return true;
    if (pt !== 'union') return false;
    const layers = Array.isArray(lib && lib.unionLayers) && lib.unionLayers.length > 0
      ? lib.unionLayers
      : (Array.isArray(opts && opts.unionSources) ? opts.unionSources : []);
    if (layers.length === 0) return true;
    const byID = opts && opts.libByID && typeof opts.libByID.get === 'function' ? opts.libByID : null;
    return layers.some((ly) => {
      if (!ly) return false;
      if (isCloudArchiveTrafficProvider(ly.providerType)) return true;
      const mem = ly.memberLibraryId && byID ? byID.get(ly.memberLibraryId) : null;
      return Boolean(mem && isCloudArchiveTrafficProvider(mem.providerType));
    });
  }

  function providerLabel(p, accountName = '') {
    const _t = (k, v = undefined) => (typeof MA === 'object' && MA && MA.i18n && typeof MA.i18n.t === 'function' ? MA.i18n.t(k, v) : (k == null ? '' : String(k)).replace(/\{(\w+)\}/g, (m, n) => (v && Object.prototype.hasOwnProperty.call(v, n) && v[n] != null ? String(v[n]) : m)));
    switch ((p || '115').toLowerCase()) {
      case 'local': return _t('本地 / SMB');
      case 'webdav': return accountName ? `WebDAV · ${accountName}` : 'WebDAV';
      case 'gdrive': return accountName ? `Google Drive · ${accountName}` : 'Google Drive';
      case 'remote_ma': return accountName ? `MangaAlpha · ${accountName}` : _t('同族 MangaAlpha');
      case 'suwayomi': return accountName ? `Suwayomi · ${accountName}` : 'Suwayomi';
      case 'union': return _t('联合库');
      default: return _t('115 网盘');
    }
  }

  function libraryByID(libraryID) {
    if (!libraryID || !Array.isArray(state.libraries)) return null;
    return state.libraries.find((l) => l.id === libraryID) || null;
  }

  function librarySourceText(libraryID) {
    const lib = libraryByID(libraryID);
    if (!lib) return '';
    return `${lib.name} · ${providerLabel(lib.providerType, lib.webdavAccountName || lib.gdriveAccountName || lib.remoteAccountName || '')}`;
  }

  async function ensureLibrariesLoaded() {
    if (Array.isArray(state.libraries) && state.libraries.length > 0) return state.libraries;
    try {
      state.libraries = (await api('/api/v1/libraries')) || [];
    } catch (_) {
      state.libraries = [];
    }
    return state.libraries;
  }

  const WEEKDAY_NAMES = ['周日', '周一', '周二', '周三', '周四', '周五', '周六'];

  function formatScheduleSummary(sched) {
    const _t = (k, v = undefined) => (typeof MA === 'object' && MA && MA.i18n && typeof MA.i18n.t === 'function' ? MA.i18n.t(k, v) : (k == null ? '' : String(k)).replace(/\{(\w+)\}/g, (m, n) => (v && Object.prototype.hasOwnProperty.call(v, n) && v[n] != null ? String(v[n]) : m)));
    if (!sched || !sched.enabled) return '';
    const when = sched.frequency === 'weekly'
      ? _t('每{weekday} {time}', { weekday: _t(WEEKDAY_NAMES[Number(sched.weekday) || 0]), time: sched.timeOfDay || '03:00' })
      : _t('每日 {time}', { time: sched.timeOfDay || '03:00' });
    const parts = [when];
    if (sched.autoBangumi) parts.push('Bangumi');
    if (sched.autoCoverLimit === -1) parts.push(_t('补封面不限'));
    else if (Number(sched.autoCoverLimit) > 0) parts.push(_t('补封面≤{n}', { n: sched.autoCoverLimit }));
    return parts.join(' · ');
  }

  function pipelineStageLabel(stage) {
    const _t = (k, v = undefined) => (typeof MA === 'object' && MA && MA.i18n && typeof MA.i18n.t === 'function' ? MA.i18n.t(k, v) : (k == null ? '' : String(k)).replace(/\{(\w+)\}/g, (m, n) => (v && Object.prototype.hasOwnProperty.call(v, n) && v[n] != null ? String(v[n]) : m)));
    switch (stage) {
      case 'queued': return _t('排队中');
      case 'scan': return _t('扫描目录');
      case 'union_refresh': return _t('合并联合库');
      case 'bangumi': return _t('元数据刮削');
      case 'cover': return _t('补齐封面');
      case 'done': return _t('已完成');
      default: return stage || '—';
    }
  }

  function toast(msg, kind = 'ok') {
    const root = document.getElementById('toast-root');
    if (!root) return;
    const el = document.createElement('div');
    el.className = `toast ${kind === 'error' ? 'toast-error' : 'toast-ok'}`;
    el.textContent = msg;
    root.appendChild(el);
    setTimeout(() => { el.remove(); }, 3600);
  }

  let pollRunSeq = 0;

  function currentPollRouteSeq() {
    if (typeof state === 'object' && state && typeof state.routeSeq === 'number') return state.routeSeq;
    return 0;
  }

  function stopPolling(expectedSeq = null) {
    if (expectedSeq !== null && expectedSeq !== currentPollRouteSeq()) return;
    if (state.pollTimer) {
      clearTimeout(state.pollTimer);
      state.pollTimer = null;
    }
    state.pollFn = null;
    state.pollRun = null;
    state.pollSeq = null;
    state.pollInFlight = false;
    state.pollInFlightToken = 0;
    state.pollToken = (state.pollToken || 0) + 1;
  }

  function schedulePoll(fn, ms = 2600, expectedSeq = null) {
    const curSeq = currentPollRouteSeq();
    if (expectedSeq !== null && expectedSeq !== curSeq) return;
    if (state.pollTimer) {
      clearTimeout(state.pollTimer);
      state.pollTimer = null;
    }
    const token = (state.pollToken = (state.pollToken || 0) + 1);
    const boundSeq = curSeq;
    state.pollFn = fn;
    state.pollSeq = boundSeq;
    const runPoll = () => {
      if (document.hidden) return;
      if (state.pollFn !== fn || state.pollToken !== token || state.pollSeq !== currentPollRouteSeq()) return;
      if (state.pollInFlight) return;
      const runId = ++pollRunSeq;
      state.pollInFlight = true;
      state.pollInFlightToken = runId;
      let ret;
      try {
        ret = fn();
      } catch (_) {
        if (state.pollInFlightToken === runId) {
          state.pollInFlight = false;
          state.pollInFlightToken = 0;
        }
        return;
      }
      if (ret && typeof ret.then === 'function') {
        Promise.resolve(ret).catch(() => {}).finally(() => {
          if (state.pollInFlightToken === runId) {
            state.pollInFlight = false;
            state.pollInFlightToken = 0;
          }
        });
      } else if (state.pollInFlightToken === runId) {
        state.pollInFlight = false;
        state.pollInFlightToken = 0;
      }
    };
    state.pollRun = runPoll;
    if (document.hidden) return;
    state.pollTimer = setTimeout(() => {
      state.pollTimer = null;
      runPoll();
    }, ms);
  }

  document.addEventListener('visibilitychange', () => {
    state.authCheckedAt = 0;
    const isVisible = typeof document.visibilityState === 'string'
      ? document.visibilityState === 'visible'
      : !document.hidden;
    if (!document.hidden && state.pollFn && !state.pollTimer && !state.pollInFlight &&
        state.pollSeq === currentPollRouteSeq() && typeof state.pollRun === 'function') {
      state.pollRun();
    }
    if (isVisible && typeof handleVisibilityAuthCheck === 'function') {
      void handleVisibilityAuthCheck();
    }
    if (isVisible && typeof replayPendingProgressQueue === 'function') {
      void replayPendingProgressQueue();
    }
  });

  async function api(url, opts = {}) {
    const method = (opts.method || 'GET').toUpperCase();
    const headers = Object.assign({ 'X-FK115-UI': '1' }, opts.headers || {});
    if (
      state.auth && state.auth.authenticated && state.auth.userId &&
      url !== '/admin/api/auth/status' &&
      !url.startsWith('/admin/api/auth/login') &&
      !url.startsWith('/admin/api/auth/logout') &&
      !url.startsWith('/admin/api/auth/setup')
    ) {
      if (headers['X-FK115-User-Id'] == null) headers['X-FK115-User-Id'] = state.auth.userId;
    }
    const requestUserId = headers['X-FK115-User-Id'];
    const throwIfAborted = () => {
      if (opts.signal?.aborted || (opts.isCurrent && !opts.isCurrent()) ||
          (requestUserId && (!state.auth?.authenticated || state.auth.userId !== requestUserId))) {
        const err = new Error('Aborted');
        err.name = 'AbortError';
        throw err;
      }
    };
    /** @type {RequestInit} */
    const fetchOpts = {
      method,
      credentials: 'same-origin',
      headers,
    };
    if (typeof FormData !== 'undefined' && opts.body instanceof FormData) {
      fetchOpts.body = opts.body;
    } else if (opts.body !== undefined) {
      headers['Content-Type'] = 'application/json';
      fetchOpts.body = JSON.stringify(opts.body);
    }
    if (opts.signal) fetchOpts.signal = opts.signal;
    const resp = await fetch(url, fetchOpts);
    // A stale shelf request may abort while the response is already in flight;
    // never let its body reach a route change or the caller's render path.
    throwIfAborted();
    if (resp.status === 409) {
      let errData = {};
      try { errData = await resp.clone().json(); } catch (_) {}
      throwIfAborted();
      if (errData && errData.error === 'USER_CONTEXT_MISMATCH') {
        throw recoverUserContext();
      }
    }
    if (resp.status === 401 && !opts.allow401 && !(opts.signal && opts.signal.aborted)) {
      let errData = {};
      try { errData = await resp.json(); } catch (_) {}
      // The signal can abort during body parsing; re-check before redirecting.
      throwIfAborted();
      throw recoverUnauthorized(errData);
    }
    if (resp.status === 401) state.authCheckedAt = 0;
    if (resp.status === 204) return null;
    const ct = resp.headers.get('content-type') || '';
    const data = ct.includes('application/json') ? await resp.json() : await resp.text();
    throwIfAborted();
    if (!resp.ok) {
      const rawMsg = (data && typeof data === 'object' && (data.message || data.error)) || '';
      const err = new Error(rawMsg || `请求失败 (${resp.status})`);
      err.status = resp.status;
      err.code = data && (data.code || data.error);
      if (typeof MA === 'object' && MA && MA.i18n && typeof MA.i18n.translateApiError === 'function') {
        err.message = MA.i18n.translateApiError(err.code, rawMsg, resp.status);
      }
      throw err;
    }
    if (typeof syncCatalogRevision === 'function') {
      const hdrRev = resp.headers && typeof resp.headers.get === 'function'
        ? (resp.headers.get('X-FK115-Catalog-Revision') || resp.headers.get('X-FK115-Shelf-Revision'))
        : null;
      if (hdrRev != null && hdrRev !== '') syncCatalogRevision(hdrRev);
      if (data && typeof data === 'object' && !Array.isArray(data)) syncCatalogRevision(data);
    }
    const fbAppliedHdr = resp.headers && typeof resp.headers.get === 'function'
      ? resp.headers.get('X-MA-Search-Fallback-Applied')
      : null;
    if ((fbAppliedHdr === '1' || fbAppliedHdr === 'true') && data && typeof data === 'object' && !Array.isArray(data) && !data.searchFallback) {
      const rawHdr = resp.headers.get('X-MA-Search-Fallback-Query') || '';
      let fbQuery = rawHdr;
      try { fbQuery = decodeURIComponent(rawHdr.replace(/\+/g, ' ')); } catch (_) {}
      data.searchFallback = { applied: true, fallbackQuery: fbQuery };
    }
    return data;
  }

  /** @param {string} url @param {any} [opts] @returns {Promise<{ blob: Blob, resp: Response }>} */
  async function fetchAuthenticatedBlob(url, opts = {}) {
    const uid = currentUserId(), headers = Object.assign({ 'X-FK115-UI': '1' }, opts.headers || {});
    if (uid && headers['X-FK115-User-Id'] == null) headers['X-FK115-User-Id'] = uid;
    const expectedUid = headers['X-FK115-User-Id'] || uid;
    const assertCurrent = () => {
      if (opts.signal?.aborted || (opts.isCurrent && !opts.isCurrent()) || currentUserId() !== expectedUid) { const e = new Error('Aborted'); e.name = 'AbortError'; throw e; }
    };
    assertCurrent();
    /** @type {RequestInit} */
    const fetchOpts = { method: (opts.method || 'GET').toUpperCase(), credentials: 'same-origin', headers };
    if (opts.body !== undefined) { headers['Content-Type'] = 'application/json'; fetchOpts.body = typeof opts.body === 'string' ? opts.body : JSON.stringify(opts.body); }
    if (opts.signal) fetchOpts.signal = opts.signal;
    const resp = await fetch(url, fetchOpts);
    assertCurrent();
    if (!resp || !resp.ok) {
      let data = /** @type {any} */ ({});
      const ct = (resp && resp.headers && typeof resp.headers.get === 'function' && resp.headers.get('content-type')) || '';
      if (resp && typeof resp.json === 'function' && (ct.includes('application/json') || resp.status === 401 || resp.status === 409)) { try { data = (await resp.json()) || {}; } catch (_) {} }
      assertCurrent();
      if (resp && resp.status === 409 && (data.error === 'USER_CONTEXT_MISMATCH' || data.code === 'USER_CONTEXT_MISMATCH')) throw recoverUserContext();
      if (resp && resp.status === 401 && !opts.allow401) throw recoverUnauthorized(data);
      const st = (resp && Number(resp.status)) || 0, raw = String((data && (data.message || data.error)) || '').trim(), code = String((data && (data.code || data.error)) || '').trim();
      const err = /** @type {any} */ (new Error((typeof MA === 'object' && MA && MA.i18n && typeof MA.i18n.translateApiError === 'function') ? MA.i18n.translateApiError(code, raw, st) : (raw || `请求失败 (${st})`)));
      err.status = st; err.code = code; throw err;
    }
    const blob = await resp.blob(); assertCurrent(); return { blob, resp };
  }

  async function startOfflineDownload(url, body) {
    const _t = (k, v = undefined) => (typeof MA === 'object' && MA && MA.i18n && typeof MA.i18n.t === 'function' ? MA.i18n.t(k, v) : (k == null ? '' : String(k)).replace(/\{(\w+)\}/g, (m, n) => (v && Object.prototype.hasOwnProperty.call(v, n) && v[n] != null ? String(v[n]) : m)));
    const userId = state.auth.userId;
    const isCurrent = () => state.auth.userId === userId;
    try {
      await api(url, { method: 'POST', body, isCurrent });
    } catch (err) {
      if (err.status !== 409 || err.code !== 'CELLULAR_CONFIRM_REQUIRED') throw err;
      const confirmed = await confirmModal(err.message, {
        title: _t('移动蜂窝网络'), confirmText: _t('继续下载'),
      });
      if (!confirmed || !isCurrent()) return false;
      await api(url, { method: 'POST', body: { ...body, allowCellular: true }, isCurrent });
    }
    return true;
  }

  function recoverUserContext() {
    state.authCheckedAt = 0;
    closeModal();
    if (typeof clearProtectedDom === 'function') {
      clearProtectedDom();
    } else {
      const app = typeof document !== 'undefined' ? document.getElementById('app') : null;
      if (app) { app.innerHTML = ''; if (app.style) app.style.visibility = ''; app.removeAttribute?.('inert'); }
      if (typeof document !== 'undefined') document.title = 'MangaAlpha';
    }
    if (!state.authRecovering) {
      state.authRecovering = true;
      void Promise.resolve(route()).catch(() => {}).finally(() => { state.authRecovering = false; });
    }
    const _t = typeof MA === 'object' && MA && MA.i18n && typeof MA.i18n.t === 'function' ? MA.i18n.t : (k) => String(k);
    const err = new Error(_t('登录账号已切换，页面已刷新，请重试'));
    err.status = 409;
    err.code = 'USER_CONTEXT_MISMATCH';
    err.recovered = true;
    return err;
  }

  function recoverUnauthorized(data) {
    state.authCheckedAt = 0;
    closeModal();
    const isSetupRequired = data?.error === 'SETUP_REQUIRED' || data?.code === 'SETUP_REQUIRED';
    state.auth = {
      claimed: isSetupRequired ? false : Boolean(state.auth && state.auth.claimed),
      authenticated: false, recoveredUnauthorized: !isSetupRequired && Boolean(state.auth && state.auth.claimed),
      userId: '', username: '', role: '', isAdmin: false, allowNsfw: false, showNsfw: false,
      allLibraries: false, authorizedLibrariesCount: 0, hasHiddenLibraries: false, version: '', codename: '', codenameQuote: '',
    };
    if (typeof clearProtectedDom === 'function') {
      clearProtectedDom();
    } else {
      const app = typeof document !== 'undefined' ? document.getElementById('app') : null;
      if (app) { app.innerHTML = ''; if (app.style) app.style.visibility = ''; app.removeAttribute?.('inert'); }
      if (typeof document !== 'undefined') document.title = 'MangaAlpha';
    }
    if (isSetupRequired) {
      navigate('/setup', true);
    } else if (location.pathname !== '/login') {
      const redir = encodeURIComponent(location.pathname + location.search);
      navigate(`/login?redirect=${redir}`, true);
    } else if (typeof route === 'function') {
      void route({ reuseAuth: false });
    }
    const rawMsg = data?.message || '请先登录';
    const code = data?.error || data?.code;
    const msg = (typeof MA === 'object' && MA && MA.i18n && typeof MA.i18n.translateApiError === 'function')
      ? MA.i18n.translateApiError(code, rawMsg, 401)
      : rawMsg;
    const err = new Error(msg);
    err.status = 401;
    err.code = code;
    err.recovered = true;
    return err;
  }

  let modalScroll = null;
  let activeConfirmCleanup = null;
  let activeModalKeyDown = null;

  // Guard modal/confirm backdrops against accidental dismiss when the user drags
  // text selection from inside the dialog and releases outside onto the backdrop.
  // Requires primary-button press on backdropEl, release on backdropEl (if fired),
  // and final click target === backdropEl.
  function bindBackdropDismiss(backdropEl, onDismiss) {
    if (!backdropEl || typeof backdropEl.addEventListener !== 'function' || backdropEl.__backdropDismissBound) return;
    backdropEl.__backdropDismissBound = true;
    let downOnBackdrop = false;
    let upSeen = false;
    let upOnBackdrop = false;
    const reset = () => {
      downOnBackdrop = false;
      upSeen = false;
      upOnBackdrop = false;
    };
    const onDown = (e) => {
      const isPrimary = typeof e.button !== 'number' || e.button === 0;
      downOnBackdrop = Boolean(isPrimary && e.target === backdropEl);
      upSeen = false;
      upOnBackdrop = false;
    };
    const onUp = (e) => {
      if (!downOnBackdrop) return;
      upSeen = true;
      upOnBackdrop = Boolean(e.target === backdropEl);
    };
    backdropEl.addEventListener('pointerdown', onDown);
    backdropEl.addEventListener('mousedown', onDown);
    backdropEl.addEventListener('pointerup', onUp);
    backdropEl.addEventListener('mouseup', onUp);
    backdropEl.addEventListener('pointercancel', reset);
    backdropEl.addEventListener('click', (e) => {
      const shouldDismiss = Boolean(downOnBackdrop && (!upSeen || upOnBackdrop) && e.target === backdropEl);
      reset();
      if (shouldDismiss && typeof onDismiss === 'function') onDismiss();
    });
  }

  function hasAnyOverlayOpen() {
    const mr = document.getElementById('modal-root');
    const cr = document.getElementById('confirm-root');
    return Boolean((mr && mr.firstElementChild) || (cr && cr.firstElementChild));
  }

  function syncModalBodyLock() {
    if (hasAnyOverlayOpen()) {
      if (!modalScroll) modalScroll = { x: window.scrollX, y: window.scrollY };
      document.body.classList.add('modal-open');
      return;
    }
    document.body.classList.remove('modal-open');
    if (modalScroll) {
      const { x, y } = modalScroll;
      modalScroll = null;
      if (window.scrollX !== x || window.scrollY !== y) window.scrollTo(x, y);
    }
  }

  function closeModal() {
    if (typeof resetModalAbortController === 'function') resetModalAbortController();
    if (activeModalKeyDown && typeof document !== 'undefined' && typeof document.removeEventListener === 'function') {
      document.removeEventListener('keydown', activeModalKeyDown, false);
      activeModalKeyDown = null;
    }
    const root = document.getElementById('modal-root');
    if (root) {
      if (root.contains(document.activeElement)) document.activeElement.blur();
      root.innerHTML = '';
    }
    syncModalBodyLock();
  }

  function openModal({ title, subheadHTML = '', bodyHTML, footHTML = '', maxWidth = '760px', anchored = false, stable = false, onMount }) {
    const _t = (k, v = undefined) => (typeof MA === 'object' && MA && MA.i18n && typeof MA.i18n.t === 'function' ? MA.i18n.t(k, v) : (k == null ? '' : String(k)).replace(/\{(\w+)\}/g, (m, n) => (v && Object.prototype.hasOwnProperty.call(v, n) && v[n] != null ? String(v[n]) : m)));
    const modalSignal = typeof resetModalAbortController === 'function' ? resetModalAbortController() : undefined;
    const root = document.getElementById('modal-root');
    if (!modalScroll) modalScroll = { x: window.scrollX, y: window.scrollY };
    document.body.classList.add('modal-open');
    const backdropCls = anchored ? 'modal-backdrop modal-backdrop-anchored' : 'modal-backdrop';
    const dialogCls = stable ? 'modal-dialog modal-dialog-stable' : 'modal-dialog';
    root.innerHTML = html`
      <div class="${backdropCls}" id="modal-backdrop">
        <div class="${dialogCls}" style="max-width:${maxWidth}">
          <div class="modal-head">
            <h3>${title}</h3>
            <button type="button" class="btn btn-sm" style="flex-shrink:0" id="modal-close-btn">${_t('关闭')}</button>
          </div>
          ${subheadHTML ? rawHtml(`<div class="modal-subhead" id="modal-subhead">${subheadHTML}</div>`) : ''}
          <div class="modal-body" id="modal-body">${rawHtml(bodyHTML)}</div>
          ${footHTML ? rawHtml(`<div class="modal-foot">${footHTML}</div>`) : ''}
        </div>
      </div>`;
    document.getElementById('modal-close-btn').onclick = closeModal;
    bindBackdropDismiss(document.getElementById('modal-backdrop'), closeModal);
    if (activeModalKeyDown && typeof document !== 'undefined' && typeof document.removeEventListener === 'function') {
      document.removeEventListener('keydown', activeModalKeyDown, false);
      activeModalKeyDown = null;
    }
    if (typeof document !== 'undefined' && typeof document.addEventListener === 'function') {
      activeModalKeyDown = (e) => {
        if (e.key !== 'Escape' || e.isComposing || e.keyCode === 229) return;
        if (activeConfirmCleanup || activeActionMenu) return;
        if (typeof document.getElementById === 'function' && document.getElementById('confirm-backdrop')) return;
        if (!document.getElementById('modal-backdrop')) return;
        e.preventDefault();
        closeModal();
      };
      document.addEventListener('keydown', activeModalKeyDown, modalSignal ? { capture: false, signal: modalSignal } : false);
    }
    if (onMount) onMount(document.getElementById('modal-body'));
  }

  function closeConfirmModal(accepted = false) {
    if (activeConfirmCleanup) {
      activeConfirmCleanup(Boolean(accepted));
    }
  }

  function confirmModal(message, opts = {}) {
    const _t = (k, v = undefined) => (typeof MA === 'object' && MA && MA.i18n && typeof MA.i18n.t === 'function' ? MA.i18n.t(k, v) : (k == null ? '' : String(k)).replace(/\{(\w+)\}/g, (m, n) => (v && Object.prototype.hasOwnProperty.call(v, n) && v[n] != null ? String(v[n]) : m)));
    const {
      title = _t('请确认操作'),
      confirmText = _t('确认'),
      cancelText = _t('取消'),
      danger = true,
      checkboxLabel = '',
      checkboxId = 'confirm-remember-cb',
      onRemember = null,
    } = opts;
    if (activeConfirmCleanup) {
      activeConfirmCleanup(false);
    }
    let root = document.getElementById('confirm-root');
    if (!root) {
      root = document.createElement('div');
      root.id = 'confirm-root';
      document.body.appendChild(root);
    }
    const prevFocus = document.activeElement && typeof document.activeElement.focus === 'function'
      ? document.activeElement
      : null;
    const readSeq = () => (typeof state === 'object' && state && typeof state.routeSeq === 'number' ? state.routeSeq : 0);
    const openedRouteSeq = readSeq();
    const openedUserId = (state.auth && state.auth.userId) || '';

    return new Promise((resolve) => {
      let settled = false;
      const finish = (accepted) => {
        if (settled) return;
        settled = true;
        if (activeConfirmCleanup === finish) activeConfirmCleanup = null;
        if (accepted && checkboxLabel && typeof onRemember === 'function') {
          const cb = typeof document.getElementById === 'function' ? document.getElementById(checkboxId) : null;
          try { onRemember(Boolean(cb && cb.checked)); } catch (_) {}
        }
        document.removeEventListener('keydown', onKeyDown, true);
        if (root.contains(document.activeElement)) document.activeElement.blur();
        root.innerHTML = '';
        syncModalBodyLock();
        if (prevFocus && prevFocus.isConnected) {
          focusIfDesktop(prevFocus);
        }
        const activeUserId = (state.auth && state.auth.userId) || '';
        resolve(Boolean(accepted) && readSeq() === openedRouteSeq && activeUserId === openedUserId);
      };
      // Highest-priority Escape tier: stopImmediatePropagation prevents falling through
      // to lower popovers or underlying openModal on the same document node.
      const onKeyDown = (e) => {
        if (e.key === 'Escape') {
          e.preventDefault();
          if (typeof e.stopImmediatePropagation === 'function') e.stopImmediatePropagation();
          e.stopPropagation();
          finish(false);
          return;
        }
        if (e.key === 'Tab') {
          const focusables = [
            document.getElementById('confirm-close-btn'),
            document.getElementById('confirm-cancel-btn'),
            document.getElementById('confirm-ok-btn'),
          ].filter((el) => el && !el.disabled);
          if (focusables.length === 0) return;
          const idx = focusables.indexOf(/** @type {HTMLElement} */ (document.activeElement));
          e.preventDefault();
          e.stopPropagation();
          if (e.shiftKey) {
            focusables[idx <= 0 ? focusables.length - 1 : idx - 1].focus();
          } else {
            focusables[idx < 0 || idx >= focusables.length - 1 ? 0 : idx + 1].focus();
          }
        }
      };

      activeConfirmCleanup = finish;
      if (!modalScroll) modalScroll = { x: window.scrollX, y: window.scrollY };
      document.body.classList.add('modal-open');
      root.innerHTML = html`
        <div class="modal-backdrop confirm-backdrop" id="confirm-backdrop" role="dialog" aria-modal="true" aria-labelledby="confirm-modal-title">
          <div class="modal-dialog" style="max-width:440px">
            <div class="modal-head">
              <h3 id="confirm-modal-title">${title}</h3>
              <button type="button" class="btn btn-sm" style="flex-shrink:0" id="confirm-close-btn">${_t('关闭')}</button>
            </div>
            <div class="modal-body">
              <p class="confirm-message">${message}</p>
              ${checkboxLabel ? rawHtml(html`<label class="check-row" style="margin-top:10px"><input type="checkbox" id="${checkboxId}"><span>${checkboxLabel}</span></label>`) : ''}
            </div>
            <div class="modal-foot">
              <button type="button" class="btn" id="confirm-cancel-btn">${cancelText}</button>
              <button type="button" class="btn ${danger ? 'btn-danger' : 'btn-primary'}" id="confirm-ok-btn">${confirmText}</button>
            </div>
          </div>
        </div>`;
      const routeSig = typeof getRouteSignal === 'function' ? getRouteSignal() : undefined;
      document.addEventListener('keydown', onKeyDown, routeSig ? { capture: true, signal: routeSig } : true);
      document.getElementById('confirm-close-btn').onclick = () => finish(false);
      document.getElementById('confirm-cancel-btn').onclick = () => finish(false);
      document.getElementById('confirm-ok-btn').onclick = () => finish(true);
      bindBackdropDismiss(document.getElementById('confirm-backdrop'), () => finish(false));
      focusIfDesktop(document.getElementById('confirm-cancel-btn'));
    });
  }

  function xhrUploadFormData(url, formData, { onProgress } = {}) {
    return new Promise((resolve, reject) => {
      const _t = (k, v = undefined) => (typeof MA === 'object' && MA && MA.i18n && typeof MA.i18n.t === 'function' ? MA.i18n.t(k, v) : (k == null ? '' : String(k)).replace(/\{(\w+)\}/g, (m, n) => (v && Object.prototype.hasOwnProperty.call(v, n) && v[n] != null ? String(v[n]) : m)));
      const XHR = typeof XMLHttpRequest === 'function'
        ? XMLHttpRequest
        : (typeof window !== 'undefined' && typeof window.XMLHttpRequest === 'function' ? window.XMLHttpRequest : null);
      if (!XHR) {
        reject(new Error(_t('当前环境不支持文件上传')));
        return;
      }
      const xhr = new XHR();
      xhr.open('POST', url, true);
      xhr.withCredentials = true;
      xhr.setRequestHeader('X-FK115-UI', '1');
      const uid = currentUserId();
      if (uid) xhr.setRequestHeader('X-FK115-User-Id', uid);
      if (xhr.upload && typeof onProgress === 'function') {
        xhr.upload.onprogress = (ev) => {
          const loaded = Number((ev && ev.loaded) || 0);
          const total = Number((ev && ev.total) || 0);
          const computable = Boolean(ev && ev.lengthComputable && total > 0);
          const pct = computable ? Math.min(100, Math.round((loaded / total) * 100)) : 0;
          onProgress({ loaded, total, computable, pct });
        };
      }
      xhr.onload = () => {
        const raw = xhr.responseText || '';
        let data = null;
        try { data = raw ? JSON.parse(raw) : null; } catch (_) {}
        if (xhr.status === 401) {
          reject(recoverUnauthorized(data));
          return;
        }
        if (currentUserId() !== uid || (xhr.status === 409 && data?.error === 'USER_CONTEXT_MISMATCH')) {
          reject(recoverUserContext());
          return;
        }
        if (xhr.status >= 200 && xhr.status < 300) {
          resolve(data);
          return;
        }
        const rawMsg = (data && typeof data === 'object' && (data.message || data.error)) || '';
        const err = new Error(rawMsg || `上传失败 (${xhr.status})`);
        err.status = xhr.status;
        err.code = data && (data.code || data.error);
        if (typeof MA === 'object' && MA && MA.i18n && typeof MA.i18n.translateApiError === 'function') {
          err.message = MA.i18n.translateApiError(err.code, rawMsg, xhr.status, '上传失败 ({status})');
        }
        reject(err);
      };
      xhr.onerror = () => reject(new Error(_t('网络错误，上传中断')));
      xhr.onabort = () => reject(new Error(_t('上传已取消')));
      xhr.send(formData);
    });
  }

  const CHUNKED_UPLOAD_THRESHOLD = 20 * 1024 * 1024;
  const DEFAULT_UPLOAD_CHUNK_BYTES = 20 * 1024 * 1024;
  const CHUNKED_UPLOAD_RETRY_DELAYS = [600, 1500];

  function isRetryableChunkUploadError(err) {
    if (!err || err.name === 'AbortError' || err.recovered) return false;
    if (err.isTimeout || err.transient) return true;
    const status = Number(err.status);
    if (status === 0 || status === 429) return true;
    return status >= 500 && status < 600;
  }

  function makeUploadAbortError() {
    const err = new Error('Aborted');
    err.name = 'AbortError';
    return err;
  }

  function xhrUploadChunk(url, chunkBlob, { onProgress, isCurrent } = {}) {
    return new Promise((resolve, reject) => {
      if (typeof isCurrent === 'function' && !isCurrent()) {
        reject(makeUploadAbortError());
        return;
      }
      const _t = (k, v = undefined) => (typeof MA === 'object' && MA && MA.i18n && typeof MA.i18n.t === 'function' ? MA.i18n.t(k, v) : (k == null ? '' : String(k)).replace(/\{(\w+)\}/g, (m, n) => (v && Object.prototype.hasOwnProperty.call(v, n) && v[n] != null ? String(v[n]) : m)));
      const XHR = typeof XMLHttpRequest === 'function'
        ? XMLHttpRequest
        : (typeof window !== 'undefined' && typeof window.XMLHttpRequest === 'function' ? window.XMLHttpRequest : null);
      if (!XHR) {
        reject(new Error(_t('当前环境不支持文件上传')));
        return;
      }
      const xhr = new XHR();
      xhr.open('PUT', url, true);
      xhr.withCredentials = true;
      xhr.setRequestHeader('X-FK115-UI', '1');
      xhr.setRequestHeader('Content-Type', 'application/octet-stream');
      const uid = currentUserId();
      if (uid) xhr.setRequestHeader('X-FK115-User-Id', uid);
      if (xhr.upload && typeof onProgress === 'function') {
        xhr.upload.onprogress = (ev) => {
          if (typeof isCurrent === 'function' && !isCurrent()) {
            if (typeof xhr.abort === 'function') xhr.abort();
            return;
          }
          const loaded = Number((ev && ev.loaded) || 0);
          const total = Number((ev && ev.total) || (chunkBlob && chunkBlob.size) || 0);
          const computable = Boolean(ev && (ev.lengthComputable || total > 0));
          onProgress({ loaded, total, computable });
        };
      }
      xhr.onload = () => {
        const raw = xhr.responseText || '';
        let data = null;
        try { data = raw ? JSON.parse(raw) : null; } catch (_) {}
        if (xhr.status === 401) {
          reject(recoverUnauthorized(data));
          return;
        }
        if (currentUserId() !== uid || (xhr.status === 409 && data?.error === 'USER_CONTEXT_MISMATCH')) {
          reject(recoverUserContext());
          return;
        }
        if (typeof isCurrent === 'function' && !isCurrent()) {
          reject(makeUploadAbortError());
          return;
        }
        if (xhr.status >= 200 && xhr.status < 300) {
          resolve(data);
          return;
        }
        const rawMsg = (data && typeof data === 'object' && (data.message || data.error)) || '';
        const err = new Error(rawMsg || `分片上传失败 (${xhr.status})`);
        err.status = xhr.status;
        err.code = data && (data.code || data.error);
        if (typeof MA === 'object' && MA && MA.i18n && typeof MA.i18n.translateApiError === 'function') {
          err.message = MA.i18n.translateApiError(err.code, rawMsg, xhr.status, '分片上传失败 ({status})');
        }
        if (xhr.status === 0) err.transient = true;
        reject(err);
      };
      xhr.onerror = () => {
        const err = new Error(_t('网络错误，分片上传中断'));
        err.status = 0;
        err.transient = true;
        reject(err);
      };
      xhr.ontimeout = () => {
        const err = new Error(_t('分片上传超时'));
        err.status = 0;
        err.isTimeout = true;
        err.transient = true;
        reject(err);
      };
      xhr.onabort = () => reject(makeUploadAbortError());
      xhr.send(chunkBlob);
    });
  }

  async function uploadFileInChunks({
    baseURL,
    file,
    initBody = {},
    completeBody = {},
    chunkBytes = DEFAULT_UPLOAD_CHUNK_BYTES,
    retryDelays = CHUNKED_UPLOAD_RETRY_DELAYS,
    onProgress,
    onCompleting,
    isCurrent,
  }) {
    const checkCurrent = () => {
      if (typeof isCurrent === 'function' && !isCurrent()) {
        throw makeUploadAbortError();
      }
    };
    checkCurrent();
    const totalBytes = Math.max(0, Number(file && file.size) || 0);
    const requestedChunkBytes = Math.max(1, Math.floor(Number(chunkBytes) || DEFAULT_UPLOAD_CHUNK_BYTES));
    const initPayload = Object.assign({
      filename: (file && file.name) || 'upload.bin',
      totalBytes,
      chunkBytes: requestedChunkBytes,
    }, initBody || {});
    const initRes = await api(`${baseURL}/init`, {
      method: 'POST',
      body: initPayload,
    });
    const uploadId = String((initRes && initRes.uploadId) || '').trim();
    if (!uploadId) {
      const _t = (k, v = undefined) => (typeof MA === 'object' && MA && MA.i18n && typeof MA.i18n.t === 'function' ? MA.i18n.t(k, v) : (k == null ? '' : String(k)).replace(/\{(\w+)\}/g, (m, n) => (v && Object.prototype.hasOwnProperty.call(v, n) && v[n] != null ? String(v[n]) : m)));
      throw new Error(_t('分片上传初始化失败：缺少 uploadId'));
    }
    const encodedId = encodeURIComponent(uploadId);
    const cleanup = () => {
      try {
        const p = api(`${baseURL}/${encodedId}`, { method: 'DELETE', allow401: true });
        if (p && typeof p.catch === 'function') p.catch(() => {});
      } catch (_) {}
    };

    try {
      checkCurrent();
      const effectiveChunkBytes = Number(initRes && initRes.chunkBytes) > 0
        ? Math.floor(Number(initRes.chunkBytes))
        : requestedChunkBytes;
      const totalParts = totalBytes > 0 ? Math.ceil(totalBytes / effectiveChunkBytes) : 1;
      const delays = Array.isArray(retryDelays) ? retryDelays : CHUNKED_UPLOAD_RETRY_DELAYS;

      for (let partIndex = 0; partIndex < totalParts; partIndex += 1) {
        checkCurrent();
        const offset = partIndex * effectiveChunkBytes;
        const end = Math.min(totalBytes, offset + effectiveChunkBytes);
        const partSize = end - offset;
        const slice = typeof file.slice === 'function' ? file.slice(offset, end) : file;
        const partURL = `${baseURL}/${encodedId}/parts/${partIndex}`;

        for (let attempt = 0; attempt <= delays.length; attempt += 1) {
          checkCurrent();
          try {
            await xhrUploadChunk(partURL, slice, {
              isCurrent,
              onProgress: ({ loaded: partLoaded }) => {
                if (typeof onProgress !== 'function') return;
                const clampedPart = Math.min(partSize, Math.max(0, Number(partLoaded) || 0));
                const loaded = Math.min(totalBytes, offset + clampedPart);
                const pct = totalBytes > 0 ? Math.min(100, Math.round((loaded / totalBytes) * 100)) : 100;
                onProgress({
                  loaded,
                  total: totalBytes,
                  computable: true,
                  pct,
                  partIndex,
                  totalParts,
                });
              },
            });
            break;
          } catch (err) {
            if (attempt >= delays.length || !isRetryableChunkUploadError(err)) {
              throw err;
            }
            const waitMs = Math.max(0, Number(delays[attempt]) || 0);
            await new Promise((resolve) => setTimeout(resolve, waitMs));
          }
        }

        if (typeof onProgress === 'function') {
          const pct = totalBytes > 0 ? Math.min(100, Math.round((end / totalBytes) * 100)) : 100;
          onProgress({
            loaded: end,
            total: totalBytes,
            computable: true,
            pct,
            partIndex,
            totalParts,
          });
        }
      }

      checkCurrent();
      if (typeof onCompleting === 'function') onCompleting();
      return await api(`${baseURL}/${encodedId}/complete`, {
        method: 'POST',
        body: completeBody || {},
        isCurrent,
      });
    } catch (err) {
      if (!err || !err.recovered) {
        cleanup();
      }
      throw err;
    }
  }

  // --- Action Menus ---

  let actionMenuId = 0;

  function renderActionMenu(label, itemsHTML, accessibleLabel = label.replace(/ ▾$/, ''), sizeClass = 'btn-sm', triggerAttrs = '') {
    const panelId = `action-menu-panel-${++actionMenuId}`;
    const triggerClass = sizeClass ? `btn ${sizeClass} action-menu-trigger` : 'btn action-menu-trigger';
    const extraAttrs = triggerAttrs ? ` ${triggerAttrs}` : '';
    return `<div class="action-menu">
      <button type="button" class="${triggerClass}" aria-label="${esc(accessibleLabel)}" aria-expanded="false" aria-controls="${panelId}"${extraAttrs}>${esc(label)}</button>
      <div class="action-menu-panel" id="${panelId}" hidden>${itemsHTML}</div>
    </div>`;
  }

  function actionMenuItem(label, attributes = '', danger = false) {
    return `<button type="button" class="action-menu-item${danger ? ' action-menu-item-danger' : ''}" ${attributes}>${esc(label)}</button>`;
  }

  let activeActionMenu = null;

  function closeActionMenu(restoreFocus = false) {
    if (typeof MA === 'object' && MA && MA.i18n && typeof MA.i18n.closeLangMenu === 'function') {
      MA.i18n.closeLangMenu(false);
    }
    if (!activeActionMenu) return;
    const { menu, trigger, panel } = activeActionMenu;
    activeActionMenu = null;
    if (typeof state === 'object' && state) state.activeActionMenu = null;
    panel.hidden = true;
    if (menu && menu.isConnected !== false && typeof menu.appendChild === 'function') {
      menu.appendChild(panel);
    } else if (typeof panel.remove === 'function') {
      panel.remove();
    }
    trigger.setAttribute('aria-expanded', 'false');
    if (restoreFocus && trigger.isConnected) trigger.focus({ preventScroll: true });
  }

  function positionActionMenu() {
    if (!activeActionMenu) return;
    const { menu, trigger, panel } = activeActionMenu;
    const rect = trigger.getBoundingClientRect();
    const { clientWidth: width, clientHeight: height } = document.documentElement;
    if (!trigger.isConnected || rect.bottom <= 0 || rect.top >= height) {
      closeActionMenu();
      return;
    }

    const margin = 8;
    const gap = 6;
    const panelWidth = panel.offsetWidth;
    const rightEdge = menu.parentElement ? menu.parentElement.getBoundingClientRect().right : width - margin;
    const alignRight = width < 600 || rect.left + panelWidth > Math.min(rightEdge, width - margin);
    const left = Math.max(margin, Math.min(alignRight ? rect.right - panelWidth : rect.left, width - panelWidth - margin));
    panel.style.left = alignRight ? '' : `${left}px`;
    panel.style.right = alignRight ? `${width - left - panelWidth}px` : '';

    const below = height - rect.bottom - gap - margin;
    const above = rect.top - gap - margin;
    const openAbove = panel.scrollHeight > below && above > below;
    panel.style.maxHeight = `${Math.max(0, Math.min(320, openAbove ? above : below))}px`;
    panel.style.top = openAbove ? '' : `${rect.bottom + gap}px`;
    panel.style.bottom = openAbove ? `${height - rect.top + gap}px` : '';
  }

  function handleActionMenuClick(event) {
    const trigger = event.target.closest('.action-menu-trigger');
    if (trigger) {
      if (trigger.disabled) return;
      if (activeActionMenu?.trigger === trigger) {
        closeActionMenu();
        return;
      }
      closeActionMenu();
      const menu = trigger.closest('.action-menu');
      const panel = menu.querySelector('.action-menu-panel');
      activeActionMenu = { menu, trigger, panel };
      if (typeof state === 'object' && state) state.activeActionMenu = activeActionMenu;
      // Keep the panel above neighboring cards and outside their overflow clips.
      document.body.appendChild(panel);
      panel.hidden = false;
      panel.scrollTop = 0;
      trigger.setAttribute('aria-expanded', 'true');
      positionActionMenu();
      if (activeActionMenu) panel.querySelector('.action-menu-item:not(:disabled)')?.focus({ preventScroll: true });
      return;
    }
    if (!activeActionMenu) return;
    const { panel } = activeActionMenu;
    const menuItem = event.target.closest('.action-menu-item');
    if (!panel.contains(event.target) || (menuItem && !menuItem.disabled)) {
      closeActionMenu(panel.contains(document.activeElement));
    }
  }

  function handleActionMenuKeydown(event) {
    if (event.key !== 'Escape' || !activeActionMenu) return;
    if (typeof document !== 'undefined' && typeof document.getElementById === 'function' && document.getElementById('confirm-backdrop')) return;
    event.preventDefault();
    if (typeof event.stopImmediatePropagation === 'function') event.stopImmediatePropagation();
    if (typeof event.stopPropagation === 'function') event.stopPropagation();
    closeActionMenu(true);
  }

  // --- Navigation ---

  document.addEventListener('click', handleActionMenuClick);
  document.addEventListener('keydown', handleActionMenuKeydown, true);
  document.addEventListener('focusin', ({ target }) => {
    if (activeActionMenu && target !== activeActionMenu.trigger && !activeActionMenu.panel.contains(target)) closeActionMenu();
  });
  window.addEventListener('resize', positionActionMenu);
  window.addEventListener('scroll', positionActionMenu, { capture: true, passive: true });

  function navigate(target, replace = false, seriesCard = null) {
    const fromShelf = /^\/libraries(?:\/|$)/.test(location.pathname);
    const scrollTop = fromShelf || /^\/(?:libraries|series|books?)(?:[/?]|$)/.test(target);
    if (fromShelf && !replace) recordShelfAnchor(seriesCard);
    stopPolling();
    closeConfirmModal(false);
    closeModal();
    if (replace) {
      history.replaceState(null, '', target);
    } else {
      const fromPath = location.pathname;
      history.pushState({ fromPath }, '', target);
      if ('scrollRestoration' in history) history.scrollRestoration = 'auto';
    }
    return route({ reuseAuth: true, scrollTop });
  }

  document.addEventListener('click', (e) => {
    const a = e.target.closest('a[data-nav]');
    if (!a) return;
    if (e.metaKey || e.ctrlKey || e.shiftKey || e.altKey || e.button !== 0) return;
    const href = a.getAttribute('href');
    if (!href || href.startsWith('/reader/') || href.startsWith('http')) return;
    if (a.hasAttribute('data-nav-back')) {
      let targetPathname = href;
      try {
        targetPathname = new URL(href, location.origin || 'http://localhost').pathname;
      } catch (_) {
        targetPathname = href.split(/[?#]/)[0] || '/';
      }
      if (typeof history !== 'undefined' && history.state && history.state.fromPath === targetPathname &&
          history.length > 1 && typeof history.back === 'function') {
        e.preventDefault();
        history.back();
        return;
      }
    }
    e.preventDefault();
    navigate(href, false, a.closest('[data-series-id]'));
  });

  window.addEventListener('popstate', (event) => {
    stopPolling();
    closeConfirmModal(false);
    closeModal();
    route({ shelfAnchor: event.state?.shelfAnchor });
  });

  function renderShell(activeNav, innerHTML, searchVal = '') {
    const app = document.getElementById('app');
    if (typeof unmaskApp === 'function') unmaskApp();
    const _i18n = typeof MA === 'object' && MA && MA.i18n ? MA.i18n : null;
    const _t = _i18n && typeof _i18n.t === 'function' ? _i18n.t : (k) => String(k == null ? '' : k);
    const admin = isAdminUser();
    const accountLink = '/account';
    const booklistsActive = activeNav === 'collections' || activeNav === 'readlists';
    const hasSearchVal = Boolean(String(searchVal || '').trim());
    const tabIcon = {
      home: '<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path d="M3 10.5 12 3l9 7.5"/><path d="M5 9.5V20h14V9.5"/></svg>',
      libraries: '<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path d="M4 19.5V5.5A1.5 1.5 0 0 1 5.5 4H9v16H5.5A1.5 1.5 0 0 1 4 18.5Z"/><path d="M9 4h6v16H9z"/><path d="M15 4h3.5A1.5 1.5 0 0 1 20 5.5v13a1.5 1.5 0 0 1-1.5 1.5H15z"/></svg>',
      booklists: '<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path d="M6 4h12a1 1 0 0 1 1 1v15l-7-4-7 4V5a1 1 0 0 1 1-1Z"/></svg>',
      history: '<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><circle cx="12" cy="12" r="9"/><path d="M12 7v5l3 2"/></svg>',
      admin: '<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><circle cx="12" cy="12" r="3"/><path d="M19.4 15a1.65 1.65 0 0 0 .33 1.82l.06.06a2 2 0 1 1-2.83 2.83l-.06-.06a1.65 1.65 0 0 0-1.82-.33 1.65 1.65 0 0 0-1 1.51V21a2 2 0 1 1-4 0v-.09a1.65 1.65 0 0 0-1-1.51 1.65 1.65 0 0 0-1.82.33l-.06.06a2 2 0 1 1-2.83-2.83l.06-.06a1.65 1.65 0 0 0 .33-1.82 1.65 1.65 0 0 0-1.51-1H3a2 2 0 1 1 0-4h.09a1.65 1.65 0 0 0 1.51-1 1.65 1.65 0 0 0-.33-1.82l-.06-.06a2 2 0 1 1 2.83-2.83l.06.06a1.65 1.65 0 0 0 1.82.33h.08a1.65 1.65 0 0 0 1-1.51V3a2 2 0 1 1 4 0v.09a1.65 1.65 0 0 0 1 1.51h.08a1.65 1.65 0 0 0 1.82-.33l.06-.06a2 2 0 1 1 2.83 2.83l-.06.06a1.65 1.65 0 0 0-.33 1.82v.08a1.65 1.65 0 0 0 1.51 1H21a2 2 0 1 1 0 4h-.09a1.65 1.65 0 0 0-1.51 1Z"/></svg>',
      account: '<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><circle cx="12" cy="8" r="4"/><path d="M4 20c1.5-4 4.5-6 8-6s6.5 2 8 6"/></svg>',
    };
    const langControlHTML = _i18n && typeof _i18n.renderLangControlHTML === 'function' ? _i18n.renderLangControlHTML({ id: 'lang-toggle-btn' }) : '';
    app.innerHTML = `
      <header class="topbar${hasSearchVal ? ' mobile-search-open' : ''}">
        <div class="topbar-inner">
          <a href="/" data-nav class="brand">
            <img class="brand-mark" src="${brandIconURL(state.theme)}" alt="">
            <span>MangaAlpha</span>
          </a>
          <nav class="topnav">
            <a href="/" data-nav class="${activeNav === 'home' ? 'active' : ''}">${esc(_t('书架'))}</a>
            <a href="/libraries" data-nav class="${activeNav === 'libraries' ? 'active' : ''}">${esc(_t('浏览书库'))}</a>
            <a href="/collections" data-nav class="${activeNav === 'collections' ? 'active' : ''}">${esc(_t('收藏夹'))}</a>
            <a href="/readlists" data-nav class="${activeNav === 'readlists' ? 'active' : ''}">${esc(_t('阅读列表'))}</a>
            <a href="/history" data-nav class="${activeNav === 'history' ? 'active' : ''}">${esc(_t('历史'))}</a>
            ${admin
              ? `<a href="/admin" data-nav class="${activeNav === 'admin' ? 'active' : ''}">${esc(_t('管理后台'))}</a>`
              : `<a href="/account" data-nav class="${activeNav === 'account' ? 'active' : ''}">${esc(_t('账号设置'))}</a>`}
          </nav>
          <form class="topbar-search" id="global-search-form">
            <span class="search-icon">⌕</span>
            <input type="text" id="global-search-input" placeholder="${esc(_t('搜索书名、原目录名、作者…'))}" value="${esc(searchVal)}">
          </form>
          <div class="topbar-actions">
            <button type="button" class="btn btn-sm mobile-search-btn" id="mobile-search-toggle-btn" aria-label="${esc(_t('搜索'))}" aria-expanded="${hasSearchVal ? 'true' : 'false'}" aria-controls="global-search-form" title="${esc(_t('搜索书名、原目录名、作者'))}">⌕</button>
            <button type="button" class="btn btn-sm" id="theme-toggle-btn" data-theme-btn title="${esc(themeButtonTitle(state.themeMode))}">${esc(themeButtonLabel(state.themeMode))}</button>
            ${langControlHTML}
            ${state.auth.username ? `<a href="${accountLink}" data-nav class="user-pill${activeNav === 'account' ? ' active' : ''}" title="${esc(_t('个人账号设置、显示偏好与 API Key'))}">${esc(state.auth.username)}</a>` : ''}
            ${isAndroidClient() && (activeNav === 'admin' || activeNav === 'account') ? androidSettingsLink() : ''}
            ${admin && activeNav === 'admin' && isAndroidLocalClient() ? `<a class="btn btn-sm" href="/__android/stop">${esc(_t('停止服务'))}</a>` : ''}
            <button type="button" class="btn btn-sm topbar-logout-btn" id="logout-btn">${esc(_t('退出'))}</button>
          </div>
        </div>
      </header>
      <main class="page-shell" id="page-content">${innerHTML}</main>
      <nav class="mobile-tabbar" id="mobile-tabbar" aria-label="${esc(_t('移动端主导航'))}">
        <a href="/" data-nav class="mobile-tabbar-item${activeNav === 'home' ? ' active' : ''}" data-mobile-tab="home"${activeNav === 'home' ? ' aria-current="page"' : ''}>
          <span class="mobile-tabbar-icon" aria-hidden="true">${tabIcon.home}</span>
          <span class="mobile-tabbar-label">${esc(_t('书架'))}</span>
        </a>
        <a href="/libraries" data-nav class="mobile-tabbar-item${activeNav === 'libraries' ? ' active' : ''}" data-mobile-tab="libraries"${activeNav === 'libraries' ? ' aria-current="page"' : ''}>
          <span class="mobile-tabbar-icon" aria-hidden="true">${tabIcon.libraries}</span>
          <span class="mobile-tabbar-label">${esc(_t('书库'))}</span>
        </a>
        <a href="/collections" data-nav class="mobile-tabbar-item${booklistsActive ? ' active' : ''}" data-mobile-tab="booklists"${booklistsActive ? ' aria-current="page"' : ''}>
          <span class="mobile-tabbar-icon" aria-hidden="true">${tabIcon.booklists}</span>
          <span class="mobile-tabbar-label">${esc(_t('书单'))}</span>
        </a>
        <a href="/history" data-nav class="mobile-tabbar-item${activeNav === 'history' ? ' active' : ''}" data-mobile-tab="history"${activeNav === 'history' ? ' aria-current="page"' : ''}>
          <span class="mobile-tabbar-icon" aria-hidden="true">${tabIcon.history}</span>
          <span class="mobile-tabbar-label">${esc(_t('历史'))}</span>
        </a>
        ${admin
          ? `<a href="/admin" data-nav class="mobile-tabbar-item${activeNav === 'admin' ? ' active' : ''}" data-mobile-tab="admin"${activeNav === 'admin' ? ' aria-current="page"' : ''}>
               <span class="mobile-tabbar-icon" aria-hidden="true">${tabIcon.admin}</span>
               <span class="mobile-tabbar-label">${esc(_t('管理'))}</span>
             </a>`
          : `<a href="/account" data-nav class="mobile-tabbar-item${activeNav === 'account' ? ' active' : ''}" data-mobile-tab="account"${activeNav === 'account' ? ' aria-current="page"' : ''}>
               <span class="mobile-tabbar-icon" aria-hidden="true">${tabIcon.account}</span>
               <span class="mobile-tabbar-label">${esc(_t('我的'))}</span>
             </a>`}
      </nav>
    `;
    const mobileSearchBtn = document.getElementById('mobile-search-toggle-btn');
    if (mobileSearchBtn) {
      mobileSearchBtn.onclick = () => {
        const header = app.querySelector ? app.querySelector('.topbar') : null;
        if (!header || !header.classList) return;
        const opened = header.classList.toggle('mobile-search-open');
        mobileSearchBtn.setAttribute('aria-expanded', opened ? 'true' : 'false');
        if (opened) {
          const searchInput = document.getElementById('global-search-input');
          if (searchInput && typeof searchInput.focus === 'function') searchInput.focus();
        }
      };
    }
    document.getElementById('theme-toggle-btn').onclick = () => {
      setThemeMode(nextThemeMode(state.themeMode));
    };
    if (_i18n && typeof _i18n.bindLangControls === 'function') _i18n.bindLangControls(app);
    document.getElementById('logout-btn').onclick = async () => {
      try { await api('/admin/api/auth/logout', { method: 'POST', allow401: true }); } catch (_) {}
      state.authCheckedAt = 0;
      bumpCoverVersion();
      state.auth = { claimed: true, authenticated: false, userId: '', username: '', role: '', isAdmin: false, allowNsfw: false, showNsfw: false, allLibraries: false, authorizedLibrariesCount: 0, hasHiddenLibraries: false, version: '', codename: '', codenameQuote: '' };
      state.libraries = [];
      state.taxonomies = { loaded: false, key: '', genres: [], tags: [], publishers: [] };
      state.updateStatus = null;
      resetDisplayPrefs();
      navigate('/login', true);
    };
    document.getElementById('global-search-form').onsubmit = (e) => {
      e.preventDefault();
      const q = document.getElementById('global-search-input').value.trim();
      navigate(q ? `/libraries?q=${encodeURIComponent(q)}` : '/libraries');
    };
  }

  const mergedWorks = () => localStorage.getItem('fk115_merge_bangumi') === '1';

  function seriesVersionURL(seriesID) {
    return `/series/${encodeURIComponent(seriesID)}?versions=1`;
  }

  function seriesCardHTML(s, libraryID = '') {
    const _t = (k, v = undefined) => (typeof MA === 'object' && MA && MA.i18n && typeof MA.i18n.t === 'function' ? MA.i18n.t(k, v) : (k == null ? '' : String(k)).replace(/\{(\w+)\}/g, (m, n) => (v && Object.prototype.hasOwnProperty.call(v, n) && v[n] != null ? String(v[n]) : m)));
    const meta = s.metadata || {};
    const title = meta.title || s.name || _t('未命名');
    const origDiff = s.name && s.name !== title ? s.name : '';
    const isOneShot = Boolean(s.oneshot);
    const pendingOverlay = typeof pendingSeriesCardOverlay === 'function' ? pendingSeriesCardOverlay(s) : null;
    const unread = pendingOverlay ? pendingOverlay.unread : Number(s.booksUnreadCount || 0);
    const total = Number(s.booksCount || 0);
    const read = pendingOverlay ? pendingOverlay.read : Number(s.booksReadCount || 0);
    const hasPendingSync = Boolean(pendingOverlay && pendingOverlay.hasPending);
    const pct = total > 0 ? Math.min(100, Math.round((read / total) * 100)) : 0;
    const score = typeof s.bgmScore === 'number' && s.bgmScore > 0 ? s.bgmScore.toFixed(1) : '';
    const sourceText = !libraryID ? librarySourceText(s.libraryId) : '';
    const subText = isOneShot
      ? (origDiff ? _t('单篇 · {orig}', { orig: origDiff }) : _t('单篇'))
      : (origDiff || _t('共 {n} 册', { n: total }));
    const subTooltip = isOneShot
      ? subText
      : (origDiff && total > 0 ? _t('{orig} · 共 {n} 册', { orig: origDiff, n: total }) : subText);
    const href = mergedWorks() && s.bgmSubjectId && !isOneShot
      ? seriesVersionURL(s.id)
      : `/series/${encodeURIComponent(s.id)}`;
    return html`
      <a href="${rawHtml(href)}" data-nav class="poster-card" data-series-id="${s.id}"${rawHtml(isOneShot ? ' data-oneshot="1"' : '')}>
        <div class="poster-thumb">
          <img loading="lazy" src="${rawHtml(coverThumbURL('series', s.id))}" alt="${title}">
          ${score ? rawHtml(html`<span class="poster-badge-top-left" title="${_t('Bangumi 评分 {score}', { score })}">★ ${score}</span>`) : ''}
          ${unread > 0 ? rawHtml(html`<span class="poster-badge-top-right" title="${_t('{n} 册未读', { n: unread })}">${unread}</span>`) : ''}
          ${isOneShot ? rawHtml(html`<span class="poster-badge-bottom-left" title="${_t('单篇 (One-shot)')}">${_t('单篇')}</span>`) : ''}
          ${hasPendingSync ? rawHtml(html`<span class="poster-badge-bottom-right" data-pending-sync-series="${s.id}">${_t('待同步')}</span>`) : ''}
          ${read > 0 ? rawHtml(html`<div class="poster-progress-bar" title="${_t('已读 {read} / {total} 册', { read, total })}"><span style="width:${pct}%"></span></div>`) : ''}
        </div>
        <div class="poster-body">
          <div class="poster-title" title="${title}">${title}</div>
          <div class="poster-sub" title="${subTooltip}">${subText}</div>
          ${sourceText ? rawHtml(html`<div class="poster-source" title="${sourceText}">${sourceText}</div>`) : ''}
        </div>
      </a>
    `;
  }

  // A quiet placeholder grid used while the shelf list is still loading, so the
  // first paint keeps the same rhythm as the real poster grid.
  function posterSkeletonHTML(count = 12) {
    const titleWidths = [84, 72, 90, 68];
    const metaWidths = [48, 56, 42, 54];
    const blocks = [];
    for (let i = 0; i < Math.max(1, count); i += 1) {
      const tw = titleWidths[i % titleWidths.length];
      const mw = metaWidths[i % metaWidths.length];
      blocks.push(`<div class="poster-card poster-card-skeleton" aria-hidden="true">
        <div class="poster-thumb"></div>
        <div class="poster-body">
          <div class="skeleton-line skeleton-line-title" style="width:${tw}%"></div>
          <div class="skeleton-line skeleton-line-meta" style="width:${mw}%"></div>
        </div>
      </div>`);
    }
    return blocks.join('');
  }

  function posterSkeletonGridHTML(count = 12) {
    return `<div class="poster-grid" aria-hidden="true">${posterSkeletonHTML(count)}</div>`;
  }

  // Human-readable summaries for the currently applied shelf filters.
  const FILTER_CHIP_DEFS = [
    { key: 'q', label: '关键词' },
    { key: 'read_status', label: '阅读', values: { UNREAD: '未读', IN_PROGRESS: '阅读中', READ: '已读完' } },
    { key: 'scrape_status', label: '匹配', values: { matched: '已匹配', manual: '手动指定', ambiguous: '同名待确认', unmatched: '未匹配', none: '尚未刮削', pending: '尚未刮削' } },
    { key: 'oneshot', label: '形态', values: { true: '单本 One-Shot', false: '多卷系列' } },
    { key: 'status', label: '连载', values: { ONGOING: '连载中', ENDED: '已完结', HIATUS: '休刊', ABANDONED: '中止' } },
    { key: 'nsfw', label: '分级', values: { exclude: '排除 NSFW', false: '排除 NSFW', only: '仅看 NSFW', true: '仅看 NSFW' }, ignoreValues: { all: true }, excludeValues: { exclude: true, false: true } },
    { key: 'genre_all', legacyKey: 'genre', label: '类型', multi: true },
    { key: 'exclude_genre', label: '排除类型', multi: true, exclude: true },
    { key: 'tag_all', legacyKey: 'tag', label: '标签', multi: true },
    { key: 'exclude_tag', label: '排除标签', multi: true, exclude: true },
    { key: 'publisher', label: '出版社' },
    { key: 'author', label: '作者' },
  ];

  function filterChipsHTML(sp) {
    const _t = (k, v = undefined) => (typeof MA === 'object' && MA && MA.i18n && typeof MA.i18n.t === 'function' ? MA.i18n.t(k, v) : (k == null ? '' : String(k)).replace(/\{(\w+)\}/g, (m, n) => (v && Object.prototype.hasOwnProperty.call(v, n) && v[n] != null ? String(v[n]) : m)));
    const chips = [];
    const readMulti = (key) => {
      if (!sp) return [];
      const list = typeof sp.getAll === 'function' ? sp.getAll(key) : [sp.get(key)];
      return list.map((v) => String(v || '').trim()).filter(Boolean);
    };
    for (const def of FILTER_CHIP_DEFS) {
      if (def.multi) {
        const seen = new Set();
        const combined = readMulti(def.key).concat(def.legacyKey ? readMulti(def.legacyKey) : []);
        for (const val of combined) {
          if (seen.has(val)) continue;
          seen.add(val);
          const extraCls = def.exclude ? ' filter-chip-exclude' : '';
          chips.push(`<button type="button" class="chip chip-removable${extraCls}" data-filter-clear="${esc(def.key)}" data-filter-value="${esc(val)}" title="${esc(_t('移除该筛选条件'))}">${esc(_t(def.label))}<strong>${esc(val)}</strong><span class="chip-x" aria-hidden="true">×</span></button>`);
        }
        continue;
      }
      const raw = (sp.get(def.key) || '').trim();
      if (!raw) continue;
      if (def.ignoreValues && Object.prototype.hasOwnProperty.call(def.ignoreValues, raw.toLowerCase())) continue;
      // Own-property lookup only: values such as `constructor`/`toString` must
      // render as the raw filter value, never as inherited function source.
      const text = def.values && Object.prototype.hasOwnProperty.call(def.values, raw)
        ? _t(def.values[raw])
        : raw;
      const isExclude = Boolean(def.exclude || (def.excludeValues && Object.prototype.hasOwnProperty.call(def.excludeValues, raw.toLowerCase())));
      const extraCls = isExclude ? ' filter-chip-exclude' : '';
      chips.push(`<button type="button" class="chip chip-removable${extraCls}" data-filter-clear="${esc(def.key)}" title="${esc(_t('移除该筛选条件'))}">${esc(_t(def.label))}<strong>${esc(text)}</strong><span class="chip-x" aria-hidden="true">×</span></button>`);
    }
    if (chips.length > 1) chips.push(`<button type="button" class="chip chip-clear" id="f-clear-all">${esc(_t('清除全部'))}</button>`);
    return chips.join('');
  }

  // --- Setup & Login Views ---

  function renderSetup() {
    const _i18n = typeof MA === 'object' && MA && MA.i18n ? MA.i18n : null;
    const _t = _i18n && typeof _i18n.t === 'function' ? _i18n.t : (k) => String(k == null ? '' : k);
    document.title = _t('初始化管理员 · MangaAlpha');
    const app = document.getElementById('app');
    if (typeof unmaskApp === 'function') unmaskApp();
    const langControlHTML = _i18n && typeof _i18n.renderLangControlHTML === 'function' ? _i18n.renderLangControlHTML({ id: 'setup-lang-btn' }) : '';
    app.innerHTML = `
      <div class="auth-screen">
        <form class="auth-card" id="setup-form">
          <div style="display:flex;flex-wrap:wrap;align-items:center;justify-content:space-between;gap:8px">
            <div class="brand"><img class="brand-mark" src="${brandIconURL(state.theme)}" alt=""><span>MangaAlpha</span></div>
            <div style="display:flex;flex-wrap:wrap;gap:8px">
              <button type="button" class="btn btn-sm" id="setup-theme-btn" data-theme-btn title="${esc(themeButtonTitle(state.themeMode))}">${esc(themeButtonLabel(state.themeMode))}</button>
              ${langControlHTML}
              ${isAndroidClient() ? androidSettingsLink() : ''}
            </div>
          </div>
          <h1>${esc(_t('初始化管理员账号'))}</h1>
          <p class="lead">${esc(_t('欢迎使用 MangaAlpha。首次启用后请设置管理员用户名与登录密码，设置完成后书架、Komga 与 OPDS 接口均受鉴权保护。'))}</p>
          <div class="field">
            <label for="setup-user">${esc(_t('管理员用户名'))}</label>
            <input id="setup-user" type="text" autocomplete="username" placeholder="${esc(_t('请自定义用户名（2-64 个字符）'))}" required>
          </div>
          <div class="field">
            <label for="setup-pass">${esc(_t('登录密码'))}</label>
            <input id="setup-pass" type="password" autocomplete="new-password" placeholder="${esc(_t('至少 8 位字符'))}" required>
          </div>
          <div class="field">
            <label for="setup-pass2">${esc(_t('确认登录密码'))}</label>
            <input id="setup-pass2" type="password" autocomplete="new-password" placeholder="${esc(_t('再次输入登录密码'))}" required>
          </div>
          <button type="submit" class="btn btn-primary btn-lg" style="width:100%;margin-top:6px" id="setup-submit">${esc(_t('完成初始化并进入书架'))}</button>
        </form>
      </div>`;
    document.getElementById('setup-theme-btn').onclick = () => setThemeMode(nextThemeMode(state.themeMode));
    if (_i18n && typeof _i18n.bindLangControls === 'function') _i18n.bindLangControls(app);
    focusIfDesktop(document.getElementById('setup-user'));
    document.getElementById('setup-form').onsubmit = async (e) => {
      e.preventDefault();
      const username = document.getElementById('setup-user').value.trim();
      const password = document.getElementById('setup-pass').value;
      const password2 = document.getElementById('setup-pass2').value;
      if (username.length < 2) { toast(_t('用户名至少需要 2 个字符'), 'error'); return; }
      if (password.length < 8) { toast(_t('密码至少需要 8 位字符'), 'error'); return; }
      if (password !== password2) { toast(_t('两次输入的密码不一致'), 'error'); return; }
      const btn = document.getElementById('setup-submit');
      btn.disabled = true;
      try {
        const timeoutMs = typeof resolveAuthTimeoutMs === 'function' ? resolveAuthTimeoutMs() : 8000;
        const callSetup = (signal) => api('/admin/api/auth/setup', {
          method: 'POST',
          body: { username, password },
          allow401: true,
          ...(signal ? { signal } : {}),
        });
        const res = typeof withRequestTimeout === 'function'
          ? await withRequestTimeout(callSetup, { timeoutMs, code: 'AUTH_SETUP_TIMEOUT', message: _t('初始化请求超时，请检查网络后重试') })
          : await callSetup();
        state.authCheckedAt = 0;
        state.auth = {
          claimed: true, authenticated: true, userId: res.userId || 'admin', username: res.username,
          role: res.role || 'admin', isAdmin: true, allowNsfw: true, showNsfw: false, allLibraries: true,
          authorizedLibrariesCount: Number(res.authorizedLibrariesCount || 0), hasHiddenLibraries: Boolean(res.hasHiddenLibraries),
          version: res.version || '', codename: res.codename || '', codenameQuote: res.codenameQuote || '',
        };
        bumpCoverVersion();
        state.libraries = [];
        state.taxonomies = { loaded: false, key: '', genres: [], tags: [], publishers: [] };
        resetDisplayPrefs();
        toast(_t('管理员账号设置成功'));
        navigate('/', true);
      } catch (err) {
        toast(err.message, 'error');
        btn.disabled = false;
      }
    };
  }

  function renderLogin() {
    const _i18n = typeof MA === 'object' && MA && MA.i18n ? MA.i18n : null;
    const _t = _i18n && typeof _i18n.t === 'function' ? _i18n.t : (k) => String(k == null ? '' : k);
    document.title = _t('登录 · MangaAlpha');
    const params = new URLSearchParams(location.search);
    const redirect = params.get('redirect') || '/';
    const app = document.getElementById('app');
    if (typeof unmaskApp === 'function') unmaskApp();
    const langControlHTML = _i18n && typeof _i18n.renderLangControlHTML === 'function' ? _i18n.renderLangControlHTML({ id: 'login-lang-btn' }) : '';
    app.innerHTML = `
      <div class="auth-screen">
        <form class="auth-card" id="login-form">
          <div style="display:flex;flex-wrap:wrap;align-items:center;justify-content:space-between;gap:8px">
            <div class="brand"><img class="brand-mark" src="${brandIconURL(state.theme)}" alt=""><span>MangaAlpha</span></div>
            <div style="display:flex;flex-wrap:wrap;gap:8px">
              <button type="button" class="btn btn-sm" id="login-theme-btn" data-theme-btn title="${esc(themeButtonTitle(state.themeMode))}">${esc(themeButtonLabel(state.themeMode))}</button>
              ${langControlHTML}
              ${isAndroidClient() ? androidSettingsLink() : ''}
            </div>
          </div>
          <h1>${esc(_t('登录书架'))}</h1>
          <p class="lead">${esc(_t('请输入用户名与密码访问漫画书库与内置阅读器。'))}</p>
          <div class="field">
            <label for="login-user">${esc(_t('用户名'))}</label>
            <input id="login-user" type="text" autocomplete="username" placeholder="${esc(_t('请输入用户名'))}" required>
          </div>
          <div class="field">
            <label for="login-pass">${esc(_t('密码'))}</label>
            <input id="login-pass" type="password" autocomplete="current-password" placeholder="${esc(_t('登录密码'))}" required>
          </div>
          <button type="submit" class="btn btn-primary btn-lg" style="width:100%;margin-top:6px" id="login-submit">${esc(_t('登录'))}</button>
        </form>
      </div>`;
    document.getElementById('login-theme-btn').onclick = () => setThemeMode(nextThemeMode(state.themeMode));
    if (_i18n && typeof _i18n.bindLangControls === 'function') _i18n.bindLangControls(app);
    focusIfDesktop(document.getElementById('login-user'));
    document.getElementById('login-form').onsubmit = async (e) => {
      e.preventDefault();
      const username = document.getElementById('login-user').value.trim();
      const password = document.getElementById('login-pass').value;
      const btn = document.getElementById('login-submit');
      btn.disabled = true;
      try {
        const timeoutMs = typeof resolveAuthTimeoutMs === 'function' ? resolveAuthTimeoutMs() : 8000;
        const callLogin = (signal) => api('/admin/api/auth/login', {
          method: 'POST',
          body: { username, password },
          allow401: true,
          ...(signal ? { signal } : {}),
        });
        const res = typeof withRequestTimeout === 'function'
          ? await withRequestTimeout(callLogin, { timeoutMs, code: 'AUTH_LOGIN_TIMEOUT', message: _t('登录请求超时，请检查网络后重试') })
          : await callLogin();
        state.authCheckedAt = 0;
        state.auth = {
          claimed: true, authenticated: true, userId: res.userId || '', username: res.username,
          role: res.role || 'user', isAdmin: Boolean(res.isAdmin), allowNsfw: Boolean(res.allowNsfw),
          showNsfw: Boolean(res.showNsfw), allLibraries: Boolean(res.allLibraries),
          authorizedLibrariesCount: Number(res.authorizedLibrariesCount || 0), hasHiddenLibraries: Boolean(res.hasHiddenLibraries),
          version: res.version || '', codename: res.codename || '', codenameQuote: res.codenameQuote || '',
        };
        bumpCoverVersion();
        state.libraries = [];
        state.taxonomies = { loaded: false, key: '', genres: [], tags: [], publishers: [] };
        resetDisplayPrefs();
        navigate(safeRedirectTarget(redirect), true);
      } catch (err) {
        toast(err.message || _t('用户名或密码错误'), 'error');
        btn.disabled = false;
      }
    };
  }

  // --- Realtime Watch & CloudDrive2 Helpers ---

  const REALTIME_WATCH_GUIDE_URL = 'https://malpha.cc/guide/realtime-watch';
  const REALTIME_WATCH_CD2_GUIDE_URL = 'https://malpha.cc/guide/realtime-watch#clouddrive2';

  function realtimeWatchGuideLinkHTML(label = '', url = REALTIME_WATCH_GUIDE_URL) {
    const _t = (k, v = undefined) => (typeof MA === 'object' && MA && MA.i18n && typeof MA.i18n.t === 'function' ? MA.i18n.t(k, v) : (k == null ? '' : String(k)).replace(/\{(\w+)\}/g, (m, n) => (v && Object.prototype.hasOwnProperty.call(v, n) && v[n] != null ? String(v[n]) : m)));
    const text = label ? _t(label) : _t('查看跨机 watch-agent 与 CD2 实时监控指南 ↗');
    return `<a href="${esc(url)}" target="_blank" rel="noopener noreferrer" style="color:var(--accent)">${esc(text)}</a>`;
  }

  function collectSweepLocalLibraries(targetLibs, libByID) {
    const seen = new Set();
    const out = [];
    const addIfLocal = (lib) => {
      if (!lib || lib.providerType !== 'local' || lib.enabled === false || lib.cryptEnabled) return;
      const root = String(lib.rootPath || '').trim();
      if (!root || seen.has(lib.id)) return;
      seen.add(lib.id);
      out.push(lib);
    };
    (targetLibs || []).forEach((lib) => {
      if (!lib) return;
      if (lib.providerType === 'union') {
        (lib.unionLayers || []).forEach((ly) => {
          if (!ly || ly.providerType !== 'local') return;
          const member = libByID && typeof libByID.get === 'function' ? libByID.get(ly.memberLibraryId) : null;
          addIfLocal(member);
        });
      } else {
        addIfLocal(lib);
      }
    });
    return out;
  }

  function mountSweepWatchProbe({ slot, targetLibs, libByID }) {
    const _t = (k, v = undefined) => (typeof MA === 'object' && MA && MA.i18n && typeof MA.i18n.t === 'function' ? MA.i18n.t(k, v) : (k == null ? '' : String(k)).replace(/\{(\w+)\}/g, (m, n) => (v && Object.prototype.hasOwnProperty.call(v, n) && v[n] != null ? String(v[n]) : m)));
    const localTargets = collectSweepLocalLibraries(targetLibs, libByID);
    const watchState = {
      ready: false,
      supportedLibs: [],
      initialChecked: false,
      touched: false,
      probePromise: null,
    };
    if (!slot || localTargets.length === 0) {
      return watchState;
    }
    const hasUnionOrMixed = (targetLibs || []).some((l) => l && (l.providerType === 'union' || l.providerType !== 'local'));
    watchState.probePromise = Promise.all(
      localTargets.map((lib) => api('/admin/api/localfs/probe', {
        method: 'POST',
        body: { path: lib.rootPath },
      }).catch(() => null)),
    ).then((results) => {
      if (slot.isConnected === false) return;
      const supportedLibs = localTargets.filter((_, idx) => Boolean(results[idx] && results[idx].watchSupported === true));
      if (supportedLibs.length >= 1) {
        const allEnabled = supportedLibs.every((lib) => Boolean(lib.watchEnabled));
        const partialLocal = supportedLibs.length < localTargets.length;
        watchState.ready = true;
        watchState.supportedLibs = supportedLibs;
        watchState.initialChecked = allEnabled;
        const scopeNote = hasUnionOrMixed || partialLocal
          ? `<div class="field-hint" style="margin:4px 0 0 24px">${esc(partialLocal ? _t('作用于本地书库（仅受支持的本地目录），可在书库「编辑」中随时调整。') : _t('作用于本地书库，可在书库「编辑」中随时调整。'))}</div>`
          : '';
        slot.innerHTML = `
          <div class="field" id="sweep-watch-field">
            <label class="check-row">
              <input type="checkbox" id="sweep-watch-enabled" ${allEnabled ? 'checked' : ''}>
              <span>${esc(_t('同时开启文件实时监控（发现新书自动增量入库并纯离线刮削）'))}</span>
            </label>
            ${scopeNote}
          </div>`;
        const cb = (slot.querySelector && slot.querySelector('#sweep-watch-enabled')) || document.getElementById('sweep-watch-enabled');
        if (cb) {
          cb.onchange = () => {
            watchState.touched = true;
          };
        }
      } else {
        watchState.ready = false;
        watchState.supportedLibs = [];
        slot.innerHTML = `
          <div class="field-hint" id="sweep-watch-unsupported-hint" style="margin:0 0 12px">
            ${esc(_t('当前本地目录挂载类型不支持原生实时监控'))} · ${realtimeWatchGuideLinkHTML(_t('跨机实时监控 / CD2 配置指南 ↗'), REALTIME_WATCH_GUIDE_URL)}
          </div>`;
      }
    });
    return watchState;
  }

  async function applySweepWatchChanges(watchState, slot, libByID) {
    if (!watchState || !watchState.ready || !watchState.supportedLibs || watchState.supportedLibs.length === 0) {
      return { updatedCount: 0 };
    }
    const cb = (slot && slot.querySelector && slot.querySelector('#sweep-watch-enabled')) || document.getElementById('sweep-watch-enabled');
    if (!cb) return { updatedCount: 0 };
    const wantWatch = Boolean(cb.checked);
    if (!watchState.touched && wantWatch === watchState.initialChecked) {
      return { updatedCount: 0 };
    }
    const toUpdate = watchState.supportedLibs.filter((lib) => Boolean(lib.watchEnabled) !== wantWatch);
    if (toUpdate.length === 0) return { updatedCount: 0 };
    let updatedCount = 0;
    try {
      for (const lib of toUpdate) {
        await api(`/admin/api/libraries/${encodeURIComponent(lib.id)}`, {
          method: 'PUT',
          body: { watchEnabled: wantWatch },
        });
        updatedCount += 1;
        lib.watchEnabled = wantWatch;
        if (libByID && typeof libByID.get === 'function') {
          const mem = libByID.get(lib.id);
          if (mem) mem.watchEnabled = wantWatch;
        }
      }
      return { updatedCount };
    } catch (err) {
      if (err && typeof err === 'object') {
        err.updatedCount = updatedCount;
      }
      throw err;
    } finally {
      if (updatedCount > 0 && typeof state === 'object' && state) {
        state.libraries = [];
      }
    }
  }

  function renderLocalWatchFieldHTML(prefix, initialChecked = false) {
    const _t = (k, v = undefined) => (typeof MA === 'object' && MA && MA.i18n && typeof MA.i18n.t === 'function' ? MA.i18n.t(k, v) : (k == null ? '' : String(k)).replace(/\{(\w+)\}/g, (m, n) => (v && Object.prototype.hasOwnProperty.call(v, n) && v[n] != null ? String(v[n]) : m)));
    return `
      <div class="field" id="${esc(prefix)}-watch-field">
        <label class="check-row">
          <input type="checkbox" id="${esc(prefix)}-watch-enabled" ${initialChecked ? 'checked' : ''} disabled>
          <span>${esc(_t('启用本地文件实时监控（发现新书自动增量入库并纯离线刮削）'))}</span>
        </label>
        <div class="field-hint" id="${esc(prefix)}-watch-hint">${esc(_t('正在检测目录挂载类型…'))}</div>
      </div>`;
  }

  function bindLocalWatchField({ prefix, getPath, initialChecked = false, debounceMs = 400, immediate = false, cryptBlocked = false }) {
    const _t = (k, v = undefined) => (typeof MA === 'object' && MA && MA.i18n && typeof MA.i18n.t === 'function' ? MA.i18n.t(k, v) : (k == null ? '' : String(k)).replace(/\{(\w+)\}/g, (m, n) => (v && Object.prototype.hasOwnProperty.call(v, n) && v[n] != null ? String(v[n]) : m)));
    const cb = document.getElementById(`${prefix}-watch-enabled`);
    const hint = document.getElementById(`${prefix}-watch-hint`);
    if (!cb || !hint) {
      return {
        trigger: () => null,
        setCryptBlocked: () => {},
        read: () => false,
        readPatch: () => undefined,
        cancel: () => {},
        flush: () => Promise.resolve(),
      };
    }
    let seq = 0;
    let timer = null;
    let userToggled = false;
    let preferredChecked = Boolean(initialChecked);
    let settled = false;
    let probeError = false;
    let inFlight = null;
    let isCryptBlocked = Boolean(cryptBlocked);
    cb.onchange = () => {
      userToggled = true;
      preferredChecked = Boolean(cb.checked);
    };
    const clearTimer = () => {
      if (timer != null) {
        clearTimeout(timer);
        timer = null;
      }
    };
    const applyCryptBlockedState = () => {
      clearTimer();
      seq += 1;
      inFlight = null;
      probeError = false;
      settled = true;
      cb.disabled = true;
      cb.checked = false;
      hint.textContent = _t('加密书库不支持实时单目录监听，请使用定时或手动全量扫库。');
    };
    const runProbe = () => {
      clearTimer();
      if (isCryptBlocked) {
        applyCryptBlockedState();
        return Promise.resolve();
      }
      const mySeq = ++seq;
      settled = false;
      probeError = false;
      const rawPath = String((typeof getPath === 'function' ? getPath() : '') || '').trim();
      if (!rawPath) {
        cb.disabled = true;
        cb.checked = false;
        hint.innerHTML = esc(_t('填写本地目录路径后将自动检测是否支持实时监控。'));
        probeError = false;
        settled = true;
        inFlight = null;
        return Promise.resolve();
      }
      cb.disabled = true;
      hint.innerHTML = esc(_t('正在检测目录挂载类型…'));
      const p = (async () => {
        let res = null;
        let failedErr = null;
        try {
          res = await api('/admin/api/localfs/probe', { method: 'POST', body: { path: rawPath } });
        } catch (err) {
          failedErr = err;
        }
        if (mySeq !== seq || cb.isConnected === false) return;
        if (failedErr) {
          probeError = true;
          cb.disabled = true;
          hint.innerHTML = failedErr && failedErr.message
            ? esc(_t('检测目录挂载类型失败，本次保存将保留原有实时监控设置（{detail}）。', { detail: String(failedErr.message) }))
            : esc(_t('检测目录挂载类型失败，本次保存将保留原有实时监控设置。'));
        } else if (res && res.watchSupported === true) {
          probeError = false;
          cb.disabled = false;
          cb.checked = userToggled ? preferredChecked : Boolean(initialChecked);
          if (res.watchCaveat) {
            hint.innerHTML = esc(res.watchCaveat);
          } else {
            hint.innerHTML = res.fsType
              ? esc(_t('已检测到本地文件系统（{fsType}），支持原生文件实时监控。', { fsType: '__FS__' })).replace('__FS__', `<code>${esc(res.fsType)}</code>`)
              : esc(_t('当前目录支持原生文件实时监控。'));
          }
        } else {
          probeError = false;
          cb.disabled = true;
          cb.checked = false;
          const reason = (res && res.reason) ? String(res.reason) : _t('当前目录挂载类型不支持本地实时监听。');
          hint.innerHTML = `${esc(reason)} ${realtimeWatchGuideLinkHTML(_t('查看跨机 watch-agent 与 CD2 实时监控指南 ↗'), REALTIME_WATCH_GUIDE_URL)}`;
        }
        settled = true;
        inFlight = null;
      })();
      inFlight = p;
      return p;
    };
    const trigger = (runNow = false) => {
      clearTimer();
      if (isCryptBlocked) {
        applyCryptBlockedState();
        return null;
      }
      seq += 1;
      settled = false;
      probeError = false;
      inFlight = null;
      cb.disabled = true;
      if (runNow || debounceMs <= 0) {
        return runProbe();
      }
      timer = setTimeout(() => {
        timer = null;
        void runProbe();
      }, debounceMs);
      return null;
    };
    if (isCryptBlocked) {
      applyCryptBlockedState();
    } else if (immediate) {
      void runProbe();
    } else if (!String((typeof getPath === 'function' ? getPath() : '') || '').trim()) {
      cb.disabled = true;
      cb.checked = false;
      hint.innerHTML = esc(_t('填写本地目录路径后将自动检测是否支持实时监控。'));
      probeError = false;
      settled = true;
    }
    return {
      trigger,
      setCryptBlocked: (blocked) => {
        const next = Boolean(blocked);
        if (next === isCryptBlocked) {
          if (next) applyCryptBlockedState();
          return;
        }
        isCryptBlocked = next;
        if (next) {
          applyCryptBlockedState();
        } else {
          void trigger(true);
        }
      },
      cancel: () => {
        clearTimer();
        seq += 1;
        inFlight = null;
        settled = false;
        probeError = false;
      },
      flush: () => {
        clearTimer();
        if (isCryptBlocked) {
          applyCryptBlockedState();
          return Promise.resolve();
        }
        return settled ? Promise.resolve() : (inFlight || runProbe());
      },
      read: () => (isCryptBlocked ? false : Boolean(!cb.disabled && cb.checked)),
      readPatch: () => (isCryptBlocked ? false : ((probeError || !settled) ? undefined : Boolean(!cb.disabled && cb.checked))),
    };
  }

  function cd2WatchStatusMeta(cd2Cfg) {
    const _t = (k, v = undefined) => (typeof MA === 'object' && MA && MA.i18n && typeof MA.i18n.t === 'function' ? MA.i18n.t(k, v) : (k == null ? '' : String(k)).replace(/\{(\w+)\}/g, (m, n) => (v && Object.prototype.hasOwnProperty.call(v, n) && v[n] != null ? String(v[n]) : m)));
    const cfg = (cd2Cfg && typeof cd2Cfg === 'object') ? cd2Cfg : {};
    const st = (cfg.status && typeof cfg.status === 'object') ? cfg.status : {};
    const rawState = String(st.state || '').toLowerCase();
    const eventsCount = Number(st.eventsReceived || 0);
    if (!cfg.enabled && (!rawState || rawState === 'disabled')) {
      return { label: _t('未启用'), cls: '', eventsCount };
    }
    if (rawState === 'connected' || st.connected === true) {
      return { label: _t('已连接'), cls: 'badge-success', eventsCount };
    }
    if (rawState === 'connecting') {
      return { label: _t('连接中'), cls: 'badge-accent', eventsCount };
    }
    if (rawState === 'reconnecting' || rawState === 'error') {
      return { label: _t('连接异常'), cls: 'badge-warn', eventsCount };
    }
    return cfg.enabled
      ? { label: _t('连接中'), cls: 'badge-accent', eventsCount }
      : { label: _t('未启用'), cls: '', eventsCount };
  }

  function renderCD2MappingRowsHTML(mappings, physicalLibs) {
    const _t = (k, v = undefined) => (typeof MA === 'object' && MA && MA.i18n && typeof MA.i18n.t === 'function' ? MA.i18n.t(k, v) : (k == null ? '' : String(k)).replace(/\{(\w+)\}/g, (m, n) => (v && Object.prototype.hasOwnProperty.call(v, n) && v[n] != null ? String(v[n]) : m)));
    const rows = Array.isArray(mappings) ? mappings : [];
    const libs = Array.isArray(physicalLibs) ? physicalLibs : [];
    if (rows.length === 0) {
      return `<div class="empty-box" style="padding:10px;font-size:12.5px">${esc(_t('尚未配置路径映射，点击下方「+ 添加路径映射」添加 CD2 路径前缀与物理书库对应关系。'))}</div>`;
    }
    return rows.map((m, idx) => {
      const prefix = String((m && m.cd2Prefix) || '');
      const libID = String((m && m.libraryId) || '');
      const hasLib = libID && libs.some((l) => l.id === libID);
      const optionsHTML = [
        `<option value="">${esc(_t('选择目标物理书库…'))}</option>`,
        ...libs.map((l) => {
          const pLabel = typeof providerLabel === 'function' ? providerLabel(l.providerType, l.webdavAccountName) : String(l.providerType || '');
          const subTag = l.unionParentName ? ` · ${_t('联合子库')}` : '';
          return `<option value="${esc(l.id)}" ${l.id === libID ? 'selected' : ''}>${esc(l.name)}（${esc(pLabel)}${esc(subTag)}）</option>`;
        }),
        ...(libID && !hasLib ? [`<option value="${esc(libID)}" selected>${esc(_t('{id}（未知书库）', { id: libID }))}</option>`] : []),
      ].join('');
      return `
        <div class="cd2-mapping-row" data-cd2-row-idx="${idx}">
          <input type="text" class="cd2-map-prefix" data-cd2-prefix-idx="${idx}" value="${esc(prefix)}" placeholder="${esc(_t('/115open/漫画'))}" aria-label="${esc(_t('CD2 路径前缀'))}">
          <select class="cd2-map-library" data-cd2-lib-idx="${idx}" aria-label="${esc(_t('目标物理书库'))}">${optionsHTML}</select>
          <button type="button" class="btn btn-sm cd2-map-del" data-cd2-del-idx="${idx}">${esc(_t('删除'))}</button>
        </div>`;
    }).join('');
  }

  function renderCD2WatchCardHTML(cd2Cfg, allLibs) {
    const _t = (k, v = undefined) => (typeof MA === 'object' && MA && MA.i18n && typeof MA.i18n.t === 'function' ? MA.i18n.t(k, v) : (k == null ? '' : String(k)).replace(/\{(\w+)\}/g, (m, n) => (v && Object.prototype.hasOwnProperty.call(v, n) && v[n] != null ? String(v[n]) : m)));
    const loadFailed = cd2Cfg === null;
    const cfg = (cd2Cfg && typeof cd2Cfg === 'object') ? cd2Cfg : { enabled: false, baseUrl: '', insecureTls: false, hasToken: false, mappings: [], status: { state: 'disabled', eventsReceived: 0 } };
    const st = (cfg.status && typeof cfg.status === 'object') ? cfg.status : {};
    const meta = cd2WatchStatusMeta(cfg);
    const physicalLibs = (Array.isArray(allLibs) ? allLibs : []).filter((l) => l && l.providerType !== 'union' && l.providerType !== 'gdrive' && l.providerType !== 'remote_ma' && l.providerType !== 'suwayomi' && !l.cryptEnabled);
    const lastError = String(st.lastError || '').trim();
    const errorBoxText = loadFailed
      ? _t('读取 CloudDrive2 配置失败，请刷新页面后重试')
      : (lastError ? _t('最近连接错误：{err}', { err: lastError }) : '');
    const cd2DescHTML = esc(_t('直接订阅 CloudDrive2 的 gRPC-Web {proto} 文件变动流，自动触发对应物理书库的增量入库与纯离线刮削（115 / 本地 CD2 挂载 / WebDAV 物理书库均适用）。', { proto: '__PROTO__' }))
      .replace('__PROTO__', '<code>PushMessage</code>');
    const cd2MapHintHTML = esc(_t('填写 CloudDrive2 内的云盘源路径前缀（如 {example}），并选择对应的目标物理书库（联合库请映射至其物理子库）。', { example: '__EX__' }))
      .replace('__EX__', `<code>${esc(_t('/115open/漫画'))}</code>`);
    return `
      <details class="card cd2-watch-card" id="admin-cd2-watch-card">
        <summary class="cd2-card-summary">
          <span class="cd2-card-title">${esc(_t('CloudDrive2 实时变动订阅'))}</span>
          <span class="cd2-card-badges">
            <span class="badge ${meta.cls}" id="cd2-status-badge">${esc(meta.label)}</span>
            <span class="badge" id="cd2-events-badge">${esc(_t('累计事件 {n}', { n: meta.eventsCount.toLocaleString() }))}</span>
          </span>
        </summary>
        <div class="cd2-card-body" id="cd2-card-body">
          <p class="field-hint" style="margin:10px 0 12px;line-height:1.6">
            ${cd2DescHTML}
            ${realtimeWatchGuideLinkHTML(_t('配置步骤与 Token 权限说明 ↗'), REALTIME_WATCH_CD2_GUIDE_URL)}
          </p>
          <div id="cd2-last-error" class="cd2-error-box" role="alert"${errorBoxText ? '' : ' hidden'}>${errorBoxText ? esc(errorBoxText) : ''}</div>
          <div class="field">
            <label class="check-row">
              <input type="checkbox" id="cd2-enabled" ${cfg.enabled ? 'checked' : ''}>
              <span>${esc(_t('启用 CloudDrive2 实时变动订阅（gRPC-Web PushMessage）'))}</span>
            </label>
          </div>
          <div class="grid-2">
            <div class="field">
              <label for="cd2-base-url">${esc(_t('CloudDrive2 服务器地址'))}</label>
              <input type="url" id="cd2-base-url" value="${esc(cfg.baseUrl || '')}" placeholder="http://127.0.0.1:19798">
            </div>
            <div class="field">
              <label for="cd2-token">API Token</label>
              <input type="password" id="cd2-token" autocomplete="off" value="" placeholder="${esc(cfg.hasToken ? _t('已保存，留空保留现有') : _t('输入 CloudDrive2 API Token'))}">
              <label class="check-row" id="cd2-clear-token-wrap" style="margin-top:6px;${cfg.hasToken ? '' : 'display:none'}">
                <input type="checkbox" id="cd2-clear-token">
                <span>${esc(_t('清空已保存 Token'))}</span>
              </label>
            </div>
          </div>
          <div class="field">
            <label class="check-row">
              <input type="checkbox" id="cd2-insecure-tls" ${cfg.insecureTls ? 'checked' : ''}>
              <span>${esc(_t('跳过 TLS 证书校验（局域网自签名 HTTPS 可选）'))}</span>
            </label>
          </div>
          <div class="field">
            <div class="field-label-row">
              <label>${esc(_t('路径前缀 → 物理书库映射表'))}</label>
              <button type="button" class="btn btn-sm" id="cd2-add-mapping-btn">${esc(_t('+ 添加路径映射'))}</button>
            </div>
            <div class="field-hint" style="margin-bottom:8px">${cd2MapHintHTML}</div>
            <div id="cd2-mappings-list" class="cd2-mappings-list">${renderCD2MappingRowsHTML(cfg.mappings || [], physicalLibs)}</div>
          </div>
          <div id="cd2-test-result" class="cd2-test-result" hidden></div>
          <div style="display:flex;gap:8px;flex-wrap:wrap;margin-top:12px">
            <button type="button" class="btn" id="cd2-test-btn">${esc(_t('测试连接'))}</button>
            <button type="button" class="btn btn-primary" id="cd2-save-btn"${loadFailed ? ' disabled' : ''}>${esc(_t('保存并应用'))}</button>
          </div>
        </div>
      </details>`;
  }

  function bindCD2WatchCard(body, cd2Cfg, allLibs) {
    const _t = (k, v = undefined) => (typeof MA === 'object' && MA && MA.i18n && typeof MA.i18n.t === 'function' ? MA.i18n.t(k, v) : (k == null ? '' : String(k)).replace(/\{(\w+)\}/g, (m, n) => (v && Object.prototype.hasOwnProperty.call(v, n) && v[n] != null ? String(v[n]) : m)));
    const card = (body && body.querySelector && body.querySelector('#admin-cd2-watch-card')) || document.getElementById('admin-cd2-watch-card');
    if (!card) return;
    const loadFailed = cd2Cfg === null;
    const physicalLibs = (Array.isArray(allLibs) ? allLibs : []).filter((l) => l && l.providerType !== 'union' && l.providerType !== 'gdrive' && l.providerType !== 'remote_ma' && l.providerType !== 'suwayomi' && !l.cryptEnabled);
    let currentCfg = (cd2Cfg && typeof cd2Cfg === 'object') ? cd2Cfg : { enabled: false, baseUrl: '', insecureTls: false, hasToken: false, mappings: [], status: {} };
    let draftMappings = Array.isArray(currentCfg.mappings)
      ? currentCfg.mappings.map((m) => ({ cd2Prefix: String((m && m.cd2Prefix) || ''), libraryId: String((m && m.libraryId) || '') }))
      : [];

    const bySel = (id) => (card.querySelector && card.querySelector(`#${id}`)) || document.getElementById(id);
    const listEl = bySel('cd2-mappings-list');
    const addBtn = bySel('cd2-add-mapping-btn');
    const testBtn = bySel('cd2-test-btn');
    const saveBtn = bySel('cd2-save-btn');
    const testResultEl = bySel('cd2-test-result');
    const statusBadgeEl = bySel('cd2-status-badge');
    const eventsBadgeEl = bySel('cd2-events-badge');
    const lastErrorEl = bySel('cd2-last-error');
    const tokenInputEl = bySel('cd2-token');
    const clearTokenCb = bySel('cd2-clear-token');

    if (loadFailed) {
      if (lastErrorEl) {
        lastErrorEl.textContent = _t('读取 CloudDrive2 配置失败，请刷新页面后重试');
        lastErrorEl.hidden = false;
      }
      if (saveBtn) {
        saveBtn.disabled = true;
      }
    }

    if (tokenInputEl) {
      tokenInputEl.oninput = () => {
        if (String(tokenInputEl.value || '').trim() !== '' && clearTokenCb) {
          clearTokenCb.checked = false;
        }
      };
    }
    if (clearTokenCb) {
      clearTokenCb.onchange = () => {
        if (clearTokenCb.checked && tokenInputEl) {
          tokenInputEl.value = '';
        }
      };
    }

    const syncDraftFromDOM = () => {
      if (!listEl || !listEl.querySelectorAll) return;
      const prefixes = Array.from(listEl.querySelectorAll('.cd2-map-prefix'));
      const libSelects = Array.from(listEl.querySelectorAll('.cd2-map-library'));
      if (prefixes.length === 0 && libSelects.length === 0) return;
      const next = [];
      const count = Math.max(prefixes.length, libSelects.length);
      for (let i = 0; i < count; i += 1) {
        next.push({
          cd2Prefix: String((prefixes[i] && prefixes[i].value) || ''),
          libraryId: String((libSelects[i] && libSelects[i].value) || ''),
        });
      }
      draftMappings = next;
    };

    const repaintMappings = () => {
      if (!listEl) return;
      listEl.innerHTML = renderCD2MappingRowsHTML(draftMappings, physicalLibs);
      listEl.querySelectorAll('.cd2-map-del').forEach((btn) => {
        btn.onclick = () => {
          syncDraftFromDOM();
          const idx = Number(btn.getAttribute('data-cd2-del-idx'));
          if (Number.isInteger(idx) && idx >= 0 && idx < draftMappings.length) {
            draftMappings.splice(idx, 1);
            repaintMappings();
          }
        };
      });
    };

    const syncHeaderAndStatus = (nextCfg) => {
      currentCfg = nextCfg || currentCfg;
      const meta = cd2WatchStatusMeta(currentCfg);
      if (statusBadgeEl) {
        statusBadgeEl.textContent = meta.label;
        statusBadgeEl.className = `badge${meta.cls ? ` ${meta.cls}` : ''}`;
      }
      if (eventsBadgeEl) {
        eventsBadgeEl.textContent = _t('累计事件 {n}', { n: meta.eventsCount.toLocaleString() });
      }
      const errText = String((currentCfg.status && currentCfg.status.lastError) || '').trim();
      if (lastErrorEl) {
        lastErrorEl.textContent = errText ? _t('最近连接错误：{err}', { err: errText }) : '';
        lastErrorEl.hidden = !errText;
      }
      const tokenInput = bySel('cd2-token');
      const clearWrap = bySel('cd2-clear-token-wrap');
      const clearCb = bySel('cd2-clear-token');
      if (tokenInput) {
        tokenInput.value = '';
        tokenInput.placeholder = currentCfg.hasToken ? _t('已保存，留空保留现有') : _t('输入 CloudDrive2 API Token');
      }
      if (clearWrap && clearWrap.style) {
        clearWrap.style.display = currentCfg.hasToken ? '' : 'none';
      }
      if (clearCb) clearCb.checked = false;
    };

    repaintMappings();

    if (addBtn) {
      addBtn.onclick = () => {
        syncDraftFromDOM();
        draftMappings.push({ cd2Prefix: '', libraryId: '' });
        repaintMappings();
      };
    }

    if (testBtn) {
      testBtn.onclick = async () => {
        if (testBtn.disabled) return;
        const baseUrl = String((bySel('cd2-base-url') && bySel('cd2-base-url').value) || '').trim();
        const token = String((bySel('cd2-token') && bySel('cd2-token').value) || '').trim();
        const insecureTls = Boolean(bySel('cd2-insecure-tls') && bySel('cd2-insecure-tls').checked);
        const clearToken = token !== ''
          ? false
          : Boolean(bySel('cd2-clear-token') && bySel('cd2-clear-token').checked);
        const origText = testBtn.textContent;
        testBtn.disabled = true;
        testBtn.textContent = _t('测试中…');
        try {
          const res = await api('/admin/api/cd2-watch/test', {
            method: 'POST',
            body: { baseUrl, token, insecureTls, clearToken },
          });
          if (card.isConnected === false) return;
          const info = (res && res.systemInfo) || {};
          const mounts = Array.isArray(res && res.mountPoints) ? res.mountPoints : [];
          const mountErr = String((res && res.mountPointsError) || '').trim();
          const userLabel = info.isLogin
            ? `${esc(_t('已登录用户：'))}<strong>${esc(info.userName || _t('(未返回用户名)'))}</strong>`
            : esc(_t('当前 CloudDrive2 尚未登录账号'));
          const mountsHTML = mounts.length > 0
            ? `<div class="cd2-mount-list">${mounts.map((mp, idx) => `
                <div class="cd2-mount-item">
                  <span><code>${esc(mp.sourceDir || '/')}</code> → <code>${esc(mp.mountPoint || '-')}</code>${mp.isMounted ? ` <span class="badge badge-success">${esc(_t('已挂载'))}</span>` : ` <span class="badge">${esc(_t('未挂载'))}</span>`}</span>
                  <button type="button" class="btn btn-sm" data-cd2-fill-prefix="${esc(mp.sourceDir || '/')}" data-cd2-mount-idx="${idx}">${esc(_t('填入前缀'))}</button>
                </div>`).join('')}</div>`
            : `<div class="field-hint" style="margin-top:4px">${mountErr ? esc(_t('获取挂载点失败：{err}', { err: mountErr })) : esc(_t('未检测到 CloudDrive2 挂载点（仍可手动填写 CD2 路径前缀）。'))}</div>`;
          if (testResultEl) {
            testResultEl.hidden = false;
            testResultEl.innerHTML = `
              <div style="font-size:12.5px;margin-bottom:6px">
                <span class="badge badge-success">${esc(_t('连接正常'))}</span> ${userLabel}${info.systemReady ? ` · ${esc(_t('系统就绪'))}` : ''}
              </div>
              <div style="font-size:12px;color:var(--text-secondary);margin-bottom:4px">${esc(_t('检测到的 CD2 挂载点（{pair}）：', { pair: '__PAIR__' })).replace('__PAIR__', '<code>sourceDir</code> → <code>mountPoint</code>')}</div>
              ${mountsHTML}`;
            testResultEl.querySelectorAll('button[data-cd2-fill-prefix]').forEach((fillBtn) => {
              fillBtn.onclick = () => {
                syncDraftFromDOM();
                const prefix = fillBtn.getAttribute('data-cd2-fill-prefix') || '';
                const emptyRow = draftMappings.find((r) => !String(r.cd2Prefix || '').trim());
                if (emptyRow) emptyRow.cd2Prefix = prefix;
                else draftMappings.push({ cd2Prefix: prefix, libraryId: '' });
                repaintMappings();
                toast(_t('已填入 CD2 前缀：{prefix}', { prefix }));
              };
            });
          }
          toast(_t('CloudDrive2 连接测试通过'));
        } catch (err) {
          if (card.isConnected !== false) {
            if (testResultEl) {
              testResultEl.hidden = false;
              testResultEl.innerHTML = `<div style="font-size:12.5px;color:var(--danger)">${esc(_t('连接测试失败：{err}', { err: (err && err.message) || _t('未知错误') }))}</div>`;
            }
            toast((err && err.message) || _t('CloudDrive2 连接测试失败'), 'error');
          }
        } finally {
          if (testBtn.isConnected !== false) {
            testBtn.disabled = false;
            testBtn.textContent = origText;
          }
        }
      };
    }

    if (saveBtn) {
      saveBtn.onclick = async () => {
        if (loadFailed || saveBtn.disabled) return;
        syncDraftFromDOM();
        const enabled = Boolean(bySel('cd2-enabled') && bySel('cd2-enabled').checked);
        const baseUrl = String((bySel('cd2-base-url') && bySel('cd2-base-url').value) || '').trim();
        const rawToken = String((bySel('cd2-token') && bySel('cd2-token').value) || '').trim();
        const insecureTls = Boolean(bySel('cd2-insecure-tls') && bySel('cd2-insecure-tls').checked);
        const clearToken = rawToken !== ''
          ? false
          : Boolean(bySel('cd2-clear-token') && bySel('cd2-clear-token').checked);
        const cleanedMappings = [];
        for (const row of draftMappings) {
          const p = String((row && row.cd2Prefix) || '').trim();
          const lid = String((row && row.libraryId) || '').trim();
          if (!p && !lid) continue;
          if (!p || !lid) {
            toast(_t('每条映射必须同时填写 CD2 路径前缀与目标物理书库'), 'error');
            return;
          }
          cleanedMappings.push({ cd2Prefix: p, libraryId: lid });
        }
        const payload = {
          enabled,
          baseUrl,
          insecureTls,
          clearToken,
          mappings: cleanedMappings,
        };
        if (rawToken !== '') {
          payload.token = rawToken;
        }
        const origText = saveBtn.textContent;
        saveBtn.disabled = true;
        saveBtn.textContent = _t('保存中…');
        try {
          const saved = await api('/admin/api/cd2-watch', {
            method: 'PUT',
            body: payload,
          });
          if (card.isConnected === false) return;
          draftMappings = Array.isArray(saved && saved.mappings)
            ? saved.mappings.map((m) => ({ cd2Prefix: String(m.cd2Prefix || ''), libraryId: String(m.libraryId || '') }))
            : cleanedMappings;
          repaintMappings();
          syncHeaderAndStatus(saved || { ...currentCfg, ...payload });
          toast(_t('CloudDrive2 实时变动订阅已保存并应用'));
        } catch (err) {
          if (card.isConnected !== false) {
            toast((err && err.message) || _t('保存 CloudDrive2 配置失败'), 'error');
          }
        } finally {
          if (saveBtn.isConnected !== false) {
            saveBtn.disabled = false;
            saveBtn.textContent = origText;
          }
        }
      };
    }
  }

  // <shard-exports>
  Object.assign(MA.core, {
    DISPLAY_PREFS, WEEKDAY_NAMES, CHUNKED_UPLOAD_THRESHOLD, mergedWorks,
    isAdminUser, resetDisplayPrefs, getCardSize, setCardSize, teardownShelfObserver,
    isAbortError, displayPref, ensureDisplayPrefs, saveDisplayPref, bindDisplayPrefControls,
    displayPrefCardHTML, copyTextSafeGlobal, focusIfDesktop, esc, rawHtml, html,
    getRouteSignal, resetRouteAbortController, getModalSignal, resetModalAbortController,
    safeRedirectTarget, fmtBytes, fmtMiB, bytesToMiBInput, mibInputToBytes, fmtTime,
    fmtBgmCollectionType, renderSeriesTrackerBadge, PROVIDER_CAPABILITIES,
    getProviderCapabilities, isRemoteMountProvider, isPhysicalArchiveProvider,
    isCloudArchiveTrafficProvider, hasCloudArchiveCoverSource, providerLabel, libraryByID, librarySourceText,
    ensureLibrariesLoaded, formatScheduleSummary, pipelineStageLabel, toast,
    stopPolling, schedulePoll, api, fetchAuthenticatedBlob, startOfflineDownload, recoverUserContext,
    recoverUnauthorized, closeModal, openModal, closeConfirmModal, confirmModal,
    xhrUploadFormData, uploadFileInChunks, renderActionMenu, actionMenuItem,
    closeActionMenu, navigate, renderShell, seriesVersionURL, seriesCardHTML,
    posterSkeletonHTML, posterSkeletonGridHTML, filterChipsHTML, renderSetup, renderLogin,
    mountSweepWatchProbe, applySweepWatchChanges, renderLocalWatchFieldHTML,
    bindLocalWatchField, renderCD2WatchCardHTML, bindCD2WatchCard,
  });
  // </shard-exports>
})();
