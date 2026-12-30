/** @param {MangaAlphaInternal} MA */
(function (MA) {
  'use strict';

  // <shard-imports>
  const { state } = MA;
  const {
    CHUNKED_UPLOAD_THRESHOLD, api, closeModal, confirmModal, esc, fetchAuthenticatedBlob, fmtBytes, fmtTime,
    isAbortError, isPhysicalArchiveProvider, openModal, pipelineStageLabel, providerLabel, schedulePoll,
    startOfflineDownload, stopPolling, toast, uploadFileInChunks, xhrUploadFormData,
  } = MA.core;
  const {
    bindMaintCancelButtons, bumpCoverVersion, currentUserId, renderMaintJobRows,
    bindMetadataDataToolsCards, renderMetadataDataToolsCardsHTML,
  } = MA.shelf;
  const { runAdminSubRender } = MA.admin;
  const renderLibraryExportCoverQualityHTML = (...a) => MA.admin.renderLibraryExportCoverQualityHTML(...a), syncLibraryExportCoverQuality = (...a) => MA.admin.syncLibraryExportCoverQuality(...a);
  // </shard-imports>

  // --- Admin Bangumi Scraper Center ---

  const DEFAULT_RECOMMENDED_META_REPO_URL = 'https://raw.githubusercontent.com/BlackMuseCode/mangaalpha-metadata-repo/main/repo.json';

  function extSafeHttpURL(raw) {
    const val = String(raw || '').trim();
    if (!/^https?:\/\/\S+$/i.test(val)) return '';
    return val;
  }

  function extSourceKindMeta(kind) {
    const _t = (k, v = undefined) => (typeof MA === 'object' && MA && MA.i18n && typeof MA.i18n.t === 'function' ? MA.i18n.t(k, v) : (v ? String(k).replace(/\{([a-zA-Z0-9_]+)\}/g, (m, n) => (v[n] == null ? m : String(v[n]))) : String(k)));
    switch (kind) {
      case 'offline_sqlite': return { label: _t('离线图库'), cls: 'badge-accent' };
      case 'tag_dictionary': return { label: _t('标签词典'), cls: 'badge-success' };
      case 'mapping_pack': return { label: _t('映射包'), cls: 'badge-warn' };
      case 'bangumi_archive': return { label: _t('Bangumi 源'), cls: 'badge-bgm' };
      default: return { label: kind || _t('扩展源'), cls: '' };
    }
  }

  const EXT_LOCAL_WAL_HINT = '若挂载 Komga database.sqlite，请先停止 Komga 或执行 WAL Checkpoint，勿遗漏 -wal';

  function extSchemaFormatMeta(src) {
    const _t = (k, v = undefined) => (typeof MA === 'object' && MA && MA.i18n && typeof MA.i18n.t === 'function' ? MA.i18n.t(k, v) : (v ? String(k).replace(/\{([a-zA-Z0-9_]+)\}/g, (m, n) => (v[n] == null ? m : String(v[n]))) : String(k)));
    const raw = String((src && (src.schemaFormat || src.schemaType)) || '').trim();
    const key = raw.toLowerCase();
    switch (key) {
      case 'komga_sqlite_v1':
        return { label: 'Komga DB', cls: 'badge-accent', raw };
      case 'mangaalpha_meta_v2':
        return { label: _t('开放规范 v2'), cls: 'badge-accent', raw };
      case 'mangaalpha_meta_v1':
        return { label: _t('开放规范 v1'), cls: '', raw };
      case 'gallery_v1':
        return { label: _t('图库 v1'), cls: '', raw };
      case 'tag_translation_text_v1':
        return { label: _t('词典 v1'), cls: '', raw };
      case 'mangaalpha_mapping_v1':
        return { label: _t('映射 v1'), cls: '', raw };
      default:
        return { label: raw, cls: '', raw };
    }
  }

  function extWalWarningHTML(src) {
    const _t = (k, v = undefined) => (typeof MA === 'object' && MA && MA.i18n && typeof MA.i18n.t === 'function' ? MA.i18n.t(k, v) : (v ? String(k).replace(/\{([a-zA-Z0-9_]+)\}/g, (m, n) => (v[n] == null ? m : String(v[n]))) : String(k)));
    if (!src || !src.walWarning) return '';
    const hasBytes = Number(src.walWarningBytes || 0) > 0;
    const msg = src.walWarningMessage || _t('检测到同目录存在未 Checkpoint 的 -wal 日志，可能缺少最新增量数据；请先停止 Komga 或执行 Checkpoint 后再同步');
    const titleText = hasBytes
      ? _t('⚠ 未 Checkpoint 的 -wal 日志告警（{bytes}）：', { bytes: fmtBytes(src.walWarningBytes) })
      : _t('⚠ 未 Checkpoint 的 -wal 日志告警：');
    return `<div class="extmeta-wal-warning" role="alert"><strong>${esc(titleText)}</strong><span>${esc(msg)}</span></div>`;
  }

  function extUploadPaneHTML(prefix) {
    const _t = (k, v = undefined) => (typeof MA === 'object' && MA && MA.i18n && typeof MA.i18n.t === 'function' ? MA.i18n.t(k, v) : (v ? String(k).replace(/\{([a-zA-Z0-9_]+)\}/g, (m, n) => (v[n] == null ? m : String(v[n]))) : String(k)));
    return `
      <div class="extmeta-upload-notice">
        <strong>${esc(_t('大文件与反向代理提示：'))}</strong>${_t('超过 20 MiB 的文件将自动按 20 MiB 分片流式上传（兼容 Cloudflare 及常见反向代理 {directive} 限制，单分片支持失败自动重试）；若服务端与离线库位于同一主机，也可切换至「本机路径 / 远程 URL」直接挂载 ({field})。', { directive: '<code>client_max_body_size</code>', field: '<code>localPath</code>' })}
      </div>
      <div class="field" style="margin-bottom:0">
        <label for="${esc(prefix)}-upload-file">${_t('选择离线包或数据库文件（支持 {exts}）', { exts: '<code>.sqlite</code> / <code>.sqlite3</code> / <code>.db</code> / <code>.zip</code> / <code>.gz</code> / <code>.zst</code>' })}</label>
        <input type="file" id="${esc(prefix)}-upload-file" accept=".sqlite,.sqlite3,.db,.zip,.gz,.gzip,.zst,.zstd">
        <div class="extmeta-file-meta" id="${esc(prefix)}-upload-file-meta">${_t('支持流式直传与自动格式探测（{komga} / {openSpec} / {gallery}）。', { komga: '<code>komga_sqlite_v1</code>', openSpec: esc(_t('开放规范 v1 & v2')), gallery: '<code>gallery_v1</code>' })}</div>
      </div>
      <div class="extmeta-upload-progress" id="${esc(prefix)}-upload-progress-wrap" style="display:none">
        <div style="font-size:12px;color:var(--accent);margin-bottom:5px" id="${esc(prefix)}-upload-status">${esc(_t('正在准备上传…'))}</div>
        <div class="progress-track"><span id="${esc(prefix)}-upload-bar" style="width:0%"></span></div>
      </div>
    `;
  }

  function buildExtUploadCompletePayload(orderedFields) {
    const payload = {};
    (orderedFields || []).forEach(([k, v]) => {
      if (v == null) return;
      if (k === 'enabled' || k === 'importCovers') {
        if (typeof v === 'boolean') {
          payload[k] = v;
        } else {
          const lower = String(v).trim().toLowerCase();
          if (lower === 'true') payload[k] = true;
          else if (lower === 'false') payload[k] = false;
        }
        return;
      }
      if (typeof v === 'boolean') {
        payload[k] = v;
        return;
      }
      const str = String(v);
      if (k === 'tagDictSourceId' || str !== '') {
        payload[k] = str;
      }
    });
    return payload;
  }

  function bindExtUploadPane({ prefix, uploadBtnId, getOrderedFields, onSuccess }) {
    const _t = (k, v = undefined) => (typeof MA === 'object' && MA && MA.i18n && typeof MA.i18n.t === 'function' ? MA.i18n.t(k, v) : (v ? String(k).replace(/\{([a-zA-Z0-9_]+)\}/g, (m, n) => (v[n] == null ? m : String(v[n]))) : String(k)));
    const fileInput = document.getElementById(`${prefix}-upload-file`);
    const fileMeta = document.getElementById(`${prefix}-upload-file-meta`);
    const progWrap = document.getElementById(`${prefix}-upload-progress-wrap`);
    const progBar = document.getElementById(`${prefix}-upload-bar`);
    const progStatus = document.getElementById(`${prefix}-upload-status`);
    const uploadBtn = document.getElementById(uploadBtnId);

    if (fileInput && fileMeta) {
      fileInput.onchange = () => {
        const file = fileInput.files && fileInput.files[0];
        fileMeta.textContent = file
          ? _t('已选择：{name}（{bytes}）', { name: file.name, bytes: fmtBytes(file.size || 0) })
          : _t('支持流式直传与自动格式探测（komga_sqlite_v1 / 开放规范 v1 & v2 / gallery_v1）。');
      };
    }

    if (uploadBtn) {
      uploadBtn.onclick = async () => {
        if (uploadBtn.disabled) return;
        const file = fileInput && fileInput.files && fileInput.files[0];
        if (!file) {
          toast(_t('请先选择要上传的 SQLite 或离线压缩包文件'), 'error');
          return;
        }
        const orderedFields = typeof getOrderedFields === 'function' ? getOrderedFields(file) : [];
        const useChunked = Number(file.size || 0) > CHUNKED_UPLOAD_THRESHOLD;

        uploadBtn.disabled = true;
        if (progWrap) progWrap.style.display = '';
        if (progBar) progBar.style.width = '0%';
        if (progStatus) progStatus.textContent = _t('准备上传 {name}…', { name: file.name });

        try {
          let res;
          if (useChunked) {
            res = await uploadFileInChunks({
              baseURL: '/admin/api/metadata/sources/upload',
              file,
              completeBody: buildExtUploadCompletePayload(orderedFields),
              isCurrent: () => Boolean(uploadBtn && uploadBtn.isConnected),
              onProgress: ({ loaded, total, pct, partIndex, totalParts }) => {
                if (!uploadBtn.isConnected) return;
                if (progBar) progBar.style.width = `${pct}%`;
                if (progStatus) {
                  const partSuffix = totalParts > 1 ? _t(' · 分片 {cur}/{total}', { cur: partIndex + 1, total: totalParts }) : '';
                  progStatus.textContent = _t('正在分片上传：{pct}%（{loaded} / {total}{part}）', { pct, loaded: fmtBytes(loaded), total: fmtBytes(total), part: partSuffix });
                }
              },
              onCompleting: () => {
                if (!uploadBtn.isConnected) return;
                if (progBar) progBar.style.width = '100%';
                if (progStatus) progStatus.textContent = _t('已上传 100%，服务端正在合并校验并建立索引…');
              },
            });
          } else {
            const fd = new FormData();
            orderedFields.forEach(([k, v]) => {
              if (v != null && (k === 'tagDictSourceId' || String(v) !== '')) {
                fd.append(k, String(v));
              }
            });
            // Append file part last so the backend can stream directly without temp spill.
            fd.append('file', file);
            res = await xhrUploadFormData('/admin/api/metadata/sources/upload', fd, {
              onProgress: ({ loaded, total, computable, pct }) => {
                if (progBar) progBar.style.width = `${computable ? pct : 35}%`;
                if (progStatus) {
                  if (computable && loaded >= total) {
                    progStatus.textContent = _t('已上传 100%（{total}），服务端正在探测格式并建立索引…', { total: fmtBytes(total) });
                  } else if (computable) {
                    progStatus.textContent = _t('正在上传：{pct}%（{loaded} / {total}）', { pct, loaded: fmtBytes(loaded), total: fmtBytes(total) });
                  } else {
                    progStatus.textContent = _t('正在上传：{loaded}…', { loaded: fmtBytes(loaded) });
                  }
                }
              },
            });
          }
          if (!uploadBtn.isConnected) return;
          const sf = extSchemaFormatMeta(res);
          toast(sf.label ? _t('离线数据源已上传并导入 ({format})', { format: sf.label }) : _t('离线数据源已上传并导入'));
          closeModal();
          if (onSuccess) onSuccess(res);
        } catch (err) {
          if (err && err.name === 'AbortError') return;
          if (uploadBtn.isConnected) uploadBtn.disabled = false;
          if (progStatus) progStatus.textContent = _t('上传失败：{msg}', { msg: err.message });
          toast(err.message, 'error');
        }
      };
    }
  }

  function extTagDisplayModeLabel(mode) {
    const _t = (k, v = undefined) => (typeof MA === 'object' && MA && MA.i18n && typeof MA.i18n.t === 'function' ? MA.i18n.t(k, v) : (v ? String(k).replace(/\{([a-zA-Z0-9_]+)\}/g, (m, n) => (v[n] == null ? m : String(v[n]))) : String(k)));
    switch ((mode || 'zh').toLowerCase()) {
      case 'bilingual': return _t('中英双语');
      case 'raw': return _t('原始标签');
      default: return _t('仅中文');
    }
  }

  const EXT_GALLERY_TITLE_MODES = {
    zh_clean: ['中文精简优先', '中文精简优先（保护本地中文）'],
    jpn_raw: ['优先日文/副标题原文', '优先日文/副标题原文 (title_jpn)'],
    en_raw: ['优先英文/主标题原文', '优先英文/主标题原文 (title)'],
  };

  function extGalleryTitleField(prefix, value) {
    const _t = (k, v = undefined) => (typeof MA === 'object' && MA && MA.i18n && typeof MA.i18n.t === 'function' ? MA.i18n.t(k, v) : (v ? String(k).replace(/\{([a-zA-Z0-9_]+)\}/g, (m, n) => (v[n] == null ? m : String(v[n]))) : String(k)));
    return `<div class="field" id="${prefix}-title-mode-field">
      <label for="${prefix}-title-mode">${esc(_t('标题展示策略'))}</label>
      <select id="${prefix}-title-mode">
        ${Object.entries(EXT_GALLERY_TITLE_MODES).map(([mode, [, label]]) =>
          `<option value="${mode}" ${(value || 'zh_clean') === mode ? 'selected' : ''}>${esc(_t(label))}</option>`).join('')}
      </select>
    </div>`;
  }

  function extGalleryDictionaryStatus(dict, syncing) {
    const _t = (k, v = undefined) => (typeof MA === 'object' && MA && MA.i18n && typeof MA.i18n.t === 'function' ? MA.i18n.t(k, v) : (v ? String(k).replace(/\{([a-zA-Z0-9_]+)\}/g, (m, n) => (v[n] == null ? m : String(v[n]))) : String(k)));
    if (syncing) return _t('词典更新中');
    if (dict?.ready) {
      return _t('{state} · 上次更新 {time}', { state: dict.enabled ? _t('词典已就绪') : _t('词典已停用'), time: fmtTime(dict.lastUpdatedAt) });
    }
    return dict?.lastError ? _t('词典未就绪（可重试下载或本地上传）') : _t('词典待下载（也可本地上传）');
  }

  function extAutoUpdateLabel(mode) {
    const _t = (k, v = undefined) => (typeof MA === 'object' && MA && MA.i18n && typeof MA.i18n.t === 'function' ? MA.i18n.t(k, v) : (v ? String(k).replace(/\{([a-zA-Z0-9_]+)\}/g, (m, n) => (v[n] == null ? m : String(v[n]))) : String(k)));
    switch ((mode || 'manual').toLowerCase()) {
      case 'weekly': return _t('每周自动');
      case 'monthly': return _t('每月自动');
      default: return _t('手动更新');
    }
  }

  function extNormalizeChain(raw) {
    if (!Array.isArray(raw)) return [];
    const seen = new Set();
    const out = [];
    raw.forEach((item) => {
      const id = typeof item === 'string' ? item.trim() : String((item && item.sourceId) || '').trim();
      if (id && !seen.has(id)) {
        seen.add(id);
        out.push(id);
      }
    });
    return out;
  }

  function extDeriveRepoPRURL(recommendedRepoUrl) {
    const raw = String(recommendedRepoUrl || '').trim();
    const m = raw.match(/^https?:\/\/raw\.githubusercontent\.com\/([^/]+)\/([^/]+)\//i);
    if (m) return `https://github.com/${m[1]}/${m[2]}`;
    return 'https://github.com/BlackMuseCode/mangaalpha-metadata-repo';
  }

  async function extTriggerBlobDownload(filename, content, mimeType) {
    const type = mimeType || 'application/x-ndjson;charset=utf-8';
    const ad = typeof MA === 'object' && MA && MA.androidDownload;
    if (ad && typeof ad.hasBlobBridge === 'function' && ad.hasBlobBridge()) {
      const contentType = (content && typeof content === 'object' && content.type) || type;
      return ad.downloadBlob(content, filename, contentType);
    }
    if (typeof Blob === 'undefined' || typeof URL === 'undefined' || typeof URL.createObjectURL !== 'function') return false;
    const blob = content instanceof Blob ? content : new Blob([String(content || '')], { type });
    const url = URL.createObjectURL(blob);
    const a = document.createElement('a'); a.href = url; a.download = filename; a.style.display = 'none';
    document.body.appendChild(a); a.click(); a.remove();
    setTimeout(() => { try { URL.revokeObjectURL(url); } catch (_) {} }, 1500);
    return true;
  }

  function extOnlineApiDetailsHTML({ detailsId, inputId, value = '', open = false, includeToggle = false, enabled = false, marginBottom = '0' }) {
    const _t = (k, v = undefined) => (typeof MA === 'object' && MA && MA.i18n && typeof MA.i18n.t === 'function' ? MA.i18n.t(k, v) : (v ? String(k).replace(/\{([a-zA-Z0-9_]+)\}/g, (m, n) => (v[n] == null ? m : String(v[n]))) : String(k)));
    return `
        <details id="${esc(detailsId)}" style="border:1px solid var(--border);border-radius:8px;padding:10px 12px;background:var(--bg-input);margin-bottom:${esc(marginBottom)}"${open ? ' open' : ''}>
          <summary style="cursor:pointer;font-size:12.5px;font-weight:600;color:var(--text-secondary)">${esc(_t('高级选项（可选：自定义在线 API）'))}</summary>
          <div class="field-hint" style="margin-top:8px;margin-bottom:10px">${esc(_t('高级可选：仅用于接入自建或第三方兼容 GET ?q= 协议的查询服务；日常离线图库刮削与封面加载无需填写。'))}</div>
          <div class="field" style="${includeToggle ? '' : 'margin-bottom:0'}">
            <label for="${esc(inputId)}">${esc(includeToggle ? _t('在线 API 补全地址（可选，受防封限速与熔断器保护）') : _t('在线 API 补全地址（可选）'))}</label>
            <input type="url" id="${esc(inputId)}" value="${esc(value)}" placeholder="https://api.example.invalid/...">
          </div>
          ${includeToggle ? `
          <div class="field" style="margin-bottom:0">
            <label class="check-row">
              <input type="checkbox" id="ems-online-enabled" ${enabled ? 'checked' : ''}>
              <span>${esc(_t('允许在显式开启在线补全时使用该源的在线 API'))}</span>
            </label>
          </div>` : ''}
        </details>`;
  }

  function openExtMetaSourceModal(src, tagDictSources, onSaved) {
    const _t = (k, v = undefined) => (typeof MA === 'object' && MA && MA.i18n && typeof MA.i18n.t === 'function' ? MA.i18n.t(k, v) : (v ? String(k).replace(/\{([a-zA-Z0-9_]+)\}/g, (m, n) => (v[n] == null ? m : String(v[n]))) : String(k)));
    const dicts = (tagDictSources || []).slice();
    if (src.tagDictSourceId && !dicts.some((d) => d.id === src.tagDictSourceId)) {
      dicts.push({ id: src.tagDictSourceId, name: src.tagDictSourceId });
    }
    const kindInfo = extSourceKindMeta(src.kind);
    const schemaInfo = extSchemaFormatMeta(src);
    const isOfflineSQLite = src.kind === 'offline_sqlite';
    const isGallerySchema = schemaInfo.raw === 'gallery_v1';
    const isGallery = isGallerySchema && Boolean(src.titleMode);
    const dict = dicts.find((item) => item.id === src.tagDictSourceId);
    const isRepoSource = Boolean(src.repoId);
    const hasOnlineConfig = Boolean((src.onlineApiUrl && String(src.onlineApiUrl).trim()) || src.onlineEnabled);
    openModal({
      title: _t('配置数据源 · {name}', { name: src.name }),
      maxWidth: '580px',
      bodyHTML: `
        <div style="display:flex;flex-wrap:wrap;gap:6px;margin-bottom:12px">
          <span class="badge ${kindInfo.cls}">${esc(kindInfo.label)}</span>
          ${schemaInfo.label ? `<span class="badge ${schemaInfo.cls}" title="${esc(schemaInfo.raw)}">${esc(schemaInfo.label)}</span>` : ''}
          <span class="badge">${esc(src.ready ? _t('已就绪') : _t('尚未就绪'))}</span>
        </div>
        ${extWalWarningHTML(src)}
        ${isOfflineSQLite ? `
        <div class="segmented extmeta-modal-tabs" role="tablist">
          <button type="button" data-ems-tab="path" class="active">${esc(_t('本机路径 / 远程 URL'))}</button>
          <button type="button" data-ems-tab="upload">${esc(_t('Web 流式上传更新'))}</button>
        </div>` : ''}
        <div class="field">
          <label class="check-row">
            <input type="checkbox" id="ems-enabled" ${src.enabled ? 'checked' : ''}>
            <span>${esc(_t('启用此数据源'))}</span>
          </label>
        </div>
        <div id="ems-pane-path">
          <div class="field">
            <label for="ems-download-url">${esc(_t('离线包下载地址 (Download URL)'))}</label>
            <input type="url" id="ems-download-url" value="${esc(src.downloadUrl || '')}" placeholder="https://... (.sqlite / .zst / .gz / .zip / .ndjson.gz)">
          </div>
          <div class="field">
            <label for="ems-local-path">${esc(_t('服务器本地文件路径（可选，留空由同步下载管理）'))}</label>
            <input type="text" id="ems-local-path" value="${esc(src.localPath || '')}" placeholder="/data/metadata/custom.sqlite">
            <div class="field-hint extmeta-local-wal-hint">${esc(_t(EXT_LOCAL_WAL_HINT))}</div>
          </div>
        </div>
        ${isOfflineSQLite ? `
        <div id="ems-pane-upload" style="display:none;margin-bottom:14px">
          ${isRepoSource ? `<p class="field-hint">${esc(_t('此源由仓库订阅管理。覆盖上传保留名称、说明、下载地址、启用状态、关联标签词典、标签展示模式及自动更新频率。可在「本机路径 / 远程 URL」标签保存可编辑的设置。'))}</p>` : ''}
          ${extUploadPaneHTML('ems')}
        </div>` : ''}
        <div class="grid-2">
          ${isGallery ? extGalleryTitleField('ems', src.titleMode) : `<div class="field">
            <label for="ems-tag-dict">${esc(_t('关联标签词典'))}</label>
            <select id="ems-tag-dict">
              <option value="">${esc(_t('不使用翻译词典'))}</option>
              ${dicts.map((d) => `<option value="${esc(d.id)}" ${src.tagDictSourceId === d.id ? 'selected' : ''}>${esc(d.name)}${d.ready === false ? esc(_t(' (未就绪)')) : ''}</option>`).join('')}
            </select>
          </div>`}
          <div class="field">
            <label for="ems-tag-mode">${esc(_t('标签翻译模式'))}</label>
            <select id="ems-tag-mode">
              <option value="zh" ${(src.tagDisplayMode || 'zh') === 'zh' ? 'selected' : ''}>${esc(_t('中文标签（默认）'))}</option>
              <option value="bilingual" ${src.tagDisplayMode === 'bilingual' ? 'selected' : ''}>${esc(_t('中英双语标签'))}</option>
              <option value="raw" ${src.tagDisplayMode === 'raw' ? 'selected' : ''}>${esc(_t('英文原始标签（不翻译）'))}</option>
            </select>
          </div>
        </div>
        ${isGallery ? `
        <div class="field">
          <label for="ems-dict-file">${esc(_t('附属中文标签词典'))}</label>
          <div class="field-hint" id="ems-dict-status" data-gallery-source="${esc(src.id)}" aria-live="polite">${esc(extGalleryDictionaryStatus(dict))}</div>
          <input id="ems-dict-file" type="file" accept=".json,.json.gz">
          <div class="inline-action-bar">
            <button type="button" class="btn btn-sm" id="ems-dict-sync">${esc(_t('单独更新词典（1.3 MB）'))}</button>
            <button type="button" class="btn btn-sm" id="ems-dict-upload">${esc(_t('上传本地词典文件'))}</button>
          </div>
        </div>
        <div class="field">
          <div class="inline-action-bar">
            <button type="button" class="btn btn-sm" id="ems-refresh-titles" ${src.ready ? '' : 'disabled'}>${esc(_t('按当前策略刷新已匹配标题'))}</button>
            <button type="button" class="btn btn-sm" id="ems-refresh-authors" ${src.ready ? '' : 'disabled'}>${esc(_t('用标签词典刷新历史画师/社团译名（跳过 Bangumi 与手动锁定）'))}</button>
          </div>
          <div class="field-hint" id="ems-refresh-authors-status" aria-live="polite">${esc(_t('仅原地更新本外部源已匹配作品的画师/社团为日文原名，自动跳过 Bangumi 已匹配、更高优先级源与手动锁定作品。'))}</div>
        </div>` : (isGallerySchema ? `
        <div class="field">
          <div class="inline-action-bar">
            <button type="button" class="btn btn-sm" id="ems-refresh-authors" ${src.ready ? '' : 'disabled'}>${esc(_t('用标签词典刷新历史画师/社团译名（跳过 Bangumi 与手动锁定）'))}</button>
          </div>
          <div class="field-hint" id="ems-refresh-authors-status" aria-live="polite">${esc(_t('仅原地更新本外部源已匹配作品的画师/社团为日文原名，自动跳过 Bangumi 已匹配、更高优先级源与手动锁定作品。'))}</div>
        </div>` : '')}
        <div class="field">
          <label for="ems-auto-update">${esc(_t('自动检查更新频率'))}</label>
          <select id="ems-auto-update">
            <option value="manual" ${(src.autoUpdate || 'manual') === 'manual' ? 'selected' : ''}>${esc(_t('手动更新 (manual)'))}</option>
            <option value="weekly" ${src.autoUpdate === 'weekly' ? 'selected' : ''}>${esc(_t('每周自动更新 (weekly)'))}</option>
            <option value="monthly" ${src.autoUpdate === 'monthly' ? 'selected' : ''}>${esc(_t('每月自动更新 (monthly)'))}</option>
          </select>
        </div>
        ${isOfflineSQLite ? `
        <div class="field" id="ems-import-covers-wrap">
          <label class="check-row">
            <input type="checkbox" id="ems-import-covers" ${src.importCovers || src.importCoversAuto ? 'checked' : ''}>
            <span>${esc(_t('匹配时同时导入内嵌封面到本地'))}</span>
          </label>
          <div class="field-hint">${esc(_t('开启后将命中作品的内嵌封面复制到本地缓存，后续删除或替换源库不影响已导入封面。'))}</div>
          ${src.importCoversAuto ? `<div class="field-hint">${esc(_t('自动探测时，Komga 数据库默认导入封面。'))}</div>` : ''}
        </div>` : ''}
        <div id="ems-online-wrap">
          ${extOnlineApiDetailsHTML({
            detailsId: 'ems-online-details',
            inputId: 'ems-online-url',
            value: src.onlineApiUrl || '',
            open: hasOnlineConfig,
            includeToggle: true,
            enabled: Boolean(src.onlineEnabled),
          })}
        </div>
      `,
      footHTML: `
        <button type="button" class="btn btn-primary" id="ems-save-btn">${esc(_t('保存配置'))}</button>
        ${isOfflineSQLite ? `<button type="button" class="btn btn-primary" id="ems-upload-btn" style="display:none">${esc(_t('开始流式上传更新'))}</button>` : ''}
      `,
      onMount: () => {
        const importCovers = document.getElementById('ems-import-covers');
        let importCoversAuto = Boolean(src.importCoversAuto);
        if (importCovers) {
          importCovers.indeterminate = importCoversAuto;
          importCovers.onchange = () => { importCoversAuto = false; };
        }
        if (isGallery) {
          const base = `/admin/api/metadata/sources/${encodeURIComponent(src.id)}`;
          const dictStatus = document.getElementById('ems-dict-status');
          const run = (id, action) => {
            const btn = document.getElementById(id);
            btn.onclick = async () => {
              btn.disabled = true;
              try {
                await action();
              } catch (err) {
                toast(err.message, 'error');
              } finally {
                if (btn.isConnected) btn.disabled = false;
              }
            };
          };
          run('ems-dict-sync', async () => {
            if (await startOfflineDownload(`${base}/tag-dict/sync`, { force: false })) {
              dictStatus.textContent = _t('词典更新中');
              toast(_t('已开始更新标签词典'));
              if (onSaved) onSaved();
            }
          });
          run('ems-dict-upload', async () => {
            const file = document.getElementById('ems-dict-file').files[0];
            if (!file) {
              toast(_t('请选择 .json 或 .json.gz 词典文件'), 'error');
              return;
            }
            const form = new FormData();
            form.append('file', file);
            const upload = await api(`${base}/tag-dict/upload`, { method: 'POST', body: form });
            dictStatus.textContent = extGalleryDictionaryStatus(upload);
            toast(_t('词典已上传并生效'));
            if (onSaved) onSaved();
          });
          run('ems-refresh-titles', async () => {
            const result = await api(`${base}/refresh-titles`, { method: 'POST' });
            toast(_t('已更新 {count} 个系列的标题字段', { count: Number(result.updated || 0).toLocaleString() }));
            if (onSaved) onSaved();
          });
        }
        if (isGallerySchema) {
          const refreshAuthorsBtn = document.getElementById('ems-refresh-authors');
          const refreshAuthorsStatus = document.getElementById('ems-refresh-authors-status');
          let authorsRefreshing = false;
          if (refreshAuthorsBtn) {
            refreshAuthorsBtn.onclick = async () => {
              if (authorsRefreshing || refreshAuthorsBtn.disabled) return;
              authorsRefreshing = true;
              const prevLabel = refreshAuthorsBtn.textContent;
              refreshAuthorsBtn.disabled = true;
              refreshAuthorsBtn.textContent = _t('正在刷新画师/社团译名...');
              try {
                const res = await api(`/admin/api/metadata/sources/${encodeURIComponent(src.id)}/refresh-authors`, {
                  method: 'POST',
                  body: {},
                });
                const scanned = Number(res && res.scanned || 0);
                const updated = Number(res && res.updated || 0);
                const skippedBangumi = Number(res && res.skippedBangumi || 0);
                const skippedHigher = Number(res && res.skippedHigherMatch || 0);
                const skippedLocked = Number(res && res.skippedLockedOrManual || 0);
                const summary = _t('已扫描 {scanned} 部：更新 {updated} 部，跳过 Bangumi {skippedBangumi} 部 / 更高优先级源 {skippedHigher} 部 / 手动锁定 {skippedLocked} 部', {
                  scanned: scanned.toLocaleString(),
                  updated: updated.toLocaleString(),
                  skippedBangumi: skippedBangumi.toLocaleString(),
                  skippedHigher: skippedHigher.toLocaleString(),
                  skippedLocked: skippedLocked.toLocaleString(),
                });
                if (refreshAuthorsStatus && refreshAuthorsStatus.isConnected) {
                  refreshAuthorsStatus.textContent = summary;
                }
                toast(summary);
                if (onSaved) onSaved();
              } catch (err) {
                toast(err.message, 'error');
              } finally {
                authorsRefreshing = false;
                if (refreshAuthorsBtn.isConnected) {
                  refreshAuthorsBtn.disabled = !src.ready;
                  refreshAuthorsBtn.textContent = prevLabel;
                }
              }
            };
          }
        }
        if (isOfflineSQLite) {
          const panePath = document.getElementById('ems-pane-path');
          const paneUpload = document.getElementById('ems-pane-upload');
          const onlineWrap = document.getElementById('ems-online-wrap');
          const saveBtn = document.getElementById('ems-save-btn');
          const uploadBtn = document.getElementById('ems-upload-btn');
          const configInputs = ['enabled', 'tag-dict', 'tag-mode', 'auto-update']
            .map((suffix) => document.getElementById('ems-' + suffix));
          document.querySelectorAll('button[data-ems-tab]').forEach((tabBtn) => {
            tabBtn.onclick = () => {
              const isUpload = tabBtn.getAttribute('data-ems-tab') === 'upload';
              document.querySelectorAll('button[data-ems-tab]').forEach((other) => {
                if (other.classList) other.classList.toggle('active', other === tabBtn);
              });
              if (panePath) panePath.style.display = isUpload ? 'none' : '';
              if (onlineWrap) onlineWrap.style.display = isUpload ? 'none' : '';
              if (paneUpload) paneUpload.style.display = isUpload ? '' : 'none';
              if (saveBtn) saveBtn.style.display = isUpload ? 'none' : '';
              if (uploadBtn) uploadBtn.style.display = isUpload ? '' : 'none';
              if (isRepoSource) configInputs.forEach((input) => { if (input) input.disabled = isUpload; });
            };
          });
          bindExtUploadPane({
            prefix: 'ems',
            uploadBtnId: 'ems-upload-btn',
            getOrderedFields: () => [
              ['sourceId', src.id],
              ['kind', 'offline_sqlite'],
              ['enabled', document.getElementById('ems-enabled')?.checked ? 'true' : 'false'],
              ['tagDictSourceId', document.getElementById('ems-tag-dict')?.value],
              ['titleMode', document.getElementById('ems-title-mode')?.value],
              ['tagDisplayMode', document.getElementById('ems-tag-mode')?.value || 'zh'],
              ['autoUpdate', document.getElementById('ems-auto-update')?.value || 'manual'],
              ['importCovers', importCoversAuto ? null : String(importCovers.checked)],
            ],
            onSuccess: () => { if (onSaved) onSaved(); },
          });
        }
        document.getElementById('ems-save-btn').onclick = async () => {
          const btn = document.getElementById('ems-save-btn');
          btn.disabled = true;
          try {
            await api(`/admin/api/metadata/sources/${encodeURIComponent(src.id)}`, {
              method: 'PUT',
              body: {
                enabled: Boolean(document.getElementById('ems-enabled').checked),
                tagDictSourceId: document.getElementById('ems-tag-dict')?.value,
                titleMode: document.getElementById('ems-title-mode')?.value,
                tagDisplayMode: document.getElementById('ems-tag-mode').value,
                autoUpdate: document.getElementById('ems-auto-update').value,
                localPath: document.getElementById('ems-local-path').value.trim(),
                downloadUrl: document.getElementById('ems-download-url').value.trim(),
                onlineApiUrl: document.getElementById('ems-online-url').value.trim(),
                onlineEnabled: Boolean(document.getElementById('ems-online-enabled').checked),
                ...(!importCoversAuto && { importCovers: Boolean(importCovers?.checked) }),
              },
            });
            toast(_t('数据源配置已更新'));
            closeModal();
            if (onSaved) onSaved();
          } catch (err) {
            btn.disabled = false;
            toast(err.message, 'error');
          }
        };
      },
    });
  }

  function extReadPhysLibDraft(pfx, key) {
    const a = document.getElementById(`extmeta-${pfx}-all-libs`);
    const cbs = Array.from(document.querySelectorAll(`input[data-extmeta-${pfx}-lib]`));
    const s = (typeof state === 'object' && state && state[key]) || {};
    return {
      allLibs: a ? Boolean(a.checked) : (s.allLibs !== undefined ? Boolean(s.allLibs) : true),
      libraryIds: cbs.length > 0 ? cbs.filter((c) => c.checked).map((c) => c.value) : (Array.isArray(s.libraryIds) ? s.libraryIds : []),
    };
  }

  function extRenderPhysLibChecks(pfx, pLibs, d) {
    const _t = (k, v = undefined) => (typeof MA === 'object' && MA && MA.i18n && typeof MA.i18n.t === 'function' ? MA.i18n.t(k, v) : (v ? String(k).replace(/\{([a-zA-Z0-9_]+)\}/g, (m, n) => (v[n] == null ? m : String(v[n]))) : String(k)));
    return `<div class="extmeta-export-checks"><label class="check-row"><input type="checkbox" id="extmeta-${pfx}-all-libs" ${d.allLibs ? 'checked' : ''}><span><strong>${esc(_t('全部物理书库'))}</strong></span></label>${pLibs.map((l) => `<label class="check-row"><input type="checkbox" data-extmeta-${pfx}-lib="${esc(l.id)}" value="${esc(l.id)}" ${!d.allLibs && d.libraryIds.includes(l.id) ? 'checked' : ''}><span>${esc(l.name)}${l.enabled === false ? ` <span class="badge badge-warn">${esc(_t('已隐藏'))}</span>` : ''}</span></label>`).join('')}</div>`;
  }

  function extBindPhysLibChecks(body, pfx, key, extraFn) {
    const allEl = document.getElementById(`extmeta-${pfx}-all-libs`);
    const cbs = Array.from(body.querySelectorAll(`input[data-extmeta-${pfx}-lib]`));
    const read = () => {
      const allLibs = allEl ? Boolean(allEl.checked) : true;
      const d = Object.assign({ allLibs, libraryIds: allLibs ? [] : cbs.filter((c) => c.checked).map((c) => c.value) }, extraFn ? extraFn() : {});
      if (typeof state === 'object' && state) state[key] = d;
      return d;
    };
    if (allEl) allEl.onchange = () => { if (allEl.checked) cbs.forEach((c) => { c.checked = false; }); read(); };
    cbs.forEach((cb) => { cb.onchange = () => { if (cb.checked && allEl) allEl.checked = false; if (!cbs.some((c) => c.checked) && allEl) allEl.checked = true; read(); }; });
    return read;
  }

  function extTryAndroidPost(url, payload, fallback) {
    const ad = typeof MA === 'object' && MA && MA.androidDownload;
    if (!ad || typeof ad.downloadPost !== 'function') return false;
    const uid = (typeof currentUserId === 'function' ? currentUserId() : '') || (typeof state === 'object' && state && state.auth && state.auth.userId) || '';
    return ad.downloadPost(url, payload, fallback, uid);
  }
  const extExportQualityHTML = (draft, saved) => (typeof renderLibraryExportCoverQualityHTML === 'function'
    ? renderLibraryExportCoverQualityHTML({ coverMode: draft.coverMode, coverQuality: saved && saved.coverQuality })
    : '');
  const extReadExportQuality = (cEl, qEl) => (!qEl ? '' : (typeof syncLibraryExportCoverQuality === 'function' ? syncLibraryExportCoverQuality(cEl, qEl) : qEl.value));
  const extWithExportQuality = (base, q, onlyOrig) => (q && (!onlyOrig || q === 'original') ? Object.assign({}, base, { coverQuality: q }) : base);

  async function extFetchPostBlob(url, payload, failMsg) {
    if (typeof fetchAuthenticatedBlob === 'function') return fetchAuthenticatedBlob(url, { method: 'POST', body: payload });
    const uid = (typeof currentUserId === 'function' ? currentUserId() : '') || (typeof state === 'object' && state && state.auth && state.auth.userId) || '';
    const headers = { 'Content-Type': 'application/json', 'X-FK115-UI': '1', ...(uid ? { 'X-FK115-User-Id': uid } : {}) };
    const resp = await fetch(url, { method: 'POST', credentials: 'same-origin', headers, body: JSON.stringify(payload) });
    if (!resp.ok) { let msg = failMsg(resp.status); try { const j = await resp.json(); if (j && j.message) msg = j.message; } catch (_) {} throw new Error(msg); }
    return { blob: await resp.blob(), resp };
  }

  async function extPostBlobDownload(url, payload, fallback, okMsg, setBusy) {
    const _t = (k, v = undefined) => (typeof MA === 'object' && MA && MA.i18n && typeof MA.i18n.t === 'function' ? MA.i18n.t(k, v) : (v ? String(k).replace(/\{([a-zA-Z0-9_]+)\}/g, (m, n) => (v[n] == null ? m : String(v[n]))) : String(k)));
    if (setBusy) setBusy(true);
    try {
      if (extTryAndroidPost(url, payload, fallback)) { toast(okMsg); return; }
      const { blob, resp } = await extFetchPostBlob(url, payload, (status) => _t('导出失败 ({status})', { status }));
      const cd = resp.headers && typeof resp.headers.get === 'function' ? (resp.headers.get('Content-Disposition') || '') : '';
      const m = cd.match(/filename="([^"]+)"/i);
      if (!(await extTriggerBlobDownload(m ? m[1] : fallback, blob, 'application/octet-stream'))) throw new Error(_t('当前环境不支持浏览器 Blob 下载'));
      toast(okMsg);
    } catch (err) {
      if ((typeof isAbortError === 'function' && isAbortError(err)) || (err && err.name === 'AbortError') || (err && err.recovered)) return;
      toast((err && err.message) || _t('导出失败'), 'error');
    } finally { if (setBusy) setBusy(false); }
  }

  function renderLibrarySourceExportCardHTML(libs) {
    const _t = (k, v = undefined) => (typeof MA === 'object' && MA && MA.i18n && typeof MA.i18n.t === 'function' ? MA.i18n.t(k, v) : (v ? String(k).replace(/\{([a-zA-Z0-9_]+)\}/g, (m, n) => (v[n] == null ? m : String(v[n]))) : String(k)));
    const pLibs = (Array.isArray(libs) ? libs : []).filter((l) => Boolean(l && (typeof isPhysicalArchiveProvider === 'function' ? isPhysicalArchiveProvider(l.providerType) : (l.providerType !== 'union' && l.providerType !== 'remote_ma' && l.providerType !== 'suwayomi'))));
    const prevCover = document.getElementById('extmeta-libexp-cover-mode'), prevProg = document.getElementById('extmeta-libexp-progress'), prevPin = document.getElementById('extmeta-libexp-pin'), prevName = document.getElementById('extmeta-libexp-name');
    const saved = (typeof state === 'object' && state && state.extMetaLibExportDraft) || {}, libD = extReadPhysLibDraft('libexp', 'extMetaLibExportDraft');
    const draft = {
      coverMode: prevCover ? prevCover.value : (saved.coverMode || 'all_covers'),
      includeReadingProgress: prevProg ? Boolean(prevProg.checked) : Boolean(saved.includeReadingProgress),
      pinToTop: prevPin ? Boolean(prevPin.checked) : (saved.pinToTop !== undefined ? Boolean(saved.pinToTop) : true),
      sourceName: prevName ? prevName.value : (typeof saved.sourceName === 'string' ? saved.sourceName : ''),
    };
    const dis = pLibs.length === 0 ? 'disabled' : '';
    return `<div class="card" id="extmeta-lib-export-card">
      <div class="section-head" style="margin-bottom:8px"><h3>${esc(_t('书库刮削成果导出 / 转为离线源'))}</h3><span class="badge">${esc(_t('mangaalpha_meta_v2 · 零拆包'))}</span></div>
      <p style="font-size:12.5px;color:var(--text-secondary);margin:0 0 12px">${_t('将物理书库的刮削结果与磁盘已缓存封面打包为独立 {ext} 离线源（自动排除虚拟联合库与空白未刮削作品，全程零拆包、零外网请求；对外分享不勾选阅读进度时零隐私信息）。', { ext: '<code>.sqlite</code>' })}</p>
      <div class="field"><label>${esc(_t('导出物理书库范围'))}</label>${extRenderPhysLibChecks('libexp', pLibs, libD)}</div>
      <div class="grid-2" style="gap:10px;margin-bottom:10px">
        <div class="field" style="margin:0"><label for="extmeta-libexp-cover-mode">${esc(_t('封面打包策略（仅读磁盘缓存）'))}</label>
          <select id="extmeta-libexp-cover-mode">
            <option value="all_covers" ${draft.coverMode === 'all_covers' ? 'selected' : ''}>${esc(_t('全部已缓存封面（系列+单卷）'))}</option>
            <option value="series_only" ${draft.coverMode === 'series_only' ? 'selected' : ''}>${esc(_t('仅系列封面'))}</option>
            <option value="none" ${draft.coverMode === 'none' ? 'selected' : ''}>${esc(_t('不含封面'))}</option>
          </select>
        </div>
        ${extExportQualityHTML(draft, saved)}
        <div class="field" style="margin:0"><label for="extmeta-libexp-name">${esc(_t('离线源名称（可选）'))}</label><input type="text" id="extmeta-libexp-name" value="${esc(draft.sourceName)}" placeholder="${esc(_t('留空自动按日期命名'))}"></div>
      </div>
      <div class="field" style="margin-bottom:6px"><label class="check-row"><input type="checkbox" id="extmeta-libexp-progress" ${draft.includeReadingProgress ? 'checked' : ''}><span>${esc(_t('包含阅读进度记忆（自用迁移勾选；对外分享请保持不勾选）'))}</span></label></div>
      <div class="field" style="margin-bottom:12px"><label class="check-row"><input type="checkbox" id="extmeta-libexp-pin" ${draft.pinToTop ? 'checked' : ''}><span>${esc(_t('转为本机源后自动置顶为刮削顺延链第 1 优先级'))}</span></label></div>
      <div style="display:flex;flex-wrap:wrap;gap:8px;align-items:center">
        <button type="button" class="btn btn-primary" id="extmeta-libexp-convert-btn" ${dis}>${esc(_t('一键转为本机刮削源'))}</button>
        <button type="button" class="btn" id="extmeta-libexp-download-btn" ${dis}>${esc(_t('导出下载 .sqlite 文件'))}</button>
      </div>
    </div>`;
  }

  function openExtMetaAddSourceModal(tagDictSources, onSaved) {
    const _t = (k, v = undefined) => (typeof MA === 'object' && MA && MA.i18n && typeof MA.i18n.t === 'function' ? MA.i18n.t(k, v) : (v ? String(k).replace(/\{([a-zA-Z0-9_]+)\}/g, (m, n) => (v[n] == null ? m : String(v[n]))) : String(k)));
    const dicts = (tagDictSources || []).slice();
    openModal({
      title: _t('手动添加自定义数据源'),
      maxWidth: '580px',
      bodyHTML: `
        <div class="segmented extmeta-modal-tabs" role="tablist">
          <button type="button" data-emas-tab="path" class="active">${esc(_t('本机路径 / 远程 URL'))}</button>
          <button type="button" data-emas-tab="upload">${esc(_t('Web 流式上传'))}</button>
        </div>
        <div class="grid-2">
          <div class="field">
            <label for="emas-name">${esc(_t('数据源名称'))}</label>
            <input type="text" id="emas-name" placeholder="${esc(_t('例如：本地社区离线图库'))}">
          </div>
          <div class="field" id="emas-kind-field">
            <label for="emas-kind">${esc(_t('数据源类型 (kind)'))}</label>
            <select id="emas-kind">
              <option value="offline_sqlite">${esc(_t('离线图库 (offline_sqlite)'))}</option>
              <option value="tag_dictionary">${esc(_t('标签词典 (tag_dictionary)'))}</option>
              <option value="mapping_pack">${esc(_t('映射包 (mapping_pack)'))}</option>
              <option value="bangumi_archive">${esc(_t('Bangumi 源 (bangumi_archive)'))}</option>
            </select>
          </div>
        </div>
        <div class="grid-2">
          <div class="field" id="emas-schema-field">
            <label for="emas-schema" id="emas-schema-label">${esc(_t('数据结构规范 (schemaType)'))}</label>
            <select id="emas-schema">
              <option value="">${esc(_t('自动探测（推荐）'))}</option>
              <option value="komga_sqlite_v1">${esc(_t('komga_sqlite_v1（Komga database.sqlite）'))}</option>
              <option value="mangaalpha_meta_v2">${esc(_t('mangaalpha_meta_v2（开放规范 v2）'))}</option>
              <option value="mangaalpha_meta_v1">${esc(_t('mangaalpha_meta_v1（单表标准）'))}</option>
              <option value="gallery_v1">${esc(_t('gallery_v1（四表图库兼容）'))}</option>
              <option value="tag_translation_text_v1">${esc(_t('tag_translation_text_v1（标签词典）'))}</option>
              <option value="mangaalpha_mapping_v1">${esc(_t('mangaalpha_mapping_v1（NDJSON 映射包）'))}</option>
            </select>
          </div>
          <div class="field">
            <label for="emas-auto-update">${esc(_t('自动更新频率'))}</label>
            <select id="emas-auto-update">
              <option value="manual" selected>${esc(_t('手动更新 (manual)'))}</option>
              <option value="weekly">${esc(_t('每周自动更新 (weekly)'))}</option>
              <option value="monthly">${esc(_t('每月自动更新 (monthly)'))}</option>
            </select>
          </div>
        </div>
        <div id="emas-pane-path">
          <div class="field">
            <label for="emas-download-url">${esc(_t('离线包下载链接（可选）'))}</label>
            <input type="url" id="emas-download-url" placeholder="https://... (.sqlite / .zst / .gz / .zip / .ndjson.gz)">
          </div>
          <div class="field">
            <label for="emas-local-path">${esc(_t('服务器本地文件路径（可选）'))}</label>
            <input type="text" id="emas-local-path" placeholder="/data/metadata/my-meta.sqlite">
            <div class="field-hint extmeta-local-wal-hint">${esc(_t(EXT_LOCAL_WAL_HINT))}</div>
          </div>
          ${extOnlineApiDetailsHTML({
            detailsId: 'emas-online-details',
            inputId: 'emas-online-url',
            marginBottom: '14px',
          })}
        </div>
        <div id="emas-pane-upload" style="display:none;margin-bottom:14px">
          ${extUploadPaneHTML('emas')}
        </div>
        <div class="grid-2">
          ${extGalleryTitleField('emas')}
          <div class="field" id="emas-tag-dict-field">
            <label for="emas-tag-dict">${esc(_t('关联标签词典'))}</label>
            <select id="emas-tag-dict">
              <option value="">${esc(_t('不使用翻译词典'))}</option>
              ${dicts.map((d) => `<option value="${esc(d.id)}">${esc(d.name)}</option>`).join('')}
            </select>
          </div>
          <div class="field">
            <label for="emas-tag-mode">${esc(_t('标签翻译模式'))}</label>
            <select id="emas-tag-mode">
              <option value="zh" selected>${esc(_t('中文标签（默认）'))}</option>
              <option value="bilingual">${esc(_t('中英双语标签'))}</option>
              <option value="raw">${esc(_t('英文原始标签（不翻译）'))}</option>
            </select>
          </div>
        </div>
        <div class="field-hint" id="emas-gallery-dict-hint">${esc(_t('图库自动关联中文标签词典。导入后可在源配置中更新或上传词典。'))}</div>
        <div class="field" id="emas-import-covers-wrap">
          <label class="check-row">
            <input type="checkbox" id="emas-import-covers">
            <span>${esc(_t('匹配时同时导入内嵌封面到本地'))}</span>
          </label>
          <div class="field-hint">${esc(_t('自动探测时，Komga 数据库默认导入封面。已导入的封面会保留在本地缓存。'))}</div>
        </div>
        <div class="field" style="margin-bottom:0">
          <label class="check-row">
            <input type="checkbox" id="emas-enabled" checked>
            <span>${esc(_t('创建后立即启用'))}</span>
          </label>
        </div>
      `,
      footHTML: `
        <button type="button" class="btn btn-primary" id="emas-create-btn">${esc(_t('添加数据源'))}</button>
        <button type="button" class="btn btn-primary" id="emas-upload-btn" style="display:none">${esc(_t('开始流式上传并导入'))}</button>
      `,
      onMount: () => {
        const panePath = document.getElementById('emas-pane-path');
        const paneUpload = document.getElementById('emas-pane-upload');
        const createBtn = document.getElementById('emas-create-btn');
        const uploadBtn = document.getElementById('emas-upload-btn');
        const kindSel = document.getElementById('emas-kind');
        const schemaSel = document.getElementById('emas-schema');
        const schemaLabel = document.getElementById('emas-schema-label');
        const nameInput = document.getElementById('emas-name');
        const importCoversWrap = document.getElementById('emas-import-covers-wrap');
        const importCovers = document.getElementById('emas-import-covers');
        let activeTab = 'path';
        let prevKind = kindSel ? kindSel.value : 'offline_sqlite';
        let coversManuallySet = false;
        const syncImportCovers = () => {
          const isOfflineSQLite = kindSel.value === 'offline_sqlite';
          const maybeGallery = isOfflineSQLite && (activeTab === 'upload' || !schemaSel.value || schemaSel.value === 'gallery_v1');
          document.getElementById('emas-title-mode-field').hidden = !maybeGallery;
          document.getElementById('emas-tag-dict-field').hidden = maybeGallery;
          document.getElementById('emas-gallery-dict-hint').hidden = !maybeGallery;
          importCoversWrap.style.display = isOfflineSQLite ? '' : 'none';
          if (!coversManuallySet) {
            importCovers.indeterminate = isOfflineSQLite && (schemaSel.value === '' || schemaSel.value === 'auto');
            importCovers.checked = importCovers.indeterminate || (isOfflineSQLite && schemaSel.value === 'komga_sqlite_v1');
          }
        };
        importCovers.onchange = () => { coversManuallySet = true; };
        kindSel.onchange = syncImportCovers;
        schemaSel.onchange = syncImportCovers;
        syncImportCovers();

        document.querySelectorAll('button[data-emas-tab]').forEach((tabBtn) => {
          tabBtn.onclick = () => {
            const nextTab = tabBtn.getAttribute('data-emas-tab') === 'upload' ? 'upload' : 'path';
            const prevTab = activeTab;
            activeTab = nextTab;
            const isUpload = nextTab === 'upload';
            document.querySelectorAll('button[data-emas-tab]').forEach((other) => {
              if (other.classList) other.classList.toggle('active', other === tabBtn);
            });
            if (panePath) panePath.style.display = isUpload ? 'none' : '';
            if (paneUpload) paneUpload.style.display = isUpload ? '' : 'none';
            if (createBtn) createBtn.style.display = isUpload ? 'none' : '';
            if (uploadBtn) uploadBtn.style.display = isUpload ? '' : 'none';
            if (kindSel) {
              if (isUpload) {
                if (prevTab !== 'upload') {
                  prevKind = kindSel.value || 'offline_sqlite';
                }
                kindSel.value = 'offline_sqlite';
                kindSel.disabled = true;
              } else {
                kindSel.disabled = false;
                if (prevTab === 'upload') {
                  kindSel.value = prevKind;
                }
              }
            }
            schemaLabel.textContent = isUpload ? _t('参考格式（用于封面导入默认值）') : _t('数据结构规范 (schemaType)');
            if (nameInput) {
              nameInput.placeholder = isUpload ? _t('可选，留空则自动使用上传文件名') : _t('例如：本地社区离线图库');
            }
            syncImportCovers();
          };
        });

        bindExtUploadPane({
          prefix: 'emas',
          uploadBtnId: 'emas-upload-btn',
          getOrderedFields: () => [
            ['name', (document.getElementById('emas-name')?.value || '').trim()],
            ['kind', 'offline_sqlite'],
            ['enabled', document.getElementById('emas-enabled')?.checked ? 'true' : 'false'],
            ['titleMode', document.getElementById('emas-title-mode').value],
            ['tagDisplayMode', document.getElementById('emas-tag-mode')?.value || 'zh'],
            ['autoUpdate', document.getElementById('emas-auto-update')?.value || 'manual'],
            ['importCovers', coversManuallySet ? String(importCovers.checked) : null],
          ],
          onSuccess: () => { if (onSaved) onSaved(); },
        });

        document.getElementById('emas-create-btn').onclick = async () => {
          const name = document.getElementById('emas-name').value.trim();
          if (!name) {
            toast(_t('请输入数据源名称'), 'error');
            return;
          }
          const btn = document.getElementById('emas-create-btn');
          btn.disabled = true;
          const kind = document.getElementById('emas-kind').value;
          try {
            await api('/admin/api/metadata/sources', {
              method: 'POST',
              body: {
                name,
                kind,
                schemaType: document.getElementById('emas-schema').value,
                downloadUrl: document.getElementById('emas-download-url').value.trim(),
                localPath: document.getElementById('emas-local-path').value.trim(),
                onlineApiUrl: document.getElementById('emas-online-url').value.trim(),
                tagDictSourceId: document.getElementById('emas-tag-dict-field').hidden ? undefined : document.getElementById('emas-tag-dict').value,
                titleMode: document.getElementById('emas-title-mode-field').hidden ? undefined : document.getElementById('emas-title-mode').value,
                tagDisplayMode: document.getElementById('emas-tag-mode').value,
                autoUpdate: document.getElementById('emas-auto-update').value,
                enabled: Boolean(document.getElementById('emas-enabled').checked),
                ...(kind === 'offline_sqlite' && coversManuallySet ? { importCovers: importCovers.checked } : {}),
              },
            });
            toast(_t('自定义数据源已添加'));
            closeModal();
            if (onSaved) onSaved();
          } catch (err) {
            btn.disabled = false;
            toast(err.message, 'error');
          }
        };
      },
    });
  }

  function openLibraryChainModal(lib, chainCandidates, currentChainIDs, onSaved) {
    const _t = (k, v = undefined) => (typeof MA === 'object' && MA && MA.i18n && typeof MA.i18n.t === 'function' ? MA.i18n.t(k, v) : (v ? String(k).replace(/\{([a-zA-Z0-9_]+)\}/g, (m, n) => (v[n] == null ? m : String(v[n]))) : String(k)));
    const candidateMap = new Map((chainCandidates || []).map((s) => [s.id, s]));
    let selected = extNormalizeChain(currentChainIDs);
    const itemsList = (chainCandidates || []).slice();
    selected.forEach((id) => {
      if (!candidateMap.has(id)) {
        const placeholder = { id, name: id === 'bangumi' ? _t('内置 Bangumi 源') : id, kind: id === 'bangumi' ? 'bangumi_archive' : 'offline_sqlite', ready: true, enabled: true };
        candidateMap.set(id, placeholder);
        itemsList.push(placeholder);
      }
    });

    openModal({
      title: _t('调整书库多源顺延链 · {name}', { name: lib.name }),
      maxWidth: '580px',
      bodyHTML: `
        <p style="margin:0 0 10px;font-size:12.5px;color:var(--text-secondary);line-height:1.6">
          ${_t('勾选参与该书库刮削的离线元数据/Bangumi 源，并通过上下按钮调整优先级（{order}）。', { order: '<strong>#1 → #2 → ...</strong>' })}
          <br>${esc(_t('离线源全部未命中时自动由已启用的社区映射包兜底；若全部取消勾选则恢复默认使用内置 Bangumi 源。'))}
        </p>
        ${itemsList.length === 0
          ? `<div class="empty-box">${esc(_t('暂无可用的离线源或 Bangumi 源，请先在上方市场订阅或手动添加。'))}</div>`
          : `<div id="mchain-picker" class="union-layer-list"></div>`}
      `,
      footHTML: `<button type="button" class="btn btn-primary" id="mchain-save">${esc(_t('保存顺延链'))}</button>`,
      onMount: () => {
        const picker = document.getElementById('mchain-picker');
        const paint = () => {
          if (!picker) return;
          const ordered = [
            ...selected.filter((id) => candidateMap.has(id)).map((id) => ({ src: candidateMap.get(id), checked: true })),
            ...itemsList.filter((s) => !selected.includes(s.id)).map((s) => ({ src: s, checked: false })),
          ];
          picker.innerHTML = ordered.map(({ src, checked }) => {
            const idx = selected.indexOf(src.id);
            const km = extSourceKindMeta(src.kind);
            return `
              <div class="union-layer-item">
                <label class="check-row" style="margin:0;flex:1;min-width:0;flex-wrap:wrap">
                  <input type="checkbox" data-mchain-id="${esc(src.id)}" ${checked ? 'checked' : ''}>
                  <span style="min-width:0;overflow-wrap:anywhere">${checked ? `<strong>#${idx + 1}</strong> ` : ''}${esc(src.name)}</span>
                  <span class="badge ${km.cls}">${esc(km.label)}</span>
                  ${src.ready === false ? `<span class="badge badge-warn">${esc(_t('未就绪'))}</span>` : ''}
                  ${src.enabled === false ? `<span class="badge badge-warn">${esc(_t('已停用（不生效）'))}</span>` : ''}
                </label>
                ${checked ? `
                  <div style="display:flex;gap:4px">
                    <button type="button" class="btn btn-sm" data-mchain-move="${esc(src.id)}" data-dir="-1" ${idx === 0 ? 'disabled' : ''}>↑</button>
                    <button type="button" class="btn btn-sm" data-mchain-move="${esc(src.id)}" data-dir="1" ${idx === selected.length - 1 ? 'disabled' : ''}>↓</button>
                  </div>` : ''}
              </div>`;
          }).join('');

          picker.querySelectorAll('input[data-mchain-id]').forEach((cb) => {
            cb.onchange = () => {
              const id = cb.getAttribute('data-mchain-id');
              if (cb.checked) {
                if (!selected.includes(id)) selected.push(id);
              } else {
                selected = selected.filter((x) => x !== id);
              }
              paint();
            };
          });
          picker.querySelectorAll('button[data-mchain-move]').forEach((btn) => {
            btn.onclick = () => {
              const id = btn.getAttribute('data-mchain-move');
              const dir = Number(btn.getAttribute('data-dir'));
              const idx = selected.indexOf(id);
              const swap = idx + dir;
              if (idx < 0 || swap < 0 || swap >= selected.length) return;
              [selected[idx], selected[swap]] = [selected[swap], selected[idx]];
              paint();
            };
          });
        };
        paint();

        document.getElementById('mchain-save').onclick = async () => {
          const btn = document.getElementById('mchain-save');
          btn.disabled = true;
          try {
            const res = await api(`/admin/api/libraries/${encodeURIComponent(lib.id)}/metadata-sources`, {
              method: 'PUT',
              body: { sourceIds: selected.slice() },
            });
            const needsRematch = Boolean(res && res.chainState && res.chainState.needsRematch);
            toast(needsRematch
              ? _t('顺延链已保存，请通过「单独操作 ▾ → 全量重匹配」应用新优先级')
              : _t('顺延链已保存'));
            closeModal();
            if (onSaved) onSaved();
          } catch (err) {
            btn.disabled = false;
            toast(err.message, 'error');
          }
        };
      },
    });
  }

  function openMappingExportPreviewModal(exportPayload, previewRes, repoPRUrl) {
    const _t = (k, v = undefined) => (typeof MA === 'object' && MA && MA.i18n && typeof MA.i18n.t === 'function' ? MA.i18n.t(k, v) : (v ? String(k).replace(/\{([a-zA-Z0-9_]+)\}/g, (m, n) => (v[n] == null ? m : String(v[n]))) : String(k)));
    const res = previewRes || {};
    const count = Number(res.count || 0);
    const excludedNsfw = Number(res.excludedNsfw || 0);
    const skippedPrivacy = Number(res.skippedPrivacy || 0);
    const ndjsonText = typeof res.ndjson === 'string' ? res.ndjson : '';
    let sampleRows = Array.isArray(res.sample) ? res.sample.slice(0, 30) : [];
    if (sampleRows.length === 0 && ndjsonText) {
      sampleRows = ndjsonText.split('\n').map((l) => l.trim()).filter(Boolean).slice(0, 30);
    }
    const parsedSample = sampleRows.map((item) => {
      if (item && typeof item === 'object') return item;
      try { return JSON.parse(String(item)); } catch (_) { return { key: String(item) }; }
    });
    const rawPreviewLines = ndjsonText
      ? ndjsonText.split('\n').filter((l) => l.trim()).slice(0, 30).join('\n')
      : parsedSample.map((r) => JSON.stringify(r)).join('\n');

    openModal({
      title: _t('脱敏映射包导出预览（mangaalpha_mapping_v1）'),
      maxWidth: '820px',
      bodyHTML: `
        <div class="extmeta-export-preview-meta">
          <span class="badge badge-success">${esc(_t('可导出脱敏条数：{count}', { count: count.toLocaleString() }))}</span>
          <span class="badge">${esc(_t('已排除 NSFW：{count}', { count: excludedNsfw.toLocaleString() }))}</span>
          <span class="badge ${skippedPrivacy > 0 ? 'badge-warn' : ''}">${esc(_t('隐私规则拦截：{count}', { count: skippedPrivacy.toLocaleString() }))}</span>
        </div>
        <p style="margin:0 0 12px;font-size:12.5px;color:var(--text-secondary);line-height:1.6">
          ${esc(_t('导出引擎已自动剔除本地磁盘路径、私有 IP、凭据与 URL；请抽检下方前 {count} 条样本，确认不包含私人目录名或敏感信息后再下载提交 PR。', { count: parsedSample.length }))}
        </p>
        ${parsedSample.length === 0
          ? `<div class="empty-box">${esc(_t('暂无符合筛选条件的可导出脱敏映射记录。'))}</div>`
          : `
            <div class="table-wrap" style="margin-bottom:12px">
              <table class="data-table">
                <thead><tr><th>${esc(_t('主键 (key)'))}</th><th>${esc(_t('原始键 (rawKey)'))}</th><th>${esc(_t('作者'))}</th><th>${esc(_t('目标源'))}</th><th>${esc(_t('目标 ID'))}</th><th>${esc(_t('来源'))}</th><th>${esc(_t('分级'))}</th></tr></thead>
                <tbody>
                  ${parsedSample.map((r) => `
                    <tr>
                      <td class="cell-wrap">${esc(r.key || '')}</td>
                      <td class="cell-wrap">${esc(r.rawKey || '—')}</td>
                      <td>${esc(r.author || '—')}</td>
                      <td><span class="badge">${esc(r.targetSource || '')}</span></td>
                      <td><code>${esc(r.targetId || '')}</code></td>
                      <td><span class="badge">${esc(r.origin || '—')}</span></td>
                      <td>${r.isNsfw ? `<span class="badge badge-danger">NSFW</span>` : `<span class="badge">${esc(_t('常规'))}</span>`}</td>
                    </tr>`).join('')}
                </tbody>
              </table>
            </div>
            <details>
              <summary style="cursor:pointer;font-size:12.5px;color:var(--text-secondary);margin-bottom:6px">${esc(_t('查看原始 NDJSON 文本（前 30 行）'))}</summary>
              <pre class="extmeta-ndjson-preview">${esc(rawPreviewLines)}</pre>
            </details>
          `}
        <div style="margin-top:12px;font-size:12px;color:var(--text-muted)">
          ${_t('共享方式：下载 {ext} 后，前往社区元数据仓库提交 Pull Request（详见 {doc}）。', { ext: '<code>.ndjson</code>', doc: '<code>docs/METADATA_SOURCES.md</code>' })}
        </div>
      `,
      footHTML: `
        <a href="${esc(extSafeHttpURL(repoPRUrl) || 'https://github.com/BlackMuseCode/mangaalpha-metadata-repo')}" target="_blank" rel="noopener noreferrer" class="btn">${esc(_t('前往社区仓库提 PR ↗'))}</a>
        <button type="button" class="btn btn-primary" id="extmeta-export-download-btn" ${count <= 0 && !ndjsonText ? 'disabled' : ''}>${esc(_t('下载 .ndjson'))}</button>
      `,
      onMount: () => {
        const dlBtn = document.getElementById('extmeta-export-download-btn');
        if (!dlBtn) return;
        dlBtn.onclick = async () => {
          dlBtn.disabled = true;
          try {
            if (ndjsonText) {
              if (!(await extTriggerBlobDownload('mangaalpha-mappings.ndjson', ndjsonText, 'application/x-ndjson;charset=utf-8'))) {
                throw new Error(_t('当前环境不支持浏览器 Blob 下载'));
              }
              toast(_t('已导出 {count} 条脱敏映射 (.ndjson)', { count }));
              return;
            }
            const bodyObj = Object.assign({}, exportPayload, { preview: false });
            if (extTryAndroidPost('/admin/api/metadata/mappings/export', bodyObj, 'mangaalpha-mappings.ndjson')) {
              toast(_t('脱敏映射包已开始下载')); return;
            }
            const { blob } = await extFetchPostBlob('/admin/api/metadata/mappings/export', bodyObj, (status) => _t('导出下载失败 ({status})', { status }));
            if (!(await extTriggerBlobDownload('mangaalpha-mappings.ndjson', blob, 'application/x-ndjson;charset=utf-8'))) {
              throw new Error(_t('当前环境不支持浏览器 Blob 下载'));
            }
            toast(_t('脱敏映射包已开始下载'));
          } catch (err) {
            if (!((typeof isAbortError === 'function' && isAbortError(err)) || (err && err.name === 'AbortError') || (err && err.recovered))) {
              toast(err.message, 'error');
            }
          } finally {
            if (dlBtn.isConnected) dlBtn.disabled = false;
          }
        };
      },
    });
  }

  function bindLibrarySourceExportCard(body, onConverted) {
    const _t = (k, v = undefined) => (typeof MA === 'object' && MA && MA.i18n && typeof MA.i18n.t === 'function' ? MA.i18n.t(k, v) : (v ? String(k).replace(/\{([a-zA-Z0-9_]+)\}/g, (m, n) => (v[n] == null ? m : String(v[n]))) : String(k)));
    const coverEl = document.getElementById('extmeta-libexp-cover-mode'), qualityEl = document.getElementById('ext-lib-export-cover-quality');
    const progEl = document.getElementById('extmeta-libexp-progress'), pinEl = document.getElementById('extmeta-libexp-pin'), nameEl = document.getElementById('extmeta-libexp-name');
    const convertBtn = document.getElementById('extmeta-libexp-convert-btn'), downloadBtn = document.getElementById('extmeta-libexp-download-btn');
    if (!convertBtn && !downloadBtn) return;
    const readDraft = extBindPhysLibChecks(body, 'libexp', 'extMetaLibExportDraft', () => ({
      coverMode: coverEl ? coverEl.value : 'all_covers',
      coverQuality: extReadExportQuality(coverEl, qualityEl),
      includeReadingProgress: progEl ? Boolean(progEl.checked) : false,
      pinToTop: pinEl ? Boolean(pinEl.checked) : true,
      sourceName: nameEl ? nameEl.value.trim() : '',
    }));
    extReadExportQuality(coverEl, qualityEl);
    const setBusy = (busy) => { if (convertBtn && convertBtn.isConnected) convertBtn.disabled = busy; if (downloadBtn && downloadBtn.isConnected) downloadBtn.disabled = busy; };
    [coverEl, qualityEl, progEl, pinEl, nameEl].forEach((el) => { if (el) el.onchange = readDraft; });
    if (nameEl) nameEl.oninput = readDraft;
    if (convertBtn) convertBtn.onclick = async () => {
      const d = readDraft();
      setBusy(true);
      try {
        const res = await api('/admin/api/metadata/convert-library-source', { method: 'POST', body: extWithExportQuality({ libraryIds: d.libraryIds, coverMode: d.coverMode, includeReadingProgress: d.includeReadingProgress, pinToTop: d.pinToTop, sourceName: d.sourceName }, d.coverQuality, true) });
        const progPart = Number(res.progressCount || 0) > 0 ? _t(' · {count} 条阅读进度', { count: Number(res.progressCount).toLocaleString() }) : '';
        const pinPart = res.pinnedToTop ? _t('（已置顶第 1 优先级）') : '';
        toast(_t('已转为离线源「{name}」：{series} 部作品 · {covers} 张封面{progress}{pinned}', {
          name: res.sourceName || d.sourceName || _t('书库离线源'),
          series: Number(res.seriesCount || 0).toLocaleString(),
          covers: Number(res.coverCount || 0).toLocaleString(),
          progress: progPart, pinned: pinPart,
        }));
        if (onConverted) onConverted();
      } catch (err) { toast(err.message, 'error'); } finally { setBusy(false); }
    };
    if (downloadBtn) downloadBtn.onclick = () => {
      const d = readDraft();
      return extPostBlobDownload('/admin/api/metadata/export-library-source', extWithExportQuality({ libraryIds: d.libraryIds, coverMode: d.coverMode, includeReadingProgress: d.includeReadingProgress, sourceName: d.sourceName }, d.coverQuality, false), 'mangaalpha-library-meta.sqlite', _t('离线元数据 .sqlite 文件已开始下载'), setBusy);
    };
  }

  async function renderAdminBangumi(body) {
    const seq = (typeof state === 'object' && state ? (state.routeSeq || 0) : 0);
    const reqSeq = (state.adminBangumiReqSeq = (state.adminBangumiReqSeq || 0) + 1);
    const uid = state.auth?.userId || '';
    const [st, libs, tracker, extOverview] = await Promise.all([
      api('/admin/api/bangumi/status'),
      api('/admin/api/libraries'),
      api('/admin/api/bangumi/tracker?limit=0').catch(() => ({})),
      api('/admin/api/metadata/overview').catch(() => ({})),
    ]);
    const curSeq = (typeof state === 'object' && state ? (state.routeSeq || 0) : 0);
    if (curSeq !== seq || reqSeq !== state.adminBangumiReqSeq || body?.isConnected === false || (state.auth?.userId || '') !== uid) return;
    paintAdminBangumi(body, st, libs || [], tracker || {}, extOverview || {}, seq);
  }

  function paintAdminBangumi(body, st, libs = [], tracker = {}, extOverview = {}, pollSeq = ((typeof state === 'object' && state ? (state.routeSeq || 0) : 0))) {
    const _t = (k, v = undefined) => (typeof MA === 'object' && MA && MA.i18n && typeof MA.i18n.t === 'function' ? MA.i18n.t(k, v) : (v ? String(k).replace(/\{([a-zA-Z0-9_]+)\}/g, (m, n) => (v[n] == null ? m : String(v[n]))) : String(k)));
    const refreshBangumi = () => (typeof runAdminSubRender === 'function'
      ? runAdminSubRender('bangumi', body, () => renderAdminBangumi(body))
      : renderAdminBangumi(body).catch((err) => {
        if (err && err.name !== 'AbortError' && !err.recovered) toast(err.message || _t('刷新失败'), 'error');
      }));
    const arch = st.archive || {};
    const archSrc = st.archiveSource || { source: 'zh_cn', customUrl: '', metaUrl: '' };
    const defaultDowForSrc = archSrc.source === 'official' ? 3 : 4;
    const sched = st.archiveSchedule || { enabled: false, frequency: 'weekly', dayOfWeek: defaultDowForSrc, dayOfMonth: 1, timeOfDay: '06:00' };
    const tr = tracker || {};
    const ov = extOverview || {};
    const recommendedRepoUrl = ov.recommendedRepoUrl || DEFAULT_RECOMMENDED_META_REPO_URL;
    const repos = Array.isArray(ov.repos) ? ov.repos : [];
    const extSources = Array.isArray(ov.sources) ? ov.sources : [];
    const ovArch = (ov.archive && typeof ov.archive === 'object') ? ov.archive : {};
    const archReady = Boolean(arch.ready !== undefined ? arch.ready : ovArch.ready);
    const archNeedsTankobonReimport = Boolean(
      archReady && (arch.needsTankobonReimport || st.needsTankobonReimport || ovArch.needsTankobonReimport)
    );
    const activeSyncs = Array.isArray(ov.syncs) ? ov.syncs : (Array.isArray(ov.activeSyncs) ? ov.activeSyncs : []);
    const onlineEnrich = ov.onlineEnrich || ov.onlineEnrichStatus || null;

    if (typeof state === 'object' && state) {
      const nameMap = Object.assign({}, state.extSourceNames || {});
      extSources.forEach((s) => { if (s && s.id && s.name) nameMap[s.id] = s.name; });
      state.extSourceNames = nameMap;
    }

    const activeSyncBySource = new Map();
    activeSyncs.forEach((job) => {
      if (job && job.sourceId && (job.status === 'running' || job.status === 'queued')) {
        activeSyncBySource.set(job.sourceId, job);
      }
    });
    const attachedDictionaries = new Set(extSources
      .filter((s) => s.titleMode && extSchemaFormatMeta(s).raw === 'gallery_v1')
      .map((s) => s.tagDictSourceId).filter(Boolean));
    const bundledRepoKeys = new Map();
    repos.forEach((repo) => {
      try {
        const items = JSON.parse(repo.rawJson || '{}').sources || [];
        const keys = items.filter((s) => s.kind === 'offline_sqlite' && s.schema === 'gallery_v1').map((s) => s.defaultTagDictId);
        items.filter((s) => s.kind === 'tag_dictionary' && s.hiddenInBundle).forEach((s) => keys.push(s.id));
        bundledRepoKeys.set(repo.id, new Set(keys.filter(Boolean)));
      } catch (_) {}
    });
    const visibleMarketSources = extSources.filter((s) => s.kind !== 'bangumi_archive' &&
      !(s.kind === 'tag_dictionary' && (attachedDictionaries.has(s.id) || bundledRepoKeys.get(s.repoId)?.has(s.sourceKey))));
    const sourceByID = new Map(extSources.map((s) => [s.id, s]));
    const openDictStatus = document.getElementById('ems-dict-status');
    const openGallery = openDictStatus && sourceByID.get(openDictStatus.getAttribute('data-gallery-source'));
    if (openGallery) {
      const dictID = openGallery.tagDictSourceId;
      openDictStatus.textContent = extGalleryDictionaryStatus(sourceByID.get(dictID), activeSyncBySource.has(dictID));
    }
    const tagDictSources = extSources.filter((s) => s.kind === 'tag_dictionary');
    const topLevelLibs = libs.filter((l) => !l.unionParentId);
    const onlineEnrichRunning = Boolean(onlineEnrich && (onlineEnrich.running || onlineEnrich.status === 'running'));
    const onlineEnrichCooldown = Boolean(onlineEnrich && (onlineEnrich.circuitOpen || onlineEnrich.status === 'cooldown'));
    const onlineTotal = Number((onlineEnrich && onlineEnrich.total) || 0);
    const onlineProcessed = Number((onlineEnrich && onlineEnrich.processed) || 0);
    const onlineMatched = Number((onlineEnrich && onlineEnrich.matched) || 0);
    const onlineFailed = Number((onlineEnrich && onlineEnrich.failed) || 0);
    const onlineHTTPStatus = Number((onlineEnrich && onlineEnrich.httpStatus) || 0);
    const showOnlineEnrichBanner = Boolean(
      onlineEnrich && (
        onlineEnrichRunning
        || onlineEnrichCooldown
        || onlineHTTPStatus > 0
        || Boolean(onlineEnrich.cooldownUntil)
        || Boolean(onlineEnrich.lastError)
        || (onlineTotal + onlineProcessed + onlineMatched + onlineFailed) > 0
        || (onlineEnrich.status && onlineEnrich.status !== 'idle')
      )
    );

    const prevRepoEl = document.getElementById('extmeta-repo-url');
    const editingRepo = prevRepoEl && document.activeElement === prevRepoEl;
    const repoDraftVal = prevRepoEl ? prevRepoEl.value : ((typeof state === 'object' && state && typeof state.extMetaRepoDraft === 'string') ? state.extMetaRepoDraft : '');
    const repoSelStart = editingRepo ? prevRepoEl.selectionStart : null;
    const repoSelEnd = editingRepo ? prevRepoEl.selectionEnd : null;

    const prevGuideEl = document.getElementById('extmeta-guide-details');
    const guideOpen = prevGuideEl ? Boolean(prevGuideEl.open) : Boolean(state && state.extMetaGuideOpen);

    const exportOpen = Boolean(document.getElementById('extmeta-export-card')?.open);
    const prevExportAllLibsEl = document.getElementById('extmeta-export-all-libs');
    const prevExportIncludeNsfwEl = document.getElementById('extmeta-export-include-nsfw');
    const prevExportOriginsEls = Array.from(document.querySelectorAll('input[data-extmeta-export-origin]'));
    const prevExportLibEls = Array.from(document.querySelectorAll('input[data-extmeta-export-lib]'));
    const exportDraft = {
      allLibs: prevExportAllLibsEl ? Boolean(prevExportAllLibsEl.checked) : (state && state.extMetaExportDraft ? Boolean(state.extMetaExportDraft.allLibs) : true),
      libraryIds: prevExportLibEls.length > 0
        ? prevExportLibEls.filter((c) => c.checked).map((c) => c.value)
        : ((state && state.extMetaExportDraft && Array.isArray(state.extMetaExportDraft.libraryIds)) ? state.extMetaExportDraft.libraryIds : []),
      origins: prevExportOriginsEls.length > 0
        ? prevExportOriginsEls.filter((c) => c.checked).map((c) => c.value)
        : ((state && state.extMetaExportDraft && Array.isArray(state.extMetaExportDraft.origins)) ? state.extMetaExportDraft.origins : ['manual', 'agent']),
      includeNsfw: prevExportIncludeNsfwEl ? Boolean(prevExportIncludeNsfwEl.checked) : Boolean(state && state.extMetaExportDraft && state.extMetaExportDraft.includeNsfw),
    };

    const dlPct = arch.totalBytes > 0 ? Math.min(100, Math.round((arch.downloadedBytes / arch.totalBytes) * 100)) : 0;
    const prevInput = document.getElementById('bgm-proxy-url');
    const editingProxy = prevInput && document.activeElement === prevInput;
    const proxyInputVal = editingProxy ? prevInput.value : (st.proxyUrl || '');
    const selStart = editingProxy ? prevInput.selectionStart : null;
    const selEnd = editingProxy ? prevInput.selectionEnd : null;
    const oauthAppBox = document.getElementById('bgm-oauth-app-box');
    const editingOAuthApp = oauthAppBox && oauthAppBox.contains(document.activeElement);
    const trackerCustomIDDraft = editingOAuthApp ? (document.getElementById('bgm-tracker-oauth-cid')?.value ?? (tr.customOAuthClientId || '')) : (tr.customOAuthClientId || '');
    const trackerCustomSecDraft = editingOAuthApp ? (document.getElementById('bgm-tracker-oauth-csec')?.value || '') : '';
    const agentIncludeNsfw = !!state.bgmAgentIncludeNsfw;
    const buildAgentPrompt = (includeNsfw) => {
      const base = location.origin;
      const guideUrl = `${base}/api/agent/v1/guide`;
      const nsfwNote = includeNsfw
        ? _t('本次请同时包含 NSFW 作品（使用 nsfw=all）。')
        : _t('本次仅处理非 NSFW 作品（默认 nsfw=exclude）。');
      return _t('请帮我把 MangaAlpha（{base}）中规则未命中的漫画精确匹配并绑定 Bangumi 条目。\n请先读取公开内置指引：{guideUrl}\n然后严格按指引完成两步：\n1. 如尚未授权，先发起一键授权请求并把「授权确认链接」和「核对码」发给我，待我点击批准后自动领取 API Key；\n2. 领取授权后按内置防幻觉 SOP 逐条核实候选并批量绑定。{nsfwNote}\n补充能力：如用于自动化上传/下载后通知增量刷新，可调用 POST /api/agent/v1/ingest/notify（或 /libraries/{libraryID}/ingest）局部入库，无需全库重扫。\n遇到疑似 Bug 请优先整理脱敏说明，引导我通过后台「官方反馈中心」或 https://malpha.cc/feedback 提交（严禁读取、索要或提交用户的 MAFB- 反馈码，严禁代发或泄露隐私）；功能需求可生成脱敏 Markdown 草稿与 GitHub 模板链接交由我自行提交。', {
        base,
        guideUrl,
        nsfwNote,
      });
    };
    const agentPromptText = buildAgentPrompt(agentIncludeNsfw);
    const srcForm = document.getElementById('bgm-arch-source-form');
    const editingSrc = srcForm && srcForm.contains(document.activeElement);
    const srcState = editingSrc ? {
      source: document.getElementById('bgm-arch-source')?.value || archSrc.source || 'zh_cn',
      customUrl: document.getElementById('bgm-arch-custom-url')?.value ?? (archSrc.customUrl || ''),
    } : {
      source: archSrc.source || 'zh_cn',
      customUrl: archSrc.customUrl || '',
    };
    const schedForm = document.getElementById('bgm-arch-sched-form');
    const editingSched = schedForm && schedForm.contains(document.activeElement);
    const schedState = editingSched ? {
      enabled: document.getElementById('bgm-arch-sched-enabled')?.checked ?? !!sched.enabled,
      frequency: document.getElementById('bgm-arch-sched-freq')?.value || sched.frequency || 'weekly',
      dayOfWeek: Number(document.getElementById('bgm-arch-sched-dow')?.value ?? sched.dayOfWeek ?? defaultDowForSrc),
      dayOfMonth: Number(document.getElementById('bgm-arch-sched-dom')?.value ?? sched.dayOfMonth ?? 1),
      timeOfDay: document.getElementById('bgm-arch-sched-time')?.value || sched.timeOfDay || '06:00',
    } : {
      enabled: !!sched.enabled,
      frequency: sched.frequency || 'weekly',
      dayOfWeek: Number(sched.dayOfWeek ?? defaultDowForSrc),
      dayOfMonth: Number(sched.dayOfMonth ?? 1),
      timeOfDay: sched.timeOfDay || '06:00',
    };
    const weekdays = [_t('周日'), _t('周一'), _t('周二'), _t('周三'), _t('周四'), _t('周五'), _t('周六')];
    const checkResultLabel = (r) => ({
      up_to_date: _t('已是最新（已跳过下载）'),
      updated: _t('已下载并更新离线库'),
      failed: _t('检查或更新失败'),
      canceled: _t('已取消'),
    }[r] || r || '');

    body.innerHTML = `
      <div class="stat-grid stat-grid-4">
        <div class="stat-box"><div class="k">${esc(_t('总系列数'))}</div><div class="v">${Number(st.totalSeries || 0).toLocaleString()}${(!st.showNsfw && st.nsfwCount > 0) ? `<span class="stat-note">${esc(_t('已隐藏 NSFW {count} 部', { count: Number(st.nsfwCount).toLocaleString() }))}</span>` : ''}</div></div>
        <div class="stat-box"><div class="k">${esc(_t('已匹配'))}</div><div class="v" style="color:var(--success)">${Number(st.matchedCount || 0).toLocaleString()}</div></div>
        <div class="stat-box"><div class="k">${esc(_t('待刮削'))}</div><div class="v">${Number(st.pendingCount || 0).toLocaleString()}</div></div>
        <div class="stat-box"><div class="k">${esc(_t('未匹配'))}</div><div class="v" style="color:var(--warn)">${Number(st.unmatchedCount || 0).toLocaleString()}</div></div>
      </div>

      <details class="card extmeta-guide-card" id="extmeta-guide-details" ${guideOpen ? 'open' : ''}>
        <summary class="extmeta-guide-summary">
          <span class="extmeta-guide-title">
            <span class="extmeta-guide-caret">▶</span>
            <span>${esc(_t('新手引导：多源元数据刮削、市场订阅与顺延链配置说明'))}</span>
          </span>
          <span class="badge">${esc(_t('快速上手'))}</span>
        </summary>
        <div class="extmeta-guide-body">
          <ol class="extmeta-guide-list">
            <li>${_t('{title}：在下方「Bangumi 离线索引库」拉取中文简介增强镜像或官方原版快照，即可本地毫秒级完成常规漫画匹配，并支持 {api} 实时搜索与 AI Agent 协助。', { title: `<strong>${esc(_t('内置 Bangumi 离线索引库'))}</strong>`, api: '<code>api.bgm.tv</code>' })}</li>
            <li>${_t('{title}。订阅仓库 {repo}，按需启用并下载扩展离线 SQLite 图库、标签翻译词典或社区脱敏映射包。', { title: `<strong>${esc(_t('元数据市场与源管理'))}</strong>`, repo: '<code>repo.json</code>' })}</li>
            <li>${_t('{title}。可在书库卡片或多选工具栏启动刮削，通过「顺延链」为每个顶层书库设置 {order}。默认使用内置 Bangumi 源，所有离线源均未命中时由已启用的社区映射包兜底。 {link}', {
              title: `<strong>${esc(_t('在书库管理刮削并配置顺延链'))}</strong>`,
              order: '<code>#1 → #2 → ...</code>',
              link: `<a href="/admin?tab=libraries" data-nav style="color:var(--accent);font-weight:600">${esc(_t('前往书库管理 →'))}</a>`,
            })}</li>
          </ol>
        </div>
      </details>

      <div class="card" id="extmeta-agent-card">
        <div class="section-head" style="margin-bottom:8px">
          <h3>${esc(_t('使用 AI Agent 协助匹配未命中作品'))}</h3>
          <span class="badge ${Number(st.unmatchedCount || 0) > 0 ? 'badge-accent' : 'badge-success'}">${esc(_t('未命中 {unmatched} 部 · 待刮削 {pending} 部', { unmatched: Number(st.unmatchedCount || 0).toLocaleString(), pending: Number(st.pendingCount || 0).toLocaleString() }))}</span>
        </div>
        <p style="margin:0 0 10px;font-size:12.5px;color:var(--text-secondary);line-height:1.65">
          ${_t('无需在服务器配置大模型 Key：直接将下方提示词复制给你手头的 {agents} 等 AI Agent。', { agents: '<strong>Claude Code / Codex / Cursor / Antigravity / OpenClaw</strong>' })}
          ${_t('Agent 会自动读取公开内置指引（不含任何私密书库数据），发给你一个带{code}的一键授权链接；你点击批准后，Agent 自动按防幻觉 SOP 核实候选并批量绑定。', { code: `<strong>${esc(_t('核对码'))}</strong>` })}
        </p>
        <div style="display:flex;flex-wrap:wrap;gap:10px;align-items:center;margin-bottom:10px">
          <button type="button" class="btn btn-primary btn-sm" id="bgm-agent-copy-btn">${esc(_t('复制给 AI Agent'))}</button>
          <a class="btn btn-sm" href="/api/agent/v1/guide" target="_blank" rel="noopener noreferrer">${esc(_t('查看内置匹配指引 ↗'))}</a>
          <label class="check-row" style="font-size:12.5px;color:var(--text-secondary)">
            <input type="checkbox" id="bgm-agent-include-nsfw" ${agentIncludeNsfw ? 'checked' : ''}>
            <span>${esc(_t('本次包含 NSFW 作品（默认排除）'))}</span>
          </label>
        </div>
        <pre id="bgm-agent-prompt-box" class="code-box" style="margin:0;white-space:pre-wrap;word-break:break-word;font-size:12px;line-height:1.6;user-select:all">${esc(agentPromptText)}</pre>
      </div>

      <div class="grid-2" style="align-items:start">
        <div class="card" id="bgm-nsfw-info-card">
          <div style="display:flex;align-items:center;justify-content:space-between;flex-wrap:wrap;gap:12px">
            <div>
              <h3 style="margin:0 0 4px">${esc(_t('NSFW 分级识别与按账号隔离'))}</h3>
              <div style="font-size:12.5px;color:var(--text-secondary);overflow-wrap:anywhere">
                ${_t('系统自动识别 Bangumi {flag} 条目、扩展源 NSFW 条目及含成人目录特征的作品（非 {flag} 的普通受限标签作品不受影响），当前未隐藏书库中共识别 {count} 部 NSFW 作品。默认对前台书架、Komga 客户端与 OPDS 隐藏；账号授权在「{usersLink}」配置，个人显示开关在「{accountLink}」调整。', {
                  flag: '<code>nsfw: true</code>',
                  count: `<strong>${Number(st.nsfwCount || 0).toLocaleString()}</strong>`,
                  usersLink: `<a href="/admin?tab=users" data-nav style="color:var(--accent)">${esc(_t('用户管理'))}</a>`,
                  accountLink: `<a href="/account" data-nav style="color:var(--accent)">${esc(_t('账号设置'))}</a>`,
                })}
              </div>
            </div>
            <div style="display:flex;flex-wrap:wrap;gap:8px">
              <a href="/admin?tab=users" data-nav class="btn btn-sm">${esc(_t('前往用户管理'))}</a>
              <a href="/account" data-nav class="btn btn-sm">${esc(_t('前往账号设置'))}</a>
            </div>
          </div>
        </div>

        <div class="card">
          <div class="section-head" style="margin-bottom:8px">
            <h3>${esc(_t('网络代理设置（Bangumi 与扩展元数据通用）'))}</h3>
            <span class="badge ${st.proxyUrl ? 'badge-success' : ''}">${esc(st.proxyUrl ? _t('已启用代理') : _t('当前为直连'))}</span>
          </div>
          <p style="font-size:12.5px;color:var(--text-secondary);margin:0 0 12px">
            ${_t('统一加速 GitHub 离线快照与元数据市场下载（中文简介增强版 / {archive} / 扩展源仓库）、软件版本更新检测与下载、{api} 检索与封面抓取。{note}', {
              archive: '<code>bangumi/Archive</code>',
              api: '<code>api.bgm.tv</code>',
              note: `<strong>${esc(_t('仅作用于元数据与 GitHub 相关请求，绝不影响 115 网盘与 WebDAV 流量。'))}</strong>`,
            })}
          </p>
          <div class="inline-action-bar">
            <input type="text" id="bgm-proxy-url" value="${esc(proxyInputVal)}" placeholder="${esc(_t('留空直连；支持 http://127.0.0.1:7890 或 socks5://127.0.0.1:1080'))}" style="height:36px;padding:0 11px;border-radius:8px;border:1px solid var(--border-strong);background:var(--bg-input);color:var(--text)">
            <button type="button" class="btn btn-primary" id="bgm-proxy-save">${esc(_t('保存代理'))}</button>
            <button type="button" class="btn" id="bgm-proxy-test">${esc(_t('测试连通性与延迟'))}</button>
            ${st.proxyUrl ? `<button type="button" class="btn" id="bgm-proxy-clear">${esc(_t('清空改回直连'))}</button>` : ''}
          </div>
          <div id="bgm-proxy-probe-result" style="margin-top:10px;font-size:12.5px">${state.bgmProxyProbeHTML || ''}</div>
        </div>
      </div>

      <div class="card">
        <h3>${esc(_t('Bangumi 离线索引库'))}</h3>
        <p style="font-size:12.5px;color:var(--text-secondary)">
          ${_t('支持默认{mirror}（全站非 NSFW 外文简介 AI 翻译为简体中文，与官方 100% 同构）或切换回 {archive} 官方原版 / 自定义源。拉取快照并校验 SHA256 后流式导入全量书籍主条目，几万部漫画可在本地 SQLite 毫秒级完成匹配，零 API 限流风险。', {
            mirror: `<strong>${esc(_t('中文简介增强镜像'))}</strong>`,
            archive: '<code>bangumi/Archive</code>',
          })}
        </p>
        <form id="bgm-arch-source-form" style="margin:10px 0 12px;padding:10px 12px;border-radius:8px;background:var(--bg-input);border:1px solid var(--border)">
          <div style="font-size:12.5px;font-weight:600;margin-bottom:6px">${esc(_t('离线快照数据源'))}</div>
          <div class="inline-action-bar">
            <select id="bgm-arch-source" style="height:30px;padding:0 8px;border-radius:7px;border:1px solid var(--border-strong);background:var(--bg-card);color:var(--text)">
              <option value="zh_cn" ${srcState.source === 'zh_cn' ? 'selected' : ''}>${esc(_t('中文简介增强镜像（默认 · xJogger/bangumi-archive-zh）'))}</option>
              <option value="official" ${srcState.source === 'official' ? 'selected' : ''}>${esc(_t('Bangumi 官方原版（bangumi/Archive）'))}</option>
              <option value="custom" ${srcState.source === 'custom' ? 'selected' : ''}>${esc(_t('自定义兼容源（aux/latest.json）'))}</option>
            </select>
            <button type="submit" class="btn btn-sm" ${arch.updating ? 'disabled' : ''}>${esc(_t('保存源'))}</button>
          </div>
          <div id="bgm-arch-custom-wrap" style="margin-top:8px;display:${srcState.source === 'custom' ? '' : 'none'}">
            <input type="url" id="bgm-arch-custom-url" value="${esc(srcState.customUrl)}" placeholder="https://raw.githubusercontent.com/.../aux/latest.json" style="width:100%;height:30px;padding:0 10px;border-radius:7px;border:1px solid var(--border-strong);background:var(--bg-card);color:var(--text)">
          </div>
          ${archSrc.metaUrl ? `<div style="margin-top:6px;font-size:11.5px;color:var(--text-muted);word-break:break-all">${esc(_t('当前元数据地址：'))}<code>${esc(archSrc.metaUrl)}</code></div>` : ''}
        </form>
        <div style="font-size:13px;margin:12px 0;display:grid;gap:4px">
          <div>${esc(_t('状态：'))}${archReady ? `<span class="badge badge-success">${esc(_t('已就绪 · {count} 条书籍条目', { count: Number(arch.subjectCount || 0).toLocaleString() }))}</span>` : `<span class="badge badge-warn">${esc(_t('尚未建立离线索引'))}</span>`}</div>
          ${arch.dumpName ? `<div style="color:var(--text-muted);font-size:12px">${esc(_t('快照版本：{name} · 导入于 {time}', { name: arch.dumpName, time: fmtTime(arch.importedAt) }))}</div>` : ''}
          ${(arch.lastCheckAt || sched.lastCheckedAt) ? `<div style="color:var(--text-muted);font-size:12px">${esc(_t('最近检查：{time}', { time: fmtTime(arch.lastCheckAt || sched.lastCheckedAt) }))}${checkResultLabel(arch.lastCheckResult || sched.lastResult) ? ` · ${esc(checkResultLabel(arch.lastCheckResult || sched.lastResult))}` : ''}</div>` : ''}
          ${arch.lastSyncAt ? `<div style="color:var(--text-muted);font-size:12px">${esc(_t('最近元数据自动同步：{time} · 增量更新 {count} 部作品', { time: fmtTime(arch.lastSyncAt), count: Number(arch.lastSyncUpdatedSeries || 0).toLocaleString() }))}</div>` : ''}
          ${arch.updating ? `
            <div style="margin-top:6px">
              <div style="font-size:12px;color:var(--accent);margin-bottom:4px">${esc(_t('正在更新：{phase}', { phase: arch.phase || _t('下载/解析中') }))} ${arch.totalBytes > 0 ? `(${fmtBytes(arch.downloadedBytes)} / ${fmtBytes(arch.totalBytes)} · ${dlPct}%)` : ''}</div>
              <div class="progress-track"><span style="width:${dlPct || 35}%"></span></div>
            </div>` : ''}
          ${arch.lastError ? `<div style="color:var(--danger);font-size:12px">${esc(_t('最近错误：{error}', { error: arch.lastError }))}</div>` : ''}
          ${arch.lastSyncError ? `<div style="color:var(--danger);font-size:12px">${esc(_t('最近同步错误：{error}', { error: arch.lastSyncError }))}</div>` : ''}
        </div>
        ${archNeedsTankobonReimport ? `
        <div class="extmeta-warn-banner" id="bgm-arch-tankobon-banner" role="alert">
          <div class="extmeta-warn-banner-body">
            <strong>${esc(_t('⚠ 需要重新导入：'))}</strong>
            <span>${esc(_t('当前 Bangumi 离线库版本早于 v6。重新导入后即可使用完整书籍关联，并自动补匹配番外、画集和第 0 卷。'))}</span>
          </div>
          <button type="button" class="btn btn-sm" id="bgm-arch-reimport-tankobon-btn" ${arch.updating ? 'disabled' : ''}>${esc(_t('重新导入离线库'))}</button>
        </div>` : ''}
        <div style="display:flex;gap:8px;flex-wrap:wrap">
          <button type="button" class="btn btn-primary" id="bgm-arch-update" ${arch.updating ? 'disabled' : ''}>${esc(archReady ? _t('检查并更新离线索引库') : _t('一键下载并构建离线索引库'))}</button>
          ${arch.updating ? `<button type="button" class="btn" id="bgm-arch-cancel">${esc(_t('取消下载'))}</button>` : ''}
        </div>

        <form id="bgm-arch-sched-form" style="margin-top:14px;padding-top:12px;border-top:1px solid var(--border)">
          <div style="display:flex;align-items:center;justify-content:space-between;gap:8px;flex-wrap:wrap;margin-bottom:8px">
            <strong style="font-size:13px">${esc(_t('定时检查更新（服务器本机时区）'))}</strong>
            <label class="check-row" style="font-size:12.5px">
              <input type="checkbox" id="bgm-arch-sched-enabled" ${schedState.enabled ? 'checked' : ''}>
              <span>${esc(_t('启用定时更新'))}</span>
            </label>
          </div>
          <div style="display:flex;gap:8px;flex-wrap:wrap;align-items:center">
            <select id="bgm-arch-sched-freq" style="height:30px;padding:0 8px;border-radius:7px;border:1px solid var(--border-strong);background:var(--bg-input);color:var(--text)">
              <option value="weekly" ${schedState.frequency === 'weekly' ? 'selected' : ''}>${esc(_t('每周'))}</option>
              <option value="monthly" ${schedState.frequency === 'monthly' ? 'selected' : ''}>${esc(_t('每月'))}</option>
            </select>
            <select id="bgm-arch-sched-dow" style="height:30px;padding:0 8px;border-radius:7px;border:1px solid var(--border-strong);background:var(--bg-input);color:var(--text);display:${schedState.frequency === 'weekly' ? '' : 'none'}">
              ${weekdays.map((lbl, idx) => `<option value="${idx}" ${schedState.dayOfWeek === idx ? 'selected' : ''}>${esc(lbl)}</option>`).join('')}
            </select>
            <select id="bgm-arch-sched-dom" style="height:30px;padding:0 8px;border-radius:7px;border:1px solid var(--border-strong);background:var(--bg-input);color:var(--text);display:${schedState.frequency === 'monthly' ? '' : 'none'}">
              ${Array.from({ length: 28 }, (_, i) => i + 1).map((d) => `<option value="${d}" ${schedState.dayOfMonth === d ? 'selected' : ''}>${esc(_t('每月 {day} 日', { day: d }))}</option>`).join('')}
            </select>
            <input type="time" id="bgm-arch-sched-time" value="${esc(schedState.timeOfDay)}" style="height:30px;padding:0 8px;border-radius:7px;border:1px solid var(--border-strong);background:var(--bg-input);color:var(--text)">
            <button type="submit" class="btn btn-sm">${esc(_t('保存定时'))}</button>
          </div>
          <div style="margin-top:6px;font-size:11.5px;color:var(--text-muted);line-height:1.5">
            ${sched.enabled && sched.nextRunAt ? `${_t('下次计划检查：{time} · ', { time: `<strong>${fmtTime(sched.nextRunAt)}</strong>` })}` : ''}${esc(archSrc.source === 'official'
              ? _t('官方原版每周三约 05:04 发布新快照（默认推荐周三 06:00）；快照未更新自动跳过下载，导入新版后自动本地增量同步已匹配作品的未锁定元数据（不重下封面、不覆盖手动锁定字段）。')
              : _t('上游每周三约 05:04 发布，中文增强镜像于周三上午完成增量翻译发布（默认推荐周四 06:00，切换数据源时若未自定义时间会自动同步对应默认日）；快照未更新自动跳过下载，导入新版后自动本地增量同步已匹配作品的未锁定元数据（不重下封面、不覆盖手动锁定字段）。'))}
          </div>
        </form>
      </div>

      ${showOnlineEnrichBanner ? `
            <div class="extmeta-enrich-banner">
              <span class="badge ${onlineEnrichCooldown ? 'badge-danger' : onlineEnrichRunning ? 'badge-accent' : ''}">
                ${esc(onlineEnrichCooldown ? _t('在线补全已熔断保护') : onlineEnrichRunning ? _t('在线补全运行中') : onlineEnrich.status === 'canceled' ? _t('在线补全已取消') : onlineEnrich.status === 'success' ? _t('在线补全已完成') : _t('在线补全状态'))}
              </span>
              <span>${esc(_t('已处理 {processed}', { processed: onlineProcessed }))}${onlineTotal > 0 ? ` / ${onlineTotal}` : ''}${(onlineEnrich.matched != null || onlineEnrich.failed != null) ? esc(_t(' · 命中 {matched} · 失败 {failed}', { matched: onlineMatched, failed: onlineFailed })) : ''}</span>
              ${onlineHTTPStatus > 0 ? `<span class="badge badge-warn">HTTP ${onlineHTTPStatus}</span>` : ''}
              ${onlineEnrich.cooldownUntil ? `<span class="badge badge-warn">${esc(_t('冷却至：{time}', { time: fmtTime(onlineEnrich.cooldownUntil) }))}</span>` : ''}
              ${onlineEnrich.lastError ? `<span style="color:var(--danger)">${esc(onlineEnrich.lastError)}</span>` : ''}
            </div>` : ''}

      <div class="card" id="extmeta-market-card">
        <div class="section-head" style="margin-bottom:8px">
          <h3>${esc(_t('元数据市场与源管理'))}</h3>
          <button type="button" class="btn btn-sm" id="extmeta-source-add-btn">${esc(_t('+ 手动添加自定义源'))}</button>
        </div>
        <p style="font-size:12.5px;color:var(--text-secondary);margin:0 0 10px">
          ${_t('通过标准 {spec} 仓库清单订阅社区离线图库、标签翻译词典与脱敏映射包，也可手动接入服务器本地 SQLite 文件或兼容在线 API。', { spec: '<code>mangaalpha-repo-v1</code>' })}
        </p>
        <div class="inline-action-bar">
          <input type="url" id="extmeta-repo-url" value="${esc(repoDraftVal)}" placeholder="${esc(_t('输入元数据仓库 repo.json 地址（https://.../repo.json）'))}" style="height:36px;padding:0 11px;border-radius:8px;border:1px solid var(--border-strong);background:var(--bg-input);color:var(--text)">
          <button type="button" class="btn btn-primary" id="extmeta-repo-subscribe-btn">${esc(_t('订阅仓库'))}</button>
        </div>
        <div class="extmeta-rec-row">
          <button type="button" class="btn btn-sm btn-rec-fill" id="extmeta-repo-fill-rec">${esc(_t('填入社区推荐仓库地址'))}</button>
          <span class="field-hint">${esc(_t('点击仅预填地址，确认无误后再点击「订阅仓库」（不自动发起请求）。'))}</span>
        </div>

        <div class="extmeta-subdivider">
          <div style="font-size:13px;font-weight:600;margin-bottom:8px">${esc(_t('已订阅仓库（{count}）', { count: repos.length }))}</div>
          ${repos.length === 0
            ? `<div class="empty-box" style="padding:18px">${esc(_t('暂未订阅外部元数据仓库。'))}</div>`
            : `<div class="extmeta-repo-list">
                ${repos.map((r) => {
                  const safeHome = extSafeHttpURL(r.homepage);
                  return `
                    <div class="extmeta-repo-item">
                      <div class="extmeta-repo-info">
                        <div class="extmeta-source-title-row">
                          <strong>${esc(r.name || r.url)}</strong>
                          ${r.repoVersion ? `<span class="badge badge-accent">${esc(r.repoVersion)}</span>` : ''}
                          ${r.enabled === false ? `<span class="badge badge-warn">${esc(_t('已停用'))}</span>` : ''}
                        </div>
                        ${r.description ? `<div style="font-size:12px;color:var(--text-secondary);margin-top:3px">${esc(r.description)}</div>` : ''}
                        <div class="extmeta-repo-url"><code>${esc(r.url)}</code></div>
                        <div class="extmeta-source-meta">
                          <span>${esc(_t('上次同步：{time}', { time: fmtTime(r.lastSyncedAt) }))}</span>
                          ${safeHome ? `<a href="${esc(safeHome)}" target="_blank" rel="noopener noreferrer" style="color:var(--accent)">${esc(_t('仓库主页 ↗'))}</a>` : ''}
                        </div>
                        ${r.lastError ? `<div class="extmeta-source-err">${esc(_t('同步错误：{error}', { error: r.lastError }))}</div>` : ''}
                      </div>
                      <div class="extmeta-repo-actions">
                        <button type="button" class="btn btn-sm" data-extmeta-repo-refresh="${esc(r.id)}">${esc(_t('刷新'))}</button>
                        <button type="button" class="btn btn-sm" data-extmeta-repo-del="${esc(r.id)}" data-extmeta-repo-name="${esc(r.name || r.url)}">${esc(_t('删除'))}</button>
                      </div>
                    </div>`;
                }).join('')}
              </div>`}
        </div>

        <div class="extmeta-subdivider" style="margin-bottom:0">
          <div class="section-head" style="margin-bottom:8px">
            <span style="font-size:13px;font-weight:600">${esc(_t('已配置扩展数据源（{count}）', { count: visibleMarketSources.length }))}</span>
            <span class="badge">${esc(_t('{count} 个已就绪', { count: visibleMarketSources.filter((s) => s.ready).length }))}</span>
          </div>
          ${visibleMarketSources.length === 0
            ? `<div class="empty-box" style="padding:18px">${esc(_t('暂无扩展数据源，请订阅仓库或点击右上角「+ 手动添加自定义源」。'))}</div>`
            : `<div class="extmeta-source-list">
                ${visibleMarketSources.map((s) => {
                  const km = extSourceKindMeta(s.kind);
                  const sf = extSchemaFormatMeta(s);
                  const syncJob = activeSyncBySource.get(s.id);
                  const syncPct = syncJob && syncJob.totalBytes > 0
                    ? Math.min(100, Math.round((Number(syncJob.downloadedBytes || 0) / Number(syncJob.totalBytes)) * 100))
                    : 35;
                  const indexedCount = Number((syncJob && (syncJob.indexedEntries ?? syncJob.indexed)) || 0);
                  const rawPhase = syncJob ? String(syncJob.phase || syncJob.status || '').trim() : '';
                  const syncPhaseLabel = ({
                    downloading: _t('下载中'),
                    indexing: _t('建索引中'),
                    syncing: _t('同步中'),
                    running: _t('同步中'),
                  }[rawPhase] || rawPhase || _t('同步中'));
                  const dict = sourceByID.get(s.tagDictSourceId);
                  const isGallery = sf.raw === 'gallery_v1';
                  const dictStatus = extGalleryDictionaryStatus(dict, activeSyncBySource.has(s.tagDictSourceId));
                  return `
                    <div class="extmeta-source-card">
                      <div class="extmeta-source-head">
                        <div class="extmeta-source-info">
                          <div class="extmeta-source-title-row">
                            <strong>${esc(s.name)}</strong>
                            <span class="badge ${km.cls}">${esc(km.label)}</span>
                            ${sf.label ? `<span class="badge ${sf.cls}" title="${esc(sf.raw)}">${esc(sf.label)}</span>` : ''}
                            <span class="badge ${s.ready ? 'badge-success' : 'badge-warn'}">${esc(s.ready ? _t('已就绪') : _t('未就绪'))}</span>
                            <span class="badge ${s.enabled ? 'badge-accent' : ''}">${esc(s.enabled ? _t('已启用') : _t('已停用'))}</span>
                            ${s.kind === 'offline_sqlite' && s.importCovers ? `<span class="badge badge-accent">${esc(_t('匹配时导入内嵌封面'))}</span>` : ''}
                            ${s.onlineEnabled ? `<span class="badge badge-warn">${esc(_t('在线补全已开'))}</span>` : ''}
                          </div>
                          ${s.description ? `<div style="font-size:12px;color:var(--text-secondary);margin-top:4px">${esc(s.description)}</div>` : ''}
                          ${extWalWarningHTML(s)}
                          <div class="extmeta-source-meta">
                            <span>${_t('条目数：{count}', { count: `<strong>${Number(s.entryCount || 0).toLocaleString()}</strong>` })}</span>
                            ${Number(s.fileSize || 0) > 0 ? `<span>${esc(_t('体积：{bytes}', { bytes: fmtBytes(s.fileSize) }))}</span>` : ''}
                            <span>${esc(_t('更新频率：{freq}', { freq: extAutoUpdateLabel(s.autoUpdate) }))}</span>
                            <span>${esc(_t('上次更新：{time}', { time: fmtTime(s.lastUpdatedAt) }))}</span>
                            ${isGallery ? `<span>${esc(_t('标题策略：{mode}', { mode: _t((EXT_GALLERY_TITLE_MODES[s.titleMode] || EXT_GALLERY_TITLE_MODES.zh_clean)[0]) }))}</span>
                              <span>${esc(_t('标签翻译：{mode}', { mode: extTagDisplayModeLabel(s.tagDisplayMode) }))}${s.tagDisplayMode === 'raw' ? '' : esc(_t('（{status}）', { status: dictStatus }))}</span>`
                              : dict ? `<span>${esc(_t('词典：{name}（{mode}）', { name: dict.name, mode: extTagDisplayModeLabel(s.tagDisplayMode) }))}</span>` : ''}
                          </div>
                          ${(s.localPath || s.downloadUrl || s.onlineApiUrl) ? `
                            <div class="extmeta-source-meta">
                              ${s.localPath ? `<span>${esc(_t('本地路径：'))}<code>${esc(s.localPath)}</code></span>` : ''}
                              ${s.downloadUrl ? `<span>${esc(_t('下载地址：'))}<code>${esc(s.downloadUrl)}</code></span>` : ''}
                              ${s.onlineApiUrl ? `<span>${esc(_t('在线 API：'))}<code>${esc(s.onlineApiUrl)}</code></span>` : ''}
                            </div>` : ''}
                          ${syncJob ? `
                            <div class="extmeta-sync-box">
                              <div style="font-size:12px;color:var(--accent);margin-bottom:4px">
                                ${esc(_t('同步状态：{phase}', { phase: syncPhaseLabel }))}
                                ${syncJob.totalBytes > 0 ? ` · ${fmtBytes(syncJob.downloadedBytes)} / ${fmtBytes(syncJob.totalBytes)} (${syncPct}%)` : ''}
                                ${indexedCount > 0 ? esc(_t(' · 已建索引 {count} 条', { count: indexedCount.toLocaleString() })) : ''}
                              </div>
                              <div class="progress-track"><span style="width:${syncPct}%"></span></div>
                            </div>` : ''}
                          ${s.lastError ? `<div class="extmeta-source-err">${esc(_t('最近错误：{error}', { error: s.lastError }))}</div>` : ''}
                        </div>
                        <div class="extmeta-source-actions">
                          <label class="check-row" style="margin-right:4px">
                            <input type="checkbox" data-extmeta-src-toggle="${esc(s.id)}" ${s.enabled ? 'checked' : ''}>
                            <span>${esc(_t('启用'))}</span>
                          </label>
                          <button type="button" class="btn btn-sm" data-extmeta-src-sync="${esc(s.id)}" data-force="false" ${syncJob ? 'disabled' : ''}>${esc(s.ready ? _t('检查更新') : _t('立即下载'))}</button>
                          <button type="button" class="btn btn-sm" data-extmeta-src-sync="${esc(s.id)}" data-force="true" ${syncJob ? 'disabled' : ''}>${esc(_t('强制重下'))}</button>
                          <button type="button" class="btn btn-sm" data-extmeta-src-edit="${esc(s.id)}">${esc(_t('配置'))}</button>
                          <button type="button" class="btn btn-sm" data-extmeta-src-del="${esc(s.id)}" data-extmeta-src-name="${esc(s.name)}">${esc(_t('删除'))}</button>
                        </div>
                      </div>
                    </div>`;
                }).join('')}
              </div>`}
        </div>
      </div>

      ${typeof renderLibrarySourceExportCardHTML === 'function' ? renderLibrarySourceExportCardHTML(libs) : ''}
      ${typeof renderMetadataDataToolsCardsHTML === 'function' ? renderMetadataDataToolsCardsHTML(libs) : ''}

      <details class="card" id="extmeta-export-card">
        <summary>
          <strong>${esc(_t('社区脱敏映射包导出（mangaalpha_mapping_v1）'))}</strong>
          <span class="field-hint">${esc(_t('展开可按书库脱敏导出 .ndjson 映射包或向社区提 PR'))}</span>
        </summary>
        <div class="extmeta-export-body">
          <p style="font-size:12.5px;color:var(--text-secondary);margin:0 0 12px">
            ${_t('将手动校对或 AI Agent 确认的高质量作品绑定导出为脱敏 {ext} 映射包（仅含清洗标题、作者、目标源与条目 ID，自动过滤本地路径、IP、Token 与 URL），供自己备份或向社区仓库提 PR 共建共享。', { ext: '<code>.ndjson</code>' })}
          </p>
          <div class="field">
            <label>${esc(_t('导出书库范围'))}</label>
            <div class="extmeta-export-checks">
              <label class="check-row">
                <input type="checkbox" id="extmeta-export-all-libs" ${exportDraft.allLibs ? 'checked' : ''}>
                <span><strong>${esc(_t('全部书库'))}</strong></span>
              </label>
              ${topLevelLibs.map((l) => `
                <label class="check-row">
                  <input type="checkbox" data-extmeta-export-lib="${esc(l.id)}" value="${esc(l.id)}" ${!exportDraft.allLibs && exportDraft.libraryIds.includes(l.id) ? 'checked' : ''}>
                  <span>${esc(l.name)}${l.enabled === false ? ` <span class="badge badge-warn">${esc(_t('已隐藏'))}</span>` : ''}</span>
                </label>`).join('')}
            </div>
          </div>
          <div class="field">
            <label>${esc(_t('包含的绑定来源'))}</label>
            <div class="extmeta-export-checks">
              <label class="check-row"><input type="checkbox" data-extmeta-export-origin="manual" value="manual" ${exportDraft.origins.includes('manual') ? 'checked' : ''}><span>${esc(_t('手动绑定 (manual)'))}</span></label>
              <label class="check-row"><input type="checkbox" data-extmeta-export-origin="agent" value="agent" ${exportDraft.origins.includes('agent') ? 'checked' : ''}><span>${esc(_t('AI Agent 绑定 (agent)'))}</span></label>
              <label class="check-row"><input type="checkbox" data-extmeta-export-origin="auto" value="auto" ${exportDraft.origins.includes('auto') ? 'checked' : ''}><span>${esc(_t('自动刮削命中 (auto)'))}</span></label>
              <label class="check-row"><input type="checkbox" data-extmeta-export-origin="mapping" value="mapping" ${exportDraft.origins.includes('mapping') ? 'checked' : ''}><span>${esc(_t('社区映射命中 (mapping)'))}</span></label>
            </div>
          </div>
          <div class="field">
            <label class="check-row">
              <input type="checkbox" id="extmeta-export-include-nsfw" ${exportDraft.includeNsfw ? 'checked' : ''}>
              <span>${esc(_t('包含 NSFW 条目（默认严格排除；公开共享前请先核对社区仓库收录规范）'))}</span>
            </label>
          </div>
          <div style="display:flex;flex-wrap:wrap;gap:8px;align-items:center">
            <button type="button" class="btn btn-primary" id="extmeta-export-preview-btn">${esc(_t('预览脱敏结果'))}</button>
            <a href="${esc(extSafeHttpURL(extDeriveRepoPRURL(recommendedRepoUrl)))}" target="_blank" rel="noopener noreferrer" class="btn btn-sm">${esc(_t('前往社区仓库提 PR ↗'))}</a>
            <span class="field-hint">${_t('将先在弹窗展示脱敏条数、已排除 NSFW 数与前 30 条样本，确认无误后再下载 {ext}。', { ext: '<code>.ndjson</code>' })}</span>
          </div>
        </div>
      </details>

      <div class="card" id="bgm-oauth-app-box">
        <div class="section-head" style="margin-bottom:8px;flex-wrap:wrap;gap:8px">
          <div>
            <h3 style="margin:0 0 4px">${esc(_t('Bangumi 进度追踪器（全局 OAuth 应用配置）'))}</h3>
            <div style="font-size:12.5px;color:var(--text-secondary)">
              ${esc(_t('每个账号独立绑定自己的 Bangumi 进度同步；管理员和普通用户均可在个人「账号设置」中管理自己的授权、开关与同步记录。'))}
            </div>
          </div>
          <a href="/account" data-nav class="btn btn-sm btn-primary">${esc(_t('前往「账号设置」管理我的同步 →'))}</a>
        </div>
        <div style="margin-top:10px;padding:10px 12px;border-radius:8px;background:var(--bg-input);border:1px solid var(--border)">
          <div style="font-size:12.5px;font-weight:600;color:var(--text-secondary);margin-bottom:6px">
            ${esc(tr.usingCustomOAuthApp ? _t('全局自定义 Bangumi OAuth App（可选，默认使用官方内置应用 · 当前已启用自定义 App）') : _t('全局自定义 Bangumi OAuth App（可选，默认使用官方内置应用）'))}
          </div>
          <div style="font-size:12px;color:var(--text-muted);margin-bottom:8px">
            ${_t('如需覆盖全服 OAuth 应用，可在 {link} 自建应用（回调地址留空即可）并填入下方，对全站所有用户生效。', { link: '<a href="https://bgm.tv/dev/app" target="_blank" rel="noopener noreferrer" style="color:var(--accent)">bgm.tv/dev/app ↗</a>' })}
          </div>
          <div class="inline-action-bar">
            <input type="text" id="bgm-tracker-oauth-cid" value="${esc(trackerCustomIDDraft)}" placeholder="${esc(_t('自定义 App ID（例如 bgm...）'))}"
              style="height:30px;padding:0 10px;border-radius:8px;border:1px solid var(--border-strong);background:var(--bg-card);color:var(--text)">
            <input type="password" id="bgm-tracker-oauth-csec" autocomplete="off" value="${esc(trackerCustomSecDraft)}"
              placeholder="${esc(tr.hasCustomOAuthSecret ? _t('已保存自定义 App Secret（留空保持不变）') : _t('自定义 App Secret'))}"
              style="height:30px;padding:0 10px;border-radius:8px;border:1px solid var(--border-strong);background:var(--bg-card);color:var(--text)">
            <button type="button" class="btn btn-sm" id="bgm-tracker-oauth-app-save">${esc(_t('保存自定义 App'))}</button>
            ${tr.usingCustomOAuthApp ? `<button type="button" class="btn btn-sm" id="bgm-tracker-oauth-app-reset">${esc(_t('恢复默认内置 App'))}</button>` : ''}
          </div>
        </div>
      </div>
    `;

    if (editingProxy) {
      const restored = document.getElementById('bgm-proxy-url');
      if (restored) {
        restored.focus();
        if (selStart !== null && selEnd !== null) {
          try { restored.setSelectionRange(selStart, selEnd); } catch (_) {}
        }
      }
    }
    if (editingRepo) {
      const restoredRepo = document.getElementById('extmeta-repo-url');
      if (restoredRepo) {
        restoredRepo.focus();
        if (repoSelStart !== null && repoSelEnd !== null) {
          try { restoredRepo.setSelectionRange(repoSelStart, repoSelEnd); } catch (_) {}
        }
      }
    }

    const guideDetailsEl = document.getElementById('extmeta-guide-details');
    if (guideDetailsEl) {
      guideDetailsEl.ontoggle = () => {
        if (typeof state === 'object' && state) state.extMetaGuideOpen = Boolean(guideDetailsEl.open);
      };
    }

    const repoInputEl = document.getElementById('extmeta-repo-url');
    if (repoInputEl) {
      repoInputEl.oninput = () => {
        if (typeof state === 'object' && state) state.extMetaRepoDraft = repoInputEl.value;
      };
    }
    const fillRecBtn = document.getElementById('extmeta-repo-fill-rec');
    if (fillRecBtn && repoInputEl) {
      fillRecBtn.onclick = () => {
        repoInputEl.value = recommendedRepoUrl;
        if (typeof state === 'object' && state) state.extMetaRepoDraft = recommendedRepoUrl;
        toast(_t('已填入社区推荐仓库地址，请确认后点击「订阅仓库」'));
      };
    }
    const repoSubBtn = document.getElementById('extmeta-repo-subscribe-btn');
    if (repoSubBtn && repoInputEl) {
      repoSubBtn.onclick = async () => {
        const url = repoInputEl.value.trim();
        if (!url) {
          toast(_t('请输入元数据仓库 repo.json 地址'), 'error');
          return;
        }
        repoSubBtn.disabled = true;
        try {
          await api('/admin/api/metadata/repos', { method: 'POST', body: { url } });
          if (typeof state === 'object' && state) state.extMetaRepoDraft = '';
          toast(_t('仓库订阅成功'));
          void refreshBangumi();
        } catch (err) {
          repoSubBtn.disabled = false;
          toast(err.message, 'error');
        }
      };
    }

    body.querySelectorAll('button[data-extmeta-repo-refresh]').forEach((btn) => {
      btn.onclick = async () => {
        const id = btn.getAttribute('data-extmeta-repo-refresh');
        btn.disabled = true;
        try {
          await api(`/admin/api/metadata/repos/${encodeURIComponent(id)}/refresh`, { method: 'POST' });
          toast(_t('仓库已刷新'));
          void refreshBangumi();
        } catch (err) {
          btn.disabled = false;
          toast(err.message, 'error');
        }
      };
    });
    body.querySelectorAll('button[data-extmeta-repo-del]').forEach((btn) => {
      btn.onclick = async () => {
        const id = btn.getAttribute('data-extmeta-repo-del');
        const name = btn.getAttribute('data-extmeta-repo-name') || id;
        if (!(await confirmModal(_t('确认删除订阅仓库「{name}」？该仓库下的订阅源及书库链引用将一并移除。', { name }), { title: _t('删除元数据仓库'), confirmText: _t('确认删除') }))) return;
        if (!btn.isConnected) return;
        btn.disabled = true;
        try {
          await api(`/admin/api/metadata/repos/${encodeURIComponent(id)}`, { method: 'DELETE' });
          toast(_t('已删除订阅仓库'));
          void refreshBangumi();
        } catch (err) {
          btn.disabled = false;
          toast(err.message, 'error');
        }
      };
    });

    const addSourceBtn = document.getElementById('extmeta-source-add-btn');
    if (addSourceBtn) {
      addSourceBtn.onclick = () => openExtMetaAddSourceModal(tagDictSources, () => refreshBangumi());
    }

    body.querySelectorAll('input[data-extmeta-src-toggle]').forEach((cb) => {
      cb.onchange = async () => {
        const id = cb.getAttribute('data-extmeta-src-toggle');
        const src = sourceByID.get(id);
        if (!src) return;
        const nextEnabled = Boolean(cb.checked);
        cb.disabled = true;
        try {
          await api(`/admin/api/metadata/sources/${encodeURIComponent(id)}`, {
            method: 'PUT',
            body: {
              enabled: nextEnabled,
              ...(!src.importCoversAuto && { importCovers: src.kind === 'offline_sqlite' ? Boolean(src.importCovers) : false }),
            },
          });
          toast(nextEnabled ? _t('已启用数据源「{name}」', { name: src.name }) : _t('已停用数据源「{name}」', { name: src.name }));
          void refreshBangumi();
        } catch (err) {
          cb.checked = !nextEnabled;
          cb.disabled = false;
          toast(err.message, 'error');
        }
      };
    });

    body.querySelectorAll('button[data-extmeta-src-sync]').forEach((btn) => {
      btn.onclick = async () => {
        const id = btn.getAttribute('data-extmeta-src-sync');
        const force = btn.getAttribute('data-force') === 'true';
        btn.disabled = true;
        try {
          if (!(await startOfflineDownload(`/admin/api/metadata/sources/${encodeURIComponent(id)}/sync`, { force }))) {
            btn.disabled = false;
            return;
          }
          toast(force ? _t('已开始强制重下并重建索引') : _t('已开始检查并同步数据源'));
          void refreshBangumi();
        } catch (err) {
          btn.disabled = false;
          toast(err.message, 'error');
        }
      };
    });

    body.querySelectorAll('button[data-extmeta-src-edit]').forEach((btn) => {
      btn.onclick = () => {
        const src = sourceByID.get(btn.getAttribute('data-extmeta-src-edit'));
        if (src) openExtMetaSourceModal(src, tagDictSources, () => refreshBangumi());
      };
    });

    body.querySelectorAll('button[data-extmeta-src-del]').forEach((btn) => {
      btn.onclick = async () => {
        const id = btn.getAttribute('data-extmeta-src-del');
        const name = btn.getAttribute('data-extmeta-src-name') || id;
        if (!(await confirmModal(_t('确认删除数据源「{name}」？', { name }), { title: _t('删除数据源'), confirmText: _t('确认删除') }))) return;
        if (!btn.isConnected) return;
        btn.disabled = true;
        try {
          await api(`/admin/api/metadata/sources/${encodeURIComponent(id)}`, { method: 'DELETE' });
          toast(_t('数据源已删除'));
          void refreshBangumi();
        } catch (err) {
          btn.disabled = false;
          toast(err.message, 'error');
        }
      };
    });

    if (typeof bindLibrarySourceExportCard === 'function') bindLibrarySourceExportCard(body, () => void refreshBangumi());
    if (typeof bindMetadataDataToolsCards === 'function') bindMetadataDataToolsCards(body);

    if (exportOpen) document.getElementById('extmeta-export-card').open = true;
    const expAllLibsEl = document.getElementById('extmeta-export-all-libs');
    const expIncludeNsfwEl = document.getElementById('extmeta-export-include-nsfw');
    const expLibCbs = Array.from(body.querySelectorAll('input[data-extmeta-export-lib]'));
    const expOriginCbs = Array.from(body.querySelectorAll('input[data-extmeta-export-origin]'));
    const syncExportDraft = () => {
      if (typeof state === 'object' && state) {
        state.extMetaExportDraft = {
          allLibs: expAllLibsEl ? Boolean(expAllLibsEl.checked) : true,
          libraryIds: expLibCbs.filter((c) => c.checked).map((c) => c.value),
          origins: expOriginCbs.filter((c) => c.checked).map((c) => c.value),
          includeNsfw: expIncludeNsfwEl ? Boolean(expIncludeNsfwEl.checked) : false,
        };
      }
    };
    if (expAllLibsEl) {
      expAllLibsEl.onchange = () => {
        if (expAllLibsEl.checked) expLibCbs.forEach((c) => { c.checked = false; });
        syncExportDraft();
      };
    }
    expLibCbs.forEach((cb) => {
      cb.onchange = () => {
        if (cb.checked && expAllLibsEl) expAllLibsEl.checked = false;
        if (!expLibCbs.some((c) => c.checked) && expAllLibsEl) expAllLibsEl.checked = true;
        syncExportDraft();
      };
    });
    expOriginCbs.forEach((cb) => { cb.onchange = syncExportDraft; });
    if (expIncludeNsfwEl) expIncludeNsfwEl.onchange = syncExportDraft;

    const expPreviewBtn = document.getElementById('extmeta-export-preview-btn');
    if (expPreviewBtn) {
      expPreviewBtn.onclick = async () => {
        syncExportDraft();
        const allLibs = expAllLibsEl ? Boolean(expAllLibsEl.checked) : true;
        const libraryIds = allLibs ? [] : expLibCbs.filter((c) => c.checked).map((c) => c.value);
        const origins = expOriginCbs.filter((c) => c.checked).map((c) => c.value);
        const includeNsfw = expIncludeNsfwEl ? Boolean(expIncludeNsfwEl.checked) : false;
        if (origins.length === 0) {
          toast(_t('请至少勾选一种绑定来源'), 'error');
          return;
        }
        const payload = { libraryIds, origins, includeNsfw, preview: true };
        expPreviewBtn.disabled = true;
        try {
          const previewRes = await api('/admin/api/metadata/mappings/export', { method: 'POST', body: payload });
          openMappingExportPreviewModal(payload, previewRes, extDeriveRepoPRURL(recommendedRepoUrl));
        } catch (err) {
          toast(err.message, 'error');
        } finally {
          if (expPreviewBtn.isConnected) expPreviewBtn.disabled = false;
        }
      };
    }

    document.getElementById('bgm-proxy-save').onclick = async () => {
      const proxyUrl = document.getElementById('bgm-proxy-url').value.trim();
      try {
        await api('/admin/api/bangumi/config', { method: 'PUT', body: { proxyUrl } });
        toast(proxyUrl ? _t('代理已保存并立即生效') : _t('已切换为直连模式'));
        void refreshBangumi();
      } catch (err) { toast(err.message, 'error'); }
    };
    const clearProxyBtn = document.getElementById('bgm-proxy-clear');
    if (clearProxyBtn) {
      clearProxyBtn.onclick = async () => {
        try {
          state.bgmProxyProbeHTML = '';
          await api('/admin/api/bangumi/config', { method: 'PUT', body: { proxyUrl: '' } });
          toast(_t('已清空代理并恢复直连'));
          void refreshBangumi();
        } catch (err) { toast(err.message, 'error'); }
      };
    }
    document.getElementById('bgm-proxy-test').onclick = async () => {
      const btn = document.getElementById('bgm-proxy-test');
      const probeBox = document.getElementById('bgm-proxy-probe-result');
      const proxyUrl = document.getElementById('bgm-proxy-url').value.trim();
      btn.disabled = true;
      if (probeBox) probeBox.innerHTML = `<span style="color:var(--text-secondary)">${esc(_t('正在测试 GitHub 与 api.bgm.tv 连通性…'))}</span>`;
      try {
        const rep = await api('/admin/api/bangumi/proxy/test', { method: 'POST', body: { proxyUrl } });
        const fmtItem = (label, p) => p && p.ok
          ? `<span style="color:var(--success)">${esc(_t('✅ {label}：连通 ({ms} ms{detail})', { label: _t(label), ms: p.latencyMs, detail: p.detail ? ` · ${p.detail}` : '' }))}</span>`
          : `<span style="color:var(--danger)">${esc(_t('❌ {label}：失败 ({error})', { label: _t(label), error: (p && p.error) || _t('超时') }))}</span>`;
        state.bgmProxyProbeHTML = `<div style="display:flex;flex-wrap:wrap;gap:16px;padding:8px 11px;border-radius:8px;background:var(--bg-input);border:1px solid var(--border)">
          <span>${_t('模式：{mode}', { mode: `<strong>${esc(rep.direct ? _t('直连') : rep.proxyUrl)}</strong>` })}</span>
          ${fmtItem('api.bgm.tv', rep.api)}
          ${fmtItem('GitHub 离线库源', rep.archive)}
          ${rep.githubRelease ? fmtItem('GitHub 发布页', rep.githubRelease) : ''}
        </div>`;
        if (probeBox) probeBox.innerHTML = state.bgmProxyProbeHTML;
      } catch (err) {
        toast(err.message, 'error');
        if (probeBox) probeBox.innerHTML = `<span style="color:var(--danger)">${esc(err.message)}</span>`;
      } finally {
        btn.disabled = false;
      }
    };

    const archSrcSel = document.getElementById('bgm-arch-source');
    if (archSrcSel) {
      archSrcSel.onchange = () => {
        const wrap = document.getElementById('bgm-arch-custom-wrap');
        if (wrap) wrap.style.display = archSrcSel.value === 'custom' ? '' : 'none';
      };
    }
    const archSrcFormEl = document.getElementById('bgm-arch-source-form');
    if (archSrcFormEl) {
      archSrcFormEl.onsubmit = async (e) => {
        e.preventDefault();
        const source = document.getElementById('bgm-arch-source')?.value || 'zh_cn';
        const customUrl = (document.getElementById('bgm-arch-custom-url')?.value || '').trim();
        try {
          await api('/admin/api/bangumi/archive/source', {
            method: 'PUT',
            body: { source, customUrl },
          });
          toast(_t('离线索引数据源已保存；点击「检查并更新离线索引库」即可拉取对应源'));
          void refreshBangumi();
        } catch (err) { toast(err.message, 'error'); }
      };
    }

    document.getElementById('bgm-arch-update').onclick = async () => {
      try {
        if (!(await startOfflineDownload('/admin/api/bangumi/archive/update', { force: false }))) return;
        toast(_t('已开始检查并更新离线索引库'));
        void refreshBangumi();
      } catch (err) { toast(err.message, 'error'); }
    };
    const archReimportBtn = document.getElementById('bgm-arch-reimport-tankobon-btn');
    if (archReimportBtn) {
      archReimportBtn.onclick = async () => {
        if (archReimportBtn.disabled) return;
        archReimportBtn.disabled = true;
        try {
          if (!(await startOfflineDownload('/admin/api/bangumi/archive/update', { force: true }))) {
            archReimportBtn.disabled = false;
            return;
          }
          toast(_t('已开始重新导入 Bangumi 离线索引库'));
          void refreshBangumi();
        } catch (err) {
          if (archReimportBtn.isConnected) archReimportBtn.disabled = false;
          toast(err.message, 'error');
        }
      };
    }
    const archSchedFreq = document.getElementById('bgm-arch-sched-freq');
    if (archSchedFreq) {
      archSchedFreq.onchange = () => {
        const isWeekly = archSchedFreq.value === 'weekly';
        const dow = document.getElementById('bgm-arch-sched-dow');
        const dom = document.getElementById('bgm-arch-sched-dom');
        if (dow) dow.style.display = isWeekly ? '' : 'none';
        if (dom) dom.style.display = isWeekly ? 'none' : '';
      };
    }
    const archSchedFormEl = document.getElementById('bgm-arch-sched-form');
    if (archSchedFormEl) {
      archSchedFormEl.onsubmit = async (e) => {
        e.preventDefault();
        try {
          await api('/admin/api/bangumi/archive/schedule', {
            method: 'PUT',
            body: {
              enabled: !!document.getElementById('bgm-arch-sched-enabled')?.checked,
              frequency: document.getElementById('bgm-arch-sched-freq')?.value || 'weekly',
              dayOfWeek: Number(document.getElementById('bgm-arch-sched-dow')?.value ?? 3),
              dayOfMonth: Number(document.getElementById('bgm-arch-sched-dom')?.value ?? 1),
              timeOfDay: document.getElementById('bgm-arch-sched-time')?.value || '06:00',
            },
          });
          toast(_t('Bangumi 离线库定时更新配置已保存'));
          void refreshBangumi();
        } catch (err) { toast(err.message, 'error'); }
      };
    }
    const cancelArch = document.getElementById('bgm-arch-cancel');
    if (cancelArch) {
      cancelArch.onclick = async () => {
        try { await api('/admin/api/bangumi/archive/cancel', { method: 'POST' }); void refreshBangumi(); }
        catch (err) { toast(err.message, 'error'); }
      };
    }
    const copyTextSafe = async (txt) => {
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
    };

    const agentNsfwCheck = document.getElementById('bgm-agent-include-nsfw');
    if (agentNsfwCheck) {
      agentNsfwCheck.onchange = () => {
        state.bgmAgentIncludeNsfw = !!agentNsfwCheck.checked;
        const box = document.getElementById('bgm-agent-prompt-box');
        if (box) box.textContent = buildAgentPrompt(state.bgmAgentIncludeNsfw);
      };
    }
    const agentCopyBtn = document.getElementById('bgm-agent-copy-btn');
    if (agentCopyBtn) {
      agentCopyBtn.onclick = async () => {
        const txt = buildAgentPrompt(!!state.bgmAgentIncludeNsfw);
        const ok = await copyTextSafe(txt);
        toast(ok ? _t('已复制提示词，直接粘贴给你的 AI Agent 即可') : _t('浏览器阻止自动复制，请手动全选下方文本框复制'), ok ? 'info' : 'error');
      };
    }

    const oauthAppSaveBtn = document.getElementById('bgm-tracker-oauth-app-save');
    if (oauthAppSaveBtn) {
      oauthAppSaveBtn.onclick = async () => {
        const cid = (document.getElementById('bgm-tracker-oauth-cid')?.value || '').trim();
        const csec = (document.getElementById('bgm-tracker-oauth-csec')?.value || '').trim();
        oauthAppSaveBtn.disabled = true;
        try {
          const payload = { customOAuthClientId: cid };
          if (csec) payload.customOAuthClientSecret = csec;
          await api('/admin/api/bangumi/tracker/config', { method: 'PUT', body: payload });
          toast(_t('全局自定义 Bangumi OAuth App 配置已保存'));
          void refreshBangumi();
        } catch (err) {
          toast(err.message || _t('保存自定义 OAuth App 失败'), 'error');
        } finally {
          oauthAppSaveBtn.disabled = false;
        }
      };
    }
    const oauthAppResetBtn = document.getElementById('bgm-tracker-oauth-app-reset');
    if (oauthAppResetBtn) {
      oauthAppResetBtn.onclick = async () => {
        if (!(await confirmModal(_t('确认清除自定义 App 配置并恢复官方内置 MangaAlpha 应用？'), { title: _t('恢复内置 OAuth 应用'), confirmText: _t('确认恢复') }))) return;
        if (!oauthAppResetBtn.isConnected) return;
        try {
          await api('/admin/api/bangumi/tracker/config', { method: 'PUT', body: { clearCustomOAuthApp: true } });
          toast(_t('已恢复默认内置 Bangumi OAuth 应用'));
          void refreshBangumi();
        } catch (err) { toast(err.message, 'error'); }
      };
    }

    const hasActive = Boolean(arch.updating)
      || activeSyncs.some((j) => j.status === 'queued' || j.status === 'running')
      || Boolean(onlineEnrich && (onlineEnrich.running || onlineEnrich.status === 'running' || onlineEnrich.status === 'cooldown'));
    const curPollSeq = (typeof state === 'object' && state ? (state.routeSeq || 0) : 0);
    if (curPollSeq === pollSeq) {
      if (hasActive) {
        const pollBangumiTick = async () => {
          const isStillActive = () => {
            const nowSeq = (typeof state === 'object' && state ? (state.routeSeq || 0) : 0);
            return nowSeq === pollSeq && location.pathname === '/admin' && state.adminTab === 'bangumi' && body?.isConnected !== false;
          };
          if (!isStillActive()) {
            stopPolling(pollSeq);
            return;
          }
          try {
            await renderAdminBangumi(body);
          } catch (err) {
            if (err && err.name === 'AbortError') return;
            if (isStillActive()) {
              schedulePoll(pollBangumiTick, 4500, pollSeq);
            } else {
              stopPolling(pollSeq);
            }
          }
        };
        schedulePoll(pollBangumiTick, 2200, pollSeq);
      } else {
        stopPolling(pollSeq);
      }
    }
  }

  // --- Admin Jobs Tab (Adaptive Polling ONLY when active!) ---

  const sectionFlashTimers = new WeakMap();

  function jumpToSection(card) {
    if (!card) return;
    const reduceMotion = window.matchMedia?.('(prefers-reduced-motion: reduce)').matches;
    card.scrollIntoView?.({ behavior: reduceMotion ? 'auto' : 'smooth', block: 'start' });
    if (sectionFlashTimers.has(card)) {
      clearTimeout(sectionFlashTimers.get(card));
      card.classList.remove('section-jump-flash');
      void card.offsetWidth;
    }
    card.classList.add('section-jump-flash');
    sectionFlashTimers.set(card, setTimeout(() => {
      card.classList.remove('section-jump-flash');
      sectionFlashTimers.delete(card);
    }, 1800));
  }

  async function renderAdminJobs(body) {
    const seq = (typeof state === 'object' && state ? (state.routeSeq || 0) : 0);
    const reqSeq = (state.adminJobsReqSeq = (state.adminJobsReqSeq || 0) + 1);
    const uid = currentUserId();
    const [pipelines, scans, bgmRuns, extScrapeRes, covers, maints, libs, kobo, ingestLogs] = await Promise.all([
      api('/admin/api/pipelines?limit=20').catch(() => []),
      api('/admin/api/scans?limit=25'),
      api('/admin/api/bangumi/runs?limit=20').catch(() => []),
      api('/admin/api/metadata/scrape-runs').catch(() => []),
      api('/admin/api/cover-jobs?limit=20'),
      api('/admin/api/maintenance-jobs?limit=20'),
      api('/admin/api/libraries').catch(() => []),
      api('/admin/api/kobo/queue').catch(() => null),
      api('/admin/api/ingest-logs?limit=50').catch(() => []),
    ]);
    const curSeq = (typeof state === 'object' && state ? (state.routeSeq || 0) : 0);
    if (curSeq !== seq || reqSeq !== state.adminJobsReqSeq || body?.isConnected === false || currentUserId() !== uid) return;
    const extRuns = Array.isArray(extScrapeRes)
      ? extScrapeRes
      : ((extScrapeRes && Array.isArray(extScrapeRes.runs)) ? extScrapeRes.runs : []);
    paintAdminJobs(
      body,
      pipelines || [],
      scans || [],
      covers || [],
      maints || [],
      bgmRuns || [],
      extRuns,
      Array.isArray(libs) ? libs : [],
      kobo?.koboQueue,
      seq,
      Array.isArray(ingestLogs) ? ingestLogs : [],
    );
  }

  function paintAdminJobs(body, pipelines = [], scans = [], covers = [], maints = [], bgmRuns = [], extScrapeRuns = [], libs = [], koboQueue = null, pollSeq = ((typeof state === 'object' && state ? (state.routeSeq || 0) : 0)), ingestLogs = []) {
    const _t = (k, v = undefined) => (typeof MA === 'object' && MA && MA.i18n && typeof MA.i18n.t === 'function' ? MA.i18n.t(k, v) : (v ? String(k).replace(/\{([a-zA-Z0-9_]+)\}/g, (m, n) => (v[n] == null ? m : String(v[n]))) : String(k)));
    const pipelineList = Array.isArray(pipelines) ? pipelines : [];
    const scanList = Array.isArray(scans) ? scans : [];
    const coverList = Array.isArray(covers) ? covers : [];
    const maintList = Array.isArray(maints) ? maints : [];
    const ingestList = Array.isArray(ingestLogs) ? ingestLogs : [];
    const isActive = (r) => r && (r.status === 'queued' || r.status === 'running');
    const isIngestActive = (r) => r && (r.status === 'queued' || r.status === 'running' || r.status === 'retrying' || r.status === 'waiting_scan');
    const isCoverJob = (job) => job.operation === 'series_thumbnail' || job.operation === 'batch_book_covers';
    const archiveCoverJobs = maintList.filter(isCoverJob);
    const archiveMaintJobs = maintList.filter((job) => !isCoverJob(job));
    const coverJobs = [...coverList, ...archiveCoverJobs];
    const newestCoverCompletion = Math.max(0, ...coverJobs.map((job) => Date.parse(job.completedAt) || 0));
    const coverJobKey = `fk115_cover_job_completion_${currentUserId()}`;
    if (newestCoverCompletion > Number(localStorage.getItem(coverJobKey))) {
      localStorage.setItem(coverJobKey, String(newestCoverCompletion));
      bumpCoverVersion();
    }
    const scrapeRunsList = Array.isArray(extScrapeRuns)
      ? extScrapeRuns
      : ((extScrapeRuns && Array.isArray(extScrapeRuns.runs)) ? extScrapeRuns.runs : []);
    const bgmRunsList = Array.isArray(bgmRuns) ? bgmRuns : [];
    const libMap = new Map((Array.isArray(libs) ? libs : []).map((l) => [l.id, l]));
    const mergedScrapes = [];
    const seenScrapeIDs = new Set();
    const pushScrapeRun = (raw, engine) => {
      if (!raw || typeof raw !== 'object') return;
      const rid = String(raw.id || raw.runId || '').trim();
      if (rid) {
        if (seenScrapeIDs.has(rid)) return;
        seenScrapeIDs.add(rid);
      }
      mergedScrapes.push(Object.assign({}, raw, { _engine: engine }));
    };
    scrapeRunsList.forEach((r) => pushScrapeRun(r, 'extmeta'));
    bgmRunsList.forEach((r) => pushScrapeRun(r, 'bangumi'));
    const runSortTime = (r) => {
      const raw = String((r && (r.startedAt || r.createdAt)) || '').trim();
      if (!raw) return 0;
      const ts = Date.parse(raw);
      if (!Number.isNaN(ts)) return ts;
      const normalized = Date.parse(raw.replace(' ', 'T') + (/[zZ]|[+-]\d{2}:?\d{2}$/.test(raw) ? '' : 'Z'));
      return Number.isNaN(normalized) ? 0 : normalized;
    };
    mergedScrapes.sort((a, b) => {
      const tb = runSortTime(b);
      const ta = runSortTime(a);
      if (tb !== ta) return tb - ta;
      return String((b && (b.startedAt || b.createdAt)) || '').localeCompare(String((a && (a.startedAt || a.createdAt)) || ''));
    });

    const anyActive = pipelineList.some(isActive)
      || scanList.some(isActive)
      || mergedScrapes.some(isActive)
      || coverList.some(isActive)
      || maintList.some(isActive)
      || ingestList.some(isIngestActive)
      || Boolean(koboQueue?.activeJob || koboQueue?.queuedCount);
    const jobLibrary = (r) => `<strong>${esc(r.libraryName || r.libraryId)}</strong>
      ${r.providerType ? `<span class="badge">${esc(providerLabel(r.providerType, r.webdavAccountName))}</span>` : ''}`;
    const scrapeTargetCell = (r) => {
      const ids = Array.isArray(r.libraryIds) ? r.libraryIds.filter(Boolean) : [];
      const isMulti = ids.length > 1;
      const singleLibID = !isMulti ? String(r.libraryId || (ids.length === 1 ? ids[0] : '') || '').trim() : '';
      const isSingle = Boolean(singleLibID);
      const libObj = isSingle ? libMap.get(singleLibID) : null;
      const sep = _t('、');
      const targetName = r.libraryName
        || (ids.length > 0 ? ids.map((id) => (libMap.get(id) && libMap.get(id).name) || id).join(sep) : '')
        || (libObj && libObj.name)
        || singleLibID
        || _t('全部未隐藏书库');
      const provType = isSingle ? (r.providerType || (libObj && libObj.providerType) || '') : '';
      const wdName = isSingle ? (r.webdavAccountName || (r.providerType ? '' : (libObj && libObj.webdavAccountName)) || '') : '';
      return `<strong>${esc(targetName)}</strong>${provType ? ` <span class="badge">${esc(providerLabel(provType, wdName))}</span>` : ''}`;
    };

    const jobSections = [
      ['kobo', _t('Kobo 书库转换'), Number(koboQueue?.queuedCount || 0) + Number(Boolean(koboQueue?.activeJob)), 0],
      ['pipelines', _t('自动化流水线'), pipelineList.filter(isActive).length, pipelineList.length],
      ['scans', _t('书库扫描'), scanList.filter(isActive).length, scanList.length],
      ['scrapes', _t('元数据刮削'), mergedScrapes.filter(isActive).length, mergedScrapes.length],
      ['covers', _t('批量封面'), coverJobs.filter(isActive).length, coverJobs.length],
      ['maint', _t('归档维护'), archiveMaintJobs.filter(isActive).length, archiveMaintJobs.length],
    ];
    if (ingestList.length > 0) {
      jobSections.push(['ingest', _t('外部入库'), ingestList.filter(isIngestActive).length, ingestList.length]);
    }
    const ingestStatusMeta = (status) => ({
      queued: { label: _t('排队中'), cls: 'badge-accent' },
      running: { label: _t('执行中'), cls: 'badge-accent' },
      retrying: { label: _t('重试中'), cls: 'badge-warn' },
      waiting_scan: { label: _t('等待全量扫描'), cls: 'badge-warn' },
      success: { label: _t('成功'), cls: 'badge-success' },
      partial: { label: _t('部分完成'), cls: 'badge-warn' },
      failed: { label: _t('失败'), cls: 'badge-danger' },
      canceled: { label: _t('已取消'), cls: '' },
    }[status] || { label: status || '-', cls: '' });
    const ingestActionLabel = (action) => ({
      refresh: _t('增量刷新'),
      delete: _t('删除移除'),
    }[action] || action || 'refresh');
    const requestedSection = new URLSearchParams(location.search).get('section');

    body.innerHTML = `
      <nav class="jobs-subnav" aria-label="${esc(_t('后台任务分类'))}">
        ${jobSections.map(([key, label, activeCount, total]) => `
          <button type="button" class="lib-pill${requestedSection === key ? ' active' : ''}" data-job-jump="${key}"
            ${requestedSection === key ? 'aria-current="location"' : ''}>
            ${esc(label)} <span class="badge${activeCount ? ' badge-accent' : ''}">${activeCount ? esc(_t('运行中 {count}', { count: activeCount })) : total}</span>
          </button>`).join('')}
      </nav>
      <div style="display:flex;justify-content:space-between;align-items:center;flex-wrap:wrap;gap:8px;margin-bottom:14px">
        <span style="font-size:13px;color:var(--text-secondary)">
          ${esc(anyActive ? _t('⚡ 检测到运行中任务，正在自动同步进度…') : _t('当前无运行中任务（空闲时不会后台轮询刷屏）'))}
        </span>
        <button type="button" class="btn btn-sm" id="jobs-refresh-btn">${esc(_t('手动刷新'))}</button>
      </div>

      <div class="card" id="job-sec-kobo" data-job-section="kobo">
        <h3>${esc(_t('Kobo 书库转换'))}</h3>
        ${koboQueue ? `<dl class="kobo-actions">
          <div><dt>${esc(_t('正在转换'))}</dt><dd>${esc(koboQueue.activeJob?.displayTitle || koboQueue.activeJob?.bookTitle || koboQueue.activeJob?.bookId || _t('空闲'))}</dd></div>
          <div><dt>${esc(_t('排队'))}</dt><dd>${koboQueue.queuedCount}</dd></div>
          <div><dt>QPS</dt><dd>${koboQueue.qps}</dd></div>
        </dl>` : `<div class="empty-box">${esc(_t('暂无 Kobo 转换任务。'))}</div>`}
      </div>

      <div class="card" id="job-sec-pipelines" data-job-section="pipelines">
        <h3>${esc(_t('自动化流水线记录'))}</h3>
        ${pipelineList.length === 0 ? `<div class="empty-box">${esc(_t('暂无流水线运行记录。'))}</div>` : `
          <div class="table-wrap"><table class="data-table">
            <thead><tr><th>${esc(_t('书库'))}</th><th>${esc(_t('触发'))}</th><th>${esc(_t('阶段'))}</th><th>${esc(_t('状态'))}</th><th>${esc(_t('摘要 / 错误'))}</th><th>${esc(_t('开始时间'))}</th><th>${esc(_t('操作'))}</th></tr></thead>
            <tbody>
              ${pipelineList.map((p) => `
                <tr>
                  <td>${jobLibrary(p)}</td>
                  <td><span class="badge">${esc(p.triggerType === 'scheduled' ? _t('定时') : (p.triggerType === 'sweep' ? _t('扫库') : _t('手动')))}</span></td>
                  <td><span class="badge">${esc(pipelineStageLabel(p.stage))}</span></td>
                  <td><span class="badge ${p.status === 'success' ? 'badge-success' : p.status === 'failed' ? 'badge-danger' : 'badge-accent'}">${esc(p.status)}</span></td>
                  <td class="cell-wrap" style="font-size:12px">
                    ${p.summary ? `<div>${esc(p.summary)}</div>` : ''}
                    ${p.error ? `<div style="color:var(--danger)">${esc(p.error)}</div>` : ''}
                  </td>
                  <td>${fmtTime(p.startedAt || p.createdAt)}</td>
                  <td>${isActive(p) ? `<button type="button" class="btn btn-sm" data-cancel-pipeline="${esc(p.id)}">${esc(_t('取消'))}</button>` : ''}</td>
                </tr>`).join('')}
            </tbody>
          </table></div>`}
      </div>

      <div class="card" id="job-sec-scans" data-job-section="scans">
        <h3>${esc(_t('书库扫描记录'))}</h3>
        ${scanList.length === 0 ? `<div class="empty-box">${esc(_t('暂无扫描记录。'))}</div>` : `
          <div class="table-wrap"><table class="data-table">
            <thead><tr><th>${esc(_t('书库'))}</th><th>${esc(_t('状态'))}</th><th>${esc(_t('统计'))}</th><th>${esc(_t('开始时间'))}</th><th>${esc(_t('错误信息'))}</th><th>${esc(_t('操作'))}</th></tr></thead>
            <tbody>
              ${scanList.map((s) => `
                <tr>
                  <td>${jobLibrary(s)} ${s.triggerType === 'union_refresh' ? `<span class="badge badge-accent">${esc(_t('合并刷新'))}</span>` : ''}</td>
                  <td><span class="badge ${(s.status === 'completed' || s.status === 'success') ? 'badge-success' : s.status === 'failed' ? 'badge-danger' : 'badge-accent'}">${esc(s.status)}</span></td>
                  <td>${esc(s.triggerType === 'union_refresh'
                    ? _t('合并系列 {series} · 单册 {books}', { series: s.seriesSeen ?? 0, books: s.booksSeen ?? 0 })
                    : _t('目录 {dirs} · 系列 {series} · 单册 {books}', { dirs: s.directoriesSeen ?? s.directoriesScanned ?? 0, series: s.seriesSeen ?? s.seriesFound ?? 0, books: s.booksSeen ?? s.booksFound ?? 0 }))}</td>
                  <td>${fmtTime(s.startedAt)}</td>
                  <td class="cell-wrap" style="color:var(--danger);font-size:12px">${esc(s.error || '')}</td>
                  <td>${isActive(s) ? `<button type="button" class="btn btn-sm" data-cancel-scan="${esc(s.id)}">${esc(_t('取消'))}</button>` : ''}</td>
                </tr>`).join('')}
            </tbody>
          </table></div>`}
      </div>

      <div class="card" id="job-sec-scrapes" data-job-section="scrapes">
        <h3>${esc(_t('元数据刮削记录'))}</h3>
        ${mergedScrapes.length === 0 ? `<div class="empty-box">${esc(_t('暂无元数据刮削任务记录。'))}</div>` : `
          <div class="table-wrap"><table class="data-table">
            <thead><tr><th>${esc(_t('目标'))}</th><th>${esc(_t('模式 / 引擎'))}</th><th>${esc(_t('状态'))}</th><th>${esc(_t('进度'))}</th><th>${esc(_t('命中 / 未匹配 / 跳过'))}</th><th>${esc(_t('当前处理 / 开始时间'))}</th><th>${esc(_t('操作'))}</th></tr></thead>
            <tbody>
              ${mergedScrapes.map((r) => {
                const rid = r.id || r.runId || '';
                const total = Number(r.totalSeries || 0);
                const proc = Number(r.processedSeries || 0);
                const pct = total > 0 ? Math.min(100, Math.round((proc / total) * 100)) : 0;
                const active = isActive(r);
                const errText = r.error || (Array.isArray(r.errors) && r.errors[0]) || '';
                const engineBadge = r._engine === 'bangumi'
                  ? `<span class="badge badge-bgm">Bangumi</span>`
                  : (r.allowOnline
                    ? `<span class="badge badge-warn">${esc(_t('多源 · 含在线补全'))}</span>`
                    : `<span class="badge">${esc(_t('多源 · 纯离线'))}</span>`);
                const cancelAttr = r._engine === 'bangumi' ? 'data-cancel-bgm-run' : 'data-cancel-extmeta-run';
                return `
                  <tr>
                    <td>${scrapeTargetCell(r)}</td>
                    <td>
                      <span class="badge">${esc(r.mode || 'incremental')}</span>
                      ${engineBadge}
                    </td>
                    <td><span class="badge ${(r.status === 'completed' || r.status === 'success') ? 'badge-success' : r.status === 'failed' ? 'badge-danger' : 'badge-accent'}">${esc(r.status)}</span></td>
                    <td style="min-width:140px">
                      <div style="font-size:12px">${proc} / ${total} (${pct}%)</div>
                      <div class="progress-track" style="margin-top:3px"><span style="width:${pct}%"></span></div>
                    </td>
                    <td><span style="color:var(--success)">${Number(r.matchedCount || 0)}</span> / <span style="color:var(--warn)">${Number(r.unmatchedCount || 0)}</span> / ${Number(r.skippedCount || 0)}</td>
                    <td class="cell-wrap" style="font-size:12px;color:var(--text-muted)">
                      <div>${esc(r.currentSeries || fmtTime(r.startedAt || r.createdAt))}</div>
                      ${errText ? `<div style="color:var(--danger)">${esc(errText)}</div>` : ''}
                    </td>
                    <td>${active && rid ? `<button type="button" class="btn btn-sm" ${cancelAttr}="${esc(rid)}">${esc(_t('取消'))}</button>` : ''}</td>
                  </tr>`;
              }).join('')}
            </tbody>
          </table></div>`}
      </div>

      <div class="card" id="job-sec-covers" data-job-section="covers">
        <h3>${esc(_t('批量首卷封面任务'))}</h3>
        ${coverList.length === 0
          ? (archiveCoverJobs.length ? '' : `<div class="empty-box">${esc(_t('暂无批量封面任务记录。'))}</div>`) : `
          <div class="table-wrap"><table class="data-table">
            <thead><tr><th>${esc(_t('书库'))}</th><th>${esc(_t('状态'))}</th><th>${esc(_t('进度'))}</th><th>${esc(_t('生成 / 跳过 / 失败'))}</th><th>${esc(_t('当前处理'))}</th><th>${esc(_t('操作'))}</th></tr></thead>
            <tbody>
              ${coverList.map((c) => `
                <tr>
                  <td>${jobLibrary(c)}</td>
                  <td><span class="badge ${(c.status === 'completed' || c.status === 'success') ? 'badge-success' : c.status === 'failed' ? 'badge-danger' : 'badge-accent'}">${esc(c.status)}</span></td>
                  <td>${c.processedSeries || 0} / ${c.totalSeries || 0}</td>
                  <td>${c.generatedCount || 0} / ${c.skippedCount || 0} / ${c.failedCount || 0}</td>
                  <td class="cell-wrap" style="font-size:12px;color:var(--text-muted)">${esc(c.currentSeries || fmtTime(c.startedAt))}</td>
                  <td>${isActive(c) ? `<button type="button" class="btn btn-sm" data-cancel-cover="${esc(c.id)}">${esc(_t('取消'))}</button>` : ''}</td>
                </tr>`).join('')}
            </tbody>
          </table></div>`}
        ${archiveCoverJobs.length ? renderMaintJobRows(archiveCoverJobs) : ''}
      </div>

      <div class="card" id="job-sec-maint" data-job-section="maint">
        <h3>${esc(_t('归档健康检查与维护'))}</h3>
        ${archiveMaintJobs.length === 0 ? `<div class="empty-box">${esc(_t('暂无维护任务记录。'))}</div>` : renderMaintJobRows(archiveMaintJobs)}
      </div>

      ${ingestList.length > 0 ? `
      <div class="card" id="job-sec-ingest" data-job-section="ingest">
        <h3>${esc(_t('外部入库日志（{count}）', { count: ingestList.length }))}</h3>
        <div class="table-wrap"><table class="data-table">
          <thead><tr><th>${esc(_t('来源'))}</th><th>${esc(_t('目标书库'))}</th><th>${esc(_t('操作'))}</th><th>${esc(_t('状态'))}</th><th>${esc(_t('路径摘要'))}</th><th>${esc(_t('增量统计'))}</th><th>${esc(_t('错误摘要'))}</th><th>${esc(_t('时间'))}</th></tr></thead>
          <tbody>
            ${ingestList.map((r) => {
              const stMeta = ingestStatusMeta(r.status);
              const statsParts = [
                _t('+系列 {count}', { count: Number(r.seriesAdded || 0) }),
                _t('+单册 {count}', { count: Number(r.booksAdded || 0) }),
              ];
              if (Number(r.booksRemoved || 0) > 0) statsParts.push(_t('-单册 {count}', { count: Number(r.booksRemoved) }));
              return `
                <tr>
                  <td><span class="badge">${esc(r.source || 'external')}</span></td>
                  <td>${jobLibrary(r)}</td>
                  <td><span class="badge">${esc(ingestActionLabel(r.action))}</span></td>
                  <td><span class="badge ${stMeta.cls}">${esc(stMeta.label)}</span></td>
                  <td class="cell-wrap" style="font-size:12px">${esc(r.pathsSummary || '—')}</td>
                  <td style="font-size:12px">
                    <div>${esc(statsParts.join(' · '))}</div>
                    ${r.scrapeTriggered ? `<span class="badge badge-accent" style="margin-top:3px">${esc(_t('已触发离线刮削'))}</span>` : ''}
                  </td>
                  <td class="cell-wrap" style="color:var(--danger);font-size:12px">${esc(r.error || '')}</td>
                  <td style="font-size:12px;color:var(--text-muted)">${fmtTime(r.completedAt || r.createdAt)}</td>
                </tr>`;
            }).join('')}
          </tbody>
        </table></div>
      </div>` : ''}
    `;

    const pills = body.querySelectorAll('button[data-job-jump]');
    const jump = (section) => jumpToSection(body.querySelector(`#job-sec-${section}`));
    pills.forEach((pill) => {
      pill.onclick = () => {
        const section = pill.getAttribute('data-job-jump');
        const params = new URLSearchParams(location.search);
        params.set('tab', 'jobs');
        params.set('section', section);
        history.replaceState(history.state, '', `/admin?${params}`);
        pills.forEach((button) => {
          const active = button === pill;
          button.classList.toggle('active', active);
          if (active) button.setAttribute('aria-current', 'location');
          else button.removeAttribute('aria-current');
        });
        jump(section);
      };
    });
    if (!body.jobsInitialJumpDone) {
      body.jobsInitialJumpDone = true;
      if (jobSections.some(([key]) => key === requestedSection)) jump(requestedSection);
    }
    const refreshJobs = () => (typeof runAdminSubRender === 'function'
      ? runAdminSubRender('jobs', body, () => renderAdminJobs(body))
      : renderAdminJobs(body).catch((err) => {
        if (err && err.name !== 'AbortError' && !err.recovered) toast(err.message || _t('刷新失败'), 'error');
      }));

    document.getElementById('jobs-refresh-btn').onclick = () => refreshJobs();
    body.querySelectorAll('button[data-cancel-pipeline]').forEach((btn) => {
      btn.onclick = async () => {
        try { await api(`/admin/api/pipelines/${encodeURIComponent(btn.getAttribute('data-cancel-pipeline'))}/cancel`, { method: 'POST' }); void refreshJobs(); }
        catch (err) { toast(err.message, 'error'); }
      };
    });
    body.querySelectorAll('button[data-cancel-scan]').forEach((btn) => {
      btn.onclick = async () => {
        try { await api(`/admin/api/scans/${encodeURIComponent(btn.getAttribute('data-cancel-scan'))}/cancel`, { method: 'POST' }); void refreshJobs(); }
        catch (err) { toast(err.message, 'error'); }
      };
    });
    body.querySelectorAll('button[data-cancel-extmeta-run]').forEach((btn) => {
      btn.onclick = async () => {
        const rid = btn.getAttribute('data-cancel-extmeta-run');
        btn.disabled = true;
        try {
          await api(`/admin/api/metadata/scrape-runs/${encodeURIComponent(rid)}/cancel`, { method: 'POST' });
          toast(_t('已发送取消请求'));
          void refreshJobs();
        } catch (err) {
          btn.disabled = false;
          toast(err.message, 'error');
        }
      };
    });
    body.querySelectorAll('button[data-cancel-bgm-run]').forEach((btn) => {
      btn.onclick = async () => {
        const rid = btn.getAttribute('data-cancel-bgm-run');
        btn.disabled = true;
        try {
          await api(`/admin/api/bangumi/runs/${encodeURIComponent(rid)}/cancel`, { method: 'POST' });
          toast(_t('已发送取消请求'));
          void refreshJobs();
        } catch (err) {
          btn.disabled = false;
          toast(err.message, 'error');
        }
      };
    });
    body.querySelectorAll('button[data-cancel-cover]').forEach((btn) => {
      btn.onclick = async () => {
        try { await api(`/admin/api/cover-jobs/${encodeURIComponent(btn.getAttribute('data-cancel-cover'))}/cancel`, { method: 'POST' }); void refreshJobs(); }
        catch (err) { toast(err.message, 'error'); }
      };
    });
    bindMaintCancelButtons(body, () => refreshJobs());

    const curPollSeq = (typeof state === 'object' && state ? (state.routeSeq || 0) : 0);
    if (curPollSeq === pollSeq) {
      if (anyActive) {
        const pollJobsTick = async () => {
          const isStillActive = () => {
            const nowSeq = (typeof state === 'object' && state ? (state.routeSeq || 0) : 0);
            return nowSeq === pollSeq && location.pathname === '/admin' && state.adminTab === 'jobs' && body?.isConnected !== false;
          };
          if (!isStillActive()) {
            stopPolling(pollSeq);
            return;
          }
          try {
            await renderAdminJobs(body);
          } catch (err) {
            if (err && err.name === 'AbortError') return;
            if (isStillActive()) {
              schedulePoll(pollJobsTick, 4500, pollSeq);
            } else {
              stopPolling(pollSeq);
            }
          }
        };
        schedulePoll(pollJobsTick, 2400, pollSeq);
      } else {
        stopPolling(pollSeq);
      }
    }
  }

  // <shard-exports>
  Object.assign(MA.admin, {
    extNormalizeChain, extReadPhysLibDraft, extRenderPhysLibChecks, extBindPhysLibChecks,
    openLibraryChainModal, renderAdminBangumi, jumpToSection, renderAdminJobs,
  });
  // </shard-exports>
})(window.__MA_INTERNAL__);
