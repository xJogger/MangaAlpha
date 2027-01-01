// Admin cover size preset setting, split dual-layer cache stats/clear UI, and SQLite export coverQuality control.
// INVARIANT(§6.1)

/** @param {MangaAlphaInternal} MA */
(function (MA) {
  'use strict';

  // <shard-imports>
  const { api, confirmModal, esc, fmtBytes, fmtMiB, toast } = MA.core;
  const { bumpCoverVersion } = MA.shelf;
  // </shard-imports>

  /** @param {any} k @param {Record<string, any>} [v] @returns {string} */
  function translateAdminCoverText(k, v) {
    if (typeof MA === 'object' && MA && MA.i18n && typeof MA.i18n.t === 'function') {
      return MA.i18n.t(k, v);
    }
    const raw = String(k == null ? '' : k).replace(/^[^\u0004]*\u0004/, '');
    if (!v) return raw;
    return raw.replace(/\{([a-zA-Z0-9_]+)\}/g, (m, n) => (v[n] == null ? m : String(v[n])));
  }

  const COVER_SIZE_PRESET_LEGACY_VALUE = 'legacy_400';

  /** @param {any} raw @returns {'compact' | 'hd' | 'uhd'} */
  function normalizeCoverSizePreset(raw) {
    const val = String(raw == null ? '' : raw).trim().toLowerCase();
    if (val === 'compact' || val === 'uhd') return val;
    return 'hd';
  }

  /** @param {Record<string, any> | null | undefined} [settings] @returns {boolean} */
  function isCoverSizePresetLegacy(settings) {
    if (!settings || typeof settings !== 'object') return false;
    const raw = settings.cover_size_preset_legacy;
    return raw === true || String(raw == null ? '' : raw).trim().toLowerCase() === 'true';
  }

  /** @param {any} selectElOrRaw @returns {'compact' | 'hd' | 'uhd' | undefined} */
  function collectCoverSizePresetPayload(selectElOrRaw) {
    const raw = selectElOrRaw && typeof selectElOrRaw === 'object' && 'value' in selectElOrRaw
      ? selectElOrRaw.value
      : selectElOrRaw;
    const val = String(raw == null ? '' : raw).trim().toLowerCase();
    if (val === COVER_SIZE_PRESET_LEGACY_VALUE) return undefined;
    return normalizeCoverSizePreset(val);
  }

  /**
   * @param {Record<string, any>} payload
   * @param {any} selectElOrRaw
   * @returns {Record<string, any>}
   */
  function applyCoverSizePresetPayload(payload, selectElOrRaw) {
    const nextPreset = collectCoverSizePresetPayload(selectElOrRaw);
    if (nextPreset && payload && typeof payload === 'object') {
      payload.cover_size_preset = nextPreset;
    }
    return payload;
  }

  /** @param {Record<string, any>} [settings] @returns {string} */
  function renderCoverSizePresetFieldHTML(settings) {
    const _t = translateAdminCoverText;
    const legacy = isCoverSizePresetLegacy(settings);
    const preset = normalizeCoverSizePreset(settings && settings.cover_size_preset);
    const legacyOpt = legacy
      ? `<option value="${COVER_SIZE_PRESET_LEGACY_VALUE}" selected>${esc(_t('旧版兼容（约 400px · 当前沿用旧缓存）'))}</option>`
      : '';
    const legacyHint = legacy
      ? `<div class="field-hint">${esc(_t('当前仍沿用旧版 400px 缓存；一旦切换为 420px / 600px / 800px 并保存，此兼容选项将永久隐藏。'))}</div>`
      : '';
    return `<div class="field">
      <label for="set-cover-size-preset">${esc(_t('封面缩略图清晰度'))}</label>
      <select id="set-cover-size-preset" name="cover_size_preset">
        ${legacyOpt}
        <option value="compact" ${!legacy && preset === 'compact' ? 'selected' : ''}>${esc(_t('紧凑省流（420px）'))}</option>
        <option value="hd" ${!legacy && preset === 'hd' ? 'selected' : ''}>${esc(_t('高清（600px · 默认）'))}</option>
        <option value="uhd" ${!legacy && preset === 'uhd' ? 'selected' : ''}>${esc(_t('超清（800px）'))}</option>
      </select>
      <div class="field-hint">${esc(_t('切档会自动作废旧缩略图并按需懒重压（绝不拆包归档）；高清（600px）与超清（800px）档 Bangumi 封面均按需拉取大图（仅 420px 紧凑档拉中图）；单页收藏 640px 独立不受影响。'))}</div>
      ${legacyHint}
    </div>`;
  }

  /**
   * @param {any} entries
   * @param {string} type
   * @returns {{ bytes?: number, files?: number, count?: number }}
   */
  function pickCacheEntryStat(entries, type) {
    if (Array.isArray(entries)) {
      return entries.find((e) => e && e.type === type) || {};
    }
    if (entries && typeof entries === 'object' && entries[type]) {
      return entries[type];
    }
    return {};
  }

  /** @param {{ files?: number, count?: number }} stat @returns {number} */
  function cacheFileCount(stat) {
    if (!stat || typeof stat !== 'object') return 0;
    if (stat.files !== undefined && stat.files !== null) return Number(stat.files) || 0;
    if (stat.count !== undefined && stat.count !== null) return Number(stat.count) || 0;
    return 0;
  }

  /** @param {Record<string, any>} [cache] @returns {string} */
  function renderAdminCacheStatsCardHTML(cache) {
    const _t = translateAdminCoverText;
    const c = cache || {};
    const entries = c.entries || {};
    const rangeStat = pickCacheEntryStat(entries, 'range');
    const pageStat = pickCacheEntryStat(entries, 'page');
    const derivedStat = c.derivedThumbnails || {};
    const masterStat = c.seriesThumbnails || {};
    const bgmStat = c.bangumiCovers || {};
    const koboCache = c.koboCache;
    return `<div class="card">
      <div class="section-head">
        <h3>${esc(_t('磁盘与数据库缓存统计'))}</h3>
        <button type="button" class="btn btn-sm" data-clear-cache="all">${esc(_t('清空全部缓存'))}</button>
      </div>
      <div class="stat-grid">
        <div class="stat-box">
          <div class="k">${esc(_t('Range 分块缓存（115 / WebDAV）'))}</div>
          <div class="v" style="font-size:17px">${esc(_t('{size} · {count} 块', { size: fmtMiB(rangeStat.bytes), count: cacheFileCount(rangeStat) }))}</div>
          <button type="button" class="btn btn-sm" style="margin-top:8px" data-clear-cache="range">${esc(_t('清理 Range'))}</button>
        </div>
        <div class="stat-box">
          <div class="k">${esc(_t('解压页面缓存'))}</div>
          <div class="v" style="font-size:17px">${esc(_t('{size} · {count} 页', { size: fmtMiB(pageStat.bytes), count: cacheFileCount(pageStat) }))}</div>
          <button type="button" class="btn btn-sm" style="margin-top:8px" data-clear-cache="page">${esc(_t('清理页面缓存'))}</button>
        </div>
        <div class="stat-box">
          <div class="k">${esc(_t('归档目录索引 (ZIP/RAR)'))}</div>
          <div class="v" style="font-size:17px">${esc(_t('{count} 本', { count: Number(c.archiveIndexes || 0).toLocaleString() }))}</div>
          <button type="button" class="btn btn-sm" style="margin-top:8px" data-clear-cache="archive">${esc(_t('清理索引'))}</button>
        </div>
        <div class="stat-box">
          <div class="k">${esc(_t('派生缩略图缓存'))}</div>
          <div class="v" style="font-size:17px">${esc(_t('{size} · {count} 张', { size: fmtMiB(derivedStat.bytes), count: cacheFileCount(derivedStat) }))}</div>
          <button type="button" class="btn btn-sm" style="margin-top:8px" data-clear-cache="thumbnail_derived">${esc(_t('清理派生缩略图'))}</button>
        </div>
        <div class="stat-box">
          <div class="k">${esc(_t('本地归档封面母本'))}</div>
          <div class="v" style="font-size:17px">${esc(_t('{size} · {count} 张', { size: fmtMiB(masterStat.bytes), count: cacheFileCount(masterStat) }))}</div>
          <button type="button" class="btn btn-sm" style="margin-top:8px" data-clear-cache="thumbnail">${esc(_t('清理本地封面母本'))}</button>
        </div>
        ${koboCache ? `<div class="stat-box">
          <div class="k">${esc(_t('Kobo KePub 缓存'))}</div>
          <div class="v">${esc(_t('{used} / {max} GiB · {count} 本', { used: fmtBytes(koboCache.sizeBytes), max: koboCache.maxBytes / 1024 ** 3, count: koboCache.count }))}</div>
          <button type="button" class="btn btn-sm" data-clear-cache="kobo">${esc(_t('清理 Kobo 缓存'))}</button>
        </div>` : ''}
        <div class="stat-box">
          <div class="k">${esc(_t('Bangumi 封面缓存'))}</div>
          <div class="v" style="font-size:17px">${esc(_t('{size} · {count} 张', { size: fmtMiB(bgmStat.bytes), count: cacheFileCount(bgmStat) }))}</div>
          <button type="button" class="btn btn-sm" style="margin-top:8px" data-clear-cache="bangumi">${esc(_t('清理 Bgm 封面'))}</button>
        </div>
      </div>
    </div>`;
  }

  /** @param {string} ct @returns {Promise<boolean>} */
  async function confirmCacheClear(ct) {
    const _t = translateAdminCoverText;
    if (ct === 'thumbnail_derived') {
      return true;
    }
    if (ct === 'thumbnail') {
      return confirmModal(
        _t('确认清理本地归档封面母本与派生缩略图？清理后归档封面不会自动拆包恢复，需通过书库「提取首卷作为系列封面…」手动重提；手动上传的自定义封面与单页收藏原图受保护不会被删除。'),
        { title: _t('清理本地归档封面母本'), confirmText: _t('确认清理'), danger: true },
      );
    }
    if (ct === 'all') {
      return confirmModal(
        _t('确认清空全部缓存？清理后本地归档封面母本需手动重提，但手动上传的自定义封面与单页收藏原图受保护不会被删除。'),
        { title: _t('清空全部缓存'), confirmText: _t('确认清空'), danger: true },
      );
    }
    return confirmModal(_t('确认清理缓存 ({type})？', { type: ct }), {
      title: _t('清理缓存'),
      confirmText: _t('确认清理'),
    });
  }

  /**
   * @param {Element} body
   * @param {() => Promise<any> | void} [refreshSettings]
   */
  function bindAdminCacheClearButtons(body, refreshSettings) {
    const _t = translateAdminCoverText;
    if (!body || typeof body.querySelectorAll !== 'function') return;
    body.querySelectorAll('button[data-clear-cache]').forEach((node) => {
      const btn = /** @type {HTMLButtonElement} */ (node);
      btn.onclick = async () => {
        const ct = String(btn.getAttribute('data-clear-cache') || '').trim();
        if (!ct) return;
        const accepted = await confirmCacheClear(ct);
        if (!accepted || btn.isConnected === false) return;
        try {
          await api(`/admin/api/cache/${encodeURIComponent(ct)}`, { method: 'DELETE' });
          bumpCoverVersion();
          toast(_t('缓存清理完成'));
          if (typeof refreshSettings === 'function') void refreshSettings();
        } catch (err) {
          toast((err && err.message) || _t('清理缓存失败'), 'error');
        }
      };
    });
  }

  /** @param {any} raw @returns {'derived' | 'original'} */
  function normalizeExportCoverQuality(raw) {
    return String(raw == null ? '' : raw).trim().toLowerCase() === 'original' ? 'original' : 'derived';
  }

  /** @param {{ coverMode?: string, coverQuality?: string }} [draft] @returns {string} */
  function renderLibraryExportCoverQualityHTML(draft) {
    const _t = translateAdminCoverText;
    const d = draft || {};
    const coverMode = String(d.coverMode || 'all_covers');
    const prevEl = typeof document !== 'undefined' ? document.getElementById('ext-lib-export-cover-quality') : null;
    const quality = normalizeExportCoverQuality(prevEl ? prevEl.value : d.coverQuality);
    return `<div class="field" style="margin:0">
      <label for="ext-lib-export-cover-quality">${esc(_t('封面清晰度'))}</label>
      <select id="ext-lib-export-cover-quality" ${coverMode === 'none' ? 'disabled' : ''}>
        <option value="derived" ${quality !== 'original' ? 'selected' : ''}>${esc(_t('当前缩略图（默认，体积小巧）'))}</option>
        <option value="original" ${quality === 'original' ? 'selected' : ''}>${esc(_t('原始高清母本（画质最高，导出文件较大）'))}</option>
      </select>
    </div>`;
  }

  /**
   * @param {HTMLSelectElement | null} coverEl
   * @param {HTMLSelectElement | null} qualityEl
   * @returns {'derived' | 'original'}
   */
  function syncLibraryExportCoverQuality(coverEl, qualityEl) {
    if (!qualityEl) return 'derived';
    qualityEl.disabled = Boolean(coverEl && coverEl.value === 'none');
    return normalizeExportCoverQuality(qualityEl.value);
  }

  // <shard-exports>
  Object.assign(MA.admin, {
    normalizeCoverSizePreset,
    isCoverSizePresetLegacy,
    collectCoverSizePresetPayload,
    applyCoverSizePresetPayload,
    renderCoverSizePresetFieldHTML,
    renderAdminCacheStatsCardHTML,
    bindAdminCacheClearButtons,
    normalizeExportCoverQuality,
    renderLibraryExportCoverQualityHTML,
    syncLibraryExportCoverQuality,
  });
  // </shard-exports>
})(window.__MA_INTERNAL__);
