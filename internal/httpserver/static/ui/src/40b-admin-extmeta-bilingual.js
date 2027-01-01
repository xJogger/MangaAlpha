// Bilingual headliner ordering (Bangumi / MangaBaka), MangaBaka built-in lifecycle controls,
// localized market source metadata/badges, and schema-aware title mode options.
// INVARIANT(§6.1, §6.16)

/** @param {MangaAlphaInternal} MA */
(function (MA) {
  'use strict';

  // <shard-imports>
  const { api, confirmModal, esc, fmtBytes, fmtTime, startOfflineDownload, toast } = MA.core;
  // </shard-imports>

  const DEFAULT_MANGABAKA_MANIFEST_URL = 'https://api.mangabaka.org/v2/database/manifest.json';

  /** @param {any} k @param {Record<string, any>} [v] @returns {string} */
  function tExtMetaBilingual(k, v) {
    if (typeof MA === 'object' && MA && MA.i18n && typeof MA.i18n.t === 'function') {
      return MA.i18n.t(k, v);
    }
    const raw = String(k == null ? '' : k).replace(/^[^\u0004]*\u0004/, '');
    if (!v) return raw;
    return raw.replace(/\{([a-zA-Z0-9_]+)\}/g, (m, n) => (v[n] == null ? m : String(v[n])));
  }

  /** @returns {boolean} */
  function isExtMetaGlobalLocale() {
    if (typeof MA === 'object' && MA && MA.i18n) {
      if (typeof MA.i18n.getLocaleMeta === 'function') {
        const meta = MA.i18n.getLocaleMeta();
        if (meta && typeof meta.isSourceLocale === 'boolean') {
          return !meta.isSourceLocale;
        }
      }
      if (typeof MA.i18n.getUiLang === 'function') {
        const active = String(MA.i18n.getUiLang() || '').trim();
        if (active) return !/^zh(?:-|$)/i.test(active);
      }
    }
    if (typeof document !== 'undefined' && document && document.documentElement) {
      const docLang = String(document.documentElement.lang || '').trim();
      if (docLang) return !/^zh(?:-|$)/i.test(docLang);
    }
    return false;
  }

  /** @param {any} srcOrSchema @returns {string} */
  function normalizeExtMetaSchema(srcOrSchema) {
    if (typeof srcOrSchema === 'string') return srcOrSchema.trim().toLowerCase();
    if (!srcOrSchema || typeof srcOrSchema !== 'object') return '';
    return String(srcOrSchema.schemaFormat || srcOrSchema.schemaType || srcOrSchema.schema || '').trim().toLowerCase();
  }

  /** @param {any} srcOrSchema @returns {boolean} */
  function isMangaBakaV2Schema(srcOrSchema) {
    return normalizeExtMetaSchema(srcOrSchema) === 'mangabaka_v2';
  }

  /** @param {any} raw @returns {'en_official' | 'romaji' | 'native'} */
  function normalizeMangaBakaTitlePref(raw) {
    const val = String(raw == null ? '' : raw).trim().toLowerCase();
    if (val === 'romaji' || val === 'native') return val;
    return 'en_official';
  }

  /** @returns {Array<{ value: 'en_official' | 'romaji' | 'native', shortLabel: string, label: string }>} */
  function getMangaBakaTitleOptions() {
    const _t = tExtMetaBilingual;
    return [
      { value: 'en_official', shortLabel: _t('官方英文优先'), label: _t('官方英文优先（默认 · en_official）') },
      { value: 'romaji', shortLabel: _t('罗马音优先'), label: _t('罗马音优先 (romaji)') },
      { value: 'native', shortLabel: _t('原语言标题优先'), label: _t('原语言标题优先 (native)') },
    ];
  }

  /** @returns {Array<{ value: 'zh_clean' | 'jpn_raw' | 'en_raw', shortLabel: string, label: string }>} */
  function getGalleryTitleOptions() {
    const _t = tExtMetaBilingual;
    return [
      { value: 'zh_clean', shortLabel: _t('中文精简优先'), label: _t('中文精简优先（保护本地中文）') },
      { value: 'jpn_raw', shortLabel: _t('优先日文/副标题原文'), label: _t('优先日文/副标题原文 (title_jpn)') },
      { value: 'en_raw', shortLabel: _t('优先英文/主标题原文'), label: _t('优先英文/主标题原文 (title)') },
    ];
  }

  /** @param {any} schema @param {any} mode @returns {string} */
  function extMetaTitleModeShortLabel(schema, mode) {
    const opts = isMangaBakaV2Schema(schema) ? getMangaBakaTitleOptions() : getGalleryTitleOptions();
    const key = String(mode || '').trim().toLowerCase();
    const found = opts.find((item) => item.value === key) || opts[0];
    return found ? found.shortLabel : '';
  }

  /** @param {any} schema @param {any} selectedValue @returns {string} */
  function renderExtMetaTitleModeOptionsHTML(schema, selectedValue) {
    const isMB = isMangaBakaV2Schema(schema);
    const opts = isMB ? getMangaBakaTitleOptions() : getGalleryTitleOptions();
    const norm = isMB
      ? normalizeMangaBakaTitlePref(selectedValue)
      : (opts.some((o) => o.value === selectedValue) ? String(selectedValue) : 'zh_clean');
    return opts.map((item) =>
      `<option value="${item.value}" ${norm === item.value ? 'selected' : ''}>${esc(item.label)}</option>`).join('');
  }

  /** @param {string} prefix @param {any} schema @param {any} [selectedValue] @returns {string} */
  function renderExtMetaTitleModeFieldHTML(prefix, schema, selectedValue) {
    const _t = tExtMetaBilingual;
    return `<div class="field" id="${esc(prefix)}-title-mode-field">
      <label for="${esc(prefix)}-title-mode">${esc(_t('标题展示策略'))}</label>
      <select id="${esc(prefix)}-title-mode">
        ${renderExtMetaTitleModeOptionsHTML(schema, selectedValue)}
      </select>
    </div>`;
  }

  /**
   * Synchronizes Add-Source modal titleMode select options and visibility for gallery_v1 vs mangabaka_v2.
   * @param {{
   *   isOfflineSQLite: boolean,
   *   schemaValue: string,
   *   activeTab: string,
   *   titleFieldEl: HTMLElement | null,
   *   titleSelEl: HTMLSelectElement | null,
   *   tagDictFieldEl: HTMLElement | null,
   *   galleryHintEl: HTMLElement | null,
   * }} opts
   */
  function syncExtMetaAddSourceTitleMode(opts) {
    const schemaVal = String(opts.schemaValue || '').trim().toLowerCase();
    const isMB = opts.isOfflineSQLite && schemaVal === 'mangabaka_v2';
    const isGallery = opts.isOfflineSQLite && !isMB && (opts.activeTab === 'upload' || !schemaVal || schemaVal === 'gallery_v1');
    const showTitleMode = isMB || isGallery;
    if (opts.titleFieldEl) opts.titleFieldEl.hidden = !showTitleMode;
    if (opts.tagDictFieldEl) opts.tagDictFieldEl.hidden = showTitleMode;
    if (opts.galleryHintEl) opts.galleryHintEl.hidden = !isGallery;
    if (!opts.titleSelEl || !showTitleMode) return;
    const prevMode = String(opts.titleSelEl.getAttribute('data-title-schema') || 'gallery_v1');
    const nextMode = isMB ? 'mangabaka_v2' : 'gallery_v1';
    if (prevMode !== nextMode) {
      const nextVal = isMB ? normalizeMangaBakaTitlePref(opts.titleSelEl.value) : 'zh_clean';
      opts.titleSelEl.innerHTML = renderExtMetaTitleModeOptionsHTML(nextMode, nextVal);
      opts.titleSelEl.value = nextVal;
      opts.titleSelEl.setAttribute('data-title-schema', nextMode);
    }
  }

  /** @param {any} primary @param {any} secondaryEn @returns {string} */
  function localizeExtMetaText(primary, secondaryEn) {
    const p = String(primary == null ? '' : primary).trim();
    const e = String(secondaryEn == null ? '' : secondaryEn).trim();
    if (isExtMetaGlobalLocale() && e) return e;
    return p || e;
  }

  /** @param {Record<string, any> | null | undefined} repo @returns {{ nameEn: string, descriptionEn: string }} */
  function parseExtMetaRepoManifest(repo) {
    if (!repo || typeof repo !== 'object') return { nameEn: '', descriptionEn: '' };
    let nameEn = String(repo.nameEn || '').trim();
    let descriptionEn = String(repo.descriptionEn || '').trim();
    if ((!nameEn || !descriptionEn) && typeof repo.rawJson === 'string' && repo.rawJson.trim()) {
      try {
        const parsed = JSON.parse(repo.rawJson);
        if (parsed && typeof parsed === 'object') {
          if (!nameEn && typeof parsed.nameEn === 'string') nameEn = parsed.nameEn.trim();
          if (!descriptionEn && typeof parsed.descriptionEn === 'string') descriptionEn = parsed.descriptionEn.trim();
        }
      } catch (_) {}
    }
    return { nameEn, descriptionEn };
  }

  /** @param {Record<string, any> | null | undefined} repo @returns {{ name: string, description: string }} */
  function localizeExtMetaRepo(repo) {
    const r = repo || {};
    const manifestMeta = parseExtMetaRepoManifest(r);
    return {
      name: localizeExtMetaText(r.name || r.url, manifestMeta.nameEn),
      description: localizeExtMetaText(r.description, manifestMeta.descriptionEn),
    };
  }

  /** @param {Record<string, any> | null | undefined} src @returns {{ name: string, description: string }} */
  function localizeExtMetaSource(src) {
    const s = src || {};
    return {
      name: localizeExtMetaText(s.name, s.nameEn),
      description: localizeExtMetaText(s.description, s.descriptionEn),
    };
  }

  /** @param {Record<string, any> | null | undefined} src @returns {boolean} */
  function hasExtMetaMirror(src) {
    if (!src || typeof src !== 'object') return false;
    return Boolean(String(src.mirrorManifestUrl || '').trim() || String(src.mirrorDownloadUrl || '').trim());
  }

  /** @param {Record<string, any> | null | undefined} src @returns {string} */
  function renderExtMetaSourceOriginBadgesHTML(src) {
    const _t = tExtMetaBilingual;
    if (isMangaBakaV2Schema(src)) {
      return `<span class="badge badge-success" data-extmeta-direct-badge="mangabaka">${esc(_t('官方直连'))}</span>`;
    }
    if (hasExtMetaMirror(src)) {
      return `<span class="badge badge-accent" data-extmeta-mirror-badge="true">${esc(_t('国内镜像加速'))}</span>`;
    }
    return '';
  }

  /** @param {any} primary @param {any} fallback @param {boolean} defaultVal @returns {boolean} */
  function pickMbBool(primary, fallback, defaultVal) {
    if (primary !== undefined && primary !== null) return Boolean(primary);
    if (fallback !== undefined && fallback !== null) return Boolean(fallback);
    return defaultVal;
  }

  /** @param {any} primary @param {any} fallback @param {string} defaultVal @returns {string} */
  function pickMbStr(primary, fallback, defaultVal) {
    if (primary) return String(primary);
    if (fallback) return String(fallback);
    return defaultVal;
  }

  /** @param {any} primary @param {any} fallback @returns {number} */
  function pickMbNum(primary, fallback) {
    return Number(primary || fallback || 0);
  }

  /**
   * Resolves normalized built-in MangaBaka state from metadata overview and active sync jobs.
   * @param {Record<string, any> | null | undefined} ov
   * @param {any[]} extSources
   * @param {Map<string, any>} activeSyncBySource
   */
  function resolveExtMetaMangaBakaState(ov, extSources, activeSyncBySource) {
    const rawMb = ov && typeof ov.mangabaka === 'object' ? ov.mangabaka : null;
    const list = Array.isArray(extSources) ? extSources : [];
    const fb = list.find((s) => s && (s.id === 'mangabaka' || isMangaBakaV2Schema(s))) || null;
    const mb = rawMb || {};
    const src = fb || {};
    const sourceId = pickMbStr(mb.sourceId, src.id, 'mangabaka');
    const activeSync = mb.activeSync || (activeSyncBySource ? activeSyncBySource.get(sourceId) : null) || null;
    const jobStatus = activeSync ? String(activeSync.status || '') : '';
    const syncing = Boolean(mb.syncing) || jobStatus === 'running' || jobStatus === 'queued';
    return {
      sourceId,
      installed: pickMbBool(mb.installed, Boolean(fb), false),
      enabled: pickMbBool(mb.enabled, src.enabled, false),
      ready: pickMbBool(mb.ready, src.ready, false),
      entryCount: pickMbNum(mb.entryCount, src.entryCount),
      fileSize: pickMbNum(mb.fileSize, src.fileSize),
      manifestUrl: pickMbStr(mb.manifestUrl, src.manifestUrl, DEFAULT_MANGABAKA_MANIFEST_URL),
      titlePreference: normalizeMangaBakaTitlePref(pickMbStr(mb.titlePreference, src.titleMode, 'en_official')),
      autoUpdate: pickMbStr(mb.autoUpdate, src.autoUpdate, 'weekly'),
      importCovers: pickMbBool(mb.importCovers, src.importCovers, true),
      lastUpdatedAt: pickMbStr(mb.lastUpdatedAt, src.lastUpdatedAt, ''),
      lastError: pickMbStr(mb.lastError, src.lastError, ''),
      syncing,
      activeSync,
    };
  }

  /** @param {ReturnType<typeof resolveExtMetaMangaBakaState>} mb @returns {string} */
  function renderExtMetaMangaBakaProgressHTML(mb) {
    if (!mb.syncing) return '';
    const _t = tExtMetaBilingual;
    const job = mb.activeSync || {};
    const total = Number(job.totalBytes || 0);
    const dl = Number(job.downloadedBytes || 0);
    const pct = total > 0 ? Math.min(100, Math.round((dl / total) * 100)) : 35;
    const indexed = Number(job.indexedEntries || job.indexed || 0);
    const phase = String(job.phase || job.status || _t('同步中'));
    return `<div class="extmeta-sync-box">
      <div style="font-size:12px;color:var(--accent);margin-bottom:4px">
        ${esc(_t('同步状态：{phase}', { phase }))}
        ${total > 0 ? ` · ${fmtBytes(dl)} / ${fmtBytes(total)} (${pct}%)` : ''}
        ${indexed > 0 ? esc(_t(' · 已建索引 {count} 条', { count: indexed.toLocaleString() })) : ''}
      </div>
      <div class="progress-track"><span style="width:${pct}%"></span></div>
    </div>`;
  }

  /** @param {ReturnType<typeof resolveExtMetaMangaBakaState>} mb @returns {string} */
  function renderExtMetaMangaBakaInnerHTML(mb) {
    const _t = tExtMetaBilingual;
    const statusBadge = mb.ready
      ? `<span class="badge badge-success">${esc(_t('已就绪 · {count} 部系列', { count: mb.entryCount.toLocaleString() }))}</span>`
      : (mb.installed
        ? `<span class="badge badge-warn">${esc(_t('已添加 · 待同步'))}</span>`
        : `<span class="badge">${esc(_t('未启用 · 免订阅仓库'))}</span>`);
    const syncLabel = !mb.installed
      ? _t('一键启用并同步')
      : (mb.ready ? _t('检查更新并同步') : _t('立即同步'));
    return `
      <div style="display:flex;flex-wrap:wrap;gap:6px;margin-bottom:8px">
        <span class="badge badge-accent">${esc(_t('31 万+ 系列 · 官方直连 & 内置封面'))}</span>
        ${statusBadge}
      </div>
      <p style="font-size:12.5px;color:var(--text-secondary);margin:0 0 10px;line-height:1.6">
        ${esc(_t('直连官方 MangaBaka v2 数据库快照（SHA-256 校验，优先 .tar.zst 省流），覆盖 31 万+ 全球漫画、韩漫与美漫元数据、多语译名及内置官方封面；无需订阅第三方仓库即可一键启用并自动导入封面。'))}
      </p>
      <div style="font-size:12.5px;margin:8px 0 12px;display:grid;gap:4px">
        ${mb.lastUpdatedAt ? `<div style="color:var(--text-muted)">${esc(_t('上次更新：{time}', { time: fmtTime(mb.lastUpdatedAt) }))}${mb.fileSize > 0 ? ` · ${esc(_t('体积：{bytes}', { bytes: fmtBytes(mb.fileSize) }))}` : ''}</div>` : ''}
        <div style="color:var(--text-muted);word-break:break-all">${esc(_t('官方清单：'))}<code>${esc(mb.manifestUrl)}</code></div>
        ${renderExtMetaMangaBakaProgressHTML(mb)}
        ${mb.lastError ? `<div class="extmeta-source-err">${esc(_t('最近错误：{error}', { error: mb.lastError }))}</div>` : ''}
      </div>
      <div class="inline-action-bar" style="margin-bottom:10px">
        <label for="extmeta-mangabaka-title-pref" style="font-size:12.5px;color:var(--text-secondary);white-space:nowrap">${esc(_t('标题语言偏好'))}</label>
        <select id="extmeta-mangabaka-title-pref" style="height:30px;padding:0 8px;border-radius:7px;border:1px solid var(--border-strong);background:var(--bg-input);color:var(--text)">
          ${renderExtMetaTitleModeOptionsHTML('mangabaka_v2', mb.titlePreference)}
        </select>
      </div>
      <div style="display:flex;flex-wrap:wrap;gap:8px;align-items:center">
        <button type="button" class="btn btn-primary" id="extmeta-mangabaka-sync-btn" data-force="false" ${mb.syncing ? 'disabled' : ''}>${esc(syncLabel)}</button>
        ${mb.installed ? `<button type="button" class="btn btn-sm" id="extmeta-mangabaka-force-btn" data-force="true" ${mb.syncing ? 'disabled' : ''}>${esc(_t('强制重下'))}</button>` : ''}
        ${mb.installed ? `<button type="button" class="btn btn-sm" id="extmeta-mangabaka-delete-btn" ${mb.syncing ? 'disabled' : ''}>${esc(_t('移除离线库'))}</button>` : ''}
      </div>`;
  }

  /**
   * @param {{
   *   id: string,
   *   secondaryKey: 'bangumi' | 'mangabaka',
   *   title: string,
   *   badgeCls: string,
   *   badgeText: string,
   *   open: boolean,
   *   innerHTML: string,
   * }} opts
   * @returns {string}
   */
  function renderExtMetaSecondaryDetailsHTML(opts) {
    return `<details class="card card-collapse extmeta-guide-card" id="${esc(opts.id)}" data-extmeta-secondary-headliner="${esc(opts.secondaryKey)}"${opts.open ? ' open' : ''}>
      <summary class="extmeta-guide-summary">
        <span class="extmeta-guide-title">
          <span class="extmeta-guide-caret">▶</span>
          <strong>${esc(opts.title)}</strong>
        </span>
        <span class="badge ${esc(opts.badgeCls)}">${esc(opts.badgeText)}</span>
      </summary>
      <div class="extmeta-guide-body" style="padding-top:12px">
        ${opts.innerHTML}
      </div>
    </details>`;
  }

  /**
   * Renders the language-adaptive primary & secondary offline database headliner cards.
   * Global/EN locale promotes MangaBaka to primary and folds Bangumi below; source zh-CN locale
   * keeps Bangumi primary and folds MangaBaka below.
   * @param {{
   *   bangumiInnerHTML: string,
   *   archReady: boolean,
   *   archSubjectCount: number,
   *   archUpdating: boolean,
   *   mb: ReturnType<typeof resolveExtMetaMangaBakaState>,
   *   prevSecondaryKey: string,
   *   prevSecondaryOpen: boolean,
   * }} opts
   * @returns {string}
   */
  function renderExtMetaHeadlinersHTML(opts) {
    const _t = tExtMetaBilingual;
    const globalLocale = isExtMetaGlobalLocale();
    const bgmBadgeCls = opts.archReady ? 'badge-success' : 'badge-warn';
    const bgmBadgeText = opts.archUpdating
      ? _t('更新中')
      : (opts.archReady
        ? _t('已就绪 · {count} 条书籍条目', { count: Number(opts.archSubjectCount || 0).toLocaleString() })
        : _t('尚未建立离线索引'));
    const mbBadgeCls = opts.mb.ready ? 'badge-success' : (opts.mb.installed ? 'badge-warn' : '');
    const mbBadgeText = opts.mb.syncing
      ? _t('同步中')
      : (opts.mb.ready
        ? _t('已就绪 · {count} 部系列', { count: opts.mb.entryCount.toLocaleString() })
        : _t('官方直连 · 免订阅'));

    if (globalLocale) {
      const mbPrimary = `<div class="card" id="extmeta-mangabaka-card" data-extmeta-primary-headliner="mangabaka">
        <div class="section-head" style="margin-bottom:8px">
          <h3>${esc(_t('MangaBaka 全球离线索引库'))}</h3>
          <span class="badge badge-success" data-extmeta-direct-badge="mangabaka">${esc(_t('官方直连'))}</span>
        </div>
        ${renderExtMetaMangaBakaInnerHTML(opts.mb)}
      </div>`;
      const bgmSecondary = renderExtMetaSecondaryDetailsHTML({
        id: 'extmeta-bangumi-secondary-card',
        secondaryKey: 'bangumi',
        title: _t('Bangumi 离线索引库'),
        badgeCls: bgmBadgeCls,
        badgeText: bgmBadgeText,
        open: opts.prevSecondaryKey === 'bangumi' && opts.prevSecondaryOpen,
        innerHTML: opts.bangumiInnerHTML,
      });
      return `${mbPrimary}\n\n      ${bgmSecondary}`;
    }

    const bgmPrimary = `<div class="card">
        <h3>${esc(_t('Bangumi 离线索引库'))}</h3>
        ${opts.bangumiInnerHTML}
      </div>`;
    const mbSecondary = renderExtMetaSecondaryDetailsHTML({
      id: 'extmeta-mangabaka-card',
      secondaryKey: 'mangabaka',
      title: _t('全球英文 / 罗马音离线库（MangaBaka · 31 万+ 系列）'),
      badgeCls: mbBadgeCls,
      badgeText: mbBadgeText,
      open: opts.prevSecondaryKey === 'mangabaka' && opts.prevSecondaryOpen,
      innerHTML: renderExtMetaMangaBakaInnerHTML(opts.mb),
    });
    return `${bgmPrimary}\n\n      ${mbSecondary}`;
  }

  /**
   * @param {HTMLSelectElement | null} prefSel
   * @param {() => any} refreshFn
   */
  function bindMangaBakaPrefSelect(prefSel, refreshFn) {
    if (!prefSel) return;
    const _t = tExtMetaBilingual;
    prefSel.onchange = async () => {
      const nextPref = normalizeMangaBakaTitlePref(prefSel.value);
      prefSel.disabled = true;
      try {
        await api('/admin/api/metadata/mangabaka/config', {
          method: 'PUT',
          body: { titlePreference: nextPref },
        });
        toast(_t('MangaBaka 标题偏好已更新'));
        if (typeof refreshFn === 'function') void refreshFn();
      } catch (err) {
        toast((err && err.message) || _t('保存配置失败'), 'error');
      } finally {
        if (prefSel.isConnected !== false) prefSel.disabled = false;
      }
    };
  }

  /**
   * @param {HTMLButtonElement | null} btn
   * @param {HTMLSelectElement | null} prefSel
   * @param {ReturnType<typeof resolveExtMetaMangaBakaState>} mb
   * @param {boolean} force
   * @param {() => any} refreshFn
   */
  function bindMangaBakaSyncButton(btn, prefSel, mb, force, refreshFn) {
    if (!btn) return;
    const _t = tExtMetaBilingual;
    btn.onclick = async () => {
      if (btn.disabled) return;
      btn.disabled = true;
      try {
        const chosenPref = prefSel ? normalizeMangaBakaTitlePref(prefSel.value) : mb.titlePreference;
        if (chosenPref !== mb.titlePreference) {
          await api('/admin/api/metadata/mangabaka/config', {
            method: 'PUT',
            body: { titlePreference: chosenPref },
          });
        }
        const started = await startOfflineDownload('/admin/api/metadata/mangabaka/sync', { force });
        if (!started) {
          if (btn.isConnected !== false) btn.disabled = false;
          return;
        }
        const msg = force
          ? _t('已开始强制重下 MangaBaka 离线库')
          : (!mb.installed ? _t('已开始启用并同步 MangaBaka 离线库') : _t('已开始检查并同步 MangaBaka 离线库'));
        toast(msg);
        if (typeof refreshFn === 'function') void refreshFn();
      } catch (err) {
        if (btn.isConnected !== false) btn.disabled = false;
        toast((err && err.message) || _t('启动同步失败'), 'error');
      }
    };
  }

  /**
   * @param {HTMLButtonElement | null} delBtn
   * @param {() => any} refreshFn
   */
  function bindMangaBakaDeleteButton(delBtn, refreshFn) {
    if (!delBtn) return;
    const _t = tExtMetaBilingual;
    delBtn.onclick = async () => {
      const ok = await confirmModal(_t('确认移除内置 MangaBaka 离线库及其本地索引？移除后可随时再次一键启用。'), {
        title: _t('移除 MangaBaka 离线库'),
        confirmText: _t('确认移除'),
      });
      if (!ok || delBtn.isConnected === false) return;
      delBtn.disabled = true;
      try {
        await api('/admin/api/metadata/mangabaka', { method: 'DELETE' });
        toast(_t('已移除 MangaBaka 离线库'));
        if (typeof refreshFn === 'function') void refreshFn();
      } catch (err) {
        if (delBtn.isConnected !== false) delBtn.disabled = false;
        toast((err && err.message) || _t('移除失败'), 'error');
      }
    };
  }

  /**
   * Binds MangaBaka one-click enable/sync, title preference, force re-download, and delete controls.
   * @param {Element} body
   * @param {ReturnType<typeof resolveExtMetaMangaBakaState>} mb
   * @param {() => any} refreshFn
   */
  function bindExtMetaMangaBakaCard(body, mb, refreshFn) {
    if (!body) return;
    const prefSel = /** @type {HTMLSelectElement | null} */ (document.getElementById('extmeta-mangabaka-title-pref'));
    const syncBtn = /** @type {HTMLButtonElement | null} */ (document.getElementById('extmeta-mangabaka-sync-btn'));
    const forceBtn = /** @type {HTMLButtonElement | null} */ (document.getElementById('extmeta-mangabaka-force-btn'));
    const delBtn = /** @type {HTMLButtonElement | null} */ (document.getElementById('extmeta-mangabaka-delete-btn'));
    bindMangaBakaPrefSelect(prefSel, refreshFn);
    bindMangaBakaSyncButton(syncBtn, prefSel, mb, false, refreshFn);
    bindMangaBakaSyncButton(forceBtn, prefSel, mb, true, refreshFn);
    bindMangaBakaDeleteButton(delBtn, refreshFn);
  }

  /**
   * @param {Record<string, any>} r
   * @param {(raw: any) => string} safeHttpURL
   * @returns {string}
   */
  function renderExtMetaRepoItemHTML(r, safeHttpURL) {
    const _t = tExtMetaBilingual;
    const loc = localizeExtMetaRepo(r);
    const safeHome = safeHttpURL(r.homepage);
    return `
      <div class="extmeta-repo-item">
        <div class="extmeta-repo-info">
          <div class="extmeta-source-title-row">
            <strong>${esc(loc.name)}</strong>
            ${r.repoVersion ? `<span class="badge badge-accent">${esc(r.repoVersion)}</span>` : ''}
            ${r.enabled === false ? `<span class="badge badge-warn">${esc(_t('已停用'))}</span>` : ''}
          </div>
          ${loc.description ? `<div style="font-size:12px;color:var(--text-secondary);margin-top:3px">${esc(loc.description)}</div>` : ''}
          <div class="extmeta-repo-url"><code>${esc(r.url)}</code></div>
          <div class="extmeta-source-meta">
            <span>${esc(_t('上次同步：{time}', { time: fmtTime(r.lastSyncedAt) }))}</span>
            ${safeHome ? `<a href="${esc(safeHome)}" target="_blank" rel="noopener noreferrer" style="color:var(--accent)">${esc(_t('仓库主页 ↗'))}</a>` : ''}
          </div>
          ${r.lastError ? `<div class="extmeta-source-err">${esc(_t('同步错误：{error}', { error: r.lastError }))}</div>` : ''}
        </div>
        <div class="extmeta-repo-actions">
          <button type="button" class="btn btn-sm" data-extmeta-repo-refresh="${esc(r.id)}">${esc(_t('刷新'))}</button>
          <button type="button" class="btn btn-sm" data-extmeta-repo-del="${esc(r.id)}" data-extmeta-repo-name="${esc(loc.name)}">${esc(_t('删除'))}</button>
        </div>
      </div>`;
  }

  /**
   * @param {Record<string, any> | null | undefined} syncJob
   * @returns {string}
   */
  function renderExtMetaSourceSyncBoxHTML(syncJob) {
    if (!syncJob) return '';
    const _t = tExtMetaBilingual;
    const total = Number(syncJob.totalBytes || 0);
    const dl = Number(syncJob.downloadedBytes || 0);
    const pct = total > 0 ? Math.min(100, Math.round((dl / total) * 100)) : 35;
    const indexedCount = Number(syncJob.indexedEntries != null ? syncJob.indexedEntries : (syncJob.indexed || 0));
    const rawPhase = String(syncJob.phase || syncJob.status || '').trim();
    const phaseMap = /** @type {Record<string, string>} */ ({
      downloading: _t('下载中'),
      indexing: _t('建索引中'),
      syncing: _t('同步中'),
      running: _t('同步中'),
    });
    const syncPhaseLabel = phaseMap[rawPhase] || rawPhase || _t('同步中');
    return `
      <div class="extmeta-sync-box">
        <div style="font-size:12px;color:var(--accent);margin-bottom:4px">
          ${esc(_t('同步状态：{phase}', { phase: syncPhaseLabel }))}
          ${total > 0 ? ` · ${fmtBytes(dl)} / ${fmtBytes(total)} (${pct}%)` : ''}
          ${indexedCount > 0 ? esc(_t(' · 已建索引 {count} 条', { count: indexedCount.toLocaleString() })) : ''}
        </div>
        <div class="progress-track"><span style="width:${pct}%"></span></div>
      </div>`;
  }

  /**
   * @param {Record<string, any>} s
   * @param {{ name: string, description: string }} loc
   * @param {{ label: string, cls: string }} km
   * @param {{ label: string, cls: string, raw: string }} sf
   * @returns {string}
   */
  function renderExtMetaSourceTitleRowHTML(s, loc, km, sf) {
    const _t = tExtMetaBilingual;
    return `<div class="extmeta-source-title-row">
      <strong>${esc(loc.name)}</strong>
      <span class="badge ${km.cls}">${esc(km.label)}</span>
      ${sf.label ? `<span class="badge ${sf.cls}" title="${esc(sf.raw)}">${esc(sf.label)}</span>` : ''}
      ${renderExtMetaSourceOriginBadgesHTML(s)}
      <span class="badge ${s.ready ? 'badge-success' : 'badge-warn'}">${esc(s.ready ? _t('已就绪') : _t('未就绪'))}</span>
      <span class="badge ${s.enabled ? 'badge-accent' : ''}">${esc(s.enabled ? _t('已启用') : _t('已停用'))}</span>
      ${s.kind === 'offline_sqlite' && s.importCovers ? `<span class="badge badge-accent">${esc(_t('匹配时导入内嵌封面'))}</span>` : ''}
      ${s.onlineEnabled ? `<span class="badge badge-warn">${esc(_t('在线补全已开'))}</span>` : ''}
    </div>`;
  }

  /**
   * @param {Record<string, any>} s
   * @param {{ label: string, cls: string, raw: string }} sf
   * @param {{
   *   sourceByID: Map<string, any>,
   *   activeSyncBySource: Map<string, any>,
   *   tagDisplayModeLabel: (m: any) => string,
   *   galleryDictionaryStatus: (d: any, syncing: boolean) => string,
   * }} h
   * @returns {string}
   */
  function renderExtMetaSourceStrategyMetaHTML(s, sf, h) {
    const _t = tExtMetaBilingual;
    const dict = h.sourceByID.get(s.tagDictSourceId);
    if (sf.raw === 'gallery_v1') {
      const dictStatus = h.galleryDictionaryStatus(dict, h.activeSyncBySource.has(s.tagDictSourceId));
      const suffix = s.tagDisplayMode === 'raw' ? '' : esc(_t('（{status}）', { status: dictStatus }));
      return `<span>${esc(_t('标题策略：{mode}', { mode: extMetaTitleModeShortLabel('gallery_v1', s.titleMode) }))}</span>
        <span>${esc(_t('标签翻译：{mode}', { mode: h.tagDisplayModeLabel(s.tagDisplayMode) }))}${suffix}</span>`;
    }
    if (sf.raw === 'mangabaka_v2') {
      return `<span>${esc(_t('标题策略：{mode}', { mode: extMetaTitleModeShortLabel('mangabaka_v2', s.titleMode) }))}</span>`;
    }
    if (dict) {
      return `<span>${esc(_t('词典：{name}（{mode}）', { name: localizeExtMetaSource(dict).name, mode: h.tagDisplayModeLabel(s.tagDisplayMode) }))}</span>`;
    }
    return '';
  }

  /** @param {Record<string, any>} s @returns {string} */
  function renderExtMetaSourcePathsHTML(s) {
    if (!s.localPath && !s.downloadUrl && !s.onlineApiUrl) return '';
    const _t = tExtMetaBilingual;
    return `<div class="extmeta-source-meta">
      ${s.localPath ? `<span>${esc(_t('本地路径：'))}<code>${esc(s.localPath)}</code></span>` : ''}
      ${s.downloadUrl ? `<span>${esc(_t('下载地址：'))}<code>${esc(s.downloadUrl)}</code></span>` : ''}
      ${s.onlineApiUrl ? `<span>${esc(_t('在线 API：'))}<code>${esc(s.onlineApiUrl)}</code></span>` : ''}
    </div>`;
  }

  /**
   * @param {Record<string, any>} s
   * @param {{
   *   sourceByID: Map<string, any>,
   *   activeSyncBySource: Map<string, any>,
   *   sourceKindMeta: (k: any) => { label: string, cls: string },
   *   schemaFormatMeta: (s: any) => { label: string, cls: string, raw: string },
   *   walWarningHTML: (s: any) => string,
   *   autoUpdateLabel: (m: any) => string,
   *   tagDisplayModeLabel: (m: any) => string,
   *   galleryDictionaryStatus: (d: any, syncing: boolean) => string,
   * }} h
   * @returns {string}
   */
  function renderExtMetaSourceCardHTML(s, h) {
    const _t = tExtMetaBilingual;
    const loc = localizeExtMetaSource(s);
    const km = h.sourceKindMeta(s.kind);
    const sf = h.schemaFormatMeta(s);
    const syncJob = h.activeSyncBySource.get(s.id);
    const sizeSpan = Number(s.fileSize || 0) > 0 ? `<span>${esc(_t('体积：{bytes}', { bytes: fmtBytes(s.fileSize) }))}</span>` : '';
    const descDiv = loc.description ? `<div style="font-size:12px;color:var(--text-secondary);margin-top:4px">${esc(loc.description)}</div>` : '';
    const errDiv = s.lastError ? `<div class="extmeta-source-err">${esc(_t('最近错误：{error}', { error: s.lastError }))}</div>` : '';
    const disAttr = syncJob ? 'disabled' : '';
    return `
      <div class="extmeta-source-card">
        <div class="extmeta-source-head">
          <div class="extmeta-source-info">
            ${renderExtMetaSourceTitleRowHTML(s, loc, km, sf)}
            ${descDiv}
            ${h.walWarningHTML(s)}
            <div class="extmeta-source-meta">
              <span>${_t('条目数：{count}', { count: `<strong>${Number(s.entryCount || 0).toLocaleString()}</strong>` })}</span>
              ${sizeSpan}
              <span>${esc(_t('更新频率：{freq}', { freq: h.autoUpdateLabel(s.autoUpdate) }))}</span>
              <span>${esc(_t('上次更新：{time}', { time: fmtTime(s.lastUpdatedAt) }))}</span>
              ${renderExtMetaSourceStrategyMetaHTML(s, sf, h)}
            </div>
            ${renderExtMetaSourcePathsHTML(s)}
            ${renderExtMetaSourceSyncBoxHTML(syncJob)}
            ${errDiv}
          </div>
          <div class="extmeta-source-actions">
            <label class="check-row" style="margin-right:4px">
              <input type="checkbox" data-extmeta-src-toggle="${esc(s.id)}" ${s.enabled ? 'checked' : ''}>
              <span>${esc(_t('启用'))}</span>
            </label>
            <button type="button" class="btn btn-sm" data-extmeta-src-sync="${esc(s.id)}" data-force="false" ${disAttr}>${esc(s.ready ? _t('检查更新') : _t('立即下载'))}</button>
            <button type="button" class="btn btn-sm" data-extmeta-src-sync="${esc(s.id)}" data-force="true" ${disAttr}>${esc(_t('强制重下'))}</button>
            <button type="button" class="btn btn-sm" data-extmeta-src-edit="${esc(s.id)}">${esc(_t('配置'))}</button>
            <button type="button" class="btn btn-sm" data-extmeta-src-del="${esc(s.id)}" data-extmeta-src-name="${esc(loc.name)}">${esc(_t('删除'))}</button>
          </div>
        </div>
      </div>`;
  }

  /**
   * Renders the subscribed repositories and configured external sources sections inside #extmeta-market-card.
   * @param {{
   *   repos: any[],
   *   visibleMarketSources: any[],
   *   sourceByID: Map<string, any>,
   *   activeSyncBySource: Map<string, any>,
   *   safeHttpURL: (raw: any) => string,
   *   sourceKindMeta: (k: any) => { label: string, cls: string },
   *   schemaFormatMeta: (s: any) => { label: string, cls: string, raw: string },
   *   walWarningHTML: (s: any) => string,
   *   autoUpdateLabel: (m: any) => string,
   *   tagDisplayModeLabel: (m: any) => string,
   *   galleryDictionaryStatus: (d: any, syncing: boolean) => string,
   * }} opts
   * @returns {string}
   */
  function renderExtMetaMarketSectionsHTML(opts) {
    const _t = tExtMetaBilingual;
    const repos = Array.isArray(opts.repos) ? opts.repos : [];
    const sources = Array.isArray(opts.visibleMarketSources) ? opts.visibleMarketSources : [];
    const reposBlock = repos.length === 0
      ? `<div class="empty-box" style="padding:18px">${esc(_t('暂未订阅外部元数据仓库。'))}</div>`
      : `<div class="extmeta-repo-list">${repos.map((r) => renderExtMetaRepoItemHTML(r, opts.safeHttpURL)).join('')}</div>`;
    const sourcesBlock = sources.length === 0
      ? `<div class="empty-box" style="padding:18px">${esc(_t('暂无扩展数据源，请订阅仓库或点击右上角「+ 手动添加自定义源」。'))}</div>`
      : `<div class="extmeta-source-list">${sources.map((s) => renderExtMetaSourceCardHTML(s, opts)).join('')}</div>`;
    return `
        <div class="extmeta-subdivider">
          <div style="font-size:13px;font-weight:600;margin-bottom:8px">${esc(_t('已订阅仓库（{count}）', { count: repos.length }))}</div>
          ${reposBlock}
        </div>
        <div class="extmeta-subdivider" style="margin-bottom:0">
          <div class="section-head" style="margin-bottom:8px">
            <span style="font-size:13px;font-weight:600">${esc(_t('已配置扩展数据源（{count}）', { count: sources.length }))}</span>
            <span class="badge">${esc(_t('{count} 个已就绪', { count: sources.filter((s) => s.ready).length }))}</span>
          </div>
          ${sourcesBlock}
        </div>`;
  }

  // <shard-exports>
  Object.assign(MA.admin, {
    isExtMetaGlobalLocale,
    isMangaBakaV2Schema,
    normalizeMangaBakaTitlePref,
    renderExtMetaTitleModeOptionsHTML,
    renderExtMetaTitleModeFieldHTML,
    syncExtMetaAddSourceTitleMode,
    localizeExtMetaRepo,
    localizeExtMetaSource,
    renderExtMetaSourceOriginBadgesHTML,
    resolveExtMetaMangaBakaState,
    renderExtMetaHeadlinersHTML,
    bindExtMetaMangaBakaCard,
    renderExtMetaMarketSectionsHTML,
  });
  // </shard-exports>
})(window.__MA_INTERNAL__);
