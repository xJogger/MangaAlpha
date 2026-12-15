(() => {
  'use strict';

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
    shelfInfiniteScroll: {
      key: 'webui.shelf.infiniteScroll',
      type: 'bool',
      def: false,
      toastOn: '已开启无限滚动浏览',
      toastOff: '已切换为分页浏览',
    },
    shelfExpandAdvanced: {
      key: 'webui.shelf.expandAdvanced',
      type: 'bool',
      def: false,
      toastOn: '已开启宽屏默认展开书架高级筛选',
      toastOff: '已关闭宽屏默认展开书架高级筛选',
    },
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
    try {
      return normalizeCardSize(localStorage.getItem(CARD_SIZE_KEY));
    } catch (_) {
      return 'standard';
    }
  }

  function applyCoverFit(mode) {
    const effective = mode === 'contain' ? 'contain' : 'cover';
    const root = typeof document !== 'undefined' ? document.documentElement : null;
    if (!root) return effective;
    if (effective === 'contain') {
      if (root.dataset) root.dataset.coverFit = 'contain';
      else if (typeof root.setAttribute === 'function') root.setAttribute('data-cover-fit', 'contain');
    } else if (root.dataset) {
      delete root.dataset.coverFit;
    } else if (typeof root.removeAttribute === 'function') {
      root.removeAttribute('data-cover-fit');
    }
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

  function serializeDisplayPref(spec, value) {
    if (spec.type === 'bool') return value ? '1' : '0';
    return String(value);
  }

  function defaultDisplayPrefs() {
    const out = {};
    for (const [name, spec] of Object.entries(DISPLAY_PREFS)) {
      out[name] = spec.def;
    }
    return out;
  }

  function displayPrefStorageKey(userId, name) {
    return `fk115_display.${userId}.${name}`;
  }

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

  const state = {
    auth: {
      claimed: true,
      authenticated: false,
      userId: '',
      username: '',
      role: '',
      isAdmin: false,
      allowNsfw: false,
      showNsfw: false,
      allLibraries: false,
      authorizedLibrariesCount: 0,
      hasHiddenLibraries: false,
      version: '',
      codename: '',
      codenameQuote: '',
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
  };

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
    const next = applyCardSize(raw);
    if (persist) {
      try { localStorage.setItem(CARD_SIZE_KEY, next); } catch (_) {}
    }
    syncCardSizeControls();
    if (typeof document !== 'undefined' && typeof document.querySelectorAll === 'function' && typeof alignHomeGridElement === 'function') {
      document.querySelectorAll('[data-home-grid="poster"]').forEach((grid) => alignHomeGridElement(grid));
    }
    if (!silent && typeof toast === 'function') {
      toast(`封面卡片大小已切换为：${CARD_SIZE_LABELS[next] || next}`);
    }
    return next;
  }

  // Tear down both the infinite-scroll observer and any in-flight shelf request.
  // Called on every route change so a stale page response can never render over
  // the new view (and can never trigger a global 401 redirect after navigation).
  function teardownShelfObserver() {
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

  function displayPrefSelectHTML(name, label, values, unit = '项') {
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
            const text = (entry && typeof entry === 'object') ? entry.label : (labelsMap[val] || String(val));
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
          const text = (spec && spec.allowZero && value === 0) ? '关闭' : `${value} ${unit}`;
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
            toast(saved ? (spec.toastOn || '已开启该显示偏好') : (spec.toastOff || '已关闭该显示偏好'));
          } else if (spec.type === 'enum') {
            const labelsMap = DISPLAY_PREF_ENUM_LABELS[name] || {};
            toast(`已保存显示偏好：${labelsMap[saved] || saved}`);
          } else if (spec.type === 'int' && spec.allowZero && saved === 0) {
            toast('已保存显示偏好：关闭');
          } else {
            toast(`已保存显示偏好：${saved} 项`);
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
    const currentCardSize = getCardSize();
    return `<div class="card">
      <h3>网页显示偏好（仅当前账号）</h3>
      <p class="card-hint" style="margin-top:0">
        这些偏好会保存到当前账号（Komga client settings 的 <code>webui.*</code> 命名空间），换设备登录同样生效；浏览器只保留一份本地缓存用于首屏加速。
      </p>
      <div class="pref-grid">
        ${displayPrefSelectHTML('shelfPageSize', '书架每页数量', [24, 36, 48, 60, 96])}
        ${displayPrefSelectHTML('homeContinueSize', '首页「继续阅读」', [0, 4, 8, 12, 18, 24])}
        ${displayPrefSelectHTML('homeUpdatedSize', '首页「最近更新」', [0, 8, 12, 18, 24, 36])}
        ${displayPrefSelectHTML('homeAddedSize', '首页「最新入库」', [0, 8, 12, 18, 24, 36])}
        ${displayPrefSelectHTML('seriesBooksView', '系列默认卷视图', [
          { value: 'list', label: '列表模式' },
          { value: 'cover', label: '封面模式' },
        ])}
        ${displayPrefSelectHTML('coverFit', '书架封面显示', [
          { value: 'cover', label: '裁剪铺满' },
          { value: 'contain', label: '完整显示不裁切' },
        ])}
        <div class="pref-field">
          <label for="disp-pref-cardSize">封面卡片大小（仅当前浏览器）</label>
          <select id="disp-pref-cardSize" data-card-size-select>
            ${CARD_SIZE_VALUES.map((val) => `<option value="${esc(val)}" ${val === currentCardSize ? 'selected' : ''}>${esc(CARD_SIZE_LABELS[val])}</option>`).join('')}
          </select>
        </div>
      </div>
      ${displayPrefSwitchHTML('shelfInfiniteScroll', '书架无限滚动', '不显示分页按钮，滚动到列表底部时自动加载下一页；仅影响网页端的书架与浏览书库。')}
      ${displayPrefSwitchHTML('shelfExpandAdvanced', '宽屏默认展开书架高级筛选', '桌面/平板宽屏（> 780px）默认展开书架高级筛选面板，手机竖屏仍自动折叠。')}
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
    if (mode === 'light') return '☀ 日间';
    if (mode === 'dark') return '☾ 夜间';
    return '◐ 自动';
  }

  function themeButtonTitle(mode) {
    if (mode === 'light') return '当前：固定日间模式（点击切换为夜间）';
    if (mode === 'dark') return '当前：固定夜间模式（点击切换为自动跟随系统）';
    return '当前：自动跟随系统日夜模式（点击切换为日间）';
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

  function safeRedirectTarget(raw) {
    const val = String(raw || '').trim();
    if (!val || !val.startsWith('/') || val.startsWith('//') || val.includes('\\') || /[\x00-\x1f\x7f]/.test(val)) {
      return '/';
    }
    if (val.startsWith('/login') || val.startsWith('/setup')) return '/';
    return val;
  }

  function fmtBytes(n) {
    const v = Number(n || 0);
    if (!v || v < 1024) return `${v || 0} B`;
    const units = ['KB', 'MB', 'GB', 'TB'];
    let size = v;
    for (const u of units) {
      size /= 1024;
      if (size < 1024 || u === 'TB') return `${size.toFixed(1)} ${u}`;
    }
    return `${v} B`;
  }

  function fmtMiB(n) {
    const mib = Number(n || 0) / (1024 * 1024);
    if (!mib) return '0.0 MiB';
    if (mib < 1) return `${mib.toFixed(2)} MiB`;
    return `${mib.toFixed(1)} MiB`;
  }

  function bytesToMiBInput(rawBytes, fallbackMiB) {
    if (rawBytes == null || (typeof rawBytes === 'string' && !rawBytes.trim())) return String(fallbackMiB);
    const n = Number(rawBytes);
    if (!Number.isFinite(n) || n < 0) return String(fallbackMiB);
    const mib = n / (1024 * 1024);
    const rounded = Math.round(mib * 100) / 100;
    return String(rounded);
  }

  function mibInputToBytes(rawVal) {
    const num = parseFloat(String(rawVal || '').trim());
    if (!Number.isFinite(num) || num < 0) return null;
    return String(Math.round(num * 1024 * 1024));
  }

  function fmtTime(iso) {
    if (!iso) return '—';
    const d = new Date(iso);
    if (Number.isNaN(d.getTime())) return String(iso);
    return d.toLocaleString('zh-CN', { hour12: false });
  }

  function fmtBgmCollectionType(t) {
    switch (Number(t)) {
      case 1: return '想读';
      case 2: return '读过';
      case 3: return '在读';
      case 4: return '搁置';
      case 5: return '抛弃';
      default: return '';
    }
  }

  function renderSeriesTrackerBadge(tr) {
    if (!tr || !tr.status || tr.status === 'idle') return '';
    if (tr.status === 'synced') {
      const parts = [];
      const typeLabel = fmtBgmCollectionType(tr.remoteType);
      if (typeLabel) parts.push(typeLabel);
      if (Number(tr.remoteVolStatus) > 0) parts.push(`第 ${Number(tr.remoteVolStatus)} 卷`);
      if (Number(tr.remoteEpStatus) > 0) parts.push(`第 ${Number(tr.remoteEpStatus)} 话`);
      if (tr.remotePrivate) parts.push('私密');
      const summary = parts.length ? parts.join(' · ') : '已同步';
      const tip = tr.lastSyncedAt ? `最近同步：${fmtTime(tr.lastSyncedAt)}` : '已单向同步至 Bangumi';
      return `<span class="badge badge-success" title="${esc(tip)}">BGM 追踪：${esc(summary)}</span>`;
    }
    if (tr.status === 'skipped') {
      return `<span class="badge" title="${esc(tr.lastError || '已按设置跳过')}">BGM 追踪：已跳过 (NSFW)</span>`;
    }
    if (tr.status === 'failed') {
      return `<span class="badge badge-danger" title="${esc(tr.lastError || '同步失败')}">BGM 追踪失败</span>`;
    }
    return '';
  }

  function providerLabel(p, webdavAccountName = '') {
    switch ((p || '115').toLowerCase()) {
      case 'local': return '本地 / SMB';
      case 'webdav': return webdavAccountName ? `WebDAV · ${webdavAccountName}` : 'WebDAV';
      case 'union': return '联合库';
      default: return '115 网盘';
    }
  }

  function libraryByID(libraryID) {
    if (!libraryID || !Array.isArray(state.libraries)) return null;
    return state.libraries.find((l) => l.id === libraryID) || null;
  }

  function librarySourceText(libraryID) {
    const lib = libraryByID(libraryID);
    if (!lib) return '';
    return `${lib.name} · ${providerLabel(lib.providerType, lib.webdavAccountName)}`;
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
    if (!sched || !sched.enabled) return '';
    const when = sched.frequency === 'weekly'
      ? `每${WEEKDAY_NAMES[Number(sched.weekday) || 0]} ${sched.timeOfDay || '03:00'}`
      : `每日 ${sched.timeOfDay || '03:00'}`;
    const parts = [when];
    if (sched.autoBangumi) parts.push('Bangumi');
    if (sched.autoCoverLimit === -1) parts.push('补封面不限');
    else if (Number(sched.autoCoverLimit) > 0) parts.push(`补封面≤${sched.autoCoverLimit}`);
    return parts.join(' · ');
  }

  function pipelineStageLabel(stage) {
    switch (stage) {
      case 'queued': return '排队中';
      case 'scan': return '扫描目录';
      case 'union_refresh': return '合并联合库';
      case 'bangumi': return '元数据刮削';
      case 'cover': return '补齐封面';
      case 'done': return '已完成';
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
    if (typeof routeSeq === 'number') return routeSeq;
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
        Promise.resolve(ret).finally(() => {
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
      const msg = (data && typeof data === 'object' && (data.message || data.error)) || `请求失败 (${resp.status})`;
      const err = new Error(msg);
      err.status = resp.status;
      err.code = data && (data.code || data.error);
      throw err;
    }
    return data;
  }

  async function startOfflineDownload(url, body) {
    const userId = state.auth.userId;
    const isCurrent = () => state.auth.userId === userId;
    try {
      await api(url, { method: 'POST', body, isCurrent });
    } catch (err) {
      if (err.status !== 409 || err.code !== 'CELLULAR_CONFIRM_REQUIRED') throw err;
      const confirmed = await confirmModal(err.message, {
        title: '移动蜂窝网络', confirmText: '继续下载',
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
      if (app) {
        app.innerHTML = '';
        if (app.style) app.style.visibility = '';
        if (typeof app.removeAttribute === 'function') app.removeAttribute('inert');
      }
      if (typeof document !== 'undefined') document.title = 'MangaAlpha';
    }
    if (!state.authRecovering) {
      state.authRecovering = true;
      void Promise.resolve(route()).catch(() => {}).finally(() => { state.authRecovering = false; });
    }
    const err = new Error('登录账号已切换，页面已刷新，请重试');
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
      authenticated: false,
      recoveredUnauthorized: !isSetupRequired && Boolean(state.auth && state.auth.claimed),
      userId: '',
      username: '',
      role: '',
      isAdmin: false,
      allowNsfw: false,
      showNsfw: false,
      allLibraries: false,
      authorizedLibrariesCount: 0,
      hasHiddenLibraries: false,
      version: '',
      codename: '',
      codenameQuote: '',
    };
    if (typeof clearProtectedDom === 'function') {
      clearProtectedDom();
    } else {
      const app = typeof document !== 'undefined' ? document.getElementById('app') : null;
      if (app) {
        app.innerHTML = '';
        if (app.style) app.style.visibility = '';
        if (typeof app.removeAttribute === 'function') app.removeAttribute('inert');
      }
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
    const err = new Error(data?.message || '请先登录');
    err.status = 401;
    err.code = data?.error || data?.code;
    err.recovered = true;
    return err;
  }

  let modalScroll = null;
  let activeConfirmCleanup = null;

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
    const root = document.getElementById('modal-root');
    if (root) {
      if (root.contains(document.activeElement)) document.activeElement.blur();
      root.innerHTML = '';
    }
    syncModalBodyLock();
  }

  function openModal({ title, subheadHTML = '', bodyHTML, footHTML = '', maxWidth = '760px', onMount }) {
    const root = document.getElementById('modal-root');
    if (!modalScroll) modalScroll = { x: window.scrollX, y: window.scrollY };
    document.body.classList.add('modal-open');
    root.innerHTML = `
      <div class="modal-backdrop" id="modal-backdrop">
        <div class="modal-dialog" style="max-width:${esc(maxWidth)}">
          <div class="modal-head">
            <h3>${esc(title)}</h3>
            <button type="button" class="btn btn-sm" style="flex-shrink:0" id="modal-close-btn">关闭</button>
          </div>
          ${subheadHTML ? `<div class="modal-subhead" id="modal-subhead">${subheadHTML}</div>` : ''}
          <div class="modal-body" id="modal-body">${bodyHTML}</div>
          ${footHTML ? `<div class="modal-foot">${footHTML}</div>` : ''}
        </div>
      </div>`;
    document.getElementById('modal-close-btn').onclick = closeModal;
    document.getElementById('modal-backdrop').addEventListener('click', (e) => {
      if (e.target.id === 'modal-backdrop') closeModal();
    });
    if (onMount) onMount(document.getElementById('modal-body'));
  }

  function closeConfirmModal(accepted = false) {
    if (activeConfirmCleanup) {
      activeConfirmCleanup(Boolean(accepted));
    }
  }

  function confirmModal(message, opts = {}) {
    const {
      title = '请确认操作',
      confirmText = '确认',
      cancelText = '取消',
      danger = true,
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
    const openedRouteSeq = routeSeq;
    const openedUserId = (state.auth && state.auth.userId) || '';

    return new Promise((resolve) => {
      let settled = false;
      const finish = (accepted) => {
        if (settled) return;
        settled = true;
        if (activeConfirmCleanup === finish) activeConfirmCleanup = null;
        document.removeEventListener('keydown', onKeyDown, true);
        if (root.contains(document.activeElement)) document.activeElement.blur();
        root.innerHTML = '';
        syncModalBodyLock();
        if (prevFocus && prevFocus.isConnected) {
          focusIfDesktop(prevFocus);
        }
        const currentUserId = (state.auth && state.auth.userId) || '';
        resolve(Boolean(accepted) && routeSeq === openedRouteSeq && currentUserId === openedUserId);
      };
      const onKeyDown = (e) => {
        if (e.key === 'Escape') {
          e.preventDefault();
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
          const idx = focusables.indexOf(document.activeElement);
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
      root.innerHTML = `
        <div class="modal-backdrop confirm-backdrop" id="confirm-backdrop" role="dialog" aria-modal="true" aria-labelledby="confirm-modal-title">
          <div class="modal-dialog" style="max-width:440px">
            <div class="modal-head">
              <h3 id="confirm-modal-title">${esc(title)}</h3>
              <button type="button" class="btn btn-sm" style="flex-shrink:0" id="confirm-close-btn">关闭</button>
            </div>
            <div class="modal-body">
              <p class="confirm-message">${esc(message)}</p>
            </div>
            <div class="modal-foot">
              <button type="button" class="btn" id="confirm-cancel-btn">${esc(cancelText)}</button>
              <button type="button" class="btn ${danger ? 'btn-danger' : 'btn-primary'}" id="confirm-ok-btn">${esc(confirmText)}</button>
            </div>
          </div>
        </div>`;
      document.addEventListener('keydown', onKeyDown, true);
      document.getElementById('confirm-close-btn').onclick = () => finish(false);
      document.getElementById('confirm-cancel-btn').onclick = () => finish(false);
      document.getElementById('confirm-ok-btn').onclick = () => finish(true);
      document.getElementById('confirm-backdrop').addEventListener('click', (e) => {
        if (e.target.id === 'confirm-backdrop') finish(false);
      });
      focusIfDesktop(document.getElementById('confirm-cancel-btn'));
    });
  }

  function xhrUploadFormData(url, formData, { onProgress } = {}) {
    return new Promise((resolve, reject) => {
      const XHR = typeof XMLHttpRequest === 'function'
        ? XMLHttpRequest
        : (typeof window !== 'undefined' && typeof window.XMLHttpRequest === 'function' ? window.XMLHttpRequest : null);
      if (!XHR) {
        reject(new Error('当前环境不支持文件上传'));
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
        const msg = (data && typeof data === 'object' && (data.message || data.error)) || `上传失败 (${xhr.status})`;
        const err = new Error(msg);
        err.status = xhr.status;
        err.code = data && data.error;
        reject(err);
      };
      xhr.onerror = () => reject(new Error('网络错误，上传中断'));
      xhr.onabort = () => reject(new Error('上传已取消'));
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
      const XHR = typeof XMLHttpRequest === 'function'
        ? XMLHttpRequest
        : (typeof window !== 'undefined' && typeof window.XMLHttpRequest === 'function' ? window.XMLHttpRequest : null);
      if (!XHR) {
        reject(new Error('当前环境不支持文件上传'));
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
        const msg = (data && typeof data === 'object' && (data.message || data.error)) || `分片上传失败 (${xhr.status})`;
        const err = new Error(msg);
        err.status = xhr.status;
        err.code = data && (data.code || data.error);
        if (xhr.status === 0) err.transient = true;
        reject(err);
      };
      xhr.onerror = () => {
        const err = new Error('网络错误，分片上传中断');
        err.status = 0;
        err.transient = true;
        reject(err);
      };
      xhr.ontimeout = () => {
        const err = new Error('分片上传超时');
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
      throw new Error('分片上传初始化失败：缺少 uploadId');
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
    if (!activeActionMenu) return;
    const { menu, trigger, panel } = activeActionMenu;
    activeActionMenu = null;
    panel.hidden = true;
    menu.appendChild(panel);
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
    event.preventDefault();
    closeActionMenu(true);
  }

  // --- Navigation ---

  document.addEventListener('click', handleActionMenuClick);
  document.addEventListener('keydown', handleActionMenuKeydown);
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
    const admin = isAdminUser();
    const accountLink = '/account';
    app.innerHTML = `
      <header class="topbar">
        <div class="topbar-inner">
          <a href="/" data-nav class="brand">
            <img class="brand-mark" src="${brandIconURL(state.theme)}" alt="">
            <span>MangaAlpha</span>
          </a>
          <nav class="topnav">
            <a href="/" data-nav class="${activeNav === 'home' ? 'active' : ''}">书架</a>
            <a href="/libraries" data-nav class="${activeNav === 'libraries' ? 'active' : ''}">浏览书库</a>
            <a href="/collections" data-nav class="${activeNav === 'collections' ? 'active' : ''}">收藏夹</a>
            <a href="/readlists" data-nav class="${activeNav === 'readlists' ? 'active' : ''}">阅读列表</a>
            <a href="/history" data-nav class="${activeNav === 'history' ? 'active' : ''}">历史</a>
            ${admin
              ? `<a href="/admin" data-nav class="${activeNav === 'admin' ? 'active' : ''}">管理后台</a>`
              : `<a href="/account" data-nav class="${activeNav === 'account' ? 'active' : ''}">账号设置</a>`}
          </nav>
          <form class="topbar-search" id="global-search-form">
            <span class="search-icon">⌕</span>
            <input type="text" id="global-search-input" placeholder="搜索书名、原目录名、作者…" value="${esc(searchVal)}">
          </form>
          <div class="topbar-actions">
            <button type="button" class="btn btn-sm" id="theme-toggle-btn" data-theme-btn title="${esc(themeButtonTitle(state.themeMode))}">${esc(themeButtonLabel(state.themeMode))}</button>
            ${state.auth.username ? `<a href="${accountLink}" data-nav class="user-pill${activeNav === 'account' ? ' active' : ''}" title="个人账号设置、显示偏好与 API Key">${esc(state.auth.username)}</a>` : ''}
            ${isAndroidClient() && (activeNav === 'admin' || activeNav === 'account') ? androidSettingsLink() : ''}
            ${admin && activeNav === 'admin' && isAndroidLocalClient() ? '<a class="btn btn-sm" href="/__android/stop">停止服务</a>' : ''}
            <button type="button" class="btn btn-sm" id="logout-btn">退出</button>
          </div>
        </div>
      </header>
      <main class="page-shell" id="page-content">${innerHTML}</main>
    `;
    document.getElementById('theme-toggle-btn').onclick = () => {
      setThemeMode(nextThemeMode(state.themeMode));
    };
    document.getElementById('logout-btn').onclick = async () => {
      try { await api('/admin/api/auth/logout', { method: 'POST', allow401: true }); } catch (_) {}
      state.authCheckedAt = 0;
      bumpCoverVersion();
      state.auth = { claimed: true, authenticated: false, userId: '', username: '', role: '', isAdmin: false, allowNsfw: false, showNsfw: false, allLibraries: false, authorizedLibrariesCount: 0, hasHiddenLibraries: false, version: '', codename: '', codenameQuote: '' };
      state.libraries = [];
      state.taxonomies = { loaded: false, genres: [], tags: [], publishers: [] };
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
    const meta = s.metadata || {};
    const title = meta.title || s.name || '未命名';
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
      ? (origDiff ? `单篇 · ${origDiff}` : '单篇')
      : (origDiff || `共 ${total} 册`);
    const subTooltip = isOneShot
      ? subText
      : (origDiff && total > 0 ? `${origDiff} · 共 ${total} 册` : subText);
    const href = mergedWorks() && s.bgmSubjectId && !isOneShot
      ? seriesVersionURL(s.id)
      : `/series/${encodeURIComponent(s.id)}`;
    return `
      <a href="${href}" data-nav class="poster-card" data-series-id="${esc(s.id)}"${isOneShot ? ' data-oneshot="1"' : ''}>
        <div class="poster-thumb">
          <img loading="lazy" src="${coverThumbURL('series', s.id)}" alt="${esc(title)}">
          ${score ? `<span class="poster-badge-top-left" title="Bangumi 评分 ${esc(score)}">★ ${esc(score)}</span>` : ''}
          ${unread > 0 ? `<span class="poster-badge-top-right" title="${unread} 册未读">${unread}</span>` : ''}
          ${isOneShot ? `<span class="poster-badge-bottom-left" title="单篇 (One-shot)">单篇</span>` : ''}
          ${hasPendingSync ? `<span class="poster-badge-bottom-right" data-pending-sync-series="${esc(s.id)}">待同步</span>` : ''}
          ${read > 0 ? `<div class="poster-progress-bar" title="已读 ${read} / ${total} 册"><span style="width:${pct}%"></span></div>` : ''}
        </div>
        <div class="poster-body">
          <div class="poster-title" title="${esc(title)}">${esc(title)}</div>
          <div class="poster-sub" title="${esc(subTooltip)}">${esc(subText)}</div>
          ${sourceText ? `<div class="poster-source" title="${esc(sourceText)}">${esc(sourceText)}</div>` : ''}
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
    { key: 'genre', label: '类型' },
    { key: 'tag', label: '标签' },
    { key: 'publisher', label: '出版社' },
    { key: 'author', label: '作者' },
  ];

  function filterChipsHTML(sp) {
    const chips = [];
    for (const def of FILTER_CHIP_DEFS) {
      const raw = (sp.get(def.key) || '').trim();
      if (!raw) continue;
      // Own-property lookup only: values such as `constructor`/`toString` must
      // render as the raw filter value, never as inherited function source.
      const text = def.values && Object.prototype.hasOwnProperty.call(def.values, raw)
        ? def.values[raw]
        : raw;
      chips.push(`<button type="button" class="chip chip-removable" data-filter-clear="${esc(def.key)}" title="移除该筛选条件">${esc(def.label)}<strong>${esc(text)}</strong><span class="chip-x" aria-hidden="true">×</span></button>`);
    }
    if (chips.length > 1) chips.push('<button type="button" class="chip chip-clear" id="f-clear-all">清除全部</button>');
    return chips.join('');
  }

  // --- Setup & Login Views ---

  function renderSetup() {
    document.title = '初始化管理员 · MangaAlpha';
    const app = document.getElementById('app');
    if (typeof unmaskApp === 'function') unmaskApp();
    app.innerHTML = `
      <div class="auth-screen">
        <form class="auth-card" id="setup-form">
          <div style="display:flex;flex-wrap:wrap;align-items:center;justify-content:space-between;gap:8px">
            <div class="brand"><img class="brand-mark" src="${brandIconURL(state.theme)}" alt=""><span>MangaAlpha</span></div>
            <div style="display:flex;flex-wrap:wrap;gap:8px">
              <button type="button" class="btn btn-sm" id="setup-theme-btn" data-theme-btn title="${esc(themeButtonTitle(state.themeMode))}">${esc(themeButtonLabel(state.themeMode))}</button>
              ${isAndroidClient() ? androidSettingsLink() : ''}
            </div>
          </div>
          <h1>初始化管理员账号</h1>
          <p class="lead">欢迎使用 MangaAlpha。首次启用后请设置管理员用户名与登录密码，设置完成后书架、Komga 与 OPDS 接口均受鉴权保护。</p>
          <div class="field">
            <label for="setup-user">管理员用户名</label>
            <input id="setup-user" type="text" autocomplete="username" placeholder="请自定义用户名（2-64 个字符）" required>
          </div>
          <div class="field">
            <label for="setup-pass">登录密码</label>
            <input id="setup-pass" type="password" autocomplete="new-password" placeholder="至少 8 位字符" required>
          </div>
          <div class="field">
            <label for="setup-pass2">确认登录密码</label>
            <input id="setup-pass2" type="password" autocomplete="new-password" placeholder="再次输入登录密码" required>
          </div>
          <button type="submit" class="btn btn-primary btn-lg" style="width:100%;margin-top:6px" id="setup-submit">完成初始化并进入书架</button>
        </form>
      </div>`;
    document.getElementById('setup-theme-btn').onclick = () => setThemeMode(nextThemeMode(state.themeMode));
    focusIfDesktop(document.getElementById('setup-user'));
    document.getElementById('setup-form').onsubmit = async (e) => {
      e.preventDefault();
      const username = document.getElementById('setup-user').value.trim();
      const password = document.getElementById('setup-pass').value;
      const password2 = document.getElementById('setup-pass2').value;
      if (username.length < 2) { toast('用户名至少需要 2 个字符', 'error'); return; }
      if (password.length < 8) { toast('密码至少需要 8 位字符', 'error'); return; }
      if (password !== password2) { toast('两次输入的密码不一致', 'error'); return; }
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
          ? await withRequestTimeout(callSetup, { timeoutMs, code: 'AUTH_SETUP_TIMEOUT', message: '初始化请求超时，请检查网络后重试' })
          : await callSetup();
        state.authCheckedAt = 0;
        state.auth = {
          claimed: true,
          authenticated: true,
          userId: res.userId || 'admin',
          username: res.username,
          role: res.role || 'admin',
          isAdmin: true,
          allowNsfw: true,
          showNsfw: false,
          allLibraries: true,
        };
        bumpCoverVersion();
        state.libraries = [];
        state.taxonomies = { loaded: false, genres: [], tags: [], publishers: [] };
        resetDisplayPrefs();
        toast('管理员账号设置成功');
        navigate('/', true);
      } catch (err) {
        toast(err.message, 'error');
        btn.disabled = false;
      }
    };
  }

  function renderLogin() {
    document.title = '登录 · MangaAlpha';
    const params = new URLSearchParams(location.search);
    const redirect = params.get('redirect') || '/';
    const app = document.getElementById('app');
    if (typeof unmaskApp === 'function') unmaskApp();
    app.innerHTML = `
      <div class="auth-screen">
        <form class="auth-card" id="login-form">
          <div style="display:flex;flex-wrap:wrap;align-items:center;justify-content:space-between;gap:8px">
            <div class="brand"><img class="brand-mark" src="${brandIconURL(state.theme)}" alt=""><span>MangaAlpha</span></div>
            <div style="display:flex;flex-wrap:wrap;gap:8px">
              <button type="button" class="btn btn-sm" id="login-theme-btn" data-theme-btn title="${esc(themeButtonTitle(state.themeMode))}">${esc(themeButtonLabel(state.themeMode))}</button>
              ${isAndroidClient() ? androidSettingsLink() : ''}
            </div>
          </div>
          <h1>登录书架</h1>
          <p class="lead">请输入用户名与密码访问漫画书库与内置阅读器。</p>
          <div class="field">
            <label for="login-user">用户名</label>
            <input id="login-user" type="text" autocomplete="username" placeholder="请输入用户名" required>
          </div>
          <div class="field">
            <label for="login-pass">密码</label>
            <input id="login-pass" type="password" autocomplete="current-password" placeholder="登录密码" required>
          </div>
          <button type="submit" class="btn btn-primary btn-lg" style="width:100%;margin-top:6px" id="login-submit">登录</button>
        </form>
      </div>`;
    document.getElementById('login-theme-btn').onclick = () => setThemeMode(nextThemeMode(state.themeMode));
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
          ? await withRequestTimeout(callLogin, { timeoutMs, code: 'AUTH_LOGIN_TIMEOUT', message: '登录请求超时，请检查网络后重试' })
          : await callLogin();
        state.authCheckedAt = 0;
        state.auth = {
          claimed: true,
          authenticated: true,
          userId: res.userId || '',
          username: res.username,
          role: res.role || 'user',
          isAdmin: Boolean(res.isAdmin),
          allowNsfw: Boolean(res.allowNsfw),
          showNsfw: Boolean(res.showNsfw),
          allLibraries: Boolean(res.allLibraries),
        };
        bumpCoverVersion();
        state.libraries = [];
        state.taxonomies = { loaded: false, genres: [], tags: [], publishers: [] };
        resetDisplayPrefs();
        navigate(safeRedirectTarget(redirect), true);
      } catch (err) {
        toast(err.message || '用户名或密码错误', 'error');
        btn.disabled = false;
      }
    };
  }
